package hapsrv

import "errors"

// Minimal HAP TLV8 helpers for the pairing endpoints. Values longer than 255
// bytes are split into consecutive fragments with the same type, as the
// spec requires; the decoder joins them back.

type tlvItem struct {
	typ byte
	val []byte
}

func tlvEncode(items ...tlvItem) []byte {
	var b []byte
	for _, it := range items {
		v := it.val
		if len(v) == 0 {
			b = append(b, it.typ, 0)
			continue
		}
		for len(v) > 0 {
			n := min(len(v), 255)
			b = append(b, it.typ, byte(n))
			b = append(b, v[:n]...)
			v = v[n:]
		}
	}
	return b
}

// tlvDecode returns the items in order, joining fragments.
func tlvDecode(b []byte) ([]tlvItem, error) {
	var out []tlvItem
	for len(b) > 0 {
		if len(b) < 2 {
			return nil, errors.New("hapsrv: truncated tlv")
		}
		typ, n := b[0], int(b[1])
		if len(b) < 2+n {
			return nil, errors.New("hapsrv: truncated tlv")
		}
		val := b[2 : 2+n]
		b = b[2+n:]
		if len(out) > 0 && out[len(out)-1].typ == typ && len(out[len(out)-1].val)%255 == 0 && len(out[len(out)-1].val) > 0 {
			// continuation fragment of the previous item
			out[len(out)-1].val = append(out[len(out)-1].val, val...)
			continue
		}
		out = append(out, tlvItem{typ: typ, val: append([]byte(nil), val...)})
	}
	return out, nil
}

func tlvGet(items []tlvItem, typ byte) ([]byte, bool) {
	for _, it := range items {
		if it.typ == typ {
			return it.val, true
		}
	}
	return nil, false
}

// Pairing TLV types and errors (HAP spec, section 5.15).
const (
	tlvMethod      = 0x00
	tlvIdentifier  = 0x01
	tlvPublicKey   = 0x03
	tlvState       = 0x06
	tlvError       = 0x07
	tlvPermissions = 0x0B
	tlvSeparator   = 0xFF

	tlvErrUnknown        = 0x01
	tlvErrAuthentication = 0x02
	tlvErrBackoff        = 0x03
	tlvErrMaxTries       = 0x05
	tlvErrUnavailable    = 0x06
	tlvErrBusy           = 0x07
)
