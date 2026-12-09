package core

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// What a start recorded of a session (its model, and the composer tool it was started with: ChatGPT's Deep Research,
// and whether the page showed it selected) survives the next syncs, whose listing does not say them again; what a
// listing does say wins.
func TestSyncKeepsTheStartsModelAndTool(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "chatgpt_chat")
	e.p.sessions = []provider.RemoteSession{{ExternalID: "c-1", CanSend: true, LastActivityMs: 1, Ref: map[string]string{"mode": "chat"}}}
	a := e.pair(t, "fixture-credential-1")
	key := SessionKey("chatgpt_chat", a.AccountID, "c-1")
	row, ok, err := e.space.store.Session(ctx, key)
	if err != nil || !ok {
		t.Fatalf("session: %v %v", ok, err)
	}
	row.Ref = map[string]string{"mode": "chat", "model": "gpt-6-2", "tool": "research", "tool_verified": "true"}
	if _, err := e.space.store.UpsertSessions(ctx, []store.Session{row}, e.space.now()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		e.advance(time.Hour)
		if err := e.space.SyncAccount(ctx, a.AccountID); err != nil {
			t.Fatal(err)
		}
	}
	got, _, _ := e.space.store.Session(ctx, key)
	if got.Ref["tool"] != "research" || got.Ref["tool_verified"] != "true" || got.Ref["model"] != "gpt-6-2" || got.Ref["mode"] != "chat" {
		t.Fatalf("ref after syncs: %v", got.Ref)
	}
	// A listing that says the model itself is taken as it says.
	e.p.sessions[0].Ref = map[string]string{"mode": "chat", "model": "gpt-6-pro"}
	e.advance(time.Hour)
	if err := e.space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := e.space.store.Session(ctx, key); got.Ref["model"] != "gpt-6-pro" || got.Ref["tool"] != "research" {
		t.Fatalf("ref after a listing with a model: %v", got.Ref)
	}
}

func TestKeptModelsKeepsOnlyWhatTheListingDoesNotSay(t *testing.T) {
	before := []store.Session{{SessionKey: "k", Ref: map[string]string{"model": "m1", "tool": "research", "tool_verified": "true", "url": "old"}}}
	rows := keptModels([]store.Session{{SessionKey: "k", Ref: map[string]string{"url": "new", "tool_verified": "false"}}, {SessionKey: "other", Ref: map[string]string{"url": "x"}}}, before)
	if r := rows[0].Ref; r["model"] != "m1" || r["tool"] != "research" || r["tool_verified"] != "false" || r["url"] != "new" {
		t.Fatalf("kept: %v", r)
	}
	if r := rows[1].Ref; len(r) != 1 || r["url"] != "x" {
		t.Fatalf("other row: %v", r)
	}
	if before[0].Ref["url"] != "old" {
		t.Fatal("before changed")
	}
}
