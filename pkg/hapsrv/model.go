// Package hapsrv is a HomeKit Accessory Protocol (HAP) accessory server.
//
// Pair-setup, pair-verify and session encryption come from go2rtc's pkg/hap.
// This package adds what the new Secure Video services need and go2rtc's
// built-in handler lacks: write-response (HTTP 207), timed writes (/prepare),
// per-connection event subscriptions and characteristic callbacks that see the
// calling session (whose shared key HDS needs).
package hapsrv

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Characteristic formats.
const (
	FormatBool   = "bool"
	FormatUint8  = "uint8"
	FormatUint16 = "uint16"
	FormatUint32 = "uint32"
	FormatUint64 = "uint64"
	FormatInt    = "int"
	FormatFloat  = "float"
	FormatString = "string"
	FormatTLV8   = "tlv8"
	FormatData   = "data"
)

// Characteristic permissions.
const (
	PermRead           = "pr"
	PermWrite          = "pw"
	PermEvents         = "ev"
	PermWriteResponse  = "wr"
	PermTimedWrite     = "tw"
	PermAdditionalAuth = "aa"
	PermHidden         = "hd"
)

// HAP status codes.
const (
	StatusSuccess              = 0
	StatusInsufficientPrivs    = -70401
	StatusCommunicationFailure = -70402
	StatusBusy                 = -70403
	StatusReadOnly             = -70404
	StatusWriteOnly            = -70405
	StatusNotifyUnsupported    = -70406
	StatusOutOfResource        = -70407
	StatusTimedOut             = -70408
	StatusNotFound             = -70409
	StatusInvalidValue         = -70410
	StatusInsufficientAuth     = -70411
)

// StatusError carries a HAP status code back from a callback.
type StatusError int

func (e StatusError) Error() string { return fmt.Sprintf("hap status %d", int(e)) }

// ReadFunc produces a value for a read by sess. It may return a StatusError.
type ReadFunc func(sess *Session) (any, error)

// WriteFunc handles a write by sess. v is already normalised to the
// characteristic's format: bool, uint64, int64, float64, string, or []byte for
// tlv8/data. If the controller asked for a write-response, the returned value
// is sent back; otherwise it is ignored.
type WriteFunc func(sess *Session, v any, wantResponse bool) (any, error)

// Characteristic is one HAP characteristic.
type Characteristic struct {
	Type   string // Apple short UUID in hex, e.g. "131" or "8011"
	Format string
	Perms  []string

	// Value is served for reads when OnRead is nil. For tlv8/data it holds the
	// raw bytes ([]byte); they are base64-encoded on the wire.
	Value any

	MinValue, MaxValue, MinStep any
	MaxLen                      int
	ValidValues                 []int

	OnRead  ReadFunc
	OnWrite WriteFunc

	iid uint64
	aid uint64
	srv *Server

	mu   sync.Mutex
	subs map[*Session]struct{}
}

// IID returns the instance id assigned when the accessory was added.
func (c *Characteristic) IID() uint64 { return c.iid }

func (c *Characteristic) has(perm string) bool {
	for _, p := range c.Perms {
		if p == perm {
			return true
		}
	}
	return false
}

// Set stores a new value and notifies subscribers (except skip, which may be nil).
func (c *Characteristic) Set(v any, skip *Session) {
	c.mu.Lock()
	c.Value = v
	subs := make([]*Session, 0, len(c.subs))
	for s := range c.subs {
		if s != skip {
			subs = append(subs, s)
		}
	}
	c.mu.Unlock()

	if len(subs) == 0 || !c.has(PermEvents) {
		return
	}
	wire, err := toWire(c.Format, v)
	if err != nil {
		return
	}
	for _, s := range subs {
		s.sendEvent(c.aid, c.iid, wire)
	}
}

// Get returns the stored value.
func (c *Characteristic) Get() any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Value
}

func (c *Characteristic) subscribe(s *Session, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if on {
		if c.subs == nil {
			c.subs = map[*Session]struct{}{}
		}
		c.subs[s] = struct{}{}
	} else {
		delete(c.subs, s)
	}
}

// Service is one HAP service.
type Service struct {
	Type            string
	Primary, Hidden bool
	Chars           []*Characteristic
	Linked          []*Service

	iid uint64
}

// IID returns the instance id assigned when the accessory was added.
func (s *Service) IID() uint64 { return s.iid }

// Char returns the first characteristic of the given type, or nil.
func (s *Service) Char(typ string) *Characteristic {
	for _, c := range s.Chars {
		if strings.EqualFold(c.Type, typ) {
			return c
		}
	}
	return nil
}

// Accessory is a HAP accessory. Lintel serves exactly one (AID 1).
type Accessory struct {
	AID      uint64
	Services []*Service
}

// assignIIDs numbers services and characteristics from 1, in order.
func (a *Accessory) assignIIDs() {
	var iid uint64
	for _, s := range a.Services {
		iid++
		s.iid = iid
		for _, c := range s.Chars {
			iid++
			c.iid = iid
			c.aid = a.AID
		}
	}
}

func (a *Accessory) find(iid uint64) *Characteristic {
	for _, s := range a.Services {
		for _, c := range s.Chars {
			if c.iid == iid {
				return c
			}
		}
	}
	return nil
}

// ------------------------------------------------------------- JSON shapes

type jsonChar struct {
	IID         uint64   `json:"iid"`
	Type        string   `json:"type"`
	Perms       []string `json:"perms"`
	Format      string   `json:"format"`
	Value       any      `json:"value,omitempty"`
	MinValue    any      `json:"minValue,omitempty"`
	MaxValue    any      `json:"maxValue,omitempty"`
	MinStep     any      `json:"minStep,omitempty"`
	MaxLen      int      `json:"maxLen,omitempty"`
	ValidValues []int    `json:"valid-values,omitempty"`
}

type jsonService struct {
	IID     uint64     `json:"iid"`
	Type    string     `json:"type"`
	Primary bool       `json:"primary,omitempty"`
	Hidden  bool       `json:"hidden,omitempty"`
	Linked  []uint64   `json:"linked,omitempty"`
	Chars   []jsonChar `json:"characteristics"`
}

type jsonAccessory struct {
	AID      uint64        `json:"aid"`
	Services []jsonService `json:"services"`
}

func (a *Accessory) toJSON(sess *Session) jsonAccessory {
	out := jsonAccessory{AID: a.AID}
	for _, s := range a.Services {
		js := jsonService{IID: s.iid, Type: s.Type, Primary: s.Primary, Hidden: s.Hidden}
		for _, l := range s.Linked {
			js.Linked = append(js.Linked, l.iid)
		}
		for _, c := range s.Chars {
			jc := jsonChar{
				IID: c.iid, Type: c.Type, Perms: c.Perms, Format: c.Format,
				MinValue: c.MinValue, MaxValue: c.MaxValue, MinStep: c.MinStep,
				MaxLen: c.MaxLen, ValidValues: c.ValidValues,
			}
			// Every readable characteristic must carry a value in /accessories:
			// iOS rejects the accessory ("out of compliance") otherwise.
			// Callback-backed TLV/data characteristics are control points whose
			// reads can have side effects (Setup Endpoints hands over a
			// response), so they are listed empty; other callbacks just report
			// state and are evaluated.
			if c.has(PermRead) {
				var v any
				switch {
				case c.OnRead == nil:
					v = c.Get()
				case c.Format == FormatTLV8 || c.Format == FormatData:
					v = []byte{}
				default:
					v, _ = c.OnRead(sess)
				}
				if w, err := toWire(c.Format, v); err == nil && w != nil {
					jc.Value = w
				} else {
					jc.Value = zeroValue(c.Format)
				}
			}
			js.Chars = append(js.Chars, jc)
		}
		out.Services = append(out.Services, js)
	}
	return out
}

// ------------------------------------------------------------- conversions

// toWire converts a Go value to its HAP JSON representation.
func toWire(format string, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch format {
	case FormatTLV8, FormatData:
		switch b := v.(type) {
		case []byte:
			return base64.StdEncoding.EncodeToString(b), nil
		case string:
			return b, nil // already base64
		}
		return nil, fmt.Errorf("hapsrv: %s value must be []byte, got %T", format, v)
	}
	return v, nil
}

var errBadValue = errors.New("hapsrv: invalid value")

// fromWire normalises a decoded JSON value to the characteristic's format.
func fromWire(format string, v any) (any, error) {
	switch format {
	case FormatBool:
		switch x := v.(type) {
		case bool:
			return x, nil
		case float64:
			return x != 0, nil
		}
	case FormatUint8, FormatUint16, FormatUint32, FormatUint64:
		if x, ok := v.(float64); ok && x >= 0 && x == float64(uint64(x)) {
			return uint64(x), nil
		}
		if x, ok := v.(bool); ok {
			if x {
				return uint64(1), nil
			}
			return uint64(0), nil
		}
	case FormatInt:
		if x, ok := v.(float64); ok && x == float64(int64(x)) {
			return int64(x), nil
		}
	case FormatFloat:
		if x, ok := v.(float64); ok {
			return x, nil
		}
	case FormatString:
		if x, ok := v.(string); ok {
			return x, nil
		}
	case FormatTLV8, FormatData:
		if x, ok := v.(string); ok {
			b, err := base64.StdEncoding.DecodeString(x)
			if err != nil {
				return nil, errBadValue
			}
			return b, nil
		}
	}
	return nil, errBadValue
}

// zeroValue is the empty value of a format, for readable characteristics
// that have nothing to report yet.
func zeroValue(format string) any {
	switch format {
	case FormatBool:
		return false
	case FormatString, FormatTLV8, FormatData:
		return ""
	default:
		return 0
	}
}
