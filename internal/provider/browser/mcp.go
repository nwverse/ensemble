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
// the state of its switch), and a page the script does not recognize is reported as not read (every state unknown),
// never as "not configured" or "connected".

// siteMCPReader is a siteImpl whose service takes remote MCP servers: the page where its connectors are.
type siteMCPReader interface {
	// mcpSettingsPath is the connector settings page's path on the site's origin ("/customize/connectors").
	mcpSettingsPath() string
}

func (duetSite) mcpSettingsPath() string   { return "/customize/connectors" }
func (geminiSite) mcpSettingsPath() string { return "/apps" }
func (dotsSite) mcpSettingsPath() string   { return "/plugins" }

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

// mcpSettingsURL is the connector settings page for this credential (Gemini's under the account's /u/<n>).
func (a *Adapter) mcpSettingsURL(credential string) (string, bool) {
	r, ok := a.site.impl.(siteMCPReader)
	if !ok {
		return "", false
	}
	origin := siteOrigin(a.site.AppURL)
	if a.site.Provider == SiteGeminiTasks.Provider {
		return geminiOrigin + a.geminiTarget(credential).effectivePrefix(nil) + r.mcpSettingsPath(), true
	}
	return origin + r.mcpSettingsPath(), true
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

// OpenMCPSettings opens the connector settings page in the account's tab and brings it to the front.
func (a *Adapter) OpenMCPSettings(ctx context.Context, credential string) error {
	u, ok := a.mcpSettingsURL(credential)
	if !ok {
		return &provider.Error{Code: provider.CodeUnavailable}
	}
	return a.openURLForUser(ctx, credential, u)
}

// mcpScanJS reads the connector rows of the page it runs in (in-page; ARGS: markers, signedOut). It answers
// {signedIn, recognized, devMode, connectors: [{name, url, state, custom}]}.
const mcpScanJS = `
const __mcpScan = (ARGS) => {
  const norm = t => String(t || "").replace(/\s+/g, " ").trim();
  const href = String(location.href);
  if (/\/sorry\b|captcha|challenge/i.test(href) || document.querySelector('iframe[src*="recaptcha"], iframe[src*="challenges.cloudflare.com"]')) {
    return { error: "human check" };
  }
  const signedIn = !(ARGS.signedOut || []).some(s => href.includes(s));
  const all = norm(document.body ? document.body.innerText : "");
  const recognized = signedIn && (ARGS.markers || []).some(m => new RegExp(m, "i").test(all));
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
  return { signedIn, recognized, devMode, connectors: Array.from(rows.values()) };
};
`

type mcpScanAnswer struct {
	Error      string `json:"error"`
	SignedIn   bool   `json:"signedIn"`
	Recognized bool   `json:"recognized"`
	DevMode    *bool  `json:"devMode"`
	Connectors []struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		State  string `json:"state"`
		Custom bool   `json:"custom"`
	} `json:"connectors"`
}

// mcpMarkers are words the connector settings pages show (English and Chinese), by site.
var mcpMarkers = map[string][]string{
	"claude_duet":  {`connectors`, `连接器`, `add custom connector`},
	"gemini_tasks": {`connected apps`, `custom apps`, `已关联的应用`, `已连接的应用`, `connectors`, `连接器`},
	"dots":         {`plugins`, `插件`, `add custom mcp server`, `apps`, `应用`},
}

// RemoteMCPConnectors reads the account's connector settings page, read-only.
func (a *Adapter) RemoteMCPConnectors(ctx context.Context, credential string) (provider.MCPInventory, error) {
	u, ok := a.mcpSettingsURL(credential)
	if !ok {
		return provider.MCPInventory{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	args := map[string]any{"markers": mcpMarkers[a.site.Provider], "signedOut": a.site.SignedOutHosts}
	var script string
	if a.site.Provider == SiteGeminiTasks.Provider {
		script = geminiMCPScript(a.geminiTarget(credential), args)
	} else {
		script = siteScript(u, "", args, mcpScanJS+`
await page.waitForFunction((m) => {
  const t = String(document.body ? document.body.innerText : "");
  return m.some(x => new RegExp(x, "i").test(t));
}, ARGS.markers, { timeout: 12000 }).catch(() => {});
await page.waitForTimeout(800).catch(() => {});
return await page.evaluate(__mcpScan, ARGS);
`)
	}
	var ans mcpScanAnswer
	if err := a.run(ctx, credential, script, &ans); err != nil {
		return provider.MCPInventory{}, err
	}
	if ans.Error != "" {
		if a.site.Provider == SiteGeminiTasks.Provider {
			return provider.MCPInventory{}, geminiError(ans.Error)
		}
		return provider.MCPInventory{}, dotsError(ans.Error)
	}
	inv := provider.MCPInventory{SettingsURL: u, SignedIn: ans.SignedIn, Read: ans.SignedIn && ans.Recognized,
		DeveloperMode: ans.DevMode, Connectors: []provider.MCPConnector{}}
	if !ans.SignedIn {
		return provider.MCPInventory{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	for _, c := range ans.Connectors {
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
		inv.Connectors = append(inv.Connectors, provider.MCPConnector{Name: strings.TrimSpace(c.Name), URL: url, State: st, Custom: c.Custom})
	}
	return inv, nil
}

// geminiMCPScript reads the account's Connected Apps page (/u/<n>/apps), checking the signed-in account first as
// every Gemini read does.
func geminiMCPScript(target geminiAccountTarget, args map[string]any) string {
	args["targetEmail"] = target.email
	a, _ := json.Marshal(args)
	targetEmailJSON, _ := json.Marshal(target.email)
	return fmt.Sprintf(`
const ARGS = %s;
%s
%s
const __acct = await __ensureGeminiAccount(page, %s, %d, "/apps", false);
if (!__acct || __acct.error) return { error: (__acct && __acct.error) || "auth" };
await page.waitForFunction((m) => {
  const t = String(document.body ? document.body.innerText : "");
  return m.some(x => new RegExp(x, "i").test(t));
}, ARGS.markers, { timeout: 12000 }).catch(() => {});
await page.waitForTimeout(800).catch(() => {});
return await page.evaluate(__mcpScan, ARGS);
`, a, mcpScanJS, geminiEnsureAccountHelpersJS(), targetEmailJSON, target.authUser)
}
