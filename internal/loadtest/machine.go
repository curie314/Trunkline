package loadtest

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// usage is a reading of counters that only grow; two of them give a rate.
type usage struct {
	at            time.Time
	busy, total   float64            // whole machine, in clock ticks
	proc          map[string]float64 // CPU seconds per program
	throttled     time.Duration      // how long the server was held back by its CPU limit
	mem           map[string]float64 // resident MB per program
	free, celsius float64            // available MB, processor temperature
}

const ticks = 100 // USER_HZ, the same on every Linux that Trunkline runs on

func readUsage() usage {
	u := usage{at: time.Now(), proc: map[string]float64{}, mem: map[string]float64{}}
	b, _ := os.ReadFile("/proc/stat")
	line, _, _ := strings.Cut(string(b), "\n")
	for i, f := range strings.Fields(line) {
		if v, _ := strconv.ParseFloat(f, 64); i > 0 && i <= 8 {
			u.total += v
			if i != 4 && i != 5 { // idle, iowait
				u.busy += v
			}
		}
	}
	b, _ = os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "MemAvailable:" {
			kb, _ := strconv.ParseFloat(f[1], 64)
			u.free = kb / 1024
		}
	}
	zones, _ := filepath.Glob("/sys/class/thermal/thermal_zone*")
	for _, z := range zones {
		b, _ := os.ReadFile(z + "/temp")
		if v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64); err == nil {
			u.celsius = max(u.celsius, v/1000)
		}
	}
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		name := program(d)
		if name == "" {
			continue
		}
		b, err := os.ReadFile(d + "/stat")
		i := bytes.LastIndexByte(b, ')')
		if err != nil || i < 0 {
			continue
		}
		if f := strings.Fields(string(b[i+1:])); len(f) > 21 {
			user, _ := strconv.ParseFloat(f[11], 64)
			sys, _ := strconv.ParseFloat(f[12], 64)
			pages, _ := strconv.ParseFloat(f[21], 64)
			u.proc[name] += (user + sys) / ticks
			u.mem[name] += pages * float64(os.Getpagesize()) / 1e6
		}
		if name == "server" {
			u.throttled = throttled(d)
		}
	}
	return u
}

// program tells which of the programs of interest runs in a /proc folder.
func program(dir string) string {
	b, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return ""
	}
	a := strings.Split(string(b), "\x00")
	switch base := filepath.Base(a[0]); {
	case base == "asterisk":
		for _, x := range a[1:] {
			if strings.HasPrefix(x, "-r") || strings.HasPrefix(x, "-x") {
				return "" // a console, not the server
			}
		}
		return "asterisk"
	case strings.HasPrefix(base, "trunkline") && len(a) > 1 && (a[1] == "server" || a[1] == "agent"):
		return a[1]
	}
	return ""
}

func throttled(dir string) time.Duration {
	b, _ := os.ReadFile(dir + "/cgroup")
	_, path, ok := strings.Cut(strings.TrimSpace(string(b)), "0::")
	if !ok {
		return 0
	}
	b, _ = os.ReadFile(filepath.Join("/sys/fs/cgroup", path, "cpu.stat"))
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "throttled_usec "); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			return time.Duration(n) * time.Microsecond
		}
	}
	return 0
}

// cpuSince returns the share of the whole machine that was busy, in percent.
func (u usage) cpuSince(a usage) float64 {
	if u.total <= a.total {
		return 0
	}
	return 100 * (u.busy - a.busy) / (u.total - a.total)
}

// coreSince returns what a program used, in percent of one core.
func (u usage) coreSince(a usage, name string) float64 {
	return max(0, 100*(u.proc[name]-a.proc[name])/u.at.Sub(a.at).Seconds())
}
