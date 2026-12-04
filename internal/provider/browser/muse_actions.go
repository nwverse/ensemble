package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/ensemble/internal/provider"
)

// Muse's pending cards, aligned with Gemini's (gemini_task.go): what waits on the owner in a Muse chat is read from
// the rendered page and resolved by clicking, after the live card's fingerprint is checked again (anti-TOCTOU).
//   - An approval in the right-hand status panel (musePanelJS): Muse's own permission UI, where Sentinel's pending
//     approvals wait (a command to run, a site to reach, a message to send, …). The panel is opened and switched to
//     its approvals tab first when needed; several approvals are told apart by fingerprint, a deck of them paged.
//   - A permission card (Muse asking to approve a Google sign-in, a browser step, …): a pair of allow / deny
//     buttons in one container, found with the same helper as Gemini's (__findPendingActionCard), anywhere on the
//     page (a card in the chat or a dialog). Kind confirm_action (run_command when it shows a command).
//   - A choice card: two or more text buttons offered after the owner's last message in the chat log (the choices
//     of Muse's answer), toolbar buttons (copy, like, share, open preview, …) left out. Kind choice, resolved with
//     decision "option:N".
//
// The fingerprint covers the session, the kind, the title and the prompt, and for a choice card its options in
// order, computed identically in Go (museCardOf) and in the page (__museCard).

// museActionWaitMs bounds how long the page is given to draw the chat before a card is looked for.
const museActionWaitMs = 8000

// museActionSettleMs bounds how long a click is watched for the card to go away.
const museActionSettleMs = 5000

// museActionJS defines, in page (with geminiActionCardHelperJS, musePanelJS and museThreadJS), __museCards(sid): every
// pending card {card, allowBtn, denyBtn, optionBtns}, __museCard(sid): the first or null, and __museProbe(): what the
// chat's tail, the page's dialogs and the status panel offer as buttons, for diagnosing a card not recognized.
const museActionJS = `
const __museToolbar = /^(复制|拷贝|copy|赞|点赞|踩|like|dislike|good response|bad response|分享|share|重试|retry|重新生成|regenerate|打开预览|open preview|预览|preview|编辑|edit|更多|more|更多操作|more actions|朗读|read aloud|展开|收起|show more|show less|查看全部|see all|停止|stop|下载|download|引用|quote|来源|sources?|反馈|feedback|关闭|close|返回|back|发送|send)$/i;
const __museLabel = (b) => String(b.innerText || b.textContent || "").replace(/\s+/g, " ").trim();
const __museChoice = (sid) => {
  const log = document.querySelector('[role="log"][data-hatch-chat-column]');
  if (!log) return null;
  const rows = [...log.querySelectorAll('[data-message-item][data-message-id]')];
  let lastUser = null;
  for (const r of rows) if ((r.getAttribute('data-message-role') || '').toLowerCase() === 'user') lastUser = r;
  const after = (b) => !lastUser || (!lastUser.contains(b) && (lastUser.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING));
  const btns = [...log.querySelectorAll("button, [role='button']")].filter(b => __elVisibleEnabled(b) && after(b))
    .filter(b => {
      if (b.closest("form, textarea, [contenteditable='true'], [role='menu'], [role='toolbar']")) return false;
      if (b.getAttribute("aria-haspopup") || b.getAttribute("aria-expanded") !== null) return false;
      const t = __museLabel(b);
      return t && t.length <= 120 && !__museToolbar.test(t) && !__isAllowLabel(t) && !__isDenyLabel(t);
    });
  if (btns.length < 2) return null;
  // The newest group: the buttons sharing the smallest container with the last one.
  const last = btns[btns.length - 1];
  let box = null;
  for (const node of __ancestors(last)) {
    if (node === log || !log.contains(node)) break;
    if (btns.filter(b => node.contains(b)).length >= 2) { box = node; break; }
  }
  if (!box) return null;
  const group = btns.filter(b => box.contains(b));
  const options = group.map(__museLabel);
  if (new Set(options).size !== options.length) return null;
  const row = box.closest('[data-message-item]') || box;
  const skip = new Set(options);
  const lines = __normCardText(row.innerText || row.textContent || "").split("\n").map(l => l.trim()).filter(l => l && !skip.has(l));
  const prompt = __normCardText(lines.slice(-6).join("\n")).slice(0, 1000);
  const title = "";
  const fingerprint = __cardFingerprint(sid, "choice", "", title, prompt + "\n" + options.join("\n"));
  return { card: { sessionId: sid, kind: "choice", title, command: "", prompt, options, allowLabel: "", denyLabel: "", fingerprint }, optionBtns: group };
};
// Every card waiting on the owner, the status panel's approvals first (Muse's own permission UI), then a permission
// pair in the chat or a dialog, then the choices of Muse's answer.
const __museCards = (sid) => {
  const out = __musePanelCards(sid);
  const pair = __findPendingActionCard(sid);
  if (pair && !out.some(c => c.allowBtn === pair.allowBtn || c.denyBtn === pair.denyBtn)) out.push(pair);
  const choice = __museChoice(sid);
  if (choice) out.push(choice);
  return out;
};
const __museCard = (sid) => __museCards(sid)[0] || null;
const __museProbe = () => {
  const out = [];
  const log = document.querySelector('[role="log"][data-hatch-chat-column]');
  const rows = log ? [...log.querySelectorAll('[data-message-item][data-message-id]')].slice(-3) : [];
  const scopes = [...rows, ...document.querySelectorAll("[role='dialog'], [role='alertdialog']")];
  for (const s of scopes) {
    for (const b of s.querySelectorAll("button, [role='button']")) {
      if (out.length >= 40) break;
      out.push({
        in: s.getAttribute('data-message-role') || s.getAttribute('role') || '',
        text: __museLabel(b).slice(0, 80),
        aria: String(b.getAttribute('aria-label') || '').slice(0, 80),
        testid: String(b.getAttribute('data-testid') || '').slice(0, 60),
        enabled: __elVisibleEnabled(b),
      });
    }
  }
  return { buttons: out, status_panel: __musePanelSnapshot() };
};
`

// museCardHelpers is everything __museCard needs in page.
const museCardHelpers = geminiActionCardHelperJS + musePanelJS + museActionJS

type museRawCard struct {
	geminiRawActionCard
	Options []string `json:"options"`
}

// museCardOf is the card as Go recomputes it (its fingerprint must equal the page's).
func museCardOf(c *museRawCard, sid string) *provider.PendingAction {
	if c == nil {
		return nil
	}
	if strings.ToLower(strings.TrimSpace(c.Kind)) != provider.ActionKindChoice {
		return c.geminiRawActionCard.toPendingAction(sid)
	}
	opts := make([]string, 0, len(c.Options))
	for _, o := range c.Options {
		if o = strings.Join(strings.Fields(o), " "); o != "" {
			opts = append(opts, o)
		}
	}
	title := strings.TrimSpace(c.Title)
	prompt := NormalizeGeminiCardText(c.Prompt)
	fp := ComputeGeminiCardFingerprint(sid, provider.ActionKindChoice, "", title, prompt+"\n"+strings.Join(opts, "\n"))
	return &provider.PendingAction{SessionID: sid, Kind: provider.ActionKindChoice, Title: title, Prompt: prompt,
		Summary: museChoiceSummary(prompt, opts), Options: opts, Fingerprint: fp}
}

func museChoiceSummary(prompt string, opts []string) string {
	head := ""
	if lines := strings.Split(prompt, "\n"); len(lines) > 0 {
		head = strings.TrimSpace(lines[len(lines)-1])
	}
	if r := []rune(head); len(r) > 60 {
		head = string(r[:60]) + "…"
	}
	s := "选一个：" + strings.Join(opts, " / ")
	if head != "" {
		s = head + " — " + s
	}
	return s
}

// museSID is the card session id of a Muse session: its thread, "main" for the main chat.
func museSID(thread string) string {
	if thread == "" {
		return "main"
	}
	return thread
}

func museActionScript(url, thread string, args map[string]any, body string) string {
	args["thread"] = thread
	args["sid"] = museSID(thread)
	return siteScript(url, "", args, fmt.Sprintf(`
const sleep = ms => new Promise(r => setTimeout(r, ms));
%s;
// showPanel opens the status panel and its approvals tab (force: even with no signal of an approval waiting), a
// step at a time; it never clicks a decision.
const showPanel = async (force) => {
  for (let i = 0; i < 4; i++) {
    const s = await page.evaluate((ARGS) => {
%s
%s
      return __musePanelStep(ARGS.force);
    }, { ...ARGS, force }).catch(() => null);
    if (!s || !s.did) return;
    await sleep(800);
  }
};
const nextInDeck = () => page.evaluate(() => {
%s
%s
  return __musePanelNext();
}).catch(() => false);
const look = (stamp) => page.evaluate((ARGS) => {
%s
%s
%s
%s
%s
  if (!__museSignedIn()) return { error: %s };
  if (!__museOn(ARGS.thread)) return { error: "no thread" };
  for (const old of document.querySelectorAll("[data-pac-action-btn]")) old.removeAttribute("data-pac-action-btn");
  const all = __museCards(ARGS.sid);
  const rows = document.querySelectorAll('[data-message-item]').length;
  if (!all.length) return { ok: true, rows, card: null, probe: ARGS.probe ? __museProbe() : undefined };
  let found = all[0];
  if (stamp) {
    const hit = all.find(f => f.card.fingerprint === ARGS.expected);
    if (ARGS.expected && !hit) {
      return { error: "fingerprint mismatch", card: found.card, currentFingerprint: found.card.fingerprint, count: all.length };
    }
    found = hit || found;
    let btn = null;
    if (ARGS.decision === "allow") btn = found.allowBtn;
    else if (ARGS.decision === "deny") btn = found.denyBtn;
    else if (ARGS.option > 0 && found.optionBtns) btn = found.optionBtns[ARGS.option - 1];
    if (!btn || !(__museVis(btn))) return { error: "no pending action", card: found.card };
    btn.setAttribute("data-pac-action-btn", "1");
  }
  return { ok: true, rows, card: found.card, source: found.source || "", count: all.length, fps: all.map(f => f.card.fingerprint), matched: !!stamp };
}, ARGS);
%s
`, museWaitJS(museActionWaitMs), sitePrelude, museCardHelpers, sitePrelude, museCardHelpers, sitePrelude, challengeJS, museAuthJS, museThreadJS, museCardHelpers, museSignedOutJS, body))
}

const museReadActionBody = `
await showPanel(true);
let res = await look(false);
const deadline = Date.now() + 4000;
while (res && res.ok && !res.card && res.rows === 0 && Date.now() < deadline) {
  await sleep(500);
  res = await look(false);
}
if (!res || res.error) return { error: (res && res.error) || "not ready" };
return { card: res.card || null, probe: res.probe };
`

const museResolveActionBody = `
await showPanel(true);
let state = await look(true);
// A deck of approvals shows one at a time: page through it for the one the owner decided on.
for (let i = 0; state && state.error === "fingerprint mismatch" && i < 10; i++) {
  if (!(await nextInDeck())) break;
  await sleep(600);
  await showPanel(true);
  state = await look(true);
}
if (!state) return { error: "not ready" };
if (state.error) return state;
if (!state.card || !state.matched) return { error: "no pending action" };
const sel = '[data-pac-action-btn="1"]';
let clicked = false;
try {
  clicked = await page.click("loc=css:" + sel, { timeout: 3000 }).then(() => true).catch(() => false);
  if (!clicked) {
    clicked = await page.evaluate((sel) => { const el = document.querySelector(sel); if (!el || el.disabled) return false; el.click(); return true; }, sel).catch(() => false);
  }
} finally {
  await page.evaluate(() => { for (const o of document.querySelectorAll("[data-pac-action-btn]")) o.removeAttribute("data-pac-action-btn"); }).catch(() => {});
}
if (!clicked) return { error: "no pending action", card: state.card };
let settled = false;
const end = Date.now() + ARGS.settleMs;
while (Date.now() < end) {
  await sleep(500);
  const after = await look(false).catch(() => null);
  if (after && after.ok && !(after.fps || []).includes(ARGS.expected)) { settled = true; break; }
}
return { resolved: true, fingerprint: state.card.fingerprint, settled, card: state.card };
`

// museProbes keeps, per adapter and session, the buttons the last read saw when it recognized no card.
var museProbes sync.Map // probeKey -> *MuseProbeResult

type probeKey struct {
	a  *Adapter
	id string
}

func (a *Adapter) noteProbe(externalID string, p *MuseProbeResult) {
	if p == nil || (len(p.Buttons) == 0 && p.StatusPanel == nil) {
		museProbes.Delete(probeKey{a, externalID})
		return
	}
	museProbes.Store(probeKey{a, externalID}, p)
}

// LastActionProbe is what the last card read of session externalID saw as buttons when it recognized no card (nil
// when it found one or saw none): diagnostics for a card the page draws in a way not recognized yet.
func (a *Adapter) LastActionProbe(externalID string) any {
	if v, ok := museProbes.Load(probeKey{a, externalID}); ok {
		return v
	}
	return nil
}

// MuseProbeResult is what a read saw when it recognized no card: the buttons in the chat's last rows and dialogs, and
// the status panel's subtree (its data-testid / role / aria-* / data-state and button labels).
type MuseProbeResult struct {
	Buttons     []MuseProbe     `json:"buttons"`
	StatusPanel json.RawMessage `json:"status_panel,omitempty"`
}

// MuseProbe is one button seen in the chat's last rows or a dialog when no card was recognized.
type MuseProbe struct {
	In      string `json:"in"`
	Text    string `json:"text"`
	Aria    string `json:"aria"`
	TestID  string `json:"testid"`
	Enabled bool   `json:"enabled"`
}

func (museSite) readPendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) (*provider.PendingAction, error) {
	thread, url, err := museThread(a, session)
	if err != nil {
		return nil, err
	}
	var r struct {
		Error string           `json:"error"`
		Card  *museRawCard     `json:"card"`
		Probe *MuseProbeResult `json:"probe"`
	}
	if err := a.run(ctx, credential, museActionScript(url, thread, map[string]any{"probe": true}, museReadActionBody), &r); err != nil {
		return nil, err
	}
	if err := dotsError(r.Error); err != nil {
		return nil, err
	}
	a.noteProbe(session.ExternalID, r.Probe)
	return museCardOf(r.Card, museSID(thread)), nil
}

func (museSite) resolvePendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, decision, expectedFingerprint string) (provider.ResolveActionResult, error) {
	thread, url, err := museThread(a, session)
	if err != nil {
		return provider.ResolveActionResult{}, err
	}
	decision, option, ok := provider.ParseActionDecision(decision)
	if !ok {
		return provider.ResolveActionResult{}, fmt.Errorf("decision must be allow, deny or option:N")
	}
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	if expectedFingerprint == "" {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeFingerprintMismatch}
	}
	args := map[string]any{"decision": decision, "option": option, "expected": expectedFingerprint, "settleMs": museActionSettleMs}
	var r struct {
		Error              string       `json:"error"`
		Resolved           bool         `json:"resolved"`
		Fingerprint        string       `json:"fingerprint"`
		CurrentFingerprint string       `json:"currentFingerprint"`
		Settled            bool         `json:"settled"`
		Card               *museRawCard `json:"card"`
	}
	if err := a.runSend(ctx, credential, museActionScript(url, thread, args, museResolveActionBody), &r); err != nil {
		return provider.ResolveActionResult{}, err
	}
	card := museCardOf(r.Card, museSID(thread))
	res := provider.ResolveActionResult{Decision: decision, Fingerprint: expectedFingerprint, Card: card}
	switch r.Error {
	case "":
	case "fingerprint mismatch":
		res.CurrentFingerprint = strings.TrimSpace(r.CurrentFingerprint)
		if res.CurrentFingerprint == "" && card != nil {
			res.CurrentFingerprint = card.Fingerprint
		}
		return res, &provider.Error{Code: provider.CodeFingerprintMismatch}
	case "no pending action":
		return res, &provider.Error{Code: provider.CodeNoPendingAction}
	default:
		return res, dotsError(r.Error)
	}
	if !r.Resolved {
		return res, &provider.Error{Code: provider.CodeNoPendingAction}
	}
	res.Resolved, res.Settled = true, r.Settled
	if card != nil {
		res.Fingerprint = card.Fingerprint
	}
	return res, nil
}
