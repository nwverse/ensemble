package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/store"
)

// eventually waits up to 3s for cond.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// still checks cond stays true for d.
func still(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !cond() {
			t.Fatalf("%s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// countingBrowserDriver answers a Gemini Tasks account as multiAcctBrowserDriver does and counts what ran: every
// script but a tab close opens (or uses) a tab in the owner's browser.
type countingBrowserDriver struct {
	multiAcctBrowserDriver
	reads  atomic.Int64 // scripts that are not a close
	lists  atomic.Int64 // session list reads
	closes atomic.Int64
}

func (d *countingBrowserDriver) Run(ctx context.Context, req browser.RunRequest) (browser.RunResult, error) {
	switch {
	case strings.Contains(req.Script, "tabClosed: true"):
		d.closes.Add(1)
	default:
		d.reads.Add(1)
		if strings.Contains(req.Script, "chats: await __tasks") {
			d.lists.Add(1)
		}
	}
	return d.multiAcctBrowserDriver.Run(ctx, req)
}

type browserFixture struct {
	club  *Club
	space *Space
	drv   *countingBrowserDriver
	gem   *browser.Adapter
	clk   *clock
	acct  protocol.Account
}

func setupBrowser(t *testing.T, opts Options) *browserFixture {
	t.Helper()
	drv := &countingBrowserDriver{}
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	gem := browser.New(browser.SiteGeminiTasks, drv)
	gem.SetClock(clk.Now)
	gem.SetTabRecycle(browser.DefaultTabRecycle)
	opts.Version, opts.Registry, opts.Now = "test", provider.NewRegistry(gem), clk.Now
	opts.BrowserSyncStagger, opts.AsyncInitialSyncDelay = -1, -1
	if opts.FollowUps == nil {
		opts.FollowUps = []time.Duration{}
	}
	club := New(opts)
	t.Cleanup(club.Close)
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	idx := 0
	cred := browser.EncodeCredential(browser.Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "u0@example.com", AuthUser: &idx})
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	return &browserFixture{club: club, space: space, drv: drv, gem: gem, clk: clk, acct: acct}
}

func TestParseBrowserPollInterval(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "off": 0, " OFF ": 0, "1m": time.Minute, "5m": 5 * time.Minute,
		"15m": 15 * time.Minute, "30m": 30 * time.Minute, "60m": time.Hour} {
		got, err := ParseBrowserPollInterval(in)
		if err != nil || got != want {
			t.Errorf("ParseBrowserPollInterval(%q) = %v, %v; want %v", in, got, err, want)
		}
		if in != "" && strings.TrimSpace(strings.ToLower(in)) != FormatBrowserPollInterval(got) {
			t.Errorf("FormatBrowserPollInterval(%v) = %q, want %q", got, FormatBrowserPollInterval(got), in)
		}
	}
	for _, bad := range []string{"2m", "30s", "1h", "-1m", "fast"} {
		if _, err := ParseBrowserPollInterval(bad); err == nil {
			t.Errorf("ParseBrowserPollInterval(%q) accepted", bad)
		}
	}
}

func TestDefaultsAreZeroResident(t *testing.T) {
	c := New(Options{})
	defer c.Close()
	if c.BrowserPollInterval() != 0 {
		t.Fatalf("browser poll default = %v, want off", c.BrowserPollInterval())
	}
	if !c.LazySessionSync() {
		t.Fatal("lazy session sync default = off, want on")
	}
	if c.opts.ReapInterval != DefaultReapInterval || c.opts.LazySyncCooldown != DefaultLazySyncCooldown {
		t.Fatalf("reap %v cooldown %v", c.opts.ReapInterval, c.opts.LazySyncCooldown)
	}
	if browser.DefaultTabRecycle.Idle != 30*time.Second || browser.DefaultTabRecycle.MaxResident != 1 {
		t.Fatalf("DefaultTabRecycle = %+v", browser.DefaultTabRecycle)
	}
}

// With every poll off (browser_poll_interval=off and no API poll either), the reaper still runs: a tab opened on demand
// (here by pairing's sync) is closed once idle, and nothing reads the browser again on a schedule.
func TestBrowserPollOffReaperStillReclaimsOnDemandTabs(t *testing.T) {
	fx := setupBrowser(t, Options{ReapInterval: 10 * time.Millisecond})
	if open := fx.gem.IdleTabs(fx.clk.Now()); len(open) != 1 {
		t.Fatalf("open tabs after pairing = %d, want 1 (opened on demand)", len(open))
	}
	reads, lists := fx.drv.reads.Load(), fx.drv.lists.Load()
	// Not idle long enough yet: the reaper leaves it.
	still(t, "a tab was closed before its idle time", 60*time.Millisecond, func() bool { return fx.drv.closes.Load() == 0 })
	fx.clk.advance(31 * time.Second)
	eventually(t, "the reaper closing the idle tab", func() bool { return fx.drv.closes.Load() == 1 })
	if open := fx.gem.IdleTabs(fx.clk.Now()); len(open) != 0 {
		t.Fatalf("open tabs after reap = %d, want 0", len(open))
	}
	// Polling off: a long quiet stretch reads nothing.
	fx.clk.advance(time.Hour)
	still(t, "the browser was read with browser polling off", 80*time.Millisecond, func() bool {
		return fx.drv.reads.Load() == reads && fx.drv.lists.Load() == lists
	})
}

// The browser poll interval is separate from PollInterval and changes live; a reverse-MCP paired account is left out.
func TestBrowserPollIntervalHotReloadAndMCPPaired(t *testing.T) {
	fx := setupBrowser(t, Options{PollInterval: 20 * time.Millisecond, ReapInterval: 10 * time.Millisecond})
	lists := fx.drv.lists.Load()
	still(t, "the API poll read a browser account", 80*time.Millisecond, func() bool { return fx.drv.lists.Load() == lists })

	fx.club.SetBrowserPollInterval(time.Minute)
	eventually(t, "a browser poll round after switching it on", func() bool { return fx.drv.lists.Load() > lists })
	lists = fx.drv.lists.Load()
	still(t, "polled again before the interval", 60*time.Millisecond, func() bool { return fx.drv.lists.Load() == lists })
	fx.clk.advance(61 * time.Second)
	eventually(t, "the next browser poll round", func() bool { return fx.drv.lists.Load() > lists })

	// Paired with the reverse MCP gateway: its callbacks report, the browser is not polled.
	var asked atomic.Int64
	fx.club.SetMCPPaired(func(_ context.Context, id string) bool { asked.Add(1); return id == fx.acct.AccountID })
	fx.clk.advance(61 * time.Second)
	eventually(t, "the paired check", func() bool { return asked.Load() > 0 })
	lists = fx.drv.lists.Load()
	fx.clk.advance(61 * time.Second)
	still(t, "a paired account was polled through the browser", 80*time.Millisecond, func() bool { return fx.drv.lists.Load() == lists })

	// Switched off again, live.
	fx.club.SetMCPPaired(nil)
	fx.club.SetBrowserPollInterval(0)
	fx.clk.advance(time.Hour)
	still(t, "polled with browser polling switched off", 80*time.Millisecond, func() bool { return fx.drv.lists.Load() == lists })
}

// Pure-API accounts keep PollInterval whatever the browser poll says.
func TestAPIPollUnaffectedByBrowserPollOff(t *testing.T) {
	f := newFake()
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(f), Now: clk.Now, FollowUps: []time.Duration{},
		PollInterval: 15 * time.Millisecond, ReapInterval: 10 * time.Millisecond})
	t.Cleanup(club.Close)
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "fake", Credential: "good-credential"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := len(f.listed)
	f.mu.Unlock()
	eventually(t, "the API poll", func() bool {
		clk.advance(time.Minute) // the main session becomes due again
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.listed) > n
	})
}

func (f *fake) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.listed)
}

// Opening a session's newest page (a user-facing agentsrc.messages) refreshes it in the background once per cooldown.
func TestLazySessionSyncCooldown(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	open := func(cursor string, user bool) {
		t.Helper()
		c := ctx
		if user {
			c = WithUserFacing(ctx)
		}
		p, _ := json.Marshal(protocol.MessagesParams{SessionKey: fx.main, Cursor: cursor})
		if _, err := fx.club.Call(c, DefaultSpace, "agentsrc.messages", p); err != nil {
			t.Fatal(err)
		}
	}
	// Pairing just read the session: fresh, nothing to refresh.
	open("", true)
	if n := fx.space.lazyRefreshes(); n != 0 {
		t.Fatalf("refreshes right after pairing's read = %d, want 0", n)
	}
	fx.clock.advance(DefaultLazySyncCooldown + time.Second)
	before := fx.fake.reads()
	open("", true)
	if n := fx.space.lazyRefreshes(); n != 1 {
		t.Fatalf("refreshes after the cooldown = %d, want 1", n)
	}
	eventually(t, "the background read of the session", func() bool { return fx.fake.reads() == before+1 })
	if o := fx.fake.listed[len(fx.fake.listed)-1]; !o.Priority {
		t.Fatalf("a targeted refresh should be a priority read: %+v", o)
	}
	// Within the cooldown: answered from the store only, however often.
	for range 20 {
		open("", true)
	}
	// Older pages and the club's own reads never refresh.
	open(encodeCursor(store.Message{CreateTimeMs: fx.clock.Now().UnixMilli(), Position: 1}), true)
	fx.clock.advance(DefaultLazySyncCooldown + time.Second)
	open("", false)
	if _, err := fx.space.Messages(WithUserFacing(ctx), protocol.MessagesParams{SessionKey: fx.main}); err != nil {
		t.Fatal(err)
	}
	if n := fx.space.lazyRefreshes(); n != 1 {
		t.Fatalf("refreshes = %d, want still 1", n)
	}
	open("", true)
	if n := fx.space.lazyRefreshes(); n != 2 {
		t.Fatalf("refreshes after a second cooldown = %d, want 2", n)
	}
}

func TestLazySessionSyncCoordinationAndSwitches(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	fx.clock.advance(time.Hour)
	// A reverse-MCP paired account waits the longer cooldown.
	fx.club.SetMCPPaired(func(_ context.Context, id string) bool { return id == fx.acct.AccountID })
	if ok, err := fx.space.RefreshSession(ctx, fx.main, false); err != nil || !ok {
		t.Fatalf("first refresh = %v, %v", ok, err)
	}
	fx.clock.advance(2 * DefaultLazySyncCooldown)
	if ok, _ := fx.space.RefreshSession(ctx, fx.main, false); ok {
		t.Fatal("a paired account refreshed inside PairedLazySyncCooldown")
	}
	fx.clock.advance(PairedLazySyncCooldown)
	if ok, _ := fx.space.RefreshSession(ctx, fx.main, false); !ok {
		t.Fatal("a paired account not refreshed after PairedLazySyncCooldown")
	}
	fx.club.SetMCPPaired(nil)

	// Switched off live: opening refreshes nothing; an explicit refresh still does, debounced.
	if err := callSettings(fx.club, `{"sync":{"lazy_session_sync":false}}`); err != nil {
		t.Fatal(err)
	}
	fx.clock.advance(time.Hour)
	if ok, _ := fx.space.RefreshSession(ctx, fx.main, false); ok {
		t.Fatal("refreshed on open with lazy_session_sync off")
	}
	refresh := func() bool {
		t.Helper()
		raw, err := fx.club.Call(ctx, DefaultSpace, protocol.MethodClubSessionsRefresh, json.RawMessage(`{"session_key":"`+fx.main+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		return raw.(protocol.RefreshResult).Started
	}
	if !refresh() {
		t.Fatal("manual refresh did not start")
	}
	if refresh() {
		t.Fatal("manual refresh not debounced")
	}
	fx.clock.advance(ManualRefreshDebounce + time.Millisecond)
	if !refresh() {
		t.Fatal("manual refresh after the debounce did not start")
	}
	if _, err := fx.club.Call(ctx, DefaultSpace, protocol.MethodClubSessionsRefresh, json.RawMessage(`{"session_key":"nope"}`)); protocol.CodeOf(err) != protocol.CodeNotFound {
		t.Fatalf("refresh of an unknown session: %v", err)
	}
	// A paused account is never refreshed.
	paused := true
	if _, err := fx.space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: fx.acct.AccountID, Paused: &paused}); err != nil {
		t.Fatal(err)
	}
	fx.clock.advance(time.Hour)
	if refresh() {
		t.Fatal("refreshed a paused account")
	}
}

func callSettings(c *Club, params string) error {
	_, err := c.Call(context.Background(), DefaultSpace, protocol.MethodClubSettingsSet, json.RawMessage(params))
	return err
}

func TestSyncSettingsLive(t *testing.T) {
	fx := setup(t)
	got, err := fx.space.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Sync == nil || got.Sync.BrowserPollInterval != "off" || got.Sync.LazySessionSync == nil || !*got.Sync.LazySessionSync {
		t.Fatalf("default sync settings = %+v", got.Sync)
	}
	if err := callSettings(fx.club, `{"sync":{"browser_poll_interval":"15m"}}`); err != nil {
		t.Fatal(err)
	}
	if fx.club.BrowserPollInterval() != 15*time.Minute || !fx.club.LazySessionSync() {
		t.Fatalf("after set: %v %v", fx.club.BrowserPollInterval(), fx.club.LazySessionSync())
	}
	if err := callSettings(fx.club, `{"sync":{"browser_poll_interval":"2m"}}`); protocol.CodeOf(err) != protocol.CodeInvalid {
		t.Fatalf("invalid interval: %v", err)
	}
	if fx.club.BrowserPollInterval() != 15*time.Minute {
		t.Fatal("an invalid value changed the setting")
	}
	if err := callSettings(fx.club, `{}`); protocol.CodeOf(err) != protocol.CodeInvalid {
		t.Fatalf("empty settings: %v", err)
	}
	// browser_identity alone keeps the sync settings.
	if err := callSettings(fx.club, `{"browser_identity":{"userAgent":"ua"}}`); err != nil {
		t.Fatal(err)
	}
	if fx.club.BrowserPollInterval() != 15*time.Minute {
		t.Fatal("browser_identity changed the poll interval")
	}
}

// The red line: Space.Messages never refreshes by itself, so the club's own scans (the Inbox reading every chat, the
// assistant runtime, tools) open no browser tab, whatever the context says.
func TestMessagesScanOpensNoBrowserTabs(t *testing.T) {
	fx := setupBrowser(t, Options{ReapInterval: -1})
	ctx := context.Background()
	now := fx.clk.Now().UnixMilli()
	var keys []string
	var rows []store.Session
	for i := range 50 {
		ext := fmt.Sprintf("c_%02d", i)
		key := SessionKey("gemini_tasks", fx.acct.AccountID, ext)
		keys = append(keys, key)
		rows = append(rows, store.Session{SessionKey: key, AccountID: fx.acct.AccountID, Provider: "gemini_tasks",
			ExternalID: ext, Title: ext, Kind: protocol.KindMain, RankTimeMs: now})
	}
	if _, err := fx.space.store.UpsertSessions(ctx, rows, now); err != nil {
		t.Fatal(err)
	}
	fx.clk.advance(time.Hour) // every session is long stale
	reads := fx.drv.reads.Load()
	var wg sync.WaitGroup
	for _, k := range keys {
		wg.Add(3)
		go func() {
			defer wg.Done()
			// Even a user-facing context: Messages itself never refreshes.
			if _, err := fx.space.Messages(WithUserFacing(ctx), protocol.MessagesParams{SessionKey: k}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := fx.space.Messages(ctx, protocol.MessagesParams{SessionKey: k, Limit: 4}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			// The assistant runtime reads through Club.Call without the mark.
			p, _ := json.Marshal(protocol.MessagesParams{SessionKey: k})
			if _, err := fx.club.Call(ctx, DefaultSpace, "agentsrc.messages", p); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := fx.space.lazyRefreshes(); n != 0 {
		t.Fatalf("internal scans started %d refreshes, want 0", n)
	}
	still(t, "an internal scan opened a browser tab", 50*time.Millisecond, func() bool { return fx.drv.reads.Load() == reads })

	// The owner opening one of them refreshes that one session only, once, however many times it is opened.
	for range 10 {
		p, _ := json.Marshal(protocol.MessagesParams{SessionKey: keys[0]})
		if _, err := fx.club.Call(WithUserFacing(ctx), DefaultSpace, "agentsrc.messages", p); err != nil {
			t.Fatal(err)
		}
	}
	if n := fx.space.lazyRefreshes(); n != 1 {
		t.Fatalf("refreshes after opening one session 10 times = %d, want 1", n)
	}
	eventually(t, "the targeted read", func() bool { return fx.drv.reads.Load() > reads })
	if l := fx.drv.lists.Load(); l != 1 { // pairing's own list only: a targeted refresh does not list the account
		t.Fatalf("session list reads = %d, want 1", l)
	}
}

func TestGlobalPollBackoff(t *testing.T) {
	club := New(Options{Now: func() time.Time { return time.Unix(1, 0) }})
	defer club.Close()
	s := &Space{club: club}
	for i, want := range []int64{10, 20, 40, 80, 160, 320, 640, 640} {
		s.recordPoll("fixture", fmt.Errorf("offline"))
		if got := s.pollFailures["fixture"].until - s.now(); got != want*1000 {
			t.Fatalf("attempt %d: %d", i, got)
		}
	}
	s.recordPoll("fixture", nil)
	if _, ok := s.pollFailures["fixture"]; ok {
		t.Fatal("retry delay persisted after recovery")
	}
}
