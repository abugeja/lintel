package securevideo

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abugeja/lintel/pkg/hapsrv"
	"github.com/abugeja/lintel/pkg/hds"
)

func hx(t *testing.T, s string) []byte {
	t.Helper()
	var clean []string
	for _, line := range strings.Split(s, "\n") {
		line, _, _ = strings.Cut(line, "#")
		clean = append(clean, strings.Fields(line)...)
	}
	b, err := hex.DecodeString(strings.Join(clean, ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestVideoTiersBytes(t *testing.T) {
	got := EncodeVideoTiers(CodecH265, 99, []VideoTier{
		{ID: 1, Quality: QualityHigh, Width: 3840, Height: 2160, FrameRate: 25, AvgBitrate: 4500},
		{ID: 2, Quality: QualityLow, Width: 640, Height: 360, FrameRate: 15, AvgBitrate: 180},
	})
	want := hx(t, `
		01 01 02  #codec H.265
		02 01 63  #payload type 99
		03 1a  #tier 1 (26 bytes)
		  01 04 01000000  #id
		  02 01 02  #quality high
		  03 04 94110000  #4500 kbps
		  04 02 000f  #3840
		  05 02 7008  #2160
		  06 01 19  #25 fps
		00 00  #list delimiter
		03 1a
		  01 04 02000000
		  02 01 04
		  03 04 b4000000  #180
		  04 02 8002  #640
		  05 02 6801  #360
		  06 01 0f`)
	if !bytes.Equal(got, want) {
		t.Fatalf("got  %x\nwant %x", got, want)
	}
}

func TestAudioTierBytes(t *testing.T) {
	got := EncodeAudioTiers(110, AudioTier{ID: 1, Bitrate: 24000, SampleRate: SampleRate16k, BitDepth: BitDepth16, PacketTime: 20, Channels: 1})
	want := hx(t, `01 01 03  02 01 6e  03 18
		01 04 01000000  02 04 c05d0000  03 01 01  04 01 02  05 01 14  06 01 01`)
	if !bytes.Equal(got, want) {
		t.Fatalf("got  %x\nwant %x", got, want)
	}
}

func TestCapabilitiesStructure(t *testing.T) {
	sensor := Sensor{UUID: NameUUID("cam"), Width: 3840, Height: 2160, Type: SensorPrimary, Intent: IntentMain}
	b := EncodeCapabilities(sensor, []VideoTier{
		{ID: 1, Quality: QualityHigh, Width: 3840, Height: 2160, FrameRate: 25, AvgBitrate: 4500, PeakBitrate: 5000},
		{ID: 2, Quality: QualityMedium, Width: 1920, Height: 1080, FrameRate: 25, AvgBitrate: 1700, PeakBitrate: 1800},
	})
	root, err := readTLV(b)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := root.uint(1); v != 1 {
		t.Fatalf("version %d", v)
	}
	sensors, _ := root.get(2)
	sr, _ := readTLV(sensors)
	list := sr.all(1)
	if len(list) != 1 {
		t.Fatalf("want 1 sensor, got %d", len(list))
	}
	s, _ := readTLV(list[0])
	if id, _ := s.uuid(2); id != sensor.UUID {
		t.Fatal("sensor uuid mismatch")
	}
	streams := s.all(5)
	if len(streams) != 2 {
		t.Fatalf("want 2 streams, got %d", len(streams))
	}
	st, _ := readTLV(streams[1])
	if w, _ := st.uint(3); w != 1920 {
		t.Fatalf("width %d", w)
	}
	if p, _ := st.uint(7); p != 1800 {
		t.Fatalf("peak %d", p)
	}
}

func TestZonesRoundTrip(t *testing.T) {
	z := Zones{Version: 2, Zones: []Zone{{Method: ZoneInverted, Polygons: []Polygon{
		{ID: NameUUID("a"), Vertices: []Point{{0, 0}, {3839, 0}, {3839, 1000}}},
		{ID: NameUUID("b"), Vertices: []Point{{10, 20}, {30, 40}, {50, 60}, {70, 80}}},
	}}}}
	back, err := DecodeZones(EncodeZones(z))
	if err != nil {
		t.Fatal(err)
	}
	if back.Version != 2 || len(back.Zones) != 1 || back.Zones[0].Method != ZoneInverted ||
		len(back.Zones[0].Polygons) != 2 || back.Zones[0].Polygons[1].Vertices[3] != (Point{70, 80}) {
		t.Fatalf("round trip: %+v", back)
	}
}

func TestFragmentedValues(t *testing.T) {
	long := bytes.Repeat([]byte{0xab}, 600)
	var w tlvWriter
	w.bytes(7, long)
	w.u8(8, 1)
	r, err := readTLV(w)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := r.get(7); !bytes.Equal(v, long) {
		t.Fatalf("fragments not joined (%d bytes)", len(v))
	}
}

// selectedHub builds a Selected Camera Recording Configuration the way a
// home hub writes it.
func selectedHub() []byte {
	var cparams tlvWriter
	cparams.bytes(1, le32(4000))
	var container tlvWriter
	container.u8(1, 0)
	container.bytes(2, cparams)
	var gen tlvWriter
	gen.bytes(1, le32(4000))
	gen.u64(2, TriggerMotion)
	gen.bytes(3, container)

	var vp tlvWriter
	vp.u8(1, ProfileMain)
	vp.u8(2, Level40)
	vp.bytes(3, le32(2000))
	vp.bytes(4, le32(4000))
	var va tlvWriter
	va.u16(1, 1920)
	va.u16(2, 1080)
	va.u8(3, 30)
	var vid tlvWriter
	vid.u8(1, 0)
	vid.bytes(2, vp)
	vid.bytes(3, va)

	var ap tlvWriter
	ap.u8(1, 1)
	ap.u8(2, BitrateVariable)
	ap.u8(3, Rate32k)
	ap.bytes(4, le32(64))
	var aud tlvWriter
	aud.u8(1, AudioAACLC)
	aud.bytes(2, ap)

	var w tlvWriter
	w.bytes(1, gen)
	w.bytes(2, vid)
	w.bytes(3, aud)
	return w
}

func TestDecodeSelectedRecording(t *testing.T) {
	s, err := DecodeSelectedRecording(selectedHub())
	if err != nil {
		t.Fatal(err)
	}
	want := SelectedRecording{
		PrebufferMs: 4000, Triggers: TriggerMotion, FragmentMs: 4000,
		VideoCodec: 0, Profile: ProfileMain, Level: Level40, VideoBitrate: 2000, IFrameMs: 4000,
		Width: 1920, Height: 1080, FrameRate: 30,
		AudioCodec: AudioAACLC, AudioChannels: 1, AudioRate: Rate32k, AudioBitrate: 64,
	}
	if s != want {
		t.Fatalf("got %+v\nwant %+v", s, want)
	}
	if _, err := DecodeSelectedRecording(selectedHub()[:20]); err == nil {
		t.Fatal("truncated config should fail")
	}
}

func TestSupportedRecordingLists(t *testing.T) {
	o := RecordingOptions{PrebufferMs: 8000, FragmentMs: 4000, Triggers: TriggerMotion,
		Profiles: []uint8{ProfileMain}, Levels: []uint8{Level31, Level32, Level40},
		Resolutions: [][3]uint16{{1280, 720, 30}, {1920, 1080, 30}},
		AudioCodec:  AudioAACLC, AudioRates: []uint8{Rate32k}, AudioChannels: 1}

	cam, _ := readTLV(EncodeSupportedCameraRecording(o))
	if v, _ := cam.uint(1); v != 8000 {
		t.Fatalf("prebuffer %d", v)
	}
	if v, _ := cam.get(2); len(v) != 8 || v[0] != TriggerMotion {
		t.Fatalf("triggers must be 8 bytes LE, got %x", v)
	}

	vid, _ := readTLV(EncodeSupportedVideoRecording(o))
	codec, _ := vid.get(1)
	cr, _ := readTLV(codec)
	params, _ := cr.get(2)
	pr2, _ := readTLV(params)
	if levels := pr2.all(2); len(levels) != 3 {
		t.Fatalf("want 3 levels separated by delimiters, got %d", len(levels))
	}
	if res := cr.all(3); len(res) != 2 {
		t.Fatalf("want 2 resolutions, got %d", len(res))
	}
}

func TestSetupEndpointsRoundTrip(t *testing.T) {
	// Encode a controller request with the response encoder's sub-layouts.
	var addr tlvWriter
	addr.u8(1, 0)
	addr.str(2, "192.168.1.66")
	addr.u16(3, 50000)
	addr.u16(4, 50002)
	srtp := encodeSRTP(SRTPParams{Suite: 0, MasterKey: bytes.Repeat([]byte{1}, 16), MasterSalt: bytes.Repeat([]byte{2}, 14)})
	sid := NameUUID("session")
	var w tlvWriter
	w.bytes(1, sid[:])
	w.bytes(3, addr)
	w.bytes(4, srtp)
	w.bytes(5, srtp)

	req, err := DecodeSetupEndpoints(w)
	if err != nil {
		t.Fatal(err)
	}
	if req.Session != sid || req.Address != "192.168.1.66" || req.VideoPort != 50000 || len(req.Video.MasterKey) != 16 {
		t.Fatalf("decoded %+v", req)
	}

	resp := EncodeSetupEndpointsResponse(SetupEndpointsResponse{Session: sid, Address: "192.168.1.200", VideoPort: 40000, AudioPort: 40002,
		Video: req.Video, Audio: req.Audio, VideoSSRC: 0x01020304, AudioSSRC: 5})
	r, _ := readTLV(resp)
	if v, _ := r.uint(6); v != 0x01020304 {
		t.Fatalf("video ssrc %x", v)
	}
}

func TestStreamingControl(t *testing.T) {
	sid := NameUUID("s")
	var w tlvWriter
	w.bytes(1, sid[:])
	w.u8(2, CommandStart)
	w.u32(3, 2)
	w.u32(4, 0xdeadbeef)
	c, err := DecodeStreamingControl(w)
	if err != nil {
		t.Fatal(err)
	}
	if c.Command != CommandStart || c.VideoTier != 2 || c.VideoSSRC != 0xdeadbeef || c.HasAudio {
		t.Fatalf("decoded %+v", c)
	}
}

type nopLive struct{}

func (nopLive) Prepare(*hapsrv.Session, SetupEndpointsRequest) (SetupEndpointsResponse, error) {
	return SetupEndpointsResponse{}, nil
}
func (nopLive) Start(StreamingControl) error { return nil }
func (nopLive) Stop(UUID) error              { return nil }

type nopRecorder struct{}

func (nopRecorder) Record(st *hds.SendStream, _ SelectedRecording) {}

func TestControllerBuildsAccessoryAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sv.json")
	cfg := Config{
		Name: "Front", Manufacturer: "Axis", Model: "P1468-LE", Serial: "x", Firmware: "1",
		Sensor:     Sensor{UUID: NameUUID("s"), Width: 3840, Height: 2160, Type: 1, Intent: 1},
		VideoCodec: CodecH265, VideoPayloadType: 99,
		Tiers:            []VideoTier{{ID: 1, Quality: QualityHigh, Width: 3840, Height: 2160, FrameRate: 25, AvgBitrate: 4500, PeakBitrate: 5000}},
		Audio:            &AudioTier{ID: 1, Bitrate: 24000, SampleRate: SampleRate16k, BitDepth: BitDepth16, PacketTime: 20, Channels: 1},
		AudioPayloadType: 110,
		Recording: RecordingOptions{PrebufferMs: 8000, FragmentMs: 4000, Triggers: TriggerMotion,
			Profiles: []uint8{ProfileMain}, Levels: []uint8{Level40}, Resolutions: [][3]uint16{{1920, 1080, 30}},
			AudioCodec: AudioAACLC, AudioRates: []uint8{Rate32k}, AudioChannels: 1},
		HDS: &hds.Server{}, Live: nopLive{}, Recorder: nopRecorder{}, StatePath: path,
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]bool{}
	for _, s := range c.Accessory().Services {
		types[s.Type] = true
	}
	for _, want := range []string{"3E", "A2", "8010", "8032", "8031", "8033", "8000", "8050", "8080", "204", "21A", "129", "85", "112"} {
		if !types[want] {
			t.Errorf("missing service %s", want)
		}
	}
	for _, s := range c.Accessory().Services {
		if s.Type == "8031" {
			for _, svc := range s.Chars {
				if svc.Type == "8086" || svc.Type == "8053" {
					t.Error("multi-tier RTP must not carry other services' characteristics")
				}
			}
			if len(s.Linked) != 1 || s.Linked[0].Type != "8033" {
				t.Errorf("multi-tier RTP should link WebRTC only, has %d links", len(s.Linked))
			}
		}
	}

	// iOS 27: no classic recording configuration, no motion zones.
	for _, s := range c.Accessory().Services {
		for _, x := range s.Chars {
			switch x.Type {
			case "205", "206", "207", "209", "21C":
				t.Errorf("service %s publishes legacy characteristic %s", s.Type, x.Type)
			}
		}
	}

	// A hub provisions the camera; the credentials survive a restart.
	svc := func(c *Controller, typ string) *hapsrv.Service {
		for _, s := range c.Accessory().Services {
			if s.Type == typ {
				return s
			}
		}
		t.Fatalf("no service %s", typ)
		return nil
	}
	nonce := make([]byte, 32)
	var csrReq tlvWriter
	csrReq.bytes(1, nonce)
	out, err := svc(c, "8080").Char("8081").OnWrite(nil, []byte(csrReq), true)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := readTLV(out.([]byte))
	der, _ := r.get(1)
	sig, _ := r.get(2)
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil || csr.CheckSignature() != nil {
		t.Fatalf("csr: %v", err)
	}
	if !verifyNonceSignature(csr.PublicKey.(*ecdsa.PublicKey), nonce, sig) {
		t.Fatal("nonce signature does not verify")
	}
	var key tlvWriter
	key.bytes(1, make([]byte, 32))
	key.u64(2, 0x1234_5678_9abc)
	if _, err := svc(c, "8050").Char("8051").OnWrite(nil, []byte(key), false); err != nil {
		t.Fatal(err)
	}
	var point tlvWriter
	point.str(1, "https://example.invalid/pp/")
	if _, err := svc(c, "8000").Char("8016").OnWrite(nil, []byte(point), false); err != nil {
		t.Fatal(err)
	}
	c2, err := New(Config{Sensor: cfg.Sensor, Tiers: cfg.Tiers, HDS: &hds.Server{}, Live: nopLive{}, Recorder: nopRecorder{}, StatePath: path})
	if err != nil {
		t.Fatal(err)
	}
	if k, n, err := c2.CameraKey(); err != nil || n != 0x1234_5678_9abc || len(k) != 32 {
		t.Fatalf("camera key not restored: %v %x", err, n)
	}
	id, _ := svc(c2, "8050").Char("8052").OnRead(nil)
	if r, _ := readTLV(id.([]byte)); r == nil {
		t.Fatal("key id")
	} else if n, _ := r.uint(1); n != 0x1234_5678_9abc {
		t.Fatalf("key id %x", n)
	}
	// No certificate yet: the camera asks to be provisioned.
	st := svc(c2, "8080").Char("8083").Get().([]byte)
	if len(st) != 3 || st[2] != 1 {
		t.Fatalf("certificate status %x, want needs-update", st)
	}
}

func TestNameUUIDIsStable(t *testing.T) {
	a, b := NameUUID("x"), NameUUID("x")
	if a != b || a == NameUUID("y") || a[6]>>4 != 5 {
		t.Fatalf("bad name uuid %s", a)
	}
}

func TestEmptySolicitStillSeals(t *testing.T) {
	empty, _ := readTLV(nil)
	if !sframeRequested(empty, 1) {
		t.Fatal("hubs send an empty solicit and still need a key")
	}
	var off, opt tlvWriter
	opt.u8(1, 0)
	off.bytes(1, opt)
	r, _ := readTLV(off)
	if sframeRequested(r, 1) {
		t.Fatal("an explicit SFrame off should be honoured")
	}
}
