package hds

import (
	"sync"
	"time"

	gohds "github.com/AlexxIT/go2rtc/pkg/hap/hds"

	"github.com/abugeja/lintel/pkg/opack"
)

// HDS response statuses (header "status").
const (
	StatusSuccess          = 0
	StatusOutOfMemory      = 1
	StatusTimeout          = 2
	StatusHeaderError      = 3
	StatusPayloadError     = 4
	StatusMissingProtocol  = 5
	StatusProtocolSpecific = 6
)

// dataSend close reasons.
const (
	ReasonNormal               = 0
	ReasonNotAllowed           = 1
	ReasonBusy                 = 2
	ReasonCancelled            = 3
	ReasonUnsupported          = 4
	ReasonUnexpectedFailure    = 5
	ReasonTimeout              = 6
	ReasonBadData              = 7
	ReasonProtocolError        = 8
	ReasonInvalidConfiguration = 9
)

// Conn is one identified HDS connection.
type Conn struct {
	srv   *Server
	c     *gohds.Conn
	owner Owner
	buf   []byte

	wmu sync.Mutex

	mu      sync.Mutex
	streams map[int64]*SendStream
	closed  bool
	done    chan struct{}
}

func newConn(s *Server, c *gohds.Conn, owner Owner) *Conn {
	return &Conn{srv: s, c: c, owner: owner, buf: make([]byte, maxFrame+1),
		streams: map[int64]*SendStream{}, done: make(chan struct{})}
}

// Owner is the HAP session that set this connection up.
func (c *Conn) Owner() Owner { return c.owner }

// Done is closed when the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Close ends the connection and every stream on it.
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	streams := c.streams
	c.streams = map[int64]*SendStream{}
	c.mu.Unlock()
	for _, st := range streams {
		st.finish(ReasonUnexpectedFailure)
	}
	close(c.done)
	return c.c.Close()
}

func (c *Conn) send(header, message map[string]any) error {
	h, err := opack.Marshal(header)
	if err != nil {
		return err
	}
	m, err := opack.Marshal(message)
	if err != nil {
		return err
	}
	if len(h) > 255 || 1+len(h)+len(m) > maxFrame {
		return errorf("frame too large (%d bytes)", 1+len(h)+len(m))
	}
	payload := make([]byte, 0, 1+len(h)+len(m))
	payload = append(payload, byte(len(h)))
	payload = append(payload, h...)
	payload = append(payload, m...)

	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClosed
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.c.Write(payload)
	return err
}

// SendEvent sends an event message.
func (c *Conn) SendEvent(protocol, event string, msg map[string]any) error {
	return c.send(map[string]any{"protocol": protocol, "event": event}, msg)
}

// SendResponse answers a request.
func (c *Conn) SendResponse(protocol, topic string, id int64, status int, msg map[string]any) error {
	if msg == nil {
		msg = map[string]any{}
	}
	return c.send(map[string]any{
		"protocol": protocol, "response": topic,
		"id": opack.Int64(id), "status": opack.Int64(status),
	}, msg)
}

type message struct {
	protocol, topic string
	kind            string // "event", "request", "response"
	id              int64
	body            map[string]any
}

func (c *Conn) readMessage() (*message, error) {
	n, err := c.c.Read(c.buf)
	if err != nil {
		return nil, err
	}
	p := c.buf[:n]
	if len(p) < 1 || int(p[0]) > len(p)-1 {
		return nil, errorf("bad payload header")
	}
	hv, err := opack.Unmarshal(p[1 : 1+int(p[0])])
	if err != nil {
		return nil, err
	}
	mv, err := opack.Unmarshal(p[1+int(p[0]):])
	if err != nil {
		return nil, err
	}
	h, ok1 := hv.(map[string]any)
	body, ok2 := mv.(map[string]any)
	if !ok1 || !ok2 {
		return nil, errorf("header or message is not a dictionary")
	}
	m := &message{body: body}
	m.protocol, _ = h["protocol"].(string)
	m.id, _ = h["id"].(int64)
	switch {
	case h["event"] != nil:
		m.kind, m.topic = "event", str(h["event"])
	case h["request"] != nil:
		m.kind, m.topic = "request", str(h["request"])
	case h["response"] != nil:
		m.kind, m.topic = "response", str(h["response"])
	default:
		return nil, errorf("unknown header %v", h)
	}
	return m, nil
}

func str(v any) string { s, _ := v.(string); return s }

func (c *Conn) run() {
	defer c.Close()
	// Unregister when this connection ends: the hub opens one per recording
	// on a HAP session that lasts for days, and a registration would keep
	// the connection and its buffers alive for that long.
	defer c.owner.OnClose(func() { _ = c.Close() })()

	// The first message must be control/hello.
	m, err := c.readMessage()
	if err != nil || m.protocol != "control" || m.kind != "request" || m.topic != "hello" {
		c.srv.logf("hds: expected hello, got %+v (%v)", m, err)
		return
	}
	if err := c.SendResponse("control", "hello", m.id, StatusSuccess, nil); err != nil {
		return
	}
	_ = c.c.SetReadDeadline(time.Time{})
	c.srv.logf("hds: connection from %s ready", c.c.RemoteAddr())

	for {
		m, err := c.readMessage()
		if err != nil {
			c.srv.logf("hds: connection from %s closed", c.c.RemoteAddr())
			return
		}
		c.dispatch(m)
	}
}

func (c *Conn) dispatch(m *message) {
	if m.protocol != "dataSend" {
		if m.kind == "request" {
			_ = c.SendResponse(m.protocol, m.topic, m.id, StatusMissingProtocol, nil)
		}
		return
	}
	sid, _ := m.body["streamId"].(int64)
	switch {
	case m.kind == "request" && m.topic == "open":
		c.handleOpen(m, sid)
	case m.kind == "event" && m.topic == "ack":
		if st := c.stream(sid); st != nil {
			st.finish(ReasonNormal)
		}
	case m.kind == "event" && m.topic == "close":
		reason := ReasonNormal
		if r, ok := m.body["reason"].(int64); ok {
			reason = int(r)
		}
		if st := c.stream(sid); st != nil {
			st.finish(reason)
		}
	}
}

func (c *Conn) stream(id int64) *SendStream {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.streams[id]
}

func (c *Conn) handleOpen(m *message, sid int64) {
	_, hasSID := m.body["streamId"].(int64)
	req := &OpenRequest{
		Conn: c, StreamID: sid, reqID: m.id,
		Type: str(m.body["type"]), Target: str(m.body["target"]), Reason: str(m.body["reason"]),
	}
	if !hasSID || sid < 0 || req.Target != "controller" ||
		(req.Type != TypeRecording && req.Type != TypeSnapshot) {
		req.Reject(ReasonUnexpectedFailure)
		return
	}
	if c.srv.OnOpen == nil {
		req.Reject(ReasonUnsupported)
		return
	}
	c.srv.OnOpen(req)
}
