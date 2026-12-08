// Package web serves Lintel's settings page: pairing QR and code, live
// status, a preview and a pairing reset. All URLs are relative so the page
// works standalone and behind the Axis web interface's reverse proxy.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"runtime/pprof"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/abugeja/lintel/pkg/sysstat"
)

//go:embed static
var static embed.FS

// Scenario is an Object Analytics scenario the motion sensor can follow.
type Scenario struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Topic string `json:"topic"`
}

// Status is what the page shows.
type Status struct {
	Version        string     `json:"version"`
	Name           string     `json:"name"`
	Pin            string     `json:"pin"`
	SetupURI       string     `json:"setup_uri"`
	Paired         bool       `json:"paired"`
	PairingPending bool       `json:"pairing_pending"` // paired, but the controller has not finished adding it
	Sessions       int        `json:"sessions"`
	Viewers        int        `json:"viewers"`
	Remote         int        `json:"remote"`
	Audio          bool       `json:"audio"`
	StreamOK       bool       `json:"stream_ok"`
	StreamErr      string     `json:"stream_err,omitempty"`
	LastFrame      string     `json:"last_frame,omitempty"`
	Motion         bool       `json:"motion"`
	ActiveSources  []string   `json:"active_sources"`
	MotionTopics   []string   `json:"motion_topics"` // topics being watched
	MotionAll      bool       `json:"motion_all"`    // true: every scenario (no explicit choice)
	Scenarios      []Scenario `json:"scenarios"`
	FPS            int        `json:"fps"`       // frame rate of the 4K and 1080p tiers
	OnCamera       bool       `json:"on_camera"` // running as an ACAP (the Axis web interface is here)
	Tiers          []Tier     `json:"tiers"`
	Events         []Event    `json:"events"` // recent motion events, newest first
	Uptime         string     `json:"uptime"`
	MemoryMB       float64    `json:"memory_mb"`
	Goroutines     int        `json:"goroutines"`

	// Camera load, on Linux only. CPU figures are percentages of the whole
	// camera (all cores together = 100) over the last few seconds.
	CameraCPU       float64         `json:"camera_cpu"`
	LintelCPU       float64         `json:"lintel_cpu"`
	CameraMemFreeMB float64         `json:"camera_mem_free_mb"`
	System          *sysstat.Sample `json:"system,omitempty"` // raw counters
}

// Tier is a stream the camera encodes for Apple Home.
type Tier struct {
	Name    string `json:"name"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	FPS     int    `json:"fps"`
	MaxKbps int    `json:"max_kbps"`
}

// Event is a motion event and what Apple Home did with it.
type Event struct {
	Start       string   `json:"start"`         // RFC 3339
	End         string   `json:"end,omitempty"` // empty while motion goes on
	Sources     []string `json:"sources"`       // topics that fired
	Verdict     string   `json:"verdict"`       // "", "record" (hub wants it) or "skip"
	Upload      string   `json:"upload"`        // "", "uploading", "uploaded" or "failed"
	UploadErr   string   `json:"upload_err,omitempty"`
	ClipSeconds float64  `json:"clip_seconds,omitempty"`
	NoHub       bool     `json:"no_hub,omitempty"` // no home hub was connected when it began
}

// Backend is implemented by the app.
type Backend interface {
	Status() Status
	ResetPairing() error
	Snapshot() ([]byte, error)
	// SetMotionTopics chooses what triggers motion; empty means every
	// Object Analytics scenario.
	SetMotionTopics(topics []string) error
}

// LogSource is implemented by a backend that keeps its recent log.
type LogSource interface {
	Logs(filter string) []string
}

// Options adjust the handler.
type Options struct {
	// CheckHost refuses requests whose Host is not an IP address, localhost,
	// a single-label or .local name, or one of Hosts. It stops DNS
	// rebinding: a web page that points its own domain at this address to
	// read the setup code or reset pairing. Use it when nothing else
	// authenticates the page (not behind the camera's reverse proxy).
	CheckHost bool
	Hosts     []string
}

// Handler returns the page's HTTP handler.
func Handler(b Backend, opts ...Options) http.Handler {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(mustSub()))
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(b.Status())
	})
	mux.HandleFunc("GET /qr.png", func(w http.ResponseWriter, r *http.Request) {
		png, err := qrcode.Encode(b.Status().SetupURI, qrcode.Medium, 512)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(png)
	})
	mux.HandleFunc("GET /snapshot.jpg", func(w http.ResponseWriter, r *http.Request) {
		img, err := b.Snapshot()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(img)
	})
	mux.HandleFunc("POST /api/reset-pairing", func(w http.ResponseWriter, r *http.Request) {
		// Same-origin only: a form on another site cannot set this header.
		if r.Header.Get("X-Lintel") != "1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if err := b.ResetPairing(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if ls, ok := b.(LogSource); ok {
		mux.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			for _, l := range ls.Logs(r.URL.Query().Get("q")) {
				_, _ = io.WriteString(w, l+"\n")
			}
		})
	}
	// Goroutines grouped by stack, for chasing leaks on a running camera.
	// Stacks only: no keys or other values.
	mux.HandleFunc("GET /api/debug/goroutines", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = pprof.Lookup("goroutine").WriteTo(w, 1)
	})
	mux.HandleFunc("POST /api/motion-topics", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Lintel") != "1" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var body struct {
			Topics []string `json:"topics"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := b.SetMotionTopics(body.Topics); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	h := securityHeaders(stripProxyPrefix(mux))
	if o.CheckHost {
		h = hostCheck(h, o.Hosts)
	}
	return h
}

func hostCheck(h http.Handler, extra []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowedHost(r.Host, extra) {
			http.Error(w, "unknown host; add it to web_hosts", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// allowedHost accepts names a public DNS domain cannot stand in for.
func allowedHost(hostport string, extra []string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	host = strings.TrimSuffix(host, ".")
	switch {
	case host == "":
		return false
	case net.ParseIP(host) != nil, host == "localhost", strings.HasSuffix(host, ".localhost"),
		strings.HasSuffix(host, ".local"), !strings.Contains(host, "."):
		return true
	}
	for _, e := range extra {
		if strings.EqualFold(strings.TrimSuffix(e, "."), host) {
			return true
		}
	}
	return false
}

// proxyPrefix is where the Axis web server mounts the app's reverse proxy
// (manifest apiPath "ui"); it forwards the full path, prefix included.
const proxyPrefix = "/local/lintel/ui"

func stripProxyPrefix(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := strings.CutPrefix(r.URL.Path, proxyPrefix); ok {
			r = r.Clone(r.Context())
			if p == "" {
				p = "/"
			}
			r.URL.Path, r.URL.RawPath = p, ""
		}
		h.ServeHTTP(w, r)
	})
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'")
		h.ServeHTTP(w, r)
	})
}

func mustSub() fs.FS {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	return sub
}

// Serve listens on addr until ctx ends.
func Serve(ctx context.Context, addr string, b Backend, opts ...Options) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: Handler(b, opts...), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
