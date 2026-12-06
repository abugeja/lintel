package securevideo

import (
	"crypto/rand"
	"fmt"

	"github.com/abugeja/lintel/pkg/hapsrv"
)

// WebRTC solicit-offer statuses and streaming statuses.
const (
	OfferSuccess      = 0
	OfferPrivacyMode  = 1
	OfferError        = 2
	WebRTCSuccess     = 0
	WebRTCUnknown     = 1
	WebRTCBusy        = 2
	WebRTCErrorStatus = 3
)

// Candidate is an ICE candidate exchanged outside the SDP.
type Candidate struct {
	Candidate  string
	SDPMid     string
	MLineIndex *uint16
}

// SFrameKey is a base key and its key id.
type SFrameKey struct {
	Key []byte
	KID uint64
}

// Offer is the accessory's answer to Solicit Offer.
type Offer struct {
	SDP        string
	Candidates []Candidate
	SFrame     *SFrameKey // nil when SFrame was not requested
}

// WebRTCDelegate serves remote viewing through Apple's relay.
type WebRTCDelegate interface {
	SolicitOffer(session UUID, sframe bool) (Offer, error)
	ProvideAnswer(session UUID, sdp string, candidates []Candidate) error
	Reoffer(session UUID, sdp string, sframe bool) (answer string, key *SFrameKey, err error)
	UpdateSession(session UUID, add []SFrameKey, remove []uint64) error
	End(session UUID) error
	// OnSessions is called with a function to report the active session count.
	OnSessions(report func(n int))
}

func encodeCandidate(c Candidate) []byte {
	var w tlvWriter
	w.str(1, c.Candidate)
	if c.SDPMid != "" {
		w.str(2, c.SDPMid)
	}
	if c.MLineIndex != nil {
		w.u16(3, *c.MLineIndex)
	}
	return w
}

func decodeCandidates(r *tlvReader, typ byte) []Candidate {
	var out []Candidate
	for _, b := range r.all(typ) {
		cr, err := readTLV(b)
		if err != nil {
			continue
		}
		var c Candidate
		if v, ok := cr.get(1); ok {
			c.Candidate = string(v)
		}
		if v, ok := cr.get(2); ok {
			c.SDPMid = string(v)
		}
		if v, ok := cr.uint(3); ok {
			x := uint16(v)
			c.MLineIndex = &x
		}
		if c.Candidate != "" {
			out = append(out, c)
		}
	}
	return out
}

func encodeSFrameKey(k SFrameKey) []byte {
	var w tlvWriter
	w.bytes(1, k.Key)
	w.u64(2, k.KID)
	return w
}

func decodeSFrameKey(b []byte) (SFrameKey, error) {
	r, err := readTLV(b)
	if err != nil {
		return SFrameKey{}, err
	}
	key, ok := r.get(1)
	kid, ok2 := r.uint(2)
	if !ok || !ok2 {
		return SFrameKey{}, fmt.Errorf("securevideo: bad sframe key")
	}
	return SFrameKey{Key: key, KID: kid}, nil
}

// sframeRequested reports whether to seal the session with SFrame. Hubs
// write an empty solicit (no Options) and still show only sealed video, and
// the response is the viewer's only way to learn the camera's key, so seal
// unless the Options explicitly turn SFrame off (HKSV3 protocol guide, "The
// Key That Goes Back With The Offer").
func sframeRequested(r *tlvReader, typ byte) bool {
	opts, ok := r.get(typ)
	if !ok {
		return true
	}
	or, err := readTLV(opts)
	if err != nil {
		return true
	}
	v, ok := or.uint(1)
	return !ok || v != 0
}

// webrtcChars builds the WebRTC Stream Management write handlers.
func (c *Controller) webrtcChars() []*hapsrv.Characteristic {
	d := c.cfg.WebRTC
	if d == nil {
		return []*hapsrv.Characteristic{
			c.webrtcUnavailable("8053", 4),
			c.webrtcUnavailable("8054", 2),
			c.webrtcUnavailable("8058", 3),
			c.webrtcUnavailable("805C", 2),
			c.webrtcUnavailable("8056", 2),
		}
	}
	mk := func(typ string, fn func(r *tlvReader) []byte) *hapsrv.Characteristic {
		x := ch(typ, hapsrv.FormatTLV8, rwwr, nil)
		x.OnRead = func(*hapsrv.Session) (any, error) { return []byte{}, nil }
		x.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
			r, err := readTLV(v.([]byte))
			if err != nil {
				return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
			}
			return fn(r), nil
		}
		return x
	}
	status := func(id *UUID, statusType byte, s uint8) []byte {
		var w tlvWriter
		if id != nil {
			w.bytes(1, id[:])
		}
		w.u8(statusType, s)
		return w
	}

	solicit := mk("8053", func(r *tlvReader) []byte {
		if !c.streamingAllowed() {
			return status(nil, 4, OfferPrivacyMode)
		}
		var id UUID
		_, _ = rand.Read(id[:])
		id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80 // random (v4) UUID
		offer, err := d.SolicitOffer(id, sframeRequested(r, 1))
		if err != nil {
			c.logf("webrtc: solicit offer: %v", err)
			return status(nil, 4, OfferError)
		}
		var w tlvWriter
		w.bytes(1, id[:])
		w.str(2, offer.SDP)
		var cands [][]byte
		for _, cd := range offer.Candidates {
			cands = append(cands, encodeCandidate(cd))
		}
		w.list(3, cands)
		w.u8(4, OfferSuccess)
		if offer.SFrame != nil {
			w.bytes(5, encodeSFrameKey(*offer.SFrame))
		}
		return w
	})
	answer := mk("8054", func(r *tlvReader) []byte {
		id, ok := r.uuid(1)
		sdp, ok2 := r.get(2)
		if !ok || !ok2 {
			return status(nil, 2, WebRTCErrorStatus)
		}
		if err := d.ProvideAnswer(id, string(sdp), decodeCandidates(r, 3)); err != nil {
			c.logf("webrtc: provide answer: %v", err)
			return status(&id, 2, WebRTCUnknown)
		}
		return status(&id, 2, WebRTCSuccess)
	})
	reoffer := mk("8058", func(r *tlvReader) []byte {
		id, ok := r.uuid(1)
		sdp, ok2 := r.get(2)
		if !ok || !ok2 {
			return status(nil, 3, WebRTCErrorStatus)
		}
		ans, key, err := d.Reoffer(id, string(sdp), sframeRequested(r, 3))
		if err != nil {
			c.logf("webrtc: reoffer: %v", err)
			return status(&id, 3, WebRTCUnknown)
		}
		var w tlvWriter
		w.bytes(1, id[:])
		w.str(2, ans)
		w.u8(3, WebRTCSuccess)
		if key != nil {
			w.bytes(4, encodeSFrameKey(*key))
		}
		return w
	})
	update := mk("805C", func(r *tlvReader) []byte {
		id, ok := r.uuid(1)
		if !ok {
			return status(nil, 2, WebRTCErrorStatus)
		}
		var add []SFrameKey
		for _, b := range r.all(2) {
			if k, err := decodeSFrameKey(b); err == nil {
				add = append(add, k)
			}
		}
		var remove []uint64
		for _, b := range r.all(3) {
			if kr, err := readTLV(b); err == nil {
				if v, ok := kr.uint(1); ok {
					remove = append(remove, v)
				}
			}
		}
		if err := d.UpdateSession(id, add, remove); err != nil {
			return status(&id, 2, WebRTCUnknown)
		}
		return status(&id, 2, WebRTCSuccess)
	})
	control := mk("8056", func(r *tlvReader) []byte {
		id, ok := r.uuid(1)
		if !ok {
			return status(nil, 2, WebRTCErrorStatus)
		}
		if cmd, _ := r.uint(2); cmd == 1 {
			if err := d.End(id); err != nil {
				return status(&id, 2, WebRTCUnknown)
			}
		}
		return status(&id, 2, WebRTCSuccess)
	})
	return []*hapsrv.Characteristic{solicit, answer, reoffer, update, control}
}
