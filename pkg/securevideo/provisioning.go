package securevideo

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/abugeja/lintel/pkg/hapsrv"
)

// iOS 27 recording provisioning: a home hub hands the camera a client
// certificate, a Camera Key and a publishing point (an iCloud address) so the
// camera can upload its own clips. The hub then judges each fragment it pulls
// over HDS (Buffer Activity Command) and tells the camera which run of
// fragments to upload (Buffer Upload Command).
//
// Layouts follow HAP-NodeJS 2.4 (SecureVideoTypes.ts) and its HKSV3 protocol
// guide, which were verified against real hubs.

// Credentials is what a hub provisioned, persisted with the camera's state.
type Credentials struct {
	PrivateKeyPEM  string            `json:"private_key_pem,omitempty"`
	Certificate    []byte            `json:"certificate,omitempty"`
	CA             []byte            `json:"ca,omitempty"`
	Keys           map[string][]byte `json:"keys,omitempty"` // key number (decimal) -> 32-byte Camera Key
	CurrentKey     *uint64           `json:"current_key,omitempty"`
	PublishingURL  string            `json:"publishing_url,omitempty"`
	PublishingCAs  [][]byte          `json:"publishing_cas,omitempty"`
	EventSequence  uint64            `json:"event_sequence,omitempty"`
	SessionCounter uint64            `json:"session_counter,omitempty"` // CMAF session number; never reset
}

// Provisioned reports whether the camera holds everything an upload needs.
func (cr *Credentials) Provisioned() bool {
	return len(cr.Certificate) > 0 && cr.CurrentKey != nil && cr.PublishingURL != ""
}

// UploadCommand is a hub's Buffer Upload Command.
type UploadCommand struct {
	Session    uint64
	Command    uint8 // 1 Start, 2 StartAndStop, 3 Stop
	Start      uint64
	Stop       uint64
	StopAction uint8
}

// ActivityCommand is a hub's verdict on one fragment it pulled.
type ActivityCommand struct {
	Start    uint64 // NTP timestamp
	Duration uint64 // milliseconds
	Activity uint8  // 1 should record, 2 should not record
}

const (
	UploadStart        = 1
	UploadStartAndStop = 2
	UploadStop         = 3

	ActivityShouldRecord    = 1
	ActivityShouldNotRecord = 2
)

// NTPTime converts a 64-bit NTP timestamp to time.
func NTPTime(ts uint64) time.Time {
	const ntpToUnix = 2208988800
	secs := int64(ts>>32) - ntpToUnix
	frac := ts & 0xffffffff
	return time.Unix(secs, int64(frac*1e9>>32))
}

func decodeUploadCommand(b []byte) (UploadCommand, error) {
	r, err := readTLV(b)
	if err != nil {
		return UploadCommand{}, err
	}
	var c UploadCommand
	if c.Session, err = r.needUint(1, "session id"); err != nil {
		return c, err
	}
	cmd, err := r.needUint(2, "command")
	if err != nil {
		return c, err
	}
	c.Command = uint8(cmd)
	c.Start, _ = r.uint(3)
	c.Stop, _ = r.uint(4)
	if a, ok := r.uint(5); ok {
		c.StopAction = uint8(a)
	}
	return c, nil
}

func decodeActivityCommand(b []byte) (ActivityCommand, error) {
	r, err := readTLV(b)
	if err != nil {
		return ActivityCommand{}, err
	}
	var a ActivityCommand
	if a.Start, err = r.needUint(1, "start"); err != nil {
		return a, err
	}
	if a.Duration, err = r.needUint(2, "duration"); err != nil {
		return a, err
	}
	act, err := r.needUint(3, "activity")
	a.Activity = uint8(act)
	return a, err
}

func encodeU64Item(typ byte, v uint64) []byte {
	var w tlvWriter
	w.u64(typ, v)
	return w
}

func encodeCertificateStatus(needsUpdate bool) []byte {
	var w tlvWriter
	if needsUpdate {
		w.u8(1, 1)
	} else {
		w.u8(1, 0)
	}
	return w
}

// newSigningRequest answers a hub's Camera Client CSR write: a new P-256 key,
// a certificate request for it, and the nonce signed as raw r||s.
func newSigningRequest(nonce []byte, subject string) (keyPEM string, csr, sig []byte, err error) {
	if len(nonce) != 32 {
		return "", nil, nil, fmt.Errorf("securevideo: csr nonce is %d bytes, want 32", len(nonce))
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", nil, nil, err
	}
	csr, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:            pkix.Name{CommonName: subject},
		SignatureAlgorithm: x509.ECDSAWithSHA256,
	}, key)
	if err != nil {
		return "", nil, nil, err
	}
	h := sha256.Sum256(nonce)
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		return "", nil, nil, err
	}
	sig = make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", nil, nil, err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})), csr, sig, nil
}

// verifyNonceSignature checks a raw r||s signature (used by tests).
func verifyNonceSignature(pub *ecdsa.PublicKey, nonce, sig []byte) bool {
	if len(sig) != 64 {
		return false
	}
	h := sha256.Sum256(nonce)
	return ecdsa.Verify(pub, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

// provisioningServices builds Camera Buffer Management (8000), Camera Key
// Management (8050) and Camera Client Certificate Management (8080).
func (c *Controller) provisioningServices() []*hapsrv.Service {
	tlvWR := []string{hapsrv.PermRead, hapsrv.PermWrite, hapsrv.PermWriteResponse}

	// --- Buffer Management
	activity := ch("8017", hapsrv.FormatTLV8, []string{hapsrv.PermWrite}, nil)
	activity.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		a, err := decodeActivityCommand(v.([]byte))
		if err != nil {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		verdict := "should record"
		if a.Activity == ActivityShouldNotRecord {
			verdict = "should not record"
		}
		c.logf("securevideo: hub verdict for fragment at %s (%dms): %s",
			NTPTime(a.Start).Format("15:04:05.000"), a.Duration, verdict)
		if c.cfg.OnActivity != nil {
			c.cfg.OnActivity(a)
		}
		return nil, nil
	}
	upload := ch("8013", hapsrv.FormatTLV8, tlvWR, nil)
	upload.OnRead = func(*hapsrv.Session) (any, error) { return []byte{}, nil }
	upload.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		u, err := decodeUploadCommand(v.([]byte))
		if err != nil {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		c.mu.Lock()
		provisioned := c.st.Creds.Provisioned()
		c.mu.Unlock()
		c.logf("securevideo: hub upload command %d for session %d (start %s, stop %s, provisioned %v)",
			u.Command, u.Session, fmtNTP(u.Start), fmtNTP(u.Stop), provisioned)
		if c.cfg.OnUpload != nil {
			c.cfg.OnUpload(u)
		}
		// The Clip ID isn't used by hubs today; hand the session back.
		return encodeU64Item(1, u.Session), nil
	}
	events := ch("8014", hapsrv.FormatTLV8, tlvWR, nil)
	events.OnRead = func(*hapsrv.Session) (any, error) { return []byte{}, nil }
	events.OnWrite = func(*hapsrv.Session, any, bool) (any, error) { return []byte{}, nil }
	c.mu.Lock()
	seq := c.st.Creds.EventSequence & 0xffffffff
	c.mu.Unlock()
	eventSeq := ch("8015", hapsrv.FormatUint32, prev, seq)
	point := ch("8016", hapsrv.FormatTLV8, rw, nil)
	point.OnRead = func(*hapsrv.Session) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.st.Creds.PublishingURL == "" {
			return []byte{}, nil
		}
		var w tlvWriter
		w.str(1, c.st.Creds.PublishingURL)
		var cas [][]byte
		for _, ca := range c.st.Creds.PublishingCAs {
			var e tlvWriter
			e.bytes(1, ca)
			cas = append(cas, e)
		}
		w.list(2, cas)
		return []byte(w), nil
	}
	point.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		b := v.([]byte)
		url, cas := "", [][]byte(nil)
		if len(b) > 0 {
			r, err := readTLV(b)
			if err != nil {
				return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
			}
			u, err := r.need(1, "url")
			if err != nil {
				return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
			}
			url = string(u)
			for _, e := range r.all(2) {
				if er, err := readTLV(e); err == nil {
					if ca, ok := er.get(1); ok {
						cas = append(cas, ca)
					}
				}
			}
		}
		c.mu.Lock()
		c.st.Creds.PublishingURL, c.st.Creds.PublishingCAs = url, cas
		c.saveLocked()
		c.mu.Unlock()
		if url == "" {
			c.logf("securevideo: hub cleared the publishing point")
		} else {
			c.logf("securevideo: hub set the publishing point (%d CA certificates)", len(cas))
		}
		c.updateCertStatus()
		return nil, nil
	}
	buffer := &hapsrv.Service{Type: "8000", Chars: []*hapsrv.Characteristic{activity, upload, events, eventSeq, point}}

	// --- Key Management
	keyID := ch("8052", hapsrv.FormatTLV8, prev, nil)
	keyID.OnRead = func(*hapsrv.Session) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.st.Creds.CurrentKey == nil {
			return []byte{}, nil
		}
		return encodeU64Item(1, *c.st.Creds.CurrentKey), nil
	}
	key := ch("8051", hapsrv.FormatTLV8, []string{hapsrv.PermWrite, hapsrv.PermTimedWrite}, nil)
	key.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		b := v.([]byte)
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(b) == 0 {
			c.st.Creds.Keys, c.st.Creds.CurrentKey = nil, nil
			c.saveLocked()
			c.logf("securevideo: hub cleared the camera key")
			go c.updateCertStatus()
			return nil, nil
		}
		r, err := readTLV(b)
		if err != nil {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		k, err := r.need(1, "key")
		if err != nil {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		n, err := r.needUint(2, "key number")
		if err != nil {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		if c.st.Creds.Keys == nil {
			c.st.Creds.Keys = map[string][]byte{}
		}
		c.st.Creds.Keys[fmt.Sprint(n)] = append([]byte(nil), k...)
		c.st.Creds.CurrentKey = &n
		c.saveLocked()
		c.logf("securevideo: hub set camera key %d", n)
		go func() {
			keyID.Set(encodeU64Item(1, n), nil)
			c.updateCertStatus()
		}()
		return nil, nil
	}
	keys := &hapsrv.Service{Type: "8050", Chars: []*hapsrv.Characteristic{key, keyID}}

	// --- Client Certificate Management
	c.certStatus = ch("8083", hapsrv.FormatTLV8, prev, encodeCertificateStatus(!c.credsComplete()))
	csr := ch("8081", hapsrv.FormatTLV8, tlvWR, nil)
	csr.OnRead = func(*hapsrv.Session) (any, error) { return []byte{}, nil }
	csr.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		r, err := readTLV(v.([]byte))
		if err != nil {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		nonce, err := r.need(1, "nonce")
		if err != nil {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		keyPEM, req, sig, err := newSigningRequest(nonce, c.cfg.Sensor.UUID.String())
		if err != nil {
			c.logf("securevideo: certificate request: %v", err)
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		c.mu.Lock()
		c.st.Creds.PrivateKeyPEM = keyPEM
		c.saveLocked()
		c.mu.Unlock()
		c.logf("securevideo: hub asked for a certificate request; answered with a new P-256 key")
		var w tlvWriter
		w.bytes(1, req)
		w.bytes(2, sig)
		return []byte(w), nil
	}
	cert := ch("8082", hapsrv.FormatTLV8, []string{hapsrv.PermRead, hapsrv.PermWrite, hapsrv.PermTimedWrite}, nil)
	cert.OnRead = func(*hapsrv.Session) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.st.Creds.Certificate) == 0 {
			return []byte{}, nil
		}
		var w tlvWriter
		w.bytes(1, c.st.Creds.Certificate)
		if len(c.st.Creds.CA) > 0 {
			w.bytes(2, c.st.Creds.CA)
		}
		return []byte(w), nil
	}
	cert.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		b := v.([]byte)
		var crt, ca []byte
		if len(b) > 0 {
			r, err := readTLV(b)
			if err != nil {
				return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
			}
			if crt, err = r.need(1, "certificate"); err != nil {
				return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
			}
			ca, _ = r.get(2)
		}
		c.mu.Lock()
		c.st.Creds.Certificate, c.st.Creds.CA = crt, ca
		c.saveLocked()
		c.mu.Unlock()
		if len(crt) == 0 {
			c.logf("securevideo: hub cleared the client certificate")
		} else if x, err := x509.ParseCertificate(crt); err == nil {
			c.logf("securevideo: hub issued a client certificate, valid until %s", x.NotAfter.Format(time.DateOnly))
		} else {
			c.logf("securevideo: hub issued a client certificate (%d bytes)", len(crt))
		}
		c.updateCertStatus()
		return nil, nil
	}
	certs := &hapsrv.Service{Type: "8080", Chars: []*hapsrv.Characteristic{csr, cert, c.certStatus}}

	return []*hapsrv.Service{buffer, keys, certs}
}

func fmtNTP(ts uint64) string {
	if ts == 0 {
		return "-"
	}
	return NTPTime(ts).Format("15:04:05.000")
}

// credsComplete reports whether the camera holds a usable certificate, key
// and publishing point. Anything less raises Needs Update so the hub
// provisions the camera (again), as HAP-NodeJS does.
func (c *Controller) credsComplete() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.st.Creds.Provisioned() || c.st.Creds.PrivateKeyPEM == "" {
		return false
	}
	x, err := x509.ParseCertificate(c.st.Creds.Certificate)
	if err != nil {
		return false
	}
	return time.Until(x.NotAfter) > 7*24*time.Hour
}

func (c *Controller) updateCertStatus() {
	if c.certStatus != nil {
		c.certStatus.Set(encodeCertificateStatus(!c.credsComplete()), nil)
	}
}

// Credentials returns a copy of what the hub provisioned.
func (c *Controller) Credentials() Credentials {
	c.mu.Lock()
	defer c.mu.Unlock()
	cr := c.st.Creds
	cr.PublishingCAs = append([][]byte(nil), cr.PublishingCAs...)
	return cr
}

// NextUploadSession returns the next clip folder number. It rises for the
// life of the camera, through re-provisioning and re-pairing, as Apple asks.
func (c *Controller) NextUploadSession() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.st.Creds.SessionCounter++
	c.saveLocked()
	return c.st.Creds.SessionCounter, nil
}

// CameraKey returns the current Camera Key and its number.
func (c *Controller) CameraKey() (key []byte, number uint64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Creds.CurrentKey == nil {
		return nil, 0, errors.New("securevideo: no camera key")
	}
	n := *c.st.Creds.CurrentKey
	return c.st.Creds.Keys[fmt.Sprint(n)], n, nil
}
