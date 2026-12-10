package mcpgw

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// closedEnv is an env whose pairing window is left as the gateway finds it (closed) and whose per-window budget and
// failure limit are the real ones.
func closedEnv(t *testing.T) *env {
	e := newEnv(t)
	e.keepOpen = false
	e.gw.windowBudget, e.gw.windowMaxFail = windowPerAddress, MaxWindowFailures
	return e
}

func (e *env) openWindow(d time.Duration, closeOnPair bool) PairingWindow {
	e.t.Helper()
	w, err := e.store.OpenPairingWindow(context.Background(), d, WindowByOwner, closeOnPair, e.clock.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return w
}

func (e *env) closeWindow() {
	e.t.Helper()
	if _, err := e.store.ClosePairingWindow(context.Background(), WindowClosedOwner, e.clock.Now()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) windowNow() PairingWindow {
	e.t.Helper()
	w, err := e.store.PairingWindow(context.Background(), e.clock.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return w
}

type probe struct {
	method, path, body string
	headers            map[string]string
}

func (p probe) request(path string) *http.Request {
	var body io.Reader
	if p.body != "" {
		body = strings.NewReader(p.body)
	}
	r := httptest.NewRequest(p.method, path, body)
	for k, v := range p.headers {
		r.Header.Set(k, v)
	}
	return r
}

// pairingProbes are every request a scanner or a new client could send the pairing endpoints, /mcp, the token
// endpoint and the upload endpoint without a credential the gateway issued.
var pairingProbes = []probe{
	{method: "GET", path: "/.well-known/oauth-authorization-server"},
	{method: "HEAD", path: "/.well-known/oauth-authorization-server"},
	{method: "GET", path: "/.well-known/oauth-protected-resource"},
	{method: "GET", path: "/.well-known/oauth-protected-resource/mcp"},
	{method: "GET", path: "/.well-known/oauth-protected-resource/mcp/ro"},
	{method: "GET", path: "/.well-known/openid-configuration"},
	{method: "POST", path: "/.well-known/oauth-authorization-server"},
	{method: "GET", path: "/.well-known"},
	{method: "GET", path: "/oauth"},
	{method: "GET", path: "/oauth/"},
	{method: "POST", path: "/oauth/register", body: `{"redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`,
		headers: map[string]string{"Content-Type": "application/json"}},
	{method: "GET", path: "/oauth/register"},
	{method: "GET", path: "/oauth/authorize?response_type=code&client_id=x&redirect_uri=https%3A%2F%2Fclaude.ai%2Fcb"},
	{method: "POST", path: "/oauth/authorize", body: "pair_code=ABCD-EFGH", headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}},
	{method: "GET", path: "/oauth/token"},
	{method: "POST", path: "/oauth/token", body: "grant_type=client_credentials", headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}},
	{method: "POST", path: "/oauth/token", body: "grant_type=authorization_code&code=egw_ac_nope&client_id=cli_nope",
		headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}},
	{method: "POST", path: "/oauth/token", body: "grant_type=refresh_token&refresh_token=egw_rt_nope&client_id=cli_nope",
		headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": "Basic Y2xpX25vcGU6c2VjcmV0"}},
	{method: "POST", path: "/mcp", body: `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, headers: map[string]string{"Content-Type": "application/json"}},
	{method: "POST", path: "/mcp", body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		headers: map[string]string{"Content-Type": "application/json", "Authorization": "Bearer egw_at_forged"}},
	{method: "POST", path: "/mcp", body: `{}`, headers: map[string]string{"Origin": "https://evil.example", "Content-Type": "application/json"}},
	{method: "HEAD", path: "/mcp"},
	{method: "POST", path: "/mcp/ro", body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, headers: map[string]string{"Content-Type": "application/json"}},
	{method: "POST", path: "/mcp/ro?profile=bogus", body: `{}`, headers: map[string]string{"Content-Type": "application/json"}},
	{method: "HEAD", path: "/mcp/ro"},
	{method: "POST", path: "/mcp?profile=compact", body: `{}`, headers: map[string]string{"Content-Type": "application/json"}},
	{method: "GET", path: "/mcp"},
	{method: "DELETE", path: "/mcp"},
	{method: "OPTIONS", path: "/mcp"},
	{method: "PUT", path: "/upload/egw_up_nope", body: "x"},
	{method: "GET", path: "/upload/egw_up_nope"},
	{method: "GET", path: "/upload/"},
}

// Closed (the default), every pairing endpoint and every request without a credential answers byte for byte like a
// path that does not exist: status, headers and body. Nothing tells a scanner a gateway is there.
func TestWindowClosedLooksLikeNothing(t *testing.T) {
	e := closedEnv(t)
	if w := e.windowNow(); w.Open || w.State() != "closed" {
		t.Fatalf("a new gateway's window: %+v", w)
	}
	for _, p := range pairingProbes {
		got := e.do(p.request(p.path))
		want := e.do(p.request("/no-such-path-" + strings.ToLower(p.method)))
		if got.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s", p.method, p.path, got.Code, got.Body.String())
			continue
		}
		if got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
			t.Errorf("%s %s differs from a missing path:\n got %v %q\nwant %v %q", p.method, p.path, got.Header(), got.Body.String(),
				want.Header(), want.Body.String())
		}
		if got.Header().Get("WWW-Authenticate") != "" {
			t.Errorf("%s %s: a challenge leaks", p.method, p.path)
		}
	}
	// Opened, the same endpoints are there again.
	e.openWindow(DefaultPairingWindow, false)
	if w := e.do(httptest.NewRequest("GET", "/.well-known/oauth-authorization-server", nil)); w.Code != http.StatusOK {
		t.Fatalf("metadata with the window open: %d", w.Code)
	}
	if w := e.do(httptest.NewRequest("HEAD", "/mcp", nil)); w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("unauthenticated /mcp with the window open: %d %v", w.Code, w.Header())
	}
}

// Paired clients are not affected by a closed window: their calls, their refreshes, the 401 that tells them to
// refresh an expired access token, and a code minted while the window was open. A revoked pairing is gone (404).
func TestWindowClosedPairedClientsUnaffected(t *testing.T) {
	e := newEnv(t)
	id, tok := e.connect("acct_a", TierL0)
	// A second sign-in gets as far as its authorization code while the window is open.
	id2, _, _ := e.register(testRedirect, "none")
	_, q := e.authorize(e.defaultAuth(id2), e.pair("acct_b", TierL0).Code)
	e.keepOpen = false
	e.closeWindow()
	if e.windowNow().Open {
		t.Fatal("still open")
	}
	at := tok["access_token"].(string)
	if sc, isErr := structured(t, e.call(at, ToolInboxPull, map[string]any{})); isErr {
		t.Fatalf("paired call: %v", sc)
	}
	// The code minted while open is still redeemed.
	w, m := e.tokenReq(url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "client_id": {id2},
		"redirect_uri": {testRedirect}, "code_verifier": {testVerifier}})
	if w.Code != http.StatusOK || m["access_token"] == nil {
		t.Fatalf("code from an open window: %d %v", w.Code, m)
	}
	// An hour later the access token expired: the usual 401 challenge, not a 404, so the client refreshes.
	e.clock.Add(AccessTokenTTL + time.Minute)
	w = e.rpc(at, map[string]string{"MCP-Protocol-Version": VersionModern}, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("expired token: %d %v", w.Code, w.Header())
	}
	w, m = e.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}, "client_id": {id}})
	if w.Code != http.StatusOK {
		t.Fatalf("refresh with the window closed: %d %v", w.Code, m)
	}
	if sc, isErr := structured(t, e.call(m["access_token"].(string), ToolInboxPull, map[string]any{})); isErr {
		t.Fatalf("call after refresh: %v", sc)
	}
	// A wrong refresh token is no credential: nothing is there.
	w = e.do(func() *http.Request {
		r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(url.Values{"grant_type": {"refresh_token"},
			"refresh_token": {"egw_rt_wrong"}, "client_id": {id}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}())
	if w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n" {
		t.Fatalf("wrong refresh token: %d %s", w.Code, w.Body.String())
	}
	// Disconnected by the owner, the old token shows nothing either.
	if _, err := e.store.RevokeAccountTokens(context.Background(), "acct_a", e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if w := e.rpc(m["access_token"].(string), nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); w.Code != http.StatusNotFound {
		t.Fatalf("revoked token: %d", w.Code)
	}
	// A pairing code alone, without the window, gets nowhere.
	if w, _ := e.authorize(e.defaultAuth(id), e.pair("acct_a", TierL0).Code); w.Code != http.StatusNotFound {
		t.Fatalf("authorize with the window closed: %d", w.Code)
	}
}

// The window closes by itself on time, is recorded as expired once, and its length is clamped.
func TestWindowClosesOnTime(t *testing.T) {
	e := closedEnv(t)
	w := e.openWindow(5*time.Minute, false)
	if !w.Open || w.OpenUntil != e.clock.Now().Add(5*time.Minute).UnixMilli() || w.OpenedBy != WindowByOwner {
		t.Fatalf("opened: %+v", w)
	}
	meta := func() int {
		return e.do(httptest.NewRequest("GET", "/.well-known/oauth-protected-resource", nil)).Code
	}
	e.clock.Add(5*time.Minute - time.Second)
	if c := meta(); c != http.StatusOK {
		t.Fatalf("a second before the end: %d", c)
	}
	e.clock.Add(time.Second)
	if c := meta(); c != http.StatusNotFound {
		t.Fatalf("at the end: %d", c)
	}
	if w := e.windowNow(); w.Open || w.CloseReason != WindowClosedExpired {
		t.Fatalf("after: %+v", w)
	}
	e.gw.AuditTick(context.Background())
	e.gw.AuditTick(context.Background())
	sum, err := e.store.PairingAudit(context.Background(), e.clock.Now().Add(-time.Hour))
	if err != nil || sum.Opened != 1 || sum.Closed != 1 {
		t.Fatalf("audit: %+v %v", sum, err)
	}
	for in, want := range map[time.Duration]time.Duration{0: DefaultPairingWindow, time.Second: MinPairingWindow,
		2 * time.Hour: MaxPairingWindow, 30 * time.Minute: 30 * time.Minute} {
		if got := ClampWindow(in); got != want {
			t.Errorf("ClampWindow(%v) = %v, want %v", in, got, want)
		}
	}
	w = e.openWindow(2*time.Hour, false)
	if w.OpenUntil != e.clock.Now().Add(MaxPairingWindow).UnixMilli() {
		t.Fatalf("not clamped: %+v", w)
	}
}

// While open, the pairing endpoints are strictly rate-limited per address, and failed attempts close the window early.
func TestWindowRateLimitAndFailuresCloseIt(t *testing.T) {
	e := closedEnv(t)
	e.openWindow(10*time.Minute, false)
	get := func(ip string) int {
		r := httptest.NewRequest("GET", "/.well-known/oauth-authorization-server", nil)
		r.RemoteAddr = ip + ":1234"
		return e.do(r).Code
	}
	for i := 0; i < windowPerAddress; i++ {
		if c := get("198.51.100.7"); c != http.StatusOK {
			t.Fatalf("request %d: %d", i, c)
		}
	}
	if c := get("198.51.100.7"); c != http.StatusTooManyRequests {
		t.Fatalf("over the budget: %d", c)
	}
	if c := get("198.51.100.8"); c != http.StatusOK {
		t.Fatalf("another address: %d", c)
	}
	// A per-address budget overflow is answered with 429 by that address's own bucket and no longer counts toward
	// the global failed-pairing guard (#115): one noisy address must not be able to close the whole window.
	if w := e.windowNow(); !w.Open || w.Failures != 0 {
		t.Fatalf("rate overflow must not count as a pairing failure: %+v", w)
	}
	// Wrong pairing codes from many addresses: MaxWindowFailures genuine failures close the window.
	id, _, reg := e.register(testRedirect, "none")
	if reg.Code != http.StatusCreated {
		t.Fatalf("register: %d", reg.Code)
	}
	for i := 0; i < MaxWindowFailures; i++ {
		v := e.defaultAuth(id).values()
		v.Set("pair_code", "WRONG-CODE")
		r := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = "203.0.113." + strconv.Itoa(i+1) + ":1"
		if w := e.do(r); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d: %d", i+1, w.Code)
		}
	}
	w := e.windowNow()
	if w.Open || w.CloseReason != WindowClosedFailures {
		t.Fatalf("after %d failures: %+v", MaxWindowFailures, w)
	}
	if c := get("198.51.100.9"); c != http.StatusNotFound {
		t.Fatalf("closed early, still answering: %d", c)
	}
}

// A window opened to close on the first pairing closes once one client has its tokens; one without stays open.
func TestWindowCloseOnPair(t *testing.T) {
	e := closedEnv(t)
	e.openWindow(10*time.Minute, false)
	e.connect("acct_a", TierL0)
	if !e.windowNow().Open {
		t.Fatal("closed although close_on_pair was off")
	}
	e.openWindow(10*time.Minute, true)
	e.connect("acct_b", TierL0)
	if w := e.windowNow(); w.Open || w.CloseReason != WindowClosedPaired {
		t.Fatalf("after a pairing: %+v", w)
	}
}

// Refusals while closed are counted per address in memory and written once per tick, one row per address.
func TestWindowAuditAggregates(t *testing.T) {
	e := closedEnv(t)
	for i, ip := range []string{"192.0.2.10", "192.0.2.10", "192.0.2.10", "192.0.2.11", "192.0.2.11"} {
		r := httptest.NewRequest("GET", "/.well-known/oauth-authorization-server", nil)
		if i%2 == 1 {
			r = httptest.NewRequest("POST", "/mcp", strings.NewReader("{}"))
		}
		r.RemoteAddr = ip + ":9"
		if w := e.do(r); w.Code != http.StatusNotFound {
			t.Fatalf("%d", w.Code)
		}
	}
	// A path that never existed is not a refusal of the gateway.
	e.do(httptest.NewRequest("GET", "/robots.txt", nil))
	var rows int
	_ = e.store.DB().QueryRow(`SELECT COUNT(*) FROM mcp_pairing_audit`).Scan(&rows)
	if rows != 0 {
		t.Fatalf("written per request: %d rows", rows)
	}
	e.gw.AuditTick(context.Background())
	_ = e.store.DB().QueryRow(`SELECT COUNT(*) FROM mcp_pairing_audit WHERE event = ?`, AuditRejected).Scan(&rows)
	sum, err := e.store.PairingAudit(context.Background(), e.clock.Now().Add(-time.Hour))
	if err != nil || rows != 2 || sum.RejectedClosed != 5 || sum.RejectedAddresses != 2 || sum.TopRejectedSources[0].IP != "192.0.2.10" ||
		sum.TopRejectedSources[0].Count != 3 {
		t.Fatalf("rows %d summary %+v %v", rows, sum, err)
	}
	b, _ := json.Marshal(sum)
	if strings.Contains(string(b), "egw_") {
		t.Fatal("a secret in the audit")
	}
	// Old rows go.
	e.clock.Add(auditKeep + time.Hour)
	e.gw.AuditTick(context.Background())
	_ = e.store.DB().QueryRow(`SELECT COUNT(*) FROM mcp_pairing_audit`).Scan(&rows)
	if rows != 0 {
		t.Fatalf("not pruned: %d", rows)
	}
}
