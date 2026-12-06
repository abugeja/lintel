// Package recorder keeps a rolling pre-buffer of the camera's HEVC stream and
// turns it into Secure Video clips: an fMP4 init segment followed by
// keyframe-aligned fragments, streamed live until the home hub closes the
// recording.
package recorder

import (
	"errors"
	"sync"
	"time"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/fmp4"
	"github.com/abugeja/lintel/pkg/hds"
	"github.com/abugeja/lintel/pkg/securevideo"
)

// frame is one cleaned access unit.
type frame struct {
	avcc []byte
	pts  uint32
	key  bool
	wall time.Time
}

// gop is a keyframe and the frames that follow it.
type gop struct {
	frames []frame
}

func (g *gop) start() time.Time { return g.frames[0].wall }

// Recorder buffers the stream and serves recordings.
type Recorder struct {
	// Keep is how much history to hold, at least the advertised pre-buffer.
	Keep time.Duration
	// Width and Height go into the init segment.
	Width, Height uint16
	Logf          func(format string, args ...any)

	mu            sync.Mutex
	vps, sps, pps []byte
	gops          []*gop
	subs          map[chan *gop]struct{}
}

// New returns a recorder holding keep of history.
func New(keep time.Duration, width, height uint16) *Recorder {
	return &Recorder{Keep: keep, Width: width, Height: height, subs: map[chan *gop]struct{}{}}
}

func (r *Recorder) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

// Push feeds one access unit from the camera. Call it from the stream goroutine.
func (r *Recorder) Push(au axis.AccessUnit) {
	avcc, key, vps, sps, pps, err := fmp4.CleanSample(au.AVCC)
	if err != nil || len(avcc) == 0 {
		return
	}
	f := frame{avcc: avcc, pts: au.PTS, key: key, wall: au.Received}

	r.mu.Lock()
	defer r.mu.Unlock()
	if vps != nil {
		r.vps = vps
	}
	if sps != nil {
		r.sps = sps
	}
	if pps != nil {
		r.pps = pps
	}
	if key {
		// A new GOP: the previous one is complete, hand it to live recordings.
		if n := len(r.gops); n > 0 {
			done := r.gops[n-1]
			for ch := range r.subs {
				select {
				case ch <- done:
				default: // a slow recording drops a GOP rather than stalling the camera
				}
			}
		}
		r.gops = append(r.gops, &gop{frames: []frame{f}})
		r.trim(f.wall)
		return
	}
	if n := len(r.gops); n > 0 {
		r.gops[n-1].frames = append(r.gops[n-1].frames, f)
	}
}

func (r *Recorder) trim(now time.Time) {
	// Keep every GOP that ends after now-Keep; GOPs end where the next starts.
	cut := 0
	for i := 0; i+1 < len(r.gops); i++ {
		if now.Sub(r.gops[i+1].start()) > r.Keep {
			cut = i + 1
		}
	}
	r.gops = r.gops[cut:]
}

// ErrNoStream means no keyframe with parameter sets has been seen yet.
var ErrNoStream = errors.New("recorder: no stream yet")

// Sink is where a clip goes; *hds.SendStream implements it.
type Sink interface {
	WriteInit(b []byte) error
	WriteFragment(b []byte, last bool) error
	Done() <-chan struct{}
}

// Record implements securevideo.RecordingDelegate.
func (r *Recorder) Record(st *hds.SendStream, cfg securevideo.SelectedRecording) {
	if err := r.record(st, cfg); err != nil {
		r.logf("recorder: stream %d: %v", st.ID(), err)
		st.Close(hds.ReasonUnexpectedFailure)
	}
}

func (r *Recorder) record(st Sink, cfg securevideo.SelectedRecording) error {
	live := make(chan *gop, 8)
	r.mu.Lock()
	if r.sps == nil || len(r.gops) == 0 {
		r.mu.Unlock()
		return ErrNoStream
	}
	track := fmp4.Track{Width: r.Width, Height: r.Height, VPS: r.vps, SPS: r.sps, PPS: r.pps}
	since := time.Now().Add(-time.Duration(cfg.PrebufferMs) * time.Millisecond)
	// Complete GOPs from the pre-buffer: start with the last GOP that begins
	// at or before the pre-buffer point.
	var history []*gop
	complete := r.gops[:len(r.gops)-1]
	first := 0
	for i, g := range complete {
		if !g.start().After(since) {
			first = i
		}
	}
	history = append(history, complete[first:]...)
	r.subs[live] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.subs, live)
		r.mu.Unlock()
	}()

	init, err := fmp4.Init(track)
	if err != nil {
		return err
	}
	if err := st.WriteInit(init); err != nil {
		return err
	}

	w := &fragWriter{st: st, maxDur: time.Duration(max(cfg.FragmentMs, 1000)) * time.Millisecond}
	for _, g := range history {
		if err := w.add(g); err != nil {
			return err
		}
	}
	for {
		select {
		case <-st.Done():
			return nil
		case g := <-live:
			if err := w.add(g); err != nil {
				if errors.Is(err, hds.ErrClosed) {
					return nil
				}
				return err
			}
		}
	}
}

// fragWriter emits one fragment per GOP (GOPs are ~2-4 s, matching the
// hub's fragment length), with continuous decode times from zero.
type fragWriter struct {
	st      Sink
	maxDur  time.Duration
	seq     uint32
	time    uint64 // decode time of the next sample, 90 kHz
	lastDur uint32
}

func (w *fragWriter) add(g *gop) error {
	if len(g.frames) == 0 || !g.frames[0].key {
		return nil
	}
	samples := make([]fmp4.Sample, len(g.frames))
	for i, f := range g.frames {
		var d uint32
		if i+1 < len(g.frames) {
			d = g.frames[i+1].pts - f.pts
		} else {
			d = w.lastDur
		}
		if d == 0 || d > 90000 { // missing or broken timestamps: assume 25 fps
			d = 3600
		}
		w.lastDur = d
		samples[i] = fmp4.Sample{AVCC: f.avcc, Duration: d, Key: f.key}
	}
	w.seq++
	frag, err := fmp4.Fragment(w.seq, w.time, g.frames[0].wall, samples)
	if err != nil {
		return err
	}
	for _, s := range samples {
		w.time += uint64(s.Duration)
	}
	return w.st.WriteFragment(frag, false)
}
