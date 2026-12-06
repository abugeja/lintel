package fmp4

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"strings"
	"time"
)

// FragmentInfo is what an uploader needs to know about a fragment.
type FragmentInfo struct {
	NTP      uint64        // prft: wall-clock time of the first sample
	Duration time.Duration // sum of the trun sample durations
}

var errNoBox = errors.New("fmp4: box not found")

// walk calls fn for each box in b (one level).
func walk(b []byte, fn func(typ string, body []byte) error) error {
	for len(b) >= 8 {
		size := int(binary.BigEndian.Uint32(b))
		typ := string(b[4:8])
		hdr := 8
		if size == 1 {
			if len(b) < 16 {
				return errors.New("fmp4: truncated box")
			}
			size, hdr = int(binary.BigEndian.Uint64(b[8:])), 16
		}
		if size < hdr || size > len(b) {
			return fmt.Errorf("fmp4: bad %q box size %d", typ, size)
		}
		if err := fn(typ, b[hdr:size]); err != nil {
			return err
		}
		b = b[size:]
	}
	return nil
}

// findBox returns the body of the first box of type typ at path (e.g.
// "moov","trak").
func findBox(b []byte, path ...string) ([]byte, error) {
	for _, want := range path {
		var next []byte
		err := walk(b, func(typ string, body []byte) error {
			if typ == want && next == nil {
				next = body
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, errNoBox
		}
		b = next
	}
	return b, nil
}

// Inspect reads a fragment written by Fragment (or any prft+moof+mdat with
// per-sample durations in trun), with the track timescale.
func Inspect(frag []byte, timescale uint32) (FragmentInfo, error) {
	var info FragmentInfo
	prft, err := findBox(frag, "prft")
	if err != nil {
		return info, err
	}
	if len(prft) < 16 {
		return info, errors.New("fmp4: short prft")
	}
	info.NTP = binary.BigEndian.Uint64(prft[8:])
	trun, err := findBox(frag, "moof", "traf", "trun")
	if err != nil {
		return info, err
	}
	if len(trun) < 8 {
		return info, errors.New("fmp4: short trun")
	}
	flags := binary.BigEndian.Uint32(trun) & 0xFFFFFF
	n := int(binary.BigEndian.Uint32(trun[4:]))
	off := 8
	if flags&0x1 != 0 {
		off += 4
	}
	if flags&0x4 != 0 {
		off += 4
	}
	if flags&0x100 == 0 {
		return info, errors.New("fmp4: trun has no sample durations")
	}
	per := 0
	for _, f := range []uint32{0x100, 0x200, 0x400, 0x800} {
		if flags&f != 0 {
			per += 4
		}
	}
	var total uint64
	for i := 0; i < n; i++ {
		p := off + i*per
		if p+4 > len(trun) {
			return info, errors.New("fmp4: short trun")
		}
		total += uint64(binary.BigEndian.Uint32(trun[p:]))
	}
	info.Duration = time.Duration(total * uint64(time.Second) / uint64(timescale))
	return info, nil
}

// NTPToTime converts a 64-bit NTP timestamp to time.
func NTPToTime(ts uint64) time.Time {
	const epochOffset = 2208988800
	sec := int64(ts>>32) - epochOffset
	return time.Unix(sec, int64(((ts&0xFFFFFFFF)*1_000_000_000+1<<31)>>32)).UTC()
}

// TimeToNTP converts time to a 64-bit NTP timestamp.
func TimeToNTP(t time.Time) uint64 { return ntp(t) }

// CodecString returns the RFC 6381 codecs value ("hvc1.1.6.L153.B0") for
// an init segment's hvcC (ISO/IEC 14496-15 annex E).
func CodecString(init []byte) (string, error) {
	hvcc, err := findBox(init, "moov", "trak", "mdia", "minf", "stbl", "stsd")
	if err != nil {
		return "", err
	}
	// stsd: version/flags(4), entry count(4), then the hvc1 sample entry:
	// size(4) type(4) and 78 bytes of visual sample entry before its boxes.
	if len(hvcc) < 8+8+78 {
		return "", errors.New("fmp4: short stsd")
	}
	entry := hvcc[8:]
	if string(entry[4:8]) != "hvc1" && string(entry[4:8]) != "hev1" {
		return "", fmt.Errorf("fmp4: sample entry %q is not HEVC", entry[4:8])
	}
	cfg, err := findBox(entry[8+78:], "hvcC")
	if err != nil {
		return "", err
	}
	if len(cfg) < 13 {
		return "", errors.New("fmp4: short hvcC")
	}
	space := cfg[1] >> 6
	tier := cfg[1] >> 5 & 1
	idc := cfg[1] & 0x1F
	compat := bits.Reverse32(binary.BigEndian.Uint32(cfg[2:6]))
	constraints := cfg[6:12]
	level := cfg[12]

	var sb strings.Builder
	sb.WriteString(string(entry[4:8]))
	sb.WriteByte('.')
	if space > 0 {
		sb.WriteByte("ABC"[space-1])
	}
	fmt.Fprintf(&sb, "%d.%X.", idc, compat)
	if tier == 1 {
		sb.WriteByte('H')
	} else {
		sb.WriteByte('L')
	}
	fmt.Fprintf(&sb, "%d", level)
	last := len(constraints)
	for last > 0 && constraints[last-1] == 0 {
		last--
	}
	for _, c := range constraints[:last] {
		fmt.Fprintf(&sb, ".%X", c)
	}
	return sb.String(), nil
}
