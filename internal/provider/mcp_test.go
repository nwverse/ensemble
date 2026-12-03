package provider

import (
	"strings"
	"testing"
)

func TestCanonicalMCPURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.githubcopilot.com/mcp/":         "https://api.githubcopilot.com/mcp/",
		" HTTPS://API.githubcopilot.com/mcp/x/all  ": "https://api.githubcopilot.com/mcp/x/all",
		"https://mcp.sentry.dev":                     "https://mcp.sentry.dev/",
		"https://mcp.example.com/sse?team=a#frag":    "https://mcp.example.com/sse?team=a",
	} {
		got, why, ok := CanonicalMCPURL(in)
		if !ok || got != want {
			t.Errorf("%q: %q %q %v, want %q", in, got, why, ok, want)
		}
	}
	for _, in := range []string{"", "http://api.githubcopilot.com/mcp/", "https://user:pw@mcp.example.com/", "https://localhost/mcp",
		"https://127.0.0.1/mcp", "https://[::1]/mcp", "https://box.local/mcp", "https://mcp/", "https://mcp.example.com/?token=abc",
		"https://mcp.example.com/?access_token=abc", "https://mcp.example.com/?ghp_token_x=1", "https://mcp.example.com/?client_secret=s",
		"ftp://mcp.example.com/", "not a url", "https://" + strings.Repeat("a", 600) + ".com/"} {
		if got, why, ok := CanonicalMCPURL(in); ok || why == "" {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

func TestResolveMCPServer(t *testing.T) {
	s, _, ok := ResolveMCPServer("", "", "")
	if !ok || s.ID != MCPPresetGitHub || s.URL != GitHubMCPURL || !s.Repos {
		t.Fatalf("default %+v", s)
	}
	if s, _, ok = ResolveMCPServer("github", "", "https://api.githubcopilot.com/mcp"); !ok || s.ID != MCPPresetGitHub {
		t.Fatalf("github with its own url %+v", s)
	}
	if _, why, ok := ResolveMCPServer("github", "", "https://mcp.sentry.dev/mcp"); ok || !strings.Contains(why, "custom") {
		t.Fatalf("github preset with another url accepted: %s", why)
	}
	if s, _, ok = ResolveMCPServer("custom", "Sentry", "https://mcp.sentry.dev/mcp"); !ok || s.ID != MCPCustom || s.Name != "Sentry" || s.Repos {
		t.Fatalf("custom %+v", s)
	}
	// A custom server at GitHub's address is the preset (repositories allowed), under the owner's name.
	if s, _, ok = ResolveMCPServer("custom", "My GitHub", "https://api.githubcopilot.com/mcp/readonly"); !ok || s.ID != MCPPresetGitHub || s.Name != "My GitHub" {
		t.Fatalf("custom github %+v", s)
	}
	for _, c := range [][3]string{{"custom", "", "https://mcp.sentry.dev/mcp"}, {"custom", "bad\nname", "https://mcp.sentry.dev/mcp"},
		{"slack", "", ""}, {"custom", "X", "https://mcp.example.com/?token=1"}} {
		if s, why, ok := ResolveMCPServer(c[0], c[1], c[2]); ok || why == "" {
			t.Errorf("%v accepted as %+v", c, s)
		}
	}
	if !SameMCPURL("https://api.githubcopilot.com/mcp", "https://API.githubcopilot.com/mcp/readonly") || SameMCPURL("https://a.example.com/", "https://b.example.com/") || SameMCPURL("", "") {
		t.Fatal("SameMCPURL")
	}
}

func TestMCPInventoryStates(t *testing.T) {
	gh := GitHubMCP()
	inv := MCPInventory{Read: true, Connectors: []MCPConnector{
		{Name: "Linear", State: MCPConnected},
		{Name: "GitHub (official)", State: MCPNeedsOAuth},
		{Name: "Work tools", URL: "https://mcp.sentry.dev/mcp", State: MCPDisabled},
	}}
	if st := inv.StateOf(gh); st != MCPNeedsOAuth {
		t.Fatalf("github %s", st)
	}
	if st := inv.StateOf(MCPServer{ID: MCPCustom, Name: "Sentry", URL: "https://mcp.sentry.dev/mcp/"}); st != MCPDisabled {
		t.Fatalf("by url %s", st)
	}
	if st := inv.StateOf(MCPServer{ID: MCPCustom, Name: "linear", URL: "https://mcp.linear.app/sse"}); st != MCPConnected {
		t.Fatalf("by name %s", st)
	}
	if st := inv.StateOf(MCPServer{ID: MCPCustom, Name: "Notion", URL: "https://mcp.notion.com/mcp"}); st != MCPNotConfigured {
		t.Fatalf("absent %s", st)
	}
	inv.Read = false
	if st := inv.StateOf(gh); st != MCPUnknown {
		t.Fatalf("an unread page said %s", st)
	}
}

func TestMCPMatrix(t *testing.T) {
	rows := MCPMatrix()
	seen := map[string]MCPSupport{}
	for _, r := range rows {
		seen[r.Provider] = r
		if r.Level == "" {
			t.Errorf("%s has no level", r.Provider)
		}
		if r.Level != MCPSupported && r.Reason == "" {
			t.Errorf("%s is %s without a reason", r.Provider, r.Level)
		}
		if r.Usable() && (r.SettingsURL == "" || !strings.HasPrefix(r.SettingsURL, "https://") || len(r.AddSteps) == 0 || r.OAuth == "") {
			t.Errorf("%s is usable without a settings page, steps or OAuth words: %+v", r.Provider, r)
		}
		for _, st := range r.Steps(GitHubMCP()) {
			if strings.Contains(st, "{name}") || strings.Contains(st, "{url}") {
				t.Errorf("%s step not filled: %s", r.Provider, st)
			}
		}
	}
	for _, p := range []string{"claude_duet", "gemini_tasks", "dots", "grok_bot", "cue", "groq", "muse", "muse2api"} {
		if _, ok := seen[p]; !ok {
			t.Errorf("%s missing from the matrix", p)
		}
	}
	if seen["claude_duet"].Level != MCPSupported || seen["groq"].Usable() || seen["muse"].Usable() || !seen["gemini_tasks"].Usable() || !seen["dots"].Usable() {
		t.Fatalf("matrix %+v", seen)
	}
	if MCPSupportFor("nobody").Level != MCPUnsupported {
		t.Fatal("unknown provider supported")
	}
	// Steps never hand out a token: they tell the owner to keep the secret on the provider's page.
	for _, r := range rows {
		for _, st := range r.AddSteps {
			if strings.Contains(strings.ToLower(st), "ghp_") {
				t.Errorf("%s step shows a token: %s", r.Provider, st)
			}
		}
	}
	h := MCPWakeHint(GitHubMCP())
	if !strings.Contains(h, "get_me") || !strings.Contains(h, "停下") || !strings.Contains(h, "不要向我索要令牌") {
		t.Fatalf("wake hint %s", h)
	}
}
