package main

import (
	"time"

	"github.com/abugeja/lintel/pkg/cmaf"
	"github.com/abugeja/lintel/pkg/web"
)

// maxEvents is how many motion events the settings page can list.
const maxEvents = 10

// event is one motion event and what Apple Home did with it: the hub's
// verdict on its fragments, then the clip upload it asked for.
type event struct {
	start, end time.Time
	sources    []string
	noHub      bool   // no home hub was connected when motion began
	verdict    string // "", "record" or "skip"
	upload     string // "", "uploading", "uploaded" or "failed"
	uploadErr  string
	clip       time.Duration
}

// eventSlack widens an event's window when matching the hub's verdicts and
// uploads to it: clips start in the prebuffer and run past the motion.
const eventSlack = 15 * time.Second

// eventAtLocked returns the newest event whose window holds t, or nil.
func (a *app) eventAtLocked(t time.Time) *event {
	for i := len(a.events) - 1; i >= 0; i-- {
		e := a.events[i]
		end := e.end
		if end.IsZero() {
			end = time.Now()
		}
		if !t.Before(e.start.Add(-eventSlack)) && !t.After(end.Add(eventSlack)) {
			return e
		}
	}
	return nil
}

// motionEventLocked records motion starting or stopping, and the sources
// that fired during it.
func (a *app) motionEventLocked(active bool) {
	now := time.Now()
	var cur *event
	if n := len(a.events); n > 0 && a.events[n-1].end.IsZero() {
		cur = a.events[n-1]
	}
	switch {
	case active && cur == nil:
		cur = &event{start: now, noHub: a.hap != nil && a.hap.Sessions() == 0}
		a.events = append(a.events, cur)
		if len(a.events) > maxEvents {
			a.events = a.events[len(a.events)-maxEvents:]
		}
	case !active && cur != nil:
		cur.end = now
	}
	if cur != nil {
		for t := range a.sources {
			if !contains(cur.sources, t) {
				cur.sources = append(cur.sources, t)
			}
		}
	}
}

// hubVerdict records the hub's verdict for a fragment starting at t. Any
// "record" verdict makes the event recorded.
func (a *app) hubVerdict(t time.Time, record bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.eventAtLocked(t)
	if e == nil {
		return
	}
	if record {
		e.verdict = "record"
	} else if e.verdict == "" {
		e.verdict = "skip"
	}
}

// clipResult records a clip upload's progress against its event.
func (a *app) clipResult(r cmaf.Result) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.eventAtLocked(r.Start)
	if e == nil {
		return
	}
	e.verdict = "record" // the hub asked for the clip
	switch {
	case !r.Done:
		e.upload = "uploading"
	case r.Err != nil:
		e.upload, e.uploadErr = "failed", r.Err.Error()
	default:
		e.upload, e.uploadErr, e.clip = "uploaded", "", r.Duration
	}
}

// eventsLocked lists events newest first for the settings page.
func (a *app) eventsLocked() []web.Event {
	out := make([]web.Event, 0, len(a.events))
	for i := len(a.events) - 1; i >= 0; i-- {
		e := a.events[i]
		we := web.Event{
			Start:       e.start.UTC().Format(time.RFC3339),
			Sources:     append([]string(nil), e.sources...),
			Verdict:     e.verdict,
			Upload:      e.upload,
			UploadErr:   e.uploadErr,
			ClipSeconds: e.clip.Seconds(),
			NoHub:       e.noHub,
		}
		if !e.end.IsZero() {
			we.End = e.end.UTC().Format(time.RFC3339)
		}
		out = append(out, we)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
