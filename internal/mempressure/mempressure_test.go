package mempressure

import (
	"errors"
	"math"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

const (
	gib = 1 << 30

	psiCalm = "some avg10=0.00 avg60=0.12 avg300=0.40 total=81239123\nfull avg10=0.00 avg60=0.05 avg300=0.21 total=71230912\n"
	psiHigh = "some avg10=38.21 avg60=24.70 avg300=9.13 total=181239123\nfull avg10=21.05 avg60=12.44 avg300=5.02 total=171230912\n"

	meminfo = `MemTotal:       16384000 kB
MemFree:          212028 kB
MemAvailable:    8192000 kB
Buffers:               0 kB
Cached:          9292740 kB
SwapCached:       290164 kB
HugePages_Total:       0
Hugepagesize:       2048 kB
`
	memoryStat = `anon 402653184
file 104857600
kernel 41943040
inactive_anon 0
active_anon 402653184
inactive_file 67108864
active_file 37748736
slab_reclaimable 33554432
slab_unreclaimable 8388608
`
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func TestReadLinux(t *testing.T) {
	r, err := readLinux(fstest.MapFS{
		"proc/pressure/memory": file(psiHigh),
		"proc/meminfo":         file(meminfo),
		"proc/self/cgroup":     file("0::/system.slice/ensemble.service\n"),
		"sys/fs/cgroup/system.slice/ensemble.service/memory.max":     file("max\n"),
		"sys/fs/cgroup/system.slice/ensemble.service/memory.current": file("536870912\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Stall == nil || r.Stall.Some != 24.70 || r.Stall.Full != 12.44 {
		t.Errorf("stall = %+v", r.Stall)
	}
	if r.Host == nil || r.Host.Available != 8192000<<10 || r.Host.Total != 16384000<<10 {
		t.Errorf("host = %+v", r.Host)
	}
	if r.Cgroup != nil {
		t.Errorf("a cgroup without a limit gave %+v", r.Cgroup)
	}
	want := "7.8 of 15.6 GiB available, memory stall some 24.7% full 12.4% over 60s"
	if r.String() != want {
		t.Errorf("String() = %q, want %q", r, want)
	}
}

func TestReadLinuxCgroupLimits(t *testing.T) {
	const mib = 1 << 20
	// In a container: its own cgroup is the root, 512 MiB limit, 480 used of which 64+32 reclaimable.
	r, err := readLinux(fstest.MapFS{
		"proc/pressure/memory":         file(psiCalm),
		"proc/meminfo":                 file(meminfo),
		"proc/self/cgroup":             file("0::/\n"),
		"sys/fs/cgroup/memory.max":     file("536870912\n"),
		"sys/fs/cgroup/memory.current": file("503316480\n"),
		"sys/fs/cgroup/memory.stat":    file(memoryStat),
	})
	if err != nil || r.Cgroup == nil || r.Cgroup.Total != 512*mib || r.Cgroup.Available != 128*mib {
		t.Fatalf("container: %+v, %v", r.Cgroup, err)
	}
	// A parent's limit counts too, and the tightest wins.
	r, _ = readLinux(fstest.MapFS{
		"proc/pressure/memory":                         file("some avg60=6.00\nfull avg60=5.50\n"),
		"proc/self/cgroup":                             file("12:pids:/x\n0::/a.slice/b.scope\n"),
		"sys/fs/cgroup/a.slice/memory.max":             file("1073741824\n"),
		"sys/fs/cgroup/a.slice/memory.current":         file("1020054733\n"),
		"sys/fs/cgroup/a.slice/b.scope/memory.max":     file("536870912\n"),
		"sys/fs/cgroup/a.slice/b.scope/memory.current": file("104857600\n"),
	})
	if r.Cgroup == nil || r.Cgroup.Total != gib || r.level(false) != Critical {
		t.Fatalf("parent limit: %+v, level %v", r.Cgroup, r.level(false))
	}
	// Over its limit for a moment: nothing left, no underflow.
	r, _ = readLinux(fstest.MapFS{"proc/pressure/memory": file(psiCalm), "sys/fs/cgroup/memory.max": file("100"), "sys/fs/cgroup/memory.current": file("200")})
	if r.Cgroup == nil || r.Cgroup.Available != 0 {
		t.Fatalf("over the limit: %+v", r.Cgroup)
	}
}

// A kernel built without pressure stall information gives no reading, however little memory /proc/meminfo says is left;
// another file that is missing or malformed leaves only its own part out.
func TestReadLinuxMissingAndMalformed(t *testing.T) {
	if r, err := readLinux(fstest.MapFS{"proc/meminfo": file(meminfo)}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no PSI: %+v, %v", r, err)
	}
	if r, err := readLinux(fstest.MapFS{"proc/pressure/memory": file(psiCalm), "proc/meminfo": file("junk")}); err != nil || r.Stall == nil || r.Host != nil {
		t.Fatalf("no meminfo: %+v, %v", r, err)
	}
	if _, err := readLinux(fstest.MapFS{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nothing there: %v", err)
	}
	for name, bad := range map[string]string{
		"empty": "", "binary": "\x00\xff\xfe", "words": "some full\n", "no full": "some avg10=0.00 avg60=1.00 avg300=0 total=1\n",
		"NaN":   "some avg60=NaN\nfull avg60=NaN\n",
		"range": "some avg60=-3\nfull avg60=1e9\n", "cut": "some avg10=0.00 avg6",
	} {
		if s := parseStall(bad); s != nil {
			t.Errorf("parseStall %s = %+v", name, s)
		}
	}
	for name, bad := range map[string]string{
		"empty": "", "no available": "MemTotal: 100 kB\n", "zero total": "MemTotal: 0 kB\nMemAvailable: 0 kB\n",
		"more than all": "MemTotal: 1 kB\nMemAvailable: 2 kB\n", "negative": "MemTotal: 100 kB\nMemAvailable: -5 kB\n",
		"overflow": "MemTotal: 18446744073709551615 kB\nMemAvailable: 1 kB\n", "no unit": "MemTotal: 100\nMemAvailable: 50\n",
	} {
		if m := parseMeminfo(bad); m != nil {
			t.Errorf("parseMeminfo %s = %+v", name, m)
		}
	}
	for _, bad := range []string{"", "0::", "garbage", "0::/../../etc"} {
		if p := cgroupPath(bad); !strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
			t.Errorf("cgroupPath(%q) = %q", bad, p)
		}
	}
	for _, bad := range []string{"", "max", "-1", "0", "lots"} {
		r, err := readLinux(fstest.MapFS{"proc/pressure/memory": file(psiCalm), "sys/fs/cgroup/memory.max": file(bad), "sys/fs/cgroup/memory.current": file("5")})
		if err != nil || r.Cgroup != nil {
			t.Errorf("memory.max %q gave %+v", bad, r)
		}
	}
	if n := reclaimable("inactive_file x\nslab_reclaimable 7\ninactive_file 18446744073709551615\n\n"); n != 7 {
		t.Errorf("reclaimable = %d", n)
	}
}

func TestReadNative(t *testing.T) {
	for in, want := range map[uint32]Level{1: Normal, 2: Elevated, 4: Critical} {
		r, err := readNative(in, nil)
		if err != nil || r.level(false) != want || r.level(true) != want {
			t.Errorf("macOS level %d = %v, %v; want %v", in, r, err, want)
		}
	}
	for _, in := range []uint32{0, 3, 5, math.MaxUint32} {
		if _, err := readNative(in, nil); !errors.Is(err, ErrUnavailable) {
			t.Errorf("macOS level %d: %v", in, err)
		}
	}
	if _, err := readNative(1, syscall.ENOENT); !errors.Is(err, ErrUnavailable) || !errors.Is(err, syscall.ENOENT) {
		t.Errorf("a refused sysctl: %v", err)
	}
}

func TestLevels(t *testing.T) {
	const roomy, short = 8 * gib, gib / 2
	r := func(some, full, avail float64) Reading {
		return Reading{Stall: &Stall{Some: some, Full: full}, Host: &Memory{Available: uint64(avail), Total: 16 * gib}}
	}
	for _, c := range []struct {
		name          string
		r             Reading
		enter, leaves Level
	}{
		{"calm", r(0, 0, roomy), Normal, Normal},
		{"little memory left but nothing waits for it", r(0, 0, short), Normal, Normal},
		{"almost none left but nothing waits for it", r(0, 0, 1), Normal, Normal},
		{"memory alone is no reading", Reading{Host: &Memory{Available: 1, Total: gib}}, Unknown, Unknown},
		{"elevated", r(10, 0, roomy), Elevated, Elevated},
		{"between elevated's two thresholds", r(6, 0, roomy), Normal, Elevated},
		{"half the stall with little memory left", r(5, 0, short), Elevated, Elevated},
		{"critical", r(30, 10, roomy), Critical, Critical},
		{"between critical's two thresholds", r(30, 6, roomy), Elevated, Critical},
		{"half the full stall with little memory left", r(30, 5, short), Critical, Critical},
		{"a short cgroup helps as the computer does", Reading{Stall: &Stall{Some: 5}, Cgroup: &Memory{0, gib}}, Elevated, Elevated},
		{"a small share of a lot is not short", Reading{Stall: &Stall{Some: 6}, Host: &Memory{6 * gib, 128 * gib}}, Normal, Elevated},
	} {
		if e, l := c.r.level(false), c.r.level(true); e != c.enter || l != c.leaves {
			t.Errorf("%s: %v / %v, want %v / %v", c.name, e, l, c.enter, c.leaves)
		}
	}
}

// monitor is a Monitor on a fake clock and settable readings.
type monitor struct {
	*Monitor
	t     *testing.T
	now   time.Time
	r     Reading
	err   error
	reads int
}

func newMonitor(t *testing.T) *monitor {
	m := &monitor{t: t, now: time.UnixMilli(1_800_000_000_000), r: Reading{Native: 1}}
	m.Monitor = NewMonitor(func() (Reading, error) { m.reads++; return m.r, m.err })
	return m
}

// run observes every 10 s for d and answers how many observations reported a change.
func (m *monitor) run(d time.Duration) (changes int) {
	for end := m.now.Add(d); m.now.Before(end); {
		m.now = m.now.Add(10 * time.Second)
		if _, changed := m.Observe(m.now); changed {
			changes++
		}
	}
	return changes
}

func (m *monitor) want(l Level) {
	m.t.Helper()
	if m.state.Level != l {
		m.t.Fatalf("state = %+v, want %v", m.state, l)
	}
}

func TestMonitorNeedsAMinuteOfNormalReadings(t *testing.T) {
	m := newMonitor(t)
	m.run(time.Minute)
	m.want(Unknown)
	m.r = Reading{Native: 2} // one look at a higher level starts the minute again
	m.run(10 * time.Second)
	m.r = Reading{Native: 1}
	m.run(time.Minute)
	m.want(Unknown)
	m.run(10 * time.Second)
	m.want(Normal)
}

func TestMonitorStopsAtOnceAndRecoversGradually(t *testing.T) {
	m := newMonitor(t)
	m.run(2 * time.Minute)
	m.want(Normal)
	m.r = Reading{Native: 2}
	m.run(30 * time.Second) // asked for since the first of these three
	m.want(Normal)
	m.run(10 * time.Second)
	m.want(Elevated)
	m.r = Reading{Native: 1}
	m.run(130 * time.Second)
	m.want(Normal)
	m.r = Reading{Native: 4}
	m.run(10 * time.Second) // critical at the first reading
	m.want(Critical)
	m.run(time.Hour)
	m.want(Critical)
	m.r = Reading{Native: 1}
	m.run(2 * time.Minute)
	m.want(Critical)
	m.run(10 * time.Second)
	m.want(Elevated)
	m.run(2 * time.Minute)
	m.want(Elevated)
	m.run(10 * time.Second)
	m.want(Normal)
}

func TestMonitorDoesNotFlap(t *testing.T) {
	m := newMonitor(t)
	m.run(2 * time.Minute)
	// Warnings shorter than RaiseAfter never raise it.
	for range 50 {
		m.r = Reading{Native: 2}
		m.run(20 * time.Second)
		m.r = Reading{Native: 1}
		m.run(10 * time.Second)
	}
	m.want(Normal)
	m.r = Reading{Stall: &Stall{Some: 15}}
	m.run(time.Minute)
	m.want(Elevated)
	// Around the threshold it began at, but above the one it ends at: it stays.
	changes := 0
	for i := range 200 {
		m.r = Reading{Stall: &Stall{Some: 9 + 2*float64(i%2)}}
		changes += m.run(3 * time.Minute)
	}
	m.want(Elevated)
	// Calm spells shorter than LowerAfter do not lower it either.
	for range 50 {
		m.r = Reading{Stall: &Stall{}}
		changes += m.run(100 * time.Second)
		m.r = Reading{Stall: &Stall{Some: 15}}
		changes += m.run(10 * time.Second)
	}
	m.want(Elevated)
	if changes != 0 {
		t.Fatalf("%d level changes, want none", changes)
	}
}

func TestMonitorUnreadableIsUnknown(t *testing.T) {
	m := newMonitor(t)
	m.err = ErrUnavailable
	if n := m.run(time.Hour); n != 1 { // said once
		t.Fatalf("%d changes on a platform without a reading, want 1", n)
	}
	m.want(Unknown)
	if m.state.Reason != ErrUnavailable.Error() {
		t.Fatalf("state = %+v", m.state)
	}
	m.err, m.r = nil, Reading{Native: 1}
	m.run(2 * time.Minute)
	m.want(Normal)
	m.err = errors.New("permission denied")
	m.run(10 * time.Second)
	m.want(Unknown)
	m.err = nil // it comes back: not normal at once
	m.run(30 * time.Second)
	m.want(Unknown)
	m.r = Reading{Host: &Memory{gib, 2 * gib}} // available memory alone is no reading
	m.run(10 * time.Second)
	m.want(Unknown)
}

// The computer slept for hours, or its clock was set back: the reading from before says nothing about now.
func TestMonitorStaleReadingIsUnknown(t *testing.T) {
	for name, jump := range map[string]time.Duration{"sleep": 8 * time.Hour, "just stale": StaleAfter + time.Second, "clock back": -3 * time.Hour} {
		m := newMonitor(t)
		m.run(2 * time.Minute)
		m.want(Normal)
		m.now = m.now.Add(jump)
		if _, changed := m.Observe(m.now); !changed {
			t.Errorf("%s: no change reported", name)
		}
		m.want(Unknown)
		m.run(50 * time.Second)
		m.want(Unknown)
		m.run(20 * time.Second)
		m.want(Normal)
		// A critical reading right after the jump still counts at once.
		m.now, m.r = m.now.Add(jump), Reading{Native: 4}
		m.Observe(m.now)
		m.want(Critical)
	}
}

// The monotonic clock stands still during a sleep, so no reading's time may carry it.
func TestMonitorComparesWallClocks(t *testing.T) {
	m := NewMonitor(func() (Reading, error) { return Reading{Native: 1}, nil })
	st, _ := m.Observe(time.Now())
	if strings.Contains(st.SampledAt.String(), "m=") {
		t.Fatalf("sampled at %v, with a monotonic reading", st.SampledAt)
	}
}

func TestMonitorSamplesAtMostEveryFewSeconds(t *testing.T) {
	m := newMonitor(t)
	for range 100 {
		m.Observe(m.now) // many spaces asking at once
	}
	if m.reads != 1 {
		t.Fatalf("%d readings, want 1", m.reads)
	}
	m.r = Reading{Native: 4}
	m.run(time.Minute)
	m.Reset()
	if m.state.Level != Unknown || !m.state.SampledAt.IsZero() {
		t.Fatalf("after Reset: %+v", m.state)
	}
}

// Whatever this computer is, its reading is either usable or an error.
func TestHost(t *testing.T) {
	r, err := Host()
	if (err == nil) != r.known() {
		t.Fatalf("Host() = %+v, %v", r, err)
	}
	t.Logf("%s (%v)", r, err)
}
