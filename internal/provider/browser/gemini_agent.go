package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Gemini Agent (https://gemini.google.com/agent), as observed on a real signed-in page (2026-12-20, UI language en,
// read only, nothing sent):
//   - /agent stays on /agent (no redirect to /app); the sidebar has its own "Agent" entry above New chat.
//   - The page is one persistent thread, not a task list: the owner's turns and the agent's, some of which the agent
//     pushes on its own (morning brief, deadline reminders, "add this to your calendar?"). /agent is the thread's
//     only address: no /agent/<id> was seen. The sidebar's "All" conversations are separate from it.
//   - The thread is in div[data-test-id="chat-container"]. An owner turn is div[data-test-id="user-query"]
//     [data-turn-id="r_<hex>"]; an agent turn is div[data-test-id="model-response"][data-testid=
//     "vega-assistant-turn-stack"] with data-turn-id, data-vega-request-id and data-vega-turn-key (all r_<hex>),
//     data-turn-origin "user" or "proactive", data-turn-status "settled" (see sending below). Each bubble has
//     button[data-testid="vega-bubble-reply-trigger"] and button[data-testid="vega-bubble-overflow-trigger"].
//   - The composer is a Lexical editor: div[contenteditable="true"][data-test-id="prompt-input"][role="textbox"]
//     [data-lexical-editor="true"][aria-label="Ask Gemini"] (not /app's rich-textarea).
//   - button[data-testid="vega-thinking-header"][aria-label="Agent, open activity"] opens the agent's activity panel.
//
// Observed sending one test message (2026-12-20, "Reply with OK only", nothing approved):
//   - The empty composer has only the upload menu and Dictate buttons; once text is in it,
//     button[data-test-id="send-button"][type="submit"][aria-label="Send message"] shows, and clicking it sends.
//     Clicking the composer and typing writes into the Lexical editor.
//   - About 1.5 s after sending a new owner turn and a new agent turn (data-turn-origin="user") show, the agent turn
//     data-turn-status="pending"; about 3 s "streaming"; about 7.5 s "settled", with its answer.
//   - No stop button showed in the composer while the turn was pending or streaming (sampled every 1.5 s; the answer
//     may have been too short to catch it), and no approval prompt showed. vega-thinking-header stayed one button.
//
// Not observed yet: a stop button, the approval prompt, whether the thread is listed by MaZiqc, how /agent relates
// to /gemini-spark's task mode switch, whether it has a model picker of its own, or whether /usage counts it apart.
// So the site reads and sends, but stops nothing and approves nothing: those stay unsupported.
//
// The site is a single-session one of its own (SiteGeminiAgent, docs/gemini-agent.md): one thread per Google account,
// on its own tab slot, with gemini_tasks' account routing (geminiAccountTarget, __ensureGeminiAccount).

// geminiAgentPath is the Gemini Agent thread's path, under the account's /u/<n> prefix when there is one.
const geminiAgentPath = "/agent"

const (
	// geminiAgentContainerSel is the thread.
	geminiAgentContainerSel = `div[data-test-id="chat-container"]`
	// geminiAgentUserTurnSel is one of the owner's turns.
	geminiAgentUserTurnSel = `div[data-test-id="user-query"][data-turn-id]`
	// geminiAgentModelTurnSel is one of the agent's turns, answering the owner (data-turn-origin="user") or pushed
	// on its own (data-turn-origin="proactive").
	geminiAgentModelTurnSel = `div[data-test-id="model-response"][data-testid="vega-assistant-turn-stack"]`
	// geminiAgentComposerSel is the thread's Lexical message input.
	geminiAgentComposerSel = `div[contenteditable="true"][data-test-id="prompt-input"][role="textbox"][data-lexical-editor="true"]`
	// geminiAgentSendSel is the send button, shown once the composer has text.
	geminiAgentSendSel = `button[data-test-id="send-button"][type="submit"]`
	// geminiAgentActivitySel opens the agent's activity panel.
	geminiAgentActivitySel = `button[data-testid="vega-thinking-header"]`
	// geminiAgentBubbleControlSel are the bubble's own buttons, whose labels are not part of a turn's text.
	geminiAgentBubbleControlSel = `button[data-testid="vega-bubble-reply-trigger"], button[data-testid="vega-bubble-overflow-trigger"]`
	// geminiAgentStay is the thread's address (openJS / the read's own check): /agent of the default account or of
	// /u/<n>, with a query or fragment after it. JavaScript RegExp; Go's regexp reads it as well.
	geminiAgentStay = `^https://gemini\.google\.com(?:/u/\d+)?/agent/?(?:[?#]|$)`
	// geminiAgentTitle is the thread's session title.
	geminiAgentTitle = "Gemini Agent"
	// geminiAgentTurnChars is the most UTF-16 units of one turn a read answers; a longer turn is flagged truncated.
	geminiAgentTurnChars = 12000
	// geminiAgentPending and geminiAgentStreaming are an agent turn's data-turn-status while it runs; it is
	// geminiAgentSettled once its answer is written.
	geminiAgentPending   = "pending"
	geminiAgentStreaming = "streaming"
	geminiAgentSettled   = "settled"
	// geminiAgentSentWaitMs bounds the wait for the sent message to show as the owner's new turn.
	geminiAgentSentWaitMs = 20000
	// geminiAgentProactiveKind marks the text block of a turn the agent pushed on its own (protocol.Block.Kind).
	geminiAgentProactiveKind = "proactive"
)

// geminiAgentURLFor is the Gemini Agent thread's address for an account prefix ("" or "/u/<n>").
func geminiAgentURLFor(prefix string) string {
	return geminiOrigin + prefix + geminiAgentPath
}

// geminiAgentRoute reports whether raw is a Gemini Agent address (https://gemini.google.com[/u/<n>]/agent[/…]),
// and if so the /u/<n> index it names (-1 when it names none) and whatever path follows /agent ("" for the thread
// itself). It reads the address only.
func geminiAgentRoute(raw string) (authUser int, rest string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "gemini.google.com") {
		return -1, "", false
	}
	p := u.EscapedPath()
	authUser = -1
	if after, found := strings.CutPrefix(p, "/u/"); found {
		idx, tail, _ := strings.Cut(after, "/")
		n, err := strconv.Atoi(idx)
		if err != nil || n < 0 || idx != strconv.Itoa(n) {
			return -1, "", false
		}
		authUser = n
		p = "/" + tail
	}
	if p != geminiAgentPath && !strings.HasPrefix(p, geminiAgentPath+"/") {
		return -1, "", false
	}
	rest = strings.Trim(strings.TrimPrefix(p, geminiAgentPath), "/")
	return authUser, rest, true
}

// geminiAgentFacts are the facts about the real /agent page the scripts need. Each is filled only from a dated
// real-page observation; an empty field means not observed yet.
type geminiAgentFacts struct {
	// Landing is where a signed-in /u/<n>/agent ends up: "/agent" when it stays, else the path it redirects to.
	Landing string
	// ConversationPath is the agent thread's address shape.
	ConversationPath string
	// ListedInMaZiqc reports whether the agent thread is listed by MaZiqc with the task statuses (2 to 5).
	ListedInMaZiqc *bool
	// ComposerSel is the agent page's message input.
	ComposerSel string
	// SendSel is the agent page's send button.
	SendSel string
	// StopSel is the agent page's stop button while a run is going.
	StopSel string
	// StatusSel is where the page shows a run's state, with its values.
	StatusSel string
	// ApprovalSel is the prompt the agent shows when it asks the owner to approve a step.
	ApprovalSel string
	// OutputSel is where the agent's answer is shown.
	OutputSel string
	// ObservedAt is the date (YYYY-MM-DD) the facts were observed on a real signed-in page.
	ObservedAt string
}

// geminiAgentObserved holds what has been observed of the real /agent page (see the comment at the top).
var geminiAgentObserved = geminiAgentFacts{
	Landing:          geminiAgentPath,
	ConversationPath: geminiAgentPath,
	ComposerSel:      geminiAgentComposerSel,
	SendSel:          geminiAgentSendSel,
	StatusSel:        "data-turn-status: " + geminiAgentPending + ", " + geminiAgentStreaming + ", " + geminiAgentSettled,
	OutputSel:        geminiAgentModelTurnSel,
	ObservedAt:       "2026-12-20",
}

// geminiAgentFactNames are the facts' names in the order docs/gemini-agent.md's checklist gives them.
var geminiAgentFactNames = []string{
	"landing", "conversation path", "listed in MaZiqc", "composer", "send button", "stop button",
	"run status", "approval prompt", "output", "observed at",
}

// geminiAgentReadFacts are the facts reading the thread needs; the others are sending's.
var geminiAgentReadFacts = []string{"landing", "conversation path", "composer", "output", "observed at"}

// missing lists the facts not observed yet, by geminiAgentFactNames.
func (f geminiAgentFacts) missing() []string {
	have := []bool{
		f.Landing != "", f.ConversationPath != "", f.ListedInMaZiqc != nil, f.ComposerSel != "", f.SendSel != "",
		f.StopSel != "", f.StatusSel != "", f.ApprovalSel != "", f.OutputSel != "", f.ObservedAt != "",
	}
	var out []string
	for i, ok := range have {
		if !ok {
			out = append(out, geminiAgentFactNames[i])
		}
	}
	return out
}

// canRead reports whether everything reading the thread needs has been observed.
func (f geminiAgentFacts) canRead() bool {
	m := f.missing()
	for _, name := range geminiAgentReadFacts {
		for _, x := range m {
			if x == name {
				return false
			}
		}
	}
	return true
}

// canSend reports whether everything sending needs has been observed: the send button and the run status values,
// on top of what reading needs. Stopping and approving are capabilities of their own (canStop, canApprove).
func (f geminiAgentFacts) canSend() bool {
	return f.canRead() && f.SendSel != "" && f.StatusSel != ""
}

// canStop reports whether the stop button has been observed.
func (f geminiAgentFacts) canStop() bool { return f.StopSel != "" }

// canApprove reports whether the approval prompt has been observed.
func (f geminiAgentFacts) canApprove() bool { return f.ApprovalSel != "" }

// SiteGeminiAgent is Gemini Agent (gemini.google.com/agent): one persistent thread per Google account, the owner's
// turns and the agent's, including those it pushes on its own. It reads the thread from the page and sends through
// its composer; it stops nothing and approves nothing (neither has been observed). It is a built-in provider
// (provider.Builtin), registered with the other browser sites.
var SiteGeminiAgent = Site{
	Provider:       "gemini_agent",
	Label:          geminiAgentTitle,
	AppURL:         geminiOrigin + geminiAgentPath,
	Slot:           "pac-gemini-agent",
	SingleSession:  true,
	ComposerSel:    geminiAgentComposerSel,
	MessageLogSel:  geminiAgentUserTurnSel + ", " + geminiAgentModelTurnSel,
	SendButtonSel:  geminiAgentSendSel,
	SignedOutHosts: []string{"accounts.google.com"},
	SendTimeout:    geminiSendTimeout,
	impl:           geminiAgentSite{},
}

// geminiAgentSite drives the Gemini Agent thread, with gemini_tasks' account routing.
type geminiAgentSite struct{}

// geminiAgentTurn is one turn as the page answers it.
type geminiAgentTurn struct {
	Role      string `json:"role"`   // "user" or "model"
	ID        string `json:"id"`     // data-turn-id, r_<hex>
	Origin    string `json:"origin"` // data-turn-origin of an agent turn: "user" or "proactive"
	Status    string `json:"status"` // data-turn-status of an agent turn, as the page says it
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	FullChars int    `json:"fullChars"`
}

// geminiAgentPage is what the thread script answers.
type geminiAgentPage struct {
	Error    string            `json:"error"`
	Path     string            `json:"path"`
	Email    string            `json:"email"`
	Name     string            `json:"name"`
	Composer bool              `json:"composer"`
	Activity bool              `json:"activity"`
	Turns    []geminiAgentTurn `json:"turns"`
	Omitted  int               `json:"omitted"`
	Running  bool              `json:"running"`
	AuthUser *int              `json:"authUser"`
}

// geminiAgentThreadJS reads the thread inside the page (ARGS: sel, max). It changes nothing on the page: a turn's
// text is its rendered text without the lines that are only its bubble's own buttons' labels.
const geminiAgentThreadJS = `
    const S = ARGS.sel;
    const root = document.querySelector(S.container) || document;
    const controls = el => new Set([...el.querySelectorAll(S.controls)].map(b => String(b.innerText || "").trim()).filter(Boolean));
    const textOf = el => {
      const skip = controls(el);
      return String(el.innerText || el.textContent || "").split("\n").filter(l => !skip.has(l.trim())).join("\n").trim();
    };
    const all = [...root.querySelectorAll(S.user + ", " + S.model)];
    const max = ARGS.max > 0 ? ARGS.max : all.length;
    const turns = all.slice(Math.max(0, all.length - max)).map(el => {
      const model = el.matches(S.model);
      let text = textOf(el);
      const full = text.length;
      const truncated = full > ARGS.turnChars;
      if (truncated) text = text.slice(0, ARGS.turnChars);
      return {
        role: model ? "model" : "user",
        id: String(el.getAttribute("data-turn-id") || ""),
        origin: model ? String(el.getAttribute("data-turn-origin") || "") : "",
        status: model ? String(el.getAttribute("data-turn-status") || "") : "",
        text, truncated, fullChars: truncated ? full : 0,
      };
    });
    return {
      path: String(location.pathname),
      composer: !!document.querySelector(S.composer),
      activity: !!document.querySelector(S.activity),
      turns,
      omitted: Math.max(0, all.length - max),
      running: [...root.querySelectorAll(S.model)].some(el => S.running.includes(String(el.getAttribute("data-turn-status") || ""))),
      busy: [...root.querySelectorAll(S.model)].some(el => S.running.includes(String(el.getAttribute("data-turn-status") || ""))),
    };
`

// geminiAgentScriptFor opens target's agent thread and runs body (with geminiPrelude, ARGS) on it. The tab is
// never moved while Gemini writes an answer in it; a tab already on the account's /agent stays; any other page is
// moved to /u/<n>/agent (or /agent for an unpinned legacy credential), and the page must belong to the target's
// Google account.
func geminiAgentScriptFor(target geminiAccountTarget, args map[string]any, body string) string {
	if args == nil {
		args = map[string]any{}
	}
	args["targetEmail"] = target.wantEmail()
	args["stay"] = geminiAgentStay
	a, _ := json.Marshal(args)
	return geminiAgentOpenJS(target) + fmt.Sprintf(`
return await page.evaluate(async (ARGS) => {
%s
  try {
    if (!new RegExp(ARGS.stay).test(String(location.href))) throw new Error("not agent");
    const __cur = __accountInfo();
    if (ARGS.targetEmail && __cur.email !== ARGS.targetEmail) throw new Error("account mismatch");
    const __body = async () => {
%s
    };
    const __r = await __body();
    return { ...__r, email: __cur.email || "", name: __cur.name || "", authUser: __cur.authUser };
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, %s);
`, geminiPrelude, body, a)
}

// geminiAgentOpenJS brings the run's tab to target's agent thread (geminiAgentScriptFor) and waits for its composer.
func geminiAgentOpenJS(target geminiAccountTarget) string {
	emailJSON, _ := json.Marshal(target.wantEmail())
	stayJSON, _ := json.Marshal(geminiAgentStay)
	return fmt.Sprintf(`
%s
const __onAgent = new RegExp(%s).test(String(await Promise.resolve().then(() => page.url()).catch(() => "")));
const __acct = await __ensureGeminiAccount(page, %s, %d, %q, __onAgent);
if (!__acct || __acct.error) return { error: (__acct && __acct.error) || "auth" };
if (__acct.busy) return { error: "busy" };
await page.waitForSelector(%q, { timeout: 8000 }).catch(() => {});
`, geminiEnsureAccountHelpersJS(), stayJSON, emailJSON, target.authUser, geminiAgentPath, geminiAgentComposerSel)
}

// geminiAgentSels are the selectors and status values the page scripts are given (ARGS.sel).
func geminiAgentSels() map[string]any {
	return map[string]any{
		"container": geminiAgentContainerSel,
		"user":      geminiAgentUserTurnSel,
		"model":     geminiAgentModelTurnSel,
		"composer":  geminiAgentComposerSel,
		"send":      geminiAgentSendSel,
		"activity":  geminiAgentActivitySel,
		"controls":  geminiAgentBubbleControlSel,
		"running":   []string{geminiAgentPending, geminiAgentStreaming},
		"settled":   geminiAgentSettled,
	}
}

// geminiAgentThreadScriptFor reads target's newest n turns (0 for all of them).
func geminiAgentThreadScriptFor(target geminiAccountTarget, n int) string {
	return geminiAgentScriptFor(target, map[string]any{
		"max":       n,
		"turnChars": geminiAgentTurnChars,
		"sel":       geminiAgentSels(),
	}, geminiAgentThreadJS)
}

// geminiAgentSendJS sends ARGS0.text in the agent thread, on a tab geminiAgentOpenJS brought there:
//  1. The page must be the target account's /agent, with its composer; nothing is sent while an agent turn is
//     pending or streaming, nor over a draft the owner left in the composer.
//  2. The composer is clicked and the text typed into it; the send button must then show and the composer hold the
//     text, else the text is taken out again and nothing is sent.
//  3. The send button is clicked (no Enter fallback: only the button was observed sending).
//  4. Sent once the owner's turns grew and the newest holds the text; if the text is still in the composer, it did
//     not go (taken out again). Otherwise whether it went is unknown.
//  5. The agent's new turn is waited for until it is settled (at most ARGS0.answerWaitMs, within the run's budget).
const geminiAgentSendJS = `
const ARGS0 = %s;
const S = ARGS0.sel;
const sleep = ms => new Promise(r => setTimeout(r, ms));
const T0 = Date.now();
const left = () => ARGS0.budgetMs - (Date.now() - T0);
const norm = s => String(s || "").replace(/\s+/g, " ").trim();
const who = await page.evaluate(async (A) => {
%s
  try {
    if (!new RegExp(A.stay).test(String(location.href))) return { error: "not agent" };
    const c = __accountInfo();
    if (A.targetEmail && c.email !== A.targetEmail) return { error: "account mismatch" };
    return { email: c.email || "", authUser: c.authUser };
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, { stay: ARGS0.stay, targetEmail: ARGS0.targetEmail }).catch(() => ({ error: "busy" }));
if (!who || who.error) return { error: (who && who.error) || "busy" };
const look = () => page.evaluate((S) => {
  const root = document.querySelector(S.container) || document;
  const controls = el => new Set([...el.querySelectorAll(S.controls)].map(b => String(b.innerText || "").trim()).filter(Boolean));
  const textOf = el => {
    if (!el) return "";
    const skip = controls(el);
    return String(el.innerText || el.textContent || "").split("\n").filter(l => !skip.has(l.trim())).join("\n").trim();
  };
  const users = [...root.querySelectorAll(S.user)];
  const models = [...root.querySelectorAll(S.model)];
  const u = users[users.length - 1], m = models[models.length - 1];
  const ed = document.querySelector(S.composer);
  return {
    users: users.length,
    models: models.length,
    userId: u ? String(u.getAttribute("data-turn-id") || "") : "",
    userText: textOf(u),
    modelId: m ? String(m.getAttribute("data-turn-id") || "") : "",
    modelOrigin: m ? String(m.getAttribute("data-turn-origin") || "") : "",
    modelStatus: m ? String(m.getAttribute("data-turn-status") || "") : "",
    modelText: textOf(m),
    running: models.some(el => S.running.includes(String(el.getAttribute("data-turn-status") || ""))),
    composer: !!ed,
    draft: ed ? String(ed.innerText || ed.textContent || "") : "",
    send: !!document.querySelector(S.send),
  };
}, S).catch(() => null);
const clear = async () => {
  await page.click("loc=css:" + S.composer).catch(() => {});
  await page.evaluate((sel) => {
    const el = document.querySelector(sel);
    if (!el) return;
    el.focus();
    const r = document.createRange();
    r.selectNodeContents(el);
    const sel2 = getSelection();
    sel2.removeAllRanges();
    sel2.addRange(r);
  }, S.composer).catch(() => {});
  await page.keyboard.press("Backspace").catch(() => {});
};
const want = norm(ARGS0.text);
const before = await look();
if (!before) return { error: "busy" };
if (!before.composer) return { error: "no composer" };
if (before.running) return { error: "busy" };
if (norm(before.draft) !== "") return { error: "draft" };
await page.click("loc=css:" + S.composer).catch(() => {});
await page.keyboard.insertText(ARGS0.text);
await sleep(400);
let now = await look();
if (!now || norm(now.draft) !== want || !now.send) {
  await clear();
  return { error: "not sent", cause: !now ? "page" : !now.send ? "no send button" : "draft" };
}
const clicked = await page.click("loc=css:" + S.send, { timeout: 3000 }).then(() => true).catch(() => false);
if (!clicked) {
  await clear();
  return { error: "not sent", cause: "click" };
}
const went = (n) => n && n.users > before.users && norm(n.userText).includes(want);
for (let t = Date.now(); Date.now() - t < ARGS0.sentWaitMs && left() > 0;) {
  await sleep(500);
  now = await look();
  if (went(now)) break;
}
if (!went(now)) {
  if (now && norm(now.draft).includes(want)) {
    await clear();
    return { error: "not sent", cause: "still in composer" };
  }
  return { sent: false, clicked: true, authUser: who.authUser };
}
const userId = now.userId;
const answered = (n) => n && n.models > before.models && n.modelStatus === S.settled;
for (let t = Date.now(); Date.now() - t < ARGS0.answerWaitMs && left() > 0 && !answered(now);) {
  await sleep(750);
  now = (await look()) || now;
}
const fresh = now.models > before.models;
return {
  sent: true,
  clicked: true,
  id: userId,
  answerId: fresh ? now.modelId : "",
  answerOrigin: fresh ? now.modelOrigin : "",
  answerStatus: fresh ? now.modelStatus : "",
  busy: !answered(now),
  answer: fresh && now.modelStatus === S.settled ? now.modelText.slice(0, ARGS0.turnChars) : "",
  authUser: who.authUser,
};
`

// geminiAgentSendScriptFor sends text in target's agent thread (geminiAgentSendJS).
func geminiAgentSendScriptFor(target geminiAccountTarget, text string) string {
	args, _ := json.Marshal(map[string]any{
		"text":         text,
		"sel":          geminiAgentSels(),
		"stay":         geminiAgentStay,
		"targetEmail":  target.wantEmail(),
		"sentWaitMs":   geminiAgentSentWaitMs,
		"answerWaitMs": geminiAnswerWaitMs,
		"budgetMs":     int((geminiSendTimeout - 10*time.Second) / time.Millisecond),
		"turnChars":    geminiAgentTurnChars,
	})
	return geminiAgentOpenJS(target) + fmt.Sprintf(geminiAgentSendJS, args, geminiPrelude)
}

func geminiAgentError(msg string) error {
	switch msg {
	case "":
		return nil
	case "not agent", "no composer":
		return &provider.Error{Code: provider.CodeUnavailable}
	}
	return geminiError(msg)
}

func (s geminiAgentSite) readThread(ctx context.Context, a *Adapter, credential string, n int) (geminiAccountTarget, geminiAgentPage, error) {
	target := a.geminiTarget(credential)
	var r geminiAgentPage
	if !geminiAgentObserved.canRead() {
		return target, r, &provider.Error{Code: provider.CodeUnavailable}
	}
	if err := a.run(ctx, credential, geminiAgentThreadScriptFor(target, n), &r); err != nil {
		return target, r, err
	}
	if err := geminiAgentError(r.Error); err != nil {
		return target, r, err
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	return target, r, nil
}

// verify finds the account's agent thread signed in as the target account, with its composer.
func (s geminiAgentSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	target, r, err := s.readThread(ctx, a, credential, 1)
	if err != nil {
		return provider.RemoteAccount{}, err
	}
	email := normalizeEmail(r.Email)
	if email == "" || !r.Composer {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	if want := target.wantEmail(); want != "" && email != want {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	return provider.RemoteAccount{ExternalAccountID: "gemini_agent:" + email, Alias: geminiAccountAlias(r.Name, email)}, nil
}

// listSessions is the account's one agent thread. No list gives it a time: only its messages move its rank.
func (s geminiAgentSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	target := a.geminiTarget(credential)
	return []provider.RemoteSession{{
		ExternalID: "main",
		Title:      geminiAgentTitle,
		Kind:       protocol.KindMain,
		CanSend:    geminiAgentObserved.canSend(),
		Ref:        map[string]string{"url": geminiAgentURLFor(target.effectivePrefix(nil))},
	}}, nil
}

// listMessages reads the thread's newest turns from the page. The thread is running while an agent turn is pending
// or streaming, ready once none is.
func (s geminiAgentSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	if id := strings.TrimSpace(session.ExternalID); id != "main" && id != "" {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	_, r, err := s.readThread(ctx, a, credential, opts.Limit)
	if err != nil {
		return provider.RemotePage{}, err
	}
	status := geminiReady
	if r.Running {
		status = geminiRunning
	}
	return provider.RemotePage{Messages: geminiAgentMessages(r.Turns), Status: status}, nil
}

// geminiAgentSent is what the send script answers.
type geminiAgentSent struct {
	Error        string `json:"error"`
	Cause        string `json:"cause"`
	Sent         bool   `json:"sent"`
	Clicked      bool   `json:"clicked"`
	ID           string `json:"id"`
	AnswerID     string `json:"answerId"`
	AnswerOrigin string `json:"answerOrigin"`
	AnswerStatus string `json:"answerStatus"`
	Answer       string `json:"answer"`
	AuthUser     *int   `json:"authUser"`
}

// send types the message into the thread's composer and clicks its send button, then waits for the agent's turn
// to settle (geminiAgentSendJS). An answer already settled comes back with the send.
func (s geminiAgentSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	if id := strings.TrimSpace(session.ExternalID); id != "main" && id != "" {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	if !geminiAgentObserved.canSend() {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	target := a.geminiTarget(credential)
	var r geminiAgentSent
	if err := a.runSend(ctx, credential, geminiAgentSendScriptFor(target, text), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	return geminiAgentSendResult(target, r, a)
}

// geminiAgentSendResult reads the send script's answer. Refusals before the click and a text still in the composer
// after it went nowhere: an error, never unconfirmed.
func geminiAgentSendResult(target geminiAccountTarget, r geminiAgentSent, a *Adapter) (provider.SendResult, error) {
	switch r.Error {
	case "":
	case "busy", "draft", "not sent":
		// An agent turn still running, the owner's own draft in the composer, or the text taken back out of it:
		// nothing went, and it can be sent again.
		return provider.SendResult{}, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	default:
		return provider.SendResult{}, geminiAgentError(r.Error)
	}
	if !r.Sent {
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeUpstreamError}, nil
	}
	if a != nil {
		a.noteAuthUser(target.cred, r.AuthUser)
	}
	out := provider.SendResult{Status: provider.Sent}
	if id := strings.TrimSpace(r.ID); geminiAgentTurnIDRE.MatchString(id) {
		out.ExternalID = "u:" + id
	}
	if r.AnswerStatus == geminiAgentSettled {
		out.Messages = geminiAgentMessages([]geminiAgentTurn{{Role: "model", ID: r.AnswerID, Origin: r.AnswerOrigin, Status: r.AnswerStatus, Text: r.Answer}})
		for i := range out.Messages {
			out.Messages[i].Position = 0
		}
	}
	return out, nil
}

// Stopping a run and answering the agent's approval prompts are not supported: neither the stop button nor the
// prompt has been observed (canStop, canApprove).

// geminiAgentTurnIDRE is a turn id as the page gives it (data-turn-id).
var geminiAgentTurnIDRE = regexp.MustCompile(`^r_[0-9a-fA-F]+$`)

// geminiAgentMessages are the thread's turns as messages, in the page's order. An owner turn and the agent turn
// answering it share their request id, so the message id says whose it is (u:<id>, a:<id>). A turn the agent pushed
// on its own has its text block marked proactive. A turn without a well-formed id, or without text, is left out.
func geminiAgentMessages(turns []geminiAgentTurn) []provider.RemoteMessage {
	out := make([]provider.RemoteMessage, 0, len(turns))
	seen := map[string]bool{}
	for _, t := range turns {
		id := strings.TrimSpace(t.ID)
		if !geminiAgentTurnIDRE.MatchString(id) || (strings.TrimSpace(t.Text) == "" && !t.Truncated) {
			continue
		}
		role, ext := protocol.RoleUser, "u:"+id
		if t.Role == "model" {
			role, ext = protocol.RoleAssistant, "a:"+id
		} else if t.Role != "user" {
			continue
		}
		if seen[ext] {
			continue
		}
		seen[ext] = true
		block := protocol.Block{Type: "text", Text: t.Text}
		if t.Role == "model" && t.Origin == "proactive" {
			block.Kind = geminiAgentProactiveKind
		}
		if t.Truncated {
			block.Truncated, block.FullChars = true, t.FullChars
		}
		out = append(out, provider.RemoteMessage{
			ExternalID: ext,
			Role:       role,
			Blocks:     []protocol.Block{block},
			Position:   int64(len(out) + 1),
		})
	}
	return out
}
