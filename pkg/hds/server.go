// Package hds implements the accessory side of the HomeKit Data Stream (HDS):
// the DataStreamManagement service, the TCP listener, the control/hello
// handshake and the dataSend protocol used to deliver Secure Video recordings.
//
// Frame encryption comes from go2rtc's pkg/hap/hds. The message layer follows
// HAP-NodeJS (src/lib/datastream, Apache-2.0) and the community
// secure-video-specification (https://github.com/Supereg/secure-video-specification).
package hds

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/hap/chacha20poly1305"
	gohds "github.com/AlexxIT/go2rtc/pkg/hap/hds"
	"github.com/AlexxIT/go2rtc/pkg/hap/hkdf"

	"github.com/abugeja/lintel/pkg/hapsrv"
)

// HAP types for the DataStreamManagement service.
const (
	TypeDataStreamManagement         = "129"
	TypeSupportedDataStreamTransport = "130"
	TypeSetupDataStreamTransport     = "131"
	TypeVersion                      = "37"
	prepareTimeout                   = 10 * time.Second
	helloTimeout                     = 10 * time.Second
	maxFrame                         = 0xFFFFF // 1 MiB - 1, the HDS payload limit
)

// OpenHandler receives every valid dataSend/open request for a recording. It
// must answer it with req.Accept() or req.Reject(reason), promptly.
type OpenHandler func(req *OpenRequest)

// Owner is the HAP session an HDS connection belongs to.
type Owner interface {
	SharedKey() []byte
	OnClose(func()) (cancel func())
}

// Server listens for HDS connections prepared through SetupDataStreamTransport.
type Server struct {
	// OnOpen is called for every dataSend/open request.
	OnOpen OpenHandler
	// Logf receives diagnostics. Optional.
	Logf func(format string, args ...any)

	ln       net.Listener
	mu       sync.Mutex
	prepared []*prepared
	lastResp []byte

	service *hapsrv.Service
	setup   *hapsrv.Characteristic
}

type prepared struct {
	owner     Owner
	sharedKey []byte
	salt      []byte // controller salt + accessory salt
	readKey   []byte // controller -> accessory
	deadline  time.Time
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// Service returns the DataStreamManagement HAP service. Build it once and add
// it to the accessory before the HAP server starts.
func (s *Server) Service() *hapsrv.Service {
	if s.service != nil {
		return s.service
	}
	// TransferTransportConfiguration { TransportType: HDS over TCP (0) }
	supported := tlv(1, tlv(1, []byte{0}))
	s.setup = &hapsrv.Characteristic{
		Type: TypeSetupDataStreamTransport, Format: hapsrv.FormatTLV8,
		Perms:   []string{hapsrv.PermRead, hapsrv.PermWrite, hapsrv.PermWriteResponse},
		OnRead:  func(*hapsrv.Session) (any, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.lastResp, nil },
		OnWrite: s.handleSetup,
	}
	s.service = &hapsrv.Service{
		Type: TypeDataStreamManagement,
		Chars: []*hapsrv.Characteristic{
			{Type: TypeSupportedDataStreamTransport, Format: hapsrv.FormatTLV8, Perms: []string{hapsrv.PermRead}, Value: supported},
			s.setup,
			{Type: TypeVersion, Format: hapsrv.FormatString, Perms: []string{hapsrv.PermRead}, Value: "1.0"},
		},
	}
	return s.service
}

// Listen opens the TCP listener (on any free port) and serves until ctx ends.
func (s *Server) Listen(ctx context.Context) error {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	go func() { <-ctx.Done(); _ = ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.accept(c)
	}
}

// Port is the TCP port controllers connect to (0 before Listen).
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return 0
	}
	return s.ln.Addr().(*net.TCPAddr).Port
}

// handleSetup answers SetupDataStreamTransport: it derives the session keys
// and tells the controller where to connect.
func (s *Server) handleSetup(sess *hapsrv.Session, v any, _ bool) (any, error) {
	return s.prepare(sess, v.([]byte))
}

func (s *Server) prepare(owner Owner, write []byte) ([]byte, error) {
	req := parseTLV(write)
	cmd, transport, salt := req[1], req[2], req[3]
	if len(cmd) != 1 || cmd[0] != 0 || len(transport) != 1 || transport[0] != 0 || len(salt) != 32 {
		return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
	}
	port := s.Port()
	if port == 0 {
		return nil, hapsrv.StatusError(hapsrv.StatusCommunicationFailure)
	}
	accSalt := make([]byte, 32)
	_, _ = rand.Read(accSalt)
	full := append(append([]byte(nil), salt...), accSalt...)
	readKey, err := hkdf.Sha512(owner.SharedKey(), string(full), "HDS-Write-Encryption-Key")
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	now := time.Now()
	kept := s.prepared[:0]
	for _, p := range s.prepared {
		if now.Before(p.deadline) {
			kept = append(kept, p)
		}
	}
	s.prepared = append(kept, &prepared{
		owner: owner, sharedKey: owner.SharedKey(), salt: full, readKey: readKey,
		deadline: now.Add(prepareTimeout),
	})
	portLE := binary.LittleEndian.AppendUint16(nil, uint16(port))
	resp := append(tlv(1, []byte{0}), tlv(2, tlv(1, portLE))...)
	s.lastResp = resp // reads never see the salt
	s.mu.Unlock()

	return append(append([]byte(nil), resp...), tlv(3, accSalt)...), nil
}

// accept identifies an incoming connection by trial-decrypting its first frame
// with each prepared session's key, as HAP-NodeJS does.
func (s *Server) accept(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(helloTimeout))
	head := make([]byte, 4)
	if _, err := io.ReadFull(c, head); err != nil {
		_ = c.Close()
		return
	}
	n := int(binary.BigEndian.Uint32(head) & 0xFFFFFF)
	if head[0] != 1 || n > maxFrame {
		_ = c.Close()
		return
	}
	body := make([]byte, n+16)
	if _, err := io.ReadFull(c, body); err != nil {
		_ = c.Close()
		return
	}

	var match *prepared
	nonce := make([]byte, 8) // go2rtc pads the 8-byte HAP nonce to 12
	s.mu.Lock()
	for i, p := range s.prepared {
		if time.Now().After(p.deadline) {
			continue
		}
		if _, err := chacha20poly1305.DecryptAndVerify(p.readKey, nil, nonce, body, head); err == nil {
			match = p
			s.prepared = append(s.prepared[:i], s.prepared[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	if match == nil {
		s.logf("hds: unidentified connection from %s", c.RemoteAddr())
		_ = c.Close()
		return
	}

	// Hand go2rtc's codec a conn that replays the frame we already consumed.
	replay := &prefixConn{Conn: c, r: io.MultiReader(bytes.NewReader(append(head, body...)), c)}
	gc, err := gohds.NewConn(replay, match.sharedKey, string(match.salt), false)
	if err != nil {
		_ = c.Close()
		return
	}
	conn := newConn(s, gc, match.owner)
	conn.run()
}

type prefixConn struct {
	net.Conn
	r io.Reader
}

func (p *prefixConn) Read(b []byte) (int, error) { return p.r.Read(b) }

// ------------------------------------------------------------------ TLV8

func tlv(typ byte, v []byte) []byte {
	return append([]byte{typ, byte(len(v))}, v...)
}

func parseTLV(b []byte) map[byte][]byte {
	out := map[byte][]byte{}
	for len(b) >= 2 {
		t, n := b[0], int(b[1])
		if len(b) < 2+n {
			break
		}
		out[t] = append(out[t], b[2:2+n]...)
		b = b[2+n:]
	}
	return out
}

// ErrClosed is returned when writing to a closed connection or stream.
var ErrClosed = errors.New("hds: closed")

func errorf(format string, args ...any) error { return fmt.Errorf("hds: "+format, args...) }
