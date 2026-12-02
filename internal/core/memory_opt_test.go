package core

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
)

type multiAcctBrowserDriver struct {
	mu          sync.Mutex
	closedSlots []string
}

func (d *multiAcctBrowserDriver) Name() string { return "persona-hub" }
func (d *multiAcctBrowserDriver) Machines(context.Context) ([]browser.Machine, error) {
	return []browser.Machine{{MachineID: "mac-1", Name: "Linux Host", Backend: "ego", Online: true, Ready: true}}, nil
}
func (d *multiAcctBrowserDriver) Run(_ context.Context, req browser.RunRequest) (browser.RunResult, error) {
	if strings.Contains(req.Script, "tabClosed: true") {
		d.mu.Lock()
		d.closedSlots = append(d.closedSlots, req.Slot)
		d.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"value": map[string]any{"tabClosed": true}})
		return browser.RunResult{Backend: "ego", Output: string(b)}, nil
	}
	email := "u0@example.com"
	for _, cand := range []string{"u0@example.com", "u1@example.com", "u2@example.com", "u3@example.com"} {
		if strings.Contains(req.Script, cand) {
			email = cand
			break
		}
	}
	var val any
	switch {
	case strings.Contains(req.Script, "return { email"):
		val = map[string]any{"email": email, "name": email, "tasks": 0, "authUser": 0}
	case strings.Contains(req.Script, "chats: await __tasks"):
		val = map[string]any{"main": "m1", "chats": []any{}, "tasks": []any{}}
	case strings.Contains(req.Script, "hNvQHb"):
		val = map[string]any{"messages": []map[string]any{{"id": "t1:u", "at": 1760000000000, "owner": true, "text": "hello"}}}
	default:
		val = map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"value": val})
	return browser.RunResult{Backend: "ego", Output: string(b)}, nil
}

func TestSyncAllCapsResidentBrowserTabsAndReapsIdle(t *testing.T) {
	ctx := context.Background()
	drv := &multiAcctBrowserDriver{}
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	gem := browser.New(browser.SiteGeminiTasks, drv)
	gem.SetClock(clk.Now)
	gem.SetTabRecycle(browser.TabRecycle{Runs: 60, Age: 15 * time.Minute, Idle: 90 * time.Second, MaxResident: 2})

	club := New(Options{
		Version:            "test",
		Registry:           provider.NewRegistry(gem),
		Now:                clk.Now,
		BrowserSyncStagger: -1,
	})
	t.Cleanup(club.Close)

	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	var acctIDs []string
	for i, email := range []string{"u0@example.com", "u1@example.com", "u2@example.com", "u3@example.com"} {
		idx := i
		cred := browser.EncodeCredential(browser.Credential{
			MachineID: "mac-1", Backend: "ego", AccountEmail: email, AuthUser: &idx,
		})
		acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: cred})
		if err != nil {
			t.Fatalf("AddAccount(%s): %v", email, err)
		}
		acctIDs = append(acctIDs, acct.AccountID)
	}

	// SyncAll across 4 accounts must evict older warm tabs so at most MaxResident=2 remain open.
	space.SyncAll(ctx)
	if open := gem.IdleTabs(clk.Now()); len(open) != 2 {
		t.Fatalf("open resident tabs after 4-account SyncAll = %d, want <= 2", len(open))
	}

	// Advancing past Idle (90s) and running ReapIdleBrowserTabs closes all remaining idle tabs.
	clk.mu.Lock()
	clk.t = clk.t.Add(2 * time.Minute)
	clk.mu.Unlock()
	closed := space.ReapIdleBrowserTabs(ctx)
	if closed != 2 {
		t.Fatalf("expected idle tabs to be reaped after 2m")
	}
	if open := gem.IdleTabs(clk.Now()); len(open) != 0 {
		t.Fatalf("open resident tabs after idle reap = %d, want 0", len(open))
	}

	// Removing an account cleans up Space per-session watermarks.
	if err := space.RemoveAccount(ctx, protocol.RemoveAccountParams{AccountID: acctIDs[0], DeleteData: true}); err != nil {
		t.Fatalf("RemoveAccount: %v", err)
	}
	space.mu.Lock()
	for k := range space.fetchedAt {
		if strings.HasPrefix(k, acctIDs[0]+":") {
			space.mu.Unlock()
			t.Fatalf("RemoveAccount leaked fetchedAt entry %q", k)
		}
	}
	space.mu.Unlock()
}
