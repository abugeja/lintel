package webrtc

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/securevideo"
	"github.com/abugeja/lintel/pkg/sframe"
)

// fakeCam serves a keyframe whose first byte after the NAL header encodes
// the tier width (to tell layers apart), plus Opus packets.
type fakeCam struct{}

func avcc(nal []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(nal))), nal...)
}

func frameFor(t axis.Tier, key bool) []byte {
	if key {
		return avcc(append([]byte{0x26, 0x01, byte(t.Width >> 8), byte(t.Width)}, bytes.Repeat([]byte{0xAA}, 3000)...))
	}
	return avcc([]byte{0x02, 0x01, byte(t.Width >> 8), byte(t.Width)})
}

func (fakeCam) Stream(ctx context.Context, t axis.Tier, fn func(axis.AccessUnit)) error {
	for i := 0; ctx.Err() == nil; i++ {
		fn(axis.AccessUnit{AVCC: frameFor(t, i%5 == 1), PTS: uint32(i * 3600)})
		time.Sleep(20 * time.Millisecond)
	}
	return ctx.Err()
}

func (fakeCam) StreamAudio(ctx context.Context, fn func(axis.AudioPacket)) error {
	for i := 0; ctx.Err() == nil; i++ {
		fn(axis.AudioPacket{Payload: []byte{0x78, byte(i), 0x01, 0x02}, PTS: uint32(i * 960)})
		time.Sleep(20 * time.Millisecond)
	}
	return ctx.Err()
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

var testLayers = []Layer{
	{RID: "1", Tier: axis.Tier{Width: 1920, Height: 1080, FPS: 25}, MaxKbps: 1800},
	{RID: "2", Tier: axis.Tier{Width: 640, Height: 360, FPS: 15}, MaxKbps: 190},
}

func TestRemoteViewLayersAndAudio(t *testing.T) {
	srv, err := New(fakeCam{}, Options{Layers: testLayers, Audio: true})
	if err != nil {
		t.Fatal(err)
	}
	// pion reports state changes from its own goroutines, possibly after the
	// test has returned; stop forwarding logs to t by then.
	var logMu sync.Mutex
	testDone := false
	srv.Logf = func(f string, a ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		if !testDone {
			t.Logf(f, a...)
		}
	}
	defer func() { logMu.Lock(); testDone = true; logMu.Unlock() }()
	srv.OnSessions(func(int) {})

	id := securevideo.NameUUID("remote")
	offer, err := srv.SolicitOffer(id, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"a=simulcast:send 1", "a=simulcast:send 2",
		"a=rid:1 send max-width=1920;max-height=1080", "a=rid:2 send max-width=640;max-height=360",
		"b=AS:1800", "b=AS:190", "H265/90000", "a=candidate:",
	} {
		if !strings.Contains(offer.SDP, want) {
			t.Fatalf("offer lacks %q:\n%s", want, offer.SDP)
		}
	}
	if strings.Count(offer.SDP, "m=video") != 2 {
		t.Fatal("want one m=video per layer")
	}
	// The form Apple's relay accepts (HKSV3 protocol guide, "The Offer").
	for _, want := range []string{"max-fps=25;max-br=1800000", "max-fps=15;max-br=190000",
		"a=rtpmap:110 opus/48000\r\n", "a=fmtp:110 minptime=20;useinbandfec=0"} {
		if !strings.Contains(offer.SDP, want) {
			t.Fatalf("offer lacks %q:\n%s", want, offer.SDP)
		}
	}
	for i, sec := range strings.Split(offer.SDP, "m=")[1:] {
		if n := strings.Count(sec, "a=ssrc:"); n != 1 {
			t.Fatalf("section %d has %d a=ssrc lines, want 1", i, n)
		}
		if !strings.Contains(sec, "sdes:mid") || !strings.Contains(sec, "rtp-stream-id") {
			t.Fatalf("section %d lacks the mid/rid extensions", i)
		}
	}

	hub := hubPeer(t)
	defer hub.Close()

	var mu sync.Mutex
	gotWidths := map[int]bool{}
	gotAudio := false
	done := make(chan struct{})
	check := func() {
		if gotWidths[1920] && gotWidths[640] && gotAudio {
			select {
			case <-done:
			default:
				close(done)
			}
		}
	}
	hub.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) {
		suite := sframe.AES256CTRHMACSHA512_80
		if tr.Kind() == pion.RTPCodecTypeAudio {
			suite = sframe.AES256CTRHMACSHA512_32
		}
		k, err := sframe.Derive(sframe.StreamBaseKey(offer.SFrame.Key, uint32(tr.SSRC())), 0x100, suite)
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
			if p.Header.Extension {
				t.Errorf("%s packet carries header extensions; Apple's viewer refuses them", tr.Kind())
				return
			}
			f := d.Push(p.Payload)
			if f == nil {
				continue
			}
			pt, err := k.Open(f)
			if err != nil {
				t.Errorf("%s open: %v", tr.Kind(), err)
				return
			}
			mu.Lock()
			if tr.Kind() == pion.RTPCodecTypeAudio {
				gotAudio = pt[0] == 0x78
			} else if len(pt) >= 8 && pt[4]>>1&0x3F == 19 { // keyframe carries the width
				gotWidths[int(pt[6])<<8|int(pt[7])] = true
			}
			check()
			mu.Unlock()
		}
	})
	// Apple's relay maps each stream by its section's a=ssrc. pion as a
	// receiver would wait for RIDs on the packets instead, so hand it the
	// offer without the simulcast lines.
	var plain []string
	for _, l := range strings.Split(offer.SDP, "\r\n") {
		if !strings.HasPrefix(l, "a=rid:") && !strings.HasPrefix(l, "a=simulcast:") {
			plain = append(plain, l)
		}
	}
	if err := hub.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: strings.Join(plain, "\r\n")}); err != nil {
		t.Fatalf("hub could not accept offer: %v", err)
	}
	ans, err := hub.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := pion.GatheringCompletePromise(hub)
	if err := hub.SetLocalDescription(ans); err != nil {
		t.Fatal(err)
	}
	<-gathered
	if err := srv.ProvideAnswer(id, hub.LocalDescription().SDP, nil); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		mu.Lock()
		t.Fatalf("missing media: widths %v audio %v", gotWidths, gotAudio)
	}
	if srv.Active() != 1 {
		t.Fatal("session not counted")
	}
	if err := srv.End(id); err != nil || srv.Active() != 0 {
		t.Fatal("end")
	}
}

func TestUnknownSession(t *testing.T) {
	srv, _ := New(fakeCam{}, Options{Layers: testLayers})
	if err := srv.ProvideAnswer(securevideo.NameUUID("x"), "v=0", nil); err == nil {
		t.Fatal("unknown session should fail")
	}
	if _, err := New(fakeCam{}, Options{}); err == nil {
		t.Fatal("no layers should fail")
	}
}
