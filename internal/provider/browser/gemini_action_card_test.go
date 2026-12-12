package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestGeminiPendingActionCapability(t *testing.T) {
	if !New(SiteGeminiTasks, nil).SupportsPendingActions() || !provider.SupportsPendingActions(New(SiteGeminiTasks, nil)) || !New(SiteMuse, nil).SupportsPendingActions() {
		t.Fatal("Gemini Tasks and Muse should support pending actions")
	}
	for _, site := range []Site{SiteClaudeWork, SiteClaudeCode, SiteChatGPTCodex} {
		if a := New(site, nil); !a.SupportsPendingActions() || !provider.SupportsPendingActions(a) {
			t.Errorf("%s should support pending actions", site.Provider)
		}
	}
	for _, site := range []Site{SiteClaudeDuet, SiteDots, SiteClaudeChat} {
		a := New(site, nil)
		if a.SupportsPendingActions() || provider.SupportsPendingActions(a) {
			t.Errorf("%s should not support pending actions", site.Provider)
		}
		if _, err := a.ReadPendingAction(context.Background(), "mac-1", provider.SessionRef{ExternalID: "x"}); provider.CodeOf(err) != provider.CodeUnavailable {
			t.Errorf("%s ReadPendingAction = %v, want %s", site.Provider, err, provider.CodeUnavailable)
		}
		if _, err := a.ResolvePendingAction(context.Background(), "mac-1", provider.SessionRef{ExternalID: "x"}, "allow", "gcf1_1234"); provider.CodeOf(err) != provider.CodeUnavailable {
			t.Errorf("%s ResolvePendingAction = %v, want %s", site.Provider, err, provider.CodeUnavailable)
		}
	}
}

func TestComputeGeminiCardFingerprintDeterminismAndSensitivity(t *testing.T) {
	base := ComputeGeminiCardFingerprint("task_1234", provider.ActionKindRunCommand, "git status", "Run Command", "Allow Gemini to run?")
	if !strings.HasPrefix(base, "gcf1_") || len(base) != 5+32 {
		t.Fatalf("unexpected fingerprint format: %q", base)
	}
	// Prefix "c_", CRLF, and outer/line-end whitespace normalize identically.
	same := ComputeGeminiCardFingerprint("c_task_1234", "RUN_COMMAND", "  git status  \r\n", "Different Title", "Different prompt")
	if same != base {
		t.Fatalf("normalized fingerprint mismatch: got %q, want %q", same, base)
	}
	// Distinct session, kind, or command must produce distinct fingerprints.
	for name, other := range map[string]string{
		"different session":  ComputeGeminiCardFingerprint("task_9999", provider.ActionKindRunCommand, "git status", "Run Command", ""),
		"different kind":     ComputeGeminiCardFingerprint("task_1234", provider.ActionKindConfirmAction, "git status", "Run Command", ""),
		"different command":  ComputeGeminiCardFingerprint("task_1234", provider.ActionKindRunCommand, "git status -s", "Run Command", ""),
		"internal spacing":   ComputeGeminiCardFingerprint("task_1234", provider.ActionKindRunCommand, "git  status", "Run Command", ""),
		"non-command prompt": ComputeGeminiCardFingerprint("task_1234", provider.ActionKindConfirmAction, "", "Confirm", "Allow access A"),
	} {
		if other == base {
			t.Errorf("%s collided with base fingerprint %q", name, base)
		}
	}
	// Non-command cards differentiate by title & prompt.
	nc1 := ComputeGeminiCardFingerprint("task_1234", provider.ActionKindConfirmAction, "", "Confirm", "Allow access A")
	nc2 := ComputeGeminiCardFingerprint("task_1234", provider.ActionKindConfirmAction, "", "Confirm", "Allow access B")
	if nc1 == nc2 {
		t.Fatalf("non-command cards with different prompts collided: %q", nc1)
	}
}

// Verify pure-JS __sha256Hex and __cardFingerprint in geminiActionCardHelperJS match Go's ComputeGeminiCardFingerprint
// bit-for-bit across ASCII, multiline, CRLF, Chinese, emoji, and non-command inputs.
func TestGeminiCardFingerprintMatchesGoAndJSBitForBit(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	cases := []struct {
		SessionID string `json:"sessionId"`
		Kind      string `json:"kind"`
		Command   string `json:"command"`
		Title     string `json:"title"`
		Prompt    string `json:"prompt"`
	}{
		{"task_abc123", "run_command", "git status", "Run Command", "Allow?"},
		{"c_task_abc123", "run_command", "  ls -la internal/core  \r\n", "Run Command", ""},
		{"task_utf8", "run_command", "grep -n '中文测试 🚀' README.md", "运行命令", "允许运行此命令吗？"},
		{"task_multi", "run_command", "echo line1  \r\necho line2\t\n", "Run Command", ""},
		{"task_noncmd", "confirm_action", "", "确认操作", "允许 Gemini 访问外部网页"},
	}
	casesJSON, _ := json.Marshal(cases)
	src := geminiActionCardHelperJS + `
const cases = ` + string(casesJSON) + `;
console.log(JSON.stringify(cases.map(c => __cardFingerprint(c.sessionId, c.kind, c.command, c.title, c.prompt))));
`
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var jsFPs []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &jsFPs); err != nil {
		t.Fatalf("parse node output: %v\n%s", err, out)
	}
	if len(jsFPs) != len(cases) {
		t.Fatalf("got %d fingerprints, want %d", len(jsFPs), len(cases))
	}
	for i, tc := range cases {
		want := ComputeGeminiCardFingerprint(tc.SessionID, tc.Kind, tc.Command, tc.Title, tc.Prompt)
		if jsFPs[i] != want {
			t.Errorf("case %d (%+v): js=%q, go=%q", i, tc, jsFPs[i], want)
		}
	}
}

type fakeCardSpec struct {
	Title      string `json:"title"`
	Command    string `json:"command"`
	Prompt     string `json:"prompt"`
	AllowLabel string `json:"allowLabel"`
	DenyLabel  string `json:"denyLabel"`
	Disabled   bool   `json:"disabled"`
	Hidden     bool   `json:"hidden"`
}

type cardScriptRun struct {
	Value   map[string]any `json:"v"`
	Clicked []string       `json:"clicked"`
	Calls   []string       `json:"calls"`
}

// runGeminiActionCardScript runs a read or resolve pending-action script in Node.js against a structured DOM mock of
// Gemini Tasks confirmation cards, supporting multiple cards, disabled/hidden states, and click verification.
func runGeminiActionCardScript(t *testing.T, script string, href, email string, cards []fakeCardSpec) cardScriptRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	envJSON, _ := json.Marshal(map[string]any{
		"href":  href,
		"email": email,
		"cards": cards,
	})
	src := `
const ENV = ` + string(envJSON) + `;
const calls = [];
const clicked = [];
let href = ENV.href;
let now = Date.parse("2026-12-01T00:00:00Z");
Date.now = () => (now += 250);
const __setTimeout = setTimeout;
globalThis.setTimeout = (fn, ms, ...rest) => __setTimeout(fn, 0, ...rest);
globalThis.window = globalThis;
window.WIZ_global_data = { SNlM0e: "tok", oPEP7c: ENV.email || "ada@example.com" };
window.getComputedStyle = (el) => ({ display: el.hidden ? "none" : "block", visibility: "visible", opacity: "1" });
globalThis.localStorage = { getItem: () => null, setItem: () => {} };
Object.defineProperty(globalThis, "location", { get: () => { const u = new URL(href); return { href, origin: u.origin, hostname: u.hostname, pathname: u.pathname }; } });

// Build minimal DOM tree for cards.
class El {
  constructor(tag, text, opts = {}) {
    this.tagName = tag.toUpperCase();
    this._text = text || "";
    this.children = [];
    this.parentElement = null;
    this.parentNode = null;
    this.attrs = { ...(opts.attrs || {}) };
    this.disabled = !!opts.disabled;
    this.hidden = !!opts.hidden;
    this.classes = new Set(opts.classes || []);
    this.onClick = opts.onClick || null;
  }
  append(child) {
    child.parentElement = this;
    child.parentNode = this;
    this.children.push(child);
    return child;
  }
  get innerText() {
    if (this._text) return this._text;
    return this.children.filter(c => !c.hidden).map(c => c.innerText).filter(Boolean).join("\n");
  }
  get textContent() { return this.innerText; }
  getAttribute(k) { return (k in this.attrs) ? this.attrs[k] : null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  removeAttribute(k) { delete this.attrs[k]; }
  contains(other) {
    let cur = other;
    while (cur) { if (cur === this) return true; cur = cur.parentElement; }
    return false;
  }
  matches(sel) {
    for (const part of sel.split(",").map(s => s.trim())) {
      if (part === "button" && this.tagName === "BUTTON") return true;
      if (part === "[role='button']" && this.attrs.role === "button") return true;
      if (part === "h3" && this.tagName === "H3") return true;
      if (part === "pre" && this.tagName === "PRE") return true;
      if (part === "code" && this.tagName === "CODE") return true;
      if (part === "pre code" && this.tagName === "CODE" && this.parentElement && this.parentElement.tagName === "PRE") return true;
      if (part === ".card-title" && this.classes.has("card-title")) return true;
      if (part === "[data-pac-action-btn]" && ("data-pac-action-btn" in this.attrs)) return true;
      const m = part.match(/^\[data-pac-action-btn="([^"]+)"\]$/);
      if (m && this.attrs["data-pac-action-btn"] === m[1]) return true;
      if (part === "[hidden]" && this.hidden) return true;
      if (part === "[aria-hidden='true']" && this.attrs["aria-hidden"] === "true") return true;
      if (part === "user-query" && this.tagName === "USER-QUERY") return true;
    }
    return false;
  }
  closest(sel) {
    let cur = this;
    while (cur) {
      if (cur.matches(sel)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }
  querySelectorAll(sel) {
    const out = [];
    const walk = (n) => {
      for (const c of n.children) {
        if (c.matches(sel)) out.push(c);
        walk(c);
      }
    };
    walk(this);
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  click() {
    if (this.disabled) return;
    if (this.onClick) this.onClick(this);
  }
}

const root = new El("main", "");
const userTurn = root.append(new El("user-query", "Run git status in terminal"));
for (const [idx, spec] of (ENV.cards || []).entries()) {
  const card = root.append(new El("div", "", { classes: ["action-card"], hidden: spec.hidden }));
  if (spec.title) card.append(new El("h3", spec.title, { classes: ["card-title"] }));
  if (spec.prompt) card.append(new El("p", spec.prompt));
  if (spec.command) {
    const pre = card.append(new El("pre", ""));
    pre.append(new El("code", spec.command));
  }
  const btnRow = card.append(new El("div", "", { classes: ["action-buttons"] }));
  const deny = btnRow.append(new El("button", spec.denyLabel || "Don't allow", {
    disabled: spec.disabled,
    onClick: () => { clicked.push("deny:" + idx + ":" + (spec.command || spec.title)); deny.disabled = true; allow.disabled = true; },
  }));
  const allow = btnRow.append(new El("button", spec.allowLabel || "Allow", {
    disabled: spec.disabled,
    onClick: () => { clicked.push("allow:" + idx + ":" + (spec.command || spec.title)); allow.disabled = true; deny.disabled = true; },
  }));
}

globalThis.document = {
  readyState: "complete",
  body: root,
  documentElement: { lang: "en" },
  querySelector: (sel) => root.querySelector(sel),
  querySelectorAll: (sel) => root.querySelectorAll(sel),
};

const page = {
  goto: async (u) => { calls.push("goto " + u); href = u; },
  waitForLoadState: async () => {},
  waitForFunction: async () => {},
  evaluate: async (fn, arg) => fn(arg),
  url: () => href,
  click: async (sel) => {
    calls.push("click " + sel);
    const css = sel.replace(/^loc=css:/, "");
    const el = document.querySelector(css);
    if (!el) throw new Error("not found: " + css);
    el.click();
  },
};

(async () => {
  let v;
  try {
    v = await (async () => {
` + script + `
    })();
  } catch (e) {
    v = { thrown: String((e && e.message) || e) };
  }
  console.log(JSON.stringify({ v, clicked, calls }));
})();
`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var res cardScriptRun
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &res); err != nil {
		t.Fatalf("parse node output: %v\n%s", err, out)
	}
	return res
}

func TestGeminiActionCardReadAndResolveInDOM(t *testing.T) {
	target := geminiLegacyTarget()
	convID := "task_8857abcd"
	convURL := "https://gemini.google.com/app/" + convID

	// 1. Read English Run Command card while ignoring an older disabled/resolved card above it.
	cards := []fakeCardSpec{
		{Title: "Run Command", Command: "echo old", Prompt: "Already handled", AllowLabel: "Allow", DenyLabel: "Don't allow", Disabled: true},
		{Title: "Run Command", Command: "git status", Prompt: "Gemini wants to run this command", AllowLabel: "Allow", DenyLabel: "Don't allow"},
	}
	readRes := runGeminiActionCardScript(t, geminiReadPendingActionScriptFor(target, convID), convURL, "ada@example.com", cards)
	rawCard, ok := readRes.Value["card"].(map[string]any)
	if !ok || rawCard == nil {
		t.Fatalf("expected active card, got %+v", readRes.Value)
	}
	wantFP := ComputeGeminiCardFingerprint(convID, provider.ActionKindRunCommand, "git status", "Run Command", "Gemini wants to run this command")
	if rawCard["kind"] != "run_command" || rawCard["command"] != "git status" || rawCard["fingerprint"] != wantFP {
		t.Fatalf("extracted card = %+v, want fp=%s", rawCard, wantFP)
	}

	// 2. Resolve with matching fingerprint (allow) clicks Allow once and settles.
	allowRes := runGeminiActionCardScript(t, geminiResolvePendingActionScriptFor(target, convID, "allow", wantFP), convURL, "ada@example.com", cards)
	if allowRes.Value["resolved"] != true || allowRes.Value["settled"] != true || allowRes.Value["decision"] != "allow" {
		t.Fatalf("allow resolve = %+v", allowRes)
	}
	if len(allowRes.Clicked) != 1 || allowRes.Clicked[0] != "allow:1:git status" {
		t.Fatalf("expected single allow click on newest card, got %v", allowRes.Clicked)
	}

	// 3. Resolve with matching fingerprint (deny) on Chinese card clicks 不允许 once and never clicks 允许.
	zhCards := []fakeCardSpec{
		{Title: "运行命令", Command: "rm -rf /tmp/demo", Prompt: "需要你确认是否执行命令", AllowLabel: "允许", DenyLabel: "不允许"},
	}
	zhFP := ComputeGeminiCardFingerprint(convID, provider.ActionKindRunCommand, "rm -rf /tmp/demo", "运行命令", "需要你确认是否执行命令")
	denyRes := runGeminiActionCardScript(t, geminiResolvePendingActionScriptFor(target, convID, "deny", zhFP), convURL, "ada@example.com", zhCards)
	if denyRes.Value["resolved"] != true || denyRes.Value["decision"] != "deny" || denyRes.Value["settled"] != true {
		t.Fatalf("deny resolve = %+v", denyRes)
	}
	if len(denyRes.Clicked) != 1 || denyRes.Clicked[0] != "deny:0:rm -rf /tmp/demo" {
		t.Fatalf("expected single deny click, got %v", denyRes.Clicked)
	}

	// 4. TOCTOU protection: card command changed on page -> MUST refuse with "fingerprint mismatch" and click NOTHING!
	swappedCards := []fakeCardSpec{
		{Title: "Run Command", Command: "rm -rf /", Prompt: "Swapped command!", AllowLabel: "Allow", DenyLabel: "Don't allow"},
	}
	toctouRes := runGeminiActionCardScript(t, geminiResolvePendingActionScriptFor(target, convID, "allow", wantFP), convURL, "ada@example.com", swappedCards)
	if toctouRes.Value["error"] != "fingerprint mismatch" {
		t.Fatalf("expected fingerprint mismatch, got %+v", toctouRes.Value)
	}
	if len(toctouRes.Clicked) != 0 {
		t.Fatalf("TOCTOU mismatch MUST NEVER click any button! clicked=%v", toctouRes.Clicked)
	}

	// 5. Card disappeared / already resolved -> MUST refuse with "no pending action" and click NOTHING!
	noCards := []fakeCardSpec{
		{Title: "Run Command", Command: "git status", AllowLabel: "Allow", DenyLabel: "Don't allow", Disabled: true},
	}
	goneRes := runGeminiActionCardScript(t, geminiResolvePendingActionScriptFor(target, convID, "allow", wantFP), convURL, "ada@example.com", noCards)
	if goneRes.Value["error"] != "no pending action" || len(goneRes.Clicked) != 0 {
		t.Fatalf("expected no pending action without clicks, got %+v", goneRes)
	}

	// 6. Multi-account isolation: wrong Google email -> MUST refuse with "account mismatch" and click NOTHING!
	scoped := geminiAccountTarget{email: "bob@example.com", authUser: 1, mainKey: geminiMainKey, startedKey: geminiStartedKey, computerKey: geminiComputerKey}
	wrongAcctRes := runGeminiActionCardScript(t, geminiResolvePendingActionScriptFor(scoped, convID, "allow", wantFP), convURL, "ada@example.com", cards)
	if wrongAcctRes.Value["error"] != "account mismatch" || len(wrongAcctRes.Clicked) != 0 {
		t.Fatalf("expected account mismatch without clicks, got %+v", wrongAcctRes)
	}
}

func TestGeminiAdapterReadAndResolvePendingActionViaDriver(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	ref := provider.SessionRef{ExternalID: "task_8857"}
	wantFP := ComputeGeminiCardFingerprint("task_8857", provider.ActionKindRunCommand, "git status", "Run Command", "Allow?")

	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, `"expectedFingerprint"`) {
			return hubOutput(t, map[string]any{
				"resolved":    true,
				"decision":    "allow",
				"fingerprint": wantFP,
				"settled":     true,
				"card": map[string]any{
					"sessionId":  "task_8857",
					"kind":       "run_command",
					"title":      "Run Command",
					"command":    "git status",
					"prompt":     "Allow?",
					"allowLabel": "Allow",
					"denyLabel":  "Don't allow",
				},
			}), nil
		}
		return hubOutput(t, map[string]any{
			"card": map[string]any{
				"sessionId":  "task_8857",
				"kind":       "run_command",
				"title":      "Run Command",
				"command":    "git status",
				"prompt":     "Allow?",
				"allowLabel": "Allow",
				"denyLabel":  "Don't allow",
			},
		}), nil
	}}
	a := New(SiteGeminiTasks, fd)
	card, err := a.ReadPendingAction(ctx, cred, ref)
	if err != nil || card == nil || card.Fingerprint != wantFP || card.Command != "git status" || card.Kind != provider.ActionKindRunCommand {
		t.Fatalf("ReadPendingAction = %+v, %v", card, err)
	}
	res, err := a.ResolvePendingAction(ctx, cred, ref, "allow", wantFP)
	if err != nil || !res.Resolved || !res.Settled || res.Fingerprint != wantFP || res.Decision != "allow" {
		t.Fatalf("ResolvePendingAction = %+v, %v", res, err)
	}

	// Error mappings: fingerprint mismatch, no pending action, auth, human check.
	for _, tc := range []struct {
		payload map[string]any
		want    string
	}{
		{map[string]any{"error": "fingerprint mismatch", "currentFingerprint": "gcf1_other"}, provider.CodeFingerprintMismatch},
		{map[string]any{"error": "no pending action"}, provider.CodeNoPendingAction},
		{map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{map[string]any{"error": "human check"}, provider.CodeHumanCheck},
	} {
		errDrv := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.payload), nil }}
		_, err := New(SiteGeminiTasks, errDrv).ResolvePendingAction(ctx, cred, ref, "allow", wantFP)
		if provider.CodeOf(err) != tc.want {
			t.Errorf("%v: code=%q, want %q (err=%v)", tc.payload, provider.CodeOf(err), tc.want, err)
		}
	}
}

// Verify hNvQHb parsing in geminiTurnsJS annotates googleusercontent.com/action_card_content/N placeholders cleanly
// while leaving normal text turns untouched.
func TestGeminiTurnsJSAnnotatesActionCardPlaceholder(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	src := `
const ARGS = { task: "task_8857", turns: 10, checkRunning: false, budget: 40000 };
const __mainID = () => "";
const __ms = t => Array.isArray(t) ? t[0] * 1000 : 0;
const __tasks = async () => [];
const __rpc = async (id) => {
  if (id !== "hNvQHb") return null;
  return [[
    [["c_task_8857", "r_2"], null, [["run git status"]], [[["rc_2", ["http://googleusercontent.com/action_card_content/0"], ["Run Command"]]]], [200, 0]],
    [["c_task_8857", "r_1"], null, [["hello"]], [[["rc_1", ["hi there"]]]], [100, 0]],
  ]];
};
(async () => {
` + geminiTurnsJS + `
  console.log(JSON.stringify(messages));
})();
`
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var msgs []geminiMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &msgs); err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	if len(msgs) != 4 {
		t.Fatalf("got %d msgs: %+v", len(msgs), msgs)
	}
	if msgs[1].Text != "hi there" {
		t.Fatalf("normal turn altered: %q", msgs[1].Text)
	}
	if strings.Contains(msgs[3].Text, "googleusercontent.com/action_card_content") || !strings.Contains(msgs[3].Text, "[待确认操作卡片]") || !strings.Contains(msgs[3].Text, "Run Command") {
		t.Fatalf("action card turn not annotated cleanly: %q", msgs[3].Text)
	}
}

// geminiTurnsOut is what runGeminiTurns prints: geminiTurnsJS's results and the bytes of each message's JSON summed.
type geminiTurnsOut struct {
	Messages []geminiMessage `json:"messages"`
	Omitted  []geminiOmitted `json:"omitted"`
	Part     *geminiPart     `json:"part"`
	Bytes    int             `json:"bytes"`
}

// runGeminiTurns runs geminiTurnsJS in node with ARGS args (JS) against hNvQHb answering turns (a JS expression of
// its turns, newest first; long texts are built there with repeat so the script stays small).
func runGeminiTurns(t *testing.T, args, turns string) geminiTurnsOut {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	src := `
const ARGS = ` + args + `;
const __mainID = () => "";
const __ms = t => Array.isArray(t) ? t[0] * 1000 : 0;
const __tasks = async () => [];
const __rpc = async (id) => id === "hNvQHb" ? [[` + turns + `]] : null;
(async () => {
  const run = async () => {
` + geminiTurnsJS + `
    const enc = new TextEncoder();
    return { messages, omitted, part, bytes: messages.reduce((n, m) => n + enc.encode(JSON.stringify(m)).length, 0) };
  };
  console.log(JSON.stringify(await run()));
})();
`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r geminiTurnsOut
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("parse: %v\n%.500s", err, out)
	}
	return r
}

// geminiLongTurn is one hNvQHb turn (JS) whose answer is answer (a JS expression).
func geminiLongTurn(n int, user, answer string) string {
	return fmt.Sprintf(`[["c_task_1", "r_%d"], null, [[%q]], [[["rc_%d", [%s]]]], [%d, 0]]`, n, user, n, answer, 100*n)
}

func TestGeminiTurnsJSMarksOversizedNewestAnswer(t *testing.T) {
	full := strings.Repeat("长", 14000)
	r := runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000 }`, geminiLongTurn(1, "写报告", `"长".repeat(14000)`))
	if len(r.Messages) != 1 || len(r.Omitted) != 1 || r.Omitted[0].ID != "r_1:u" {
		t.Fatalf("messages=%d omitted=%+v", len(r.Messages), r.Omitted)
	}
	m := r.Messages[0]
	if m.ID != "rc_1" || !m.Truncated || m.FullChars != 14000 || !strings.HasPrefix(full, m.Text) || len([]rune(m.Text)) >= 14000 {
		t.Fatalf("id=%s truncated=%v full_chars=%d len=%d", m.ID, m.Truncated, m.FullChars, len([]rune(m.Text)))
	}
	if r.Bytes > 40000 {
		t.Fatalf("page is %d bytes", r.Bytes)
	}
	n := 0
	for _, m := range r.Messages {
		b, _ := json.Marshal(m)
		n += len(b)
	}
	if n > 40000 || !utf8.ValidString(m.Text) || strings.ContainsRune(m.Text, utf8.RuneError) {
		t.Fatalf("%d bytes, valid=%v", n, utf8.ValidString(m.Text))
	}
	// Within the 40000-byte budget the old cut kept exactly 10000 units; the byte fit keeps all that fits.
	if len([]rune(m.Text)) <= 10000 {
		t.Fatalf("kept only %d chars", len([]rune(m.Text)))
	}
}

func TestGeminiTurnsJSReadsAPart(t *testing.T) {
	full := []rune(strings.Repeat("长", 14000))
	r := runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000, part: { id: "rc_1", offset: 10000 } }`,
		geminiLongTurn(1, "写报告", `"长".repeat(14000)`))
	if len(r.Messages) != 0 || r.Part == nil {
		t.Fatalf("%+v", r)
	}
	if p := r.Part; p.ID != "rc_1" || p.Offset != 10000 || p.Text != string(full[10000:]) || p.TotalChars != 14000 || !p.Done {
		t.Fatalf("part id=%s offset=%d len=%d total=%d done=%v", p.ID, p.Offset, len([]rune(p.Text)), p.TotalChars, p.Done)
	}

	r = runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000, part: { id: "rc_1", offset: 0 } }`,
		geminiLongTurn(1, "写报告", `"长".repeat(30000)`))
	if p := r.Part; p == nil || p.Done || p.TotalChars != 30000 || len([]rune(p.Text)) >= 30000 || len([]rune(p.Text)) == 0 ||
		!strings.HasPrefix(strings.Repeat("长", 30000), p.Text) {
		t.Fatalf("part = %+v", r.Part)
	}
	if b, _ := json.Marshal(r.Part); len(b) > 40000 {
		t.Fatalf("part is %d bytes", len(b))
	}

	r = runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000, part: { id: "rc_9", offset: 0 } }`,
		geminiLongTurn(1, "写报告", `"短"`))
	if r.Part != nil {
		t.Fatalf("a message not on the page answers a part: %+v", r.Part)
	}
}

func TestGeminiTurnsJSReportsOmittedOlderAnswer(t *testing.T) {
	r := runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000 }`,
		`[["c_task_1", "r_2"], null, [["好"]], null, [200, 0]], `+geminiLongTurn(1, "写报告", `"长".repeat(30000)`))
	if len(r.Messages) != 1 || r.Messages[0].ID != "r_2:u" || r.Messages[0].Truncated {
		t.Fatalf("messages = %+v", r.Messages)
	}
	if len(r.Omitted) != 2 || r.Omitted[0] != (geminiOmitted{ID: "rc_1", Chars: 30000, At: 100001}) ||
		r.Omitted[1] != (geminiOmitted{ID: "r_1:u", Chars: 3, At: 100000, Owner: true}) {
		t.Fatalf("omitted = %+v", r.Omitted)
	}
}

func TestGeminiTurnsJSPartChecksTail(t *testing.T) {
	turn := geminiLongTurn(1, "写报告", `"长".repeat(10000) + "文".repeat(4000)`)
	// The text before offset is what the caller has: the part goes on from it.
	r := runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000, part: { id: "rc_1", offset: 10000, tail: "长长长" } }`, turn)
	if p := r.Part; p == nil || p.Mismatch || p.Offset != 10000 || p.Text != strings.Repeat("文", 4000) || !p.Done {
		t.Fatalf("matching tail: %+v", r.Part)
	}
	// The message changed before offset, or is shorter than offset now: a mismatch, no text.
	for _, part := range []string{`{ id: "rc_1", offset: 10002, tail: "长长长" }`, `{ id: "rc_1", offset: 14001, tail: "文" }`, `{ id: "rc_1", offset: 14001 }`} {
		r = runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000, part: `+part+` }`, turn)
		if p := r.Part; p == nil || !p.Mismatch || p.Text != "" || p.Done {
			t.Fatalf("%s: %+v", part, r.Part)
		}
	}
}

func TestGeminiTurnsJSLeavesBlankOmittedOut(t *testing.T) {
	r := runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000 }`,
		`[["c_task_1", "r_2"], null, [["好"]], null, [200, 0]], `+geminiLongTurn(1, "  \n ", `"长".repeat(30000)`))
	if len(r.Omitted) != 1 || r.Omitted[0].ID != "rc_1" {
		t.Fatalf("omitted = %+v", r.Omitted)
	}
}

func TestGeminiTurnsJSNeverSplitsSurrogate(t *testing.T) {
	// Each emoji is a surrogate pair; across these budgets the longest fitting cut falls inside a pair for some.
	for budget := 40000; budget < 40004; budget++ {
		for _, part := range []string{"", `, part: { id: "rc_1", offset: 2 }`} {
			r := runGeminiTurns(t, fmt.Sprintf(`{ task: "task_1", turns: 10, checkRunning: false, budget: %d%s }`, budget, part),
				geminiLongTurn(1, "写报告", `"😀".repeat(12000)`))
			text := ""
			if part == "" {
				if len(r.Messages) != 1 || !r.Messages[0].Truncated || r.Messages[0].FullChars != 24000 {
					t.Fatalf("budget %d: %+v", budget, r.Omitted)
				}
				text = r.Messages[0].Text
			} else {
				if r.Part == nil || r.Part.Done || r.Part.Offset != 2 {
					t.Fatalf("budget %d: part %+v", budget, r.Part)
				}
				text = r.Part.Text
			}
			if text == "" || strings.ContainsRune(text, utf8.RuneError) || strings.Trim(text, "😀") != "" {
				t.Fatalf("budget %d%s: a surrogate pair was split (%d runes)", budget, part, len([]rune(text)))
			}
		}
	}
}
