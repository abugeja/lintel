package hapsrv

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/hap"
	"github.com/AlexxIT/go2rtc/pkg/mdns"
)

// Config configures a Server.
type Config struct {
	Name      string // shown in the Home app while pairing
	Model     string
	Category  string // hap.CategoryCamera ("17") or hap.CategoryDoorbell ("18")
	Pin       string // "123-45-678"
	StatePath string // where identity and pairings are kept
	Port      int    // 0 picks a free port
	Accessory *Accessory

	// Snapshot serves /resource image requests. Optional.
	Snapshot func(width, height int) ([]byte, error)
	// PendingTimeout is how long a new pairing may go unused before it is
	// dropped (default 3 minutes).
	PendingTimeout time.Duration
	// Debug logs every controller request and response (for first-contact
	// troubleshooting with a home hub).
	Debug bool
	// Logf receives diagnostic messages. Optional.
	Logf func(format string, args ...any)
}

// Server serves one HAP accessory.
type Server struct {
	cfg   Config
	store *store
	hap   *hap.Server
	acc   *Accessory

	mu       sync.Mutex
	sessions map[*Session]struct{}
	port     atomic.Int32

	mdnsMu   sync.Mutex
	mdnsOn   bool
	mdnsResp *mdns.Browser

	// Guessing the setup code: one pair-setup at a time, a growing delay
	// after backoffAfter failures, none at all after maxSetupFailures until
	// a restart or a pairing reset (HAP: at most 100 attempts).
	setupMu    sync.Mutex
	failMu     sync.Mutex
	setupFails int
	nextSetup  time.Time
}

const (
	maxSetupFailures = 100
	backoffAfter     = 10
	maxBackoff       = time.Minute
)

// New prepares a server. Call Serve to start it.
func New(cfg Config) (*Server, error) {
	if cfg.Accessory == nil {
		return nil, errors.New("hapsrv: no accessory")
	}
	pin, err := hap.SanitizePin(cfg.Pin)
	if err != nil {
		return nil, err
	}
	st, err := openStore(cfg.StatePath)
	if err != nil {
		return nil, err
	}
	if cfg.Category == "" {
		cfg.Category = hap.CategoryCamera
	}
	if cfg.PendingTimeout == 0 {
		cfg.PendingTimeout = 3 * time.Minute
	}
	if cfg.Accessory.AID == 0 {
		cfg.Accessory.AID = 1
	}
	cfg.Accessory.assignIIDs()

	s := &Server{cfg: cfg, store: st, acc: cfg.Accessory, sessions: map[*Session]struct{}{}}
	for _, svc := range s.acc.Services {
		for _, c := range svc.Chars {
			c.srv = s
		}
	}
	ident := st.snapshot()
	s.hap = &hap.Server{
		Pin:           pin,
		DeviceID:      ident.DeviceID,
		DevicePrivate: ident.PrivateKey,
		GetClientPublic: func(id string) []byte {
			if p, ok := st.pairing(id); ok {
				return p.Public
			}
			return nil
		},
	}
	return s, nil
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

// DeviceID returns the accessory's HAP device id.
func (s *Server) DeviceID() string { return s.store.snapshot().DeviceID }

// SetupURI returns the X-HM:// payload for the pairing QR code.
func (s *Server) SetupURI() string {
	st := s.store.snapshot()
	cat, _ := strconv.Atoi(s.cfg.Category)
	return setupURI(s.hap.Pin, st.SetupID, cat)
}

// Paired reports whether any controller is paired.
func (s *Server) Paired() bool { return s.store.paired() }

// Sessions returns the number of open controller sessions.
func (s *Server) Sessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// ResetPairing removes all pairings and drops every session.
func (s *Server) ResetPairing() error {
	if err := s.store.resetPairings(); err != nil {
		return err
	}
	s.failMu.Lock()
	s.setupFails, s.nextSetup = 0, time.Time{}
	s.failMu.Unlock()
	s.mu.Lock()
	for sess := range s.sessions {
		_ = sess.Close()
	}
	s.mu.Unlock()
	s.updateTXT()
	return nil
}

// PairingPending reports a pairing that the controller has not used yet.
func (s *Server) PairingPending() bool { return s.store.onlyPending() }

// setupAllowed reports whether a pair-setup may run now, or the TLV error to
// refuse it with and why.
func (s *Server) setupAllowed() (byte, string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	if s.setupFails >= maxSetupFailures {
		return tlvErrMaxTries, fmt.Sprintf("%d failed attempts; restart Lintel or reset pairing to allow more", s.setupFails)
	}
	if wait := time.Until(s.nextSetup); wait > 0 {
		return tlvErrBackoff, fmt.Sprintf("%d failed attempts; next allowed in %s", s.setupFails, wait.Round(time.Second))
	}
	return 0, ""
}

// setupFailed counts a failed pair-setup (most often a wrong setup code).
func (s *Server) setupFailed() {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	s.setupFails++
	if n := s.setupFails - backoffAfter; n >= 0 {
		d := time.Second << min(n, 6)
		s.nextSetup = time.Now().Add(min(d, maxBackoff))
	}
}

func (s *Server) dropPairings() {
	if err := s.ResetPairing(); err != nil {
		s.logf("reset pairing: %v", err)
	}
}

// expirePending drops pairing id if the controller has not used it within
// PendingTimeout, so a failed add in the Home app heals itself.
func (s *Server) expirePending(id string) {
	time.AfterFunc(s.cfg.PendingTimeout, func() {
		p, ok := s.store.pairing(id)
		if !ok || !p.Pending {
			return
		}
		s.logf("controller %s never finished adding the accessory; unpaired so it can be added again", id)
		if err := s.store.removePairing(id); err != nil {
			s.logf("remove pairing: %v", err)
			return
		}
		s.mu.Lock()
		for sess := range s.sessions {
			if sess.ClientID == id {
				_ = sess.Close()
			}
		}
		s.mu.Unlock()
		s.updateTXT()
	})
}

// Serve listens on Config.Port, advertises over mDNS and blocks until ctx ends.
func (s *Server) Serve(ctx context.Context) error {
	// Without a configured port, reuse the one from last time: home hubs
	// reconnect to the address they know long before mDNS tells them a
	// new one.
	port := s.cfg.Port
	if port == 0 {
		port = s.store.snapshot().Port
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil && port != 0 && s.cfg.Port == 0 {
		ln, err = net.Listen("tcp", ":0") // taken since: pick another
	}
	if err != nil {
		return err
	}
	s.port.Store(int32(ln.Addr().(*net.TCPAddr).Port))
	if err := s.store.setPort(s.Port()); err != nil {
		return err
	}

	db, _ := json.Marshal(map[string]any{"accessories": []jsonAccessory{s.acc.toJSON(nil)}})
	if _, err := s.store.syncConfigNumber(db); err != nil {
		return err
	}

	s.mdnsMu.Lock()
	s.mdnsOn = true
	s.mdnsMu.Unlock()
	s.updateTXT()

	hs := &http.Server{Handler: http.HandlerFunc(s.handlePlain), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = hs.Close()
		s.mdnsMu.Lock()
		s.mdnsOn = false
		if s.mdnsResp != nil {
			_ = s.mdnsResp.Close()
		}
		s.mdnsMu.Unlock()
		s.mu.Lock()
		for sess := range s.sessions {
			_ = sess.Close()
		}
		s.mu.Unlock()
	}()
	for _, p := range s.store.snapshot().Pairings {
		if p.Pending {
			s.expirePending(p.ID) // left over from before a restart
		}
	}
	s.logf("hap: listening on :%d as %s", s.Port(), s.DeviceID())
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Port is the TCP port in use once Serve has started.
func (s *Server) Port() int { return int(s.port.Load()) }

// updateTXT (re)starts the mDNS responder with the current TXT record.
// go2rtc's responder reads its entries without locking, so a changed record
// means a new responder rather than a mutated one.
func (s *Server) updateTXT() {
	s.mdnsMu.Lock()
	defer s.mdnsMu.Unlock()
	if !s.mdnsOn {
		return
	}
	st := s.store.snapshot()
	sf := hap.StatusNotPaired
	if len(st.Pairings) > 0 {
		sf = hap.StatusPaired
	}
	entry := &mdns.ServiceEntry{
		Name: s.cfg.Name,
		Port: uint16(s.Port()),
		Info: map[string]string{
			hap.TXTConfigNumber: strconv.Itoa(st.ConfigNumber),
			hap.TXTFeatureFlags: "0",
			hap.TXTDeviceID:     st.DeviceID,
			hap.TXTModel:        s.cfg.Model,
			hap.TXTProtoVersion: "1.1",
			hap.TXTStateNumber:  "1",
			hap.TXTStatusFlags:  sf,
			hap.TXTCategory:     s.cfg.Category,
			hap.TXTSetupHash:    hap.SetupHash(st.SetupID, st.DeviceID),
		},
	}
	if s.mdnsResp != nil {
		_ = s.mdnsResp.Close()
	}
	b := &mdns.Browser{Service: mdns.ServiceHAP}
	if err := b.ListenMulticastUDP(); err != nil {
		s.logf("mdns: %v", err)
		s.mdnsResp = nil
		return
	}
	s.mdnsResp = b
	entries := []*mdns.ServiceEntry{entry}
	go func() { _ = b.Serve(entries) }()
	// The per-interface sockets are bound to <ip>:5353, so unicast queries to
	// this host land on them rather than on the multicast receiver. go2rtc
	// never reads them: answer there too, or those queries go unanswered and
	// pile up in the socket buffers. Closing b closes these and ends the loops.
	for _, send := range b.Sends {
		u := &mdns.Browser{Service: b.Service, Nets: b.Nets, Sends: b.Sends, Recv: send}
		go func() { _ = u.Serve(entries) }()
	}
}

// handlePlain serves unencrypted requests: pairing, then the hand-off to an
// encrypted session.
func (s *Server) handlePlain(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/identify":
		if s.store.paired() {
			writeJSONStatus(w, http.StatusBadRequest, StatusInsufficientPrivs)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	case "/pair-setup", "/pair-verify":
	default:
		w.WriteHeader(470) // Connection Authorization Required
		return
	}

	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	r.Body = io.NopCloser(rw)

	if r.URL.Path == "/pair-setup" {
		refuse := func(code byte) {
			body := tlvEncode(tlvItem{tlvState, []byte{2}}, tlvItem{tlvError, []byte{code}})
			_ = hap.WriteResponse(rw.Writer, http.StatusOK, "application/pairing+tlv8", body)
		}
		// A pairing the controller never used means the last attempt
		// failed (for example iOS refused the accessory): a new pair-setup
		// may replace it, but only once it succeeds.
		replacing := s.store.onlyPending()
		if s.store.paired() && !replacing {
			// Only one admin may pair through setup; others are added by it.
			s.logf("pair-setup from %s refused: already paired (remove the camera in the Home app, or reset pairing, to add it again)", conn.RemoteAddr())
			refuse(tlvErrUnavailable)
			return
		}
		if !s.setupMu.TryLock() {
			s.logf("pair-setup from %s refused: another pairing is in progress", conn.RemoteAddr())
			refuse(tlvErrBusy)
			return
		}
		defer s.setupMu.Unlock()
		if code, why := s.setupAllowed(); code != 0 {
			s.logf("pair-setup from %s refused: %s", conn.RemoteAddr(), why)
			refuse(code)
			return
		}
		id, pub, err := s.hap.PairSetup(r, rw)
		if err != nil {
			s.setupFailed()
			s.logf("pair-setup from %s: %v", conn.RemoteAddr(), err)
			return
		}
		s.failMu.Lock()
		s.setupFails, s.nextSetup = 0, time.Time{}
		s.failMu.Unlock()
		if replacing && s.store.onlyPending() {
			s.logf("pair-setup from %s replaces an unfinished pairing", conn.RemoteAddr())
			s.dropPairings()
		}
		if err := s.store.addPairing(Pairing{ID: id, Public: pub, Admin: true, Pending: true}); err != nil {
			s.logf("store pairing: %v", err)
			return
		}
		s.logf("paired with controller %s; waiting for it to finish adding the accessory", id)
		s.updateTXT()
		s.expirePending(id)
		return
	}

	id, key, err := s.hap.PairVerify(r, rw)
	if err != nil {
		s.logf("pair-verify from %s: %v", conn.RemoteAddr(), err)
		return
	}
	p, _ := s.store.pairing(id)
	s.logf("session from %s (controller %s) opened", conn.RemoteAddr(), id)
	hc, err := hap.NewConn(conn, rw, key, false)
	if err != nil {
		s.logf("session: %v", err)
		return
	}
	sess := &Session{srv: s, conn: hc, ClientID: id, Admin: p.Admin}
	s.mu.Lock()
	s.sessions[sess] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.sessions, sess)
		s.mu.Unlock()
		for _, svc := range s.acc.Services {
			for _, c := range svc.Chars {
				c.subscribe(sess, false)
			}
		}
		sess.finish()
	}()

	err = s.serveSession(sess)
	if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		s.logf("session %s: %v", conn.RemoteAddr(), err)
	} else {
		s.logf("session %s closed", conn.RemoteAddr())
	}
}

func (s *Server) serveSession(sess *Session) error {
	rd := bufio.NewReaderSize(sess.conn, 16*1024)
	for {
		req, err := http.ReadRequest(rd)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return err
		}
		status, ctype, out := s.route(sess, req, body)
		// A controller that writes or manages pairings has accepted the
		// accessory; reading the database alone does not count.
		if status < 300 && (req.Method == http.MethodPut || req.Method == http.MethodPost) {
			if ok, _ := s.store.confirm(sess.ClientID); ok {
				s.logf("pairing with %s confirmed", sess.ClientID)
			}
		}
		if s.cfg.Debug {
			s.debugLog(sess, req, body, status, out)
		}
		if err := s.respond(sess, status, ctype, out); err != nil {
			return err
		}
	}
}

func (s *Server) respond(sess *Session, status int, ctype string, body []byte) error {
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", status, statusText(status))
	if len(body) > 0 {
		fmt.Fprintf(&b, "Content-Type: %s\r\n", ctype)
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n", len(body))
	return sess.writeRaw(append([]byte(b.String()), body...))
}

func statusText(code int) string {
	switch code {
	case 207:
		return "Multi-Status"
	case 470:
		return "Connection Authorization Required"
	}
	return http.StatusText(code)
}

const mimeHAP = "application/hap+json"

func (s *Server) route(sess *Session, req *http.Request, body []byte) (int, string, []byte) {
	switch req.URL.Path {
	case "/accessories":
		b, _ := json.Marshal(map[string]any{"accessories": []jsonAccessory{s.acc.toJSON(sess)}})
		return http.StatusOK, mimeHAP, b
	case "/characteristics":
		switch req.Method {
		case http.MethodGet:
			return s.getCharacteristics(sess, req)
		case http.MethodPut:
			return s.putCharacteristics(sess, body)
		}
	case "/prepare":
		var v struct {
			TTL uint64 `json:"ttl"`
			PID uint64 `json:"pid"`
		}
		if json.Unmarshal(body, &v) != nil {
			return jsonStatus(http.StatusBadRequest, StatusInvalidValue)
		}
		sess.prepare(v.PID, time.Duration(v.TTL)*time.Millisecond)
		return jsonStatus(http.StatusOK, StatusSuccess)
	case "/pairings":
		return s.pairings(sess, body)
	case "/resource":
		if s.cfg.Snapshot == nil {
			return http.StatusNotFound, "", nil
		}
		var v struct {
			Width  int `json:"image-width"`
			Height int `json:"image-height"`
		}
		_ = json.Unmarshal(body, &v)
		img, err := s.cfg.Snapshot(v.Width, v.Height)
		if err != nil {
			s.logf("snapshot: %v", err)
			return jsonStatus(http.StatusServiceUnavailable, StatusCommunicationFailure)
		}
		return http.StatusOK, "image/jpeg", img
	}
	return http.StatusNotFound, "", nil
}

func jsonStatus(code, hapStatus int) (int, string, []byte) {
	b, _ := json.Marshal(map[string]int{"status": hapStatus})
	return code, mimeHAP, b
}

func writeJSONStatus(w http.ResponseWriter, code, hapStatus int) {
	w.Header().Set("Content-Type", mimeHAP)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]int{"status": hapStatus})
}

func statusOf(err error) int {
	var se StatusError
	if errors.As(err, &se) {
		return int(se)
	}
	return StatusCommunicationFailure
}

// ------------------------------------------------------------ characteristics

func (s *Server) getCharacteristics(sess *Session, req *http.Request) (int, string, []byte) {
	q := req.URL.Query()
	withMeta, withPerms, withType, withEv := q.Get("meta") == "1", q.Get("perms") == "1", q.Get("type") == "1", q.Get("ev") == "1"

	var results []map[string]any
	failed := false
	for _, id := range strings.Split(q.Get("id"), ",") {
		a, i, ok := strings.Cut(id, ".")
		aid, err1 := strconv.ParseUint(a, 10, 64)
		iid, err2 := strconv.ParseUint(i, 10, 64)
		r := map[string]any{"aid": aid, "iid": iid}
		results = append(results, r)
		if !ok || err1 != nil || err2 != nil || aid != s.acc.AID {
			r["status"], failed = StatusNotFound, true
			continue
		}
		c := s.acc.find(iid)
		if c == nil {
			r["status"], failed = StatusNotFound, true
			continue
		}
		if !c.has(PermRead) {
			r["status"], failed = StatusWriteOnly, true
			continue
		}
		var v any
		if c.OnRead != nil {
			v, err1 = c.OnRead(sess)
		} else {
			v = c.Get()
		}
		if err1 != nil {
			r["status"], failed = statusOf(err1), true
			continue
		}
		wire, err := toWire(c.Format, v)
		if err != nil {
			r["status"], failed = StatusCommunicationFailure, true
			continue
		}
		r["value"] = wire
		r["status"] = StatusSuccess
		if withType {
			r["type"] = c.Type
		}
		if withPerms {
			r["perms"] = c.Perms
		}
		if withMeta {
			r["format"] = c.Format
		}
		if withEv {
			c.mu.Lock()
			_, on := c.subs[sess]
			c.mu.Unlock()
			r["ev"] = on
		}
	}
	code := http.StatusOK
	if failed {
		code = http.StatusMultiStatus
	} else {
		for _, r := range results {
			delete(r, "status") // 200 responses carry no per-item status
		}
	}
	b, _ := json.Marshal(map[string]any{"characteristics": results})
	return code, mimeHAP, b
}

type putItem struct {
	AID      uint64          `json:"aid"`
	IID      uint64          `json:"iid"`
	Value    json.RawMessage `json:"value"`
	Events   *bool           `json:"ev"`
	Response bool            `json:"r"`
}

func (s *Server) putCharacteristics(sess *Session, body []byte) (int, string, []byte) {
	var req struct {
		Chars []putItem `json:"characteristics"`
		PID   *uint64   `json:"pid"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return jsonStatus(http.StatusBadRequest, StatusInvalidValue)
	}
	timedOK := req.PID != nil && sess.consumeTimed(*req.PID)
	if req.PID != nil && !timedOK {
		// Expired or unknown timed write: reject every item.
		var out []map[string]any
		for _, it := range req.Chars {
			out = append(out, map[string]any{"aid": it.AID, "iid": it.IID, "status": StatusInvalidValue})
		}
		b, _ := json.Marshal(map[string]any{"characteristics": out})
		return http.StatusMultiStatus, mimeHAP, b
	}

	var out []map[string]any
	anyErr, anyResp := false, false
	for _, it := range req.Chars {
		r := map[string]any{"aid": it.AID, "iid": it.IID, "status": StatusSuccess}
		out = append(out, r)
		c := s.acc.find(it.IID)
		if it.AID != s.acc.AID || c == nil {
			r["status"], anyErr = StatusNotFound, true
			continue
		}
		if it.Events != nil {
			if !c.has(PermEvents) {
				r["status"], anyErr = StatusNotifyUnsupported, true
				continue
			}
			c.subscribe(sess, *it.Events)
		}
		if len(it.Value) == 0 {
			continue
		}
		if !c.has(PermWrite) {
			r["status"], anyErr = StatusReadOnly, true
			continue
		}
		if c.has(PermAdditionalAuth) && !sess.Admin {
			r["status"], anyErr = StatusInsufficientPrivs, true
			continue
		}
		var raw any
		if err := json.Unmarshal(it.Value, &raw); err != nil {
			r["status"], anyErr = StatusInvalidValue, true
			continue
		}
		v, err := fromWire(c.Format, raw)
		if err != nil {
			r["status"], anyErr = StatusInvalidValue, true
			continue
		}
		wantResp := it.Response && c.has(PermWriteResponse)
		if c.OnWrite == nil {
			c.Set(v, sess)
			continue
		}
		resp, err := c.OnWrite(sess, v, wantResp)
		if err != nil {
			r["status"], anyErr = statusOf(err), true
			continue
		}
		if wantResp {
			anyResp = true
			if wire, err := toWire(c.Format, resp); err == nil && wire != nil {
				r["value"] = wire
			}
		}
	}
	if !anyErr && !anyResp {
		return http.StatusNoContent, "", nil
	}
	b, _ := json.Marshal(map[string]any{"characteristics": out})
	return http.StatusMultiStatus, mimeHAP, b
}

// ------------------------------------------------------------------ pairings

func (s *Server) pairings(sess *Session, body []byte) (int, string, []byte) {
	const mime = "application/pairing+tlv8"
	fail := func(code byte) (int, string, []byte) {
		return http.StatusOK, mime, tlvEncode(tlvItem{tlvState, []byte{2}}, tlvItem{tlvError, []byte{code}})
	}
	if !sess.Admin {
		return fail(tlvErrAuthentication)
	}
	items, err := tlvDecode(body)
	if err != nil {
		return fail(tlvErrUnknown)
	}
	method, _ := tlvGet(items, tlvMethod)
	if len(method) != 1 {
		return fail(tlvErrUnknown)
	}
	ok := tlvEncode(tlvItem{tlvState, []byte{2}})

	switch method[0] {
	case hap.MethodAddPairing:
		id, _ := tlvGet(items, tlvIdentifier)
		pub, _ := tlvGet(items, tlvPublicKey)
		perm, _ := tlvGet(items, tlvPermissions)
		if len(id) == 0 || len(pub) != 32 {
			return fail(tlvErrUnknown)
		}
		if existing, found := s.store.pairing(string(id)); found && string(existing.Public) != string(pub) {
			return fail(tlvErrUnknown)
		}
		admin := len(perm) == 1 && perm[0] == hap.PermissionAdmin
		if err := s.store.addPairing(Pairing{ID: string(id), Public: pub, Admin: admin}); err != nil {
			return fail(tlvErrUnknown)
		}
		s.logf("added pairing %s (admin=%v)", id, admin)
		return http.StatusOK, mime, ok

	case hap.MethodDeletePairing:
		id, _ := tlvGet(items, tlvIdentifier)
		if err := s.store.removePairing(string(id)); err != nil {
			return fail(tlvErrUnknown)
		}
		s.logf("removed pairing %s", id)
		// Drop that controller's sessions after this response is written.
		go func() {
			time.Sleep(500 * time.Millisecond)
			s.mu.Lock()
			for other := range s.sessions {
				if other.ClientID == string(id) {
					_ = other.Close()
				}
			}
			s.mu.Unlock()
		}()
		s.updateTXT()
		return http.StatusOK, mime, ok

	case hap.MethodListPairings:
		list := []tlvItem{{tlvState, []byte{2}}}
		for i, p := range s.store.snapshot().Pairings {
			if i > 0 {
				list = append(list, tlvItem{tlvSeparator, nil})
			}
			perm := byte(hap.PermissionUser)
			if p.Admin {
				perm = hap.PermissionAdmin
			}
			list = append(list,
				tlvItem{tlvIdentifier, []byte(p.ID)},
				tlvItem{tlvPublicKey, p.Public},
				tlvItem{tlvPermissions, []byte{perm}},
			)
		}
		return http.StatusOK, mime, tlvEncode(list...)
	}
	return fail(tlvErrUnknown)
}

// debugLog prints a request and its response, naming characteristics by
// their type so the log reads "8053 write r=true -> 207". It never prints
// the contents of a value: TLV8 values carry SFrame, SRTP, data stream and
// camera keys, so they appear only as their tags and lengths.
func (s *Server) debugLog(sess *Session, req *http.Request, body []byte, status int, out []byte) {
	name := func(iid uint64) string {
		if c := s.acc.find(iid); c != nil {
			return fmt.Sprintf("%s(%d)", c.Type, iid)
		}
		return fmt.Sprintf("iid%d", iid)
	}
	who := sess.RemoteAddr().String()
	switch {
	case req.URL.Path == "/characteristics" && req.Method == http.MethodPut:
		var v struct {
			Chars []putItem `json:"characteristics"`
		}
		_ = json.Unmarshal(body, &v)
		for _, it := range v.Chars {
			what := "write"
			if len(it.Value) == 0 {
				what = "subscribe"
			}
			s.logf("hap %s: PUT %s %s ev=%v r=%v value=%s -> %d %s", who, name(it.IID), what,
				it.Events != nil && *it.Events, it.Response, redactValue(it.Value), status, redactBody(out))
		}
	case req.URL.Path == "/characteristics":
		var ids []string
		for _, id := range strings.Split(req.URL.Query().Get("id"), ",") {
			_, i, _ := strings.Cut(id, ".")
			n, _ := strconv.ParseUint(i, 10, 64)
			ids = append(ids, name(n))
		}
		s.logf("hap %s: GET %s %s -> %d %s", who, strings.Join(ids, ","), req.URL.RawQuery, status, redactBody(out))
	default:
		s.logf("hap %s: %s %s -> %d (%d bytes)", who, req.Method, req.URL.Path, status, len(out))
	}
}

// redactValue describes a characteristic value without its contents.
// Numbers, booleans and null are not secret and print as they are; a string
// prints as its TLV8 structure ("tlv[1:16 2:820]") or its length.
func redactValue(v json.RawMessage) string {
	v = json.RawMessage(strings.TrimSpace(string(v)))
	if len(v) == 0 {
		return "-"
	}
	var str string
	if err := json.Unmarshal(v, &str); err != nil {
		var n json.Number
		var b bool
		d := json.NewDecoder(strings.NewReader(string(v)))
		d.UseNumber()
		if string(v) == "null" || d.Decode(&n) == nil || json.Unmarshal(v, &b) == nil {
			return string(v)
		}
		return fmt.Sprintf("<%d bytes>", len(v))
	}
	raw, err := base64.StdEncoding.DecodeString(str)
	if err != nil || len(raw) == 0 {
		return fmt.Sprintf("<string, %d chars>", len(str))
	}
	items, err := tlvDecode(raw)
	if err != nil {
		return fmt.Sprintf("<%d bytes>", len(raw))
	}
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = fmt.Sprintf("%d:%d", it.typ, len(it.val))
	}
	return "tlv[" + strings.Join(parts, " ") + "]"
}

// redactBody describes a /characteristics response, values redacted.
func redactBody(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	var r struct {
		Chars []struct {
			IID    uint64          `json:"iid"`
			Value  json.RawMessage `json:"value"`
			Status *int            `json:"status"`
		} `json:"characteristics"`
	}
	if json.Unmarshal(b, &r) != nil {
		return fmt.Sprintf("<%d bytes>", len(b))
	}
	parts := make([]string, len(r.Chars))
	for i, c := range r.Chars {
		parts[i] = fmt.Sprintf("%d=%s", c.IID, redactValue(c.Value))
		if c.Status != nil && *c.Status != 0 {
			parts[i] += fmt.Sprintf("(status %d)", *c.Status)
		}
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
