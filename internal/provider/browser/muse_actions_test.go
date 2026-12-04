package browser

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// museDOMSrc is a small DOM in Node: elements with tags, attributes and text, and a selector engine for the
// compound and descendant selectors the card helpers use.
const museDOMSrc = `
globalThis.window = globalThis;
window.getComputedStyle = (el) => ({ display: el.hidden ? "none" : "block", visibility: "visible", opacity: "1" });
globalThis.Node = { DOCUMENT_POSITION_FOLLOWING: 4, DOCUMENT_POSITION_PRECEDING: 2 };
let order = 0;
class El {
  constructor(tag, text, attrs) { this.tagName = tag.toUpperCase(); this._text = text || ""; this.children = []; this.parentElement = null; this.parentNode = null; this.attrs = { ...(attrs || {}) }; this.disabled = false; this.hidden = false; this.clicks = 0; this.order = order++; }
  append(c) { c.parentElement = this; c.parentNode = this; this.children.push(c); return c; }
  get innerText() { if (this._text) return this._text; return this.children.filter(c => !c.hidden).map(c => c.innerText).filter(Boolean).join("\n"); }
  get textContent() { return this.innerText; }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  removeAttribute(k) { delete this.attrs[k]; }
  contains(o) { for (let c = o; c; c = c.parentElement) if (c === this) return true; return false; }
  compareDocumentPosition(o) { return o.order > this.order ? 4 : 2; }
  matchesCompound(part) {
    const m = part.match(/^([a-z0-9-]*|\*)((?:\[[^\]]+\]|\.[\w-]+)*)$/i);
    if (!m) return false;
    if (m[1] && m[1] !== "*" && m[1].toUpperCase() !== this.tagName) return false;
    for (const a of (m[2].match(/\[[^\]]+\]|\.[\w-]+/g) || [])) {
      if (a[0] === ".") { if (!String(this.attrs.class || "").split(/\s+/).includes(a.slice(1))) return false; continue; }
      const am = a.match(/^\[([\w-]+)([*^]?=)?['"]?([^'"\]]*)['"]?\]$/);
      if (!am) return false;
      const v = this.getAttribute(am[1]);
      if (am[1] === "hidden") { if (!this.hidden) return false; continue; }
      if (v === null) return false;
      if (am[2] === "=" && v !== am[3]) return false;
      if (am[2] === "*=" && !v.includes(am[3])) return false;
      if (am[2] === "^=" && !v.startsWith(am[3])) return false;
    }
    return true;
  }
  matches(sel) {
    return sel.split(",").map(s => s.trim()).some(s => {
      const parts = s.split(/\s+/);
      if (!this.matchesCompound(parts[parts.length - 1])) return false;
      let cur = this.parentElement;
      for (let i = parts.length - 2; i >= 0; i--) {
        while (cur && !cur.matchesCompound(parts[i])) cur = cur.parentElement;
        if (!cur) return false;
        cur = cur.parentElement;
      }
      return true;
    });
  }
  closest(sel) { for (let c = this; c; c = c.parentElement) if (c.matches(sel)) return c; return null; }
  querySelectorAll(sel) { const out = []; const walk = n => { for (const c of n.children) { if (c.matches(sel)) out.push(c); walk(c); } }; walk(this); return out; }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  click() { if (!this.disabled) { this.clicks++; if (this.onClick) this.onClick(); } }
}
const root = new El("html", "");
globalThis.document = { body: root, documentElement: root, querySelector: s => root.querySelector(s), querySelectorAll: s => root.querySelectorAll(s) };
const log = root.append(new El("div", "", { role: "log", "data-hatch-chat-column": "" }));
const row = (role, id, text) => { const r = log.append(new El("div", "", { "data-message-item": "", "data-message-id": id, "data-message-role": role })); if (text) r.append(new El("p", text)); return r; };
const button = (parent, label, attrs) => parent.append(new El("button", label, attrs));
`

func runMuseCardJS(t *testing.T, build, body string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	src := museDOMSrc + build + "\n" + museCardHelpers + "\n(() => { const v = (() => {" + body + "})(); console.log(JSON.stringify(v)); })();"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &v); err != nil {
		t.Fatalf("output: %v\n%s", err, out)
	}
	return v
}

func cardFrom(t *testing.T, v map[string]any) *museRawCard {
	t.Helper()
	raw, _ := json.Marshal(v["card"])
	var c museRawCard
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return &c
}

func TestMuseChoiceCardInPage(t *testing.T) {
	build := `
row("user", "u1", "帮我订蛋糕");
const a = row("assistant", "a1", "");
a.append(new El("p", "想要哪种？"));
const tools = a.append(new El("div", ""));
button(tools, "复制"); button(tools, "", { "aria-label": "赞" });
const chips = a.append(new El("div", ""));
const c1 = button(chips, "巧克力蛋糕"); const c2 = button(chips, "水果蛋糕"); button(chips, "都不要");
`
	v := runMuseCardJS(t, build, `const f = __museCard("main"); f.optionBtns[1].click(); return { card: f.card, clicked: c2.clicks, other: c1.clicks };`)
	c := cardFrom(t, v)
	if c.Kind != provider.ActionKindChoice || strings.Join(c.Options, "|") != "巧克力蛋糕|水果蛋糕|都不要" {
		t.Fatalf("card %+v", c)
	}
	if v["clicked"].(float64) != 1 || v["other"].(float64) != 0 {
		t.Fatalf("clicks %v", v)
	}
	got := museCardOf(c, "main")
	if got.Fingerprint != c.Fingerprint {
		t.Fatalf("fingerprint Go %s, page %s", got.Fingerprint, c.Fingerprint)
	}
	if !strings.Contains(got.Summary, "巧克力蛋糕 / 水果蛋糕 / 都不要") || !strings.Contains(got.Prompt, "想要哪种") {
		t.Fatalf("summary %q prompt %q", got.Summary, got.Prompt)
	}
}

func TestMuseChoiceIgnoresButtonsBeforeTheOwnersLastMessage(t *testing.T) {
	build := `
const old = row("assistant", "a0", "选哪个？");
const chips = old.append(new El("div", ""));
button(chips, "甲"); button(chips, "乙");
row("user", "u1", "甲");
row("assistant", "a1", "好的，已经办了。");
`
	v := runMuseCardJS(t, build, `return { card: __museCard("main") };`)
	if v["card"] != nil {
		t.Fatalf("answered choices still a card: %v", v)
	}
}

func TestMusePermissionCardInPage(t *testing.T) {
	build := `
row("user", "u1", "重启 gcp");
const a = row("assistant", "a1", "");
const card = a.append(new El("div", "", { class: "approval" }));
card.append(new El("h3", "Google 登录批准"));
card.append(new El("p", "Muse 想用你的 Google 账号登录 console.cloud.google.com"));
const deny = button(card, "Deny"); const allow = button(card, "Allow");
`
	v := runMuseCardJS(t, build, `const f = __museCard("main"); f.allowBtn.click(); return { card: f.card, allow: allow.clicks, deny: deny.clicks };`)
	c := cardFrom(t, v)
	if c.Kind != provider.ActionKindConfirmAction || c.AllowLabel != "Allow" || c.DenyLabel != "Deny" || v["allow"].(float64) != 1 {
		t.Fatalf("card %+v %v", c, v)
	}
	if got := museCardOf(c, "main"); got.Fingerprint != c.Fingerprint || !strings.Contains(got.Summary, "Google 登录批准") {
		t.Fatalf("Go card %+v, page fingerprint %s", got, c.Fingerprint)
	}
}

func TestMuseProbeListsButtons(t *testing.T) {
	build := `
row("user", "u1", "hi");
const a = row("assistant", "a1", "hello");
button(a, "Approve sign-in", { "data-testid": "x-approve" });
`
	v := runMuseCardJS(t, build, `return { card: __museCard("main"), probe: __museProbe() };`)
	if v["card"] != nil {
		t.Fatalf("a lone button is no card: %v", v)
	}
	b, _ := json.Marshal(v["probe"])
	if !strings.Contains(string(b), "x-approve") {
		t.Fatalf("probe %s", b)
	}
}

func TestMuseAdapterReadAndResolveViaDriver(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	ref := provider.SessionRef{ExternalID: "main"}
	raw := map[string]any{"sessionId": "main", "kind": "choice", "prompt": "想要哪种？", "options": []string{"甲", "乙"}}
	want := ComputeGeminiCardFingerprint("main", provider.ActionKindChoice, "", "", "想要哪种？\n甲\n乙")
	var resolveScript string
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, `"expected"`) {
			resolveScript = req.Script
			return hubOutput(t, map[string]any{"resolved": true, "fingerprint": want, "settled": true, "card": raw}), nil
		}
		return hubOutput(t, map[string]any{"card": raw}), nil
	}}
	a := New(SiteMuse, fd)
	if !a.SupportsPendingActions() {
		t.Fatal("Muse should support pending actions")
	}
	card, err := a.ReadPendingAction(ctx, cred, ref)
	if err != nil || card == nil || card.Fingerprint != want || len(card.Options) != 2 {
		t.Fatalf("read %+v %v", card, err)
	}
	res, err := a.ResolvePendingAction(ctx, cred, ref, "Option:2", want)
	if err != nil || !res.Resolved || res.Decision != "option:2" || !strings.Contains(resolveScript, `"option":2`) {
		t.Fatalf("resolve %+v %v", res, err)
	}
	if _, err := a.ResolvePendingAction(ctx, cred, ref, "maybe", want); err == nil {
		t.Fatal("bad decision accepted")
	}
	for payload, code := range map[string]string{"fingerprint mismatch": provider.CodeFingerprintMismatch,
		"no pending action": provider.CodeNoPendingAction, "auth": provider.CodeAuthFailed} {
		d := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{"error": payload}), nil }}
		if _, err := New(SiteMuse, d).ResolvePendingAction(ctx, cred, ref, "allow", want); provider.CodeOf(err) != code {
			t.Errorf("%s: %v", payload, err)
		}
	}
}

func TestParseActionDecision(t *testing.T) {
	for in, want := range map[string]string{"allow": "allow", " DENY ": "deny", "option:3": "option:3", "option: 1": "option:1",
		"option:0": "", "option:x": "", "maybe": "", "option:21": ""} {
		got, _, ok := provider.ParseActionDecision(in)
		if (want == "") == ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}
