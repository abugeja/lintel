package securevideo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/hap"
	gohds "github.com/AlexxIT/go2rtc/pkg/hap/hds"

	"github.com/abugeja/lintel/pkg/hapsrv"
	"github.com/abugeja/lintel/pkg/hds"
	"github.com/abugeja/lintel/pkg/opack"
)

// clipRecorder writes a fake clip: init plus two fragments, then waits.
type clipRecorder struct{}

func (clipRecorder) Record(st *hds.SendStream, _ SelectedRecording) {
	_ = st.WriteInit([]byte("ftyp-moov"))
	_ = st.WriteFragment([]byte("prft-moof-mdat-1"), false)
	_ = st.WriteFragment([]byte("prft-moof-mdat-2"), false)
	<-st.Done()
}

type hub struct {
	t   *testing.T
	c   *hap.Client
	ids map[string]uint64 // "service/char" -> iid
}

func (h *hub) put(body string) (int, map[string]any) {
	h.t.Helper()
	res, err := h.c.Put("/characteristics", "application/hap+json", strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	var v map[string]any
	_ = json.Unmarshal(b, &v)
	return res.StatusCode, v
}

func (h *hub) write(svc, char string, value []byte, wantResp bool) []byte {
	h.t.Helper()
	iid, ok := h.ids[svc+"/"+char]
	if !ok {
		h.t.Fatalf("no characteristic %s/%s", svc, char)
	}
	code, v := h.put(fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":%q,"r":%v}]}`,
		iid, base64.StdEncoding.EncodeToString(value), wantResp))
	if !wantResp {
		if code != 204 {
			h.t.Fatalf("write %s/%s: status %d %v", svc, char, code, v)
		}
		return nil
	}
	item := v["characteristics"].([]any)[0].(map[string]any)
	if item["status"].(float64) != 0 {
		h.t.Fatalf("write %s/%s: %v", svc, char, item)
	}
	b, _ := base64.StdEncoding.DecodeString(item["value"].(string))
	return b
}

func (h *hub) writeU8(svc, char string, v int) {
	h.t.Helper()
	code, body := h.put(fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":%d}]}`, h.ids[svc+"/"+char], v))
	if code != 204 {
		h.t.Fatalf("write %s/%s: %d %v", svc, char, code, body)
	}
}

func TestEndToEndLikeAHomeHub(t *testing.T) {
	dir := t.TempDir()
	data := &hds.Server{Logf: t.Logf}
	jpeg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{7}, 1000)...)
	ctl, err := New(Config{
		Name: "Front", Manufacturer: "Axis", Model: "P1468-LE", Serial: "s", Firmware: "1",
		Sensor:     Sensor{UUID: NameUUID("e2e"), Width: 3840, Height: 2160, Type: 1, Intent: 1},
		VideoCodec: CodecH265, VideoPayloadType: 99,
		Tiers: []VideoTier{{ID: 1, Quality: QualityHigh, Width: 3840, Height: 2160, FrameRate: 30, AvgBitrate: 4500, PeakBitrate: 5000}},
		Recording: RecordingOptions{PrebufferMs: 8000, FragmentMs: 4000, Triggers: TriggerMotion,
			Profiles: []uint8{ProfileMain}, Levels: []uint8{Level40}, Resolutions: [][3]uint16{{1920, 1080, 30}},
			AudioCodec: AudioAACLC, AudioRates: []uint8{Rate32k}, AudioChannels: 1},
		HDS: data, Live: nopLive{}, Recorder: clipRecorder{},
		Snapshot:  func() ([]byte, error) { return jpeg, nil },
		StatePath: filepath.Join(dir, "sv.json"),
		Logf:      t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := hapsrv.New(hapsrv.Config{Name: "Front", Model: "P1468-LE", Pin: "031-45-154",
		StatePath: filepath.Join(dir, "hap.json"), Accessory: ctl.Accessory(), Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = data.Listen(ctx) }()
	go func() { _ = srv.Serve(ctx) }()
	for srv.Port() == 0 || data.Port() == 0 {
		time.Sleep(10 * time.Millisecond)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", srv.Port())
	paired, err := hap.Pair(fmt.Sprintf("homekit://%s?device_id=%s&pin=03145154", addr, srv.DeviceID()))
	if err != nil {
		t.Fatal(err)
	}
	_ = paired.Close()
	c := &hap.Client{DeviceAddress: addr, DeviceID: srv.DeviceID(), DevicePublic: paired.DevicePublic,
		ClientID: paired.ClientID, ClientPrivate: paired.ClientPrivate}
	if err := c.Dial(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := &hub{t: t, c: c, ids: map[string]uint64{}}

	// 1. The accessory database is well formed and linked the way hubs expect.
	res, err := c.Get("/accessories")
	if err != nil {
		t.Fatal(err)
	}
	var db struct {
		Accessories []struct {
			Services []struct {
				IID    uint64   `json:"iid"`
				Type   string   `json:"type"`
				Linked []uint64 `json:"linked"`
				Chars  []struct {
					IID   uint64           `json:"iid"`
					Type  string           `json:"type"`
					Perms []string         `json:"perms"`
					Value *json.RawMessage `json:"value"`
				} `json:"characteristics"`
			} `json:"services"`
		} `json:"accessories"`
	}
	if err := json.NewDecoder(res.Body).Decode(&db); err != nil {
		t.Fatal(err)
	}
	svcIID := map[string]uint64{}
	for _, s := range db.Accessories[0].Services {
		svcIID[s.Type] = s.IID
		for _, ch := range s.Chars {
			h.ids[s.Type+"/"+ch.Type] = ch.IID
			// iOS refuses an accessory whose readable characteristics lack a
			// value ("Accessory out of compliance").
			readable := slices.Contains(ch.Perms, "pr")
			if readable != (ch.Value != nil) {
				t.Errorf("%s/%s (iid %d) perms %v: value present = %v", s.Type, ch.Type, ch.IID, ch.Perms, ch.Value != nil)
			}
		}
	}
	for _, s := range db.Accessories[0].Services {
		if s.Type == "8031" {
			if len(s.Linked) != 2 || s.Linked[0] != svcIID["8033"] || s.Linked[1] != svcIID["129"] {
				t.Fatalf("RTP service links %v", s.Linked)
			}
		}
		if s.Type == "204" && (len(s.Linked) != 2 || s.Linked[0] != svcIID["129"] || s.Linked[1] != svcIID["85"]) {
			t.Fatalf("recording service links %v", s.Linked)
		}
	}

	// 2. The hub selects a recording configuration.
	h.write("204", "209", selectedHub(), false)

	// 3. HDS transport setup, with write-response.
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	var req tlvWriter
	req.u8(1, 0)
	req.u8(2, 0)
	req.bytes(3, salt)
	resp := h.write("129", "131", req, true)
	r, err := readTLV(resp)
	if err != nil {
		t.Fatal(err)
	}
	params, _ := r.get(2)
	pr, _ := readTLV(params)
	portB, _ := pr.get(1)
	accSalt, _ := r.get(3)
	if len(accSalt) != 32 {
		t.Fatalf("setup response %x", resp)
	}
	nc, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", binary.LittleEndian.Uint16(portB)))
	if err != nil {
		t.Fatal(err)
	}
	hc, ok := c.Conn.(*hap.Conn)
	if !ok {
		t.Fatalf("client conn is %T", c.Conn)
	}
	stream, err := gohds.NewConn(nc, hc.SharedKey, string(append(salt, accSalt...)), true)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	send := func(header, msg map[string]any) {
		hb, _ := opack.Marshal(header)
		mb, _ := opack.Marshal(msg)
		if _, err := stream.Write(append(append([]byte{byte(len(hb))}, hb...), mb...)); err != nil {
			t.Fatal(err)
		}
	}
	buf := make([]byte, 1<<20)
	recv := func() (map[string]any, map[string]any) {
		_ = stream.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, err := stream.Read(buf)
		if err != nil {
			t.Fatalf("hds read: %v", err)
		}
		hv, _ := opack.Unmarshal(buf[1 : 1+int(buf[0])])
		mv, _ := opack.Unmarshal(buf[1+int(buf[0]) : n])
		return hv.(map[string]any), mv.(map[string]any)
	}
	send(map[string]any{"protocol": "control", "request": "hello", "id": opack.Int64(1)}, map[string]any{})
	if hdr, _ := recv(); hdr["status"] != int64(0) {
		t.Fatalf("hello %v", hdr)
	}

	// 4. Recording is refused while it is switched off in the Home app...
	open := func(id int64, typ string, sid int) (map[string]any, map[string]any) {
		send(map[string]any{"protocol": "dataSend", "request": "open", "id": opack.Int64(id)},
			map[string]any{"target": "controller", "type": typ, "streamId": sid, "reason": "motion"})
		return recv()
	}
	if _, m := open(2, hds.TypeRecording, 1); m["status"] != int64(hds.ReasonNotAllowed) {
		t.Fatalf("recording while off should be refused, got %v", m)
	}

	// ...and accepted once the hub enables it.
	h.writeU8("204", "B0", 1)
	if hdr, m := open(3, hds.TypeRecording, 2); hdr["status"] != int64(0) || m["status"] != int64(0) {
		t.Fatalf("open recording: %v %v", hdr, m)
	}
	var kinds []string
	for range 3 {
		_, m := recv()
		p := m["packets"].([]any)[0].(map[string]any)
		kinds = append(kinds, p["metadata"].(map[string]any)["dataType"].(string))
	}
	if strings.Join(kinds, ",") != "mediaInitialization,mediaFragment,mediaFragment" {
		t.Fatalf("clip %v", kinds)
	}
	send(map[string]any{"protocol": "dataSend", "event": "close"}, map[string]any{"streamId": 2, "reason": 0})

	// 5. iOS 27 snapshot over HDS.
	if hdr, _ := open(4, hds.TypeSnapshot, 3); hdr["status"] != int64(0) {
		t.Fatalf("open snapshot: %v", hdr)
	}
	_, m := recv()
	p := m["packets"].([]any)[0].(map[string]any)
	if p["metadata"].(map[string]any)["dataType"] != "image" || !bytes.Equal(p["data"].([]byte), jpeg) || m["endOfStream"] != true {
		t.Fatalf("snapshot event %v", p["metadata"])
	}

	// 6. Motion reaches the hub as an event on the motion sensor.
	h.put(fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"ev":true}]}`, h.ids["85/22"]))
	ctl.SetMotion(true)
	_ = c.Conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	ev := make([]byte, 4096)
	n, err := c.Conn.Read(ev)
	if err != nil || !strings.Contains(string(ev[:n]), "EVENT/1.0") || !strings.Contains(string(ev[:n]), `"value":true`) {
		t.Fatalf("motion event: %v %q", err, ev[:n])
	}
}
