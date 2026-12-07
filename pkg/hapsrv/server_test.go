package hapsrv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/hap"
)

const testPin = "031-45-154"

type fixture struct {
	srv    *Server
	echo   *Characteristic
	toggle *Characteristic
	timed  *Characteristic
	client *hap.Client
}

func newFixture(t *testing.T) *fixture { t.Helper(); return newFixtureWith(t, 0) }

func newFixtureWith(t *testing.T, pending time.Duration) *fixture {
	t.Helper()
	f := &fixture{}

	f.echo = &Characteristic{
		Type: "8053", Format: FormatTLV8,
		Perms: []string{PermRead, PermWrite, PermWriteResponse},
		OnWrite: func(sess *Session, v any, wantResponse bool) (any, error) {
			b := v.([]byte)
			out := make([]byte, len(b))
			for i := range b {
				out[i] = b[len(b)-1-i]
			}
			if len(sess.SharedKey()) != 32 {
				return nil, fmt.Errorf("no session key")
			}
			return out, nil
		},
	}
	f.toggle = &Characteristic{
		Type: "8041", Format: FormatBool, Value: false,
		Perms: []string{PermRead, PermWrite, PermEvents},
	}
	f.timed = &Characteristic{
		Type: "8051", Format: FormatTLV8,
		Perms: []string{PermWrite, PermTimedWrite},
	}
	acc := &Accessory{Services: []*Service{
		{Type: "3E", Chars: []*Characteristic{
			{Type: "23", Format: FormatString, Value: "Lintel Test", Perms: []string{PermRead}},
		}},
		{Type: "8033", Primary: true, Chars: []*Characteristic{f.echo, f.toggle, f.timed}},
	}}

	srv, err := New(Config{
		Name: "Lintel Test", Model: "test", Pin: testPin,
		StatePath: filepath.Join(t.TempDir(), "state.json"),
		Accessory: acc, PendingTimeout: pending,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx) }()
	for srv.Port() == 0 {
		time.Sleep(10 * time.Millisecond)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", srv.Port())
	paired, err := hap.Pair(fmt.Sprintf("homekit://%s?device_id=%s&pin=%s", addr, srv.DeviceID(), strings.ReplaceAll(testPin, "-", "")))
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	_ = paired.Close()

	client := &hap.Client{
		DeviceAddress: addr,
		DeviceID:      srv.DeviceID(),
		DevicePublic:  paired.DevicePublic,
		ClientID:      paired.ClientID,
		ClientPrivate: paired.ClientPrivate,
	}
	if err := client.Dial(); err != nil {
		t.Fatalf("verify: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	f.client = client
	return f
}

func (f *fixture) put(t *testing.T, body string) (int, map[string]any) {
	t.Helper()
	res, err := f.client.Put("/characteristics", mimeHAP, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	var v map[string]any
	if len(b) > 0 {
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("bad json %q: %v", b, err)
		}
	}
	return res.StatusCode, v
}

func TestPairAndAccessories(t *testing.T) {
	f := newFixture(t)
	if !f.srv.Paired() {
		t.Fatal("server should be paired")
	}
	res, err := f.client.Get("/accessories")
	if err != nil {
		t.Fatal(err)
	}
	var db struct {
		Accessories []jsonAccessory `json:"accessories"`
	}
	if err := json.NewDecoder(res.Body).Decode(&db); err != nil {
		t.Fatal(err)
	}
	if len(db.Accessories) != 1 || len(db.Accessories[0].Services) != 2 {
		t.Fatalf("unexpected db: %+v", db)
	}
	if got := db.Accessories[0].Services[1].Chars[0].IID; got != f.echo.IID() {
		t.Fatalf("iid mismatch: %d vs %d", got, f.echo.IID())
	}
}

func TestWriteResponse(t *testing.T) {
	f := newFixture(t)
	in := base64.StdEncoding.EncodeToString([]byte{1, 2, 3})
	code, v := f.put(t, fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":%q,"r":true}]}`, f.echo.IID(), in))
	if code != http.StatusMultiStatus {
		t.Fatalf("want 207, got %d", code)
	}
	item := v["characteristics"].([]any)[0].(map[string]any)
	got, _ := base64.StdEncoding.DecodeString(item["value"].(string))
	if !bytes.Equal(got, []byte{3, 2, 1}) || item["status"].(float64) != 0 {
		t.Fatalf("bad write-response: %v", item)
	}
}

func TestPlainWriteIs204AndEventsReachSubscribers(t *testing.T) {
	f := newFixture(t)
	code, _ := f.put(t, fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"ev":true}]}`, f.toggle.IID()))
	if code != http.StatusNoContent {
		t.Fatalf("subscribe: want 204, got %d", code)
	}
	// A write from this session must not echo back as an event to itself...
	code, _ = f.put(t, fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":1}]}`, f.toggle.IID()))
	if code != http.StatusNoContent || f.toggle.Get() != true {
		t.Fatalf("write: code %d value %v", code, f.toggle.Get())
	}
	// ...but a change made by the accessory must.
	f.toggle.Set(false, nil)
	_ = f.client.Conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	res, err := hap.ReadResponse(bufio.NewReader(f.client.Conn), nil)
	if err != nil {
		t.Fatalf("no event received: %v", err)
	}
	ev, _ := io.ReadAll(res.Body)
	if res.Proto != hap.ProtoEvent || !strings.Contains(string(ev), fmt.Sprintf(`"iid":%d`, f.toggle.IID())) || !strings.Contains(string(ev), `"value":false`) {
		t.Fatalf("unexpected event %s %s", res.Proto, ev)
	}
}

func TestReadErrorsAndMultiStatus(t *testing.T) {
	f := newFixture(t)
	res, err := f.client.Get(fmt.Sprintf("/characteristics?id=1.%d,1.%d,1.999", f.toggle.IID(), f.timed.IID()))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusMultiStatus {
		t.Fatalf("want 207, got %d", res.StatusCode)
	}
	b, _ := io.ReadAll(res.Body)
	for _, want := range []string{`"status":0`, fmt.Sprintf(`"status":%d`, StatusWriteOnly), fmt.Sprintf(`"status":%d`, StatusNotFound)} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
}

func TestTimedWrite(t *testing.T) {
	f := newFixture(t)
	res, err := f.client.Put("/prepare", mimeHAP, strings.NewReader(`{"ttl":2000,"pid":77}`))
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("prepare: %v %v", err, res)
	}
	_, _ = io.ReadAll(res.Body)
	val := base64.StdEncoding.EncodeToString([]byte{9})
	code, _ := f.put(t, fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":%q}],"pid":77}`, f.timed.IID(), val))
	if code != http.StatusNoContent {
		t.Fatalf("timed write: want 204, got %d", code)
	}
	// The pid is single-use.
	code, _ = f.put(t, fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":%q}],"pid":77}`, f.timed.IID(), val))
	if code != http.StatusMultiStatus {
		t.Fatalf("replayed pid: want 207, got %d", code)
	}
}

func (f *fixture) pairAgain() error {
	_, err := hap.Pair(fmt.Sprintf("homekit://127.0.0.1:%d?device_id=%s&pin=%s", f.srv.Port(), f.srv.DeviceID(), strings.ReplaceAll(testPin, "-", "")))
	return err
}

func TestSecondPairSetupRefusedOnceConfirmed(t *testing.T) {
	f := newFixture(t)
	if !f.srv.PairingPending() {
		t.Fatal("a fresh pairing should be pending")
	}
	if code, _ := f.put(t, fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":true}]}`, f.toggle.IID())); code != http.StatusNoContent {
		t.Fatalf("write: %d", code)
	}
	if f.srv.PairingPending() {
		t.Fatal("a write should confirm the pairing")
	}
	if f.pairAgain() == nil {
		t.Fatal("second pair-setup should be refused")
	}
}

// iOS pairs, reads /accessories, refuses the accessory and walks away: the
// next attempt must not need a manual reset.
func TestUnusedPairingIsReplaced(t *testing.T) {
	f := newFixture(t)
	if err := f.pairAgain(); err != nil {
		t.Fatalf("retry after an unfinished pairing: %v", err)
	}
	for i := 0; len(f.srv.store.snapshot().Pairings) != 1; i++ {
		if i > 100 {
			t.Fatalf("%d pairings, want 1", len(f.srv.store.snapshot().Pairings))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUnusedPairingExpires(t *testing.T) {
	f := newFixtureWith(t, 2*time.Second)
	for i := 0; f.srv.Paired(); i++ {
		if i > 100 {
			t.Fatal("unused pairing was not dropped")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPairingsListAndDelete(t *testing.T) {
	f := newFixture(t)
	other := hap.GenerateKey()
	if err := f.client.PairingsAdd("other-controller", other[32:], false); err != nil {
		t.Fatalf("add pairing: %v", err)
	}
	if len(f.srv.store.snapshot().Pairings) != 2 {
		t.Fatal("pairing not stored")
	}
	if err := f.client.DeletePairing("other-controller"); err != nil {
		t.Fatalf("delete pairing: %v", err)
	}
	if len(f.srv.store.snapshot().Pairings) != 1 {
		t.Fatal("pairing not removed")
	}
}

func TestStatePersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	a, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = a.addPairing(Pairing{ID: "x", Public: make([]byte, 32), Admin: true})
	b, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if b.snapshot().DeviceID != a.snapshot().DeviceID || !b.paired() {
		t.Fatal("state did not persist")
	}
	n1, _ := b.syncConfigNumber([]byte("db1"))
	n2, _ := b.syncConfigNumber([]byte("db1"))
	n3, _ := b.syncConfigNumber([]byte("db2"))
	if n1 != n2 || n3 != n2+1 {
		t.Fatalf("config number: %d %d %d", n1, n2, n3)
	}
}

func TestSetupURI(t *testing.T) {
	// Known-good vector (HAP-NodeJS / spec examples): category 8 (switch),
	// IP flag, code 841-31-633, setup id 1QJ8.
	if got := setupURI("841-31-633", "1QJ8", 8); got != "X-HM://0081YCYEP1QJ8" {
		t.Fatalf("setup uri %s", got)
	}
}

func TestTLVFragments(t *testing.T) {
	long := bytes.Repeat([]byte{7}, 300)
	enc := tlvEncode(tlvItem{1, long}, tlvItem{2, []byte{1}})
	items, err := tlvDecode(enc)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || !bytes.Equal(items[0].val, long) {
		t.Fatalf("fragments not joined: %d items", len(items))
	}
}

func TestPortReusedAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	acc := func() *Accessory {
		return &Accessory{Services: []*Service{{Type: "3E", Chars: []*Characteristic{
			{Type: "23", Format: FormatString, Value: "x", Perms: []string{PermRead}}}}}}
	}
	start := func() (*Server, context.CancelFunc, chan struct{}) {
		srv, err := New(Config{Name: "x", Model: "x", Pin: testPin, StatePath: path, Accessory: acc()})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { _ = srv.Serve(ctx); close(done) }()
		for i := 0; srv.Port() == 0 && i < 100; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		return srv, cancel, done
	}
	a, stop, done := start()
	port := a.Port()
	stop()
	<-done
	b, stop2, _ := start()
	defer stop2()
	if port == 0 || b.Port() != port {
		t.Fatalf("port %d after restart, want %d", b.Port(), port)
	}
}

func (f *fixture) pairWith(pin string) error {
	_, err := hap.Pair(fmt.Sprintf("homekit://127.0.0.1:%d?device_id=%s&pin=%s", f.srv.Port(), f.srv.DeviceID(), pin))
	return err
}

// Guessing the setup code: wrong codes leave an unfinished pairing alone,
// and after backoffAfter failures even the right code must wait.
func TestWrongSetupCodesBackOff(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < backoffAfter; i++ {
		if f.pairWith("11122333") == nil {
			t.Fatal("a wrong setup code paired")
		}
	}
	if !f.srv.PairingPending() {
		t.Fatal("failed attempts must not drop the unfinished pairing")
	}
	if f.pairAgain() == nil {
		t.Fatal("the right code should wait out the backoff")
	}
	f.srv.failMu.Lock()
	n := f.srv.setupFails
	f.srv.nextSetup = time.Time{} // skip the wait
	f.srv.failMu.Unlock()
	if n != backoffAfter {
		t.Fatalf("%d failures counted, want %d (a refused attempt is not a guess)", n, backoffAfter)
	}
	if err := f.pairAgain(); err != nil {
		t.Fatalf("after the wait: %v", err)
	}
	// The accessory stores the pairing after its last pair-setup reply.
	for i := 0; len(f.srv.store.snapshot().Pairings) != 1; i++ {
		if i > 100 {
			t.Fatalf("%d pairings, want 1", len(f.srv.store.snapshot().Pairings))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSetupRefusedAfterMaxTries(t *testing.T) {
	f := newFixture(t)
	f.srv.failMu.Lock()
	f.srv.setupFails = maxSetupFailures
	f.srv.failMu.Unlock()
	if f.pairAgain() == nil {
		t.Fatal("pair-setup allowed after the maximum failures")
	}
	if err := f.srv.ResetPairing(); err != nil {
		t.Fatal(err)
	}
	if err := f.pairAgain(); err != nil {
		t.Fatalf("a pairing reset should allow pair-setup again: %v", err)
	}
}
