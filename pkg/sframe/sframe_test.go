package sframe

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestHeaderEncoding(t *testing.T) {
	for _, c := range []struct {
		kid, ctr uint64
		hex      string
	}{
		{0, 0, "00"},
		{7, 7, "77"},
		{0, 8, "0808"},
		{8, 0, "8008"},
		{0x100, 0, "900100"},
		{0x100, 300, "990100012c"},
	} {
		got := Header(c.kid, c.ctr)
		if hex.EncodeToString(got) != c.hex {
			t.Errorf("Header(%d,%d) = %x, want %s", c.kid, c.ctr, got, c.hex)
		}
		kid, ctr, n, err := ParseHeader(got)
		if err != nil || kid != c.kid || ctr != c.ctr || n != len(got) {
			t.Errorf("ParseHeader(%x) = %d,%d,%d,%v", got, kid, ctr, n, err)
		}
	}
}

func TestSealOpenRoundTrip(t *testing.T) {
	base := StreamBaseKey(bytes.Repeat([]byte{1}, 32), 0x01020304)
	for _, suite := range []Suite{AES256CTRHMACSHA512_80, AES256CTRHMACSHA512_32} {
		k, err := Derive(base, 0x100, suite)
		if err != nil {
			t.Fatal(err)
		}
		pt := bytes.Repeat([]byte("frame"), 500)
		sealed := k.Seal(pt, 12345)
		if bytes.Contains(sealed, pt[:20]) {
			t.Fatal("plaintext visible")
		}
		got, err := k.Open(sealed)
		if err != nil || !bytes.Equal(got, pt) {
			t.Fatalf("round trip: %v", err)
		}
		sealed[len(sealed)/2] ^= 1
		if _, err := k.Open(sealed); err != ErrAuth {
			t.Fatalf("tampering not detected: %v", err)
		}
	}
}

func TestStreamKeysDifferPerSSRC(t *testing.T) {
	key := bytes.Repeat([]byte{9}, 32)
	a, _ := NewSender(key, 0x100, 1, AES256CTRHMACSHA512_80)
	b, _ := NewSender(key, 0x100, 2, AES256CTRHMACSHA512_80)
	fa, fb := a.Protect([]byte("same")), b.Protect([]byte("same"))
	if bytes.Equal(fa, fb) {
		t.Fatal("different SSRCs must give different ciphertext")
	}
	// The receiver side derives the same keys from the shared key and SSRC.
	k, _ := Derive(StreamBaseKey(key, 1), 0x100, AES256CTRHMACSHA512_80)
	if got, err := k.Open(fa); err != nil || string(got) != "same" {
		t.Fatalf("receiver open: %v", err)
	}
	// Counters advance per frame.
	f2 := a.Protect([]byte("same"))
	if _, ctr, _, _ := ParseHeader(f2); ctr != 1 {
		t.Fatalf("second frame ctr %d", ctr)
	}
}

func TestPacketizeRoundTrip(t *testing.T) {
	frame := bytes.Repeat([]byte{0xAB}, 3000)
	pkts := Packetize(frame, 1200)
	if len(pkts) != 3 || pkts[0][0] != descStart || pkts[1][0] != 0 || pkts[2][0] != descEnd {
		t.Fatalf("descriptors %x %x %x", pkts[0][0], pkts[1][0], pkts[2][0])
	}
	for _, p := range pkts {
		if len(p) > 1200 {
			t.Fatalf("payload %d > 1200", len(p))
		}
	}
	var d Depacketizer
	var got []byte
	for _, p := range pkts {
		if f := d.Push(p); f != nil {
			got = f
		}
	}
	if !bytes.Equal(got, frame) {
		t.Fatal("reassembly mismatch")
	}
	if one := Packetize([]byte{1, 2}, 1200); len(one) != 1 || one[0][0] != descStart|descEnd {
		t.Fatal("single packet must carry start and end")
	}
}
