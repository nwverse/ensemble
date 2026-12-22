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

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

const (
	claudeChatOld  = "11111111-2222-4333-8444-555555555555"
	claudeChatWork = "99999999-2222-4333-8444-555555555555"
	claudeChatNew  = "abcdef01-2345-4678-89ab-cdef01234567"
)

func claudeChatCred() string { return EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"}) }

// claudeChatArgs is a send or start script's ARGS (its first line, after what the runner may put before it: a reload).
func claudeChatArgs(t *testing.T, script string) map[string]any {
	t.Helper()
	const head = "const ARGS = "
	at := strings.Index(script, head)
	if at < 0 {
		t.Fatalf("script without its ARGS: %.80q", script)
	}
	line := script[at+len(head):]
	var args map[string]any
	if err := json.Unmarshal([]byte(line[:strings.Index(line, ";\n")]), &args); err != nil {
		t.Fatalf("args: %v", err)
	}
	return args
}

// claudeChatSimJS is a small simulation of claude.ai's chat pages (as read on 2026-12-12), enough for claude_chat.go's
// scripts, run as they are: node sim.mjs <script file> <scenario>. Its time is virtual (setTimeout moves it on at once).
//   - /api: organizations (an API-only one and the chat one, org-1), chat_conversations/<uuid> (a conversation with two
//     branches, the live one ending at current_leaf_message_uuid, and a Cowork task with a workspace session),
//     chat_conversations_v2 and model_selector/chat. Scenario "signedout" answers 401.
//   - /new and /chat/<uuid>: the chat composer (div.ProseMirror) next to the model picker and the "Send message"
//     button; scenario "taskpanel" adds, before it in the page, a second composer with its own model picker (which
//     must never be clicked) and a "Start task" button; scenario "nopicker" hides the chat's picker. The picker opens a menu of
//     quick models, "Effort" and "More models" (a submenu of the rest; scenario "disabled" disables Haiku 4.5).
//   - A send adds the owner's message and an answer (a new chat moves to /chat/<uuid>) and shows "Stop response" for
//     three seconds; scenario "busy" writes an answer forever, "streaming-briefly" for five seconds, "notsent" ignores
//     the send, "draft" opens every page with the owner's own words in the composer.
const claudeChatSimJS = `// claude.ai chat simulation for claude_chat.go's scripts. node sim.mjs <script> <scenario>
import fs from "node:fs";
const [, , scriptPath, scenario] = process.argv;
const script = fs.readFileSync(scriptPath, "utf8");
const log = [];
let vnow = Date.UTC(2026, 11, 12, 12, 0, 0);
const realSetImmediate = setImmediate;
Date.now = () => vnow;
globalThis.setTimeout = (fn, ms) => { vnow += Math.max(0, Number(ms) || 0); realSetImmediate(fn); return 0; };
const iso = (ms) => new Date(ms).toISOString();
const MODELS = [
  { id: "claude-fable-5-2", name: "Fable 5.2", quick: true },
  { id: "claude-opus-5-5", name: "Opus 5.5", quick: true },
  { id: "claude-sonnet-5-5", name: "Sonnet 5.5", quick: true },
  { id: "claude-opus-5", name: "Opus 5", quick: false },
  { id: "claude-haiku-4-5", name: "Haiku 4.5", quick: false, disabled: scenario === "disabled" },
];
const OLD = "11111111-2222-4333-8444-555555555555";
const WORK = "99999999-2222-4333-8444-555555555555";
const S = {
  convs: {
    [OLD]: { uuid: OLD, name: "Old chat", model: "claude-fable-5-2", current_leaf_message_uuid: "m4", chat_messages: [
      { uuid: "m1", sender: "human", index: 0, created_at: iso(vnow - 9e5), content: [{ type: "text", text: "hello" }], parent_message_uuid: "00000000-0000-4000-8000-000000000000" },
      { uuid: "m2", sender: "assistant", index: 1, created_at: iso(vnow - 8e5), content: [{ type: "thinking", thinking: "hm" }, { type: "text", text: "hi there" }], parent_message_uuid: "m1" },
      { uuid: "m3", sender: "human", index: 2, created_at: iso(vnow - 7e5), content: [{ type: "text", text: "old branch" }], parent_message_uuid: "m2" },
      { uuid: "m3b", sender: "human", index: 2, created_at: iso(vnow - 6e5), content: [{ type: "text", text: "live branch" }], parent_message_uuid: "m2" },
      { uuid: "m4", sender: "assistant", index: 3, created_at: iso(vnow - 5e5), content: [{ type: "tool_use", name: "x" }, { type: "text", text: "answer" }], parent_message_uuid: "m3b" },
    ] },
    [WORK]: { uuid: WORK, name: "a task", workspace_session_id: "cse_1", workspace_upgraded: true, chat_messages: [] },
  },
  picked: "claude-fable-5-2",
  sendWorks: scenario !== "notsent",
};
const P = { url: "about:blank", composer: "", composer2: "", menu: false, more: false, streamUntil: scenario === "busy" ? 1e15 : 0 };
if (scenario === "streaming-briefly") P.streamUntil = vnow + 5000;
// DOM
class El {
  constructor(tag, attrs = {}, cls = [], kids = []) { this.tagName = tag.toUpperCase(); this.attrs = { ...attrs }; this.cls = cls; this.children = []; this.parentElement = null; this.vis = () => true; this.txt = () => ""; for (const k of kids) this.add(k); }
  add(k) { k.parentElement = this; this.children.push(k); return k; }
  getAttribute(n) { return n in this.attrs ? String(typeof this.attrs[n] === "function" ? this.attrs[n]() : this.attrs[n]) : null; }
  setAttribute(n, v) { this.attrs[n] = String(v); }
  removeAttribute(n) { delete this.attrs[n]; }
  hasAttribute(n) { return n in this.attrs; }
  get disabled() { return this.hasAttribute("disabled"); }
  get offsetWidth() { return this.shown() ? 10 : 0; }
  get offsetHeight() { return this.shown() ? 10 : 0; }
  getClientRects() { return this.shown() ? [{}] : []; }
  shown() { for (let e = this; e; e = e.parentElement) if (!e.vis()) return false; return true; }
  get innerText() { return this.shown() ? this.txt() : ""; }
  get textContent() { return this.txt(); }
  all() { const out = []; const walk = (e) => { for (const k of e.children) { out.push(k); walk(k); } }; walk(this); return out; }
  querySelectorAll(sel) { return this.all().filter(e => matches(e, sel)); }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  click() { act(this); }
}
const matchOne = (e, s) => {
  const m = s.trim().match(/^([a-zA-Z]*)((?:\.[\w-]+)*)((?:\[[^\]]+\])*)$/);
  if (!m) throw new Error("selector " + s);
  if (m[1] && e.tagName !== m[1].toUpperCase()) return false;
  for (const c of m[2].split(".").filter(Boolean)) if (!e.cls.includes(c)) return false;
  for (const a of m[3].match(/\[[^\]]+\]/g) || []) {
    const am = a.match(/^\[([\w-]+)(?:="([^"]*)")?\]$/);
    if (!am) throw new Error("attr " + a);
    if (!e.hasAttribute(am[1])) return false;
    if (am[2] !== undefined && e.getAttribute(am[1]) !== am[2]) return false;
  }
  return true;
};
const matches = (e, sel) => sel.split(",").some(s => matchOne(e, s));
const onChat = () => /^https:\/\/claude\.ai\/(new|chat\/)/.test(P.url);
const editor = new El("div", { contenteditable: "true" }, ["ProseMirror"]); editor.txt = () => P.composer;
const sendBtn = new El("button", { "data-testid": "chat-input-send", "aria-label": "Send message" });
const picker = new El("button", { "data-testid": "model-selector-dropdown", "aria-label": () => "Model: " + MODELS.find(m => m.id === S.picked).name + " Medium" });
const chatForm = new El("div", {}, [], [new El("div", {}, [], [editor]), new El("div", {}, [], [picker, sendBtn])]);
chatForm.vis = onChat;
picker.vis = () => scenario !== "nopicker";
const editor2 = new El("div", { contenteditable: "true" }, ["ProseMirror"]); editor2.txt = () => P.composer2;
const picker2 = new El("button", { "data-testid": "model-selector-dropdown", "aria-label": "Model: Sonnet 5.5 Medium" });
const taskForm = new El("div", {}, [], [editor2, picker2, new El("button", { "data-testid": "chat-input-send", "aria-label": "Start task" })]);
taskForm.vis = () => scenario === "taskpanel" && /\/new$/.test(P.url);
const stop = new El("button", { "aria-label": "Stop response" }); stop.vis = () => onChat() && vnow < P.streamUntil;
const row = (m) => { const r = new El("div", { role: "menuitemradio", "aria-checked": () => String(S.picked === m.id) }); if (m.disabled) r.setAttribute("data-disabled", ""); r.txt = () => m.name + "\nFor work"; r.model = m; return r; };
const menu = new El("div", { role: "menu" }, [], MODELS.filter(m => m.quick).map(row)); menu.vis = () => P.menu;
const effort = new El("div", { role: "menuitem" }); effort.txt = () => "Effort Medium"; menu.add(effort);
const more = new El("div", { role: "menuitem" }); more.txt = () => "More models"; more.isMore = true; menu.add(more);
const sub = new El("div", { role: "menu" }, [], MODELS.filter(m => !m.quick).map(row)); sub.vis = () => P.menu && P.more;
const body = new El("body", {}, [], [taskForm, chatForm, stop, menu, sub]);
const doSend = () => {
  if (!S.sendWorks || !P.composer.trim()) return;
  const text = P.composer; P.composer = "";
  let id = (P.url.match(/\/chat\/([0-9a-f-]{36})/) || [])[1];
  if (!id) { id = "abcdef01-2345-4678-89ab-cdef01234567"; S.convs[id] = { uuid: id, name: "", model: S.picked, chat_messages: [] }; P.url = "https://claude.ai/chat/" + id; }
  const c = S.convs[id]; c.model = S.picked;
  const n = c.chat_messages.length;
  const parent = c.current_leaf_message_uuid || "00000000-0000-4000-8000-000000000000";
  c.chat_messages.push({ uuid: "u" + n, sender: "human", index: n, created_at: iso(vnow), content: [{ type: "text", text }], parent_message_uuid: parent });
  c.chat_messages.push({ uuid: "a" + n, sender: "assistant", index: n + 1, created_at: iso(vnow + 1000), content: [{ type: "text", text: "ok" }], parent_message_uuid: "u" + n });
  c.current_leaf_message_uuid = "a" + n;
  P.streamUntil = vnow + 3000;
  log.push("sent " + text);
};
const act = (e) => {
  if (!e.shown()) throw new Error("not visible");
  if (e === picker) { P.menu = !P.menu; P.more = false; return; }
  if (e === picker2) { log.push("task picker clicked"); return; }
  if (e.isMore) { P.more = true; return; }
  if (e.model) { if (e.model.disabled) return; S.picked = e.model.id; P.menu = false; P.more = false; log.push("picked " + e.model.id); return; }
  if (e === sendBtn) { doSend(); return; }
};
const find = (sel) => { const s = sel.replace(/^loc=css:/, ""); const e = body.querySelector(s); if (!e) throw new Error("no element " + s); return e; };
const fetchSim = async (path) => {
  const res = (status, j) => ({ status, ok: status < 300, json: async () => j, text: async () => JSON.stringify(j) });
  if (scenario === "signedout") return res(401, {});
  const u = new URL(path, "https://claude.ai");
  if (u.pathname === "/api/organizations") return res(200, [{ uuid: "org-api", capabilities: ["api"] }, { uuid: "org-1", capabilities: ["chat", "claude_max"] }]);
  let m;
  if ((m = u.pathname.match(/^\/api\/organizations\/org-1\/chat_conversations\/([^/]+)$/))) {
    const c = S.convs[decodeURIComponent(m[1])];
    return c ? res(200, JSON.parse(JSON.stringify(c))) : res(404, {});
  }
  if (u.pathname === "/api/organizations/org-1/model_selector/chat") return res(200, { model_selector_state: [{ id: "x", model: S.picked }], model_selector_config: [{ id: "g", models: MODELS.map(m => ({ id: m.id, name: m.name, description: "d" })) }] });
  if (u.pathname === "/api/organizations/org-1/chat_conversations_v2") return res(200, { data: Object.values(S.convs).map(c => ({ uuid: c.uuid, name: c.name, updated_at: iso(vnow), workspace_session_id: c.workspace_session_id, workspace_upgraded: !!c.workspace_upgraded })) });
  if (u.pathname === "/api/account") return res(200, { uuid: "acct-1", display_name: "Ada" });
  return res(404, {});
};
const task = { finish: async () => ({tabClosed: true}) };
const page = {
  evaluate: async (...av) => {
    const [fn, arg] = av;
    if (av.length > 1 && arg === undefined) throw new Error("undefined arg");
    globalThis.document = body; body.querySelectorAll = El.prototype.querySelectorAll.bind(body); body.querySelector = El.prototype.querySelector.bind(body);
    globalThis.location = { href: P.url, pathname: new URL(P.url.startsWith("http") ? P.url : "https://x/").pathname };
    globalThis.fetch = fetchSim;
    globalThis.getSelection = () => ({ removeAllRanges() {}, addRange() {} });
    const v = await fn(arg);
    return v === undefined ? undefined : JSON.parse(JSON.stringify(v));
  },
  url: () => P.url,
  goto: async (u) => { log.push("goto " + u); P.url = u; P.menu = false; P.composer = scenario === "draft" ? "my own words" : ""; },
  waitForLoadState: async () => {},
  waitForSelector: async () => {},
  fill: async (sel, text) => { const e = find(sel); if (e === editor) P.composer = text; else if (e === editor2) P.composer2 = text; else throw new Error("not fillable"); },
  click: async (sel) => act(find(sel)),
  press: async (sel, key) => { const e = find(sel); if (key === "Enter" && e === editor) doSend(); },
  keyboard: { press: async (k) => { if (k === "Escape") { P.menu = false; P.more = false; } }, insertText: async () => {} },
};
const AF = Object.getPrototypeOf(async function () {}).constructor;
let out;
try { out = await new AF("task", "page", "taskSpace", "\"use strict\";\n" + script)(task, page, null); } catch (e) { out = { thrown: String(e && e.stack || e) }; }
console.log(JSON.stringify({ out, log, composer: P.composer, composer2: P.composer2, url: P.url, picked: S.picked }));
`

// runClaudeChatSim runs script on the simulated page of scenario: its answer ("out"), what happened ("log"), the
// composers left, the page's url and the model the picker shows.
func runClaudeChatSim(t *testing.T, scenario, script string) map[string]any {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	sim := filepath.Join(dir, "sim.mjs")
	path := filepath.Join(dir, "script.js")
	if err := os.WriteFile(sim, []byte(claudeChatSimJS), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", sim, path, scenario).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	s := strings.TrimSpace(string(out))
	var r map[string]any
	if err := json.Unmarshal([]byte(s[strings.LastIndex(s, "\n")+1:]), &r); err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	return r
}

// claudeChatSimDriver runs every script on the simulated page of scenario, as browser.run would.
func claudeChatSimDriver(t *testing.T, scenario string) *fakeDriver {
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		r := runClaudeChatSim(t, scenario, req.Script)
		out, _ := r["out"].(map[string]any)
		if th, ok := out["thrown"].(string); ok {
			return RunResult{}, errors.New("script threw: " + th)
		}
		return hubOutput(t, out), nil
	}}
}

// claudeChatModelsAnswer is model_selector/chat as the list script answers it.
var claudeChatModelsAnswer = map[string]any{"current": "claude-fable-5-2", "models": []map[string]any{
	{"id": "claude-fable-5-2", "name": "Fable 5.2", "description": "For everyday work"},
	{"id": "claude-opus-5-5", "name": "Opus 5.5", "description": "For complex work"},
	{"id": "claude-opus-5", "name": "Opus 5"},
	{"id": "claude-opus-5-5", "name": "Opus 5.5 again"},
	{"id": "", "name": "nameless"},
}}

func TestClaudeChatSiteAndCapabilities(t *testing.T) {
	a := New(SiteClaudeChat, nil)
	if a.Name() != "claude_chat" || a.Connection() != protocol.ConnectionBrowser || a.Site().Slot != "pac-claude" {
		t.Errorf("%s %s %+v", a.Name(), a.Connection(), a.Site())
	}
	// Chat: start (with options), models and quota; no confirmation cards, no unread, no repository.
	if !a.SupportsStart() || !a.SupportsModels() || a.SupportsPendingActions() || a.ReportsUnread() || a.SupportsUnreadClear() ||
		a.ReadingClearsUnread() || a.StartsWithRepo() || a.WantsStoredTexts() || a.SupportsBoxState() || a.SupportsComputer() || a.MountsRepos() {
		t.Error("Claude Chat offers what it cannot do, or not what it can")
	}
	var impl any = claudeChatSite{}
	if _, ok := impl.(siteQuotaReader); !ok {
		t.Error("no quota")
	}
	if _, ok := impl.(siteMCPReader); ok {
		t.Error("Claude Chat reads MCP")
	}
	if _, ok := impl.(siteRepoStarter); ok {
		t.Error("Claude Chat starts in a repository")
	}
	if _, ok := impl.(sitePendingActionHandler); ok {
		t.Error("Claude Chat answers confirmation cards")
	}
	if provider.CanClearUnread(a) || provider.ReadingClearsUnread(a) || provider.ReportsUnread(a) {
		t.Error("Claude Chat reports or clears unread")
	}
	if _, ok := mcpPairPaths[SiteClaudeChat.Provider]; ok {
		t.Error("Claude Chat pairs MCP")
	}
}

// The account is the computer's, as Claude Duet's is: "claude_chat:<machine>".
func TestClaudeChatVerifyKeysTheComputer(t *testing.T) {
	ctx := context.Background()
	answer := map[string]any{"uuid": "acct-1", "name": " Ada "}
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if !strings.Contains(req.Script, `"/api/account"`) {
			return RunResult{}, errors.New("unexpected script")
		}
		return hubOutput(t, answer), nil
	}}
	a := New(SiteClaudeChat, fd)
	acct, err := a.Verify(ctx, claudeChatCred())
	if err != nil || acct.ExternalAccountID != "claude_chat:mac-1" || acct.Alias != "Ada" {
		t.Errorf("verify = %+v, %v", acct, err)
	}
	for _, ans := range []map[string]any{{"uuid": ""}, {"error": "auth"}} {
		answer = ans
		if _, err := a.Verify(ctx, claudeChatCred()); codeOf(err) != provider.CodeAuthFailed {
			t.Errorf("%v: %v", ans, err)
		}
	}
}

// The list is the account's plain chats, newest first and the newest the main one: never a Cowork task (a workspace
// session), a temporary or an archived chat, and each once.
func TestClaudeChatListsOnlyItsOwnChats(t *testing.T) {
	ctx := context.Background()
	items := []map[string]any{
		{"id": "22222222-2222-4333-8444-555555555555", "name": "", "summary": "older one", "updated_at": "2026-12-12T09:00:00Z", "model": "claude-opus-5-5"},
		{"id": claudeChatOld, "name": "Newest", "updated_at": "2026-12-12T10:00:00.123456Z", "project": "proj-1"},
		{"id": claudeChatWork, "name": "a Cowork task", "updated_at": "2026-12-12T11:00:00Z", "workspace": "cse_01abc", "upgraded": true},
		{"id": "33333333-2222-4333-8444-555555555555", "name": "upgraded", "updated_at": "2026-12-12T11:00:00Z", "upgraded": true},
		{"id": "44444444-2222-4333-8444-555555555555", "name": "temp", "updated_at": "2026-12-12T11:00:00Z", "temporary": true},
		{"id": "55555555-2222-4333-8444-555555555555", "name": "old", "updated_at": "2026-12-12T11:00:00Z", "archived": true},
		{"id": claudeChatOld, "name": "dup", "updated_at": "2026-12-12T12:00:00Z"},
		{"id": "new", "name": "placeholder"},
		{"id": "66666666-2222-4333-8444-555555555555", "name": "", "created_at": "2026-12-01T00:00:00Z"},
	}
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if !strings.Contains(req.Script, "/chat_conversations_v2?limit=50") {
			return RunResult{}, errors.New("unexpected script")
		}
		return hubOutput(t, map[string]any{"items": items}), nil
	}}
	a := New(SiteClaudeChat, fd)
	got, err := a.ListSessions(ctx, claudeChatCred())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("sessions = %+v", got)
	}
	newest, older, oldest := got[0], got[1], got[2]
	if newest.ExternalID != claudeChatOld || newest.Title != "Newest" || newest.Kind != protocol.KindMain || !newest.CanSend ||
		newest.LastActivityMs != time.Date(2026, 12, 12, 10, 0, 0, 123456000, time.UTC).UnixMilli() ||
		newest.Ref["url"] != "https://claude.ai/chat/"+claudeChatOld || newest.Ref["project"] != "proj-1" || newest.UnreadKnown || newest.Unread != 0 {
		t.Errorf("newest = %+v", newest)
	}
	if older.Title != "older one" || older.Kind != protocol.KindSide || older.Ref["model"] != "claude-opus-5-5" {
		t.Errorf("older = %+v", older)
	}
	if oldest.Title != "Claude Chat" || oldest.Kind != protocol.KindSide || oldest.LastActivityMs != time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("oldest = %+v", oldest)
	}
	// At most 50.
	items = nil
	for i := 0; i < 60; i++ {
		id := strings.Replace(claudeChatOld, "11111111", "1111"+string(rune('a'+i/10))+string(rune('0'+i%10))+"11", 1)
		items = append(items, map[string]any{"id": id, "updated_at": time.Date(2026, 12, 1, 0, i, 0, 0, time.UTC).Format(time.RFC3339)})
	}
	if got, err := a.ListSessions(ctx, claudeChatCred()); err != nil || len(got) != claudeChatSessionsMax {
		t.Errorf("capped list = %d, %v", len(got), err)
	}
	// A throttled list is a read's limit.
	fd.answer = func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{"error": "http 429"}), nil }
	_, err = a.ListSessions(ctx, claudeChatCred())
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Code != provider.CodeRateLimited || !pe.ReadLimit {
		t.Errorf("throttled = %v", err)
	}
	fd.answer = func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{"error": "auth"}), nil }
	if _, err := a.ListSessions(ctx, claudeChatCred()); codeOf(err) != provider.CodeAuthFailed {
		t.Errorf("signed out = %v", err)
	}
}

func TestClaudeChatListMessages(t *testing.T) {
	ctx := context.Background()
	var answer map[string]any
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if !strings.Contains(req.Script, "__ccThread(c).slice(-ARGS.limit)") {
			return RunResult{}, errors.New("unexpected script")
		}
		return hubOutput(t, answer), nil
	}}
	a := New(SiteClaudeChat, fd)
	for _, id := range []string{"", "main", "abc", "local-1"} {
		if _, err := a.ListMessages(ctx, claudeChatCred(), provider.SessionRef{ExternalID: id}, provider.ListOptions{}); codeOf(err) != provider.CodeNotFound {
			t.Errorf("%q: %v", id, err)
		}
	}
	if len(fd.gotReqs) != 0 {
		t.Fatalf("a bad id ran %d scripts", len(fd.gotReqs))
	}
	answer = map[string]any{"messages": []map[string]any{
		{"id": "m1", "role": "user", "text": "hello", "created_at": "2026-12-12T11:00:00Z"},
		{"id": "m2", "role": "assistant", "text": "hi there", "created_at": "2026-12-12T11:00:05Z", "truncated": true, "full_chars": 90000},
		{"id": "m3", "role": "assistant", "text": "  "},
	}}
	page, err := a.ListMessages(ctx, claudeChatCred(), provider.SessionRef{ExternalID: strings.ToUpper(claudeChatOld)}, provider.ListOptions{Limit: 80})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 2 || page.Messages[0].Role != protocol.RoleUser || page.Messages[1].Role != protocol.RoleAssistant ||
		page.Messages[0].CreateTimeMs != time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC).UnixMilli() ||
		!page.Messages[1].Blocks[0].Truncated || page.Messages[1].Blocks[0].FullChars != 90000 {
		t.Errorf("page = %+v", page)
	}
	if s := fd.gotReqs[0].Script; !strings.Contains(s, `"limit":50`) || !strings.Contains(s, `"id":"`+claudeChatOld+`"`) ||
		!strings.Contains(s, "https://claude.ai/chat/"+claudeChatOld) {
		t.Errorf("args not clamped or id not lower-cased")
	}
	for msg, want := range map[string]string{"no thread": provider.CodeNotFound, "http 404": provider.CodeNotFound, "auth": provider.CodeAuthFailed,
		"http 429": provider.CodeRateLimited, "http 500": provider.CodeUpstreamError} {
		answer = map[string]any{"error": msg}
		if _, err := a.ListMessages(ctx, claudeChatCred(), provider.SessionRef{ExternalID: claudeChatOld}, provider.ListOptions{}); codeOf(err) != want {
			t.Errorf("%q: %v, want %s", msg, err, want)
		}
	}
}

func TestClaudeChatListsItsModels(t *testing.T) {
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if !strings.Contains(req.Script, "/model_selector/chat") {
			return RunResult{}, errors.New("unexpected script")
		}
		return hubOutput(t, claudeChatModelsAnswer), nil
	}}
	cat, err := New(SiteClaudeChat, fd).ListModels(context.Background(), claudeChatCred())
	if err != nil {
		t.Fatal(err)
	}
	if cat.Current != "claude-fable-5-2" || len(cat.Models) != 3 || cat.Models[0].Name != "Fable 5.2" || !cat.Models[0].Current ||
		cat.Models[1].ID != "claude-opus-5-5" || cat.Models[1].Name != "Opus 5.5" || cat.Models[1].Current || cat.Models[2].Description != "" {
		t.Errorf("catalog = %+v", cat)
	}
}

func TestClaudeChatResolvesTheModelAskedFor(t *testing.T) {
	models := claudeChatCatalog("", []claudeChatModelRow{{ID: "claude-fable-5-2", Name: "Fable 5.2"}, {ID: "claude-opus-5-5", Name: "Opus 5.5"},
		{ID: "claude-opus-5", Name: "Opus 5"}, {ID: "claude-haiku-4-5", Name: ""}}).Models
	for _, tc := range []struct{ want, id, name string }{
		{"claude-opus-5-5", "claude-opus-5-5", "Opus 5.5"},
		{"Opus 5.5", "claude-opus-5-5", "Opus 5.5"},
		{"opus-5.5", "claude-opus-5-5", "Opus 5.5"},
		{"Opus 5", "claude-opus-5", "Opus 5"},
		{"fable", "claude-fable-5-2", "Fable 5.2"},
		{"claude-haiku-4-5", "claude-haiku-4-5", "claude-haiku-4-5"},
		{"opus", "", ""}, // several models: never a guess
		{"gpt-6", "", ""},
	} {
		m, err := claudeChatResolve(tc.want, models)
		if m.ID != tc.id || m.Name != tc.name {
			t.Errorf("%q: %+v, want %s %s", tc.want, m, tc.id, tc.name)
		}
		if (tc.id == "") != (codeOf(err) == provider.CodeModelUnavailable) || (tc.id == "" && provider.CauseOf(err) == "") {
			t.Errorf("%q: %v", tc.want, err)
		}
	}
}

// claudeChatPageDriver answers the model list and hands every send or start script's ARGS to send.
func claudeChatPageDriver(t *testing.T, send func(args map[string]any) (RunResult, error)) *fakeDriver {
	return &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, "/model_selector/chat") {
			return hubOutput(t, claudeChatModelsAnswer), nil
		}
		if strings.Contains(req.Script, "data-pac-chat-composer") {
			return send(claudeChatArgs(t, req.Script))
		}
		return RunResult{}, errors.New("unexpected script")
	}}
}

func TestClaudeChatSendReadsTheMessageBack(t *testing.T) {
	ctx := context.Background()
	var got map[string]any
	fd := claudeChatPageDriver(t, func(args map[string]any) (RunResult, error) {
		got = args
		return hubOutput(t, map[string]any{"sent": true, "conv": claudeChatOld, "id": "u5", "model": "claude-opus-5-5"}), nil
	})
	a := New(SiteClaudeChat, fd)
	session := provider.SessionRef{ExternalID: claudeChatOld, Ref: map[string]string{"url": "https://claude.ai/chat/" + claudeChatOld}}
	res, err := a.Send(ctx, claudeChatCred(), session, provider.Outgoing{Text: "  more please ", Model: "Opus 5.5"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.ExternalID != "u5" || res.Model != "claude-opus-5-5" {
		t.Fatalf("send = %+v, %v", res, err)
	}
	if got["conv"] != claudeChatOld || got["text"] != "more please" || got["model"] != "claude-opus-5-5" || got["name"] != "Opus 5.5" ||
		got["origin"] != "https://claude.ai" || got["picker"] != claudeChatPickerSel || got["stop"] != claudeChatStopSel {
		t.Errorf("args = %v", got)
	}
	last := fd.gotReqs[len(fd.gotReqs)-1]
	if len(fd.gotReqs) != 2 || last.TimeoutMS < int(claudeSendTimeout/time.Millisecond) {
		t.Errorf("runs %d, timeout %d", len(fd.gotReqs), last.TimeoutMS)
	}
	// No model asked for: the page's own, as the conversation says it; no model list read.
	fd.gotReqs = nil
	fd.answer = claudeChatPageDriver(t, func(args map[string]any) (RunResult, error) {
		got = args
		return hubOutput(t, map[string]any{"sent": true, "conv": claudeChatOld, "id": "u7", "model": "claude-fable-5-2"}), nil
	}).answer
	res, err = a.Send(ctx, claudeChatCred(), session, provider.Outgoing{Text: "again"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.ExternalID != "u7" || res.Model != "claude-fable-5-2" || got["name"] != "" || len(fd.gotReqs) != 1 {
		t.Errorf("send = %+v, %v, %v", res, err, got)
	}
}

// What the page refused, it refused before anything was sent: an error, never a send to account for.
func TestClaudeChatSendRefusesBeforeTyping(t *testing.T) {
	ctx := context.Background()
	session := provider.SessionRef{ExternalID: claudeChatOld}
	var answer map[string]any
	fd := claudeChatPageDriver(t, func(map[string]any) (RunResult, error) { return hubOutput(t, answer), nil })
	a := New(SiteClaudeChat, fd)
	if _, err := a.Send(ctx, claudeChatCred(), session, provider.Outgoing{Text: "  "}, provider.SendContext{}); err == nil {
		t.Error("an empty message was sent")
	}
	for _, id := range []string{"", "main", "local-abc"} {
		if _, err := a.Send(ctx, claudeChatCred(), provider.SessionRef{ExternalID: id}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); codeOf(err) != provider.CodeNotFound {
			t.Errorf("%q: %v", id, err)
		}
	}
	if _, err := a.Send(ctx, claudeChatCred(), session, provider.Outgoing{Text: "hi", Model: "gpt-6"}, provider.SendContext{}); codeOf(err) != provider.CodeModelUnavailable ||
		provider.CauseOf(err) != `no model "gpt-6"` {
		t.Errorf("unknown model = %v", err)
	}
	if len(fd.gotReqs) != 1 {
		t.Fatalf("refusals ran %d scripts, want only the model list", len(fd.gotReqs))
	}
	for _, tc := range []struct{ msg, cause, code, wantCause string }{
		{"model unavailable", "picker shows Fable 5.2 Medium", provider.CodeModelUnavailable, "picker shows Fable 5.2 Medium"},
		{"auth", "", provider.CodeAuthFailed, ""},
		{"human check", "", provider.CodeHumanCheck, ""},
		{"not sent", "text not typed", provider.CodeUpstreamError, "text not typed"},
		{"busy", "", provider.CodeBrowserBusy, "the page is writing an answer"},
		{"draft", "", provider.CodeBrowserBusy, "the composer holds the owner's own draft"},
		{"no composer", "", provider.CodeUpstreamError, "no composer"},
		{"no thread", "", provider.CodeNotFound, ""},
		{"http 404", "", provider.CodeNotFound, ""},
		{"http 429", "", provider.CodeRateLimited, ""},
	} {
		answer = map[string]any{"error": tc.msg, "cause": tc.cause}
		res, err := a.Send(ctx, claudeChatCred(), session, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		if codeOf(err) != tc.code || res.Status != "" || provider.CauseOf(err) != tc.wantCause {
			t.Errorf("%q: %+v, %v (cause %q)", tc.msg, res, err, provider.CauseOf(err))
		}
	}
}

// A send that went out but was not read back is unconfirmed: never sent, never an error to retry.
func TestClaudeChatSendNotReadBackIsUnconfirmed(t *testing.T) {
	ctx := context.Background()
	session := provider.SessionRef{ExternalID: claudeChatOld}
	for name, answer := range map[string]func() (RunResult, error){
		"not read back": func() (RunResult, error) {
			return hubOutput(t, map[string]any{"sent": false, "conv": claudeChatOld, "cause": "not read back"}), nil
		},
		"no id": func() (RunResult, error) {
			return hubOutput(t, map[string]any{"sent": true, "conv": claudeChatOld}), nil
		},
		"unknown error": func() (RunResult, error) { return hubOutput(t, map[string]any{"error": "something odd"}), nil },
		"signed out at the read-back": func() (RunResult, error) {
			return hubOutput(t, map[string]any{"sent": false, "conv": claudeChatOld, "error": "readback auth"}), nil
		},
		"a Cowork task at the read-back": func() (RunResult, error) {
			return hubOutput(t, map[string]any{"sent": false, "conv": claudeChatOld, "error": "readback mode"}), nil
		},
		"driver error": func() (RunResult, error) { return RunResult{}, errors.New("hub exploded") },
	} {
		fd := claudeChatPageDriver(t, func(map[string]any) (RunResult, error) { return answer() })
		res, err := New(SiteClaudeChat, fd).Send(ctx, claudeChatCred(), session, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		if err != nil || res.Status != provider.Unconfirmed || res.Error == "" {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}

func TestClaudeChatStartNamesTheNewChat(t *testing.T) {
	ctx := context.Background()
	var got map[string]any
	fd := claudeChatPageDriver(t, func(args map[string]any) (RunResult, error) {
		got = args
		return hubOutput(t, map[string]any{"sent": true, "conv": strings.ToUpper(claudeChatNew), "id": "u0", "at": 1797076800400, "model": "claude-opus-5-5"}), nil
	})
	a := New(SiteClaudeChat, fd)
	sess, res, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), "First line\nsecond line", provider.StartOptions{Model: "Opus 5.5"})
	if err != nil {
		t.Fatal(err)
	}
	if got["conv"] != "" || got["name"] != "Opus 5.5" || got["text"] != "First line\nsecond line" {
		t.Errorf("args = %v", got)
	}
	if sess.ExternalID != claudeChatNew || sess.Title != "First line" || sess.Kind != protocol.KindSide || !sess.CanSend ||
		sess.LastActivityMs != 1797076800400 || sess.Ref["url"] != "https://claude.ai/chat/"+claudeChatNew || sess.Ref["model"] != "claude-opus-5-5" {
		t.Errorf("session = %+v", sess)
	}
	if res.Status != provider.Sent || res.ExternalID != "u0" || res.Model != "claude-opus-5-5" || len(res.Messages) != 1 ||
		res.Messages[0].Role != protocol.RoleUser || res.Messages[0].Blocks[0].Text != "First line\nsecond line" || res.Messages[0].CreateTimeMs != 1797076800400 {
		t.Errorf("result = %+v", res)
	}
	long := strings.Repeat("长", 50)
	sess, _, err = a.CreateSessionWithOptions(ctx, claudeChatCred(), long, provider.StartOptions{})
	if err != nil || sess.Title != strings.Repeat("长", 40)+"…" {
		t.Errorf("long title = %q, %v", sess.Title, err)
	}
	sess, _, _ = a.CreateSessionWithOptions(ctx, claudeChatCred(), "hi", provider.StartOptions{Title: "Named"})
	if sess.Title != "Named" {
		t.Errorf("title = %q", sess.Title)
	}
}

// A start never makes up a chat, and what it could not do as asked it refused before typing.
func TestClaudeChatStartRefusesWhatItCannotDoAsAsked(t *testing.T) {
	ctx := context.Background()
	var answer map[string]any
	fd := claudeChatPageDriver(t, func(map[string]any) (RunResult, error) { return hubOutput(t, answer), nil })
	a := New(SiteClaudeChat, fd)
	if _, _, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), " ", provider.StartOptions{}); err == nil {
		t.Error("an empty start")
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), "hi", provider.StartOptions{Repo: "nwverse/ensemble"}); codeOf(err) != provider.CodeTaskMode {
		t.Errorf("repo = %v", err)
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), "hi", provider.StartOptions{Model: "gemini-4-neon"}); codeOf(err) != provider.CodeModelUnavailable {
		t.Errorf("unknown model = %v", err)
	}
	if len(fd.gotReqs) != 1 {
		t.Fatalf("refusals ran %d scripts, want only the model list", len(fd.gotReqs))
	}
	for _, tc := range []struct {
		answer map[string]any
		code   string
	}{
		{map[string]any{"error": "model unavailable", "cause": "not in the picker"}, provider.CodeModelUnavailable},
		{map[string]any{"error": "readback mode", "cause": "filed as a Cowork task", "conv": claudeChatNew}, provider.CodeStartUnconfirmed},
		{map[string]any{"error": "readback auth", "conv": claudeChatNew}, provider.CodeStartUnconfirmed},
		{map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{map[string]any{"error": "not sent", "cause": "send did not start"}, provider.CodeUpstreamError},
		{map[string]any{"error": "draft"}, provider.CodeBrowserBusy},
		{map[string]any{"error": "something odd"}, provider.CodeStartUnconfirmed},
		{map[string]any{"sent": false, "cause": "no conversation"}, provider.CodeStartUnconfirmed},
		{map[string]any{"sent": true, "conv": "local-123", "id": "u0"}, provider.CodeStartUnconfirmed},
		{map[string]any{"sent": true, "conv": claudeChatNew}, provider.CodeStartUnconfirmed},
	} {
		answer = tc.answer
		sess, _, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), "hi", provider.StartOptions{})
		if codeOf(err) != tc.code || sess.ExternalID != "" {
			t.Errorf("%v: %+v, %v", tc.answer, sess, err)
		}
	}
	// What the read-back found after the send is a start that may have happened: unconfirmed, with why.
	for msg, cause := range map[string]string{"readback mode": "filed as a Cowork task", "readback auth": "signed out before the read-back"} {
		answer = map[string]any{"error": msg, "conv": claudeChatNew}
		if _, _, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), "hi", provider.StartOptions{}); codeOf(err) != provider.CodeStartUnconfirmed ||
			provider.CauseOf(err) != cause {
			t.Errorf("%s: %v (cause %q)", msg, err, provider.CauseOf(err))
		}
	}
	answer = map[string]any{"error": "model unavailable", "cause": "picker shows Fable 5.2 Medium"}
	if _, _, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), "hi", provider.StartOptions{Model: "Opus 5.5"}); provider.CauseOf(err) != "picker shows Fable 5.2 Medium" {
		t.Errorf("cause = %v", err)
	}
	fd.answer = func(RunRequest) (RunResult, error) { return RunResult{}, errors.New("hub exploded") }
	if _, _, err := a.CreateSessionWithOptions(ctx, claudeChatCred(), "hi", provider.StartOptions{}); codeOf(err) != provider.CodeStartUnconfirmed {
		t.Errorf("driver error = %v", err)
	}
}

// The scripts run on a simulated claude.ai: reads through the page's API, the live branch of a conversation, a send
// and a start through the chat composer on the model asked for, and every refusal before anything is typed.
func TestClaudeChatOnASimulatedPage(t *testing.T) {
	ctx := context.Background()
	cred := claudeChatCred()
	a := New(SiteClaudeChat, claudeChatSimDriver(t, "ok"))
	sessions, err := a.ListSessions(ctx, cred)
	if err != nil || len(sessions) != 1 || sessions[0].ExternalID != claudeChatOld {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	page, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: claudeChatOld}, provider.ListOptions{Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range page.Messages {
		ids = append(ids, m.ExternalID+":"+m.Blocks[0].Text)
	}
	if strings.Join(ids, "|") != "m2:hi there|m3b:live branch|m4:answer" {
		t.Errorf("thread = %v", ids)
	}
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: claudeChatWork}, provider.ListOptions{}); codeOf(err) != provider.CodeNotFound {
		t.Errorf("a Cowork task read as a chat: %v", err)
	}
	cat, err := a.ListModels(ctx, cred)
	if err != nil || cat.Current != "claude-fable-5-2" || len(cat.Models) != 5 {
		t.Errorf("models = %+v, %v", cat, err)
	}
	res, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: claudeChatOld}, provider.Outgoing{Text: "more please"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.ExternalID != "u5" || res.Model != "claude-fable-5-2" {
		t.Errorf("send = %+v, %v", res, err)
	}
	if _, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: claudeChatWork}, provider.Outgoing{Text: "x"}, provider.SendContext{}); codeOf(err) != provider.CodeNotFound {
		t.Errorf("send to a Cowork task = %v", err)
	}
	// "Opus 5" is behind "More models", and "Opus 5.5" is not it.
	sess, sres, err := a.CreateSessionWithOptions(ctx, cred, "Hello\nworld", provider.StartOptions{Model: "Opus 5"})
	if err != nil || sess.ExternalID != claudeChatNew || sres.Model != "claude-opus-5" || sres.ExternalID != "u0" || sess.Title != "Hello" {
		t.Errorf("start = %+v %+v, %v", sess, sres, err)
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, cred, "hi", provider.StartOptions{Model: "Opus 5.5"}); err != nil {
		t.Errorf("start on a quick model = %v", err)
	}
	_, _, err = New(SiteClaudeChat, claudeChatSimDriver(t, "disabled")).CreateSessionWithOptions(ctx, cred, "hi", provider.StartOptions{Model: "Haiku 4.5"})
	if codeOf(err) != provider.CodeModelUnavailable || provider.CauseOf(err) != "disabled in the picker" {
		t.Errorf("disabled model = %v", err)
	}
	if _, _, err := New(SiteClaudeChat, claudeChatSimDriver(t, "taskpanel")).CreateSessionWithOptions(ctx, cred, "hi", provider.StartOptions{}); err != nil {
		t.Errorf("start beside a task panel = %v", err)
	}
	// Beside a task panel (first in the page, with its own picker), the model is picked in the chat's own picker.
	r := runClaudeChatSim(t, "taskpanel", claudeChatSendScript("", "hi", claudeChatModel{ID: "claude-opus-5-5", Name: "Opus 5.5"}))
	if out, _ := r["out"].(map[string]any); out["sent"] != true || r["picked"] != "claude-opus-5-5" || strings.Contains(strings.Join(claudeChatLog(r), "|"), "task picker") {
		t.Errorf("model beside a task panel: %v", r)
	}
	// The answer still being written when the script ends: the tab is reported busy.
	if out, _ := r["out"].(map[string]any); out["busy"] != true {
		t.Errorf("busy not reported while the answer is written: %v", r)
	}
	r = runClaudeChatSim(t, "nopicker", claudeChatSendScript("", "hi", claudeChatModel{ID: "claude-opus-5-5", Name: "Opus 5.5"}))
	if out, _ := r["out"].(map[string]any); out["error"] != "model unavailable" || out["cause"] != "no model picker" || r["composer"] != "" {
		t.Errorf("no picker: %v", r)
	}
	if _, _, err := New(SiteClaudeChat, claudeChatSimDriver(t, "draft")).CreateSessionWithOptions(ctx, cred, "hi", provider.StartOptions{}); codeOf(err) != provider.CodeBrowserBusy {
		t.Errorf("draft = %v", err)
	}
	_, err = New(SiteClaudeChat, claudeChatSimDriver(t, "busy")).Send(ctx, cred, provider.SessionRef{ExternalID: claudeChatOld}, provider.Outgoing{Text: "x"}, provider.SendContext{})
	if codeOf(err) != provider.CodeBrowserBusy {
		t.Errorf("busy = %v", err)
	}
	if _, err := New(SiteClaudeChat, claudeChatSimDriver(t, "signedout")).ListSessions(ctx, cred); codeOf(err) != provider.CodeAuthFailed {
		t.Errorf("signed out = %v", err)
	}
	// What the page did not send is not left in the composer, and nothing is typed into the task panel's.
	for _, tc := range []struct{ scenario, name, wantErr string }{
		{"notsent", "", "not sent"},
		{"ok", "Nonesuch 9", "model unavailable"},
		{"taskpanel", "", ""},
	} {
		r := runClaudeChatSim(t, tc.scenario, claudeChatSendScript("", "hi", claudeChatModel{ID: "x", Name: tc.name}))
		out, _ := r["out"].(map[string]any)
		if e, _ := out["error"].(string); e != tc.wantErr || r["composer"] != "" || r["composer2"] != "" {
			t.Errorf("%s: %v", tc.scenario, r)
		}
	}
	r = runClaudeChatSim(t, "draft", claudeChatSendScript(claudeChatOld, "hi", claudeChatModel{}))
	if r["composer"] != "my own words" {
		t.Errorf("the owner's draft was touched: %v", r)
	}
}

// claudeChatLog is what happened on the simulated page.
func claudeChatLog(r map[string]any) []string {
	var out []string
	l, _ := r["log"].([]any)
	for _, e := range l {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func claudeChatScripts(t *testing.T) map[string]string {
	ctx := context.Background()
	cred := claudeChatCred()
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{}), nil }}
	a := New(SiteClaudeChat, fd)
	_, _ = a.Verify(ctx, cred)
	_, _ = a.ListSessions(ctx, cred)
	_, _ = a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: claudeChatOld}, provider.ListOptions{Limit: 20})
	_, _ = a.ListModels(ctx, cred)
	_, _ = a.ReadQuota(ctx, cred)
	if len(fd.gotReqs) != 5 {
		t.Fatalf("captured %d reads", len(fd.gotReqs))
	}
	out := map[string]string{
		"send":  claudeChatSendScript(claudeChatOld, "回复 OK", claudeChatModel{ID: "claude-opus-5-5", Name: "Opus 5.5"}),
		"start": claudeChatSendScript("", "第一行\n第二行 100% `x`", claudeChatModel{}),
	}
	for i, r := range fd.gotReqs {
		out["read "+string(rune('a'+i))] = r.Script
	}
	return out
}

func TestClaudeChatScriptsPassNodeCheck(t *testing.T) {
	for name, s := range claudeChatScripts(t) {
		checkNodeSyntax(t, "claude_chat "+name, "pac-claude", s)
	}
}

// The scripts use the page's own signed-in fetch: they never read, carry or return a cookie or a token.
func TestClaudeChatScriptsCarryNoSecrets(t *testing.T) {
	for name, s := range claudeChatScripts(t) {
		l := strings.ToLower(s)
		for _, bad := range []string{"cookie", "accesstoken", "access_token", "sessionkey", "authorization", "localstorage"} {
			if strings.Contains(l, bad) {
				t.Errorf("%s mentions %s", name, bad)
			}
		}
	}
}
