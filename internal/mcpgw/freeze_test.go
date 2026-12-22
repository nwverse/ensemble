package mcpgw

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (e *env) freeze(on bool) {
	e.t.Helper()
	if _, _, err := e.store.SetGatewayFreeze(context.Background(), on, FreezeByOwner, "incident drill", e.clock.Now()); err != nil {
		e.t.Fatal(err)
	}
}

// writeArgs are arguments each write tool would accept (the freeze refuses before they are read).
var writeArgs = map[string]map[string]any{
	ToolReportStatus:   {"state": "running", "summary": "working"},
	ToolPutText:        {"rel_path": "notes/a.txt", "content": "hello"},
	ToolUploadTicket:   {"filename": "a.txt", "size_bytes": 5, "sha256": sum([]byte("hello"))},
	ToolRequestHandoff: {"intent": "review", "summary": "please", "idempotency_key": "k1"},
	ToolGHPropose:      {"kind": "comment", "repo": "fake/repo", "number": 1, "body": "hi", "idempotency_key": "k2"},
}

func TestFreezeBlocksEveryWriteToolAndKeepsReads(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["README.md"] = []byte("hello")
	at := e.l2("acct_a")
	e.grant("acct_a", "fake/repo")
	e.freeze(true)
	writes := 0
	for _, td := range allTools() {
		if td.ReadOnly {
			continue
		}
		writes++
		args, ok := writeArgs[td.Name]
		if !ok {
			t.Fatalf("no test arguments for write tool %s", td.Name)
		}
		res := e.call(at, td.Name, args)
		if code := errCode(t, res); code != toolErrReadOnly {
			t.Fatalf("%s while frozen: %s", td.Name, code)
		}
		sc, _ := structured(t, res)
		if msg := sc["error"].(map[string]any)["message"].(string); !strings.Contains(msg, "frozen") {
			t.Fatalf("%s: message does not say writes are frozen: %q", td.Name, msg)
		}
	}
	if writes != len(writeArgs) {
		t.Fatalf("%d write tools, %d tested", writes, len(writeArgs))
	}
	// Nothing was written.
	var n int
	if err := e.store.db.QueryRow(`SELECT (SELECT COUNT(*) FROM mcp_status) + (SELECT COUNT(*) FROM mcp_artifacts) +
		(SELECT COUNT(*) FROM mcp_upload_tickets) + (SELECT COUNT(*) FROM mcp_handoffs) + (SELECT COUNT(*) FROM mcp_gh_proposals)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows written while frozen: %d %v", n, err)
	}
	// The read-only tools are untouched.
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{ToolInboxPull, map[string]any{}},
		{ToolGHFileRead, map[string]any{"repo": "fake/repo", "path": "README.md"}},
		{ToolGHRepoTree, map[string]any{"repo": "fake/repo"}},
	} {
		if sc, isErr := structured(t, e.call(at, c.tool, c.args)); isErr {
			t.Fatalf("%s while frozen: %v", c.tool, sc)
		}
	}
	if code := errCode(t, e.call(at, ToolContextGet, map[string]any{"ref_id": "ctx_missing"})); code != toolErrNotFound {
		t.Fatalf("context_get while frozen: %s", code)
	}
	// Resumed, writes work again.
	e.freeze(false)
	if sc, isErr := structured(t, e.call(at, ToolReportStatus, writeArgs[ToolReportStatus])); isErr {
		t.Fatalf("report after resume: %v", sc)
	}
}

func TestFreezeStateAndOwnerAudit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f, err := e.store.GatewayFreeze(ctx)
	if err != nil || !f.Available || f.Frozen {
		t.Fatalf("fresh: %+v %v", f, err)
	}
	f, changed, err := e.store.SetGatewayFreeze(ctx, true, FreezeByOwner, "  leaked token?  ", e.clock.Now())
	if err != nil || !changed || !f.Frozen || f.FrozenBy != FreezeByOwner || f.Reason != "leaked token?" || f.FrozenAt != e.clock.Now().UnixMilli() {
		t.Fatalf("freeze: %+v %v %v", f, changed, err)
	}
	if _, changed, _ := e.store.SetGatewayFreeze(ctx, true, FreezeByOwner, "", e.clock.Now()); changed {
		t.Fatal("freezing twice changed the state")
	}
	e.clock.Add(time.Minute)
	f, changed, err = e.store.SetGatewayFreeze(ctx, false, FreezeByOwner, "", e.clock.Now())
	if err != nil || !changed || f.Frozen || f.UnfrozenAt != e.clock.Now().UnixMilli() {
		t.Fatalf("resume: %+v %v %v", f, changed, err)
	}
	var events int
	if err := e.store.db.QueryRow(`SELECT COUNT(*) FROM mcp_pairing_audit WHERE event IN ('writes_frozen', 'writes_resumed')`).Scan(&events); err != nil || events != 2 {
		t.Fatalf("owner audit: %d %v", events, err)
	}
}

func TestFreezeBlocksUploadOnEarlierTicket(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	body := []byte("hello, artifact\n")
	tk := e.ticket(at, "hello.txt", body)
	e.freeze(true)
	w := e.put(tk["upload_url"].(string), bytes.NewReader(body), int64(len(body)))
	if w.Code != http.StatusForbidden || decode(t, w)["error"] != toolErrReadOnly {
		t.Fatalf("upload while frozen: %d %s", w.Code, w.Body.String())
	}
	var arts int
	if err := e.store.db.QueryRow(`SELECT COUNT(*) FROM mcp_artifacts`).Scan(&arts); err != nil || arts != 0 {
		t.Fatalf("artifacts: %d %v", arts, err)
	}
	// The ticket is spent (its reservation released): resuming does not revive it, a new ticket works.
	e.freeze(false)
	if w := e.put(tk["upload_url"].(string), bytes.NewReader(body), int64(len(body))); w.Code != http.StatusNotFound {
		t.Fatalf("spent ticket after resume: %d", w.Code)
	}
	tk = e.ticket(at, "hello.txt", body)
	if w := e.put(tk["upload_url"].(string), bytes.NewReader(body), int64(len(body))); w.Code != http.StatusCreated {
		t.Fatalf("upload after resume: %d %s", w.Code, w.Body.String())
	}
	s, err := e.store.CallAudit(context.Background(), e.clock.Now().Add(-time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, c := range s.ByTool {
		if c.Tool == AuditToolUpload {
			got[c.Code] += c.Count
		}
	}
	if got[CallFrozen] != 1 || got[CallOK] != 1 {
		t.Fatalf("upload audit: %v", got)
	}
}

func TestFreezeSurvivesRestart(t *testing.T) {
	e := newEnv(t)
	at := e.l2("acct_a")
	e.freeze(true)
	path := filepath.Join(e.dir, DBName)
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	gw, err := New(Config{Issuer: testIssuer, Store: st, Accounts: e.accts, StagingDir: filepath.Join(e.dir, StagingDirName),
		Now: e.clock.Now, Version: "test", Log: quietLog})
	if err != nil {
		t.Fatal(err)
	}
	gw.windowBudget, gw.windowMaxFail = 1<<30, 1<<30
	e.gw, e.h, e.store = gw, gw.Handler(), st
	if code := errCode(t, e.call(at, ToolReportStatus, writeArgs[ToolReportStatus])); code != toolErrReadOnly {
		t.Fatalf("after restart: %s", code)
	}
	if sc, isErr := structured(t, e.call(at, ToolInboxPull, map[string]any{})); isErr {
		t.Fatalf("read after restart: %v", sc)
	}
	// The restarted gateway records that it enforces the freeze.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gw.RunHeartbeat(ctx, time.Hour)
	if f, err := st.GatewayFreeze(context.Background()); err != nil || !f.Frozen || f.EnforcerAt != e.clock.Now().UnixMilli() {
		t.Fatalf("enforcer: %+v %v", f, err)
	}
}

func TestCallAuditIsLowCardinalityAndCarriesNoArguments(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["secret/dir/plan.md"] = []byte("hello")
	at := e.l2("acct_a")
	e.grant("acct_a", "fake/repo")
	secret := fakeSecret()
	// Three identical reads in one minute are one row with count 3.
	for range 3 {
		if sc, isErr := structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "Fake/Repo", "path": "secret/dir/plan.md"})); isErr {
			t.Fatalf("read: %v", sc)
		}
	}
	// A refused repository is not recorded by name (a client could otherwise add rows of its own choosing).
	if code := errCode(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "other/private-" + strings.ToLower(secret[:8]), "path": "x"})); code != toolErrRepo {
		t.Fatalf("other repo: %s", code)
	}
	// Writes with sensitive content: the content is refused or kept, never audited.
	_ = e.call(at, ToolPutText, map[string]any{"rel_path": "secret/dir/notes.txt", "content": "token " + secret})
	_ = e.call(at, ToolPutText, map[string]any{"rel_path": "secret/dir/ok.txt", "content": "patch body text"})
	_ = e.call(at, ToolReportStatus, map[string]any{"state": "running", "summary": "summary body text"})
	// An unknown tool name is not kept as given.
	w := e.rpc(at, map[string]string{"MCP-Protocol-Version": "2025-11-25"}, map[string]any{"jsonrpc": "2.0", "id": 1,
		"method": "tools/call", "params": map[string]any{"name": "evil_" + secret, "arguments": map[string]any{}}})
	if w.Code != http.StatusOK {
		t.Fatalf("unknown tool: %d", w.Code)
	}
	e.freeze(true)
	_ = e.call(at, ToolReportStatus, map[string]any{"state": "running", "summary": "frozen body"})

	rows, err := e.store.db.Query(`SELECT minute_bucket, account_id, tool, code, repo, count FROM mcp_call_audit ORDER BY tool, code`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var bucket int64
		var acct, tool, code, repo string
		var n int
		if err := rows.Scan(&bucket, &acct, &tool, &code, &repo, &n); err != nil {
			t.Fatal(err)
		}
		if bucket != e.clock.Now().Truncate(time.Minute).UnixMilli() || acct != "acct_a" {
			t.Fatalf("row: %d %s", bucket, acct)
		}
		for _, v := range []string{tool, code, repo} {
			for _, bad := range []string{secret, "secret/dir", "plan.md", "notes.txt", "body", "patch", "private", "evil", at} {
				if strings.Contains(v, bad) {
					t.Fatalf("audit row carries %q: %s|%s|%s", bad, tool, code, repo)
				}
			}
		}
		if repo != "" && tool != ToolGHFileRead {
			t.Fatalf("repo recorded for %s", tool)
		}
		got[fmt.Sprintf("%s|%s|%s", tool, code, repo)] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		ToolGHFileRead + "|ok|fake/repo":               3,
		ToolGHFileRead + "|" + toolErrRepo + "|":       1,
		ToolPutText + "|" + toolErrBlocked + "|":       1,
		ToolPutText + "|ok|":                           1,
		ToolReportStatus + "|ok|":                      1,
		ToolReportStatus + "|" + CallFrozen + "|":      1,
		auditToolUnknown + "|" + CallUnknownTool + "|": 1,
	}
	if len(got) != len(want) {
		t.Fatalf("rows: %v", got)
	}
	for k, n := range want {
		if got[k] != n {
			t.Fatalf("%s: %d (all %v)", k, got[k], got)
		}
	}
	// The 24-hour summary, all accounts and filtered.
	s, err := e.store.CallAudit(context.Background(), e.clock.Now().Add(-24*time.Hour), nil)
	if err != nil || !s.Available || s.Total != 9 || s.OK != 5 || s.Frozen != 1 || s.Failed != 3 {
		t.Fatalf("summary: %+v %v", s, err)
	}
	if s.ByTool[0].Tool != ToolGHFileRead || s.ByTool[0].Count != 3 {
		t.Fatalf("busiest first: %+v", s.ByTool)
	}
	if s, err := e.store.CallAudit(context.Background(), e.clock.Now().Add(-24*time.Hour), []string{"acct_b"}); err != nil || s.Total != 0 {
		t.Fatalf("acct_b: %+v %v", s, err)
	}
	if s, err := e.store.CallAudit(context.Background(), e.clock.Now().Add(-24*time.Hour), []string{}); err != nil || s.Total != 0 {
		t.Fatalf("no accounts: %+v %v", s, err)
	}
}

func TestCallAuditKeptThirtyDays(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.gw.recordCall(ctx, "acct_a", ToolInboxPull, CallOK, "")
	e.clock.Add(29 * 24 * time.Hour)
	e.gw.recordCall(ctx, "acct_a", ToolInboxPull, CallOK, "")
	e.clock.Add(2 * 24 * time.Hour) // the first call is now 31 days old
	e.gw.AuditTick(ctx)
	var n, total int
	if err := e.store.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(count), 0) FROM mcp_call_audit`).Scan(&n, &total); err != nil || n != 1 || total != 1 {
		t.Fatalf("after prune: %d rows, %d calls, %v", n, total, err)
	}
	// Different minutes are different rows; the same minute adds up.
	e.clock.Add(time.Minute)
	e.gw.recordCall(ctx, "acct_a", ToolInboxPull, CallOK, "")
	e.gw.recordCall(ctx, "acct_a", ToolInboxPull, CallOK, "")
	if err := e.store.db.QueryRow(`SELECT COUNT(*), SUM(count) FROM mcp_call_audit`).Scan(&n, &total); err != nil || n != 2 || total != 3 {
		t.Fatalf("next minute: %d %d %v", n, total, err)
	}
}

func TestFreezeOldDatabaseWithoutTables(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	at := e.l2("acct_a")
	if _, err := e.store.db.Exec(`DROP TABLE mcp_gateway_freeze; DROP TABLE mcp_call_audit`); err != nil {
		t.Fatal(err)
	}
	f, err := e.store.GatewayFreeze(ctx)
	if err != nil || f.Available || f.Frozen {
		t.Fatalf("old database: %+v %v", f, err)
	}
	if _, _, err := e.store.SetGatewayFreeze(ctx, true, FreezeByOwner, "", e.clock.Now()); !errors.Is(err, ErrFreezeUnsupported) {
		t.Fatalf("freeze on an old database: %v", err)
	}
	// Writes and reads go on (nothing to enforce), the audit is skipped quietly.
	if sc, isErr := structured(t, e.call(at, ToolReportStatus, writeArgs[ToolReportStatus])); isErr {
		t.Fatalf("write on an old database: %v", sc)
	}
	if s, err := e.store.CallAudit(ctx, e.clock.Now().Add(-time.Hour), nil); err != nil || s.Available || s.Total != 0 {
		t.Fatalf("audit on an old database: %+v %v", s, err)
	}
	e.gw.AuditTick(ctx)
}

func TestFreezeUnreadableFailsClosed(t *testing.T) {
	e := newEnv(t)
	at := e.l2("acct_a")
	// A row the gateway cannot read (a type the scan refuses) is not "not frozen".
	if _, err := e.store.db.Exec(`UPDATE mcp_gateway_freeze SET frozen_at = 'garbage' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if code := errCode(t, e.call(at, ToolReportStatus, writeArgs[ToolReportStatus])); code != toolErrUnavailabe {
		t.Fatalf("unreadable freeze: %s", code)
	}
	if sc, isErr := structured(t, e.call(at, ToolInboxPull, map[string]any{})); isErr {
		t.Fatalf("read with an unreadable freeze: %v", sc)
	}
}

// A database written by the previous gateway (schema 6) gains both tables on the next open, not frozen.
func TestFreezeMigratesFromSchemaSix(t *testing.T) {
	path := filepath.Join(t.TempDir(), DBName)
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DROP TABLE mcp_gateway_freeze; DROP TABLE mcp_call_audit;
		ALTER TABLE mcp_status DROP COLUMN sequence; PRAGMA user_version = 6`); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	st, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if f, err := st.GatewayFreeze(context.Background()); err != nil || !f.Available || f.Frozen {
		t.Fatalf("after migration: %+v %v", f, err)
	}
	if s, err := st.CallAudit(context.Background(), time.Now().Add(-time.Hour), nil); err != nil || !s.Available {
		t.Fatalf("audit after migration: %+v %v", s, err)
	}
}
