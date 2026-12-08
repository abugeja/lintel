package axis

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The event stream reconnects after every quiet spell; each attempt must not
// leave a goroutine behind while the long-lived context is still running.
func TestEventReconnectsDoNotLeak(t *testing.T) {
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		var cfg map[string]any
		_ = c.ReadJSON(&cfg) // events:configure
		_ = c.Close()        // then drop, as a quiet stream timing out would
	}))
	defer srv.Close()

	cam := &Camera{Host: strings.TrimPrefix(srv.URL, "http://"), Basic: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	attempt := func() {
		if err := cam.events(ctx, []string{"topic"}, func(Event) {}); err == nil {
			t.Fatal("events returned nil after the server closed")
		}
	}
	attempt() // warm up the dialer and server goroutines
	time.Sleep(50 * time.Millisecond)
	before := runtime.NumGoroutine()
	for range 20 {
		attempt()
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+2 {
		t.Fatalf("goroutines grew from %d to %d over 20 reconnects", before, n)
	}
}
