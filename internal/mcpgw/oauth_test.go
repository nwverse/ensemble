package mcpgw

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestMetadata(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		w := e.do(httptest.NewRequest(http.MethodGet, p, nil))
		m := decode(t, w)
		if w.Code != 200 || m["resource"] != testIssuer+"/mcp" {
			t.Fatalf("%s: %d %v", p, w.Code, m)
		}
		if as, _ := m["authorization_servers"].([]any); len(as) != 1 || as[0] != testIssuer {
			t.Fatalf("authorization_servers: %v", m)
		}
	}
	w := e.do(httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	m := decode(t, w)
	if m["issuer"] != testIssuer || m["registration_endpoint"] != testIssuer+"/oauth/register" ||
		m["token_endpoint"] != testIssuer+"/oauth/token" || m["authorization_endpoint"] != testIssuer+"/oauth/authorize" {
		t.Fatalf("AS metadata: %v", m)
	}
	if ccm, _ := m["code_challenge_methods_supported"].([]any); len(ccm) != 1 || ccm[0] != "S256" {
		t.Fatalf("only S256: %v", m["code_challenge_methods_supported"])
	}
	if e.do(httptest.NewRequest(http.MethodGet, "/.well-known/openid-configuration", nil)).Code != 404 {
		t.Fatal("unknown well-known must be 404")
	}
}

// Only the four prefixes exist: nothing of the protocol server or the Web Hub.
func TestOnlyFourRoutePrefixes(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/", "/index.html", "/v1/spaces/default/status", "/v1/spaces/default/rpc", "/api/v1/notify",
		"/assets/app.js", "/mcpx", "/mcp/extra", "/oauthx", "/oauth/", "/oauth/revoke", "/upload"} {
		if w := e.do(httptest.NewRequest(http.MethodGet, p, nil)); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, want 404", p, w.Code)
		} else if p != "/mcp" && w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, w.Code)
		}
	}
}

func TestCheckIssuer(t *testing.T) {
	for _, ok := range []string{"https://mcp.example.com", "https://mcp.example.com/", "http://127.0.0.1:8790", "http://localhost:1"} {
		if _, err := CheckIssuer(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "mcp.example.com", "http://mcp.example.com", "https://mcp.example.com/base",
		"https://u:p@mcp.example.com", "https://mcp.example.com?x=1", "ftp://x"} {
		if _, err := CheckIssuer(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestRegistrationRedirectAllowList(t *testing.T) {
	e := newEnv(t)
	for _, ok := range []string{
		"https://claude.ai/api/mcp/auth_callback",
		"https://chatgpt.com/connector_platform_oauth_redirect",
		"https://oauth-redirect.googleusercontent.com/r/project",
		"https://oauth-redirect-sandbox.googleusercontent.com/r/project",
		"https://oauth-redirect-test.googleusercontent.com/a/project",
		"https://gemini.google.com/callback",
		"https://manus.im/oauth/callback?x=1",
		"https://claude.ai:443/cb",
	} {
		if _, _, w := e.register(ok, "none"); w.Code != http.StatusCreated {
			t.Errorf("%s: %d %s", ok, w.Code, w.Body.String())
		}
	}
	e.clock.Add(time.Hour)
	for _, bad := range []string{
		"https://evil.example/cb",
		"https://claude.ai.evil.example/cb",
		"https://evilclaude.ai/cb",
		"https://sub.claude.ai/cb",
		"https://www.chatgpt.com/cb",
		"http://claude.ai/cb",
		"https://claude.ai:8443/cb",
		"https://user@claude.ai/cb",
		"https://CLAUDE.AI/cb",
		"https://claude.ai./cb",
		"https://claude.ai/cb#frag",
		"http://127.0.0.1/cb",
		"https://google.com/cb",
	} {
		_, _, w := e.register(bad, "none")
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", bad, w.Code)
		}
	}
	// One bad URI among good ones refuses the whole registration.
	w := e.do(httptest.NewRequest(http.MethodPost, "/oauth/register",
		strings.NewReader(`{"redirect_uris":["https://claude.ai/cb","https://evil.example/cb"]}`)))
	if w.Code != http.StatusForbidden {
		t.Fatalf("mixed: %d", w.Code)
	}
	if n, _ := e.store.countClients(context.Background()); n != 8 {
		t.Fatalf("clients stored: %d", n)
	}
}

func TestRegistrationExtraHostAndMethods(t *testing.T) {
	e := newEnv(t)
	gw, err := New(Config{Issuer: testIssuer, Store: e.store, Accounts: e.accts, Now: e.clock.Now, Log: quietLog,
		ExtraRedirectHosts: []string{"agent.example.org"}})
	if err != nil {
		t.Fatal(err)
	}
	e.h = gw.Handler()
	if _, _, w := e.register("https://agent.example.org/cb", "client_secret_post"); w.Code != http.StatusCreated {
		t.Fatalf("extra host: %d", w.Code)
	}
	if _, _, w := e.register("https://sub.agent.example.org/cb", "none"); w.Code != http.StatusForbidden {
		t.Fatalf("extra host is exact: %d", w.Code)
	}
	if _, err := New(Config{Issuer: testIssuer, Store: e.store, Accounts: e.accts, ExtraRedirectHosts: []string{"*.example.org"}}); err == nil {
		t.Fatal("wildcard host accepted")
	}
	if _, _, w := e.register(testRedirect, "private_key_jwt"); w.Code != http.StatusBadRequest {
		t.Fatalf("unsupported method: %d", w.Code)
	}
	_, secret, w := e.register(testRedirect, "client_secret_basic")
	if w.Code != http.StatusCreated || !strings.HasPrefix(secret, "egw_cs_") {
		t.Fatalf("secret client: %d", w.Code)
	}
}

func TestAuthorizeValidation(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.register(testRedirect, "none")
	get := func(a authReq) *httptest.ResponseRecorder {
		return e.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+a.values().Encode(), nil))
	}
	if w := get(e.defaultAuth(id)); w.Code != 200 || !strings.Contains(w.Body.String(), "pair_code") {
		t.Fatalf("form: %d", w.Code)
	}
	// Bad client or redirect: shown, never redirected.
	a := e.defaultAuth("cli_unknown")
	if w := get(a); w.Code != 400 || w.Header().Get("Location") != "" {
		t.Fatalf("unknown client: %d", w.Code)
	}
	a = e.defaultAuth(id)
	a.redirect = "https://claude.ai/other"
	if w := get(a); w.Code != 400 || w.Header().Get("Location") != "" {
		t.Fatalf("unregistered redirect: %d", w.Code)
	}
	cases := map[string]func(*authReq){
		"invalid_request/no-pkce":   func(a *authReq) { a.challenge, a.method = "", "" },
		"invalid_request/plain":     func(a *authReq) { a.method = "plain"; a.challenge = testVerifier },
		"invalid_request/short":     func(a *authReq) { a.challenge = "abc" },
		"invalid_target/other":      func(a *authReq) { a.resource = "https://other.example/mcp" },
		"invalid_target/path":       func(a *authReq) { a.resource = testIssuer + "/other" },
		"invalid_target/userinfo":   func(a *authReq) { a.resource = "https://user@gw.example.test/mcp" },
		"invalid_request/statehuge": func(a *authReq) { a.state = strings.Repeat("s", maxStateBytes+1) },
	}
	for name, mut := range cases {
		a := e.defaultAuth(id)
		mut(&a)
		w := get(a)
		if w.Code != http.StatusFound {
			t.Errorf("%s: %d", name, w.Code)
			continue
		}
		u, _ := url.Parse(w.Header().Get("Location"))
		want, _, _ := strings.Cut(name, "/")
		if u.Query().Get("error") != want || u.Query().Get("iss") != testIssuer {
			t.Errorf("%s: %v", name, u.Query())
		}
	}
	// A trailing slash or case in the resource is the same resource.
	a = e.defaultAuth(id)
	a.resource = "HTTPS://GW.example.test/mcp/"
	if w := get(a); w.Code != 200 {
		t.Fatalf("canonical resource: %d", w.Code)
	}
}

// A state of well over 1200 characters comes back exactly, through the form and the redirect.
func TestLongStateNotTruncated(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.register(testRedirect, "none")
	a := e.defaultAuth(id)
	var b strings.Builder
	for b.Len() < 1500 {
		b.WriteString("eyJhbGciOi-_.~%+/=&?é中")
	}
	a.state = b.String()
	w := e.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+a.values().Encode(), nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `name="state"`) {
		t.Fatalf("form: %d", w.Code)
	}
	p := e.pair("acct_a", TierL0)
	_, q := e.authorize(a, p.Code)
	if q.Get("state") != a.state {
		t.Fatalf("state changed: %d vs %d", len(q.Get("state")), len(a.state))
	}
	if len(a.state) < 1200 {
		t.Fatal("test state too short")
	}
}

func TestPairingCodes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id, _, _ := e.register(testRedirect, "none")
	a := e.defaultAuth(id)
	p1 := e.pair("acct_a", TierL1)
	p2 := e.pair("acct_b", TierL0)
	if len(p1.Code) != 8+1+16 || p1.ExpiresAt.Sub(e.clock.Now()) != PairTTL {
		t.Fatalf("code shape: %q %v", p1.Code, p1.ExpiresAt)
	}
	// Four wrong secrets on ticket 1 do not affect ticket 2; a fifth burns ticket 1 only.
	wrong := p1.TicketID + "-" + strings.Repeat("0", 16)
	for i := 0; i < MaxPairAttempts; i++ {
		if w, _ := e.authorize(a, wrong); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d: %d", i, w.Code)
		}
	}
	if w, _ := e.authorize(a, p1.Code); w.Code != http.StatusUnauthorized {
		t.Fatalf("burnt ticket still works: %d", w.Code)
	}
	if _, q := e.authorize(a, strings.ToLower(p2.Code)); q.Get("code") == "" {
		t.Fatal("other ticket affected (or lower case refused)")
	}
	// One use.
	if w, _ := e.authorize(a, p2.Code); w.Code != http.StatusUnauthorized {
		t.Fatalf("reused: %d", w.Code)
	}
	// Ten minutes.
	p3 := e.pair("acct_a", TierL0)
	e.clock.Add(PairTTL)
	if _, _, err := e.store.ConsumePair(ctx, p3.Code, e.clock.Now()); err != ErrPairInvalid {
		t.Fatalf("expired ticket: %v", err)
	}
	// Only the hash is kept.
	var n int
	_ = e.store.DB().QueryRow(`SELECT COUNT(*) FROM mcp_pair_tickets WHERE code_hash = ?`, hashHex(p3.Code)).Scan(&n)
	if n != 1 || dbContains(t, e.store.DB(), p3.Code) {
		t.Fatal("pairing code stored in clear")
	}
	if _, err := e.store.IssuePair(ctx, "acct_a", Tier("L9"), e.clock.Now()); err == nil {
		t.Fatal("bad tier issued")
	}
}

func TestAuthorizeRefusesInactiveAccount(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.register(testRedirect, "none")
	e.accts.set("acct_a", false)
	_, q := e.authorize(e.defaultAuth(id), e.pair("acct_a", TierL0).Code)
	if q.Get("error") != "access_denied" || q.Get("code") != "" {
		t.Fatalf("inactive account paired: %v", q)
	}
}

func TestTokenExchangePKCEAndCodeRules(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.register(testRedirect, "none")
	code := func() string {
		_, q := e.authorize(e.defaultAuth(id), e.pair("acct_a", TierL0).Code)
		return q.Get("code")
	}
	base := func(c string) url.Values {
		return url.Values{"grant_type": {"authorization_code"}, "code": {c}, "client_id": {id}, "redirect_uri": {testRedirect},
			"code_verifier": {testVerifier}, "resource": {testIssuer + "/mcp"}}
	}
	// Wrong verifier: refused, and the code is burnt.
	c := code()
	f := base(c)
	f.Set("code_verifier", strings.Repeat("x", 43))
	if w, m := e.tokenReq(f); w.Code != 400 || m["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", w.Code, m)
	}
	if w, _ := e.tokenReq(base(c)); w.Code != 400 {
		t.Fatal("code survived a wrong verifier")
	}
	// Wrong redirect, wrong resource, other client.
	c = code()
	f = base(c)
	f.Set("redirect_uri", "https://claude.ai/other")
	if w, _ := e.tokenReq(f); w.Code != 400 {
		t.Fatal("redirect mismatch accepted")
	}
	c = code()
	f = base(c)
	f.Set("resource", "https://other.example/mcp")
	if w, m := e.tokenReq(f); w.Code != 400 || m["error"] != "invalid_target" {
		t.Fatalf("resource mismatch: %v", m)
	}
	other, _, _ := e.register(testRedirect, "none")
	f = base(c)
	f.Set("client_id", other)
	if w, _ := e.tokenReq(f); w.Code != 400 {
		t.Fatal("code redeemed by another client")
	}
	// Expired code.
	c = code()
	e.clock.Add(AuthCodeTTL)
	if w, _ := e.tokenReq(base(c)); w.Code != 400 {
		t.Fatal("expired code redeemed")
	}
	// Success, then reuse revokes what was issued.
	c = code()
	w, m := e.tokenReq(base(c))
	if w.Code != 200 || m["token_type"] != "Bearer" || m["scope"] != "ensemble:L0" {
		t.Fatalf("exchange: %d %v", w.Code, m)
	}
	access := m["access_token"].(string)
	if e.rpc(access, nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}).Code != 200 {
		t.Fatal("fresh token refused")
	}
	if w, _ := e.tokenReq(base(c)); w.Code != 400 {
		t.Fatal("code reused")
	}
	if e.rpc(access, nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}).Code != 401 {
		t.Fatal("tokens from a replayed code still work")
	}
}

func TestConfidentialClientAuth(t *testing.T) {
	e := newEnv(t)
	id, secret, _ := e.register(testRedirect, "client_secret_basic")
	_, q := e.authorize(e.defaultAuth(id), e.pair("acct_a", TierL0).Code)
	f := url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {testRedirect},
		"code_verifier": {testVerifier}}
	// No secret.
	f.Set("client_id", id)
	if w, m := e.tokenReq(f); w.Code != 401 || m["error"] != "invalid_client" {
		t.Fatalf("no secret: %d", w.Code)
	}
	f.Del("client_id")
	r := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(f.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetBasicAuth(id, secret)
	if w := e.do(r); w.Code != 200 {
		t.Fatalf("basic auth: %d %s", w.Code, w.Body.String())
	}
}

func dbContains(t *testing.T, db *sql.DB, needle string) bool {
	t.Helper()
	tables := []string{"mcp_clients", "mcp_pair_tickets", "mcp_auth_codes", "mcp_token_families", "mcp_tokens"}
	for _, tb := range tables {
		rows, err := db.Query(`SELECT * FROM ` + tb)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			_ = rows.Scan(ptrs...)
			for _, v := range vals {
				switch s := v.(type) {
				case string:
					if strings.Contains(s, needle) {
						rows.Close()
						return true
					}
				case []byte:
					if strings.Contains(string(s), needle) {
						rows.Close()
						return true
					}
				}
			}
		}
		rows.Close()
	}
	return false
}

// Tokens, codes and secrets exist only as SHA-256 hashes.
func TestOnlyHashesStored(t *testing.T) {
	e := newEnv(t)
	id, secret, _ := e.register(testRedirect, "client_secret_post")
	_, q := e.authorize(e.defaultAuth(id), e.pair("acct_a", TierL0).Code)
	code := q.Get("code")
	_, m := e.tokenReq(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {id}, "client_secret": {secret},
		"redirect_uri": {testRedirect}, "code_verifier": {testVerifier}})
	access, refresh := m["access_token"].(string), m["refresh_token"].(string)
	for name, s := range map[string]string{"secret": secret, "code": code, "access": access, "refresh": refresh} {
		if s == "" {
			t.Fatalf("%s empty", name)
		}
		if dbContains(t, e.store.DB(), s) {
			t.Errorf("%s stored in clear", name)
		}
	}
	for _, s := range []string{access, refresh} {
		var n int
		_ = e.store.DB().QueryRow(`SELECT COUNT(*) FROM mcp_tokens WHERE token_hash = ?`, hashHex(s)).Scan(&n)
		if n != 1 {
			t.Fatal("hash not stored")
		}
	}
}

func refreshForm(id, rt string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {id}, "resource": {testIssuer + "/mcp"}}
}

func TestRefreshRotationGraceAndReuse(t *testing.T) {
	e := newEnv(t)
	id, tok := e.connect("acct_a", TierL0)
	rt1 := tok["refresh_token"].(string)
	w, m := e.tokenReq(refreshForm(id, rt1))
	if w.Code != 200 {
		t.Fatalf("rotate: %v", m)
	}
	rt2, at2 := m["refresh_token"].(string), m["access_token"].(string)
	if rt2 == rt1 {
		t.Fatal("not rotated")
	}
	// Within the 60 s grace the old token answers again (a lost response retried), and rt2 stays valid.
	e.clock.Add(59 * time.Second)
	if w, m := e.tokenReq(refreshForm(id, rt1)); w.Code != 200 {
		t.Fatalf("grace: %v", m)
	}
	// Another client cannot use it.
	other, _, _ := e.register(testRedirect, "none")
	if w, _ := e.tokenReq(refreshForm(other, rt2)); w.Code != 400 {
		t.Fatal("refresh by another client")
	}
	// Resource bound.
	f := refreshForm(id, rt2)
	f.Set("resource", "https://other.example/mcp")
	if w, _ := e.tokenReq(f); w.Code != 400 {
		t.Fatal("refresh for another resource")
	}
	// Past the grace the old token is reuse: the whole family goes.
	e.clock.Add(2 * time.Second)
	if w, m := e.tokenReq(refreshForm(id, rt1)); w.Code != 400 || m["error"] != "invalid_grant" {
		t.Fatalf("reuse accepted: %v", m)
	}
	if w, _ := e.tokenReq(refreshForm(id, rt2)); w.Code != 400 {
		t.Fatal("family not revoked")
	}
	if e.rpc(at2, nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}).Code != 401 {
		t.Fatal("access token of a revoked family still works")
	}
}

func TestRefreshSlidingNinetyDays(t *testing.T) {
	e := newEnv(t)
	id, tok := e.connect("acct_a", TierL0)
	rt := tok["refresh_token"].(string)
	// Used every 80 days, it lives on well past 90 days from issue.
	for i := 0; i < 3; i++ {
		e.clock.Add(80 * 24 * time.Hour)
		w, m := e.tokenReq(refreshForm(id, rt))
		if w.Code != 200 {
			t.Fatalf("slide %d: %v", i, m)
		}
		rt = m["refresh_token"].(string)
	}
	// Left 90 days, it is gone.
	e.clock.Add(RefreshIdle)
	if w, _ := e.tokenReq(refreshForm(id, rt)); w.Code != 400 {
		t.Fatal("idle family still refreshes")
	}
	// Access tokens last an hour.
	_, tok = e.connect("acct_a", TierL0)
	at := tok["access_token"].(string)
	e.clock.Add(AccessTokenTTL)
	if e.rpc(at, nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}).Code != 401 {
		t.Fatal("expired access token accepted")
	}
}

// Concurrent presentations of one refresh token: the first rotates it, one more is the grace retry, and any
// further one is reuse that revokes the whole family (nothing any of them got stays valid).
func TestRefreshRaceWithinGrace(t *testing.T) {
	e := newEnv(t)
	id, tok := e.connect("acct_a", TierL0)
	rt := tok["refresh_token"].(string)
	type result struct {
		code int
		rt   string
	}
	done := make(chan result, 4)
	for i := 0; i < 4; i++ {
		go func() {
			w, m := e.tokenReq(refreshForm(id, rt))
			r, _ := m["refresh_token"].(string)
			done <- result{w.Code, r}
		}()
	}
	var ok []string
	for i := 0; i < 4; i++ {
		r := <-done
		if r.code == 200 {
			ok = append(ok, r.rt)
		} else if r.code != 400 {
			t.Fatalf("concurrent refresh: %d", r.code)
		}
	}
	if len(ok) != 2 {
		t.Fatalf("%d of 4 concurrent refreshes succeeded, want the rotation and one grace retry", len(ok))
	}
	for _, r := range ok {
		if w, _ := e.tokenReq(refreshForm(id, r)); w.Code != 400 {
			t.Fatal("a token issued to a racing presentation survived the reuse")
		}
	}
}

func TestAccountStateCheckedEveryRequest(t *testing.T) {
	e := newEnv(t)
	id, tok := e.connect("acct_a", TierL0)
	at, rt := tok["access_token"].(string), tok["refresh_token"].(string)
	ping := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}
	if e.rpc(at, nil, ping).Code != 200 {
		t.Fatal("active account refused")
	}
	e.accts.set("acct_a", false) // paused, removed or switched off
	if w := e.rpc(at, nil, ping); w.Code != 403 {
		t.Fatalf("paused account: %d", w.Code)
	}
	if w, _ := e.tokenReq(refreshForm(id, rt)); w.Code != 400 {
		t.Fatal("refresh for a paused account")
	}
	e.accts.set("acct_a", true)
	if e.rpc(at, nil, ping).Code != 200 {
		t.Fatal("resumed account refused")
	}
	if err := e.store.RevokeAccount(context.Background(), "acct_a", e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if e.rpc(at, nil, ping).Code != 401 {
		t.Fatal("revoked account's token works")
	}
}

func TestRegisterRateLimitIsPerPeer(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < registerPerHour; i++ {
		if _, _, w := e.register(testRedirect, "none"); w.Code != 201 {
			t.Fatalf("%d: %d", i, w.Code)
		}
	}
	if _, _, w := e.register(testRedirect, "none"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("limit: %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"redirect_uris":["`+testRedirect+`"],"token_endpoint_auth_method":"none"}`))
	r.RemoteAddr = "198.51.100.7:9"
	if w := e.do(r); w.Code != 201 {
		t.Fatalf("another peer limited: %d", w.Code)
	}
}

func TestClientIPTrustedProxy(t *testing.T) {
	req := func(remote string, xff ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/oauth/register", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}
	plain := &Gateway{}
	if got := plain.clientIP(req("127.0.0.1:5000", "203.0.113.9")); got != "127.0.0.1" {
		t.Fatalf("header believed without -trusted-proxy: %s", got)
	}
	var pfx []netip.Prefix
	for _, s := range []string{"127.0.0.1", "10.0.0.0/8"} {
		p, err := ParseTrustedProxy(s)
		if err != nil {
			t.Fatal(err)
		}
		pfx = append(pfx, p)
	}
	if _, err := ParseTrustedProxy("proxy.example"); err == nil {
		t.Fatal("hostname accepted")
	}
	g := &Gateway{cfg: Config{TrustedProxies: pfx}}
	for _, c := range []struct {
		remote string
		xff    []string
		want   string
	}{
		{"127.0.0.1:5000", []string{"203.0.113.9"}, "203.0.113.9"},
		{"127.0.0.1:5000", []string{"198.51.100.1, 203.0.113.9"}, "203.0.113.9"},   // spoofed left entry ignored
		{"127.0.0.1:5000", []string{"203.0.113.9, 10.1.2.3"}, "203.0.113.9"},       // chained trusted proxy skipped
		{"127.0.0.1:5000", []string{"198.51.100.1", "203.0.113.9"}, "203.0.113.9"}, // several header lines
		{"127.0.0.1:5000", nil, "127.0.0.1"},
		{"127.0.0.1:5000", []string{"garbage"}, "127.0.0.1"},
		{"192.0.2.7:5000", []string{"203.0.113.9"}, "192.0.2.7"}, // untrusted peer: header ignored
	} {
		if got := g.clientIP(req(c.remote, c.xff...)); got != c.want {
			t.Errorf("%s %v: %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestRegistrationGeminiSixRedirectURIs(t *testing.T) {
	e := newEnv(t)
	body := `{"redirect_uris":[` +
		`"https://oauth-redirect-sandbox.googleusercontent.com/r/user_bound_custom-mcp-demo",` +
		`"https://oauth-redirect-test.googleusercontent.com/r/user_bound_custom-mcp-demo",` +
		`"https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-demo",` +
		`"https://oauth-redirect-sandbox.googleusercontent.com/a/user_bound_custom-mcp-demo",` +
		`"https://oauth-redirect-test.googleusercontent.com/a/user_bound_custom-mcp-demo",` +
		`"https://oauth-redirect.googleusercontent.com/a/user_bound_custom-mcp-demo"` +
		`],"client_name":"Google","token_endpoint_auth_method":"none"}`
	w := e.do(httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body)))
	if w.Code != http.StatusCreated {
		t.Fatalf("6 Gemini URIs rejected: %d %s", w.Code, w.Body.String())
	}
	tooMany := `{"redirect_uris":[` +
		strings.Repeat(`"https://claude.ai/cb",`, 10) + `"https://claude.ai/cb11"]}`
	w2 := e.do(httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(tooMany)))
	if w2.Code != http.StatusBadRequest || !strings.Contains(w2.Body.String(), "one to ten redirect_uris are required") {
		t.Fatalf("11 URIs: %d %s", w2.Code, w2.Body.String())
	}
}
