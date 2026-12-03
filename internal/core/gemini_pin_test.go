package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// pinning is a scripted provider that pins a credential to a "gemini:" account the way the browser adapter does.
type pinning struct {
	*scripted
	pins int
}

func (p *pinning) PinCredential(cred, ext string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.HasSuffix(cred, "|pinned") || !strings.HasPrefix(ext, "gemini:") {
		return cred, false
	}
	p.pins++
	return cred + "|pinned", true
}

// flakyVault is a memory vault whose Put can be made to fail.
type flakyVault struct {
	vault.Vault
	mu      sync.Mutex
	failPut bool
}

func (v *flakyVault) Put(ctx context.Context, id, cred string) error {
	v.mu.Lock()
	fail := v.failPut
	v.mu.Unlock()
	if fail {
		return errors.New("vault is read-only")
	}
	return v.Vault.Put(ctx, id, cred)
}

func (v *flakyVault) CompareAndPut(ctx context.Context, id, old, cred string) (bool, error) {
	v.mu.Lock()
	fail := v.failPut
	v.mu.Unlock()
	if fail {
		return false, errors.New("vault is read-only")
	}
	return v.Vault.CompareAndPut(ctx, id, old, cred)
}

func newPinEnv(t *testing.T, ext string) (*Space, *pinning, *flakyVault) {
	t.Helper()
	p := &pinning{scripted: newScripted("gemini_tasks")}
	p.ext = ext
	p.sessions = sessionsOf(1, 0)
	v := &flakyVault{Vault: vault.NewMemory()}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(p), FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return store.NewMemory(), v, nil }})
	t.Cleanup(club.Close)
	space, err := club.Space(context.Background(), DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	return space, p, v
}

func TestSyncPinsTheCredentialToItsAccount(t *testing.T) {
	ctx := context.Background()
	space, p, _ := newPinEnv(t, "gemini:a@x.com")
	var used []string
	p.listErr = func(cred string) error { used = append(used, cred); return nil }
	a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p.name, Credential: "fixture-credential-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := space.vault.Get(ctx, a.AccountID); c != "fixture-credential-1|pinned" {
		t.Fatalf("vault holds %q", c)
	}
	if len(used) == 0 || used[len(used)-1] != "fixture-credential-1|pinned" {
		t.Fatalf("ListSessions got %v", used)
	}
	// Idempotent: a later sync pins nothing more.
	_ = space.SyncAccount(ctx, a.AccountID)
	if p.pins != 1 {
		t.Fatalf("pinned %d times", p.pins)
	}
}

func TestSyncLeavesAnAccountItCannotPinAlone(t *testing.T) {
	ctx := context.Background()
	space, p, _ := newPinEnv(t, "remote-1")
	a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p.name, Credential: "fixture-credential-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := space.vault.Get(ctx, a.AccountID); c != "fixture-credential-1" || p.pins != 0 {
		t.Fatalf("vault holds %q after %d pins", c, p.pins)
	}
}

func TestSyncGoesOnWhenThePinCannotBeStored(t *testing.T) {
	ctx := context.Background()
	space, p, v := newPinEnv(t, "gemini:a@x.com")
	a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p.name, Credential: "fixture-credential-1"})
	if err != nil {
		t.Fatal(err)
	}
	// The pairing's own sync may already have pinned it; start again from the unpinned credential.
	if err := v.Vault.Put(ctx, a.AccountID, "fixture-credential-1"); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	v.failPut = true
	v.mu.Unlock()
	var used []string
	p.listErr = func(cred string) error { used = append(used, cred); return nil }
	if err := space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	if strings.Join(used, ",") != "fixture-credential-1" {
		t.Fatalf("ListSessions got %v", used)
	}
	if c, _, _ := space.vault.Get(ctx, a.AccountID); c != "fixture-credential-1" {
		t.Fatalf("vault holds %q", c)
	}
	if got, _ := space.Account(ctx, a.AccountID); got.Status != protocol.AccountActive || got.LastError != "" {
		t.Fatalf("%+v", got)
	}
}

// A manual sync's re-verify that answers for another remote account than the one paired puts the account in
// error as an account mismatch.
func TestSyncReVerifyDetectsAccountDrift(t *testing.T) {
	e := newEnv(t, "groq")
	e.p.history = true
	e.p.ext = "remote-1"
	e.p.sessions = []provider.RemoteSession{{ExternalID: "chat", CanSend: true}}
	ctx := context.Background()
	a := e.pair(t, "fixture-credential-1")
	key := SessionKey("groq", a.AccountID, "chat")
	e.p.send = func(string, provider.Outgoing) (provider.SendResult, error) {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: 429, RetryAfter: 30 * time.Second}
	}
	_, _ = e.space.Send(ctx, protocol.SendParams{SessionKey: key, ClientID: uuid(1), Text: "x"})
	if !e.space.hasActiveQuotaBlock(a.AccountID) {
		t.Fatal("no quota block to re-verify")
	}
	e.p.mu.Lock()
	e.p.ext = "remote-2"
	e.p.mu.Unlock()
	_ = e.space.SyncAccount(ctx, a.AccountID)
	got, _ := e.space.Account(ctx, a.AccountID)
	if got.Status != protocol.AccountError || got.LastError != protocol.ReasonAccountMismatch {
		t.Fatalf("%+v", got)
	}
}

// replacingPinner pins like pinning but, while pinning, has the account's credential replaced in the vault (a new
// sign-in or re-pairing landing between the sync's read and its write).
type replacingPinner struct {
	*pinning
	replace func()
}

func (p *replacingPinner) PinCredential(cred, ext string) (string, bool) {
	if p.replace != nil && !strings.HasSuffix(cred, "|pinned") {
		p.replace()
	}
	return p.pinning.PinCredential(cred, ext)
}

// A credential replaced while the sync was pinning the one it had read is never overwritten with the old one.
func TestSyncPinNeverOverwritesAReplacedCredential(t *testing.T) {
	ctx := context.Background()
	p := &pinning{scripted: newScripted("gemini_tasks")}
	p.ext = "gemini:a@x.com"
	p.sessions = sessionsOf(1, 0)
	rp := &replacingPinner{pinning: p}
	v := &flakyVault{Vault: vault.NewMemory()}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(rp), FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return store.NewMemory(), v, nil }})
	t.Cleanup(club.Close)
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p.name, Credential: "fixture-credential-1"})
	if err != nil {
		t.Fatal(err)
	}
	// Start again from the unpinned credential, then have it replaced while the next sync pins it.
	if err := v.Vault.Put(ctx, a.AccountID, "fixture-credential-1"); err != nil {
		t.Fatal(err)
	}
	rp.replace = func() { _ = v.Vault.Put(ctx, a.AccountID, "fixture-credential-2") }
	_ = space.SyncAccount(ctx, a.AccountID)
	if c, _, _ := v.Vault.Get(ctx, a.AccountID); c != "fixture-credential-2" {
		t.Fatalf("vault holds %q, want the replacement kept", c)
	}
	// The next sync pins the replacement itself.
	rp.replace = nil
	_ = space.SyncAccount(ctx, a.AccountID)
	if c, _, _ := v.Vault.Get(ctx, a.AccountID); c != "fixture-credential-2|pinned" {
		t.Fatalf("vault holds %q", c)
	}
}

// A sync whose account was paused while it pinned the credential stores nothing.
func TestSyncPinSkipsAnAccountPausedMeanwhile(t *testing.T) {
	ctx := context.Background()
	p := &pinning{scripted: newScripted("gemini_tasks")}
	p.ext = "gemini:a@x.com"
	p.sessions = sessionsOf(1, 0)
	rp := &replacingPinner{pinning: p}
	v := &flakyVault{Vault: vault.NewMemory()}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(rp), FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return store.NewMemory(), v, nil }})
	t.Cleanup(club.Close)
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p.name, Credential: "fixture-credential-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Vault.Put(ctx, a.AccountID, "fixture-credential-1"); err != nil {
		t.Fatal(err)
	}
	paused := protocol.AccountPaused
	rp.replace = func() {
		_ = space.store.UpdateAccount(ctx, a.AccountID, store.AccountPatch{Status: &paused}, space.now())
	}
	_ = space.SyncAccount(ctx, a.AccountID)
	if c, _, _ := v.Vault.Get(ctx, a.AccountID); c != "fixture-credential-1" {
		t.Fatalf("vault holds %q", c)
	}
}

// casOnlyVault is a memory vault that fails any plain Put, so a pin that is not a compare-and-put shows up.
type casOnlyVault struct {
	vault.Vault
	mu    sync.Mutex
	armed bool
}

func (v *casOnlyVault) Put(ctx context.Context, id, cred string) error {
	v.mu.Lock()
	armed := v.armed
	v.mu.Unlock()
	if armed {
		return errors.New("plain Put while pinning")
	}
	return v.Vault.Put(ctx, id, cred)
}

// The pin is stored by the vault's compare-and-put alone (one atomic step against other credential writers), and
// a credential deleted while the sync pinned it (its account removed) is never recreated.
func TestSyncPinIsACompareAndPutThatNeverRecreatesADeletedCredential(t *testing.T) {
	ctx := context.Background()
	p := &pinning{scripted: newScripted("gemini_tasks")}
	p.ext = "gemini:a@x.com"
	p.sessions = sessionsOf(1, 0)
	rp := &replacingPinner{pinning: p}
	v := &casOnlyVault{Vault: vault.NewMemory()}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(rp), FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return store.NewMemory(), v, nil }})
	t.Cleanup(club.Close)
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p.name, Credential: "fixture-credential-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Vault.Put(ctx, a.AccountID, "fixture-credential-1"); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	v.armed = true
	v.mu.Unlock()
	// Pinned through the compare-and-put while nothing else wrote.
	_ = space.SyncAccount(ctx, a.AccountID)
	if c, _, _ := v.Vault.Get(ctx, a.AccountID); c != "fixture-credential-1|pinned" {
		t.Fatalf("vault holds %q", c)
	}
	// Deleted while pinning: stays deleted.
	if err := v.Vault.Put(ctx, a.AccountID, "fixture-credential-1"); err != nil {
		t.Fatal(err)
	}
	rp.replace = func() { _ = v.Vault.Delete(ctx, a.AccountID) }
	_ = space.SyncAccount(ctx, a.AccountID)
	if c, found, _ := v.Vault.Get(ctx, a.AccountID); found {
		t.Fatalf("a deleted credential was recreated as %q", c)
	}
}
