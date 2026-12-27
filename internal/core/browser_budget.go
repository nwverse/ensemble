package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/ensemble/internal/mempressure"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/store"
)

// The adaptive browser refresh (VVT-184): how often browser accounts are checked in the background, and how many at
// once, follow the memory pressure of the computer whose browser they use. It is off unless the owner turns it on;
// off, nothing here runs and BrowserPollInterval's rounds are as before.
//
// One browserBudget serves the whole Club. It counts per computer, not per browser backend: two backends on one Mac
// share one budget. Accounts due wait in one queue per backend, and a backend has at most one account holding a slot,
// so accounts that would only wait for each other in browserGates never use up the slots another backend could use.
// A slot comes before the gate's background turn; after the turn, and before every page after that, the pressure is
// looked at again, and under critical pressure both go back and the account returns to its queue.
//
// Only background checks need a slot: the scheduled ones, those the assistant's session listing starts
// (RefreshStaleAccounts) and the first sync of accounts paired in a batch or added beside a login (enqueueAsyncSync).
// Clearing a service's unread mark waits for critical pressure to end too. Everything the owner does and everything
// that brings back the answer to a message sent goes ahead whatever the pressure; its page work takes up slots
// (occupy), which holds back background checks only. browserGates keeps all it did: one operation at a time per
// backend, owner first, the stagger and the retry backoff.

// The adaptive policy's numbers. The levels' own are in package mempressure.
const (
	// DefaultRefreshMin and DefaultRefreshMax bound the adaptive interval unless the owner sets others.
	DefaultRefreshMin = 5 * time.Minute
	DefaultRefreshMax = 2 * time.Hour
	// DefaultRefreshConcurrency is one check at a time, as the fixed rounds have it; MaxRefreshConcurrency is the most
	// the owner may choose.
	DefaultRefreshConcurrency = 1
	MaxRefreshConcurrency     = 5
	// NeutralRefresh is the interval while the pressure is unknown and no fixed interval is set.
	NeutralRefresh = 30 * time.Minute
	// elevatedStretch is how many times the shortest interval an elevated pressure asks for.
	elevatedStretch = 4
	// budgetCooldown is the shortest time between two steps of a computer's slots, up or down (critical is at once).
	budgetCooldown = time.Minute
	// budgetTick is how often the budget looks at the pressure and at what is due.
	budgetTick = 5 * time.Second
)

// RefreshIntervals are the shortest and longest intervals the settings offer.
var RefreshIntervals = []string{"1m", "5m", "15m", "30m", "60m", "120m"}

const (
	refreshSetting  = "browser_refresh"
	refreshFixed    = "fixed"
	refreshAdaptive = "adaptive"
	// ThisComputer names, in the status, the computer Ensemble runs on.
	ThisComputer = "this_computer"
)

// RefreshPolicy is how browser accounts are checked in the background: at BrowserPollInterval (the zero value), or
// Adaptive, every Min to Max and at most Concurrency at once per computer.
type RefreshPolicy struct {
	Adaptive    bool
	Min, Max    time.Duration
	Concurrency int
}

// ParseRefreshPolicy reads the settings' form; what is left out has its default.
func ParseRefreshPolicy(in protocol.BrowserRefresh) (RefreshPolicy, error) {
	p := RefreshPolicy{Min: DefaultRefreshMin, Max: DefaultRefreshMax, Concurrency: DefaultRefreshConcurrency}
	switch in.Mode {
	case "", refreshFixed:
	case refreshAdaptive:
		p.Adaptive = true
	default:
		return RefreshPolicy{}, badInput("browser_refresh.mode must be fixed or adaptive")
	}
	for _, x := range []struct {
		raw string
		to  *time.Duration
	}{{in.MinInterval, &p.Min}, {in.MaxInterval, &p.Max}} {
		if x.raw == "" {
			continue
		}
		if !slices.Contains(RefreshIntervals, x.raw) {
			return RefreshPolicy{}, badInput("browser_refresh intervals must be one of " + strings.Join(RefreshIntervals, ", "))
		}
		*x.to, _ = time.ParseDuration(x.raw)
	}
	if p.Min > p.Max {
		return RefreshPolicy{}, badInput("browser_refresh.min_interval is longer than max_interval")
	}
	if in.MaxConcurrency != 0 {
		if in.MaxConcurrency < 1 || in.MaxConcurrency > MaxRefreshConcurrency {
			return RefreshPolicy{}, badInput("browser_refresh.max_concurrency must be 1 to 5")
		}
		p.Concurrency = in.MaxConcurrency
	}
	return p, nil
}

// SetRefreshPolicy changes the background refresh policy, live.
func (c *Club) SetRefreshPolicy(p RefreshPolicy) { c.budget.setPolicy(p) }

// RefreshPolicy is the background refresh policy in force.
func (c *Club) RefreshPolicy() RefreshPolicy {
	c.budget.mu.Lock()
	defer c.budget.mu.Unlock()
	return c.budget.policy
}

// loadRefreshPolicy applies what the default space saved (saveRefreshPolicy). Settings that cannot be read, or that a
// newer version wrote, leave the fixed policy.
func (c *Club) loadRefreshPolicy(ctx context.Context, st store.Store) {
	raw, ok, err := st.Setting(ctx, refreshSetting)
	if err != nil || !ok {
		return
	}
	var in protocol.BrowserRefresh
	if err = json.Unmarshal([]byte(raw), &in); err == nil {
		err = c.applyRefresh(in)
	}
	if err != nil {
		c.opts.Log.Warn("saved browser refresh settings ignored", "err", err)
	}
}

func (c *Club) applyRefresh(in protocol.BrowserRefresh) error {
	p, err := ParseRefreshPolicy(in)
	if err != nil {
		return err
	}
	if in.Interval != "" {
		d, err := ParseBrowserPollInterval(in.Interval)
		if err != nil {
			return badInput(err.Error())
		}
		c.SetBrowserPollInterval(d)
	}
	c.SetRefreshPolicy(p)
	return nil
}

// refreshLocked says whether this space may not change the policy: only the standalone default space keeps it; the
// extension's comes from the host's settings.
func (s *Space) refreshLocked() bool {
	return !s.club.opts.StandaloneLifecycle || s.name != DefaultSpace
}

// saveRefresh applies and saves in, where an empty field keeps what is in force.
func (s *Space) saveRefresh(ctx context.Context, in protocol.BrowserRefresh) error {
	if s.refreshLocked() {
		return badInput("browser_refresh managed by host")
	}
	now := s.refreshSettings()
	in = protocol.BrowserRefresh{Mode: cmp.Or(in.Mode, now.Mode), Interval: cmp.Or(in.Interval, now.Interval),
		MinInterval: cmp.Or(in.MinInterval, now.MinInterval), MaxInterval: cmp.Or(in.MaxInterval, now.MaxInterval),
		MaxConcurrency: cmp.Or(in.MaxConcurrency, now.MaxConcurrency)}
	if _, err := ParseRefreshPolicy(in); err != nil {
		return err
	}
	if _, err := ParseBrowserPollInterval(in.Interval); err != nil {
		return badInput(err.Error())
	}
	b, _ := json.Marshal(in)
	if err := s.store.PutSetting(ctx, refreshSetting, string(b)); err != nil {
		return err
	}
	return s.club.applyRefresh(in)
}

func (s *Space) refreshSettings() protocol.BrowserRefresh {
	p := s.club.RefreshPolicy()
	out := protocol.BrowserRefresh{Mode: refreshFixed, Interval: FormatBrowserPollInterval(s.club.BrowserPollInterval()),
		MinInterval: FormatBrowserPollInterval(p.Min), MaxInterval: FormatBrowserPollInterval(p.Max), MaxConcurrency: p.Concurrency}
	if p.Adaptive {
		out.Mode = refreshAdaptive
	}
	return out
}

// errBudgetHalted is a background check stopped before it opened its next page: memory ran short, or the page it would
// use is not to be touched. The account is not at fault and goes back to its queue.
var errBudgetHalted = errors.New("background check held back")

// browserBudget is the club's background checks under the adaptive policy. mu may be held while taking browserGates'
// lock, never the other way round.
type browserBudget struct {
	c       *Club
	enabled atomic.Bool // policy.Adaptive, for the paths that only ask that
	monitor *mempressure.Monitor
	manual  bool // tests call tick themselves

	mu      sync.Mutex
	policy  RefreshPolicy
	looping bool
	hosts   map[string]*hostBudget
	tried   map[string]time.Time // space|account -> when a check last ended, whether or not it advanced LastSyncedAt
}

// hostBudget is one computer's share.
type hostBudget struct {
	id     string
	state  mempressure.State
	slots  int       // how many background checks may run now
	moved  time.Time // when slots last changed, or could not have
	checks int       // background checks running
	others int       // operations running that need no slot
	lanes  map[string]*budgetLane
	order  []string // lanes, oldest first
	next   int      // where in order the next slot is offered first
	inUse  int      // backends with an account, at the last tick
}

// budgetLane is one browser backend of a computer, by browserMachineKey.
type budgetLane struct {
	queue   []*budgetJob
	running *budgetJob
}

type budgetJob struct {
	space   *Space
	account string
	lane    string
	host    string
	asked   bool   // submitted, not only due
	paused  bool   // it was due during critical pressure
	waits   bool   // one of its sessions is waiting for its agent
	hold    string // why its page is not to be touched (pageHold)
	cancel  context.CancelFunc
}

func (j *budgetJob) is(s *Space, account string) bool { return j.space == s && j.account == account }

func newBrowserBudget(c *Club) *browserBudget {
	b := &browserBudget{c: c, hosts: map[string]*hostBudget{}, tried: map[string]time.Time{},
		policy: RefreshPolicy{Min: DefaultRefreshMin, Max: DefaultRefreshMax, Concurrency: DefaultRefreshConcurrency}}
	if c.opts.MemoryPressure != nil {
		b.monitor = mempressure.NewMonitor(c.opts.MemoryPressure)
	}
	return b
}

func (b *browserBudget) on() bool { return b.enabled.Load() }

func (b *browserBudget) setPolicy(p RefreshPolicy) {
	p.Min, p.Max = cmp.Or(p.Min, DefaultRefreshMin), cmp.Or(p.Max, DefaultRefreshMax)
	p.Concurrency = cmp.Or(p.Concurrency, DefaultRefreshConcurrency)
	b.mu.Lock()
	was := b.policy.Adaptive
	b.policy = p
	b.enabled.Store(p.Adaptive)
	var left []*budgetJob
	if was != p.Adaptive {
		if b.monitor != nil {
			b.monitor.Reset() // a level from before the break says nothing about now
		}
		for _, h := range b.hosts {
			h.state, h.slots, h.moved = mempressure.State{}, 0, time.Time{}
			for _, l := range h.lanes {
				left, l.queue = append(left, l.queue...), nil
			}
		}
	}
	loop := p.Adaptive && !b.looping && !b.manual
	b.looping = b.looping || loop
	b.mu.Unlock()
	for _, j := range left {
		if j.asked { // the fixed rounds would not run it
			j.space.enqueueAsyncSync(j.account)
		}
	}
	if loop {
		b.c.goTracked(b.loop)
	}
}

func (b *browserBudget) loop() {
	t := time.NewTicker(budgetTick)
	defer t.Stop()
	for {
		b.mu.Lock()
		if !b.policy.Adaptive || b.c.ctx.Err() != nil {
			b.looping = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		b.tick(b.c.ctx)
		select {
		case <-b.c.ctx.Done():
		case <-t.C:
		}
	}
}

// tick looks at the pressure, queues what is due and starts what has a slot.
func (b *browserBudget) tick(ctx context.Context) {
	if !b.on() {
		return
	}
	b.mu.Lock()
	b.observeLocked()
	b.mu.Unlock()
	inUse := map[string]map[string]bool{}
	spaces := b.c.openSpaces()
	for _, s := range spaces {
		b.collect(ctx, s, inUse)
	}
	b.mu.Lock()
	for id, h := range b.hosts {
		h.inUse = len(inUse[id])
	}
	b.mu.Unlock()
	for _, s := range spaces {
		if s.retryHeldUnread(ctx) {
			break // one at a tick: what waited for memory does not come back all at once
		}
	}
	b.dispatch()
}

func (c *Club) openSpaces() []*Space {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*Space, 0, len(c.spaces))
	for _, s := range c.spaces {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b *Space) int { return strings.Compare(a.name, b.name) })
	return out
}

func (b *browserBudget) hostOf(lane string) string {
	id, _, _ := strings.Cut(lane, "\x00")
	if slices.Contains(b.c.opts.LocalMachines, id) {
		return ThisComputer
	}
	return id
}

func (b *browserBudget) hostLocked(lane string) *hostBudget {
	id := b.hostOf(lane)
	h := b.hosts[id]
	if h == nil {
		h = &hostBudget{id: id, lanes: map[string]*budgetLane{}}
		b.hosts[id] = h
		b.stepLocked(h, b.c.Now().Round(0))
	}
	return h
}

func (h *hostBudget) lane(key string) *budgetLane {
	l := h.lanes[key]
	if l == nil {
		l = &budgetLane{}
		h.lanes[key] = l
		h.order = append(h.order, key)
	}
	return l
}

// observeLocked brings every computer's pressure and slots up to now. It is called wherever they matter, not only by
// tick, so nothing starts on a reading from before the computer slept.
func (b *browserBudget) observeLocked() {
	now := b.c.Now().Round(0)
	for _, h := range b.hosts {
		b.stepLocked(h, now)
	}
}

const (
	remoteReason    = "the memory pressure of that computer cannot be read from here"
	noMonitorReason = "memory pressure is not read here"
)

// stepLocked moves h's slots: none at critical pressure; one while the pressure is unknown; one less a cooldown while
// it is elevated, down to one; one more a cooldown while it is normal, up to what the owner allows. now is
// wall-clock time.
func (b *browserBudget) stepLocked(h *hostBudget, now time.Time) {
	was := h.state.Level
	switch {
	case h.id != ThisComputer:
		h.state = mempressure.State{Reason: remoteReason}
	case b.monitor == nil:
		h.state = mempressure.State{Reason: noMonitorReason}
	default:
		var changed bool
		if h.state, changed = b.monitor.Observe(now); changed {
			b.c.opts.Log.Info("memory pressure", "level", h.state.Level.String(), "reason", h.state.Reason,
				"browser_refresh", b.intervalText(h.state.Level))
		}
	}
	if h.moved.After(now) {
		h.moved = now // the clock was set back
	}
	cooled := now.Sub(h.moved) >= budgetCooldown
	set := func(n int) { h.slots, h.moved = n, now }
	switch h.state.Level {
	case mempressure.Critical:
		set(0)
	case mempressure.Unknown:
		set(1)
	case mempressure.Elevated:
		if h.slots == 0 {
			set(1)
		} else if h.slots > 1 && cooled {
			set(h.slots - 1)
		}
	case mempressure.Normal:
		if h.slots < b.policy.Concurrency && cooled {
			set(h.slots + 1)
		}
	}
	h.slots = min(h.slots, b.policy.Concurrency)
	if h.state.Level == mempressure.Critical && was != mempressure.Critical {
		for _, l := range h.lanes {
			for _, j := range l.queue {
				j.paused = true
			}
			if l.running != nil && l.running.cancel != nil {
				l.running.cancel() // it is still waiting for the browser's turn: it gives its place back
			}
		}
	}
}

// intervalLocked is how often an account is checked at a level. During critical pressure nothing starts; the elevated
// interval says which accounts are waiting then.
func (b *browserBudget) intervalLocked(l mempressure.Level) time.Duration {
	p, d := b.policy, time.Duration(0)
	switch l {
	case mempressure.Normal:
		d = p.Min
	case mempressure.Elevated, mempressure.Critical:
		d = elevatedStretch * p.Min
	default:
		if d = b.c.BrowserPollInterval(); d <= 0 {
			d = NeutralRefresh
		}
	}
	return min(max(d, p.Min), p.Max)
}

func (b *browserBudget) intervalText(l mempressure.Level) string {
	if l == mempressure.Critical {
		return "paused"
	}
	return FormatBrowserPollInterval(b.intervalLocked(l))
}

// lastRefreshLocked is when the account was last checked, or a check of it last failed; zero for never, and for a time the
// clock has yet to reach (it was set back).
func (b *browserBudget) lastRefreshLocked(s *Space, a store.Account, now time.Time) time.Time {
	var last time.Time
	if a.LastSyncedAt > 0 {
		last = time.UnixMilli(a.LastSyncedAt)
	}
	if t := b.tried[s.name+"|"+a.AccountID]; t.After(last) {
		last = t
	}
	if last.After(now) {
		return time.Time{}
	}
	return last
}

// scheduled says whether an account is checked in the background at all, as pollRound has it: a paused account and one
// whose agent reports through the reverse MCP gateway are not, one in error only every authRetryMs.
func (s *Space) scheduled(ctx context.Context, a store.Account) bool {
	return (a.Status == protocol.AccountActive || a.Status == protocol.AccountError) &&
		s.providerIsBrowser(a.Provider) && !s.club.mcpPairedAccount(ctx, a.AccountID)
}

// collect queues the space's accounts that are due, the one checked longest ago first, brings what is known of the
// queued ones up to date, and adds the backends its accounts use to inUse, by computer.
func (b *browserBudget) collect(ctx context.Context, s *Space, inUse map[string]map[string]bool) {
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		s.log().Warn("list accounts failed", "space", s.name, "err", err)
		return
	}
	now := b.c.Now().Round(0)
	type due struct {
		job  *budgetJob
		last time.Time
	}
	var all []due
	for _, a := range accounts {
		if !s.scheduled(ctx, a) {
			continue
		}
		_, lane, _ := s.browserAccountMachine(ctx, a.AccountID)
		b.mu.Lock()
		h := b.hostLocked(lane)
		if inUse[h.id] == nil {
			inUse[h.id] = map[string]bool{}
		}
		inUse[h.id][lane] = true
		last := b.lastRefreshLocked(s, a, now)
		every := b.intervalLocked(h.state.Level)
		b.mu.Unlock()
		if a.Status == protocol.AccountError {
			every = max(every, authRetryMs*time.Millisecond)
		}
		if last.IsZero() || now.Sub(last) >= every {
			all = append(all, due{&budgetJob{space: s, account: a.AccountID, lane: lane, host: h.id}, last})
		}
	}
	slices.SortStableFunc(all, func(x, y due) int { return x.last.Compare(y.last) })
	b.mu.Lock()
	for _, d := range all {
		b.enqueueLocked(d.job)
	}
	var queued []*budgetJob
	for _, h := range b.hosts {
		for _, l := range h.lanes {
			for _, j := range l.queue {
				if j.space == s {
					queued = append(queued, j)
				}
			}
		}
	}
	b.mu.Unlock()
	for _, j := range queued {
		hold, waits := s.pageHold(ctx, j.account), s.awaitsAgent(ctx, j.account)
		b.mu.Lock()
		j.hold, j.waits = hold, waits
		b.mu.Unlock()
	}
}

// enqueueLocked adds j to its backend's queue unless its account is there or running already.
func (b *browserBudget) enqueueLocked(j *budgetJob) {
	h := b.hostLocked(j.lane)
	l := h.lane(j.lane)
	if l.running != nil && l.running.is(j.space, j.account) {
		return
	}
	j.paused = h.state.Level == mempressure.Critical
	for _, q := range l.queue {
		if q.is(j.space, j.account) {
			q.asked, q.paused = q.asked || j.asked, q.paused || j.paused
			return
		}
	}
	l.queue = append(l.queue, j)
}

// submit queues a background check of a browser account that no schedule asked for. It answers false, having done
// nothing, when the adaptive policy is off or the account uses no browser: the caller runs it as before.
func (b *browserBudget) submit(ctx context.Context, s *Space, account string) bool {
	if !b.on() {
		return false
	}
	browser, lane, _ := s.browserAccountMachine(ctx, account)
	if !browser {
		return false
	}
	j := &budgetJob{space: s, account: account, lane: lane, host: b.hostOf(lane), asked: true}
	j.hold, j.waits = s.pageHold(ctx, account), s.awaitsAgent(ctx, account)
	b.mu.Lock()
	if !b.policy.Adaptive {
		b.mu.Unlock()
		return false
	}
	b.enqueueLocked(j)
	b.mu.Unlock()
	b.dispatch()
	return true
}

// dispatch starts what has a slot.
func (b *browserBudget) dispatch() {
	var start []*budgetJob
	b.mu.Lock()
	if b.policy.Adaptive {
		b.observeLocked()
		for _, h := range b.hosts {
			for h.checks+h.others < h.slots {
				j := h.pick(b.c.browserGates.idle)
				if j == nil {
					break
				}
				h.checks++
				h.lanes[j.lane].running = j
				start = append(start, j)
			}
		}
	}
	b.mu.Unlock()
	for _, j := range start {
		b.c.goTracked(func() { b.run(j) })
	}
}

// pick takes the next job: a backend at a time in turn, each only while it runs none and its gate is free. After a
// pause the accounts whose sessions wait for their agent go first.
func (h *hostBudget) pick(idle func(lane string) bool) *budgetJob {
	for _, waiting := range []bool{true, false} {
		for i := range h.order {
			at := (h.next + i) % len(h.order)
			l := h.lanes[h.order[at]]
			if l.running != nil || len(l.queue) == 0 || !idle(h.order[at]) {
				continue
			}
			for n, j := range l.queue {
				if j.hold != "" || waiting && !(j.paused && j.waits) {
					continue
				}
				l.queue = slices.Delete(l.queue, n, n+1)
				h.next = at + 1
				return j
			}
		}
	}
	return nil
}

// run checks one account and gives its slot back.
func (b *browserBudget) run(j *budgetJob) {
	ctx := withTicket(b.c.ctx, &budgetTicket{b: b, host: j.host, job: j})
	_, err := j.space.syncAccount(ctx, j.account, "", false, false)
	halted := errors.Is(err, errBudgetHalted)
	hold := ""
	if halted {
		hold = j.space.pageHold(b.c.ctx, j.account)
	}
	b.mu.Lock()
	h := b.hosts[j.host]
	h.checks--
	h.lanes[j.lane].running = nil
	again := false
	switch {
	case !halted:
		b.tried[j.space.name+"|"+j.account] = b.c.Now().Round(0)
	case !b.policy.Adaptive:
		again = j.asked
	default:
		j.hold, j.paused = hold, j.paused || h.state.Level == mempressure.Critical
		h.lanes[j.lane].queue = slices.Insert(h.lanes[j.lane].queue, 0, j)
	}
	b.mu.Unlock()
	if again {
		j.space.enqueueAsyncSync(j.account)
	}
	j.space.reapBrowserTabs(b.c.ctx, false)
	b.dispatch()
}

// occupy counts page work that needs no slot while it runs; the function it answers ends that. It never waits.
func (b *browserBudget) occupy(lane string) func() {
	if !b.on() {
		return func() {}
	}
	b.mu.Lock()
	h := b.hostLocked(lane)
	h.others++
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		h.others--
		b.mu.Unlock()
	}
}

// budgetTicket marks a context as background work under the adaptive policy: a queued check (job), or an errand that
// only keeps away from critical pressure. A nil ticket is everything else, which nothing here stops.
type budgetTicket struct {
	b    *browserBudget
	host string
	job  *budgetJob
}

type budgetTicketKey struct{}

func withTicket(ctx context.Context, t *budgetTicket) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, budgetTicketKey{}, t)
}

func ticketFrom(ctx context.Context) *budgetTicket {
	t, _ := ctx.Value(budgetTicketKey{}).(*budgetTicket)
	return t
}

// errand is a ticket for background page work other than an account's check; nil when nothing holds it back.
func (b *browserBudget) errand(lane string) *budgetTicket {
	if !b.on() || lane == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return &budgetTicket{b: b, host: b.hostLocked(lane).id}
}

// halted says whether the work must not open another page now.
func (t *budgetTicket) halted() bool {
	if t == nil {
		return false
	}
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	if !t.b.policy.Adaptive {
		return false
	}
	t.b.observeLocked()
	return t.b.hosts[t.host].state.Level == mempressure.Critical
}

// counted says whether the work already has a slot.
func (t *budgetTicket) counted() bool { return t != nil && t.job != nil }

// afterPause says whether the check was due during critical pressure.
func (t *budgetTicket) afterPause() bool {
	if !t.counted() {
		return false
	}
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	return t.job.paused
}

// waiting is ctx for the wait for the browser's background turn, ended early when the pressure becomes critical; call
// done once the wait is over.
func (t *budgetTicket) waiting(ctx context.Context) (wait context.Context, done func()) {
	if !t.counted() {
		return ctx, func() {}
	}
	wait, cancel := context.WithCancel(ctx)
	t.b.mu.Lock()
	t.job.cancel = cancel
	if t.b.policy.Adaptive && t.b.hosts[t.host].state.Level == mempressure.Critical {
		cancel()
	}
	t.b.mu.Unlock()
	return wait, func() {
		t.b.mu.Lock()
		t.job.cancel = nil
		t.b.mu.Unlock()
		cancel()
	}
}

// pageHold says why a background check must keep away from the account's page: "approval" (a card or a live
// conversation is on it), "open" (the owner has it open) or "sending"; "" when it may be read.
func (s *Space) pageHold(ctx context.Context, account string) string {
	a, ok, err := s.store.Account(ctx, account)
	if err != nil || !ok {
		return ""
	}
	adapter, ok := s.club.opts.Registry.Get(a.Provider)
	if !ok {
		return ""
	}
	h, ok := adapter.(interface{ PageHold(cred string) string })
	if !ok {
		return ""
	}
	cred, found, err := s.vault.Get(ctx, account)
	if err != nil || !found {
		return ""
	}
	return h.PageHold(cred)
}

func running(x store.Session) bool {
	return NormalizeSessionStatus(x.Ref["status"]) == protocol.SessionStatusRunning
}

// awaitsAgent says whether one of the account's sessions was last seen with its agent at work.
func (s *Space) awaitsAgent(ctx context.Context, account string) bool {
	sessions, err := s.store.AccountSessions(ctx, account)
	return err == nil && slices.ContainsFunc(sessions, running)
}

// waitingFirst is due with the sessions whose agent was last seen at work in front. sessionsDue puts first those sent
// to within half an hour; one started before a longer pause would otherwise wait for its turn in the rotation, and its
// status only settles once it is read (settleStatus). They are marked in hot, for a provider that paces its reads.
func waitingFirst(due, sessions []store.Session, hot map[string]bool) []store.Session {
	var out []store.Session
	for _, x := range sessions {
		if running(x) {
			out = append(out, x)
			hot[x.SessionKey] = true
		}
	}
	for _, x := range due {
		if !running(x) {
			out = append(out, x)
		}
	}
	return out[:min(len(out), max(len(due), sessionsPerSync))]
}

// refreshStatus is what the adaptive policy is doing, for the space's own accounts; nil while it is off.
func (s *Space) refreshStatus(ctx context.Context) *protocol.BrowserRefreshStatus {
	b := s.club.budget
	if !b.on() {
		return nil
	}
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return nil
	}
	now := b.c.Now().Round(0)
	out := &protocol.BrowserRefreshStatus{Computers: []protocol.BrowserComputer{}}
	at := map[string]int{}
	ms := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.UnixMilli()
	}
	for _, a := range accounts {
		if !s.scheduled(ctx, a) {
			continue
		}
		_, lane, _ := s.browserAccountMachine(ctx, a.AccountID)
		b.mu.Lock()
		h := b.hostLocked(lane)
		i, seen := at[h.id]
		if !seen {
			b.stepLocked(h, now)
			i = len(out.Computers)
			at[h.id] = i
			c := protocol.BrowserComputer{ID: h.id, Pressure: h.state.Level.String(), Reason: h.state.Reason,
				Readable: h.id == ThisComputer && b.monitor != nil, SampledAt: ms(h.state.SampledAt),
				Interval: FormatBrowserPollInterval(b.intervalLocked(h.state.Level)), Paused: h.state.Level == mempressure.Critical,
				MaxConcurrency: b.policy.Concurrency, Slots: h.slots, Backends: h.inUse, AtOnce: min(h.slots, h.inUse),
				Running: h.checks, Others: h.others}
			for _, l := range h.lanes {
				c.Queued += len(l.queue)
			}
			out.Computers = append(out.Computers, c)
		}
		c := &out.Computers[i]
		last := b.lastRefreshLocked(s, a, now)
		x := protocol.AccountRefresh{AccountID: a.AccountID, LastAt: a.LastSyncedAt, State: "scheduled"}
		every := b.intervalLocked(h.state.Level)
		if a.Status == protocol.AccountError {
			every = max(every, authRetryMs*time.Millisecond)
		}
		next := now
		if !last.IsZero() && last.Add(every).After(now) {
			next = last.Add(every)
		}
		if l := h.lanes[lane]; l != nil {
			if l.running != nil && l.running.is(s, a.AccountID) {
				x.State = "running"
			}
			for _, j := range l.queue {
				if j.is(s, a.AccountID) {
					x.State, x.WaitingFor = "queued", cmp.Or(j.hold, "turn")
				}
			}
		}
		if c.Paused && x.State != "running" {
			x.WaitingFor = "memory"
		}
		if x.State == "scheduled" && x.WaitingFor == "" {
			x.NextAt = ms(next)
			if c.NextAt == 0 || x.NextAt < c.NextAt {
				c.NextAt = x.NextAt
			}
		}
		c.LastAt = max(c.LastAt, a.LastSyncedAt)
		c.Accounts = append(c.Accounts, x)
		b.mu.Unlock()
	}
	return out
}

// RefreshStatus is club.settings.get's browser_refresh.
func (s *Space) RefreshStatus(ctx context.Context) protocol.BrowserRefresh {
	out := s.refreshSettings()
	out.Locked, out.Status = s.refreshLocked(), s.refreshStatus(ctx)
	return out
}
