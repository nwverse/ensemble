// Package mempressure says how short of memory the computer it runs on is, so background work that opens browser pages
// can slow down or stop while memory is short.
//
// Host takes one reading: on Linux the pressure stall information, helped by MemAvailable and the cgroup v2 limits the
// process runs under; on macOS the kernel's own memory pressure level; an error on any other platform. A Monitor turns
// readings into a level that does not flap, and that is Unknown, never Normal, whenever there is no fresh reading.
package mempressure

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Level is how short of memory the computer is. Unknown is no level at all: no reading, a stale one, or too few since
// the last break. It must not be taken for Normal.
type Level int

const (
	Unknown Level = iota
	Normal
	Elevated
	Critical
)

func (l Level) String() string {
	switch l {
	case Normal:
		return "normal"
	case Elevated:
		return "elevated"
	case Critical:
		return "critical"
	}
	return "unknown"
}

// ErrUnavailable is a reading with nothing usable in it, or a platform without one.
var ErrUnavailable = errors.New("memory pressure is not readable on this computer")

// Memory is what can still be used of a total: the computer's memory, or a cgroup's limit.
type Memory struct{ Available, Total uint64 }

// Stall is Linux's pressure stall information: the share of the last 60 s (0–100) in which some, or all, tasks waited
// for memory.
type Stall struct{ Some, Full float64 }

// Reading is one look at the computer's memory. A part that could not be read is nil (Native: 0).
type Reading struct {
	Host   *Memory
	Cgroup *Memory
	Stall  *Stall
	// Native is macOS's kern.memorystatus_vm_pressure_level: 1 normal, 2 warning, 4 critical.
	Native uint32
}

// Where a level begins. On Linux the stall decides: at least this percentage of the last minute spent waiting for
// memory. How much memory is available never raises the level by itself (a low share is often only cache doing its
// job); it halves the stall needed when both the share and the bytes left are small.
const (
	elevatedStallSome            = 10.0
	criticalStallFull            = 10.0
	elevatedShare, elevatedBytes = 0.15, 2 << 30
	criticalShare, criticalBytes = 0.07, 1 << 30
	shortMemory                  = 0.5
	// A level reached ends only once the stall is this much lower than where it began.
	leaveStall = 0.5
)

// known says whether the reading can give a level: a stall, or macOS's own level.
func (r Reading) known() bool { return r.Stall != nil || r.Native != 0 }

// level is the level the reading shows. leaving uses the easier thresholds a level reached is kept by, so it is never
// below the plain one.
func (r Reading) level(leaving bool) Level {
	switch r.Native {
	case 1:
		return Normal
	case 2:
		return Elevated
	case 4:
		return Critical
	}
	if r.Stall == nil {
		return Unknown
	}
	need := func(stall, share, bytes float64) float64 {
		if r.short(share, bytes) {
			stall *= shortMemory
		}
		if leaving {
			stall *= leaveStall
		}
		return stall
	}
	switch {
	case r.Stall.Full >= need(criticalStallFull, criticalShare, criticalBytes):
		return Critical
	case r.Stall.Some >= need(elevatedStallSome, elevatedShare, elevatedBytes):
		return Elevated
	}
	return Normal
}

// short says whether the computer or its cgroup has less than both this share and this many bytes available.
func (r Reading) short(share, bytes float64) bool {
	for _, m := range []*Memory{r.Host, r.Cgroup} {
		if m != nil && float64(m.Available) < min(share*float64(m.Total), bytes) {
			return true
		}
	}
	return false
}

// String is the reading in words, for a log line or a status.
func (r Reading) String() string {
	var out []string
	gib := func(n uint64) float64 { return float64(n) / (1 << 30) }
	if m := r.Host; m != nil {
		out = append(out, fmt.Sprintf("%.1f of %.1f GiB available", gib(m.Available), gib(m.Total)))
	}
	if m := r.Cgroup; m != nil {
		out = append(out, fmt.Sprintf("%.1f of %.1f GiB available in the cgroup", gib(m.Available), gib(m.Total)))
	}
	if s := r.Stall; s != nil {
		out = append(out, fmt.Sprintf("memory stall some %.1f%% full %.1f%% over 60s", s.Some, s.Full))
	}
	if r.Native != 0 {
		out = append(out, fmt.Sprintf("macOS memory pressure level %d", r.Native))
	}
	return strings.Join(out, ", ")
}

// How a Monitor moves. It takes a reading at most every SampleEvery. A critical reading counts at once. Otherwise a
// level goes up once readings have asked for it for RaiseAfter, and down one step once they have allowed it for
// LowerAfter. Out of Unknown, Normal takes SettleAfter of nothing but normal readings. A last reading older than
// StaleAfter, or from the future, leads nowhere: the computer slept, the clock was set, or nobody looked.
const (
	SampleEvery = 5 * time.Second
	StaleAfter  = 30 * time.Second
	RaiseAfter  = 30 * time.Second
	SettleAfter = time.Minute
	LowerAfter  = 2 * time.Minute
)

// State is a Monitor's level and why.
type State struct {
	Level Level
	// Reason is the last reading in words, or why there is none.
	Reason string
	// SampledAt is the wall-clock time of the last reading taken, zero for none.
	SampledAt time.Time
}

// Monitor keeps the level in force. It has no clock or goroutine of its own: Observe is told the time. It is safe for
// concurrent use.
type Monitor struct {
	read func() (Reading, error)

	mu       sync.Mutex
	state    State
	heading  Level // the level the readings have asked for since `since`; Unknown for none
	since    time.Time
	reported bool
}

const notRead = "not read yet"

// NewMonitor is a Monitor of read's readings (Host, or a test's).
func NewMonitor(read func() (Reading, error)) *Monitor {
	return &Monitor{read: read, state: State{Reason: notRead}}
}

// Observe takes a reading when one is due at now and answers the state; changed says that this call changed the level,
// which is worth a log line (the first reading always is).
//
// now is compared as wall-clock time: Go's monotonic clock stands still while a Mac or a Linux computer sleeps, and
// would show a reading from before the sleep as seconds old.
func (m *Monitor) Observe(now time.Time) (st State, changed bool) {
	now = now.Round(0)
	m.mu.Lock()
	defer m.mu.Unlock()
	before, first := m.state.Level, !m.reported
	if at := m.state.SampledAt; !at.IsZero() {
		age := now.Sub(at)
		if age >= 0 && age < SampleEvery {
			return m.state, false
		}
		if age < 0 || age > StaleAfter {
			m.state.Level, m.heading = Unknown, Unknown
		}
	}
	m.reported, m.state.SampledAt = true, now
	r, err := m.read()
	if err == nil && !r.known() {
		err = ErrUnavailable
	}
	if err != nil {
		m.state.Level, m.state.Reason, m.heading = Unknown, err.Error(), Unknown
		return m.state, first || before != Unknown
	}
	m.state.Reason = r.String()
	m.move(r, now)
	return m.state, first || m.state.Level != before
}

func (m *Monitor) move(r Reading, now time.Time) {
	at := m.state.Level
	want, wait := r.level(false), RaiseAfter
	switch {
	case want == Critical:
		wait = 0
	case at == Unknown && want == Normal:
		wait = SettleAfter
	case at != Unknown && want <= at:
		if r.level(true) >= at {
			m.heading = Unknown
			return
		}
		want, wait = at-1, LowerAfter
	}
	if want == at {
		m.heading = Unknown
		return
	}
	if want != m.heading {
		m.heading, m.since = want, now
	}
	if now.Sub(m.since) >= wait {
		m.state.Level, m.heading = want, Unknown
	}
}

// Reset forgets the level and what led to it.
func (m *Monitor) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state, m.heading, m.reported = State{Reason: notRead}, Unknown, false
}

// readNative is a reading of macOS's level (host_darwin.go), refused when it is none the kernel documents.
func readNative(level uint32, err error) (Reading, error) {
	if err != nil {
		return Reading{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	switch level {
	case 1, 2, 4:
		return Reading{Native: level}, nil
	}
	return Reading{}, fmt.Errorf("%w: unknown macOS level %d", ErrUnavailable, level)
}
