package webrtc

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/securevideo"
	"github.com/abugeja/lintel/pkg/sframe"
)

type fakeCam struct{ frames [][]byte }

func (f fakeCam) Stream(ctx context.Context, _ axis.Tier, fn func(axis.AccessUnit)) error {
	for i := 0; ctx.Err() == nil; i++ {
		fn(axis.AccessUnit{AVCC: f.frames[i%len(f.frames)], PTS: uint32(i * 3600)})
		time.Sleep(20 * time.Millisecond)
	}
	return ctx.Err()
}

func avcc(nal []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(nal))), nal...)
}

func hubPeer(t *testing.T) *pion.PeerConnection {
	t.Helper()
	m := &pion.MediaEngine{}
	if err := m.RegisterCodec(pion.RTPCodecParameters{
		RTPCodecCapability: pion.RTPCodecCapability{MimeType: pion.MimeTypeH265, ClockRate: 90000, SDPFmtpLine: "profile-id=1;tier-flag=0;level-id=153;tx-mode=SRST"},
		PayloadType:        99,
	}, pion.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterCodec(pion.RTPCodecParameters{
		RTPCodecCapability: pion.RTPCodecCapability{MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		PayloadType:        110,
	}, pion.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	// A simulcast-capable receiver, like Apple's relay, accepts MID and RID.
	for _, uri := range []string{sdp.SDESMidURI, sdp.SDESRTPStreamIDURI} {
		if err := m.RegisterHeaderExtension(pion.RTPHeaderExtensionCapability{URI: uri}, pion.RTPCodecTypeVideo); err != nil {
			t.Fatal(err)
		}
	}
	se := pion.SettingEngine{}
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithMediaEngine(m), pion.WithSettingEngine(se)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	return pc
}

func TestRemoteViewEndToEnd(t *testing.T) {
	key := avcc(append([]byte{0x26, 0x01}, bytes.Repeat([]byte{0xAA}, 5000)...)) // IDR, several packets
	delta := avcc([]byte{0x02, 0x01, 0x55, 0x66})
	srv, err := New(fakeCam{frames: [][]byte{delta, key, delta, delta}}, axis.Tier{Width: 1920, Height: 1080, FPS: 25}, 1800)
	if err != nil {
		t.Fatal(err)
	}
	srv.Logf = t.Logf
	counts := make(chan int, 8)
	srv.OnSessions(func(n int) { counts <- n })

	id := securevideo.NameUUID("remote")
	offer, err := srv.SolicitOffer(id, true)
	if err != nil {
		t.Fatal(err)
	}
	if offer.SFrame == nil || offer.SFrame.KID != 0x100 || len(offer.SFrame.Key) != 32 {
		t.Fatalf("sframe key %+v", offer.SFrame)
	}
	for _, want := range []string{"a=simulcast:send 1", "a=rid:1 send max-width=1920", "b=AS:1800", "H265/90000", "a=candidate:"} {
		if !strings.Contains(offer.SDP, want) {
			t.Fatalf("offer lacks %q:\n%s", want, offer.SDP)
		}
	}

	hub := hubPeer(t)
	defer hub.Close()
	frames := make(chan []byte, 16)
	hub.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) {
		if tr.Kind() != pion.RTPCodecTypeVideo {
			return
		}
		k, err := sframe.Derive(sframe.StreamBaseKey(offer.SFrame.Key, uint32(tr.SSRC())), 0x100, sframe.AES256CTRHMACSHA512_80)
		if err != nil {
			t.Error(err)
			return
		}
		var d sframe.Depacketizer
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if f := d.Push(p.Payload); f != nil {
				pt, err := k.Open(f)
				if err != nil {
					t.Errorf("open: %v", err)
					return
				}
				frames <- pt
			}
		}
	})
	if err := hub.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: offer.SDP}); err != nil {
		t.Fatalf("hub could not accept offer: %v", err)
	}
	ans, err := hub.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := pion.GatheringCompletePromise(hub)
	if err := hub.SetLocalDescription(ans); err != nil {
		t.Fatal(err)
	}
	<-done
	if err := srv.ProvideAnswer(id, hub.LocalDescription().SDP, nil); err != nil {
		t.Fatal(err)
	}

	select {
	case f := <-frames:
		if !bytes.Equal(f, key) {
			t.Fatalf("first frame should be the keyframe, got %d bytes", len(f))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no frame decrypted")
	}
	select {
	case f := <-frames:
		if !bytes.Equal(f, delta) {
			t.Fatal("second frame mismatch")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no second frame")
	}
	if srv.Active() != 1 {
		t.Fatal("session not counted")
	}
	if err := srv.End(id); err != nil || srv.Active() != 0 {
		t.Fatal("end")
	}
}

func TestUnknownSession(t *testing.T) {
	srv, _ := New(fakeCam{frames: [][]byte{{0}}}, axis.Tier{}, 1000)
	if err := srv.ProvideAnswer(securevideo.NameUUID("x"), "v=0", nil); err == nil {
		t.Fatal("unknown session should fail")
	}
}
