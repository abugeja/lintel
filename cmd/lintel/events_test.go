package main

import (
	"errors"
	"testing"
	"time"

	"github.com/abugeja/lintel/pkg/cmaf"
)

func TestEventOutcome(t *testing.T) {
	a := &app{sources: map[string]bool{}}
	a.sources["front"] = true
	a.mu.Lock()
	a.motionEventLocked(true)
	a.mu.Unlock()
	start := time.Now()

	// A verdict for the prebuffer, before motion began, still counts.
	a.hubVerdict(start.Add(-6*time.Second), false)
	if got := a.eventsLocked()[0]; got.Verdict != "skip" || got.End != "" || got.Sources[0] != "front" {
		t.Fatalf("after skip: %+v", got)
	}
	a.hubVerdict(start.Add(4*time.Second), true)
	a.hubVerdict(start.Add(8*time.Second), false) // a later skip doesn't undo it
	if got := a.eventsLocked()[0]; got.Verdict != "record" {
		t.Fatalf("verdict %q, want record", got.Verdict)
	}

	a.mu.Lock()
	delete(a.sources, "front")
	a.motionEventLocked(false)
	a.mu.Unlock()

	a.clipResult(cmaf.Result{Session: 3, Start: start.Add(-4 * time.Second)})
	if got := a.eventsLocked()[0]; got.Upload != "uploading" || got.End == "" {
		t.Fatalf("uploading: %+v", got)
	}
	a.clipResult(cmaf.Result{Session: 3, Start: start.Add(-4 * time.Second), Done: true, Duration: 13 * time.Second})
	if got := a.eventsLocked()[0]; got.Upload != "uploaded" || got.ClipSeconds != 13 {
		t.Fatalf("uploaded: %+v", got)
	}

	// Results far from any event are ignored.
	a.clipResult(cmaf.Result{Start: start.Add(time.Hour), Done: true, Err: errors.New("x")})
	if got := a.eventsLocked()[0]; got.Upload != "uploaded" {
		t.Fatalf("stray result changed the event: %+v", got)
	}

	// Only the newest maxEvents are kept, newest first.
	for i := 0; i < maxEvents+3; i++ {
		a.mu.Lock()
		a.motionEventLocked(true)
		a.motionEventLocked(false)
		a.mu.Unlock()
	}
	if n := len(a.eventsLocked()); n != maxEvents {
		t.Fatalf("%d events kept, want %d", n, maxEvents)
	}
}
