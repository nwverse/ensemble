package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Claude Cowork (claude_work) and Claude Code on the web (claude_code) are both claude.ai "code sessions", read on
// 2026-12-12 from a signed-in Max account through the page's own /v1/code API (claudePrelude's __ccr, which sends the
// headers the page itself sends; no cookie or token is ever read or returned):
//   - GET /v1/code/sessions?statuses=active&statuses=paused&statuses=failed&limit=50&include_pinned_beyond_page=true
//     &omit_bound_device=true[&tags=cowork-remote]: {data: [s], next_cursor, resume_token}; without statuses it
//     answers the active and archived ones. s: {id "cse_01…", title, status, status_bucket, status_line,
//     worker_status, connection_status, environment_id, environment_kind ("anthropic_cloud" | "bridge"), tags,
//     unread (bool), created_at, updated_at, last_event_at, config {model, origin, permission_mode, effort_level,
//     sources, outcomes}, external_metadata, unavailable_actions}.
//     A Cowork task is a session tagged cowork-remote; a Claude Code on the web session runs in anthropic_cloud and is
//     not tagged so ("bridge" sessions are a local CLI's remote control, neither entry's). The two never overlap, and
//     claude_chat leaves out the conversations a Cowork task upgraded (workspace_session_id).
//   - GET /v1/code/sessions/session_<X> (the session "cse_<X>"): the session itself.
//   - GET /v1/code/sessions/session_<X>/events?limit=500&sort_order=asc&exclude_types=stream_event
//     &exclude_types=tool_progress&exclude_types=keep_alive[&cursor=…]: {data: [{event_id, event_type, created_at,
//     sequence_num, source, payload}], next_cursor, resume_cursor}. "user": payload.message {role, content: string or
//     blocks}; "assistant": payload.message.content blocks (text, tool_use, thinking); "result": a turn's end;
//     "control_request" {request_id, request: {subtype "can_use_tool", tool_name, input}} is a permission the agent
//     waits for until a "control_response" {response: {request_id}} answers it.
//   - POST /v1/code/sessions/session_<X>/mark_read {}: what the page sends when the owner opens a session.
//   - GET /api/organizations/<org>/model_selector/chat: {model_selector_state: [{model}], model_selector_config:
//     [{models: [{id, name, …}]}]}, the models claude.ai offers (Claude Code's own menu shows the same names; no
//     Claude Code specific catalog was found, so this one is used for both entries).
//   - GET /api/organizations/<org>/code/repos?skip_status=true&page=N&per_page=100&include_link_optional=true: the
//     repositories the Claude GitHub App was granted (duet_repos.go's shape).
// Pages: claude.ai/code (new session: [data-testid="code-prompt-input"], repository and branch chips
// environment-bar-repo / environment-bar-repo-branch, model environment-row-model; a sent prompt moves the page to
// /code/cse_<X>), claude.ai/code/cse_<X> (a session), claude.ai/task/new (the New task composer, its send button
// "Start task" and a model-selector-dropdown) and claude.ai/cowork/cse_<X> (a task, shown as its /chat/<uuid>).
//
// The permission prompt of a session (resolvePendingAction) was not seen live: no session of the account was waiting
// for one. Its card is read from the events (never from the page), and its buttons are found by their labels.

const (
	// claudeCoworkTag is the tag claude.ai puts on a Cowork task's session.
	claudeCoworkTag = "cowork-remote"
	// claudeSessionsMax caps a list.
	claudeSessionsMax = 50
	// claudeSessFingerprintPrefix versions a code session's permission card fingerprint.
	claudeSessFingerprintPrefix = "ccs1_"
)

// claudeSessionIDRe is a session's id: "cse_<X>" as listed (or "session_<X>" as the events name it).
var claudeSessionIDRe = regexp.MustCompile(`^(?:cse|session)_([A-Za-z0-9]{1,80})$`)

// claudeSessionsSite is claude.ai's code sessions: work for Cowork's tasks, else Claude Code on the web's.
type claudeSessionsSite struct{ work bool }

// claudeSessionIDs are a session's list id ("cse_<X>") and its events id ("session_<X>").
func claudeSessionIDs(id string) (cse, sid string, ok bool) {
	m := claudeSessionIDRe.FindStringSubmatch(strings.TrimSpace(id))
	if m == nil {
		return "", "", false
	}
	return "cse_" + m[1], "session_" + m[1], true
}

// startsWithRepo: Claude Code on the web starts in the repository and branch asked for; a Cowork task takes none.
func (c claudeSessionsSite) startsWithRepo() bool { return !c.work }

// belongs says whether a session of the list is this entry's.
func (c claudeSessionsSite) belongs(tags []string, envKind string) bool {
	cowork := slices.Contains(tags, claudeCoworkTag)
	if c.work {
		return cowork
	}
	return !cowork && envKind == "anthropic_cloud"
}

func (c claudeSessionsSite) sessionURL(cse string) string {
	if c.work {
		return claudeOrigin + "/cowork/" + cse
	}
	return claudeOrigin + "/code/" + cse
}

func (c claudeSessionsSite) newURL() string {
	if c.work {
		return claudeOrigin + "/task/new"
	}
	return claudeOrigin + "/code"
}

func (c claudeSessionsSite) label() string {
	if c.work {
		return SiteClaudeWork.Label
	}
	return SiteClaudeCode.Label
}

// claudeSessionsJS defines, in a claude.ai page (after sitePrelude and claudePrelude): the list of code sessions
// (__csList), one session checked to be the entry's (__csSessOf, "http 404" otherwise), its events (__csEvents up to
// the newest 4000, oldest first; __csRecent the newest), their messages (__csMessages), the owner's message sent since a time
// (__csUserHit) and the permission the agent waits for (__csPending, __csReadPending).
const claudeSessionsJS = `
const __csCowork = "cowork-remote";
const __csSid = (cse) => "session_" + String(cse || "").replace(/^(?:cse|session)_/, "");
const __csTags = (s) => (s && Array.isArray(s.tags) ? s.tags.map(String) : []);
const __csBelongs = (s, work) => {
  const tags = __csTags(s);
  if (work) return tags.includes(__csCowork);
  return String((s && s.environment_kind) || "") === "anthropic_cloud" && !tags.includes(__csCowork);
};
const __csList = async (work, all) => {
  const q = (all ? "limit=50&omit_bound_device=true" :
    "statuses=active&statuses=paused&statuses=failed&limit=50&include_pinned_beyond_page=true&omit_bound_device=true") +
    (work ? "&tags=" + __csCowork : "");
  const r = await __ccr("/v1/code/sessions?" + q);
  return (r && Array.isArray(r.data) ? r.data : []).filter(s => s && typeof s.id === "string" && s.id);
};
const __csSource = (cfg) => {
  for (const x of (cfg && Array.isArray(cfg.sources) ? cfg.sources : [])) {
    if (typeof x === "string" && x) return x;
    const u = x && (x.url || x.git_url || x.repo_url || x.source_url || (x.git_repository && x.git_repository.url));
    if (typeof u === "string" && u) return u;
  }
  return "";
};
const __csItem = (s) => {
  const cfg = (s && s.config) || {};
  return { id: String(s.id), title: String(s.title || ""), status: String(s.status || ""), bucket: String(s.status_bucket || ""),
    worker: String(s.worker_status || ""), env: String(s.environment_kind || ""), tags: __csTags(s),
    unread: typeof s.unread === "boolean" ? s.unread : null, created_at: String(s.created_at || ""),
    updated_at: String(s.updated_at || ""), last_event_at: String(s.last_event_at || ""),
    model: String(cfg.model || ""), repo: __csSource(cfg) };
};
const __csSessOf = async (cse, work) => {
  const id = String(cse || "");
  let s = null;
  try {
    const d = await __ccr("/v1/code/sessions/" + encodeURIComponent(__csSid(id)));
    const o = d && typeof d === "object" ? (d.session && typeof d.session === "object" ? d.session :
      (d.data && typeof d.data === "object" && !Array.isArray(d.data) ? d.data : d)) : null;
    if (o && Array.isArray(o.tags) && typeof o.environment_kind === "string") s = o;
  } catch (e) {
    const m = String((e && e.message) || e);
    if (m === "auth" || m === "http 429") throw e;
  }
  if (!s) s = (await __csList(work, true)).find(x => x.id === id) || null;
  if (!s || !__csBelongs(s, work)) throw new Error("http 404");
  return s;
};
const __csEventsPath = (sid, cursor, order, limit) => "/v1/code/sessions/" + encodeURIComponent(sid) + "/events?limit=" + limit +
  "&sort_order=" + order + "&exclude_types=stream_event&exclude_types=tool_progress&exclude_types=keep_alive" +
  (cursor ? "&cursor=" + encodeURIComponent(cursor) : "");
const __csOrder = (e) => {
  const n = Number(e && e.sequence_num);
  if (Number.isFinite(n)) return n;
  return Date.parse(String((e && e.created_at) || "")) || 0;
};
const __csAsc = (evs) => evs.slice().sort((x, y) => __csOrder(x) - __csOrder(y));
const __csCap = 4000;
// __csDesc reads up to pages of the newest events (newest first from the API, returned oldest first); null when the
// API does not honour sort_order=desc.
const __csDesc = async (sid, pages, size) => {
  const all = [];
  let cursor = "";
  for (let p = 0; p < pages; p++) {
    const r = await __ccr(__csEventsPath(sid, cursor, "desc", size));
    const data = (r && Array.isArray(r.data) ? r.data : []).filter(e => e && typeof e === "object");
    if (p === 0 && data.length > 1 && __csOrder(data[0]) < __csOrder(data[data.length - 1]) && r.next_cursor) return null;
    for (const e of data) all.push(e);
    const next = r && typeof r.next_cursor === "string" ? r.next_cursor : "";
    if (!next || data.length === 0 || next === cursor) break;
    cursor = next;
  }
  return __csAsc(all);
};
const __csDescOrNull = async (sid, pages, size) => {
  try {
    return await __csDesc(sid, pages, size);
  } catch (e) {
    const m = String((e && e.message) || e);
    if (m === "auth" || m === "http 429" || m === "http 404") throw e;
    return null;
  }
};
// __csEvents reads a session's events oldest first, at most the newest __csCap of them: oldest-first pages while
// they fit; past that the newest pages (sort_order=desc), or, when desc is not honoured (noDesc says it is known not
// to be), further oldest-first pages keeping only the last __csCap.
const __csEvents = async (sid, noDesc) => {
  let all = [];
  let cursor = "";
  for (let p = 0; p < 32; p++) {
    if (p === 8 && !noDesc) {
      const d = await __csDescOrNull(sid, 8, 500);
      if (d) return d;
    }
    const r = await __ccr(__csEventsPath(sid, cursor, "asc", 500));
    const data = r && Array.isArray(r.data) ? r.data : [];
    for (const e of data) if (e && typeof e === "object") all.push(e);
    if (all.length > __csCap) all = all.slice(all.length - __csCap);
    const next = r && typeof r.next_cursor === "string" ? r.next_cursor : "";
    if (!next || data.length === 0 || next === cursor) break;
    cursor = next;
  }
  return all;
};
const __csRecent = async (sid) => {
  let r = null;
  try {
    r = await __ccr(__csEventsPath(sid, "", "desc", 100));
  } catch (e) {
    const m = String((e && e.message) || e);
    if (m === "auth" || m === "http 429" || m === "http 404") throw e;
    return await __csEvents(sid, true);
  }
  const data = (r && Array.isArray(r.data) ? r.data : []).filter(e => e && typeof e === "object");
  const asc = data.length > 1 && __csOrder(data[0]) < __csOrder(data[data.length - 1]);
  if (asc && r.next_cursor) return await __csEvents(sid, true);
  return __csAsc(data);
};
const __csText = (content) => {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content.filter(b => b && b.type === "text" && typeof b.text === "string").map(b => b.text).join("\n\n");
};
const __csMessages = (evs) => {
  const out = [];
  for (const e of evs) {
    const t = e && e.event_type;
    if (t !== "user" && t !== "assistant") continue;
    const p = (e && e.payload) || {};
    if (p.isMeta === true || p.isSynthetic === true) continue;
    let text = __csText((p.message || {}).content).trim();
    // claude.ai prepends its own context to a task as a user event (the owner's timezone, …), wrapped in
    // <system-reminder> tags: it is not the owner's message.
    if (t === "user") text = text.replace(/<system-reminder>[\s\S]*?<\/system-reminder>/g, "").trim();
    if (!text) continue;
    out.push({ id: String(p.uuid || e.event_id || ""), role: t, text, created_at: String(e.created_at || "") });
  }
  return out;
};
const __csUserHit = (evs, want, since, loose) => {
  const hits = __csMessages(evs).filter(m => {
    if (m.role !== "user" || !(Date.parse(m.created_at) >= since - 60000)) return false;
    const t = __norm(m.text);
    return t === want || (loose && t.includes(want));
  });
  return hits.length ? hits[hits.length - 1] : null;
};
const __csPending = (evs) => {
  const open = new Map();
  for (const e of evs) {
    const t = e && e.event_type;
    const p = (e && e.payload) || {};
    if (t === "control_request") {
      const q = p.request || {};
      if (q.subtype !== "can_use_tool" || !p.request_id) continue;
      const tool = String(q.tool_name || "");
      const input = q.input && typeof q.input === "object" ? q.input : {};
      const bash = tool === "Bash";
      let prompt = "";
      try { prompt = bash ? String(input.description || "") : JSON.stringify(input); } catch (x) { prompt = ""; }
      open.delete(String(p.request_id));
      open.set(String(p.request_id), { requestId: String(p.request_id), kind: bash ? "run_command" : "confirm_action", title: tool,
        command: bash ? String(input.command || "") : "", prompt: String(prompt || "").slice(0, 500), at: String(e.created_at || "") });
    } else if (t === "control_response") {
      const id = (p.response && p.response.request_id) || p.request_id;
      if (id) open.delete(String(id));
    } else if (t === "control_cancel_request") {
      if (p.request_id) open.delete(String(p.request_id));
    } else if (t === "result") {
      open.clear();
    }
  }
  let card = null;
  for (const c of open.values()) card = c;
  return card;
};
const __csReadPending = async (cse, work) => {
  await __csSessOf(cse, work);
  return __csPending(await __csRecent(__csSid(cse)));
};
`

// claudeSessionsDomJS defines __csDo(A), the in-page steps of a send, start or resolve (A.op), on the elements it
// stamps (data-pac-cs-*) for the node side to click and fill.
const claudeSessionsDomJS = `
const __csAttrs = ["data-pac-cs-composer", "data-pac-cs-send", "data-pac-cs-picker", "data-pac-cs-row", "data-pac-cs-more",
  "data-pac-cs-chip", "data-pac-cs-search", "data-pac-cs-option", "data-pac-cs-action"];
const __csVisible = (el) => {
  if (!el || !el.isConnected) return false;
  const st = getComputedStyle(el);
  if (st.display === "none" || st.visibility === "hidden") return false;
  const r = el.getBoundingClientRect();
  return r.width > 0 && r.height > 0;
};
const __csEnabled = (el) => !!el && !el.disabled && el.getAttribute("aria-disabled") !== "true";
const __csStamp = (el, attr) => {
  for (const x of document.querySelectorAll("[" + attr + "]")) x.removeAttribute(attr);
  if (el) el.setAttribute(attr, "1");
  return !!el;
};
const __csStamped = (attr) => document.querySelector("[" + attr + "]");
const __csUp = (el, sel, depth, ok) => {
  for (let n = el ? el.parentElement : null, i = 0; n && i < depth; n = n.parentElement, i++) {
    const hit = Array.from(n.querySelectorAll(sel)).filter(ok || (() => true));
    if (hit.length) return hit;
  }
  return [];
};
const __csComposer = (A) => {
  if (A.kind === "code") return Array.from(document.querySelectorAll(A.codeSel)).find(__csVisible) || null;
  const eds = Array.from(document.querySelectorAll(A.chatSel)).filter(__csVisible);
  const kindOf = (ed) => {
    const bs = __csUp(ed, 'button[aria-label="Start task"], ' + A.sendSel, 12);
    if (!bs.length) return "";
    const task = bs.some(b => b.getAttribute("aria-label") === "Start task");
    const chat = bs.some(b => b.getAttribute("aria-label") !== "Start task");
    return task && !chat ? "task" : chat && !task ? "chat" : "both";
  };
  if (A.kind === "task") return eds.find(ed => kindOf(ed) === "task") || null;
  return eds.find(ed => kindOf(ed) === "chat") || (eds.length === 1 && kindOf(eds[0]) !== "task" ? eds[0] : null);
};
const __csSendBtn = (ed, A) => {
  const sel = A.kind === "task" ? 'button[aria-label="Start task"]' : A.kind === "code" ?
    'button[type="submit"], button[aria-label="Send"], button[aria-label="Submit"], ' + A.sendSel : A.sendSel;
  const hit = __csUp(ed, sel, 12, b => __csVisible(b) && __csEnabled(b) && (A.kind === "task" || b.getAttribute("aria-label") !== "Start task"));
  return hit.length ? hit[hit.length - 1] : null;
};
const __csPicker = (ed, A) => {
  const sel = A.kind === "code" ? '[data-testid="environment-row-model"]' : '[data-testid="model-selector-dropdown"]';
  const near = ed ? __csUp(ed, sel, 14, __csVisible) : [];
  return near[0] || Array.from(document.querySelectorAll(sel)).find(__csVisible) || null;
};
const __csShown = (el) => __norm((el && (el.getAttribute("aria-label") || el.innerText || el.textContent)) || "").replace(/^model:\s*/i, "");
const __csNameIs = (shown, name) => {
  const s = __norm(shown).toLowerCase();
  const n = __norm(name).toLowerCase();
  return !!n && (s === n || s.startsWith(n + " "));
};
const __csRows = () => Array.from(document.querySelectorAll('[role="menuitemradio"], [role="menuitem"], [role="option"]')).filter(__csVisible);
const __csMenuOpen = () => Array.from(document.querySelectorAll('[role="menu"], [role="listbox"], [role="dialog"]')).some(__csVisible);
const __csChip = (sel) => {
  const el = Array.from(document.querySelectorAll(sel)).find(__csVisible);
  return el ? __norm(el.getAttribute("aria-label") || el.innerText || "") : "";
};
const __csBusy = () => Array.from(document.querySelectorAll('button[aria-label="Stop response"], button[data-testid="stop-button"], ' +
  'button[aria-label="Stop"], button[aria-label="Interrupt"], button[aria-label="Stop generating"]')).some(__csVisible);
const __csBtnText = (b) => __norm((b && (b.innerText || b.textContent || b.getAttribute("aria-label"))) || "")
  .replace(/\s+(?:⏎|↵|esc|enter|[⌘⌃⇧]\S*|ctrl\+\S+|\(\S+\))$/i, "").toLowerCase();
const __csAllowRe = /^(?:allow|allow once|allow this time|approve|yes|run|允许|允许一次|仅此一次|批准|同意)$/;
const __csDenyRe = /^(?:deny|reject|decline|don['’]?t allow|do not allow|no|拒绝|不允许)$/;
const __csActionPair = () => {
  const bs = Array.from(document.querySelectorAll('button, [role="button"]')).filter(b => __csVisible(b) && __csEnabled(b));
  const allow = bs.filter(b => __csAllowRe.test(__csBtnText(b)));
  const deny = bs.filter(b => __csDenyRe.test(__csBtnText(b)));
  let best = null;
  for (const a of allow) {
    for (const d of deny) {
      let n = a;
      let depth = 0;
      while (n && !n.contains(d) && depth < 8) { n = n.parentElement; depth++; }
      if (n && n.contains(d) && (!best || depth < best.depth)) best = { allow: a, deny: d, depth };
    }
  }
  return best;
};
const __csDo = async (A) => {
  switch (A.op) {
    case "check": {
      await __org();
      if (A.cse) { await __csSessOf(A.cse, A.work); return { ok: true, before: [] }; }
      return { ok: true, before: (await __csList(A.work, false)).map(s => s.id) };
    }
    case "composer": {
      const ed = __csComposer(A);
      if (!__csStamp(ed, "data-pac-cs-composer")) return { found: false };
      return { found: true, text: String(ed.innerText || "") };
    }
    case "typed": {
      const ed = __csStamped("data-pac-cs-composer");
      return { text: ed ? String(ed.innerText || "") : "" };
    }
    case "busy":
      return { busy: __csBusy() };
    case "menu":
      return { open: __csMenuOpen() };
    case "chips":
      return { repo: __csChip('[data-testid="environment-bar-repo"]'), branch: __csChip('[data-testid="environment-bar-repo-branch"]') };
    case "hover": {
      const m = __csStamped("data-pac-cs-more");
      if (m) for (const t of ["pointerover", "pointerenter", "mouseover", "mouseenter", "mousemove"]) m.dispatchEvent(new MouseEvent(t, { bubbles: true }));
      return { ok: !!m };
    }
    case "stamp": {
      const ed = __csStamped("data-pac-cs-composer");
      switch (A.what) {
        case "send":
          return { found: __csStamp(ed ? __csSendBtn(ed, A) : null, "data-pac-cs-send") };
        case "picker": {
          const p = __csPicker(ed, A);
          return { found: __csStamp(p, "data-pac-cs-picker"), shown: p ? __csShown(p) : "" };
        }
        case "row": {
          const rows = __csRows().filter(r => !/^(?:more models|effort)\b/i.test(__norm(r.innerText || "")));
          const row = rows.find(r => r.getAttribute("role") === "menuitemradio" && __csNameIs(r.innerText || "", A.model.name)) ||
            rows.find(r => __csNameIs(r.innerText || "", A.model.name)) || null;
          const more = row ? null : __csRows().find(r => /^more models\b/i.test(__norm(r.innerText || ""))) || null;
          __csStamp(more, "data-pac-cs-more");
          return { found: __csStamp(row, "data-pac-cs-row"), more: !!more };
        }
        case "repoChip":
          return { found: __csStamp(Array.from(document.querySelectorAll('[data-testid="environment-bar-repo"]')).find(__csVisible) || null, "data-pac-cs-chip") };
        case "branchChip":
          return { found: __csStamp(Array.from(document.querySelectorAll('[data-testid="environment-bar-repo-branch"]')).find(__csVisible) || null, "data-pac-cs-chip") };
        case "repoSearch":
          return { found: __csStamp(Array.from(document.querySelectorAll('input[placeholder^="Search repositories"]')).find(__csVisible) || null, "data-pac-cs-search") };
        case "branchSearch":
          return { found: __csStamp(Array.from(document.querySelectorAll('input[placeholder^="Search branches"]')).find(__csVisible) || null, "data-pac-cs-search") };
        case "repoOption": {
          const want = String(A.repo || "").toLowerCase();
          const o = Array.from(document.querySelectorAll('[role="option"]')).filter(__csVisible).find(e => {
            const t = __norm(e.innerText || e.textContent || "").toLowerCase();
            return t === want || t.startsWith(want + " ") || t.startsWith(want + ",");
          }) || null;
          return { found: __csStamp(o, "data-pac-cs-option") };
        }
        case "branchOption": {
          const want = String(A.branch || "");
          const o = __csRows().find(e => {
            const first = String(e.innerText || e.textContent || "").split("\n")[0].trim();
            return first === want || __norm(e.innerText || e.textContent || "") === want;
          }) || null;
          return { found: __csStamp(o, "data-pac-cs-option") };
        }
        case "action": {
          const pair = __csActionPair();
          const b = pair ? (A.decision === "deny" ? pair.deny : pair.allow) : null;
          return { found: __csStamp(b, "data-pac-cs-action"), label: b ? __norm(b.innerText || b.getAttribute("aria-label") || "") : "" };
        }
      }
      return { found: false };
    }
    case "clickAction": {
      const b = __csStamped("data-pac-cs-action");
      if (b) b.click();
      return { clicked: !!b };
    }
    case "unstamp":
      for (const a of __csAttrs) for (const x of document.querySelectorAll("[" + a + "]")) x.removeAttribute(a);
      return { ok: true };
    case "find": {
      const hit = __csUserHit(await __csRecent(__csSid(A.cse)), __norm(A.text), A.since, !!A.loose);
      return hit ? { id: hit.id, at: hit.created_at } : {};
    }
    case "newTask": {
      const before = Array.isArray(A.before) ? A.before : [];
      const fresh = (await __csList(true, false)).filter(s => !before.includes(s.id) && __csBelongs(s, true) &&
        Date.parse(String(s.created_at || "")) >= A.since - 60000);
      fresh.sort((x, y) => (Date.parse(String(y.created_at || "")) || 0) - (Date.parse(String(x.created_at || "")) || 0));
      for (const s of fresh.slice(0, 5)) {
        const hit = __csUserHit(await __csRecent(__csSid(s.id)), __norm(A.text), A.since, true);
        if (hit) return { conv: s.id, id: hit.id, at: hit.created_at };
      }
      return {};
    }
    case "pending":
      return { card: await __csReadPending(A.cse, A.work) };
    case "settled": {
      const evs = await __csRecent(__csSid(A.cse));
      return { settled: evs.some(e => e && e.event_type === "control_response" &&
        String(((e.payload || {}).response || {}).request_id || (e.payload || {}).request_id || "") === A.requestId) };
    }
  }
  return { error: "unknown op" };
};
`

// claudeSessionsOpJS defines node side __csOp(op, extra): one in-page step (__csDo) with ARGS and extra. A page that
// fails the step (it navigated, it closed) answers "not sent", which a step after the typing never passes on.
func claudeSessionsOpJS() string {
	return `
const __csWait = (ms) => new Promise(r => setTimeout(r, ms));
const __csOp = (op, extra) => page.evaluate(async (A) => {
` + sitePrelude + claudePrelude + claudeSessionsJS + claudeSessionsDomJS + `
  try {
    return await __csDo(A);
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, Object.assign({}, ARGS, extra || {}, { op })).catch((e) => ({ error: "not sent", cause: String((e && e.message) || e).slice(0, 200) }));
const __csEsc = async () => {
  if ((await __csOp("menu")).open) await page.keyboard.press("Escape").catch(() => {});
};
`
}

// claudeSessionsSendJS sends ARGS.text in a session (ARGS.mode "send") or starts one with it ("start"), on
// ARGS.kind's composer: "code" (Claude Code), "chat" (a Cowork task's page) or "task" (New task). Everything that
// can refuse (the session is not the entry's, no composer, a busy page, the owner's draft, the repository, branch or
// model asked for) refuses before anything is typed; typed text that is not sent is cleared. The answer's typed says
// something was typed. Sent only once the owner's message reads back from the session's events.
const claudeSessionsSendJS = `
// claude-sessions:send
if (/\/login\b/.test(String(await page.url()))) return { error: "auth" };
const __csAt = String(await Promise.resolve().then(() => page.url()).catch(() => "")).split(/[?#]/)[0];
if (ARGS.mode === "start" || __csAt !== ARGS.url) {
  await page.goto(ARGS.url);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
}
if (/\/login\b/.test(String(await page.url()))) return { error: "auth" };
const __csCheck = await __csOp("check");
if (!__csCheck || __csCheck.error) return { error: (__csCheck && __csCheck.error) || "not sent", cause: __csCheck && __csCheck.cause };
let __csEd = null;
for (let i = 0; i < 20 && !__csEd; i++) {
  const r = await __csOp("composer");
  if (r && r.found) __csEd = r;
  else await __csWait(1000);
}
if (!__csEd) return ARGS.kind === "task" ? { error: "mode", cause: "no task composer" } : { error: "no composer" };
if (ARGS.mode === "send") {
  for (let i = 0; i < 10 && (await __csOp("busy")).busy; i++) await __csWait(1000);
  if ((await __csOp("busy")).busy) return { error: "busy", cause: "an answer is being written" };
}
if (String(__csEd.text || "").trim()) return { error: "draft" };
let __csRepo = "";
let __csBranch = "";
if (ARGS.kind === "code" && ARGS.mode === "start") {
  const pickIn = async (chip, search, option, value) => {
    if (!(await __csOp("stamp", { what: chip })).found) return "no " + chip;
    await page.click("loc=css:[data-pac-cs-chip]", { timeout: 5000 }).catch(() => {});
    let s = null;
    for (let i = 0; i < 8 && !(s && s.found); i++) { await __csWait(500); s = await __csOp("stamp", { what: search }); }
    if (!(s && s.found)) { await __csEsc(); return "no " + search; }
    await page.fill("loc=css:[data-pac-cs-search]", value).catch(() => {});
    let o = null;
    for (let i = 0; i < 12 && !(o && o.found); i++) { await __csWait(500); o = await __csOp("stamp", { what: option }); }
    if (!(o && o.found)) { await __csEsc(); return value + " not offered"; }
    await page.click("loc=css:[data-pac-cs-option]", { timeout: 5000 }).catch(() => {});
    await __csWait(1000);
    await __csEsc();
    return "";
  };
  // The repository a chip's label ("Add repository: <name>") shows is exactly the one asked for, by its short name
  // or as owner/name; "Repo: Add repository" (none chosen) never is.
  const repoIs = (shown) => {
    const t = String(shown || "").replace(/\s+/g, " ").trim();
    if (!t || /^repo:\s*add repository$/i.test(t)) return false;
    const v = t.slice(t.lastIndexOf(":") + 1).trim().toLowerCase();
    return !!v && (v === String(ARGS.repoName || "").trim().toLowerCase() || v === String(ARGS.repo || "").trim().toLowerCase());
  };
  if (ARGS.repo) {
    const was = await __csOp("chips");
    if (!repoIs(was && was.repo)) {
      const bad = await pickIn("repoChip", "repoSearch", "repoOption", ARGS.repo);
      if (bad) return { error: "repo unavailable", cause: bad };
    }
    const c = await __csOp("chips");
    const shown = String((c && c.repo) || "");
    if (!repoIs(shown)) return { error: "repo unavailable", cause: "repository chip shows " + (shown || "nothing") };
  }
  if (ARGS.branch) {
    const was = await __csOp("chips");
    if (String((was && was.branch) || "") !== "Branch: " + ARGS.branch) {
      const bad = await pickIn("branchChip", "branchSearch", "branchOption", ARGS.branch);
      if (bad) return { error: "repo unavailable", cause: bad };
    }
    const c = await __csOp("chips");
    const shown = String((c && c.branch) || "");
    if (shown !== "Branch: " + ARGS.branch) return { error: "repo unavailable", cause: "branch chip shows " + (shown || "nothing") };
  }
  const c = await __csOp("chips");
  __csRepo = String((c && c.repo) || "");
  __csBranch = String((c && c.branch) || "");
}
const __csPicked = async () => {
  const p = await __csOp("stamp", { what: "picker" });
  return p && p.found ? String(p.shown || "") : null;
};
const __csNodeNameIs = (shown, name) => {
  const s = String(shown || "").replace(/\s+/g, " ").trim().toLowerCase();
  const n = String(name || "").replace(/\s+/g, " ").trim().toLowerCase();
  return !!n && (s === n || s.startsWith(n + " "));
};
let __csModel = "";
let __csNow = await __csPicked();
if (ARGS.model) {
  if (__csNow === null) return { error: "model unavailable", cause: "no model picker" };
  if (!__csNodeNameIs(__csNow, ARGS.model.name)) {
    await page.click("loc=css:[data-pac-cs-picker]", { timeout: 5000 }).catch(() => {});
    let r = null;
    for (let i = 0; i < 6 && !(r && (r.found || r.more)); i++) { await __csWait(500); r = await __csOp("stamp", { what: "row" }); }
    if (r && !r.found && r.more) {
      await page.click("loc=css:[data-pac-cs-more]", { timeout: 3000 }).catch(() => {});
      await __csOp("hover");
      for (let i = 0; i < 6 && !(r && r.found); i++) { await __csWait(500); r = await __csOp("stamp", { what: "row" }); }
    }
    if (r && r.found) await page.click("loc=css:[data-pac-cs-row]", { timeout: 5000 }).catch(() => {});
    await __csWait(800);
    await __csEsc();
    __csNow = await __csPicked();
  }
  if (__csNow === null || !__csNodeNameIs(__csNow, ARGS.model.name)) {
    return { error: "model unavailable", cause: "picker shows " + (__csNow || "nothing") };
  }
  __csModel = ARGS.model.id;
} else if (__csNow) {
  __csModel = __csNow;
}
if (!(await __csOp("composer")).found) return { error: "no composer" };
const __csNorm = (t) => String(t || "").replace(/\s+/g, " ").trim();
const __csWant = __csNorm(ARGS.text);
const __csTyped = async () => __csNorm((await __csOp("typed")).text);
const __csClear = async () => { await page.fill("loc=css:[data-pac-cs-composer]", "").catch(() => {}); };
const __csTidy = async () => {
  if ((await __csTyped()) === __csWant) await __csClear();
  await __csOp("unstamp");
};
const __csStarted = Date.now();
await page.click("loc=css:[data-pac-cs-composer]", { timeout: 3000 }).catch(() => {});
await page.fill("loc=css:[data-pac-cs-composer]", ARGS.text).catch(() => {});
await __csWait(400);
if ((await __csTyped()) !== __csWant) {
  await __csClear();
  await page.click("loc=css:[data-pac-cs-composer]", { timeout: 3000 }).catch(() => {});
  const lines = String(ARGS.text).split("\n");
  for (let i = 0; i < lines.length; i++) {
    if (i) await page.keyboard.press("Shift+Enter").catch(() => {});
    if (lines[i]) await page.keyboard.insertText(lines[i]).catch(() => {});
  }
  await __csWait(400);
}
if ((await __csTyped()) !== __csWant) {
  await __csClear();
  await __csOp("unstamp");
  return { error: "not sent", cause: "text not typed", typed: true };
}
const __csBtn = await __csOp("stamp", { what: "send" });
let __csClicked = false;
if (__csBtn && __csBtn.found) __csClicked = await page.click("loc=css:[data-pac-cs-send]", { timeout: 3000 }).then(() => true).catch(() => false);
if (!__csClicked) await page.press("loc=css:[data-pac-cs-composer]", "Enter").catch(() => {});
let __csConv = ARGS.mode === "send" ? ARGS.cse : "";
let __csFound = null;
const __csBefore = Array.isArray(__csCheck.before) ? __csCheck.before : [];
for (let i = 0; i < 25 && !__csConv; i++) {
  await __csWait(1000);
  // The new session's address names it as cse_<id> or, on claude.ai/code, as session_<id> (the same id).
  const m = String(await Promise.resolve().then(() => page.url()).catch(() => "")).match(/\/(?:code|task|cowork)\/(?:cse|session)_([A-Za-z0-9]+)/);
  const __csNew = m ? "cse_" + m[1] : "";
  if (m && !__csBefore.includes(__csNew) && (ARGS.kind === "task" || /\/code\//.test(m[0]))) __csConv = __csNew;
  else if (ARGS.kind === "task" && i % 3 === 2) {
    const r = await __csOp("newTask", { since: __csStarted, before: __csBefore });
    if (r && r.error === "auth") return { error: "auth", typed: true };
    if (r && r.conv) { __csConv = r.conv; __csFound = r.id ? r : null; }
  }
}
if (!__csConv) {
  await __csTidy();
  return { sent: false, cause: "no new session", typed: true, model: __csModel };
}
for (let i = 0; i < 20 && !__csFound; i++) {
  await __csWait(1000);
  const r = await __csOp("find", { cse: __csConv, since: __csStarted, loose: ARGS.kind === "task" });
  if (r && r.error === "auth") return { error: "auth", typed: true };
  if (r && r.id) __csFound = r;
}
await __csTidy();
if (!__csFound) return { sent: false, conv: __csConv, cause: "not read back", typed: true, model: __csModel };
return { sent: true, typed: true, conv: __csConv, id: __csFound.id, at: __csFound.at, model: __csModel, repo: __csRepo, branch: __csBranch };
`

// claudeSessionsResolveJS answers the session's permission card (ARGS.requestId with the fields read before) with
// ARGS.decision on the session's page: refused without clicking when the card the events show is no longer that one
// (TOCTOU), then settled once the events show the answer.
const claudeSessionsResolveJS = `
// claude-sessions:resolve
if (/\/login\b/.test(String(await page.url()))) return { error: "auth" };
const __csAt = String(await Promise.resolve().then(() => page.url()).catch(() => "")).split(/[?#]/)[0];
if (__csAt !== ARGS.url) {
  await page.goto(ARGS.url);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
}
if (/\/login\b/.test(String(await page.url()))) return { error: "auth" };
const __csSame = (c) => !!c && c.requestId === ARGS.requestId && c.kind === ARGS.kind && c.command === ARGS.command &&
  c.title === ARGS.title && c.prompt === ARGS.prompt;
const __csLive = await __csOp("pending");
if (!__csLive || __csLive.error) return { error: (__csLive && __csLive.error) || "not sent", cause: __csLive && __csLive.cause };
if (!__csLive.card) return { error: "no pending action" };
if (!__csSame(__csLive.card)) return { error: "fingerprint mismatch", card: __csLive.card };
let __csBtn = null;
for (let i = 0; i < 12 && !(__csBtn && __csBtn.found); i++) {
  __csBtn = await __csOp("stamp", { what: "action" });
  if (!(__csBtn && __csBtn.found)) await __csWait(800);
}
if (!(__csBtn && __csBtn.found)) return { error: "not sent", cause: "no permission prompt on the page", card: __csLive.card };
const __csAgain = await __csOp("pending");
if (!__csAgain || __csAgain.error) return { error: (__csAgain && __csAgain.error) || "not sent", cause: __csAgain && __csAgain.cause, card: __csLive.card };
if (!__csAgain.card) { await __csOp("unstamp"); return { error: "no pending action" }; }
if (!__csSame(__csAgain.card)) { await __csOp("unstamp"); return { error: "fingerprint mismatch", card: __csAgain.card }; }
let __csClicked = await page.click("loc=css:[data-pac-cs-action]", { timeout: 3000 }).then(() => true).catch(() => false);
if (!__csClicked) __csClicked = !!(await __csOp("clickAction")).clicked;
if (!__csClicked) { await __csOp("unstamp"); return { error: "not sent", cause: "the button took no click", card: __csLive.card }; }
let __csSettled = false;
for (let i = 0; i < 16 && !__csSettled; i++) {
  await __csWait(500);
  const s = await __csOp("settled");
  __csSettled = !!(s && s.settled);
}
await __csOp("unstamp");
return { resolved: true, settled: __csSettled, label: __csBtn.label || "", card: __csLive.card };
`

func (claudeSessionsSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	return claudeVerify(ctx, a, credential)
}

func (claudeSessionsSite) readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	return claudeReadQuota(ctx, a, credential)
}

// claudeSessionItem is a session of the list as the list script answers it.
type claudeSessionItem struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Status      string   `json:"status"`
	Bucket      string   `json:"bucket"`
	Worker      string   `json:"worker"`
	Env         string   `json:"env"`
	Tags        []string `json:"tags"`
	Unread      *bool    `json:"unread"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
	LastEventAt string   `json:"last_event_at"`
	Model       string   `json:"model"`
	Repo        string   `json:"repo"`
}

func (c claudeSessionsSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	script := claudeScript(a.site.AppURL, map[string]any{"work": c.work}, claudeSessionsJS+`
    // claude-sessions:list
    return { sessions: (await __csList(ARGS.work, false)).map(__csItem) };
`)
	var r struct {
		Error    string              `json:"error"`
		Sessions []claudeSessionItem `json:"sessions"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return nil, err
	}
	return c.sessionsOf(r.Sessions), nil
}

// sessionsOf are the entry's sessions of a list, in its order: each a task, active since the service's own last
// event (else its last update), with the service's own unread mark.
func (c claudeSessionsSite) sessionsOf(items []claudeSessionItem) []provider.RemoteSession {
	out := make([]provider.RemoteSession, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		cse, _, ok := claudeSessionIDs(it.ID)
		if !ok || cse != strings.TrimSpace(it.ID) || seen[cse] || !c.belongs(it.Tags, it.Env) {
			continue
		}
		seen[cse] = true
		last := parseTimeMs(it.LastEventAt)
		if last <= 0 {
			last = parseTimeMs(it.UpdatedAt)
		}
		ref := map[string]string{"url": c.sessionURL(cse)}
		if st := claudeSessFirst(it.Bucket, it.Worker, it.Status); st != "" {
			ref["status"] = st
		}
		if m := strings.TrimSpace(it.Model); m != "" {
			ref["model"] = m
		}
		if repo := strings.TrimSpace(it.Repo); repo != "" {
			ref["repo"] = repo
		}
		s := provider.RemoteSession{
			ExternalID:     cse,
			Title:          cmpTitle(it.Title, c.label()),
			Kind:           protocol.KindTask,
			LastActivityMs: last,
			CanSend:        it.Status != "archived",
			Ref:            ref,
		}
		if it.Unread != nil {
			s.UnreadKnown = true
			if *it.Unread {
				s.Unread = 1
			}
		}
		out = append(out, s)
		if len(out) >= claudeSessionsMax {
			break
		}
	}
	return out
}

func claudeSessFirst(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func (c claudeSessionsSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	cse, sid, ok := claudeSessionIDs(session.ExternalID)
	if !ok {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	script := claudeScript(a.site.AppURL, map[string]any{"cse": cse, "sid": sid, "work": c.work, "limit": clampLimit(opts.Limit, 50)}, claudeSessionsJS+`
    // claude-sessions:messages
    await __csSessOf(ARGS.cse, ARGS.work);
    return { messages: __fit(__csMessages(await __csEvents(ARGS.sid)).slice(-ARGS.limit), 40000) };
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

// clearUnread marks a session read as claude.ai does when the owner opens it: one POST
// /v1/code/sessions/session_<X>/mark_read from the signed-in page. Nothing is sent and the session is untouched.
func (c claudeSessionsSite) clearUnread(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) error {
	_, sid, ok := claudeSessionIDs(session.ExternalID)
	if !ok {
		return nil
	}
	script := claudeScript(a.site.AppURL, map[string]any{"sid": sid}, `
    // claude-sessions:mark-read
    await __ccr("/v1/code/sessions/" + encodeURIComponent(ARGS.sid) + "/mark_read", { method: "POST", body: "{}" });
    return {};
`)
	var r struct {
		Error string `json:"error"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return err
	}
	return dotsError(r.Error)
}

// listModels is claude.ai's model catalog (model_selector/chat, the names Claude Code's and the New task menus show
// too); Current is the model claude.ai has selected for its chats.
func (c claudeSessionsSite) listModels(ctx context.Context, a *Adapter, credential string) (provider.ModelCatalog, error) {
	script := claudeScript(a.site.AppURL, nil, `
    // claude-sessions:models
    const org = await __org();
    const j = await __get("/api/organizations/" + encodeURIComponent(org) + "/model_selector/chat");
    const state = j && Array.isArray(j.model_selector_state) ? j.model_selector_state : [];
    const models = [];
    for (const cfg of (j && Array.isArray(j.model_selector_config) ? j.model_selector_config : [])) {
      for (const m of (cfg && Array.isArray(cfg.models) ? cfg.models : [])) {
        if (m && typeof m.id === "string") models.push({ id: m.id, name: String(m.name || m.short_name || ""), description: String(m.description || "").slice(0, 200) });
      }
    }
    return { current: String((state[0] && state[0].model) || ""), models };
`)
	var r struct {
		Error   string `json:"error"`
		Current string `json:"current"`
		Models  []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"models"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.ModelCatalog{}, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return provider.ModelCatalog{}, err
	}
	var cat provider.ModelCatalog
	seen := map[string]bool{}
	cur := strings.TrimSpace(r.Current)
	for _, m := range r.Models {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		cat.Models = append(cat.Models, provider.ModelOption{ID: id, Name: clipModelLabel(cmpTitle(m.Name, id)),
			Description: strings.TrimSpace(m.Description), Current: id == cur})
	}
	if seen[cur] {
		cat.Current = cur
	}
	return cat, nil
}

// claudeSessModel is a model asked for: its id and the name the pickers show.
type claudeSessModel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// resolveModel is the catalog's model for what was asked (aistudioPick's rules: an id or a name, exactly, then the one
// model containing it); nil for none asked. A model none of them is, or more than one could be, is refused before
// anything runs in the page.
func (c claudeSessionsSite) resolveModel(ctx context.Context, a *Adapter, credential, model string) (*claudeSessModel, error) {
	want := strings.TrimSpace(model)
	if want == "" {
		return nil, nil
	}
	cat, err := c.listModels(ctx, a, credential)
	if err != nil {
		return nil, err
	}
	return claudeSessPickModel(want, cat.Models)
}

func claudeSessPickModel(want string, models []provider.ModelOption) (*claudeSessModel, error) {
	id, ok := aistudioPick(want, models)
	if ok {
		for _, m := range models {
			if m.ID == id && strings.TrimSpace(m.Name) != "" && !m.Disabled {
				return &claudeSessModel{ID: m.ID, Name: strings.TrimSpace(m.Name)}, nil
			}
		}
	}
	b, _ := json.Marshal(want)
	return nil, &provider.Error{Code: provider.CodeModelUnavailable, Cause: "no model " + string(b)}
}

// authorizedRepo refuses a repository the Claude GitHub App was not granted (canon is provider.CanonicalRepo's).
func (c claudeSessionsSite) authorizedRepo(ctx context.Context, a *Adapter, credential, canon string) error {
	script := claudeScript(a.site.AppURL, nil, `
    // claude-sessions:repos
    const org = await __org();
    const repos = [];
    for (let p = 1; p <= 5; p++) {
      const j = await __get("/api/organizations/" + encodeURIComponent(org) + "/code/repos?skip_status=true&page=" + p + "&per_page=100&include_link_optional=true");
      const list = j && Array.isArray(j.repos) ? j.repos : [];
      for (const x of list) {
        const r = (x && x.repo) || {};
        const u = String((x && x.source_url) || (r.owner && r.owner.login && r.name ? "https://github.com/" + r.owner.login + "/" + r.name : ""));
        if (u) repos.push(u);
      }
      if (list.length < 100) break;
    }
    return { repos };
`)
	var r struct {
		Error string   `json:"error"`
		Repos []string `json:"repos"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return err
	}
	if err := dotsReadError(r.Error); err != nil {
		return err
	}
	for _, u := range r.Repos {
		if provider.SameRepo(u, canon) {
			return nil
		}
	}
	return &provider.Error{Code: provider.CodeTaskMode, Cause: "repo not authorized"}
}

// claudeSessionsAnswer is a send or start script's answer.
type claudeSessionsAnswer struct {
	Error  string `json:"error"`
	Cause  string `json:"cause"`
	Typed  bool   `json:"typed"`
	Sent   bool   `json:"sent"`
	Conv   string `json:"conv"`
	ID     string `json:"id"`
	At     string `json:"at"`
	Model  string `json:"model"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
}

// refused says the answer is a refusal: nothing was typed, or what was typed was cleared ("not sent"), or the page
// signed out.
func (r claudeSessionsAnswer) refused() bool {
	return r.Error != "" && (!r.Typed || r.Error == "not sent" || r.Error == "auth")
}

// claudeSessionsError maps a send, start or resolve script's error: a busy page or the owner's draft is BrowserBusy,
// the pending-action refusals their codes, else claudeError's.
func claudeSessionsError(msg, cause string) error {
	switch msg {
	case "":
		return nil
	case "busy":
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true, Cause: cmpTitle(cause, "an answer is being written")}
	case "draft":
		return &provider.Error{Code: provider.CodeBrowserBusy, Cause: "the composer holds the owner's own draft"}
	case "no composer":
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true, Cause: "no composer"}
	case "no pending action":
		return &provider.Error{Code: provider.CodeNoPendingAction}
	case "fingerprint mismatch":
		return &provider.Error{Code: provider.CodeFingerprintMismatch}
	}
	return claudeError(msg, cause)
}

// sendScript is the send ("send", in session cse) or start ("start") script.
func (c claudeSessionsSite) sendScript(mode, cse, text string, model *claudeSessModel, repo, repoName, branch string) string {
	kind := "code"
	if c.work {
		kind = "chat"
		if mode == "start" {
			kind = "task"
		}
	}
	url := c.newURL()
	if mode == "send" {
		url = c.sessionURL(cse)
	}
	args := map[string]any{"mode": mode, "kind": kind, "work": c.work, "cse": cse, "url": url, "text": text,
		"repo": repo, "repoName": repoName, "branch": branch,
		"codeSel": claudeCodeComposerSel, "chatSel": claudeComposerSel, "sendSel": claudeSendSel}
	if model != nil {
		args["model"] = model
	} else {
		args["model"] = nil
	}
	b, _ := json.Marshal(args)
	return "const ARGS = " + string(b) + ";\n" + claudeSessionsOpJS() + claudeSessionsSendJS
}

func (c claudeSessionsSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	cse, _, ok := claudeSessionIDs(session.ExternalID)
	if !ok {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	model, err := c.resolveModel(ctx, a, credential, msg.Model)
	if err != nil {
		return provider.SendResult{}, err
	}
	var r claudeSessionsAnswer
	if err := a.runSend(ctx, credential, c.sendScript("send", cse, text, model, "", "", ""), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	if r.Error != "" {
		if r.refused() {
			return provider.SendResult{}, claudeSessionsError(r.Error, r.Cause)
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(claudeSessionsError(r.Error, r.Cause))}, nil
	}
	if !r.Sent || strings.TrimSpace(r.ID) == "" {
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeUpstreamError, Model: strings.TrimSpace(r.Model)}, nil
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: strings.TrimSpace(r.ID), Model: strings.TrimSpace(r.Model)}, nil
}

// claudeSessBranchRe is a branch name the picker can be searched for.
var claudeSessBranchRe = regexp.MustCompile(`^[^\s~^:?*\[\\]{1,200}$`)

// createSession starts a Claude Code session (claude.ai/code, in opts.Repo and opts.Branch when asked: a repository
// the Claude GitHub App was not granted, or one the page does not then show, refuses the start) or a Cowork task (New
// task), on opts.Model when asked, and answers it once its id is known (Claude Code: the page's address; Cowork: the
// one new task whose first message is this one) and the owner's message reads back from its events: never a made-up
// session.
func (c claudeSessionsSite) createSession(ctx context.Context, a *Adapter, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return provider.RemoteSession{}, provider.SendResult{}, errors.New("empty message")
	}
	repo, branch := strings.TrimSpace(opts.Repo), strings.TrimSpace(opts.Branch)
	if c.work && (repo != "" || branch != "") {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeTaskMode, Cause: "a Cowork task takes no repository"}
	}
	if branch != "" && !claudeSessBranchRe.MatchString(branch) {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeTaskMode, Cause: "branch not valid"}
	}
	var canon, repoPath, repoName string
	if repo != "" {
		var ok bool
		if canon, ok = provider.CanonicalRepo(repo); !ok {
			return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeTaskMode, Cause: "repo not valid"}
		}
		repoPath = strings.TrimPrefix(canon, "https://github.com/")
		_, repoName, _ = strings.Cut(repoPath, "/")
	}
	model, err := c.resolveModel(ctx, a, credential, opts.Model)
	if err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	if canon != "" {
		if err := c.authorizedRepo(ctx, a, credential, canon); err != nil {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
	}
	started := time.Now().UnixMilli()
	var r claudeSessionsAnswer
	if err := a.runSend(ctx, credential, c.sendScript("start", "", text, model, repoPath, repoName, branch), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	if r.Error != "" {
		if r.refused() {
			return provider.RemoteSession{}, provider.SendResult{}, claudeSessionsError(r.Error, r.Cause)
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: cmpTitle(r.Cause, r.Error)}
	}
	cse, _, ok := claudeSessionIDs(r.Conv)
	msgID := strings.TrimSpace(r.ID)
	if !r.Sent || !ok || cse != strings.TrimSpace(r.Conv) || msgID == "" {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: r.Cause}
	}
	usedModel := strings.TrimSpace(r.Model)
	ref := map[string]string{"url": c.sessionURL(cse)}
	if usedModel != "" {
		ref["model"] = usedModel
	}
	if canon != "" {
		ref["repo"] = canon
	} else if shown := strings.TrimSpace(r.Repo); shown != "" {
		ref["repo_shown"] = shown
	}
	if branch != "" {
		ref["branch"] = branch
	} else if b, ok := strings.CutPrefix(strings.TrimSpace(r.Branch), "Branch: "); ok && strings.TrimSpace(b) != "" {
		ref["branch"] = strings.TrimSpace(b)
	}
	at := cmpPositive(parseTimeMs(r.At), started)
	sess := provider.RemoteSession{ExternalID: cse, Title: chatgptStartTitle(opts.Title, text, c.label()), Kind: protocol.KindTask,
		LastActivityMs: started, CanSend: true, Ref: ref}
	res := provider.SendResult{Status: provider.Sent, ExternalID: msgID, Model: usedModel,
		Messages: []provider.RemoteMessage{{ExternalID: msgID, Role: protocol.RoleUser, Blocks: []protocol.Block{{Type: "text", Text: text}},
			CreateTimeMs: at, Position: at}}}
	return sess, res, nil
}

// --- Permission prompts (pending actions) ---------------------------------------------------------------------------
// Not verified live (no session of the account waited for a permission on 2026-12-12): the card is the session's
// events' can_use_tool request no control_response answered yet; the buttons are found on the session's page by their
// labels (Allow / Allow once / Approve / 允许 versus Deny / Reject / Don't allow / 拒绝).

// claudeSessionsCard is a permission card as the page script reads it from the events.
type claudeSessionsCard struct {
	RequestID string `json:"requestId"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Command   string `json:"command"`
	Prompt    string `json:"prompt"`
	At        string `json:"at"`
}

// ComputeClaudeSessionsFingerprint is a code session's permission card's fingerprint ("ccs1_" + 32 hex): sha256 of
// "v1\0<session>\0<kind>\0<command>\0<title>\0<prompt>" over the normalized fields (NormalizeGeminiCardText).
func ComputeClaudeSessionsFingerprint(sessionID, kind, command, title, prompt string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = provider.ActionKindConfirmAction
	}
	payload := "v1\x00" + strings.TrimSpace(sessionID) + "\x00" + k + "\x00" + NormalizeGeminiCardText(command) + "\x00" +
		NormalizeGeminiCardText(title) + "\x00" + NormalizeGeminiCardText(prompt)
	sum := sha256.Sum256([]byte(payload))
	return claudeSessFingerprintPrefix + hex.EncodeToString(sum[:16])
}

func (k *claudeSessionsCard) pending(cse string) *provider.PendingAction {
	if k == nil || strings.TrimSpace(k.RequestID) == "" {
		return nil
	}
	kind := strings.ToLower(strings.TrimSpace(k.Kind))
	if kind != provider.ActionKindRunCommand {
		kind = provider.ActionKindConfirmAction
	}
	title := strings.TrimSpace(k.Title)
	cmd := NormalizeGeminiCardText(k.Command)
	prompt := NormalizeGeminiCardText(k.Prompt)
	return &provider.PendingAction{
		SessionID:   cse,
		Kind:        kind,
		Title:       title,
		Command:     cmd,
		Prompt:      prompt,
		Summary:     GeminiCardSummary(title, kind, cmd, prompt),
		AllowLabel:  "Allow",
		DenyLabel:   "Deny",
		Fingerprint: ComputeClaudeSessionsFingerprint(cse, kind, cmd, title, prompt),
	}
}

// readCard is the session's live permission card (nil for none), read from its events.
func (c claudeSessionsSite) readCard(ctx context.Context, a *Adapter, credential, cse string) (*claudeSessionsCard, error) {
	script := claudeScript(a.site.AppURL, map[string]any{"cse": cse, "work": c.work}, claudeSessionsJS+`
    // claude-sessions:pending
    return { card: await __csReadPending(ARGS.cse, ARGS.work) };
`)
	var r struct {
		Error string              `json:"error"`
		Card  *claudeSessionsCard `json:"card"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return nil, err
	}
	if r.Card == nil || strings.TrimSpace(r.Card.RequestID) == "" {
		return nil, nil
	}
	return r.Card, nil
}

func (c claudeSessionsSite) readPendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) (*provider.PendingAction, error) {
	cse, _, ok := claudeSessionIDs(session.ExternalID)
	if !ok {
		return nil, &provider.Error{Code: provider.CodeNotFound}
	}
	card, err := c.readCard(ctx, a, credential, cse)
	if err != nil || card == nil {
		return nil, err
	}
	return card.pending(cse), nil
}

// resolvePendingAction answers the session's permission card when it is still the one expectedFingerprint names:
// read from the events first (a changed card refuses with its current fingerprint), then, on the session's page, the
// card is read again just before its button is clicked (the same request, the same fields) and the answer is settled
// once the events show it.
func (c claudeSessionsSite) resolvePendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, decision, expectedFingerprint string) (provider.ResolveActionResult, error) {
	cse, _, ok := claudeSessionIDs(session.ExternalID)
	if !ok {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	norm, option, valid := provider.ParseActionDecision(decision)
	if !valid || option != 0 {
		return provider.ResolveActionResult{}, errors.New("decision must be allow or deny")
	}
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	if expectedFingerprint == "" {
		return provider.ResolveActionResult{Decision: norm}, &provider.Error{Code: provider.CodeFingerprintMismatch}
	}
	raw, err := c.readCard(ctx, a, credential, cse)
	if err != nil {
		return provider.ResolveActionResult{}, err
	}
	if raw == nil {
		return provider.ResolveActionResult{Decision: norm, Fingerprint: expectedFingerprint}, &provider.Error{Code: provider.CodeNoPendingAction}
	}
	card := raw.pending(cse)
	if card.Fingerprint != expectedFingerprint {
		return provider.ResolveActionResult{Decision: norm, Fingerprint: expectedFingerprint, CurrentFingerprint: card.Fingerprint, Card: card},
			&provider.Error{Code: provider.CodeFingerprintMismatch}
	}
	args, _ := json.Marshal(map[string]any{"cse": cse, "work": c.work, "url": c.sessionURL(cse), "decision": norm,
		"requestId": raw.RequestID, "kind": raw.Kind, "command": raw.Command, "title": raw.Title, "prompt": raw.Prompt,
		"codeSel": claudeCodeComposerSel, "chatSel": claudeComposerSel, "sendSel": claudeSendSel})
	script := "const ARGS = " + string(args) + ";\n" + claudeSessionsOpJS() + claudeSessionsResolveJS
	var r struct {
		Error    string              `json:"error"`
		Cause    string              `json:"cause"`
		Resolved bool                `json:"resolved"`
		Settled  bool                `json:"settled"`
		Card     *claudeSessionsCard `json:"card"`
	}
	if err := a.runSend(ctx, credential, script, &r); err != nil {
		return provider.ResolveActionResult{Decision: norm, Fingerprint: expectedFingerprint, Card: card}, err
	}
	if r.Error != "" {
		// The card the page last read, when it answered one (a changed card's current fingerprint).
		res := provider.ResolveActionResult{Decision: norm, Fingerprint: expectedFingerprint, Card: card}
		if live := r.Card.pending(cse); live != nil {
			res.Card, res.CurrentFingerprint = live, live.Fingerprint
		}
		if r.Error == "no pending action" {
			res.Card, res.CurrentFingerprint = nil, ""
		}
		return res, claudeSessionsError(r.Error, r.Cause)
	}
	if !r.Resolved {
		return provider.ResolveActionResult{Decision: norm, Fingerprint: expectedFingerprint, Card: card}, &provider.Error{Code: provider.CodeNoPendingAction}
	}
	return provider.ResolveActionResult{Resolved: true, Decision: norm, Fingerprint: card.Fingerprint, Settled: r.Settled, Card: card}, nil
}
