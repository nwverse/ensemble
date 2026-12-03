package browser

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

func mcpAnswer(v any) func(RunRequest) (RunResult, error) {
	return func(RunRequest) (RunResult, error) {
		b, _ := json.Marshal(v)
		return RunResult{Backend: "ego", Output: string(b)}, nil
	}
}

func TestRemoteMCPConnectorsReadsSettingsPage(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{name: "persona-hub", answer: mcpAnswer(map[string]any{"signedIn": true, "recognized": true,
		"connectors": []map[string]any{
			{"name": "GitHub", "url": "https://api.githubcopilot.com/mcp/", "state": "needs_oauth", "custom": true},
			{"name": "Linear", "url": "", "state": "connected"},
			{"name": "Odd", "url": "javascript:alert(1)", "state": "weird"},
		}})}
	a := New(SiteClaudeDuet, fd)
	if s := a.RemoteMCP(); s.Level != provider.MCPSupported || s.Provider != "claude_duet" {
		t.Fatalf("support %+v", s)
	}
	inv, err := a.RemoteMCPConnectors(ctx, cred)
	if err != nil {
		t.Fatal(err)
	}
	if !inv.Read || inv.SettingsURL != "https://claude.ai/customize/connectors" || len(inv.Connectors) != 3 {
		t.Fatalf("inv %+v", inv)
	}
	if st := inv.StateOf(provider.GitHubMCP()); st != provider.MCPNeedsOAuth {
		t.Fatalf("github %s", st)
	}
	if inv.Connectors[2].State != provider.MCPUnknown || inv.Connectors[2].URL != "" {
		t.Fatalf("an unknown state or a bad URL passed through: %+v", inv.Connectors[2])
	}
	script := fd.gotReqs[0].Script
	if !strings.Contains(script, `"url":"https://claude.ai/customize/connectors"`) || !strings.Contains(script, "__mcpScan") ||
		!strings.Contains(script, "task.newPage()") || !strings.Contains(script, "qp.close()") || strings.Contains(script, "page.goto(") {
		t.Fatalf("script does not open the settings page:\n%s", script)
	}
	// Read-only: the scan never clicks, types or fills anything.
	for _, w := range []string{".click(", ".fill(", ".type(", "keyboard", "dispatchEvent"} {
		if strings.Contains(script, w) {
			t.Fatalf("the read script contains %q", w)
		}
	}

	// Not recognized: read is false, so nothing is called not configured.
	fd.answer = mcpAnswer(map[string]any{"signedIn": true, "recognized": false, "connectors": []any{}})
	inv, err = a.RemoteMCPConnectors(ctx, cred)
	if err != nil || inv.Read || inv.StateOf(provider.GitHubMCP()) != provider.MCPUnknown {
		t.Fatalf("unrecognized %+v %v", inv, err)
	}
	// Rows scraped from an unrecognized page are dropped, even a connected GitHub one.
	fd.answer = mcpAnswer(map[string]any{"signedIn": true, "recognized": false, "connectors": []map[string]any{{"name": "GitHub", "state": "connected", "custom": true}}})
	if inv, err = a.RemoteMCPConnectors(ctx, cred); err != nil || inv.Read || len(inv.Connectors) != 0 {
		t.Fatalf("unrecognized rows kept %+v %v", inv, err)
	}
	// A browser without temporary pages: nothing read, the account's tab untouched.
	fd.answer = mcpAnswer(map[string]any{"unavailable": true})
	if inv, err = a.RemoteMCPConnectors(ctx, cred); err != nil || inv.Read || inv.SettingsURL == "" {
		t.Fatalf("unavailable %+v %v", inv, err)
	}
	fd.answer = mcpAnswer(map[string]any{"signedIn": false})
	if _, err := a.RemoteMCPConnectors(ctx, cred); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Fatalf("signed out: %v", err)
	}
	fd.answer = mcpAnswer(map[string]any{"error": "human check"})
	if _, err := a.RemoteMCPConnectors(ctx, cred); provider.CodeOf(err) != provider.CodeHumanCheck {
		t.Fatalf("human check: %v", err)
	}

	// ChatGPT reads /plugins; Muse has no connectors at all.
	fd.gotReqs = nil
	fd.answer = mcpAnswer(map[string]any{"signedIn": true, "recognized": true, "devMode": true, "connectors": []any{}})
	inv, err = New(SiteDots, fd).RemoteMCPConnectors(ctx, cred)
	if err != nil || inv.SettingsURL != "https://chatgpt.com/plugins" || inv.DeveloperMode == nil || !*inv.DeveloperMode ||
		inv.StateOf(provider.GitHubMCP()) != provider.MCPNotConfigured {
		t.Fatalf("dots %+v %v", inv, err)
	}
	muse := New(SiteMuse, fd)
	if muse.RemoteMCP().Level != "" || provider.RemoteMCPOf(muse).Level != provider.MCPUnsupported {
		t.Fatalf("muse %+v", provider.RemoteMCPOf(muse))
	}
	if _, err := muse.RemoteMCPConnectors(ctx, cred); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Fatalf("muse read: %v", err)
	}
	if err := muse.OpenMCPSettings(ctx, cred); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Fatalf("muse open: %v", err)
	}
}

func TestRemoteMCPGeminiStaysOnItsAccount(t *testing.T) {
	ctx := context.Background()
	auth1 := 1
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "rowan@example.com", AuthUser: &auth1})
	fd := &fakeDriver{name: "persona-hub", answer: mcpAnswer(map[string]any{"signedIn": true, "recognized": true, "prefix": "/u/2",
		"connectors": []map[string]any{{"name": "GitHub MCP", "state": "connected", "custom": true}}})}
	a := New(SiteGeminiTasks, fd)
	inv, err := a.RemoteMCPConnectors(ctx, cred)
	// The account moved to /u/2: the link handed out is where it was found, not the stored index.
	if err != nil || inv.SettingsURL != "https://gemini.google.com/u/2/apps" || inv.StateOf(provider.GitHubMCP()) != provider.MCPConnected {
		t.Fatalf("gemini %+v %v", inv, err)
	}
	script := fd.gotReqs[0].Script
	if !strings.Contains(script, `__ensureGeminiAccount(qp, ARGS.targetEmail, ARGS.authUser, ARGS.path, false)`) ||
		!strings.Contains(script, `"targetEmail":"rowan@example.com"`) || !strings.Contains(script, "task.newPage()") {
		t.Fatalf("gemini script does not pin the account in a temporary page:\n%s", script)
	}
	fd.answer = mcpAnswer(map[string]any{"error": "account mismatch"})
	if _, err := a.RemoteMCPConnectors(ctx, cred); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Fatalf("another account: %v", err)
	}
	fd.gotReqs = nil
	fd.answer = mcpAnswer(map[string]any{"opened": true})
	if err := a.OpenMCPSettings(ctx, cred); err != nil {
		t.Fatal(err)
	}
	if s := fd.gotReqs[0].Script; !strings.Contains(s, `__ensureGeminiAccount(page, "rowan@example.com", 1, "/apps", false)`) ||
		!strings.Contains(s, "bringToFront") || !strings.Contains(s, `return { error: "busy" }`) {
		t.Fatalf("open script:\n%s", s)
	}
	for ans, code := range map[string]string{"busy": provider.CodeBrowserBusy, "account mismatch": provider.CodeAuthFailed} {
		fd.answer = mcpAnswer(map[string]any{"error": ans})
		if err := a.OpenMCPSettings(ctx, cred); provider.CodeOf(err) != code {
			t.Errorf("open %s: %v", ans, err)
		}
	}
}

// The in-page scan, run in node over a stand-in page: rows are told apart by their button or switch, never by
// clicking, and the page's own headings are not taken for connectors.
func TestMCPScanInPage(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	harness := `
const mk = (tag, attrs, text, kids) => {
  const el = { tag, attrs: attrs || {}, own: text || "", kids: kids || [], parentElement: null };
  for (const k of el.kids) k.parentElement = el;
  el.getAttribute = (n) => (n in el.attrs ? el.attrs[n] : null);
  Object.defineProperty(el, "innerText", { get() { return [el.own, ...el.kids.map(k => k.innerText)].filter(Boolean).join("\n"); } });
  Object.defineProperty(el, "textContent", { get() { return el.innerText; } });
  return el;
};
const all = [];
const walk = (e) => { all.push(e); e.kids.forEach(walk); };
const body = mk("body", {}, "", [
  mk("h1", {}, "Connectors"),
  mk("li", {}, "", [mk("span", {}, "GitHub"), mk("span", {}, "Custom · https://api.githubcopilot.com/mcp/"), mk("button", {}, "Connect")]),
  mk("li", {}, "", [mk("span", {}, "Linear"), mk("button", { "aria-label": "Disconnect" }, "")]),
  mk("li", {}, "", [mk("span", {}, "Notion"), mk("button", { role: "switch", "aria-checked": "false" }, "")]),
  mk("li", {}, "", [mk("span", {}, "Developer mode"), mk("button", { role: "switch", "aria-checked": "true" }, "")]),
  mk("div", {}, "", [mk("span", {}, "Connectors"), mk("button", {}, "Manage")]),
]);
walk(body);
globalThis.location = { href: "https://claude.ai/customize/connectors", hostname: "claude.ai", pathname: "/customize/connectors" };
globalThis.document = { body, querySelector: () => null,
  querySelectorAll: () => all.filter(e => e.tag === "button") };
`
	script := harness + mcpScanJS + `
const out = __mcpScan({ markers: ["connectors"], path: "/customize/connectors" });
location.pathname = "/";
const away = __mcpScan({ markers: ["connectors"], path: "/customize/connectors" });
if (away.recognized) throw new Error("a page off the settings path was recognized");
console.log(JSON.stringify(out));
`
	dir := t.TempDir()
	p := filepath.Join(dir, "scan.js")
	if err := os.WriteFile(p, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := exec.Command("node", p).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	var ans mcpScanAnswer
	if err := json.Unmarshal(b, &ans); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	got := map[string]string{}
	for _, c := range ans.Connectors {
		got[c.Name] = c.State
	}
	if !ans.Recognized || ans.DevMode == nil || !*ans.DevMode || len(got) != 3 ||
		got["GitHub"] != "needs_oauth" || got["Linear"] != "connected" || got["Notion"] != "disabled" {
		t.Fatalf("scan %s", b)
	}
	for _, c := range ans.Connectors {
		if c.Name == "GitHub" && (c.URL != "https://api.githubcopilot.com/mcp/" || !c.Custom) {
			t.Fatalf("github row %+v", c)
		}
	}
}
