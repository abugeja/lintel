package fmp4

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

// Parameter sets from an x265 Main-profile 640x360 stream.
var (
	testVPS = []byte{0x40, 0x01, 0x0c, 0x01, 0xff, 0xff, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x5d, 0x95, 0x98, 0x09}
	testSPS = []byte{0x42, 0x01, 0x01, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x5d, 0xa0, 0x05, 0x02, 0x01, 0x69, 0x65, 0x95, 0x9a, 0x49, 0x32, 0xbc, 0x05, 0xa0, 0x20, 0x00, 0x00, 0x03, 0x00, 0x20, 0x00, 0x00, 0x03, 0x03, 0x21}
	testPPS = []byte{0x44, 0x01, 0xc1, 0x72, 0xb4, 0x62, 0x40}
)

type parsed struct {
	typ   string
	start int
	body  []byte
}

func boxes(t *testing.T, b []byte) []parsed {
	t.Helper()
	var out []parsed
	for i := 0; i < len(b); {
		if i+8 > len(b) {
			t.Fatalf("truncated box header at %d", i)
		}
		n := int(binary.BigEndian.Uint32(b[i:]))
		if n < 8 || i+n > len(b) {
			t.Fatalf("bad box size %d at %d", n, i)
		}
		out = append(out, parsed{typ: string(b[i+4 : i+8]), start: i, body: b[i+8 : i+n]})
		i += n
	}
	return out
}

func find(t *testing.T, b []byte, path ...string) parsed {
	t.Helper()
	list := boxes(t, b)
	for _, p := range list {
		if p.typ == path[0] {
			if len(path) == 1 {
				return p
			}
			body := p.body
			switch path[0] {
			case "stsd":
				body = body[8:] // version/flags + entry count
			case "hvc1":
				body = body[78:] // visual sample entry fields
			}
			return find(t, body, path[1:]...)
		}
	}
	t.Fatalf("box %v not found", path)
	return parsed{}
}

func TestHVCC(t *testing.T) {
	c, err := HVCC(testVPS, testSPS, testPPS)
	if err != nil {
		t.Fatal(err)
	}
	if c[0] != 1 {
		t.Fatal("configurationVersion")
	}
	if c[1]&0x1F != 1 {
		t.Fatalf("profile idc %d, want Main (1)", c[1]&0x1F)
	}
	if c[12] != 0x5d {
		t.Fatalf("level idc 0x%x, want 0x5d (3.1)", c[12])
	}
	if c[16]&0x03 != 1 {
		t.Fatal("chroma format should be 4:2:0")
	}
	if c[21]&0x03 != 3 {
		t.Fatal("lengthSizeMinusOne should be 3")
	}
	if c[22] != 3 || c[23] != 0x80|NALVPS {
		t.Fatalf("arrays: count %d first 0x%x", c[22], c[23])
	}
	if _, err := HVCC(testSPS, testVPS, testPPS); err == nil {
		t.Fatal("wrong parameter set order should fail")
	}
}

func TestInitUsesHvc1(t *testing.T) {
	init, err := Init(Track{Width: 640, Height: 360, VPS: testVPS, SPS: testSPS, PPS: testPPS})
	if err != nil {
		t.Fatal(err)
	}
	top := boxes(t, init)
	if len(top) != 2 || top[0].typ != "ftyp" || top[1].typ != "moov" {
		t.Fatalf("top level %v", top)
	}
	stsd := find(t, init, "moov", "trak", "mdia", "minf", "stbl", "stsd")
	entry := boxes(t, stsd.body[8:])
	if entry[0].typ != "hvc1" {
		t.Fatalf("sample entry %q, want hvc1", entry[0].typ)
	}
	if bytes.Contains(init, []byte("hev1")) {
		t.Fatal("init must not contain hev1")
	}
	hvcc := find(t, entry[0].body[78:], "hvcC")
	if hvcc.body[0] != 1 {
		t.Fatal("hvcC missing")
	}
	trex := find(t, init, "moov", "mvex", "trex")
	if binary.BigEndian.Uint32(trex.body[4:]) != 1 {
		t.Fatal("trex track id")
	}
}

func au(nals ...[]byte) []byte {
	var b []byte
	for _, n := range nals {
		b = binary.BigEndian.AppendUint32(b, uint32(len(n)))
		b = append(b, n...)
	}
	return b
}

func TestFragmentLayout(t *testing.T) {
	idr := []byte{0x26, 0x01, 0xaa, 0xbb, 0xcc} // IDR_W_RADL
	trail := []byte{0x02, 0x01, 0x11, 0x22}     // TRAIL_R
	samples := []Sample{
		{AVCC: au(idr), Duration: 3600, Key: true},
		{AVCC: au(trail), Duration: 3600},
		{AVCC: au(trail, trail), Duration: 3600},
	}
	wall := time.Date(2026, 12, 6, 12, 0, 0, 500_000_000, time.UTC)
	frag, err := Fragment(7, 90000, wall, samples)
	if err != nil {
		t.Fatal(err)
	}
	top := boxes(t, frag)
	if len(top) != 3 || top[0].typ != "prft" || top[1].typ != "moof" || top[2].typ != "mdat" {
		t.Fatalf("want prft,moof,mdat got %v %v %v", top[0].typ, top[1].typ, top[2].typ)
	}

	prft := top[0].body
	if prft[0] != 1 || binary.BigEndian.Uint32(prft[4:]) != 1 {
		t.Fatal("prft must be version 1 for track 1")
	}
	ntpTime := binary.BigEndian.Uint64(prft[8:])
	if ntpTime>>32 != uint64(wall.Unix())+2208988800 || uint32(ntpTime)>>31 != 1 {
		t.Fatalf("prft ntp %x", ntpTime)
	}
	if binary.BigEndian.Uint64(prft[16:]) != 90000 {
		t.Fatal("prft media time should equal tfdt")
	}

	tfdt := find(t, top[1].body, "traf", "tfdt")
	if binary.BigEndian.Uint64(tfdt.body[4:]) != 90000 {
		t.Fatal("tfdt")
	}
	trun := find(t, top[1].body, "traf", "trun")
	if n := binary.BigEndian.Uint32(trun.body[4:]); n != 3 {
		t.Fatalf("sample count %d", n)
	}
	off := int(binary.BigEndian.Uint32(trun.body[8:]))
	moofStart := top[1].start
	mdatPayload := top[2].start + 8
	if moofStart+off != mdatPayload {
		t.Fatalf("data offset %d points to %d, mdat payload at %d", off, moofStart+off, mdatPayload)
	}
	firstFlags := binary.BigEndian.Uint32(trun.body[12+8:])
	secondFlags := binary.BigEndian.Uint32(trun.body[12+12+8:])
	if firstFlags != flagsKey || secondFlags != flagsNonKey {
		t.Fatalf("sample flags %x %x", firstFlags, secondFlags)
	}
	if !bytes.Equal(top[2].body, append(append(samples[0].AVCC, samples[1].AVCC...), samples[2].AVCC...)) {
		t.Fatal("mdat payload mismatch")
	}

	if _, err := Fragment(1, 0, wall, samples[1:]); err != ErrNoKeyframe {
		t.Fatal("fragment starting on a non-keyframe must fail")
	}
}

func TestCleanSample(t *testing.T) {
	aud := []byte{0x46, 0x01, 0x10}
	idr := []byte{0x28, 0x01, 0xaa} // CRA_NUT (21)
	out, key, vps, sps, pps, err := CleanSample(au(aud, testVPS, testSPS, testPPS, idr))
	if err != nil {
		t.Fatal(err)
	}
	if !key || !bytes.Equal(vps, testVPS) || !bytes.Equal(sps, testSPS) || !bytes.Equal(pps, testPPS) {
		t.Fatalf("key=%v parameter sets not extracted", key)
	}
	if !bytes.Equal(out, au(idr)) {
		t.Fatalf("sample should keep only the picture: %x", out)
	}
}

func TestUnescape(t *testing.T) {
	if got := unescape([]byte{0, 0, 3, 1, 0, 0, 3, 0}); !bytes.Equal(got, []byte{0, 0, 1, 0, 0, 0}) {
		t.Fatalf("%x", got)
	}
}
