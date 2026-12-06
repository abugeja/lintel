package main

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

// logRing keeps the last lines Lintel logged, for the settings page's
// /api/log: the camera's system log keeps too few lines to follow a hub.
type logRing struct {
	mu    sync.Mutex
	lines []string
	next  int
	full  bool
	out   io.Writer
	part  bytes.Buffer
}

func newLogRing(n int, out io.Writer) *logRing { return &logRing{lines: make([]string, n), out: out} }

func (r *logRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.part.Write(p)
	for {
		b := r.part.Bytes()
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			break
		}
		r.lines[r.next] = string(b[:i])
		r.next = (r.next + 1) % len(r.lines)
		r.full = r.full || r.next == 0
		r.part.Next(i + 1)
	}
	r.mu.Unlock()
	return r.out.Write(p)
}

// Lines returns the kept lines, oldest first, optionally only those
// containing filter.
func (r *logRing) Lines(filter string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []string
	if r.full {
		all = append(all, r.lines[r.next:]...)
	}
	all = append(all, r.lines[:r.next]...)
	if filter == "" {
		return all
	}
	out := all[:0:0]
	for _, l := range all {
		if strings.Contains(l, filter) {
			out = append(out, l)
		}
	}
	return out
}

var logs = newLogRing(5000, nil)
