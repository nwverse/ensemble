package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// codexSite drives ChatGPT's Codex mode on chatgpt.com (the header's mode button, aria-label 「切换模式，当前模式：Codex」,
// whose menu offers 「ChatGPT 创建、学习和探索」 and 「Codex 构建、调试和发布」): its cloud Codex tasks. It is the same
// signed-in ChatGPT as Dots and the ChatGPT entries and shares their tab (NewChatGPTGroup); its reads never move that
// tab, they speak the Codex app-server protocol from whatever chatgpt.com page it shows.
//
// What the page answers (observed 2026-12-12):
//   - The page's own data plane is a WebSocket to wss://codex-cloud-backend.chatgpt.com/ with the subprotocols
//     codex-app-server, codex-client.browser, openai-product-sku.codex and openai-bearer.<the session's access
//     token> (the token is read from /api/auth/session inside the page, used there and never returned). On it,
//     JSON-RPC without the "jsonrpc" field: a request {id, method, params} answers {id, result} or {id, error: {code,
//     message}}; a notification has a method and no id; a server request (an approval) has a method and an id. A
//     client first sends initialize {clientInfo, capabilities: {experimentalApi}} and then the initialized
//     notification. Each script here opens its own connection, answers no server request and closes it at the end.
//   - thread/list {limit, cursor, sortKey: "updated_at", archived: false, originators: ["codex_cloud",
//     "codex_work_cca"], sourceKinds: [], useStateDbOnly: true}: {data: [{id (a UUID), name, preview, status: {type:
//     "idle" | "active" | …}, originator, model, createdAt, updatedAt (seconds)}], nextCursor}.
//   - thread/read {threadId, includeTurns: false}: {thread, archived}.
//   - thread/items/list {threadId, cursor, limit, sortDirection: "asc"}: {data: [{turnId, item: {type, id, …},
//     startedAtMs, completedAtMs}], nextCursor}; the owner's turns are items of type userMessage (content: [{type:
//     "text", text}]), the agent's text agentMessage (text, phase); reasoning, commands, tool calls and file changes
//     are items of their own and are not read.
//   - thread/turns/list {threadId, limit: 1, itemsView: "notLoaded", sortDirection: "desc"}: the newest turn, status
//     "inProgress" while the agent works.
//   - model/list {includeHidden: false, cursor, limit}: {data: [{id: "gpt-6.2-sol", displayName: "GPT-6.2-Sol",
//     isDefault, hidden}]}.
//   - A task's page is https://chatgpt.com/local/<id>. Codex's home (https://chatgpt.com/ in Codex mode) asks 「我们要构建
//     什么？」 above a ProseMirror composer (aria-label 「随心输入」; a task's follow-up composer is 「提出后续变更要求」), a
//     location button (「位置」, 「默认环境」, kept as it is), a permission button (「更改权限」) and the model button, named
//     by the model's display name with a space for its hyphen and then the effort ("GPT-6.2 Sol 中"); the send button
//     is 「发送」 / Send. A new task's address becomes /local/<UUID> once the server named it.
//   - Approvals (item/commandExecution/requestApproval, item/fileChange/requestApproval) go only to a connection
//     subscribed to the thread, which a read's own connection is not: a pending approval is read from the task page's
//     card instead (not yet seen live on this account: the card's markup is matched loosely, by its buttons).
type codexSite struct{}

const (
	// codexSendTimeout bounds a Codex send or start.
	codexSendTimeout = 110 * time.Second
	// codexConfirmMs is how long, from the typing, a send or start waits for its address and its read-back, at most:
	// codexBudgetMs may cut it shorter.
	codexConfirmMs = 70000
	// codexBudgetMs is the time a send's or a start's flow keeps within from the script's start (codexSendFlowJS),
	// 10 s short of codexSendTimeout so that it always answers before the driver gives up on it.
	codexBudgetMs = int((codexSendTimeout - 10*time.Second) / time.Millisecond)
	// codexTypeReserveMs is the least time left for the text to be typed at all; codexPollReserveMs the least left
	// for one more read-back poll (it opens a Codex connection: up to 10 s, then 15 s a call); codexRestoreReserveMs
	// the least left to switch the header back to ChatGPT after a start; codexStuckMs how long after the click a text
	// still in the composer means it did not go.
	codexTypeReserveMs    = 45000
	codexPollReserveMs    = 25000
	codexRestoreReserveMs = 8000
	codexStuckMs          = 8000
	// codexSessionsMax is the most tasks a list returns.
	codexSessionsMax = 50
	// codexTitleRunes is the most runes of a task's preview it is titled with when it has no name.
	codexTitleRunes = 80
	// codexLabel is a task's title when Codex gives none.
	codexLabel = "Codex"
	// codexModelsMode is the key of Codex's model list in the login's model cache (chatgptListGate.keepModels).
	codexModelsMode = "codex"
	// codexCardFingerprintPrefix versions a Codex approval card's fingerprint (codexCardFingerprint).
	codexCardFingerprintPrefix = "ccx1_"
	// codexCardWaitMs bounds the wait for a task page's approval card; codexSettleWaitMs the wait for it to go once
	// clicked.
	codexCardWaitMs   = 8000
	codexSettleWaitMs = 5000
)

// What the entry offers besides the four reads and sends: starts, models, ChatGPT's quota and approval cards; never
// an unread state (Codex keeps none) nor a repository of its own choosing (siteRepoStarter).
var (
	_ siteImpl                 = codexSite{}
	_ siteSessionCreator       = codexSite{}
	_ siteModelLister          = codexSite{}
	_ siteQuotaReader          = codexSite{}
	_ sitePendingActionHandler = codexSite{}
)

// codexOriginators are the originators of Codex's cloud tasks, the threads this entry lists and reads.
var codexOriginators = []string{"codex_cloud", "codex_work_cca"}

func codexBelongs(originator string) bool {
	return slices.Contains(codexOriginators, strings.TrimSpace(originator))
}

func codexThreadURL(id string) string { return dotsOrigin + "/local/" + id }

// codexRPCJS defines, inside a chatgpt.com page (after dotsPrelude), the Codex app-server client:
//   - __cxOpen(s): a connection with the session s's token, initialized; {call(method, params), close()}. It throws
//     "http 502" when the socket does not open or drops, "codex timeout" when it or an answer takes too long, and an
//     answer's error as "auth", "no thread", "http 429" or "codex: <message>".
//   - __cxThreads(cx), __cxThread(cx, id), __cxLastTurn(cx, id): the task list, one task, its newest turn's status.
//   - __cxMessages(cx, id, keep): the task's owner messages and agent texts, oldest first, at most the newest keep, as
//     {id, role, text, at (ms)}.
const codexRPCJS = `
const __cxOriginators = ["codex_cloud", "codex_work_cca"];
const __cxNorm = t => String(t || "").replace(/\s+/g, " ").trim();
const __cxStatus = v => typeof v === "string" ? v : String((v && v.type) || "");
const __cxErr = (e) => {
  const msg = String((e && (e.message || e.code)) || "error");
  if (/unauthori[sz]ed|forbidden|\b40[13]\b/i.test(msg)) return "auth";
  if (/not ?found|no such|does not exist|unknown thread/i.test(msg)) return "no thread";
  if (/rate.?limit|too many requests|\b429\b/i.test(msg)) return "http 429";
  return "codex: " + msg.slice(0, 120);
};
const __cxOpen = async (s) => {
  const ws = new WebSocket("wss://codex-cloud-backend.chatgpt.com/", ["codex-app-server", "codex-client.browser", "openai-product-sku.codex", "openai-bearer." + s.accessToken]);
  const pending = new Map();
  let seq = 0;
  let opened = false;
  let dead = "";
  const fail = (why) => {
    if (dead) return;
    dead = why;
    for (const p of pending.values()) { clearTimeout(p.timer); p.reject(new Error(why)); }
    pending.clear();
  };
  const close = () => { fail("http 502"); try { ws.close(); } catch (e) {} };
  ws.onmessage = (ev) => {
    let m = null;
    try { m = JSON.parse(typeof ev.data === "string" ? ev.data : ""); } catch (e) { return; }
    // A notification (a method, no id) or the server's own request (a method and an id, such as an approval) is no
    // answer: nothing here ever answers one.
    if (!m || typeof m !== "object" || m.method !== undefined || m.id === undefined || m.id === null) return;
    const p = pending.get(String(m.id));
    if (!p) return;
    pending.delete(String(m.id));
    clearTimeout(p.timer);
    if (m.error) p.reject(new Error(__cxErr(m.error)));
    else p.resolve(m.result === undefined ? null : m.result);
  };
  await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error("codex timeout")), 10000);
    ws.onopen = () => { clearTimeout(timer); opened = true; resolve(); };
    ws.onerror = () => { if (!opened) { clearTimeout(timer); reject(new Error("http 502")); } };
    ws.onclose = () => {
      if (!opened) { clearTimeout(timer); reject(new Error("http 502")); }
      fail("http 502");
    };
  }).catch((e) => { close(); throw e; });
  const call = (method, params) => new Promise((resolve, reject) => {
    if (dead) { reject(new Error(dead)); return; }
    seq += 1;
    const id = "pac-" + seq;
    const timer = setTimeout(() => { pending.delete(id); reject(new Error("codex timeout")); }, 15000);
    pending.set(id, { resolve, reject, timer });
    try {
      ws.send(JSON.stringify({ id, method, params }));
    } catch (e) {
      pending.delete(id);
      clearTimeout(timer);
      reject(new Error("http 502"));
    }
  });
  try {
    await call("initialize", { clientInfo: { name: "ensemble", title: "Ensemble", version: "1" }, capabilities: { experimentalApi: true } });
    ws.send(JSON.stringify({ method: "initialized", params: {} }));
  } catch (e) {
    close();
    throw e;
  }
  return { call, close };
};
const __cxThreads = async (cx) => {
  const r = await cx.call("thread/list", { limit: 50, cursor: null, sortKey: "updated_at", modelProviders: null, archived: false,
    originators: __cxOriginators, sourceKinds: [], useStateDbOnly: true });
  return ((r && r.data) || []).filter(t => t && t.id).map(t => ({ id: String(t.id), name: String(t.name || ""),
    preview: String(t.preview || "").slice(0, 300), status: __cxStatus(t.status), originator: String(t.originator || ""),
    model: String(t.model || ""), updatedAt: Number(t.updatedAt) || 0 }));
};
const __cxThread = async (cx, id) => {
  const r = await cx.call("thread/read", { threadId: id, includeTurns: false });
  const t = r && r.thread;
  if (!t || !t.id) throw new Error("no thread");
  return { id: String(t.id), originator: String(t.originator || ""), status: __cxStatus(t.status), model: String(t.model || ""), archived: !!(r && r.archived) };
};
const __cxLastTurn = async (cx, id) => {
  const r = await cx.call("thread/turns/list", { threadId: id, cursor: null, limit: 1, itemsView: "notLoaded", sortDirection: "desc" });
  const t = r && Array.isArray(r.data) ? r.data[0] : null;
  return t ? __cxStatus(t.status) : "";
};
const __cxItemText = (it) => {
  if (it.type === "userMessage") {
    return (Array.isArray(it.content) ? it.content : []).filter(c => c && c.type === "text" && typeof c.text === "string").map(c => c.text).join("\n");
  }
  return typeof it.text === "string" ? it.text : "";
};
const __cxMessages = async (cx, id, keep) => {
  const out = [];
  let cursor = null;
  for (let pg = 0; pg < 20; pg++) {
    const r = await cx.call("thread/items/list", { threadId: id, cursor, limit: 500, sortDirection: "asc" });
    for (const x of ((r && r.data) || [])) {
      const it = x && x.item;
      if (!it || !it.id || (it.type !== "userMessage" && it.type !== "agentMessage")) continue;
      const text = __cxItemText(it);
      if (!text.trim()) continue;
      out.push({ id: String(it.id), role: it.type === "userMessage" ? "user" : "assistant", text, at: Number(x.startedAtMs || x.completedAtMs) || 0 });
      if (out.length > keep) out.shift();
    }
    cursor = (r && r.nextCursor) || null;
    if (!cursor) break;
  }
  return out;
};
`

// codexDOMJS defines, inside a chatgpt.com page, __cxVis(e) (e is shown), __cxN(t) (t lower case, letters, digits and
// CJK only: "GPT-6.2 Sol" and "GPT-6.2-Sol" are both gpt62sol), __cxBest(names, t) (the longest of names t starts
// with, "" for none) and __cxText1(e) (e's text on one line).
const codexDOMJS = `
const __cxVis = (e) => {
  if (!e || !(e.offsetWidth || e.offsetHeight || (e.getClientRects && e.getClientRects().length))) return false;
  if (typeof getComputedStyle === "function") {
    for (let p = e; p && p.nodeType === 1; p = p.parentElement) {
      const cs = getComputedStyle(p);
      if (cs && (cs.display === "none" || cs.visibility === "hidden")) return false;
    }
  }
  return true;
};
const __cxN = t => String(t || "").toLowerCase().replace(/[^a-z0-9\u4e00-\u9fff]/g, "");
const __cxBest = (names, t) => {
  const n = __cxN(t);
  let hit = "";
  let len = 0;
  for (const name of (names || [])) {
    const k = __cxN(name);
    if (k && k.length > len && n.startsWith(k)) { hit = name; len = k.length; }
  }
  return hit;
};
const __cxText1 = e => String((e && (e.innerText || e.textContent)) || "").replace(/\s+/g, " ").trim();
`

// codexCardJS defines, inside a task page (after codexDOMJS), __cxCard(sid): the newest approval card shown, as {card:
// {sessionId, kind, title, command, prompt, allowLabel, denyLabel, fingerprint}, allow, deny} (the two buttons), or
// null. The card is the smallest box (inside the page's main, outside the composer) around an approve button (批准 /
// 允许 / 运行 / Approve / Allow / Run, never an "always" one) that also holds a deny button (拒绝 / 不允许 / Deny /
// Decline / Reject); buttons in dialogs, banners, headers, footers and side panels, or saying "all" / 全部 (a consent
// banner's), are never a card's: Accept / Yes / No are not matched at all. Its command is its pre (or code) text.
// __cxFingerprint is codexCardFingerprint, bit for bit.
const codexCardJS = `
const __cxCardNorm = (raw) => String(raw || "").replace(/\r\n?/g, "\n").split("\n").map(l => l.replace(/[ \t]+$/, "")).join("\n").trim();
const __cxFingerprint = async (sid, kind, command, title, prompt) => {
  try {
    const payload = ["v1", String(sid || "").trim(), String(kind || "").trim().toLowerCase(), __cxCardNorm(command), __cxCardNorm(title), __cxCardNorm(prompt)].join("\u0000");
    const d = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(payload));
    return "ccx1_" + Array.from(new Uint8Array(d)).map(b => b.toString(16).padStart(2, "0")).join("").slice(0, 32);
  } catch (e) {
    return "";
  }
};
const __cxLabel = b => String((b && (b.innerText || b.getAttribute("aria-label"))) || "").replace(/\s+/g, " ").trim();
const __cxAllowRe = /^(?:批准|允许|同意|运行|执行|approve|allow|run)(?![a-z])/i;
const __cxDenyRe = /^(?:拒绝|不允许|不批准|deny|decline|reject|don['’]t allow|do not allow)(?![a-z])/i;
const __cxAlwaysRe = /always|始终|总是|一律/i;
// A site-wide prompt (a consent banner's "Allow all" / "Reject all", a feedback question) is never a task's card: its
// buttons say "all" / 全部, or it sits in a dialog, a banner, a header, a footer or a side panel.
const __cxWideRe = /\ball\b|全部|所有/i;
const __cxOutside = '[role="dialog"], [role="alertdialog"], [aria-modal="true"], [role="banner"], [role="contentinfo"], header, footer, nav, aside';
const __cxFindCard = () => {
  const usable = b => __cxVis(b) && !b.disabled && b.getAttribute("aria-disabled") !== "true" && !b.closest(__cxOutside) && !__cxWideRe.test(__cxLabel(b));
  const root = document.querySelector("main") || document.body;
  const btns = Array.from(root.querySelectorAll('button, [role="button"]')).filter(usable);
  let best = null;
  for (const allow of btns) {
    const al = __cxLabel(allow);
    if (!__cxAllowRe.test(al) || __cxAlwaysRe.test(al)) continue;
    for (let box = allow.parentElement, i = 0; box && box !== root && box !== document.body && i < 8; box = box.parentElement, i++) {
      if (box.querySelector('[contenteditable="true"], textarea')) break;
      const deny = Array.from(box.querySelectorAll('button, [role="button"]')).find(b => b !== allow && usable(b) && __cxDenyRe.test(__cxLabel(b)));
      if (deny) { best = { box, allow, deny }; break; }
    }
  }
  return best;
};
const __cxCard = async (sid) => {
  const f = __cxFindCard();
  if (!f) return null;
  const pres = Array.from(f.box.querySelectorAll("pre"));
  const codes = pres.length ? pres : Array.from(f.box.querySelectorAll("code"));
  const command = __cxCardNorm(codes.map(e => String(e.innerText || e.textContent || "")).join("\n"));
  const skip = new Set(Array.from(f.box.querySelectorAll('button, [role="button"]')).map(__cxLabel).filter(Boolean));
  const cmdLines = new Set(command.split("\n").map(l => l.trim()).filter(Boolean));
  const lines = String(f.box.innerText || "").split("\n").map(l => l.replace(/\s+/g, " ").trim()).filter(l => l && !skip.has(l) && !cmdLines.has(l));
  const head = f.box.querySelector('h1, h2, h3, h4, h5, h6, [role="heading"]');
  const title = __cxCardNorm(head ? __cxText1(head) : (lines[0] || "")).slice(0, 200);
  const prompt = __cxCardNorm(lines.filter(l => l !== title).join("\n")).slice(0, 2000);
  const kind = command ? "run_command" : "confirm_action";
  const sidN = String(sid || "").trim();
  const fingerprint = await __cxFingerprint(sidN, kind, command, title, prompt);
  return { card: { sessionId: sidN, kind, title, command, prompt, allowLabel: __cxLabel(f.allow), denyLabel: __cxLabel(f.deny), fingerprint }, allow: f.allow, deny: f.deny };
};
`

// codexNodeJS defines, in a send's or an approval's script (not the page): __cxSleep, __cxURL (the tab's address),
// __cxNormText, and __cxRPC(what, args), one call through the page's own Codex connection: "ids" (the task list's
// ids), "pre" (a follow-up's checks: the task is this entry's and not archived, its newest turn, its owner messages'
// ids), "live" (whether its turn is still running) and "find" (the owner message with text sent at or after since
// and not among users). An answer is {error} when the page failed ("evaluate" when the page itself did not answer).
// The placeholders are filled by codexInject.
const codexNodeJS = `
const __cxSleep = ms => new Promise(r => setTimeout(r, ms));
const __cxURL = () => Promise.resolve().then(() => page.url()).then(u => String(u || "")).catch(() => "");
const __cxNormText = t => String(t || "").replace(/\s+/g, " ").trim();
const __cxRPC = (what, args) => page.evaluate(async (A) => {
/*@SESSION@*/
/*@RPC@*/
  try {
    const s = await __session();
    const cx = await __cxOpen(s);
    try {
      if (A.what === "ids") return { ids: (await __cxThreads(cx)).map(t => t.id) };
      const t = await __cxThread(cx, A.thread);
      if (A.what === "find") {
        const had = new Set(A.users || []);
        const msgs = await __cxMessages(cx, A.thread, 2000);
        const hit = msgs.filter(m => m.role === "user" && !had.has(m.id) && __cxNorm(m.text) === __cxNorm(A.text) && (!m.at || m.at >= A.since - 60000)).pop();
        return { exists: true, originator: t.originator, model: t.model, id: hit ? hit.id : "" };
      }
      if (!__cxOriginators.includes(t.originator)) return { error: "no thread", cause: "not a codex task" };
      if (A.what === "live") {
        const turn = await __cxLastTurn(cx, A.thread);
        return { live: turn === "inProgress" || t.status === "active", turn, status: t.status };
      }
      if (A.what === "pre") {
        if (t.archived) return { error: "no thread", cause: "archived" };
        const turn = await __cxLastTurn(cx, A.thread);
        const msgs = await __cxMessages(cx, A.thread, 2000);
        return { turn, status: t.status, users: msgs.filter(m => m.role === "user").map(m => m.id) };
      }
      return { error: "codex: bad call" };
    } finally {
      cx.close();
    }
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, Object.assign({}, args || {}, { what })).then(r => r || { error: "evaluate" }).catch(() => ({ error: "evaluate" }));
`

// codexModeJS defines, in a script, the header's mode button: __cxModeState() and __cxSwitchMode() (codexPageJS). The
// ChatGPT entries use it too, to leave Codex mode (chatgpt.go).
//
// codexPageJS defines, in a send's script, what it does on the page:
//   - __cxSwitchMode(codex, waits): "" once the header's mode button says Codex (codex true) or ChatGPT (false),
//     switching it through its menu when it says the other, else why not ("no switch", "no codex item", "no chatgpt
//     item", "did not take"); __cxEnsureCodex() is __cxSwitchMode(true, 10) and sets __cxSwitched when it clicked.
//   - __cxComposerSel(), __cxComposerText(sel): the composer's selector (one shown element), and its text.
//   - __cxStopShown(): a stop button shows (an answer is being written).
//   - __cxSendSel(): the send button's selector, "" when none is enabled.
//   - __cxModelState(names, stamp): the model button and the name of names it shows ({found, label, text}).
//   - __cxPickModel(want, names): selects want in the model button's menu and reads the button again: {label}, or
//     {error: "model unavailable", cause} when it is not there or the button then shows another.
const codexModeJS = `
const __cxModeState = () => page.evaluate(() => {
/*@DOM@*/
  for (const old of Array.from(document.querySelectorAll("[data-pac-cx-mode]"))) old.removeAttribute("data-pac-cx-mode");
  for (const b of Array.from(document.querySelectorAll('button, [role="button"]'))) {
    const m = /(?:当前模式|current mode)\s*[:：]?\s*(.*)$/i.exec(String(b.getAttribute("aria-label") || ""));
    if (!m || !__cxVis(b)) continue;
    b.setAttribute("data-pac-cx-mode", "1");
    return { found: true, codex: /^codex(?![a-z])/i.test(String(m[1] || "").trim()) };
  }
  return { found: false, codex: false };
}).catch(() => ({ found: false, codex: false }));
// __cxSwitched is set once __cxEnsureCodex switched the header from ChatGPT to Codex: the send flow switches it back
// at its end (__cxSwitchMode(false)), so the ChatGPT entries sharing the tab find the page in the mode they left it.
let __cxSwitched = false;
const __cxSwitchMode = async (codex, waits) => {
  let st = await __cxModeState();
  for (let i = 0; i < waits && !st.found; i++) {
    await __cxSleep(500);
    st = await __cxModeState();
  }
  if (!st.found) return "no switch";
  if (st.codex === codex) return "";
  await page.click("loc=css:[data-pac-cx-mode]", { timeout: 3000 }).catch(() => {});
  await __cxSleep(600);
  const item = await page.evaluate((codex) => {
/*@DOM@*/
    for (const old of Array.from(document.querySelectorAll("[data-pac-cx-item]"))) old.removeAttribute("data-pac-cx-item");
    const re = codex ? /^codex(?![a-z])/i : /^chatgpt(?![a-z])/i;
    const rows = Array.from(document.querySelectorAll('[role="menu"] [role="menuitem"], [role="menu"] [role="menuitemradio"]')).filter(__cxVis);
    const row = rows.find(r => re.test(__cxText1(r) || String(r.getAttribute("aria-label") || "")));
    if (!row) return false;
    row.setAttribute("data-pac-cx-item", "1");
    return true;
  }, codex).catch(() => false);
  if (!item) {
    await page.keyboard.press("Escape").catch(() => {});
    return codex ? "no codex item" : "no chatgpt item";
  }
  // Once Codex is clicked the mode is ours to put back, even when it does not show at once (switching back to a mode
  // the page already shows is a no-op).
  if (codex) __cxSwitched = true;
  await page.click("loc=css:[data-pac-cx-item]", { timeout: 3000 }).catch(() => {});
  for (let i = 0; i < 10; i++) {
    await __cxSleep(500);
    st = await __cxModeState();
    if (st.found && st.codex === codex) return "";
  }
  return "did not take";
};
`

const codexPageJS = codexModeJS + `
const __cxEnsureCodex = () => __cxSwitchMode(true, 10);
const __cxComposerSel = () => page.evaluate(() => {
/*@DOM@*/
  for (const sel of ['[contenteditable="true"][aria-label="提出后续变更要求"]', '[contenteditable="true"][aria-label="随心输入"]',
    'form [contenteditable="true"][role="textbox"]', 'form div.ProseMirror[contenteditable="true"]',
    'div.ProseMirror[contenteditable="true"]', '[contenteditable="true"][role="textbox"]']) {
    if (Array.from(document.querySelectorAll(sel)).filter(__cxVis).length === 1) return sel;
  }
  return "";
}).catch(() => "");
const __cxComposerText = (sel) => page.evaluate((sel) => {
/*@DOM@*/
  const e = Array.from(document.querySelectorAll(sel)).filter(__cxVis)[0];
  return e ? String(e.innerText || e.textContent || "") : "";
}, sel).catch(() => "");
const __cxStopShown = () => page.evaluate(() => {
/*@DOM@*/
  return Array.from(document.querySelectorAll("button")).some(b => __cxVis(b) &&
    (b.getAttribute("data-testid") === "stop-button" || /^(?:停止|stop)(?![a-z])/i.test(String(b.getAttribute("aria-label") || ""))));
}).catch(() => false);
const __cxSendSel = () => page.evaluate(() => {
/*@DOM@*/
  for (const sel of ['button[aria-label="发送"]', 'button[aria-label="Send" i]', 'button[data-testid="send-button"]', '#composer-submit-button']) {
    const all = Array.from(document.querySelectorAll(sel)).filter(b => __cxVis(b) && !b.disabled && b.getAttribute("aria-disabled") !== "true");
    if (all.length === 1) return sel;
  }
  return "";
}).catch(() => "");
const __cxModelState = (names, stamp) => page.evaluate((A) => {
/*@DOM@*/
  for (const old of Array.from(document.querySelectorAll("[data-pac-cx-model]"))) old.removeAttribute("data-pac-cx-model");
  const btns = Array.from(document.querySelectorAll("button")).filter(b => __cxVis(b) && !b.closest('[role="menu"], nav, aside'));
  const ranked = btns.filter(b => b.getAttribute("aria-haspopup")).concat(btns.filter(b => !b.getAttribute("aria-haspopup")));
  let hit = null;
  let label = "";
  for (const b of ranked) {
    label = __cxBest(A.names, b.getAttribute("aria-label")) || __cxBest(A.names, b.innerText);
    if (label) { hit = b; break; }
  }
  if (!hit) hit = ranked.find(b => /^(?:gpt|o\d|codex)/.test(__cxN(b.getAttribute("aria-label") || b.innerText))) || null;
  if (!hit) return { found: false, label: "", text: "" };
  if (A.stamp) hit.setAttribute("data-pac-cx-model", "1");
  return { found: true, label, text: __cxText1(hit).slice(0, 60) };
}, { names: names || [], stamp: !!stamp }).catch(() => ({ found: false, label: "", text: "" }));
const __cxPickModel = async (want, names) => {
  const st = await __cxModelState(names, true);
  if (!st.found) return { error: "model unavailable", cause: "no model button" };
  if (st.label === want) return { label: want };
  await page.click("loc=css:[data-pac-cx-model]", { timeout: 3000 }).catch(() => {});
  await __cxSleep(700);
  const row = await page.evaluate((A) => {
/*@DOM@*/
    for (const old of Array.from(document.querySelectorAll("[data-pac-cx-row]"))) old.removeAttribute("data-pac-cx-row");
    const rows = Array.from(document.querySelectorAll('[role="menu"] [role="menuitem"], [role="menu"] [role="menuitemradio"], [role="listbox"] [role="option"]')).filter(__cxVis);
    const hit = rows.find(r => __cxBest(A.names, r.getAttribute("aria-label")) === A.want || __cxBest(A.names, r.innerText) === A.want);
    if (!hit) return { found: false, rows: rows.length };
    if (hit.disabled || hit.getAttribute("aria-disabled") === "true") return { found: false, disabled: true };
    hit.setAttribute("data-pac-cx-row", "1");
    return { found: true };
  }, { want, names: names || [] }).catch(() => ({ found: false }));
  if (!row.found) {
    await page.keyboard.press("Escape").catch(() => {});
    return { error: "model unavailable", cause: row.disabled ? "model disabled" : "no row" };
  }
  await page.click("loc=css:[data-pac-cx-row]", { timeout: 3000 }).catch(() => {});
  await __cxSleep(700);
  const open = await page.evaluate(() => {
/*@DOM@*/
    return Array.from(document.querySelectorAll('[role="menu"], [role="listbox"]')).some(m => __cxVis(m));
  }).catch(() => false);
  if (open) {
    await page.keyboard.press("Escape").catch(() => {});
    await __cxSleep(300);
  }
  const after = await __cxModelState(names, false);
  if (after.label !== want) return { error: "model unavailable", cause: "picker shows " + (after.label || after.text || "nothing") };
  return { label: want };
};
`

// codexSendFlowJS is a follow-up (ARGS0.thread set) or a new task (ARGS0.thread ""): every check comes before the text
// is typed, and every {error} it answers means nothing was sent (a text typed and then not read back from the composer
// is cleared again). Once the send button is clicked it answers only {sent: true, thread, id} (the owner's message
// read back through the Codex connection, or, for a new task, at least the task the page made for it) or {sent:
// false, cause}; a text still in the composer then (the click and Enter did not send it) is cleared, never left for
// the next send to refuse as a draft. A new task's identity is its address (/local/<UUID>), never one of the tasks
// listed before.
//
// Time: the whole flow keeps within ARGS0.budgetMs of the script's start (__cxT0, short of the driver's own timeout),
// so it always answers, with the new task's address when it has one: nothing is typed unless ARGS0.typeReserveMs are
// left, and no read-back poll (one Codex connection, which may take a while) starts with less than ARGS0.pollReserveMs
// left. A start that switched the header to Codex switches it back to ChatGPT at the end, best effort, when time is
// left (the ChatGPT entries share the tab and expect their own mode).
const codexSendFlowJS = `
/* codex:send */
const __cxEnd = __cxT0 + ARGS0.budgetMs;
const __cxLeft = () => __cxEnd - Date.now();
const __cxFlow = async () => {
const isNew = !ARGS0.thread;
let users = [];
let before = [];
if (isNew) {
  const ids = await __cxRPC("ids", {});
  if (ids.error) return { error: ids.error === "evaluate" ? "not sent" : ids.error, cause: ids.cause || "thread list" };
  before = ids.ids || [];
} else {
  const pre = await __cxRPC("pre", { thread: ARGS0.thread });
  if (pre.error) return { error: pre.error === "evaluate" ? "not sent" : pre.error, cause: pre.cause || "thread check" };
  if (pre.turn === "inProgress") return { error: "busy", cause: "turn in progress" };
  users = pre.users || [];
}
const target = isNew ? ARGS0.home : ARGS0.url;
if ((await __cxURL()).replace(/[?#].*$/, "") !== target) {
  await page.goto(target);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
  await __cxSleep(2000);
}
if (/\/auth\/login|\/log-?in(?:[/?#]|$)/.test(await __cxURL())) return { error: "auth" };
if (isNew) {
  const why = await __cxEnsureCodex();
  if (why) return { error: "mode", cause: why };
}
let sel = "";
for (let i = 0; i < 20 && !sel; i++) {
  sel = await __cxComposerSel();
  if (!sel) await __cxSleep(750);
}
if (!sel) return { error: "not sent", cause: "no composer" };
if (await __cxStopShown()) return { error: "busy", cause: "stop button" };
if (__cxNormText(await __cxComposerText(sel))) return { error: "draft" };
let model = "";
if (ARGS0.model) {
  const picked = await __cxPickModel(ARGS0.model, ARGS0.names || []);
  if (picked.error) return picked;
  model = picked.label;
} else {
  model = (await __cxModelState(ARGS0.names || [], false)).label || "";
}
if (__cxNormText(await __cxComposerText(sel))) return { error: "draft" };
if (__cxLeft() < ARGS0.typeReserveMs) return { error: "not sent", cause: "out of time before typing" };
const startedAt = Date.now();
const filled = await page.fill("loc=css:" + sel, ARGS0.text).then(() => true).catch(() => false);
await __cxSleep(400);
if (!filled || __cxNormText(await __cxComposerText(sel)) !== __cxNormText(ARGS0.text)) {
  await page.fill("loc=css:" + sel, "").catch(() => {});
  return { error: "not sent", cause: "text not typed" };
}
const sendSel = await __cxSendSel();
const clicked = sendSel ? await page.click("loc=css:" + sendSel, { timeout: 3000 }).then(() => true).catch(() => false) : false;
if (!clicked) await page.press("loc=css:" + sel, "Enter").catch(() => {});
// From here on the message may have gone: nothing below answers an error (a refusal), only sent or not confirmed.
const sentAt = Date.now();
const deadline = Math.min(startedAt + ARGS0.confirmMs, __cxEnd - ARGS0.pollReserveMs);
// The text still in the composer a while after the click and Enter: it did not go (a sent text leaves the composer
// at once). Checked once, ARGS0.stuckMs after the click.
let stuckSeen = false;
const stuck = async () => {
  if (stuckSeen || Date.now() - sentAt < ARGS0.stuckMs) return false;
  stuckSeen = true;
  return __cxNormText(await __cxComposerText(sel)) === __cxNormText(ARGS0.text);
};
// Never leave the typed text behind: cleared when the composer still holds exactly it.
const unsent = async (r) => {
  if (__cxNormText(await __cxComposerText(sel)) === __cxNormText(ARGS0.text)) {
    await page.fill("loc=css:" + sel, "").catch(() => {});
    r.cleared = true;
  }
  return r;
};
let thread = ARGS0.thread;
if (isNew) {
  const had = new Set(before);
  while (!thread && Date.now() < deadline) {
    await __cxSleep(1000);
    const m = /\/local\/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:[/?#]|$)/.exec(await __cxURL());
    if (m && !had.has(m[1])) thread = m[1];
    else if (await stuck()) break;
  }
  if (!thread) return await unsent({ sent: false, clicked, model, cause: "no task address" });
}
let found = null;
for (let i = 0; !(found && found.id) && Date.now() < (i < 1 ? __cxEnd - ARGS0.pollReserveMs : deadline); i++) {
  await __cxSleep(i < 1 ? 1500 : 3000);
  const f = await __cxRPC("find", { thread, text: ARGS0.text, since: startedAt, users });
  if (!f.error) found = f;
  if (!isNew && !(found && found.id) && await stuck()) break;
}
if (!found) return await unsent({ sent: false, thread, clicked, model, cause: "task not read" });
if (!found.id) {
  const r = { sent: isNew, thread, clicked, model: model || found.model, originator: found.originator, cause: "not read back" };
  return isNew ? r : await unsent(r);
}
return { sent: true, thread, id: found.id, clicked, model: model || found.model, originator: found.originator };
};
const __cxOut = (await __cxFlow()) || { error: "not sent", cause: "no answer" };
if (__cxSwitched && __cxLeft() > ARGS0.restoreReserveMs) {
  __cxOut.modeRestored = !(await __cxSwitchMode(false, 2).catch(() => "failed"));
}
return __cxOut;
`

// codexCardNodeJS defines, in an approval's script, __cxCardAt(sid, decision, expected): the task page's card
// ({card}, {card: null}); with a decision, the card is checked against the fingerprint expected and that decision's
// button stamped (data-pac-action-btn) for the click, else {error: "fingerprint mismatch", currentFingerprint}.
const codexCardNodeJS = `
const __cxCardAt = (sid, decision, expected) => page.evaluate(async (A) => {
/*@DOM@*/
/*@CARD@*/
  for (const old of Array.from(document.querySelectorAll("[data-pac-action-btn]"))) old.removeAttribute("data-pac-action-btn");
  const found = await __cxCard(A.sid);
  if (!found) return { card: null };
  if (!A.decision) return { card: found.card };
  if (!found.card.fingerprint || found.card.fingerprint !== A.expected) {
    return { error: "fingerprint mismatch", card: found.card, currentFingerprint: found.card.fingerprint };
  }
  const btn = A.decision === "allow" ? found.allow : found.deny;
  if (!btn) return { error: "no pending action", card: found.card };
  btn.setAttribute("data-pac-action-btn", A.decision);
  return { card: found.card, matched: true };
}, { sid, decision: decision || "", expected: expected || "" }).catch(() => ({ card: null, failed: true }));
const __cxOnTask = async () => {
  if ((await __cxURL()).replace(/[?#].*$/, "") !== ARGS0.url) {
    await page.goto(ARGS0.url);
    await page.waitForLoadState("domcontentloaded").catch(() => {});
  }
  return !/\/auth\/login|\/log-?in(?:[/?#]|$)/.test(await __cxURL());
};
`

// codexReadActionFlowJS reads a task's pending approval: only a task whose turn is still running can have one (asked
// through the Codex connection, from whatever page the tab shows), and only then is its page opened and its card read.
const codexReadActionFlowJS = `
/* codex:action-read */
const live = await __cxRPC("live", { thread: ARGS0.thread });
if (live.error) return { error: live.error === "evaluate" ? "http 502" : live.error };
if (!live.live) return { card: null, live: false };
if (!(await __cxOnTask())) return { error: "auth" };
let found = await __cxCardAt(ARGS0.thread, "", "");
const until = Date.now() + ARGS0.waitMs;
while (!found.card && Date.now() < until) {
  await __cxSleep(500);
  found = await __cxCardAt(ARGS0.thread, "", "");
}
return { card: found.card || null, live: true };
`

// codexResolveActionFlowJS clicks the decision's button of a task's approval card once the live card's fingerprint is
// still the one expected (TOCTOU), then waits for the card to go.
const codexResolveActionFlowJS = `
/* codex:action-resolve */
if (ARGS0.decision !== "allow" && ARGS0.decision !== "deny") return { error: "invalid decision" };
if (!ARGS0.expected) return { error: "fingerprint mismatch" };
if (!(await __cxOnTask())) return { error: "auth" };
let state = await __cxCardAt(ARGS0.thread, ARGS0.decision, ARGS0.expected);
const until = Date.now() + ARGS0.waitMs;
while (!state.error && !state.card && Date.now() < until) {
  await __cxSleep(500);
  state = await __cxCardAt(ARGS0.thread, ARGS0.decision, ARGS0.expected);
}
if (state.error) return state;
if (!state.card || !state.matched) return { error: "no pending action" };
const btnSel = '[data-pac-action-btn="' + ARGS0.decision + '"]';
let clicked = false;
try {
  clicked = await page.click("loc=css:" + btnSel, { timeout: 3000 }).then(() => true).catch(() => false);
  if (!clicked) {
    clicked = await page.evaluate((s) => {
      const el = document.querySelector(s);
      if (!el || el.disabled) return false;
      el.click();
      return true;
    }, btnSel).catch(() => false);
  }
} finally {
  await page.evaluate(() => {
    for (const el of Array.from(document.querySelectorAll("[data-pac-action-btn]"))) el.removeAttribute("data-pac-action-btn");
  }).catch(() => {});
}
if (!clicked) return { error: "no pending action", card: state.card };
let settled = false;
const settleUntil = Date.now() + ARGS0.settleMs;
while (!settled && Date.now() < settleUntil) {
  await __cxSleep(500);
  const now = await __cxCardAt(ARGS0.thread, "", "");
  if (now.failed) continue;
  settled = !now.card || now.card.fingerprint !== ARGS0.expected;
}
return { resolved: true, decision: ARGS0.decision, fingerprint: ARGS0.expected, settled, card: state.card };
`

// codexInject fills the placeholders of codexNodeJS, codexPageJS and codexCardNodeJS with the in-page helpers.
var codexInject = strings.NewReplacer("/*@SESSION@*/", dotsPrelude, "/*@RPC@*/", codexRPCJS, "/*@DOM@*/", codexDOMJS, "/*@CARD@*/", codexCardJS)

// codexReadScript runs body inside a chatgpt.com page (any: the tab stays where it is) with an open Codex connection
// cx and the session s, closing the connection whatever body answers.
func codexReadScript(args any, body string) string {
	return dotsScript(dotsOrigin+"/", args, codexRPCJS+sitePrelude+`
    const s = await __session();
    const cx = await __cxOpen(s);
    try {
`+body+`
    } finally {
      cx.close();
    }
`)
}

// codexNodeScript is a send's or an approval's script: ARGS0, the tab on a chatgpt.com page, the helpers and flow.
func codexNodeScript(args map[string]any, flow string) string {
	a, _ := json.Marshal(args)
	return "const ARGS0 = " + string(a) + ";\nconst __cxT0 = Date.now();\n" + openJS(dotsOrigin+"/", dotsStay) +
		codexInject.Replace(codexNodeJS+flow)
}

// codexSendScript is a follow-up in thread (or a new task, thread ""): text, on the model want (its display name, ""
// for the page's own) among names (every model's display name).
func codexSendScript(thread, text, want string, names []string) string {
	if names == nil {
		names = []string{}
	}
	args := map[string]any{"thread": thread, "home": dotsOrigin + "/", "text": text, "model": want, "names": names,
		"confirmMs": codexConfirmMs, "budgetMs": codexBudgetMs, "typeReserveMs": codexTypeReserveMs,
		"pollReserveMs": codexPollReserveMs, "restoreReserveMs": codexRestoreReserveMs, "stuckMs": codexStuckMs}
	if thread != "" {
		args["url"] = codexThreadURL(thread)
	}
	return codexNodeScript(args, codexPageJS+codexSendFlowJS)
}

func codexReadActionScript(thread string) string {
	return codexNodeScript(map[string]any{"thread": thread, "url": codexThreadURL(thread), "waitMs": codexCardWaitMs},
		codexCardNodeJS+codexReadActionFlowJS)
}

func codexResolveActionScript(thread, decision, expected string) string {
	return codexNodeScript(map[string]any{"thread": thread, "url": codexThreadURL(thread), "decision": decision, "expected": expected,
		"waitMs": codexCardWaitMs, "settleMs": codexSettleWaitMs}, codexCardNodeJS+codexResolveActionFlowJS)
}

// codexError maps a Codex script's error to the provider's, with the page's cause for the logs.
func codexError(msg, cause string) error {
	var pe *provider.Error
	switch msg {
	case "":
		return nil
	case "model unavailable":
		pe = &provider.Error{Code: provider.CodeModelUnavailable}
	case "mode":
		pe = &provider.Error{Code: provider.CodeTaskMode}
	case "not sent":
		pe = &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	case "busy":
		pe = &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	case "draft":
		pe = &provider.Error{Code: provider.CodeBrowserBusy, Cause: "the composer holds the owner's own draft"}
	case "http 429":
		pe = &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: 429, Retryable: true, ReadLimit: true}
	case "fingerprint mismatch":
		pe = &provider.Error{Code: provider.CodeFingerprintMismatch}
	case "no pending action":
		pe = &provider.Error{Code: provider.CodeNoPendingAction}
	case "invalid decision":
		return errors.New("decision must be allow or deny")
	default:
		if err := dotsError(msg); !errors.As(err, &pe) {
			return err
		}
		if strings.HasPrefix(msg, "codex") && cause == "" {
			cause = msg
		}
	}
	if pe.Cause == "" {
		pe.Cause = cause
	}
	return pe
}

func (codexSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	var r struct {
		Error     string `json:"error"`
		UserID    string `json:"userId"`
		AccountID string `json:"accountId"`
		Name      string `json:"name"`
		Email     string `json:"email"`
	}
	// The Codex connection is opened (and initialized) too: an account without Codex is no Codex entry.
	script := codexReadScript(nil, `
      /* codex:verify */
      return { userId: s.user.id, accountId: (s.account && s.account.id) || "", name: s.user.name || "", email: s.user.email || "" };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemoteAccount{}, err
	}
	if err := dotsError(r.Error); err != nil {
		return provider.RemoteAccount{}, err
	}
	if r.UserID == "" {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = strings.TrimSpace(r.Email)
	}
	return provider.RemoteAccount{ExternalAccountID: chatgptExternalID(SiteChatGPTCodex.Provider, r.UserID, r.AccountID), Alias: name}, nil
}

// codexThread is a task as the list script returns it.
type codexThread struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Preview    string  `json:"preview"`
	Status     string  `json:"status"`
	Originator string  `json:"originator"`
	Model      string  `json:"model"`
	UpdatedAt  float64 `json:"updatedAt"`
}

// codexMs is a Codex time (seconds, as thread/list gives it; a value already in milliseconds is kept) in milliseconds,
// 0 when there is none.
func codexMs(v float64) int64 {
	switch {
	case v <= 0:
		return 0
	case v > 1e12:
		return int64(v)
	default:
		return int64(v * 1000)
	}
}

// codexTitle is a task's title: its name, else its preview's first line (cut short), else "Codex".
func codexTitle(name, preview string) string {
	if t := strings.TrimSpace(name); t != "" {
		return t
	}
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(preview), "\n", 2)[0])
	if utf8.RuneCountInString(line) > codexTitleRunes {
		line = string([]rune(line)[:codexTitleRunes]) + "…"
	}
	if line == "" {
		return codexLabel
	}
	return line
}

// codexSessions are the Codex tasks among threads, newest first as listed, each once, at most codexSessionsMax.
func codexSessions(threads []codexThread) []provider.RemoteSession {
	out := make([]provider.RemoteSession, 0, len(threads))
	seen := map[string]bool{}
	for _, t := range threads {
		id := strings.TrimSpace(t.ID)
		if !chatgptConvIDRe.MatchString(id) || seen[id] || !codexBelongs(t.Originator) {
			continue
		}
		seen[id] = true
		if len(out) >= codexSessionsMax {
			break
		}
		ref := map[string]string{"url": codexThreadURL(id)}
		if s := strings.TrimSpace(t.Status); s != "" {
			ref["status"] = s
		}
		if m := strings.TrimSpace(t.Model); m != "" {
			ref["model"] = m
		}
		out = append(out, provider.RemoteSession{
			ExternalID:     id,
			Title:          codexTitle(t.Name, t.Preview),
			Kind:           protocol.KindTask,
			LastActivityMs: codexMs(t.UpdatedAt),
			CanSend:        true,
			Ref:            ref,
		})
	}
	return out
}

// listSessions reads Codex's cloud tasks through the page's Codex connection. It is not paced by ChatGPT's list gate:
// Codex is another backend, and one call answers the whole list.
func (codexSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	var r struct {
		Error   string        `json:"error"`
		Threads []codexThread `json:"threads"`
	}
	script := codexReadScript(nil, `
      /* codex:list */
      return { threads: await __cxThreads(cx) };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return nil, err
	}
	return codexSessions(r.Threads), nil
}

// listMessages reads a task's owner messages and the agent's texts (never its reasoning, commands, tool calls or file
// changes). A thread that is not a Codex cloud task is not this entry's (NOT_FOUND).
func (codexSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	id := strings.TrimSpace(session.ExternalID)
	if !chatgptConvIDRe.MatchString(id) {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	var r struct {
		Error      string        `json:"error"`
		Originator string        `json:"originator"`
		Messages   []siteMessage `json:"messages"`
	}
	script := codexReadScript(map[string]any{"id": id, "limit": clampLimit(opts.Limit, 50)}, `
      /* codex:messages */
      const t = await __cxThread(cx, ARGS.id);
      if (!__cxOriginators.includes(t.originator)) return { originator: t.originator, messages: [] };
      const all = (await __cxMessages(cx, ARGS.id, ARGS.limit)).map(m => ({ id: m.id, role: m.role, text: m.text,
        created_at: m.at ? new Date(m.at).toISOString() : "" }));
      return { originator: t.originator, messages: __fit(all, 40000) };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemotePage{}, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return provider.RemotePage{}, err
	}
	if !codexBelongs(r.Originator) {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	return siteMessagesPage(r.Messages), nil
}

// listModels reads the models Codex offers (model/list), its default as the current one, and keeps them for the
// sends and starts that resolve a model asked for.
func (codexSite) listModels(ctx context.Context, a *Adapter, credential string) (provider.ModelCatalog, error) {
	var r struct {
		Error  string `json:"error"`
		Models []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			IsDefault bool   `json:"isDefault"`
		} `json:"models"`
	}
	script := codexReadScript(nil, `
      /* codex:models */
      const r = await cx.call("model/list", { includeHidden: false, cursor: null, limit: 50 });
      const models = ((r && r.data) || []).filter(m => m && m.id && !m.hidden)
        .map(m => ({ id: String(m.id), name: String(m.displayName || m.model || m.id), isDefault: !!m.isDefault }));
      return { models };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.ModelCatalog{}, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return provider.ModelCatalog{}, err
	}
	var cat provider.ModelCatalog
	seen := map[string]bool{}
	for _, m := range r.Models {
		id := strings.TrimSpace(m.ID)
		name := clipModelLabel(m.Name)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if name == "" {
			name = id
		}
		opt := provider.ModelOption{ID: id, Name: name}
		if m.IsDefault && cat.Current == "" {
			cat.Current = id
			opt.Current = true
		}
		cat.Models = append(cat.Models, opt)
	}
	a.lists.keepModels(chatgptCredKey(credential), codexModelsMode, cat.Models)
	return cat, nil
}

func codexModelNames(models []provider.ModelOption) []string {
	names := make([]string, 0, len(models))
	for _, m := range models {
		if n := strings.TrimSpace(m.Name); n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

// resolveModel is the display name of the model asked for (by id, name, or as the one model containing it,
// aistudioPick) and every model's display name, from the login's last model list (read when there is none, and again
// when it does not have the model). "" keeps the page's model; a model Codex does not offer is refused before any
// send script runs.
func (c codexSite) resolveModel(ctx context.Context, a *Adapter, credential, model string) (string, []string, error) {
	want := strings.TrimSpace(model)
	models := a.lists.modelsOf(chatgptCredKey(credential), codexModelsMode)
	if want == "" {
		return "", codexModelNames(models), nil
	}
	fresh := false
	if len(models) == 0 {
		cat, err := c.listModels(ctx, a, credential)
		if err != nil {
			return "", nil, err
		}
		models, fresh = cat.Models, true
	}
	id, ok := aistudioPick(want, models)
	if !ok && !fresh {
		cat, err := c.listModels(ctx, a, credential)
		if err != nil {
			return "", nil, err
		}
		models = cat.Models
		id, ok = aistudioPick(want, models)
	}
	if !ok {
		return "", nil, &provider.Error{Code: provider.CodeModelUnavailable, Cause: "no model " + strconv.Quote(want)}
	}
	name := id
	for _, m := range models {
		if m.ID == id && strings.TrimSpace(m.Name) != "" {
			name = strings.TrimSpace(m.Name)
			break
		}
	}
	return name, codexModelNames(models), nil
}

// codexSendAnswer is a send's or a start's answer (codexSendFlowJS).
type codexSendAnswer struct {
	Error      string `json:"error"`
	Cause      string `json:"cause"`
	Sent       bool   `json:"sent"`
	Thread     string `json:"thread"`
	ID         string `json:"id"`
	Model      string `json:"model"`
	Originator string `json:"originator"`
}

// send is a follow-up to a task: refused before anything is typed when the task is not this entry's, still working,
// or its composer holds the owner's draft; sent once the owner's message reads back from the task.
func (c codexSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	id := strings.TrimSpace(session.ExternalID)
	if !chatgptConvIDRe.MatchString(id) {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	want, names, err := c.resolveModel(ctx, a, credential, msg.Model)
	if err != nil {
		return provider.SendResult{}, err
	}
	var r codexSendAnswer
	if err := a.runSend(ctx, credential, codexSendScript(id, text, want, names), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	if r.Error != "" {
		// Every error the script answers comes before the send button (codexSendFlowJS): nothing went out.
		return provider.SendResult{}, codexError(r.Error, r.Cause)
	}
	if !r.Sent || strings.TrimSpace(r.ID) == "" {
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeUpstreamError}, nil
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: strings.TrimSpace(r.ID), Model: strings.TrimSpace(r.Model)}, nil
}

// createSession starts a Codex cloud task in Codex's default environment with text, on opts.Model when one is asked
// for: a model Codex does not offer, or that its model button does not then show, refuses the start before anything is
// typed. The task is the one the page's address names after the send, never a made-up or an older one.
func (c codexSite) createSession(ctx context.Context, a *Adapter, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return provider.RemoteSession{}, provider.SendResult{}, errors.New("empty message")
	}
	if strings.TrimSpace(opts.Repo) != "" || strings.TrimSpace(opts.Branch) != "" {
		// Codex starts in its default environment: never somewhere else than asked.
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable, Cause: "repository not supported"}
	}
	want, names, err := c.resolveModel(ctx, a, credential, opts.Model)
	if err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	started := time.Now().UnixMilli()
	var r codexSendAnswer
	if err := a.runSend(ctx, credential, codexSendScript("", text, want, names), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	if r.Error != "" {
		return provider.RemoteSession{}, provider.SendResult{}, codexError(r.Error, r.Cause)
	}
	thread := strings.TrimSpace(r.Thread)
	if !r.Sent || !chatgptConvIDRe.MatchString(thread) {
		cause := r.Cause
		if chatgptConvIDRe.MatchString(thread) {
			// The page named a new task but it did not read back: keep its id for whoever looks into it.
			cause = strings.TrimSpace(cause + " (task " + thread + ")")
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: cause}
	}
	if o := strings.TrimSpace(r.Originator); o != "" && !codexBelongs(o) {
		// The message went and a task exists, just not one this entry lists: unconfirmed, never a refusal (TASK_MODE
		// would say no task was started and invite a start again, a duplicate).
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed,
			Cause: "filed as " + o + " (task " + thread + ")"}
	}
	model := strings.TrimSpace(r.Model)
	ref := map[string]string{"url": codexThreadURL(thread)}
	if model != "" {
		ref["model"] = model
	}
	sess := provider.RemoteSession{
		ExternalID:     thread,
		Title:          chatgptStartTitle(opts.Title, text, codexLabel),
		Kind:           protocol.KindTask,
		LastActivityMs: started,
		CanSend:        true,
		Ref:            ref,
	}
	res := provider.SendResult{Status: provider.Sent, Model: model}
	if id := strings.TrimSpace(r.ID); id != "" {
		res.ExternalID = id
		res.Messages = []provider.RemoteMessage{{
			ExternalID:   id,
			Role:         protocol.RoleUser,
			Blocks:       []protocol.Block{{Type: "text", Text: text}},
			CreateTimeMs: started,
			Position:     started,
		}}
	}
	return sess, res, nil
}

// readQuota is ChatGPT's own rate-limit windows, the same for every entry of the login (dots.go).
func (codexSite) readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	return dotsSite{}.readQuota(ctx, a, credential)
}

// codexCardFingerprint is an approval card's fingerprint: "ccx1_" and the first 16 bytes (32 hex digits) of the
// SHA-256 of "v1\0<task>\0<kind>\0<command>\0<title>\0<prompt>", each text normalized as NormalizeGeminiCardText
// does. It must stay identical to codexCardJS's __cxFingerprint.
func codexCardFingerprint(sessionID, kind, command, title, prompt string) string {
	payload := strings.Join([]string{"v1", strings.TrimSpace(sessionID), strings.ToLower(strings.TrimSpace(kind)),
		NormalizeGeminiCardText(command), NormalizeGeminiCardText(title), NormalizeGeminiCardText(prompt)}, "\x00")
	sum := sha256.Sum256([]byte(payload))
	return codexCardFingerprintPrefix + hex.EncodeToString(sum[:16])
}

// codexRawCard is an approval card as the page reads it (codexCardJS).
type codexRawCard struct {
	SessionID   string `json:"sessionId"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Command     string `json:"command"`
	Prompt      string `json:"prompt"`
	AllowLabel  string `json:"allowLabel"`
	DenyLabel   string `json:"denyLabel"`
	Fingerprint string `json:"fingerprint"`
}

// toPendingAction is the card of task sid, its fingerprint computed again here from its fields.
func (c *codexRawCard) toPendingAction(sid string) *provider.PendingAction {
	if c == nil {
		return nil
	}
	sid = strings.TrimSpace(sid)
	kind := strings.ToLower(strings.TrimSpace(c.Kind))
	cmd := NormalizeGeminiCardText(c.Command)
	if kind != provider.ActionKindRunCommand && kind != provider.ActionKindConfirmAction {
		kind = provider.ActionKindConfirmAction
		if cmd != "" {
			kind = provider.ActionKindRunCommand
		}
	}
	title := NormalizeGeminiCardText(c.Title)
	prompt := NormalizeGeminiCardText(c.Prompt)
	return &provider.PendingAction{
		SessionID:   sid,
		Kind:        kind,
		Title:       title,
		Command:     cmd,
		Prompt:      prompt,
		Summary:     GeminiCardSummary(title, kind, cmd, prompt),
		AllowLabel:  strings.TrimSpace(c.AllowLabel),
		DenyLabel:   strings.TrimSpace(c.DenyLabel),
		Fingerprint: codexCardFingerprint(sid, kind, cmd, title, prompt),
	}
}

// readPendingAction reads a task's pending approval card, nil when it has none. The task's page is opened only while
// its turn is still running (a finished turn waits on no approval). Opening it moves the tab the whole ChatGPT group
// shares, so the read runs as a send (runSend): it waits for any send in that tab to end, no send starts under it, and
// it never closes the tab (recycleScript), unlike a.run, whose reads may run alongside a send and must never move the
// page.
func (codexSite) readPendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) (*provider.PendingAction, error) {
	id := strings.TrimSpace(session.ExternalID)
	if !chatgptConvIDRe.MatchString(id) {
		return nil, &provider.Error{Code: provider.CodeNotFound}
	}
	var r struct {
		Error string        `json:"error"`
		Card  *codexRawCard `json:"card"`
	}
	if err := a.runSend(ctx, credential, codexReadActionScript(id), &r); err != nil {
		return nil, err
	}
	if err := codexError(r.Error, ""); err != nil {
		return nil, err
	}
	if r.Card == nil {
		return nil, nil
	}
	return r.Card.toPendingAction(id), nil
}

// resolvePendingAction approves or denies a task's approval card, only while it is still the card expected.
func (codexSite) resolvePendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, decision, expectedFingerprint string) (provider.ResolveActionResult, error) {
	id := strings.TrimSpace(session.ExternalID)
	if !chatgptConvIDRe.MatchString(id) {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	norm, _, ok := provider.ParseActionDecision(decision)
	if !ok || (norm != provider.ActionDecisionAllow && norm != provider.ActionDecisionDeny) {
		return provider.ResolveActionResult{}, errors.New("decision must be allow or deny")
	}
	decision = norm
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	if expectedFingerprint == "" {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeFingerprintMismatch}
	}
	var r struct {
		Error              string        `json:"error"`
		Resolved           bool          `json:"resolved"`
		Fingerprint        string        `json:"fingerprint"`
		CurrentFingerprint string        `json:"currentFingerprint"`
		Settled            bool          `json:"settled"`
		Card               *codexRawCard `json:"card"`
	}
	if err := a.runSend(ctx, credential, codexResolveActionScript(id, decision, expectedFingerprint), &r); err != nil {
		return provider.ResolveActionResult{}, err
	}
	card := r.Card.toPendingAction(id)
	if r.Error != "" {
		res := provider.ResolveActionResult{Decision: decision, Fingerprint: expectedFingerprint,
			CurrentFingerprint: strings.TrimSpace(r.CurrentFingerprint), Card: card}
		if card != nil && (res.CurrentFingerprint != "" || r.Error == "fingerprint mismatch") {
			// The card as Go reads it: the same fingerprint the page computed, or the one a later read would show.
			res.CurrentFingerprint = card.Fingerprint
		}
		return res, codexError(r.Error, "")
	}
	if !r.Resolved {
		return provider.ResolveActionResult{Decision: decision, Fingerprint: expectedFingerprint, Card: card},
			&provider.Error{Code: provider.CodeNoPendingAction}
	}
	fp := expectedFingerprint
	if card != nil && card.Fingerprint != "" {
		fp = card.Fingerprint
	}
	return provider.ResolveActionResult{Resolved: true, Decision: decision, Fingerprint: fp, Settled: r.Settled, Card: card}, nil
}
