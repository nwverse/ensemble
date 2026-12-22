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

type museSyncDriver struct {
	mu      sync.Mutex
	listRes map[string]any
	msgRes  map[string]any
}

func (d *museSyncDriver) Name() string { return "ego" }
func (d *museSyncDriver) Machines(context.Context) ([]browser.Machine, error) {
	return nil, nil
}
func (d *museSyncDriver) Run(_ context.Context, req browser.RunRequest) (browser.RunResult, error) {
	d.mu.Lock()
	listRes := d.listRes
	msgRes := d.msgRes
	d.mu.Unlock()
	var val any
	switch {
	case strings.Contains(req.Script, "tabClosed: true"):
		val = map[string]any{"tabClosed": true}
	case strings.Contains(req.Script, "signedIn, title"):
		val = map[string]any{"signedIn": true, "title": "Muse"}
	case strings.Contains(req.Script, "threads.push"):
		val = listRes
	case strings.Contains(req.Script, "__museMessages(ARGS.limit)"):
		val = msgRes
	case strings.Contains(req.Script, "window.__pacOrigFetch"):
		val = map[string]any{"unavailable": true}
	default:
		val = map[string]any{"error": "unexpected script"}
	}
	b, _ := json.Marshal(map[string]any{"value": val})
	return browser.RunResult{Backend: "ego", Output: string(b)}, nil
}

// TestMuseTransientNotReadyKeepsAccountActive verifies that when Muse hits a transient "not ready" page
// (slow SPA hydration, blank page, or temporary 5xx) during ListSessions or ListMessages, core sync records
// UPSTREAM_ERROR without downgrading the account from active to error (and recovers on the next poll), whereas
// a genuine signed-out ("auth") or human-check page still transitions the account to error.
func TestMuseTransientNotReadyKeepsAccountActive(t *testing.T) {
	ctx := context.Background()
	drv := &museSyncDriver{
		listRes: map[string]any{"threads": []any{}},
		msgRes:  map[string]any{"messages": []map[string]any{{"id": "m1", "role": "assistant", "text": "hello"}}},
	}
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	club := New(Options{
		BrowserSyncStagger: -1, // Exercise sequential failures without sleeping between polls.
		Version:            "test",
		Registry:           provider.NewRegistry(browser.New(browser.SiteMuse, drv)),
		Now:                clk.Now,
	})
	t.Cleanup(club.Close)

	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	cred := browser.EncodeCredential(browser.Credential{MachineID: "mac-1", Backend: "ego"})
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "muse", Credential: cred})
	if err != nil {
		t.Fatalf("AddAccount: %v", err)
	}
	if acct.Status != protocol.AccountActive {
		t.Fatalf("initial status = %q, want active", acct.Status)
	}

	// 1. Transient "not ready" on ListSessions keeps AccountActive and records UPSTREAM_ERROR.
	drv.mu.Lock()
	drv.listRes = map[string]any{"error": "not ready"}
	drv.mu.Unlock()
	if err := space.SyncAccount(ctx, acct.AccountID); err != nil {
		t.Fatalf("SyncAccount: %v", err)
	}
	got, err := space.Account(ctx, acct.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != protocol.AccountActive || got.LastError != provider.CodeUpstreamError {
		t.Fatalf("after ListSessions not ready: status=%q lastError=%q, want active / UPSTREAM_ERROR", got.Status, got.LastError)
	}

	// 2. Transient "not ready" on ListMessages also keeps AccountActive and records UPSTREAM_ERROR.
	drv.mu.Lock()
	drv.listRes = map[string]any{"threads": []any{}}
	drv.msgRes = map[string]any{"error": "not ready"}
	drv.mu.Unlock()
	if err := space.SyncAccount(ctx, acct.AccountID); err != nil {
		t.Fatalf("SyncAccount: %v", err)
	}
	got, err = space.Account(ctx, acct.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != protocol.AccountActive || got.LastError != provider.CodeUpstreamError {
		t.Fatalf("after ListMessages not ready: status=%q lastError=%q, want active / UPSTREAM_ERROR", got.Status, got.LastError)
	}

	// 3. Because status stayed active, SyncAll recovers after the transient retry interval (no 15-minute AccountError backoff).
	drv.mu.Lock()
	drv.msgRes = map[string]any{"messages": []map[string]any{{"id": "m1", "role": "assistant", "text": "hello"}}}
	drv.mu.Unlock()
	clk.advance(21 * time.Second)
	space.SyncAll(ctx)
	got, err = space.Account(ctx, acct.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != protocol.AccountActive || got.LastError != "" {
		t.Fatalf("after recovery SyncAll: status=%q lastError=%q, want active / empty", got.Status, got.LastError)
	}

	// 4. Genuine signed-out ("auth") still transitions the account to error.
	drv.mu.Lock()
	drv.listRes = map[string]any{"error": "auth"}
	drv.mu.Unlock()
	if err := space.SyncAccount(ctx, acct.AccountID); err != nil {
		t.Fatalf("SyncAccount auth: %v", err)
	}
	got, err = space.Account(ctx, acct.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != protocol.AccountError || got.LastError != provider.CodeAuthFailed {
		t.Fatalf("after real auth failure: status=%q lastError=%q, want error / AUTH_FAILED", got.Status, got.LastError)
	}
}
