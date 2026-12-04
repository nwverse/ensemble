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
)

// putLocal stores a send of fx.main made at at, settled to status with code.
func putLocal(t *testing.T, fx *fixture, id int, at int64, text, status, code string) {
	t.Helper()
	ctx := context.Background()
	st := fx.space.Store()
	if _, _, err := st.EnqueueOutbox(ctx, store.Outbox{ClientID: uuid(id), SessionKey: fx.main,
		AccountID: fx.acct.AccountID, Text: text, CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if status == protocol.LocalPending {
		return
	}
	if _, ok, err := st.ClaimOutbox(ctx, uuid(id), at); err != nil || !ok {
		t.Fatal("claim", err)
	}
	if err := st.SettleOutbox(ctx, uuid(id), status, code, at); err != nil {
		t.Fatal(err)
	}
}

func putStored(t *testing.T, fx *fixture, msgs ...store.Message) {
	t.Helper()
	for i := range msgs {
		msgs[i].SessionKey = fx.main
	}
	if _, err := fx.space.Store().UpsertMessages(context.Background(), fx.main, msgs, 1); err != nil {
		t.Fatal(err)
	}
}

func ids(ms []protocol.Message) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ExternalID)
	}
	return strings.Join(out, " ")
}

// The 2026-11-27 Claude Duet case: a send that failed a week ago was listed after the newest messages, so the app
// showed it as the last message, as if it had just been sent and waited for its answer.
func TestLocalSendsListInTimeOrder(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	putStored(t, fx,
		store.Message{ExternalID: "m1", Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock("a")}, CreateTimeMs: 1000, Position: 1},
		store.Message{ExternalID: "m2", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("b")}, CreateTimeMs: 2000, Position: 2},
		store.Message{ExternalID: "m3", Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock("c")}, CreateTimeMs: 3000, Position: 3},
		store.Message{ExternalID: "m4", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("d")}, CreateTimeMs: 4000, Position: 4},
	)
	putLocal(t, fx, 1, 2500, "黑五 VPS", protocol.LocalFailed, provider.CodeNotFound)
	putLocal(t, fx, 2, 500, "older than all", protocol.LocalUnconfirmed, "SEND_UNCONFIRMED")
	putLocal(t, fx, 3, 2000, "same millisecond as m2", protocol.LocalFailed, provider.CodeUpstreamError)
	putLocal(t, fx, 4, 3500, "cancelled", protocol.LocalPending, "")
	if err := fx.space.DeleteMessage(ctx, protocol.DeleteMessageParams{SessionKey: fx.main, ClientID: uuid(4)}); err != nil {
		t.Fatal(err)
	}

	page, err := fx.space.Messages(ctx, protocol.MessagesParams{SessionKey: fx.main, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	want := "local:" + uuid(2) + " m1 m2 local:" + uuid(3) + " local:" + uuid(1) + " m3 m4"
	if got := ids(page.Messages); got != want {
		t.Fatalf("order\n got %s\nwant %s", got, want)
	}

	// Paged: every send shows once, on the page whose time it falls in.
	var all []protocol.Message
	cursor := ""
	for range 10 {
		p, err := fx.space.Messages(ctx, protocol.MessagesParams{SessionKey: fx.main, Limit: 1, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		all = append(append([]protocol.Message(nil), p.Messages...), all...)
		if !p.HasMore {
			break
		}
		cursor = p.NextCursor
	}
	if got := ids(all); got != want {
		t.Fatalf("paged\n got %s\nwant %s", got, want)
	}
}

func TestFailedSendIsMarkedAsNotSent(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	putStored(t, fx, store.Message{ExternalID: "m1", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("hi")}, CreateTimeMs: 1000})
	putLocal(t, fx, 1, 500, "黑五 VPS", protocol.LocalFailed, provider.CodeNotFound)
	page, err := fx.space.Messages(ctx, protocol.MessagesParams{SessionKey: fx.main})
	if err != nil {
		t.Fatal(err)
	}
	m := page.Messages[0]
	if m.Local == nil || m.Local.Status != protocol.LocalFailed || m.Local.Error != provider.CodeNotFound {
		t.Fatalf("local %+v", m.Local)
	}
	if len(m.Blocks) != 2 || m.Blocks[0].Text != "黑五 VPS" || m.Blocks[1].Kind != SendFailedNoticeKind ||
		!strings.Contains(m.Blocks[1].Text, "发送失败") || !strings.Contains(m.Blocks[1].Text, "NOT_FOUND") {
		t.Fatalf("blocks %+v", m.Blocks)
	}
	// The app's Delete removes it; nothing else is deleted, and it cannot be removed twice.
	if err := fx.space.DeleteMessage(ctx, protocol.DeleteMessageParams{SessionKey: fx.main, ClientID: uuid(1)}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := fx.space.Store().Outbox(ctx, uuid(1)); ok {
		t.Fatal("the failed send is still there")
	}
	page, _ = fx.space.Messages(ctx, protocol.MessagesParams{SessionKey: fx.main})
	if ids(page.Messages) != "m1" {
		t.Fatalf("after delete: %s", ids(page.Messages))
	}
	err = fx.space.DeleteMessage(ctx, protocol.DeleteMessageParams{SessionKey: fx.main, ClientID: uuid(1)})
	if protocol.CodeOf(err) != protocol.CodeConflict {
		t.Fatalf("delete twice: %v", err)
	}
}

type failedSends struct {
	mu   sync.Mutex
	rows []store.Outbox
}

func (f *failedSends) add(_ string, row store.Outbox) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, row)
}

func (f *failedSends) codes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rows {
		out = append(out, r.ClientID+"/"+r.Status+"/"+r.LastError)
	}
	return out
}

func TestSendFailedIsToldOnlyWhenNobodyWaits(t *testing.T) {
	fx := setup(t, time.Millisecond)
	var told failedSends
	fx.club.SetSendFailed(told.add)
	ctx := context.Background()
	refuse := func(provider.Outgoing) (provider.SendResult, error) {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}

	// Failed in the call: its caller has the answer, nobody else is told.
	fx.fake.sendFn = refuse
	if m, err := fx.space.Send(ctx, protocol.SendParams{SessionKey: fx.main, ClientID: uuid(1), Text: "x"}); err != nil || m.Local.Status != protocol.LocalFailed {
		t.Fatal(m, err)
	}
	if c := told.codes(); len(c) != 0 {
		t.Fatalf("told %v", c)
	}

	// A pending send that goes out after a restart and fails.
	putLocal(t, fx, 2, 1, "after restart", protocol.LocalPending, "")
	if err := fx.space.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	// An unconfirmed send the provider says did not arrive.
	fx.fake.sendFn = func(provider.Outgoing) (provider.SendResult, error) {
		return provider.SendResult{}, errors.New("timeout")
	}
	fx.fake.confirmFn = func(string) provider.Confirmation {
		return provider.Confirmation{Status: provider.ConfirmFailed, Error: provider.CodeUpstreamError}
	}
	if _, err := fx.space.Send(ctx, protocol.SendParams{SessionKey: fx.main, ClientID: uuid(3), Text: "y"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{uuid(2) + "/failed/NOT_FOUND": true, uuid(3) + "/failed/UPSTREAM_ERROR": true}
	deadline := time.Now().Add(2 * time.Second)
	for {
		c := told.codes()
		ok := len(c) == len(want)
		for _, x := range c {
			ok = ok && want[x]
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("told %v", c)
		}
		time.Sleep(time.Millisecond)
	}
}
