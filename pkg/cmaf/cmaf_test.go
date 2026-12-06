package cmaf

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abugeja/lintel/pkg/fmp4"
)

var (
	vps = []byte{0x40, 0x01, 0x0c, 0x01, 0xff, 0xff, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x5d, 0x95, 0x98, 0x09}
	sps = []byte{0x42, 0x01, 0x01, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x5d, 0xa0, 0x05, 0x02, 0x01, 0x69, 0x65, 0x95, 0x9a, 0x49, 0x32, 0xbc, 0x05, 0xa0, 0x20, 0x00, 0x00, 0x03, 0x00, 0x20, 0x00, 0x00, 0x03, 0x03, 0x21}
	pps = []byte{0x44, 0x01, 0xc1, 0x72, 0xb4, 0x62, 0x40}
)

func avcc(nal []byte) []byte { return append([]byte{0, 0, 0, byte(len(nal))}, nal...) }

type object struct {
	path, ctype, ua string
	proto           int
	body            []byte
}

func TestClipUpload(t *testing.T) {
	var mu sync.Mutex
	var got []object
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, object{r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("User-Agent"), r.ProtoMajor, b})
		mu.Unlock()
		if r.Method != http.MethodPut {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(201)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	camKey := bytes.Repeat([]byte{7}, 32)
	session := uint64(41)
	u := New(Config{
		Credentials: func() (Credentials, error) {
			return Credentials{PublishingURL: srv.URL + "/pp/", CameraKey: camKey, KeyNumber: 0x3a94c1f07be2}, nil
		},
		NextSession: func() (uint64, error) { session++; return session, nil },
		UserAgent:   "HKSV/3.0 Lintel-test (Axis; P1468-LE; 12.11.77)",
		Width:       640, Height: 360, PeakKbps: 190, AvgKbps: 180,
		Logf:   t.Logf,
		Client: func(Credentials) (*http.Client, error) { return srv.Client(), nil },
	})

	init, err := fmp4.Init(fmp4.Track{Width: 640, Height: 360, VPS: vps, SPS: sps, PPS: pps})
	if err != nil {
		t.Fatal(err)
	}
	tap := u.Tap(5)
	tap(true, init)
	t0 := time.Now().Add(-10 * time.Second).Truncate(time.Millisecond)
	var frags [][]byte
	for i := 0; i < 5; i++ {
		f, err := fmp4.Fragment(uint32(i+1), uint64(i)*180000, t0.Add(time.Duration(i)*2*time.Second), []fmp4.Sample{
			{AVCC: avcc([]byte{0x26, 0x01, byte(i)}), Duration: 90000, Key: true},
			{AVCC: avcc([]byte{0x02, 0x01, byte(i)}), Duration: 90000},
		})
		if err != nil {
			t.Fatal(err)
		}
		frags = append(frags, f)
		tap(false, f)
	}
	u.Start(900, fmp4.TimeToNTP(t0.Add(2*time.Second))) // fragment 2
	u.Stop(900, fmp4.TimeToNTP(t0.Add(8*time.Second)))  // ends after fragment 4
	u.Start(900, fmp4.TimeToNTP(t0.Add(2*time.Second))) // a repeat changes nothing

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 7 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	var paths []string
	for _, o := range got {
		paths = append(paths, o.path)
		if o.proto != 2 || !strings.HasPrefix(o.ua, "HKSV/3.0 ") {
			t.Errorf("%s over HTTP/%d with UA %q", o.path, o.proto, o.ua)
		}
	}
	want := []string{"/pp/session_42/index.m3u8", "/pp/session_42/high/index.m3u8", "/pp/session_42/high/high.init",
		"/pp/session_42/high/segment_1001.m4s", "/pp/session_42/high/segment_1002.m4s", "/pp/session_42/high/segment_1003.m4s",
		"/pp/session_42/high/index.m3u8"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Fatalf("objects:\n%s\nwant:\n%s", strings.Join(paths, "\n"), strings.Join(want, "\n"))
	}

	key, _ := ContentKey(camKey)
	kid := KeyID(0x3a94c1f07be2)
	if kid != "3a94c1f07be24000" {
		t.Fatalf("kid %s", kid)
	}
	for i, idx := range []int{3, 4, 5} {
		plain, err := Open(key, got[idx].body)
		if err != nil || !bytes.Equal(plain, frags[i+1]) {
			t.Fatalf("segment %d does not open to fragment %d: %v", 1001+i, i+1, err)
		}
		if got[idx].ctype != mimeSegment {
			t.Fatalf("segment content type %q", got[idx].ctype)
		}
	}
	if plain, err := Open(key, got[2].body); err != nil || !bytes.Equal(plain, init) {
		t.Fatal("init segment does not open")
	}

	mv := string(got[0].body)
	for _, line := range []string{"#EXT-X-VERSION:11", `#EXT-X-SESSION-KEY:METHOD=AES-256-GCM,URI="hksv3:3a94c1f07be24000.key"`,
		`RESOLUTION=640x360,CODECS="hvc1.1.6.L93`, "BANDWIDTH=190000,AVERAGE-BANDWIDTH=180000", "high/index.m3u8"} {
		if !strings.Contains(mv, line) {
			t.Fatalf("multivariant playlist lacks %q:\n%s", line, mv)
		}
	}
	// The sealed start opens to the first segment's time.
	i := strings.Index(mv, `encrypted-datetime.timestamp",VALUE="`)
	val := mv[i+len(`encrypted-datetime.timestamp",VALUE="`):]
	val = val[:strings.IndexByte(val, '"')]
	js, _ := base64.StdEncoding.DecodeString(val)
	var stamp struct{ Method, IV, Ciphertext, Tag, KID string }
	if err := json.Unmarshal(js, &stamp); err != nil || stamp.KID != kid || !strings.HasPrefix(string(js), `{"method":"AES-256-GCM","iv":`) {
		t.Fatalf("timestamp %s %v", js, err)
	}
	iv, _ := base64.StdEncoding.DecodeString(stamp.IV)
	ct, _ := base64.StdEncoding.DecodeString(stamp.Ciphertext)
	tag, _ := base64.StdEncoding.DecodeString(stamp.Tag)
	block, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCMWithNonceSize(block, 16)
	when, err := g.Open(nil, iv, append(ct, tag...), nil)
	if err != nil || string(when) != t0.Add(2*time.Second).UTC().Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("timestamp opens to %q %v, want %q", when, err, t0.Add(2*time.Second).UTC().Format("2006-01-02T15:04:05.000Z"))
	}

	closing := string(got[6].body)
	if !strings.Contains(closing, "#EXTINF:2.000000,\nsegment_1003.m4s\n#EXT-X-ENDLIST") ||
		strings.Index(closing, "#EXT-X-KEY") > strings.Index(closing, "#EXT-X-MAP") {
		t.Fatalf("closing playlist:\n%s", closing)
	}
	if opening := string(got[1].body); strings.Contains(opening, "EXTINF") || strings.Contains(opening, "ENDLIST") {
		t.Fatalf("opening playlist lists segments:\n%s", opening)
	}
}

func TestStartWithoutRecordingIsIgnored(t *testing.T) {
	u := New(Config{
		Credentials: func() (Credentials, error) { return Credentials{}, nil },
		NextSession: func() (uint64, error) { t.Fatal("no session should be used"); return 0, nil },
	})
	u.Start(1, fmp4.TimeToNTP(time.Now()))
}
