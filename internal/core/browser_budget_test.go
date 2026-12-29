package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/mempressure"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// budgetBrowser is a browser provider whose reads run until the test lets them go, and which knows whose they are: a
// background check carries a budget ticket, the owner's actions and receipts do not. A page is open per account; a
// read or a send of an account without one opens it.
type budgetBrowser struct {
	mu      sync.Mutex
	block   bool                     // hold every list read until release
	gates   map[string]chan struct{} // the held reads, by account
	started []string                 // accounts whose background checks listed sessions, in order
	bgPages int                      // pages background checks opened
	pages   map[string]bool          // open pages
	reopens int                      // pages receipts had to open again
	reused  int                      // receipts read in the page the send left
	sends   map[string]int           // sends by account
	clears  int
	hold    map[string]string
	list    func(account string) []provider.RemoteSession
	order   []string // sessions whose messages were read, in order
	running int
	most    int
	unread  bool
}

func newBudgetBrowser() *budgetBrowser {
	return &budgetBrowser{gates: map[string]chan struct{}{}, pages: map[string]bool{}, sends: map[string]int{}, hold: map[string]string{}}
}

func (f *budgetBrowser) Name() string       { return "gemini_tasks" }
func (f *budgetBrowser) Connection() string { return protocol.ConnectionBrowser }
func (f *budgetBrowser) Machine(cred string) (string, string) {
	p := strings.Split(cred, "/") // machine/backend/account
	return p[0], p[1]
}

func who(cred string) string { return strings.Split(cred, "/")[2] }

func (f *budgetBrowser) Verify(_ context.Context, cred string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "gemini:" + cred, Alias: who(cred)}, nil
}

func (f *budgetBrowser) open(ctx context.Context, cred string) {
	bg := ticketFrom(ctx).counted()
	switch {
	case f.pages[cred]:
		if !bg {
			f.reused++
		}
	case bg:
		f.bgPages++
	default:
		f.reopens++
	}
}

func (f *budgetBrowser) ListSessions(ctx context.Context, cred string) ([]provider.RemoteSession, error) {
	f.mu.Lock()
	f.running++
	f.most = max(f.most, f.running)
	if ticketFrom(ctx).counted() {
		f.started = append(f.started, who(cred))
		f.bgPages++
	}
	var wait chan struct{}
	if f.block {
		wait = make(chan struct{})
		f.gates[who(cred)] = wait
	}
	list := f.list
	f.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	f.running--
	f.mu.Unlock()
	if list != nil {
		return list(who(cred)), nil
	}
	return []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}, nil
}

func (f *budgetBrowser) ListMessages(ctx context.Context, cred string, ref provider.SessionRef, _ provider.ListOptions) (provider.RemotePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open(ctx, cred)
	f.order = append(f.order, ref.ExternalID)
	if f.sends[cred] > 0 {
		return provider.RemotePage{Messages: []provider.RemoteMessage{{ExternalID: "r1", Role: "assistant",
			Blocks: []protocol.Block{{Type: "text", Text: "done"}}, CreateTimeMs: 1_800_000_500_000}}}, nil
	}
	return provider.RemotePage{}, nil
}

func (f *budgetBrowser) Send(_ context.Context, cred string, _ provider.SessionRef, _ provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends[cred]++
	f.pages[cred] = true
	return provider.SendResult{Status: provider.Sent}, nil
}

func (f *budgetBrowser) PageHold(cred string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hold[who(cred)]
}

func (f *budgetBrowser) ReportsUnread() bool       { return f.unread }
func (f *budgetBrowser) SupportsUnreadClear() bool { return f.unread }
func (f *budgetBrowser) ClearUnread(context.Context, string, provider.SessionRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clears++
	return nil
}

// let lets the held read of an account go.
func (f *budgetBrowser) let(account string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ch := f.gates[account]; ch != nil {
		close(ch)
		delete(f.gates, account)
	}
}

func (f *budgetBrowser) at(get func() int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return get()
}

func (f *budgetBrowser) held() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.gates))
	for k := range f.gates {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (f *budgetBrowser) begun() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.started)
}

// apiEcho is an API account beside the browser ones.
type apiEcho struct {
	mu     sync.Mutex
	lists  int
	pushed bool // the provider's push said the session changed
}

func (a *apiEcho) Name() string       { return "groq" }
func (a *apiEcho) Connection() string { return "api" }
func (a *apiEcho) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "groq:1", Alias: "api"}, nil
}
func (a *apiEcho) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lists++
	return []provider.RemoteSession{{ExternalID: "main", Title: "api", Kind: protocol.KindMain, CanSend: true}}, nil
}
func (a *apiEcho) ListMessages(context.Context, string, provider.SessionRef, provider.ListOptions) (provider.RemotePage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.pushed {
		return provider.RemotePage{}, nil
	}
	return provider.RemotePage{Messages: []provider.RemoteMessage{{ExternalID: "pushed", Role: protocol.RoleAssistant,
		Blocks: []protocol.Block{protocol.TextBlock("done")}, CreateTimeMs: 1_800_000_500_000}}}, nil
}

// Watch is the provider's push: the session changes once, at once.
func (a *apiEcho) Watch(_ context.Context, _ string, _ provider.SessionRef, event func(provider.WatchEvent) bool) error {
	a.mu.Lock()
	a.pushed = true
	a.mu.Unlock()
	event(provider.WatchChanged)
	return nil
}
func (a *apiEcho) Send(context.Context, string, provider.SessionRef, provider.Outgoing, provider.SendContext) (provider.SendResult, error) {
	return provider.SendResult{Status: provider.Sent}, nil
}

// budgetFixture is a club on a fake clock whose budget the test ticks itself. Machines "mac-a" and "mac-b" are this
// computer's two browsers; any other id is another computer.
type budgetFixture struct {
	t     *testing.T
	club  *Club
	space *Space
	f     *budgetBrowser
	api   *apiEcho
	clk   *clock
	ids   map[string]string // account name -> id

	mu  sync.Mutex
	r   mempressure.Reading
	err error
}

func (fx *budgetFixture) read() (mempressure.Reading, error) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.r, fx.err
}

func (fx *budgetFixture) native(l uint32) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.r, fx.err = mempressure.Reading{Native: l}, nil
}

func setupBudget(t *testing.T, creds ...string) *budgetFixture {
	t.Helper()
	fx := &budgetFixture{t: t, f: newBudgetBrowser(), api: &apiEcho{}, clk: &clock{t: time.UnixMilli(1_800_000_000_000)}, ids: map[string]string{}}
	fx.native(1)
	fx.club = New(Options{Registry: provider.NewRegistry(fx.f, fx.api), Now: fx.clk.Now, FollowUps: []time.Duration{},
		BrowserSyncStagger: -1, AsyncInitialSyncDelay: -1, ReapInterval: -1, StandaloneLifecycle: true,
		MemoryPressure: fx.read, LocalMachines: []string{"mac-a", "mac-b", "mac-c"}})
	fx.club.budget.manual = true
	t.Cleanup(func() {
		fx.f.mu.Lock()
		fx.f.block = false
		fx.f.mu.Unlock()
		for _, a := range fx.f.held() {
			fx.f.let(a)
		}
		fx.club.Close()
	})
	var err error
	if fx.space, err = fx.club.Space(context.Background(), DefaultSpace); err != nil {
		t.Fatal(err)
	}
	for _, c := range creds {
		fx.add(c)
	}
	return fx
}

func (fx *budgetFixture) add(cred string) string {
	fx.t.Helper()
	a, err := fx.space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: "gemini_tasks", Credential: cred})
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.ids[who(cred)] = a.AccountID
	return a.AccountID
}

// adaptive turns the policy on: every 5m to 120m, at most n at once.
func (fx *budgetFixture) adaptive(n int) {
	fx.club.SetRefreshPolicy(RefreshPolicy{Adaptive: true, Min: 5 * time.Minute, Max: 2 * time.Hour, Concurrency: n})
}

func (fx *budgetFixture) tick() {
	fx.clk.advance(budgetTick)
	fx.club.budget.tick(context.Background())
}

func (fx *budgetFixture) ticks(d time.Duration) {
	for range int(d / budgetTick) {
		fx.tick()
	}
}

// quiet waits until no check runs, and no job is about to.
func (fx *budgetFixture) quiet() {
	fx.t.Helper()
	eventually(fx.t, "the checks to end", func() bool { c := fx.computer(ThisComputer); return c.Running == 0 })
}

func (fx *budgetFixture) status() *protocol.BrowserRefreshStatus {
	fx.t.Helper()
	st := fx.space.refreshStatus(context.Background())
	if st == nil {
		fx.t.Fatal("no status")
	}
	return st
}

func (fx *budgetFixture) computer(id string) protocol.BrowserComputer {
	fx.t.Helper()
	for _, c := range fx.status().Computers {
		if c.ID == id {
			return c
		}
	}
	return protocol.BrowserComputer{}
}

func (fx *budgetFixture) account(name string) protocol.AccountRefresh {
	fx.t.Helper()
	for _, c := range fx.status().Computers {
		for _, a := range c.Accounts {
			if a.AccountID == fx.ids[name] {
				return a
			}
		}
	}
	fx.t.Fatalf("no status of %s", name)
	return protocol.AccountRefresh{}
}

// calm runs long enough at normal pressure for the budget to reach n slots.
func (fx *budgetFixture) calm(n int) {
	fx.t.Helper()
	fx.native(1)
	for range 400 {
		if fx.computer(ThisComputer).Slots == n && fx.computer(ThisComputer).Pressure == "normal" {
			return
		}
		fx.tick()
		fx.quiet()
	}
	fx.t.Fatalf("slots = %+v, want %d", fx.computer(ThisComputer), n)
}

func (fx *budgetFixture) block(on bool) {
	fx.f.mu.Lock()
	defer fx.f.mu.Unlock()
	fx.f.block = on
}

func (fx *budgetFixture) begun(n int) {
	fx.t.Helper()
	eventually(fx.t, fmt.Sprintf("%d reads held", n), func() bool { return len(fx.f.held()) == n })
}

func (fx *budgetFixture) forget() {
	fx.f.mu.Lock()
	defer fx.f.mu.Unlock()
	fx.f.started, fx.f.order, fx.f.bgPages, fx.f.most, fx.f.reopens, fx.f.reused = nil, nil, 0, 0, 0, 0
}

// Two browsers on one Mac and one on another computer: critical pressure on the Mac stops both of its browsers, and
// neither the other computer nor API accounts nor what the owner does.
func TestBudgetCountsByComputerNotBackend(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "mac-b/orca/b", "chicago/ego/c")
	push, err := fx.space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: "groq", Credential: "test-api-key"})
	if err != nil {
		t.Fatal(err)
	}
	fx.adaptive(3)
	fx.calm(3)
	if n := len(fx.status().Computers); n != 2 {
		t.Fatalf("%d computers, want 2 (two backends share one): %+v", n, fx.status())
	}
	if c := fx.computer(ThisComputer); c.Backends != 2 || c.AtOnce != 2 {
		t.Fatalf("this computer = %+v, want 3 slots but 2 at once", c)
	}
	fx.native(4)
	fx.tick()
	fx.forget()
	api := func() int { fx.api.mu.Lock(); defer fx.api.mu.Unlock(); return fx.api.lists }
	before := api()
	for range 6 * 60 { // half an hour
		fx.tick()
	}
	eventually(t, "the other computer's checks", func() bool { return len(fx.f.begun()) > 0 && fx.computer("chicago").Running == 0 })
	for _, a := range fx.f.begun() {
		if a != "c" {
			t.Fatalf("a background check of %s ran on the Mac at critical pressure", a)
		}
	}
	if c := fx.computer("chicago"); c.Pressure != "unknown" || c.Readable || c.Interval != "30m" || c.AtOnce != 1 {
		t.Fatalf("the other computer = %+v, want unknown, the neutral interval and one at once", c)
	}
	c := fx.computer(ThisComputer)
	if !c.Paused || c.Pressure != "critical" || c.Queued != 2 || c.NextAt != 0 || fx.account("a").WaitingFor != "memory" {
		t.Fatalf("this computer = %+v", c)
	}
	fx.space.pollRound(context.Background(), pollAPI)
	if api() == before {
		t.Fatal("API accounts stopped too")
	}
	key := SessionKey("groq", push.AccountID, "main")
	if _, err := fx.space.Send(context.Background(), protocol.SendParams{SessionKey: key, ClientID: "00000000-0000-4000-8000-000000000001", Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the pushed answer at critical pressure", func() bool { // no follow-up is scheduled: only the push reads it
		msgs, _, _ := fx.space.store.Messages(context.Background(), key, 10, nil)
		return slices.ContainsFunc(msgs, func(m store.Message) bool { return m.ExternalID == "pushed" })
	})
	since := fx.clk.Now().UnixMilli()
	if err := fx.space.SyncAccount(context.Background(), fx.ids["a"]); err != nil {
		t.Fatalf("a manual sync at critical pressure: %v", err)
	}
	if fx.account("a").LastAt < since {
		t.Fatal("the manual sync did not refresh the account")
	}
}

// Three checks run on three backends when memory runs short, with a message just sent on each account. The running
// checks open no further page, no other starts, each message has its answer and is sent once; then checks come back one
// by one.
func TestBudgetThreeAtOnceIntoCriticalPressure(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "mac-b/orca/b", "mac-c/cdp/c", "mac-a/ego/a2", "mac-b/orca/b2", "mac-c/cdp/c2")
	ctx := context.Background()
	fx.adaptive(3)
	fx.calm(3)
	fx.clk.advance(20 * time.Second)
	keys := map[string]string{}
	uuids := map[string]string{"a": "00000000-0000-4000-8000-00000000000a", "b": "00000000-0000-4000-8000-00000000000b", "c": "00000000-0000-4000-8000-00000000000c"}
	for _, n := range []string{"a", "b", "c"} {
		keys[n] = SessionKey("gemini_tasks", fx.ids[n], "main")
		res, err := fx.space.Send(ctx, protocol.SendParams{SessionKey: keys[n], ClientID: uuids[n], Text: "do it"})
		if err != nil {
			t.Fatalf("send %s: %+v, %v", n, res, err)
		}
	}
	eventually(t, "the sends", func() bool { return fx.f.at(func() int { return len(fx.f.sends) }) == 3 })
	// One of the three pages is gone by the time its answer is read; the others are still there.
	fx.f.mu.Lock()
	delete(fx.f.pages, "mac-c/cdp/c")
	fx.f.mu.Unlock()

	fx.clk.advance(5*time.Minute - budgetTick)
	fx.forget()
	fx.block(true)
	fx.settleNormal(3)
	fx.begun(3)
	fx.native(4)
	fx.tick()
	fx.f.mu.Lock()
	fx.f.block, fx.f.bgPages = false, 0
	fx.f.mu.Unlock()
	for _, a := range fx.f.held() {
		fx.f.let(a)
	}
	fx.quiet()
	fx.ticks(30 * time.Minute)
	// The answers: what a follow-up does (followUp), whatever the pressure.
	for _, n := range []string{"a", "b", "c"} {
		fx.space.sync(ctx, fx.ids[n], keys[n])
	}
	if n := fx.f.at(func() int { return fx.f.bgPages }); n != 0 {
		t.Fatalf("background checks opened %d pages at critical pressure, want 0", n)
	}
	reused, reopened := fx.f.at(func() int { return fx.f.reused }), fx.f.at(func() int { return fx.f.reopens })
	if reused != 2 || reopened != 1 {
		t.Fatalf("receipts: %d read in the page left open, %d pages opened again; want 2 and 1", reused, reopened)
	}
	t.Logf("critical: background pages 0; receipts read in place %d, pages opened again for a receipt %d", reused, reopened)
	for _, n := range []string{"a", "b", "c"} {
		msgs, _, err := fx.space.store.Messages(ctx, keys[n], 10, nil)
		if err != nil || !slices.ContainsFunc(msgs, func(m store.Message) bool { return m.ExternalID == "r1" }) {
			t.Fatalf("no answer for %s: %+v, %v", n, msgs, err)
		}
	}
	for cred, n := range fx.f.sends {
		if n != 1 {
			t.Fatalf("%s was sent %d times", cred, n)
		}
	}
	if c := fx.computer(ThisComputer); c.Queued != 6 || c.Running != 0 || c.Slots != 0 {
		t.Fatalf("this computer = %+v, want all six queued", c)
	}

	// Recovery: none for LowerAfter, then one at a time, two only after a further cooldown.
	fx.native(1)
	fx.block(true)
	fx.forget()
	fx.ticks(mempressure.LowerAfter - budgetTick)
	if got := fx.f.begun(); len(got) != 0 {
		t.Fatalf("checks %v came back at once", got)
	}
	fx.ticks(3 * budgetTick)
	fx.begun(1)
	at := func() int { return fx.f.at(func() int { return fx.f.running }) }
	most, since := 1, fx.clk.Now()
	for most < 3 {
		fx.tick()
		time.Sleep(time.Millisecond)
		if n := at(); n > most {
			if n != most+1 {
				t.Fatalf("%d checks at once after %d", n, most)
			}
			if gap := fx.clk.Now().Sub(since); most > 1 && gap < budgetCooldown {
				t.Fatalf("a slot came %v after the last, want at least %v", gap, budgetCooldown)
			}
			most, since = n, fx.clk.Now()
		}
		if fx.clk.Now().Sub(since) > time.Hour {
			t.Fatalf("stuck at %d checks", most)
		}
	}
}

// settleNormal ticks until the pressure is normal and n checks have been started, without waiting for them to end.
func (fx *budgetFixture) settleNormal(n int) {
	fx.t.Helper()
	for range 400 {
		if len(fx.f.held()) >= n {
			return
		}
		fx.tick()
		time.Sleep(time.Millisecond)
	}
	fx.t.Fatalf("%d checks started, want %d: %+v", len(fx.f.held()), n, fx.computer(ThisComputer))
}

// Three accounts on one backend and one on another, two slots: the second backend does not wait for all of the first.
func TestBudgetBackendsTakeTurns(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a1", "mac-a/ego/a2", "mac-a/ego/a3", "mac-b/orca/b")
	fx.adaptive(2)
	fx.calm(2)
	fx.clk.advance(20 * time.Second)
	fx.block(true)
	fx.forget()
	fx.settleNormal(2)
	held := fx.f.held()
	if len(held) != 2 || !slices.Contains(held, "b") {
		t.Fatalf("running %v, want b and one of a's", held)
	}
	if fx.f.at(func() int { return fx.f.most }) != 2 {
		t.Fatal("more than two at once")
	}
	// A third slot is no use to a's other accounts, and none of them takes it to wait in.
	fx.club.SetRefreshPolicy(RefreshPolicy{Adaptive: true, Min: 5 * time.Minute, Max: 2 * time.Hour, Concurrency: 3})
	fx.ticks(3 * budgetCooldown)
	if c := fx.computer(ThisComputer); c.Slots != 3 || c.Running != 2 || c.AtOnce != 2 || c.Queued != 2 {
		t.Fatalf("this computer = %+v, want two running of three slots", c)
	}
	// With one slot they alternate too.
	fx2 := setupBudget(t, "mac-a/ego/a1", "mac-a/ego/a2", "mac-a/ego/a3", "mac-b/orca/b")
	fx2.adaptive(1)
	fx2.clk.advance(3 * time.Hour)
	fx2.forget()
	fx2.tick()
	eventually(t, "all four", func() bool { return len(fx2.f.begun()) >= 4 })
	if got := fx2.f.begun(); slices.Index(got, "b") > 1 {
		t.Fatalf("order %v: b waited for a's accounts", got)
	}
}

// A check still waiting for the browser's turn when memory runs short gives back both its slot and its place, so what
// the owner starts next is not behind it.
func TestBudgetGivesBackSlotAndTurn(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "mac-a/ego/a2")
	fx.adaptive(1)
	fx.calm(1)
	key := "mac-a\x00ego"
	fx.clk.advance(4*time.Minute + 50*time.Second)
	fx.forget()
	// The turn is taken just after the budget found it free.
	release, err := fx.club.browserGates.acquireBGSync(context.Background(), key, "x", false)
	if err != nil {
		t.Fatal(err)
	}
	j := &budgetJob{space: fx.space, account: fx.ids["a"], lane: key, host: ThisComputer}
	b := fx.club.budget
	b.mu.Lock()
	h := b.hosts[ThisComputer]
	h.lane(key).queue = nil
	h.checks++
	h.lanes[key].running = j
	b.mu.Unlock()
	done := make(chan struct{})
	go func() { b.run(j); close(done) }()
	waiting := func() int {
		fx.club.browserGates.mu.Lock()
		defer fx.club.browserGates.mu.Unlock()
		return len(fx.club.browserGates.machines[key].bgSyncWaiters)
	}
	eventually(t, "the check to wait for the turn", func() bool { return waiting() == 1 })
	fx.native(4)
	fx.tick()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the check still waits")
	}
	if waiting() != 0 {
		t.Fatal("its place in the browser's queue is still taken")
	}
	if c := fx.computer(ThisComputer); c.Running != 0 || c.Queued != 1 {
		t.Fatalf("this computer = %+v, want the check back in the queue", c)
	}
	release()
	// An account the owner resumes syncs through the same turn, at critical pressure.
	since := fx.clk.Now().UnixMilli()
	fx.space.sync(context.Background(), fx.ids["a"], "")
	if fx.account("a").LastAt < since {
		t.Fatal("the owner's sync did not run")
	}
	if len(fx.f.begun()) != 0 {
		t.Fatalf("background checks ran: %v", fx.f.begun())
	}
}

// An owner's sync that joined a background check stopped by memory pressure does its own.
func TestBudgetOwnerJoiningAStoppedCheckIsServed(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a")
	fx.adaptive(1)
	fx.calm(1)
	fx.block(true)
	fx.settleNormal(1)
	since := fx.clk.Now().UnixMilli()
	got := make(chan error, 1)
	go func() { got <- fx.space.SyncAccount(context.Background(), fx.ids["a"]) }()
	time.Sleep(20 * time.Millisecond)
	fx.native(4)
	fx.tick()
	fx.block(false)
	fx.f.let("a")
	if err := <-got; err != nil {
		t.Fatalf("the owner's sync: %v", err)
	}
	if fx.account("a").LastAt < since {
		t.Fatal("the owner's sync did not finish")
	}
}

// Everybody's accounts share one budget, whichever space they are in.
func TestBudgetIsTheClubs(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a")
	guest, err := fx.club.Space(context.Background(), "guest")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guest.AddAccount(context.Background(), protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "mac-b/orca/g"}); err != nil {
		t.Fatal(err)
	}
	fx.adaptive(1)
	fx.calm(1)
	fx.block(true)
	fx.forget()
	fx.settleNormal(1)
	fx.ticks(time.Minute)
	if n := fx.f.at(func() int { return fx.f.most }); n != 1 {
		t.Fatalf("%d at once over two spaces, want 1", n)
	}
	fx.f.let(fx.f.held()[0])
	fx.begun(1) // then the other space's turn
	st := guest.refreshStatus(context.Background())
	if len(st.Computers) != 1 || len(st.Computers[0].Accounts) != 1 || st.Computers[0].MaxConcurrency != 1 {
		t.Fatalf("the guest space sees %+v, want its own account only", st)
	}
	if !guest.RefreshStatus(context.Background()).Locked {
		t.Fatal("a guest space may change the policy")
	}
	if _, err := guest.SetSettings(context.Background(), protocol.SettingsParams{BrowserRefresh: &protocol.BrowserRefresh{Mode: "fixed"}}); err == nil {
		t.Fatal("a guest space changed the policy")
	}
}

func TestBudgetIntervals(t *testing.T) {
	fx := setupBudget(t)
	b := fx.club.budget
	at := func(p RefreshPolicy, l mempressure.Level) time.Duration {
		fx.club.SetRefreshPolicy(p)
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.intervalLocked(l)
	}
	const m = time.Minute
	p := RefreshPolicy{Adaptive: true, Min: 5 * m, Max: 120 * m, Concurrency: 1}
	for l, want := range map[mempressure.Level]time.Duration{mempressure.Normal: 5 * m, mempressure.Elevated: 20 * m, mempressure.Unknown: 30 * m} {
		if got := at(p, l); got != want {
			t.Errorf("%v: %v, want %v", l, got, want)
		}
	}
	// Never past the longest interval, two hours at most, nor under the shortest.
	p.Min = 60 * m
	if got := at(p, mempressure.Elevated); got != 120*m {
		t.Errorf("elevated from 60m: %v", got)
	}
	if got := at(p, mempressure.Unknown); got != 60*m {
		t.Errorf("unknown under the shortest: %v", got)
	}
	p.Min, p.Max = m, 15*m
	if got := at(p, mempressure.Unknown); got != 15*m {
		t.Errorf("unknown past the longest: %v", got)
	}
	// The owner's fixed interval, when there is one, is the neutral one.
	p.Max = 120 * m
	fx.club.SetBrowserPollInterval(15 * m)
	if got := at(p, mempressure.Unknown); got != 15*m {
		t.Errorf("unknown with a fixed interval of 15m: %v", got)
	}
}

// Elevated pressure takes slots away one by one down to one, never cutting a check short.
func TestBudgetElevatedShrinksGradually(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "mac-b/orca/b")
	fx.adaptive(3)
	fx.calm(3)
	fx.ticks(budgetCooldown)
	fx.native(2)
	fx.ticks(mempressure.RaiseAfter + 2*budgetTick)
	fx.quiet()
	if c := fx.computer(ThisComputer); c.Pressure != "elevated" || c.Slots != 2 || c.Interval != "20m" {
		t.Fatalf("just elevated: %+v", c)
	}
	fx.ticks(budgetCooldown)
	if c := fx.computer(ThisComputer); c.Slots != 1 {
		t.Fatalf("after a cooldown: %+v", c)
	}
	fx.ticks(time.Hour)
	fx.quiet()
	if c := fx.computer(ThisComputer); c.Slots != 1 || c.Paused {
		t.Fatalf("after an hour: %+v", c)
	}
}

// A reading that fails, is stale (the computer slept) or is from the future (the clock was set back) is not low
// pressure: one at a time at the neutral interval, even with every account due.
func TestBudgetUnknownIsNotLowPressure(t *testing.T) {
	for name, breakIt := range map[string]func(fx *budgetFixture){
		"unreadable": func(fx *budgetFixture) {
			fx.mu.Lock()
			fx.err = errors.New("permission denied")
			fx.mu.Unlock()
			fx.clk.advance(9 * time.Hour)
		},
		"woke from sleep": func(fx *budgetFixture) { fx.clk.advance(9 * time.Hour) },
		"clock set back":  func(fx *budgetFixture) { fx.clk.advance(-9 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			fx := setupBudget(t, "mac-a/ego/a", "mac-b/orca/b", "mac-c/cdp/c")
			fx.adaptive(3)
			fx.calm(3)
			fx.forget()
			breakIt(fx)
			fx.block(true)
			fx.tick() // every account is due
			fx.begun(1)
			c := fx.computer(ThisComputer)
			if c.Pressure != "unknown" || c.Slots != 1 || c.Interval != "30m" || c.Queued != 2 {
				t.Fatalf("this computer = %+v, want unknown and one slot", c)
			}
			fx.ticks(mempressure.SettleAfter - 2*budgetTick)
			if n := fx.f.at(func() int { return fx.f.most }); n != 1 {
				t.Fatalf("%d at once while unknown", n)
			}
			for range 3 {
				fx.begun(1)
				fx.f.let(fx.f.held()[0])
				fx.f.mu.Lock()
				n := len(fx.f.started)
				fx.f.mu.Unlock()
				if n == 3 {
					break
				}
			}
			if n := fx.f.at(func() int { return fx.f.most }); n != 1 {
				t.Fatalf("%d at once after %s, want one by one", n, name)
			}
		})
	}
}

// What the owner does and receipts take slots without waiting for one: they hold back background checks only.
func TestBudgetOwnerWorkCountsButNeverWaits(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "mac-b/orca/b", "mac-c/cdp/c")
	fx.adaptive(1)
	fx.calm(1)
	fx.clk.advance(4*time.Minute + 30*time.Second)
	fx.club.budget.tick(context.Background())
	fx.quiet()
	fx.forget()
	fx.block(true)
	done := make(chan error, 2)
	for _, n := range []string{"a", "b"} { // two at once, over the one slot
		go func() { done <- fx.space.SyncAccount(context.Background(), fx.ids[n]) }()
	}
	fx.begun(2)
	if c := fx.computer(ThisComputer); c.Others != 2 || c.Slots != 1 {
		t.Fatalf("this computer = %+v, want the owner's two counted", c)
	}
	fx.clk.advance(time.Hour)
	fx.ticks(time.Minute)
	if got := fx.f.begun(); len(got) != 0 {
		t.Fatalf("background checks %v ran over the budget", got)
	}
	if c := fx.computer(ThisComputer); c.Queued == 0 {
		t.Fatalf("nothing waits: %+v", c)
	}
	fx.f.let("a")
	fx.f.let("b")
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	fx.tick()
	fx.begun(1) // now a background check has the slot
	if got := fx.f.begun(); len(got) != 1 {
		t.Fatalf("background checks %v, want one", got)
	}
}

// Accounts paired in a batch and those the assistant's session listing finds stale wait for memory, and none is lost.
func TestBudgetHoldsFirstSyncsAndStaleAccounts(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "chicago/ego/c")
	ctx := context.Background()
	fx.adaptive(2)
	fx.native(4)
	fx.tick()
	fx.quiet()
	fx.clk.advance(11 * time.Minute)
	fx.tick()
	fx.forget()
	for _, n := range []string{"n1", "n2"} {
		a, err := fx.space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "mac-a/ego/" + n, AsyncSync: true})
		if err != nil {
			t.Fatal(err)
		}
		fx.ids[n] = a.AccountID
	}
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.ids["a"]}); n != 1 {
		t.Fatalf("RefreshStaleAccounts = %d", n)
	}
	eventually(t, "three queued", func() bool { return fx.computer(ThisComputer).Queued == 3 })
	fx.ticks(10 * time.Minute)
	for _, a := range fx.f.begun() {
		if a != "c" {
			t.Fatalf("%s was checked at critical pressure", a)
		}
	}
	if x := fx.account("n1"); x.LastAt != 0 || x.State != "queued" || x.WaitingFor != "memory" {
		t.Fatalf("n1 = %+v, want its first sync waiting for memory", x)
	}
	fx.native(1)
	fx.ticks(mempressure.LowerAfter + 3*budgetTick)
	eventually(t, "the first syncs", func() bool {
		fx.tick()
		return fx.account("n1").LastAt > 0 && fx.account("n2").LastAt > 0 && fx.account("a").LastAt > 0
	})
	if n := fx.f.at(func() int { return fx.f.most }); n > 2 {
		t.Fatalf("%d at once", n)
	}
}

// Back to the fixed policy, a first sync still queued runs as before.
func TestBudgetSwitchedOffRunsWhatWasAsked(t *testing.T) {
	fx := setupBudget(t)
	fx.adaptive(1)
	fx.native(4)
	fx.tick()
	a, err := fx.space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "mac-a/ego/n", AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}
	fx.ids["n"] = a.AccountID
	eventually(t, "the queue", func() bool { return fx.computer(ThisComputer).Queued == 1 })
	fx.club.SetRefreshPolicy(RefreshPolicy{})
	eventually(t, "the first sync", func() bool {
		x, _, _ := fx.space.store.Account(context.Background(), a.AccountID)
		return x.LastSyncedAt > 0
	})
}

// After a pause the accounts and sessions that wait for their agent are read first; at other times the order is the
// fixed rounds'.
func TestBudgetReadsWaitingSessionsFirstAfterAPause(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "mac-a/ego/b")
	ctx := context.Background()
	old := fx.clk.Now().Add(-240 * time.Hour).UnixMilli()
	fx.f.list = func(account string) []provider.RemoteSession {
		var out []provider.RemoteSession
		for i := range 30 {
			out = append(out, provider.RemoteSession{ExternalID: fmt.Sprintf("%s-%02d", account, i), Title: "t", Kind: protocol.KindTask, CanSend: true, LastActivityMs: old + int64(i)})
		}
		if account == "b" {
			out[7].Ref = map[string]string{"status": "running"}
		}
		return out
	}
	for _, n := range []string{"a", "b"} {
		if err := fx.space.SyncAccount(ctx, fx.ids[n]); err != nil {
			t.Fatal(err)
		}
	}
	fx.adaptive(1)
	fx.native(4)
	fx.ticks(3 * time.Hour)
	fx.forget()
	fx.native(1)
	fx.ticks(mempressure.LowerAfter + 3*budgetTick)
	eventually(t, "both checks", func() bool { fx.tick(); return len(fx.f.begun()) >= 2 })
	if got := fx.f.begun(); got[0] != "b" {
		t.Fatalf("order %v: b waits for its agent and goes first", got)
	}
	fx.f.mu.Lock()
	first := fx.f.order[0]
	fx.f.mu.Unlock()
	if first != "b-07" {
		t.Fatalf("read %s first, want the session its agent works in", first)
	}
}

func TestWaitingFirstKeepsTheRest(t *testing.T) {
	s := func(id, status string) store.Session {
		return store.Session{SessionKey: id, Ref: map[string]string{"status": status}}
	}
	hot := map[string]bool{}
	got := waitingFirst([]store.Session{s("1", ""), s("2", "running"), s("3", "idle")}, []store.Session{s("1", ""), s("2", "running"), s("3", "idle"), s("4", "running")}, hot)
	var keys []string
	for _, x := range got {
		keys = append(keys, x.SessionKey)
	}
	if fmt.Sprint(keys) != "[2 4 1 3]" || !hot["2"] || !hot["4"] || hot["1"] {
		t.Fatalf("order %v, hot %v", keys, hot)
	}
}

// A page with an approval card, a live conversation, a send, or that the owner opened is left alone; the account is
// checked once it is free.
func TestBudgetLeavesHeldPagesAlone(t *testing.T) {
	fx := setupBudget(t, "mac-a/ego/a", "mac-a/ego/b")
	fx.adaptive(1)
	fx.calm(1)
	for _, why := range []string{"approval", "open", "sending"} {
		fx.f.mu.Lock()
		fx.f.hold["a"] = why
		fx.f.mu.Unlock()
		fx.quiet()
		fx.forget()
		fx.ticks(20 * time.Minute)
		fx.quiet()
		if got := fx.f.begun(); slices.Contains(got, "a") || !slices.Contains(got, "b") {
			t.Fatalf("%s: checked %v, want only b", why, got)
		}
		if x := fx.account("a"); x.State != "queued" || x.WaitingFor != why {
			t.Fatalf("%s: a = %+v", why, x)
		}
		fx.f.mu.Lock()
		delete(fx.f.hold, "a")
		fx.f.mu.Unlock()
		fx.tick()
		eventually(t, "a's check", func() bool { fx.tick(); return slices.Contains(fx.f.begun(), "a") })
	}
}

// Clearing the service's unread mark waits for critical pressure to end, however long, and is not lost.
func TestBudgetHoldsUnreadClears(t *testing.T) {
	fx := setupBudget(t)
	ctx := context.Background()
	fx.f.unread = true
	fx.f.list = func(string) []provider.RemoteSession {
		return []provider.RemoteSession{{ExternalID: "main", Title: "x", Kind: protocol.KindMain, CanSend: true, Unread: 1, UnreadKnown: true}}
	}
	fx.add("mac-a/ego/a")
	key := SessionKey("gemini_tasks", fx.ids["a"], "main")
	fx.adaptive(1)
	fx.native(4)
	fx.tick()
	sess, ok, err := fx.space.store.Session(ctx, key)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	fx.space.noteEnsembleRead(ctx, sess, fx.clk.Now().UnixMilli())
	fx.ticks(2 * time.Hour)                                        // far past unreadWantTTL
	if err := fx.space.SyncAccount(ctx, fx.ids["a"]); err != nil { // a list still shows it unread
		t.Fatal(err)
	}
	if n := fx.f.at(func() int { return fx.f.clears }); n != 0 {
		t.Fatalf("%d clears at critical pressure", n)
	}
	fx.native(1)
	fx.ticks(mempressure.LowerAfter + 3*budgetTick)
	eventually(t, "the clear", func() bool { fx.tick(); return fx.f.at(func() int { return fx.f.clears }) == 1 })
	eventually(t, "it to be settled", func() bool {
		fx.space.mu.Lock()
		defer fx.space.mu.Unlock()
		return len(fx.space.unread.want) == 0 && len(fx.space.unread.held) == 0
	})
}

// The policy off, which is the default, nothing of the budget runs: no reading, no queue, the fixed rounds at their
// interval, the first syncs at once, unread clears whatever the memory.
func TestBudgetOffIsTheFixedRounds(t *testing.T) {
	reads := 0
	f := newBudgetBrowser()
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	club := New(Options{Registry: provider.NewRegistry(f), Now: clk.Now, FollowUps: []time.Duration{}, BrowserSyncStagger: -1,
		AsyncInitialSyncDelay: -1, ReapInterval: 5 * time.Millisecond, StandaloneLifecycle: true, LocalMachines: []string{"mac-a"},
		MemoryPressure: func() (mempressure.Reading, error) { reads++; return mempressure.Reading{Native: 4}, nil }})
	defer club.Close()
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "mac-a/ego/a", AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}
	synced := func() int64 { x, _, _ := space.store.Account(ctx, a.AccountID); return x.LastSyncedAt }
	eventually(t, "the first sync", func() bool { return synced() > 0 })
	clk.advance(24 * time.Hour)
	first := synced()
	still(t, "polled with browser polling off", 50*time.Millisecond, func() bool { return synced() == first })
	club.SetBrowserPollInterval(5 * time.Minute)
	eventually(t, "the round when it is switched on", func() bool { return synced() > first })
	for range 3 {
		at := synced()
		clk.advance(5*time.Minute - time.Second)
		still(t, "polled before its interval", 30*time.Millisecond, func() bool { return synced() == at })
		clk.advance(time.Second)
		eventually(t, "the next round", func() bool { return synced() > at })
	}
	clk.advance(11 * time.Minute)
	if n := space.RefreshStaleAccounts(ctx, []string{a.AccountID}); n != 1 {
		t.Fatalf("RefreshStaleAccounts = %d", n)
	}
	if len(f.begun()) != 0 || reads != 0 {
		t.Fatalf("%d checks with a ticket, %d pressure readings with the policy off", len(f.begun()), reads)
	}
	st := space.RefreshStatus(ctx)
	if st.Mode != "fixed" || st.Status != nil {
		t.Fatalf("status = %+v", st)
	}
	club.SetRefreshPolicy(RefreshPolicy{})
	if got := space.refreshSettings(); got.MinInterval != "5m" || got.MaxInterval != "120m" || got.MaxConcurrency != 1 {
		t.Fatalf("settings of the zero policy = %+v", got)
	}
	if p, _ := ParseRefreshPolicy(protocol.BrowserRefresh{}); p.Adaptive {
		t.Fatal("adaptive by default")
	}
}

// The settings are saved and are there after a restart; the pressure is not, and starts from unknown. An account
// refreshed shortly before is not due again.
func TestBudgetSurvivesARestart(t *testing.T) {
	st, v := store.NewMemory(), vault.NewMemory()
	f := newBudgetBrowser()
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	start := func() (*Club, *Space) {
		club := New(Options{Registry: provider.NewRegistry(f), Now: clk.Now, FollowUps: []time.Duration{}, BrowserSyncStagger: -1,
			AsyncInitialSyncDelay: -1, ReapInterval: -1, StandaloneLifecycle: true, LocalMachines: []string{"mac-a"},
			OpenSpace:      func(string) (store.Store, vault.Vault, error) { return st, v, nil },
			MemoryPressure: func() (mempressure.Reading, error) { return mempressure.Reading{Native: 1}, nil }})
		club.budget.manual = true
		space, err := club.Space(context.Background(), DefaultSpace)
		if err != nil {
			t.Fatal(err)
		}
		return club, space
	}
	ctx := context.Background()
	club, space := start()
	for i := range 3 {
		if _, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: fmt.Sprintf("mac-a/ego/x%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	for name, bad := range map[string]protocol.BrowserRefresh{"mode": {Mode: "fast"}, "interval": {MinInterval: "2m"},
		"past two hours": {MaxInterval: "180m"}, "min over max": {MinInterval: "60m", MaxInterval: "30m"},
		"none at once": {MaxConcurrency: -1}, "too many": {MaxConcurrency: 6}, "fixed interval": {Interval: "7m"}} {
		if _, err := space.SetSettings(ctx, protocol.SettingsParams{BrowserRefresh: &bad}); err == nil {
			t.Errorf("%s: accepted %+v", name, bad)
		}
	}
	want := protocol.BrowserRefresh{Mode: "adaptive", Interval: "15m", MinInterval: "1m", MaxInterval: "60m", MaxConcurrency: 3}
	if _, err := space.SetSettings(ctx, protocol.SettingsParams{BrowserRefresh: &want}); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		clk.advance(budgetTick)
		club.budget.tick(ctx)
	}
	if lvl := space.refreshStatus(ctx).Computers[0].Pressure; lvl != "normal" {
		t.Fatalf("pressure = %s", lvl)
	}
	club.Close()

	f.mu.Lock()
	f.started = nil
	f.mu.Unlock()
	clk.advance(10 * time.Second)
	club, space = start()
	defer club.Close()
	got := space.refreshSettings()
	b1, _ := json.Marshal(got)
	b2, _ := json.Marshal(want)
	if string(b1) != string(b2) {
		t.Fatalf("after a restart %s, want %s", b1, b2)
	}
	club.budget.tick(ctx)
	c := space.refreshStatus(ctx).Computers[0]
	if c.Pressure != "unknown" || c.Slots != 1 || c.Queued+c.Running != 0 || c.LastAt == 0 || c.NextAt == 0 {
		t.Fatalf("after a restart: %+v", c)
	}
	clk.advance(3 * time.Hour) // down for longer: all due, one by one
	club.budget.tick(ctx)
	eventually(t, "the three checks", func() bool { return len(f.begun()) == 3 })
	if n := f.at(func() int { return f.most }); n != 1 {
		t.Fatalf("%d at once after a restart", n)
	}
}

// The real loop runs with the policy and ends with it.
func TestBudgetLoopFollowsThePolicy(t *testing.T) {
	club := New(Options{Registry: provider.NewRegistry(newBudgetBrowser())})
	defer club.Close()
	looping := func() bool { club.budget.mu.Lock(); defer club.budget.mu.Unlock(); return club.budget.looping }
	if looping() {
		t.Fatal("the loop runs by default")
	}
	club.SetRefreshPolicy(RefreshPolicy{Adaptive: true, Min: time.Minute, Max: time.Hour, Concurrency: 1})
	if !looping() {
		t.Fatal("no loop")
	}
}
