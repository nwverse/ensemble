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
  const m = c.match(/^([a-zA-Z0-9-]*)((?:#[\w-]+)?)((?:\.[\w-]+)*)((?:\[[^\]]+\])*)$/);
  if (!m) throw new Error("selector the harness cannot read: " + c);
  const attrs = [];
  const re = /\[([\w-]+)(?:([*^]?=)"([^"]*)"(?:\s+([iIsS]))?)?\]/g;
  let a;
  while ((a = re.exec(m[4]))) attrs.push({ n: a[1], op: a[2] || "", v: a[3], ci: String(a[4] || "").toLowerCase() === "i" });
  const classes = m[3] ? m[3].split(".").filter(Boolean) : [];
  return { tag: m[1].toLowerCase(), id: m[2] ? m[2].slice(1) : "", classes, attrs };
};
const matchCompound = (el, c) => {
  if (!el || !el.tag) return false;
  if (c.tag && el.tag !== c.tag) return false;
  if (c.id && el.attrs.id !== c.id) return false;
  for (const k of c.classes) if (!String(el.attrs.class || "").split(/\s+/).includes(k)) return false;
  for (const a of c.attrs) {
    const raw = el.attrs[a.n];
    if (raw === undefined) return false;
    const v = a.ci ? String(raw).toLowerCase() : String(raw);
    const want = a.ci ? String(a.v || "").toLowerCase() : String(a.v || "");
    if (a.op === "=" && v !== want) return false;
    if (a.op === "*=" && !v.includes(want)) return false;
    if (a.op === "^=" && !v.startsWith(want)) return false;
  }
  return true;
};
const matches = (el, sel) => sel.split(",").some(part => {
  const chain = (part.trim().match(/(?:[^\s\[]|\[[^\]]*\])+/g) || []).map(parseCompound);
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
  el.getBoundingClientRect = () => (el.attrs["data-zero-rect"] !== undefined || el.attrs.hidden !== undefined ? { width: 0, height: 0 } : { width: 100, height: 30 });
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
  doc = { body, readyState: "complete", querySelectorAll: (s) => body.querySelectorAll(s), querySelector: (s) => body.querySelector(s),
    getElementById: (id) => body.querySelectorAll("[id]").find(e => e.attrs.id === id) || null };
  globalThis.document = doc;
  globalThis.window = globalThis;
  delete globalThis.WIZ_global_data;
  if (u.hostname === "gemini.google.com" && !SCENARIO.signedOut) {
    const m = u.pathname.match(/^\/u\/(\d+)/);
    const idx = m ? m[1] : "0";
    const email = (SCENARIO.geminiUsers || {})[idx] || "";
    if (email) globalThis.WIZ_global_data = { SNlM0e: "tok", oPEP7c: email };
  }
  delete globalThis.__pacOpenPatched;
  delete globalThis.__pacOpened;
  globalThis.open = realOpen;
};
// fetch answers for the page it runs on: a blank tab cannot fetch a relative URL at all, another site has no such
// endpoint, and only the agent's own site knows whether its session is signed in.
const SITE_ORIGINS = ["https://claude.ai", "https://chatgpt.com"];
globalThis.fetch = async (u) => {
  calls.push("fetch " + location.origin + u);
  if (!/^https?:/.test(String(location.href))) throw new TypeError("Failed to parse URL from " + u);
  if (!SITE_ORIGINS.includes(location.origin)) return { status: 404, ok: false, json: async () => ({}) };
  return { status: SCENARIO.signedOut ? 401 : 200, ok: !SCENARIO.signedOut, json: async () => (SCENARIO.signedOut ? {} : { user: { id: "u" } }) };
};
const navigate = (href) => {
  const hop = (SCENARIO.redirects || {})[href.split("?")[0]];
  if (hop) { calls.push("redirect " + href.split("?")[0] + " -> " + hop); href = hop; }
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
  const card = main.append(mk("div", {}, [mk("span", {}, ["Linear"]), mk("button", {}, ["Add Linear to Claude"])]));
  card.kids[1].onclick = () => calls.push("WRONG: a card's Add was clicked");
  // The real page's Add: an icon glyph and the word; a menu button, or (ariaOnlyAdd) only an aria-label.
  const add = main.append(SCENARIO.ariaOnlyAdd ? mk("button", { "aria-label": "Add" }, ["\ue027"])
    : mk("button", { "aria-haspopup": "menu" }, [SCENARIO.pua ? "\ue027 Add" : "Add"]));
  add.onclick = () => {
    const menu = body.append(mk("div", { role: "menu" }, [mk("div", { role: "menuitem" }, [SCENARIO.pua ? "\ue099 Add custom connector" : "Add custom connector"])]));
    menu.kids[0].onclick = () => {
      menu.remove();
      const dlg = body.append(mk("div", { role: "dialog" }, [mk("h2", {}, ["Add custom connector"])]));
      // Step 1 as Claude draws it (Radix): a sibling <label for>, the field known by its example address only.
      dlg.append(mk("label", { for: "radix-url" }, ["Server URL"]));
      if (SCENARIO.passwordOnly) {
        dlg.append(mk("input", { type: "password", id: "radix-url", placeholder: "https://mcp.example.com/mcp" }));
      } else {
        dlg.append(mk("input", { type: "text", id: "radix-url", placeholder: "https://mcp.example.com/mcp" }));
      }
      if (SCENARIO.trustBox) dlg.append(mk("label", {}, [mk("input", { type: "checkbox" }), "I trust this application"]));
      const cont = dlg.append(mk("button", {}, ["Continue"]));
      cont.onclick = () => {
        cont.remove();
        // Step 2 comes after the service probes the server: a few seconds later, with a name of its own filled in.
        const step2 = () => {
          dlg.append(mk("span", { id: "radix-name-label" }, ["Name"]));
          dlg.append(mk("input", { type: "text", id: "radix-name", "aria-labelledby": "radix-name-label" }, [], { value: "Auto MCP" }));
          const ok = dlg.append(mk("button", {}, ["Add"]));
          ok.onclick = () => {
            const url = dlg.querySelector("#radix-url").value;
            const name = dlg.querySelector("#radix-name").value;
            calls.push("added " + name + " " + url);
            dlg.remove();
            if (SCENARIO.blankPopup) {
              const w = window.open("about:blank");
              setTimeout(() => { if (SCENARIO.blankPopup === "assign") w.location = SCENARIO.oauth; else w.location.href = SCENARIO.oauth; }, 500);
            } else {
              window.open(SCENARIO.oauth);
            }
          };
        };
        if (SCENARIO.step2Delay < 0) return; // the second step never comes
        const due = vnow + (SCENARIO.step2Delay === undefined ? 3000 : SCENARIO.step2Delay);
        const tick = () => { if (vnow >= due) step2(); else realSetTimeout(tick, 0); };
        tick();
      };
    };
  };
  return body;
};
// chatgpt.com/plugins (developer mode on): Add custom MCP server -> name and URL -> Create -> the sign-in.
SITES["https://chatgpt.com/plugins"] = () => {
  const body = mk("body");
  const main = body.append(mk("main", {}, [mk("h1", {}, ["Plugins"])]));
  const add = main.append(mk("button", {}, ["Add custom MCP server"]));
  add.onclick = () => {
    const dlg = body.append(mk("div", { role: "dialog" }, [mk("h2", {}, ["New MCP server"])]));
    dlg.append(mk("input", { type: "text", name: "name", placeholder: "Name" }));
    dlg.append(mk("input", { type: "url", "aria-label": "MCP server URL" }));
    const ok = dlg.append(mk("button", {}, ["Create"]));
    ok.onclick = () => {
      calls.push("added " + dlg.querySelectorAll("input")[0].value + " " + dlg.querySelectorAll("input")[1].value);
      dlg.remove();
      window.open(SCENARIO.oauth);
    };
  };
  return body;
};
SITES["https://other.example/"] = () => mk("body", {}, [mk("main", {}, [mk("h1", {}, ["Another site"])])]);
// The gateway's authorization page; posting the right code goes back to the agent.
SITES["https://gw.example.test/oauth/authorize"] = () => {
  const body = mk("body", {}, [mk("h1", {}, ["Connect to Ensemble"])]);
  const form = body.append(mk("form", { method: "post", action: "/oauth/authorize" }));
  form.append(mk("input", { type: "hidden", name: "client_id" }));
  const field = form.append(mk("input", { type: "text", name: "pair_code" }));
  form.append(mk("button", { type: "submit" }, ["Connect"]));
  form.requestSubmit = () => {
    calls.push("submitted on " + location.origin + " code " + field.value);
    if (field.value === SCENARIO.goodCode) navigate(SCENARIO.callback || "https://claude.ai/api/mcp/auth_callback?code=x");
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
let snapNodes = {};
let snapSeq = 0;
const page = {
  goto: async (u) => { calls.push("goto " + new URL(u).origin + new URL(u).pathname); navigate(u); },
  waitForLoadState: async () => {},
  waitForFunction: async (fn, arg) => { if (!fn(arg)) throw new Error("timeout"); },
  evaluate: async (fn, arg) => new Function("document", "window", "location", "navigator", "fetch", "__arg", "return (" + fn.toString() + ")(__arg)")(doc, globalThis, globalThis.location, globalThis.navigator, globalThis.fetch, arg),
  snapshot: async (opts) => {
    if (opts && opts.scope === "subtree" && opts.root) {
      const host = snapNodes[opts.root];
      if (!host || !host._subButtons) return "";
      const out = ["iframe [ref=" + opts.root.slice(1) + ", url=" + (host.attrs.src || "") + "]"];
      for (const b of host._subButtons) {
        if (b.removed) continue;
        const id = ++snapSeq;
        snapNodes["@" + id] = b;
        if (b.attrs["aria-label"]) {
          out.push('  button "' + b.attrs["aria-label"] + '" [ref=' + id + ', loc=css:button[aria-label="' + b.attrs["aria-label"] + '"]]');
        } else {
          out.push('  button [ref=' + id + ', loc=role:button[name="' + b.innerText + '"]]');
          out.push('    text "' + b.innerText + '"');
        }
      }
      return out.join("\n");
    }
    snapNodes = {};
    const out = ["root"];
    for (const f of doc.querySelectorAll("iframe")) {
      const id = ++snapSeq;
      snapNodes["@" + id] = f;
      out.push("  iframe [ref=" + id + ", url=" + (f.attrs.src || "") + "]");
    }
    return out.join("\n");
  },
  click: async (sel) => {
    const el = String(sel).startsWith("@") ? snapNodes[sel] : doc.querySelector(sel);
    if (!el || el.removed) throw new Error("no element " + sel);
    if (el.disabled || el.attrs["aria-disabled"] === "true" || (el.closest && el.closest("[inert]")) || el.getBoundingClientRect().width === 0) throw new Error("not clickable " + sel);
    calls.push("click " + (el.innerText || el.attrs["aria-label"] || el.tag));
    if (el.onclick) el.onclick();
  },
  fill: async (sel, v) => { const el = doc.querySelector(sel); if (!el) throw new Error("no field " + sel); if (el.closest("[inert]") || el.getBoundingClientRect().width === 0) throw new Error("hidden/inert field " + sel); if (el.attrs.type === "password") calls.push("WRONG: typed into a password field"); el.value = v; calls.push("fill " + (el.attrs["aria-label"] || el.attrs.name || el.attrs.id || el.attrs.placeholder) + "=" + v); if (el.oninput) el.oninput(); },
  url: () => location.href,
};
const task = { finish: async () => {} };
navigate(SCENARIO.start || "https://claude.ai/new");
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
		"fill radix-url=" + testIssuerOrigin + "/mcp", "click Continue", "fill radix-name=Ensemble",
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

// The pac-mcp tab starts blank or on another site (the last account's): the site's sign-in is asked only once the tab
// is on the agent's own site, so a signed-in Claude or ChatGPT account is not taken for signed out, and a signed-out
// one still stops at signed_out without a click.
func TestMCPPairSignInCheckedOnTheSite(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	claude, _ := New(SiteClaudeDuet, nil).mcpPairBeginScript(cred, testPairReq)
	dots, _ := New(SiteDots, nil).mcpPairBeginScript(cred, testPairReq)
	oauth := testIssuerOrigin + "/oauth/authorize?client_id=c1"
	for _, tc := range []struct {
		name, script, site, callback string
	}{
		{"claude", claude, "https://claude.ai", "https://claude.ai/api/mcp/auth_callback?code=x"},
		{"chatgpt", dots, "https://chatgpt.com", "https://chatgpt.com/connector_platform_oauth_redirect?code=x"},
	} {
		for _, start := range []string{"about:blank", "https://other.example/", "https://claude.ai/new", "https://chatgpt.com/"} {
			r := runPairNode(t, map[string]any{"oauth": oauth, "goodCode": "ABCD-EFGH", "start": start, "callback": tc.callback},
				tc.script, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
			noWrong(t, r)
			if r.Begin.State != "authorize" || r.Finish.State != "submitted" {
				t.Fatalf("%s from %s: begin %+v finish %+v\n%s", tc.name, start, r.Begin, r.Finish, joined(r.Calls))
			}
			// The only session check ran on the agent's own site.
			for _, c := range r.Calls {
				if strings.HasPrefix(c, "fetch ") && !strings.HasPrefix(c, "fetch "+tc.site+"/") {
					t.Fatalf("%s from %s: session checked off the site: %s", tc.name, start, joined(r.Calls))
				}
			}
			if !strings.Contains(joined(r.Calls), "added Ensemble "+testIssuerOrigin+"/mcp") {
				t.Fatalf("%s from %s: connector not added: %s", tc.name, start, joined(r.Calls))
			}
			// Really signed out: stops on the site, before any click.
			r = runPairNode(t, map[string]any{"oauth": oauth, "start": start, "signedOut": true}, tc.script, "", "")
			if r.Begin.State != "signed_out" || strings.Contains(joined(r.Calls), "click") || strings.Contains(joined(r.Calls), "fill") {
				t.Fatalf("%s from %s signed out: %+v %s", tc.name, start, r.Begin, joined(r.Calls))
			}
		}
	}
}

// Claude's real controls carry icon glyphs (private use area) in their words, and the Add menu button may be an icon
// button known only by its aria-label: both are found, and neither a card's "Add <plugin> to Claude" nor a plain
// text "Add" is ever clicked.
func TestMCPPairClaudeIconGlyphsAndAriaAdd(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	begin, _ := New(SiteClaudeDuet, nil).mcpPairBeginScript(cred, testPairReq)
	for _, sc := range []map[string]any{{"pua": true}, {"ariaOnlyAdd": true, "pua": true}} {
		sc["oauth"] = testIssuerOrigin + "/oauth/authorize?c=1"
		r := runPairNode(t, sc, begin, "", "")
		noWrong(t, r)
		if r.Begin.State != "authorize" || !strings.Contains(joined(r.Calls), "Add custom connector |") ||
			!strings.Contains(joined(r.Calls), "added Ensemble "+testIssuerOrigin+"/mcp") {
			t.Fatalf("%v: %+v\n%s", sc, r.Begin, joined(r.Calls))
		}
	}
	// The glyphs are stripped by the shared word normalizer.
	if !strings.Contains(mcpPairPrelude, `\uE000-\uF8FF`) || !strings.Contains(mcpPairPrelude, `\u200B-\u200D`) {
		t.Fatal("the normalizer keeps icon glyphs")
	}
}

// Claude's second step renders seconds after Continue (the service probes the server) with a name of its own: the
// run waits for it, replaces the name with "Ensemble" and adds the connector; the server URL field is found by its
// <label for> and example address.
func TestMCPPairClaudeWaitsForStepTwo(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	begin, _ := New(SiteClaudeDuet, nil).mcpPairBeginScript(cred, testPairReq)
	for _, delay := range []int{0, 1500, 5000, 12000} {
		r := runPairNode(t, map[string]any{"oauth": testIssuerOrigin + "/oauth/authorize?c=1", "step2Delay": delay}, begin, "", "")
		noWrong(t, r)
		if r.Begin.State != "authorize" || !strings.Contains(joined(r.Calls), "fill radix-url="+testIssuerOrigin+"/mcp") ||
			!strings.Contains(joined(r.Calls), "added Ensemble "+testIssuerOrigin+"/mcp") {
			t.Fatalf("delay %d: %+v\n%s", delay, r.Begin, joined(r.Calls))
		}
	}
	// Never shown: stops without clicking anything else.
	r := runPairNode(t, map[string]any{"oauth": testIssuerOrigin + "/oauth/authorize?c=1", "step2Delay": -1}, begin, "", "")
	if r.Begin.State != "unrecognized_layout" || strings.Contains(joined(r.Calls), "added") {
		t.Fatalf("no step two: %+v\n%s", r.Begin, joined(r.Calls))
	}
}

// Popups: a blank popup pointed at the sign-in afterwards (location.href or location =) is followed; the agent's own
// site relaying to the gateway is followed and checked where it lands; a third-party popup, directly or after a
// blank one, or a relay landing on a third party, stops with origin_mismatch and no code.
func TestMCPPairPopupsAndRelays(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	begin, _ := New(SiteClaudeDuet, nil).mcpPairBeginScript(cred, testPairReq)
	good := testIssuerOrigin + "/oauth/authorize?client_id=c1"
	relay := "https://claude.ai/api/mcp/oauth/start"
	for _, sc := range []map[string]any{
		{"oauth": good, "blankPopup": "href"},
		{"oauth": good, "blankPopup": "assign"},
		{"oauth": relay + "?s=1", "redirects": map[string]string{relay: good}},
	} {
		sc["goodCode"] = "ABCD-EFGH"
		r := runPairNode(t, sc, begin, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
		noWrong(t, r)
		if r.Begin.State != "authorize" || r.Begin.Origin != testIssuerOrigin || r.Finish.State != "submitted" {
			t.Fatalf("%v: begin %+v finish %+v\n%s", sc, r.Begin, r.Finish, joined(r.Calls))
		}
	}
	for _, sc := range []map[string]any{
		{"oauth": "https://evil.example/oauth/authorize", "blankPopup": "href"},
		{"oauth": "https://evil.example/oauth/authorize", "blankPopup": "assign"},
	} {
		r := runPairNode(t, sc, begin, "", "")
		noWrong(t, r)
		if r.Begin.State != "origin_mismatch" || r.Begin.Origin != "https://evil.example" || strings.Contains(joined(r.Calls), "goto https://evil.example") {
			t.Fatalf("%v: %+v\n%s", sc, r.Begin, joined(r.Calls))
		}
	}
	// A relay on the agent's site that lands on a third party: navigated (no code exists), then refused there.
	r := runPairNode(t, map[string]any{"oauth": relay + "?s=1", "redirects": map[string]string{relay: "https://evil.example/oauth/authorize"}},
		begin, "", "")
	noWrong(t, r)
	if r.Begin.State != "origin_mismatch" || r.Begin.Origin != "https://evil.example" || strings.Contains(joined(r.Calls), "submitted") {
		t.Fatalf("relay to evil: %+v\n%s", r.Begin, joined(r.Calls))
	}
	// And the Go guard mints nothing for it.
	st := provider.MCPPairStage{State: provider.MCPPairState(r.Begin.State), Origin: r.Begin.Origin, Path: r.Begin.Path}
	if provider.AtGatewayAuthorize(st, testIssuerOrigin) {
		t.Fatal("the guard accepts the third-party page")
	}
}

// Driver failures are told apart: a deadline or a busy browser is browser_busy, anything else an upstream error.
func TestMCPPairRunErrorClasses(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	for _, tc := range []struct {
		res  RunResult
		err  error
		code string
	}{
		{err: context.DeadlineExceeded, code: provider.CodeBrowserBusy},
		{res: RunResult{Error: "script timed out after 100000ms"}, code: provider.CodeBrowserBusy},
		{res: RunResult{Error: "browser is busy"}, code: provider.CodeBrowserBusy},
		{res: RunResult{Error: "ReferenceError: x is not defined"}, code: provider.CodeUpstreamError},
	} {
		fd := &fakeDriver{name: "persona-hub", answer: func(RunRequest) (RunResult, error) { return tc.res, tc.err }}
		_, err := New(SiteClaudeDuet, fd).BeginMCPPair(context.Background(), cred, testPairReq)
		if provider.CodeOf(err) != tc.code {
			t.Errorf("%+v %v: %v, want %s", tc.res, tc.err, err, tc.code)
		}
	}
	// browser_busy from the driver stops the pairing as browser_busy, minting nothing.
	fd := &fakeDriver{name: "persona-hub", answer: func(RunRequest) (RunResult, error) { return RunResult{Error: "tab is busy"}, nil }}
	st, _ := provider.RunMCPAutoPair(context.Background(), New(SiteClaudeDuet, fd), cred, testPairReq,
		func(context.Context) (string, func(), error) { t.Fatal("minted"); return "", nil, nil })
	if st.State != provider.MCPPairBrowserBusy {
		t.Fatalf("state %s", st.State)
	}
}

// Real ChatGPT /plugins flows: (1) Chinese menu ("添加" -> "添加自定义 MCP 服务器"), inert background input ignored,
// Radix role="checkbox" whose hidden backing <input> remains unchecked, disabled submit enabling after tick, and
// delayed "继续连接到 <Name>" modal; (2) English menu ("Add" -> "Add custom MCP server"); (3) existing sidebar
// plugin link ("Ensemble") both unconnected (opens /plugins/plugin_... -> click Connect) and already connected.
func TestMCPPairChatGPTRealLayoutsInNode(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	oauth := testIssuerOrigin + "/oauth/authorize?client_id=c1&state=s"
	cb := "https://chatgpt.com/connector_platform_oauth_redirect?code=x"

	buildChatGPTMenuScript := `
SITES["https://chatgpt.com/plugins"] = () => {
  const body = mk("body");
  if (SCENARIO.inertTrap) {
    const trap = body.append(mk("div", { role: "dialog", inert: "" }, [
      mk("input", { type: "text", placeholder: SCENARIO.zh ? "自定义工具" : "Custom tool" }),
    ]));
    void trap;
  }
  const nav = body.append(mk("nav"));
  if (SCENARIO.sidebarPlugin) {
    const link = nav.append(mk("a", { href: "/plugins/plugin_asdk_app_demo" }, [SCENARIO.sidebarPlugin]));
    link.onclick = () => {
      const detail = mk("body", {}, [mk("main", {}, [
        mk("h1", {}, [SCENARIO.sidebarPlugin]),
        ...(SCENARIO.alreadyConnected
          ? [mk("button", {}, [SCENARIO.zh ? "断开连接" : "Disconnect"])]
          : (SCENARIO.continueConnectingAria
            ? [mk("button", { "aria-label": SCENARIO.zh ? "继续连接应用" : "Continue connecting app" }, [])]
            : [mk("button", { "aria-label": SCENARIO.zh ? "连接" : "Connect" }, [SCENARIO.zh ? "连接" : "Connect"])])),
      ])]);
      const act = detail.querySelector("main button");
      if (!SCENARIO.alreadyConnected) {
        act.onclick = () => { calls.push("detail connect " + SCENARIO.sidebarPlugin); navigate(SCENARIO.oauth); };
      }
      setPage("https://chatgpt.com/plugins/plugin_asdk_app_demo", detail);
    };
  }
  const main = body.append(mk("main", {}, [mk("h1", {}, [SCENARIO.zh ? "插件" : "Plugins"])]));
  const add = main.append(mk("button", { "aria-haspopup": "menu", "aria-label": SCENARIO.zh ? "添加" : "Add" }, [SCENARIO.zh ? "添加" : "Add"]));
  add.onclick = () => {
    const menu = body.append(mk("div", { role: "menu" }, [
      mk("div", { role: "menuitem" }, [SCENARIO.zh ? "创建插件" : "Create plugin"]),
      mk("div", { role: "menuitem" }, [SCENARIO.zh ? "添加自定义 MCP 服务器" : "Add custom MCP server"]),
    ]));
    menu.kids[1].onclick = () => {
      menu.remove();
      const dlg = body.append(mk("div", { role: "dialog" }, [mk("h2", {}, [SCENARIO.zh ? "添加自定义 MCP 服务器" : "Add custom MCP server"])]));
      dlg.append(mk("label", {}, [SCENARIO.zh ? "名称" : "Name", mk("input", { placeholder: SCENARIO.zh ? "自定义工具" : "Custom tool" })]));
      dlg.append(mk("label", {}, [SCENARIO.zh ? "描述（可选）" : "Description", mk("textarea", { placeholder: "desc" })]));
      dlg.append(mk("input", { type: "url", "aria-label": SCENARIO.zh ? "服务器 URL" : "Server URL", placeholder: "https://example.com/mcp" }));
      const rad = mk("button", { type: "button", role: "checkbox", "aria-checked": "false", "aria-labelledby": "cg-ack" }, []);
      const back = mk("input", { type: "checkbox" });
      dlg.append(mk("label", {}, [
        mk("span", { id: "cg-ack" }, [SCENARIO.zh ? "我已了解，并希望继续" : "I understand and want to continue"]),
        rad, back,
      ]));
      const ok = dlg.append(mk("button", { type: "submit", disabled: "" }, [SCENARIO.zh ? "创建为插件" : "Create as a plugin"]));
      rad.onclick = () => {
        rad.attrs["aria-checked"] = "true";
        // Simulate Radix keeping hidden <input> unchecked in DOM while enabling submit button.
        delete ok.attrs.disabled;
        calls.push("ticked chatgpt consent");
      };
      ok.onclick = () => {
        const name = dlg.querySelector("input").value;
        const url = dlg.querySelector('input[type="url"]').value;
        calls.push("created chatgpt " + name + " " + url);
        const waitCont = () => {
          dlg.kids = [];
          const btn = dlg.append(mk("button", {}, [(SCENARIO.zh ? "继续连接到 " : "Continue to ") + name]));
          btn.onclick = () => { dlg.remove(); window.open(SCENARIO.oauth); };
        };
        const due = vnow + 3000;
        const tick = () => { if (vnow >= due) waitCont(); else realSetTimeout(tick, 0); };
        tick();
      };
    };
  };
  return body;
};
`

	// 1. ZH menu + inert dialog + Radix checkbox + delayed Continue modal.
	begin, _ := New(SiteDots, nil).mcpPairBeginScript(cred, testPairReq)
	r := runPairNode(t, map[string]any{"start": "about:blank", "oauth": oauth, "callback": cb, "goodCode": "ABCD-EFGH", "zh": true, "inertTrap": true},
		buildChatGPTMenuScript+begin, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Finish.State != "submitted" || !strings.Contains(joined(r.Calls), "created chatgpt Ensemble "+testIssuerOrigin+"/mcp") {
		t.Fatalf("chatgpt zh: begin=%+v finish=%+v\n%s", r.Begin, r.Finish, joined(r.Calls))
	}

	// 2. EN menu with ChatGPT Work sibling name "Ensemble Work".
	workReq := provider.MCPPairRequest{ServerURL: testIssuerOrigin + "/mcp", IssuerOrigin: testIssuerOrigin, Name: "Ensemble Work"}
	workBegin, _ := New(SiteChatGPTWork, nil).mcpPairBeginScript(cred, workReq)
	r = runPairNode(t, map[string]any{"start": "about:blank", "oauth": oauth, "callback": cb, "goodCode": "ABCD-EFGH", "zh": false},
		buildChatGPTMenuScript+workBegin, "", mcpPairFinishScript(workReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Finish.State != "submitted" || !strings.Contains(joined(r.Calls), "created chatgpt Ensemble Work "+testIssuerOrigin+"/mcp") {
		t.Fatalf("chatgpt en work: begin=%+v finish=%+v\n%s", r.Begin, r.Finish, joined(r.Calls))
	}

	// 3. Reusing existing sidebar plugin (unconnected -> Connect -> OAuth).
	r = runPairNode(t, map[string]any{"start": "about:blank", "oauth": oauth, "callback": cb, "goodCode": "ABCD-EFGH", "zh": true, "sidebarPlugin": "Ensemble"},
		buildChatGPTMenuScript+begin, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Finish.State != "submitted" || !strings.Contains(joined(r.Calls), "detail connect Ensemble") || strings.Contains(joined(r.Calls), "created chatgpt") {
		t.Fatalf("chatgpt existing: begin=%+v finish=%+v\n%s", r.Begin, r.Finish, joined(r.Calls))
	}

	// 4. Existing sidebar plugin already connected -> stops cleanly as already_connected.
	r = runPairNode(t, map[string]any{"start": "about:blank", "oauth": oauth, "zh": true, "sidebarPlugin": "Ensemble", "alreadyConnected": true},
		buildChatGPTMenuScript+begin, "", "")
	noWrong(t, r)
	if r.Begin.State != "already_connected" || strings.Contains(joined(r.Calls), "detail connect") {
		t.Fatalf("chatgpt already connected: %+v\n%s", r.Begin, joined(r.Calls))
	}

	// 5. Existing sidebar plugin showing icon/aria-only "继续连接应用" reaches /oauth/authorize.
	r = runPairNode(t, map[string]any{"start": "about:blank", "oauth": oauth, "callback": cb, "goodCode": "ABCD-EFGH", "zh": true, "sidebarPlugin": "Ensemble", "continueConnectingAria": true},
		buildChatGPTMenuScript+begin, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Finish.State != "submitted" || !strings.Contains(joined(r.Calls), "detail connect Ensemble") {
		t.Fatalf("chatgpt continue connecting aria: begin=%+v finish=%+v\n%s", r.Begin, r.Finish, joined(r.Calls))
	}

	// 6. Gateway returning "unknown client" on /oauth/authorize surfaces detail "stale_client".
	staleGW := `SITES["` + testIssuerOrigin + `/oauth/authorize"] = () => mk("body", {}, [mk("pre", {}, ["unknown client"])]);` + "\n"
	r = runPairNode(t, map[string]any{"start": "about:blank", "oauth": oauth, "zh": true, "sidebarPlugin": "Ensemble", "continueConnectingAria": true},
		buildChatGPTMenuScript+staleGW+begin, "", "")
	noWrong(t, r)
	if r.Begin.State != "unrecognized_layout" || r.Begin.Detail != "stale_client" {
		t.Fatalf("chatgpt stale client: %+v\n%s", r.Begin, joined(r.Calls))
	}
}

// Real Gemini /u/<n>/apps -> /u/<n>/customize/connectors flows (EN and ZH "关联应用"), skipping zero-sized hidden
// duplicate buttons, waiting for Next/下一步 to enable after filling the URL, ticking the Consent dialog checkbox
// only when the server URL is shown, and also succeeding when Next skips straight to OAuth without a step 2 form.
func TestMCPPairGeminiRealLayoutsInNode(t *testing.T) {
	auth0, auth2 := 0, 2
	credEN := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "owner@example.com", AuthUser: &auth0})
	credZH := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "other@example.com", AuthUser: &auth2})
	oauth := testIssuerOrigin + "/oauth/authorize?client_id=g1&state=s"
	cb := "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-demo?code=x"

	buildGeminiScript := `
const makeGeminiPage = (idx, zh) => () => {
  const body = mk("body");
  const main = body.append(mk("main", {}, [mk("h1", {}, [zh ? "关联应用" : "Connectors"])]));
  // Hidden zero-sized duplicate button must be skipped without error.
  const ghost = main.append(mk("button", { "aria-label": zh ? "创建自定义应用" : "Create custom app", "data-zero-rect": "1" }, [zh ? "自定义" : "Custom"]));
  ghost.onclick = () => calls.push("WRONG: zero-rect button clicked");
  const realBtn = main.append(mk("button", { "aria-label": zh ? "创建自定义应用" : "Create custom app" }, [zh ? "自定义" : "Custom"]));
  realBtn.onclick = () => {
    const dlg = body.append(mk("div", { role: "dialog" }, [mk("h2", { id: "custom-mcp-registration-dialog-title" }, [zh ? "连接到 MCP 服务器" : "Connect to an MCP server"])]));
    const urlIn = dlg.append(mk("input", { type: "url", id: "mcp-url-input", name: "url" }));
    const nextBtn = dlg.append(mk("button", { disabled: "" }, [zh ? "下一步" : "Next"]));
    urlIn.oninput = () => {
      setTimeout(() => { delete nextBtn.attrs.disabled; }, 200);
    };
    nextBtn.onclick = () => {
      if (SCENARIO.directOAuthOnNext) {
        dlg.remove();
        window.open(SCENARIO.oauth);
        return;
      }
      dlg.remove();
      const consent = body.append(mk("div", { role: "dialog" }, [
        mk("h1", { id: "custom-mcp-app-consent-dialog-title" }, [zh ? "关联此 MCP 服务器" : "Connect this MCP server"]),
        mk("p", {}, [SCENARIO.mismatchConsentURL ? "https://other.example/mcp" : urlIn.value]),
      ]));
      const chk = mk("input", { type: "checkbox", id: "mat-mdc-checkbox-0-input" });
      consent.append(mk("label", {}, [chk, zh ? "我了解并接受关联此自定义应用所带来的安全和隐私风险。" : "I understand and accept the security and privacy risks of connecting this custom app."]));
      const connBtn = consent.append(mk("button", { disabled: "" }, [zh ? "关联" : "Connect"]));
      chk.onclick = () => { chk.checked = true; delete connBtn.attrs.disabled; calls.push("ticked gemini consent"); };
      connBtn.onclick = () => {
        calls.push("connected gemini " + urlIn.value);
        consent.remove();
        if (SCENARIO.loginIframe) {
          const dlg2 = body.append(mk("gal-data-usage-notice-dialog", { role: "dialog" }));
          const ifr = dlg2.append(mk("iframe", { src: "https://accounts.google.com/ServiceLogin?continue=https%3A%2F%2Fmyaccount.google.com%2Fu%2F0%2Faccountlinking%2Fusage%2Fnotice" }));
          const contBtn = mk("button", {}, ["Continue"]);
          contBtn.onclick = () => calls.push("WRONG: clicked login Continue");
          const agreeBtn = mk("button", {}, ["Agree and continue"]);
          agreeBtn.onclick = () => calls.push("WRONG: clicked inside login iframe");
          ifr._subButtons = [contBtn, agreeBtn];
          return;
        }
        if (!SCENARIO.googleLinking) {
          window.open(SCENARIO.oauth);
          return;
        }
        const gal = body.append(mk("gal-data-usage-notice-dialog", { role: "dialog" }));
        const ifr = gal.append(mk("iframe", { src: "https://myaccount.google.com/u/" + idx + "/accountlinking/usage/notice?session_key=s1&origin=https%3A%2F%2Fgemini.google.com" }));
        setTimeout(() => {
          const accordionBtn = mk("button", {}, ["Execute Model Context Protocol (MCP) server tools"]);
          accordionBtn.onclick = () => calls.push("WRONG: clicked accordion");
          const cancelBtn = mk("button", {}, [zh ? "取消" : "Cancel"]);
          cancelBtn.onclick = () => calls.push("WRONG: clicked linking cancel");
          const agreeBtn = mk("button", {}, [zh ? "同意并继续" : "Agree and continue"]);
          const scrollBtn = mk("button", { "aria-label": zh ? "向下滚动" : "Scroll down" }, [""]);
          scrollBtn.onclick = () => { scrollBtn.removed = true; calls.push("gal scrolled"); };
          agreeBtn.onclick = () => { calls.push("gal agreed"); navigate(SCENARIO.oauth); };
          ifr._subButtons = [accordionBtn, cancelBtn, agreeBtn, scrollBtn];
        }, SCENARIO.linkingDelay || 0);
      };
    };
  };
  return body;
};
SITES["https://gemini.google.com/u/0/customize/connectors"] = makeGeminiPage(0, false);
SITES["https://gemini.google.com/u/2/customize/connectors"] = makeGeminiPage(2, true);
`

	// 1. EN /u/0/apps -> /u/0/customize/connectors
	beginEN, _ := New(SiteGeminiTasks, nil).mcpPairBeginScript(credEN, testPairReq)
	scEN := map[string]any{
		"start":       "about:blank",
		"oauth":       oauth,
		"callback":    cb,
		"goodCode":    "ABCD-EFGH",
		"geminiUsers": map[string]string{"0": "owner@example.com", "2": "other@example.com"},
		"redirects":   map[string]string{"https://gemini.google.com/u/0/apps": "https://gemini.google.com/u/0/customize/connectors"},
	}
	r := runPairNode(t, scEN, buildGeminiScript+beginEN, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Finish.State != "submitted" || !strings.Contains(joined(r.Calls), "connected gemini "+testIssuerOrigin+"/mcp") {
		t.Fatalf("gemini en: begin=%+v finish=%+v\n%s", r.Begin, r.Finish, joined(r.Calls))
	}

	// 2. ZH /u/2/apps -> /u/2/customize/connectors with <h1>关联应用</h1>
	beginZH, _ := New(SiteGeminiTasks, nil).mcpPairBeginScript(credZH, testPairReq)
	scZH := map[string]any{
		"start":       "about:blank",
		"oauth":       oauth,
		"callback":    cb,
		"goodCode":    "ABCD-EFGH",
		"geminiUsers": map[string]string{"0": "owner@example.com", "2": "other@example.com"},
		"redirects":   map[string]string{"https://gemini.google.com/u/2/apps": "https://gemini.google.com/u/2/customize/connectors"},
	}
	r = runPairNode(t, scZH, buildGeminiScript+beginZH, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Finish.State != "submitted" || !strings.Contains(joined(r.Calls), "connected gemini "+testIssuerOrigin+"/mcp") {
		t.Fatalf("gemini zh: begin=%+v finish=%+v\n%s", r.Begin, r.Finish, joined(r.Calls))
	}

	// 3. Next directly opening OAuth must NOT fail with no_submit.
	scDirect := map[string]any{
		"start":             "about:blank",
		"oauth":             oauth,
		"callback":          cb,
		"goodCode":          "ABCD-EFGH",
		"directOAuthOnNext": true,
		"geminiUsers":       map[string]string{"0": "owner@example.com"},
		"redirects":         map[string]string{"https://gemini.google.com/u/0/apps": "https://gemini.google.com/u/0/customize/connectors"},
	}
	r = runPairNode(t, scDirect, buildGeminiScript+beginEN, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
	noWrong(t, r)
	if r.Begin.State != "authorize" || r.Finish.State != "submitted" {
		t.Fatalf("gemini direct oauth: begin=%+v finish=%+v\n%s", r.Begin, r.Finish, joined(r.Calls))
	}

	// 4. Consent dialog showing a different URL must NOT auto-tick the checkbox.
	scMismatch := map[string]any{
		"start":              "about:blank",
		"oauth":              oauth,
		"geminiUsers":        map[string]string{"0": "owner@example.com"},
		"mismatchConsentURL": true,
		"redirects":          map[string]string{"https://gemini.google.com/u/0/apps": "https://gemini.google.com/u/0/customize/connectors"},
	}
	r = runPairNode(t, scMismatch, buildGeminiScript+beginEN, "", "")
	noWrong(t, r)
	if r.Begin.State != "unrecognized_layout" || r.Begin.Detail != "needs_acknowledgement" || strings.Contains(joined(r.Calls), "ticked gemini consent") {
		t.Fatalf("gemini mismatch url: %+v\n%s", r.Begin, joined(r.Calls))
	}

	// 5. Cross-origin Google Account Linking usage notice iframe (EN & ZH): scrolls inside iframe subtree,
	// ignores accordion/Cancel, clicks Agree and continue / 同意并继续, and lands on gateway authorize.
	for _, tc := range []struct {
		name  string
		idx   string
		email string
		begin string
	}{
		{"en", "0", "owner@example.com", beginEN},
		{"zh", "2", "other@example.com", beginZH},
	} {
		scLink := map[string]any{
			"start":         "about:blank",
			"oauth":         oauth,
			"callback":      cb,
			"goodCode":      "ABCD-EFGH",
			"googleLinking": true,
			"linkingDelay":  3500,
			"geminiUsers":   map[string]string{"0": "owner@example.com", "2": "other@example.com"},
			"redirects":     map[string]string{"https://gemini.google.com/u/" + tc.idx + "/apps": "https://gemini.google.com/u/" + tc.idx + "/customize/connectors"},
		}
		r = runPairNode(t, scLink, buildGeminiScript+tc.begin, "", mcpPairFinishScript(testPairReq, "ABCD-EFGH"))
		noWrong(t, r)
		if r.Begin.State != "authorize" || r.Finish.State != "submitted" || !strings.Contains(joined(r.Calls), "gal scrolled") || !strings.Contains(joined(r.Calls), "gal agreed") {
			t.Fatalf("gemini linking %s: begin=%+v finish=%+v\n%s", tc.name, r.Begin, r.Finish, joined(r.Calls))
		}
	}

	// 6. Negative: accounts.google.com login iframe carrying accountlinking in its query string must NEVER be clicked.
	scLogin := map[string]any{
		"start":       "about:blank",
		"oauth":       oauth,
		"loginIframe": true,
		"geminiUsers": map[string]string{"0": "owner@example.com"},
		"redirects":   map[string]string{"https://gemini.google.com/u/0/apps": "https://gemini.google.com/u/0/customize/connectors"},
	}
	r = runPairNode(t, scLogin, buildGeminiScript+beginEN, "", "")
	noWrong(t, r)
	if r.Begin.State != "unrecognized_layout" {
		t.Fatalf("gemini login iframe: %+v\n%s", r.Begin, joined(r.Calls))
	}
}
