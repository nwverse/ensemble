package mempressure

import (
	"fmt"
	"io/fs"
	"math"
	"path"
	"strconv"
	"strings"
)

// The Linux files' reading and parsing, built everywhere so every platform's tests cover it (host_linux.go uses them).

// readLinux takes a reading from a Linux root file system. Without pressure stall information there is none: how much
// memory is available does not say whether anything waits for it. Another file that is missing (no cgroup v2), refused
// or malformed leaves its part out.
func readLinux(root fs.FS) (Reading, error) {
	var r Reading
	text := func(name string) string {
		b, err := fs.ReadFile(root, name)
		if err != nil {
			return ""
		}
		return string(b)
	}
	r.Stall = parseStall(text("proc/pressure/memory"))
	r.Host = parseMeminfo(text("proc/meminfo"))
	r.Cgroup = cgroupMemory(text, cgroupPath(text("proc/self/cgroup")))
	if r.Stall == nil {
		return Reading{}, fmt.Errorf("%w: no pressure stall information (/proc/pressure/memory)", ErrUnavailable)
	}
	return r, nil
}

// parseStall reads /proc/pressure/memory's avg60 values; nil unless both lines are there.
func parseStall(text string) *Stall {
	vals := map[string]float64{}
	for line := range strings.Lines(text) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		for _, kv := range f[1:] {
			raw, ok := strings.CutPrefix(kv, "avg60=")
			if !ok {
				continue
			}
			// The negated range also refuses NaN.
			if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 && v <= 100 {
				vals[f[0]] = v
			}
		}
	}
	some, ok1 := vals["some"]
	full, ok2 := vals["full"]
	if !ok1 || !ok2 {
		return nil
	}
	return &Stall{Some: some, Full: full}
}

// parseMeminfo reads /proc/meminfo's MemTotal and MemAvailable; nil unless both make sense.
func parseMeminfo(text string) *Memory {
	kib := func(key string) (uint64, bool) {
		for line := range strings.Lines(text) {
			f := strings.Fields(line)
			if len(f) == 3 && f[0] == key && f[2] == "kB" {
				n, err := strconv.ParseUint(f[1], 10, 64)
				return n, err == nil && n <= math.MaxUint64>>10
			}
		}
		return 0, false
	}
	total, ok1 := kib("MemTotal:")
	avail, ok2 := kib("MemAvailable:")
	if !ok1 || !ok2 || total == 0 || avail > total {
		return nil
	}
	return &Memory{Available: avail << 10, Total: total << 10}
}

// cgroupPath is the process's cgroup v2 path in /proc/self/cgroup ("0::/…"), "/" when it has none.
func cgroupPath(text string) string {
	for line := range strings.Lines(text) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			return path.Join("/", p)
		}
	}
	return "/"
}

// cgroupMemory is what is left under the tightest memory.max of the cgroup at p and those above it; nil when none has
// a limit. In a container p is usually "/", whose files are then the container's own cgroup. File pages not in use and
// reclaimable kernel memory count as available, as the kernel drops them before it runs out.
func cgroupMemory(text func(string) string, p string) *Memory {
	var out *Memory
	for ; ; p = path.Dir(p) {
		dir := path.Join("sys/fs/cgroup", p)
		limit, err1 := strconv.ParseUint(strings.TrimSpace(text(path.Join(dir, "memory.max"))), 10, 64)
		used, err2 := strconv.ParseUint(strings.TrimSpace(text(path.Join(dir, "memory.current"))), 10, 64)
		if err1 == nil && err2 == nil && limit > 0 { // "max", no limit, does not parse
			used -= min(used, reclaimable(text(path.Join(dir, "memory.stat"))))
			m := &Memory{Available: limit - min(limit, used), Total: limit}
			if out == nil || float64(m.Available)/float64(m.Total) < float64(out.Available)/float64(out.Total) {
				out = m
			}
		}
		if p == "/" {
			return out
		}
	}
}

func reclaimable(stat string) uint64 {
	var sum uint64
	for line := range strings.Lines(stat) {
		f := strings.Fields(line)
		if len(f) == 2 && (f[0] == "inactive_file" || f[0] == "slab_reclaimable") {
			if n, err := strconv.ParseUint(f[1], 10, 64); err == nil && n <= math.MaxUint64-sum {
				sum += n
			}
		}
	}
	return sum
}
