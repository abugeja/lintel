package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeBackend struct{}

func (fakeBackend) Status() Status            { return Status{Version: "t", SetupURI: "X-HM://0081YCYEP1QJ8"} }
func (fakeBackend) ResetPairing() error       { return nil }
func (fakeBackend) Snapshot() ([]byte, error) { return []byte{0xFF, 0xD8}, nil }
func (fakeBackend) SetMotionTopics(t []string) error {
	if len(t) == 1 && t[0] == "fail" {
		return errors.New("fail")
	}
	return nil
}

func TestMotionTopicsAPI(t *testing.T) {
	h := Handler(fakeBackend{})
	for _, c := range []struct {
		body, hdr string
		want      int
	}{
		{`{"topics":["a"]}`, "1", 204},
		{`{"topics":[]}`, "1", 204},
		{`{"topics":["a"]}`, "", 403},
		{`nope`, "1", 400},
		{`{"topics":["fail"]}`, "1", 500},
	} {
		req := httptest.NewRequest(http.MethodPost, "/local/lintel/ui/api/motion-topics", strings.NewReader(c.body))
		if c.hdr != "" {
			req.Header.Set("X-Lintel", c.hdr)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: %d, want %d", c.body, rec.Code, c.want)
		}
	}
}

func TestRoutesDirectAndBehindAxisProxy(t *testing.T) {
	h := Handler(fakeBackend{})
	for _, prefix := range []string{"", "/local/lintel/ui"} {
		for path, want := range map[string]string{
			"/api/status": `"version":"t"`,
			"/":           "<title>Lintel</title>",
			"/style.css":  "--accent",
		} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, prefix+path, nil))
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("%s%s: %d %q", prefix, path, rec.Code, rec.Body.String()[:min(80, rec.Body.Len())])
			}
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/reset-pairing", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("reset without header should be forbidden, got %d", rec.Code)
	}
}
