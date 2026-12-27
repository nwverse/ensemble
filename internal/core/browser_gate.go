package core

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// DefaultBrowserSyncStagger is the minimum quiet gap between background syncs of different browser-backed accounts
// sharing the same computer's browser, preventing concurrent tab bursts against ego lite and provider anti-bot
// challenges (such as Google /sorry across multiple Gemini accounts).
const DefaultBrowserSyncStagger = 10 * time.Second

// DefaultAsyncInitialSyncDelay gives batch pairing a short quiet moment before staggered background syncs begin.
const DefaultAsyncInitialSyncDelay = 1500 * time.Millisecond

// browserMachineKey identifies the physical computer browser shared by browser-backed accounts (empty for non-browser
// providers, which bypass the browser gate completely).
func browserMachineKey(adapter provider.Adapter, cred string) string {
	if adapter == nil || adapter.Connection() != protocol.ConnectionBrowser {
		return ""
	}
	mb, ok := provider.As[provider.MachineBound](adapter, provider.CapMachine)
	if !ok {
		return ""
	}
	mid, backend := mb.Machine(cred)
	mid = strings.TrimSpace(mid)
	backend = strings.TrimSpace(backend)
	if mid == "" {
		return ""
	}
	return mid + "\x00" + backend
}

type gateWaiter struct {
	ch chan struct{}
}

type browserMachineGate struct {
	// opBusy and the two priority waiter queues enforce at most one active browser RPC at a time per computer
	// browser, with interactive user actions (highWaiters) always preempting background syncs (bgWaiters).
	opBusy      bool
	highWaiters []*gateWaiter
	bgWaiters   []*gateWaiter

	// bgSyncBusy and bgSyncWaiters ensure background syncs on the same computer run strictly one account at a time
	// without interleaving sessions across accounts, while still letting high-priority ops preempt between individual
	// RPCs via opBusy.
	bgSyncBusy    bool
	bgSyncWaiters []*gateWaiter

	// lastAccount and lastEnd record the last account that completed a browser operation on this computer so
	// background syncs of a different account observe the configured minimum stagger gap.
	lastAccount string
	lastEnd     time.Time
}

// browserGates coordinates per-machine browser serialization, cross-account staggering, and interactive-over-background
// priority across all spaces of a Club.
type browserGates struct {
	stagger time.Duration
	now     func() time.Time

	mu       sync.Mutex
	machines map[string]*browserMachineGate
}

func newBrowserGates(stagger time.Duration, now func() time.Time) *browserGates {
	if stagger < 0 {
		stagger = 0
	}
	if now == nil {
		now = time.Now
	}
	return &browserGates{
		stagger:  stagger,
		now:      now,
		machines: map[string]*browserMachineGate{},
	}
}

func (bg *browserGates) machineLocked(key string) *browserMachineGate {
	m := bg.machines[key]
	if m == nil {
		m = &browserMachineGate{}
		bg.machines[key] = m
	}
	return m
}

func removeGateWaiter(list *[]*gateWaiter, target *gateWaiter) bool {
	s := *list
	for i, w := range s {
		if w == target {
			*list = append(s[:i], s[i+1:]...)
			return true
		}
	}
	return false
}

// acquireBGSync claims the per-machine background-sync turn for accountID, waiting for any earlier background sync on
// the same computer and observing the configured stagger interval when switching to a different account. Stagger sleep
// happens outside the op gate so user-initiated interactive actions are never delayed by background stagger waits.
func (bg *browserGates) acquireBGSync(ctx context.Context, key, accountID string, sameAccount bool) (func(), error) {
	if bg == nil || key == "" {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bg.mu.Lock()
	m := bg.machineLocked(key)
	if !m.bgSyncBusy {
		m.bgSyncBusy = true
		bg.mu.Unlock()
	} else {
		w := &gateWaiter{ch: make(chan struct{})}
		m.bgSyncWaiters = append(m.bgSyncWaiters, w)
		bg.mu.Unlock()
		select {
		case <-w.ch:
		case <-ctx.Done():
			bg.mu.Lock()
			removed := removeGateWaiter(&m.bgSyncWaiters, w)
			bg.mu.Unlock()
			if !removed {
				bg.releaseBGSync(key)
			}
			return nil, ctx.Err()
		}
	}

	// Extreme memory saver also spaces same-account reopens. This wait does not hold the foreground operation gate.
	for bg.stagger > 0 {
		bg.mu.Lock()
		wait := bg.staggerRemainingLocked(m, accountID, sameAccount)
		bg.mu.Unlock()
		if wait <= 0 {
			break
		}
		if err := sleepCtx(ctx, wait); err != nil {
			bg.releaseBGSync(key)
			return nil, err
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() { bg.releaseBGSync(key) })
	}, nil
}

// idle says whether a background sync could start on key now without waiting: no turn or operation is running or queued,
// and the stagger has passed.
func (bg *browserGates) idle(key string) bool {
	bg.mu.Lock()
	defer bg.mu.Unlock()
	m := bg.machines[key]
	return m == nil || !m.bgSyncBusy && !m.opBusy && len(m.highWaiters)+len(m.bgWaiters)+len(m.bgSyncWaiters) == 0 &&
		bg.staggerRemainingLocked(m, "", true) <= 0
}

func (bg *browserGates) releaseBGSync(key string) {
	bg.mu.Lock()
	m := bg.machines[key]
	if m == nil {
		bg.mu.Unlock()
		return
	}
	if len(m.bgSyncWaiters) > 0 {
		next := m.bgSyncWaiters[0]
		m.bgSyncWaiters = m.bgSyncWaiters[1:]
		close(next.ch)
		bg.mu.Unlock()
		return
	}
	m.bgSyncBusy = false
	bg.mu.Unlock()
}

func (bg *browserGates) staggerRemainingLocked(m *browserMachineGate, accountID string, sameAccount bool) time.Duration {
	if bg.stagger <= 0 || m.lastEnd.IsZero() {
		return 0
	}
	if !sameAccount && accountID != "" && m.lastAccount == accountID {
		return 0
	}
	elapsed := bg.now().Sub(m.lastEnd)
	if elapsed >= bg.stagger {
		return 0
	}
	return bg.stagger - elapsed
}

// acquireOp claims the per-machine browser execution slot for one provider operation. High-priority callers
// (user-initiated recheck/sync, refresh models, send, start session, open browser, add account) always preempt queued
// background callers and never wait on background stagger.
func (bg *browserGates) acquireOp(ctx context.Context, key, accountID string, high bool) (func(), error) {
	if bg == nil || key == "" {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bg.mu.Lock()
	m := bg.machineLocked(key)
	canEnter := !m.opBusy && (high || len(m.highWaiters) == 0)
	if canEnter {
		m.opBusy = true
		bg.mu.Unlock()
		return bg.opReleaser(key, accountID), nil
	}
	w := &gateWaiter{ch: make(chan struct{})}
	if high {
		m.highWaiters = append(m.highWaiters, w)
	} else {
		m.bgWaiters = append(m.bgWaiters, w)
	}
	bg.mu.Unlock()

	select {
	case <-w.ch:
		return bg.opReleaser(key, accountID), nil
	case <-ctx.Done():
		bg.mu.Lock()
		var removed bool
		if high {
			removed = removeGateWaiter(&m.highWaiters, w)
		} else {
			removed = removeGateWaiter(&m.bgWaiters, w)
		}
		bg.mu.Unlock()
		if !removed {
			// releaseOp already transferred opBusy=true to us; pass the baton immediately without updating lastEnd.
			bg.releaseOp(key, "", false)
		}
		return nil, ctx.Err()
	}
}

func (bg *browserGates) opReleaser(key, accountID string) func() {
	var once sync.Once
	return func() {
		once.Do(func() { bg.releaseOp(key, accountID, true) })
	}
}

func (bg *browserGates) releaseOp(key, accountID string, ran bool) {
	bg.mu.Lock()
	m := bg.machines[key]
	if m == nil {
		bg.mu.Unlock()
		return
	}
	if ran {
		m.lastAccount = accountID
		m.lastEnd = bg.now()
	}
	if len(m.highWaiters) > 0 {
		next := m.highWaiters[0]
		m.highWaiters = m.highWaiters[1:]
		close(next.ch)
		bg.mu.Unlock()
		return
	}
	if len(m.bgWaiters) > 0 {
		next := m.bgWaiters[0]
		m.bgWaiters = m.bgWaiters[1:]
		close(next.ch)
		bg.mu.Unlock()
		return
	}
	m.opBusy = false
	bg.mu.Unlock()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// withBrowserOp runs fn under the per-machine browser gate when adapter+cred targets a browser machine. If ctx expires
// while waiting for the machine's browser queue, it returns a retryable CodeBrowserBusy error.
func (s *Space) withBrowserOp(ctx context.Context, adapter provider.Adapter, cred, accountID string, high bool, fn func() error) error {
	key := browserMachineKey(adapter, cred)
	ticket := ticketFrom(ctx)
	if ticket.halted() {
		return errBudgetHalted
	}
	if key == "" {
		return fn()
	}
	release, err := s.club.browserGates.acquireOp(ctx, key, accountID, high)
	if err != nil {
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	defer release()
	if ticket.halted() {
		return errBudgetHalted // memory ran short while it waited for the browser: no page is opened
	}
	if !ticket.counted() {
		defer s.club.budget.occupy(key)()
	}
	return fn()
}

// WithBrowserGate runs fn under the per-machine browser operation gate for (machineID, backend) so out-of-band
// browser actions (such as Gemini multi-account discovery) never run concurrently with syncs on the same ego lite
// instance and preempt queued background syncs when high is true.
func (c *Club) WithBrowserGate(ctx context.Context, machineID, backend string, high bool, fn func() error) error {
	machineID = strings.TrimSpace(machineID)
	backend = strings.TrimSpace(backend)
	if c == nil || c.browserGates == nil || machineID == "" {
		return fn()
	}
	release, err := c.browserGates.acquireOp(ctx, machineID+"\x00"+backend, "discover", high)
	if err != nil {
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	defer release()
	if high {
		defer c.budget.occupy(machineID + "\x00" + backend)()
	}
	return fn()
}
