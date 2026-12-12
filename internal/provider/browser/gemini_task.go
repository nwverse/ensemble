package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	// geminiSidebarTitleRunes is the longest sidebar title taken as a name: a longer one is the first message, not a
	// name.
	geminiSidebarTitleRunes = 80
	// geminiTaskStartWaitMs bounds how long starting a new Gemini Task holds the browser gate and tab lease once
	// the new conversation ID is confirmed in the URL. Tasks execute asynchronously on Google's remote computer,
	// so releasing the UI lock promptly (5s instead of geminiAnswerWaitMs = 60s) lets concurrent tasks and reads
	// proceed while still catching immediate replies.
	geminiTaskStartWaitMs = 5000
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

// geminiListedTitle is a listed conversation's title: the sidebar's, unless it is empty (then the started task's or
// fallback) or so long it is the first message rather than a name (then cut as a started task's is).
func geminiListedTitle(sidebar, started, fallback string) string {
	sidebar = strings.TrimSpace(sidebar)
	switch {
	case sidebar == "":
		if t := strings.TrimSpace(started); t != "" {
			return t
		}
		return fallback
	case utf8.RuneCountInString(sidebar) > geminiSidebarTitleRunes:
		return geminiStartTitle(started, sidebar)
	}
	return sidebar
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
		// Nothing went out: retryable browser busy, not an upstream Gemini failure.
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

// geminiTaskModeJS defines taskMode(): whether the composer's 任务 switch (TASK_MODE) is the selected one ("on"),
// shown but not selected ("off") or not on the page ("missing"). Selected is its button pressed, or its segment
// marked selected (testdata/gemini/new-chat.html).
const geminiTaskModeJS = `
const taskMode = () => page.evaluate((sel) => {
  const b = document.querySelector(sel);
  if (!b) return "missing";
  if (typeof b.getAttribute === "function" && b.getAttribute("aria-pressed") === "true") return "on";
  const seg = typeof b.closest === "function" ? b.closest("gem-segmented-button") : null;
  if (seg && seg.classList && seg.classList.contains("gem-segmented-button-selected")) return "on";
  return "off";
}, TASK_MODE).catch(() => "missing");
`

// geminiStartTaskScript opens a new conversation on the default (legacy unscoped) account, switches it to 任务 mode
// and sends text as its first message. The address-only identity fix applies to every target below: the new
// conversation is bound solely from this page's current address, polled before the answer wait and re-checked after
// it; an address that never resolves leaves the start unconfirmed instead of attaching it to a recent same-text task.
//
// The full step sequence (shared by geminiStartTaskScriptFor and geminiStartTaskScriptWithModelFor):
//  1. A Gemini page in the tab still writing an answer is left only once it is written (or the start is refused):
//     the page leaving would lose that turn.
//  2. A new conversation in the target account: legacy targets goto /app; explicit targets are routed to
//     /u/<n>/app with strict email/authUser verification and index-drift healing (__ensureGeminiAccount).
//  3. 任务 mode: the switch selected, clicked if it is not, and checked to have taken. Missing or not taking, the
//     start is refused ("task mode") before anything is typed.
//     3.5. The requested model is selected after Task mode and re-verified after typing; a failure refuses before send.
//  4. The text typed into a cleared composer and sent (Enter when the click is not taken), as geminiSendScript does;
//     任务 mode and the model are checked again just before.
//  5. The new conversation's ID is read from the current address (the regex matches both /app/<id> and the
//     multi-account /u/<n>/app/<id> shapes), kept in the target's scoped started-key (with LEGACY_STARTED_KEY
//     migration) as soon as it appears, and polled again after waitIdle for the delayed-address branch. The user
//     turn is then read from that exact conversation's hNvQHb record. With no address id the script returns an
//     empty conversation/turn (Go maps that to CodeStartUnconfirmed); the residual recent-task/same-text fallback
//     is intentionally absent so an older identical task can never be taken for the new one.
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
// verifies both Task mode and model before sending text as its first message. Gemini Tasks run asynchronously on
// Google's backend, so starting a new task switches the existing tab directly to /app without opening extra tabs or
// clicking stop, while remembering prior conversation IDs so the new task ID is never confused with an earlier one.
func geminiStartTaskScriptWithModelFor(target geminiAccountTarget, title, text, model string, at int64) string {
	args, _ := json.Marshal(map[string]any{
		"text":            text,
		"title":           title,
		"model":           strings.TrimSpace(model),
		"at":              at,
		"max":             geminiStartedMax,
		"answerWaitMs":    geminiAnswerWaitMs,
		"taskStartWaitMs": geminiTaskStartWaitMs,
		"budgetMs":        int((geminiSendTimeout - 10*time.Second) / time.Millisecond),
		"targetEmail":     target.wantEmail(),
		"authUser":        target.authUser,
		"scoped":          target.hasExplicitAccount(),
	})
	return fmt.Sprintf(`
const ARGS0 = %s;
const STARTED_KEY = %q, LEGACY_STARTED_KEY = %q, SEL = %q, SEND = %q, STOP = %q, QUERY = %q, QUERY_TEXT = %q, TASK_MODE = %q;
const sleep = ms => new Promise(r => setTimeout(r, ms));
const T0 = Date.now();
const left = () => Math.max(0, ARGS0.budgetMs - (Date.now() - T0));
const norm = t => String(t || "").replace(/\s+/g, " ").trim();
const busy = () => page.evaluate((stop) => !!document.querySelector(stop), STOP).catch(() => false);
const waitIdle = async (ms) => {
  const end = Date.now() + Math.min(Math.max(0, ms), left());
  while (await busy()) {
    if (Date.now() >= end) return false;
    await sleep(1000);
  }
  return true;
};
%s
%s
%s
let resolvedAuthUser = null;
// Steps 1 to 3 type nothing: whatever fails there (a page that does not load, no composer, wrong account) did not send.
const prep = await (async () => {
try {
// 1. Remember the conversation currently open in this tab before navigating away. Gemini Tasks execute
// asynchronously on Google's backend, so switching this same tab directly to /app does not interrupt an earlier
// running task and avoids leaking extra Chromium tabs. Never click STOP.
const prevConvIDs = new Set();
const noteConvID = (raw) => {
  const id = String(raw || "").replace(/^c_/, "").trim();
  if (id) prevConvIDs.add(id);
};
const noteConvFromURL = (u) => {
  const m = String(u || "").match(/\/app\/([A-Za-z0-9_-]{8,})/);
  if (m && m[1]) noteConvID(m[1]);
};
noteConvFromURL(await Promise.resolve().then(() => page.url()).catch(() => ""));
noteConvFromURL(await page.evaluate(() => String(location.pathname || "")).catch(() => ""));
// 2. Navigate directly to a new conversation in the target account on the same tab.
if (ARGS0.scoped) {
  const acct = await __ensureGeminiAccount(page, ARGS0.targetEmail, ARGS0.authUser, "/app", false);
  if (!acct || acct.error) return { error: (acct && acct.error) || "auth" };
  resolvedAuthUser = acct.authUser;
} else {
  await page.goto("https://gemini.google.com/app");
  await page.waitForLoadState("domcontentloaded").catch(() => {});
  await __waitGeminiReady(page, 5000);
}
const signedIn = await page.evaluate(([wantEmail, wantAuthUser]) => {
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
// Verify we actually left any previous conversation (clean /app route, zero prior turns, composer ready).
let initial = await look();
if (/\/app\/[A-Za-z0-9_-]{8,}/.test(initial.path) || initial.turns > 0) {
  noteConvFromURL(initial.path);
  const freshURL = ARGS0.scoped && resolvedAuthUser !== null && resolvedAuthUser >= 0
    ? ("https://gemini.google.com/u/" + resolvedAuthUser + "/app")
    : "https://gemini.google.com/app";
  await page.goto(freshURL);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
  await __waitGeminiReady(page, 5000);
  await page.waitForSelector("loc=css:" + SEL, { state: "visible", timeout: 15000 });
  initial = await look();
  if (/\/app\/[A-Za-z0-9_-]{8,}/.test(initial.path) || initial.turns > 0) {
    noteConvFromURL(initial.path);
    return { error: "not sent", cause: "stale conversation route" };
  }
}
// Also snapshot task IDs already saved before this start so an earlier task with identical prompt text is never taken
// as the newly created task if Gemini delays updating location.pathname.
const priorStarted = await page.evaluate(([k, lk]) => {
%s
%s
  try {
    const list = JSON.parse(__readScoped(k, lk) || "[]");
    return Array.isArray(list) ? list.map(t => t && t.id).filter(Boolean) : [];
  } catch (x) { return []; }
}, [STARTED_KEY, LEGACY_STARTED_KEY]).catch(() => []);
for (const id of priorStarted) noteConvID(id);
// 3. 任务 mode, or nothing.
let mode = await taskMode();
for (let i = 0; i < 10 && mode === "missing" && left() > 0; i++) {
  await sleep(500);
  mode = await taskMode();
}
if (mode === "missing") return { error: "task mode", mode };
if (mode !== "on") {
  const switched = await page.click("loc=css:" + TASK_MODE, { timeout: 3000 }).then(() => true).catch(() => false);
  if (!switched) return { error: "task mode", mode };
  for (let i = 0; i < 10 && left() > 0; i++) {
    mode = await taskMode();
    if (mode === "on") break;
    await sleep(500);
  }
  if (mode !== "on") return { error: "task mode", mode };
}
// 3.5. Target model (if requested), strictly after Task mode so switching modes never resets it.
let selectedModel = "";
if (ARGS0.model) {
  const picked = await __selectGeminiModel(page, ARGS0.model, left);
  if (!picked || picked.error) return { error: (picked && picked.error) || "model unavailable", detail: picked && picked.detail };
  selectedModel = picked.model || ARGS0.model;
  // Selecting a model must not silently drop Task mode.
  if ((await taskMode()) !== "on") return { error: "task mode", mode: "lost" };
}
return { look, selectedModel, prevConvIDs: [...prevConvIDs] };
} catch (e) {
  return { error: "not sent", cause: String((e && e.message) || e) };
}
})();
if (prep.error) return prep;
const look = prep.look;
const prevConvIDs = new Set(prep.prevConvIDs || []);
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
if ((await taskMode()) !== "on") {
  await setDraft("");
  return { error: "task mode", mode: "lost" };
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
const went = (now) => now.turns > 0 && norm(now.last) === want;
const clicked = await page.click("loc=css:" + SEND, { timeout: 3000 }).then(() => true).catch(() => false);
if (!clicked) await page.press("loc=css:" + SEL, "Enter");
let now = await look(), pressed = !clicked;
for (let i = 0; i < 20 && left() > 0 && !went(now); i++) {
  await sleep(1000);
  now = await look();
  if (went(now)) break;
  if (!pressed && i >= 3 && norm(now.draft).includes(want) && !(await busy())) {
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
// 5. The new task's id, kept among the account's started tasks before the answer is waited for.
const keep = (id) => page.evaluate(([k, lk, e, max]) => {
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
// The address id regex is deliberately not anchored at /app: it captures the conversation id after /app in both
// the legacy single-account shape (/app/<id>) and the multi-account shape (/u/<n>/app/<id>), where the /u/<n>
// prefix sits before /app. The id charset matches Gemini's conversation ids. The #78 prevConvIDs exclusion (the tab's
// pre-navigation URL plus ids already in this account's started key and the main id) is carried over so an address
// naming a previous/started conversation is not bound as the new task.
const taskIDFromPath = (path) => ((String(path || "").match(/\/(?:u\/\d+\/)?app\/([A-Za-z0-9_-]{8,})/) || [])[1] || "");
const pathID = async () => {
  const id = taskIDFromPath((await look()).path);
  return (id && !prevConvIDs.has(id)) ? id : "";
};
let kept = "";
for (let i = 0; i < 20 && !kept && left() > 0; i++) {
  kept = await pathID();
  if (!kept) await sleep(500);
}
if (kept) await keep(kept);
// Short-lock dispatch: once the new task's address is confirmed and recorded, bound the post-send wait to
// taskStartWaitMs so long-running remote tasks release the machine browser gate and tab lease quickly. When the
// address has not appeared yet (PR #71 late-address path), keep the full answerWaitMs before re-checking.
const waitMs = kept
  ? Math.min(ARGS0.taskStartWaitMs || ARGS0.answerWaitMs, Math.max(0, left() - 8000))
  : Math.min(ARGS0.answerWaitMs, Math.max(0, left() - 8000));
const answered = await waitIdle(waitMs);
// The address can lag the send; re-check after the answer wait (PR #71 late-address path).
if (!kept) {
  for (let i = 0; i < 10 && !kept && left() > 0; i++) {
    kept = await pathID();
    if (!kept) await sleep(500);
  }
  if (kept) await keep(kept);
}
// Address-only identity: with no address-confirmed id the run reports empty identity (Go maps to
// CodeStartUnconfirmed). There is deliberately no same-text recent-task fallback (#70/#75).
if (!kept) return { sent: true, clicked, answered, id: "", conversation: "" };
const turn = await page.evaluate(async ([conv, want]) => {
%s
  const n = t => String(t || "").replace(/\s+/g, " ").trim();
  try {
    const v = await __rpc("hNvQHb", ["c_" + conv, 3, null, 1, [0], [4], null, 1]);
    const t = ((v && v[0]) || []).find(t => Array.isArray(t) && Array.isArray(t[0]) && n(t[2] && t[2][0] && t[2][0][0]).includes(want));
    return t ? String(t[0][1] || "") : "";
  } catch (e) {}
  return "";
}, [kept, want]).catch(() => "");
// The conversation is address-confirmed (and prevConvIDs-filtered), so the turn read is scoped to exactly it.
// With kept=="" the early return above already reported empty identity; the Go layer maps that to
// CodeStartUnconfirmed. Keep #73's model/authUser output fields on the confirmed path.
const out = { sent: true, clicked, answered, id: turn, conversation: kept };
if (selectedModel) out.model = selectedModel;
if (resolvedAuthUser !== null) out.authUser = resolvedAuthUser;
return out;
`, args, target.startedKey, geminiStartedKey, geminiComposerSel, geminiSendSel, geminiStopSel, geminiQuerySel, geminiQueryTextSel, geminiTaskModeSel,
		geminiTaskModeJS, geminiEnsureAccountHelpersJS(), geminiModelPickerHelpersJS(), geminiHumanCheckJS, geminiAccountInfoJS, geminiAccountInfoJS, geminiStorageJS, geminiAccountInfoJS, geminiStorageJS, geminiPrelude)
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

// --- In-page pending confirmation / permission cards (Run Command: Allow / Don't allow) ---

const (
	// geminiActionCardFingerprintPrefix versions the deterministic TOCTOU card fingerprint.
	geminiActionCardFingerprintPrefix = "gcf1_"
	// geminiActionCardWaitMs bounds how long we wait for a conversation page's DOM to render its confirmation card.
	geminiActionCardWaitMs = 8000
	// geminiActionSettleWaitMs bounds how long ResolvePendingAction waits after clicking Allow / Don't allow to
	// observe whether the card cleared or disabled.
	geminiActionSettleWaitMs = 5000
)

// NormalizeGeminiCardText normalizes line endings and trims outer and per-line trailing whitespace while preserving
// internal command spacing, arguments, and quotes verbatim so benign DOM whitespace differences do not cause false
// fingerprint mismatches while distinct commands never collide.
func NormalizeGeminiCardText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ComputeGeminiCardFingerprint returns the deterministic anti-TOCTOU fingerprint ("gcf1_" + 32 hex chars) derived
// from the normalized session ID, action kind, and normalized command body (or title + prompt for non-command cards).
// Must stay bit-for-bit identical to __cardFingerprint in geminiActionCardHelperJS.
func ComputeGeminiCardFingerprint(sessionID, kind, command, title, prompt string) string {
	sid := strings.TrimPrefix(strings.TrimSpace(sessionID), "c_")
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = provider.ActionKindConfirmAction
	}
	cmd := NormalizeGeminiCardText(command)
	var payload string
	if cmd != "" {
		payload = "v1\x00" + sid + "\x00" + k + "\x00" + cmd
	} else {
		payload = "v1\x00" + sid + "\x00" + k + "\x00\x00" + NormalizeGeminiCardText(title) + "\x00" + NormalizeGeminiCardText(prompt)
	}
	sum := sha256.Sum256([]byte(payload))
	return geminiActionCardFingerprintPrefix + hex.EncodeToString(sum[:16])
}

// GeminiCardSummary formats a concise single-line summary for a pending confirmation card.
func GeminiCardSummary(title, kind, command, prompt string) string {
	heading := strings.TrimSpace(title)
	if heading == "" {
		if kind == provider.ActionKindRunCommand {
			heading = "Run Command"
		} else {
			heading = "Confirm Action"
		}
	}
	body := NormalizeGeminiCardText(command)
	if body == "" {
		body = NormalizeGeminiCardText(prompt)
	}
	body = strings.Join(strings.Fields(body), " ")
	if body == "" {
		return heading
	}
	if utf8.RuneCountInString(body) > 120 {
		body = string([]rune(body)[:120]) + "…"
	}
	return heading + ": " + body
}

type geminiRawActionCard struct {
	SessionID   string `json:"sessionId"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Command     string `json:"command"`
	Prompt      string `json:"prompt"`
	AllowLabel  string `json:"allowLabel"`
	DenyLabel   string `json:"denyLabel"`
	Fingerprint string `json:"fingerprint"`
}

func (c *geminiRawActionCard) toPendingAction(fallbackSessionID string) *provider.PendingAction {
	if c == nil {
		return nil
	}
	sid := strings.TrimPrefix(strings.TrimSpace(c.SessionID), "c_")
	if sid == "" {
		sid = strings.TrimPrefix(strings.TrimSpace(fallbackSessionID), "c_")
	}
	kind := strings.ToLower(strings.TrimSpace(c.Kind))
	if kind != provider.ActionKindRunCommand && kind != provider.ActionKindConfirmAction {
		if strings.TrimSpace(c.Command) != "" {
			kind = provider.ActionKindRunCommand
		} else {
			kind = provider.ActionKindConfirmAction
		}
	}
	title := strings.TrimSpace(c.Title)
	cmd := NormalizeGeminiCardText(c.Command)
	prompt := NormalizeGeminiCardText(c.Prompt)
	fp := ComputeGeminiCardFingerprint(sid, kind, cmd, title, prompt)
	return &provider.PendingAction{
		SessionID:   sid,
		Kind:        kind,
		Title:       title,
		Command:     cmd,
		Prompt:      prompt,
		Summary:     GeminiCardSummary(title, kind, cmd, prompt),
		AllowLabel:  strings.TrimSpace(c.AllowLabel),
		DenyLabel:   strings.TrimSpace(c.DenyLabel),
		Fingerprint: fp,
	}
}

// geminiActionCardHelperJS defines pure-JS SHA-256, __cardFingerprint (matching Go's ComputeGeminiCardFingerprint
// bit-for-bit), and resilient DOM extraction (__findPendingActionCard) for Gemini Tasks' in-page confirmation cards
// (e.g. "Run Command" with Allow / Don't allow buttons across English and Chinese locales).
const geminiActionCardHelperJS = `
const __normCardText = (raw) => String(raw || "")
  .replace(/\r\n/g, "\n")
  .replace(/\r/g, "\n")
  .split("\n")
  .map(l => l.replace(/[ \t]+$/g, ""))
  .join("\n")
  .trim();
const __sha256Hex = (str) => {
  const bytes = new TextEncoder().encode(String(str));
  const K = [
    0x428a2f98,0x71374491,0xb5c0fbcf,0xe9b5dba5,0x3956c25b,0x59f111f1,0x923f82a4,0xab1c5ed5,
    0xd807aa98,0x12835b01,0x243185be,0x550c7dc3,0x72be5d74,0x80deb1fe,0x9bdc06a7,0xc19bf174,
    0xe49b69c1,0xefbe4786,0x0fc19dc6,0x240ca1cc,0x2de92c6f,0x4a7484aa,0x5cb0a9dc,0x76f988da,
    0x983e5152,0xa831c66d,0xb00327c8,0xbf597fc7,0xc6e00bf3,0xd5a79147,0x06ca6351,0x14292967,
    0x27b70a85,0x2e1b2138,0x4d2c6dfc,0x53380d13,0x650a7354,0x766a0abb,0x81c2c92e,0x92722c85,
    0xa2bfe8a1,0xa81a664b,0xc24b8b70,0xc76c51a3,0xd192e819,0xd6990624,0xf40e3585,0x106aa070,
    0x19a4c116,0x1e376c08,0x2748774c,0x34b0bcb5,0x391c0cb3,0x4ed8aa4a,0x5b9cca4f,0x682e6ff3,
    0x748f82ee,0x78a5636f,0x84c87814,0x8cc70208,0x90befffa,0xa4506ceb,0xbef9a3f7,0xc67178f2
  ];
  const bitLen = bytes.length * 8;
  const totalLen = Math.ceil((bytes.length + 9) / 64) * 64;
  const buf = new Uint8Array(totalLen);
  buf.set(bytes);
  buf[bytes.length] = 0x80;
  const view = new DataView(buf.buffer);
  view.setUint32(totalLen - 8, Math.floor(bitLen / 0x100000000), false);
  view.setUint32(totalLen - 4, bitLen >>> 0, false);
  let h0=0x6a09e667,h1=0xbb67ae85,h2=0x3c6ef372,h3=0xa54ff53a,h4=0x510e527f,h5=0x9b05688c,h6=0x1f83d9ab,h7=0x5be0cd19;
  const w = new Uint32Array(64);
  const rotr = (x, n) => (x >>> n) | (x << (32 - n));
  for (let off = 0; off < totalLen; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(off + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const s0 = rotr(w[i-15], 7) ^ rotr(w[i-15], 18) ^ (w[i-15] >>> 3);
      const s1 = rotr(w[i-2], 17) ^ rotr(w[i-2], 19) ^ (w[i-2] >>> 10);
      w[i] = (w[i-16] + s0 + w[i-7] + s1) >>> 0;
    }
    let a=h0,b=h1,c=h2,d=h3,e=h4,f=h5,g=h6,h=h7;
    for (let i = 0; i < 64; i++) {
      const S1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
      const ch = (e & f) ^ ((~e) & g);
      const t1 = (h + S1 + ch + K[i] + w[i]) >>> 0;
      const S0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const t2 = (S0 + maj) >>> 0;
      h=g; g=f; f=e; e=(d + t1) >>> 0; d=c; c=b; b=a; a=(t1 + t2) >>> 0;
    }
    h0=(h0+a)>>>0; h1=(h1+b)>>>0; h2=(h2+c)>>>0; h3=(h3+d)>>>0;
    h4=(h4+e)>>>0; h5=(h5+f)>>>0; h6=(h6+g)>>>0; h7=(h7+h)>>>0;
  }
  return [h0,h1,h2,h3,h4,h5,h6,h7].map(v => v.toString(16).padStart(8, "0")).join("");
};
const __cardFingerprint = (sessionId, kind, command, title, prompt) => {
  const sid = String(sessionId || "").trim().replace(/^c_/, "");
  const k = String(kind || "").trim().toLowerCase() || "confirm_action";
  const cmd = __normCardText(command);
  const payload = cmd
    ? ("v1\u0000" + sid + "\u0000" + k + "\u0000" + cmd)
    : ("v1\u0000" + sid + "\u0000" + k + "\u0000\u0000" + __normCardText(title) + "\u0000" + __normCardText(prompt));
  return "` + geminiActionCardFingerprintPrefix + `" + __sha256Hex(payload).slice(0, 32);
};
const __isDenyLabel = (raw) => {
  const s = String(raw || "").replace(/\s+/g, " ").trim().toLowerCase();
  if (!s || s.length > 48) return false;
  return /^(don['’]?t\s+allow|do\s+not\s+allow|deny|reject|decline|disallow|cancel|no,?\s*don['’]?t|不允许|拒绝|不同意|取消|不批准)$/.test(s);
};
const __isAllowLabel = (raw) => {
  const s = String(raw || "").replace(/\s+/g, " ").trim().toLowerCase();
  if (!s || s.length > 48 || __isDenyLabel(s)) return false;
  return /^(allow|allow\s+once|allow\s+always|approve|confirm|run|run\s+command|continue|accept|yes,?\s*allow|允许|允许一次|始终允许|同意|批准|确认|运行|执行|继续执行)$/.test(s);
};
const __btnLabel = (el) => {
  if (!el) return "";
  const t = String(el.innerText || el.textContent || "").replace(/\s+/g, " ").trim();
  if (t) return t;
  return String((typeof el.getAttribute === "function" && el.getAttribute("aria-label")) || "").replace(/\s+/g, " ").trim();
};
const __elVisibleEnabled = (el) => {
  if (!el) return false;
  if (el.disabled) return false;
  if (typeof el.getAttribute === "function") {
    if (el.getAttribute("disabled") !== null || el.getAttribute("aria-disabled") === "true" || el.getAttribute("aria-hidden") === "true") return false;
  }
  if (el.hidden) return false;
  if (typeof el.closest === "function") {
    if (el.closest("[hidden], [aria-hidden='true'], nav, aside, header, rich-textarea, chat-spark-toggle, [role='navigation']")) return false;
  }
  if (typeof window !== "undefined" && typeof window.getComputedStyle === "function") {
    try {
      const cs = window.getComputedStyle(el);
      if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.opacity === "0")) return false;
    } catch (e) {}
  }
  return true;
};
const __ancestors = (el) => {
  const list = [];
  let cur = el;
  while (cur && list.length < 16) {
    list.push(cur);
    cur = cur.parentElement || cur.parentNode || null;
  }
  return list;
};
const __hasCardBody = (node) => {
  if (!node) return false;
  if (typeof node.querySelectorAll === "function") {
    const rich = [...node.querySelectorAll("pre, code, .command-text, .command, [data-test-id*='command'], [data-testid*='command'], h1, h2, h3, h4, h5, h6, [role='heading'], .card-title, .action-title")]
      .some(el => !(typeof el.closest === "function" && el.closest("button, [role='button']")));
    if (rich) return true;
  }
  const btnTxt = new Set(
    (typeof node.querySelectorAll === "function" ? [...node.querySelectorAll("button, [role='button']")] : [])
      .map(b => __btnLabel(b).toLowerCase())
      .filter(Boolean)
  );
  const lines = __normCardText(node.innerText || node.textContent || "").split("\n").map(l => l.trim()).filter(Boolean);
  return lines.some(l => !btnTxt.has(l.toLowerCase()));
};
const __commonCardContainer = (a, b) => {
  const ancA = __ancestors(a);
  const ancB = new Set(__ancestors(b));
  let first = null;
  for (const node of ancA) {
    if (!ancB.has(node)) continue;
    const tag = String(node.tagName || "").toLowerCase();
    if (!tag || tag === "body" || tag === "html" || tag === "main" || tag === "chat-window") break;
    if (typeof node.querySelector === "function" && (node.querySelector("rich-textarea") || node.querySelector("user-query"))) break;
    const txt = String(node.innerText || node.textContent || "");
    if (txt.length > 16000) break;
    if (!first) first = node;
    if (__hasCardBody(node)) return node;
  }
  return first;
};
const __extractCardFromPair = (sessionId, container, allowBtn, denyBtn) => {
  const allowLabel = __btnLabel(allowBtn);
  const denyLabel = __btnLabel(denyBtn);
  const inButton = (el) => !!(el && typeof el.closest === "function" && el.closest("button, [role='button']"));
  let title = "";
  if (typeof container.querySelectorAll === "function") {
    const heads = [...container.querySelectorAll("h1, h2, h3, h4, h5, h6, [role='heading'], .card-title, .action-title, .header-title, .title, [data-test-id*='title'], [data-testid*='title']")];
    for (const h of heads) {
      if (inButton(h)) continue;
      if (typeof h.closest === "function" && h.closest("pre, code")) continue;
      const t = String(h.innerText || h.textContent || "").replace(/\s+/g, " ").trim();
      if (t && t.length <= 160) { title = t; break; }
    }
  }
  const cmdParts = [];
  const cmdNodes = [];
  if (typeof container.querySelectorAll === "function") {
    const candidates = [...container.querySelectorAll("pre code, pre, code, .command-text, .command, [data-test-id*='command'], [data-testid*='command']")];
    for (const n of candidates) {
      if (inButton(n)) continue;
      if (cmdNodes.some(prev => typeof prev.contains === "function" && prev.contains(n))) continue;
      if (String(n.tagName || "").toLowerCase() === "pre" && typeof n.querySelector === "function" && n.querySelector("code")) {
        // Prefer the inner <code> element (already matched by "pre code" earlier in selector order).
        const inner = n.querySelector("code");
        if (cmdNodes.includes(inner)) continue;
      }
      const c = __normCardText(n.innerText || n.textContent || "");
      if (c) {
        cmdNodes.push(n);
        cmdParts.push(c);
      }
    }
  }
  const command = __normCardText(cmdParts.join("\n"));
  const rawLines = __normCardText(container.innerText || container.textContent || "").split("\n").map(l => l.trim()).filter(Boolean);
  const cmdLineSet = new Set(command ? command.split("\n").map(l => l.trim()).filter(Boolean) : []);
  const skipLabels = new Set([allowLabel.toLowerCase(), denyLabel.toLowerCase()]);
  const bodyLines = [];
  for (const line of rawLines) {
    const low = line.toLowerCase();
    if (skipLabels.has(low)) continue;
    if (cmdLineSet.has(line)) continue;
    if (!title && /^(run\s+command|terminal\s+command|shell\s+command|confirm\s+action|permission\s+request|运行命令|执行命令|确认操作|请求权限)/i.test(line)) {
      title = line;
      continue;
    }
    if (title && line === title) continue;
    bodyLines.push(line);
  }
  const prompt = __normCardText(bodyLines.join("\n")).slice(0, 1000);
  const allHint = (title + " " + prompt).toLowerCase();
  let kind = "confirm_action";
  if (command && (/(run\s+command|command|terminal|shell|bash|运行命令|执行命令|终端)/.test(allHint) || !title || title.toLowerCase().includes("run"))) {
    kind = "run_command";
  }
  const fingerprint = __cardFingerprint(sessionId, kind, command, title, prompt);
  return {
    card: { sessionId, kind, title, command, prompt, allowLabel, denyLabel, fingerprint },
    allowBtn,
    denyBtn,
  };
};
const __findPendingActionCard = (sessionId) => {
  const buttons = [...document.querySelectorAll("button, [role='button']")].filter(__elVisibleEnabled);
  const allows = [];
  const denies = [];
  for (const b of buttons) {
    const lbl = __btnLabel(b);
    if (__isDenyLabel(lbl)) denies.push(b);
    else if (__isAllowLabel(lbl)) allows.push(b);
  }
  if (!allows.length || !denies.length) return null;
  const pairs = [];
  const seenContainers = new Set();
  for (const a of allows) {
    let best = null;
    let bestLen = Infinity;
    for (const d of denies) {
      if (a === d) continue;
      const c = __commonCardContainer(a, d);
      if (!c) continue;
      const len = String(c.innerText || c.textContent || "").length;
      if (len < bestLen) {
        bestLen = len;
        best = { container: c, allowBtn: a, denyBtn: d };
      }
    }
    if (best && !seenContainers.has(best.container)) {
      seenContainers.add(best.container);
      pairs.push(best);
    }
  }
  if (!pairs.length) return null;
  const newest = pairs[pairs.length - 1];
  return __extractCardFromPair(sessionId, newest.container, newest.allowBtn, newest.denyBtn);
};
`

// geminiReadPendingActionScriptFor navigates to the target Gemini conversation (with strict account verification),
// waits briefly for the conversation DOM to render, and reads any active in-page confirmation card read-only.
func geminiReadPendingActionScriptFor(target geminiAccountTarget, id string) string {
	args, _ := json.Marshal(map[string]any{
		"id":          id,
		"waitMs":      geminiActionCardWaitMs,
		"targetEmail": target.wantEmail(),
		"authUser":    target.authUser,
		"scoped":      target.hasExplicitAccount(),
	})
	return fmt.Sprintf(`
const ARGS0 = %s;
const MAIN_KEY = %q, LEGACY_MAIN_KEY = %q, QUERY = %q, STOP = %q;
const sleep = ms => new Promise(r => setTimeout(r, ms));
%s
let baseApp = "https://gemini.google.com/app";
let resolvedAuthUser = null;
if (ARGS0.scoped) {
  const acct = await __ensureGeminiAccount(page, ARGS0.targetEmail, ARGS0.authUser, "/app", true);
  if (!acct || acct.error) return { error: (acct && acct.error) || "auth" };
  resolvedAuthUser = acct.authUser;
  baseApp = "https://gemini.google.com/u/" + resolvedAuthUser + "/app";
}
let convId = ARGS0.id === "main" ? "" : String(ARGS0.id || "").replace(/^c_/, "").trim();
if (ARGS0.id === "main") {
  const curURL = String(await Promise.resolve().then(() => page.url()).catch(() => ""));
  if (!ARGS0.scoped && !/^https:\/\/gemini\.google\.com\//.test(curURL)) {
    await page.goto(baseApp);
    await page.waitForLoadState("domcontentloaded").catch(() => {});
  }
  convId = await page.evaluate(([k, lk]) => {
%s
%s
    return __readScoped(k, lk);
  }, [MAIN_KEY, LEGACY_MAIN_KEY]).catch(() => "");
  convId = String(convId || "").replace(/^c_/, "").trim();
  if (!convId) {
    const out = { card: null };
    if (resolvedAuthUser !== null) out.authUser = resolvedAuthUser;
    return out;
  }
}
const here = String(await Promise.resolve().then(() => page.url()).catch(() => "")).replace(/[?#].*$/, "");
const wantURL = baseApp + "/" + convId;
const canonicalZeroURL = resolvedAuthUser === 0 ? ("https://gemini.google.com/app/" + convId) : "";
if (here !== wantURL && (!canonicalZeroURL || here !== canonicalZeroURL)) {
  await page.goto(wantURL);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
  if (ARGS0.scoped) await __waitGeminiReady(page, 5000);
}
const inspect = () => page.evaluate(([sid, wantEmail, wantAuthUser, querySel]) => {
%s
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
  const found = __findPendingActionCard(sid);
  const turns = document.querySelectorAll(querySel).length;
  return { ok: true, turns, card: found ? found.card : null };
}, [convId, ARGS0.targetEmail, resolvedAuthUser, QUERY]);
let res = await inspect();
const deadline = Date.now() + ARGS0.waitMs;
while (res && res.ok && !res.card && res.turns === 0 && Date.now() < deadline) {
  await sleep(500);
  res = await inspect();
}
if (!res || res.error) return { error: (res && res.error) || "upstream" };
const out = { card: res.card || null };
if (resolvedAuthUser !== null) out.authUser = resolvedAuthUser;
out.busy = await page.evaluate((stop) => !!document.querySelector(stop), STOP).catch(() => false);
return out;
`, args, target.mainKey, geminiMainKey, geminiQuerySel, geminiStopSel,
		geminiEnsureAccountHelpersJS(), geminiAccountInfoJS, geminiStorageJS,
		geminiHumanCheckJS, geminiAccountInfoJS, geminiActionCardHelperJS)
}

// geminiResolvePendingActionScriptFor navigates to the target Gemini conversation (with strict account verification),
// re-extracts the live confirmation card and computes its fingerprint right before clicking, refuses with
// "no pending action" or "fingerprint mismatch" without clicking if anything changed (TOCTOU protection), and only
// clicks the verified Allow / Don't allow button when the live fingerprint matches expectedFingerprint identically.
func geminiResolvePendingActionScriptFor(target geminiAccountTarget, id, decision, expectedFingerprint string) string {
	args, _ := json.Marshal(map[string]any{
		"id":                  id,
		"decision":            decision,
		"expectedFingerprint": expectedFingerprint,
		"waitMs":              geminiActionCardWaitMs,
		"settleMs":            geminiActionSettleWaitMs,
		"targetEmail":         target.wantEmail(),
		"authUser":            target.authUser,
		"scoped":              target.hasExplicitAccount(),
	})
	return fmt.Sprintf(`
const ARGS0 = %s;
const MAIN_KEY = %q, LEGACY_MAIN_KEY = %q, QUERY = %q, STOP = %q;
const sleep = ms => new Promise(r => setTimeout(r, ms));
%s
if (ARGS0.decision !== "allow" && ARGS0.decision !== "deny") return { error: "invalid decision" };
if (!ARGS0.expectedFingerprint) return { error: "fingerprint mismatch" };
let baseApp = "https://gemini.google.com/app";
let resolvedAuthUser = null;
if (ARGS0.scoped) {
  const acct = await __ensureGeminiAccount(page, ARGS0.targetEmail, ARGS0.authUser, "/app", true);
  if (!acct || acct.error) return { error: (acct && acct.error) || "auth" };
  resolvedAuthUser = acct.authUser;
  baseApp = "https://gemini.google.com/u/" + resolvedAuthUser + "/app";
}
let convId = ARGS0.id === "main" ? "" : String(ARGS0.id || "").replace(/^c_/, "").trim();
if (ARGS0.id === "main") {
  const curURL = String(await Promise.resolve().then(() => page.url()).catch(() => ""));
  if (!ARGS0.scoped && !/^https:\/\/gemini\.google\.com\//.test(curURL)) {
    await page.goto(baseApp);
    await page.waitForLoadState("domcontentloaded").catch(() => {});
  }
  convId = await page.evaluate(([k, lk]) => {
%s
%s
    return __readScoped(k, lk);
  }, [MAIN_KEY, LEGACY_MAIN_KEY]).catch(() => "");
  convId = String(convId || "").replace(/^c_/, "").trim();
  if (!convId) return { error: "no pending action" };
}
const here = String(await Promise.resolve().then(() => page.url()).catch(() => "")).replace(/[?#].*$/, "");
const wantURL = baseApp + "/" + convId;
const canonicalZeroURL = resolvedAuthUser === 0 ? ("https://gemini.google.com/app/" + convId) : "";
if (here !== wantURL && (!canonicalZeroURL || here !== canonicalZeroURL)) {
  await page.goto(wantURL);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
  if (ARGS0.scoped) await __waitGeminiReady(page, 5000);
}
const checkAndStamp = (stamp) => page.evaluate(([sid, wantEmail, wantAuthUser, querySel, decision, expectedFp, shouldStamp]) => {
%s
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
  for (const old of document.querySelectorAll("[data-pac-action-btn]")) {
    if (typeof old.removeAttribute === "function") old.removeAttribute("data-pac-action-btn");
  }
  const found = __findPendingActionCard(sid);
  const turns = document.querySelectorAll(querySel).length;
  if (!found) return { ok: true, turns, card: null };
  if (found.card.fingerprint !== expectedFp) {
    return { error: "fingerprint mismatch", card: found.card, currentFingerprint: found.card.fingerprint };
  }
  const btn = decision === "allow" ? found.allowBtn : found.denyBtn;
  if (!btn || !__elVisibleEnabled(btn)) {
    return { error: "no pending action", card: found.card };
  }
  if (shouldStamp) {
    if (typeof btn.setAttribute === "function") btn.setAttribute("data-pac-action-btn", decision);
  }
  return { ok: true, turns, matched: true, card: found.card };
}, [convId, ARGS0.targetEmail, resolvedAuthUser, QUERY, ARGS0.decision, ARGS0.expectedFingerprint, stamp]);
let state = await checkAndStamp(true);
const deadline = Date.now() + ARGS0.waitMs;
while (state && state.ok && !state.card && state.turns === 0 && Date.now() < deadline) {
  await sleep(500);
  state = await checkAndStamp(true);
}
if (!state) return { error: "upstream" };
if (state.error) {
  if (resolvedAuthUser !== null) state.authUser = resolvedAuthUser;
  return state;
}
if (!state.card || !state.matched) {
  const out = { error: "no pending action" };
  if (resolvedAuthUser !== null) out.authUser = resolvedAuthUser;
  return out;
}
const targetSel = '[data-pac-action-btn="' + ARGS0.decision + '"]';
let clicked = false;
try {
  clicked = await page.click("loc=css:" + targetSel, { timeout: 3000 }).then(() => true).catch(() => false);
  if (!clicked) {
    clicked = await page.evaluate((sel) => {
      const el = document.querySelector(sel);
      if (!el || el.disabled) return false;
      if (typeof el.click === "function") { el.click(); return true; }
      return false;
    }, targetSel).catch(() => false);
  }
} finally {
  await page.evaluate(() => {
    for (const old of document.querySelectorAll("[data-pac-action-btn]")) {
      if (typeof old.removeAttribute === "function") old.removeAttribute("data-pac-action-btn");
    }
  }).catch(() => {});
}
if (!clicked) return { error: "no pending action", card: state.card };
let settled = false;
const settleEnd = Date.now() + ARGS0.settleMs;
while (Date.now() < settleEnd) {
  await sleep(500);
  const after = await page.evaluate(([sid, expectedFp]) => {
%s
    const cur = __findPendingActionCard(sid);
    return !cur || cur.card.fingerprint !== expectedFp;
  }, [convId, ARGS0.expectedFingerprint]).catch(() => false);
  if (after) { settled = true; break; }
}
const out = { resolved: true, decision: ARGS0.decision, fingerprint: state.card.fingerprint, settled, card: state.card };
if (resolvedAuthUser !== null) out.authUser = resolvedAuthUser;
out.busy = await page.evaluate((stop) => !!document.querySelector(stop), STOP).catch(() => false);
return out;
`, args, target.mainKey, geminiMainKey, geminiQuerySel, geminiStopSel,
		geminiEnsureAccountHelpersJS(), geminiAccountInfoJS, geminiStorageJS,
		geminiHumanCheckJS, geminiAccountInfoJS, geminiActionCardHelperJS,
		geminiActionCardHelperJS)
}

func (geminiSite) readPendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) (*provider.PendingAction, error) {
	id := geminiTarget(session)
	if id == "" {
		return nil, &provider.Error{Code: provider.CodeNotFound}
	}
	target := a.geminiTarget(credential)
	var r struct {
		Error    string               `json:"error"`
		Card     *geminiRawActionCard `json:"card"`
		AuthUser *int                 `json:"authUser"`
	}
	if err := a.run(ctx, credential, geminiReadPendingActionScriptFor(target, id), &r); err != nil {
		return nil, err
	}
	if err := geminiError(r.Error); err != nil {
		return nil, err
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	if r.Card == nil {
		return nil, nil
	}
	return r.Card.toPendingAction(id), nil
}

func (geminiSite) resolvePendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, decision, expectedFingerprint string) (provider.ResolveActionResult, error) {
	id := geminiTarget(session)
	if id == "" {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	decision = strings.ToLower(strings.TrimSpace(decision))
	if decision != provider.ActionDecisionAllow && decision != provider.ActionDecisionDeny {
		return provider.ResolveActionResult{}, errors.New("decision must be allow or deny")
	}
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	if expectedFingerprint == "" {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeFingerprintMismatch}
	}
	target := a.geminiTarget(credential)
	var r struct {
		Error              string               `json:"error"`
		Resolved           bool                 `json:"resolved"`
		Decision           string               `json:"decision"`
		Fingerprint        string               `json:"fingerprint"`
		CurrentFingerprint string               `json:"currentFingerprint"`
		Settled            bool                 `json:"settled"`
		Card               *geminiRawActionCard `json:"card"`
		AuthUser           *int                 `json:"authUser"`
	}
	if err := a.runSend(ctx, credential, geminiResolvePendingActionScriptFor(target, id, decision, expectedFingerprint), &r); err != nil {
		return provider.ResolveActionResult{}, err
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	card := r.Card.toPendingAction(id)
	if r.Error != "" {
		res := provider.ResolveActionResult{
			Resolved:           false,
			Decision:           decision,
			Fingerprint:        expectedFingerprint,
			CurrentFingerprint: strings.TrimSpace(r.CurrentFingerprint),
			Card:               card,
		}
		if res.CurrentFingerprint == "" && card != nil {
			res.CurrentFingerprint = card.Fingerprint
		}
		return res, geminiError(r.Error)
	}
	if !r.Resolved {
		return provider.ResolveActionResult{
			Resolved:    false,
			Decision:    decision,
			Fingerprint: expectedFingerprint,
			Card:        card,
		}, &provider.Error{Code: provider.CodeNoPendingAction}
	}
	fp := strings.TrimSpace(r.Fingerprint)
	if card != nil && card.Fingerprint != "" {
		fp = card.Fingerprint
	}
	return provider.ResolveActionResult{
		Resolved:    true,
		Decision:    decision,
		Fingerprint: fp,
		Settled:     r.Settled,
		Card:        card,
	}, nil
}
