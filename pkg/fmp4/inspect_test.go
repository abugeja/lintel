package fmp4

import (
	"strings"
	"testing"
	"time"
)

func TestInspectAndCodecString(t *testing.T) {
	idr := []byte{0x26, 0x01, 0xaa}
	trail := []byte{0x02, 0x01, 0x11}
	wall := time.Date(2026, 12, 7, 8, 0, 0, 250_000_000, time.UTC)
	frag, err := Fragment(1, 0, wall, []Sample{
		{AVCC: au(idr), Duration: 3600, Key: true},
		{AVCC: au(trail), Duration: 3600},
		{AVCC: au(trail), Duration: 1800},
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := Inspect(frag, Timescale)
	if err != nil {
		t.Fatal(err)
	}
	if info.Duration != 100*time.Millisecond || !NTPToTime(info.NTP).Equal(wall) {
		t.Fatalf("info %+v (%s)", info, NTPToTime(info.NTP))
	}
	init, err := Init(Track{Width: 640, Height: 360, VPS: testVPS, SPS: testSPS, PPS: testPPS})
	if err != nil {
		t.Fatal(err)
	}
	codec, err := CodecString(init)
	if err != nil || !strings.HasPrefix(codec, "hvc1.1.6.L93") {
		t.Fatalf("codec %q %v", codec, err)
	}
}
