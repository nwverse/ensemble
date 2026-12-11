package browser

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTabIdleSettings(t *testing.T) {
	if DefaultTabRecycle.Idle != 30*time.Second || DefaultTabRecycle.MaxResident != 1 || DefaultTabRecycle.CloseAfterRead {
		t.Fatalf("DefaultTabRecycle = %+v, want 30s idle, 1 resident", DefaultTabRecycle)
	}
	for in, want := range map[string]time.Duration{"": DefaultTabIdle, "0s": 0, "30s": 30 * time.Second, "90s": LegacyTabIdle} {
		got, err := ParseTabIdle(in)
		if err != nil || got != want {
			t.Errorf("ParseTabIdle(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"-1s", "soon"} {
		if _, err := ParseTabIdle(bad); err == nil {
			t.Errorf("ParseTabIdle(%q) accepted", bad)
		}
	}
	if p := DefaultTabRecycle.WithIdle(0); !p.CloseAfterRead || p.Idle != 0 {
		t.Fatalf("WithIdle(0) = %+v, want close after read", p)
	}
	if p := DefaultTabRecycle.WithIdle(0).WithIdle(90 * time.Second); p.CloseAfterRead || p.Idle != 90*time.Second {
		t.Fatalf("WithIdle(90s) = %+v", p)
	}
	if p := DefaultTabRecycle.WithIdle(-1); p != DefaultTabRecycle {
		t.Fatalf("WithIdle(-1) changed the policy: %+v", p)
	}

	t.Setenv(EnvTabIdle, "0s")
	t.Setenv(EnvTabMaxResident, "0")
	if p := tabRecycleFromEnv(); !p.CloseAfterRead || p.MaxResident != 0 {
		t.Fatalf("env 0s/0 = %+v", p)
	}
	if d, ok := TabIdleFromEnv(); !ok || d != 0 {
		t.Fatalf("TabIdleFromEnv = %v %v", d, ok)
	}
	t.Setenv(EnvTabIdle, "90s")
	if p := tabRecycleFromEnv(); p.CloseAfterRead || p.Idle != 90*time.Second {
		t.Fatalf("env 90s = %+v", p)
	}
	t.Setenv(EnvTabIdle, "bogus")
	if p := tabRecycleFromEnv(); p.Idle != DefaultTabIdle {
		t.Fatalf("invalid env changed idle: %+v", p)
	}
}

// zeroResidentDriver answers Gemini Tasks reads; busy makes the page say an answer is still being written.
type zeroResidentDriver struct {
	mu     sync.Mutex
	busy   bool
	closes atomic.Int64 // closes by the idle reaper (closeIdleTabScript)
	recyc  atomic.Int64 // reads that closed their tab themselves (recycleScript)
	t      *testing.T
}

func (d *zeroResidentDriver) Name() string { return "persona-hub" }
func (d *zeroResidentDriver) Machines(context.Context) ([]Machine, error) {
	return []Machine{{MachineID: "mac-1", Backend: "ego", Online: true, Ready: true}}, nil
}
func (d *zeroResidentDriver) Run(_ context.Context, req RunRequest) (RunResult, error) {
	if strings.Contains(req.Script, "tabClosed: true") {
		d.closes.Add(1)
		return hubOutput(d.t, map[string]any{"tabClosed": true}), nil
	}
	if strings.Contains(req.Script, "bringToFront") {
		return hubOutput(d.t, map[string]any{"opened": true}), nil
	}
	d.mu.Lock()
	busy := d.busy
	d.mu.Unlock()
	v := map[string]any{"email": "alpha@example.com", "name": "Alpha", "tasks": 1, "authUser": 0, "busy": busy}
	// recycleScript closes the tab after a healthy, non-busy answer: emulate its in-page check.
	if strings.Contains(req.Script, "__v.tabRecycled = true") && !busy {
		d.recyc.Add(1)
		v["tabRecycled"] = true
	}
	return hubOutput(d.t, v), nil
}

func (d *zeroResidentDriver) setBusy(b bool) {
	d.mu.Lock()
	d.busy = b
	d.mu.Unlock()
}

// 0s idle (CloseAfterRead): a healthy read closes its tab at once; a busy answer and a Live Screen tab stay open.
func TestCloseAfterReadProtectsBusyAndUserOpen(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	drv := &zeroResidentDriver{t: t}
	a := New(SiteGeminiTasks, drv)
	a.SetTabRecycle(DefaultTabRecycle)
	a.SetTabIdle(0)
	a.tabs.now = func() time.Time { return now }
	idx := 0
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "alpha@example.com", AuthUser: &idx})

	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatal(err)
	}
	if drv.recyc.Load() != 1 || len(a.IdleTabs(now)) != 0 {
		t.Fatalf("a healthy read left its tab open: recycled=%d open=%v", drv.recyc.Load(), a.IdleTabs(now))
	}

	// Busy: the page is still writing an answer, so the read keeps the tab, and the reaper does not see it.
	drv.setBusy(true)
	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatal(err)
	}
	if drv.recyc.Load() != 1 {
		t.Fatal("closed the tab under a busy answer")
	}
	now = now.Add(time.Hour)
	if got := a.IdleTabs(now); len(got) != 0 {
		t.Fatalf("busy tab offered for idle close: %+v", got)
	}
	// While busy, the next read does not even ask the page to close.
	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatal(err)
	}
	if drv.recyc.Load() != 1 {
		t.Fatal("a read after a busy answer closed the tab")
	}

	// The answer finished: the tab is due at once (0s) and the reaper may close it.
	drv.setBusy(false)
	a.tabs.mu.Lock()
	for _, u := range a.tabs.use {
		u.busy = false
	}
	a.tabs.mu.Unlock()
	got := a.IdleTabs(now)
	if len(got) != 1 || now.Before(got[0].IdleExpiry) {
		t.Fatalf("finished tab IdleTabs = %+v, want 1 due now", got)
	}
	if !a.CloseIdleTab(ctx, got[0].Key) {
		t.Fatal("CloseIdleTab failed")
	}

	// Live Screen: the owner opened the tab; neither the reaper nor CloseAfterRead touches it.
	if err := a.OpenForUser(ctx, cred); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if got := a.IdleTabs(now); len(got) != 0 {
		t.Fatalf("Live Screen tab offered for idle close: %+v", got)
	}
	a.tabs.mu.Lock()
	var key string
	for k, u := range a.tabs.use {
		if u.userOpen {
			key = k
		}
	}
	a.tabs.mu.Unlock()
	if key == "" {
		t.Fatal("OpenForUser did not mark the tab")
	}
	l, err := a.tabs.begin(ctx, key, true)
	if err != nil {
		t.Fatal(err)
	}
	if l.recycle {
		t.Fatal("a read in a Live Screen tab would close it")
	}
	a.tabs.endUntouched(l)
	if a.CloseIdleTab(ctx, key) {
		t.Fatal("CloseIdleTab closed a Live Screen tab")
	}
}

// 30s idle: a busy or Live Screen tab is never due by idle on the next read either.
func TestIdleDueSkipsBusyAndUserOpen(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	tb := newTabs(DefaultTabRecycle)
	tb.now = func() time.Time { return now }
	u := &tabUse{open: true, lastUsed: now.Add(-time.Hour), since: now}
	tb.use["k"] = u
	if !tb.dueLocked(u, now) {
		t.Fatal("idle tab not due")
	}
	u.busy = true
	if tb.dueLocked(u, now) {
		t.Fatal("busy tab due by idle")
	}
	u.busy, u.userOpen = false, true
	if tb.dueLocked(u, now) {
		t.Fatal("Live Screen tab due by idle")
	}
	u.userOpen = false
	if tb.dueLocked(u, now.Add(-time.Hour+29*time.Second)) {
		t.Fatal("due before 30s")
	}
}

// Policy changes, reads, idle snapshots and closes race freely (go test -race).
func TestTabPolicyConcurrent(t *testing.T) {
	ctx := context.Background()
	drv := &zeroResidentDriver{t: t}
	a := New(SiteGeminiTasks, drv)
	idx := 0
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "alpha@example.com", AuthUser: &idx})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 20 {
				switch (i + j) % 4 {
				case 0:
					_, _ = a.Verify(ctx, cred)
				case 1:
					a.SetTabIdle(time.Duration(j%3) * 30 * time.Second)
				case 2:
					for _, rt := range a.IdleTabs(time.Now().Add(time.Hour)) {
						a.CloseIdleTab(ctx, rt.Key)
					}
				default:
					drv.setBusy(j%2 == 0)
					_ = a.TabRecycle()
				}
			}
		}()
	}
	wg.Wait()
}
