package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeBackend struct{}

func (fakeBackend) Status() Status            { return Status{Version: "t", SetupURI: "X-HM://0081YCYEP1QJ8"} }
func (fakeBackend) ResetPairing() error       { return nil }
func (fakeBackend) Snapshot() ([]byte, error) { return []byte{0xFF, 0xD8}, nil }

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
