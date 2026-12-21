package browser

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// geminiSite drives Gemini (gemini.google.com) for one Google account: its main chat, its other conversations and
// its tasks (the composer's "任务" / "Tasks" mode: Gemini works on a task with tools, and the conversation carries the
// task's status). It reads through the batchexecute RPCs the signed-in page itself calls, with the page's own token
// (WIZ_global_data.SNlM0e, never leaving the browser), and sends through the conversation's composer.
//
// The main chat is one conversation Ensemble started: the first send to "main" opens a new conversation in the
// composer's 对话 (chat) mode and the page keeps its id (localStorage, geminiMainKey); later sends to main continue
// it, and main reads it. The account's other conversations are side chats of main, its tasks are tasks.
//
// Gemini keeps a turn only once its answer is written: a page left (navigated, closed) before then loses the turn,
// and while an answer the page left half-written is still being written, the conversation takes no other message.
// So a send waits for the answer, a run never leaves a page that is writing one if it can wait, and a tab is not
// recycled under one.
//
// What the page answers (2026-11):
//   - MaZiqc [n, null, [null,null,1,null,null,null,null,null,null,1,null,[statuses]]]: the sidebar's conversations
//     with those task statuses, [null, token, [[ "c_<id>", title, …, [sec, nanos] (5), …]]]. The sidebar's filter
//     asks [2] for 进行中 (running), [3,5] for 需要注意 (waiting for the user), [4,1] for 准备就绪; tasks are in
//     2 to 5, plain chats in 1.
//   - hNvQHb ["c_<id>", turns, null, 1, [0], [4], null, 1]: the conversation's turns, newest first,
//     [[ ["c_<id>", "r_<id>"], null, [[user text], …], [[ ["rc_<id>", [answer markdown], …] ]], [sec, nanos] (4) ]].
type geminiSite struct{}

const geminiOrigin = "https://gemini.google.com"

// Task statuses, as the sidebar's filter asks for them.
const (
	geminiRunning = "running"
	geminiWaiting = "waiting"
	geminiReady   = "ready"
)

// geminiMaxTurns is the most turns one read asks for.
const geminiMaxTurns = 20

const (
	// geminiReadBudget is the byte budget of one messages page: under browser.run's 60000-byte answer with room for
	// the wrapper ({busy, authUser, console}).
	geminiReadBudget = 48000
	// geminiPartBudget is the byte budget of one continuation part of a long message.
	geminiPartBudget = 40000
	// geminiMaxPartRuns bounds the browser runs spent completing one page of messages.
	geminiMaxPartRuns = 8
)

// geminiMaxChats is the most plain conversations listed as side chats.
const geminiMaxChats = 30

// geminiMainKey is where the page keeps the main chat's conversation id (localStorage on gemini.google.com).
const geminiMainKey = "ensemble.gemini.main"

// geminiMainTitle is the main chat's title.
const geminiMainTitle = "Gemini"

// geminiSendTimeout bounds a send: the page, the wait for an answer Gemini is still writing there, the typing, and
// the wait for this message's answer (geminiAnswerWaitMs), within the node's two-minute limit.
const geminiSendTimeout = 110 * time.Second

// geminiAnswerWaitMs is how long a send waits at most for its answer to be written before it leaves the page (the
// answer is then still being written in the tab, which no run leaves while it is).
const geminiAnswerWaitMs = 60000

// The page's parts the scripts use (testdata/gemini holds recorded pages they are tested on).
const (
	// geminiComposerSel is the composer.
	geminiComposerSel = `rich-textarea div.ql-editor[contenteditable="true"]`
	// geminiSendSel is the send button, shown while the composer holds text.
	geminiSendSel = `button[aria-label="发送"]:not([disabled]), button[aria-label="Send message" i]:not([disabled]), button.send-button:not([disabled])`
	// geminiStopSel is the stop button, shown in place of the send button while an answer is being written.
	geminiStopSel = `button[aria-label="停止回答"], button[aria-label="Stop response" i], button.stop, gem-icon-button.stop button`
	// geminiQuerySel is one of the user's turns on the page.
	geminiQuerySel = `user-query`
	// geminiQueryTextSel is a turn's text (its lines; the turn also carries a screen reader's label with "你说").
	geminiQueryTextSel = `.query-text-line`
	// geminiChatModeSel is the composer's 对话 (chat) mode, on a new conversation's page (任务 is data-value 40).
	geminiChatModeSel = `chat-spark-toggle gem-segmented-button[data-value="0"] button`
)

// geminiHumanCheckJS defines __humanCheck() inside the page: whether Google put its "unusual traffic" check in front
// of Gemini (www.google.com/sorry/index, a reCAPTCHA in #captcha-form) instead of the app. That is neither signed out
// nor a rate limit: only a person solving the check lets the browser through again. A signed-in Gemini page (it has
// its token) is never taken for one, so a conversation that mentions "unusual traffic" is not.
const geminiHumanCheckJS = `
const __humanCheck = () => {
  if (location.pathname.startsWith("/sorry")) return true;
  const w = window.WIZ_global_data || {};
  if (location.hostname === "gemini.google.com" && w.SNlM0e) return false;
  if (document.querySelector('#captcha-form, form[action*="/sorry"], .g-recaptcha, iframe[src*="/recaptcha/"], iframe[title*="reCAPTCHA" i]')) return true;
  const t = String((document.body && document.body.innerText) || "").slice(0, 4000);
  return /unusual traffic|not a robot|异常流量|我不是机器人|不是自动程序/i.test(t);
};
`

// geminiPrelude defines __rpc(id, args) inside the page: one batchexecute call with the page's token, answering the
// RPC's decoded payload. It throws "human check" when Google's human verification stands in front of Gemini, "auth"
// when the page is not signed in and "http <status>" on a failed request. When the page is at /u/<n>/..., __rpc
// posts to /u/<n>/_/BardChatUi/data/batchexecute so multi-account sessions never hit account 0 by mistake.
const geminiPrelude = geminiHumanCheckJS + geminiAccountInfoJS + geminiStorageJS + `
const __wiz = () => {
  if (__humanCheck()) throw new Error("human check");
  const w = window.WIZ_global_data || {};
  if (location.hostname !== "gemini.google.com" || !w.SNlM0e) throw new Error("auth");
  return w;
};
const __rpc = async (id, args) => {
  const w = __wiz();
  const prefix = __uPrefix();
  const qs = new URLSearchParams({ rpcids: id, "source-path": location.pathname || (prefix + "/app"), bl: w.cfb2h || "", "f.sid": w.FdrFJe || "",
    hl: document.documentElement.lang || "en", _reqid: String(100000 + Math.floor(Math.random() * 800000)), rt: "c" });
  const body = new URLSearchParams({ "f.req": JSON.stringify([[[id, JSON.stringify(args), null, "generic"]]]), at: w.SNlM0e });
  const r = await fetch(prefix + "/_/BardChatUi/data/batchexecute?" + qs, { method: "POST", body, credentials: "include",
    headers: { "content-type": "application/x-www-form-urlencoded;charset=UTF-8" } });
  if (r.status === 401 || r.status === 403) throw new Error("auth");
  // An RPC Google answers with its unusual-traffic page (redirected to /sorry, or a 429 carrying it) is the human
  // check too; a bare 429 is a rate limit.
  if (/\/sorry\//.test(r.url || "")) throw new Error("human check");
  if (r.status === 429) {
    const body = await r.text().catch(() => "");
    throw new Error(/\/sorry\/|unusual traffic|recaptcha/i.test(body) ? "human check" : "http 429");
  }
  if (!r.ok) throw new Error("http " + r.status);
  const text = await r.text();
  for (const line of text.split("\n")) {
    if (!line.includes('"wrb.fr"')) continue;
    const frame = JSON.parse(line).find(f => f[0] === "wrb.fr" && f[1] === id);
    if (!frame) continue;
    return frame[2] ? JSON.parse(frame[2]) : null;
  }
  throw new Error("http 500");
};
const __busy = () => !!document.querySelector(` + "`" + geminiStopSel + "`" + `);
const __mainID = () => __readScoped((typeof ARGS !== "undefined" && ARGS && ARGS.mainKey) || "` + geminiMainKey + `", "` + geminiMainKey + `");
const __ms = t => Array.isArray(t) ? t[0] * 1000 + Math.floor((t[1] || 0) / 1e6) : 0;
const __tasks = async (statuses, n) => {
  const v = await __rpc("MaZiqc", [n || 30, null, [null, null, 1, null, null, null, null, null, null, 1, null, statuses]]);
  // c[6] is the conversation's unread metadata: [null, 1] while Gemini shows it unread (the sidebar's badge), null
  // or [[id, ""], 0] once read.
  return ((v && v[2]) || []).filter(c => typeof c[0] === "string").map(c => ({ id: c[0].replace(/^c_/, ""), title: c[1] || "", at: __ms(c[5]),
    unread: Array.isArray(c[6]) && c[6][1] === 1 ? 1 : 0, unreadKnown: c.length > 6 && (c[6] === null || Array.isArray(c[6])) }));
};
const __allTasks = async n => {
  const out = [];
  for (const [status, codes] of [["running", [2]], ["waiting", [3, 5]], ["ready", [4]]]) {
    for (const t of await __tasks(codes, n)) out.push({ ...t, status });
  }
  return out;
};
`

// geminiScript wraps body (an async function body of (ARGS) run inside the page) so its answer, or its failure, is
// the script's value. The RPCs answer on any of Gemini's pages, so a loaded page already on gemini.google.com is not
// moved (openJS): a sync then never navigates away under a send waiting in the same tab for its answer. Nor is a
// Gemini page writing an answer ever reloaded, and its answer says busy, so the tab is not recycled under it.
func geminiScript(gotoURL string, args any, body string) string {
	a, _ := json.Marshal(args)
	return fmt.Sprintf(`
const __geminiBusy = await page.evaluate((stop) => location.hostname === "gemini.google.com" && !!document.querySelector(stop), %q).catch(() => false);
if (!__geminiBusy) {
%s
}
const __out = await page.evaluate(async (ARGS) => {
%s
  try {
    // A legacy credential pinned to the account it was paired as refuses a page signed in as anyone else.
    if (ARGS && ARGS.targetEmail) {
      __wiz();
      const __cur = __accountInfo();
      if (__cur.email !== ARGS.targetEmail) throw new Error("account mismatch");
    }
%s
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, %s);
if (__out && typeof __out === "object" && !__out.error) {
  __out.busy = await page.evaluate((stop) => !!document.querySelector(stop), %q).catch(() => false);
}
return __out;
`, geminiStopSel, openJS(gotoURL, geminiStay), geminiPrelude, body, a, geminiStopSel)
}

// geminiScriptFor runs body against target: unpinned legacy credentials keep geminiScript's exact /app behavior,
// while multi-account and pinned legacy credentials route to /u/<n>/app, heal index drift by email, and abort with
// "account mismatch" if the page does not belong to target.wantEmail().
func geminiScriptFor(target geminiAccountTarget, args map[string]any, body string) string {
	if args == nil {
		args = map[string]any{}
	}
	if _, ok := args["mainKey"]; !ok {
		args["mainKey"] = target.mainKey
	}
	if !target.hasExplicitAccount() {
		if e := target.wantEmail(); e != "" {
			args["targetEmail"] = e
		}
		return geminiScript(geminiOrigin+"/app", args, body)
	}
	args["targetEmail"] = target.wantEmail()
	a, _ := json.Marshal(args)
	targetEmailJSON, _ := json.Marshal(target.wantEmail())
	return fmt.Sprintf(`
%s
const __acct = await __ensureGeminiAccount(page, %s, %d, "/app", true);
if (!__acct || __acct.error) return { error: (__acct && __acct.error) || "auth" };
const __out = await page.evaluate(async (ARGS) => {
%s
  try {
    if (ARGS && ARGS.targetEmail) {
      const __cur = __accountInfo();
      if (__cur.email !== ARGS.targetEmail) throw new Error("account mismatch");
    }
%s
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, %s);
if (__out && typeof __out === "object" && !__out.error) {
  __out.authUser = __acct.authUser;
  __out.busy = await page.evaluate((stop) => !!document.querySelector(stop), %q).catch(() => false);
}
return __out;
`, geminiEnsureAccountHelpersJS(), targetEmailJSON, target.authUser, geminiPrelude, body, a, geminiStopSel)
}

// geminiStay is any gemini.google.com page of the default account (openJS): a legacy tab that drifted to another
// signed-in account's /u/<n> (n > 0, with or without a path, query or fragment after it) is moved back, since __rpc
// posts to the page's own account. The negative lookahead is JavaScript RegExp only; never compile it with Go's
// regexp.
const geminiStay = `^https://gemini\.google\.com/(?!u/[1-9]\d*(?:[/?#]|$))`

// geminiError maps a script's error string to the provider's error, as dotsError does.
func geminiError(msg string) error {
	switch msg {
	case "no task":
		return &provider.Error{Code: provider.CodeNotFound}
	case "account mismatch":
		return &provider.Error{Code: provider.CodeAuthFailed}
	case "model unavailable":
		return &provider.Error{Code: provider.CodeModelUnavailable}
	case "no pending action":
		return &provider.Error{Code: provider.CodeNoPendingAction}
	case "fingerprint mismatch":
		return &provider.Error{Code: provider.CodeFingerprintMismatch}
	}
	return dotsError(msg)
}

func (geminiSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	target := a.geminiTarget(credential)
	var r struct {
		Error    string `json:"error"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Tasks    int    `json:"tasks"`
		AuthUser *int   `json:"authUser"`
	}
	script := geminiScriptFor(target, nil, `
    const w = __wiz();
    const info = __accountInfo();
    const email = info.email || w.oPEP7c || "";
    if (!email) throw new Error("auth");
    const tasks = (await __tasks([2], 1)).length;
    return { email, name: info.name || "", tasks };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemoteAccount{}, err
	}
	if err := geminiError(r.Error); err != nil {
		return provider.RemoteAccount{}, err
	}
	email := normalizeEmail(r.Email)
	if email == "" {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	if want := target.wantEmail(); want != "" && email != want {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	// No task yet is fine: the account is paired and its tasks show up as they are made.
	return provider.RemoteAccount{ExternalAccountID: "gemini:" + email, Alias: geminiAccountAlias(r.Name, email)}, nil
}

type geminiTask struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	At     int64  `json:"at"`
	Status string `json:"status"`
	// Unread is 1 while Gemini shows the conversation unread (MaZiqc's unread metadata, the sidebar's badge), 0 once
	// read; UnreadKnown says the row carried it.
	Unread      int  `json:"unread"`
	UnreadKnown bool `json:"unreadKnown"`
}

// listSessions is the main chat, the account's other conversations (side chats of main) and its tasks. The tasks
// Ensemble started (gemini_task.go) and the remote computer's conversation are tasks even while the sidebar lists
// one as a plain chat, and a task Ensemble just started that the sidebar does not list yet is still listed.
func (geminiSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	target := a.geminiTarget(credential)
	var r struct {
		Error    string          `json:"error"`
		Main     string          `json:"main"`
		Computer string          `json:"computer"`
		Started  []geminiStarted `json:"started"`
		Chats    []geminiTask    `json:"chats"`
		Tasks    []geminiTask    `json:"tasks"`
		AuthUser *int            `json:"authUser"`
	}
	script := geminiScriptFor(target, map[string]any{
		"chats":             geminiMaxChats,
		"mainKey":           target.mainKey,
		"startedKey":        target.startedKey,
		"computerKey":       target.computerKey,
		"legacyStartedKey":  geminiStartedKey,
		"legacyComputerKey": geminiComputerKey,
	}, `
    let started = [];
    try { started = JSON.parse(__readScoped(ARGS.startedKey, ARGS.legacyStartedKey) || "[]"); } catch (e) {}
    if (!Array.isArray(started)) started = [];
    started = started.filter(t => t && typeof t.id === "string").map(t => ({ id: t.id, at: Number(t.at) || 0, title: String(t.title || "") }));
    return { main: __mainID(), computer: __readScoped(ARGS.computerKey, ARGS.legacyComputerKey), started, chats: await __tasks([1], ARGS.chats), tasks: await __allTasks(30) };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if err := geminiError(r.Error); err != nil {
		return nil, err
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	prefix := target.effectivePrefix(r.AuthUser)
	mainID := strings.TrimPrefix(strings.TrimSpace(r.Main), "c_")
	mainURL := geminiAppURL(prefix, mainID)
	out := []provider.RemoteSession{{
		ExternalID: "main",
		Title:      geminiMainTitle,
		Kind:       protocol.KindMain,
		CanSend:    true,
		Ref:        map[string]string{"url": mainURL},
	}}
	started := geminiStartedTasks(r.Started)
	if id := strings.TrimPrefix(strings.TrimSpace(r.Computer), "c_"); id != "" && id != mainID {
		if _, ok := started[id]; !ok {
			started[id] = geminiStarted{ID: id}
		}
	}
	seen := map[string]bool{"main": true}
	// Plain chats that are tasks Ensemble started: listed with the tasks, after Gemini's own.
	var asTasks []geminiTask
	for _, t := range r.Chats {
		id := strings.TrimSpace(t.ID)
		if id == "" || seen[id] {
			continue
		}
		if _, ok := started[id]; ok && id != mainID {
			// Left unseen, so Gemini's own listing of it as a task comes first.
			asTasks = append(asTasks, t)
			continue
		}
		seen[id] = true
		if id == mainID {
			// The main chat's own conversation is main, not a side chat of it.
			out[0].LastActivityMs = t.At
			out[0].Unread, out[0].UnreadKnown = t.Unread, t.UnreadKnown
			continue
		}
		title := geminiListedTitle(t.Title, "", "Gemini 对话")
		out = append(out, provider.RemoteSession{
			ExternalID:       id,
			Title:            title,
			Kind:             protocol.KindSide,
			ParentExternalID: "main",
			LastActivityMs:   t.At,
			CanSend:          true,
			Ref:              map[string]string{"url": geminiAppURL(prefix, id)},
			Unread:           t.Unread,
			UnreadKnown:      t.UnreadKnown,
		})
	}
	// Gemini's own tasks (an id the sidebar listed as a plain chat stays the side chat it was listed as, unless
	// Ensemble started it), then the started tasks it listed as plain chats.
	for _, t := range append(slices.Clone(r.Tasks), asTasks...) {
		id := strings.TrimSpace(t.ID)
		if id == "" || id == mainID || seen[id] {
			continue
		}
		seen[id] = true
		title := geminiListedTitle(t.Title, started[id].Title, geminiTaskTitle)
		ts := geminiTaskSession(prefix, id, title, t.At, t.Status)
		ts.Unread, ts.UnreadKnown = t.Unread, t.UnreadKnown
		out = append(out, ts)
	}
	// A task Ensemble just started that Gemini does not list yet (its sidebar lags behind the new conversation).
	now := time.Now().UnixMilli()
	for _, t := range r.Started {
		st, ok := started[strings.TrimPrefix(strings.TrimSpace(t.ID), "c_")]
		if !ok || seen[st.ID] || st.ID == mainID || st.At <= 0 || now-st.At > geminiStartedGrace.Milliseconds() {
			continue
		}
		seen[st.ID] = true
		out = append(out, geminiTaskSession(prefix, st.ID, cmp.Or(strings.TrimSpace(st.Title), geminiTaskTitle), st.At, ""))
	}
	return out, nil
}

// geminiTaskSession is one of the account's tasks; status is "" when the sidebar does not say it.
func geminiTaskSession(prefix, id, title string, at int64, status string) provider.RemoteSession {
	ref := map[string]string{"url": geminiAppURL(prefix, id)}
	if status != "" {
		ref["status"] = status
	}
	return provider.RemoteSession{
		ExternalID:     id,
		Title:          title,
		Kind:           protocol.KindTask,
		LastActivityMs: at,
		CanSend:        true,
		Ref:            ref,
	}
}

type geminiMessage struct {
	ReplyTo string `json:"reply_to,omitempty"`
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Owner   bool   `json:"owner"`
	Text    string `json:"text"`
	// Images are the addresses of the pictures Gemini generated for an answer, as the conversation's record gives
	// them (a preview size); geminiImageBlocks makes them full-size attachments.
	Images []string `json:"images,omitempty"`
	// Truncated says Text is the beginning of the message the page could not answer in full; FullChars is its whole
	// length in UTF-16 code units.
	Truncated bool `json:"truncated"`
	FullChars int  `json:"full_chars"`
}

// geminiOmitted is a message too old to fit in the page's byte budget (fitJS).
type geminiOmitted struct {
	ID    string `json:"id"`
	Chars int    `json:"chars"`
	At    int64  `json:"at"`
	Owner bool   `json:"owner"`
}

// geminiPart is one continuation part of a long message (fitJS's __fitPart).
type geminiPart struct {
	ID         string `json:"id"`
	Offset     int    `json:"offset"`
	Text       string `json:"text"`
	TotalChars int    `json:"total_chars"`
	Done       bool   `json:"done"`
	// Mismatch says the message's text no longer has the requested tail right before offset: it changed since.
	Mismatch bool `json:"mismatch,omitempty"`
}

// geminiTurnsJS reads ARGS.task's (the main chat's for "main") newest ARGS.turns turns into messages (oldest first,
// within the byte budget ARGS.budget, fitJS), listing the older ones that did not fit in omitted; a running task's
// newest answer is left out until it is done, so a half-written answer is never kept. With ARGS.part ({id, offset,
// tail}) it reads part instead: that message's text from offset within the budget (null when the message is not
// there, {mismatch: true} when its text before offset is not tail any more).
const geminiTurnsJS = fitJS + `
    // The main chat reads the conversation the page keeps for it, and nothing before its first send.
    const isMain = ARGS.task === "main";
    const task = isMain ? __mainID() : ARGS.task;
    if (!task) return { messages: [] };
    const v = await __rpc("hNvQHb", ["c_" + task, ARGS.turns, null, 1, [0], [4], null, 1]);
    const turns = ((v && v[0]) || []).filter(t => Array.isArray(t) && Array.isArray(t[0]));
    if (!v || (!turns.length && !isMain)) throw new Error("no task");
    const running = ARGS.checkRunning && !isMain ? (await __tasks([2], 30)).some(t => t.id === task) : false;
    // status is the task's status as the sidebar's filters say it (running, waiting, ready), so a read of this one
    // conversation settles it without listing the whole account; "" for main or when not asked (checkRunning).
    let status = "";
    if (ARGS.checkRunning && !isMain) {
      if (running) status = "running";
      else if ((await __tasks([3, 5], 30)).some(t => t.id === task)) status = "waiting";
      else if ((await __tasks([4], 30)).some(t => t.id === task)) status = "ready";
    }
    let newestAnswered = false;
    const all = [];
    turns.slice().reverse().forEach((t, i, arr) => {
      const at = __ms(t[4]);
      const turnId = String(t[0][1] || "");
      const user = t[2] && t[2][0] && t[2][0][0];
      if (turnId && typeof user === "string") all.push({ id: turnId + ":u", at, owner: true, text: user });
      const cand = t[3] && t[3][0] && t[3][0][0];
      let answer = cand && cand[1] && cand[1][0];
      const newest = i === arr.length - 1;
      if (cand && typeof answer === "string") {
        // hNvQHb puts a placeholder URL (http(s)://googleusercontent.com/action_card_content/N) in cand[1][0] for
        // in-page interactive action/approval cards (e.g. Run Command Allow / Don't allow). Replace bare placeholder
        // URLs with an explicit marker (and any readable text found alongside it in cand) so callers know a live
        // confirmation card exists and should inspect pending_action.
        const cardRe = /https?:\/\/googleusercontent\.com\/action_card_content\/\d+/gi;
        if (cardRe.test(answer)) {
          const extras = [];
          const walkCand = (node, depth) => {
            if (!node || depth > 5 || extras.length >= 6) return;
            if (typeof node === "string") {
              const s = node.trim();
              if (!s || s === answer || /^https?:\/\//i.test(s) || /^rc_[A-Za-z0-9_-]+$/.test(s) || s.length < 2 || s.length > 600) return;
              if (/(?:run\s+command|allow|don['’]?t\s+allow|运行命令|执行命令|确认)/i.test(s) && !extras.includes(s)) extras.push(s);
              return;
            }
            if (Array.isArray(node)) {
              for (const item of node) walkCand(item, depth + 1);
            }
          };
          walkCand(cand.slice(2), 0);
          const marker = extras.length ? ("[待确认操作卡片] " + extras.join(" | ")) : "[待确认操作卡片：请检查 pending_action 获取完整命令与指纹]";
          answer = answer.replace(cardRe, marker);
        }
      }
      // Pictures Gemini generated for the answer: the answer's markdown names each by a placeholder
      // (http://googleusercontent.com/image_generation_content/N), and the candidate's other fields carry the
      // pictures' own lh3.googleusercontent.com addresses. The placeholders become [图片 N] and the addresses are kept
      // in the record's order (at most 16 addresses, generated images only: gg / gg-dl paths; geminiImageBlocks keeps one
      // address family), so the answer is never only a dead link.
      const images = [];
      if (Array.isArray(cand)) {
        const walkImg = (node, depth) => {
          if (!node || depth > 12 || images.length >= 16) return;
          if (typeof node === "string") {
            if (/^https:\/\/lh3\.googleusercontent\.com\/gg(?:-dl)?\/[A-Za-z0-9_\-]{16,}/.test(node) && !images.includes(node)) images.push(node);
            return;
          }
          if (Array.isArray(node)) for (const item of node) walkImg(item, depth + 1);
        };
        walkImg(cand.slice(2), 0);
      }
      if (typeof answer === "string") {
        let n = 0;
        answer = answer.replace(/https?:\/\/googleusercontent\.com\/image_generation_content\/\d+/gi, () => "[图片 " + (++n) + "]");
      }
      if (newest && cand && (typeof answer === "string" || images.length)) newestAnswered = true;
      if (cand && (typeof answer === "string" || images.length) && !(newest && running)) {
        const m = { id: String(cand[0] || turnId + ":a"), at: at + 1, owner: false, text: typeof answer === "string" ? answer : "" };
        if (turnId && ARGS.checkRunning && !isMain && (!newest || status !== "waiting") && !String(answer).includes("待确认操作卡片")) m.reply_to = turnId + ":u";
        if (images.length) m.images = images;
        all.push(m);
      }
    });
    // Not running nor waiting by the sidebar (or past its newest 30) and its newest turn answered: done.
    if (ARGS.checkRunning && !isMain && !status && newestAnswered) status = "ready";
    let part;
    if (ARGS.part) {
      const m = all.find(x => x.id === ARGS.part.id);
      part = m ? __fitPart(m, ARGS.part.offset || 0, ARGS.budget || 40000, ARGS.part.tail) : null;
    }
    const { messages, omitted } = ARGS.part ? { messages: [], omitted: [] } : __fitBudget(all, ARGS.budget || 40000);
`

// geminiPageStatus is a read's task status as the page said it, "" for anything else.
func geminiPageStatus(s string) string {
	switch s {
	case geminiRunning, geminiWaiting, geminiReady:
		return s
	}
	return ""
}

func geminiTarget(session provider.SessionRef) string {
	return strings.TrimPrefix(strings.TrimSpace(session.ExternalID), "c_")
}

func (geminiSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	target := a.geminiTarget(credential)
	id := geminiTarget(session)
	if id == "" {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	turns := (opts.Limit + 1) / 2
	if turns <= 0 || turns > geminiMaxTurns {
		turns = geminiMaxTurns
	}
	var r struct {
		Error    string          `json:"error"`
		Messages []geminiMessage `json:"messages"`
		Omitted  []geminiOmitted `json:"omitted"`
		Status   string          `json:"status"`
		AuthUser *int            `json:"authUser"`
	}
	script := geminiScriptFor(target, map[string]any{"task": id, "turns": turns, "checkRunning": true, "mainKey": target.mainKey, "budget": geminiReadBudget},
		geminiTurnsJS+`
    return { messages, omitted, status };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemotePage{}, err
	}
	if err := geminiError(r.Error); err != nil {
		return provider.RemotePage{}, err
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	role := func(owner bool) string {
		if owner {
			return protocol.RoleUser
		}
		return protocol.RoleAssistant
	}
	// A message the page could not answer in full is read in parts, within geminiMaxPartRuns runs for the whole
	// page; what is still incomplete stays flagged truncated and is completed by a later sync (the store keeps the
	// longest copy). What the caller already keeps in full (opts.Known) is not read again, and what it keeps only the
	// beginning of (opts.Partial) is resumed from where that ends, so every sync gets further.
	runs := geminiMaxPartRuns
	// resume is where reading message id starts: the page's cut, or the stored beginning when it is longer.
	resume := func(id, cut string) string {
		if p, ok := opts.Partial[id]; ok && len(p) > len(cut) && strings.HasPrefix(p, cut) {
			return p
		}
		return cut
	}
	out := make([]provider.RemoteMessage, 0, len(r.Messages)+len(r.Omitted))
	for _, m := range r.Messages {
		images := geminiImageBlocks(m.Images)
		if m.ID == "" || (!m.Truncated && strings.TrimSpace(m.Text) == "" && len(images) == 0) {
			continue
		}
		if !m.Truncated && strings.TrimSpace(m.Text) == "" {
			out = append(out, provider.RemoteMessage{ExternalID: m.ID, Role: role(m.Owner), Blocks: images, CreateTimeMs: m.At, Position: m.At})
			continue
		}
		block := protocol.Block{Type: "text", Text: m.Text}
		if m.Truncated {
			if k, ok := opts.Known[m.ID]; ok && k >= m.FullChars {
				// Kept in full already: the page's beginning, flagged truncated, never replaces it (store.keepStored).
				block.Truncated, block.FullChars = true, m.FullChars
			} else {
				text, complete, total, _ := geminiSite{}.fetchMessageText(ctx, a, credential, target, id, turns, m.ID, resume(m.ID, m.Text), m.Text, &runs)
				block.Text = text
				if !complete {
					block.Truncated, block.FullChars = true, max(m.FullChars, total)
				}
			}
			if strings.TrimSpace(block.Text) == "" && len(images) == 0 {
				continue
			}
		}
		blocks := []protocol.Block{block}
		if strings.TrimSpace(block.Text) == "" {
			blocks = blocks[:0]
		}
		out = append(out, provider.RemoteMessage{
			ExternalID:   m.ID,
			ReplyTo:      m.ReplyTo,
			Role:         role(m.Owner),
			Blocks:       append(blocks, images...),
			CreateTimeMs: m.At,
			Position:     m.At,
		})
	}
	added := false
	for _, o := range r.Omitted { // newest first
		if runs <= 0 {
			break
		}
		// An empty message has nothing to read; one kept in full already is not read again, so the runs reach
		// further back each sync until every omitted message is kept.
		if o.ID == "" || o.Chars <= 0 {
			continue
		}
		if k, ok := opts.Known[o.ID]; ok && k >= o.Chars {
			continue
		}
		text, complete, total, err := geminiSite{}.fetchMessageText(ctx, a, credential, target, id, turns, o.ID, resume(o.ID, ""), "", &runs)
		if err != nil || strings.TrimSpace(text) == "" {
			continue
		}
		block := protocol.Block{Type: "text", Text: text}
		if !complete {
			block.Truncated, block.FullChars = true, max(o.Chars, total)
		}
		out = append(out, provider.RemoteMessage{
			ExternalID:   o.ID,
			Role:         role(o.Owner),
			Blocks:       []protocol.Block{block},
			CreateTimeMs: o.At,
			Position:     o.At,
		})
		added = true
	}
	if added {
		slices.SortStableFunc(out, func(x, y provider.RemoteMessage) int { return cmp.Compare(x.Position, y.Position) })
	}
	return provider.RemotePage{Messages: out, Status: geminiPageStatus(r.Status)}, nil
}

// fetchMessageText completes one message the page could not answer in full: it reads parts of at most
// geminiPartBudget bytes of message id of task (within its newest turns turns) from the end of have until done, each
// run taken from *runs. Each part checks the end of the text so far against the message's (fitJS's __fitPart): when
// the message changed since (edited or regenerated), have is dropped and the read starts over from cut (the page's
// own beginning of it), and then from the start, so a stale beginning is never stitched to a new end. The text so
// far, whether it is complete and the whole text's length (UTF-16 units, 0 when no part said it) are returned; an
// error is the first part's only.
func (geminiSite) fetchMessageText(ctx context.Context, a *Adapter, credential string, target geminiAccountTarget, task string, turns int, id, have, cut string, runs *int) (text string, complete bool, total int, err error) {
	// starts are the beginnings to read on from, in order, each tried when the one before it no longer matches.
	starts := []string{have}
	if cut != have {
		starts = append(starts, cut)
	}
	if cut != "" {
		starts = append(starts, "")
	}
	text = starts[0]
	from := len16(text)
	for got := false; *runs > 0; got = true {
		*runs--
		var r struct {
			Error    string      `json:"error"`
			Part     *geminiPart `json:"part"`
			AuthUser *int        `json:"authUser"`
		}
		part := map[string]any{"id": id, "offset": from}
		if text != "" {
			part["tail"] = tail16(text)
		}
		script := geminiScriptFor(target, map[string]any{"task": task, "turns": turns, "checkRunning": false, "mainKey": target.mainKey,
			"budget": geminiPartBudget, "part": part}, geminiTurnsJS+`
    return { part };
`)
		err := a.run(ctx, credential, script, &r)
		if err == nil {
			err = geminiError(r.Error)
		}
		if err == nil && r.Part != nil && r.Part.Mismatch {
			a.noteAuthUser(target.cred, r.AuthUser)
			if len(starts) > 1 {
				starts = starts[1:]
				text, from, total = starts[0], len16(starts[0]), 0
				continue
			}
			return text, false, total, nil // the start (offset 0, no tail) always matches
		}
		if err == nil && (r.Part == nil || r.Part.Offset != from) {
			err = &provider.Error{Code: provider.CodeNotFound}
		}
		if err != nil {
			if got {
				err = nil
			}
			return text, false, total, err
		}
		a.noteAuthUser(target.cred, r.AuthUser)
		text += r.Part.Text
		from += len16(r.Part.Text)
		total = r.Part.TotalChars
		if r.Part.Done {
			return text, true, total, nil
		}
		if r.Part.Text == "" {
			return text, false, total, nil
		}
	}
	return text, false, total, nil
}

func (geminiSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	id := geminiTarget(session)
	if id == "" {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	target := a.geminiTarget(credential)
	model := strings.TrimSpace(msg.Model)
	var r struct {
		Error    string `json:"error"`
		Sent     bool   `json:"sent"`
		Clicked  bool   `json:"clicked"`
		Answered bool   `json:"answered"`
		ID       string `json:"id"`
		Model    string `json:"model"`
		AuthUser *int   `json:"authUser"`
		// Answer is the beginning of the turn's answer once written, Notice a notice the page showed instead.
		Answer string `json:"answer"`
		Notice string `json:"notice"`
	}
	if err := a.runSend(ctx, credential, geminiSendScriptWithModelFor(target, id, text, model), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	switch r.Error {
	case "auth", "account mismatch", "no task", "model unavailable":
		return provider.SendResult{}, geminiError(r.Error)
	case "human check", "http 429":
		// Refused before anything was typed: nothing went out.
		return provider.SendResult{}, geminiError(r.Error)
	case "needs attention":
		// The conversation is paused on an in-page confirmation card (e.g. Run Command Allow / Don't allow):
		// nothing was typed, so the owner or an active AlwaysAllowLease can resolve the card safely.
		return provider.SendResult{}, &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	case "busy", "not sent":
		// Gemini still writing an answer in the conversation, or the message still in the composer after the wait
		// (cleared from it): it did not go, and can be sent again.
		return provider.SendResult{}, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	if !r.Sent {
		code := provider.CodeUpstreamError
		if r.Error != "" {
			code = provider.CodeOf(geminiError(r.Error))
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: code}, nil
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	ext := ""
	if r.ID != "" {
		ext = r.ID + ":u" // as listMessages names the user's turn
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: ext, Model: strings.TrimSpace(r.Model),
		Quota: geminiQuotaLimited(time.Now(), r.Answer, r.Notice)}, nil
}

// geminiQuotaLimited is the reading a send reports when Gemini answered it with its own usage-limit refusal (in the
// answer, or a notice on the page) instead of an answer: the account is then shown exhausted (until the time the
// refusal names, when it names one) and the club holds its next sends back rather than sending into the same
// refusal (agx's quota_limited). nil for anything else.
func geminiQuotaLimited(now time.Time, answer, notice string) []provider.QuotaReading {
	for _, t := range []string{answer, notice} {
		if provider.QuotaLimitedText(t) {
			return []provider.QuotaReading{provider.QuotaLimitedReading(provider.QuotaResetFromText(t, now))}
		}
	}
	return nil
}

// geminiSendScript sends text into conversation id ("main" for the main chat) on the default account.
func geminiSendScript(id, text string) string {
	return geminiSendScriptWithModelFor(geminiLegacyTarget(), id, text, "")
}

// geminiSendScriptFor sends text into conversation id ("main" for the main chat) for target without changing model.
func geminiSendScriptFor(target geminiAccountTarget, id, text string) string {
	return geminiSendScriptWithModelFor(target, id, text, "")
}

// geminiSendScriptWithModelFor sends text into conversation id ("main" for the main chat) for target, switching to
// model (when non-empty) and verifying selection before typing and before sending. For multi-account bindings it
// resolves the account's /u/<n> index (healing index drift by email) and verifies the logged-in email matches
// target.email before touching the composer, so a send can never land in the wrong Google account or wrong model.
func geminiSendScriptWithModelFor(target geminiAccountTarget, id, text, model string) string {
	args, _ := json.Marshal(map[string]any{
		"text":         text,
		"id":           id,
		"model":        strings.TrimSpace(model),
		"answerWaitMs": geminiAnswerWaitMs,
		"budgetMs":     int((geminiSendTimeout - 10*time.Second) / time.Millisecond),
		"targetEmail":  target.wantEmail(),
		"authUser":     target.authUser,
		"scoped":       target.hasExplicitAccount(),
	})
	return fmt.Sprintf(`
const ARGS0 = %s;
const MAIN_KEY = %q, LEGACY_MAIN_KEY = %q, SEL = %q, SEND = %q, STOP = %q, QUERY = %q, QUERY_TEXT = %q, CHAT_MODE = %q;
const sleep = ms => new Promise(r => setTimeout(r, ms));
// Every wait is held to what is left of the run (ARGS0.budgetMs from its start), so it ends with an answer.
const T0 = Date.now();
const left = () => Math.max(0, ARGS0.budgetMs - (Date.now() - T0));
const norm = t => String(t || "").replace(/\s+/g, " ").trim();
const onGemini = async () => /^https:\/\/gemini\.google\.com\//.test(String(await Promise.resolve().then(() => page.url()).catch(() => "")));
const busy = () => page.evaluate((stop) => !!document.querySelector(stop), STOP).catch(() => false);
const waitIdle = async (ms) => {
  const end = Date.now() + Math.min(ms, left());
  while (await busy()) {
    if (Date.now() >= end) return false;
    await sleep(1000);
  }
  return true;
};
%s
%s
// 1. Not under an answer being written in this tab: still writing after the wait, the page is not left (that
// would lose the turn it answers) and the send is refused.
if ((await onGemini()) && !(await waitIdle(30000))) return { error: "busy" };
// 2. Resolve the target account (/u/<n> and email) and conversation.
let baseApp = "https://gemini.google.com/app";
let resolvedAuthUser = null;
if (ARGS0.scoped) {
  const acct = await __ensureGeminiAccount(page, ARGS0.targetEmail, ARGS0.authUser, "/app", true);
  if (!acct || acct.error) return { error: (acct && acct.error) || "auth" };
  resolvedAuthUser = acct.authUser;
  baseApp = "https://gemini.google.com/u/" + resolvedAuthUser + "/app";
}
let target = ARGS0.id === "main" ? "" : ARGS0.id;
if (ARGS0.id === "main") {
  if (!ARGS0.scoped && !(await onGemini())) {
    await page.goto(baseApp);
    await page.waitForLoadState("domcontentloaded").catch(() => {});
  }
  target = await page.evaluate(([k, lk]) => {
%s
%s
    return __readScoped(k, lk);
  }, [MAIN_KEY, LEGACY_MAIN_KEY]).catch(() => "");
}
const fresh = !target;
const here = String(await Promise.resolve().then(() => page.url()).catch(() => "")).replace(/[?#].*$/, "");
const wantURL = baseApp + (target ? "/" + target : "");
const canonicalZeroURL = resolvedAuthUser === 0 ? ("https://gemini.google.com/app" + (target ? "/" + target : "")) : "";
if (fresh || (here !== wantURL && (!canonicalZeroURL || here !== canonicalZeroURL))) {
  await page.goto(wantURL);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
  if (ARGS0.scoped) await __waitGeminiReady(page, 5000);
}
const checkSignedIn = async () => page.evaluate(([wantEmail, wantAuthUser]) => {
%s
%s
  if (__humanCheck()) return { error: "human check" };
  const ok = location.hostname === "gemini.google.com" && !!(window.WIZ_global_data && window.WIZ_global_data.SNlM0e);
  if (!ok) return { error: "auth" };
  if (wantEmail) {
    const info = __accountInfo();
    if (info.email !== wantEmail) return { error: "account mismatch" };
  } else if (typeof wantAuthUser === "number" && wantAuthUser >= 0) {
    const info = __accountInfo();
    if (info.authUser !== wantAuthUser) return { error: "account mismatch" };
  }
  return { ok: true };
}, [ARGS0.targetEmail, resolvedAuthUser]);
const signedIn = await checkSignedIn();
if (signedIn.error) return { error: signedIn.error };
const look = () => page.evaluate(([sel, query, queryText]) => {
  const qs = [...document.querySelectorAll(query)];
  const lastQ = qs[qs.length - 1];
  const lines = lastQ ? [...lastQ.querySelectorAll(queryText)] : [];
  return {
    turns: qs.length,
    last: lines.length ? lines.map(l => l.innerText).join("\n") : ((lastQ || {}).innerText || ""),
    draft: ((document.querySelector(sel) || {}).innerText) || "",
    path: String(location.pathname),
  };
}, [SEL, QUERY, QUERY_TEXT]);
await page.waitForSelector("loc=css:" + SEL, { state: "visible", timeout: 15000 });
let before = await look();
if (!fresh) {
  for (let i = 0; i < 15 && before.turns === 0 && left() > 0; i++) {
    await sleep(1000);
    before = await look();
  }
  if (before.turns === 0) {
    if (ARGS0.id !== "main") return { error: "no task" };
    // The main chat's conversation is gone: a new one in this account.
    await page.goto(baseApp);
    await page.waitForLoadState("domcontentloaded").catch(() => {});
    if (ARGS0.scoped) {
      await __waitGeminiReady(page, 5000);
      const recheck = await checkSignedIn();
      if (recheck.error) return { error: recheck.error };
    }
    await page.waitForSelector("loc=css:" + SEL, { state: "visible", timeout: 15000 });
    before = await look();
    before.fresh = true;
  }
}
const isNew = fresh || !!before.fresh;
if (isNew) {
  // A new conversation is a chat, not a task.
  await page.click("loc=css:" + CHAT_MODE, { timeout: 3000 }).catch(() => {});
}
// 3. Not while Gemini still writes an answer in the conversation (live DOM stop button).
if (!(await waitIdle(20000))) return { error: "busy" };
// 3.2. Busy / needs-attention double-check via Gemini's sidebar task status RPC (MaZiqc): even if the DOM stop
// button momentarily flickers between tool steps or disappears while paused on an in-page confirmation card, never
// interrupt a running remote task or type over a pending approval card (preserving AlwaysAllowLease / pending_action).
const checkSidebarStatus = async (convID) => page.evaluate(async (cid) => {
%s
  try {
    const waitList = await __tasks([3, 5], 30);
    if (waitList.some(t => t.id === cid)) return { status: "waiting" };
    const runList = await __tasks([2], 30);
    if (runList.some(t => t.id === cid)) return { status: "running" };
    return { status: "idle" };
  } catch (e) {
    // Minimal DOM-only test harnesses or transient RPC hiccups fall back to the DOM stop-button check above.
    return { status: "unknown" };
  }
}, convID).catch(() => ({ status: "unknown" }));
if (!isNew && target) {
  let sb = await checkSidebarStatus(target);
  if (sb.status === "waiting") return { error: "needs attention" };
  if (sb.status === "running") {
    const sbEnd = Date.now() + Math.min(10000, left());
    while (sb.status === "running" && Date.now() < sbEnd) {
      await sleep(1000);
      if (await busy()) continue;
      sb = await checkSidebarStatus(target);
    }
    if (sb.status === "waiting") return { error: "needs attention" };
    if (sb.status === "running") return { error: "busy" };
  }
}
// 3.5. Switch to the target model (if requested) before typing anything; never silently send with the wrong model.
let selectedModel = "";
if (ARGS0.model) {
  const picked = await __selectGeminiModel(page, ARGS0.model, left);
  if (!picked || picked.error) return { error: (picked && picked.error) || "model unavailable", detail: picked && picked.detail };
  selectedModel = picked.model || ARGS0.model;
}
// 4. Gemini puts back a draft it kept for the conversation a moment after the page shows: wait for the composer to
// settle, empty it, type, and send only when it holds exactly this text.
const settle = async () => {
  let prev = null;
  for (let i = 0, same = 0; i < 12 && same < 2 && left() > 0; i++) {
    const d = (await look()).draft;
    same = d === prev ? same + 1 : 0;
    prev = d;
    await sleep(400);
  }
};
const setDraft = async (t) => {
  await page.click("loc=css:" + SEL).catch(() => {});
  await page.evaluate((sel) => {
    const el = document.querySelector(sel);
    if (!el) return;
    el.focus();
    const r = document.createRange();
    r.selectNodeContents(el);
    const s = getSelection();
    s.removeAllRanges();
    s.addRange(r);
    document.execCommand("delete");
  }, SEL);
  if (t) await page.keyboard.insertText(t);
  await sleep(400);
  return norm((await look()).draft) === norm(t);
};
await settle();
let ready = await setDraft(ARGS0.text);
if (!ready) {
  await settle();
  ready = await setDraft(ARGS0.text);
}
if (!ready) {
  await setDraft("");
  return { error: "not sent" };
}
if (ARGS0.model) {
  const chk = await __verifyGeminiModel(page, selectedModel || ARGS0.model);
  if (!chk.ok) {
    await setDraft("");
    return { error: "model unavailable", detail: "lost" };
  }
  if (chk.current) selectedModel = chk.current;
}
const want = norm(ARGS0.text);
before = { ...(await look()), fresh: before.fresh };
// 4.5. Pre-send route identity guard: confirm the tab is still on target (never send into a drifted /app or another chat).
if (!isNew && target) {
  const curMatch = String(before.path || "").match(/\/(?:u\/\d+\/)?app\/([^/?#]+)/);
  if (!curMatch || curMatch[1].replace(/^c_/, "") !== String(target).replace(/^c_/, "")) {
    await setDraft("");
    return { error: "not sent", cause: "conversation drift" };
  }
}
const went = (now) => (now.turns > before.turns || (isNew && now.turns > 0)) && norm(now.last) === want;
// The page's notice before sending: only one that shows after the click can be about this send.
const readNotice = () => page.evaluate(() => {
  const el = document.querySelector("mat-snack-bar-container, .mat-mdc-snack-bar-container, simple-snack-bar");
  return el ? String(el.innerText || "").slice(0, 400) : "";
}).catch(() => "");
const noticeBefore = await readNotice();
const clicked = await page.click("loc=css:" + SEND, { timeout: 3000 }).then(() => true).catch(() => false);
if (!clicked) await page.press("loc=css:" + SEL, "Enter");
let now = before, pressed = !clicked;
for (let i = 0; i < 20 && left() > 0; i++) {
  await sleep(1000);
  now = await look();
  if (went(now)) break;
  if (!pressed && i >= 3 && norm(now.draft).includes(want) && !(await busy())) {
    // Gemini did not take the click: the text is still in the composer.
    pressed = true;
    await page.press("loc=css:" + SEL, "Enter").catch(() => {});
  }
}
if (!went(now)) {
  if (norm(now.draft).includes(want)) {
    await setDraft("");
    return { clicked, error: "not sent" };
  }
  return { sent: false, clicked };
}
// 5. Sent. A new main conversation's id is kept as soon as the page shows its address, before the answer is waited
// for, so a run cut short still keeps it.
const pathID = async () => ((await look()).path.match(/\/app\/([0-9a-f]{8,})/) || [])[1] || "";
let kept = "";
if (isNew && ARGS0.id === "main") {
  for (let i = 0; i < 10 && !kept && left() > 0; i++) {
    kept = await pathID();
    if (!kept) await sleep(500);
  }
  if (kept) await page.evaluate(([k, v]) => { try { localStorage.setItem(k, v); } catch (e) {} }, [MAIN_KEY, kept]).catch(() => {});
}
// Then the answer is waited for (leaving the page before it is written loses the turn), and the turn named from
// Gemini's record.
const answered = await waitIdle(Math.min(ARGS0.answerWaitMs, left() - 8000));
const found = await page.evaluate(async ([want, path, fresh]) => {
%s
  const n = t => String(t || "").replace(/\s+/g, " ").trim();
  // The turn's id, and the beginning of its answer (so a quota refusal written in place of an answer is told).
  const turnOf = async (conv) => {
    const v = await __rpc("hNvQHb", ["c_" + conv, 3, null, 1, [0], [4], null, 1]);
    const t = ((v && v[0]) || []).find(t => Array.isArray(t) && Array.isArray(t[0]) && n(t[2] && t[2][0] && t[2][0][0]).includes(want));
    if (!t) return { turn: "", answer: "" };
    const cand = t[3] && t[3][0] && t[3][0][0];
    const answer = cand && cand[1] && typeof cand[1][0] === "string" ? cand[1][0].slice(0, 800) : "";
    return { turn: String(t[0][1] || ""), answer };
  };
  try {
    let conv = (String(location.pathname).match(/\/app\/([0-9a-f]{8,})/) || [])[1] || "";
    if (conv) return { conv, ...(await turnOf(conv)) };
    if (!fresh) return { conv: "", turn: "" };
    // A new conversation the address does not show yet: the newest chat with this turn.
    for (const c of await __tasks([1], 3)) {
      const t = await turnOf(c.id);
      if (t.turn) return { conv: c.id, ...t };
    }
  } catch (e) {}
  return { conv: "", turn: "" };
}, [want, "", isNew]).catch(() => ({ conv: "", turn: "" }));
const conv = found.conv, turn = found.turn;
// A notice Gemini shows instead of answering (a snack bar: a usage limit, an error), read without touching it; one
// already there before the click is not this send's.
const noticeNow = await readNotice();
const notice = noticeNow && noticeNow !== noticeBefore ? noticeNow : "";
if (isNew && ARGS0.id === "main" && conv && conv !== kept) {
  await page.evaluate(([k, v]) => { try { localStorage.setItem(k, v); } catch (e) {} }, [MAIN_KEY, conv]).catch(() => {});
}
const out = { sent: true, clicked, answered, id: turn, conversation: conv };
if (answered && found.answer) out.answer = found.answer;
if (notice) out.notice = notice;
if (selectedModel) out.model = selectedModel;
if (resolvedAuthUser !== null) out.authUser = resolvedAuthUser;
return out;
`, args, target.mainKey, geminiMainKey, geminiComposerSel, geminiSendSel, geminiStopSel, geminiQuerySel, geminiQueryTextSel, geminiChatModeSel,
		geminiEnsureAccountHelpersJS(), geminiModelPickerHelpersJS(), geminiAccountInfoJS, geminiStorageJS, geminiHumanCheckJS, geminiAccountInfoJS, geminiPrelude, geminiPrelude)
}

// readQuota reads Gemini's real usage windows (Current usage + Weekly limit and their reset times) from
// https://gemini.google.com[/u/<n>]/usage?hl=en inside an isolated temporary page (task.newPage) so the active
// Gemini chat tab is never navigated away or disturbed while answering.
func (geminiSite) readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	target := a.geminiTarget(credential)
	qArgs, _ := json.Marshal(map[string]any{
		"targetEmail": target.wantEmail(),
		"authUser":    target.authUser,
		"scoped":      target.hasExplicitAccount(),
		"maxProbe":    geminiMaxProbeAccounts,
	})
	script := fmt.Sprintf(`
if (typeof task === "undefined" || !task || typeof task.newPage !== "function") {
  return { unavailable: true };
}
const QARGS = %s;
const __busy = async () => page.evaluate((stop) => location.hostname === "gemini.google.com" && !!document.querySelector(stop), %q).catch(() => false);
%s
const qp = await task.newPage();
let out = { unavailable: true };
try {
  const readUsagePage = async (url) => {
    await qp.goto(url);
    await qp.waitForFunction(() => {
      if (/accounts\.google\.com/i.test(location.hostname) || /\/sorry\b/i.test(location.pathname || "")) return true;
      const el = document.querySelector("main") || document.body;
      const t = (el && el.innerText) || "";
      return /%%\s*used|已使用\s*\d|Usage limits|用量限额/i.test(t);
    }, undefined, { timeout: 10000 }).catch(() => {});
    return qp.evaluate(() => {
%s
      const url = String(location.href || "");
      if (/accounts\.google\.com/i.test(url)) return { error: "auth" };
      if (/\/sorry\b/i.test(String(location.pathname || ""))) return { error: "human check" };
      const info = __accountInfo();
      const main = document.querySelector("main") || document.body;
      const text = String((main && main.innerText) || "");
      const now = new Date();
      const parseReset = (line) => {
        if (!line) return 0;
        let m = line.match(/Resets(?:\s+tomorrow)?\s+at\s+(\d{1,2}):(\d{2})(?:\s*(AM|PM))?/i);
        if (m) {
          let h = parseInt(m[1], 10), min = parseInt(m[2], 10);
          const ap = (m[3] || "").toUpperCase();
          if (ap === "PM" && h < 12) h += 12;
          if (ap === "AM" && h === 12) h = 0;
          const d = new Date(now.getFullYear(), now.getMonth(), now.getDate(), h, min, 0, 0);
          if (/tomorrow/i.test(line) || d.getTime() <= now.getTime()) d.setDate(d.getDate() + 1);
          return d.getTime();
        }
        m = line.match(/Resets(?:\s+on)?\s+([A-Za-z]{3,9})\s+(\d{1,2})(?:,?\s*(\d{4}))?\s+at\s+(\d{1,2}):(\d{2})(?:\s*(AM|PM))?/i);
        if (m) {
          const months = { jan:0,feb:1,mar:2,apr:3,may:4,jun:5,jul:6,aug:7,sep:8,oct:9,nov:10,dec:11 };
          const mo = months[m[1].slice(0, 3).toLowerCase()];
          if (mo !== undefined) {
            let h = parseInt(m[4], 10), min = parseInt(m[5], 10);
            const ap = (m[6] || "").toUpperCase();
            if (ap === "PM" && h < 12) h += 12;
            if (ap === "AM" && h === 12) h = 0;
            let yr = m[3] ? parseInt(m[3], 10) : now.getFullYear();
            let d = new Date(yr, mo, parseInt(m[2], 10), h, min, 0, 0);
            if (!m[3] && d.getTime() < now.getTime() - 86400000) d = new Date(yr + 1, mo, parseInt(m[2], 10), h, min, 0, 0);
            return d.getTime();
          }
        }
        return 0;
      };
      const lines = text.split("\n").map(s => s.trim()).filter(Boolean);
      const readBlock = (headerRe) => {
        const idx = lines.findIndex(l => headerRe.test(l));
        if (idx < 0) return null;
        let used = null, resetsAt = 0;
        for (let i = idx + 1; i < Math.min(lines.length, idx + 6); i++) {
          const l = lines[i];
          if (/^(Weekly limit|Current usage|Get |Usage settings|每周限额|当前用量|用量设置)/i.test(l)) break;
          const pm = l.match(/(\d+(?:\.\d+)?)\s*%%\s*used/i) || l.match(/已使用\s*(\d+(?:\.\d+)?)\s*%%/);
          if (pm && used === null) used = parseFloat(pm[1]);
          if (!resetsAt && /Resets/i.test(l)) resetsAt = parseReset(l);
        }
        if (used === null) return null;
        return { used, resetsAt };
      };
      const current = readBlock(/^(Current usage|当前用量)$/i);
      const weekly = readBlock(/^(Weekly limit|每周限额)$/i);
      if (!current && !weekly) return { unavailable: true, email: info.email, authUser: info.authUser };
      return { current, weekly, email: info.email, authUser: info.authUser };
    });
  };
  if (!QARGS.scoped) {
    out = await readUsagePage("https://gemini.google.com/usage?hl=en");
    // A legacy credential pinned to its paired account never reports another account's quota, nor one of a page
    // that does not say whose it is (fails closed).
    const pinned = String(QARGS.targetEmail || "").trim().toLowerCase();
    if (pinned && out && !out.error && String(out.email || "").trim().toLowerCase() !== pinned) out = { error: "account mismatch" };
  } else {
    // Always verify and resolve the target Google account (with drift healing) on the isolated temp page before
    // reading /u/<idx>/usage?hl=en so another account's quota can never leak even if /usage omits WIZ email metadata.
    const wantEmail = String(QARGS.targetEmail || "").trim().toLowerCase();
    const startIdx = typeof QARGS.authUser === "number" && QARGS.authUser >= 0 ? QARGS.authUser : 0;
    const acct = await __ensureGeminiAccount(qp, wantEmail, startIdx, "/app", false);
    if (!acct || acct.error) {
      out = { error: (acct && acct.error) || "account mismatch" };
    } else {
      const idx = acct.authUser >= 0 ? acct.authUser : startIdx;
      const res = await readUsagePage("https://gemini.google.com/u/" + idx + "/usage?hl=en");
      if (!res || res.error) {
        out = res || { unavailable: true };
      } else if (res.authUser !== idx || (wantEmail && res.email && res.email !== wantEmail)) {
        out = { error: "account mismatch" };
      } else {
        out = { ...res, authUser: idx };
      }
    }
  }
} finally {
  await qp.close().catch(() => {});
}
// Tell recycleScript if the main Gemini chat tab is still answering so tab recycling never drops a live reply.
if (out && typeof out === "object") out.busy = await __busy();
return out;
`, qArgs, geminiStopSel, geminiEnsureAccountHelpersJS(), geminiAccountInfoJS)
	var r struct {
		Error       string             `json:"error"`
		Unavailable bool               `json:"unavailable"`
		Current     *geminiUsageWindow `json:"current"`
		Weekly      *geminiUsageWindow `json:"weekly"`
		AuthUser    *int               `json:"authUser"`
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
	a.noteAuthUser(target.cred, r.AuthUser)
	var out []provider.QuotaReading
	appendWindow := func(w *geminiUsageWindow, window string) {
		if w == nil || w.Used == nil {
			return
		}
		used := *w.Used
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
			ResetsAt:   int64(w.ResetsAt),
			Exhausted:  rem <= 0,
			SourceNote: "gemini:usage",
		})
	}
	appendWindow(r.Current, "5h")
	appendWindow(r.Weekly, "week")
	return out, nil
}

type geminiUsageWindow struct {
	Used     *float64 `json:"used"`
	ResetsAt float64  `json:"resetsAt"`
}

// clearUnread marks a conversation read as Gemini does when the owner opens it: the page's own MUAZcd RPC updating
// only the conversation's unread_metadata ([null, [["unread_metadata"]], ["c_<id>", …, [["c_<id>", ""], 0]]]),
// called from any loaded Gemini page of the account, so nothing is opened or reloaded. Nothing is sent and the
// conversation is untouched.
func (geminiSite) clearUnread(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) error {
	target := a.geminiTarget(credential)
	id := geminiTarget(session)
	if id == "" {
		return nil
	}
	var r struct {
		Error    string `json:"error"`
		AuthUser *int   `json:"authUser"`
	}
	script := geminiScriptFor(target, map[string]any{"task": id, "mainKey": target.mainKey}, `
    const raw = ARGS.task === "main" ? __mainID() : ARGS.task;
    if (!raw) return {};
    const cid = "c_" + String(raw).replace(/^c_/, "");
    await __rpc("MUAZcd", [null, [["unread_metadata"]], [cid, null, null, null, null, null, [[cid, ""], 0]]]);
    return {};
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return err
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	return geminiError(r.Error)
}
