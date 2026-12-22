package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
)

// Remote MCP connectors on the browser sites (provider/mcp.go has the why). Each site's connector settings page is
// read with the page's own cookies, read-only: the script looks, it never clicks, types or follows a sign-in. The
// pages (as documented on 2026-12-03, docs/remote-mcp.md):
//   - Claude (claude_duet): https://claude.ai/customize/connectors, each connector a row with Connect (not signed in)
//     or its menu / Disconnect (connected); custom ones marked Custom. Newer accounts are sent from there to
//     https://claude.ai/plugins (the list under /plugins/yours), which shows the same connectors beside plugins:
//     recognized as an alternative path, and read in turn when /customize/connectors is not recognized.
//   - Gemini (gemini_tasks): https://gemini.google.com/u/<n>/apps (Connected Apps, Custom apps), each app with Connect
//     or Unlink / a switch; newer accounts show the same list under /u/<n>/customize/connectors (Connectors), which
//     is recognized when /apps redirects there and read when /apps is not recognized.
//   - ChatGPT (dots): https://chatgpt.com/plugins, each plugin with Install / Connect or its details (Disconnect,
//     tool switches); developer mode reported when the page shows its switch.
// Those pages are not an API: their markup is read by what a person sees (row text and the label of its button or
// the state of its switch), and a page the script does not recognize (signed out, redirected elsewhere, a layout or
// language the markers do not cover) is reported as not read: every state unknown, never "not configured" or
// "connected".
//
// The read runs in a temporary page of the account's task space (task.newPage), as Gemini's usage read does, so the
// account's own tab (where a send may be waiting for its answer) is not navigated. A browser without temporary
// pages (a single-tab or headless backend) reads in the account's own tab only when that tab is idle: no send or read
// in it, no answer still being written (busy) and not open for the owner (userOpen); the tab is then closed
// (task.finish({keep: []})) so the next read starts fresh. A tab in use is never navigated: the read answers
// probe_reason=browser_busy instead.
//
// Every read that does not recognize the page says why (provider.MCPProbe*) and, when it reached a page, its
// pathname without query string or fragment (provider.SanitizeProbePath), so "unknown" is never silent.

// siteMCPReader is a siteImpl whose service takes remote MCP servers: the page where its connectors are.
type siteMCPReader interface {
	// mcpSettingsPath is the connector settings page's path on the site's origin ("/customize/connectors").
	mcpSettingsPath() string
	// mcpAltPaths are other paths the same list lives under (a newer or older layout): recognized when the
	// settings page redirects there, and read in turn when the settings page itself is not recognized.
	mcpAltPaths() []string
	// mcpSignedInJS is an in-page expression (a Promise of a boolean) saying the site's own session is signed in.
	mcpSignedInJS() string
}

func (duetSite) mcpSettingsPath() string   { return "/customize/connectors" }
func (geminiSite) mcpSettingsPath() string { return "/apps" }
func (dotsSite) mcpSettingsPath() string   { return "/plugins" }

func (duetSite) mcpAltPaths() []string {
	return []string{"/plugins", "/plugins/yours", "/settings/connectors"}
}
func (geminiSite) mcpAltPaths() []string { return []string{"/customize/connectors"} }
func (dotsSite) mcpAltPaths() []string   { return nil }

// claude.ai answers 401/403 to /api/organizations when signed out (duet_repos.go's __org).
func (duetSite) mcpSignedInJS() string {
	return `fetch("/api/organizations", { credentials: "include" }).then(r => r.status !== 401 && r.status !== 403).catch(() => true)`
}

// The Gemini account is checked by __ensureGeminiAccount before the page is read.
func (geminiSite) mcpSignedInJS() string { return `Promise.resolve(true)` }

// chatgpt.com's session (dotsPrelude's __session): a signed-out page stays on chatgpt.com.
func (dotsSite) mcpSignedInJS() string {
	return `fetch("/api/auth/session", { credentials: "include" }).then(r => r.ok ? r.json() : {}).then(s => !!(s && s.user)).catch(() => false)`
}

var (
	_ provider.MCPConnectorReader = (*Adapter)(nil)
	_ provider.MCPSettingsOpener  = (*Adapter)(nil)
)

// RemoteMCP is what this site's service offers for remote MCP servers; Level "" for a site without connectors (the
// matrix then answers, provider.RemoteMCPOf).
func (a *Adapter) RemoteMCP() provider.MCPSupport {
	if _, ok := a.site.impl.(siteMCPReader); !ok {
		return provider.MCPSupport{}
	}
	return provider.MCPSupportFor(a.site.Provider)
}

// mcpSettingsURL is the connector settings page under prefix (Gemini's /u/<n>; "" elsewhere).
func (a *Adapter) mcpSettingsURL(prefix string) (string, bool) {
	r, ok := a.site.impl.(siteMCPReader)
	if !ok {
		return "", false
	}
	if a.site.Provider == SiteGeminiTasks.Provider {
		return geminiOrigin + prefix + r.mcpSettingsPath(), true
	}
	return siteOrigin(a.site.AppURL) + r.mcpSettingsPath(), true
}

// siteOrigin is u's scheme and host.
func siteOrigin(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		if j := strings.Index(u[i+3:], "/"); j >= 0 {
			return u[:i+3+j]
		}
	}
	return strings.TrimRight(u, "/")
}

// OpenMCPSettings opens the connector settings page in the account's tab and brings it to the front. On Gemini the
// account is found by its e-mail first (its /u/<n> may have moved), the tab is left alone while it is still writing
// an answer, and another Google account is never opened in its place.
func (a *Adapter) OpenMCPSettings(ctx context.Context, credential string) error {
	if _, ok := a.site.impl.(siteMCPReader); !ok {
		return &provider.Error{Code: provider.CodeUnavailable}
	}
	if a.site.Provider != SiteGeminiTasks.Provider {
		u, _ := a.mcpSettingsURL("")
		return a.openURLForUser(ctx, credential, u)
	}
	target := a.geminiTarget(credential)
	emailJSON, _ := json.Marshal(target.wantEmail())
	out, err := a.openScriptForUser(ctx, credential, fmt.Sprintf(`
%s
const __busyNow = await page.evaluate((stop) => location.hostname === "gemini.google.com" && !!document.querySelector(stop), %q).catch(() => false);
if (__busyNow) return { error: "busy" };
const __acct = await __ensureGeminiAccount(page, %s, %d, "/apps", false);
if (!__acct || __acct.error) return { error: (__acct && __acct.error) || "auth" };
if (typeof page.bringToFront === "function") {
  await page.bringToFront().catch(() => {});
}
return { opened: true, prefix: __acct.prefix || "" };
`, geminiEnsureAccountHelpersJS(), geminiStopSel, emailJSON, target.authUser))
	if err != nil {
		return err
	}
	var ans struct {
		Error  string `json:"error"`
		Opened bool   `json:"opened"`
	}
	if json.Unmarshal([]byte(out), &ans) != nil || (!ans.Opened && ans.Error == "") {
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	if ans.Error == "busy" {
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	if ans.Error != "" {
		return geminiError(ans.Error)
	}
	return nil
}

// mcpScanJS reads the connector rows of the page it runs in (in-page; ARGS: markers, paths). It answers
// {recognized, onPath, path, loading, devMode, connectors: [{name, url, state, custom}]} or {error: "human check"}.
// path is location.pathname only: never the query string or fragment, which may carry a token.
const mcpScanJS = `
const __mcpScan = (ARGS) => {
  const norm = t => String(t || "").replace(/\s+/g, " ").trim();
  const href = String(location.href);
  const app = !!document.querySelector('main, [role="main"], nav');
  if (/\/sorry\b|captcha/i.test(href) || document.querySelector('#challenge-form, #challenge-stage') ||
      (!app && document.querySelector('iframe[src*="challenges.cloudflare.com"], iframe[src*="recaptcha"]'))) {
    return { error: "human check" };
  }
  const all = norm(document.body ? document.body.innerText : "");
  const path = String(location.pathname || "");
  const bare = path.replace(/^\/u\/\d+/, "");
  const paths = (ARGS.paths && ARGS.paths.length) ? ARGS.paths : (ARGS.path ? [ARGS.path] : []);
  const onPath = !paths.length || paths.some(p => bare === p || bare.startsWith(p + "/") || bare.startsWith(p + "?"));
  const recognized = onPath && (ARGS.markers || []).some(m => new RegExp(m, "i").test(all));
  const loading = String(document.readyState || "") === "loading";
  const connected = /^(disconnect|断开连接|断开|取消关联|unlink|connected|已连接|manage|管理|configure|配置|remove|移除|uninstall|卸载|installed|已安装|open|打开)$/i;
  const needs = /^(connect|连接|sign in|登录|log in|authorize|授权|reconnect|重新连接|install|安装|link|关联|继续连接|continue)$/i;
  // Newer labels (Gemini's Connectors list, Claude's /customize/connectors): "linked" / "enabled", "set up", and "enable" (added but switched off).
  const connectedMore = /^(linked|enabled|\u5df2\u5173\u8054|\u5df2\u542f\u7528)$/i;
  const needsMore = /^(set up|\u53bb\u8fde\u63a5)$/i;
  const disabledMore = /^(enable|\u542f\u7528)$/i;
  const rank = { needs_oauth: 3, disabled: 2, connected: 1 };
  const rows = new Map();
  let devMode = null;
  const controls = document.querySelectorAll('button, a[role="button"], [role="switch"], [aria-checked]');
  for (const el of controls) {
    if (rows.size >= 60) break;
    const shown = norm(el.innerText || el.textContent || "");
    const label = norm(el.getAttribute("aria-label") || shown);
    const sw = el.getAttribute("role") === "switch" || el.getAttribute("aria-checked") !== null;
    let state = "";
    if (sw) {
      state = el.getAttribute("aria-checked") === "true" ? "connected" : "disabled";
    } else if (connected.test(label) || connectedMore.test(label)) {
      state = "connected";
    } else if (needs.test(label) || needsMore.test(label)) {
      state = "needs_oauth";
    } else if (disabledMore.test(label)) {
      state = "disabled";
    }
    if (!state) continue;
    let row = el.parentElement;
    let text = "";
    for (let depth = 0; row && depth < 6; depth++, row = row.parentElement) {
      text = norm(row.innerText || row.textContent || "");
      if (text.length > shown.length + 1) break;
    }
    if (!row || text.length > 400 || text.length <= shown.length) continue;
    if (sw && /developer mode|开发者模式/i.test(text)) {
      devMode = el.getAttribute("aria-checked") === "true";
      continue;
    }
    // A switch's aria-label is often the app's own name: keep that line as the row's name.
    const lines = String(row.innerText || "").split("\n").map(norm).filter(l => l && l !== shown && (sw || l !== label));
    const name = (lines[0] || "").slice(0, 80);
    if (!name || /^(connectors|connected apps|custom apps|plugins|apps|连接器|已关联的应用|\u5173\u8054\u5e94\u7528|\u81ea\u5b9a\u4e49|插件|应用)$/i.test(name)) continue;
    if (/^(custom connectors|browse connectors|your plugins|browse plugins|apps (and|&) connectors|\u5df2\u8fde\u63a5\u7684\u5e94\u7528|\u81ea\u5b9a\u4e49\u5e94\u7528|\u81ea\u5b9a\u4e49\u8fde\u63a5\u5668)$/i.test(name)) continue;
    const m = text.match(/https:\/\/[^\s"'<>]+/);
    const prev = rows.get(name);
    const c = { name, url: m ? m[0] : "", state, custom: /custom|自定义|自訂|mcp/i.test(text) };
    if (!prev || rank[state] > rank[prev.state]) rows.set(name, c);
  }
  return { recognized, onPath, path, loading, devMode, connectors: Array.from(rows.values()) };
};
`

// mcpBusySel is an answer still being written in the account's own tab, on any of the sites with connectors (Gemini's
// stop button, Claude's and ChatGPT's stop / streaming markers): the main-tab fallback never navigates under it.
const mcpBusySel = geminiStopSel + `, button[aria-label="Stop" i], button[aria-label="Stop generating" i], ` +
	`button[aria-label="Stop streaming" i], button[data-testid="stop-button"], [data-is-streaming="true"]`

type mcpScanAnswer struct {
	Error       string `json:"error"`
	Unavailable bool   `json:"unavailable"`
	ProbeReason string `json:"probeReason"`
	SignedIn    bool   `json:"signedIn"`
	Recognized  bool   `json:"recognized"`
	OnPath      bool   `json:"onPath"`
	Path        string `json:"path"`
	Loading     bool   `json:"loading"`
	MainTab     bool   `json:"mainTab"`
	DevMode     *bool  `json:"devMode"`
	Prefix      string `json:"prefix"`
	Connectors  []struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		State  string `json:"state"`
		Custom bool   `json:"custom"`
	} `json:"connectors"`
}

// mcpMarkers are words the connector settings pages show (English and Chinese), by site: specific to those pages,
// so a home page or a sidebar does not pass for them. A marker only counts on one of the site's settings paths.
var mcpMarkers = map[string][]string{
	"claude_duet":  {`add custom connector`, `custom connector`, `connectors`, `连接器`},
	"gemini_tasks": {`connected apps`, `custom apps`, `已关联的应用`, `已连接的应用`, `自定义应用`},
	"dots":         {`add custom mcp server`, `custom mcp`, `plugins`, `插件`},
}

// mcpMoreMarkers are the newer layouts' words (Claude's "Browse connectors" and its /plugins page; Gemini's
// Connectors list under /customize/connectors), Chinese written as \u escapes the in-page RegExp reads.
var mcpMoreMarkers = map[string][]string{
	"claude_duet":  {`browse connectors`, `your plugins`, `browse plugins`, `plugins`, `\u63d2\u4ef6`},
	"gemini_tasks": {`apps (and|&) connectors`, `connectors`, `\u8fde\u63a5\u5668`, `\u5173\u8054\u5e94\u7528`},
}

// mcpMarkersFor is every marker of provider's connector settings pages.
func mcpMarkersFor(providerName string) []string {
	return append(append([]string{}, mcpMarkers[providerName]...), mcpMoreMarkers[providerName]...)
}

// mcpReadScript is the read: a temporary page (or, with mainTab, the account's own idle tab), the settings page in it
// (Gemini's found by the account's e-mail), the site's sign-in checked, the rows scanned (the alternative path read
// when the settings page is not recognized), the page closed. Without temporary pages and without mainTab it answers
// {probeReason: "no_temp_page"} and touches nothing.
func (a *Adapter) mcpReadScript(credential string, r siteMCPReader, mainTab bool) string {
	gemini := a.site.Provider == SiteGeminiTasks.Provider
	u, _ := a.mcpSettingsURL("")
	paths := append([]string{r.mcpSettingsPath()}, r.mcpAltPaths()...)
	origin := siteOrigin(a.site.AppURL)
	if gemini {
		origin = geminiOrigin
	}
	// The alternative paths read in turn: each one not under an earlier one (a page under /plugins is reached from
	// /plugins itself).
	var alts []string
	for _, p := range r.mcpAltPaths() {
		under := false
		for _, q := range append([]string{r.mcpSettingsPath()}, alts...) {
			if strings.HasPrefix(p, q+"/") {
				under = true
			}
		}
		if !under {
			alts = append(alts, p)
		}
	}
	alt := ""
	if len(alts) > 0 {
		alt = alts[0]
	}
	args := map[string]any{"url": u, "path": r.mcpSettingsPath(), "paths": paths, "origin": origin, "altPath": alt, "altPaths": alts,
		"markers": mcpMarkersFor(a.site.Provider), "mainTab": mainTab, "busySel": mcpBusySel}
	open := `
    await qp.goto(ARGS.url);
    await qp.waitForLoadState("domcontentloaded").catch(() => {});
`
	helpers := ""
	if gemini {
		target := a.geminiTarget(credential)
		args["targetEmail"], args["authUser"] = target.wantEmail(), target.authUser
		helpers = geminiEnsureAccountHelpersJS()
		open = `
    const acct = await __ensureGeminiAccount(qp, ARGS.targetEmail, ARGS.authUser, ARGS.path, false);
    if (!acct || acct.error) { out = { error: (acct && acct.error) || "auth" }; return; }
    prefix = acct.prefix || "";
`
	}
	a2, _ := json.Marshal(args)
	return fmt.Sprintf(`
const ARGS = %s;
const __hasTemp = typeof task !== "undefined" && !!task && typeof task.newPage === "function";
if (!__hasTemp && (!ARGS.mainTab || typeof page === "undefined" || !page)) {
  return { probeReason: "no_temp_page", tabUntouched: true };
}
if (!__hasTemp) {
  // The account's own tab: only when nothing is being written in it. Never navigate under an answer.
  const __busyNow = await page.evaluate((sel) => !!document.querySelector(sel), ARGS.busySel).catch(() => true);
  if (__busyNow) return { probeReason: "browser_busy", busy: true };
}
%s
%s
const qp = __hasTemp ? await task.newPage() : page;
let out = { probeReason: "browser_error" };
let prefix = "";
try {
  await (async () => {
%s
    const signedIn = await qp.evaluate(() => %s).catch(() => true);
    if (!signedIn) { out = { signedIn: false }; return; }
    const look = async () => {
      await qp.waitForFunction((m) => {
        const t = String(document.body ? document.body.innerText : "");
        return m.some(x => new RegExp(x, "i").test(t));
      }, ARGS.markers, { timeout: 12000 }).catch(() => {});
      await new Promise(r => setTimeout(r, 800));
      return await qp.evaluate(__mcpScan, ARGS);
    };
    let scan = await look();
    const tried = [];
    for (const alt of (ARGS.altPaths || (ARGS.altPath ? [ARGS.altPath] : []))) {
      if (!scan || scan.error || scan.recognized) break;
      const at = String(scan.path || "").replace(/^\/u\/\d+/, "");
      if (scan.onPath && (at === alt || at.startsWith(alt + "/"))) continue;
      if (tried.includes(alt)) continue;
      tried.push(alt);
      await qp.goto(ARGS.origin + prefix + alt);
      await qp.waitForLoadState("domcontentloaded").catch(() => {});
      scan = await look();
    }
    out = scan && scan.error ? scan : { ...(scan || {}), signedIn: true, prefix };
  })();
} finally {
  if (__hasTemp) {
    await qp.close();
    out.tabUntouched = true;
  } else if (out.signedIn === false || out.error || out.busy) {
    out.busy = true;
  } else if (typeof task !== "undefined" && task && typeof task.finish === "function") {
    try {
      const ack = await task.finish({ keep: [] });
      if (ack === false || ack?.tabClosed === false || ack?.ok === false) out.tabCloseFailed = true;
      else out.tabRecycled = true;
    } catch (e) { out.tabCloseFailed = true; }
  } else { out.tabCloseFailed = true; }
}
out.mainTab = !__hasTemp;
return out;
`, a2, mcpScanJS, helpers, open, r.mcpSignedInJS())
}

// RemoteMCPConnectors reads the account's connector settings page, read-only, in a temporary page; in a browser
// without temporary pages, in the account's own tab when it is idle (and closes that tab afterwards). A page not
// read says why (MCPInventory.ProbeReason).
func (a *Adapter) RemoteMCPConnectors(ctx context.Context, credential string) (provider.MCPInventory, error) {
	r, ok := a.site.impl.(siteMCPReader)
	if !ok {
		return provider.MCPInventory{ProbeReason: provider.MCPProbeUnsupported}, &provider.Error{Code: provider.CodeUnavailable}
	}
	var ans mcpScanAnswer
	if err := a.run(ctx, credential, a.mcpReadScript(credential, r, false), &ans); err != nil {
		return provider.MCPInventory{ProbeReason: mcpProbeReasonOfError(ctx, err)}, err
	}
	if ans.ProbeReason == provider.MCPProbeNoTempPage {
		// No temporary pages: read in the account's own tab, only if nothing is using it.
		ans = mcpScanAnswer{}
		err := a.runMainProbe(ctx, credential, a.mcpReadScript(credential, r, true), &ans)
		if errors.Is(err, errMainTabInUse) {
			ans = mcpScanAnswer{ProbeReason: provider.MCPProbeBrowserBusy}
		} else if err != nil {
			return provider.MCPInventory{ProbeReason: mcpProbeReasonOfError(ctx, err)}, err
		}
	}
	if ans.Error != "" {
		var err error
		if a.site.Provider == SiteGeminiTasks.Provider {
			err = geminiError(ans.Error)
		} else {
			err = dotsError(ans.Error)
		}
		return provider.MCPInventory{ProbeReason: mcpProbeReasonOfError(ctx, err)}, err
	}
	prefix := ans.Prefix
	if prefix == "" && a.site.Provider == SiteGeminiTasks.Provider {
		prefix = a.geminiTarget(credential).effectivePrefix(nil)
	}
	u, _ := a.mcpSettingsURL(prefix)
	if reason := ans.ProbeReason; reason != "" && reason != provider.MCPProbeBrowserError {
		// Nothing was read (no temporary page, or the account's tab in use): the tab was not moved.
		return provider.MCPInventory{SettingsURL: u, SignedIn: true, Connectors: []provider.MCPConnector{}, ProbeReason: reason}, nil
	}
	if ans.Unavailable {
		// An older answer for a browser without temporary pages.
		return provider.MCPInventory{SettingsURL: u, SignedIn: true, Connectors: []provider.MCPConnector{},
			ProbeReason: provider.MCPProbeNoTempPage}, nil
	}
	if !ans.SignedIn {
		if ans.ProbeReason == provider.MCPProbeBrowserError {
			return provider.MCPInventory{SettingsURL: u, ProbeReason: provider.MCPProbeBrowserError},
				&provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
		}
		return provider.MCPInventory{ProbeReason: provider.MCPProbeSignedOut}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	inv := provider.MCPInventory{SettingsURL: u, SignedIn: true, Read: ans.Recognized, DeveloperMode: ans.DevMode,
		Connectors: []provider.MCPConnector{}, ProbePath: provider.SanitizeProbePath(ans.Path)}
	if !inv.Read {
		inv.ProbeReason = mcpUnreadReason(ans)
		return inv, nil
	}
	for _, c := range ans.Connectors {
		name := provider.CleanConnectorName(c.Name)
		if name == "" {
			continue
		}
		st := provider.MCPConnectorState(c.State)
		switch st {
		case provider.MCPConnected, provider.MCPNeedsOAuth, provider.MCPDisabled:
		default:
			st = provider.MCPUnknown
		}
		url := ""
		if cu, _, ok := provider.CanonicalMCPURL(c.URL); ok {
			url = cu
		}
		inv.Connectors = append(inv.Connectors, provider.MCPConnector{Name: name, URL: url, State: st, Custom: c.Custom || url != ""})
	}
	return inv, nil
}

// mcpUnreadReason is why a page that was reached was not recognized: it ended elsewhere (redirected), it was still
// loading (timeout), or it was on the settings path without any of its markers (unrecognized_page). An answer
// without a path (an older script) counts as unrecognized.
func mcpUnreadReason(ans mcpScanAnswer) string {
	switch {
	case ans.Path != "" && !ans.OnPath:
		return provider.MCPProbeRedirected
	case ans.Loading:
		return provider.MCPProbeTimeout
	default:
		return provider.MCPProbeUnrecognized
	}
}

// mcpProbeReasonOfError is the probe reason for a read that failed.
func mcpProbeReasonOfError(ctx context.Context, err error) string {
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return provider.MCPProbeTimeout
	}
	return provider.MCPProbeReasonOfCode(provider.CodeOf(err))
}
