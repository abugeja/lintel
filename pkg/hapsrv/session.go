package hapsrv

import (
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/hap"
)

// Session is one verified, encrypted controller connection.
type Session struct {
	srv      *Server
	conn     *hap.Conn
	ClientID string
	Admin    bool

	wmu sync.Mutex // serialises responses and events on the wire

	mu      sync.Mutex
	timed   map[uint64]time.Time // /prepare pid -> deadline
	data    map[string]any
	onClose map[int]func()
	nextFn  int
	closed  bool
}

// SharedKey is the pair-verify session secret. HDS derives its keys from it.
func (s *Session) SharedKey() []byte { return s.conn.SharedKey }

// RemoteAddr is the controller's address.
func (s *Session) RemoteAddr() net.Addr { return s.conn.RemoteAddr() }

// LocalAddr is the address the controller connected to (useful to pick the
// interface for RTP/HDS listeners).
func (s *Session) LocalAddr() net.Addr { return s.conn.LocalAddr() }

// Put stores per-session data for callbacks (e.g. pending write-responses).
func (s *Session) Put(key string, v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string]any{}
	}
	s.data[key] = v
}

// Take returns and removes per-session data.
func (s *Session) Take(key string) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	delete(s.data, key)
	return v, ok
}

// OnClose registers fn to run when the session ends. Call the returned
// function once fn is no longer needed (whatever it closes ended first), so
// a long-lived session does not keep it, and what it refers to, alive.
func (s *Session) OnClose(fn func()) (cancel func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		go fn()
		return func() {}
	}
	if s.onClose == nil {
		s.onClose = map[int]func(){}
	}
	id := s.nextFn
	s.nextFn++
	s.onClose[id] = fn
	return func() {
		s.mu.Lock()
		delete(s.onClose, id)
		s.mu.Unlock()
	}
}

// closers reports how many OnClose functions are registered (tests).
func (s *Session) closers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.onClose)
}

// Close ends the session.
func (s *Session) Close() error { return s.conn.Close() }

func (s *Session) finish() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	fns := s.onClose
	s.onClose = nil
	s.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

func (s *Session) prepare(pid uint64, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timed == nil {
		s.timed = map[uint64]time.Time{}
	}
	s.timed[pid] = time.Now().Add(ttl)
}

// consumeTimed reports whether pid was prepared and has not expired.
func (s *Session) consumeTimed(pid uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	deadline, ok := s.timed[pid]
	delete(s.timed, pid)
	return ok && time.Now().Before(deadline)
}

func (s *Session) writeRaw(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.conn.Write(b)
	return err
}

func (s *Session) sendEvent(aid, iid uint64, value any) {
	body, err := json.Marshal(map[string]any{
		"characteristics": []map[string]any{{"aid": aid, "iid": iid, "value": value}},
	})
	if err != nil {
		return
	}
	msg := fmt.Sprintf("EVENT/1.0 200 OK\r\nContent-Type: application/hap+json\r\nContent-Length: %d\r\n\r\n", len(body))
	if err := s.writeRaw(append([]byte(msg), body...)); err != nil {
		s.srv.logf("event to %s failed: %v", s.RemoteAddr(), err)
	}
}
