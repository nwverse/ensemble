package mcpgw

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A fresh database has no gateway metadata; a started gateway writes its issuer, resource, version and token mode,
// the heartbeat moves updated_at, and a clean stop is recorded. Liveness follows the heartbeat's age.
func TestGatewayMetaLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.store.GatewayMeta(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fresh database: %v", err)
	}
	if err := e.store.PutGatewayMeta(ctx, GatewayMeta{Issuer: "ftp://x"}, e.clock.Now()); err == nil {
		t.Fatal("a bad issuer was stored")
	}
	start := e.clock.Now()
	if err := e.store.PutGatewayMeta(ctx, e.gw.Meta(), start); err != nil {
		t.Fatal(err)
	}
	m, err := e.store.GatewayMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m.Issuer != testIssuer || m.MCPURL() != testIssuer+"/mcp" || m.Version != "test" || m.HasGitHubROToken ||
		m.StartedAt != start.UnixMilli() || m.UpdatedAt != start.UnixMilli() || !m.Live(start) {
		t.Fatalf("meta %+v", m)
	}
	if m.Live(start.Add(MetaStaleAfter)) {
		t.Fatal("a stale heartbeat counts as live")
	}
	e.clock.Add(2 * time.Minute)
	if err := e.store.TouchGatewayMeta(ctx, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	m, _ = e.store.GatewayMeta(ctx)
	if m.UpdatedAt != e.clock.Now().UnixMilli() || m.StartedAt != start.UnixMilli() || !m.Live(start.Add(MetaStaleAfter)) {
		t.Fatalf("after heartbeat %+v", m)
	}
	// A missing row is said, so the heartbeat can write it whole again.
	if _, err := e.store.DB().Exec(`DELETE FROM mcp_gateway_meta`); err != nil {
		t.Fatal(err)
	}
	if err := e.store.TouchGatewayMeta(ctx, e.clock.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("touch without a row: %v", err)
	}
	if err := e.store.PutGatewayMeta(ctx, e.gw.Meta(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.store.StopGatewayMeta(ctx, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	m, _ = e.store.GatewayMeta(ctx)
	if m.StoppedAt == 0 || m.Live(e.clock.Now()) {
		t.Fatalf("after stop %+v", m)
	}
	// Nothing secret in what the extension reads.
	b, _ := json.Marshal(m)
	for _, w := range []string{"token\":\"", "secret", "hash"} {
		if strings.Contains(string(b), w) {
			t.Fatalf("meta carries %q: %s", w, b)
		}
	}
}

// RunHeartbeat writes the row at once (with the read-only token mode), refreshes it, and records the stop when its
// context ends.
func TestRunHeartbeat(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	clk := &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	gw, err := New(Config{Issuer: testIssuer, Store: st, Accounts: &fakeAccounts{m: map[string]bool{}}, Now: clk.Now,
		Version: "v9", Log: quietLog, GitHubToken: "github_pat_" + strings.Repeat("x", 40)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); gw.RunHeartbeat(ctx, 5*time.Millisecond) }()
	deadline := time.Now().Add(5 * time.Second)
	var m GatewayMeta
	for {
		m, err = st.GatewayMeta(context.Background())
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no metadata written")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !m.HasGitHubROToken || m.Version != "v9" || m.MCPURL() != testIssuer+"/mcp" {
		t.Fatalf("meta %+v", m)
	}
	clk.Add(time.Minute)
	for {
		m, _ = st.GatewayMeta(context.Background())
		if m.UpdatedAt == clk.Now().UnixMilli() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("heartbeat never moved: %+v", m)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The row deleted under a running gateway: the next heartbeat writes it whole again.
	if _, err := st.DB().Exec(`DELETE FROM mcp_gateway_meta`); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	for {
		m, err = st.GatewayMeta(context.Background())
		if err == nil && m.UpdatedAt == clk.Now().UnixMilli() && m.Issuer == testIssuer && m.HasGitHubROToken {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("heartbeat did not heal the deleted row: %+v %v", m, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	m, _ = st.GatewayMeta(context.Background())
	if m.StoppedAt == 0 || m.Live(clk.Now()) {
		t.Fatalf("stop not recorded: %+v", m)
	}
}

// PairedAccounts summarizes live families per account (count, highest tier, first and last use) and never shows a
// token; RevokeAccountTokens disconnects one account (families, access and refresh tokens, unused pairing codes)
// atomically and leaves the others and the allowlist alone.
func TestPairedAccountsAndRevoke(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if got, err := e.store.PairedAccounts(ctx, e.clock.Now()); err != nil || len(got) != 0 {
		t.Fatalf("none paired: %+v %v", got, err)
	}
	_, tokA1 := e.connect("acct_a", TierL0)
	e.clock.Add(time.Minute)
	clientA2, tokA2 := e.connect("acct_a", TierL2)
	_, tokB := e.connect("acct_b", TierL1)
	e.clock.Add(time.Minute)
	// A refresh on acct_a's second family moves its last use.
	w, _ := e.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokA2["refresh_token"].(string)},
		"client_id": {clientA2}, "resource": {testIssuer + "/mcp"}})
	if w.Code != 200 {
		t.Fatalf("refresh %d", w.Code)
	}
	if err := e.store.GrantRepo(ctx, "acct_a", "octo/repo", e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	pending := e.pair("acct_a", TierL1)

	got, err := e.store.PairedAccounts(ctx, e.clock.Now())
	if err != nil || len(got) != 2 {
		t.Fatalf("paired %+v %v", got, err)
	}
	a, b := got[0], got[1]
	if a.AccountID != "acct_a" || a.Families != 2 || a.Tier != TierL2 || a.LastUsedAt != e.clock.Now().UnixMilli() ||
		a.CreatedAt >= a.LastUsedAt || a.ExpiresAt <= a.LastUsedAt {
		t.Fatalf("acct_a %+v", a)
	}
	if b.AccountID != "acct_b" || b.Families != 1 || b.Tier != TierL1 {
		t.Fatalf("acct_b %+v", b)
	}
	raw, _ := json.Marshal(got)
	for _, tok := range []any{tokA1["access_token"], tokA1["refresh_token"], tokA2["access_token"], tokB["refresh_token"]} {
		if strings.Contains(string(raw), tok.(string)) {
			t.Fatal("a token in the summary")
		}
	}
	if strings.Contains(string(raw), "fam_") || strings.Contains(string(raw), "hash") {
		t.Fatalf("an id or hash in the summary: %s", raw)
	}

	res, err := e.store.RevokeAccountTokens(ctx, "acct_a", e.clock.Now())
	if err != nil || res.Families != 2 || res.PairTickets != 1 {
		t.Fatalf("revoke %+v %v", res, err)
	}
	if res2, err := e.store.RevokeAccountTokens(ctx, "acct_a", e.clock.Now()); err != nil || res2.Families != 0 {
		t.Fatalf("revoke again %+v %v", res2, err)
	}
	if _, err := e.store.RevokeAccountTokens(ctx, "", e.clock.Now()); err == nil {
		t.Fatal("an empty account was accepted")
	}
	// acct_a's access tokens and refresh tokens no longer work; acct_b's still do.
	for _, tok := range []map[string]any{tokA1, tokA2} {
		if _, err := e.store.accessToken(ctx, tok["access_token"].(string), e.clock.Now()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("acct_a access token still valid: %v", err)
		}
	}
	if _, err := e.store.accessToken(ctx, tokB["access_token"].(string), e.clock.Now()); err != nil {
		t.Fatalf("acct_b access token: %v", err)
	}
	var unrevoked int
	if err := e.store.DB().QueryRow(`SELECT COUNT(*) FROM mcp_tokens t JOIN mcp_token_families f ON f.family_id = t.family_id
		WHERE f.account_id = 'acct_a' AND t.revoked_at IS NULL`).Scan(&unrevoked); err != nil || unrevoked != 0 {
		t.Fatalf("acct_a tokens left unrevoked: %d %v", unrevoked, err)
	}
	// The pairing code issued before the disconnect cannot be used.
	if _, _, err := e.store.ConsumePair(ctx, pending.Code, e.clock.Now()); !errors.Is(err, ErrPairInvalid) {
		t.Fatalf("pending code still works: %v", err)
	}
	got, _ = e.store.PairedAccounts(ctx, e.clock.Now())
	if len(got) != 1 || got[0].AccountID != "acct_b" {
		t.Fatalf("after revoke %+v", got)
	}
	if ok, _ := e.store.RepoAllowed(ctx, "acct_a", "octo/repo"); !ok {
		t.Fatal("the allowlist was touched")
	}
	// Expired families do not count.
	if got, _ := e.store.PairedAccounts(ctx, e.clock.Now().Add(RefreshIdle+time.Hour)); len(got) != 0 {
		t.Fatalf("expired families listed: %+v", got)
	}
}

// CancelPair spends an unused ticket once.
func TestCancelPair(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p := e.pair("acct_a", TierL2)
	if ok, err := e.store.CancelPair(ctx, p.TicketID, e.clock.Now()); !ok || err != nil {
		t.Fatalf("cancel %v %v", ok, err)
	}
	if ok, _ := e.store.CancelPair(ctx, p.TicketID, e.clock.Now()); ok {
		t.Fatal("cancelled twice")
	}
	if _, _, err := e.store.ConsumePair(ctx, p.Code, e.clock.Now()); !errors.Is(err, ErrPairInvalid) {
		t.Fatalf("cancelled code works: %v", err)
	}
}
