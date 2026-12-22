package serve

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/ensemble/internal/conformance"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

// One approved proposal reaches its one recipient once, however often and however concurrently Send is pressed, and
// no request shape can name several recipients or skip the approval.
func TestGroupSendReachesOneRecipientOnce(t *testing.T) {
	ctx := context.Background()
	club, echoer := conformance.NewClub(t)
	admin := strings.Repeat("a", 40)
	tokens, err := NewTokens(TokensFile{Admin: []string{admin}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(club, tokens).Handler())
	defer srv.Close()
	c := &client{t: t, http: srv.Client(), base: srv.URL, token: admin}
	sp, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	var members []core.GroupMember
	for i := range 3 {
		acct, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: "echo", Credential: fmt.Sprintf("echo-single-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, core.GroupMember{Account: acct.AccountID, Session: core.SessionKey("echo", acct.AccountID, "main")})
	}
	const group, id = "11111111-1111-4111-8111-111111111111", "33333333-3333-4333-8333-333333333333"
	type args = map[string]any
	var task core.GroupTask
	if err := c.Call("club.groups.create", args{"group_id": group, "members": members}, nil); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []args{
		{"group_id": group, "task_id": id, "recipient": members, "text": "x"},
		{"group_id": group, "task_id": id, "recipients": members, "text": "x"},
		{"group_id": group, "task_id": id, "text": "x"},
	} {
		if c.Call("club.groups.propose", bad, nil) == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	if err := c.Call("club.groups.propose", args{"group_id": group, "task_id": id, "recipient": members[1], "text": "x"}, &task); err != nil {
		t.Fatal(err)
	}
	key := args{"group_id": group, "task_id": id, "fingerprint": task.Fingerprint}
	if c.Call("club.groups.send", key, nil) == nil || echoer.Sends(id) != 0 {
		t.Fatal("sent without approval")
	}
	if err := c.Call("club.groups.approve", key, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() { _ = c.Call("club.groups.send", key, nil) })
	}
	wg.Wait()
	if n := echoer.Sends(id); n != 1 {
		t.Fatalf("sent %d times", n)
	}
	for i, m := range members {
		page, _, err := sp.Store().Messages(ctx, m.Session, 50, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(page) > 0; got != (i == 1) {
			t.Fatalf("member %d has messages: %v", i, got)
		}
	}
}
