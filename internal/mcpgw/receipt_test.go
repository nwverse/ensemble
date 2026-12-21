package mcpgw

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestReceiptOAuthLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	src, dst := e.l2("acct_a"), e.l2("acct_b")
	args := map[string]any{"intent": "review", "summary": "synthetic", "idempotency_key": "one"}
	proposal, _ := structured(t, e.call(src, ToolRequestHandoff, args))
	id := proposal["task_id"].(string)
	query := map[string]any{"task_id": id}
	check := func(want string) {
		t.Helper()
		got, bad := structured(t, e.call(src, ToolTaskStatus, query))
		if bad || got["status"] != want || got["task_id"] != id {
			t.Fatal(got)
		}
	}
	check("pending_approval")
	if errCode(t, e.call(dst, ToolTaskStatus, query)) != toolErrNotFound {
		t.Fatal("scope")
	}
	report := map[string]any{"task_id": id, "state": "running", "summary": "synthetic"}
	if errCode(t, e.call(dst, ToolReportStatus, report)) != toolErrNotFound {
		t.Fatal("premature")
	}
	h, _ := e.store.Handoff(ctx, id)
	if _, err := e.store.ResolveHandoff(ctx, Resolution{HandoffID: id, Fingerprint: h.Fingerprint, Approve: true, TargetAccountID: "acct_b"}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	check("queued")
	_, low := e.connect("acct_b", TierL0)
	report["share_with_sender"] = true
	if errCode(t, e.call(low["access_token"].(string), ToolReportStatus, report)) != toolErrInvalid {
		t.Fatal("L0 shared a summary")
	}
	delete(report, "share_with_sender")
	items, _ := structured(t, e.call(dst, ToolInboxPull, query))
	if len(items["items"].([]any)) != 1 {
		t.Fatal(items)
	}
	check("queued")
	for _, state := range []string{"delivered", "running", "done"} {
		report["state"] = state
		report["share_with_sender"] = state == "done"
		for _, dup := range []bool{false, true} {
			r, bad := structured(t, e.call(dst, ToolReportStatus, report))
			if bad || r["duplicate"] != dup {
				t.Fatal(r)
			}
		}
		check(state)
		got, _ := structured(t, e.call(src, ToolTaskStatus, query))
		if (got["summary"] != nil) != (state == "done") {
			t.Fatal("unexpected visibility", got)
		}
	}
	report["state"] = "running"
	if errCode(t, e.call(dst, ToolReportStatus, report)) != toolErrConflict {
		t.Fatal("terminal regression")
	}
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(filepath.Join(e.dir, DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e.store = reopened
	e.gw.cfg.Store = reopened
	check("done")
	again, _ := structured(t, e.call(src, ToolRequestHandoff, args))
	if again["task_id"] != id || again["duplicate"] != true {
		t.Fatal(again)
	}
}
func TestPendingRevokedOrExpired(t *testing.T) {
	for _, revoked := range []bool{true, false} {
		e := newEnv(t)
		ctx := context.Background()
		h, _, err := e.store.RequestHandoff(ctx, Handoff{AccountID: "acct_a", IdempotencyKey: "one"}, e.clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		if revoked {
			if _, err := e.store.RevokeAccountTokens(ctx, "acct_a", e.clock.Now()); err != nil {
				t.Fatal(err)
			}
		} else {
			e.clock.Add(approvalTTL)
		}
		if _, err := e.store.ResolveHandoff(ctx, Resolution{HandoffID: h.HandoffID, Fingerprint: h.Fingerprint, Approve: true, TargetAccountID: "acct_b"}, e.clock.Now()); !errors.Is(err, ErrHandoffChanged) {
			t.Fatal(err)
		}
	}
}

func TestDeniedReceipt(t *testing.T) {
	e := newEnv(t)
	src := e.l2("acct_a")
	p, _ := structured(t, e.call(src, ToolRequestHandoff, map[string]any{"intent": "review", "summary": "synthetic", "idempotency_key": "one"}))
	id := p["task_id"].(string)
	h, _ := e.store.Handoff(context.Background(), id)
	if _, err := e.store.ResolveHandoff(context.Background(), Resolution{HandoffID: id, Fingerprint: h.Fingerprint}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	q := map[string]any{"task_id": id}
	got, bad := structured(t, e.call(src, ToolTaskStatus, q))
	if bad || got["status"] != "denied" || got["queued_at"] != nil {
		t.Fatal(got)
	}
	if errCode(t, e.call(e.l2("acct_a"), ToolTaskStatus, q)) != toolErrNotFound {
		t.Fatal("foreign client")
	}
}

func TestReceiptLegacyTaskAndReadOnly(t *testing.T) {
	e := newEnv(t)
	src := e.l2("acct_a")
	if _, bad := structured(t, e.call(src, ToolReportStatus, map[string]any{"task_id": "hof_custom", "state": "running", "summary": "ordinary"})); bad {
		t.Fatal("legacy task blocked")
	}
	proposal, _ := structured(t, e.call(src, ToolRequestHandoff, map[string]any{"intent": "review", "summary": "synthetic", "idempotency_key": "one"}))
	e.accts.setReadOnly("acct_a", true)
	q := map[string]any{"task_id": proposal["task_id"]}
	got, bad := structured(t, e.call(src, ToolTaskStatus, q))
	if bad || got["status"] != HandoffPending {
		t.Fatal(got)
	}
}
