package extension

import (
	"context"
	"encoding/json"
	"testing"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/conformance"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInboxBundleProtocol(t *testing.T) {
	ctx := context.Background()
	club, echo := conformance.NewClub(t)
	sp, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	var members []core.GroupMember
	for _, id := range []string{"alpha", "beta"} {
		a, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: "echo", Credential: "echo-fixture-" + id})
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, core.GroupMember{Account: a.AccountID, Session: core.SessionKey("echo", a.AccountID, "main")})
	}
	info := &wire.ExtensionInfo{ID: ID, Version: pac.Version(), Dir: t.TempDir(), DataDir: t.TempDir()}
	h := startHub(t, exttest.Serve(t, Program(club, pac.Version())))
	if err := h.call("initialize", wire.InitializeParams{Protocol: ext.Protocol, Extension: info, Plugin: info, Config: json.RawMessage(`{"demo_echo":true,"browser_providers":false,"assistant_runtime":false}`)}, nil); err != nil {
		t.Fatal(err)
	}
	type args = map[string]any
	call := func(kind, placement, method string, p args, ok bool) json.RawMessage {
		t.Helper()
		var out struct {
			Data json.RawMessage `json:"data"`
		}
		err := h.call("ui."+kind, args{"placement": placement, "contribution": inboxID, kind: method, "params": p}, &out)
		if (err == nil) != ok {
			t.Fatalf("%s %s: %v", kind, method, err)
		}
		return out.Data
	}
	const nav = "nav_page"
	const group = "11111111-1111-4111-8111-111111111111"
	const task = "22222222-2222-4222-8222-222222222222"
	create := args{"group_id": group, "name": "Team", "members": members}
	call("query", "plugin_page", "club.groups.list", args{}, false)
	call("query", nav, "club.groups.create", create, false)
	call("action", nav, "club.groups.create", create, true)
	var list []core.Group
	if json.Unmarshal(call("query", nav, "club.groups.list", args{}, true), &list) != nil || len(list) != 1 || list[0].Name != "Team" {
		t.Fatal("missing group")
	}
	proposal := args{"group_id": group, "task_id": task, "text": "fixture"}
	call("action", nav, "club.groups.propose", proposal, false)
	proposal["recipient"] = core.GroupMember{Account: members[0].Account, Session: members[1].Session}
	call("action", nav, "club.groups.propose", proposal, false)
	proposal["recipient"] = members[1]
	var result core.GroupTask
	if err := json.Unmarshal(call("action", nav, "club.groups.propose", proposal, true), &result); err != nil {
		t.Fatal(err)
	}
	key := args{"group_id": group, "task_id": task, "fingerprint": result.Fingerprint}
	call("action", nav, "club.groups.send", key, false)
	call("action", nav, "club.groups.approve", key, true)
	if echo.Sends(task) != 0 {
		t.Fatal("premature send")
	}
	for range 2 {
		call("action", nav, "club.groups.send", key, true)
	}
	row, found, err := sp.Store().Outbox(ctx, task)
	if err != nil || !found || row.AccountID != members[1].Account || row.SessionKey != members[1].Session || echo.Sends(task) != 1 {
		t.Fatal("wrong destination or duplicate")
	}
}
