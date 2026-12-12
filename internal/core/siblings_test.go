package core

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// withSiblings is a scripted provider whose login is also other providers' entries, as a ChatGPT Dots account is
// ChatGPT Work and chat too.
type withSiblings struct {
	*scripted
	siblings []string
}

func (p *withSiblings) Siblings() []string { return p.siblings }

func newSiblingEnv(t *testing.T) (*Space, vault.Vault) {
	t.Helper()
	dots := &withSiblings{scripted: newScripted("dots"), siblings: []string{"chatgpt_work", "chatgpt_chat", "not_registered"}}
	dots.ext = "dots:user-X:acc-1"
	dots.sessions = sessionsOf(1, 0)
	v := vault.NewMemory()
	club := New(Options{Version: "test", Registry: provider.NewRegistry(dots, newScripted("chatgpt_work"), newScripted("chatgpt_chat")),
		FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return store.NewMemory(), v, nil }})
	t.Cleanup(club.Close)
	space, err := club.Space(context.Background(), DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	return space, v
}

func accountsOf(t *testing.T, s *Space, provider string) []store.Account {
	t.Helper()
	all, err := s.store.ListAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Account
	for _, a := range all {
		if a.Provider == provider {
			out = append(out, a)
		}
	}
	return out
}

func TestADotsAccountBringsItsWorkAndChatEntriesOnce(t *testing.T) {
	ctx := context.Background()
	space, v := newSiblingEnv(t)
	// Paired before (its first sync is later): the entries come with the control the owner has given it since.
	dots, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "dots", Credential: `{"machine_id":"mac-1"}`, AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: dots.AccountID, AssistantControl: ptr("auto")}); err != nil {
		t.Fatal(err)
	}
	if err := space.SyncAccount(ctx, dots.AccountID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ provider, ext, name string }{
		{"chatgpt_work", "chatgpt_work:user-X:acc-1", "ChatGPT Work · Scripted"},
		{"chatgpt_chat", "chatgpt_chat:user-X:acc-1", "ChatGPT Chat · Scripted"},
	} {
		got := accountsOf(t, space, c.provider)
		if len(got) != 1 {
			t.Fatalf("%s: %d accounts", c.provider, len(got))
		}
		a := got[0]
		if a.ExternalAccountID != c.ext || a.DisplayName != c.name || a.AssistantControl != "auto" || a.Status != protocol.AccountActive {
			t.Fatalf("%s: %+v", c.provider, a)
		}
		if cred, ok, _ := v.Get(ctx, a.AccountID); !ok || cred != `{"machine_id":"mac-1"}` {
			t.Fatalf("%s: credential %q", c.provider, cred)
		}
	}
	if n := len(accountsOf(t, space, "not_registered")); n != 0 {
		t.Fatalf("an unregistered sibling was added: %d", n)
	}
	// A later sync adds nothing more.
	_ = space.SyncAccount(ctx, dots.AccountID)
	if len(accountsOf(t, space, "chatgpt_work")) != 1 || len(accountsOf(t, space, "chatgpt_chat")) != 1 {
		t.Fatal("siblings added twice")
	}
	// One the owner removes stays removed.
	work := accountsOf(t, space, "chatgpt_work")[0]
	if err := space.RemoveAccount(ctx, protocol.RemoveAccountParams{AccountID: work.AccountID}); err != nil {
		t.Fatal(err)
	}
	_ = space.SyncAccount(ctx, dots.AccountID)
	if n := len(accountsOf(t, space, "chatgpt_work")); n != 0 {
		t.Fatalf("a removed sibling came back: %d", n)
	}
	if n := len(accountsOf(t, space, "chatgpt_chat")); n != 1 {
		t.Fatalf("chat entry: %d", n)
	}
}

func TestSiblingsAreNotAddedForAFailingAccount(t *testing.T) {
	ctx := context.Background()
	space, _ := newSiblingEnv(t)
	dots, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "dots", Credential: `{"machine_id":"mac-1"}`, AsyncSync: true})
	if err != nil {
		t.Fatal(err)
	}
	ad, _ := space.club.opts.Registry.Get("dots")
	ad.(*withSiblings).listErr = func(string) error { return &provider.Error{Code: provider.CodeAuthFailed} }
	_ = space.SyncAccount(ctx, dots.AccountID)
	if n := len(accountsOf(t, space, "chatgpt_work")); n != 0 {
		t.Fatalf("siblings of a failing account: %d", n)
	}
}

func TestSiblingIDSwapsTheProviderPrefix(t *testing.T) {
	for _, c := range []struct{ provider, ext, want string }{
		{"dots", "dots:user-X:acc-1", "chatgpt_work:user-X:acc-1"},
		{"dots", "dots:user-X", "chatgpt_work:user-X"},
		{"dots", "other:user-X", ""},
		{"dots", "dots:", ""},
	} {
		if got := siblingID(store.Account{Provider: c.provider, ExternalAccountID: c.ext}, "chatgpt_work"); got != c.want {
			t.Errorf("siblingID(%q) = %q, want %q", c.ext, got, c.want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// A throttle on a read (ChatGPT's conversation list) is not the account's quota: the account is not shown exhausted and
// its sends go on. An account's own 429 still holds them back.
func TestAReadsOwnRateLimitDoesNotHoldSendsBack(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		err     error
		blocked bool
	}{
		{"read limit", &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: 429, Retryable: true, ReadLimit: true}, false},
		{"account limit", &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: 429, Retryable: true}, true},
	} {
		e := newEnv(t, "chatgpt_work")
		e.p.sessions = []provider.RemoteSession{{ExternalID: "c-1", CanSend: true}}
		a := e.pair(t, "fixture-credential-1")
		key := SessionKey("chatgpt_work", a.AccountID, "c-1")
		e.p.listErr = func(string) error { return tc.err }
		_ = e.space.SyncAccount(ctx, a.AccountID)
		got, _ := e.space.Account(ctx, a.AccountID)
		exhausted := got.Quota != nil && got.Quota.State == protocol.QuotaExhausted
		if exhausted != tc.blocked {
			t.Fatalf("%s: quota %+v", tc.name, got.Quota)
		}
		e.p.send = func(string, provider.Outgoing) (provider.SendResult, error) {
			return provider.SendResult{Status: provider.Sent}, nil
		}
		_, err := e.space.Send(ctx, protocol.SendParams{SessionKey: key, ClientID: uuid(1), Text: "回复 OK"})
		if blocked := protocol.ReasonOf(err) == protocol.ReasonQuotaExhausted; blocked != tc.blocked {
			t.Fatalf("%s: send %v", tc.name, err)
		}
	}
}

// One session's read throttled by the site (a read's limit) skips that session for the round: the others are read,
// and a round that only met such limits leaves the account without an error.
func TestAThrottledSessionReadSkipsThatSessionOnly(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "chatgpt_work")
	e.p.sessions = []provider.RemoteSession{{ExternalID: "c-1", CanSend: true, LastActivityMs: 1}, {ExternalID: "c-2", CanSend: true, LastActivityMs: 2}}
	e.p.messages["c-2"] = []provider.RemoteMessage{{ExternalID: "m1", Role: protocol.RoleAssistant, Blocks: []protocol.Block{{Type: "text", Text: "OK"}}}}
	limited := map[string]bool{"c-1": true}
	e.p.msgErr = func(ext string) error {
		if limited[ext] {
			return &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: 429, Retryable: true, ReadLimit: true}
		}
		return nil
	}
	a := e.pair(t, "fixture-credential-1")
	if err := e.space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	got, _ := e.space.Account(ctx, a.AccountID)
	if got.LastError != "" {
		t.Fatalf("one throttled session failed the account: %q", got.LastError)
	}
	if c, _ := e.space.store.Counts(ctx, a.AccountID); c.Messages != 1 {
		t.Fatalf("messages stored: %+v", c)
	}
	// Every due session throttled: still no account error.
	limited["c-2"] = true
	e.advance(time.Hour)
	_ = e.space.SyncAccount(ctx, a.AccountID)
	if got, _ := e.space.Account(ctx, a.AccountID); got.LastError != "" {
		t.Fatalf("throttled reads failed the account: %q", got.LastError)
	}
}

// A sync of an entry that reports no service unread (ChatGPT Work and Chat) leaves each session's platform unread
// unknown and Ensemble's own unread as the messages make it.
func TestAnEntryWithoutServiceUnreadKeepsItUnknown(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "chatgpt_chat")
	e.p.sessions = []provider.RemoteSession{{ExternalID: "c-1", CanSend: true, LastActivityMs: 1}}
	e.p.messages["c-1"] = []provider.RemoteMessage{{ExternalID: "m1", Role: protocol.RoleAssistant, Blocks: []protocol.Block{{Type: "text", Text: "OK"}}}}
	a := e.pair(t, "fixture-credential-1")
	if err := e.space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	s, ok, err := e.space.store.Session(ctx, SessionKey("chatgpt_chat", a.AccountID, "c-1"))
	if err != nil || !ok {
		t.Fatalf("session: %v %v", ok, err)
	}
	if s.PlatformUnreadKnown {
		t.Fatalf("platform unread known: %+v", s)
	}
}

// A login paired and synced before an upgrade gave it new sibling entries gets them as soon as the space opens, not at
// its next sync (a browser account is not polled by default); one that never synced, or failed its last sync, waits.
func TestSiblingsAreAddedForSyncedLoginsWhenTheSpaceOpens(t *testing.T) {
	ctx := context.Background()
	dots := &withSiblings{scripted: newScripted("dots"), siblings: []string{"chatgpt_work"}}
	st, v := store.NewMemory(), vault.NewMemory()
	for _, a := range []store.Account{
		{AccountID: "synced", Provider: "dots", ExternalAccountID: "dots:user-X:acc-1", Status: protocol.AccountActive,
			AssistantControl: "read", LastSyncedAt: 1000, CreatedAt: 1, UpdatedAt: 1},
		{AccountID: "never", Provider: "dots", ExternalAccountID: "dots:user-Y:acc-2", Status: protocol.AccountActive,
			AssistantControl: "read", CreatedAt: 1, UpdatedAt: 1},
		{AccountID: "failing", Provider: "dots", ExternalAccountID: "dots:user-Z:acc-3", Status: protocol.AccountActive,
			AssistantControl: "read", LastSyncedAt: 1000, LastError: provider.CodeAuthFailed, CreatedAt: 1, UpdatedAt: 1},
	} {
		if err := st.InsertAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
		if err := v.Put(ctx, a.AccountID, `{"machine_id":"mac-1"}`); err != nil {
			t.Fatal(err)
		}
	}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(dots, newScripted("chatgpt_work")),
		FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return st, v, nil }})
	t.Cleanup(club.Close)
	space, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(accountsOf(t, space, "chatgpt_work")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	space.ensureAllSiblings(ctx) // the background pass's whole result, run again: it adds nothing twice
	got := accountsOf(t, space, "chatgpt_work")
	if len(got) != 1 || got[0].ExternalAccountID != "chatgpt_work:user-X:acc-1" || got[0].AssistantControl != "read" {
		t.Fatalf("siblings on open: %+v", got)
	}
	if cred, ok, _ := v.Get(ctx, got[0].AccountID); !ok || cred != `{"machine_id":"mac-1"}` {
		t.Fatalf("credential %q", cred)
	}
}
