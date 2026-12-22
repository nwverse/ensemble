package serve

import (
	"context"

	"fmt"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGroupRPC(t *testing.T) {
	ctx := context.Background()
	echoer := echo.New()
	dir := t.TempDir()
	db := filepath.Join(dir, "owner.db")
	clock := time.Now()
	admin, read := strings.Repeat("a", 40), strings.Repeat("r", 40)
	tokens, _ := NewTokens(TokensFile{Admin: []string{admin}, Read: []string{read}})
	open := func() (*client, *core.Space, func()) {
		club := core.New(core.Options{Registry: provider.NewRegistry(echoer), Now: func() time.Time { return clock }, FollowUps: []time.Duration{}, OpenSpace: func(name string) (store.Store, vault.Vault, error) {
			st, err := store.OpenSQLite(db)
			return st, vault.NewMemory(), err
		}})
		sp, err := club.Space(ctx, core.DefaultSpace)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(New(club, tokens).Handler())
		return &client{t: t, http: srv.Client(), base: srv.URL, token: admin}, sp, func() { srv.Close(); club.Close() }
	}
	c, sp, closeFirst := open()
	members := []core.GroupMember{}
	for i := 0; i < 3; i++ {
		acct, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: "echo", Credential: fmt.Sprintf("echo-fixture-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, core.GroupMember{Account: acct.AccountID, Session: core.SessionKey("echo", acct.AccountID, "main")})
	}
	group := "11111111-1111-4111-8111-111111111111"
	other := "22222222-2222-4222-8222-222222222222"
	id := "33333333-3333-4333-8333-333333333333"
	type args = map[string]any
	call := func(op string, p args, want bool) core.GroupTask {
		t.Helper()
		var task core.GroupTask
		err := c.Call("club.groups."+op, p, &task)
		if (err == nil) != want {
			t.Fatalf("%s want success %v got %v", op, want, err)
		}
		return task
	}
	c.token = read
	call("get", args{"group_id": group}, false)
	c.token = admin
	call("create", args{"group_id": group, "members": members}, true)
	call("create", args{"group_id": other, "members": members[:2]}, true)
	proposal := args{"group_id": other, "task_id": id, "recipient": members[2], "text": "synthetic"}
	call("propose", proposal, false)
	proposal["group_id"] = group
	task := call("propose", proposal, true)
	proposal["text"] = "changed"
	call("propose", proposal, false)
	key := args{"group_id": group, "task_id": id}
	call("send", key, false)
	key["fingerprint"] = "changed"
	call("approve", key, false)
	key["fingerprint"] = task.Fingerprint
	call("approve", key, true)
	for _, op := range []string{"send", "status", "revoke"} {
		call(op, args{"group_id": other, "task_id": id}, false)
	}
	for range 2 {
		r := call("send", key, true)
		if r.Status != "done" || r.Result != "echo: synthetic" {
			t.Fatal(r)
		}
	}
	if echoer.Sends(id) != 1 {
		t.Fatal("duplicate")
	}
	proposal["task_id"] = other
	next := call("propose", proposal, true)
	revoke := args{"group_id": group, "task_id": other, "fingerprint": next.Fingerprint}
	call("approve", revoke, true)
	call("revoke", revoke, true)
	call("send", revoke, false)
	if echoer.Sends(other) != 0 {
		t.Fatal("revoked")
	}
	var groups []core.Group
	if err := c.Call("club.groups.list", nil, &groups); err != nil || len(groups) != 2 {
		t.Fatal(err, groups)
	}

	// Simulate a crash in the narrow window between enqueue and claim.
	if _, ok, err := sp.Store().EnqueueOutbox(ctx, store.Outbox{ClientID: other, SessionKey: members[2].Session, AccountID: members[2].Account, Text: "changed", CreatedAt: clock.UnixMilli()}); err != nil || !ok {
		t.Fatal(err)
	}
	if err := sp.Recover(ctx); err != nil || echoer.Sends(other) != 0 {
		t.Fatal("recovery replay", err)
	}
	row, ok, err := sp.Store().Outbox(ctx, other)
	if err != nil || !ok || row.Status != protocol.LocalFailed {
		t.Fatal("pending send not cancelled", row, err)
	}
	closeFirst()
	var closeSecond func()
	c, _, closeSecond = open()
	defer closeSecond()
	if call("send", key, true).Status != "done" || echoer.Sends(id) != 1 {
		t.Fatal("replayed")
	}
}
