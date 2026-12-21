package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

func TestGroupAsyncTurn(t *testing.T) {
	e := newEnv(t, "gemini_tasks")
	for _, id := range []string{"one", "two"} {
		e.p.sessions = append(e.p.sessions, provider.RemoteSession{ExternalID: id, Kind: protocol.KindTask, Title: id, CanSend: true, LastActivityMs: e.nowMs()})
	}
	e.p.send = func(string, provider.Outgoing) (provider.SendResult, error) {
		return provider.SendResult{Status: provider.Sent, ExternalID: "r1:u"}, nil
	}
	a := e.pair(t, "synthetic-credential")
	member := func(id string) GroupMember {
		return GroupMember{Account: a.AccountID, Session: SessionKey("gemini_tasks", a.AccountID, id)}
	}
	ctx := context.Background()
	call := func(op string, p any) GroupTask {
		t.Helper()
		raw, _ := json.Marshal(p)
		v, err := e.club.Call(ctx, DefaultSpace, "club.groups."+op, raw)
		if err != nil {
			t.Fatal(op, err)
		}
		task, _ := v.(GroupTask)
		return task
	}
	g, id := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	type args = map[string]any
	call("create", args{"group_id": g, "members": []GroupMember{member("one"), member("two")}})
	draft := call("propose", args{"group_id": g, "task_id": id, "recipient": member("one"), "text": "review"})
	key := args{"group_id": g, "task_id": id, "fingerprint": draft.Fingerprint}
	call("approve", key)
	if got := call("send", key); got.Status != "delivered" {
		t.Fatal(got)
	}
	reply := func(turn, text string) provider.RemoteMessage {
		return provider.RemoteMessage{ExternalID: text, ReplyTo: turn, Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock(text)}}
	}
	e.p.mu.Lock()
	e.p.messages["two"] = []provider.RemoteMessage{reply("r1:u", "foreign")}
	e.p.messages["one"] = []provider.RemoteMessage{reply("r2:u", "later")}
	e.p.mu.Unlock()
	e.space.sync(ctx, a.AccountID, member("two").Session)
	e.space.sync(ctx, a.AccountID, member("one").Session)
	if got := call("status", key); got.Result != "" {
		t.Fatal(got)
	}
	e.p.mu.Lock()
	e.p.messages["one"] = []provider.RemoteMessage{reply("r1:u", "correct"), reply("r2:u", "later")}
	e.p.mu.Unlock()
	e.space.sync(ctx, a.AccountID, member("one").Session)
	if got := call("status", key); got.Result != "correct" || got.Status != "done" {
		t.Fatal(got)
	}
}
