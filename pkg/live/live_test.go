package live

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/pion/rtp"
	pionsrtp "github.com/pion/srtp/v3"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/securevideo"
)

type fakeSource struct{ frames [][]byte }

func (f fakeSource) StreamAudio(ctx context.Context, fn func(axis.AudioPacket)) error {
	for i := 0; ctx.Err() == nil; i++ {
		fn(axis.AudioPacket{Payload: []byte{0x78, byte(i)}, PTS: uint32(i * 960)})
		time.Sleep(20 * time.Millisecond)
	}
	return ctx.Err()
}

func (f fakeSource) Stream(ctx context.Context, _ axis.Tier, fn func(axis.AccessUnit)) error {
	for i := 0; ctx.Err() == nil; i++ {
		fn(axis.AccessUnit{AVCC: f.frames[i%len(f.frames)], PTS: uint32(i * 3600)})
		time.Sleep(10 * time.Millisecond)
	}
	return ctx.Err()
}

func avcc(nal []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(nal))), nal...)
}

func TestLiveSRTP(t *testing.T) {
	big := append([]byte{0x26, 0x01}, bytes.Repeat([]byte{0xab}, 4000)...) // IDR needing FU fragments
	small := []byte{0x02, 0x01, 0x42}
	srv, err := New(fakeSource{frames: [][]byte{avcc(big), avcc(small)}}, map[uint32]axis.Tier{4: {Width: 1920, Height: 1080, FPS: 25}}, 99)
	if err != nil {
		t.Fatal(err)
	}
	srv.Audio = true

	// The "controller": a UDP socket with its own SRTP keys.
	ctl, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	port := uint16(ctl.LocalAddr().(*net.UDPAddr).Port)
	key, salt := bytes.Repeat([]byte{1}, 16), bytes.Repeat([]byte{2}, 14)
	sid := securevideo.NameUUID("live-test")

	var closers []func()
	resp, err := srv.prepare(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, func(fn func()) func() { closers = append(closers, fn); return func() {} },
		securevideo.SetupEndpointsRequest{Session: sid, Address: "127.0.0.1", VideoPort: port, AudioPort: port,
			Video: securevideo.SRTPParams{MasterKey: key, MasterSalt: salt},
			Audio: securevideo.SRTPParams{MasterKey: key, MasterSalt: salt}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Address != "127.0.0.1" || resp.VideoPort == 0 || len(resp.Video.MasterKey) != 16 {
		t.Fatalf("bad response %+v", resp)
	}
	if err := srv.Start(securevideo.StreamingControl{Session: sid, Command: securevideo.CommandStart, VideoTier: 4, VideoSSRC: 1234,
		HasAudio: true, AudioTier: 1, AudioSSRC: 5678}); err != nil {
		t.Fatal(err)
	}
	if srv.Active() != 1 {
		t.Fatal("session not active")
	}

	// Decrypt with the accessory's keys from the response.
	dec, err := pionsrtp.CreateContext(resp.Video.MasterKey, resp.Video.MasterSalt, pionsrtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	adec, err := pionsrtp.CreateContext(resp.Audio.MasterKey, resp.Audio.MasterSalt, pionsrtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	audio := 0
	buf := make([]byte, 2048)
	var fu, single int
	_ = ctl.SetReadDeadline(time.Now().Add(3 * time.Second))
	for fu == 0 || single == 0 || audio == 0 {
		n, err := ctl.Read(buf)
		if err != nil {
			t.Fatalf("read (fu=%d single=%d): %v", fu, single, err)
		}
		if buf[1]&0x7F == 110 {
			var h rtp.Header
			plain, err := adec.DecryptRTP(nil, buf[:n], &h)
			if err != nil || h.SSRC != resp.AudioSSRC {
				t.Fatalf("audio decrypt: %v ssrc %d", err, h.SSRC)
			}
			if plain[h.MarshalSize()] == 0x78 {
				audio++
			}
			continue
		}
		if buf[1]&0x7F != 99 { // skip RTCP
			continue
		}
		var h rtp.Header
		plain, err := dec.DecryptRTP(nil, buf[:n], &h)
		if err != nil {
			t.Fatalf("decrypt: %v", err)
		}
		var p rtp.Packet
		if err := p.Unmarshal(plain); err != nil {
			t.Fatal(err)
		}
		if p.SSRC != resp.VideoSSRC || p.PayloadType != 99 || len(plain) > MTU {
			t.Fatalf("ssrc %d pt %d len %d", p.SSRC, p.PayloadType, len(plain))
		}
		switch p.Payload[0] >> 1 & 0x3F {
		case 49:
			fu++
		case 1:
			single++
		}
	}

	if err := srv.Stop(sid); err != nil || srv.Active() != 0 {
		t.Fatalf("stop: %v active=%d", err, srv.Active())
	}
	for _, fn := range closers { // HAP session closing is harmless after Stop
		fn()
	}
}

func TestStartUnknown(t *testing.T) {
	srv, _ := New(fakeSource{}, map[uint32]axis.Tier{1: {}}, 99)
	if err := srv.Start(securevideo.StreamingControl{Session: securevideo.NameUUID("x"), VideoTier: 1}); err == nil {
		t.Fatal("unknown session should fail")
	}
	if err := srv.Start(securevideo.StreamingControl{VideoTier: 9}); err == nil {
		t.Fatal("unknown tier should fail")
	}
}
