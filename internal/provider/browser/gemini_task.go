package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Starting a Gemini task (club.sessions.start, club_agent_start): a new conversation in the composer's 任务 / Tasks
// mode (data-value="40"), the mode that runs on Gemini's remote computer (Debian 12, 2 vCPU, 8 GB, with a terminal),
// with the first message sent in it. The task is then a session of its own (kind task) that later sends continue
// and reads read, as the account's other tasks.
//
// A start never touches the main chat (geminiMainKey) or the remote-computer WebShell's conversation
// (geminiComputerKey). When the page does not switch to 任务 mode (no switch, or the switch not taking), the start is
// refused before anything is typed: it never falls back to a plain chat, where Gemini answers it has no terminal.
//
// The tasks Ensemble started are kept in the page's localStorage (geminiStartedKey, newest first) so a sync names
// them tasks even while Gemini's sidebar still lists one as a plain chat, or does not list it yet.

const (
	// geminiStartedKey is where the page keeps the tasks Ensemble started: [{id, at, title}], newest first.
	geminiStartedKey = "ensemble.gemini.tasks"
	// geminiStartedMax is how many started tasks the page keeps.
	geminiStartedMax = 30
	// geminiStartedGrace is how long a started task the sidebar does not list yet is still listed as a task.
	geminiStartedGrace = 30 * time.Minute
	// geminiTaskTitle is an untitled task's title.
	geminiTaskTitle = "Gemini 任务"
	// geminiTitleRunes is the most runes of the first message a started task is titled with before Gemini names it.
	geminiTitleRunes = 40
)

// geminiStarted is one task Ensemble started, as the page keeps it.
type geminiStarted struct {
	ID    string `json:"id"`
	At    int64  `json:"at"`
	Title string `json:"title"`
}

// geminiStartTitle is a started task's title before Gemini names it: the one asked for, or the first message's first
// line, cut short.
func geminiStartTitle(title, text string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0])
	if utf8.RuneCountInString(line) > geminiTitleRunes {
		line = string([]rune(line)[:geminiTitleRunes]) + "…"
	}
	if line == "" {
		return geminiTaskTitle
	}
	return line
}

// createSession opens a new Gemini task with text as its first message, optionally switching to opts.Model before
// sending.
func (geminiSite) createSession(ctx context.Context, a *Adapter, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return provider.RemoteSession{}, provider.SendResult{}, errors.New("empty message")
	}
	target := a.geminiTarget(credential)
	title := geminiStartTitle(opts.Title, text)
	model := strings.TrimSpace(opts.Model)
	var r struct {
		Error        string `json:"error"`
		Cause        string `json:"cause"`
		Sent         bool   `json:"sent"`
		Clicked      bool   `json:"clicked"`
		Answered     bool   `json:"answered"`
		ID           string `json:"id"`
		Conversation string `json:"conversation"`
		Model        string `json:"model"`
		AuthUser     *int   `json:"authUser"`
	}
	started := time.Now().UnixMilli()
	if err := a.runSend(ctx, credential, geminiStartTaskScriptWithModelFor(target, title, text, model, started), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			// Signed out, or the script never reached the browser (no driver, the tab never free): nothing went.
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		// The run ended without its answer: the message may have gone.
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	switch r.Error {
	case "":
	case "auth", "account mismatch", "human check", "http 429", "model unavailable":
		return provider.RemoteSession{}, provider.SendResult{}, geminiError(r.Error)
	case "task mode":
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeTaskMode}
	case "busy":
		// Nothing went out (the primary tab was still writing an answer and could not isolate into a separate page):
		// retryable browser busy, not an upstream Gemini failure.
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	case "not sent":
		// Nothing went out: it can be started again. Classify page/selector timeouts as BROWSER_BUSY rather than
		// swallowing them into a generic UPSTREAM_ERROR.
		if isBrowserTimeoutOrBusy(r.Cause) {
			return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	default:
		if !r.Sent {
			return provider.RemoteSession{}, provider.SendResult{}, geminiError(r.Error)
		}
	}
	conv := strings.TrimPrefix(strings.TrimSpace(r.Conversation), "c_")
	if !r.Sent || conv == "" {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	prefix := target.effectivePrefix(r.AuthUser)
	ref := map[string]string{"url": geminiAppURL(prefix, conv), "status": geminiRunning}
	selectedModel := strings.TrimSpace(r.Model)
	if selectedModel != "" {
		ref["model"] = selectedModel
	}
	sess := provider.RemoteSession{
		ExternalID: conv,
		Title:      title,
		Kind:       protocol.KindTask,
		// The time of the owner's first message, the task's own first activity.
		LastActivityMs: started,
		CanSend:        true,
		Ref:            ref,
	}
	res := provider.SendResult{Status: provider.Sent, Model: selectedModel}
	if turn := strings.TrimSpace(r.ID); turn != "" {
		res.ExternalID = turn + ":u" // as listMessages names the user's turn
		res.Messages = []provider.RemoteMessage{{
			ExternalID:   res.ExternalID,
			Role:         protocol.RoleUser,
			Blocks:       []protocol.Block{{Type: "text", Text: text}},
			CreateTimeMs: started,
			Position:     started,
		}}
	}
	return sess, res, nil
}

// geminiTaskModeJS defines taskMode(p): whether the composer's 任务 switch (TASK_MODE) is the selected one ("on"),
// shown but not selected ("off") or not on the page ("missing"). Selected is its button pressed, or its segment
// marked selected (testdata/gemini/new-chat.html).
const geminiTaskModeJS = `
const taskMode = (p) => (p || page).evaluate((sel) => {
  const b = document.querySelector(sel);
  if (!b) return "missing";
  if (typeof b.getAttribute === "function" && b.getAttribute("aria-pressed") === "true") return "on";
  const seg = typeof b.closest === "function" ? b.closest("gem-segmented-button") : null;
  if (seg && seg.classList && seg.classList.contains("gem-segmented-button-selected")) return "on";
  return "off";
}, TASK_MODE).catch(() => "missing");
`

// geminiStartTaskScript opens a new conversation on the default account, switches it to 任务 mode and sends text.
func geminiStartTaskScript(title, text string, at int64) string {
	return geminiStartTaskScriptWithModelFor(geminiLegacyTarget(), title, text, "", at)
}

// geminiStartTaskScriptFor opens a new conversation for target (/u/<n>/app with strict email verification and index
// drift healing for multi-account bindings), switches it to 任务 mode and sends text without changing model.
func geminiStartTaskScriptFor(target geminiAccountTarget, title, text string, at int64) string {
	return geminiStartTaskScriptWithModelFor(target, title, text, "", at)
}

// geminiStartTaskScriptWithModelFor opens a new conversation for target (/u/<n>/app with strict email verification and
// index drift healing for multi-account bindings), switches it to 任务 mode, selects model (when non-empty) and
// verifies both Task mode and model before sending text as its first message. When the account's primary tab is busy
// (e.g. an earlier long-running Gemini Task is still active in it) and task.newPage is available, the new task starts
// in an isolated temporary page that is closed on exit so the running task is undisturbed and consecutive starts succeed.
func geminiStartTaskScriptWithModelFor(target geminiAccountTarget, title, text, model string, at int64) string {
	args, _ := json.Marshal(map[string]any{
		"text":         text,
		"title":        title,
		"model":        strings.TrimSpace(model),
		"at":           at,
		"max":          geminiStartedMax,
		"answerWaitMs": geminiAnswerWaitMs,
		"budgetMs":     int((geminiSendTimeout - 10*time.Second) / time.Millisecond),
		"targetEmail":  target.email,
		"authUser":     target.authUser,
		"scoped":       target.hasExplicitAccount(),
	})
	return fmt.Sprintf(`
const ARGS0 = %s;
const STARTED_KEY = %q, LEGACY_STARTED_KEY = %q, SEL = %q, SEND = %q, STOP = %q, QUERY = %q, QUERY_TEXT = %q, TASK_MODE = %q;
const sleep = ms => new Promise(r => setTimeout(r, ms));
const T0 = Date.now();
const left = () => Math.max(0, ARGS0.budgetMs - (Date.now() - T0));
const norm = t => String(t || "").replace(/\s+/g, " ").trim();
const onGemini = async (p) => /^https:\/\/gemini\.google\.com\//.test(String(await Promise.resolve().then(() => p.url()).catch(() => "")));
const busy = (p) => p.evaluate((stop) => !!document.querySelector(stop), STOP).catch(() => false);
const waitIdle = async (p, ms) => {
  const end = Date.now() + Math.min(Math.max(0, ms), left());
  while (await busy(p)) {
    if (Date.now() >= end) return false;
    await sleep(1000);
  }
  return true;
};
%s
%s
%s
const hasNewPage = typeof task !== "undefined" && task && typeof task.newPage === "function";
let wp = page;
let tempPage = false;
try {
let resolvedAuthUser = null;
// Steps 1 to 3 type nothing: whatever fails there (a page that does not load, no composer, wrong account) did not send.
const prep = await (async () => {
try {
// 1. Do not disturb an active answer or long-running task in the primary tab. When it is busy on Gemini and
// task.newPage() is available, isolate the new task start in a fresh page; otherwise wait briefly before refusing.
if ((await onGemini(page)) && (await busy(page))) {
  if (hasNewPage) {
    try {
      wp = await task.newPage();
      tempPage = true;
    } catch (e) {
      wp = page;
      tempPage = false;
    }
  }
  if (!tempPage && !(await waitIdle(page, 30000))) return { error: "busy" };
}
// 2. A new conversation in the target account.
if (ARGS0.scoped) {
  const acct = await __ensureGeminiAccount(wp, ARGS0.targetEmail, ARGS0.authUser, "/app", false);
  if (!acct || acct.error) return { error: (acct && acct.error) || "auth" };
  resolvedAuthUser = acct.authUser;
} else {
  await wp.goto("https://gemini.google.com/app");
  await wp.waitForLoadState("domcontentloaded").catch(() => {});
  await __waitGeminiReady(wp, 5000);
}
const signedIn = await wp.evaluate(([wantEmail, wantAuthUser]) => {
%s
%s
  if (__humanCheck()) return "human check";
  if (location.hostname !== "gemini.google.com" || !(window.WIZ_global_data && window.WIZ_global_data.SNlM0e)) return "auth";
  if (wantEmail) {
    const info = __accountInfo();
    if (info.email !== wantEmail) return "account mismatch";
  } else if (typeof wantAuthUser === "number" && wantAuthUser >= 0) {
    const info = __accountInfo();
    if (info.authUser !== wantAuthUser) return "account mismatch";
  }
  return "ok";
}, [ARGS0.targetEmail, resolvedAuthUser]);
if (signedIn !== "ok") return { error: signedIn };
const look = () => wp.evaluate(([sel, query, queryText]) => {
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
await wp.waitForSelector("loc=css:" + SEL, { state: "visible", timeout: 15000 });
// Ensure we actually landed on a fresh /app page rather than staying on an earlier conversation route.
let initial = await look();
if (/\/app\/[A-Za-z0-9_-]{8,}/.test(initial.path) || initial.turns > 0) {
  const freshURL = ARGS0.scoped && resolvedAuthUser !== null && resolvedAuthUser >= 0
    ? ("https://gemini.google.com/u/" + resolvedAuthUser + "/app")
    : "https://gemini.google.com/app";
  await wp.goto(freshURL);
  await wp.waitForLoadState("domcontentloaded").catch(() => {});
  await __waitGeminiReady(wp, 5000);
  await wp.waitForSelector("loc=css:" + SEL, { state: "visible", timeout: 15000 });
  initial = await look();
}
const prevConvID = (initial.path.match(/\/app\/([A-Za-z0-9_-]{8,})/) || [])[1] || "";
// 3. 任务 mode, or nothing.
let mode = await taskMode(wp);
for (let i = 0; i < 10 && mode === "missing" && left() > 0; i++) {
  await sleep(500);
  mode = await taskMode(wp);
}
if (mode === "missing") return { error: "task mode", mode };
if (mode !== "on") {
  const switched = await wp.click("loc=css:" + TASK_MODE, { timeout: 3000 }).then(() => true).catch(() => false);
  if (!switched) return { error: "task mode", mode };
  for (let i = 0; i < 10 && left() > 0; i++) {
    mode = await taskMode(wp);
    if (mode === "on") break;
    await sleep(500);
  }
  if (mode !== "on") return { error: "task mode", mode };
}
// 3.5. Target model (if requested), strictly after Task mode so switching modes never resets it.
let selectedModel = "";
if (ARGS0.model) {
  const picked = await __selectGeminiModel(wp, ARGS0.model, left);
  if (!picked || picked.error) return { error: (picked && picked.error) || "model unavailable", detail: picked && picked.detail };
  selectedModel = picked.model || ARGS0.model;
  // Selecting a model must not silently drop Task mode.
  if ((await taskMode(wp)) !== "on") return { error: "task mode", mode: "lost" };
}
return { look, selectedModel, prevConvID };
} catch (e) {
  return { error: "not sent", cause: String((e && e.message) || e) };
}
})();
if (prep.error) return prep;
const look = prep.look;
const prevConvID = prep.prevConvID || "";
let selectedModel = prep.selectedModel || "";
// 4. Type and send.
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
  await wp.click("loc=css:" + SEL).catch(() => {});
  await wp.evaluate((sel) => {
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
  if (t) await wp.keyboard.insertText(t);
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
if ((await taskMode(wp)) !== "on") {
  await setDraft("");
  return { error: "task mode", mode: "lost" };
}
if (ARGS0.model) {
  const chk = await __verifyGeminiModel(wp, selectedModel || ARGS0.model);
  if (!chk.ok) {
    await setDraft("");
    return { error: "model unavailable", detail: "lost" };
  }
  if (chk.current) selectedModel = chk.current;
}
const want = norm(ARGS0.text);
const went = (now) => now.turns > 0 && norm(now.last) === want;
const clicked = await wp.click("loc=css:" + SEND, { timeout: 3000 }).then(() => true).catch(() => false);
if (!clicked) await wp.press("loc=css:" + SEL, "Enter");
let now = await look(), pressed = !clicked;
for (let i = 0; i < 20 && left() > 0 && !went(now); i++) {
  await sleep(1000);
  now = await look();
  if (went(now)) break;
  if (!pressed && i >= 3 && norm(now.draft).includes(want) && !(await busy(wp))) {
    pressed = true;
    await wp.press("loc=css:" + SEL, "Enter").catch(() => {});
  }
}
if (!went(now)) {
  if (norm(now.draft).includes(want)) {
    await setDraft("");
    return { clicked, error: "not sent" };
  }
  return { sent: false, clicked };
}
// 5. The new task's id, kept among the account's started tasks before the answer is waited for.
const keep = (id) => wp.evaluate(([k, lk, e, max]) => {
%s
%s
  try {
    let list = [];
    try { list = JSON.parse(__readScoped(k, lk) || "[]"); } catch (x) {}
    if (!Array.isArray(list)) list = [];
    list = [e, ...list.filter(t => t && t.id !== e.id)].slice(0, max);
    __writeScoped(k, JSON.stringify(list));
  } catch (x) {}
}, [STARTED_KEY, LEGACY_STARTED_KEY, { id, at: ARGS0.at, title: ARGS0.title }, ARGS0.max]).catch(() => {});
const pathID = async () => {
  const id = ((await look()).path.match(/\/app\/([A-Za-z0-9_-]{8,})/) || [])[1] || "";
  return (id && id !== prevConvID) ? id : "";
};
let kept = "";
for (let i = 0; i < 20 && !kept && left() > 0; i++) {
  kept = await pathID();
  if (!kept) await sleep(500);
}
if (kept) await keep(kept);
const answered = await waitIdle(wp, Math.min(ARGS0.answerWaitMs, Math.max(0, left() - 8000)));
const found = await wp.evaluate(async ([want, since, prevConvID]) => {
%s
  const n = t => String(t || "").replace(/\s+/g, " ").trim();
  // The turn with this text, made since the start (since: 0 for any); "" when there is none.
  const turnOf = async (conv, since) => {
    const v = await __rpc("hNvQHb", ["c_" + conv, 3, null, 1, [0], [4], null, 1]);
    const t = ((v && v[0]) || []).find(t => Array.isArray(t) && Array.isArray(t[0]) && n(t[2] && t[2][0] && t[2][0][0]).includes(want) &&
      (!since || __ms(t[4]) >= since));
    return t ? String(t[0][1] || "") : "";
  };
  try {
    const conv = (String(location.pathname).match(/\/app\/([A-Za-z0-9_-]{8,})/) || [])[1] || "";
    if (conv && conv !== prevConvID) return { conv, turn: await turnOf(conv, 0) };
    // The address does not show the new task yet: the most recent task (or newly created chat before sidebar
    // reclassifies it as a task) with this turn made since the start (an older task with the same text, still
    // running, or the main/previous conversation, is not it).
    const skip = new Set([prevConvID, String(__mainID() || "").replace(/^c_/, "").trim()].filter(Boolean));
    const seen = new Set();
    const recent = [];
    const taskList = await __allTasks(5).catch(() => []);
    const chatList = await __tasks([1], 5).catch(() => []);
    for (const c of [...taskList, ...chatList]) {
      if (!c || !c.id || seen.has(c.id) || skip.has(c.id)) continue;
      seen.add(c.id);
      recent.push(c);
    }
    recent.sort((a, b) => b.at - a.at);
    for (const c of recent) {
      const turn = await turnOf(c.id, since);
      if (turn) return { conv: c.id, turn };
    }
  } catch (e) {}
  return { conv: "", turn: "" };
}, [want, ARGS0.at - 120000, prevConvID]).catch(() => ({ conv: "", turn: "" }));
const conv = found.conv || kept;
if (conv && conv !== kept) await keep(conv);
const out = { sent: true, clicked, answered, id: found.turn || "", conversation: conv };
if (selectedModel) out.model = selectedModel;
if (resolvedAuthUser !== null) out.authUser = resolvedAuthUser;
return out;
} finally {
  if (tempPage) {
    await wp.close().catch(() => {});
  }
}
`, args, target.startedKey, geminiStartedKey, geminiComposerSel, geminiSendSel, geminiStopSel, geminiQuerySel, geminiQueryTextSel, geminiTaskModeSel,
		geminiTaskModeJS, geminiEnsureAccountHelpersJS(), geminiModelPickerHelpersJS(), geminiHumanCheckJS, geminiAccountInfoJS, geminiAccountInfoJS, geminiStorageJS, geminiPrelude)
}

// geminiStartedTasks is the started tasks the page answered, by id (the first, newest, of an id kept twice).
func geminiStartedTasks(list []geminiStarted) map[string]geminiStarted {
	out := make(map[string]geminiStarted, len(list))
	for _, t := range list {
		id := strings.TrimPrefix(strings.TrimSpace(t.ID), "c_")
		if id == "" || id == "main" {
			continue
		}
		if _, ok := out[id]; !ok {
			t.ID = id
			out[id] = t
		}
	}
	return out
}
