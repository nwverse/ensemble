package core

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// unreadFake is a provider whose service keeps its own unread state: unread is what its list reports per session
// (absent: it says nothing), replies are the main session's messages, cleared counts ClearUnread calls per session.
type unreadFake struct {
	mu       sync.Mutex
	unread   map[string]int
	replies  []provider.RemoteMessage
	activity int64
	cleared  map[string]int
	clearErr error
	// clears says whether it can clear the service's mark; selfReads that reading a session clears it (Muse).
	clears, selfReads bool
}

func (f *unreadFake) Name() string       { return "ufake" }
func (f *unreadFake) Connection() string { return protocol.ConnectionServer }
func (f *unreadFake) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "u1", Alias: "U"}, nil
}
func (f *unreadFake) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []provider.RemoteSession{
		{ExternalID: "main", Title: "Main", Kind: protocol.KindMain, CanSend: true, LastActivityMs: f.activity},
		{ExternalID: "side", Title: "Side", Kind: protocol.KindSide, ParentExternalID: "main", CanSend: true, LastActivityMs: 500},
	}
	for i := range out {
		if n, ok := f.unread[out[i].ExternalID]; ok {
			out[i].Unread, out[i].UnreadKnown = n, true
		}
	}
	return out, nil
}
func (f *unreadFake) ListMessages(_ context.Context, _ string, ref provider.SessionRef, _ provider.ListOptions) (provider.RemotePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ref.ExternalID != "main" {
		return provider.RemotePage{}, nil
	}
	if f.selfReads {
		delete(f.unread, "main")
		f.unread["main"] = 0
	}
	return provider.RemotePage{Messages: append([]provider.RemoteMessage(nil), f.replies...)}, nil
}
func (f *unreadFake) Send(context.Context, string, provider.SessionRef, provider.Outgoing, provider.SendContext) (provider.SendResult, error) {
	return provider.SendResult{Status: provider.Sent}, nil
}
func (f *unreadFake) ClearUnread(_ context.Context, _ string, ref provider.SessionRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.clearErr != nil {
		return f.clearErr
	}
	f.cleared[ref.ExternalID]++
	f.unread[ref.ExternalID] = 0
	return nil
}
func (f *unreadFake) ReportsUnread() bool       { return true }
func (f *unreadFake) SupportsUnreadClear() bool { return f.clears }
func (f *unreadFake) ReadingClearsUnread() bool { return f.selfReads }

func (f *unreadFake) set(id string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unread[id] = n
}

func (f *unreadFake) clearedCount(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cleared[id]
}

// reply adds an agent reply to main at the clock's time, and makes main's activity say so.
func (f *unreadFake) reply(id string, at int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, provider.RemoteMessage{ExternalID: id, Role: protocol.RoleAssistant,
		Blocks: []protocol.Block{protocol.TextBlock("reply " + id)}, CreateTimeMs: at, Position: at})
	f.activity = at
}

type unreadFixture struct {
	club  *Club
	space *Space
	fake  *unreadFake
	clock *clock
	acct  string
	main  string
	side  string
}

func setupUnread(t *testing.T, mode UnreadSync, configure func(*unreadFake)) *unreadFixture {
	t.Helper()
	f := &unreadFake{unread: map[string]int{}, cleared: map[string]int{}, clears: true, activity: 1000}
	if configure != nil {
		configure(f)
	}
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(f), Now: clk.Now, FollowUps: []time.Duration{}})
	t.Cleanup(club.Close)
	club.SetUnreadSync(mode)
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "ufake", Credential: "good-credential"})
	if err != nil {
		t.Fatal(err)
	}
	return &unreadFixture{club: club, space: space, fake: f, clock: clk, acct: acct.AccountID,
		main: SessionKey("ufake", acct.AccountID, "main"), side: SessionKey("ufake", acct.AccountID, "side")}
}

func (fx *unreadFixture) now() int64 { return fx.clock.Now().UnixMilli() }

func (fx *unreadFixture) advance(d time.Duration) {
	fx.clock.mu.Lock()
	fx.clock.t = fx.clock.t.Add(d)
	fx.clock.mu.Unlock()
}

func (fx *unreadFixture) sync(t *testing.T) {
	t.Helper()
	fx.advance(time.Second)
	if err := fx.space.SyncAccount(context.Background(), fx.acct); err != nil {
		t.Fatal(err)
	}
}

func (fx *unreadFixture) session(t *testing.T, key string) store.Session {
	t.Helper()
	x, ok, err := fx.space.Store().Session(context.Background(), key)
	if err != nil || !ok {
		t.Fatalf("session %s: %v %v", key, ok, err)
	}
	return x
}

// waitCleared waits for the background clear of id to have run n times.
func (fx *unreadFixture) waitCleared(t *testing.T, id string, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for fx.fake.clearedCount(id) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%s cleared %d times, want %d", id, fx.fake.clearedCount(id), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// settle waits until no clear is running.
func (fx *unreadFixture) settle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		fx.space.mu.Lock()
		running := len(fx.space.unread.running)
		fx.space.mu.Unlock()
		if running == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a clear is still running")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestUnreadSyncModes(t *testing.T) {
	for _, c := range []struct {
		mode            UnreadSync
		follows, clears bool
	}{
		{UnreadSyncTwoWay, true, true},
		{UnreadSyncFromPlatform, true, false},
		{UnreadSyncToPlatform, false, true},
		{UnreadSyncIndependent, false, false},
	} {
		if c.mode.FollowsPlatform() != c.follows || c.mode.ClearsPlatform() != c.clears {
			t.Errorf("%s: follows %v clears %v", c.mode, c.mode.FollowsPlatform(), c.mode.ClearsPlatform())
		}
		if m, ok := ParseUnreadSync(" " + string(c.mode) + " "); !ok || m != c.mode {
			t.Errorf("parse %s: %s %v", c.mode, m, ok)
		}
	}
	if m, ok := ParseUnreadSync(""); !ok || m != DefaultUnreadSync || DefaultUnreadSync != UnreadSyncTwoWay {
		t.Fatalf("default: %s %v", m, ok)
	}
	if m, ok := ParseUnreadSync("both"); ok || m != DefaultUnreadSync {
		t.Fatalf("unknown: %s %v", m, ok)
	}
	c := New(Options{Registry: provider.NewRegistry()})
	defer c.Close()
	if c.UnreadSync() != UnreadSyncTwoWay {
		t.Fatal(c.UnreadSync())
	}
	c.SetUnreadSync("bogus")
	if c.UnreadSync() != UnreadSyncTwoWay {
		t.Fatal(c.UnreadSync())
	}
	c.SetUnreadSync(UnreadSyncIndependent)
	if c.UnreadSync() != UnreadSyncIndependent {
		t.Fatal(c.UnreadSync())
	}
}

// Read in the service's app: Ensemble follows in two_way and platform_to_ensemble only.
func TestPlatformReadClearsEnsembleUnreadByMode(t *testing.T) {
	for _, mode := range UnreadSyncModes {
		t.Run(string(mode), func(t *testing.T) {
			fx := setupUnread(t, mode, nil)
			fx.fake.reply("r1", fx.now())
			fx.fake.set("main", 1)
			fx.sync(t)
			x := fx.session(t, fx.main)
			if x.UnreadCount != 1 || !x.PlatformUnreadKnown || x.PlatformUnread != 1 {
				t.Fatalf("both unread first: %+v", x)
			}
			fx.fake.set("main", 0) // the owner opened it on the service
			fx.sync(t)
			x = fx.session(t, fx.main)
			want := 1
			if mode.FollowsPlatform() {
				want = 0
			}
			if x.UnreadCount != want || x.PlatformUnread != 0 {
				t.Fatalf("Ensemble unread %d, want %d: %+v", x.UnreadCount, want, x)
			}
			fx.settle(t)
			if n := fx.fake.clearedCount("main"); n != 0 {
				t.Fatalf("a read on the service cleared it again %d times", n)
			}
		})
	}
}

// A reply that came after the list said "read" stays unread.
func TestPlatformReadOnlyReadsWhatCameByThen(t *testing.T) {
	fx := setupUnread(t, UnreadSyncTwoWay, nil)
	fx.fake.reply("r1", fx.now())
	fx.fake.set("main", 1)
	fx.sync(t)
	fx.fake.set("main", 0)
	fx.fake.reply("r2", fx.now()+time.Hour.Milliseconds()) // after the list read the service's state
	fx.sync(t)
	if x := fx.session(t, fx.main); x.UnreadCount != 1 {
		t.Fatalf("%+v", x)
	}
}

// A service whose reads open the session (Muse) is never followed: its "read" may be the sync's own.
func TestPlatformReadNotFollowedWhenReadingClearsIt(t *testing.T) {
	fx := setupUnread(t, UnreadSyncTwoWay, func(f *unreadFake) { f.selfReads = true })
	fx.fake.reply("r1", fx.now())
	fx.fake.set("main", 1)
	fx.sync(t)
	fx.sync(t)
	if x := fx.session(t, fx.main); x.UnreadCount != 1 || x.PlatformUnread != 0 || !x.PlatformUnreadKnown {
		t.Fatalf("%+v", x)
	}
}

// Read in Ensemble: the service's mark is cleared in two_way and ensemble_to_platform only.
func TestEnsembleReadClearsPlatformUnreadByMode(t *testing.T) {
	for _, mode := range UnreadSyncModes {
		t.Run(string(mode), func(t *testing.T) {
			fx := setupUnread(t, mode, nil)
			fx.fake.reply("r1", fx.now())
			fx.fake.set("main", 1)
			fx.sync(t)
			fx.advance(time.Second)
			if err := fx.space.MarkRead(context.Background(), protocol.MarkReadParams{SessionKey: fx.main}); err != nil {
				t.Fatal(err)
			}
			if mode.ClearsPlatform() {
				fx.waitCleared(t, "main", 1)
				fx.settle(t)
				if x := fx.session(t, fx.main); x.PlatformUnread != 0 || x.UnreadCount != 0 {
					t.Fatalf("%+v", x)
				}
			} else {
				fx.settle(t)
				fx.sync(t)
				fx.settle(t)
				if n := fx.fake.clearedCount("main"); n != 0 {
					t.Fatalf("cleared %d times", n)
				}
				if x := fx.session(t, fx.main); x.PlatformUnread != 1 || x.UnreadCount != 0 {
					t.Fatalf("%+v", x)
				}
			}
		})
	}
}

// A read in Ensemble before the service shows the session unread is cleared once a list shows it, unless something
// newer came meanwhile.
func TestEnsembleReadWaitsForTheServiceToShowIt(t *testing.T) {
	fx := setupUnread(t, UnreadSyncToPlatform, nil)
	fx.fake.reply("r1", fx.now())
	fx.sync(t) // the service says nothing yet
	if err := fx.space.MarkRead(context.Background(), protocol.MarkReadParams{SessionKey: fx.main}); err != nil {
		t.Fatal(err)
	}
	fx.settle(t)
	if n := fx.fake.clearedCount("main"); n != 0 {
		t.Fatalf("cleared %d before the service showed it", n)
	}
	fx.fake.set("main", 1)
	fx.sync(t)
	fx.waitCleared(t, "main", 1)

	// The side session: read in Ensemble, then a newer reply on the service: its mark is for that one and stays.
	fx2 := setupUnread(t, UnreadSyncTwoWay, nil)
	fx2.fake.reply("r1", fx2.now())
	fx2.sync(t)
	if err := fx2.space.MarkRead(context.Background(), protocol.MarkReadParams{SessionKey: fx2.main}); err != nil {
		t.Fatal(err)
	}
	fx2.advance(time.Minute)
	fx2.fake.reply("r2", fx2.now())
	fx2.fake.set("main", 1)
	fx2.sync(t)
	fx2.settle(t)
	if n := fx2.fake.clearedCount("main"); n != 0 {
		t.Fatalf("cleared a newer reply's mark %d times", n)
	}
	if x := fx2.session(t, fx2.main); x.UnreadCount != 1 || x.PlatformUnread != 1 {
		t.Fatalf("%+v", x)
	}
}

// Clears are rate-limited per account: a second one within the gap waits for a later list.
func TestPlatformClearsAreRateLimited(t *testing.T) {
	fx := setupUnread(t, UnreadSyncTwoWay, nil)
	fx.fake.set("main", 1)
	fx.fake.set("side", 1)
	fx.sync(t)
	ctx := context.Background()
	if err := fx.space.MarkRead(ctx, protocol.MarkReadParams{SessionKey: fx.main}); err != nil {
		t.Fatal(err)
	}
	if err := fx.space.MarkRead(ctx, protocol.MarkReadParams{SessionKey: fx.side}); err != nil {
		t.Fatal(err)
	}
	fx.waitCleared(t, "main", 1)
	fx.settle(t)
	if n := fx.fake.clearedCount("side"); n != 0 {
		t.Fatalf("second clear within the gap ran %d times", n)
	}
	fx.advance(unreadClearGap + time.Second)
	fx.sync(t)
	fx.waitCleared(t, "side", 1)
	fx.settle(t)
	if fx.fake.clearedCount("main") != 1 {
		t.Fatal("main cleared again")
	}
}

// A refused credential or human check stops trying; nothing is cleared without the capability.
func TestPlatformClearFailuresAndNoCapability(t *testing.T) {
	fx := setupUnread(t, UnreadSyncTwoWay, func(f *unreadFake) { f.clearErr = &provider.Error{Code: provider.CodeHumanCheck} })
	fx.fake.set("main", 1)
	fx.sync(t)
	if err := fx.space.MarkRead(context.Background(), protocol.MarkReadParams{SessionKey: fx.main}); err != nil {
		t.Fatal(err)
	}
	fx.settle(t)
	fx.space.mu.Lock()
	_, wanted := fx.space.unread.want[fx.main]
	fx.space.mu.Unlock()
	if wanted {
		t.Fatal("a human check is retried")
	}
	if x := fx.session(t, fx.main); x.PlatformUnread != 1 {
		t.Fatalf("%+v", x)
	}

	fx2 := setupUnread(t, UnreadSyncTwoWay, func(f *unreadFake) { f.clears = false })
	fx2.fake.set("main", 1)
	fx2.sync(t)
	if err := fx2.space.MarkRead(context.Background(), protocol.MarkReadParams{SessionKey: fx2.main}); err != nil {
		t.Fatal(err)
	}
	fx2.sync(t)
	fx2.settle(t)
	if n := fx2.fake.clearedCount("main"); n != 0 {
		t.Fatalf("cleared %d without the capability", n)
	}
	if info := fx2.space.UnreadSyncFor("ufake"); !info.Reads || info.Clears || info.Mode != UnreadSyncTwoWay {
		t.Fatalf("%+v", info)
	}
}

// The views show both unread states.
func TestSessionViewShowsBothUnreadStates(t *testing.T) {
	fx := setupUnread(t, UnreadSyncIndependent, nil)
	fx.fake.reply("r1", fx.now())
	fx.fake.set("main", 3)
	fx.sync(t)
	v, ok, err := fx.space.Session(context.Background(), fx.main)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if v.UnreadCount != 1 || v.PlatformUnreadCount == nil || *v.PlatformUnreadCount != 3 || v.PlatformUnreadAtMs == 0 {
		t.Fatalf("%+v", v)
	}
	side, _, _ := fx.space.Session(context.Background(), fx.side)
	if side.PlatformUnreadCount != nil {
		t.Fatalf("unknown shows as nil: %+v", side)
	}
}
