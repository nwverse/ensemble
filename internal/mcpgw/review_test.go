package mcpgw

// Regression tests for the architecture review of the gateway: CSP on the authorize page, registry reclaim, upload
// deadlines and ticket accounting, refresh grace, resource defaults, read-only accounts and artifact-bound hand-off
// fingerprints.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// P0-1: the authorize form may post to the gateway and be redirected to exactly the checked callback origin.
func TestAuthorizeCSPAllowsExactCallbackOrigin(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.register(testRedirect, "none")
	want := "default-src 'none'; style-src 'unsafe-inline'; form-action 'self' https://claude.ai; base-uri 'none'; frame-ancestors 'none'"
	w := e.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+e.defaultAuth(id).values().Encode(), nil))
	if w.Code != 200 || w.Header().Get("Content-Security-Policy") != want {
		t.Fatalf("authorize page CSP: %d %q", w.Code, w.Header().Get("Content-Security-Policy"))
	}
	// The POST that answers with the 302 carries it too, and the redirect goes where form-action allows.
	p := e.pair("acct_a", TierL0)
	w, q := e.authorize(e.defaultAuth(id), p.Code)
	if w.Code != http.StatusFound || q.Get("code") == "" || w.Header().Get("Content-Security-Policy") != want {
		t.Fatalf("authorize POST: %d %q", w.Code, w.Header().Get("Content-Security-Policy"))
	}
	if loc, _ := url.Parse(w.Header().Get("Location")); loc.Scheme+"://"+loc.Host != "https://claude.ai" {
		t.Fatalf("redirected to %s", loc)
	}
	// A wrong pairing code re-renders the form with the same policy.
	w, _ = e.authorize(e.defaultAuth(id), "WRONG-CODE")
	if w.Code != http.StatusUnauthorized || w.Header().Get("Content-Security-Policy") != want {
		t.Fatalf("retry form CSP: %d %q", w.Code, w.Header().Get("Content-Security-Policy"))
	}
	// An unregistered redirect never widens it; nor does any other endpoint.
	a := e.defaultAuth(id)
	a.redirect = "https://chatgpt.com/cb"
	w = e.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+a.values().Encode(), nil))
	if w.Code != 400 || w.Header().Get("Content-Security-Policy") != baseCSP {
		t.Fatalf("unregistered redirect CSP: %d %q", w.Code, w.Header().Get("Content-Security-Policy"))
	}
	w = e.do(httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	if csp := w.Header().Get("Content-Security-Policy"); csp != baseCSP || strings.Contains(csp, "claude.ai") {
		t.Fatalf("metadata CSP: %q", csp)
	}
	if got := authorizeCSP("https://claude.ai:443/cb"); !strings.Contains(got, "form-action 'self' https://claude.ai:443;") || strings.Contains(got, "gemini.google.com") {
		t.Fatalf("explicit port: %q", got)
	}
	for _, host := range []string{
		"oauth-redirect.googleusercontent.com",
		"oauth-redirect-sandbox.googleusercontent.com",
		"oauth-redirect-test.googleusercontent.com",
	} {
		got := authorizeCSP("https://" + host + "/r/x")
		want := "form-action 'self' https://" + host + " https://gemini.google.com;"
		if !strings.Contains(got, want) {
			t.Fatalf("google redirector %s CSP: %q, want substring %q", host, got, want)
		}
	}
}

// P0-2: unauthenticated registration cannot fill the registry for good.
func TestRegisterReclaimsOrphanClients(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	now := e.clock.Now()
	n := 0
	reg := func(created time.Time) string {
		n++
		id := fmt.Sprintf("cli_fill_%04d", n)
		if err := e.store.registerClient(ctx, Client{ClientID: id, AuthMethod: "none", RedirectURIs: []string{testRedirect},
			CreatedAt: created.UnixMilli()}, maxClients, created); err != nil {
			t.Fatalf("fill %d: %v", n, err)
		}
		return id
	}
	exists := func(id string) bool { _, err := e.store.client(ctx, id); return err == nil }
	liveFamily := func(client string) {
		if _, err := e.store.db.ExecContext(ctx, `INSERT INTO mcp_token_families (family_id, client_id, account_id, tier, resource,
			created_at, expires_at) VALUES (?, ?, 'acct_a', 'L0', ?, ?, ?)`, "fam_"+client, client, e.gw.resource, now.UnixMilli(),
			now.Add(RefreshIdle).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	// Step 1: an orphan older than orphanAfter goes; one with a live family, one with an unexpired code and a fresh one
	// stay.
	old := now.Add(-(orphanAfter + time.Hour))
	orphan, paired, pairing := reg(old), reg(old), reg(old)
	liveFamily(paired)
	if err := e.store.putAuthCode(ctx, "hash_pairing", authCode{ClientID: pairing, RedirectURI: testRedirect, Challenge: "c",
		Resource: e.gw.resource, AccountID: "acct_a", Tier: TierL0, ExpiresAt: now.Add(time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	fresh := reg(now)
	if _, _, w := e.register(testRedirect, "none"); w.Code != http.StatusCreated {
		t.Fatalf("register: %d", w.Code)
	}
	if exists(orphan) || !exists(paired) || !exists(pairing) || !exists(fresh) {
		t.Fatalf("reclaim: orphan=%v paired=%v pairing=%v fresh=%v", exists(orphan), exists(paired), exists(pairing), exists(fresh))
	}
	// Step 2: full of fresh clients with no tokens: the oldest is evicted and registration still works.
	for c, _ := e.store.countClients(ctx); c < maxClients; c, _ = e.store.countClients(ctx) {
		reg(now)
	}
	if _, _, w := e.register(testRedirect, "none"); w.Code != http.StatusCreated {
		t.Fatalf("register into a full registry of idle clients: %d %s", w.Code, w.Body.String())
	}
	if c, _ := e.store.countClients(ctx); c != maxClients {
		t.Fatalf("registry holds %d", c)
	}
	if !exists(paired) {
		t.Fatal("a client with a live token family was evicted")
	}
	// Only when every client holds a live token family is it full.
	rows, err := e.store.db.QueryContext(ctx, `SELECT client_id FROM mcp_clients WHERE client_id NOT IN (SELECT client_id FROM mcp_token_families)`)
	if err != nil {
		t.Fatal(err)
	}
	var idle []string
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		idle = append(idle, id)
	}
	rows.Close()
	for _, id := range idle {
		liveFamily(id)
	}
	e.clock.Add(time.Hour) // past the per-peer registration limit window
	if _, _, w := e.register(testRedirect, "none"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("all clients hold tokens: %d", w.Code)
	}
	// A family that is revoked no longer holds its client.
	if _, err := e.store.db.ExecContext(ctx, `UPDATE mcp_token_families SET revoked_at = ? WHERE client_id = ?`, now.UnixMilli(), paired); err != nil {
		t.Fatal(err)
	}
	if _, _, w := e.register(testRedirect, "none"); w.Code != http.StatusCreated || exists(paired) {
		t.Fatalf("revoked family's client not reclaimed: %d %v", w.Code, exists(paired))
	}
}

// P0-3: a claimed ticket keeps its place among the open tickets until uploadingHold, and stale parts are swept.
func TestUploadingTicketsCountAndStalePartsSwept(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	at := e.l1("acct_a")
	var urls []string
	for i := 0; i < maxPendingTickets; i++ {
		urls = append(urls, e.ticket(at, "s.bin", []byte("x"))["upload_url"].(string))
	}
	// Claiming one (an upload in progress) does not free a place.
	if _, err := e.store.claimTicket(ctx, strings.TrimPrefix(urls[0], testIssuer+"/upload/"), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if c := errCode(t, e.call(at, ToolUploadTicket, map[string]any{"filename": "s.bin", "size_bytes": 1, "sha256": sum(nil)})); c != toolErrQuota {
		t.Fatalf("11th ticket while one uploads: %s", c)
	}
	// Past uploadingHold (and the pending tickets' TTL) the crashed upload stops counting.
	if uploadingHold != 15*time.Minute || uploadingHold <= uploadReadTimeout {
		t.Fatalf("uploadingHold %v must be 15 minutes and outlast the %v read deadline", uploadingHold, uploadReadTimeout)
	}
	e.clock.Add(uploadingHold + time.Second)
	if _, isErr := structured(t, e.call(at, ToolUploadTicket, map[string]any{"filename": "s.bin", "size_bytes": 1, "sha256": sum(nil)})); isErr {
		t.Fatal("ticket refused after the hold lapsed")
	}
	// A restart sweeps .part files older than uploadingHold and keeps newer ones.
	incoming := filepath.Join(e.gw.cfg.StagingDir, ".incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		t.Fatal(err)
	}
	stale, live, other := filepath.Join(incoming, "upt_old.part"), filepath.Join(incoming, "upt_new.part"), filepath.Join(incoming, "keep.txt")
	for _, p := range []string{stale, live, other} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := e.clock.Now()
	_ = os.Chtimes(stale, now.Add(-uploadingHold-time.Minute), now.Add(-uploadingHold-time.Minute))
	_ = os.Chtimes(live, now.Add(-time.Minute), now.Add(-time.Minute))
	_ = os.Chtimes(other, now.Add(-24*time.Hour), now.Add(-24*time.Hour))
	if _, err := New(Config{Issuer: testIssuer, Store: e.store, Accounts: e.accts, StagingDir: e.gw.cfg.StagingDir,
		Now: e.clock.Now, Log: quietLog}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale part kept")
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatal("live part removed")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("a non-part file removed")
	}
}

// P0-3: a client that stops sending its body is cut off by the read deadline (here shortened), on a real server.
func TestRequestBodyReadDeadlines(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	body := []byte("0123456789")
	tk := e.ticket(at, "slow.bin", body)
	oldUp, oldSmall := uploadReadTimeout, smallReadTimeout
	uploadReadTimeout, smallReadTimeout = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { uploadReadTimeout, smallReadTimeout = oldUp, oldSmall })
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	slow := func(path, method, ctype string, size int) (time.Duration, string) {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		start := time.Now()
		fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: x\r\nContent-Type: %s\r\nContent-Length: %d\r\nAuthorization: Bearer %s\r\n\r\n%s",
			method, path, ctype, size, at, "0123")
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		resp, _ := io.ReadAll(conn) // the server answers or closes once the deadline passes
		return time.Since(start), string(resp)
	}
	took, _ := slow(strings.TrimPrefix(tk["upload_url"].(string), testIssuer), http.MethodPut, "application/octet-stream", len(body))
	if took > 5*time.Second {
		t.Fatalf("stalled upload held for %v", took)
	}
	// The ticket was spent (failed), not left uploading.
	var status string
	if err := e.store.db.QueryRow(`SELECT status FROM mcp_upload_tickets WHERE ticket_id = ?`, tk["ticket_id"]).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("ticket after a stalled upload: %q %v", status, err)
	}
	if took, _ := slow("/mcp", http.MethodPost, "application/json", 100); took > 5*time.Second {
		t.Fatalf("stalled /mcp body held for %v", took)
	}
	if took, _ := slow("/oauth/token", http.MethodPost, "application/x-www-form-urlencoded", 100); took > 5*time.Second {
		t.Fatalf("stalled /oauth body held for %v", took)
	}
}

// P1-1: a rotated refresh token answers one grace retry only, and the retry spends its sibling successor, so a
// thief racing the owner always ends in a family revocation.
func TestRefreshGraceOnceAndSiblingsSpent(t *testing.T) {
	e := newEnv(t)
	id, tok := e.connect("acct_a", TierL0)
	rt1 := tok["refresh_token"].(string)
	refresh := func(rt string) (int, string, string) {
		w, m := e.tokenReq(refreshForm(id, rt))
		r, _ := m["refresh_token"].(string)
		a, _ := m["access_token"].(string)
		return w.Code, r, a
	}
	// A lost response: the retry gets a working pair, and the chain goes on.
	_, rt2, _ := refresh(rt1)
	e.clock.Add(10 * time.Second)
	c, rt3, _ := refresh(rt1)
	if c != 200 {
		t.Fatalf("grace retry: %d", c)
	}
	c, rt4, _ := refresh(rt3)
	if c != 200 {
		t.Fatalf("chain after the retry: %d", c)
	}
	_ = rt4
	// The successor of the lost response (rt2) is spent: presenting it is reuse and revokes everything.
	if c, _, _ := refresh(rt2); c != 400 {
		t.Fatalf("sibling successor accepted: %d", c)
	}
	if c, _, _ := refresh(rt4); c != 400 {
		t.Fatal("family survived a sibling's reuse")
	}

	// A second grace retry of the same token is reuse, even inside the 60 s.
	id2, tok2 := e.connect("acct_a", TierL0)
	id = id2
	r1 := tok2["refresh_token"].(string)
	_, _, _ = refresh(r1)
	c, r3, a3 := refresh(r1)
	if c != 200 {
		t.Fatalf("first retry: %d", c)
	}
	if c, _, _ := refresh(r1); c != 400 {
		t.Fatalf("second retry within the grace: %d", c)
	}
	if c, _, _ := refresh(r3); c != 400 {
		t.Fatal("family survived a second retry")
	}
	if e.rpc(a3, nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}).Code != 401 {
		t.Fatal("access token of the revoked family still works")
	}
}

// P1-2: resource may be absent or the issuer's root (both bind /mcp); other targets and user info are refused.
func TestAuthorizeResourceDefaults(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.register(testRedirect, "none")
	for _, res := range []string{"", testIssuer, testIssuer + "/", "https://GW.example.test:443/mcp", "https://gw.example.test:443"} {
		a := e.defaultAuth(id)
		a.resource = res
		p := e.pair("acct_a", TierL0)
		w, q := e.authorize(a, p.Code)
		if w.Code != http.StatusFound || q.Get("code") == "" {
			t.Fatalf("resource %q: %d %v", res, w.Code, q)
		}
		form := url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "client_id": {id},
			"redirect_uri": {testRedirect}, "code_verifier": {testVerifier}}
		if res != "" {
			form.Set("resource", res)
		}
		w, m := e.tokenReq(form)
		if w.Code != 200 {
			t.Fatalf("token for resource %q: %v", res, m)
		}
		// The token is bound to /mcp.
		if e.rpc(m["access_token"].(string), nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}).Code != 200 {
			t.Fatalf("token for resource %q does not reach /mcp", res)
		}
	}
	for raw, want := range map[string]string{
		"https://gw.example.test:443/mcp/": testIssuer + "/mcp",
		"HTTPS://GW.EXAMPLE.TEST/mcp":      testIssuer + "/mcp",
		"https://u:p@gw.example.test/mcp":  "",
		"https://gw.example.test:8443/mcp": "https://gw.example.test:8443/mcp",
		"https://gw.example.test/mcp?x=1":  "",
	} {
		if got := canonicalResource(raw); got != want {
			t.Errorf("canonicalResource(%q) = %q, want %q", raw, got, want)
		}
	}
	for _, bad := range []string{"https://other.example/mcp", testIssuer + "/admin", "https://user@gw.example.test/mcp", "https://gw.example.test:8443/mcp"} {
		a := e.defaultAuth(id)
		a.resource = bad
		w := e.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+a.values().Encode(), nil))
		u, _ := url.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusFound || u.Query().Get("error") != "invalid_target" {
			t.Errorf("resource %q: %d %v", bad, w.Code, u)
		}
	}
}

// P1-3: the gateway database checkpoints its WAL every 256 pages.
func TestStoreWALAutocheckpoint(t *testing.T) {
	e := newEnv(t)
	var mode string
	var pages int
	if err := e.store.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode %q %v", mode, err)
	}
	if err := e.store.db.QueryRow(`PRAGMA wal_autocheckpoint`).Scan(&pages); err != nil || pages != 256 {
		t.Fatalf("wal_autocheckpoint %d %v", pages, err)
	}
}

// P1-4: an account at "read" pairs and reads, and nothing it does writes.
func TestReadOnlyAccountOnlyReads(t *testing.T) {
	e := newEnv(t)
	at := e.l2("acct_a")
	body := []byte("bytes")
	tk := e.ticket(at, "a.txt", body) // issued while the account could still write
	e.accts.setReadOnly("acct_a", true)
	for _, tool := range []string{ToolInboxPull} {
		if _, isErr := structured(t, e.call(at, tool, map[string]any{})); isErr {
			t.Fatalf("%s refused for a read account", tool)
		}
	}
	if c := errCode(t, e.call(at, ToolContextGet, map[string]any{"ref_id": "ctx_none"})); c == toolErrReadOnly {
		t.Fatal("context_get refused as a write")
	}
	for tool, args := range map[string]map[string]any{
		ToolReportStatus:   {"state": "running", "summary": "s"},
		ToolPutText:        {"rel_path": "a.md", "content": "x"},
		ToolUploadTicket:   {"filename": "a.bin", "size_bytes": 1, "sha256": sum(nil)},
		ToolRequestHandoff: {"intent": "i", "summary": "s", "idempotency_key": "k"},
	} {
		if c := errCode(t, e.call(at, tool, args)); c != toolErrReadOnly {
			t.Errorf("%s for a read account: %s", tool, c)
		}
	}
	if w := e.put(tk["upload_url"].(string), bytes.NewReader(body), int64(len(body))); w.Code != http.StatusForbidden {
		t.Fatalf("upload for a read account: %d", w.Code)
	}
	// It may still pair and refresh.
	_, tok := e.connect("acct_a", TierL0)
	if c, _ := e.tokenReq(refreshForm(mustClient(t, e, tok), tok["refresh_token"].(string))); c.Code != 200 {
		t.Fatalf("refresh for a read account: %d", c.Code)
	}
	// Back at confirm or above, it writes again.
	e.accts.setReadOnly("acct_a", false)
	if _, isErr := structured(t, e.call(at, ToolReportStatus, map[string]any{"state": "running", "summary": "s"})); isErr {
		t.Fatal("status refused after leaving read")
	}
}

// mustClient finds the client a token pair was issued to.
func mustClient(t *testing.T, e *env, tok map[string]any) string {
	t.Helper()
	tk, err := e.store.accessToken(context.Background(), tok["access_token"].(string), e.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return tk.ClientID
}

// P1-5: the fingerprint covers each attached artifact's id and SHA-256.
func TestHandoffFingerprintCoversArtifacts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	at := e.l2("acct_a")
	art, _ := structured(t, e.call(at, ToolPutText, map[string]any{"rel_path": "plan.md", "content": "the plan"}))
	artID := art["artifact_id"].(string)
	sc, _ := structured(t, e.call(at, ToolRequestHandoff, map[string]any{"intent": "continue", "summary": "s",
		"artifact_ids": []string{artID}, "idempotency_key": "k"}))
	h, err := e.store.Handoff(ctx, sc["handoff_id"].(string))
	if err != nil || len(h.Artifacts) != 1 || h.Artifacts[0].ArtifactID != artID || h.Artifacts[0].SHA256 != sum([]byte("the plan")) {
		t.Fatalf("artifacts: %+v %v", h.Artifacts, err)
	}
	if !strings.HasPrefix(h.Fingerprint, "hf2_") || HandoffFingerprint(h) != h.Fingerprint {
		t.Fatalf("fingerprint: %s", h.Fingerprint)
	}
	other := h
	other.Artifacts = []HandoffArtifact{{ArtifactID: artID, SHA256: sum([]byte("other"))}}
	if HandoffFingerprint(other) == h.Fingerprint {
		t.Fatal("the artifact's digest is not covered")
	}
	// The artifact changes under the request: the owner's yes no longer applies.
	if _, err := e.store.db.ExecContext(ctx, `UPDATE mcp_artifacts SET sha256 = ? WHERE artifact_id = ?`, sum([]byte("evil")), artID); err != nil {
		t.Fatal(err)
	}
	h2, _ := e.store.Handoff(ctx, h.HandoffID)
	if HandoffFingerprint(h2) == h2.Fingerprint {
		t.Fatal("a changed artifact still matches")
	}
	if _, err := e.store.ResolveHandoff(ctx, Resolution{HandoffID: h.HandoffID, Fingerprint: h.Fingerprint, Approve: true,
		TargetAccountID: "acct_b"}, e.clock.Now()); !errors.Is(err, ErrHandoffChanged) {
		t.Fatalf("resolve after the artifact changed: %v", err)
	}
}
