// Command lintel turns an Axis camera into an Apple Home secure video camera:
// 4K HEVC live view and HomeKit Secure Video recording, straight from the
// camera's own encoder.
//
//	lintel -config lintel.json
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/cmaf"
	"github.com/abugeja/lintel/pkg/hapsrv"
	"github.com/abugeja/lintel/pkg/hds"
	"github.com/abugeja/lintel/pkg/live"
	"github.com/abugeja/lintel/pkg/recorder"
	"github.com/abugeja/lintel/pkg/securevideo"
	"github.com/abugeja/lintel/pkg/sysstat"
	"github.com/abugeja/lintel/pkg/web"
	"github.com/abugeja/lintel/pkg/webrtc"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// Tier ids advertised to HomeKit, and the camera encodings that serve them.
const (
	tierHigh   = 1
	tierMedium = 2
	tierLow    = 3
)

func main() {
	cfgPath := flag.String("config", "lintel.json", "settings file")
	onCamera := flag.Bool("acap", false, "run as an ACAP app on the camera (settings from app parameters)")
	debug := flag.Bool("debug", false, "log every HomeKit request (for troubleshooting)")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	logs.out = os.Stderr
	log.SetOutput(logs)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds | log.Lmsgprefix)
	log.SetPrefix("lintel: ")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var cfg *Config
	var err error
	if *onCamera {
		cfg, err = acapConfig(ctx)
	} else {
		cfg, err = loadConfig(*cfgPath)
	}
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	cfg.Debug = cfg.Debug || *debug
	cfg.onCamera = *onCamera
	if err := run(ctx, cfg); err != nil {
		log.Fatal(err)
	}
}

// app holds the running pieces and the state the settings page shows.
type app struct {
	cfg  *Config
	cam  *axis.Camera
	hap  *hapsrv.Server
	sv   *securevideo.Controller
	live *live.Server
	rtc  *webrtc.Server
	rec  *recorder.Recorder

	mu           sync.Mutex
	streamOK     bool
	streamErr    string
	lastFrame    time.Time
	motion       bool
	motionSince  time.Time
	sources      map[string]bool
	started      time.Time
	scenarios    []axis.Scenario
	motionCancel context.CancelFunc
	sys          sysstat.Sample // latest reading
	cpu          sysstat.Rate   // over the last sampling interval
	events       []*event       // recent motion events, oldest first
	tiers        []web.Tier     // what the camera encodes, for the page
}

func run(ctx context.Context, cfg *Config) error {
	a := &app{cfg: cfg, sources: map[string]bool{}, started: time.Now()}
	a.cam = &axis.Camera{Host: cfg.Camera.Host, User: cfg.Camera.User, Password: cfg.Camera.Password,
		RTSPHosts: cfg.Camera.RTSPHosts, Basic: cfg.Camera.Basic}

	fps := cfg.FPS
	camTiers := map[uint32]axis.Tier{
		tierHigh:   {Width: 3840, Height: 2160, FPS: fps, MaxKbps: 5000, GOP: 2 * fps},
		tierMedium: {Width: 1920, Height: 1080, FPS: fps, MaxKbps: 1800, GOP: 2 * fps},
		tierLow:    {Width: 640, Height: 360, FPS: 15, MaxKbps: 190, GOP: 30},
	}
	for _, t := range []struct {
		id   uint32
		name string
	}{{tierHigh, "High"}, {tierMedium, "Medium"}, {tierLow, "Low"}} {
		ct := camTiers[t.id]
		a.tiers = append(a.tiers, web.Tier{Name: t.name, Width: ct.Width, Height: ct.Height, FPS: ct.FPS, MaxKbps: ct.MaxKbps})
	}
	// Advertised tiers use the frame rates in Apple's guide; iOS reads the real
	// rate from the stream.
	hkTiers := []securevideo.VideoTier{
		{ID: tierHigh, Quality: securevideo.QualityHigh, Width: 3840, Height: 2160, FrameRate: 30, AvgBitrate: 4500, PeakBitrate: 5000},
		{ID: tierMedium, Quality: securevideo.QualityMedium, Width: 1920, Height: 1080, FrameRate: 30, AvgBitrate: 1700, PeakBitrate: 1800},
		{ID: tierLow, Quality: securevideo.QualityLow, Width: 640, Height: 360, FrameRate: 15, AvgBitrate: 180, PeakBitrate: 190},
	}

	var err error
	a.live, err = live.New(a.cam, camTiers, 99)
	if err != nil {
		return err
	}
	a.live.Logf = log.Printf
	a.live.Audio = cfg.Audio

	a.rec = recorder.New(12*time.Second, 3840, 2160)
	a.rec.Logf = log.Printf

	// Remote viewing: 1080p, plus a small layer Apple's relay can switch to on
	// slow links such as mobile data. Both are encoded by the camera.
	a.rtc, err = webrtc.New(a.cam, webrtc.Options{
		Layers: []webrtc.Layer{
			// RIDs are the tier identifiers WebRTC Supported Video Stream
			// Tiers advertises.
			{RID: fmt.Sprint(tierMedium), Tier: camTiers[tierMedium], MaxKbps: 1800},
			{RID: fmt.Sprint(tierLow), Tier: camTiers[tierLow], MaxKbps: 190},
		},
		Audio: cfg.Audio,
	})
	if err != nil {
		return err
	}
	a.rtc.Logf = log.Printf

	data := &hds.Server{Logf: log.Printf}
	sensor := securevideo.NameUUID("lintel-sensor:" + cfg.Camera.Serial)
	// iOS 27: the camera uploads its own clips to the publishing point the
	// hub provisioned, following the hub's upload commands.
	up := cmaf.New(cmaf.Config{
		Credentials: func() (cmaf.Credentials, error) {
			cr := a.sv.Credentials()
			if !cr.Provisioned() || cr.PrivateKeyPEM == "" {
				return cmaf.Credentials{}, errors.New("the home hub hasn't provisioned this camera for recording yet")
			}
			key, n, err := a.sv.CameraKey()
			if err != nil {
				return cmaf.Credentials{}, err
			}
			return cmaf.Credentials{Certificate: cr.Certificate, CA: cr.CA, PrivateKeyPEM: cr.PrivateKeyPEM,
				PublishingURL: cr.PublishingURL, PublishingCAs: cr.PublishingCAs, CameraKey: key, KeyNumber: n}, nil
		},
		NextSession: func() (uint64, error) { return a.sv.NextUploadSession() },
		UserAgent:   userAgent(cfg),
		Track:       "high", Width: 3840, Height: 2160, PeakKbps: 5000, AvgKbps: 4500,
		SensorUUID: sensor.String(),
		Logf:       log.Printf,
		OnResult:   a.clipResult,
	})

	a.sv, err = securevideo.New(securevideo.Config{
		Name: cfg.Name, Manufacturer: "Axis Communications", Model: cfg.Camera.Model,
		Serial: cfg.Camera.Serial, Firmware: cfg.Camera.Firmware,
		Sensor: securevideo.Sensor{UUID: sensor, Width: 3840, Height: 2160,
			Type: securevideo.SensorPrimary, Intent: securevideo.IntentMain},
		VideoCodec: securevideo.CodecH265, VideoPayloadType: 99, Tiers: hkTiers,
		WebRTCTiers:      hkTiers[1:], // from away: 1080p and 360p, the layers offered
		AudioPayloadType: 110,
		Audio: &securevideo.AudioTier{ID: 1, Bitrate: 24000, SampleRate: securevideo.SampleRate48k,
			BitDepth: securevideo.BitDepth16, PacketTime: 20, Channels: 1},
		Recording: securevideo.RecordingOptions{
			PrebufferMs: 8000, FragmentMs: 4000, Triggers: securevideo.TriggerMotion,
			Profiles:    []uint8{securevideo.ProfileMain},
			Levels:      []uint8{securevideo.Level31, securevideo.Level32, securevideo.Level40},
			Resolutions: [][3]uint16{{1280, 720, 30}, {1920, 1080, 30}},
			AudioCodec:  securevideo.AudioAACLC, AudioRates: []uint8{securevideo.Rate32k}, AudioChannels: 1,
		},
		HDS: data, Live: a.live, Recorder: a.rec, WebRTC: a.rtc,
		OnActivity: func(c securevideo.ActivityCommand) {
			a.hubVerdict(securevideo.NTPTime(c.Start), c.Activity != securevideo.ActivityShouldNotRecord)
		},
		OnUpload: func(u securevideo.UploadCommand) {
			switch u.Command {
			case securevideo.UploadStart:
				up.Start(u.Session, u.Start)
			case securevideo.UploadStop:
				up.Stop(u.Session, u.Stop)
			case securevideo.UploadStartAndStop:
				up.Start(u.Session, u.Start)
				up.Stop(u.Session, u.Stop)
			}
		},
		OnRecordingStream: func(st *hds.SendStream) {
			st.Tap = up.Tap(st.ID())
			go func() {
				<-st.Done()
				up.StreamDone(st.ID())
			}()
		},
		Snapshot:  a.snapshot,
		StatePath: filepath.Join(cfg.StateDir, "securevideo.json"),
		Logf:      log.Printf,
	})
	if err != nil {
		return err
	}

	a.hap, err = hapsrv.New(hapsrv.Config{
		Name: cfg.Name, Model: cfg.Camera.Model, Category: "17", Pin: cfg.Pin,
		StatePath: filepath.Join(cfg.StateDir, "hap.json"), Port: cfg.HAPPort,
		Accessory: a.sv.Accessory(),
		Debug:     cfg.Debug,
		Snapshot: func(w, h int) ([]byte, error) {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return a.cam.Snapshot(c, w, h)
		},
		Logf: log.Printf,
	})
	if err != nil {
		return err
	}

	log.Printf("Lintel %s for %s (%s)", version, cfg.Name, cfg.Camera.Host)
	// The setup code stays out of the log; it is in the config and on the
	// settings page.
	log.Printf("pair in the Home app with the setup code from the settings page or config")

	var wg sync.WaitGroup
	start := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil && ctx.Err() == nil {
				log.Printf("%s: %v", name, err)
			}
		}()
	}
	start("hds", func() error { return data.Listen(ctx) })
	start("hap", func() error { return a.hap.Serve(ctx) })
	start("prebuffer", func() error { a.prebuffer(ctx, camTiers[tierHigh]); return nil })
	start("motion", func() error { a.motionLoop(ctx); return nil })
	start("sysstat", func() error { a.sampleLoop(ctx); return nil })
	if cfg.WebAddr != "" {
		// On the camera the Axis reverse proxy authenticates every request;
		// on a PC nothing does, so refuse DNS-rebound host names.
		opts := web.Options{CheckHost: !cfg.onCamera, Hosts: cfg.WebHosts}
		start("web", func() error { return web.Serve(ctx, cfg.WebAddr, a, opts) })
	}
	wg.Wait()
	return nil
}

func (a *app) snapshot() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return a.cam.Snapshot(ctx, 1920, 1080)
}

// prebuffer keeps the 4K tier flowing into the recorder.
func (a *app) prebuffer(ctx context.Context, tier axis.Tier) {
	backoff := time.Second
	for ctx.Err() == nil {
		begun := time.Now()
		err := a.cam.Stream(ctx, tier, func(au axis.AccessUnit) {
			a.rec.Push(au)
			a.mu.Lock()
			a.streamOK, a.streamErr, a.lastFrame = true, "", au.Received
			a.mu.Unlock()
		})
		if ctx.Err() != nil {
			return
		}
		a.mu.Lock()
		a.streamOK, a.streamErr = false, err.Error()
		a.mu.Unlock()
		if time.Since(begun) > time.Minute {
			backoff = time.Second
		}
		log.Printf("prebuffer: %v (retry in %s)", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// motionLoop turns camera events into the HomeKit motion state.
func (a *app) motionLoop(ctx context.Context) {
	// Scenario names label the motion sources on the settings page.
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	sc, err := a.cam.Scenarios(c)
	cancel()
	if err != nil {
		log.Printf("motion: listing Object Analytics scenarios: %v", err)
	}
	a.mu.Lock()
	a.scenarios = sc
	a.mu.Unlock()

	hold := time.Duration(a.cfg.MotionHoldSeconds) * time.Second
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.mu.Lock()
				stale := a.motion && time.Since(a.motionSince) > hold
				if stale {
					a.sources = map[string]bool{}
				}
				a.mu.Unlock()
				if stale {
					a.setMotion(false)
				}
			}
		}
	}()

	// Watch the chosen topics; a choice made on the settings page cancels
	// the subscription and starts a new one.
	for ctx.Err() == nil {
		a.mu.Lock()
		topics := a.motionTopicsLocked()
		sub, cancel := context.WithCancel(ctx)
		a.motionCancel = cancel
		a.mu.Unlock()
		log.Printf("motion: watching %s", strings.Join(topics, ", "))
		a.watchMotion(sub, topics)
		cancel()
	}
}

// motionTopicsLocked is the configured topics, or every Object Analytics
// scenario when none are chosen.
func (a *app) motionTopicsLocked() []string {
	if len(a.cfg.MotionTopics) > 0 {
		return a.cfg.MotionTopics
	}
	var topics []string
	for _, s := range a.scenarios {
		topics = append(topics, s.Topic())
	}
	if len(topics) == 0 {
		topics = []string{"tns1:VideoSource/MotionAlarm"}
	}
	return topics
}

// SetMotionTopics implements web.Backend: it saves the choice and
// resubscribes. An empty list means every Object Analytics scenario.
func (a *app) SetMotionTopics(topics []string) error {
	clean := []string{}
	for _, t := range topics {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(clean, t) {
			clean = append(clean, t)
		}
	}
	if a.cfg.saveMotionTopics != nil {
		if err := a.cfg.saveMotionTopics(clean); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.cfg.MotionTopics = clean
	a.sources = map[string]bool{}
	cancel := a.motionCancel
	a.mu.Unlock()
	a.setMotion(false)
	if cancel != nil {
		cancel()
	}
	return nil
}

func (a *app) watchMotion(ctx context.Context, topics []string) {
	a.cam.Events(ctx, topics, func(e axis.Event) {
		if !e.Known {
			return
		}
		a.mu.Lock()
		if e.Active {
			a.sources[e.Topic] = true
		} else {
			delete(a.sources, e.Topic)
		}
		active := len(a.sources) > 0
		a.mu.Unlock()
		a.setMotion(active)
	})
}

func (a *app) setMotion(active bool) {
	a.mu.Lock()
	changed := a.motion != active
	a.motion = active
	if active && changed {
		a.motionSince = time.Now()
	}
	a.motionEventLocked(active)
	a.mu.Unlock()
	if changed {
		log.Printf("motion: %v", active)
	}
	a.sv.SetMotion(active)
}

// sampleLoop keeps CPU and memory figures for the settings page, and logs
// the raw counters at start and stop so the camera's load without Lintel can
// be measured across a stopped period.
func (a *app) sampleLoop(ctx context.Context) {
	prev, err := sysstat.Read()
	if err != nil {
		return // no /proc (not Linux)
	}
	log.Printf("sysstat start: %s", counters(prev))
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if s, err := sysstat.Read(); err == nil {
				log.Printf("sysstat stop: %s", counters(s))
			}
			return
		case <-t.C:
		}
		s, err := sysstat.Read()
		if err != nil {
			continue
		}
		a.mu.Lock()
		a.sys, a.cpu = s, sysstat.RateBetween(prev, s)
		a.mu.Unlock()
		prev = s
	}
}

func counters(s sysstat.Sample) string {
	return fmt.Sprintf("cpu_total=%d cpu_busy=%d proc_cpu=%d rss_kb=%d mem_avail_kb=%d",
		s.CPUTotal, s.CPUBusy, s.ProcCPU, s.ProcRSSKB, s.MemAvailKB)
}

// Logs implements web.LogSource.
func (a *app) Logs(filter string) []string { return logs.Lines(filter) }

// Status implements web.Backend.
func (a *app) Status() web.Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	st := web.Status{
		Version:        version,
		Name:           a.cfg.Name,
		Pin:            a.cfg.Pin,
		SetupURI:       a.hap.SetupURI(),
		Paired:         a.hap.Paired(),
		PairingPending: a.hap.PairingPending(),
		Sessions:       a.hap.Sessions(),
		Viewers:        a.live.Active(),
		Remote:         a.rtc.Active(),
		Audio:          a.cfg.Audio,
		FPS:            a.cfg.FPS,
		StreamOK:       a.streamOK,
		StreamErr:      a.streamErr,
		Motion:         a.motion,
		Uptime:         time.Since(a.started).Round(time.Second).String(),
		MemoryMB:       float64(m.Sys) / (1 << 20),
		Goroutines:     runtime.NumGoroutine(),
		OnCamera:       a.cfg.onCamera,
		Tiers:          a.tiers,
		Events:         a.eventsLocked(),
	}
	if a.sys.CPUTotal > 0 {
		sys := a.sys
		st.System = &sys
		st.CameraCPU, st.LintelCPU = a.cpu.System, a.cpu.Process
		st.MemoryMB = float64(sys.ProcRSSKB) / 1024
		st.CameraMemFreeMB = float64(sys.MemAvailKB) / 1024
	}
	if !a.lastFrame.IsZero() {
		st.LastFrame = time.Since(a.lastFrame).Round(100 * time.Millisecond).String()
	}
	for _, s := range a.scenarios {
		st.Scenarios = append(st.Scenarios, web.Scenario{ID: s.ID, Name: s.Name, Topic: s.Topic()})
	}
	for t := range a.sources {
		st.ActiveSources = append(st.ActiveSources, t)
	}
	st.MotionTopics = a.motionTopicsLocked()
	st.MotionAll = len(a.cfg.MotionTopics) == 0
	return st
}

// ResetPairing implements web.Backend.
func (a *app) ResetPairing() error {
	log.Printf("pairing reset from the settings page")
	return a.hap.ResetPairing()
}

// Snapshot implements web.Backend.
func (a *app) Snapshot() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return a.cam.Snapshot(ctx, 640, 360)
}

// userAgent is the form Apple's upload service requires:
// "HKSV/3.0 <software> (<vendor>; <model>; <firmware>)", with no colon,
// semicolon or parenthesis inside the fields.
func userAgent(cfg *Config) string {
	clean := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if r < 0x20 || r > 0x7e || strings.ContainsRune(":;()", r) {
				return ' '
			}
			return r
		}, s)
		if s = strings.TrimSpace(s); s == "" {
			return "Unknown"
		}
		return s
	}
	return fmt.Sprintf("HKSV/3.0 Lintel-%s (Axis Communications; %s; %s)",
		clean(version), clean(cfg.Camera.Model), clean(cfg.Camera.Firmware))
}
