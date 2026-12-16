package browser

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// The sites below replace the generic DOM scripts, whose selectors no longer matched the pages (2026-11): Muse's
// send button selector matched three buttons and its message selector the whole log, Claude Duet's composer is a
// textarea and its rows are div[role=article]. Each send is reported sent only once the owner's message reads back
// from the page or the site's own API; otherwise it is unconfirmed, as Dots does.

// sitePrelude defines helpers inside the page: __norm(text) and __fit(messages, budget), which keeps the newest
// messages within a byte budget (browser.run answers at most 60000 bytes), marking a newest message too long for it
// truncated (fitJS).
const sitePrelude = fitJS + `
const __norm = t => String(t || "").replace(/\s+/g, " ").trim();
const __fit = (all, budget) => __fitBudget(all, budget).messages;
`

// siteMessage is one message a site script read.
type siteMessage struct {
	ID        string `json:"id"`
	Role      string `json:"role"` // user | assistant
	Text      string `json:"text"`
	CreatedAt string `json:"created_at,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`  // the text is the beginning of a longer one (fitJS)
	FullChars int    `json:"full_chars,omitempty"` // the whole text's length in UTF-16 code units
}

// siteMessagesPage converts a site script's messages, oldest first, to a RemotePage.
func siteMessagesPage(msgs []siteMessage) provider.RemotePage {
	out := make([]provider.RemoteMessage, 0, len(msgs))
	for i, m := range msgs {
		if m.ID == "" || strings.TrimSpace(m.Text) == "" {
			continue
		}
		role := protocol.RoleAssistant
		if m.Role == "user" {
			role = protocol.RoleUser
		}
		ms := parseTimeMs(m.CreatedAt)
		pos := int64(i + 1)
		if ms > 0 {
			pos = ms
		}
		out = append(out, provider.RemoteMessage{
			ExternalID:   m.ID,
			Role:         role,
			Blocks:       []protocol.Block{{Type: "text", Text: m.Text, Truncated: m.Truncated, FullChars: m.FullChars}},
			CreateTimeMs: ms,
			Position:     pos,
		})
	}
	return provider.RemotePage{Messages: out}
}

// siteScript is a node-side script: it opens gotoURL (unless the tab is on a loaded page matching stay, openJS),
// defines ARGS, and runs body (which has page in scope and returns its answer). In-page code defines sitePrelude
// itself.
func siteScript(gotoURL, stay string, args any, body string) string {
	a, _ := json.Marshal(args)
	if args == nil {
		a = []byte("{}")
	}
	return fmt.Sprintf(`
const ARGS = %s;
`, a) + openJS(gotoURL, stay) + body + "\n"
}

// sendOutcome turns a send script's answer into a SendResult.
func sendOutcome(err error, errMsg string, sent bool, id string) (provider.SendResult, error) {
	if err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	if errMsg == "auth" {
		return provider.SendResult{}, dotsError(errMsg)
	}
	if !sent {
		code := provider.CodeUpstreamError
		if errMsg != "" {
			code = provider.CodeOf(dotsError(errMsg))
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: code}, nil
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: id}, nil
}

func clampLimit(limit, max int) int {
	if limit <= 0 || limit > max {
		return max
	}
	return limit
}

// ---------------------------------------------------------------------------------------------------------------
// Claude Duet (claude.ai/duet): one session per channel. The page reads through claude.ai's /v1/code API with its
// own cookies (and an anthropic-version header):
//   - /v1/code/channel-groups: 200 for an account with Duet.
//   - /v1/code/channels/<chan>/timeline?limit=N: {data: [{id, body, created_at, author_account_id |
//     author_agent_id, seq}], next_cursor}, newest first. A body that is JSON ({"kind":"activity"…}, {"card":…}) is
//     a tool activity or card, not a message.
// The channel list comes from the page's sidebar (a[href^="/duet/chan_"]): the channels endpoint answers nothing
// for the owner's own channels.
//
// The main chat is Duet's own, at claude.ai/duet (the sidebar's "Everything", composer "Message Claude Duet"): a
// channel of its own (template "aibo") that the sidebar does not link. The page loading /duet asks for its tasks
// (/v1/code/aibo/channels/<chan>/tasks), which names it; /v1/code/channels/<chan> says its template. It is the
// session "main" (its channel in the session's ref "chan"); every sidebar channel is a side chat of it.

type duetSite struct{}

const duetOrigin = "https://claude.ai"
const duetComposerSel = `textarea[data-cds="ChatComposerEditor"]`
const duetSendSel = `button[aria-label="Send"], button[aria-label="发送"]`

const duetPrelude = `
const __api = async (path) => {
  const r = await fetch(path, { credentials: "include", headers: { "anthropic-version": "2023-06-01" } });
  if (r.status === 401 || r.status === 403) throw new Error("auth");
  if (!r.ok) throw new Error("http " + r.status);
  return r.json();
};
// __duetMain is the main chat's channel, named by the requests a page at /duet made ("" when none did).
// keep leaves the page's resource timings for a later read (a read that only peeks at the main chat).
const __duetMain = async (keep) => {
  const ids = [];
  for (const e of performance.getEntriesByType("resource")) {
    const m = String(e.name).match(/\/v1\/code\/aibo\/channels\/(chan_[A-Za-z0-9]+)\//);
    if (m && !ids.includes(m[1])) ids.push(m[1]);
  }
  if (!keep && ids.length > 0 && typeof performance.clearResourceTimings === "function") {
    performance.clearResourceTimings();
  }
  for (const id of ids) {
    try {
      const c = await __api("/v1/code/channels/" + encodeURIComponent(id));
      if (c && c.channel && c.channel.template === "aibo") return id;
    } catch (e) {
      // A channel that does not answer is not the main one; a refused page is signed out.
      if (String(e.message) === "auth") throw e;
    }
  }
  return "";
};
// __duetLinks are the http(s) links in v (a card, a task), depth-first, at most 8.
const __duetLinks = (v, out = [], depth = 0) => {
  if (out.length >= 8 || depth > 4 || v == null) return out;
  if (typeof v === "string") {
    for (const m of v.match(/https?:\/\/[^\s"'<>)\]]+/g) || []) if (!out.includes(m) && out.length < 8) out.push(m);
  } else if (Array.isArray(v)) {
    for (const x of v) __duetLinks(x, out, depth + 1);
  } else if (typeof v === "object") {
    for (const k of Object.keys(v)) __duetLinks(v[k], out, depth + 1);
  }
  return out;
};
const __duetStr = (o, keys) => {
  for (const k of keys) if (o && typeof o[k] === "string" && o[k].trim()) return o[k].trim();
  return "";
};
// __duetTask is a background task as a timeline card or the tasks endpoint gives it ({id, title, status, url}), null
// when v does not look like one.
const __duetTask = (v) => {
  if (!v || typeof v !== "object") return null;
  const t = (v.task && typeof v.task === "object") ? { ...v, ...v.task } : v;
  const id = __duetStr(t, ["task_id", "id", "uuid"]);
  const status = __duetStr(t, ["status", "state", "task_status", "phase"]).toLowerCase();
  const kind = __duetStr(t, ["type", "kind", "card_type"]).toLowerCase();
  if (!status || !(id || kind.includes("task"))) return null;
  if (id && !/task/i.test(id) && !kind.includes("task") && !v.task) return null;
  const links = __duetLinks(t);
  return { id: id || "", title: __duetStr(t, ["title", "name", "summary", "description"]).slice(0, 200), status,
    url: __duetStr(t, ["url", "link", "html_url", "task_url"]) || links[0] || "" };
};
// __duetCard is a card body's text: its title and text, and the links it carries ("" when it says nothing).
const __duetCard = (card) => {
  if (!card || typeof card !== "object") return "";
  const parts = [];
  const title = __duetStr(card, ["title", "name", "heading", "label"]);
  if (title) parts.push(title);
  const text = __duetStr(card, ["markdown", "text", "body", "content", "summary", "description", "message"]);
  if (text && text !== title) parts.push(text);
  const task = __duetTask(card);
  if (task && task.status) parts.push("状态: " + task.status);
  const links = __duetLinks(card).filter(u => !text.includes(u));
  if (links.length > 0) parts.push(links.join("\n"));
  return parts.length > 0 ? "[卡片] " + parts.join("\n") : "";
};
// __timelineRead reads a channel's timeline, newest first, page after page (next_cursor) until it has limit messages
// or 6 pages: tool activity rows count towards the endpoint's limit but are not messages, so one page of them must
// not hide a message posted before them. A card ({"card": …}, such as a background task's result) is a message of
// its own (its text and links); the tasks the cards name are answered too, newest state first.
const __timelineRead = async (chan, limit) => {
  const all = [], tasks = [], seen = new Set();
  let cursor = "";
  for (let page = 0; page < 6 && all.length < limit; page++) {
    let t;
    try {
      t = await __api("/v1/code/channels/" + encodeURIComponent(chan) + "/timeline?limit=" + limit +
        (cursor ? "&cursor=" + encodeURIComponent(cursor) : ""));
    } catch (e) {
      if (page === 0 || String(e.message) === "auth") throw e;
      break; // a later page that does not answer: what the first ones read stands
    }
    for (const m of (t.data || [])) {
      const body = String(m.body || "").trim();
      if (!body || seen.has(m.id)) continue;
      seen.add(m.id);
      let text = body;
      if (body.startsWith("{")) {
        let j = null;
        try { j = JSON.parse(body); } catch (e) {}
        if (j && typeof j === "object") {
          const task = j.card ? __duetTask(j.card) : (/task/i.test(String(j.kind || j.type || "")) ? __duetTask(j) : null);
          if (task) tasks.push(task);
          text = j.card ? __duetCard(j.card) : "";
          if (!text) continue; // tool activity ({"kind":"activity"…}) is not a message
        }
      }
      all.push({ id: m.id, role: m.author_account_id ? "user" : "assistant", text: text.slice(0, 8000), created_at: m.created_at || "" });
    }
    cursor = t.next_cursor || "";
    if (!cursor || (t.data || []).length === 0) break;
  }
  return { messages: all.slice(0, Math.max(limit, 1)).reverse(), tasks };
};
const __timeline = async (chan, limit) => (await __timelineRead(chan, limit)).messages;
// __duetTasks are the background tasks a channel started (GET /v1/code/aibo/channels/<chan>/tasks, and for a side
// channel the main chat's, kept to those naming this channel). null when no endpoint answered: unknown, not none.
const __duetTasks = async (chan, main) => {
  const read = async (c) => {
    try {
      const r = await __api("/v1/code/aibo/channels/" + encodeURIComponent(c) + "/tasks");
      const list = Array.isArray(r) ? r : (r && (r.data || r.tasks || r.items)) || [];
      return Array.isArray(list) ? list : [];
    } catch (e) {
      if (String(e.message) === "auth") throw e;
      return null;
    }
  };
  const own = await read(chan);
  let mainList = null;
  if (main && main !== chan) {
    mainList = await read(main);
    if (mainList) mainList = mainList.filter(t => t && JSON.stringify(t).includes(chan));
  }
  if (own === null && mainList === null) return null;
  return [...(own || []), ...(mainList || [])].map(t => __duetTask({ type: "task", ...t })).filter(Boolean);
};
`

// duetStay is a claude.ai page other than its sign-in, where the API answers from the page (openJS).
const duetStay = `^https://claude\.ai/(?!login)`

// duetScript runs body in a claude.ai page (in page, async, with sitePrelude, duetPrelude and ARGS), mapping a
// thrown error to {error}. It only calls the API from the page, so any signed-in claude.ai page will do.
func duetScript(gotoURL string, args any, body string) string {
	return duetScriptPre(gotoURL, args, "", body)
}

// duetScriptPre is duetScript with pre run node side first (duetMainChanJS).
func duetScriptPre(gotoURL string, args any, pre, body string) string {
	return siteScript(gotoURL, duetStay, args, pre+fmt.Sprintf(`
if (/\/login\b/.test(await page.url())) return { error: "auth" };
return await page.evaluate(async (ARGS) => {
%s
%s
  try {
%s
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, ARGS);
`, sitePrelude, duetPrelude, body))
}

func (duetSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	script := duetScript(duetOrigin+"/duet", nil, `
    const r = await fetch("/api/account", { credentials: "include" });
    if (r.status === 401 || r.status === 403) throw new Error("auth");
    const acct = r.ok ? await r.json() : null;
    if (!acct || !acct.uuid) throw new Error("auth");
    await __api("/v1/code/channel-groups");
    return { uuid: acct.uuid, name: acct.display_name || acct.full_name || "" };
`)
	var r struct {
		Error string `json:"error"`
		UUID  string `json:"uuid"`
		Name  string `json:"name"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemoteAccount{}, err
	}
	if err := dotsError(r.Error); err != nil {
		return provider.RemoteAccount{}, err
	}
	if r.UUID == "" {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	// Keyed by the computer, as the generic sites were, so an account paired before keeps its identity.
	cred, _ := ParseCredential(credential)
	return provider.RemoteAccount{ExternalAccountID: a.site.Provider + ":" + cred.MachineID, Alias: strings.TrimSpace(r.Name)}, nil
}

func (duetSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	// The sidebar is drawn after the page loads; wait for it before reading. The list is read from the page, not an
	// API, so the page is loaded fresh for it.
	script := siteScript(duetOrigin+"/duet", "", nil, fmt.Sprintf(`
if (/\/login\b/.test(await page.url())) return { error: "auth" };
await page.waitForFunction(() => !!document.querySelector('a[href^="/duet/chan_"]'), undefined, { timeout: 15000 }).catch(() => {});
await page.waitForFunction(() => performance.getEntriesByType("resource").some(e => /\/v1\/code\/aibo\/channels\/chan_/.test(e.name)), undefined, { timeout: 10000 }).catch(() => {});
return await page.evaluate(async () => {
%s
  try {
    const main = await __duetMain();
    let mainLast = "";
    if (main) {
      try {
        const t = await __api("/v1/code/channels/" + encodeURIComponent(main) + "/timeline?limit=1");
        mainLast = ((t.data || [])[0] || {}).created_at || "";
      } catch (e) {
        if (String(e.message) === "auth") throw e;
      }
    }
    const seen = new Set([main]);
    const chans = [];
    for (const el of document.querySelectorAll('a[href^="/duet/chan_"]')) {
      const m = (el.getAttribute('href') || '').match(/^\/duet\/(chan_[A-Za-z0-9]+)(?:$|[?#])/);
      if (!m || seen.has(m[1])) continue;
      seen.add(m[1]);
      // A room row (data-part="room-row") shows the channel's unread as its new-dot; a row drawn otherwise says
      // nothing about it.
      const row = el.getAttribute('data-part') === 'room-row';
      chans.push({ id: m[1], title: (el.innerText || '').trim().split('\n')[0] || m[1],
        unreadKnown: row, unread: row && !!el.querySelector('[data-part="new-dot"]') ? 1 : 0 });
      if (chans.length >= 30) break;
    }
    await Promise.all(chans.map(async c => {
      try {
        const t = await __api("/v1/code/channels/" + encodeURIComponent(c.id) + "/timeline?limit=1");
        c.last = ((t.data || [])[0] || {}).created_at || "";
      } catch (e) {
        if (String(e.message) === "auth") throw e;
        c.last = "";
      }
      if (c.unread > 0) {
        // The channel's own count (GET /v1/code/channels/<chan>: has_unread, unread_count), only for the unread ones.
        try {
          const ch = ((await __api("/v1/code/channels/" + encodeURIComponent(c.id))) || {}).channel || {};
          if (ch.has_unread === false) c.unread = 0;
          else c.unread = Math.max(1, parseInt(ch.unread_count, 10) || 1);
        } catch (e) {
          if (String(e.message) === "auth") throw e;
        }
      }
    }));
    return { main, mainLast, channels: chans };
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
});
`, duetPrelude))
	var r struct {
		Error    string `json:"error"`
		Main     string `json:"main"`
		MainLast string `json:"mainLast"`
		Channels []struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Last        string `json:"last"`
			Unread      int    `json:"unread"`
			UnreadKnown bool   `json:"unreadKnown"`
		} `json:"channels"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if err := dotsError(r.Error); err != nil {
		return nil, err
	}
	mainRef := map[string]string{"url": duetOrigin + "/duet"}
	if strings.HasPrefix(r.Main, "chan_") {
		mainRef["chan"] = r.Main
	}
	out := make([]provider.RemoteSession, 0, len(r.Channels)+1)
	out = append(out, provider.RemoteSession{
		ExternalID:     "main",
		Title:          a.site.Label,
		Kind:           protocol.KindMain,
		LastActivityMs: parseTimeMs(r.MainLast),
		CanSend:        true,
		Ref:            mainRef,
	})
	for _, c := range r.Channels {
		if c.ID == r.Main {
			continue
		}
		out = append(out, provider.RemoteSession{
			ExternalID:       c.ID,
			Title:            c.Title,
			Kind:             protocol.KindSide,
			ParentExternalID: "main",
			LastActivityMs:   parseTimeMs(c.Last),
			CanSend:          true,
			Ref:              map[string]string{"url": duetOrigin + "/duet/" + c.ID},
			Unread:           max(c.Unread, 0),
			UnreadKnown:      c.UnreadKnown,
		})
	}
	return out, nil
}

// clearUnread marks a sidebar channel read as Claude Duet does when the owner opens it: POST
// /v1/code/channels/<chan>/mark_read from the signed-in page. The main chat's unread is not read (the list's own
// load of /duet shows it), so it is not cleared either. Nothing is sent and the channel is untouched.
func (duetSite) clearUnread(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) error {
	ch, main := duetChannel(session)
	if main || !strings.HasPrefix(ch, "chan_") {
		return nil
	}
	var r struct {
		Error string `json:"error"`
	}
	script := duetScript(duetOrigin+"/duet", map[string]any{"chan": ch}, `
    const r = await fetch("/v1/code/channels/" + encodeURIComponent(ARGS.chan) + "/mark_read", { method: "POST",
      credentials: "include", headers: { "anthropic-version": "2023-06-01", "content-type": "application/json" }, body: "{}" });
    if (r.status === 401 || r.status === 403) throw new Error("auth");
    if (!r.ok) throw new Error("http " + r.status);
    return {};
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return err
	}
	return dotsError(r.Error)
}

// duetChannel is the channel a session reads and sends to: a sidebar channel's own id, or for the main chat the
// channel its ref names ("" when the ref does not: the script finds it from a page at /duet).
func duetChannel(session provider.SessionRef) (ch string, main bool) {
	id := strings.TrimSpace(session.ExternalID)
	if id == "main" {
		if c := strings.TrimSpace(session.Ref["chan"]); strings.HasPrefix(c, "chan_") {
			return c, true
		}
		return "", true
	}
	if strings.HasPrefix(id, "chan_") {
		return id, false
	}
	return "", false
}

// duetMainChanJS sets ARGS.chan to the main chat's channel when the session did not name it, from a page loaded at
// /duet (node side, before the in-page reads).
const duetMainChanJS = `
if (ARGS.main && !ARGS.chan) {
  if (!/^https:\/\/claude\.ai\/duet\/?(?:[?#]|$)/.test(String(await page.url()))) {
    await page.goto("https://claude.ai/duet");
    await page.waitForLoadState("domcontentloaded").catch(() => {});
  }
  if (/\/login\b/.test(await page.url())) return { error: "auth" };
  await page.waitForFunction(() => performance.getEntriesByType("resource").some(e => /\/v1\/code\/aibo\/channels\/chan_/.test(e.name)), undefined, { timeout: 15000 }).catch(() => {});
  ARGS.chan = await page.evaluate(async () => {
%s
%s
    try { return await __duetMain(); } catch (e) { return ""; }
  }).catch(() => "");
  if (!ARGS.chan) return { error: "no thread" };
}
`

func (duetSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	ch, main := duetChannel(session)
	if ch == "" && !main {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	pre := ""
	if ch == "" {
		pre = fmt.Sprintf(duetMainChanJS, sitePrelude, duetPrelude)
	}
	script := duetScriptPre(duetOrigin+"/duet", map[string]any{"chan": ch, "main": main, "limit": clampLimit(opts.Limit, 50)}, pre, `
    const read = await __timelineRead(ARGS.chan, ARGS.limit);
    let main = "";
    if (!ARGS.main) { try { main = await __duetMain(true); } catch (e) { if (String(e.message) === "auth") throw e; } }
    const listed = await __duetTasks(ARGS.chan, main);
    return { messages: __fit(read.messages, 40000), cardTasks: read.tasks, tasks: listed };
`)
	var r struct {
		Error     string        `json:"error"`
		Messages  []siteMessage `json:"messages"`
		CardTasks []duetTask    `json:"cardTasks"`
		Tasks     *[]duetTask   `json:"tasks"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemotePage{}, err
	}
	if err := dotsError(r.Error); err != nil {
		return provider.RemotePage{}, err
	}
	page := siteMessagesPage(r.Messages)
	page.Status, page.Tasks = duetTaskStatus(r.CardTasks, r.Tasks)
	return page, nil
}

func (duetSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	ch, main := duetChannel(session)
	if ch == "" && !main {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	// Typed into the channel's composer (the main chat's is claude.ai/duet's own), then read back from the timeline:
	// sent once the owner's message with this text shows up after the send started.
	at := duetOrigin + "/duet/" + ch
	if main {
		at = duetOrigin + "/duet"
	}
	script := siteScript(at, "", map[string]any{"chan": ch, "main": main, "text": text}, fmt.Sprintf(`
if (/\/login\b/.test(await page.url())) return { error: "auth" };
%s
const sel = %q;
const ready = await page.waitForSelector("loc=css:" + sel, { state: "visible", timeout: 20000 }).then(() => true).catch(() => false);
if (!ready) return { error: "no composer" };
const startedAt = Date.now();
await page.fill("loc=css:" + sel, ARGS.text);
await new Promise(r => setTimeout(r, 400));
const clicked = await page.click("loc=css:" + %q, { timeout: 3000 }).then(() => true).catch(() => false);
if (!clicked) await page.press("loc=css:" + sel, "Enter");
let found = null;
for (let i = 0; i < 20 && !found; i++) {
  await new Promise(r => setTimeout(r, 1000));
  found = await page.evaluate(async (ARGS) => {
%s
%s
    try {
      const want = __norm(ARGS.text);
      const hit = (await __timeline(ARGS.chan, 10)).filter(m => m.role === "user" && __norm(m.text) === want && Date.parse(m.created_at) >= ARGS.since - 60000).pop();
      return hit ? { id: hit.id } : null;
    } catch (e) {
      return { error: String((e && e.message) || e) };
    }
  }, { ...ARGS, since: startedAt });
  if (found && found.error) break;
}
return found ? (found.error ? { clicked, error: found.error } : { sent: true, clicked, id: found.id }) : { sent: false, clicked };
`, fmt.Sprintf(duetMainChanJS, sitePrelude, duetPrelude), duetComposerSel, duetSendSel, sitePrelude, duetPrelude))
	var r struct {
		Error string `json:"error"`
		Sent  bool   `json:"sent"`
		ID    string `json:"id"`
	}
	err := a.runSend(ctx, credential, script, &r)
	if err == nil && r.Error == "no thread" {
		// The main chat's channel was not found: refused before anything was typed.
		return provider.SendResult{}, dotsError(r.Error)
	}
	return sendOutcome(err, r.Error, r.Sent, r.ID)
}

// readQuota reads Claude's real-time usage windows from claude.ai/api/organizations/<org>/usage inside the
// already-open tab. Best-effort: returns nil when the endpoint is unavailable, while still propagating 429s.
func (duetSite) readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	script := duetScript(duetOrigin+"/duet", nil, `
    const orgsRes = await fetch("/api/organizations", { credentials: "include" });
    if (orgsRes.status === 429) throw new Error("http 429");
    if (!orgsRes.ok) return { unavailable: true };
    const orgs = await orgsRes.json().catch(() => null);
    const list = Array.isArray(orgs) ? orgs.filter(o => o && o.uuid) : [];
    if (list.length === 0) return { unavailable: true };
    const activeMatch = (document.cookie || "").match(/(?:^|;\s*)lastActiveOrg=([^;]+)/);
    const activeUUID = activeMatch ? decodeURIComponent(activeMatch[1]) : "";
    const hasChat = o => Array.isArray(o.capabilities) && o.capabilities.includes("chat");
    const ordered = [...list].sort((a, b) => {
      const sa = (a.uuid === activeUUID ? 2 : 0) + (hasChat(a) ? 1 : 0);
      const sb = (b.uuid === activeUUID ? 2 : 0) + (hasChat(b) ? 1 : 0);
      return sb - sa;
    });
    for (const org of ordered) {
      const uRes = await fetch("/api/organizations/" + encodeURIComponent(org.uuid) + "/usage", { credentials: "include" });
      if (uRes.status === 429) throw new Error("http 429");
      if (!uRes.ok) continue;
      const usage = await uRes.json().catch(() => null);
      if (usage && typeof usage === "object" && (usage.five_hour || usage.seven_day || usage.maple_sundial)) {
        return { usage };
      }
    }
    return { unavailable: true };
`)
	return claudeQuota(ctx, a, credential, script)
}

// claudeQuota runs script, which reads a claude.ai organization's /usage ({usage} or {unavailable}), and turns the
// answer into readings: the 5-hour and weekly windows and the weekly promotional credit (maple_sundial).
func claudeQuota(ctx context.Context, a *Adapter, credential, script string) ([]provider.QuotaReading, error) {
	var r struct {
		Error       string `json:"error"`
		Unavailable bool   `json:"unavailable"`
		Usage       struct {
			FiveHour     *claudeUsageWindow  `json:"five_hour"`
			SevenDay     *claudeUsageWindow  `json:"seven_day"`
			MapleSundial *claudeCreditWindow `json:"maple_sundial"`
		} `json:"usage"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, nil
	}
	if r.Error == "http 429" {
		return nil, dotsError(r.Error)
	}
	if r.Error != "" || r.Unavailable {
		return nil, nil
	}
	var out []provider.QuotaReading
	appendWindow := func(w *claudeUsageWindow, window string) {
		if w == nil || w.Utilization == nil {
			return
		}
		used := *w.Utilization
		if used < 0 {
			used = 0
		}
		if used > 100 {
			used = 100
		}
		rem := 100 - used
		out = append(out, provider.QuotaReading{
			Kind:       protocol.QuotaKindWindow,
			Window:     window,
			Limit:      100,
			Remaining:  rem,
			ResetsAt:   parseTimeMs(w.ResetsAt),
			Exhausted:  rem <= 0,
			SourceNote: "claude_duet:organizations/usage",
		})
	}
	appendWindow(r.Usage.FiveHour, "5h")
	appendWindow(r.Usage.SevenDay, "week")
	if ms := r.Usage.MapleSundial; ms != nil {
		limit := 100.0
		rem := 0.0
		hasRem := false
		if ms.LimitDollars != nil && *ms.LimitDollars > 0 {
			limit = *ms.LimitDollars
			switch {
			case ms.RemainingDollars != nil:
				rem = *ms.RemainingDollars
				hasRem = true
			case ms.UsedDollars != nil:
				rem = limit - *ms.UsedDollars
				hasRem = true
			case ms.Utilization != nil:
				rem = limit * (1 - *ms.Utilization/100)
				hasRem = true
			}
		} else if ms.Utilization != nil {
			rem = 100 - *ms.Utilization
			hasRem = true
		}
		if hasRem {
			if rem < 0 {
				rem = 0
			}
			if rem > limit {
				rem = limit
			}
			// Claude Duet's promotional weekly credit (maple_sundial) falls back to plan limits (five_hour/seven_day)
			// when depleted. Only emit a zero-remaining credit bucket if no healthy plan limit remains, so depleted
			// promo credit never falsely blocks sends while plan allowance is still available.
			hasHealthyPlan := false
			for _, q := range out {
				if !q.Exhausted && q.Remaining > 0 {
					hasHealthyPlan = true
					break
				}
			}
			if rem > 0 || !hasHealthyPlan {
				out = append(out, provider.QuotaReading{
					Kind:       protocol.QuotaKindCredits,
					Window:     "week",
					Limit:      limit,
					Remaining:  rem,
					ResetsAt:   parseTimeMs(ms.ResetsAt),
					Exhausted:  rem <= 0,
					SourceNote: "claude_duet:organizations/usage",
				})
			}
		}
	}
	return out, nil
}

type claudeUsageWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    string   `json:"resets_at"`
}

type claudeCreditWindow struct {
	Utilization      *float64 `json:"utilization"`
	ResetsAt         string   `json:"resets_at"`
	LimitDollars     *float64 `json:"limit_dollars"`
	UsedDollars      *float64 `json:"used_dollars"`
	RemainingDollars *float64 `json:"remaining_dollars"`
	State            string   `json:"state"`
}

// duetTask is a background task as the Duet read script answers it (a timeline card's, or the tasks endpoint's).
type duetTask struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	URL    string `json:"url"`
}

// duetTaskStatus is a channel read's run status and its tasks: the tasks endpoint's (listed: nil when it did not
// answer) win over the timeline's cards (newest first; a task's newest card is its state), and the read says
// "running" while any of them is at work (provider.TaskActive), "ready" once every one known has ended, "" when it
// knows of none.
func duetTaskStatus(cards []duetTask, listed *[]duetTask) (string, []provider.RemoteTask) {
	var out []provider.RemoteTask
	at := map[string]int{}
	add := func(t duetTask) {
		t.Status = strings.TrimSpace(t.Status)
		if t.Status == "" {
			return
		}
		rt := provider.RemoteTask{ID: strings.TrimSpace(t.ID), Title: strings.TrimSpace(t.Title), Status: t.Status, URL: strings.TrimSpace(t.URL)}
		if rt.ID != "" {
			if i, ok := at[rt.ID]; ok {
				// Seen already (the endpoint's, or a newer card): its status stands, a title or link it lacks is
				// taken from this one.
				out[i].Title, out[i].URL = cmp.Or(out[i].Title, rt.Title), cmp.Or(out[i].URL, rt.URL)
				return
			}
			at[rt.ID] = len(out)
		}
		out = append(out, rt)
	}
	if listed != nil {
		for _, t := range *listed {
			add(t)
		}
	}
	for _, t := range cards {
		add(t)
	}
	if len(out) == 0 {
		if listed != nil {
			return "ready", nil
		}
		return "", nil
	}
	for _, t := range out {
		if provider.TaskActive(t.Status) {
			return "running", out
		}
	}
	return "ready", out
}
