package mcpgw

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// rpcAt posts a modern JSON-RPC request to path (with its query) with the access token.
func (e *env) rpcAt(path, access, method string, params map[string]any) *httptest.ResponseRecorder {
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = modernMeta()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("MCP-Protocol-Version", VersionModern)
	if access != "" {
		r.Header.Set("Authorization", "Bearer "+access)
	}
	return e.do(r)
}

// listTools is tools/list at path: the tools and the raw bytes of the tools array.
func (e *env) listTools(path, access string) ([]map[string]any, int) {
	e.t.Helper()
	w := e.rpcAt(path, access, "tools/list", nil)
	if w.Code != http.StatusOK {
		e.t.Fatalf("tools/list %s: %d %s", path, w.Code, w.Body.String())
	}
	var m struct {
		Result struct {
			Tools json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		e.t.Fatal(err)
	}
	var tools []map[string]any
	if err := json.Unmarshal(m.Result.Tools, &tools); err != nil {
		e.t.Fatal(err)
	}
	return tools, len(m.Result.Tools)
}

func toolNames(ts []map[string]any) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t["name"].(string))
	}
	return out
}

func TestReadOnlyEndpointHidesAndRefusesWrites(t *testing.T) {
	e := newEnv(t)
	at := e.l2("acct_a")
	full, _ := e.listTools("/mcp", at)
	if len(full) != len(allTools()) {
		t.Fatalf("L2 on /mcp sees %d tools", len(full))
	}
	ro, _ := e.listTools("/mcp/ro", at)
	want := []string{ToolInboxPull, ToolContextGet, ToolTaskStatus, ToolGHRepoTree, ToolGHFileRead, ToolGHIssuePRRead}
	if strings.Join(toolNames(ro), ",") != strings.Join(want, ",") {
		t.Fatalf("L2 on /mcp/ro sees %v", toolNames(ro))
	}
	for _, tl := range ro {
		if tl["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Fatalf("%s listed on /mcp/ro", tl["name"])
		}
	}

	// Every write tool is refused on /mcp/ro, whatever the tier, and nothing is written.
	for _, td := range allTools() {
		if td.ReadOnly {
			continue
		}
		w := e.rpcAt("/mcp/ro", at, "tools/call", map[string]any{"name": td.Name, "arguments": map[string]any{
			"state": "running", "summary": "x", "task_id": "t1"}})
		res, _ := decode(t, w)["result"].(map[string]any)
		if w.Code != http.StatusOK || res == nil || errCode(t, res) != CallReadOnlyEndpoint {
			t.Fatalf("%s on /mcp/ro: %d %s", td.Name, w.Code, w.Body.String())
		}
	}
	var n int
	if err := e.store.db.QueryRow(`SELECT COUNT(*) FROM mcp_status`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a status was written through /mcp/ro: %d %v", n, err)
	}
	// The audit records each refusal with its own low-cardinality code and no argument.
	var refused int
	if err := e.store.db.QueryRow(`SELECT COALESCE(SUM(count), 0) FROM mcp_call_audit WHERE code = ? AND repo = ''`,
		CallReadOnlyEndpoint).Scan(&refused); err != nil || refused != len(allTools())-len(want) {
		t.Fatalf("audit: %d %v", refused, err)
	}

	// Reads work, and the same token still writes on /mcp.
	w := e.rpcAt("/mcp/ro", at, "tools/call", map[string]any{"name": ToolInboxPull, "arguments": map[string]any{}})
	if res := decode(t, w)["result"].(map[string]any); res["isError"] != false {
		t.Fatalf("inbox on /mcp/ro: %v", res)
	}
	if sc, isErr := structured(t, e.call(at, ToolReportStatus, map[string]any{"state": "running", "summary": "ok"})); isErr {
		t.Fatalf("status on /mcp: %v", sc)
	}

	// The legacy handshake says where it is.
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18"}})
	r := httptest.NewRequest(http.MethodPost, "/mcp/ro", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+at)
	if res := decode(t, e.do(r))["result"].(map[string]any); !strings.Contains(res["instructions"].(string), "read-only endpoint") {
		t.Fatalf("initialize on /mcp/ro: %v", res)
	}
}

func TestReadOnlyEndpointAuthMetadataAndHeaders(t *testing.T) {
	e := newEnv(t)
	// Unauthorized: the challenge points at /mcp/ro's own RFC 9728 metadata.
	for _, m := range []string{http.MethodPost, http.MethodHead} {
		w := e.do(httptest.NewRequest(m, "/mcp/ro", strings.NewReader("{}")))
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("WWW-Authenticate"),
			`resource_metadata="`+testIssuer+`/.well-known/oauth-protected-resource/mcp/ro"`) {
			t.Fatalf("%s: %d %q", m, w.Code, w.Header().Get("WWW-Authenticate"))
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != baseCSP ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("security headers: %v", w.Header())
		}
	}
	w := e.do(httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp/ro", nil))
	m := decode(t, w)
	if w.Code != http.StatusOK || m["resource"] != testIssuer+"/mcp/ro" || m["authorization_servers"].([]any)[0] != testIssuer {
		t.Fatalf("metadata: %d %v", w.Code, m)
	}
	// The root and /mcp metadata are unchanged.
	if m := decode(t, e.do(httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil))); m["resource"] != testIssuer+"/mcp" {
		t.Fatalf("root metadata: %v", m)
	}
	// A client configured with /mcp/ro names it as its resource; its tokens stay bound to the gateway's /mcp.
	id, _, _ := e.register(testRedirect, "none")
	a := e.defaultAuth(id)
	a.resource = testIssuer + "/mcp/ro"
	_, q := e.authorize(a, e.pair("acct_a", TierL1).Code)
	if q.Get("code") == "" {
		t.Fatalf("authorize with /mcp/ro: %v", q)
	}
	tw, tok := e.tokenReq(url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "client_id": {id},
		"redirect_uri": {testRedirect}, "code_verifier": {testVerifier}, "resource": {testIssuer + "/mcp/ro"}})
	if tw.Code != http.StatusOK {
		t.Fatalf("token with /mcp/ro: %d %v", tw.Code, tok)
	}
	at := tok["access_token"].(string)
	if ro, _ := e.listTools("/mcp/ro", at); len(ro) != 5 {
		t.Fatalf("L1 on /mcp/ro sees %v", toolNames(ro))
	}
	// Another path is still not a resource.
	a.resource = testIssuer + "/mcp/rw"
	if _, q := e.authorize(a, e.pair("acct_a", TierL1).Code); q.Get("error") != "invalid_target" {
		t.Fatalf("other resource: %v", q)
	}
	// Origin checks apply as on /mcp; HEAD and other methods too.
	r := httptest.NewRequest(http.MethodPost, "/mcp/ro", strings.NewReader("{}"))
	r.Header.Set("Origin", "https://evil.example")
	r.Header.Set("Authorization", "Bearer "+at)
	if w := e.do(r); w.Code != http.StatusForbidden {
		t.Fatalf("origin: %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodHead, "/mcp/ro", nil)
	r.Header.Set("Authorization", "Bearer "+at)
	if w := e.do(r); w.Code != http.StatusOK {
		t.Fatalf("HEAD: %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodGet, "/mcp/ro", nil)
	r.Header.Set("Authorization", "Bearer "+at)
	if w := e.do(r); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
	// Nothing else under /mcp/ exists.
	if w := e.do(httptest.NewRequest(http.MethodPost, "/mcp/ro/x", nil)); w.Code != http.StatusNotFound {
		t.Fatalf("/mcp/ro/x: %d", w.Code)
	}
	// A paused account is refused on /mcp/ro too.
	e.accts.set("acct_a", false)
	if w := e.rpcAt("/mcp/ro", at, "tools/list", nil); w.Code != http.StatusForbidden {
		t.Fatalf("paused: %d", w.Code)
	}
}

func TestCompactProfile(t *testing.T) {
	e := newEnv(t)
	at := e.l2("acct_a")
	for _, td := range allTools() {
		d := compactDescriptions[td.Name]
		if d == "" || len(d) >= len(td.Description) || len(d) > 140 {
			t.Errorf("%s compact description: %q", td.Name, d)
		}
	}
	for _, path := range []string{"/mcp", "/mcp/ro"} {
		full, fullBytes := e.listTools(path, at)
		explicit, explicitBytes := e.listTools(path+"?profile=full", at)
		compact, compactBytes := e.listTools(path+"?profile=compact", at)
		if explicitBytes != fullBytes || len(explicit) != len(full) {
			t.Fatalf("%s profile=full differs from the default", path)
		}
		if strings.Join(toolNames(compact), ",") != strings.Join(toolNames(full), ",") {
			t.Fatalf("%s compact lists %v", path, toolNames(compact))
		}
		for i := range full {
			// The very same input schema: every validation rule kept.
			fs, _ := json.Marshal(full[i]["inputSchema"])
			cs, _ := json.Marshal(compact[i]["inputSchema"])
			if !bytes.Equal(fs, cs) {
				t.Fatalf("%s %s: schema differs", path, full[i]["name"])
			}
			fa, ca := full[i]["annotations"].(map[string]any), compact[i]["annotations"].(map[string]any)
			for _, k := range []string{"readOnlyHint", "idempotentHint"} {
				if fa[k] == true && ca[k] != true {
					t.Fatalf("%s %s: compact lost %s", path, full[i]["name"], k)
				}
			}
			if ca["destructiveHint"] != false || ca["openWorldHint"] != fa["openWorldHint"] {
				t.Fatalf("%s %s: compact hints %v", path, full[i]["name"], ca)
			}
		}
		saved := 1 - float64(compactBytes)/float64(fullBytes)
		t.Logf("%s: full %d bytes, compact %d bytes, %.1f%% smaller", path, fullBytes, compactBytes, saved*100)
		if saved < 0.35 {
			t.Fatalf("%s: compact saves only %.1f%% (full %d, compact %d)", path, saved*100, fullBytes, compactBytes)
		}
	}
	// Bad profiles are refused before anything else.
	for _, q := range []string{"?profile=", "?profile=tiny", "?profile=compact&profile=full", "?profile=COMPACT"} {
		if w := e.rpcAt("/mcp"+q, at, "tools/list", nil); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", q, w.Code)
		}
	}
	// A compact listing changes nothing a tool accepts: unknown arguments are still refused.
	w := e.rpcAt("/mcp?profile=compact", at, "tools/call", map[string]any{"name": ToolInboxPull, "arguments": map[string]any{"nope": 1}})
	if c := errCode(t, decode(t, w)["result"].(map[string]any)); c != toolErrInvalid {
		t.Fatalf("compact call: %s", c)
	}
}
