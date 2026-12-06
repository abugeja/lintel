package securevideo

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// TLV8 as used by the camera services: little-endian integers, values longer
// than 255 bytes split into fragments of the same type, and list entries
// separated by an empty item of type 0 ("00 00").

type tlvWriter []byte

func (w *tlvWriter) bytes(typ byte, v []byte) {
	if v == nil {
		return
	}
	if len(v) == 0 {
		*w = append(*w, typ, 0)
		return
	}
	for len(v) > 0 {
		n := min(len(v), 255)
		*w = append(*w, typ, byte(n))
		*w = append(*w, v[:n]...)
		v = v[n:]
	}
}

func (w *tlvWriter) u8(typ byte, v uint8)   { w.bytes(typ, []byte{v}) }
func (w *tlvWriter) u16(typ byte, v uint16) { w.bytes(typ, binary.LittleEndian.AppendUint16(nil, v)) }
func (w *tlvWriter) u32(typ byte, v uint32) { w.bytes(typ, binary.LittleEndian.AppendUint32(nil, v)) }
func (w *tlvWriter) u64(typ byte, v uint64) { w.bytes(typ, binary.LittleEndian.AppendUint64(nil, v)) }
func (w *tlvWriter) str(typ byte, v string) { w.bytes(typ, []byte(v)) }
func (w *tlvWriter) bool(typ byte, v bool) {
	if v {
		w.u8(typ, 1)
	} else {
		w.u8(typ, 0)
	}
}

// list writes each entry with the same type, separated by "00 00".
func (w *tlvWriter) list(typ byte, entries [][]byte) {
	for i, e := range entries {
		if i > 0 {
			*w = append(*w, 0, 0)
		}
		w.bytes(typ, e)
	}
}

type tlvEntry struct {
	typ byte
	val []byte
}

// tlvReader indexes a TLV8 buffer, joining fragments and splitting lists.
type tlvReader struct {
	entries []tlvEntry
}

var errTruncated = errors.New("securevideo: truncated tlv")

func readTLV(b []byte) (*tlvReader, error) {
	r := &tlvReader{}
	afterDelimiter := false
	lastLen := -1
	for i := 0; i < len(b); {
		if i+2 > len(b) {
			return nil, errTruncated
		}
		typ, n := b[i], int(b[i+1])
		if i+2+n > len(b) {
			return nil, errTruncated
		}
		val := b[i+2 : i+2+n]
		i += 2 + n
		if typ == 0 && n == 0 {
			afterDelimiter = true
			lastLen = -1
			continue
		}
		if len(r.entries) > 0 && !afterDelimiter && lastLen == 255 && r.entries[len(r.entries)-1].typ == typ {
			last := &r.entries[len(r.entries)-1]
			last.val = append(last.val, val...)
			lastLen = n
			continue
		}
		r.entries = append(r.entries, tlvEntry{typ: typ, val: append([]byte(nil), val...)})
		lastLen = n
		afterDelimiter = false
	}
	return r, nil
}

func (r *tlvReader) get(typ byte) ([]byte, bool) {
	for _, e := range r.entries {
		if e.typ == typ {
			return e.val, true
		}
	}
	return nil, false
}

func (r *tlvReader) all(typ byte) [][]byte {
	var out [][]byte
	for _, e := range r.entries {
		if e.typ == typ {
			out = append(out, e.val)
		}
	}
	return out
}

// uint reads a little-endian unsigned integer of any width up to 8 bytes.
func (r *tlvReader) uint(typ byte) (uint64, bool) {
	v, ok := r.get(typ)
	if !ok || len(v) == 0 || len(v) > 8 {
		return 0, false
	}
	var out uint64
	for i := len(v) - 1; i >= 0; i-- {
		out = out<<8 | uint64(v[i])
	}
	return out, true
}

func (r *tlvReader) need(typ byte, name string) ([]byte, error) {
	v, ok := r.get(typ)
	if !ok {
		return nil, fmt.Errorf("securevideo: missing %s", name)
	}
	return v, nil
}

func (r *tlvReader) needUint(typ byte, name string) (uint64, error) {
	v, ok := r.uint(typ)
	if !ok {
		return 0, fmt.Errorf("securevideo: missing %s", name)
	}
	return v, nil
}

func (r *tlvReader) uuid(typ byte) (UUID, bool) {
	v, ok := r.get(typ)
	if !ok || len(v) != 16 {
		return UUID{}, false
	}
	var u UUID
	copy(u[:], v)
	return u, true
}
