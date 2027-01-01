package browser

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// Reading what a Duet background task delivered (docs/duet-delivery.md). __timelineRead serves a chat list: it trims
// each body, cuts it at 8000 characters and stops after 6 pages. Here a body is taken byte for byte, in steps that fit
// browser.run's 60000-byte answer and go on from a cursor: list the messages (id, size, SHA-256) back to the dispatch,
// go on to the beginning for an earlier receipt, read that part again to see that it is the same list, list the
// messages of the task's own session, read the channel down to the dispatch once more to see that nothing was passed
// over, and carry the messages' UTF-8 bytes as base64 in parts, checked against the listed SHA-256.
//
// Only addresses this repository already reads are used: the channel's timeline, the tasks lists, the events of the
// task's claude.ai/code session, and /api/account, for who is signed in. No link of the service is ever followed.

const (
	duetDeliveryPages    = 20      // pages one listing script reads at most
	duetDeliveryListed   = 50      // messages listed after which a listing script stops at the page's end
	duetDeliveryMarks    = 120     // marks after which it does
	duetDeliveryRows     = 500     // rows after which it does
	duetDeliveryTexts    = 1000    // messages listed at most, of one source
	duetDeliveryMaxBytes = 8 << 20 // bytes of the messages listed at most, of one source
	duetDeliveryPart     = 30000   // bytes of messages one answer carries (40000 as base64)
)

// What bounds a read: all of it, the listing, and the rows of the channel kept track of. Tests lower them. A read is over
// when its time is, or its context's when that comes first, and no script is given more than what is left
// (duetDeliveryRun).
var (
	duetDeliveryTime     = 65 * time.Second
	duetDeliveryScanTime = 40 * time.Second
	duetDeliveryTrace    = 20000
)

const (
	// duetDeliverySlack is how long before the deadline a script has to have ended. Nobody tells the browser that a
	// caller has stopped waiting: it goes on until the time the script was given. So that has to end first, or the script
	// would still be there when the next one comes.
	duetDeliverySlack = time.Second
	// duetDeliveryLeast is the least time a script is begun with.
	duetDeliveryLeast = time.Second
)

// errDuetDeliveryTime is a script not run, or cut off, as the time was up. What that means is for the caller to say.
var errDuetDeliveryTime = errors.New("duet delivery: the time is up")

var _ provider.DeliveryReader = (*Adapter)(nil)

// siteDeliveryReader is a siteImpl that reads its background tasks' deliveries (Claude Duet).
type siteDeliveryReader interface {
	readDelivery(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, q provider.DeliveryQuery) (provider.DeliveryRead, error)
	recheckDelivery(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, from provider.DeliveryOrigin) error
}

// ReadsDeliveries says whether this site's background tasks can be read (Claude Duet's can).
func (a *Adapter) ReadsDeliveries() bool {
	_, ok := a.site.impl.(siteDeliveryReader)
	return ok
}

func (a *Adapter) ReadDelivery(ctx context.Context, credential string, session provider.SessionRef, q provider.DeliveryQuery) (provider.DeliveryRead, error) {
	r, ok := a.site.impl.(siteDeliveryReader)
	if !ok {
		return provider.DeliveryRead{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	return r.readDelivery(ctx, a, credential, session, q)
}

func (a *Adapter) RecheckDelivery(ctx context.Context, credential string, session provider.SessionRef, from provider.DeliveryOrigin) error {
	r, ok := a.site.impl.(siteDeliveryReader)
	if !ok {
		return &provider.Error{Code: provider.CodeUnavailable}
	}
	return r.recheckDelivery(ctx, a, credential, session, from)
}

// duetTaskIDRe is a background task's id.
var duetTaskIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{4,128}$`)

const duetDeliveryPrelude = `
const __dlGet = async (path, ccr) => {
  const headers = { "anthropic-version": "2023-06-01" };
  if (ccr) Object.assign(headers, { "anthropic-beta": "` + claudeCCRBeta + `", "anthropic-client-feature": "ccr", "x-organization-uuid": await __org() });
  const r = await fetch(path, { credentials: "include", headers });
  if (r.status === 401) throw new Error("auth");
  if (r.status === 403) throw new Error("forbidden");
  if (r.status === 404) throw new Error("not_found");
  if (r.status === 410) throw new Error("gone");
  if (r.status === 429) throw new Error("rate_limited");
  if (!r.ok) throw new Error("upstream");
  return r.json();
};
const __dlWords = ["auth", "forbidden", "not_found", "gone", "rate_limited"];
const __dlWhy = (e) => { const m = String((e && e.message) || e); return __dlWords.includes(m) ? m : "upstream"; };
const __dlBytes = (s) => new TextEncoder().encode(String(s));
const __dlSha = async (b) => Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256", b)), x => x.toString(16).padStart(2, "0")).join("");
const __dlShort = async (s) => (await __dlSha(__dlBytes(s))).slice(0, 32);
const __dlB64 = (b) => {
  let s = "";
  for (let i = 0; i < b.length; i += 8192) s += String.fromCharCode(...b.subarray(i, i + 8192));
  return btoa(s);
};
// __dlMe is the signed-in person's id; only its digest leaves the page.
const __dlMe = async () => {
  const a = await __dlGet("/api/account");
  if (!a || typeof a.uuid !== "string" || !a.uuid) throw new Error("auth");
  return a.uuid;
};
// __dlSame says who is signed in and refuses a change. The scripts ask before the first page and after each one, so a
// change is noticed when any of these falls into it, though it be undone by the script's end. One that begins and ends
// between two of them, around a single request, cannot be seen from the page.
let __dlWho = "";
const __dlSame = async () => {
  const me = await __dlMe();
  if (__dlWho && me !== __dlWho) throw new Error("login_changed");
  __dlWho = me;
  return me;
};
const __dlJSON = (body) => {
  if (!/^\s*\{/.test(body)) return null;
  try { const j = JSON.parse(body); return j && typeof j === "object" ? j : null; } catch (e) { return null; }
};
// __dlNext is where a list goes on: its next cursor, "" at the end. bad says the cursor is not one, or leads back to
// where the walk has been: then the end was not reached.
const __dlNext = (c, been) => {
  if (c === undefined || c === null || c === "") return { next: "", bad: false };
  if (typeof c !== "string" || c.length > 2000 || been.has(c)) return { next: "", bad: true };
  been.add(c);
  return { next: c, bad: false };
};
// __dlAuthor says who wrote a row: a person, the agent, or "" when the row does not say one of the two clearly.
const __dlAuthor = (m) => {
  const has = (v) => typeof v === "string" && v.trim() !== "", none = (v) => v === undefined || v === null || v === "";
  if (!m || typeof m !== "object") return "";
  if (has(m.author_account_id) && none(m.author_agent_id)) return "user";
  return has(m.author_agent_id) && none(m.author_account_id) ? "agent" : "";
};
const __dlFlat = (v) => (v && v.task && typeof v.task === "object" ? { ...v, ...v.task } : (v || {}));
// __dlTaskID is the id of the task an object is about ("" when it is about none).
const __dlTaskID = (v) => {
  if (!v || typeof v !== "object") return "";
  const t = __dlFlat(v), id = __duetStr(t, ["task_id", "id", "uuid"]);
  return typeof t.task_id === "string" || v.task || /task/i.test(id) || /task/i.test(__duetStr(t, ["type", "kind", "card_type"])) ? id : "";
};
// __dlTaskish says an object is about a task, whether or not it says which.
const __dlTaskish = (v) => !!v && typeof v === "object" && (!!v.task || /task/i.test(__duetStr(__dlFlat(v), ["type", "kind", "card_type"])) || "task_id" in v);
const __dlStatus = (v) => __duetStr(__dlFlat(v), ["status", "state", "task_status", "phase"]).toLowerCase().slice(0, 40);
const __dlCard = (j) => (j && j.card && typeof j.card === "object" ? j.card : j);
// __dlLink notes where a task's links lead: a session that can be read, or somewhere that cannot.
const __dlLink = (v, sessions, out) => {
  const t = __dlFlat(v);
  for (const k of ["url", "link", "html_url", "task_url"]) {
    if (typeof t[k] !== "string" || !t[k].trim()) continue;
    const m = t[k].match(/^https:\/\/claude\.ai\/code\/(?:cse|session)_([A-Za-z0-9]{1,80})(?:$|[?#\/])/);
    if (m) sessions.add(m[1]); else out.badLink = true;
  }
};
const __dlFiles = (v, source, out) => {
  const t = __dlFlat(v);
  for (const k of ["files", "attachments", "artifacts", "outputs"]) {
    for (const f of (Array.isArray(t[k]) ? t[k] : [])) {
      let name = typeof f === "string" ? f : __duetStr(f, ["name", "filename", "file_name", "title"]);
      if (!name || name.includes("://")) name = "?";
      name = name.slice(0, 120);
      if (!out.some(f => f.source === source && f.name === name) && out.length < 32) out.push({ source, name });
    }
  }
};
const __dlTimeline = (chan, cur) => __dlGet("/v1/code/channels/" + encodeURIComponent(chan) + "/timeline?limit=50" + (cur ? "&cursor=" + encodeURIComponent(cur) : ""));
// __dlSaid is all a row says of itself, as a digest: who wrote it, when, at which number and what. A row read twice has
// to have the same; its words do not leave the page for it.
const __dlSaid = async (m) => { const v = m || {};
  return (await __dlShort(JSON.stringify([v.author_account_id, v.author_agent_id, v.created_at, v.seq, v.body]))).slice(0, 16); };
// __dlRowID is a row's id. One the service gives none is known by all it says: the same words of someone else, or of
// another time, are another row.
const __dlRowID = async (m, body) => String((m && m.id) || "") || "sha:" + await __dlShort(await __dlSaid(m) + body);
const __dlEvents = (sid, cur) => __dlGet("/v1/code/sessions/session_" + sid + "/events?limit=100&sort_order=asc" +
  "&exclude_types=stream_event&exclude_types=tool_progress&exclude_types=keep_alive" + (cur ? "&cursor=" + encodeURIComponent(cur) : ""), true);
// __dlEventTexts are an assistant event's text blocks, each with an id of its own; odd says something in it is
// neither text nor the agent's own work.
const __dlEventTexts = async (e) => {
  if (!e || typeof e !== "object") return { texts: [], odd: true };
  if (e.event_type !== "assistant") return { texts: [], odd: false };
  const p = e.payload || {}, c = (p.message || {}).content;
  if (typeof c !== "string" && !Array.isArray(c)) return { texts: [], odd: true };
  const id = String(e.event_id || p.uuid || "") || "sha:" + await __dlShort(JSON.stringify(c));
  const texts = [];
  let odd = false;
  (typeof c === "string" ? [{ type: "text", text: c }] : c).forEach((b, i) => {
    if (b && b.type === "text" && typeof b.text === "string") { if (b.text) texts.push({ id: id + "#" + i, text: b.text }); }
    else if (!b || !["tool_use", "server_tool_use", "thinking", "redacted_thinking"].includes(b.type)) odd = true;
  });
  return { texts, odd };
};
// __dlPiece says whether s may hold a piece of a file: a fence, however indented or quoted, or a diff without one.
const __dlPiece = (s) => s.includes("` + "```" + `") || s.includes("~~~") || /(?:^|\n)[ \t>]{0,24}(?:diff --git |@@ -\d|--- a\/)/.test(s);
const __dlHolds = (v, depth) => typeof v === "string" ? __dlPiece(v) : (depth || 0) < 8 && !!v && typeof v === "object" && Object.values(v).some(x => __dlHolds(x, (depth || 0) + 1));
// __dlSays says whether a card carries text beyond what names and describes it (__dlMeta): with
// no piece recognised in it, it may hold one that was not.
const __dlMeta = new Set(["id", "uuid", "task_id", "type", "kind", "card_type", "status", "state", "task_status", "phase", "title", "name", "heading", "label",
  "url", "link", "html_url", "task_url", "created_at", "updated_at", "filename", "file_name"]);
const __dlSays = (v, depth, key) => typeof v === "string" ? !__dlMeta.has(key) && !!v.trim() :
  !!v && typeof v === "object" && ((depth || 0) >= 8 || Object.entries(v).some(([k, x]) => __dlSays(x, (depth || 0) + 1, Array.isArray(v) ? key : k)));
// __dlLister collects the messages listed; a cursor is written once, each message names it by its place.
const __dlLister = (start) => {
  const texts = [], cursors = [start];
  return { texts, cursors, at: (cur) => { let i = cursors.indexOf(cur); if (i < 0) i = cursors.push(cur) - 1; return i; },
    add: async (id, i, text, m) => { const b = __dlBytes(text); texts.push({ id, c: i, m: m || 0, bytes: b.length, sha256: await __dlSha(b) }); } };
};
`

// duetDeliveryScanJS lists the channel from a cursor, newest first, with the marks that tell whose what is: "u" a
// person's message, "t" a receipt of the task (a card or record that names the agent as its author and carries the
// task's id: a mere mention is none), "o" one of another task, "x" a row that may be any of these: it names no author or
// two, is empty, does not parse, or is about a task it does not name. The dispatch itself is always marked: "a" when the agent wrote it, "x" when its
// author is not clear. Messages are listed down to the dispatch's page (ARGS.mode "down"); past it only marks are
// ("back"), and of what is read a second time not even these: to the beginning ("again"), or down to the dispatch's page
// ("over").
// Neither the order nor the choice depends on times, which may be equal.
//
// rows are all the rows of each page read, in the list's order and met before or not: 12 characters of each one's id and
// the 16 of __dlSaid, as duetTrace takes them.
const duetDeliveryScanJS = `
    const T = ARGS.task, files = [], sessions = new Set(), seen = new Set(), marks = [], l = __dlLister(ARGS.cur);
    const me = await __dlSame();
    const out = { chan: ARGS.chan, who: await __dlShort(me), found: "", at: "", status: "", next: "", failed: "", badLink: false, skipped: 0, unknown: 0, bad: false, rows: [] };
    const been = new Set([ARGS.cur]);
    const toAsk = ARGS.mode === "down" || ARGS.mode === "over";
    let cur = ARGS.cur, past = !toAsk, read = 0;
    for (let p = 0; p < ARGS.pages && l.texts.length < ARGS.listed && marks.length < ARGS.marks && read < ARGS.rows; p++) {
      let t;
      try { t = await __dlTimeline(ARGS.chan, cur); } catch (e) { out.failed = __dlWhy(e); break; }
      await __dlSame();
      out.next = "";
      if (!t || !Array.isArray(t.data)) { out.failed = "upstream"; break; }
      const nth = out.rows.push("") - 1;
      read += t.data.length;
      for (const m of t.data) {
        const text = m && typeof m.body === "string" ? m.body : "";
        const id = await __dlRowID(m, text || JSON.stringify(m || null));
        out.rows[nth] += (await __dlShort(id)).slice(0, 12) + await __dlSaid(m);
        if (seen.has(id)) continue;
        seen.add(id);
        if (ARGS.mode === "over" && id === ARGS.dispatch) past = true;
        if (ARGS.mode === "again" || ARGS.mode === "over") continue;
        const author = __dlAuthor(m), user = author === "user", at = String((m && m.created_at) || "").slice(0, 40), s = m && Number.isSafeInteger(m.seq) && m.seq > 0 ? m.seq : 0;
        if (user) marks.push({ k: "u", r: id, w: (await __dlShort(m.author_account_id)).slice(0, 16), me: m.author_account_id === me, at, s });
        if (!past && id === ARGS.dispatch) {
          out.found = author || "unknown"; out.at = at; past = true;
          if (!user) marks.push({ k: author ? "a" : "x", r: id, at, s });
          continue;
        }
        if (user) continue;
        const j = __dlJSON(text), about = __dlTaskID(__dlCard(j)), work = !!j && !j.card && String(j.kind || "") === "activity";
        if (!author) { marks.push({ k: "x", r: id, at, s }); if (!past) out.skipped++; continue; }
        if (!about && !work && (!text.trim() || (!j && /^\s*\{/.test(text)) || (j && __dlTaskish(__dlCard(j))))) marks.push({ k: "x", r: id, at, s });
        if (about) marks.push(about === T ? { k: "t", r: id, at, s } : { k: "o", r: id, at, s, o: (await __dlShort(about)).slice(0, 16), st: __dlStatus(__dlCard(j)).slice(0, 16) });
        if (past || (about && about !== T)) continue;
        if (about) {
          const c = __dlCard(j);
          __dlLink(c, sessions, out); __dlFiles(c, "channel", files);
          if (!out.status) out.status = __dlStatus(c);
        }
        __dlFiles(m, "channel", files);
        if (!text.trim()) { out.skipped++; continue; }
        if (work) continue; // the agent's tool use, not a message
        if (j ? __dlHolds(j) : __dlPiece(text)) await l.add(id, l.at(cur), text, marks.length);
        else if (!j && /^\s*\{/.test(text)) out.skipped++; // a card that does not parse
        else if (!j || __dlSays(j)) out.unknown++; // words, or a piece without anything to know it by
      }
      const go = __dlNext(t.next_cursor, been);
      out.next = go.next; out.bad = go.bad;
      if (!out.next || (past && toAsk)) break;
      cur = go.next;
    }
    return { ...out, been: [...been], files, marks, sessions: [...sessions], texts: l.texts, cursors: l.cursors };
`

// duetDeliveryTaskJS reads the task from the tasks lists of the channel and, for a side channel, the main chat's.
const duetDeliveryTaskJS = `
    const files = [], sessions = new Set(), out = { who: await __dlShort(await __dlSame()), status: "", at: "", found: "", failed: "", badLink: false };
    let main = "";
    if (!ARGS.main) { try { main = await __duetMain(true); } catch (e) { out.failed = __dlWhy(e); } }
    for (const c of [ARGS.chan, main]) {
      if (!c) continue;
      let r;
      try { r = await __dlGet("/v1/code/aibo/channels/" + encodeURIComponent(c) + "/tasks"); } catch (e) { out.failed = __dlWhy(e); }
      await __dlSame();
      if (!r) continue;
      try {
        const all = Array.isArray(r) ? r : (r && (r.data || r.tasks || r.items));
        if (!Array.isArray(all)) throw new Error("upstream");
        const its = all.filter(t => __dlTaskID({ type: "task", ...t }) === ARGS.task), t = its[0];
        if (!t) continue;
        out.found = "task"; out.failed = "";
        out.statusConflict = !its.every(x => __dlStatus(x) === __dlStatus(t));
        out.status = out.statusConflict ? "" : __dlStatus(t);
        const sameTime = its.every(x => x.created_at === t.created_at);
        out.at = sameTime && typeof t.created_at === "string" ? t.created_at.slice(0, 40) : "";
        let linked = 0;
        for (const row of its) {
          const here = new Set();
          __dlLink(row, here, out); __dlFiles(row, "tasks", files);
          if (here.size) linked++;
          for (const id of here) sessions.add(id);
        }
        out.bad = !sameTime || (linked > 0 && linked !== its.length);
        break;
      } catch (e) { out.failed = __dlWhy(e); }
    }
    return { ...out, files, sessions: [...sessions] };
`

// duetDeliveryEventsJS lists the messages of the task's own session since the dispatch, oldest first, from a cursor; count
// is how many events there were at all.
const duetDeliveryEventsJS = `
    const l = __dlLister(ARGS.cur), ids = new Set();
    const out = { who: await __dlShort(await __dlSame()), next: "", failed: "", skipped: 0, timeless: 0, unknown: 0, bad: false, count: 0 };
    const been = new Set([ARGS.cur]), said = new Set();
    let cur = ARGS.cur;
    for (let p = 0; p < ARGS.pages && l.texts.length < ARGS.listed; p++) {
      let r;
      try { r = await __dlEvents(ARGS.sid, cur); } catch (e) { out.failed = __dlWhy(e); break; }
      await __dlSame();
      out.next = "";
      if (!r || !Array.isArray(r.data)) { out.failed = "upstream"; break; }
      for (const e of r.data) {
        out.count++;
        const at = Date.parse(String((e && e.created_at) || "")), x = await __dlEventTexts(e);
        if (at < ARGS.since) continue; // an earlier round of the task
        for (const y of x.texts) said.add(y.text.trim());
        // A turn's end may repeat the last message; what it says beyond that was not said in one.
        const end = e && e.event_type === "result" && e.payload ? e.payload.result : null;
        if (end && !(typeof end === "string" && (!end.trim() || said.has(end.trim())))) out.unknown++;
        if (!(at >= ARGS.since)) { if (x.texts.length || x.odd) out.timeless++; continue; }
        if (x.odd) out.skipped++;
        for (const y of x.texts) {
          if (!y.text.trim()) continue;
          if (!__dlPiece(y.text)) { out.unknown++; continue; }
          const key = JSON.stringify([y.id, await __dlSha(__dlBytes(y.text))]);
          if (ids.has(key)) continue;
          ids.add(key);
          await l.add(y.id, l.at(cur), y.text);
        }
      }
      const go = __dlNext(r.next_cursor, been);
      out.next = go.next; out.bad = go.bad;
      if (!go.next) break;
      cur = go.next;
    }
    return { ...out, been: [...been], texts: l.texts, cursors: l.cursors };
`

// duetDeliveryFetchJS carries the bytes of the messages asked for, from each one's offset, until the answer is full.
// A new message moves the rows down a page, so a message not on its page is looked for on the next ones.
//
// failed is why a page of the source (session says which) could not be had, and the parts before it are there. Only who is
// signed in, when that cannot be told, fails the script as a whole. A page that is not there any more may only have lost its
// cursor: when the source's first page is, the message is gone like any other that is on none of its pages; when that one
// cannot be had either, failed is what is said of it.
const duetDeliveryFetchJS = `
    const parts = [], pages = {}, out = { who: await __dlShort(await __dlSame()), parts, failed: "", session: false };
    let room = ARGS.part;
    const get = (sid, cur) => (sid ? __dlEvents(sid, cur) : __dlTimeline(ARGS.chan, cur));
    const load = async (w) => {
      let cur = w.cur;
      for (let p = 0; p < 3; p++) {
        const key = w.sid + "|" + cur;
        if (!pages[key]) {
          let why = "";
          try { pages[key] = await get(w.sid, cur); } catch (e) { why = __dlWhy(e); }
          await __dlSame();
          if (cur && (why === "not_found" || why === "gone")) {
            why = "";
            try { await get(w.sid, ""); pages[key] = { data: [] }; } catch (e) { why = __dlWhy(e); }
            await __dlSame();
          }
          if (why) { out.failed = why; out.session = !!w.sid; return null; }
        }
        const r = pages[key];
        for (const m of (r && Array.isArray(r.data) ? r.data : [])) {
          if (w.sid) { for (const x of (await __dlEventTexts(m)).texts) if (x.id === w.id && await __dlSha(__dlBytes(x.text)) === w.sum) return x.text; continue; }
          const body = m && typeof m.body === "string" ? m.body : "";
          if (body && await __dlRowID(m, body) === w.id) return body;
        }
        cur = (r && typeof r.next_cursor === "string" && r.next_cursor) || "";
        if (!cur) break;
      }
      return null;
    };
    for (const w of ARGS.want) {
      if (room <= 0) break;
      const text = await load(w);
      if (out.failed) break;
      if (text === null) { parts.push({ i: w.i, gone: true }); continue; }
      const b = __dlBytes(text), chunk = b.subarray(w.off, w.off + room);
      room -= chunk.length;
      parts.push({ i: w.i, data: __dlB64(chunk) });
    }
    return out;
`

// duetDeliveryLoginJS says who is signed in, and whether that person sees the channel and, if so, the session: one page of
// each, of which only why it could not be had is answered. A channel with nothing in it says as little as one that failed: there
// was a dispatch in it. That a session has no events, on a page that is the whole list, is told apart ("empty").
const duetDeliveryLoginJS = `
    const out = { who: await __dlShort(await __dlSame()), failed: "", session: "" };
    const sees = async (page, session) => {
      let why = "";
      try {
        const r = await page;
        if (!r || !Array.isArray(r.data)) why = "upstream";
        else if (!r.data.length) { const go = __dlNext(r.next_cursor, new Set()); why = session && !go.next && !go.bad ? "empty" : "upstream"; }
      } catch (e) { why = __dlWhy(e); }
      await __dlSame();
      return why;
    };
    out.failed = await sees(__dlTimeline(ARGS.chan, ""));
    if (ARGS.sid && !out.failed) out.session = await sees(__dlEvents(ARGS.sid, ""), true);
    return out;
`

// duetDeliveryText is a message a listing script found, before its bytes are read.
type duetDeliveryText struct {
	ID     string `json:"id"`
	C      int    `json:"c"`
	M      int    `json:"m"` // the marks listed before it: those newer than it
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`

	sid, cur string // the session ("" for the channel) and the cursor of its page
	shared   bool
}

func (t duetDeliveryText) source() string {
	if t.sid != "" {
		return provider.DeliveryTaskSession
	}
	return provider.DeliveryChannel
}

// duetMark is a row that tells whose the rows after it are (duetDeliveryScanJS).
type duetMark struct {
	K  string `json:"k"`
	R  string `json:"r"`  // the row
	W  string `json:"w"`  // u: its sender
	Me bool   `json:"me"` // u: the signed-in person's
	At string `json:"at"`
	S  int64  `json:"s"`  // the service's own number of the row (seq), 0 when it gives none
	O  string `json:"o"`  // o: the other task
	St string `json:"st"` // o: its status there
}

// duetDeliveryPage is a listing script's answer.
type duetDeliveryPage struct {
	Error          string                  `json:"error"`
	Chan           string                  `json:"chan"`
	Who            string                  `json:"who"`
	Found          string                  `json:"found"`
	At             string                  `json:"at"`
	Status         string                  `json:"status"`
	Next           string                  `json:"next"`
	Failed         string                  `json:"failed"`
	StatusConflict bool                    `json:"statusConflict"`
	BadLink        bool                    `json:"badLink"`
	Skipped        int                     `json:"skipped"`
	Timeless       int                     `json:"timeless"`
	Unknown        int                     `json:"unknown"` // messages in which no piece was recognised
	Rows           []string                `json:"rows"`    // the rows of each page read (duetTrace)
	Bad            bool                    `json:"bad"`     // the list's next cursor is none, or leads back
	Been           []string                `json:"been"`    // the cursors read, the one started from first, and the next
	Files          []provider.DeliveryFile `json:"files"`
	Marks          []duetMark              `json:"marks"`
	Count          int                     `json:"count"` // the events of a session this script read
	Sessions       []string                `json:"sessions"`
	Texts          []duetDeliveryText      `json:"texts"`
	Cursors        []string                `json:"cursors"`
}

// duetDeliveryList is the messages of one source listed so far.
type duetDeliveryList struct {
	texts    []duetDeliveryText
	seen     map[string]string // a message's SHA-256
	conflict bool              // one was listed twice and differed: both are kept
	bytes    int
	full     bool // a limit left some out
}

func (l *duetDeliveryList) add(p duetDeliveryPage, sid string, marks int) {
	if l.seen == nil {
		l.seen = map[string]string{}
	}
	for _, t := range p.Texts {
		if sum, ok := l.seen[t.ID]; ok {
			if sid == "" || sum == t.SHA256 {
				continue
			}
			l.conflict = true
		}
		if t.C < 0 || t.C >= len(p.Cursors) || t.Bytes <= 0 || len(l.texts) >= duetDeliveryTexts || l.bytes+t.Bytes > duetDeliveryMaxBytes {
			l.full = true
			continue
		}
		t.sid, t.cur, t.M = sid, p.Cursors[t.C], t.M+marks
		l.seen[t.ID] = t.SHA256
		l.bytes += t.Bytes
		l.texts = append(l.texts, t)
	}
}

// duetOnce blanks the marks of a row listed before: rows move to the next page while they are read, and what was read is
// read again on the way further back. The places the messages refer to stay. That a row met twice is the same one, and
// in the same place, is duetTrace's to say.
func duetOnce(marks []duetMark) {
	seen := map[string]bool{}
	for i := range marks {
		if m := &marks[i]; m.K != "" && seen[m.R] {
			m.K = ""
		} else if m.K != "" {
			seen[m.R] = true
		}
	}
}

// duetTrace is every row of the channel that was read, newest first, by a digest of its id and one of all it says. What
// is decided from the rows holds for one list only, so each page read has to fit the list the pages before it make:
// the rows known stand side by side, in the same order, saying the same, with none left out and none between them. A
// page may begin with rows of the one before it, when rows came meanwhile and moved them there.
//
// The first reading, down to the dispatch and on to the beginning, makes the list. A page that was moved up meanwhile
// leaves a row out of it, and nothing in that reading shows it. So there is another one (again), which adds nothing to the
// list: what it finds has to be the list, but for rows that came since, on top of all that was known. A row that both
// left out, at the same place, is not seen; nor is one the service never gives.
//
// That reading begins with the first receipt's page, since whose the task is takes no more. What the files are made of may
// be newer: so the rows down to the dispatch are read over as well (over) before the channel is said to be read whole.
type duetTrace struct {
	said   []string       // by its place, what the row says
	at     map[string]int // the place of a row
	pages  []duetStart    // of the first reading
	next   int            // the place whose row has to come now
	first  int            // the place this reading has to have begun at, at the latest
	upto   int            // it is over once next is this; 0: at the end
	begun  bool           // this reading has met a row known
	above  bool           // and before it one that is not
	torn   bool           // a page did not fit: there is no one list to decide by
	sealed bool           // the first reading is over
}

// duetStart is where a page of the first reading began.
type duetStart struct {
	cursor string
	place  int
}

const duetRowLen, duetSaidLen = 12, 16

// duetSeenRow is a row as duetTrace knows it (as the page has it, duetDeliveryScanJS).
func duetSeenRow(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:duetRowLen]
}

func (t *duetTrace) read(cursor, rows string) {
	const width = duetRowLen + duetSaidLen
	if t.at == nil {
		t.at, t.begun = map[string]int{}, true
	}
	t.torn = t.torn || len(rows)%width != 0
	for i := 0; i+width <= len(rows) && !t.done(); i += width {
		row, said := rows[i:i+duetRowLen], rows[i+duetRowLen:i+width]
		place, known := t.at[row]
		switch {
		case !known && !t.begun:
			t.above = true
		case !known && !t.sealed && t.next == len(t.said): // further back than any
			place = t.next
			t.at[row] = place
			t.said = append(t.said, said)
			t.next++
		case !known: // between two that stood side by side, or after the end
			t.torn = true
		case t.said[place] != said:
			t.torn = true
		case !t.begun:
			t.torn = t.torn || place > t.first || (t.above && place > 0)
			t.begun, t.next = true, place+1
		case place == t.next:
			t.next++
		case place == t.next-1: // the same row once more
		case place < t.next && i == 0:
			t.next = place + 1
		default: // moved, or those before it are gone
			t.torn = true
		}
		if i == 0 && !t.sealed {
			t.pages = append(t.pages, duetStart{cursor, place})
		}
	}
}

// again begins another reading, which has to take in the row given and all that is further back. It answers the cursor
// of the page that row was on.
func (t *duetTrace) again(row string) (cursor string) {
	t.sealed, t.begun, t.above, t.next = true, false, false, 0
	t.first = t.at[duetSeenRow(row)]
	for _, p := range t.pages {
		if p.place <= t.first {
			cursor = p.cursor
		}
	}
	return cursor
}

// over begins a reading of the rows from the newest known one down to the row given.
func (t *duetTrace) over(row string) {
	t.sealed, t.begun, t.above, t.torn, t.next, t.first, t.upto = true, false, false, false, 0, 0, t.at[duetSeenRow(row)]+1
}

// done says a reading that ends with a certain row has come to it.
func (t *duetTrace) done() bool { return t.upto > 0 && t.next >= t.upto }

// duetSpan is the row a decision has to be read again from: the first receipt since the dispatch, or the dispatch itself.
func duetSpan(marks []duetMark, dispatch string) (from string) {
	from = dispatch
	for _, m := range marks {
		if m.K != "" && m.R == dispatch {
			break
		}
		if m.K == "t" {
			from = m.R
		}
	}
	return from
}

// duetOwner decides from the channel's marks, newest first, whether the task is the dispatch's: the dispatch is the
// signed-in person's own message, known to be by its sender's id, and the task's first receipt follows it with no other
// message of a person between, nor a row that may be one or an older receipt. It answers why it cannot
// be proven, "" when nothing speaks against it. That the rows contradict each other in their order comes first, then whatever they would show.
//
// near looks no further back than the dispatch, and then "" proves nothing yet: for that the marks have to reach the
// conversation's beginning, every row there understood. Only that shows that no older receipt exists.
//
// created is when the tasks list says the task was made. What the service means by it is not verified, so it proves
// nothing and spares no reading. Surely before the dispatch, it is an older round's; surely after the task's own first
// receipt, it contradicts that, and nothing is proven while it does.
func duetOwner(marks []duetMark, dispatch string, created duetTime, near bool) (refusal string) {
	d, first := -1, -1
	for i, m := range marks {
		switch {
		case m.K != "" && m.R == dispatch:
			d = i
		case m.K == "t":
			first = i // the oldest one stands
		}
	}
	if d < 0 {
		return provider.DeliveryNoDispatch
	}
	at := duetTimeOf(marks[d].At)
	if !duetInOrder(marks) {
		return provider.DeliveryOrderUnclear
	}
	switch {
	case marks[d].K == "a":
		return provider.DeliveryNotDispatch
	case marks[d].K == "x":
		return provider.DeliveryNoAuthor
	case !marks[d].Me:
		return provider.DeliveryOtherSender
	}
	if created.before(at) {
		return provider.DeliveryEarlierRound
	}
	if first > d {
		// Said to be older by its place alone, it is not proven here, but no sign of the contrary either.
		if duetOlder(marks[first], marks[d]) {
			return provider.DeliveryEarlierRound
		}
		return provider.DeliveryOrderUnclear
	}
	unclear := func(m duetMark) bool { return m.K == "x" }
	if slices.ContainsFunc(marks[first+1:d], unclear) {
		return provider.DeliveryUnclearRow
	}
	if first < 0 {
		return provider.DeliveryNotLinked
	}
	between := func(m duetMark) bool { return m.K == "u" }
	if slices.ContainsFunc(marks[first+1:d], between) {
		if slices.ContainsFunc(marks[first+1:d], func(m duetMark) bool {
			return between(m) && duetOlder(marks[d], m) && duetOlder(m, marks[first])
		}) {
			return provider.DeliveryOtherDispatch
		}
		return provider.DeliveryOrderUnclear
	}
	// The list has the receipt after the dispatch, and nothing speaks against it. Something has to speak at all: a number
	// or a time that both have. That they are the same will do.
	if !(marks[d].S > 0 && marks[first].S > 0) && (at.from.IsZero() || duetTimeOf(marks[first].At).from.IsZero()) {
		return provider.DeliveryOrderUnclear
	}
	if duetTimeOf(marks[first].At).before(created) {
		return provider.DeliveryOrderUnclear // it answered before it was made
	}
	if !near && slices.ContainsFunc(marks[d+1:], unclear) { // it may be an older receipt
		return provider.DeliveryUnclearRow
	}
	return ""
}

// duetInOrder says nothing the rows say of when they came speaks against their place in the list, which is newest first:
// no row, however far down, is surely newer than any before it, by its time or by the service's number. Each is held
// against the least of all that went before, so rows without a time, with a coarse one, or blanked as read twice hide
// nothing between their neighbours. As numbers and times are both held to the list, they cannot differ either.
func duetInOrder(marks []duetMark) bool {
	var ended time.Time // the earliest end of any time so far
	number := int64(0)  // the least number so far
	for _, m := range marks {
		if m.K == "" {
			continue
		}
		if at := duetTimeOf(m.At); !at.from.IsZero() {
			if !ended.IsZero() && !ended.After(at.from) {
				return false
			}
			if ended.IsZero() || at.to.Before(ended) {
				ended = at.to
			}
		}
		if m.S > 0 {
			if number > 0 && m.S >= number {
				return false
			}
			number = m.S
		}
	}
	return true
}

// duetTime is a time as far as the service writes it out: some moment from from until to. The zero one is none.
type duetTime struct{ from, to time.Time }

var duetTimeRe = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.(\d{1,9}))?(?:Z|[+-]\d\d:\d\d)$`)

func duetTimeOf(s string) duetTime {
	m := duetTimeRe.FindStringSubmatch(s)
	t, err := time.Parse(time.RFC3339Nano, s)
	if m == nil || err != nil {
		return duetTime{}
	}
	unit := time.Second
	for range m[1] {
		unit /= 10
	}
	return duetTime{t, t.Add(unit)}
}

// before says a is surely earlier than b: not when either is none, nor when they may be the same or the other way round.
func (a duetTime) before(b duetTime) bool {
	return !a.from.IsZero() && !b.from.IsZero() && !a.to.After(b.from)
}

// duetOlder says a is surely the older row: by the service's own numbers, or by the times where it gives none, and
// never when the two contradict each other.
func duetOlder(a, b duetMark) bool {
	x, y := duetTimeOf(a.At), duetTimeOf(b.At)
	if a.K == "" || b.K == "" || y.before(x) {
		return false
	}
	if a.S > 0 && b.S > 0 {
		return a.S < b.S
	}
	return x.before(y)
}

// duetShared is the mark (an index, newest first; -1 none) after which a plain message may be another task's: the oldest
// later dispatch that started one, or the dispatch itself when one from before it was still at work. That one was is known
// by a receipt since the dispatch, or by its last one before, unless that gives a status and not one of a task at work
// (provider.TaskActive). A task first heard of since the dispatch with no later message before it is another of this
// dispatch or one of an earlier: its messages may be anywhere since, too.
func duetShared(marks []duetMark, dispatch string) int {
	d := slices.IndexFunc(marks, func(m duetMark) bool { return m.K != "" && m.R == dispatch })
	oldest, newest := map[string]int{}, map[string]int{}
	for i, m := range marks {
		if m.K != "o" {
			continue
		}
		if _, met := newest[m.O]; !met {
			newest[m.O] = i
		}
		oldest[m.O] = i
	}
	at := -1
	for task, i := range oldest {
		if i > d {
			if n := newest[task]; n < d || marks[n].St == "" || provider.TaskActive(marks[n].St) {
				return d
			}
			continue
		}
		from := d
		for j := i + 1; j < d; j++ {
			if marks[j].K == "u" {
				from = j
				break
			}
		}
		at = max(at, from)
	}
	return at
}

// duetDeliveryWords are the reasons a listing script gives (__dlWhy).
var duetDeliveryWords = map[string]bool{"auth": true, "forbidden": true, "not_found": true, "gone": true, "rate_limited": true}

func duetDeliveryWord(why string) string {
	if duetDeliveryWords[why] {
		return why
	}
	return "upstream"
}

// duetBeen notes the cursors a script read, and says whether one of them was read by an earlier script of the same
// walk: the list then leads in a circle. The first is where the script started, the earlier one's next.
func duetBeen(cursors map[string]bool, been []string) (circle bool) {
	for i, c := range been {
		circle = circle || (i > 0 && cursors[c])
		cursors[c] = true
	}
	return circle
}

var duetSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9]{1,80}$`)

// duetDeliveryError is a delivery script's error word as an error: what concerns this task alone is a
// provider.DeliveryRefused, which says nothing about the account's health.
func duetDeliveryError(msg string) error {
	switch msg {
	case "":
		return nil
	case "forbidden", "gone", "not_found", provider.DeliveryLoginChanged:
		return provider.DeliveryRefused{Reason: msg}
	case "rate_limited":
		return dotsReadError("http 429")
	}
	return dotsReadError(msg)
}

// duetLost says a source was closed to the person signed in, by why its first page, or any, could not be had. The service may
// say there is no such thing to one who has lost it.
func duetLost(why string) bool {
	return why == "auth" || why == "forbidden" || why == "not_found" || why == "gone"
}

// duetDeliveryRun runs a script that has to have ended before ctx's deadline, the one more try of Adapter.run's included.
// errDuetDeliveryTime says it was not begun or not waited for, as the time was up; a caller that went away is no such case.
func duetDeliveryRun(ctx context.Context, a *Adapter, credential, pre, op, body string, args map[string]any, out any) error {
	args["op"] = op
	script := duetScriptPre(duetOrigin+"/duet", args, pre, claudePrelude+duetDeliveryPrelude+body)
	end, bounded := ctx.Deadline()
	if !bounded {
		return a.run(ctx, credential, script, out)
	}
	end = end.Add(-duetDeliverySlack)
	late := func() bool { return !errors.Is(ctx.Err(), context.Canceled) && time.Until(end) < duetDeliveryLeast }
	if late() {
		return errDuetDeliveryTime
	}
	err := a.runUntil(ctx, credential, script, out, end)
	if err != nil && late() {
		return errDuetDeliveryTime
	}
	return err
}

func (duetSite) recheckDelivery(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, from provider.DeliveryOrigin) error {
	// The conversation asked about is the one it was read from, wherever the main chat leads now.
	ch, main := duetChannel(session)
	if from.Channel == "" || from.Login == "" || (!main && from.Channel != ch) || (from.Session != "" && !duetSessionIDRe.MatchString(from.Session)) {
		return &provider.Error{Code: provider.CodeNotFound}
	}
	var p struct {
		Error   string `json:"error"`
		Who     string `json:"who"`
		Failed  string `json:"failed"`
		Session string `json:"session"`
	}
	if err := duetDeliveryRun(ctx, a, credential, "", "login", duetDeliveryLoginJS, map[string]any{"chan": from.Channel, "main": false, "sid": from.Session}, &p); errors.Is(err, errDuetDeliveryTime) {
		return provider.DeliveryRefused{Reason: provider.DeliveryNoRecheck}
	} else if err != nil {
		return err
	}
	if err := duetDeliveryError(p.Error); err != nil {
		return err
	}
	switch {
	case p.Who == "":
		return &provider.Error{Code: provider.CodeBadResponse}
	case p.Who != from.Login: // said before anything the other person may not see
		return provider.DeliveryRefused{Reason: provider.DeliveryLoginChanged}
	case p.Failed != "":
		return duetDeliveryError(p.Failed)
	case from.Session == "" || p.Session == "" || (p.Session == "empty" && from.Empty):
		return nil
	case duetLost(p.Session):
		return provider.DeliveryRefused{Reason: provider.DeliverySessionClosed}
	}
	return provider.DeliveryRefused{Reason: provider.DeliverySessionUnsure}
}

// duetReading is one readDelivery.
type duetReading struct {
	ctx        context.Context
	a          *Adapter
	credential string
	q          provider.DeliveryQuery
	ch, pre    string // the channel; "" before the first script found the main chat's, which pre does
	main       bool
	started    time.Time
	out        provider.DeliveryRead

	channel, own duetDeliveryList
	listedAt     map[string]int // how many marks are newer than a message of the channel
	marks        []duetMark
	trace        duetTrace
	sessions     []string
	skipped      int
	unknown      int
	badLink      bool
	answered     bool // the last script asked for came back, or was not run at all
	astray       bool // the timeline's cursors did not lead to an end
}

// run runs one script, when the read is still allowed, into p. The same person has to be signed in in all of them.
func (r *duetReading) run(op, body string, args map[string]any, p any, who *string, fault *string) error {
	r.answered = true
	if r.q.Allowed != nil {
		if err := r.q.Allowed(); err != nil {
			return err
		}
	}
	args["chan"], r.answered = r.ch, false
	if err := duetDeliveryRun(r.ctx, r.a, r.credential, r.pre, op, body, args, p); err != nil {
		return err
	}
	r.answered = true
	if *fault != "" {
		return duetDeliveryError(*fault)
	}
	if *who == "" {
		return &provider.Error{Code: provider.CodeBadResponse}
	}
	if r.out.From.Login == "" {
		r.out.From.Login = *who
	}
	if r.out.From.Login != *who {
		return provider.DeliveryRefused{Reason: provider.DeliveryLoginChanged}
	}
	return nil
}

func (r *duetReading) late() bool { return time.Since(r.started) > duetDeliveryScanTime }

// learn takes what a page says of the task.
func (r *duetReading) learn(p duetDeliveryPage) {
	r.badLink = r.badLink || p.BadLink
	for _, f := range p.Files {
		if !slices.Contains(r.out.Files, f) && len(r.out.Files) < 64 {
			r.out.Files = append(r.out.Files, f)
		}
	}
	for _, id := range p.Sessions {
		if duetSessionIDRe.MatchString(id) && !slices.Contains(r.sessions, id) {
			r.sessions = append(r.sessions, id)
		}
	}
}

// lacks says a source was not read whole.
func (r *duetReading) lacks(source, why string) {
	for i := range r.out.Scans {
		if r.out.Scans[i].Source == source {
			r.out.Scans[i].Lacks(true, why)
		}
	}
}

// walk goes back through the channel from cur: "down" to the dispatch's page, and then rest is the cursor after it;
// "back" on from there, or "again" over what was read, to the beginning. end says it got there. "over" goes from the
// newest row down to the dispatch (duetTrace.over), and trace.done says whether it did.
func (r *duetReading) walk(mode, cur string, cursors map[string]bool) (rest string, end bool, err error) {
	down := mode == "down"
	for first := true; ; first = false {
		var p duetDeliveryPage
		if err := r.run("scan", duetDeliveryScanJS, map[string]any{"main": r.main && r.ch == "", "task": r.q.TaskID, "dispatch": r.q.DispatchID,
			"mode": mode, "cur": cur, "pages": duetDeliveryPages, "listed": duetDeliveryListed, "marks": duetDeliveryMarks, "rows": duetDeliveryRows}, &p, &p.Who, &p.Error); errors.Is(err, errDuetDeliveryTime) {
			if down {
				return "", false, provider.DeliveryRefused{Reason: provider.DeliveryScanLimit}
			}
			return "", false, nil // as far as it got
		} else if err != nil {
			return "", false, err
		}
		if p.Chan == "" {
			return "", false, &provider.Error{Code: provider.CodeBadResponse}
		}
		// Reading is not allowed any more, or at its first page there is no such channel, which is what the service may also
		// say to one who has lost it. A later page that is not there may only have lost its cursor.
		if p.Failed == "auth" || p.Failed == "forbidden" || (mode == "over" && first && len(p.Been) == 1 && duetLost(p.Failed)) {
			return "", false, duetDeliveryError(p.Failed)
		}
		r.ch, r.pre = p.Chan, ""
		if down {
			for _, row := range p.Texts {
				if _, seen := r.listedAt[row.ID]; !seen {
					r.listedAt[row.ID] = len(r.marks) + row.M
				}
			}
			r.channel.add(p, "", len(r.marks))
			r.learn(p)
			r.out.TaskStatus = cmp.Or(r.out.TaskStatus, p.Status)
			r.skipped, r.unknown = r.skipped+p.Skipped, r.unknown+p.Unknown
		}
		r.marks = append(r.marks, p.Marks...)
		bad := p.Bad || duetBeen(cursors, p.Been)
		r.astray = r.astray || bad
		for i, rows := range p.Rows {
			if i < len(p.Been) {
				r.trace.read(p.Been[i], rows)
			}
		}
		over := r.late() || len(r.trace.said) >= duetDeliveryTrace
		switch {
		case down && p.Found != "":
			return p.Next, p.Next == "" && !bad, nil
		case down && p.Failed != "":
			return "", false, duetDeliveryError(p.Failed)
		case down && bad:
			return "", false, provider.DeliveryRefused{Reason: provider.DeliveryBadCursor}
		case down && p.Next == "":
			return "", false, provider.DeliveryRefused{Reason: provider.DeliveryNoDispatch}
		case down && over:
			return "", false, provider.DeliveryRefused{Reason: provider.DeliveryScanLimit}
		case r.trace.done(), mode == "over" && r.trace.torn, p.Failed != "", bad:
			return "", false, nil
		case p.Next == "":
			return "", true, nil
		case over:
			return "", false, nil
		}
		cur = p.Next
	}
}

// task reads the task from the tasks lists. Its link may name a session of its own, and it says when the task was made.
func (r *duetReading) task() (created duetTime, err error) {
	var t duetDeliveryPage
	if err := r.run("task", duetDeliveryTaskJS, map[string]any{"main": r.main, "task": r.q.TaskID}, &t, &t.Who, &t.Error); err != nil {
		return created, err
	}
	r.learn(t)
	if t.StatusConflict {
		r.out.TaskStatus = ""
	} else {
		r.out.TaskStatus = cmp.Or(t.Status, r.out.TaskStatus)
	}
	scan := provider.DeliveryScan{Source: provider.DeliveryTasks, State: provider.ScanComplete}
	switch {
	case t.Found != "":
		scan.Lacks(t.Bad || t.StatusConflict, "changed")
	case t.Failed != "":
		scan.State, scan.Reasons = provider.ScanUnavailable, []string{duetDeliveryWord(t.Failed)}
	default:
		scan.Lacks(true, "not_listed")
	}
	r.out.Scans = append(r.out.Scans, scan)
	return duetTimeOf(t.At), nil
}

// prove is nil when the task is the dispatch's, and the dispatch the signed-in person's. The first look refuses what its
// rows show already; to prove anything the whole conversation is read to its beginning, and once more from the first
// receipt on, and has to be the same list.
func (r *duetReading) prove() (at duetTime, err error) {
	refuse := func(why string) (duetTime, error) { return duetTime{}, provider.DeliveryRefused{Reason: why} }
	read := map[string]bool{} // the cursors of the first reading
	rest, end, err := r.walk("down", "", read)
	if err != nil {
		return at, err
	}
	scan := provider.DeliveryScan{Source: provider.DeliveryChannel, State: provider.ScanComplete}
	scan.Lacks(r.channel.full, "limit")
	scan.Lacks(r.skipped > 0, "unreadable")
	scan.Lacks(r.unknown > 0, "unrecognized")
	r.out.Scans = append(r.out.Scans, scan)
	created, err := r.task()
	if errors.Is(err, errDuetDeliveryTime) {
		return refuse(provider.DeliveryUnconfirmed) // the rest of the proof takes longer than this
	}
	if err != nil {
		return at, err
	}
	if r.trace.torn { // whatever the rows seem to show
		return refuse(provider.DeliveryOrderUnclear)
	}
	duetOnce(r.marks)
	if why := duetOwner(r.marks, r.q.DispatchID, created, true); why != "" {
		return refuse(why)
	}
	if rest != "" {
		if _, end, err = r.walk("back", rest, read); err != nil {
			return at, err
		}
		duetOnce(r.marks)
	}
	twice := false
	if end && !r.trace.torn {
		if _, twice, err = r.walk("again", r.trace.again(duetSpan(r.marks, r.q.DispatchID)), map[string]bool{}); err != nil {
			return at, err
		}
	}
	switch {
	case r.trace.torn, twice && r.trace.next < len(r.trace.said): // two readings, two lists; or the second ended early
		return refuse(provider.DeliveryOrderUnclear)
	case !twice && r.astray:
		return refuse(provider.DeliveryBadCursor)
	case !twice: // stopped short of what it was to confirm
		return refuse(provider.DeliveryUnconfirmed)
	}
	if why := duetOwner(r.marks, r.q.DispatchID, created, false); why != "" {
		return refuse(why)
	}
	d := slices.IndexFunc(r.marks, func(m duetMark) bool { return m.K != "" && m.R == r.q.DispatchID })
	return duetTimeOf(r.marks[d].At), nil
}

// session lists the messages of the task's own session since the dispatch.
func (r *duetReading) session(since duetTime) error {
	scan := provider.DeliveryScan{Source: provider.DeliveryTaskSession, State: provider.ScanNotLinked}
	defer func() { r.out.Scans = append(r.out.Scans, scan) }()
	none := func(why string) error {
		scan.State, scan.Reasons = provider.ScanUnavailable, []string{why}
		return nil
	}
	switch {
	case len(r.sessions) > 1:
		return none("ambiguous")
	case len(r.sessions) == 0 && r.badLink:
		return none("unsupported_link")
	case len(r.sessions) == 0:
		return nil
	case since.from.IsZero():
		return none("no_time")
	}
	scan.State = provider.ScanComplete
	cur, cursors, events := "", map[string]bool{}, 0
	for {
		var p duetDeliveryPage
		if err := r.run("events", duetDeliveryEventsJS, map[string]any{"sid": r.sessions[0], "since": since.from.UnixMilli(), "cur": cur,
			"pages": duetDeliveryPages, "listed": duetDeliveryListed}, &p, &p.Who, &p.Error); errors.Is(err, errDuetDeliveryTime) {
			scan.Lacks(true, "time")
			if cur == "" {
				scan.State = provider.ScanUnavailable
			}
			break
		} else if err != nil {
			return err
		}
		events += p.Count
		r.own.add(p, r.sessions[0], 0)
		scan.Lacks(p.Timeless > 0, "no_time")
		scan.Lacks(p.Skipped > 0, "unreadable")
		scan.Lacks(p.Unknown > 0, "unrecognized")
		if p.Failed != "" {
			scan.Lacks(true, duetDeliveryWord(p.Failed))
			if cur == "" && len(p.Been) <= 1 {
				scan.State = provider.ScanUnavailable
			}
			break
		}
		bad := p.Bad || duetBeen(cursors, p.Been)
		scan.Lacks(bad, "bad_cursor")
		if p.Next == "" || bad {
			r.out.From.Empty = events == 0 && !bad
			break
		}
		if r.late() {
			scan.Lacks(true, "limit")
			break
		}
		cur = p.Next
	}
	if scan.State != provider.ScanUnavailable { // else nothing of it was read, and nothing has to be open later
		r.out.From.Session = r.sessions[0]
	}
	scan.Lacks(r.own.full, "limit")
	scan.Lacks(r.own.conflict, "changed")
	scan.Lacks(r.badLink, "unsupported_link") // the task led somewhere else as well
	return nil
}

func (duetSite) readDelivery(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, q provider.DeliveryQuery) (provider.DeliveryRead, error) {
	none := provider.DeliveryRead{}
	ch, main := duetChannel(session)
	if (ch == "" && !main) || !duetTaskIDRe.MatchString(q.TaskID) || q.DispatchID == "" {
		return none, &provider.Error{Code: provider.CodeNotFound}
	}
	r := &duetReading{ctx: ctx, a: a, credential: credential, q: q, ch: ch, main: main, started: time.Now(), listedAt: map[string]int{}}
	if ch == "" {
		r.pre = fmt.Sprintf(duetMainChanJS, sitePrelude, duetPrelude)
	}
	ctx, cancel := context.WithDeadline(ctx, r.started.Add(duetDeliveryTime)) // or the caller's, when that is earlier
	defer cancel()
	r.ctx = ctx
	at, err := r.prove()
	if err != nil {
		return none, err
	}
	r.out.From.Channel = r.ch
	s := duetShared(r.marks, q.DispatchID)
	for i := range r.channel.texts {
		r.channel.texts[i].shared = r.listedAt[r.channel.texts[i].ID] <= s
	}
	if err := r.session(at); err != nil {
		return none, err
	}
	if r.trace.over(q.DispatchID); !r.late() {
		if _, _, err := r.walk("over", "", map[string]bool{}); err != nil {
			return none, err
		}
	}
	if r.trace.torn || r.trace.above { // rows moved, or more has come and is not listed
		r.lacks(provider.DeliveryChannel, "changed")
	}
	if !r.trace.torn && !r.trace.done() {
		r.lacks(provider.DeliveryChannel, provider.DeliveryUnconfirmed)
	}
	if err := r.fetch(); err != nil {
		return none, err
	}
	return r.out, nil
}

// fetch takes the listed messages' bytes, short ones first: a long one must not keep the others back. A message is kept
// whole or not at all. The time being up, or the service being busy or failing, leaves what was read, and says so; when
// it cannot be told who is signed in, or a source is closed to that person, nothing is handed on, whatever was read
// before it.
func (r *duetReading) fetch() error {
	want := slices.Concat(r.own.texts, r.channel.texts)
	slices.SortStableFunc(want, func(a, b duetDeliveryText) int { return cmp.Compare(a.Bytes, b.Bytes) })
	got := make([][]byte, len(want))
	stop := func(next int, why string) error {
		r.out.Pending, r.out.PendingWhy = len(want)-next, why
		for _, t := range want[next:] {
			r.lacks(t.source(), why)
		}
		return nil
	}
	for next := 0; next < len(want); {
		if time.Since(r.started) > duetDeliveryTime {
			return stop(next, "time")
		}
		type ask struct {
			I   int    `json:"i"`
			SID string `json:"sid"`
			ID  string `json:"id"`
			Cur string `json:"cur"`
			Off int    `json:"off"`
			Sum string `json:"sum"`
		}
		var asks []ask
		for i, room := next, duetDeliveryPart; i < len(want) && room > 0; i++ {
			asks = append(asks, ask{i, want[i].sid, want[i].ID, want[i].cur, len(got[i]), want[i].SHA256})
			room -= want[i].Bytes - len(got[i])
		}
		var f struct {
			Error  string `json:"error"`
			Who    string `json:"who"`
			Failed string `json:"failed"`
			Parts  []struct {
				I    int    `json:"i"`
				Gone bool   `json:"gone"`
				Data string `json:"data"`
			} `json:"parts"`
		}
		if err := r.run("fetch", duetDeliveryFetchJS, map[string]any{"want": asks, "part": duetDeliveryPart}, &f, &f.Who, &f.Error); errors.Is(err, errDuetDeliveryTime) {
			return stop(next, "time")
		} else if err != nil {
			if next == 0 || r.ctx.Err() != nil || r.answered {
				return err
			}
			return stop(next, "browser") // who it is, is asked once more before anything is let out
		}
		if duetLost(f.Failed) {
			return duetDeliveryError(f.Failed)
		}
		before, had := next, len(got[next])
		for _, p := range f.Parts {
			if p.I != next || next >= len(want) {
				break
			}
			b, derr := base64.StdEncoding.DecodeString(p.Data)
			t := want[next]
			if derr != nil || p.Gone || len(got[next])+len(b) > t.Bytes || (len(b) == 0 && len(got[next]) < t.Bytes) {
				r.lacks(t.source(), "changed")
				next++
				continue
			}
			got[next] = append(got[next], b...)
			if len(got[next]) < t.Bytes {
				break
			}
			if sum := sha256.Sum256(got[next]); hex.EncodeToString(sum[:]) == t.SHA256 {
				r.out.Texts = append(r.out.Texts, provider.DeliveryText{Source: t.source(), MessageID: t.ID, SHA256: t.SHA256, Body: got[next], Shared: t.shared})
			} else {
				r.lacks(t.source(), "changed")
			}
			next++
		}
		if f.Failed != "" {
			if next == 0 {
				return duetDeliveryError(f.Failed)
			}
			return stop(next, duetDeliveryWord(f.Failed))
		}
		if next == before && len(got[next]) == had {
			return &provider.Error{Code: provider.CodeBadResponse}
		}
	}
	return nil
}
