package mcpgw

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeAccounts is an AccountChecker over a map: account -> usable, and the accounts at "read".
type fakeAccounts struct {
	mu       sync.Mutex
	m        map[string]bool
	readOnly map[string]bool
}

func (f *fakeAccounts) set(id string, ok bool) { f.mu.Lock(); f.m[id] = ok; f.mu.Unlock() }
func (f *fakeAccounts) setReadOnly(id string, ro bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readOnly == nil {
		f.readOnly = map[string]bool{}
	}
	f.readOnly[id] = ro
}
func (f *fakeAccounts) CheckAccount(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.m[id] {
		return ErrAccountInactive
	}
	if f.readOnly[id] {
		return ErrAccountReadOnly
	}
	return nil
}

type env struct {
	t     *testing.T
	gw    *Gateway
	h     http.Handler
	store *Store
	clock *clock
	accts *fakeAccounts
	dir   string
	// keepOpen keeps the pairing window open before every request, with no budget or failure limit: the tests of
	// everything but the window itself (window_test.go turns it off).
	keepOpen bool
}

const testIssuer = "https://gw.example.test"

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, DBName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	clk := &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	accts := &fakeAccounts{m: map[string]bool{"acct_a": true, "acct_b": true}}
	gw, err := New(Config{Issuer: testIssuer, Store: st, Accounts: accts, StagingDir: filepath.Join(dir, StagingDirName),
		Now: clk.Now, Version: "test", Log: quietLog})
	if err != nil {
		t.Fatal(err)
	}
	gw.windowBudget, gw.windowMaxFail = 1<<30, 1<<30
	return &env{t: t, gw: gw, h: gw.Handler(), store: st, clock: clk, accts: accts, dir: dir, keepOpen: true}
}

func (e *env) do(r *http.Request) *httptest.ResponseRecorder {
	if e.keepOpen {
		if w, err := e.store.PairingWindow(context.Background(), e.clock.Now()); err != nil {
			e.t.Fatal(err)
		} else if !w.Open {
			if _, err := e.store.OpenPairingWindow(context.Background(), MaxPairingWindow, WindowByOwner, false, e.clock.Now()); err != nil {
				e.t.Fatal(err)
			}
		}
	}
	if r.RemoteAddr == "" || r.RemoteAddr == "192.0.2.1:1234" {
		r.RemoteAddr = "192.0.2.1:1234"
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("not JSON (%d): %s", w.Code, w.Body.String())
	}
	return m
}

// register registers a client with the redirect and auth method.
func (e *env) register(redirect, method string) (id, secret string, w *httptest.ResponseRecorder) {
	body, _ := json.Marshal(map[string]any{"redirect_uris": []string{redirect}, "client_name": "Test Agent",
		"token_endpoint_auth_method": method})
	w = e.do(httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(string(body))))
	if w.Code == http.StatusCreated {
		m := decode(e.t, w)
		id, _ = m["client_id"].(string)
		secret, _ = m["client_secret"].(string)
	}
	return id, secret, w
}

const testRedirect = "https://claude.ai/api/mcp/auth_callback"
const testVerifier = "verifier-0123456789-0123456789-0123456789-abcdef"

type authReq struct {
	clientID, redirect, challenge, method, state, resource string
}

func (e *env) defaultAuth(clientID string) authReq {
	return authReq{clientID: clientID, redirect: testRedirect, challenge: S256(testVerifier), method: "S256",
		state: "st-123", resource: testIssuer + "/mcp"}
}

func (a authReq) values() url.Values {
	v := url.Values{"response_type": {"code"}, "client_id": {a.clientID}, "redirect_uri": {a.redirect},
		"code_challenge": {a.challenge}, "code_challenge_method": {a.method}, "state": {a.state}}
	if a.resource != "" {
		v.Set("resource", a.resource)
	}
	return v
}

// authorize posts the pairing form; the redirect's query comes back.
func (e *env) authorize(a authReq, code string) (*httptest.ResponseRecorder, url.Values) {
	v := a.values()
	v.Set("pair_code", code)
	r := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := e.do(r)
	if w.Code != http.StatusFound {
		return w, nil
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	return w, u.Query()
}

func (e *env) tokenReq(form url.Values) (*httptest.ResponseRecorder, map[string]any) {
	r := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := e.do(r)
	return w, decode(e.t, w)
}

// pair issues a ticket.
func (e *env) pair(account string, tier Tier) PairTicket {
	p, err := e.store.IssuePair(context.Background(), account, tier, e.clock.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// connect runs the whole flow for account at tier: register, pair, authorize, token.
func (e *env) connect(account string, tier Tier) (clientID string, tok map[string]any) {
	e.t.Helper()
	id, _, w := e.register(testRedirect, "none")
	if w.Code != http.StatusCreated {
		e.t.Fatalf("register: %d %s", w.Code, w.Body.String())
	}
	p := e.pair(account, tier)
	_, q := e.authorize(e.defaultAuth(id), p.Code)
	if q.Get("code") == "" {
		e.t.Fatalf("no code: %v", q)
	}
	w, m := e.tokenReq(url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "client_id": {id},
		"redirect_uri": {testRedirect}, "code_verifier": {testVerifier}, "resource": {testIssuer + "/mcp"}})
	if w.Code != http.StatusOK {
		e.t.Fatalf("token: %d %v", w.Code, m)
	}
	return id, m
}

// rpc posts a JSON-RPC request to /mcp with the access token and headers.
func (e *env) rpc(access string, headers map[string]string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if access != "" {
		r.Header.Set("Authorization", "Bearer "+access)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return e.do(r)
}

func modernMeta() map[string]any {
	return map[string]any{"io.modelcontextprotocol/protocolVersion": VersionModern,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "test", "version": "1"}}
}

// call calls a tool the modern way (no handshake) and returns the result object.
func (e *env) call(access, tool string, args map[string]any) map[string]any {
	e.t.Helper()
	w := e.rpc(access, map[string]string{"MCP-Protocol-Version": VersionModern, "Mcp-Method": "tools/call", "Mcp-Name": tool},
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args, "_meta": modernMeta()}})
	if w.Code != http.StatusOK {
		e.t.Fatalf("%s: %d %s", tool, w.Code, w.Body.String())
	}
	m := decode(e.t, w)
	res, ok := m["result"].(map[string]any)
	if !ok {
		e.t.Fatalf("%s: no result: %v", tool, m)
	}
	return res
}

// structured is a tool result's structuredContent; isErr says whether it is an error.
func structured(t *testing.T, res map[string]any) (map[string]any, bool) {
	t.Helper()
	sc, _ := res["structuredContent"].(map[string]any)
	isErr, _ := res["isError"].(bool)
	return sc, isErr
}

func errCode(t *testing.T, res map[string]any) string {
	t.Helper()
	sc, isErr := structured(t, res)
	if !isErr {
		t.Fatalf("expected a tool error, got %v", res)
	}
	e, _ := sc["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
