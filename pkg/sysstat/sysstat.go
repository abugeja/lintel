// Package sysstat reads CPU and memory counters from Linux /proc, for the
// settings page and for measuring Lintel's cost on the camera.
//
// Counters are cumulative; take two samples and use Rate to get percentages.
package sysstat

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Sample is one reading of the system and of this process.
type Sample struct {
	Time       time.Time `json:"time"`
	Cores      int       `json:"cores"`
	CPUTotal   uint64    `json:"cpu_total"`   // jiffies, all cores, since boot
	CPUBusy    uint64    `json:"cpu_busy"`    // CPUTotal minus idle and iowait
	ProcCPU    uint64    `json:"proc_cpu"`    // this process: utime+stime, jiffies
	ProcRSSKB  uint64    `json:"proc_rss_kb"` // this process: resident set
	MemTotalKB uint64    `json:"mem_total_kb"`
	MemAvailKB uint64    `json:"mem_avail_kb"`
	Load1      float64   `json:"load1"`
}

// Read takes a sample. It fails where /proc is not available.
func Read() (Sample, error) {
	s := Sample{Time: time.Now(), Cores: runtime.NumCPU()}
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return s, err
	}
	if s.CPUTotal, s.CPUBusy, err = parseStat(b); err != nil {
		return s, err
	}
	if b, err = os.ReadFile("/proc/self/stat"); err != nil {
		return s, err
	}
	if s.ProcCPU, err = parseProcStat(b); err != nil {
		return s, err
	}
	if b, err = os.ReadFile("/proc/self/status"); err == nil {
		s.ProcRSSKB = field(b, "VmRSS:")
	}
	if b, err = os.ReadFile("/proc/meminfo"); err == nil {
		s.MemTotalKB = field(b, "MemTotal:")
		s.MemAvailKB = field(b, "MemAvailable:")
	}
	if b, err = os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			s.Load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	return s, nil
}

// Rate is the CPU use between two samples, as a percentage of the whole
// camera (all cores together = 100).
type Rate struct {
	System  float64 `json:"system"`  // all processes
	Process float64 `json:"process"` // this process
}

// RateBetween returns the CPU use from a to b.
func RateBetween(a, b Sample) Rate {
	dt := float64(b.CPUTotal - a.CPUTotal)
	if b.CPUTotal <= a.CPUTotal {
		return Rate{}
	}
	return Rate{
		System:  100 * float64(b.CPUBusy-a.CPUBusy) / dt,
		Process: 100 * float64(b.ProcCPU-a.ProcCPU) / dt,
	}
}

var errFormat = errors.New("sysstat: unexpected /proc format")

// parseStat reads the aggregate "cpu" line: user nice system idle iowait
// irq softirq steal (guest time is already included in user).
func parseStat(b []byte) (total, busy uint64, err error) {
	line, _, _ := bytes.Cut(b, []byte("\n"))
	f := strings.Fields(string(line))
	if len(f) < 5 || f[0] != "cpu" {
		return 0, 0, errFormat
	}
	var v [8]uint64
	for i := 1; i < len(f) && i <= 8; i++ {
		v[i-1], _ = strconv.ParseUint(f[i], 10, 64)
	}
	for _, x := range v {
		total += x
	}
	idle := v[3] + v[4]
	return total, total - idle, nil
}

// parseProcStat reads utime+stime from /proc/<pid>/stat. The command name
// may contain spaces, so fields are counted after its closing parenthesis.
func parseProcStat(b []byte) (uint64, error) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, errFormat
	}
	f := strings.Fields(string(b[i+1:]))
	// After the name: state(0) ppid(1) ... utime(11) stime(12).
	if len(f) < 13 {
		return 0, errFormat
	}
	u, err1 := strconv.ParseUint(f[11], 10, 64)
	s, err2 := strconv.ParseUint(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, errFormat
	}
	return u + s, nil
}

// field reads a "Name:   123 kB" line.
func field(b []byte, name string) uint64 {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, name); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				v, _ := strconv.ParseUint(f[0], 10, 64)
				return v
			}
		}
	}
	return 0
}
