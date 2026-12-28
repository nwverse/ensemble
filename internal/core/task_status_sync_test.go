package core

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// taskSite is a provider whose tasks run long after they were started, as Gemini's do: a read of one task says its
// status (RemotePage.Status), and the account's listing can gain sessions made on the service itself.
type taskSite struct {
	mu       sync.Mutex
	sessions []provider.RemoteSession
	messages map[string][]provider.RemoteMessage
	status   map[string]string
	lists    int
	reads    map[string]int
	startErr error
}

func newTaskSite() *taskSite {
	return &taskSite{
		sessions: []provider.RemoteSession{
			{ExternalID: "main", Title: "Main", Kind: protocol.KindMain, CanSend: true, LastActivityMs: 1000},
			{ExternalID: "t_long", Title: "Long task", Kind: protocol.KindTask, CanSend: true, LastActivityMs: 900,
				Ref: map[string]string{"status": "running"}},
			{ExternalID: "side", Title: "Side chat", Kind: protocol.KindSide, ParentExternalID: "main", CanSend: true, LastActivityMs: 800},
		},
		messages: map[string][]provider.RemoteMessage{
			"t_long": {{ExternalID: "r_1:u", Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock("build it")}, CreateTimeMs: 900, Position: 900}},
		},
		status: map[string]string{"t_long": "running"},
		reads:  map[string]int{},
	}
}

func (f *taskSite) Name() string       { return "tasksite" }
func (f *taskSite) Connection() string { return protocol.ConnectionServer }
func (f *taskSite) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "ext-tasksite", Alias: "Tasks"}, nil
}
func (f *taskSite) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return slices.Clone(f.sessions), nil
}
func (f *taskSite) ListMessages(_ context.Context, _ string, ref provider.SessionRef, _ provider.ListOptions) (provider.RemotePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[ref.ExternalID]++
	return provider.RemotePage{Messages: slices.Clone(f.messages[ref.ExternalID]), Status: f.status[ref.ExternalID]}, nil
}
func (f *taskSite) Send(context.Context, string, provider.SessionRef, provider.Outgoing, provider.SendContext) (provider.SendResult, error) {
	return provider.SendResult{Status: provider.Sent}, nil
}
func (f *taskSite) CreateSession(context.Context, string, string, string) (provider.RemoteSession, provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return provider.RemoteSession{}, provider.SendResult{}, f.startErr
	}
	return provider.RemoteSession{ExternalID: "t_new", Title: "New", Kind: protocol.KindTask, CanSend: true}, provider.SendResult{Status: provider.Sent}, nil
}

// finish is the task finishing on the service: its answer written, its status ready.
func (f *taskSite) finish(id, answer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages[id] = append(f.messages[id], provider.RemoteMessage{ExternalID: "rc_1", Role: protocol.RoleAssistant,
		Blocks: []protocol.Block{protocol.TextBlock(answer)}, CreateTimeMs: 950, Position: 950})
	f.status[id] = "ready"
}

func (f *taskSite) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

type taskFixture struct {
	club  *Club
	space *Space
	site  *taskSite
	clock *clock
	acct  string
}

func setupTaskSite(t *testing.T, followUps ...time.Duration) *taskFixture {
	t.Helper()
	site := newTaskSite()
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	if followUps == nil {
		followUps = []time.Duration{}
	}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(site), Now: clk.Now, FollowUps: followUps, WatchLimit: -1})
	t.Cleanup(club.Close)
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "tasksite", Credential: "fixture-cred"})
	if err != nil {
		t.Fatal(err)
	}
	return &taskFixture{club: club, space: space, site: site, clock: clk, acct: acct.AccountID}
}

func (fx *taskFixture) session(t *testing.T, external string) protocol.Session {
	t.Helper()
	s, ok, err := fx.space.Session(context.Background(), SessionKey("tasksite", fx.acct, external))
	if err != nil || !ok {
		t.Fatalf("session %s: %v %v", external, ok, err)
	}
	return s
}

func (fx *taskFixture) texts(t *testing.T, external string) []string {
	t.Helper()
	page, err := fx.space.Messages(context.Background(), protocol.MessagesParams{SessionKey: SessionKey("tasksite", fx.acct, external)})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range page.Messages {
		for _, b := range m.Blocks {
			out = append(out, b.Text)
		}
	}
	return out
}

// A task that finished long after it was started is read with its answer, and its status settles to idle, by a
// refresh of that session alone (no listing of the account, no send).
func TestRefreshSessionWaitReadsFinishedTaskAndSettlesStatus(t *testing.T) {
	fx := setupTaskSite(t)
	ctx := context.Background()
	key := SessionKey("tasksite", fx.acct, "t_long")
	if s := fx.session(t, "t_long"); s.Status != protocol.SessionStatusRunning {
		t.Fatalf("status after pairing = %q, want running", s.Status)
	}
	fx.site.finish("t_long", "done: all green")
	lists := fx.site.listCount()
	fx.clock.advance(time.Hour)
	started, err := fx.space.RefreshSessionWait(ctx, key, 5*time.Second)
	if err != nil || !started {
		t.Fatalf("RefreshSessionWait = %v, %v", started, err)
	}
	if got := fx.texts(t, "t_long"); !slices.Contains(got, "done: all green") {
		t.Fatalf("messages after the refresh = %q, want the finished answer", got)
	}
	if s := fx.session(t, "t_long"); s.Status != protocol.SessionStatusIdle {
		t.Fatalf("status after the refresh = %q, want idle", s.Status)
	}
	if fx.site.listCount() != lists {
		t.Fatal("a session refresh listed the whole account")
	}
	// Within the cooldown the store answers: no second read.
	if started, _ := fx.space.RefreshSessionWait(ctx, key, time.Second); started {
		t.Fatal("refreshed again inside the cooldown")
	}
	// Switched off: nothing is read.
	fx.club.SetLazySessionSync(false)
	fx.clock.advance(time.Hour)
	if started, _ := fx.space.RefreshSessionWait(ctx, key, time.Second); started {
		t.Fatal("refreshed with lazy session sync off")
	}
}

// A read that does not say the status leaves the stored one, and a status is only ever settled on a task.
func TestSessionSyncSettlesStatusOnlyOnTasksAndOnlyWhenSaid(t *testing.T) {
	fx := setupTaskSite(t)
	ctx := context.Background()
	fx.site.mu.Lock()
	fx.site.status["t_long"] = ""
	fx.site.status["side"] = "ready"
	fx.site.mu.Unlock()
	fx.clock.advance(time.Hour)
	for _, ext := range []string{"t_long", "side"} {
		if started, err := fx.space.RefreshSessionWait(ctx, SessionKey("tasksite", fx.acct, ext), 5*time.Second); err != nil || !started {
			t.Fatalf("refresh %s = %v, %v", ext, started, err)
		}
	}
	if s := fx.session(t, "t_long"); s.Status != protocol.SessionStatusRunning {
		t.Fatalf("task status = %q, want running kept (the read did not say)", s.Status)
	}
	side := fx.session(t, "side")
	if side.Status != "" {
		t.Fatalf("side chat status = %q, want none", side.Status)
	}
	if changed, err := fx.space.settleStatus(ctx, SessionKey("tasksite", fx.acct, "t_long"), provider.RemotePage{Status: "running"}); err != nil || changed {
		t.Fatalf("settling the status it already has = %v, %v", changed, err)
	}
}

// A listing of the club lists an account again once its last listing is older than ListSyncCooldown, so a session
// made on the service itself shows up; not again within the cooldown, and not with lazy sync off.
func TestRefreshStaleAccountsFindsSessionsMadeOnTheService(t *testing.T) {
	fx := setupTaskSite(t)
	ctx := context.Background()
	fx.site.mu.Lock()
	fx.site.sessions = append(fx.site.sessions, provider.RemoteSession{ExternalID: "t_web", Title: "Made on the web",
		Kind: protocol.KindTask, CanSend: true, LastActivityMs: 1100, Ref: map[string]string{"status": "ready"}})
	fx.site.mu.Unlock()
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.acct}); n != 0 {
		t.Fatalf("listed an account just synced: %d", n)
	}
	fx.clock.advance(ListSyncCooldown + time.Second)
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.acct, "nope"}); n != 1 {
		t.Fatalf("stale syncs started = %d, want 1", n)
	}
	eventually(t, "the session made on the service", func() bool {
		_, ok, _ := fx.space.Session(ctx, SessionKey("tasksite", fx.acct, "t_web"))
		return ok
	})
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.acct}); n != 0 {
		t.Fatalf("listed again inside the cooldown: %d", n)
	}
	fx.clock.advance(ListSyncCooldown + time.Second)
	fx.club.SetLazySessionSync(false)
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.acct}); n != 0 {
		t.Fatalf("listed with lazy session sync off: %d", n)
	}
}

// With browser polling off nothing but a listing tries an account in error again: at the poll's slower pace, and never a
// paused one.
func TestRefreshStaleAccountsTriesAnAccountInErrorAgain(t *testing.T) {
	fx := setupTaskSite(t)
	ctx := context.Background()
	set := func(status, code string) {
		t.Helper()
		now := fx.space.now()
		if err := fx.space.store.UpdateAccount(ctx, fx.acct, store.AccountPatch{Status: &status, LastError: &code, LastSyncedAt: &now}, now); err != nil {
			t.Fatal(err)
		}
	}
	set(protocol.AccountError, provider.CodeAuthFailed)
	fx.clock.advance(ListSyncCooldown + time.Second)
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.acct}); n != 0 {
		t.Fatalf("an account in error was tried again after %s: %d", ListSyncCooldown, n)
	}
	fx.clock.advance(authRetryMs * time.Millisecond)
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.acct}); n != 1 {
		t.Fatalf("retries started = %d, want 1", n)
	}
	eventually(t, "the account to work again", func() bool {
		a, ok, _ := fx.space.store.Account(ctx, fx.acct)
		return ok && a.Status == protocol.AccountActive && a.LastError == ""
	})
	set(protocol.AccountPaused, "")
	fx.clock.advance(24 * time.Hour)
	if n := fx.space.RefreshStaleAccounts(ctx, []string{fx.acct}); n != 0 {
		t.Fatalf("a paused account was synced: %d", n)
	}
}

// A start left unconfirmed (the message may have gone) lists the account again at the follow-ups, so the session it
// may have opened shows up; a start refused outright does not.
func TestUnconfirmedStartListsAccountAgain(t *testing.T) {
	fx := setupTaskSite(t, 10*time.Millisecond)
	ctx := context.Background()
	fx.site.mu.Lock()
	fx.site.startErr = &provider.Error{Code: provider.CodeUpstreamError}
	fx.site.mu.Unlock()
	lists := fx.site.listCount()
	if _, err := fx.space.StartSession(ctx, protocol.StartSessionParams{AccountID: fx.acct, Text: "hi"}); err == nil {
		t.Fatal("start did not fail")
	}
	still(t, "no listing after a refused start", 100*time.Millisecond, func() bool { return fx.site.listCount() == lists })

	fx.site.mu.Lock()
	fx.site.startErr = &provider.Error{Code: provider.CodeStartUnconfirmed}
	fx.site.sessions = append(fx.site.sessions, provider.RemoteSession{ExternalID: "t_unconfirmed", Title: "Went anyway",
		Kind: protocol.KindTask, CanSend: true, LastActivityMs: 1200, Ref: map[string]string{"status": "running"}})
	fx.site.mu.Unlock()
	if _, err := fx.space.StartSession(ctx, protocol.StartSessionParams{AccountID: fx.acct, Text: "hi"}); err == nil {
		t.Fatal("start did not fail")
	}
	eventually(t, "the session the unconfirmed start opened", func() bool {
		_, ok, _ := fx.space.Session(ctx, SessionKey("tasksite", fx.acct, "t_unconfirmed"))
		return ok
	})
}
