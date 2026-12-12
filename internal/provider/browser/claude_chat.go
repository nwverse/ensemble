package browser

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// claude_chat is claude.ai's plain conversations, read through the page's own API (credentials "include", no cookie
// or token ever read) and sent through the page's composer. What claude.ai answered on 2026-12-12:
//   - GET /api/organizations/<org>/chat_conversations_v2?limit=50&offset=0&archived=false&…: {data: [{uuid, name,
//     summary, model, created_at, updated_at, is_archived, is_temporary, platform, project, workspace_session_id,
//     workspace_upgraded, …}], has_more, next_cursor}. A conversation with a workspace session (workspace_upgraded) is
//     a Cowork task: claude_work's, never this entry's.
//   - GET /api/organizations/<org>/chat_conversations/<uuid>?tree=True&rendering_mode=messages&…: {uuid, name, model,
//     current_leaf_message_uuid, chat_messages: [{uuid, text, content: [{type: text|tool_use|tool_result|thinking,
//     text}], sender: human|assistant, index, created_at, parent_message_uuid}]}; the live branch is the leaf's
//     parent chain.
//   - GET /api/organizations/<org>/model_selector/chat: {model_selector_state: [{model}], model_selector_config:
//     [{models: [{id, name, description}]}]}.
//   - claude.ai/new: the chat composer (a ProseMirror) in the container of button[data-testid="chat-input-send"]
//     "Send message" (a task panel's composer, if open, has "Start task" instead); the model picker
//     [data-testid="model-selector-dropdown"] "Model: <Name> <effort>" opens menuitemradio rows "<Name> <description>"
//     and a "More models" submenu. Once sent, the page moves to /chat/<uuid>.
//   - While an answer is written, a stop button shows (aria-label "Stop response", data-testid "stop-button").
// claude.ai reports no unread state for its chats (and has no clear for one): the entry reports none.

type claudeChatSite struct{}

const (
	// claudeChatSessionsMax is the most conversations listed.
	claudeChatSessionsMax = 50
	// claudeChatMessagesMax is the most messages one read answers.
	claudeChatMessagesMax = 50
	// claudeChatStopSel is the stop button the page shows while an answer is being written.
	claudeChatStopSel = `button[aria-label="Stop response"], [data-testid="stop-button"]`
	// claudeChatPickerSel is the composer's model picker.
	claudeChatPickerSel = `[data-testid="model-selector-dropdown"]`
)

// claudeChatIDRe is a conversation's uuid (never a placeholder).
var claudeChatIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func claudeChatURL(id string) string { return claudeOrigin + "/chat/" + id }

// claudeChatID is session's conversation uuid, or "" when it is none.
func claudeChatID(session provider.SessionRef) string {
	id := strings.ToLower(strings.TrimSpace(session.ExternalID))
	if !claudeChatIDRe.MatchString(id) {
		return ""
	}
	return id
}

// claudeChatJS defines, in a claude.ai page (after claudePrelude): __ccConvPath(org, id), a conversation's read;
// __ccOther(c), whether conversation c is a Cowork task (claude_work's); __ccText(m), message m's text (its text blocks,
// never tool calls, tool results or thinking); and __ccThread(c), the live branch's messages, oldest first, as
// {id, role, text, created_at}.
const claudeChatJS = `
const __ccConvPath = (org, id) => "/api/organizations/" + encodeURIComponent(org) + "/chat_conversations/" + encodeURIComponent(id) +
  "?tree=True&rendering_mode=messages&render_all_tools=true&consistency=eventual";
const __ccOther = (c) => !!(c && ((typeof c.workspace_session_id === "string" && c.workspace_session_id.trim()) || c.workspace_upgraded === true));
const __ccText = (m) => {
  const blocks = Array.isArray(m && m.content) ? m.content : [];
  if (!blocks.length) return (m && typeof m.text === "string") ? m.text : "";
  return blocks.filter(b => b && b.type === "text" && typeof b.text === "string").map(b => b.text).join("\n\n");
};
const __ccThread = (c) => {
  const msgs = (Array.isArray(c && c.chat_messages) ? c.chat_messages : []).filter(m => m && m.uuid);
  const by = new Map(msgs.map(m => [String(m.uuid), m]));
  const chain = [];
  const seen = new Set();
  let cur = (c && c.current_leaf_message_uuid) ? by.get(String(c.current_leaf_message_uuid)) : undefined;
  while (cur && !seen.has(String(cur.uuid))) {
    seen.add(String(cur.uuid));
    chain.push(cur);
    cur = cur.parent_message_uuid ? by.get(String(cur.parent_message_uuid)) : undefined;
  }
  chain.reverse();
  const live = chain.length ? chain : msgs.slice().sort((x, y) => (Number(x.index) || 0) - (Number(y.index) || 0));
  const out = [];
  for (const m of live) {
    const text = __ccText(m);
    if (!String(text).trim()) continue;
    out.push({ id: String(m.uuid), role: m.sender === "human" ? "user" : "assistant", text, created_at: String(m.created_at || "") });
  }
  return out;
};
`

func (claudeChatSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	return claudeVerify(ctx, a, credential)
}

func (claudeChatSite) readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	return claudeReadQuota(ctx, a, credential)
}

// claudeChatConv is one conversation of the list.
type claudeChatConv struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Summary   string `json:"summary"`
	Model     string `json:"model"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	Archived  bool   `json:"archived"`
	Temporary bool   `json:"temporary"`
	Workspace string `json:"workspace"`
	Upgraded  bool   `json:"upgraded"`
	Project   string `json:"project"`
}

func (s claudeChatSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	script := claudeScript(claudeOrigin+"/new", nil, `
    const org = await __org();
    const j = await __get("/api/organizations/" + encodeURIComponent(org) +
      "/chat_conversations_v2?limit=50&offset=0&archived=false&light_settings=true&short_summaries=true&consistency=eventual");
    const list = Array.isArray(j && j.data) ? j.data : (Array.isArray(j) ? j : []);
    const items = list.filter(c => c && c.uuid).map(c => ({
      id: String(c.uuid), name: String(c.name || ""), summary: String(c.summary || "").slice(0, 200), model: String(c.model || ""),
      created_at: String(c.created_at || ""), updated_at: String(c.updated_at || ""),
      archived: c.is_archived === true, temporary: c.is_temporary === true,
      workspace: typeof c.workspace_session_id === "string" ? c.workspace_session_id : "", upgraded: c.workspace_upgraded === true,
      project: (c.project && typeof c.project === "object" && c.project.uuid) ? String(c.project.uuid) : "" }));
    return { items };
`)
	var r struct {
		Error string           `json:"error"`
		Items []claudeChatConv `json:"items"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return nil, err
	}
	return s.sessionsOf(a.site.Label, r.Items), nil
}

// sessionsOf are the listed conversations that are this entry's (never a Cowork task, a temporary or an archived
// chat), newest first: the newest the main one, the others its side chats, as ChatGPT's chats are.
func (claudeChatSite) sessionsOf(label string, items []claudeChatConv) []provider.RemoteSession {
	out := make([]provider.RemoteSession, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		id := strings.ToLower(strings.TrimSpace(it.ID))
		if !claudeChatIDRe.MatchString(id) || seen[id] || it.Temporary || it.Archived || strings.TrimSpace(it.Workspace) != "" || it.Upgraded {
			continue
		}
		seen[id] = true
		at := parseTimeMs(it.UpdatedAt)
		if at == 0 {
			at = parseTimeMs(it.CreatedAt)
		}
		title := strings.TrimSpace(it.Name)
		if title == "" {
			title = strings.TrimSpace(it.Summary)
		}
		if title == "" {
			title = label
		}
		ref := map[string]string{"url": claudeChatURL(id)}
		if m := strings.TrimSpace(it.Model); m != "" {
			ref["model"] = m
		}
		if p := strings.TrimSpace(it.Project); p != "" {
			ref["project"] = p
		}
		out = append(out, provider.RemoteSession{ExternalID: id, Title: title, LastActivityMs: at, CanSend: true, Ref: ref})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastActivityMs > out[j].LastActivityMs })
	if len(out) > claudeChatSessionsMax {
		out = out[:claudeChatSessionsMax]
	}
	for i := range out {
		out[i].Kind = protocol.KindSide
		if i == 0 {
			out[i].Kind = protocol.KindMain
		}
	}
	return out
}

func (claudeChatSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	id := claudeChatID(session)
	if id == "" {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	limit := clampLimit(opts.Limit, claudeChatMessagesMax)
	script := claudeScript(claudeChatURL(id), map[string]any{"id": id, "limit": limit}, claudeChatJS+`
    const org = await __org();
    let c;
    try { c = await __get(__ccConvPath(org, ARGS.id)); } catch (e) {
      if (String(e.message) === "http 404") throw new Error("no thread");
      throw e;
    }
    if (!c || __ccOther(c)) return { error: "no thread" };
    return { messages: __fit(__ccThread(c).slice(-ARGS.limit), 40000) };
`)
	var r struct {
		Error    string        `json:"error"`
		Messages []siteMessage `json:"messages"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemotePage{}, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return provider.RemotePage{}, err
	}
	return siteMessagesPage(r.Messages), nil
}

// listModels is the account's chat models, as the page's own picker lists them (model_selector/chat): each by its
// id ("claude-opus-5-5") and name ("Opus 5.5"); Current is the one the account's chats start on.
func (claudeChatSite) listModels(ctx context.Context, a *Adapter, credential string) (provider.ModelCatalog, error) {
	script := claudeScript(claudeOrigin+"/new", nil, `
    const org = await __org();
    const j = await __get("/api/organizations/" + encodeURIComponent(org) + "/model_selector/chat");
    const state = Array.isArray(j && j.model_selector_state) ? j.model_selector_state : [];
    const groups = Array.isArray(j && j.model_selector_config) ? j.model_selector_config : [];
    const models = [];
    for (const g of groups) {
      for (const m of (Array.isArray(g && g.models) ? g.models : [])) {
        if (m && m.id) models.push({ id: String(m.id), name: String(m.name || ""), description: String(m.description || "").slice(0, 200) });
      }
    }
    return { current: (state[0] && state[0].model) ? String(state[0].model) : "", models };
`)
	var r struct {
		Error   string               `json:"error"`
		Current string               `json:"current"`
		Models  []claudeChatModelRow `json:"models"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.ModelCatalog{}, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return provider.ModelCatalog{}, err
	}
	return claudeChatCatalog(r.Current, r.Models), nil
}

// claudeChatModelRow is one model of the page's model_selector.
type claudeChatModelRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// claudeChatCatalog is the models read, each once, with current (the one new chats start on) marked when it is one.
func claudeChatCatalog(current string, models []claudeChatModelRow) provider.ModelCatalog {
	var cat provider.ModelCatalog
	current = strings.TrimSpace(current)
	seen := map[string]bool{}
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		cat.Models = append(cat.Models, provider.ModelOption{ID: id, Name: clipModelLabel(cmpTitle(m.Name, id)),
			Description: strings.TrimSpace(m.Description), Current: id == current})
	}
	if seen[current] {
		cat.Current = current
	}
	return cat
}

// claudeChatModel is the model a send or start picks: its id and the name the page's picker shows it by.
type claudeChatModel struct {
	ID   string
	Name string
}

// resolveModel is the model asked for among the account's (aistudioPick's rules: an id or a name, exactly, then the
// one model containing it). "" asks for none (the page's own); a model the account does not offer, or more than one
// could be, is refused before any script types anything.
func (s claudeChatSite) resolveModel(ctx context.Context, a *Adapter, credential, model string) (claudeChatModel, error) {
	want := strings.TrimSpace(model)
	if want == "" {
		return claudeChatModel{}, nil
	}
	cat, err := s.listModels(ctx, a, credential)
	if err != nil {
		return claudeChatModel{}, err
	}
	return claudeChatResolve(want, cat.Models)
}

func claudeChatResolve(want string, models []provider.ModelOption) (claudeChatModel, error) {
	id, ok := aistudioPick(want, models)
	if !ok {
		return claudeChatModel{}, &provider.Error{Code: provider.CodeModelUnavailable, Cause: "no model " + strconv.Quote(want)}
	}
	for _, m := range models {
		if m.ID == id {
			return claudeChatModel{ID: id, Name: cmpTitle(m.Name, id)}, nil
		}
	}
	return claudeChatModel{ID: id, Name: id}, nil
}

// claudeChatSendJS is a send's or a start's node-side script (ARGS: conv ("" starts one at /new), text, model and name
// (the model asked for, "" keeps the page's), origin, stop, picker). It refuses before typing anything when the tab is
// writing an answer, the conversation is gone or a Cowork task, the composer holds the owner's own draft, or the model
// asked for cannot be selected in the chat composer's own picker (which must then show it); once typed it sends and
// reads the owner's message back from the conversation, created since the send started. What the read-back finds
// wrong after the send ("readback auth", "readback mode") is never a refusal: the message has likely gone out. Every
// answer once the message may have gone out carries busy (the tab still writing the answer). Nothing it typed is left
// behind as a draft.
const claudeChatSendJS = `
// page.evaluate(fn, undefined) is refused by the browser runner: no argument, no second parameter.
const __ccEval = (fn, arg) => arg === undefined ? page.evaluate(fn) : page.evaluate(fn, arg);
const __ccSleep = (ms) => new Promise(r => setTimeout(r, ms));
const __ccNorm = (t) => String(t || "").replace(/\s+/g, " ").trim();
const __ccURL = async () => {
  const u = await __ccEval(() => String(location.href)).catch(() => "");
  return u || String(await Promise.resolve().then(() => page.url()).catch(() => ""));
};
const __ccStreaming = () => __ccEval((sel) => Array.from(document.querySelectorAll(sel)).some(e => !!(e.offsetWidth || e.offsetHeight || e.getClientRects().length)), ARGS.stop).catch(() => false);
const __ccWaitIdle = async () => {
  for (let i = 0; i < 20 && await __ccStreaming(); i++) await __ccSleep(1000);
  return !(await __ccStreaming());
};
const __ccSel = "[data-pac-chat-composer]";
// __ccFind marks the chat composer: the visible ProseMirror whose nearest container with a send button holds the
// chat's ("Send message"), never the task panel's ("Start task"); and the model picker of that same composer (the
// one picker in its containers, never past one that also holds the task panel's composer or "Start task"), so a
// task panel's own picker is never read or clicked. {found, text, picker} is whether there is a composer, what it
// holds, and its picker's label (null when it has none).
const __ccFind = () => __ccEval((pickerSel) => {
  const vis = e => !!(e && (e.offsetWidth || e.offsetHeight || e.getClientRects().length));
  const label = b => String(b.getAttribute("aria-label") || "").trim();
  const isTask = b => /^start task$/i.test(label(b));
  const isSend = b => !isTask(b) && (b.getAttribute("data-testid") === "chat-input-send" || /^send( message)?$/i.test(label(b)));
  for (const e of document.querySelectorAll("[data-pac-chat-composer]")) e.removeAttribute("data-pac-chat-composer");
  for (const e of document.querySelectorAll("[data-pac-chat-picker]")) e.removeAttribute("data-pac-chat-picker");
  const eds = Array.from(document.querySelectorAll('div.ProseMirror[contenteditable="true"]')).filter(vis);
  const kind = (ed) => {
    for (let p = ed.parentElement, i = 0; p && i < 14; p = p.parentElement, i++) {
      const bs = Array.from(p.querySelectorAll("button"));
      const t = bs.some(isTask);
      const s = bs.some(isSend);
      if (t || s) return t && s ? "both" : (t ? "task" : "chat");
    }
    return "";
  };
  const kinds = eds.map(kind);
  let ed = null;
  const chats = eds.filter((e, i) => kinds[i] === "chat");
  const unknown = eds.filter((e, i) => kinds[i] === "");
  if (chats.length === 1) ed = chats[0];
  else if (chats.length === 0 && unknown.length === 1) ed = unknown[0];
  if (!ed) return { found: false, editors: eds.length };
  ed.setAttribute("data-pac-chat-composer", "1");
  let picker = null;
  for (let p = ed.parentElement, i = 0; p && i < 14; p = p.parentElement, i++) {
    if (Array.from(p.querySelectorAll("button")).some(isTask)) break;
    if (p.querySelectorAll('div.ProseMirror[contenteditable="true"]').length > 1) break;
    const ps = Array.from(p.querySelectorAll(pickerSel)).filter(vis);
    if (ps.length > 1) break;
    if (ps.length === 1) {
      ps[0].setAttribute("data-pac-chat-picker", "1");
      picker = String(ps[0].getAttribute("aria-label") || ps[0].innerText || "");
      break;
    }
  }
  return { found: true, text: String(ed.innerText || ""), picker };
}, ARGS.picker).catch(() => null);
const __ccTyped = () => __ccEval((sel) => { const e = document.querySelector(sel); return e ? String(e.innerText || "") : null; }, __ccSel).catch(() => null);
const __ccClear = () => page.fill("loc=css:" + __ccSel, "").catch(() => {});
// What this send typed is never left behind in the composer as a draft.
const __ccTidy = async () => {
  const f = await __ccFind();
  if (f && f.found && __ccNorm(f.text) === __ccNorm(ARGS.text)) await __ccClear();
};
// __ccLabel is the chat composer's own picker's label ("" when there is none), marked afresh each time.
const __ccLabel = async () => {
  const f = await __ccFind();
  return (f && f.found && typeof f.picker === "string") ? f.picker : "";
};
// __ccDone is answer o, once the message may have gone out, with whether the tab is still writing the answer (so the
// tab is never recycled or closed under a live reply).
const __ccDone = async (o) => {
  o.busy = await __ccStreaming();
  return o;
};
// The picker reads "Model: <Name> <effort>": it shows a model when its name is the label's beginning, whole.
const __ccShown = (label) => __ccNorm(String(label || "").replace(/^[^:：]*[:：]\s*/, ""));
const __ccShows = (label, name) => {
  const s = __ccShown(label).toLowerCase();
  const n = __ccNorm(name).toLowerCase();
  return !!n && (s === n || s.startsWith(n + " "));
};
// __ccRow marks the open picker's row of the model named name ("pick"), else its "More models" row ("more"); a
// disabled row is "disabled", none "".
const __ccRow = (name) => __ccEval((name) => {
  const n = t => String(t || "").replace(/\s+/g, " ").trim().toLowerCase();
  const vis = e => !!(e && (e.offsetWidth || e.offsetHeight || e.getClientRects().length));
  for (const e of document.querySelectorAll("[data-pac-model-row]")) e.removeAttribute("data-pac-model-row");
  const want = n(name);
  const rows = Array.from(document.querySelectorAll('[role="menuitemradio"], [role="menuitem"], [role="option"]')).filter(vis);
  const row = rows.find(r => { const t = n(r.innerText || r.textContent); return t === want || t.startsWith(want + " "); });
  if (!row) {
    const more = rows.find(r => /^(more models|更多模型)/.test(n(r.innerText || r.textContent)));
    if (!more) return "";
    more.setAttribute("data-pac-model-row", "more");
    return "more";
  }
  if (row.getAttribute("aria-disabled") === "true" || row.hasAttribute("disabled") || row.hasAttribute("data-disabled")) return "disabled";
  row.setAttribute("data-pac-model-row", "pick");
  return "pick";
}, name).catch(() => "");
const __ccMenuOpen = () => __ccEval(() => Array.from(document.querySelectorAll('[role="menu"]')).some(e => !!(e.offsetWidth || e.offsetHeight || e.getClientRects().length))).catch(() => false);
const __ccIdOf = (u) => {
  const m = String(u || "").match(/\/chat\/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:[/?#]|$)/);
  return m ? m[1].toLowerCase() : "";
};

// An answer still being written in the tab is waited for, never cut off by leaving its page.
const __ccAt0 = await __ccURL();
if (/^https:\/\/claude\.ai\//.test(__ccAt0) && !(await __ccWaitIdle())) return { error: "busy", busy: true };
const __ccTarget = ARGS.conv ? ARGS.origin + "/chat/" + ARGS.conv : ARGS.origin + "/new";
if (!ARGS.conv || __ccAt0.split(/[?#]/)[0] !== __ccTarget) {
  await page.goto(__ccTarget);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
}
if (/\/login\b/.test(await __ccURL())) return { error: "auth" };
const __ccCheck = await page.evaluate(async (ARGS) => {
` + claudePrelude + claudeChatJS + `
  try {
    const org = await __org();
    if (!ARGS.conv) return { ok: true };
    let c;
    try { c = await __get(__ccConvPath(org, ARGS.conv)); } catch (e) {
      if (String(e.message) === "http 404") throw new Error("no thread");
      throw e;
    }
    if (!c || __ccOther(c)) throw new Error("no thread");
    return { ok: true };
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, ARGS).catch(() => null);
if (!__ccCheck) return { error: "not sent", cause: "the page did not answer" };
if (__ccCheck.error) return { error: __ccCheck.error };
let __ccEd = null;
for (let i = 0; i < 20 && !(__ccEd && __ccEd.found); i++) {
  __ccEd = await __ccFind();
  if (!(__ccEd && __ccEd.found)) await __ccSleep(1000);
}
if (!__ccEd || !__ccEd.found) return { error: "no composer" };
if (!(await __ccWaitIdle())) return { error: "busy", busy: true };
if (__ccNorm(__ccEd.text)) return { error: "draft" };
// The model asked for, picked in the page's own picker and checked on its label; never typed without it.
let __ccPicker = typeof __ccEd.picker === "string" ? __ccEd.picker : "";
if (ARGS.name && !__ccShows(__ccPicker, ARGS.name)) {
  if (typeof __ccEd.picker !== "string") return { error: "model unavailable", cause: "no model picker" };
  const opened = await page.click("loc=css:[data-pac-chat-picker]", { timeout: 5000 }).then(() => true).catch(() => false);
  if (!opened) return { error: "model unavailable", cause: "no model picker" };
  await __ccSleep(700);
  let hit = await __ccRow(ARGS.name);
  if (hit === "more") {
    await page.click('loc=css:[data-pac-model-row="more"]', { timeout: 3000 }).catch(() => {});
    await __ccSleep(800);
    hit = await __ccRow(ARGS.name);
  }
  if (hit === "pick") {
    await page.click('loc=css:[data-pac-model-row="pick"]', { timeout: 3000 }).catch(() => {});
    await __ccSleep(900);
  }
  if (await __ccMenuOpen()) {
    await page.keyboard.press("Escape").catch(() => {});
    await __ccSleep(300);
  }
  __ccPicker = await __ccLabel();
  if (!__ccShows(__ccPicker, ARGS.name)) {
    const cause = hit === "disabled" ? "disabled in the picker" : (hit === "pick" ? "picker shows " + (__ccShown(__ccPicker) || "nothing") : "not in the picker");
    return { error: "model unavailable", cause };
  }
  __ccEd = await __ccFind();
  if (!__ccEd || !__ccEd.found) return { error: "no composer" };
  if (__ccNorm(__ccEd.text)) return { error: "draft" };
}
const startedAt = Date.now();
await page.fill("loc=css:" + __ccSel, ARGS.text).catch(() => {});
await __ccSleep(400);
if (__ccNorm(await __ccTyped()) !== __ccNorm(ARGS.text)) { await __ccClear(); return { error: "not sent", cause: "text not typed" }; }
const __ccSendReady = await __ccEval((sel) => {
  const ed = document.querySelector(sel);
  for (const e of document.querySelectorAll("[data-pac-chat-send]")) e.removeAttribute("data-pac-chat-send");
  if (!ed) return false;
  const label = b => String(b.getAttribute("aria-label") || "").trim();
  const isTask = b => /^start task$/i.test(label(b));
  const isSend = b => !isTask(b) && (b.getAttribute("data-testid") === "chat-input-send" || /^send( message)?$/i.test(label(b)));
  for (let p = ed.parentElement, i = 0; p && i < 14; p = p.parentElement, i++) {
    const bs = Array.from(p.querySelectorAll("button")).filter(b => isSend(b) || isTask(b));
    if (!bs.length) continue;
    const b = bs.find(isSend);
    if (!b || b.disabled || b.getAttribute("aria-disabled") === "true") return false;
    b.setAttribute("data-pac-chat-send", "1");
    return true;
  }
  return false;
}, __ccSel).catch(() => false);
const __ccClicked = __ccSendReady ? await page.click("loc=css:button[data-pac-chat-send]", { timeout: 3000 }).then(() => true).catch(() => false) : false;
if (!__ccClicked) await page.press("loc=css:" + __ccSel, "Enter").catch(() => {});
// Sent: the composer emptied, an answer started, or a new chat moved to its page.
let __ccStarted = false;
for (let i = 0; i < 20 && !__ccStarted; i++) {
  await __ccSleep(500);
  const left = await __ccTyped();
  __ccStarted = left === null || __ccNorm(left) !== __ccNorm(ARGS.text) || await __ccStreaming() || (!ARGS.conv && !!__ccIdOf(await __ccURL()));
}
if (!__ccStarted) { await __ccClear(); return { error: "not sent", cause: "send did not start" }; }
let conv = ARGS.conv;
for (let i = 0; i < 40 && !conv; i++) {
  conv = __ccIdOf(await __ccURL());
  if (!conv) await __ccSleep(750);
}
if (!conv) { await __ccTidy(); return await __ccDone({ sent: false, cause: "no conversation" }); }
let found = null;
for (let i = 0; i < 20 && !found; i++) {
  const r = await page.evaluate(async (ARGS) => {
` + claudePrelude + claudeChatJS + `
    try {
      const org = await __org();
      const c = await __get(__ccConvPath(org, ARGS.conv));
      if (__ccOther(c)) return { other: true };
      const want = String(ARGS.text || "").replace(/\s+/g, " ").trim();
      const msgs = Array.isArray(c && c.chat_messages) ? c.chat_messages : [];
      const hit = msgs.filter(m => m && m.uuid && m.sender === "human" && __ccText(m).replace(/\s+/g, " ").trim() === want &&
        Date.parse(m.created_at) >= ARGS.since - 60000).pop();
      if (!hit) return null;
      return { id: String(hit.uuid), at: Date.parse(hit.created_at) || 0, model: String(c.model || ""), title: String(c.name || "") };
    } catch (e) {
      return { error: String((e && e.message) || e) };
    }
  }, { conv, text: ARGS.text, since: startedAt }).catch(() => null);
  // Read back after the send: the message has likely gone out, so these are never refusals (Go: unconfirmed).
  if (r && r.error === "auth") return await __ccDone({ sent: false, conv, error: "readback auth", cause: "signed out before the read-back" });
  if (r && r.other) return await __ccDone({ sent: false, conv, error: "readback mode", cause: "filed as a Cowork task" });
  if (r && !r.error) found = r;
  if (!found) await __ccSleep(1500);
}
if (!found) { await __ccTidy(); return await __ccDone({ sent: false, conv, cause: "not read back" }); }
return await __ccDone({ sent: true, conv, id: found.id, at: found.at, model: found.model, title: found.title, picker: __ccShown(__ccPicker) });
`

func claudeChatSendScript(conv, text string, model claudeChatModel) string {
	args, _ := json.Marshal(map[string]any{
		"conv": conv, "text": text, "model": model.ID, "name": model.Name,
		"origin": claudeOrigin, "stop": claudeChatStopSel, "picker": claudeChatPickerSel,
	})
	return "const ARGS = " + string(args) + ";\n" + claudeChatSendJS
}

type claudeChatAnswer struct {
	Error  string `json:"error"`
	Cause  string `json:"cause"`
	Sent   bool   `json:"sent"`
	Conv   string `json:"conv"`
	ID     string `json:"id"`
	At     int64  `json:"at"`
	Model  string `json:"model"`
	Title  string `json:"title"`
	Picker string `json:"picker"`
}

// claudeChatRefused are the answers of a send refused before anything was sent (and with nothing typed left behind).
// The read-back's answers after the send ("readback auth", "readback mode") are not among them: see claudeChatAfterSend.
var claudeChatRefused = []string{"auth", "human check", "model unavailable", "busy", "draft", "no composer", "not sent",
	"no thread", "http 404", "http 429"}

// claudeChatAfterSend is, for an answer of the read-back after the message has likely gone out, the code a send
// reports it unconfirmed with and the cause a start reports CodeStartUnconfirmed with; ok is false for any other
// answer. Unlike sendOutcome (which answers a signed-out read-back CodeAuthFailed), a sign-out here is unconfirmed:
// the message was sent before it, and a retry could send it twice.
func claudeChatAfterSend(r claudeChatAnswer) (code, cause string, ok bool) {
	switch r.Error {
	case "readback auth":
		return provider.CodeAuthFailed, cmpTitle(strings.TrimSpace(r.Cause), "signed out before the read-back"), true
	case "readback mode":
		return provider.CodeTaskMode, cmpTitle(strings.TrimSpace(r.Cause), "filed as a Cowork task"), true
	}
	return "", "", false
}

func claudeChatSendError(r claudeChatAnswer) error {
	switch r.Error {
	case "busy":
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true, Cause: "the page is writing an answer"}
	case "draft":
		return &provider.Error{Code: provider.CodeBrowserBusy, Cause: "the composer holds the owner's own draft"}
	case "no composer":
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true, Cause: "no composer"}
	case "no thread":
		return &provider.Error{Code: provider.CodeNotFound}
	}
	return claudeError(r.Error, r.Cause)
}

// send types text into the conversation's composer (on msg.Model when one is asked for) and reads the owner's
// message back from the conversation: sent once it is there, created since the send started; else unconfirmed.
func (s claudeChatSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	conv := claudeChatID(session)
	if conv == "" {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	model, err := s.resolveModel(ctx, a, credential, msg.Model)
	if err != nil {
		return provider.SendResult{}, err
	}
	var r claudeChatAnswer
	if err := a.runSend(ctx, credential, claudeChatSendScript(conv, text, model), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	if code, _, ok := claudeChatAfterSend(r); ok {
		return provider.SendResult{Status: provider.Unconfirmed, Error: code}, nil
	}
	if r.Error != "" {
		if slices.Contains(claudeChatRefused, r.Error) {
			return provider.SendResult{}, claudeChatSendError(r)
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(claudeChatSendError(r))}, nil
	}
	if !r.Sent || strings.TrimSpace(r.ID) == "" {
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeUpstreamError}, nil
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: strings.TrimSpace(r.ID), Model: claudeChatUsedModel(r.Model, model.ID, r.Picker)}, nil
}

// claudeChatUsedModel is the model a send or start reports: the id the conversation says it runs on, else the id
// picked, else (no model asked for and none reported) the name the chat composer's picker showed. The spec asks for
// what the picker shows; the conversation's id is preferred on purpose, as it is the catalog's (listModels) id the
// caller can ask for again, where the picker shows a display name with an effort ("Opus 5.5 Medium").
func claudeChatUsedModel(page, picked, picker string) string {
	if m := strings.TrimSpace(page); m != "" {
		return m
	}
	if m := strings.TrimSpace(picked); m != "" {
		return m
	}
	return strings.TrimSpace(picker)
}

// createSession starts a new chat at claude.ai/new with text as its first message, on opts.Model when one is asked
// for (a model the account does not offer, or that the picker does not then show, refuses the start before anything
// is typed). The chat is the one the page moved to once sent, with the owner's message read back from it: never a
// made-up session.
func (s claudeChatSite) createSession(ctx context.Context, a *Adapter, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return provider.RemoteSession{}, provider.SendResult{}, errors.New("empty message")
	}
	if strings.TrimSpace(opts.Repo) != "" || strings.TrimSpace(opts.Branch) != "" {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeTaskMode, Cause: "a chat has no repository"}
	}
	model, err := s.resolveModel(ctx, a, credential, opts.Model)
	if err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	started := time.Now().UnixMilli()
	var r claudeChatAnswer
	if err := a.runSend(ctx, credential, claudeChatSendScript("", text, model), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	if _, cause, ok := claudeChatAfterSend(r); ok {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: cause}
	}
	if r.Error != "" {
		if slices.Contains(claudeChatRefused, r.Error) {
			return provider.RemoteSession{}, provider.SendResult{}, claudeChatSendError(r)
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: r.Error}
	}
	conv := strings.ToLower(strings.TrimSpace(r.Conv))
	id := strings.TrimSpace(r.ID)
	if !r.Sent || !claudeChatIDRe.MatchString(conv) || id == "" {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: strings.TrimSpace(r.Cause)}
	}
	at := cmpPositive(r.At, started)
	used := claudeChatUsedModel(r.Model, model.ID, r.Picker)
	ref := map[string]string{"url": claudeChatURL(conv)}
	if used != "" {
		ref["model"] = used
	}
	sess := provider.RemoteSession{ExternalID: conv, Title: chatgptStartTitle(opts.Title, text, a.site.Label), Kind: protocol.KindSide,
		LastActivityMs: at, CanSend: true, Ref: ref}
	res := provider.SendResult{Status: provider.Sent, ExternalID: id, Model: used,
		Messages: []provider.RemoteMessage{{ExternalID: id, Role: protocol.RoleUser, Blocks: []protocol.Block{{Type: "text", Text: text}},
			CreateTimeMs: at, Position: at}}}
	return sess, res, nil
}
