package hapsrv

import "testing"

func TestOnCloseCancel(t *testing.T) {
	s := &Session{}
	var ran []string
	cancel := s.OnClose(func() { ran = append(ran, "dropped") })
	s.OnClose(func() { ran = append(ran, "kept") })
	cancel()
	cancel() // twice is harmless
	if n := s.closers(); n != 1 {
		t.Fatalf("%d registered after cancel, want 1", n)
	}
	s.finish()
	if len(ran) != 1 || ran[0] != "kept" {
		t.Fatalf("ran %v, want [kept]", ran)
	}
	if n := s.closers(); n != 0 {
		t.Fatalf("%d registered after finish", n)
	}
}
