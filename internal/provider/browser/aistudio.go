package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// aistudioSite drives Google AI Studio (aistudio.google.com) for one Google account: its chat prompts (the
// Playground's chats, which AI Studio keeps in the account's Google Drive), each a session; a new one is started in
// /prompts/new_chat on the model asked for. Reads go through the MakerSuiteService RPCs the signed-in page itself
// calls; sends type into the prompt's composer and read the turn back from the saved prompt.
//
// What the page answers (2026-12, observed live):
//   - The RPCs are POST https://alkalimakersuite-pa.clients6.google.com/$rpc/google.internal.alkali.applications.
//     makersuite.v1.MakerSuiteService/<Method>, "application/json+protobuf" arrays, with the page's own headers:
//     X-Goog-Api-Key (the page's inline WIZ_global_data "WIu0Nc", never kept here), X-Goog-AuthUser (the account's
//     /u/<n>) and Authorization "SAPISIDHASH … SAPISID1PHASH … SAPISID3PHASH …" made from the page's cookies (the
//     page's own _.To: sha1("<ts> <cookie> <origin>")). None of them leaves the browser.
//   - ListPrompts [pageSize]: [[prompt…], nextPageToken]; a prompt is [name "prompts/<id>", …, metadata (4)]
//     with metadata [title, …, [[sec, nanos] (updated), owner] (4), …].
//   - GetPrompt [name]: the prompt, [name, …, runSettings (3) [.., .., "models/<id>" (2), …], metadata (4), …,
//     chunkedPrompt (13) [[chunk…], [pending input…]]]; a chunk is [text (0), …, role "user"|"model" (8), …,
//     finishReason (16), …, tokenCount (18), isThought (19), …, parts (29), …, [sec, nanos] (32)].
//   - ListModels []: [[model…], …], a model [name "models/<id>" (0), …, displayName (3), description (4), …,
//     supportedGenerationMethods (7)].
//   - Without the account's Google Drive allowed to AI Studio ("Allow Drive access", a consent only its owner gives),
//     ListPrompts / GetPrompt answer 401 [16, "OAuth error: unauthorized_client.", …] and /library shows
//     ms-auth-request-dialog: provider.CodeDriveAccess, never taken for being signed out.
//   - The page's HTML carries its account in WIZ_global_data "oPEP7c"; fetch("/u/<n>/library") answers another
//     signed-in account's, and an index past the last signed-in account redirects to /u/0.
//   - Composer textarea[aria-label="Enter a prompt"], ms-run-button button: "Run" when idle, a progress_activity
//     spinner while the answer is generated; the page then saves the turn to Drive (CreatePrompt for a new chat, which
//     moves the page to /prompts/<id>; UpdatePrompt after). The model picker: ms-model-selector's card (its
//     [data-test-id="model-name"] is the model id) opens ms-model-carousel, whose search field filters the rows,
//     button#model-carousel-row-models/<id>.
type aistudioSite struct{}

const (
	aistudioOrigin = "https://aistudio.google.com"
	// aistudioComposerSel is the prompt's composer.
	aistudioComposerSel = `textarea[aria-label="Enter a prompt"]`
	// aistudioRunSel is the run (send) button, a spinner while an answer is generated.
	aistudioRunSel = `ms-run-button button`
	// aistudioSendTimeout bounds a send: the page, a wait for an answer still being generated there, the model
	// picker, the typing, the answer (aistudioAnswerWaitMs) and the read back, within the node's two-minute limit.
	aistudioSendTimeout = 110 * time.Second
	// aistudioAnswerWaitMs is how long a send waits at most for its answer before reading its turn back.
	aistudioAnswerWaitMs = 70000
	// aistudioMaxPrompts is how many prompts a list reads.
	aistudioMaxPrompts = 50
	// aistudioMaxAccounts is how many /u/<n> a discovery or an index heal looks at.
	aistudioMaxAccounts = 8
	// aistudioReadBudget is the byte budget of one messages page (browser.run answers at most 60000 bytes).
	aistudioReadBudget = 40000
	// aistudioTitleRunes is the most runes of the first message a started prompt is titled with before AI Studio
	// names it.
	aistudioTitleRunes = 40
	// aistudioProbeSlot is the task space a discovery reads in, so no account's own tab is moved.
	aistudioProbeSlot = "pac-aistudio-probe"
)

// aistudioPromptIDRe is a prompt's id: never "new_chat", the page's address of a prompt not saved yet.
var aistudioPromptIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,}$`)

// aistudioModelIDRe is a model id as the picker's rows name it.
var aistudioModelIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,80}$`)

// aistudioNotChat are the ListModels ids that are not chat models the Playground's chat runs (images, video, speech,
// live audio, embeddings, agents), left out of the model list.
var aistudioNotChat = regexp.MustCompile(`(?i)(image|imagen|veo|video|lyria|music|tts|speech|transcribe|audio|live|embedding|robotics|computer-use|antigravity|deep-research|aqa)`)

// aistudioTarget is the account a credential names: its /u/<n> (the one last found, else the paired one, else 0)
// and the e-mail the page must be signed in as ("" for a credential paired without one: any account at that index).
type aistudioTarget struct {
	authUser int
	email    string
}

func (a *Adapter) aistudioTarget(rawCred string) aistudioTarget {
	cred, _ := ParseCredential(rawCred)
	t := aistudioTarget{email: normalizeEmail(cred.AccountEmail)}
	if t.email == "" {
		t.email = normalizeEmail(cred.PinnedEmail)
	}
	if n, ok := a.cachedAuthUser(cred); ok {
		t.authUser = n
	} else if cred.AuthUser != nil && *cred.AuthUser >= 0 {
		t.authUser = *cred.AuthUser
	}
	return t
}

func aistudioURL(authUser int, path string) string {
	return fmt.Sprintf("%s/u/%d/%s", aistudioOrigin, max(authUser, 0), strings.TrimPrefix(path, "/"))
}

func aistudioPromptURL(authUser int, id string) string {
	if id == "" {
		return aistudioURL(authUser, "prompts/new_chat")
	}
	return aistudioURL(authUser, "prompts/"+id)
}

// aistudioStay is any loaded aistudio.google.com page (openJS): the RPCs answer from any of them, for any account
// (X-Goog-AuthUser), so a read never moves the tab off a prompt a send is writing in.
const aistudioStay = `^https://aistudio\.google\.com/`

// aistudioPrelude defines, inside the page (ARGS has authUser and want):
//   - __asHuman(): Google's "unusual traffic" check stands in front of the page.
//   - __asEmailOf(html) / __asAccountAt(n): the account signed in at /u/<n> ("" when none; the page's own when it is
//     at /u/<n>, else read from /u/<n>/library, which redirects away from an index no account has).
//   - __asCheck(): the account at ARGS.authUser is the one wanted, else "account mismatch" ("auth" when the page is
//     not signed in).
//   - __asRPC(method, body): one MakerSuiteService call as the page makes it, answering the decoded array; it throws
//     "drive" (Drive not allowed to AI Studio), "auth", "human check", "http 429" or "http <status>".
//   - __asBusy(): the page is generating an answer.
const aistudioPrelude = `
const __asHuman = () => {
  if (location.pathname.startsWith("/sorry")) return true;
  if (document.querySelector('#captcha-form, form[action*="/sorry"], .g-recaptcha, iframe[src*="/recaptcha/"]')) return true;
  const t = String((document.body && document.body.innerText) || "").slice(0, 3000);
  return /unusual traffic|not a robot|异常流量|我不是机器人/i.test(t) && !document.querySelector("ms-app");
};
const __asEmailOf = (html) => {
  const m = String(html || "").match(/"oPEP7c":"([^"]+)"/);
  return m ? m[1].trim().toLowerCase() : "";
};
const __asPageUser = () => { const m = location.pathname.match(/^\/u\/(\d+)\//); return m ? Number(m[1]) : 0; };
const __asAccountAt = async (n) => {
  if (location.hostname === "aistudio.google.com" && __asPageUser() === n) {
    const e = __asEmailOf(document.documentElement.innerHTML);
    if (e) return { email: e, here: true };
  }
  const r = await fetch("/u/" + n + "/library", { credentials: "include" });
  if (/\/sorry\//.test(r.url || "")) throw new Error("human check");
  const path = (() => { try { return new URL(r.url).pathname; } catch (e) { return ""; } })();
  if (!path.startsWith("/u/" + n + "/") && !(n === 0 && !/^\/u\//.test(path))) return { email: "", moved: true };
  return { email: __asEmailOf(await r.text()) };
};
const __asName = () => {
  const b = document.querySelector("ms-account-switcher button[aria-label]");
  const m = b ? String(b.getAttribute("aria-label") || "").match(/:\s*(.*?)\s*\(([^()\s]+@[^()\s]+)\)\s*$/) : null;
  return m ? m[1] : "";
};
const __asCheck = async () => {
  if (__asHuman()) throw new Error("human check");
  if (location.hostname !== "aistudio.google.com") throw new Error("auth");
  const at = await __asAccountAt(ARGS.authUser);
  if (!at.email) throw new Error(at.moved && ARGS.want ? "account mismatch" : "auth");
  if (ARGS.want && at.email !== ARGS.want) throw new Error("account mismatch");
  return at;
};
const __asCookie = (k) => { const m = document.cookie.match(new RegExp("(?:^|; )" + k.replace(/[.$?*|{}()[\]\\/+^]/g, "\\$&") + "=([^;]*)")); return m ? decodeURIComponent(m[1]) : ""; };
const __asSha1 = async (s) => Array.from(new Uint8Array(await crypto.subtle.digest("SHA-1", new TextEncoder().encode(s)))).map(b => b.toString(16).padStart(2, "0")).join("");
const __asAuth = async () => {
  const ts = Math.floor(Date.now() / 1000), parts = [];
  for (const [name, ck] of [["SAPISIDHASH", "SAPISID"], ["SAPISID1PHASH", "__Secure-1PAPISID"], ["SAPISID3PHASH", "__Secure-3PAPISID"]]) {
    const v = __asCookie(ck) || (name === "SAPISIDHASH" ? __asCookie("__Secure-3PAPISID") : "");
    if (v) parts.push(name + " " + ts + "_" + await __asSha1(ts + " " + v + " " + location.origin));
  }
  if (!parts.length) throw new Error("auth");
  return parts.join(" ");
};
const __asKey = () => {
  if (window.__asApiKey) return window.__asApiKey;
  for (const s of document.scripts) {
    const m = String(s.textContent || "").match(/"WIu0Nc":"([\w-]{20,})"/);
    if (m) { window.__asApiKey = m[1]; return m[1]; }
  }
  const m = document.documentElement.innerHTML.match(/"WIu0Nc":"([\w-]{20,})"/);
  if (m) { window.__asApiKey = m[1]; return m[1]; }
  throw new Error("auth");
};
const __asRPC = async (method, body) => {
  const r = await fetch("https://alkalimakersuite-pa.clients6.google.com/$rpc/google.internal.alkali.applications.makersuite.v1.MakerSuiteService/" + method, {
    method: "POST", credentials: "include",
    headers: { "content-type": "application/json+protobuf", "x-user-agent": "grpc-web-javascript/0.1", "x-goog-api-key": __asKey(),
      "x-goog-authuser": String(ARGS.authUser), authorization: await __asAuth() },
    body: JSON.stringify(body) });
  const text = await r.text().catch(() => "");
  if (r.status === 401) throw new Error(/unauthorized_client|drive/i.test(text) ? "drive" : "auth");
  if (r.status === 429) throw new Error(/\/sorry\/|unusual traffic|recaptcha/i.test(text) ? "human check" : "http 429");
  if (r.status === 404) throw new Error("http 404");
  if (r.status === 403) throw new Error(/PERMISSION_DENIED|are blocked/i.test(text) ? "auth" : "http 403");
  if (!r.ok) throw new Error("http " + r.status);
  return text ? JSON.parse(text) : null;
};
const __asBusy = () => {
  const b = document.querySelector("ms-run-button button");
  if (!b) return false;
  const t = String(b.innerText || "") + " " + String(b.getAttribute("aria-label") || "");
  return /progress_activity|\bstop\b/i.test(t);
};
const __asTime = (t) => Array.isArray(t) ? Number(t[0]) * 1000 + Math.floor(Number(t[1] || 0) / 1e6) : 0;
const __asChunks = (p) => ((p && p[13] && p[13][0]) || []).map((c, i) => {
  if (!Array.isArray(c)) return null;
  let text = typeof c[0] === "string" ? c[0] : "";
  if (!text && Array.isArray(c[29])) text = c[29].map(x => Array.isArray(x) && typeof x[1] === "string" ? x[1] : "").join("");
  return { i, role: c[8] === "user" ? "user" : (c[8] === "model" ? "model" : String(c[8] || "")), text, thought: !!c[19], at: __asTime(c[32]) };
}).filter(Boolean);
const __asNorm = (t) => String(t || "").replace(/\s+/g, " ").trim();
`

// aistudioScript runs body (an async function body with ARGS, run inside the page after __asCheck) on an
// aistudio.google.com page: the tab's own when it shows one (openJS), else gotoURL. A page generating an answer is
// never moved, and the answer says busy, so the tab is not recycled under it.
func aistudioScript(target aistudioTarget, gotoURL string, args map[string]any, body string) string {
	return aistudioScriptHeal(target, gotoURL, args, body, false)
}

// aistudioScriptHeal is aistudioScript whose account check, when heal is set, also heals the index: the wanted
// account is looked up among the browser's signed-in accounts when /u/<n> is someone else now (aistudioFindJS), and
// the answer says where it was found (authUser).
func aistudioScriptHeal(target aistudioTarget, gotoURL string, args map[string]any, body string, heal bool) string {
	if args == nil {
		args = map[string]any{}
	}
	find := ""
	if heal {
		args["maxAccounts"] = aistudioMaxAccounts
		find = aistudioFindJS
	}
	args["authUser"] = target.authUser
	args["want"] = target.email
	a, _ := json.Marshal(args)
	return fmt.Sprintf(`
const ARGS = %s;
const __asGen = await page.evaluate(() => {
  const b = location.hostname === "aistudio.google.com" && document.querySelector("ms-run-button button");
  return !!b && /progress_activity|\bstop\b/i.test(String(b.innerText || "") + " " + String(b.getAttribute("aria-label") || ""));
}).catch(() => false);
if (!__asGen) {
%s
}
const __out = await page.evaluate(async (ARGS) => {
%s
  try {
%s
    const __acct = await __asCheck();
    const __r = await (async () => {
%s
    })();
    if (__r && typeof __r === "object") __r.authUser = ARGS.authUser;
    return __r;
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, ARGS);
if (__out && typeof __out === "object" && !__out.error) {
  __out.busy = await page.evaluate(() => {
    const b = document.querySelector("ms-run-button button");
    return !!b && /progress_activity|\bstop\b/i.test(String(b.innerText || "") + " " + String(b.getAttribute("aria-label") || ""));
  }).catch(() => false);
}
return __out;
`, a, openJS(gotoURL, aistudioStay), aistudioPrelude, find, body)
}

// aistudioError maps a script's error string to the provider's error.
func aistudioError(msg string) error {
	switch msg {
	case "":
		return nil
	case "drive":
		return &provider.Error{Code: provider.CodeDriveAccess, Cause: "Google Drive not allowed to AI Studio"}
	case "account mismatch":
		return &provider.Error{Code: protocol.ReasonAccountMismatch}
	case "model unavailable":
		return &provider.Error{Code: provider.CodeModelUnavailable}
	case "no prompt":
		return &provider.Error{Code: provider.CodeNotFound}
	case "busy":
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	return dotsError(msg)
}

// aistudioReadError is aistudioError for a read: a 429 there is Google throttling that read, not the account's quota.
func aistudioReadError(msg string) error {
	err := aistudioError(msg)
	var pe *provider.Error
	if errors.As(err, &pe) && pe.Code == provider.CodeRateLimited {
		pe.ReadLimit = true
	}
	return err
}

// aistudioGateKey is the account's key in the Adapter's read gate (a.lists): its computer, browser, profile and
// Google account, so two accounts in one browser pace and cool apart.
func aistudioGateKey(credential string, t aistudioTarget) string {
	who := t.email
	if who == "" {
		who = "u" + strconv.Itoa(t.authUser)
	}
	return chatgptCredKey(credential) + "\x00aistudio\x00" + who
}

// healAuthUser remembers the index the script found the account at (when it moved).
func (a *Adapter) healAuthUser(credential string, authUser *int) {
	if authUser == nil || *authUser < 0 {
		return
	}
	cred, err := ParseCredential(credential)
	if err != nil {
		return
	}
	a.noteAuthUser(cred, authUser)
}

// aistudioFindJS is the in-page search for the wanted account among /u/0…/u/<max-1> when it is not at ARGS.authUser
// any more (another account signed in before it): {authUser} or the error.
const aistudioFindJS = `
    let __found = -1;
    if (ARGS.want) {
      try { await __asCheck(); __found = ARGS.authUser; } catch (e) {
        if (String(e.message) !== "account mismatch") throw e;
        for (let n = 0; n < ARGS.maxAccounts && __found < 0; n++) {
          if (n === ARGS.authUser) continue;
          const at = await __asAccountAt(n);
          if (at.moved) break;
          if (at.email === ARGS.want) __found = n;
        }
        if (__found < 0) throw new Error("account mismatch");
        ARGS.authUser = __found;
      }
    }
`

func (aistudioSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	t := a.aistudioTarget(credential)
	var r struct {
		Error    string `json:"error"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		AuthUser *int   `json:"authUser"`
	}
	// The Drive check is part of being usable: an account whose prompts cannot be read is not paired as if it were.
	script := aistudioScriptHeal(t, aistudioURL(t.authUser, "library"), nil, `
      await __asRPC("ListPrompts", [1]);
      return { email: __acct.email, name: __acct.here ? __asName() : "" };
`, true)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemoteAccount{}, err
	}
	if err := aistudioError(r.Error); err != nil {
		return provider.RemoteAccount{}, err
	}
	email := normalizeEmail(r.Email)
	if email == "" {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	if t.email != "" && email != t.email {
		return provider.RemoteAccount{}, &provider.Error{Code: protocol.ReasonAccountMismatch}
	}
	a.healAuthUser(credential, r.AuthUser)
	return provider.RemoteAccount{ExternalAccountID: "aistudio:" + email, Alias: geminiAccountAlias(r.Name, email)}, nil
}

type aistudioPrompt struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	At    int64  `json:"at"`
}

// listSessions is the account's chat prompts, newest first. ListPrompts is read at most every chatgptListEvery's
// worth of pacing the reads share (a.lists): a throttled list answers the prompts last read (and the ones Ensemble
// started) rather than none, so a 429 never empties the account's sessions.
func (s aistudioSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	t := a.aistudioTarget(credential)
	gk := aistudioGateKey(credential, t)
	now := a.clock()
	if left, _ := a.lists.coolLeft(gk, now); left > 0 {
		if known := a.lists.known(gk); len(known) > 0 {
			return aistudioSessions(t.authUser, known), nil
		}
		return nil, chatgptReadDeferred("cooling")
	}
	var r struct {
		Error    string           `json:"error"`
		Prompts  []aistudioPrompt `json:"prompts"`
		AuthUser *int             `json:"authUser"`
	}
	script := aistudioScriptHeal(t, aistudioURL(t.authUser, "library"), map[string]any{"limit": aistudioMaxPrompts}, `
      const v = await __asRPC("ListPrompts", [ARGS.limit]);
      const prompts = ((v && v[0]) || []).filter(p => Array.isArray(p) && typeof p[0] === "string" && p[0].startsWith("prompts/")).map(p => {
        const md = Array.isArray(p[4]) ? p[4] : [];
        return { id: p[0].slice("prompts/".length), title: typeof md[0] === "string" ? md[0] : "", at: __asTime(Array.isArray(md[4]) ? md[4][0] : null) };
      });
      return { prompts };
`, true)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if r.Error == "http 429" {
		a.lists.throttled(gk, a.clock())
		if known := a.lists.known(gk); len(known) > 0 {
			return aistudioSessions(t.authUser, known), nil
		}
	} else if r.Error == "" {
		a.lists.eased(gk)
	}
	if err := aistudioReadError(r.Error); err != nil {
		return nil, err
	}
	a.healAuthUser(credential, r.AuthUser)
	if r.AuthUser != nil {
		t.authUser = *r.AuthUser
	}
	items := make([]chatgptConvItem, 0, len(r.Prompts))
	for _, p := range r.Prompts {
		if !aistudioPromptIDRe.MatchString(p.ID) {
			continue
		}
		items = append(items, chatgptConvItem{ID: p.ID, Title: p.Title, Origin: "aistudio", UpdateTime: msRFC3339(p.At)})
	}
	a.lists.learn(gk, items)
	// The list is the account's own: a prompt deleted in AI Studio leaves it; only what this read named is listed.
	listed := make(map[string]bool, len(items))
	for _, it := range items {
		listed[it.ID] = true
	}
	var keep []chatgptConvItem
	for _, it := range a.lists.known(gk) {
		if listed[it.ID] {
			keep = append(keep, it)
		}
	}
	return aistudioSessions(t.authUser, keep), nil
}

func msRFC3339(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

// aistudioSessions are prompts as sessions, newest first: the newest the main chat, the others its side chats.
func aistudioSessions(authUser int, items []chatgptConvItem) []provider.RemoteSession {
	out := make([]provider.RemoteSession, 0, len(items))
	for _, it := range items {
		if len(out) >= aistudioMaxPrompts {
			break
		}
		kind := protocol.KindSide
		if len(out) == 0 {
			kind = protocol.KindMain
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = SiteAIStudio.Label
		}
		out = append(out, provider.RemoteSession{
			ExternalID:     it.ID,
			Title:          title,
			Kind:           kind,
			LastActivityMs: parseTimeMs(it.UpdateTime),
			CanSend:        true,
			Ref:            map[string]string{"url": aistudioPromptURL(authUser, it.ID)},
		})
	}
	return out
}

type aistudioMessage struct {
	ID        string `json:"id"`
	Owner     bool   `json:"owner"`
	Text      string `json:"text"`
	At        int64  `json:"at"`
	Truncated bool   `json:"truncated"`
	FullChars int    `json:"full_chars"`
}

// listMessages reads the prompt's turns (GetPrompt): the owner's and the model's, never its thoughts, oldest first,
// each named by its place in the prompt ("c<n>"), which AI Studio only appends to. Background reads share the
// account's read budget (a.lists): a read past it, or during a throttle's cooldown, waits its next turn; a priority read
// (one the owner waits on) goes past the budget and tries once per chatgptPriorityEvery during a cooldown.
func (aistudioSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	id := strings.TrimSpace(session.ExternalID)
	if !aistudioPromptIDRe.MatchString(id) {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	t := a.aistudioTarget(credential)
	gk := aistudioGateKey(credential, t)
	now := a.clock()
	if left, strikes := a.lists.coolLeft(gk, now); left > 0 {
		if !opts.Priority || !a.lists.priorityPass(gk, now) {
			return provider.RemotePage{}, chatgptReadDeferred(fmt.Sprintf("cooling strikes=%d left=%s", strikes, left.Round(time.Second)))
		}
	} else if a.lists.take(gk, now, 1) == 0 && !opts.Priority {
		return provider.RemotePage{}, chatgptReadDeferred("paced")
	}
	limit := clampLimit(opts.Limit, 50)
	var r struct {
		Error    string            `json:"error"`
		Model    string            `json:"model"`
		Messages []aistudioMessage `json:"messages"`
	}
	script := aistudioScript(t, aistudioPromptURL(t.authUser, id), map[string]any{"id": id, "limit": limit}, fitJS+`
      let p;
      try { p = await __asRPC("GetPrompt", ["prompts/" + ARGS.id]); } catch (e) {
        if (String(e.message) === "http 404" || String(e.message) === "http 403") throw new Error("no prompt");
        throw e;
      }
      const all = __asChunks(p).filter(c => !c.thought && (c.role === "user" || c.role === "model") && c.text.trim())
        .map(c => ({ id: "c" + c.i, owner: c.role === "user", text: c.text, at: c.at })).slice(-ARGS.limit);
      const { messages } = __fitBudget(all, `+strconv.Itoa(aistudioReadBudget)+`);
      const model = (p && Array.isArray(p[3]) && typeof p[3][2] === "string") ? p[3][2].replace(/^models\//, "") : "";
      return { messages, model };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemotePage{}, err
	}
	if r.Error == "http 429" {
		a.lists.throttled(gk, a.clock())
	} else if r.Error == "" {
		a.lists.eased(gk)
	}
	if err := aistudioReadError(r.Error); err != nil {
		return provider.RemotePage{}, err
	}
	return provider.RemotePage{Messages: aistudioMessages(r.Messages)}, nil
}

func aistudioMessages(in []aistudioMessage) []provider.RemoteMessage {
	out := make([]provider.RemoteMessage, 0, len(in))
	for i, m := range in {
		if m.ID == "" || strings.TrimSpace(m.Text) == "" {
			continue
		}
		role := protocol.RoleAssistant
		if m.Owner {
			role = protocol.RoleUser
		}
		// A user turn and its answer carry one time (the run's): the place in the prompt orders them.
		pos := int64(i + 1)
		if m.At > 0 {
			pos = m.At + int64(i)
		}
		out = append(out, provider.RemoteMessage{
			ExternalID:   m.ID,
			Role:         role,
			Blocks:       []protocol.Block{{Type: "text", Text: m.Text, Truncated: m.Truncated, FullChars: m.FullChars}},
			CreateTimeMs: m.At,
			Position:     pos,
		})
	}
	return out
}

// aistudioSendJS is a send's or a start's node-side script (ARGS: authUser, want, conv ("" to start), text, model
// ("" keeps the prompt's), waitMs). It refuses before typing anything when the page is not the account's, Drive is not
// allowed, the prompt is gone, the composer holds the owner's own draft, or the model asked for cannot be selected;
// once typed it runs the prompt, waits for the answer, and reads the owner's turn back from the saved prompt.
const aistudioSendJS = `
// page.evaluate(fn, undefined) is refused by the browser runner: no argument, no second parameter.
const __eval = (fn, arg) => arg === undefined ? page.evaluate(fn) : page.evaluate(fn, arg);
const __gen = () => __eval(() => {
  const b = document.querySelector("ms-run-button button");
  return !!b && /progress_activity|\bstop\b/i.test(String(b.innerText || "") + " " + String(b.getAttribute("aria-label") || ""));
}).catch(() => false);
// An answer still being generated in the tab is waited for, never left (it would be lost).
for (let i = 0; i < 30 && await __gen(); i++) await new Promise(r => setTimeout(r, 1000));
if (await __gen()) return { error: "busy" };
const __target = ARGS.conv ? ARGS.base + "/prompts/" + ARGS.conv : ARGS.base + "/prompts/new_chat";
const __at = String(await page.url().catch(() => ""));
if (__at.split(/[?#]/)[0] !== __target || !ARGS.conv) {
  await page.goto(__target);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
}
const __ready = await page.waitForSelector("loc=css:" + ARGS.composer, { state: "visible", timeout: 25000 }).then(() => true).catch(() => false);
const __check = await page.evaluate(async (ARGS) => {
%s
  try {
    await __asCheck();
    await __asRPC("ListPrompts", [1]);
    let before = 0;
    if (ARGS.conv) {
      let p;
      try { p = await __asRPC("GetPrompt", ["prompts/" + ARGS.conv]); } catch (e) {
        if (String(e.message) === "http 404" || String(e.message) === "http 403") throw new Error("no prompt");
        throw e;
      }
      before = __asChunks(p).length;
    }
    return { before };
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, ARGS).catch(() => null);
if (!__check || __check.error) return { error: (__check && __check.error) || "auth" };
if (!__ready) return { error: "no composer" };
const __draft = await __eval((sel) => { const t = document.querySelector(sel); return t ? String(t.value || "") : ""; }, ARGS.composer);
if (__draft.trim()) return { error: "draft" };
// The model asked for, picked in the page's own picker and checked on its card; never typed without it.
const __card = () => __eval(() => { const e = document.querySelector('ms-model-selector [data-test-id="model-name"]'); return e ? String(e.textContent || "").trim() : ""; }).catch(() => "");
let model = await __card();
if (ARGS.model && model !== ARGS.model) {
  const opened = await page.click("loc=css:ms-model-selector button.model-selector-card", { timeout: 5000 }).then(() => true).catch(() => false);
  const search = 'ms-model-carousel input[aria-label="Search"]';
  const shown = opened && await page.waitForSelector("loc=css:" + search, { state: "visible", timeout: 8000 }).then(() => true).catch(() => false);
  if (shown) {
    await page.fill("loc=css:" + search, ARGS.model).catch(() => {});
    await new Promise(r => setTimeout(r, 800));
    await page.click("loc=css:" + 'button[id="model-carousel-row-models/' + ARGS.model + '"]', { timeout: 5000 }).catch(() => {});
    await new Promise(r => setTimeout(r, 1000));
  }
  model = await __card();
  if (await __eval(() => !!document.querySelector("ms-model-carousel")).catch(() => false)) {
    await page.press("loc=css:" + search, "Escape").catch(() => {});
  }
  if (model !== ARGS.model) return { error: "model unavailable", model };
}
const startedAt = Date.now();
await page.fill("loc=css:" + ARGS.composer, ARGS.text);
await new Promise(r => setTimeout(r, 400));
const __typed = await __eval((sel) => { const t = document.querySelector(sel); return t ? String(t.value || "") : ""; }, ARGS.composer);
const __clear = () => page.fill("loc=css:" + ARGS.composer, "").catch(() => {});
if (__typed.replace(/\s+/g, " ").trim() !== ARGS.text.replace(/\s+/g, " ").trim()) { await __clear(); return { error: "not sent", cause: "typed text differs" }; }
let clicked = await page.click("loc=css:" + ARGS.run, { timeout: 3000 }).then(() => true).catch(() => false);
if (!clicked) await page.press("loc=css:" + ARGS.composer, "ControlOrMeta+Enter").catch(() => {});
// Generating, then done: the spinner shows and goes (a fast answer may come and go between two looks).
let started = false;
for (let i = 0; i < 20 && !started; i++) {
  await new Promise(r => setTimeout(r, 500));
  started = await __gen() || !(await __eval((sel) => { const t = document.querySelector(sel); return t ? String(t.value || "") : ""; }, ARGS.composer)).trim();
}
if (!started) { await __clear(); return { error: "not sent", cause: "run did not start" }; }
const __until = Date.now() + ARGS.waitMs;
while (Date.now() < __until && await __gen()) await new Promise(r => setTimeout(r, 1000));
const answered = !(await __gen());
// The page saves the prompt to Drive a few seconds after the answer (a new chat moves to /prompts/<id>, CreatePrompt);
// when it has not after a while, its own menu's "Save prompt" saves it, as the owner would.
const __path = () => __eval(() => String(location.pathname)).catch(() => "");
const __idOf = (p) => { const m = String(p).match(/\/prompts\/([A-Za-z0-9_-]{20,})(?:[/?#]|$)/); return m ? m[1] : ""; };
const __save = async () => {
  const opened = await page.click("loc=css:" + 'button[aria-label="View more actions"]', { timeout: 3000 }).then(() => true).catch(() => false);
  if (!opened) return false;
  await new Promise(r => setTimeout(r, 600));
  const clicked = await __eval(() => {
    const b = [...document.querySelectorAll('.cdk-overlay-container [role="menuitem"]')].find(e => /^\s*save\b[\s\S]*save prompt/i.test(String(e.innerText || "")) && !e.disabled && e.getAttribute("aria-disabled") !== "true");
    if (b) b.click();
    return !!b;
  }).catch(() => false);
  if (!clicked) await page.press("loc=css:" + ARGS.composer, "Escape").catch(() => {});
  return clicked;
};
let conv = ARGS.conv;
let saved = false;
for (let i = 0; i < 30 && !conv; i++) {
  conv = __idOf(await __path());
  if (!conv) {
    if (i === 20 && !saved) saved = await __save();
    await new Promise(r => setTimeout(r, 1000));
  }
}
// What this send typed is never left behind in the composer as a draft.
const __tidy = async () => {
  const left = await __eval((sel) => { const t = document.querySelector(sel); return t ? String(t.value || "") : ""; }, ARGS.composer).catch(() => "");
  if (left.trim() === ARGS.text.trim()) await __clear();
};
if (!conv) { await __tidy(); return { sent: false, cause: "not saved", answered, saved }; }
let found = null;
for (let i = 0; i < 20 && !found; i++) {
  const r = await page.evaluate(async (ARGS) => {
%s
    const a = ARGS;
    try {
      const p = await __asRPC("GetPrompt", ["prompts/" + a.conv]);
      const cs = __asChunks(p);
      const want = __asNorm(a.text);
      const hit = cs.filter(c => c.role === "user" && c.i >= a.before && __asNorm(c.text) === want).pop();
      if (!hit) return null;
      const reply = cs.filter(c => c.i > hit.i && c.role === "model" && !c.thought && c.text.trim()).length > 0;
      return { index: hit.i, at: hit.at, title: (p[4] && typeof p[4][0] === "string") ? p[4][0] : "", reply, model: (Array.isArray(p[3]) && typeof p[3][2] === "string") ? p[3][2].replace(/^models\//, "") : "" };
    } catch (e) { return { error: String((e && e.message) || e) }; }
  }, { ...ARGS, conv, before: ARGS.conv ? __check.before : 0 });
  if (r && r.error) { if (r.error === "drive" || r.error === "auth") return { error: r.error }; }
  else if (r) found = r;
  if (!found) {
    if (i === 12 && ARGS.conv && !saved) saved = await __save();
    await new Promise(r => setTimeout(r, 1500));
  }
}
await __tidy();
if (!found) return { sent: false, conv, answered, cause: "not read back", startedAt };
return { sent: true, conv, id: "c" + found.index, at: found.at || startedAt, title: found.title, answered: answered && found.reply, model: found.model || model };
`

func aistudioSendScript(t aistudioTarget, conv, text, model string) string {
	args, _ := json.Marshal(map[string]any{
		"authUser": t.authUser, "want": t.email, "conv": conv, "text": text, "model": model,
		"base": fmt.Sprintf("%s/u/%d", aistudioOrigin, max(t.authUser, 0)), "composer": aistudioComposerSel, "run": aistudioRunSel,
		"waitMs": aistudioAnswerWaitMs,
	})
	return "const ARGS = " + string(args) + ";\n" + fmt.Sprintf(aistudioSendJS, aistudioPrelude, aistudioPrelude)
}

type aistudioSendAnswer struct {
	Error    string `json:"error"`
	Cause    string `json:"cause"`
	Sent     bool   `json:"sent"`
	Conv     string `json:"conv"`
	ID       string `json:"id"`
	At       int64  `json:"at"`
	Title    string `json:"title"`
	Answered bool   `json:"answered"`
	Model    string `json:"model"`
}

// aistudioRefused are the answers of a send refused before anything was typed (or with nothing typed left behind).
var aistudioRefused = []string{"auth", "human check", "drive", "account mismatch", "model unavailable", "no prompt", "busy", "draft", "no composer", "not sent", "http 429"}

func aistudioSendError(r aistudioSendAnswer) error {
	switch r.Error {
	case "draft":
		return &provider.Error{Code: provider.CodeBrowserBusy, Cause: "the prompt's composer holds the owner's own draft"}
	case "no composer":
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true, Cause: "no composer"}
	case "not sent":
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true, Cause: r.Cause}
	}
	err := aistudioError(r.Error)
	var pe *provider.Error
	if errors.As(err, &pe) && pe.Cause == "" && r.Cause != "" {
		pe.Cause = r.Cause
	}
	return err
}

// resolveModel is the picker's model id for what was asked: an id ("gemini-4-neon", "models/gemini-4-neon") or a
// name ("Gemini 4 Neon", "4 neon") of the account's models, matched exactly, then as the one model containing it.
// "" asks for none (the prompt's own); a model none of them is, or more than one could be, is refused.
func (aistudioSite) resolveModel(ctx context.Context, a *Adapter, credential, model string) (string, error) {
	want := strings.TrimSpace(model)
	if want == "" {
		return "", nil
	}
	want = strings.TrimPrefix(want, "models/")
	cat, err := aistudioSite{}.listModels(ctx, a, credential)
	if err != nil {
		return "", err
	}
	if id, ok := aistudioPick(want, cat.Models); ok {
		return id, nil
	}
	return "", &provider.Error{Code: provider.CodeModelUnavailable, Cause: "no model " + strconv.Quote(want)}
}

func aistudioNormModel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer("-", " ", "_", " ", ".", " ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// aistudioPick finds want among models (aistudioResolve's rules).
func aistudioPick(want string, models []provider.ModelOption) (string, bool) {
	w := aistudioNormModel(want)
	if w == "" {
		return "", false
	}
	for _, m := range models {
		if strings.EqualFold(m.ID, want) || aistudioNormModel(m.ID) == w || aistudioNormModel(m.Name) == w {
			return m.ID, true
		}
	}
	var hits []string
	for _, m := range models {
		if strings.Contains(aistudioNormModel(m.ID), w) || strings.Contains(aistudioNormModel(m.Name), w) {
			hits = append(hits, m.ID)
		}
	}
	if len(hits) == 1 {
		return hits[0], true
	}
	return "", false
}

func (s aistudioSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	conv := strings.TrimSpace(session.ExternalID)
	if !aistudioPromptIDRe.MatchString(conv) {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	model, err := s.resolveModel(ctx, a, credential, msg.Model)
	if err != nil {
		return provider.SendResult{}, err
	}
	t := a.aistudioTarget(credential)
	var r aistudioSendAnswer
	if err := a.runSend(ctx, credential, aistudioSendScript(t, conv, text, model), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	if r.Error != "" {
		if slices.Contains(aistudioRefused, r.Error) {
			return provider.SendResult{}, aistudioSendError(r)
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(aistudioSendError(r))}, nil
	}
	if !r.Sent {
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeUpstreamError}, nil
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: r.ID, Model: strings.TrimSpace(r.Model)}, nil
}

// aistudioStartTitle is a started prompt's title before AI Studio names it: the one asked for, or the first message's
// first line, cut short.
func aistudioStartTitle(title, text string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0])
	if utf8.RuneCountInString(line) > aistudioTitleRunes {
		line = string([]rune(line)[:aistudioTitleRunes]) + "…"
	}
	if line == "" {
		return SiteAIStudio.Label
	}
	return line
}

// createSession opens a new chat (/prompts/new_chat) with text as its first message, on opts.Model when one is asked
// for (a model the account does not offer, or that the picker does not then show, refuses the start before anything
// is typed), and answers it once AI Studio saved it as a prompt with the owner's turn in it: never a made-up session.
func (s aistudioSite) createSession(ctx context.Context, a *Adapter, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return provider.RemoteSession{}, provider.SendResult{}, errors.New("empty message")
	}
	model, err := s.resolveModel(ctx, a, credential, opts.Model)
	if err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	t := a.aistudioTarget(credential)
	started := time.Now().UnixMilli()
	var r aistudioSendAnswer
	if err := a.runSend(ctx, credential, aistudioSendScript(t, "", text, model), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	if r.Error != "" {
		if slices.Contains(aistudioRefused, r.Error) {
			return provider.RemoteSession{}, provider.SendResult{}, aistudioSendError(r)
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: r.Error}
	}
	conv := strings.TrimSpace(r.Conv)
	if !r.Sent || !aistudioPromptIDRe.MatchString(conv) {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed, Cause: r.Cause}
	}
	title := cmpTitle(r.Title, aistudioStartTitle(opts.Title, text))
	at := cmpPositive(r.At, started)
	gk := aistudioGateKey(credential, t)
	a.lists.learn(gk, []chatgptConvItem{{ID: conv, Title: title, Origin: "aistudio", UpdateTime: msRFC3339(at)}})
	ref := map[string]string{"url": aistudioPromptURL(t.authUser, conv)}
	usedModel := strings.TrimSpace(r.Model)
	if usedModel != "" {
		ref["model"] = usedModel
	}
	sess := provider.RemoteSession{ExternalID: conv, Title: title, Kind: protocol.KindSide, LastActivityMs: at, CanSend: true, Ref: ref}
	res := provider.SendResult{Status: provider.Sent, Model: usedModel}
	if id := strings.TrimSpace(r.ID); id != "" {
		res.ExternalID = id
		res.Messages = []provider.RemoteMessage{{ExternalID: id, Role: protocol.RoleUser, Blocks: []protocol.Block{{Type: "text", Text: text}},
			CreateTimeMs: at, Position: at}}
	}
	return sess, res, nil
}

func cmpTitle(page, fallback string) string {
	if t := strings.TrimSpace(page); t != "" {
		return t
	}
	return fallback
}

func cmpPositive(v, fallback int64) int64 {
	if v > 0 {
		return v
	}
	return fallback
}

// listModels reads the account's models (ListModels), the chat models the Playground runs, each by its id
// ("gemini-4-neon") and display name; Current is the model the page's picker shows, when the tab is on a prompt.
func (aistudioSite) listModels(ctx context.Context, a *Adapter, credential string) (provider.ModelCatalog, error) {
	t := a.aistudioTarget(credential)
	var r struct {
		Error   string `json:"error"`
		Current string `json:"current"`
		Models  []struct {
			ID          string   `json:"id"`
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Methods     []string `json:"methods"`
		} `json:"models"`
	}
	script := aistudioScript(t, aistudioURL(t.authUser, "library"), nil, `
      const v = await __asRPC("ListModels", []);
      const models = ((v && v[0]) || []).filter(m => Array.isArray(m) && typeof m[0] === "string" && m[0].startsWith("models/")).map(m => ({
        id: m[0].slice("models/".length), name: typeof m[3] === "string" ? m[3] : "", description: typeof m[4] === "string" ? m[4].slice(0, 200) : "",
        methods: Array.isArray(m[7]) ? m[7].filter(x => typeof x === "string") : [] }));
      const card = document.querySelector('ms-model-selector [data-test-id="model-name"]');
      return { models, current: card ? String(card.textContent || "").trim() : "" };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.ModelCatalog{}, err
	}
	if err := aistudioReadError(r.Error); err != nil {
		return provider.ModelCatalog{}, err
	}
	var cat provider.ModelCatalog
	seen := map[string]bool{}
	for _, m := range r.Models {
		id := strings.TrimSpace(m.ID)
		if !aistudioModelIDRe.MatchString(id) || seen[id] || aistudioNotChat.MatchString(id) || !slices.Contains(m.Methods, "generateContent") {
			continue
		}
		seen[id] = true
		name := clipModelLabel(cmpTitle(m.Name, id))
		cat.Models = append(cat.Models, provider.ModelOption{ID: id, Name: name, Description: strings.TrimSpace(m.Description), Current: id == r.Current})
	}
	if seen[r.Current] {
		cat.Current = r.Current
	}
	return cat, nil
}

// aistudioDiscoverJS lists the Google accounts signed in to the browser as AI Studio sees them, /u/0 up: each index's
// account from its /u/<n>/library page, until an index redirects away (no account there) or repeats one.
const aistudioDiscoverJS = `
await page.goto("https://aistudio.google.com/u/0/library");
await page.waitForLoadState("domcontentloaded").catch(() => {});
return await page.evaluate(async (max) => {
  const ARGS = { authUser: 0, want: "" };
%s
  try {
    if (__asHuman()) return { error: "human check" };
    if (location.hostname !== "aistudio.google.com") return { error: "auth" };
    const out = [];
    const seen = new Set();
    for (let n = 0; n < max; n++) {
      const at = await __asAccountAt(n);
      if (!at.email || at.moved || seen.has(at.email)) break;
      seen.add(at.email);
      out.push({ email: at.email, name: at.here ? __asName() : "", auth_user: n });
    }
    if (!out.length) return { error: "auth" };
    return { accounts: out };
  } catch (e) {
    return { error: String((e && e.message) || e) };
  }
}, %d);
`

// DiscoverAIStudioAccounts lists the Google accounts signed in to the browser on machineID, each with its /u/<n> on
// aistudio.google.com, in a task space of its own (aistudioProbeSlot) so no account's tab is moved. Nothing is clicked
// or typed; whether an account allowed AI Studio its Drive is checked when it is added (Verify).
func DiscoverAIStudioAccounts(ctx context.Context, drv Driver, machineID, backend string) ([]DiscoveredAccount, error) {
	if drv == nil {
		return nil, &provider.Error{Code: provider.CodeUpstreamError}
	}
	res, err := drv.Run(ctx, RunRequest{MachineID: machineID, Backend: backend, Slot: aistudioProbeSlot,
		Script: fmt.Sprintf(aistudioDiscoverJS, aistudioPrelude, aistudioMaxAccounts) + "\n", TimeoutMS: 30_000})
	if err != nil {
		return nil, classifyDriverError(ctx, err)
	}
	if strings.TrimSpace(res.Error) != "" {
		if isBrowserTimeoutOrBusy(res.Error) {
			return nil, &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
		}
		return nil, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	var r struct {
		Error    string              `json:"error"`
		Accounts []DiscoveredAccount `json:"accounts"`
	}
	payload := scriptValue(res.Output)
	if payload == "" || json.Unmarshal([]byte(payload), &r) != nil {
		return nil, &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	if err := aistudioError(r.Error); err != nil {
		return nil, err
	}
	out := make([]DiscoveredAccount, 0, len(r.Accounts))
	seen := map[string]bool{}
	for _, d := range r.Accounts {
		d.Email = normalizeEmail(d.Email)
		if d.Email == "" || seen[d.Email] || d.AuthUser < 0 {
			continue
		}
		seen[d.Email] = true
		d.Name = strings.TrimSpace(d.Name)
		out = append(out, d)
	}
	return out, nil
}

// aistudioSlot is a multi-account AI Studio binding's own slot (pac-aistudio-<8hex> by e-mail, or -u<n>), so each
// Google account keeps its own tab and never moves another's.
func aistudioSlot(base string, cred Credential) string {
	if email := normalizeEmail(cred.AccountEmail); email != "" {
		sum := sha256.Sum256([]byte(email))
		return base + "-" + hex.EncodeToString(sum[:4])
	}
	if cred.AuthUser != nil && *cred.AuthUser > 0 {
		return fmt.Sprintf("%s-u%d", base, *cred.AuthUser)
	}
	return base
}

// aistudioOpenURL is the page OpenForUser opens for an AI Studio account: its library (where AI Studio asks for Drive
// access) under its own /u/<n>.
func (a *Adapter) aistudioOpenURL(credential string) string {
	return aistudioURL(a.aistudioTarget(credential).authUser, "library")
}
