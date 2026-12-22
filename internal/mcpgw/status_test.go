package mcpgw

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// approvedHandoff is a hand-off from acct_a approved for acct_b.
func approvedHandoff(t *testing.T, e *env, key string) Handoff {
	t.Helper()
	ctx := context.Background()
	h, _, err := e.store.RequestHandoff(ctx, Handoff{AccountID: "acct_a", IdempotencyKey: key,
		Intent: Wrap(EnvelopeSource{}, "review", e.clock.Now()), Summary: Wrap(EnvelopeSource{}, "synthetic", e.clock.Now())}, e.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	h, err = e.store.ResolveHandoff(ctx, Resolution{HandoffID: h.HandoffID, Fingerprint: h.Fingerprint, Approve: true,
		TargetAccountID: "acct_b"}, e.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestStatusSequence(t *testing.T) {
	e := newEnv(t)
	dst := e.l2("acct_b")
	h := approvedHandoff(t, e, "one")
	report := func(seq int, state, summary string) map[string]any {
		return map[string]any{"task_id": h.HandoffID, "state": state, "summary": summary, "sequence": seq}
	}
	accept := func(dup bool, args map[string]any) string {
		t.Helper()
		e.clock.Add(time.Minute) // clear of the rate limit
		r, bad := structured(t, e.call(dst, ToolReportStatus, args))
		if bad || r["duplicate"] != dup {
			t.Fatalf("%v: %v", args, r)
		}
		return r["status_id"].(string)
	}
	refuse := func(args map[string]any) {
		t.Helper()
		if c := errCode(t, e.call(dst, ToolReportStatus, args)); c != toolErrConflict {
			t.Fatalf("%v: %q", args, c)
		}
	}
	latest := func(state string, seq int64) {
		t.Helper()
		st, err := e.store.HandoffStatus(context.Background(), h)
		if err != nil || st == nil || st.State != state || st.Sequence != seq {
			t.Fatalf("latest %+v, %v; want %s %d", st, err, state, seq)
		}
	}
	first := accept(false, report(1, "running", "working"))
	accept(false, report(3, "waiting_input", "which branch?"))
	// A late copy of a stored report is answered with it; one never stored is refused. Neither moves the state.
	if accept(true, report(1, "running", "working")) != first {
		t.Fatal("late copy answered with another report")
	}
	latest("waiting_input", 3)
	refuse(report(2, "running", "delayed on the way"))
	refuse(report(3, "running", "same number, other content"))
	latest("waiting_input", 3)
	// The owner answered: the very same words as the first report, now a new one.
	resumed := accept(false, report(4, "running", "working"))
	if resumed == first {
		t.Fatal("return to running taken for the old report")
	}
	latest("running", 4)
	// The same words again with a new number are recorded, so what was sent before them stays late.
	accept(false, report(6, "running", "working"))
	refuse(report(5, "waiting_input", "delayed"))
	latest("running", 6)
	accept(false, report(7, "done", "finished"))
	accept(true, report(7, "done", "finished"))
	refuse(report(8, "running", "after the end"))
	latest("done", 7)

	// Sequences are per task.
	other := approvedHandoff(t, e, "two")
	accept(false, map[string]any{"task_id": other.HandoffID, "state": "running", "summary": "", "sequence": 1})

	for _, bad := range []map[string]any{report(0, "running", ""), report(-1, "running", ""),
		{"task_id": h.HandoffID, "state": "running", "summary": "", "sequence": int64(1) << 53},
		{"state": "running", "summary": "no task", "sequence": 1}} {
		if errCode(t, e.call(dst, ToolReportStatus, bad)) != toolErrInvalid {
			t.Fatalf("accepted %v", bad)
		}
	}
}

// A client that sends no sequence is answered as before, late reports included.
func TestStatusWithoutSequence(t *testing.T) {
	e := newEnv(t)
	dst := e.l2("acct_b")
	h := approvedHandoff(t, e, "one")
	ids := map[string]bool{}
	for _, state := range []string{"running", "waiting_input", "running"} {
		args := map[string]any{"task_id": h.HandoffID, "state": state, "summary": "same"}
		for _, dup := range []bool{false, true} {
			r, bad := structured(t, e.call(dst, ToolReportStatus, args))
			if bad || r["duplicate"] != dup {
				t.Fatal(state, r)
			}
			ids[r["status_id"].(string)] = true
		}
	}
	if len(ids) != 3 {
		t.Fatalf("%d reports stored, want 3", len(ids))
	}
}

func TestHandoffStatusOnlyFromTarget(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	h := approvedHandoff(t, e, "one")
	insert := func(id, account string, at time.Time) {
		t.Helper()
		if _, err := e.store.db.Exec(`INSERT INTO mcp_status (status_id, account_id, client_id, task_id, state, summary, dedupe,
			created_at) VALUES (?, ?, 'cl', ?, 'running', 'not an envelope', ?, ?)`, id, account, h.HandoffID, id, at.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	insert("st_other", "acct_c", e.clock.Now())
	insert("st_before", "acct_b", e.clock.Now().Add(-time.Minute))
	if st, err := e.store.HandoffStatus(ctx, h); err != nil || st != nil {
		t.Fatalf("%+v, %v", st, err)
	}
	insert("st_target", "acct_b", e.clock.Now())
	st, err := e.store.HandoffStatus(ctx, h)
	if err != nil || st == nil || st.StatusID != "st_target" || !st.Summary.UntrustedAgentOutput {
		t.Fatalf("%+v, %v", st, err)
	}
}

// Reports stored before schema 8 stay readable, count as unsequenced, and still deduplicate.
func TestStatusSequenceMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), DBName)
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`ALTER TABLE mcp_status DROP COLUMN sequence; PRAGMA user_version = 7;
		INSERT INTO mcp_status (status_id, account_id, client_id, task_id, state, summary, dedupe, created_at)
		VALUES ('st_old', 'acct_a', 'cl', 't1', 'running', 'x', 'digest', 1)`); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if st, err = OpenStore(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, now := context.Background(), time.Now()
	got, err := st.Statuses(ctx, "acct_a", 10)
	if err != nil || len(got) != 1 || got[0].StatusID != "st_old" || got[0].Sequence != 0 {
		t.Fatalf("%+v, %v", got, err)
	}
	report := Status{AccountID: "acct_a", ClientID: "cl", TaskID: "t1", State: "running"}
	if id, dup, err := st.reportStatus(ctx, report, "digest", 6, time.Minute, now); err != nil || !dup || id != "st_old" {
		t.Fatal(id, dup, err)
	}
	report.Sequence = 1
	if _, dup, err := st.reportStatus(ctx, report, "digest", 6, time.Minute, now); err != nil || dup {
		t.Fatal(dup, err)
	}
}
