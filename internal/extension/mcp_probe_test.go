package extension

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

type mcpProbeEnv struct {
	h     *exttest.Host
	club  *core.Club
	space *core.Space
}

func (e mcpProbeEnv) call(t *testing.T, name string, args any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	var res wire.ConnectorCallResult
	err := e.h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res)
	return res.Text, err
}

func (e mcpProbeEnv) add(t *testing.T, providerName string) string {
	t.Helper()
	a, err := e.space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: providerName, Credential: "fixture-" + providerName + "-cred"})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, e.club, a.AccountID, core.ControlConfirm)
	return a.AccountID
}

func startMCPProbe(t *testing.T, adapters ...provider.Adapter) mcpProbeEnv {
	t.Helper()
	mcpMemos = &mcpMemo{m: map[string]mcpRead{}}
	repoMemos = &repoMemo{inv: map[string]memoInv{}, outcomes: map[string]repoOutcome{}}
	t.Cleanup(func() { mcpMemos = &mcpMemo{m: map[string]mcpRead{}} })
	club := core.New(core.Options{Registry: provider.NewRegistry(adapters...), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	return mcpProbeEnv{h: h, club: club, space: space}
}

func mcpAccountsOf(t *testing.T, text string) []mcpAccountView {
	t.Helper()
	var l struct {
		Accounts []mcpAccountView `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(text[:strings.LastIndex(text, "}")+1]), &l); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	return l.Accounts
}

// club_agent_mcp_list says, for every state it cannot vouch for, why: a probe that never reached the page
// (probed=false), one that reached a page it did not recognize (probed=true, recognized=false), and a recognized one.
func TestMCPListProbeReasons(t *testing.T) {
	duet := &mcpAgent{named: named{"claude_duet"}}
	env := startMCPProbe(t, duet, named{"groq"})
	id := env.add(t, "claude_duet")
	gid := env.add(t, "groq")

	// Nothing asked, nothing cached.
	text, err := env.call(t, toolMCPList, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range mcpAccountsOf(t, text) {
		switch a.Provider {
		case "claude_duet":
			if a.State != "unknown" || a.Probed || a.ProbeReason != provider.MCPProbeNotRequested ||
				!strings.Contains(a.Next, "probe_reason=not_requested") {
				t.Fatalf("not requested %+v", a)
			}
		case "groq":
			if a.State != "unsupported" || a.ProbeReason != provider.MCPProbeUnsupported {
				t.Fatalf("groq %+v", a)
			}
		}
	}
	if r, _, _ := duet.counts(); r != 0 {
		t.Fatalf("read without account_id: %d", r)
	}

	for _, tc := range []struct {
		name               string
		inv                provider.MCPInventory
		err                error
		reason, path       string
		probed, recognized bool
		state, nextHas     string
		hasError           bool
	}{
		{name: "recognized", inv: provider.MCPInventory{Read: true, SignedIn: true, Connectors: []provider.MCPConnector{{Name: "GitHub", State: provider.MCPConnected, Custom: true}}},
			probed: true, recognized: true, state: "connected"},
		{name: "redirected", inv: provider.MCPInventory{SignedIn: true, ProbeReason: provider.MCPProbeRedirected, ProbePath: "/new"},
			reason: provider.MCPProbeRedirected, path: "/new", probed: true, state: "unknown", nextHas: "redirected elsewhere"},
		{name: "unrecognized", inv: provider.MCPInventory{SignedIn: true, ProbeReason: provider.MCPProbeUnrecognized, ProbePath: "/customize/connectors",
			Connectors: []provider.MCPConnector{{Name: "GitHub", State: provider.MCPConnected, Custom: true}}},
			reason: provider.MCPProbeUnrecognized, path: "/customize/connectors", probed: true, state: "unknown", nextHas: "not recognized"},
		{name: "unread without a reason", inv: provider.MCPInventory{SignedIn: true},
			reason: provider.MCPProbeUnrecognized, probed: true, state: "unknown"},
		{name: "timeout on the page", inv: provider.MCPInventory{SignedIn: true, ProbeReason: provider.MCPProbeTimeout, ProbePath: "/customize/connectors"},
			reason: provider.MCPProbeTimeout, path: "/customize/connectors", probed: true, state: "unknown", nextHas: "did not finish loading"},
		{name: "no temp page", inv: provider.MCPInventory{SignedIn: true, ProbeReason: provider.MCPProbeNoTempPage},
			reason: provider.MCPProbeNoTempPage, state: "unknown", nextHas: "temporary page"},
		{name: "browser busy", inv: provider.MCPInventory{SignedIn: true, ProbeReason: provider.MCPProbeBrowserBusy},
			reason: provider.MCPProbeBrowserBusy, state: "unknown", nextHas: "left alone"},
		{name: "signed out", inv: provider.MCPInventory{ProbeReason: provider.MCPProbeSignedOut}, err: &provider.Error{Code: provider.CodeAuthFailed},
			reason: provider.MCPProbeSignedOut, state: "unknown", nextHas: "sign in", hasError: true},
		{name: "human check by code", err: &provider.Error{Code: provider.CodeHumanCheck},
			reason: provider.MCPProbeHumanCheck, state: "unknown", nextHas: "human verification", hasError: true},
		{name: "browser error by code", err: &provider.Error{Code: provider.CodeUpstreamError, Retryable: true},
			reason: provider.MCPProbeBrowserError, state: "unknown", nextHas: "driver failed", hasError: true},
		{name: "timeout by reason", inv: provider.MCPInventory{ProbeReason: provider.MCPProbeTimeout}, err: &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true},
			reason: provider.MCPProbeTimeout, state: "unknown", hasError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			duet.mu.Lock()
			duet.inv, duet.readErr = tc.inv, tc.err
			duet.mu.Unlock()
			text, err := env.call(t, toolMCPList, map[string]any{"account_id": id})
			if err != nil {
				t.Fatal(err)
			}
			accts := mcpAccountsOf(t, text)
			if len(accts) != 1 {
				t.Fatalf("%s", text)
			}
			a := accts[0]
			if a.ProbeReason != tc.reason || a.ProbePath != tc.path || a.Probed != tc.probed || a.Recognized != tc.recognized || a.State != tc.state {
				t.Fatalf("%+v", a)
			}
			if (a.Error != "") != tc.hasError {
				t.Fatalf("error %q", a.Error)
			}
			if !tc.recognized && (len(a.Connectors) != 0 || a.Connector != nil) {
				t.Fatalf("rows from an unread page shown: %+v", a)
			}
			if tc.state == "unknown" && (!strings.Contains(a.Next, "probe_reason="+tc.reason) || !strings.Contains(a.Next, tc.nextHas)) {
				t.Fatalf("next %q", a.Next)
			}
			if tc.path != "" && !strings.Contains(a.Next, tc.path) {
				t.Fatalf("next lacks the path: %q", a.Next)
			}
			for _, s := range []string{text} {
				if strings.Contains(s, "fixture-claude_duet-cred") {
					t.Fatal("a credential leaked")
				}
			}
		})
	}

	// Paused: never read, and said so.
	duet.mu.Lock()
	duet.inv, duet.readErr = provider.MCPInventory{Read: true, SignedIn: true}, nil
	duet.mu.Unlock()
	paused := true
	if _, err := env.space.UpdateAccount(context.Background(), protocol.UpdateAccountParams{AccountID: id, Paused: &paused}); err != nil {
		t.Fatal(err)
	}
	before, _, _ := duet.counts()
	text, _ = env.call(t, toolMCPList, map[string]any{"account_id": id})
	if a := mcpAccountsOf(t, text)[0]; a.ProbeReason != provider.MCPProbePaused || a.Probed || !strings.Contains(a.Next, "paused") {
		t.Fatalf("paused %+v", a)
	}
	if after, _, _ := duet.counts(); after != before {
		t.Fatal("a paused account's page was read")
	}
	// An agent without connectors, asked by account: unsupported.
	text, _ = env.call(t, toolMCPList, map[string]any{"account_id": gid})
	if a := mcpAccountsOf(t, text)[0]; a.ProbeReason != provider.MCPProbeUnsupported || a.State != "unsupported" {
		t.Fatalf("groq %+v", a)
	}
}

// Every reason has its own words, naming the reason and never a query string.
func TestMCPDiagnosisWords(t *testing.T) {
	seen := map[string]string{}
	for _, r := range []string{provider.MCPProbeNotRequested, provider.MCPProbeNoTempPage, provider.MCPProbeBrowserBusy,
		provider.MCPProbeRedirected, provider.MCPProbeUnrecognized, provider.MCPProbeSignedOut, provider.MCPProbeHumanCheck,
		provider.MCPProbeTimeout, provider.MCPProbeBrowserError, provider.MCPProbePaused, provider.MCPProbeNoCredentials,
		provider.MCPProbeUnsupported} {
		w := mcpDiagnosis(r, "")
		if !strings.Contains(w, "probe_reason="+r) || strings.Contains(w, "the settings page was not read.") {
			t.Errorf("%s: %q", r, w)
		}
		if prev, dup := seen[w]; dup {
			t.Errorf("%s and %s say the same", r, prev)
		}
		seen[w] = r
	}
	if w := mcpDiagnosis(provider.MCPProbeRedirected, "/login"); !strings.HasSuffix(w, "Page path: /login.") {
		t.Errorf("path: %q", w)
	}
	for code, want := range map[string]string{
		protocol.ReasonAccountPaused: provider.MCPProbePaused,
		provider.CodeAuthFailed:      provider.MCPProbeSignedOut,
		provider.CodeHumanCheck:      provider.MCPProbeHumanCheck,
		provider.CodeBrowserBusy:     provider.MCPProbeBrowserBusy,
		provider.CodeUnavailable:     provider.MCPProbeUnsupported,
		provider.CodeNetworkError:    provider.MCPProbeBrowserError,
		"":                           provider.MCPProbeBrowserError,
	} {
		if got := mcpReasonOfFailure(code); got != want {
			t.Errorf("%q: %s, want %s", code, got, want)
		}
	}
	for reason, reached := range map[string]bool{provider.MCPProbeRedirected: true, provider.MCPProbeUnrecognized: true,
		provider.MCPProbeNoTempPage: false, provider.MCPProbeBrowserBusy: false, provider.MCPProbeSignedOut: false} {
		if mcpReachedPage(reason, "") != reached {
			t.Errorf("%s reached %v", reason, !reached)
		}
	}
	if mcpReachedPage(provider.MCPProbeTimeout, "") || !mcpReachedPage(provider.MCPProbeTimeout, "/apps") {
		t.Error("timeout reached")
	}
}

// club_agent_repos_list for an agent that does not mount repositories natively but takes GitHub's remote MCP: the
// steps to work through the connector (with its last known state) instead of a dead end. Claude Duet's native
// answer, and the refusal for an agent with neither, are unchanged.
func TestReposListRemoteMCPGuidance(t *testing.T) {
	duet := newFakeDuet()
	gemini := &mcpAgent{named: named{"gemini_tasks"}, inv: provider.MCPInventory{Read: true, SignedIn: true,
		Connectors: []provider.MCPConnector{{Name: "GitHub MCP", URL: provider.GitHubMCPURL, State: provider.MCPConnected, Custom: true}}}}
	grok := &mcpAgent{named: named{"grok_bot"}}
	env := startMCPProbe(t, duet, gemini, grok, named{"groq"})
	did := env.add(t, "claude_duet")
	gid := env.add(t, "gemini_tasks")
	kid := env.add(t, "grok_bot")
	qid := env.add(t, "groq")

	type guide struct {
		Accounts []json.RawMessage `json:"accounts"`
		Guide    *repoRemoteGuide  `json:"remote_mcp_guide"`
	}
	parse := func(text string) guide {
		t.Helper()
		var g guide
		if err := json.Unmarshal([]byte(text[strings.Index(text, "{"):strings.LastIndex(text, "}")+1]), &g); err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		return g
	}

	// Gemini, nothing read yet: the steps, state unknown and why.
	text, err := env.call(t, toolReposList, map[string]any{"account_id": gid, "repos": []string{"nwverse/ensemble"}})
	if err != nil {
		t.Fatal(err)
	}
	g := parse(text)
	if g.Guide == nil || g.Guide.AccountID != gid || g.Guide.NativeRepos || g.Guide.State != "unknown" ||
		g.Guide.ProbeReason != provider.MCPProbeNotRequested || g.Guide.RemoteMCP.Level != "partial" || len(g.Accounts) != 0 {
		t.Fatalf("gemini guide %s", text)
	}
	for _, w := range []string{"does not mount repositories natively", "club_agent_mcp_list", "club_agent_mcp_connect", "mcp_repos",
		"club_agent_start", "club_agent_send", provider.GitHubMCPURL} {
		if !strings.Contains(text, w) {
			t.Errorf("guidance lacks %q:\n%s", w, text)
		}
	}
	if ex, _ := g.Guide.StartExample["mcp_repos"].([]any); len(ex) != 1 || ex[0] == "owner/name" {
		t.Errorf("example %+v", g.Guide.StartExample)
	}
	if r, _, _ := gemini.counts(); r != 0 {
		t.Fatalf("the repo list opened the settings page: %d", r)
	}

	// After club_agent_mcp_list read it: the cached state.
	if _, err := env.call(t, toolMCPList, map[string]any{"account_id": gid}); err != nil {
		t.Fatal(err)
	}
	text, _ = env.call(t, toolReposList, map[string]any{"account_id": gid})
	if g = parse(text); g.Guide == nil || g.Guide.State != "connected" || g.Guide.CheckedAt == "" || g.Guide.ProbeReason != "" {
		t.Fatalf("cached %s", text)
	}

	// Grok Bot: guidance too (its connector list cannot be read here).
	text, err = env.call(t, toolReposList, map[string]any{"account_id": kid})
	if err != nil || parse(text).Guide == nil || parse(text).Guide.Provider != "grok_bot" {
		t.Fatalf("grok %s %v", text, err)
	}

	// Groq: no repositories and no remote MCP: the refusal as before.
	if _, err := env.call(t, toolReposList, map[string]any{"account_id": qid}); err == nil || !strings.Contains(err.Error(), "Claude Duet") {
		t.Fatalf("groq: %v", err)
	}

	// Claude Duet: the native answer, unchanged.
	text, err = env.call(t, toolReposList, map[string]any{"account_id": did})
	if err != nil || strings.Contains(text, "remote_mcp_guide") || !strings.Contains(text, "https://github.com/nwverse/persona") ||
		!strings.Contains(text, "club_agent_repo_bind") {
		t.Fatalf("duet %s %v", text, err)
	}
	g = parse(text)
	if len(g.Accounts) != 1 {
		t.Fatalf("duet accounts %s", text)
	}

	// Without account_id: Claude Duet listed, the remote-MCP agents named with where to look next.
	text, err = env.call(t, toolReposList, map[string]any{})
	if err != nil || !strings.Contains(text, did) || !strings.Contains(text, gid) || !strings.Contains(text, kid) ||
		strings.Contains(text, qid) || strings.Contains(text, "remote_mcp_guide") {
		t.Fatalf("all %s %v", text, err)
	}

	// An account the assistant may not see is still refused, not guided.
	setControl(t, env.club, gid, core.ControlOff)
	if out, err := env.call(t, toolReposList, map[string]any{"account_id": gid}); err == nil {
		t.Fatalf("hidden account guided: %s", out)
	}
}
