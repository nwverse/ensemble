package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// fakeBrowserAdapter is a controllable machine-bound browser adapter for testing per-machine serialization,
// cross-account staggering, and interactive-over-background priority.
type fakeBrowserAdapter struct {
	providerName string

	mu            sync.Mutex
	inFlightByMac map[string]int
	maxByMac      map[string]int
	events        []browserCallEvent

	verifyFn       func(ctx context.Context, cred string) (provider.RemoteAccount, error)
	listSessionsFn func(ctx context.Context, cred string) ([]provider.RemoteSession, error)
	listModelsFn   func(ctx context.Context, cred string) (provider.ModelCatalog, error)
	sendFn         func(ctx context.Context, cred string, msg provider.Outgoing) (provider.SendResult, error)
	createFn       func(ctx context.Context, cred, text string) (provider.RemoteSession, provider.SendResult, error)
	openFn         func(ctx context.Context, cred string) error
}

type browserCallEvent struct {
	Machine string
	Cred    string
	Op      string
	Start   time.Time
	End     time.Time
}

func newFakeBrowserAdapter(name string) *fakeBrowserAdapter {
	return &fakeBrowserAdapter{
		providerName:  name,
		inFlightByMac: map[string]int{},
		maxByMac:      map[string]int{},
	}
}

func (f *fakeBrowserAdapter) Name() string         { return f.providerName }
func (f *fakeBrowserAdapter) Connection() string   { return protocol.ConnectionBrowser }
func (f *fakeBrowserAdapter) SupportsModels() bool { return true }
func (f *fakeBrowserAdapter) SupportsStart() bool  { return true }

func (f *fakeBrowserAdapter) Machine(cred string) (string, string) {
	var c struct {
		MachineID string `json:"machine_id"`
		Backend   string `json:"backend"`
	}
	if json.Unmarshal([]byte(cred), &c) == nil && c.MachineID != "" {
		return c.MachineID, c.Backend
	}
	return strings.TrimSpace(cred), "ego"
}

func (f *fakeBrowserAdapter) track(cred, op string) func() {
	mac, backend := f.Machine(cred)
	key := mac + "|" + backend
	start := time.Now()
	f.mu.Lock()
	f.inFlightByMac[key]++
	if f.inFlightByMac[key] > f.maxByMac[key] {
		f.maxByMac[key] = f.inFlightByMac[key]
	}
	f.mu.Unlock()
	return func() {
		end := time.Now()
		f.mu.Lock()
		f.inFlightByMac[key]--
		f.events = append(f.events, browserCallEvent{Machine: key, Cred: cred, Op: op, Start: start, End: end})
		f.mu.Unlock()
	}
}

func (f *fakeBrowserAdapter) Verify(ctx context.Context, cred string) (provider.RemoteAccount, error) {
	defer f.track(cred, "verify")()
	if f.verifyFn != nil {
		return f.verifyFn(ctx, cred)
	}
	var c struct {
		AccountEmail string `json:"account_email"`
	}
	_ = json.Unmarshal([]byte(cred), &c)
	return provider.RemoteAccount{ExternalAccountID: "gemini:" + c.AccountEmail, Alias: c.AccountEmail}, nil
}

func (f *fakeBrowserAdapter) ListSessions(ctx context.Context, cred string) ([]provider.RemoteSession, error) {
	defer f.track(cred, "list_sessions")()
	if f.listSessionsFn != nil {
		return f.listSessionsFn(ctx, cred)
	}
	return []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}, nil
}

func (f *fakeBrowserAdapter) ListMessages(ctx context.Context, cred string, _ provider.SessionRef, _ provider.ListOptions) (provider.RemotePage, error) {
	defer f.track(cred, "list_messages")()
	return provider.RemotePage{}, nil
}

func (f *fakeBrowserAdapter) Send(ctx context.Context, cred string, _ provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	defer f.track(cred, "send")()
	if f.sendFn != nil {
		return f.sendFn(ctx, cred, msg)
	}
	return provider.SendResult{Status: provider.Sent}, nil
}

func (f *fakeBrowserAdapter) ListModels(ctx context.Context, cred string) (provider.ModelCatalog, error) {
	defer f.track(cred, "list_models")()
	if f.listModelsFn != nil {
		return f.listModelsFn(ctx, cred)
	}
	return provider.ModelCatalog{Current: "Pro", Models: []provider.ModelOption{{ID: "pro", Name: "Pro", Current: true}}}, nil
}

func (f *fakeBrowserAdapter) CreateSession(ctx context.Context, cred, _, text string) (provider.RemoteSession, provider.SendResult, error) {
	defer f.track(cred, "create_session")()
	if f.createFn != nil {
		return f.createFn(ctx, cred, text)
	}
	return provider.RemoteSession{ExternalID: "t1", Title: "Task", Kind: protocol.KindTask, CanSend: true}, provider.SendResult{Status: provider.Sent}, nil
}

func (f *fakeBrowserAdapter) OpenForUser(ctx context.Context, cred string) error {
	defer f.track(cred, "open_for_user")()
	if f.openFn != nil {
		return f.openFn(ctx, cred)
	}
	return nil
}

var (
	_ provider.Adapter        = (*fakeBrowserAdapter)(nil)
	_ provider.MachineBound   = (*fakeBrowserAdapter)(nil)
	_ provider.ModelLister    = (*fakeBrowserAdapter)(nil)
	_ provider.SessionCreator = (*fakeBrowserAdapter)(nil)
	_ provider.BrowserOpener  = (*fakeBrowserAdapter)(nil)
)

func browserCred(machine, email string) string {
	b, _ := json.Marshal(map[string]string{
		"machine_id":    machine,
		"backend":       "ego",
		"account_email": email,
	})
	return string(b)
}

func TestBrowserGateSerializesAndStaggersSameMachineAccounts(t *testing.T) {
	const stagger = 35 * time.Millisecond
	fb := newFakeBrowserAdapter("gemini_tasks")
	fb.listSessionsFn = func(ctx context.Context, cred string) ([]provider.RemoteSession, error) {
		time.Sleep(10 * time.Millisecond)
		return []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}, nil
	}
	club := New(Options{
		Registry:              provider.NewRegistry(fb),
		FollowUps:             []time.Duration{},
		BrowserSyncStagger:    stagger,
		AsyncInitialSyncDelay: -1,
	})
	defer club.Close()
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	emails := []string{"a1@example.com", "a2@example.com", "a3@example.com", "a4@example.com"}
	var ids []string
	for _, em := range emails {
		acct, err := space.AddAccount(ctx, protocol.AddAccountParams{
			Provider:   "gemini_tasks",
			Credential: browserCred("mac-mini", em),
			AsyncSync:  true,
		})
		if err != nil {
			t.Fatalf("AddAccount %s: %v", em, err)
		}
		ids = append(ids, acct.AccountID)
	}
	// Wait for initial async syncs to drain (4 accounts * (10ms + 35ms) ~= 180ms).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err := space.Status(ctx)
		if err == nil {
			synced := 0
			for _, a := range st.Accounts {
				if a.LastSyncedAt > 0 {
					synced++
				}
			}
			if synced == len(ids) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Reset recorded events and blast 4 concurrent background syncs + SyncAll on the same machine.
	fb.mu.Lock()
	fb.events = nil
	fb.maxByMac["mac-mini|ego"] = 0
	fb.mu.Unlock()

	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(acctID string) {
			defer wg.Done()
			space.sync(ctx, acctID, "")
		}(id)
	}
	wg.Wait()

	fb.mu.Lock()
	maxConc := fb.maxByMac["mac-mini|ego"]
	evts := append([]browserCallEvent(nil), fb.events...)
	fb.mu.Unlock()

	if maxConc != 1 {
		t.Fatalf("same-machine browser max concurrency = %d, want 1 (must strictly serialize)", maxConc)
	}
	// Verify every switch from one account's ListSessions to a different account's ListSessions respected stagger.
	var prevEnd time.Time
	var prevCred string
	switches := 0
	for _, ev := range evts {
		if ev.Op != "list_sessions" {
			continue
		}
		if prevCred != "" && ev.Cred != prevCred {
			switches++
			gap := ev.Start.Sub(prevEnd)
			if gap < stagger-10*time.Millisecond {
				t.Errorf("cross-account gap = %v, want >= %v (%s -> %s)", gap, stagger, prevCred, ev.Cred)
			}
		}
		prevCred = ev.Cred
		prevEnd = ev.End
	}
	if switches < 3 {
		t.Fatalf("expected at least 3 cross-account switches, got %d (events=%d)", switches, len(evts))
	}
}

func TestBrowserGatePrioritizesInteractiveOverBackgroundAndBypassStagger(t *testing.T) {
	const stagger = 250 * time.Millisecond
	fb := newFakeBrowserAdapter("gemini_tasks")

	firstHolding := make(chan struct{})
	releaseFirst := make(chan struct{})
	var holdOnce sync.Once
	var orderMu sync.Mutex
	var order []string
	record := func(label string) {
		orderMu.Lock()
		order = append(order, label)
		orderMu.Unlock()
	}

	fb.listSessionsFn = func(ctx context.Context, cred string) ([]provider.RemoteSession, error) {
		if strings.Contains(cred, "a1@example.com") {
			holdOnce.Do(func() {
				record("bg-a1-start")
				close(firstHolding)
				<-releaseFirst
			})
			return []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}, nil
		}
		if strings.Contains(cred, "a2@example.com") {
			record("bg-a2")
		}
		return []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}, nil
	}
	fb.listModelsFn = func(ctx context.Context, cred string) (provider.ModelCatalog, error) {
		if strings.Contains(cred, "a3@example.com") {
			record("high-models-a3")
		}
		return provider.ModelCatalog{Current: "Pro", Models: []provider.ModelOption{{ID: "pro", Name: "Pro", Current: true}}}, nil
	}

	club := New(Options{
		Registry:           provider.NewRegistry(fb),
		FollowUps:          []time.Duration{},
		BrowserSyncStagger: stagger,
	})
	defer club.Close()
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a1, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: browserCred("mac-mini", "a1@example.com"), AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: browserCred("mac-mini", "a2@example.com"), AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}
	a3, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: browserCred("mac-mini", "a3@example.com"), AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}

	// Start background sync on a1 (holds opGate).
	bg1Done := make(chan struct{})
	go func() {
		defer close(bg1Done)
		space.sync(ctx, a1.AccountID, "")
	}()
	<-firstHolding

	// Queue background sync on a2 behind a1.
	bg2Done := make(chan struct{})
	go func() {
		defer close(bg2Done)
		space.sync(ctx, a2.AccountID, "")
	}()
	time.Sleep(15 * time.Millisecond)

	// Queue high-priority RefreshAccountModels on a3 while a1 is still holding opGate.
	highDone := make(chan error, 1)
	go func() {
		_, err := space.RefreshAccountModels(ctx, protocol.AccountParams{AccountID: a3.AccountID})
		highDone <- err
	}()
	time.Sleep(15 * time.Millisecond)

	// Also verify context cancellation while waiting in gate returns CodeBrowserBusy without leaking the lock.
	shortCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	err = space.OpenAccountBrowser(shortCtx, a3.AccountID)
	cancel()
	if protocol.ReasonOf(err) != provider.CodeBrowserBusy {
		t.Fatalf("canceled wait on busy gate = %v (reason=%q), want %q", err, protocol.ReasonOf(err), provider.CodeBrowserBusy)
	}

	// Release a1: high-priority a3 must preempt queued background a2 immediately (and not wait 250ms stagger!).
	releaseStart := time.Now()
	close(releaseFirst)
	if err := <-highDone; err != nil {
		t.Fatalf("high-priority RefreshAccountModels failed: %v", err)
	}
	highElapsed := time.Since(releaseStart)
	if highElapsed >= stagger {
		t.Errorf("high-priority interactive op waited %v (>= stagger %v)", highElapsed, stagger)
	}
	<-bg1Done
	<-bg2Done

	orderMu.Lock()
	gotOrder := append([]string(nil), order...)
	orderMu.Unlock()
	idxHigh, idxBG2 := -1, -1
	for i, s := range gotOrder {
		if s == "high-models-a3" && idxHigh == -1 {
			idxHigh = i
		}
		if s == "bg-a2" && idxBG2 == -1 {
			idxBG2 = i
		}
	}
	if idxHigh == -1 || idxBG2 == -1 || idxHigh > idxBG2 {
		t.Fatalf("expected high-priority op before queued background sync, got order=%v", gotOrder)
	}
}

func TestRecheckAccountRunsOnceWhenIdleAndRetriesFreshAfterJoiningInFlight(t *testing.T) {
	fb := newFakeBrowserAdapter("gemini_tasks")
	var calls atomic.Int32
	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var blockFirst sync.Once
	var failing atomic.Bool
	failing.Store(true)

	fb.listSessionsFn = func(ctx context.Context, cred string) ([]provider.RemoteSession, error) {
		n := calls.Add(1)
		if n == 2 {
			blockFirst.Do(func() {
				close(inFlightStarted)
				<-releaseInFlight
			})
			return nil, &provider.Error{Code: provider.CodeHumanCheck}
		}
		if failing.Load() {
			return nil, &provider.Error{Code: provider.CodeHumanCheck}
		}
		return []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}, nil
	}

	club := New(Options{
		Registry:           provider.NewRegistry(fb),
		FollowUps:          []time.Duration{},
		BrowserSyncStagger: -1,
	})
	defer club.Close()
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	// Initial AddAccount calls ListSessions once (call #1 -> HUMAN_CHECK).
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{
		Provider:   "gemini_tasks",
		Credential: browserCred("mac-mini", "solo@example.com"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 initial sync call, got %d", calls.Load())
	}

	// Case 1: background sync IS in flight (call #2, started before user solved CAPTCHA).
	bgDone := make(chan struct{})
	go func() {
		defer close(bgDone)
		space.sync(ctx, acct.AccountID, "")
	}()
	<-inFlightStarted

	// User solves CAPTCHA and taps RecheckAccount while call #2 is still running.
	failing.Store(false)
	recheckDone := make(chan error, 1)
	go func() {
		recheckDone <- space.RecheckAccount(ctx, acct.AccountID)
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseInFlight)
	<-bgDone
	if err := <-recheckDone; err != nil {
		t.Fatalf("RecheckAccount after joining in-flight sync: %v", err)
	}
	// Call #2 (joined failing bg sync) + Call #3 (1 fresh high-priority sync that succeeded) => 3 total.
	if calls.Load() != 3 {
		t.Fatalf("expected 3 total sync calls (init + joined bg + 1 fresh), got %d", calls.Load())
	}
	got, err := space.Account(ctx, acct.AccountID)
	if err != nil || got.LastError != "" || got.Status != protocol.AccountActive {
		t.Fatalf("after RecheckAccount recovery: %+v, %v", got, err)
	}

	// Case 2: idle failing account -> RecheckAccount runs ONLY 1 fresh sync (not 2!).
	failing.Store(true)
	before := calls.Load()
	if err := space.RecheckAccount(ctx, acct.AccountID); err != nil {
		t.Fatalf("idle RecheckAccount: %v", err)
	}
	if calls.Load()-before != 1 {
		t.Fatalf("idle RecheckAccount ran %d syncs, want 1", calls.Load()-before)
	}
}

// Regression test for priority inversion: while a2's background sync is sleeping its cross-account stagger gap in
// acquireBGSync, an interactive RecheckAccount on a2 must NOT get trapped joining the sleeping background sync; it
// must run immediately and finish well before the stagger expires.
func TestBrowserGateNoPriorityInversionDuringStagger(t *testing.T) {
	const stagger = 400 * time.Millisecond
	fb := newFakeBrowserAdapter("gemini_tasks")
	club := New(Options{
		Registry:              provider.NewRegistry(fb),
		FollowUps:             []time.Duration{},
		BrowserSyncStagger:    stagger,
		AsyncInitialSyncDelay: time.Hour,
	})
	defer club.Close()
	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a1, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: browserCred("mac-mini", "a1@example.com"), AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: browserCred("mac-mini", "a2@example.com"), AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}

	// Sync a1 in background so lastAccount=a1, lastEnd=now -> a2 background sync must sleep ~400ms stagger.
	space.sync(ctx, a1.AccountID, "")
	bg2Done := make(chan struct{})
	go func() {
		defer close(bg2Done)
		space.sync(ctx, a2.AccountID, "")
	}()
	time.Sleep(25 * time.Millisecond) // a2 is now sleeping inside acquireBGSync stagger

	start := time.Now()
	if err := space.RecheckAccount(ctx, a2.AccountID); err != nil {
		t.Fatalf("RecheckAccount on a2 while bg staggered: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed >= stagger/2 {
		t.Fatalf("RecheckAccount on a2 waited %v (trapped behind background stagger %v)", elapsed, stagger)
	}
	<-bg2Done
}

// Regression test on real SQLite: timing out while waiting in joinCtx on a browser account still classifies as
// CodeBrowserBusy (never fails SQLite lookup with the expired caller ctx), and background CodeBrowserBusy preserves
// an existing actionable AccountError (HUMAN_CHECK) instead of hiding Live Screen recovery guidance.
func TestSQLiteJoinTimeoutBrowserBusyAndBackgroundPreservesHumanCheck(t *testing.T) {
	fb := newFakeBrowserAdapter("gemini_tasks")
	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var blockOnce sync.Once
	var mode atomic.Int32 // 0=ok, 1=block+human, 2=busy

	fb.listSessionsFn = func(ctx context.Context, cred string) ([]provider.RemoteSession, error) {
		switch mode.Load() {
		case 1:
			blockOnce.Do(func() {
				close(inFlightStarted)
				<-releaseInFlight
			})
			return nil, &provider.Error{Code: provider.CodeHumanCheck}
		case 2:
			return nil, &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
		default:
			return []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}, nil
		}
	}

	dbPath := filepath.Join(t.TempDir(), "club.db")
	club := New(Options{
		Registry:           provider.NewRegistry(fb),
		FollowUps:          []time.Duration{},
		BrowserSyncStagger: -1,
		OpenSpace: func(string) (store.Store, vault.Vault, error) {
			st, err := store.OpenSQLite(dbPath)
			if err != nil {
				return nil, nil, err
			}
			return st, vault.NewMemory(), nil
		},
	})
	defer club.Close()

	ctx := context.Background()
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{
		Provider:   "gemini_tasks",
		Credential: browserCred("mac-mini", "sql@example.com"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start an in-flight background sync that blocks inside ListSessions.
	mode.Store(1)
	bgDone := make(chan struct{})
	go func() {
		defer close(bgDone)
		space.sync(ctx, acct.AccountID, "")
	}()
	<-inFlightStarted

	// Interactive RecheckAccount times out waiting on joinCtx; SQLite-backed classification must still yield CodeBrowserBusy.
	shortCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	err = space.RecheckAccount(shortCtx, acct.AccountID)
	cancel()
	if protocol.ReasonOf(err) != provider.CodeBrowserBusy {
		close(releaseInFlight)
		<-bgDone
		t.Fatalf("SQLite joinCtx timeout err = %v (reason=%q), want %q", err, protocol.ReasonOf(err), provider.CodeBrowserBusy)
	}

	// Release background sync -> account enters AccountError / HUMAN_CHECK.
	close(releaseInFlight)
	<-bgDone
	got, err := space.Account(ctx, acct.AccountID)
	if err != nil || got.Status != protocol.AccountError || got.LastError != provider.CodeHumanCheck {
		t.Fatalf("expected AccountError/HUMAN_CHECK, got %+v (%v)", got, err)
	}

	// Subsequent background sync hitting CodeBrowserBusy must preserve HUMAN_CHECK so Live Screen guidance stays visible.
	mode.Store(2)
	space.sync(ctx, acct.AccountID, "")
	got, err = space.Account(ctx, acct.AccountID)
	if err != nil || got.Status != protocol.AccountError || got.LastError != provider.CodeHumanCheck {
		t.Fatalf("background BROWSER_BUSY overwrote HUMAN_CHECK: %+v (%v)", got, err)
	}
}

func TestGeminiMaxSavingsSameAccountGapDoesNotBlockForeground(t *testing.T) {
	ctx := context.Background()
	g := newBrowserGates(time.Hour, time.Now)
	release, err := g.acquireOp(ctx, "mac", "gem", false)
	if err != nil {
		t.Fatal(err)
	}
	release()
	g.mu.Lock()
	m := g.machineLocked("mac")
	if g.staggerRemainingLocked(m, "gem", false) != 0 || g.staggerRemainingLocked(m, "gem", true) <= 0 {
		g.mu.Unlock()
		t.Fatal("same-account gap must affect only extreme mode")
	}
	g.mu.Unlock()
	done := make(chan error, 1)
	bg, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		release, err := g.acquireBGSync(bg, "mac", "gem", true)
		if release != nil {
			release()
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("same-account background reopened without a gap: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	fg, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	release, err = g.acquireOp(fg, "mac", "gem", true)
	if err != nil {
		t.Fatalf("foreground blocked behind background reopen budget: %v", err)
	}
	release()
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("background cleanup: %v", err)
	}
}
