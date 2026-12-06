// Package fmp4 writes fragmented MP4 for HEVC video the way an iOS/tvOS 27
// home hub accepts it for Secure Video:
//
//   - the sample entry is "hvc1" (with "hev1" the hub aborts after the third
//     fragment), so parameter sets live only in hvcC and are stripped from
//     the samples;
//   - every moof is preceded by a "prft" box carrying the fragment's wall-clock
//     start (homed crashes reading the fragment date without it);
//   - each fragment starts on a keyframe.
//
// Field notes: HAP-NodeJS #1132 and camera.ui's HomeKit plugin.
package fmp4

import (
	"encoding/binary"
	"errors"
	"time"
)

// Timescale of the video track (RTP clock).
const Timescale = 90000

// Track describes the HEVC video track.
type Track struct {
	Width, Height uint16
	VPS, SPS, PPS []byte // NAL units without start codes
}

// Sample is one access unit.
type Sample struct {
	// AVCC holds the NAL units, each prefixed with a 4-byte big-endian length.
	AVCC     []byte
	Duration uint32 // in Timescale units
	Key      bool
}

type box struct{ b []byte }

func (x *box) u16(v uint16) { x.b = binary.BigEndian.AppendUint16(x.b, v) }
func (x *box) u32(v uint32) { x.b = binary.BigEndian.AppendUint32(x.b, v) }
func (x *box) u64(v uint64) { x.b = binary.BigEndian.AppendUint64(x.b, v) }
func (x *box) raw(p []byte) { x.b = append(x.b, p...) }
func (x *box) zero(n int)   { x.b = append(x.b, make([]byte, n)...) }

// start opens a box and returns its offset for end().
func (x *box) start(typ string) int {
	off := len(x.b)
	x.u32(0)
	x.raw([]byte(typ))
	return off
}

func (x *box) full(typ string, version uint8, flags uint32) int {
	off := x.start(typ)
	x.u32(uint32(version)<<24 | flags&0xFFFFFF)
	return off
}

func (x *box) end(off int) {
	binary.BigEndian.PutUint32(x.b[off:], uint32(len(x.b)-off))
}

// Init returns ftyp + moov for the track.
func Init(t Track) ([]byte, error) {
	hvcc, err := HVCC(t.VPS, t.SPS, t.PPS)
	if err != nil {
		return nil, err
	}
	var x box

	o := x.start("ftyp")
	x.raw([]byte("iso5"))
	x.u32(512)
	x.raw([]byte("iso5iso6mp41"))
	x.end(o)

	moov := x.start("moov")

	o = x.full("mvhd", 0, 0)
	x.u32(0)    // creation time
	x.u32(0)    // modification time
	x.u32(1000) // timescale
	x.u32(0)    // duration
	x.u32(0x00010000)
	x.u16(0x0100)
	x.zero(10)
	writeMatrix(&x)
	x.zero(24)
	x.u32(2) // next track id
	x.end(o)

	trak := x.start("trak")
	o = x.full("tkhd", 0, 3) // enabled, in movie
	x.u32(0)
	x.u32(0)
	x.u32(1) // track id
	x.u32(0)
	x.u32(0) // duration
	x.zero(8)
	x.u16(0) // layer
	x.u16(0) // alternate group
	x.u16(0) // volume
	x.u16(0)
	writeMatrix(&x)
	x.u32(uint32(t.Width) << 16)
	x.u32(uint32(t.Height) << 16)
	x.end(o)

	mdia := x.start("mdia")
	o = x.full("mdhd", 0, 0)
	x.u32(0)
	x.u32(0)
	x.u32(Timescale)
	x.u32(0)
	x.u16(0x55C4) // "und"
	x.u16(0)
	x.end(o)

	o = x.full("hdlr", 0, 0)
	x.u32(0)
	x.raw([]byte("vide"))
	x.zero(12)
	x.raw([]byte("VideoHandler\x00"))
	x.end(o)

	minf := x.start("minf")
	o = x.full("vmhd", 0, 1)
	x.zero(8)
	x.end(o)
	dinf := x.start("dinf")
	dref := x.full("dref", 0, 0)
	x.u32(1)
	o = x.full("url ", 0, 1) // media in this file
	x.end(o)
	x.end(dref)
	x.end(dinf)

	stbl := x.start("stbl")
	stsd := x.full("stsd", 0, 0)
	x.u32(1)
	hvc1 := x.start("hvc1")
	x.zero(6)
	x.u16(1) // data reference index
	x.zero(16)
	x.u16(t.Width)
	x.u16(t.Height)
	x.u32(0x00480000) // 72 dpi
	x.u32(0x00480000)
	x.u32(0)
	x.u16(1) // frame count
	x.zero(32)
	x.u16(0x0018) // depth
	x.u16(0xFFFF) // pre-defined
	o = x.start("hvcC")
	x.raw(hvcc)
	x.end(o)
	x.end(hvc1)
	x.end(stsd)
	for _, typ := range []string{"stts", "stsc", "stco"} {
		o = x.full(typ, 0, 0)
		x.u32(0)
		x.end(o)
	}
	o = x.full("stsz", 0, 0)
	x.u32(0)
	x.u32(0)
	x.end(o)
	x.end(stbl)
	x.end(minf)
	x.end(mdia)
	x.end(trak)

	mvex := x.start("mvex")
	o = x.full("trex", 0, 0)
	x.u32(1) // track id
	x.u32(1) // sample description index
	x.u32(0)
	x.u32(0)
	x.u32(0)
	x.end(o)
	x.end(mvex)

	x.end(moov)
	return x.b, nil
}

func writeMatrix(x *box) {
	for _, v := range []uint32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000} {
		x.u32(v)
	}
}

// Sample flags (ISO/IEC 14496-12 8.8.3.1).
const (
	flagsKey    = 0x02000000 // depends on no other sample
	flagsNonKey = 0x01010000 // depends on others, non-sync
)

// ErrNoKeyframe is returned for a fragment that does not start on a keyframe.
var ErrNoKeyframe = errors.New("fmp4: fragment must start with a keyframe")

// Fragment returns prft + moof + mdat for samples. seq starts at 1;
// baseTime is the decode time of the first sample in Timescale units since
// the start of the clip; wall is the wall-clock time of the first sample.
func Fragment(seq uint32, baseTime uint64, wall time.Time, samples []Sample) ([]byte, error) {
	if len(samples) == 0 || !samples[0].Key {
		return nil, ErrNoKeyframe
	}
	var x box

	o := x.full("prft", 1, 24) // flags as HAP-NodeJS writes them
	x.u32(1)                   // reference track id
	x.u64(ntp(wall))
	x.u64(baseTime)
	x.end(o)

	moofStart := len(x.b)
	moof := x.start("moof")
	o = x.full("mfhd", 0, 0)
	x.u32(seq)
	x.end(o)

	traf := x.start("traf")
	o = x.full("tfhd", 0, 0x020000) // default-base-is-moof
	x.u32(1)
	x.end(o)
	o = x.full("tfdt", 1, 0)
	x.u64(baseTime)
	x.end(o)

	trun := x.full("trun", 0, 0x000701) // data offset, duration, size, flags
	x.u32(uint32(len(samples)))
	dataOffsetAt := len(x.b)
	x.u32(0) // patched below
	total := 0
	for _, s := range samples {
		x.u32(s.Duration)
		x.u32(uint32(len(s.AVCC)))
		if s.Key {
			x.u32(flagsKey)
		} else {
			x.u32(flagsNonKey)
		}
		total += len(s.AVCC)
	}
	x.end(trun)
	x.end(traf)
	x.end(moof)

	moofSize := len(x.b) - moofStart
	binary.BigEndian.PutUint32(x.b[dataOffsetAt:], uint32(moofSize+8))

	o = x.start("mdat")
	for _, s := range samples {
		x.raw(s.AVCC)
	}
	_ = total
	x.end(o)
	return x.b, nil
}

// ntp converts wall-clock time to a 64-bit NTP timestamp.
func ntp(t time.Time) uint64 {
	const epochOffset = 2208988800 // 1900 -> 1970
	sec := uint64(t.Unix()) + epochOffset
	frac := uint64(t.Nanosecond()) << 32 / 1_000_000_000
	return sec<<32 | frac
}
