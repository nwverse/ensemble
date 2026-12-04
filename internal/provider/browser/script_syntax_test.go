package browser

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

// personaBrowserSlotRe matches Persona extmgr/extension_browser.go browserSlotRe.
var personaBrowserSlotRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// wrapPersonaBrowserScript matches persona/server/internal/node/browser.go browserScript — BOTH the legacy async-IIFE
// wrapper AND the current strict AsyncFunction("task", "page", "taskSpace", "\"use strict\";\n"+script) compiler!
func wrapPersonaBrowserScript(session, script string) string {
	sessJSON, _ := json.Marshal(session)
	markJSON, _ := json.Marshal("@@persona-browser@@")
	scriptJSON, _ := json.Marshal("\"use strict\";\n" + script)
	var b strings.Builder
	b.WriteString("const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;\n")
	b.WriteString("const __personaRun = new AsyncFunction(\"task\", \"page\", \"taskSpace\", " + string(scriptJSON) + ");\n")
	b.WriteString("if (typeof __personaRun !== 'function') throw new Error('not a function');\n")
	b.WriteString("async function __personaMain(taskSpace) {\n")
	b.WriteString("const task = await taskSpace(" + string(sessJSON) + ");\n")
	b.WriteString("const page = task.page(\"p1\");\n")
	b.WriteString("const __r = {};\n")
	b.WriteString("try {\n")
	b.WriteString("  __r.value = await (async () => {\n" + script + "\n  })() ?? null;\n")
	b.WriteString("} catch (e) { __r.error = String(e && e.message || e); __r.code = e && e.code; }\n")
	b.WriteString("try { __r.url = await page.url(); __r.title = await page.title(); } catch (e) {}\n")
	b.WriteString("console.log(" + string(markJSON) + " + JSON.stringify(__r));\n")
	b.WriteString("}\n")
	return b.String()
}

func checkNodeSyntax(t *testing.T, name, slot, script string) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	variants := []struct {
		suffix string
		code   string
	}{
		{"plain", script},
		{"reload", reloadScript(script)},
		{"recycle", recycleScript(script)},
		{"reload+recycle", recycleScript(reloadScript(script))},
	}
	dir := t.TempDir()
	for _, v := range variants {
		wrapped := wrapPersonaBrowserScript(slot, v.code)
		path := filepath.Join(dir, strings.NewReplacer("/", "_", " ", "_", ":", "_").Replace(name+"_"+v.suffix)+".mjs")
		if err := os.WriteFile(path, []byte(wrapped), 0o600); err != nil {
			t.Fatal(err)
		}
		// Run `node` (not just `--check`) so `new AsyncFunction("task","page","taskSpace","\"use strict\";\n"+script)`
		// actually compiles the script under strict mode just as Persona's node/browser.go does!
		cmd := exec.Command("node", path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s (%s) syntax/strict compile error:\n%s\n--- script ---\n%s", name, v.suffix, string(out), wrapped)
		}
	}
}

func TestAllGeneratedGeminiAndBrowserScriptsPassNodeCheck(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	ctx := context.Background()
	auth1 := 1
	legacyCred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	multiCred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "rowan@example.com", AuthUser: &auth1})

	capture := func(site Site, cred string, call func(a *Adapter)) (slot, script string) {
		var got RunRequest
		drv := &fakeDriver{name: "persona-hub", answer: func(req RunRequest) (RunResult, error) {
			got = req
			return RunResult{}, context.Canceled
		}}
		a := New(site, drv)
		call(a)
		return got.Slot, got.Script
	}

	type scriptCase struct {
		name string
		site Site
		cred string
		run  func(a *Adapter)
	}
	cases := []scriptCase{
		{"gemini_legacy_verify", SiteGeminiTasks, legacyCred, func(a *Adapter) { _, _ = a.Verify(ctx, legacyCred) }},
		{"gemini_multi_verify", SiteGeminiTasks, multiCred, func(a *Adapter) { _, _ = a.Verify(ctx, multiCred) }},
		{"gemini_legacy_list_sessions", SiteGeminiTasks, legacyCred, func(a *Adapter) { _, _ = a.ListSessions(ctx, legacyCred) }},
		{"gemini_multi_list_sessions", SiteGeminiTasks, multiCred, func(a *Adapter) { _, _ = a.ListSessions(ctx, multiCred) }},
		{"gemini_legacy_list_messages", SiteGeminiTasks, legacyCred, func(a *Adapter) {
			_, _ = a.ListMessages(ctx, legacyCred, provider.SessionRef{ExternalID: "c1234"}, provider.ListOptions{Limit: 20})
		}},
		{"gemini_multi_list_messages", SiteGeminiTasks, multiCred, func(a *Adapter) {
			_, _ = a.ListMessages(ctx, multiCred, provider.SessionRef{ExternalID: "c1234"}, provider.ListOptions{Limit: 20})
		}},
		{"gemini_legacy_send", SiteGeminiTasks, legacyCred, func(a *Adapter) {
			_, _ = a.Send(ctx, legacyCred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hello"}, provider.SendContext{})
		}},
		{"gemini_multi_send", SiteGeminiTasks, multiCred, func(a *Adapter) {
			_, _ = a.Send(ctx, multiCred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hello", Model: "Pro"}, provider.SendContext{})
		}},
		{"gemini_legacy_create_session", SiteGeminiTasks, legacyCred, func(a *Adapter) {
			_, _, _ = a.CreateSessionWithOptions(ctx, legacyCred, "do task", provider.StartOptions{Title: "Task"})
		}},
		{"gemini_multi_create_session", SiteGeminiTasks, multiCred, func(a *Adapter) {
			_, _, _ = a.CreateSessionWithOptions(ctx, multiCred, "do task", provider.StartOptions{Title: "Task", Model: "Pro"})
		}},
		{"gemini_legacy_read_quota", SiteGeminiTasks, legacyCred, func(a *Adapter) { _, _ = a.ReadQuota(ctx, legacyCred) }},
		{"gemini_multi_read_quota", SiteGeminiTasks, multiCred, func(a *Adapter) { _, _ = a.ReadQuota(ctx, multiCred) }},
		{"gemini_legacy_list_models", SiteGeminiTasks, legacyCred, func(a *Adapter) { _, _ = a.ListModels(ctx, legacyCred) }},
		{"gemini_multi_list_models", SiteGeminiTasks, multiCred, func(a *Adapter) { _, _ = a.ListModels(ctx, multiCred) }},
		{"gemini_legacy_box_state", SiteGeminiTasks, legacyCred, func(a *Adapter) { _, _ = a.BoxState(ctx, legacyCred) }},
		{"gemini_multi_box_state", SiteGeminiTasks, multiCred, func(a *Adapter) { _, _ = a.BoxState(ctx, multiCred) }},
		{"gemini_legacy_run_computer", SiteGeminiTasks, legacyCred, func(a *Adapter) { _, _ = a.RunComputer(ctx, legacyCred, "uname -a") }},
		{"gemini_multi_run_computer", SiteGeminiTasks, multiCred, func(a *Adapter) { _, _ = a.RunComputer(ctx, multiCred, "uname -a") }},
		{"gemini_legacy_open_for_user", SiteGeminiTasks, legacyCred, func(a *Adapter) { _ = a.OpenForUser(ctx, legacyCred) }},
		{"gemini_multi_open_for_user", SiteGeminiTasks, multiCred, func(a *Adapter) { _ = a.OpenForUser(ctx, multiCred) }},
		{"dots_verify", SiteDots, legacyCred, func(a *Adapter) { _, _ = a.Verify(ctx, legacyCred) }},
		{"claude_duet_verify", SiteClaudeDuet, legacyCred, func(a *Adapter) { _, _ = a.Verify(ctx, legacyCred) }},
		{"muse_verify", SiteMuse, legacyCred, func(a *Adapter) { _, _ = a.Verify(ctx, legacyCred) }},
		{"muse_list_sessions", SiteMuse, legacyCred, func(a *Adapter) { _, _ = a.ListSessions(ctx, legacyCred) }},
		{"muse_read_action", SiteMuse, legacyCred, func(a *Adapter) {
			_, _ = a.ReadPendingAction(ctx, legacyCred, provider.SessionRef{ExternalID: "main"})
		}},
		{"muse_resolve_action", SiteMuse, legacyCred, func(a *Adapter) {
			_, _ = a.ResolvePendingAction(ctx, legacyCred, provider.SessionRef{ExternalID: "main"}, "allow", "pac1:x")
		}},
		{"claude_duet_remote_mcp", SiteClaudeDuet, legacyCred, func(a *Adapter) { _, _ = a.RemoteMCPConnectors(ctx, legacyCred) }},
		{"claude_duet_open_mcp_settings", SiteClaudeDuet, legacyCred, func(a *Adapter) { _ = a.OpenMCPSettings(ctx, legacyCred) }},
		{"dots_remote_mcp", SiteDots, legacyCred, func(a *Adapter) { _, _ = a.RemoteMCPConnectors(ctx, legacyCred) }},
		{"gemini_legacy_remote_mcp", SiteGeminiTasks, legacyCred, func(a *Adapter) { _, _ = a.RemoteMCPConnectors(ctx, legacyCred) }},
		{"gemini_multi_remote_mcp", SiteGeminiTasks, multiCred, func(a *Adapter) { _, _ = a.RemoteMCPConnectors(ctx, multiCred) }},
		{"gemini_multi_open_mcp_settings", SiteGeminiTasks, multiCred, func(a *Adapter) { _ = a.OpenMCPSettings(ctx, multiCred) }},
	}
	for _, tc := range cases {
		slot, script := capture(tc.site, tc.cred, tc.run)
		if strings.TrimSpace(script) == "" {
			t.Fatalf("%s captured empty script", tc.name)
		}
		if !personaBrowserSlotRe.MatchString(slot) {
			t.Errorf("%s slot %q fails Persona browserSlotRe", tc.name, slot)
		}
		if rot := slotWithGen(slot, 99); !personaBrowserSlotRe.MatchString(rot) {
			t.Errorf("%s rotated slot %q fails Persona browserSlotRe", tc.name, rot)
		}
		checkNodeSyntax(t, tc.name, slot, script)
	}
	// Also check DiscoverGeminiAccounts script and probe slot directly.
	if !personaBrowserSlotRe.MatchString(geminiProbeSlot) || !personaBrowserSlotRe.MatchString(slotWithGen(geminiProbeSlot, 1)) {
		t.Fatalf("probe slot invalid: %q", geminiProbeSlot)
	}
	checkNodeSyntax(t, "gemini_discover", geminiProbeSlot, geminiDiscoverScript())
}
