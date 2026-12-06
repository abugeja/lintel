package sysstat

import (
	"runtime"
	"testing"
)

func TestParse(t *testing.T) {
	total, busy, err := parseStat([]byte("cpu  100 5 50 800 20 3 2 0 0 0\ncpu0 1 2 3 4\n"))
	if err != nil || total != 980 || busy != 160 {
		t.Fatalf("stat: %d %d %v", total, busy, err)
	}
	cpu, err := parseProcStat([]byte("42 (my (odd) name) S 1 42 42 0 -1 4194560 100 0 0 0 31 9 0 0 20 0 8 0"))
	if err != nil || cpu != 40 {
		t.Fatalf("proc stat: %d %v", cpu, err)
	}
	if v := field([]byte("MemTotal:  992060 kB\nMemAvailable:   470244 kB\n"), "MemAvailable:"); v != 470244 {
		t.Fatalf("field: %d", v)
	}
	r := RateBetween(Sample{CPUTotal: 1000, CPUBusy: 100, ProcCPU: 10}, Sample{CPUTotal: 2000, CPUBusy: 400, ProcCPU: 60})
	if r.System != 30 || r.Process != 5 {
		t.Fatalf("rate: %+v", r)
	}
}

func TestReadLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	s, err := Read()
	if err != nil || s.CPUTotal == 0 || s.MemTotalKB == 0 || s.ProcRSSKB == 0 {
		t.Fatalf("%+v %v", s, err)
	}
}
