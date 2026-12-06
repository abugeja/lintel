package acap

import (
	"strings"
	"testing"
)

func TestParseParams(t *testing.T) {
	in := "root.Lintel.Name=Front Camera\nroot.Lintel.Pin=314-15-926\nroot.Other.X=1\nroot.Lintel.MotionTopics=a,b\n"
	got, err := parseParams(strings.NewReader(in), "root.Lintel.")
	if err != nil {
		t.Fatal(err)
	}
	if got["Name"] != "Front Camera" || got["Pin"] != "314-15-926" || got["MotionTopics"] != "a,b" || len(got) != 3 {
		t.Fatalf("%v", got)
	}
	if _, err := parseParams(strings.NewReader("# Error: Error -1 getting param in group 'root.Lintel'\n"), "root.Lintel."); err == nil {
		t.Fatal("error line should fail")
	}
}
