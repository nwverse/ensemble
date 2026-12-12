package browser

import (
	"slices"
	"sync"
	"time"
)

// HealthPolicy configures sliding-window browser slot degradation detection and safe idle self-healing.
//
// Inspired by GeminiDock's helper latency monitor, it watches per-slot read/probe latency medians, consecutive
// timeout streaks, and maximum slot uptime so a renderer or browser task space that silently degrades over long
// runs is rotated to a fresh slot on the next safe idle window (never under an in-flight call, a busy answer, or
// a Live Screen tab opened for the owner).
type HealthPolicy struct {
	// WindowSize is the number of recent read/probe executions used to compute the median latency.
	WindowSize int
	// SlowMedian flags a slot degraded when the median of the last WindowSize read durations exceeds SlowMedian.
	SlowMedian time.Duration
	// TimeoutStreak flags a slot degraded after this many consecutive timeout or browser-busy timeout failures.
	TimeoutStreak int
	// MaxSlotUptime proactively marks an idle slot due for a clean rotation after staying active this long.
	MaxSlotUptime time.Duration
	// HealCooldown is the minimum interval between consecutive self-heals on the same slot (prevents heal storms).
	HealCooldown time.Duration
	// Disabled turns automatic degradation self-healing off while still recording metrics for diagnostics.
	Disabled bool
}

// DefaultHealthPolicy is the default degradation policy for browser slots:
//   - median > 15s over the last 5 reads/probes, OR
//   - 2 consecutive timeouts, OR
//   - 6h slot uptime (proactive idle refresh),
//
// with a 10m cooldown between self-heals on the same slot.
var DefaultHealthPolicy = HealthPolicy{
	WindowSize:    5,
	SlowMedian:    15 * time.Second,
	TimeoutStreak: 2,
	MaxSlotUptime: 6 * time.Hour,
	HealCooldown:  10 * time.Minute,
}

// Health degradation reason constants.
const (
	HealthReasonSlowMedian    = "slow_median"
	HealthReasonTimeoutStreak = "timeout_streak"
	HealthReasonMaxUptime     = "max_uptime"
	HealthReasonNoResult      = "no_result"
)

// HealthStatus is a point-in-time diagnostic snapshot of one browser slot's health.
type HealthStatus struct {
	Degraded      bool
	Reason        string
	Median        time.Duration
	Samples       int
	TimeoutStreak int
	Uptime        time.Duration
	HealCount     int
	LastHeal      time.Time
	LastHealCause string
	InCooldown    bool
}

type slotHealth struct {
	since          time.Time
	readDurations  []time.Duration
	timeoutStreak  int
	lastHeal       time.Time
	healCount      int
	lastHealReason string
}

type slotHealthTracker struct {
	mu     sync.Mutex
	policy HealthPolicy
	now    func() time.Time
	slots  map[string]*slotHealth
}

func newSlotHealthTracker(policy HealthPolicy, now func() time.Time) *slotHealthTracker {
	if now == nil {
		now = time.Now
	}
	return &slotHealthTracker{
		policy: policy,
		now:    now,
		slots:  map[string]*slotHealth{},
	}
}

func (h *slotHealthTracker) setClock(now func() time.Time) {
	if now == nil {
		return
	}
	h.mu.Lock()
	h.now = now
	h.mu.Unlock()
}

func (h *slotHealthTracker) setPolicy(p HealthPolicy) {
	h.mu.Lock()
	h.policy = p
	h.mu.Unlock()
}

func (h *slotHealthTracker) currentPolicy() HealthPolicy {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.policy
}

// record updates key's sliding window and timeout streak after one browser driver call.
func (h *slotHealthTracker) record(key string, read bool, dur time.Duration, timedOut bool, now time.Time) {
	if key == "" {
		return
	}
	if dur < 0 {
		dur = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.slots[key]
	if s == nil {
		s = &slotHealth{since: now}
		h.slots[key] = s
	} else if s.since.IsZero() {
		s.since = now
	}
	if timedOut {
		s.timeoutStreak++
	} else {
		s.timeoutStreak = 0
	}
	if read {
		win := h.policy.WindowSize
		if win <= 0 {
			win = DefaultHealthPolicy.WindowSize
		}
		s.readDurations = append(s.readDurations, dur)
		if len(s.readDurations) > win {
			s.readDurations = append([]time.Duration(nil), s.readDurations[len(s.readDurations)-win:]...)
		}
	}
}

func (h *slotHealthTracker) evaluate(key string, now time.Time) HealthStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.slots[key]
	if s == nil {
		return HealthStatus{}
	}
	p := h.policy
	st := HealthStatus{
		Samples:       len(s.readDurations),
		TimeoutStreak: s.timeoutStreak,
		HealCount:     s.healCount,
		LastHeal:      s.lastHeal,
		LastHealCause: s.lastHealReason,
	}
	if !s.since.IsZero() && now.After(s.since) {
		st.Uptime = now.Sub(s.since)
	}
	if len(s.readDurations) > 0 {
		st.Median = medianDuration(s.readDurations)
	}
	if !s.lastHeal.IsZero() && p.HealCooldown > 0 && now.Sub(s.lastHeal) < p.HealCooldown {
		st.InCooldown = true
	}
	if p.Disabled || st.InCooldown {
		return st
	}
	switch {
	case p.TimeoutStreak > 0 && s.timeoutStreak >= p.TimeoutStreak:
		st.Degraded = true
		st.Reason = HealthReasonTimeoutStreak
	case p.WindowSize > 0 && p.SlowMedian > 0 && len(s.readDurations) >= p.WindowSize && st.Median > p.SlowMedian:
		st.Degraded = true
		st.Reason = HealthReasonSlowMedian
	case p.MaxSlotUptime > 0 && st.Uptime >= p.MaxSlotUptime:
		st.Degraded = true
		st.Reason = HealthReasonMaxUptime
	}
	return st
}

func (h *slotHealthTracker) needsSelfHeal(key string, now time.Time) (bool, string) {
	st := h.evaluate(key, now)
	return st.Degraded, st.Reason
}

// markHealed records a completed slot self-heal, resetting the slot's sliding window and uptime baseline and
// starting the cooldown window.
func (h *slotHealthTracker) markHealed(key string, now time.Time, reason string) {
	if key == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.slots[key]
	if s == nil {
		s = &slotHealth{}
		h.slots[key] = s
	}
	s.since = now
	s.readDurations = nil
	s.timeoutStreak = 0
	s.lastHeal = now
	s.healCount++
	s.lastHealReason = reason
}

func (h *slotHealthTracker) forget(key string) {
	if key == "" {
		return
	}
	h.mu.Lock()
	delete(h.slots, key)
	h.mu.Unlock()
}

func medianDuration(samples []time.Duration) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2
}
