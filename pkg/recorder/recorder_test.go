package recorder

import (
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/securevideo"
)

var (
	vps = []byte{0x40, 0x01, 0x0c, 0x01, 0xff, 0xff, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x5d, 0x95, 0x98, 0x09}
	sps = []byte{0x42, 0x01, 0x01, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x5d, 0xa0, 0x05, 0x02, 0x01, 0x69, 0x65, 0x95, 0x9a}
	pps = []byte{0x44, 0x01, 0xc1, 0x72, 0xb4, 0x62, 0x40}
)

func au(nals ...[]byte) []byte {
	var b []byte
	for _, n := range nals {
		b = binary.BigEndian.AppendUint32(b, uint32(len(n)))
		b = append(b, n...)
	}
	return b
}

type sink struct {
	mu    sync.Mutex
	init  []byte
	frags [][]byte
	got   chan struct{}
	done  chan struct{}
}

func (s *sink) WriteInit(b []byte) error { s.mu.Lock(); s.init = b; s.mu.Unlock(); return nil }
func (s *sink) WriteFragment(b []byte, _ bool) error {
	s.mu.Lock()
	s.frags = append(s.frags, b)
	s.mu.Unlock()
	s.got <- struct{}{}
	return nil
}
func (s *sink) Done() <-chan struct{} { return s.done }

// feed pushes n GOPs of 25 frames (1 s each) ending at "now".
func feed(r *Recorder, start time.Time, gops int, pts *uint32) {
	for g := 0; g < gops; g++ {
		for f := 0; f < 25; f++ {
			var a []byte
			if f == 0 {
				a = au(vps, sps, pps, []byte{0x26, 0x01, byte(g)})
			} else {
				a = au([]byte{0x02, 0x01, byte(f)})
			}
			wall := start.Add(time.Duration(g*25+f) * 40 * time.Millisecond)
			r.Push(axis.AccessUnit{AVCC: a, PTS: *pts, Received: wall})
			*pts += 3600
		}
	}
}

func TestRecordPrebufferThenLive(t *testing.T) {
	r := New(10*time.Second, 640, 360)
	var pts uint32
	now := time.Now()
	feed(r, now.Add(-12*time.Second), 12, &pts) // 12 s of history

	s := &sink{got: make(chan struct{}, 64), done: make(chan struct{})}
	errc := make(chan error, 1)
	go func() { errc <- r.record(s, securevideo.SelectedRecording{PrebufferMs: 4000, FragmentMs: 4000}) }()

	// Pre-buffer: complete GOPs from the one covering now-4s (the GOP still
	// in progress arrives live once the next keyframe closes it).
	time.Sleep(200 * time.Millisecond)
	s.mu.Lock()
	pre := len(s.frags)
	haveInit := s.init != nil
	s.mu.Unlock()
	if !haveInit {
		t.Fatal("no init segment")
	}
	if pre < 3 || pre > 4 {
		t.Fatalf("pre-buffer fragments %d, want 3-4", pre)
	}

	// Live: one more GOP completes when the next keyframe arrives.
	feed(r, now, 2, &pts)
	select {
	case <-s.got:
	case <-time.After(2 * time.Second):
		t.Fatal("no live fragment")
	}
	close(s.done)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestHistoryIsTrimmed(t *testing.T) {
	r := New(5*time.Second, 640, 360)
	var pts uint32
	feed(r, time.Now().Add(-30*time.Second), 30, &pts)
	r.mu.Lock()
	n := len(r.gops)
	r.mu.Unlock()
	if n > 7 {
		t.Fatalf("kept %d GOPs for 5 s of history", n)
	}
}

func TestNoStreamYet(t *testing.T) {
	r := New(time.Second, 640, 360)
	s := &sink{got: make(chan struct{}, 1), done: make(chan struct{})}
	if err := r.record(s, securevideo.SelectedRecording{}); err != ErrNoStream {
		t.Fatalf("want ErrNoStream, got %v", err)
	}
}
