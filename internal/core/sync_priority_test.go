package core

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// A session just sent to (hot) is read first in a sync round, before the old sessions the listing gives no time for,
// and as a priority read: 0.7.50 read the untimed old sessions first, so with ChatGPT pacing its reads the session
// waiting for its answer was the one deferred, round after round.
func TestAHotSessionIsReadFirstAndAsPriority(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "chatgpt_chat")
	for _, id := range []string{"c-1", "c-2", "c-3", "c-4", "c-5", "c-6"} {
		e.p.sessions = append(e.p.sessions, provider.RemoteSession{ExternalID: id, CanSend: true})
	}
	a := e.pair(t, "fixture-credential-1")
	e.advance(time.Hour)
	key := SessionKey("chatgpt_chat", a.AccountID, "c-1")
	if _, err := e.space.Send(ctx, protocol.SendParams{SessionKey: key, ClientID: uuid(7), Text: "回复 OK"}); err != nil {
		t.Fatal(err)
	}
	e.p.mu.Lock()
	e.p.listed, e.p.priority = nil, nil
	e.p.mu.Unlock()
	e.advance(time.Minute)
	if err := e.space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	e.p.mu.Lock()
	defer e.p.mu.Unlock()
	if len(e.p.listed) < 2 || e.p.listed[0] != "c-1" || !e.p.priority[0] {
		t.Fatalf("reads %v, priority %v", e.p.listed, e.p.priority)
	}
	for i, id := range e.p.listed[1:] {
		if e.p.priority[i+1] {
			t.Fatalf("background read %s as priority: %v", id, e.p.priority)
		}
	}
}

// A session synced on demand (the owner reads it now) is read as a priority read.
func TestASessionSyncedOnDemandIsAPriorityRead(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "chatgpt_chat")
	e.p.sessions = []provider.RemoteSession{{ExternalID: "c-1", CanSend: true}, {ExternalID: "c-2", CanSend: true}}
	a := e.pair(t, "fixture-credential-1")
	e.p.mu.Lock()
	e.p.listed, e.p.priority = nil, nil
	e.p.mu.Unlock()
	if _, err := e.space.syncAccount(ctx, a.AccountID, SessionKey("chatgpt_chat", a.AccountID, "c-2"), false, true); err != nil {
		t.Fatal(err)
	}
	e.p.mu.Lock()
	defer e.p.mu.Unlock()
	if len(e.p.listed) != 1 || e.p.listed[0] != "c-2" || !e.p.priority[0] {
		t.Fatalf("reads %v, priority %v", e.p.listed, e.p.priority)
	}
}
