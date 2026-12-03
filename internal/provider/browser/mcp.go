package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
)

// Remote MCP connectors on the browser sites (provider/mcp.go has the why). Each site's connector settings page is
// read with the page's own cookies, read-only: the script looks, it never clicks, types or follows a sign-in. The
// pages (as documented on 2026-12-03, docs/remote-mcp.md):
//   - Claude (claude_duet): https://claude.ai/customize/connectors, each connector a row with Connect (not signed in)
//     or its menu / Disconnect (connected); custom ones marked Custom.
//   - Gemini (gemini_tasks): https://gemini.google.com/u/<n>/apps (Connected Apps, Custom apps), each app with Connect
//     or Unlink / a switch.
//   - ChatGPT (dots): https://chatgpt.com/plugins, each plugin with Install / Connect or its details (Disconnect,
//     tool switches); developer mode reported when the page shows its switch.
// Those pages are not an API: their markup is read by what a person sees (row text and the label of its button or
// the state of its switch), and a page the script does not recognize (signed out, redirected elsewhere, a layout or
// language the markers do not cover) is reported as not read: every state unknown, never "not configured" or
// "connected".
//
// The read runs in a temporary page of the account's task space (task.newPage), as Gemini's usage read does, so the
// account's own tab — where a send may be waiting for its answer — is never navigated. A browser without temporary
// pages answers "not read" rather than moving that tab.

// siteMCPReader is a siteImpl whose service takes remote MCP servers: the page where its connectors are.
type siteMCPReader interface {
	// mcpSettingsPath is the connector settings page's path on the site's origin ("/customize/connectors").
	mcpSettingsPath() string
	// mcpSignedInJS is an in-page expression (a Promise of a boolean) saying the site's own session is signed in.
	mcpSignedInJS() string
}

func (duetSite) mcpSettingsPath() string   { return "/customize/connectors" }
func (geminiSite) mcpSettingsPath() string { return "/apps" }
func (dotsSite) mcpSettingsPath() string   { return "/plugins" }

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

// mcpScanJS reads the connector rows of the page it runs in (in-page; ARGS: markers, path). It answers
// {recognized, devMode, connectors: [{name, url, state, custom}]} or {error: "human check"}.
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
  const onPath = !ARGS.path || String(location.pathname || "").replace(/^\/u\/\d+/, "").startsWith(ARGS.path);
  const recognized = onPath && (ARGS.markers || []).some(m => new RegExp(m, "i").test(all));
  const connected = /^(disconnect|断开连接|断开|取消关联|unlink|connected|已连接|manage|管理|configure|配置|remove|移除|uninstall|卸载|installed|已安装|open|打开)$/i;
  const needs = /^(connect|连接|sign in|登录|log in|authorize|授权|reconnect|重新连接|install|安装|link|关联|继续连接|continue)$/i;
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
    } else if (connected.test(label)) {
      state = "connected";
    } else if (needs.test(label)) {
      state = "needs_oauth";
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
    const lines = String(row.innerText || "").split("\n").map(norm).filter(l => l && l !== label && l !== shown);
    const name = (lines[0] || "").slice(0, 80);
    if (!name || /^(connectors|connected apps|custom apps|plugins|apps|连接器|已关联的应用|插件|应用)$/i.test(name)) continue;
    const m = text.match(/https:\/\/[^\s"'<>]+/);
    const prev = rows.get(name);
    const c = { name, url: m ? m[0] : "", state, custom: /custom|自定义|自訂|mcp/i.test(text) };
    if (!prev || rank[state] > rank[prev.state]) rows.set(name, c);
  }
  return { recognized, devMode, connectors: Array.from(rows.values()) };
};
`

type mcpScanAnswer struct {
	Error       string `json:"error"`
	Unavailable bool   `json:"unavailable"`
	SignedIn    bool   `json:"signedIn"`
	Recognized  bool   `json:"recognized"`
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
// so a home page or a sidebar does not pass for them.
var mcpMarkers = map[string][]string{
	"claude_duet":  {`add custom connector`, `custom connector`, `connectors`, `连接器`},
	"gemini_tasks": {`connected apps`, `custom apps`, `已关联的应用`, `已连接的应用`, `自定义应用`},
	"dots":         {`add custom mcp server`, `custom mcp`, `plugins`, `插件`},
}

// mcpReadScript is the read: a temporary page, the settings page in it (Gemini's found by the account's e-mail), the
// site's sign-in checked, the rows scanned, the page closed.
func (a *Adapter) mcpReadScript(credential string, r siteMCPReader) string {
	gemini := a.site.Provider == SiteGeminiTasks.Provider
	u, _ := a.mcpSettingsURL("")
	args := map[string]any{"url": u, "path": r.mcpSettingsPath(), "markers": mcpMarkers[a.site.Provider]}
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
if (typeof task === "undefined" || !task || typeof task.newPage !== "function") {
  return { unavailable: true };
}
%s
%s
const qp = await task.newPage();
let out = { unavailable: true };
let prefix = "";
try {
  await (async () => {
%s
    const signedIn = await qp.evaluate(() => %s).catch(() => true);
    if (!signedIn) { out = { signedIn: false }; return; }
    await qp.waitForFunction((m) => {
      const t = String(document.body ? document.body.innerText : "");
      return m.some(x => new RegExp(x, "i").test(t));
    }, ARGS.markers, { timeout: 12000 }).catch(() => {});
    await new Promise(r => setTimeout(r, 800));
    const scan = await qp.evaluate(__mcpScan, ARGS);
    out = scan && scan.error ? scan : { ...(scan || {}), signedIn: true, prefix };
  })();
} finally {
  await qp.close().catch(() => {});
}
return out;
`, a2, mcpScanJS, helpers, open, r.mcpSignedInJS())
}

// RemoteMCPConnectors reads the account's connector settings page, read-only, in a temporary page.
func (a *Adapter) RemoteMCPConnectors(ctx context.Context, credential string) (provider.MCPInventory, error) {
	r, ok := a.site.impl.(siteMCPReader)
	if !ok {
		return provider.MCPInventory{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	var ans mcpScanAnswer
	if err := a.run(ctx, credential, a.mcpReadScript(credential, r), &ans); err != nil {
		return provider.MCPInventory{}, err
	}
	if ans.Error != "" {
		if a.site.Provider == SiteGeminiTasks.Provider {
			return provider.MCPInventory{}, geminiError(ans.Error)
		}
		return provider.MCPInventory{}, dotsError(ans.Error)
	}
	prefix := ans.Prefix
	if prefix == "" && a.site.Provider == SiteGeminiTasks.Provider {
		prefix = a.geminiTarget(credential).effectivePrefix(nil)
	}
	u, _ := a.mcpSettingsURL(prefix)
	if ans.Unavailable {
		// No temporary page here: nothing was read rather than moving the account's own tab.
		return provider.MCPInventory{SettingsURL: u, SignedIn: true, Connectors: []provider.MCPConnector{}}, nil
	}
	if !ans.SignedIn {
		return provider.MCPInventory{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	inv := provider.MCPInventory{SettingsURL: u, SignedIn: true, Read: ans.Recognized, DeveloperMode: ans.DevMode,
		Connectors: []provider.MCPConnector{}}
	if !inv.Read {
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
