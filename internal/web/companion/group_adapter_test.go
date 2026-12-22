package companion

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/ensemble/internal/conformance"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/persona/sdk/go/ext"
	"testing"
)

func TestGroupBundleOwnerIsolation(t *testing.T) {
	ctx := context.Background()
	club, e := conformance.NewClub(t)
	other, _ := conformance.NewClub(t)
	sp, _ := club.Space(ctx, core.DefaultSpace)
	var members []core.GroupMember
	for _, cred := range []string{"echo-fixture-A", "echo-fixture-B"} {
		a, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: "echo", Credential: cred})
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, core.GroupMember{Account: a.AccountID, Session: core.SessionKey("echo", a.AccountID, "main")})
	}
	granted := true
	auth := func(context.Context, string, json.RawMessage) error {
		if !granted {
			return errors.New("revoked")
		}
		return nil
	}
	page := GroupBundle(club, auth)
	group := "11111111-1111-4111-8111-111111111111"
	id := "22222222-2222-4222-8222-222222222222"
	type args = map[string]any
	action := func(op string, p args, want bool) core.GroupTask {
		t.Helper()
		var req ext.UIRequest
		req.Action = "club.groups." + op
		req.Params, _ = json.Marshal(p)
		r, err := page.BundleAction(ctx, &req)
		if (err == nil) != want {
			t.Fatal(op, err)
		}
		var task core.GroupTask
		if err == nil {
			if err := json.Unmarshal(r.Data, &task); err != nil {
				t.Fatal(err)
			}
		}
		return task
	}
	action("create", args{"group_id": group, "members": members, "name": "bad\nname"}, false)
	action("create", args{"group_id": group, "members": members, "name": " Team "}, true)
	action("create", args{"group_id": group, "members": members, "name": "Team"}, true)
	action("create", args{"group_id": group, "members": members, "name": "Other"}, false)
	task := action("propose", args{"group_id": group, "task_id": id, "recipient": members[1], "text": "synthetic"}, true)
	key := args{"group_id": group, "task_id": id, "fingerprint": task.Fingerprint}
	action("approve", key, true)
	var req ext.QueryRequest
	req.Query = "club.groups.send"
	req.Params, _ = json.Marshal(key)
	if _, err := page.Query(ctx, &req); err == nil {
		t.Fatal("query wrote")
	}
	req.Query = "club.groups.status"
	if _, err := GroupBundle(other, auth).Query(ctx, &req); err == nil {
		t.Fatal("foreign read")
	}
	granted = false
	action("send", key, false)
	if _, err := page.Query(ctx, &req); err == nil || e.Sends(id) != 0 {
		t.Fatal("late revoke")
	}

	checks := 0
	page = GroupBundle(club, func(ctx context.Context, method string, p json.RawMessage) error {
		checks++
		if checks > 1 {
			return errors.New("revoked before provider attempt")
		}
		return nil
	})
	if got := action("send", key, true); got.Status != "failed" || e.Sends(id) != 0 || checks != 2 {
		t.Fatalf("late grant check: %+v, checks %d", got, checks)
	}
}
