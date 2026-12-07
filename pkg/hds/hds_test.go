package hds

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	gohds "github.com/AlexxIT/go2rtc/pkg/hap/hds"

	"github.com/abugeja/lintel/pkg/opack"
)

type fakeOwner struct {
	key       []byte
	mu        sync.Mutex
	onClose   []func()
	cancelled int
}

func (f *fakeOwner) SharedKey() []byte { return f.key }
func (f *fakeOwner) OnClose(fn func()) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onClose = append(f.onClose, fn)
	i := len(f.onClose) - 1
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.onClose[i] = nil
		f.cancelled++
	}
}

// controller is a minimal home-hub side of HDS for tests.
type controller struct {
	t *testing.T
	c *gohds.Conn
}

func (c *controller) send(header, msg map[string]any) {
	c.t.Helper()
	h, err := opack.Marshal(header)
	if err != nil {
		c.t.Fatal(err)
	}
	m, err := opack.Marshal(msg)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.c.Write(append(append([]byte{byte(len(h))}, h...), m...)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *controller) recv() (map[string]any, map[string]any) {
	c.t.Helper()
	buf := make([]byte, maxFrame+1)
	_ = c.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := c.c.Read(buf)
	if err != nil {
		c.t.Fatalf("controller read: %v", err)
	}
	hl := int(buf[0])
	h, err := opack.Unmarshal(buf[1 : 1+hl])
	if err != nil {
		c.t.Fatal(err)
	}
	m, err := opack.Unmarshal(buf[1+hl : n])
	if err != nil {
		c.t.Fatal(err)
	}
	return h.(map[string]any), m.(map[string]any)
}

// connect runs SetupDataStreamTransport and the hello handshake.
func connect(t *testing.T, s *Server, owner *fakeOwner) *controller {
	t.Helper()
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	resp, err := s.prepare(owner, append(append(tlv(1, []byte{0}), tlv(2, []byte{0})...), tlv(3, salt)...))
	if err != nil {
		t.Fatal(err)
	}
	r := parseTLV(resp)
	if !bytes.Equal(r[1], []byte{0}) || len(r[3]) != 32 {
		t.Fatalf("bad setup response %x", resp)
	}
	port := binary.LittleEndian.Uint16(parseTLV(r[2])[1])

	nc, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	gc, err := gohds.NewConn(nc, owner.key, string(append(append([]byte(nil), salt...), r[3]...)), true)
	if err != nil {
		t.Fatal(err)
	}
	ctl := &controller{t: t, c: gc}
	t.Cleanup(func() { _ = gc.Close() })

	ctl.send(map[string]any{"protocol": "control", "request": "hello", "id": opack.Int64(1)}, map[string]any{})
	h, _ := ctl.recv()
	if h["response"] != "hello" || h["status"] != int64(0) || h["id"] != int64(1) {
		t.Fatalf("bad hello response %v", h)
	}
	return ctl
}

func newServer(t *testing.T, onOpen OpenHandler) *Server {
	t.Helper()
	// Connections log as they close, possibly after the test has returned;
	// stop forwarding to t by then.
	var logMu sync.Mutex
	done := false
	t.Cleanup(func() { logMu.Lock(); done = true; logMu.Unlock() })
	s := &Server{OnOpen: onOpen, Logf: func(f string, a ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		if !done {
			t.Logf(f, a...)
		}
	}}
	s.Service()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = s.Listen(ctx) }()
	for s.Port() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	return s
}

func key() []byte {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	return k
}

func TestRecordingStream(t *testing.T) {
	streams := make(chan *SendStream, 1)
	s := newServer(t, func(req *OpenRequest) {
		st, err := req.Accept()
		if err != nil {
			t.Error(err)
			return
		}
		streams <- st
	})
	ctl := connect(t, s, &fakeOwner{key: key()})

	ctl.send(map[string]any{"protocol": "dataSend", "request": "open", "id": opack.Int64(7)},
		map[string]any{"target": "controller", "type": "ipcamera.recording", "streamId": 3, "reason": "motion"})
	h, m := ctl.recv()
	if h["response"] != "open" || h["status"] != int64(0) || m["status"] != int64(0) {
		t.Fatalf("open not accepted: %v %v", h, m)
	}
	st := <-streams

	init := []byte("ftyp....moov....")
	frag := bytes.Repeat([]byte{0x5a}, ChunkSize+1000) // forces two chunks
	go func() {
		if err := st.WriteInit(init); err != nil {
			t.Error(err)
		}
		if err := st.WriteFragment(frag, true); err != nil {
			t.Error(err)
		}
	}()

	type got struct {
		dataType   string
		seq, chunk int64
		last, eos  bool
		total      any
		data       []byte
	}
	var events []got
	for range 3 {
		h, m := ctl.recv()
		if h["event"] != "data" || m["streamId"] != int64(3) {
			t.Fatalf("unexpected message %v %v", h, m)
		}
		p := m["packets"].([]any)[0].(map[string]any)
		meta := p["metadata"].(map[string]any)
		eos, _ := m["endOfStream"].(bool)
		events = append(events, got{
			dataType: meta["dataType"].(string),
			seq:      meta["dataSequenceNumber"].(int64),
			chunk:    meta["dataChunkSequenceNumber"].(int64),
			last:     meta["isLastDataChunk"].(bool),
			eos:      eos,
			total:    meta["dataTotalSize"],
			data:     p["data"].([]byte),
		})
	}

	want := []got{
		{"mediaInitialization", 1, 1, true, false, int64(len(init)), init},
		{"mediaFragment", 2, 1, false, false, int64(len(frag)), frag[:ChunkSize]},
		{"mediaFragment", 2, 2, true, true, nil, frag[ChunkSize:]},
	}
	for i, w := range want {
		g := events[i]
		if g.dataType != w.dataType || g.seq != w.seq || g.chunk != w.chunk || g.last != w.last ||
			g.eos != w.eos || g.total != w.total || !bytes.Equal(g.data, w.data) {
			t.Fatalf("event %d: got %+v want %+v", i, g, w)
		}
	}

	ctl.send(map[string]any{"protocol": "dataSend", "event": "ack"}, map[string]any{"streamId": 3, "endOfStream": true})
	select {
	case <-st.Done():
		if st.Reason() != ReasonNormal {
			t.Fatalf("reason %d", st.Reason())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream not finished by ack")
	}
}

func TestOpenRejectedAndUnknownProtocol(t *testing.T) {
	s := newServer(t, func(req *OpenRequest) { req.Reject(ReasonBusy) })
	ctl := connect(t, s, &fakeOwner{key: key()})

	ctl.send(map[string]any{"protocol": "dataSend", "request": "open", "id": opack.Int64(9)},
		map[string]any{"target": "controller", "type": "ipcamera.recording", "streamId": 1})
	h, m := ctl.recv()
	if h["status"] != int64(StatusProtocolSpecific) || m["status"] != int64(ReasonBusy) {
		t.Fatalf("want busy rejection, got %v %v", h, m)
	}

	ctl.send(map[string]any{"protocol": "targetControl", "request": "whoami", "id": opack.Int64(10)}, map[string]any{})
	h, _ = ctl.recv()
	if h["status"] != int64(StatusMissingProtocol) {
		t.Fatalf("want missing protocol, got %v", h)
	}
}

func TestControllerCloseEndsStream(t *testing.T) {
	streams := make(chan *SendStream, 1)
	s := newServer(t, func(req *OpenRequest) { st, _ := req.Accept(); streams <- st })
	ctl := connect(t, s, &fakeOwner{key: key()})
	ctl.send(map[string]any{"protocol": "dataSend", "request": "open", "id": opack.Int64(1)},
		map[string]any{"target": "controller", "type": "ipcamera.recording", "streamId": 5})
	ctl.recv()
	st := <-streams
	ctl.send(map[string]any{"protocol": "dataSend", "event": "close"}, map[string]any{"streamId": 5, "reason": ReasonCancelled})
	select {
	case <-st.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("close not handled")
	}
	if st.Reason() != ReasonCancelled {
		t.Fatalf("reason %d", st.Reason())
	}
	if err := st.WriteInit([]byte("x")); err == nil {
		t.Fatal("write after close should fail")
	}
}

func TestWrongKeyIsRejected(t *testing.T) {
	s := newServer(t, nil)
	owner := &fakeOwner{key: key()}
	salt := make([]byte, 32)
	resp, err := s.prepare(owner, append(append(tlv(1, []byte{0}), tlv(2, []byte{0})...), tlv(3, salt)...))
	if err != nil {
		t.Fatal(err)
	}
	r := parseTLV(resp)
	port := binary.LittleEndian.Uint16(parseTLV(r[2])[1])
	nc, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	// Use a different shared key: the server must not identify the connection.
	gc, _ := gohds.NewConn(nc, key(), string(append(salt, r[3]...)), true)
	_, _ = gc.Write([]byte{0x00})
	_ = nc.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := nc.Read(make([]byte, 1)); err == nil {
		t.Fatal("connection with the wrong key should be closed")
	}
}

func TestSetupRejectsBadRequests(t *testing.T) {
	s := newServer(t, nil)
	owner := &fakeOwner{key: key()}
	for name, req := range map[string][]byte{
		"short salt":    append(append(tlv(1, []byte{0}), tlv(2, []byte{0})...), tlv(3, make([]byte, 16))...),
		"bad transport": append(append(tlv(1, []byte{0}), tlv(2, []byte{1})...), tlv(3, make([]byte, 32))...),
		"bad command":   append(append(tlv(1, []byte{1}), tlv(2, []byte{0})...), tlv(3, make([]byte, 32))...),
	} {
		if _, err := s.prepare(owner, req); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

// Hubs open a data stream connection per recording on a HAP session that
// lasts for days; each closed connection must drop its OnClose registration
// or the session keeps it, and its buffers, alive.
func TestClosedConnectionUnregisters(t *testing.T) {
	s := newServer(t, func(req *OpenRequest) {})
	owner := &fakeOwner{key: key()}
	for i := 0; i < 3; i++ {
		ctl := connect(t, s, owner)
		_ = ctl.c.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		owner.mu.Lock()
		n := owner.cancelled
		owner.mu.Unlock()
		if n == 3 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of 3 closed connections unregistered", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
