package browser

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// What claude.ai answers its own pages, as read on 2026-12-12 from a signed-in Max account (no cookie or token is ever
// read or returned: every call is the page's own fetch with credentials "include"):
//   - GET /api/account: {uuid, display_name, full_name, …}; 401/403 signed out.
//   - GET /api/organizations: [{uuid, capabilities: ["chat", "claude_max", …], …}]; the account's claude.ai
//     organization is the one whose capabilities include "chat" (an API-console organization has "api" only).
//   - GET /api/organizations/<org>/usage: the plan's five_hour / seven_day windows (claudeQuota).
//   - /v1/code/... (Claude Code on the web and Cowork sessions) answers with the headers anthropic-version
//     2023-06-01, anthropic-beta ccr-byoc-2025-07-29, anthropic-client-feature ccr and x-organization-uuid <org>,
//     the ones the page sends itself.
//
// The three claude.ai entries (chat, Cowork, Claude Code) share one tab (NewClaudeGroup) and these helpers; Claude
// Duet keeps its own (sites.go).

const (
	claudeOrigin = duetOrigin
	// claudeComposerSel is claude.ai's chat and task composer (a tiptap ProseMirror editor).
	claudeComposerSel = `div.ProseMirror[contenteditable="true"]`
	// claudeCodeComposerSel is Claude Code on the web's prompt (data-testid code-prompt-input).
	claudeCodeComposerSel = `[data-testid="code-prompt-input"] div.ProseMirror[contenteditable="true"], div.ProseMirror[contenteditable="true"][aria-label="Prompt"]`
	claudeSendSel         = `button[data-testid="chat-input-send"], button[aria-label="Send message"], button[aria-label="Send"]`
	// claudeSendTimeout bounds a send or start: the composer, a model or repository picker and the read-back of the
	// owner's message, under the node runner's ~2 minute cap.
	claudeSendTimeout = 110 * time.Second
	// claudeCCRBeta is the anthropic-beta claude.ai's own pages send to /v1/code.
	claudeCCRBeta = "ccr-byoc-2025-07-29"
)

// claudePrelude defines, in a claude.ai page: __get(path) for /api (JSON, "auth" on 401/403, "http <status>"
// otherwise), __org() the claude.ai organization's uuid (capability "chat"), and __ccr(path, init) for /v1/code with
// the headers the page itself sends.
const claudePrelude = `
const __get = async (path, init) => {
  const r = await fetch(path, Object.assign({ credentials: "include" }, init || {}));
  if (r.status === 401 || r.status === 403) throw new Error("auth");
  if (r.status === 404) throw new Error("http 404");
  if (!r.ok) throw new Error("http " + r.status);
  const t = await r.text();
  return t ? JSON.parse(t) : {};
};
let __orgID = "";
const __org = async () => {
  if (__orgID) return __orgID;
  const orgs = await __get("/api/organizations");
  const list = Array.isArray(orgs) ? orgs.filter(o => o && o.uuid) : [];
  const chat = list.find(o => Array.isArray(o.capabilities) && o.capabilities.includes("chat"));
  if (!chat) throw new Error("auth");
  __orgID = chat.uuid;
  return __orgID;
};
const __ccr = async (path, init) => {
  const org = await __org();
  const headers = Object.assign({ "anthropic-version": "2023-06-01", "anthropic-beta": "` + claudeCCRBeta + `",
    "anthropic-client-feature": "ccr", "x-organization-uuid": org, "content-type": "application/json" }, (init && init.headers) || {});
  return __get(path, Object.assign({}, init || {}, { headers }));
};
`

// claudeStay is any signed-in claude.ai page: the API answers from all of them, so a read never moves the tab.
const claudeStay = duetStay

// claudeScript runs body in a claude.ai page (in page, async, with sitePrelude, claudePrelude and ARGS), mapping a
// thrown error to {error}; a sign-in page answers "auth".
func claudeScript(gotoURL string, args any, body string) string {
	return siteScript(gotoURL, claudeStay, args, fmt.Sprintf(`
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
`, sitePrelude, claudePrelude, body))
}

// claudeVerify is the signed-in claude.ai account, keyed by the computer as Claude Duet's is
// ("<provider>:<machine>"), so the entries Claude Duet adds as its siblings (provider.EntrySiblings) are the ones
// pairing them by hand gives.
func claudeVerify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	script := claudeScript(claudeOrigin+"/new", nil, `
    const acct = await __get("/api/account");
    if (!acct || !acct.uuid) throw new Error("auth");
    await __org();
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
	cred, _ := ParseCredential(credential)
	return provider.RemoteAccount{ExternalAccountID: a.site.Provider + ":" + cred.MachineID, Alias: strings.TrimSpace(r.Name)}, nil
}

// claudeReadQuota is the claude.ai plan's usage windows, the same for every entry of the login: the chat
// organization's /usage, found without reading any cookie.
func claudeReadQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	script := claudeScript(claudeOrigin+"/new", nil, `
    let org;
    try { org = await __org(); } catch (e) { if (String(e.message) === "http 429") throw e; return { unavailable: true }; }
    const r = await fetch("/api/organizations/" + encodeURIComponent(org) + "/usage", { credentials: "include" });
    if (r.status === 429) throw new Error("http 429");
    if (!r.ok) return { unavailable: true };
    const usage = await r.json().catch(() => null);
    if (usage && typeof usage === "object" && (usage.five_hour || usage.seven_day || usage.maple_sundial)) return { usage };
    return { unavailable: true };
`)
	return claudeQuota(ctx, a, credential, script)
}

// claudeError maps a claude.ai send or start script's error to a provider error, keeping cause (what the page showed)
// for the owner: "model unavailable" (the model asked for could not be selected, nothing was typed), "mode" (the page
// would not open the mode the entry starts in), "repo unavailable" (Claude Code could not select the repository or
// branch asked for), "not sent" (refused before anything left), else dotsError's codes.
func claudeError(msg, cause string) error {
	var pe *provider.Error
	switch msg {
	case "":
		return nil
	case "model unavailable":
		pe = &provider.Error{Code: provider.CodeModelUnavailable}
	case "mode", "repo unavailable":
		pe = &provider.Error{Code: provider.CodeTaskMode}
	case "not sent":
		pe = &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	default:
		if err, ok := dotsError(msg).(*provider.Error); ok {
			pe = err
		} else {
			return dotsError(msg)
		}
	}
	if cause = strings.TrimSpace(cause); cause != "" {
		pe.Cause = cause
	} else if msg == "repo unavailable" {
		pe.Cause = msg
	}
	return pe
}
