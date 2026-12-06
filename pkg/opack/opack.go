// Package opack implements Apple's OPACK binary encoding as used by the
// HomeKit Data Stream (HDS).
//
// Apple does not document OPACK. This implementation follows the behaviour of
// HAP-NodeJS (src/lib/datastream/DataStreamParser.ts, Apache-2.0) and pyatv
// (pyatv/support/opack.py, MIT), which agree on every detail used here.
//
// Decoded values map to Go types as follows:
//
//	true/false        bool
//	null              nil
//	integers          int64
//	float32/float64   float64
//	date              Date (seconds since 2001-01-01, float64)
//	UUID              UUID
//	string            string
//	data              []byte
//	array             []any
//	dictionary        map[string]any
//
// The encoder never emits back-references. They are optional for writers, and
// skipping them keeps the output easy to reason about. The decoder fully
// supports them.
package opack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
)

// Tags of the OPACK wire format.
const (
	tagInvalid    = 0x00
	tagTrue       = 0x01
	tagFalse      = 0x02
	tagTerminator = 0x03
	tagNull       = 0x04
	tagUUID       = 0x05
	tagDate       = 0x06
	tagMinusOne   = 0x07
	tagIntStart   = 0x08 // 0..39 are encoded in the tag
	tagIntStop    = 0x2F
	tagInt8       = 0x30
	tagInt16      = 0x31
	tagInt32      = 0x32
	tagInt64      = 0x33
	tagFloat32    = 0x35
	tagFloat64    = 0x36
	tagStrStart   = 0x40 // length 0..32 encoded in the tag
	tagStrStop    = 0x60
	tagStr8       = 0x61
	tagStr16      = 0x62
	tagStr32      = 0x63
	tagStr64      = 0x64
	tagStrNul     = 0x6F
	tagDataStart  = 0x70 // length 0..32 encoded in the tag
	tagDataStop   = 0x90
	tagData8      = 0x91
	tagData16     = 0x92
	tagData32     = 0x93
	tagData64     = 0x94
	tagDataTerm   = 0x9F
	tagRefStart   = 0xA0 // back-reference to the n-th tracked value
	tagRefStop    = 0xCF
	tagArrStart   = 0xD0 // 0..14 elements encoded in the tag
	tagArrStop    = 0xDE
	tagArrTerm    = 0xDF
	tagDictStart  = 0xE0 // 0..14 entries encoded in the tag
	tagDictStop   = 0xEE
	tagDictTerm   = 0xEF

	maxDepth = 32
)

// Forced-width integers. A plain Go integer is written in the smallest form
// that holds it; wrap it to pin the width on the wire.
type (
	Int8    int8
	Int16   int16
	Int32   int32
	Int64   int64
	Float32 float32
)

// Date is a point in time as seconds since 2001-01-01 00:00:00 UTC.
type Date float64

// UUID is a 16-byte big-endian UUID.
type UUID [16]byte

// ErrTruncated is returned when the input ends in the middle of a value.
var ErrTruncated = errors.New("opack: truncated input")

// ---------------------------------------------------------------- decoding

type decoder struct {
	b       []byte
	i       int
	tracked []any
}

// Unmarshal decodes one OPACK value. Trailing bytes are an error.
func Unmarshal(b []byte) (any, error) {
	d := &decoder{b: b}
	v, err := d.value(0)
	if err != nil {
		return nil, err
	}
	if d.i != len(d.b) {
		return nil, fmt.Errorf("opack: %d trailing bytes", len(d.b)-d.i)
	}
	return v, nil
}

// terminator is the sentinel returned by next() for tagTerminator.
type terminator struct{}

func (d *decoder) need(n int) error {
	if n < 0 || d.i+n > len(d.b) {
		return ErrTruncated
	}
	return nil
}

func (d *decoder) track(v any) any {
	d.tracked = append(d.tracked, v)
	return v
}

func (d *decoder) value(depth int) (any, error) {
	v, err := d.next(depth)
	if err != nil {
		return nil, err
	}
	if _, ok := v.(terminator); ok {
		return nil, fmt.Errorf("opack: unexpected terminator at %d", d.i-1)
	}
	return v, nil
}

func (d *decoder) length(n int) (int, error) {
	if err := d.need(n); err != nil {
		return 0, err
	}
	var l uint64
	switch n {
	case 1:
		l = uint64(d.b[d.i])
	case 2:
		l = uint64(binary.LittleEndian.Uint16(d.b[d.i:]))
	case 4:
		l = uint64(binary.LittleEndian.Uint32(d.b[d.i:]))
	case 8:
		l = binary.LittleEndian.Uint64(d.b[d.i:])
	}
	d.i += n
	if l > uint64(len(d.b)) {
		return 0, ErrTruncated
	}
	return int(l), nil
}

func (d *decoder) bytes(n int) ([]byte, error) {
	if err := d.need(n); err != nil {
		return nil, err
	}
	v := make([]byte, n)
	copy(v, d.b[d.i:d.i+n])
	d.i += n
	return v, nil
}

func (d *decoder) str(n int) (any, error) {
	b, err := d.bytes(n)
	if err != nil {
		return nil, err
	}
	return d.track(string(b)), nil
}

func (d *decoder) data(n int) (any, error) {
	b, err := d.bytes(n)
	if err != nil {
		return nil, err
	}
	return d.track(b), nil
}

func (d *decoder) next(depth int) (any, error) {
	if err := d.need(1); err != nil {
		return nil, err
	}
	tag := d.b[d.i]
	d.i++

	if tag >= tagArrStart && tag <= tagDictTerm && depth >= maxDepth {
		return nil, fmt.Errorf("opack: nesting deeper than %d", maxDepth)
	}

	switch {
	case tag == tagInvalid:
		return nil, fmt.Errorf("opack: invalid tag 0x00 at %d", d.i-1)
	case tag == tagTrue:
		return true, nil
	case tag == tagFalse:
		return false, nil
	case tag == tagTerminator:
		return terminator{}, nil
	case tag == tagNull:
		return nil, nil
	case tag == tagUUID:
		b, err := d.bytes(16)
		if err != nil {
			return nil, err
		}
		var u UUID
		copy(u[:], b)
		return d.track(u), nil
	case tag == tagDate:
		if err := d.need(8); err != nil {
			return nil, err
		}
		v := math.Float64frombits(binary.LittleEndian.Uint64(d.b[d.i:]))
		d.i += 8
		return d.track(Date(v)), nil
	case tag == tagMinusOne:
		return int64(-1), nil
	case tag >= tagIntStart && tag <= tagIntStop:
		return int64(tag - tagIntStart), nil
	case tag == tagInt8:
		if err := d.need(1); err != nil {
			return nil, err
		}
		v := int64(int8(d.b[d.i]))
		d.i++
		return d.track(v), nil
	case tag == tagInt16:
		if err := d.need(2); err != nil {
			return nil, err
		}
		v := int64(int16(binary.LittleEndian.Uint16(d.b[d.i:])))
		d.i += 2
		return d.track(v), nil
	case tag == tagInt32:
		if err := d.need(4); err != nil {
			return nil, err
		}
		v := int64(int32(binary.LittleEndian.Uint32(d.b[d.i:])))
		d.i += 4
		return d.track(v), nil
	case tag == tagInt64:
		if err := d.need(8); err != nil {
			return nil, err
		}
		v := int64(binary.LittleEndian.Uint64(d.b[d.i:]))
		d.i += 8
		return d.track(v), nil
	case tag == tagFloat32:
		if err := d.need(4); err != nil {
			return nil, err
		}
		v := float64(math.Float32frombits(binary.LittleEndian.Uint32(d.b[d.i:])))
		d.i += 4
		return d.track(v), nil
	case tag == tagFloat64:
		if err := d.need(8); err != nil {
			return nil, err
		}
		v := math.Float64frombits(binary.LittleEndian.Uint64(d.b[d.i:]))
		d.i += 8
		return d.track(v), nil

	case tag >= tagStrStart && tag <= tagStrStop:
		n := int(tag - tagStrStart)
		if n == 0 {
			return "", nil // one-byte value: never tracked
		}
		return d.str(n)
	case tag >= tagStr8 && tag <= tagStr64:
		n, err := d.length(1 << (tag - tagStr8))
		if err != nil {
			return nil, err
		}
		return d.str(n)
	case tag == tagStrNul:
		end := d.i
		for end < len(d.b) && d.b[end] != 0 {
			end++
		}
		if end == len(d.b) {
			return nil, ErrTruncated
		}
		v := string(d.b[d.i:end])
		d.i = end + 1
		return d.track(v), nil

	case tag >= tagDataStart && tag <= tagDataStop:
		n := int(tag - tagDataStart)
		if n == 0 {
			return []byte{}, nil // one-byte value: never tracked
		}
		return d.data(n)
	case tag >= tagData8 && tag <= tagData64:
		n, err := d.length(1 << (tag - tagData8))
		if err != nil {
			return nil, err
		}
		return d.data(n)
	case tag == tagDataTerm:
		end := d.i
		for end < len(d.b) && d.b[end] != tagTerminator {
			end++
		}
		if end == len(d.b) {
			return nil, ErrTruncated
		}
		v := append([]byte(nil), d.b[d.i:end]...)
		d.i = end + 1
		return d.track(v), nil

	case tag >= tagRefStart && tag <= tagRefStop:
		idx := int(tag - tagRefStart)
		if idx >= len(d.tracked) {
			return nil, fmt.Errorf("opack: back-reference %d out of range (%d tracked)", idx, len(d.tracked))
		}
		return d.tracked[idx], nil

	case tag >= tagArrStart && tag <= tagArrStop:
		n := int(tag - tagArrStart)
		arr := make([]any, 0, n)
		for range n {
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		return arr, nil
	case tag == tagArrTerm:
		arr := []any{}
		for {
			v, err := d.next(depth + 1)
			if err != nil {
				return nil, err
			}
			if _, ok := v.(terminator); ok {
				return arr, nil
			}
			arr = append(arr, v)
		}

	case tag >= tagDictStart && tag <= tagDictStop:
		n := int(tag - tagDictStart)
		m := make(map[string]any, n)
		for range n {
			k, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			m[keyString(k)] = v
		}
		return m, nil
	case tag == tagDictTerm:
		m := map[string]any{}
		for {
			k, err := d.next(depth + 1)
			if err != nil {
				return nil, err
			}
			if _, ok := k.(terminator); ok {
				return m, nil
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			m[keyString(k)] = v
		}
	}
	return nil, fmt.Errorf("opack: unknown tag 0x%02x at %d", tag, d.i-1)
}

func keyString(k any) string {
	if s, ok := k.(string); ok {
		return s
	}
	return fmt.Sprint(k)
}

// ---------------------------------------------------------------- encoding

// Marshal encodes v. Dictionary keys are written in sorted order so the output
// is deterministic.
func Marshal(v any) ([]byte, error) {
	return appendValue(nil, v, 0)
}

func appendValue(b []byte, v any, depth int) ([]byte, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("opack: nesting deeper than %d", maxDepth)
	}
	switch v := v.(type) {
	case nil:
		return append(b, tagNull), nil
	case bool:
		if v {
			return append(b, tagTrue), nil
		}
		return append(b, tagFalse), nil

	case int:
		return appendInt(b, int64(v)), nil
	case int8:
		return appendInt(b, int64(v)), nil
	case int16:
		return appendInt(b, int64(v)), nil
	case int32:
		return appendInt(b, int64(v)), nil
	case int64:
		return appendInt(b, v), nil
	case uint8:
		return appendInt(b, int64(v)), nil
	case uint16:
		return appendInt(b, int64(v)), nil
	case uint32:
		return appendInt(b, int64(v)), nil
	case uint:
		if uint64(v) > math.MaxInt64 {
			return nil, fmt.Errorf("opack: %d overflows int64", v)
		}
		return appendInt(b, int64(v)), nil
	case uint64:
		if v > math.MaxInt64 {
			return nil, fmt.Errorf("opack: %d overflows int64", v)
		}
		return appendInt(b, int64(v)), nil

	case Int8:
		return append(b, tagInt8, byte(v)), nil
	case Int16:
		return binary.LittleEndian.AppendUint16(append(b, tagInt16), uint16(v)), nil
	case Int32:
		return binary.LittleEndian.AppendUint32(append(b, tagInt32), uint32(v)), nil
	case Int64:
		return binary.LittleEndian.AppendUint64(append(b, tagInt64), uint64(v)), nil
	case Float32:
		return binary.LittleEndian.AppendUint32(append(b, tagFloat32), math.Float32bits(float32(v))), nil
	case float32:
		return binary.LittleEndian.AppendUint64(append(b, tagFloat64), math.Float64bits(float64(v))), nil
	case float64:
		return binary.LittleEndian.AppendUint64(append(b, tagFloat64), math.Float64bits(v)), nil
	case Date:
		return binary.LittleEndian.AppendUint64(append(b, tagDate), math.Float64bits(float64(v))), nil
	case UUID:
		return append(append(b, tagUUID), v[:]...), nil

	case string:
		return appendSized(b, tagStrStart, tagStr8, []byte(v)), nil
	case []byte:
		return appendSized(b, tagDataStart, tagData8, v), nil

	case []any:
		var err error
		if len(v) <= 12 {
			b = append(b, byte(tagArrStart+len(v)))
		} else {
			b = append(b, tagArrTerm)
		}
		for _, e := range v {
			if b, err = appendValue(b, e, depth+1); err != nil {
				return nil, err
			}
		}
		if len(v) > 12 {
			b = append(b, tagTerminator)
		}
		return b, nil

	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) <= 14 {
			b = append(b, byte(tagDictStart+len(keys)))
		} else {
			b = append(b, tagDictTerm)
		}
		var err error
		for _, k := range keys {
			b = appendSized(b, tagStrStart, tagStr8, []byte(k))
			if b, err = appendValue(b, v[k], depth+1); err != nil {
				return nil, err
			}
		}
		if len(keys) > 14 {
			b = append(b, tagTerminator)
		}
		return b, nil
	}
	return nil, fmt.Errorf("opack: cannot encode %T", v)
}

func appendInt(b []byte, v int64) []byte {
	switch {
	case v == -1:
		return append(b, tagMinusOne)
	case v >= 0 && v <= 39:
		return append(b, byte(tagIntStart+v))
	case v >= math.MinInt8 && v <= math.MaxInt8:
		return append(b, tagInt8, byte(int8(v)))
	case v >= math.MinInt16 && v <= math.MaxInt16:
		return binary.LittleEndian.AppendUint16(append(b, tagInt16), uint16(int16(v)))
	case v >= math.MinInt32 && v <= math.MaxInt32:
		return binary.LittleEndian.AppendUint32(append(b, tagInt32), uint32(int32(v)))
	}
	return binary.LittleEndian.AppendUint64(append(b, tagInt64), uint64(v))
}

// appendSized writes a string or data value: short lengths live in the tag,
// longer ones use the smallest explicit little-endian length that fits.
func appendSized(b []byte, short, long byte, p []byte) []byte {
	n := len(p)
	switch {
	case n <= 32:
		b = append(b, short+byte(n))
	case n <= math.MaxUint8:
		b = append(b, long, byte(n))
	case n <= math.MaxUint16:
		b = binary.LittleEndian.AppendUint16(append(b, long+1), uint16(n))
	case uint64(n) <= math.MaxUint32:
		b = binary.LittleEndian.AppendUint32(append(b, long+2), uint32(n))
	default:
		b = binary.LittleEndian.AppendUint64(append(b, long+3), uint64(n))
	}
	return append(b, p...)
}
