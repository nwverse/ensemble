package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/nwverse/ensemble/internal/provider"
)

// The connector settings pages in testdata/mcp are fixtures written from the pages' current layouts (2026-12):
//
//	gemini-apps.html                    /u/<n>/apps: Connected Apps, Custom apps
//	gemini-customize-connectors.html    /u/<n>/customize/connectors: Connectors, Custom connectors
//	gemini-customize-connectors-zh.html the same in Chinese (written as HTML character references)
//	gemini-home.html                    /u/<n>/app: a home page that mentions connectors in its sidebar
//	claude-connectors.html              claude.ai/customize/connectors
//	claude-plugins.html                 claude.ai/plugins: the newer page connectors moved to (Browse plugins)
//	claude-plugins-yours.html           claude.ai/plugins/yours: the account's own plugins and connectors
//	claude-error.html                   an error page on the settings path
//
// They are turned into a stand-in DOM that node runs the real in-page scripts over.

// mcpSelectors are every selector the read script and the scan query: the stand-in DOM answers these and throws on
// any other, so a selector added to the scripts without a fixture fails here.
var mcpSelectors = []string{
	`button, a[role="button"], [role="switch"], [aria-checked]`,
	`main, [role="main"], nav`,
	`#challenge-form, #challenge-stage`,
	`iframe[src*="challenges.cloudflare.com"], iframe[src*="recaptcha"]`,
	mcpBusySel,
}

type domNode struct {
	Tag   string            `json:"tag,omitempty"`
	Text  string            `json:"text,omitempty"`
	Attrs map[string]string `json:"attrs,omitempty"`
	Sels  []int             `json:"sels,omitempty"`
	Kids  []domNode         `json:"kids,omitempty"`
}

// mcpFixtureDOM is a fixture's <body> as the stand-in DOM's tree, each element marked with the selectors it matches.
func mcpFixtureDOM(t *testing.T, name string) domNode {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "mcp", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	doc, err := html.Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	matches := map[*html.Node][]int{}
	for i, sel := range mcpSelectors {
		if strings.HasPrefix(sel, "#") {
			continue // ids: none of the fixtures is a challenge page
		}
		for _, n := range querySelectorAll(doc, sel) {
			matches[n] = append(matches[n], i)
		}
	}
	var conv func(n *html.Node) domNode
	conv = func(n *html.Node) domNode {
		d := domNode{Tag: n.Data, Attrs: map[string]string{}, Sels: matches[n]}
		for _, a := range n.Attr {
			d.Attrs[a.Key] = a.Val
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch c.Type {
			case html.ElementNode:
				d.Kids = append(d.Kids, conv(c))
			case html.TextNode:
				if s := strings.TrimSpace(c.Data); s != "" {
					d.Kids = append(d.Kids, domNode{Text: s})
				}
			}
		}
		return d
	}
	body := querySelectorAll(doc, "body")
	if len(body) != 1 {
		t.Fatalf("%s: no body", name)
	}
	return conv(body[0])
}

// mcpDOMHarness is node source defining a stand-in browser: pages by URL (fixture trees), redirects, a page with
// goto/evaluate/waitForFunction/close, and an optional task with or without newPage. It records what was done in
// calls.
const mcpDOMHarness = `
const sels = SELS;
const calls = [];
const build = (d, parent) => {
  if (d.text !== undefined && !d.tag) return { text: d.text, parentElement: parent };
  const el = { tag: d.tag, attrs: d.attrs || {}, sels: d.sels || [], kids: [], parentElement: parent };
  el.kids = (d.kids || []).map(k => build(k, el));
  el.getAttribute = (n) => (n in el.attrs ? el.attrs[n] : null);
  Object.defineProperty(el, "innerText", { get() {
    return el.kids.map(k => k.tag ? k.innerText : k.text).filter(Boolean).join("\n");
  } });
  Object.defineProperty(el, "textContent", { get() { return el.innerText.replace(/\n/g, " "); } });
  return el;
};
const elements = (root) => { const out = []; const walk = (e) => { if (e.tag) { out.push(e); e.kids.forEach(walk); } }; walk(root); return out; };
const makeDoc = (tree, state) => {
  const body = build(tree, null);
  const all = elements(body);
  const qsa = (s) => {
    const i = sels.indexOf(s);
    if (i < 0) throw new Error("selector without a fixture: " + s);
    return all.filter(e => e.sels.includes(i));
  };
  return { body, readyState: state || "complete", querySelectorAll: qsa, querySelector: (s) => qsa(s)[0] || null };
};
const makePage = (name) => {
  let href = "about:blank", doc = makeDoc({ tag: "body" });
  const show = () => {
    const u = new URL(href);
    globalThis.location = { href, hostname: u.hostname, pathname: u.pathname, search: u.search };
    globalThis.document = doc;
    globalThis.fetch = async () => ({ status: 200, ok: true, json: async () => ({ user: { id: "u" } }) });
  };
  return {
    goto: async (u) => {
      calls.push(name + " goto " + new URL(u).pathname);
      href = (PAGES.redirects || {})[u] || u;
      const p = PAGES.pages[href];
      doc = p ? makeDoc(p.tree, p.state) : makeDoc({ tag: "body" });
    },
    waitForLoadState: async () => {},
    waitForFunction: async (fn, arg) => { show(); if (!fn(arg)) throw new Error("timeout"); },
    evaluate: async (fn, arg) => { show(); return fn(arg); },
    url: () => href,
    close: async () => { calls.push(name + " close"); },
    open: (u) => { href = u; const p = PAGES.pages[u]; doc = p ? makeDoc(p.tree, p.state) : makeDoc({ tag: "body" }); },
  };
};
globalThis.setTimeout = ((st) => (fn, ms, ...r) => st(fn, 0, ...r))(setTimeout);
const page = makePage("main");
if (PAGES.mainHref) page.open(PAGES.mainHref);
const task = PAGES.noTask ? undefined : {
  finish: async (o) => { calls.push("finish " + JSON.stringify(o)); },
};
if (task && PAGES.tempPages) task.newPage = async () => makePage("temp");
`

type mcpPages struct {
	Pages     map[string]mcpPage `json:"pages"`
	Redirects map[string]string  `json:"redirects,omitempty"`
	MainHref  string             `json:"mainHref,omitempty"`
	TempPages bool               `json:"tempPages"`
	NoTask    bool               `json:"noTask,omitempty"`
}

type mcpPage struct {
	Tree  domNode `json:"tree"`
	State string  `json:"state,omitempty"`
}

type mcpRun struct {
	V     mcpScanAnswer  `json:"v"`
	Raw   map[string]any `json:"raw"`
	Calls []string       `json:"calls"`
}

// runMCPNode runs body (a script, or an expression using __mcpScan) in node over pages.
func runMCPNode(t *testing.T, pages mcpPages, body string) mcpRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	sb, _ := json.Marshal(mcpSelectors)
	pb, _ := json.Marshal(pages)
	src := "const SELS = " + string(sb) + ", PAGES = " + string(pb) + ";\n" + mcpDOMHarness + `
(async () => {
  let v;
  try { v = await (async () => {
` + body + `
  })(); } catch (e) { v = { thrown: String(e && e.stack || e) }; }
  console.log(JSON.stringify({ v, raw: v, calls }));
})();
`
	p := filepath.Join(t.TempDir(), "mcp.js")
	if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, p).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r mcpRun
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if th, ok := r.Raw["thrown"]; ok {
		t.Fatalf("script threw: %v", th)
	}
	return r
}

func connectorStates(ans mcpScanAnswer) map[string]mcpConnectorSeen {
	out := map[string]mcpConnectorSeen{}
	for _, c := range ans.Connectors {
		out[c.Name] = mcpConnectorSeen{State: c.State, URL: c.URL, Custom: c.Custom}
	}
	return out
}

type mcpConnectorSeen struct {
	State  string
	URL    string
	Custom bool
}

// The scan over each fixture: Gemini's /apps and /customize/connectors (English and Chinese) and Claude's
// /customize/connectors are recognized with their rows; a home page mentioning connectors and an error page on the
// settings path are not.
func TestMCPScanFixtures(t *testing.T) {
	gemini := map[string]any{"paths": []string{"/apps", "/customize/connectors"}, "markers": mcpMarkersFor("gemini_tasks")}
	claude := map[string]any{"paths": []string{"/customize/connectors", "/plugins", "/plugins/yours", "/settings/connectors"},
		"markers": mcpMarkersFor("claude_duet")}
	for _, tc := range []struct {
		name, fixture, href string
		args                map[string]any
		recognized, onPath  bool
		want                map[string]mcpConnectorSeen
	}{
		{"gemini apps", "gemini-apps.html", "https://gemini.google.com/u/1/apps", gemini, true, true, map[string]mcpConnectorSeen{
			"Google Workspace": {State: "connected"},
			"GitHub":           {State: "needs_oauth"},
			"GitHub MCP":       {State: "connected", URL: "https://api.githubcopilot.com/mcp/", Custom: true},
			"Sentry":           {State: "needs_oauth", URL: "https://mcp.sentry.dev/mcp", Custom: true},
		}},
		{"gemini customize connectors", "gemini-customize-connectors.html", "https://gemini.google.com/u/1/customize/connectors", gemini, true, true, map[string]mcpConnectorSeen{
			"Gmail":      {State: "disabled"},
			"Linear":     {State: "connected"},
			"GitHub MCP": {State: "needs_oauth", URL: "https://api.githubcopilot.com/mcp/", Custom: true},
		}},
		{"gemini customize connectors zh", "gemini-customize-connectors-zh.html", "https://gemini.google.com/u/1/customize/connectors", gemini, true, true, map[string]mcpConnectorSeen{
			"Google Drive": {State: "connected"},
			"GitHub MCP":   {State: "needs_oauth", URL: "https://api.githubcopilot.com/mcp/", Custom: true},
		}},
		{"gemini customize connectors zh linked", "gemini-customize-connectors-zh-linked.html", "https://gemini.google.com/u/2/customize/connectors", gemini, true, true, map[string]mcpConnectorSeen{
			"Google Workspace": {State: "connected"},
			"GitHub MCP":       {State: "needs_oauth", URL: "https://api.githubcopilot.com/mcp/", Custom: true},
		}},
		{"gemini home", "gemini-home.html", "https://gemini.google.com/u/1/app", gemini, false, false, nil},
		{"claude connectors", "claude-connectors.html", "https://claude.ai/customize/connectors", claude, true, true, map[string]mcpConnectorSeen{
			"GitHub":       {State: "needs_oauth", URL: "https://api.githubcopilot.com/mcp/", Custom: true},
			"Google Drive": {State: "connected"},
			"Notion":       {State: "disabled"},
		}},
		{"claude error", "claude-error.html", "https://claude.ai/customize/connectors", claude, false, true, nil},
		{"claude plugins yours", "claude-plugins-yours.html", "https://claude.ai/plugins/yours", claude, true, true, map[string]mcpConnectorSeen{
			"GitHub":       {State: "needs_oauth", URL: "https://api.githubcopilot.com/mcp/", Custom: true},
			"Ensemble":     {State: "connected", URL: "https://mcp.example.test/mcp", Custom: true},
			"Google Drive": {State: "connected"},
		}},
		{"claude plugins", "claude-plugins.html", "https://claude.ai/plugins", claude, true, true, map[string]mcpConnectorSeen{
			"Linear": {State: "needs_oauth"},
			"Notion": {State: "disabled"},
		}},
		// Before the fix, /plugins was not one of Claude's paths: the page it redirects to counted as "redirected".
		{"claude plugins yours, old paths", "claude-plugins-yours.html", "https://claude.ai/plugins/yours",
			map[string]any{"paths": []string{"/customize/connectors", "/settings/connectors"}, "markers": mcpMarkersFor("claude_duet")}, false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pages := mcpPages{Pages: map[string]mcpPage{tc.href: {Tree: mcpFixtureDOM(t, tc.fixture)}}, MainHref: tc.href}
			args, _ := json.Marshal(tc.args)
			r := runMCPNode(t, pages, mcpScanJS+"\nreturn await page.evaluate(__mcpScan, "+string(args)+");")
			if r.V.Recognized != tc.recognized || r.V.OnPath != tc.onPath || r.V.Path == "" || strings.Contains(r.V.Path, "?") {
				t.Fatalf("recognized %v onPath %v path %q, want %v %v", r.V.Recognized, r.V.OnPath, r.V.Path, tc.recognized, tc.onPath)
			}
			if tc.want == nil {
				return
			}
			if got := connectorStates(r.V); len(got) != len(tc.want) {
				t.Fatalf("connectors %+v, want %+v", got, tc.want)
			} else {
				for name, w := range tc.want {
					if got[name] != w {
						t.Errorf("%s: %+v, want %+v", name, got[name], w)
					}
				}
			}
		})
	}
}

// The busy selector the main-tab fallback checks finds Gemini's stop button while an answer is written and nothing
// on an idle conversation or on the settings pages.
func TestMCPBusySelectorOnRecordedPages(t *testing.T) {
	if n := len(querySelectorAll(loadGeminiPage(t, "conversation-answering.html"), mcpBusySel)); n == 0 {
		t.Fatal("the busy selector misses Gemini's stop button")
	}
	for _, p := range []string{"conversation-idle.html", "conversation-answered.html", "new-chat.html"} {
		if n := len(querySelectorAll(loadGeminiPage(t, p), mcpBusySel)); n != 0 {
			t.Errorf("%s: busy selector matched %d", p, n)
		}
	}
}

func duetReader(t *testing.T) (*Adapter, siteMCPReader) {
	t.Helper()
	a := New(SiteClaudeDuet, nil)
	return a, a.site.impl.(siteMCPReader)
}

// The whole read script in node: a temporary page when there is one; without one it answers no_temp_page and touches
// nothing unless mainTab is set; with mainTab it reads in the account's tab only when no answer is being written,
// and closes that tab afterwards; an unrecognized settings page sends it to the alternative path.
func TestMCPReadScriptInNode(t *testing.T) {
	a, r := duetReader(t)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	connectors := mcpFixtureDOM(t, "claude-connectors.html")
	errPage := mcpFixtureDOM(t, "claude-error.html")
	busyTree := domNode{Tag: "body", Kids: []domNode{{Tag: "main", Sels: []int{1}, Kids: []domNode{
		{Tag: "button", Attrs: map[string]string{"data-testid": "stop-button"}, Sels: []int{0, 4}},
	}}}}
	settings := "https://claude.ai/customize/connectors"

	// Temporary page: read there, closed; the main tab is not moved.
	run := runMCPNode(t, mcpPages{Pages: map[string]mcpPage{settings: {Tree: connectors}}, TempPages: true},
		a.mcpReadScript(cred, r, false))
	if !run.V.Recognized || !run.V.SignedIn || run.V.MainTab || len(run.V.Connectors) != 3 ||
		strings.Join(run.Calls, ",") != "temp goto /customize/connectors,temp close" {
		t.Fatalf("temp page: %+v %v", run.V, run.Calls)
	}

	// No temporary pages and no mainTab: nothing done at all.
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{settings: {Tree: connectors}}}, a.mcpReadScript(cred, r, false))
	if run.V.ProbeReason != provider.MCPProbeNoTempPage || len(run.Calls) != 0 {
		t.Fatalf("no temp page: %+v %v", run.V, run.Calls)
	}
	// Nor without any task at all.
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{settings: {Tree: connectors}}, NoTask: true}, a.mcpReadScript(cred, r, false))
	if run.V.ProbeReason != provider.MCPProbeNoTempPage || len(run.Calls) != 0 {
		t.Fatalf("no task: %+v %v", run.V, run.Calls)
	}

	// mainTab, idle: read in the account's tab, which is then closed with task.finish({keep: []}).
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{settings: {Tree: connectors}}}, a.mcpReadScript(cred, r, true))
	if !run.V.Recognized || !run.V.MainTab || run.Raw["tabRecycled"] != true ||
		strings.Join(run.Calls, ",") != `main goto /customize/connectors,finish {"keep":[]}` {
		t.Fatalf("main tab: %+v %v %v", run.V, run.Raw, run.Calls)
	}

	// mainTab, an answer being written there: never navigated, never closed.
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{"https://claude.ai/chat/abc": {Tree: busyTree}},
		MainHref: "https://claude.ai/chat/abc"}, a.mcpReadScript(cred, r, true))
	if run.V.ProbeReason != provider.MCPProbeBrowserBusy || run.Raw["busy"] != true || len(run.Calls) != 0 {
		t.Fatalf("busy main tab: %+v %v", run.V, run.Calls)
	}

	// The settings page not recognized: the alternative paths are read next, in turn (/plugins/yours is under
	// /plugins, so it is not gone to on its own).
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{settings: {Tree: errPage},
		"https://claude.ai/settings/connectors": {Tree: connectors}}, TempPages: true}, a.mcpReadScript(cred, r, false))
	if !run.V.Recognized || run.V.Path != "/settings/connectors" ||
		strings.Join(run.Calls, ",") != "temp goto /customize/connectors,temp goto /plugins,temp goto /settings/connectors,temp close" {
		t.Fatalf("alternative path: %+v %v", run.V, run.Calls)
	}

	// The settings page sends a newer account to /plugins/yours: that is the connector page, read where it landed
	// (it used to answer probe_reason=redirected).
	yours := mcpFixtureDOM(t, "claude-plugins-yours.html")
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{"https://claude.ai/plugins/yours": {Tree: yours}},
		Redirects: map[string]string{settings: "https://claude.ai/plugins/yours"}, TempPages: true}, a.mcpReadScript(cred, r, false))
	if !run.V.Recognized || !run.V.OnPath || run.V.Path != "/plugins/yours" || len(run.V.Connectors) != 3 ||
		strings.Join(run.Calls, ",") != "temp goto /customize/connectors,temp close" {
		t.Fatalf("redirect to /plugins/yours: %+v %v", run.V, run.Calls)
	}
	// The settings page unrecognized and /plugins redirecting to /plugins/yours: read there.
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{settings: {Tree: errPage}, "https://claude.ai/plugins/yours": {Tree: yours}},
		Redirects: map[string]string{"https://claude.ai/plugins": "https://claude.ai/plugins/yours"}, TempPages: true}, a.mcpReadScript(cred, r, false))
	if !run.V.Recognized || run.V.Path != "/plugins/yours" ||
		strings.Join(run.Calls, ",") != "temp goto /customize/connectors,temp goto /plugins,temp close" {
		t.Fatalf("/plugins alternative: %+v %v", run.V, run.Calls)
	}

	// Redirected away from both: not recognized, the path it ended on said.
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{"https://claude.ai/new": {Tree: mcpFixtureDOM(t, "gemini-home.html")}},
		Redirects: map[string]string{settings: "https://claude.ai/new", "https://claude.ai/settings/connectors": "https://claude.ai/new"},
		TempPages: true}, a.mcpReadScript(cred, r, false))
	if run.V.Recognized || run.V.OnPath || run.V.Path != "/new" || mcpUnreadReason(run.V) != provider.MCPProbeRedirected {
		t.Fatalf("redirected: %+v %v", run.V, run.Calls)
	}

	// Still loading on the settings path: timeout.
	run = runMCPNode(t, mcpPages{Pages: map[string]mcpPage{settings: {Tree: errPage, State: "loading"},
		"https://claude.ai/settings/connectors": {Tree: errPage, State: "loading"}}, TempPages: true}, a.mcpReadScript(cred, r, false))
	if run.V.Recognized || mcpUnreadReason(run.V) != provider.MCPProbeTimeout {
		t.Fatalf("loading: %+v", run.V)
	}

	// Read-only, whichever page it runs in.
	for _, script := range []string{a.mcpReadScript(cred, r, false), a.mcpReadScript(cred, r, true)} {
		for _, w := range []string{".click(", ".fill(", ".type(", "keyboard", "dispatchEvent", "document.cookie", "localStorage"} {
			if strings.Contains(script, w) {
				t.Fatalf("the read script contains %q", w)
			}
		}
	}
}

// Gemini's read pins the account in the page it reads in, and reads /customize/connectors under the account's
// prefix when /apps is not recognized.
func TestMCPReadScriptGeminiPaths(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	auth1 := 1
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "owner@example.com", AuthUser: &auth1})
	for _, mainTab := range []bool{false, true} {
		s := a.mcpReadScript(cred, a.site.impl.(siteMCPReader), mainTab)
		for _, want := range []string{`"path":"/apps"`, `"paths":["/apps","/customize/connectors"]`, `"altPath":"/customize/connectors"`,
			`"origin":"https://gemini.google.com"`, `"altPaths":["/customize/connectors"]`, `qp.goto(ARGS.origin + prefix + alt)`,
			`__ensureGeminiAccount(qp, ARGS.targetEmail, ARGS.authUser, ARGS.path, false)`} {
			if !strings.Contains(s, want) {
				t.Fatalf("mainTab=%v: script lacks %s", mainTab, want)
			}
		}
		if mainTab != strings.Contains(s, `"mainTab":true`) {
			t.Fatalf("mainTab=%v not passed", mainTab)
		}
	}
}

// RemoteMCPConnectors says why for every page it did not read.
func TestRemoteMCPProbeReasons(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	for _, tc := range []struct {
		name     string
		answer   map[string]any
		runErr   error
		reason   string
		path     string
		code     string
		readable bool
	}{
		{name: "recognized", answer: map[string]any{"signedIn": true, "recognized": true, "onPath": true, "path": "/customize/connectors"},
			path: "/customize/connectors", readable: true},
		{name: "redirected", answer: map[string]any{"signedIn": true, "onPath": false, "path": "/login/0123456789abcdef0123?next=x#frag"},
			reason: provider.MCPProbeRedirected, path: "/login/:id"},
		{name: "unrecognized", answer: map[string]any{"signedIn": true, "onPath": true, "path": "/customize/connectors"},
			reason: provider.MCPProbeUnrecognized, path: "/customize/connectors"},
		{name: "older answer without a path", answer: map[string]any{"signedIn": true, "recognized": false},
			reason: provider.MCPProbeUnrecognized},
		{name: "loading", answer: map[string]any{"signedIn": true, "onPath": true, "loading": true, "path": "/customize/connectors"},
			reason: provider.MCPProbeTimeout, path: "/customize/connectors"},
		{name: "older unavailable", answer: map[string]any{"unavailable": true}, reason: provider.MCPProbeNoTempPage},
		{name: "signed out", answer: map[string]any{"signedIn": false}, reason: provider.MCPProbeSignedOut, code: provider.CodeAuthFailed},
		{name: "human check", answer: map[string]any{"error": "human check"}, reason: provider.MCPProbeHumanCheck, code: provider.CodeHumanCheck},
		{name: "script failed before the page", answer: map[string]any{"probeReason": "browser_error"}, reason: provider.MCPProbeBrowserError,
			code: provider.CodeUpstreamError},
		{name: "driver error", runErr: errors.New("websocket: browser crashed"), reason: provider.MCPProbeBrowserError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fd := &fakeDriver{name: "persona-hub", answer: func(RunRequest) (RunResult, error) {
				if tc.runErr != nil {
					return RunResult{}, tc.runErr
				}
				return mcpAnswer(tc.answer)(RunRequest{})
			}}
			inv, err := New(SiteClaudeDuet, fd).RemoteMCPConnectors(ctx, cred)
			if inv.ProbeReason != tc.reason || inv.ProbePath != tc.path || inv.Read != tc.readable {
				t.Fatalf("inv %+v err %v, want reason %q path %q", inv, err, tc.reason, tc.path)
			}
			if tc.code != "" && provider.CodeOf(err) != tc.code {
				t.Fatalf("err %v, want %s", err, tc.code)
			}
			if tc.code == "" && tc.runErr == nil && err != nil {
				t.Fatalf("err %v", err)
			}
		})
	}

	// A read cut off by its deadline: timeout.
	dctx, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	fd := &fakeDriver{name: "persona-hub", answer: func(RunRequest) (RunResult, error) { return RunResult{}, context.DeadlineExceeded }}
	if inv, err := New(SiteClaudeDuet, fd).RemoteMCPConnectors(dctx, cred); err == nil || inv.ProbeReason != provider.MCPProbeTimeout {
		t.Fatalf("deadline: %+v %v", inv, err)
	}
	// A site without connectors.
	if inv, err := New(SiteMuse, fd).RemoteMCPConnectors(ctx, cred); err == nil || inv.ProbeReason != provider.MCPProbeUnsupported {
		t.Fatalf("muse: %+v %v", inv, err)
	}
}

// Without temporary pages the read falls back to the account's own tab only when nothing uses it, and that tab is
// closed afterwards; a tab with a send running, an answer being written or open for the owner is never navigated.
func TestRemoteMCPMainTabFallback(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	recognized := map[string]any{"signedIn": true, "recognized": true, "onPath": true, "path": "/customize/connectors", "mainTab": true,
		"tabRecycled": true, "connectors": []map[string]any{{"name": "GitHub", "url": "https://api.githubcopilot.com/mcp/", "state": "connected", "custom": true}}}
	newAdapter := func(main map[string]any) (*Adapter, *fakeDriver) {
		fd := &fakeDriver{name: "persona-hub"}
		fd.answer = func(req RunRequest) (RunResult, error) {
			if strings.Contains(req.Script, `"mainTab":true`) {
				return mcpAnswer(main)(req)
			}
			return mcpAnswer(map[string]any{"probeReason": "no_temp_page", "tabUntouched": true})(req)
		}
		return New(SiteClaudeDuet, fd), fd
	}
	leaseKey := func(a *Adapter) string {
		c, _ := ParseCredential(cred)
		_, k := a.slotLeaseKey(c)
		return k
	}

	// Idle: read in the account's tab, which ends closed.
	a, fd := newAdapter(recognized)
	inv, err := a.RemoteMCPConnectors(ctx, cred)
	if err != nil || !inv.Read || inv.ProbeReason != "" || inv.StateOf(provider.GitHubMCP()) != provider.MCPConnected || len(fd.gotReqs) != 2 {
		t.Fatalf("idle fallback: %+v %v (%d runs)", inv, err, len(fd.gotReqs))
	}
	if s := fd.gotReqs[1].Script; !strings.Contains(s, `task.finish({ keep: [] })`) || !strings.Contains(s, "ARGS.busySel") {
		t.Fatalf("main-tab script:\n%s", s)
	}
	if u := a.tabs.use[leaseKey(a)]; u == nil || u.open || u.inflight != 0 || u.closing != nil {
		t.Fatalf("the tab was not left closed and free: %+v", u)
	}

	// The tab in use, by the lease's own state: no second run at all.
	for name, set := range map[string]func(*tabUse){
		"busy":     func(u *tabUse) { u.busy, u.open = true, true },
		"userOpen": func(u *tabUse) { u.userOpen, u.open = true, true },
		"sending":  func(u *tabUse) { u.sending = make(chan struct{}) },
		"inflight": func(u *tabUse) { u.inflight = 1 },
	} {
		a, fd := newAdapter(recognized)
		c, _ := ParseCredential(cred)
		base, key := a.slotLeaseKey(c)
		a.tabs.bind(key, c, base)
		set(a.tabs.use[key])
		inv, err := a.RemoteMCPConnectors(ctx, cred)
		if err != nil || inv.Read || inv.ProbeReason != provider.MCPProbeBrowserBusy || inv.SettingsURL == "" {
			t.Fatalf("%s: %+v %v", name, inv, err)
		}
		for _, req := range fd.gotReqs {
			if strings.Contains(req.Script, `"mainTab":true`) {
				t.Fatalf("%s: the account's tab was navigated", name)
			}
		}
		// What was known about the tab still holds after the read that did not use it.
		if u := a.tabs.use[key]; (name == "busy" && !u.busy) || (name == "userOpen" && !u.userOpen) {
			t.Fatalf("%s: the tab's state was cleared: %+v", name, u)
		}
	}

	// The page itself says an answer is being written: left alone, and remembered busy.
	a, _ = newAdapter(map[string]any{"probeReason": "browser_busy", "busy": true})
	inv, err = a.RemoteMCPConnectors(ctx, cred)
	if err != nil || inv.ProbeReason != provider.MCPProbeBrowserBusy {
		t.Fatalf("in-page busy: %+v %v", inv, err)
	}
	if u := a.tabs.use[leaseKey(a)]; u == nil || !u.busy {
		t.Fatalf("busy not remembered: %+v", u)
	}

	// A signed-out page found in the main tab is still signed out.
	a, _ = newAdapter(map[string]any{"signedIn": false, "mainTab": true})
	if inv, err := a.RemoteMCPConnectors(ctx, cred); provider.CodeOf(err) != provider.CodeAuthFailed || inv.ProbeReason != provider.MCPProbeSignedOut {
		t.Fatalf("signed out in main tab: %+v %v", inv, err)
	}
}

// beginMainProbe holds the tab like a recycling read: a send waits for it, and a second main-tab probe is refused.
func TestTabsBeginMainProbe(t *testing.T) {
	tb := newTabs(TabRecycle{})
	l, ok := tb.beginMainProbe("k")
	if !ok || !l.mainProbe || !l.read {
		t.Fatalf("lease %+v %v", l, ok)
	}
	if _, ok := tb.beginMainProbe("k"); ok {
		t.Fatal("a second main-tab probe ran alongside the first")
	}
	done := make(chan struct{})
	go func() {
		sl, err := tb.begin(context.Background(), "k", false)
		if err == nil {
			tb.end(sl, false, false)
		}
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("a send started during a main-tab probe")
	case <-time.After(50 * time.Millisecond):
	}
	tb.endWithState(l, false, true, false, false)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the send never started after the probe")
	}
	if u := tb.use["k"]; u.closing != nil || u.inflight != 0 {
		t.Fatalf("state after %+v", u)
	}
}
