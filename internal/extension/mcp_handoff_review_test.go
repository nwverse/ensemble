package extension

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/mcpgw"
	"github.com/nwverse/ensemble/internal/protocol"
)

const testSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// artifact writes an artifact row for the source account, as the gateway would.
func (fx *handoffFixture) artifact(t *testing.T, id, name, kind, sha, report string) {
	t.Helper()
	if _, err := fx.st.DB().Exec(`INSERT INTO mcp_artifacts (artifact_id, account_id, client_id, task_id, kind, name, size_bytes,
		stored_bytes, sha256, report, created_at) VALUES (?, ?, 'cl_test', '', ?, ?, 1234, 1234, ?, ?, ?)`, id, fx.src, kind, name,
		sha, report, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

func (fx *handoffFixture) requestWith(t *testing.T, key string, arts []string) mcpgw.Handoff {
	t.Helper()
	now := time.Now()
	src := mcpgw.EnvelopeSource{AccountID: fx.src, ClientID: "cl_test", Tool: "ensemble_request_handoff"}
	h, _, err := fx.st.RequestHandoff(context.Background(), mcpgw.Handoff{AccountID: fx.src, ClientID: "cl_test",
		Intent: mcpgw.Wrap(src, "continue", now), Summary: mcpgw.Wrap(src, "summary", now), ArtifactIDs: arts,
		IdempotencyKey: key}, now)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// P1-4: approving needs a target the assistant may send to and a source that is still active and handed over;
// denying always works; the audit names both accounts.
func TestHandoffResolveAccountLevels(t *testing.T) {
	fx := newHandoffFixture(t)
	ctx := context.Background()
	h := fx.request(t, "k1", "summary")
	// A "read" target cannot receive work.
	setControl(t, fx.club, fx.dst, core.ControlRead)
	if _, err := fx.describe(h.HandoffID, "allow", h.Fingerprint, fx.dst, true); err == nil || !strings.Contains(err.Error(), "只读") {
		t.Fatalf("read target: %v", err)
	}
	if _, err := fx.do(h.HandoffID, "allow", h.Fingerprint, fx.dst, true); err == nil {
		t.Fatal("read target approved")
	}
	setControl(t, fx.club, fx.dst, core.ControlConfirm)
	// A paused or switched-off source cannot have its hand-off approved.
	if err := fx.space.Store().UpdateAccount(ctx, fx.src, storeStatus(protocol.AccountPaused, ""), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.describe(h.HandoffID, "allow", h.Fingerprint, fx.dst, true); err == nil || !strings.Contains(err.Error(), "来源账号") {
		t.Fatalf("paused source: %v", err)
	}
	if err := fx.space.Store().UpdateAccount(ctx, fx.src, storeStatus(protocol.AccountActive, ""), 1); err != nil {
		t.Fatal(err)
	}
	setControl(t, fx.club, fx.src, core.ControlOff)
	if _, err := fx.do(h.HandoffID, "allow", h.Fingerprint, fx.dst, true); err == nil {
		t.Fatal("hand-off of a switched-off source approved")
	}
	// Denying still clears it.
	if _, err := fx.do(h.HandoffID, "deny", h.Fingerprint, "", true); err != nil {
		t.Fatalf("deny with the source off: %v", err)
	}
	// An approval with both accounts usable is audited with both.
	setControl(t, fx.club, fx.src, core.ControlConfirm)
	h2 := fx.request(t, "k2", "summary two")
	if _, err := fx.do(h2.HandoffID, "allow", h2.Fingerprint, fx.dst, true); err != nil {
		t.Fatal(err)
	}
	var audited bool
	for _, e := range fx.space.AuditEntries() {
		if e.Tool == toolHandoffResolve && e.Reason == "mcp_handoff_confirmed_by_owner:allow" {
			audited = e.AccountID == fx.src && e.TargetAccountID == fx.dst
		}
	}
	if !audited {
		t.Fatalf("audit lacks source and target: %+v", fx.space.AuditEntries())
	}
}

// P1-5: the list, the event and the card show what is attached, cleaned, with its warnings; a changed artifact
// invalidates the fingerprint.
func TestHandoffShowsArtifactMetadata(t *testing.T) {
	fx := newHandoffFixture(t)
	ctx := context.Background()
	fx.artifact(t, "art_plan", "plan\u202e\ntxt.md", mcpgw.KindText, testSHA, `{}`)
	fx.artifact(t, "art_zip", "bundle.zip", mcpgw.KindArchive, strings.Repeat("f", 64),
		`{"files":3,"bytes":10,"quarantined":[".vscode.quarantined/settings.json"],"secret_kinds":["github_token"]}`)
	h := fx.requestWith(t, "k1", []string{"art_plan", "art_zip"})
	if !strings.HasPrefix(h.Fingerprint, "hf2_") {
		t.Fatalf("fingerprint %s", h.Fingerprint)
	}
	// The list.
	res, err := fx.tools.handoffList(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Handoffs []handoffView `json:"handoffs"`
	}
	if err := json.Unmarshal([]byte(res.Text), &out); err != nil || len(out.Handoffs) != 1 {
		t.Fatalf("list: %v %s", err, res.Text)
	}
	d := out.Handoffs[0].ArtifactDetails
	if len(d) != 2 || d[0].Name != "plantxt.md" || d[0].SHA256Prefix != testSHA[:12] || d[0].SizeBytes != 1234 || d[0].Quarantined ||
		!d[1].Quarantined || len(d[1].SecretKinds) != 1 || d[1].Kind != mcpgw.KindArchive {
		t.Fatalf("artifact details: %+v", d)
	}
	// The card.
	card, err := fx.describe(h.HandoffID, "allow", h.Fingerprint, fx.dst, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"plantxt.md", testSHA[:12], "bundle.zip", "被隔离", "github_token", "1234 字节"} {
		if !strings.Contains(card.Summary, want) {
			t.Errorf("card lacks %q:\n%s", want, card.Summary)
		}
	}
	if strings.ContainsRune(card.Summary, '\u202e') {
		t.Fatal("bidi override reached the card")
	}
	// The event the owner is woken with.
	fx.watch.evaluate(ctx)
	fx.mu.Lock()
	body := ""
	if len(fx.events) > 0 {
		body = fx.events[0].Body
	}
	fx.mu.Unlock()
	if !strings.Contains(body, "bundle.zip") || !strings.Contains(body, "github_token") {
		t.Fatalf("event body: %s", body)
	}
	// The artifact changes after the card: the yes is refused.
	if _, err := fx.st.DB().Exec(`UPDATE mcp_artifacts SET sha256 = ? WHERE artifact_id = 'art_plan'`, strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.do(h.HandoffID, "allow", h.Fingerprint, fx.dst, true); err == nil || !strings.Contains(err.Error(), "handoff_fingerprint") {
		t.Fatalf("changed artifact approved: %v", err)
	}
	if got, _ := fx.st.Handoff(ctx, h.HandoffID); got.Status != mcpgw.HandoffPending {
		t.Fatalf("status %s", got.Status)
	}
	// A removed artifact shows as missing.
	if _, err := fx.st.DB().Exec(`DELETE FROM mcp_artifacts WHERE artifact_id = 'art_zip'`); err != nil {
		t.Fatal(err)
	}
	got, _ := fx.st.Handoff(ctx, h.HandoffID)
	if v := handoffArtifacts(ctx, fx.st, got); len(v) != 2 || !v[1].Missing {
		t.Fatalf("missing artifact: %+v", v)
	}
}

func TestCleanName(t *testing.T) {
	if got := cleanName("a\x00b\x1b[31m\u200bc\u202e.txt"); got != "ab[31mc.txt" {
		t.Fatalf("%q", got)
	}
	if got := cleanName(strings.Repeat("长", 100)); len([]rune(got)) != maxArtifactNameRunes {
		t.Fatalf("not clipped: %d", len([]rune(got)))
	}
}
