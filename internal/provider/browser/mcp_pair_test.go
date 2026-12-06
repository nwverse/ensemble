package browser

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

const testIssuerOrigin = "https://gw.example.test"

var testPairReq = provider.MCPPairRequest{ServerURL: testIssuerOrigin + "/mcp", IssuerOrigin: testIssuerOrigin, Name: "Ensemble"}

// mcpPairHarness is node source for a small stand-in browser: elements with attributes, words, click handlers and
// values; a CSS matcher for the simple selectors the scripts use (tag, #id, [attr], [attr="v"], [attr*="v"],
// compounds, descendants); pages by URL; window.open; a virtual clock so the scripts' waits take no real time.
// SCENARIO (from Go) picks what the sites do: where the connector's sign-in goes, whether the account is signed in.
const mcpPairHarness = `
const calls = [];
let vnow = 1000000;
Date.now = () => vnow;
const realSetTimeout = setTimeout;
globalThis.setTimeout = (fn, ms, ...r) => { vnow += (ms || 0); return realSetTimeout(fn, 0, ...r); };
const parseCompound = (c) => {
  const m = c.match(/^([a-zA-Z]*)((?:#[\w-]+)?)((?:\.[\w-]+)*)((?:\[[^\]]+\])*)$/);
  if (!m) throw new Error("selector the harness cannot read: " + c);
  const attrs = [];
  const re = /\[([\w-]+)(?:([*^]?=)"([^"]*)")?\]/g;
  let a;
  while ((a = re.exec(m[4]))) attrs.push({ n: a[1], op: a[2] || "", v: a[3] });
  const classes = m[3] ? m[3].split(".").filter(Boolean) : [];
  return { tag: m[1].toLowerCase(), id: m[2] ? m[2].slice(1) : "", classes, attrs };
};
const matchCompound = (el, c) => {
  if (!el || !el.tag) return false;
  if (c.tag && el.tag !== c.tag) return false;
  if (c.id && el.attrs.id !== c.id) return false;
  for (const k of c.classes) if (!String(el.attrs.class || "").split(/\s+/).includes(k)) return false;
  for (const a of c.attrs) {
    const v = el.attrs[a.n];
    if (v === undefined) return false;
    if (a.op === "=" && v !== a.v) return false;
    if (a.op === "*=" && !String(v).includes(a.v)) return false;
    if (a.op === "^=" && !String(v).startsWith(a.v)) return false;
  }
  return true;
};
const matches = (el, sel) => sel.split(",").some(part => {
  const chain = part.trim().split(/\s+/).map(parseCompound);
  if (!matchCompound(el, chain[chain.length - 1])) return false;
  let i = chain.length - 2, p = el.parentElement;
  while (i >= 0 && p) { if (matchCompound(p, chain[i])) i--; p = p.parentElement; }
  return i < 0;
});
const descendants = (root) => { const out = []; const walk = (e) => { for (const k of e.kids) if (k.tag) { out.push(k); walk(k); } }; walk(root); return out; };
const mk = (tag, attrs, kids, extra) => {
  const el = Object.assign({ tag, attrs: Object.assign({}, attrs || {}), kids: [], parentElement: null, value: "", checked: false }, extra || {});
  el.append = (k) => { if (typeof k === "string") k = { text: k }; k.parentElement = el; el.kids.push(k); return k; };
  el.remove = () => { if (el.parentElement) el.parentElement.kids = el.parentElement.kids.filter(x => x !== el); el.parentElement = null; };
  (kids || []).forEach(k => el.append(k));
  el.getAttribute = (n) => (n in el.attrs ? el.attrs[n] : null);
  el.setAttribute = (n, v) => { el.attrs[n] = String(v); };
  el.removeAttribute = (n) => { delete el.attrs[n]; };
  Object.defineProperty(el, "innerText", { get() { return el.kids.map(k => k.tag ? k.innerText : k.text).filter(Boolean).join("\n"); } });
  Object.defineProperty(el, "textContent", { get() { return el.innerText.replace(/\n/g, " "); } });
  Object.defineProperty(el, "tagName", { get() { return el.tag.toUpperCase(); } });
  Object.defineProperty(el, "readOnly", { get() { return "readonly" in el.attrs; } });
  Object.defineProperty(el, "disabled", { get() { return "disabled" in el.attrs; } });
  el.getClientRects = () => (el.attrs.hidden !== undefined ? [] : [1]);
  el.querySelectorAll = (s) => descendants(el).filter(e => matches(e, s));
  el.querySelector = (s) => el.querySelectorAll(s)[0] || null;
  el.closest = (s) => { let e = el; while (e) { if (e.tag && matches(e, s)) return e; e = e.parentElement; } return null; };
  return el;
};
let doc = null;
const realOpen = (u) => { calls.push("real popup " + u); return null; };
const setPage = (href, body) => {
  const u = new URL(href);
  globalThis.location = { href, origin: u.origin, pathname: u.pathname, hostname: u.hostname, search: u.search };
  doc = { body, readyState: "complete", querySelectorAll: (s) => body.querySelectorAll(s), querySelector: (s) => body.querySelector(s) };
  globalThis.document = doc;
  globalThis.window = globalThis;
  delete globalThis.__pacOpenPatched;
  delete globalThis.__pacOpened;
  globalThis.open = realOpen;
};
globalThis.fetch = async (u) => ({ status: SCENARIO.signedOut ? 401 : 200, ok: !SCENARIO.signedOut, json: async () => ({ user: SCENARIO.signedOut ? null : { id: "u" } }) });
const navigate = (href) => {
  const u = new URL(href);
  const key = u.origin + u.pathname;
  const build = SITES[key];
  setPage(href, build ? build() : mk("body"));
};
const SITES = {};
// claude.ai/plugins: Add (a menu) -> Add custom connector -> URL, Continue -> Name, Add -> the connector's sign-in.
SITES["https://claude.ai/plugins"] = () => {
  const body = mk("body");
  const main = body.append(mk("main", {}, [mk("h1", {}, ["Plugins"]), mk("p", {}, ["Your plugins and connectors"])]));
  const plugin = main.append(mk("div", {}, [mk("span", {}, ["Some plugin"]), mk("button", {}, ["Add"])]));
  plugin.kids[1].onclick = () => calls.push("WRONG: a plugin's Add was clicked");
  const add = main.append(mk("button", { "aria-haspopup": "menu" }, ["Add"]));
  add.onclick = () => {
    const menu = body.append(mk("div", { role: "menu" }, [mk("div", { role: "menuitem" }, ["Add custom connector"])]));
    menu.kids[0].onclick = () => {
      menu.remove();
      const dlg = body.append(mk("div", { role: "dialog" }, [mk("h2", {}, ["Add custom connector"])]));
      if (SCENARIO.passwordOnly) {
        dlg.append(mk("input", { type: "password", "aria-label": "Server URL" }));
      } else {
        dlg.append(mk("input", { type: "text", "aria-label": "Remote MCP server URL", placeholder: "https://" }));
      }
      if (SCENARIO.trustBox) dlg.append(mk("label", {}, [mk("input", { type: "checkbox" }), "I trust this application"]));
      const cont = dlg.append(mk("button", {}, ["Continue"]));
      cont.onclick = () => {
        cont.remove();
        dlg.append(mk("input", { type: "text", name: "name", placeholder: "Name" }));
        const ok = dlg.append(mk("button", {}, ["Add"]));
        ok.onclick = () => {
          const url = dlg.querySelectorAll("input")[0].value;
          const name = dlg.querySelector('input[name="name"]').value;
          calls.push("added " + name + " " + url);
          dlg.remove();
          window.open(SCENARIO.oauth);
        };
      };
    };
  };
  return body;
};
// The gateway's authorization page; posting the right code goes back to the agent.
SITES["https://gw.example.test/oauth/authorize"] = () => {
  const body = mk("body", {}, [mk("h1", {}, ["Connect to Ensemble"])]);
  const form = body.append(mk("form", { method: "post", action: "/oauth/authorize" }));
  form.append(mk("input", { type: "hidden", name: "client_id" }));
  const field = form.append(mk("input", { type: "text", name: "pair_code" }));
  form.append(mk("button", { type: "submit" }, ["Connect"]));
  form.requestSubmit = () => {
    calls.push("submitted on " + location.origin + " code " + field.value);
    if (field.value === SCENARIO.goodCode) navigate("https://claude.ai/api/mcp/auth_callback?code=x");
    else { const b = SITES["https://gw.example.test/oauth/authorize"](); b.append(mk("p", { class: "err" }, ["wrong code"])); setPage(location.href, b); }
  };
  return body;
};
// A look-alike page on another host with the same form.
SITES["https://evil.example/oauth/authorize"] = () => {
  const body = mk("body");
  const form = body.append(mk("form", { method: "post", action: "/oauth/authorize" }));
  const field = form.append(mk("input", { type: "text", name: "pair_code" }));
  form.requestSubmit = () => calls.push("WRONG: submitted on evil " + field.value);
  field.toString = () => "field";
  globalThis.__evilField = field;
  return body;
};
const page = {
  goto: async (u) => { calls.push("goto " + new URL(u).origin + new URL(u).pathname); navigate(u); },
  waitForLoadState: async () => {},
  waitForFunction: async (fn, arg) => { if (!fn(arg)) throw new Error("timeout"); },
  evaluate: async (fn, arg) => fn(arg),
  click: async (sel) => { const el = doc.querySelector(sel); if (!el) throw new Error("no element " + sel); calls.push("click " + el.innerText); if (el.onclick) el.onclick(); },
  fill: async (sel, v) => { const el = doc.querySelector(sel); if (!el) throw new Error("no field " + sel); if (el.attrs.type === "password") calls.push("WRONG: typed into a password field"); el.value = v; calls.push("fill " + (el.attrs["aria-label"] || el.attrs.name) + "=" + v); },
  url: () => location.href,
};
const task = { finish: async () => {} };
navigate("https://claude.ai/new");
`

type pairRun struct {
	Begin  mcpPairAnswer `json:"begin"`
	Finish mcpPairAnswer `json:"finish"`
	Calls  []string      `json:"calls"`
}

// runPairNode runs the begin script, then (between) and the finish script with code, in node over the harness.
func runPairNode(t *testing.T, scenario map[string]any, begin, between, finish string) pairRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	sb, _ := json.Marshal(scenario)
	if finish == "" {
		finish = "return null;"
	}
	src := "const SCENARIO = " + string(sb) + ";\n" + mcpPairHarness + `
(async () => {
  const out = {};
  try {
    out.begin = await (async () => {
` + begin + `
    })();
` + between + `
    out.finish = await (async () => {
` + finish + `
    })();
  } catch (e) { out.thrown = String(e && e.stack || e); }
  out.calls = calls;
  console.log(JSON.stringify(out));
})();
`
	p := filepath.Join(t.TempDir(), "pair.js")
	if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, p).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &raw); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if th, ok := raw["thrown"]; ok {
		t.Fatalf("script threw: %v", th)
	}
	var r pairRun
	_ = json.Unmarshal([]byte(strings.TrimSpace(string(out))), &r)
	return r
}

func joined(calls []string) string { return strings.Join(calls, " | ") }

func noWrong(t *testing.T, r pairRun) {
	t.Helper()
	if strings.Contains(joined(r.Calls), "WRONG") || strings.Contains(joined(r.Calls), "real popup") {
		t.Fatalf("the script did something it must not: %s", joined(r.Calls))
	}
}

// Claude's /plugins page, start to finish in the stand-in browser: the Add menu (not a plugin's own Add), Add custom
// connector, the URL, Continue, the name, Add; the sign-in popup is kept in the tab, which lands on the gateway's
// authorization page; the code is typed only there and the browser goes back to Claude.
func TestMCPPairClaudePluginsFlowInNode(t *testing.T) {
	a := New(SiteClaudeDuet, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	begin, ok := a.mcpPairBeginScript(cred, testPairReq)
	if !ok {
		t.Fatal("no begin script for Claude")
	}
	scenario := map[string]any{"oauth": testIssuerOrigin + "/oauth/authorize?client_id=c1&state=s", "goodCode": "ABCD-EFGH"}
	r := runPairNode(t, scenario, begin, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Begin.Origin != testIssuerOrigin || r.Begin.Path != "/oauth/authorize" ||
		r.Begin.Settings != "https://claude.ai/plugins" {
		t.Fatalf("begin %+v\n%s", r.Begin, joined(r.Calls))
	}
	for _, want := range []string{"goto https://claude.ai/plugins", "click Add", "click Add custom connector",
		"fill Remote MCP server URL=" + testIssuerOrigin + "/mcp", "click Continue", "fill name=Ensemble",
		"added Ensemble " + testIssuerOrigin + "/mcp", "goto " + testIssuerOrigin + "/oauth/authorize",
		"submitted on " + testIssuerOrigin + " code ABCD-EFGH"} {
		if !strings.Contains(joined(r.Calls), want) {
			t.Fatalf("missing %q in %s", want, joined(r.Calls))
		}
	}
	if r.Finish.State != "submitted" || r.Finish.Origin != "https://claude.ai" {
		t.Fatalf("finish %+v", r.Finish)
	}
	// A wrong code is reported, not retried.
	r = runPairNode(t, scenario, begin, "", mcpPairFinishScript(testPairReq, "WRONG-CODE"))
	if r.Finish.State != "code_rejected" {
		t.Fatalf("wrong code: %+v %s", r.Finish, joined(r.Calls))
	}
}

// The sign-in leading anywhere but the gateway's origin stops at once: the tab never goes there, and a page that
// changed hosts between the two steps gets no code even with the same form.
func TestMCPPairOriginGuardsInNode(t *testing.T) {
	a := New(SiteClaudeDuet, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	begin, _ := a.mcpPairBeginScript(cred, testPairReq)
	for _, oauth := range []string{"https://evil.example/oauth/authorize?client_id=c1", "https://gw.example.test.evil.example/oauth/authorize",
		"http://gw.example.test/oauth/authorize"} {
		r := runPairNode(t, map[string]any{"oauth": oauth}, begin, "", "")
		noWrong(t, r)
		if r.Begin.State != "origin_mismatch" || strings.Contains(joined(r.Calls), "goto "+provider.OriginOf(oauth)) {
			t.Fatalf("%s: %+v %s", oauth, r.Begin, joined(r.Calls))
		}
	}
	// Between the steps the tab ended on a look-alike page: the finish step refuses and types nothing.
	r := runPairNode(t, map[string]any{"oauth": testIssuerOrigin + "/oauth/authorize?c=1", "goodCode": "ABCD-EFGH"}, begin,
		`await page.goto("https://evil.example/oauth/authorize");`, mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Finish.State != "origin_mismatch" || r.Finish.Origin != "https://evil.example" || strings.Contains(joined(r.Calls), "submitted") {
		t.Fatalf("look-alike: %+v %s", r.Finish, joined(r.Calls))
	}
	// The finish step's own refusal leaves the look-alike field empty.
	if !strings.Contains(mcpPairFinishBody, "out.origin !== A.issuerOrigin") {
		t.Fatal("the finish step does not check the origin in the page")
	}
}

// Signed out, a password-only dialog, a risk acknowledgement: stop for the owner, typing nothing that is not the
// connector's URL or name.
func TestMCPPairStopsInNode(t *testing.T) {
	a := New(SiteClaudeDuet, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	begin, _ := a.mcpPairBeginScript(cred, testPairReq)
	oauth := testIssuerOrigin + "/oauth/authorize?c=1"
	r := runPairNode(t, map[string]any{"oauth": oauth, "signedOut": true}, begin, "", "")
	if r.Begin.State != "signed_out" || strings.Contains(joined(r.Calls), "click") || strings.Contains(joined(r.Calls), "fill") {
		t.Fatalf("signed out: %+v %s", r.Begin, joined(r.Calls))
	}
	r = runPairNode(t, map[string]any{"oauth": oauth, "passwordOnly": true}, begin, "", "")
	noWrong(t, r)
	if r.Begin.State != "unrecognized_layout" || r.Begin.Detail != "no_url_field" {
		t.Fatalf("password field: %+v %s", r.Begin, joined(r.Calls))
	}
	r = runPairNode(t, map[string]any{"oauth": oauth, "trustBox": true}, begin, "", "")
	noWrong(t, r)
	if r.Begin.State != "unrecognized_layout" || r.Begin.Detail != "needs_acknowledgement" || strings.Contains(joined(r.Calls), "added") {
		t.Fatalf("acknowledgement: %+v %s", r.Begin, joined(r.Calls))
	}
}

// The scripts compile as Persona runs them, for every provider that pairs; Gemini's checks the account's e-mail
// before anything, and only a Gemini credential with an e-mail pairs.
func TestMCPPairScripts(t *testing.T) {
	auth1 := 1
	gcred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "owner@example.com", AuthUser: &auth1})
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	for _, site := range []Site{SiteClaudeDuet, SiteGeminiTasks, SiteDots, SiteChatGPTWork, SiteChatGPTChat} {
		c := cred
		if site.Provider == SiteGeminiTasks.Provider {
			c = gcred
		}
		s, ok := New(site, nil).mcpPairBeginScript(c, testPairReq)
		if !ok || !MCPPairSupported(site.Provider) {
			t.Fatalf("%s: no pairing script", site.Provider)
		}
		checkNodeSyntax(t, "mcp_pair_begin_"+site.Provider, mcpPairSlot, s)
		if site.Provider == SiteGeminiTasks.Provider {
			for _, w := range []string{`"targetEmail":"owner@example.com"`, `__ensureGeminiAccount(page, ARGS.targetEmail, ARGS.authUser, ARGS.paths[0], false)`,
				`if (!ARGS.targetEmail) return stop("wrong_account", "no_email")`} {
				if !strings.Contains(s, w) {
					t.Fatalf("gemini script lacks %s", w)
				}
			}
		}
	}
	checkNodeSyntax(t, "mcp_pair_finish", mcpPairSlot, mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	if !personaBrowserSlotRe.MatchString(mcpPairSlot) {
		t.Fatalf("slot %q", mcpPairSlot)
	}
	if _, ok := New(SiteMuse, nil).mcpPairBeginScript(cred, testPairReq); ok || MCPPairSupported("muse") {
		t.Fatal("muse pairs")
	}
	// Neither script ever types into a sign-in.
	for _, s := range []string{mcpPairJS, mcpPairBeginBody, mcpPairFinishBody} {
		for _, w := range []string{"type=\"password\"]", "keyboard", "document.cookie", "localStorage"} {
			if strings.Contains(s, w) {
				t.Fatalf("pair script contains %q", w)
			}
		}
	}
}

// BeginMCPPair and FinishMCPPair run in the pac-mcp tab, and the guard in between: a begin answer on another host
// never leads to a finish run (so no code reaches the browser).
func TestMCPPairAdapterRuns(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	answers := []map[string]any{{"state": "authorize", "origin": "https://evil.example", "path": "/oauth/authorize"}}
	fd := &fakeDriver{name: "persona-hub"}
	fd.answer = func(req RunRequest) (RunResult, error) {
		a := answers[0]
		if len(answers) > 1 {
			answers = answers[1:]
		}
		return mcpAnswer(a)(req)
	}
	a := New(SiteClaudeDuet, fd)
	minted := 0
	mint := func(context.Context) (string, func(), error) { minted++; return "ABCD-EFGH", nil, nil }
	st, err := provider.RunMCPAutoPair(ctx, a, cred, testPairReq, mint)
	if err != nil || st.State != provider.MCPPairOriginMismatch || minted != 0 || len(fd.gotReqs) != 1 || fd.gotReqs[0].Slot != mcpPairSlot {
		t.Fatalf("evil: %+v %v minted %d runs %d", st, err, minted, len(fd.gotReqs))
	}
	answers = []map[string]any{{"state": "authorize", "origin": testIssuerOrigin, "path": "/oauth/authorize", "settings": "https://claude.ai/plugins"},
		{"state": "submitted", "origin": "https://claude.ai", "path": "/api/mcp/auth_callback"}}
	fd.gotReqs = nil
	st, err = provider.RunMCPAutoPair(ctx, a, cred, testPairReq, mint)
	if err != nil || st.State != provider.MCPPairSubmitted || minted != 1 || len(fd.gotReqs) != 2 ||
		!strings.Contains(fd.gotReqs[1].Script, `"code":"ABCD-EFGH"`) || strings.Contains(fd.gotReqs[0].Script, "ABCD-EFGH") {
		t.Fatalf("ok: %+v %v minted %d runs %d", st, err, minted, len(fd.gotReqs))
	}
}
