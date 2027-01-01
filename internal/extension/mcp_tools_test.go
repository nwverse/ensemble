package extension

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// mcpAgent is a stand-in Claude Duet whose connector settings page says inv: it starts sessions and takes sends,
// recording their texts, and counts the times its settings page was read and opened.
type mcpAgent struct {
	named
	mu      sync.Mutex
	inv     provider.MCPInventory
	readErr error
	reads   int
	opened  int
	texts   []string
}

func (m *mcpAgent) SupportsStart() bool { return true }
func (m *mcpAgent) CreateSession(_ context.Context, _ string, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	m.mu.Lock()
	m.texts = append(m.texts, text)
	m.mu.Unlock()
	return provider.RemoteSession{ExternalID: "chan_mcp", Title: title, Kind: protocol.KindSide, CanSend: true},
		provider.SendResult{Status: provider.Sent}, nil
}
func (m *mcpAgent) Send(_ context.Context, _ string, _ provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	m.mu.Lock()
	m.texts = append(m.texts, msg.Text)
	m.mu.Unlock()
	return provider.SendResult{Status: provider.Sent}, nil
}
func (m *mcpAgent) RemoteMCP() provider.MCPSupport { return provider.MCPSupportFor(m.name) }
func (m *mcpAgent) RemoteMCPConnectors(context.Context, string) (provider.MCPInventory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	return m.inv, m.readErr
}
func (m *mcpAgent) OpenMCPSettings(context.Context, string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opened++
	return nil
}

func (m *mcpAgent) set(inv provider.MCPInventory) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inv = inv
}

func (m *mcpAgent) counts() (reads, opened int, texts []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads, m.opened, slices.Clone(m.texts)
}

func TestMCPToolsEndToEnd(t *testing.T) {
	mcpMemos = &mcpMemo{m: map[string]mcpRead{}}
	t.Cleanup(func() { mcpMemos = &mcpMemo{m: map[string]mcpRead{}} })

	// Manifest: the connect tool is confirmed on the phone every time; the read is not.
	var m wire.Manifest
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Contributes.Connectors {
		if c.ID == Connector {
			if !slices.Contains(c.ConfirmAlways, toolMCPConnect) || slices.Contains(c.ConfirmAlways, toolMCPList) {
				t.Fatalf("confirm_always %v", c.ConfirmAlways)
			}
		}
	}

	duet := &mcpAgent{named: named{"claude_duet"}, inv: provider.MCPInventory{Read: true, SignedIn: true,
		SettingsURL: "https://claude.ai/customize/connectors",
		Connectors:  []provider.MCPConnector{{Name: "GitHub", State: provider.MCPNeedsOAuth, Custom: true}, {Name: "Linear", State: provider.MCPConnected}}}}
	club := core.New(core.Options{Registry: provider.NewRegistry(duet, named{"groq"}), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	dAcct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "claude_duet", Credential: "fixture-duet-mcp-cred"})
	if err != nil {
		t.Fatal(err)
	}
	gAcct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "groq", Credential: "fixture-groq-mcp-cred"})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, club, dAcct.AccountID, core.ControlConfirm)
	setControl(t, club, gAcct.AccountID, core.ControlConfirm)

	var reads, writes wire.ConnectorTools
	_ = h.Call("connector.tools.list", wire.ConnectorParams{Contribution: Connector}, &reads)
	_ = h.Call("connector.actions.list", wire.ConnectorParams{Contribution: Connector}, &writes)
	has := func(ts wire.ConnectorTools, n string) bool {
		return slices.ContainsFunc(ts.Tools, func(x wire.ConnectorTool) bool { return x.Name == n })
	}
	if !has(reads, toolMCPList) || has(reads, toolMCPConnect) || !has(writes, toolMCPConnect) || has(writes, toolMCPList) {
		t.Fatalf("reads %v writes %v", reads, writes)
	}
	for _, w := range append(slices.Clone(reads.Tools), writes.Tools...) {
		var v any
		if err := json.Unmarshal(w.InputSchema, &v); err != nil {
			t.Fatalf("%s schema is not JSON: %v\n%s", w.Name, err, w.InputSchema)
		}
		if (w.Name == toolStart || w.Name == toolSend) && (!strings.Contains(string(w.InputSchema), `"mcp_repos"`) ||
			!strings.Contains(string(w.InputSchema), `"mcp_server"`) || !strings.Contains(string(w.InputSchema), `"drive_refs"`)) {
			t.Fatalf("%s schema: %s", w.Name, w.InputSchema)
		}
	}

	call := func(name string, args any) (string, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorCallResult
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res)
		return res.Text, err
	}
	describe := func(name string, args any, track string) (wire.ConnectorDescribeResult, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorDescribeResult
		err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw, TrackKind: track, OriginDeviceID: attendedOrigin}, &res)
		return res, err
	}
	n := 0
	do := func(name string, args any, track string) (string, error) {
		raw, _ := json.Marshal(args)
		n++
		var res wire.ConnectorCallResult
		err := h.Call("connector.actions.do", wire.ConnectorDoParams{Contribution: Connector, Name: name, Args: raw,
			RequestID: "r-mcp-" + name + "-" + string(rune('a'+n)), TrackKind: track, OriginDeviceID: attendedOrigin}, &res)
		return res.Text, err
	}
	type listed struct {
		Accounts []mcpAccountView `json:"accounts"`
		Matrix   []mcpSupportView `json:"matrix"`
	}
	parse := func(text string) listed {
		t.Helper()
		var l listed
		if err := json.Unmarshal([]byte(text[:strings.LastIndex(text, "}")+1]), &l); err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		return l
	}

	// The write never runs through tools.call.
	if _, err := call(toolMCPConnect, map[string]any{"account_id": dAcct.AccountID}); err == nil {
		t.Fatal("tools.call ran the connect tool")
	}

	// The list without an account: the matrix, and each account without opening any page.
	text, err := call(toolMCPList, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	l := parse(text)
	if r, _, _ := duet.counts(); r != 0 {
		t.Fatalf("the list read a settings page without account_id: %d", r)
	}
	levels := map[string]string{}
	for _, s := range l.Matrix {
		levels[s.Provider] = s.Level
	}
	if levels["claude_duet"] != "supported" || levels["gemini_tasks"] != "partial" || levels["dots"] != "partial" ||
		levels["groq"] != "unsupported" || levels["muse"] != "unsupported" || len(l.Matrix) != len(provider.MCPMatrix()) {
		t.Fatalf("matrix %v", levels)
	}
	states := map[string]mcpAccountView{}
	for _, a := range l.Accounts {
		states[a.Provider] = a
	}
	if states["claude_duet"].State != "unknown" || !states["claude_duet"].Support.CanProbe ||
		states["groq"].State != "unsupported" || !strings.Contains(states["groq"].Support.Reason, "令牌") {
		t.Fatalf("accounts %+v", l.Accounts)
	}

	// With the account: its settings page is read (read-only) and the GitHub connector there needs OAuth.
	text, err = call(toolMCPList, map[string]any{"account_id": dAcct.AccountID})
	if err != nil {
		t.Fatal(err)
	}
	l = parse(text)
	if len(l.Accounts) != 1 || l.Accounts[0].State != "needs_oauth" || !l.Accounts[0].Probed || l.Accounts[0].Connector == nil ||
		!strings.Contains(l.Accounts[0].Next, "club_agent_mcp_connect") {
		t.Fatalf("probe %+v", l.Accounts)
	}
	if r, o, _ := duet.counts(); r != 1 || o != 0 {
		t.Fatalf("reads %d opened %d", r, o)
	}
	// A custom server the page does not list is not_configured; one with a token in its URL is refused.
	text, _ = call(toolMCPList, map[string]any{"account_id": dAcct.AccountID, "server": map[string]any{"preset": "custom", "name": "Sentry", "url": "https://mcp.sentry.dev/mcp"}})
	if l = parse(text); l.Accounts[0].State != "not_configured" {
		t.Fatalf("custom %+v", l.Accounts)
	}
	if _, err := call(toolMCPList, map[string]any{"server": map[string]any{"preset": "custom", "name": "X", "url": "https://mcp.example.com/?token=abc"}}); err == nil {
		t.Fatal("a server URL with a token was accepted")
	}

	// Connect: never unattended, the card names the page and what is never done, nothing is read or opened for it.
	args := map[string]any{"account_id": dAcct.AccountID}
	if _, err := describe(toolMCPConnect, args, "background"); err == nil {
		t.Fatal("unattended connect card")
	}
	if _, err := do(toolMCPConnect, args, "background"); err == nil {
		t.Fatal("unattended connect")
	}
	card, err := describe(toolMCPConnect, args, "")
	if err != nil || !strings.Contains(card.Summary, "https://api.githubcopilot.com/mcp/") || !strings.Contains(card.Summary, "不填写或索要令牌") ||
		!strings.Contains(card.Summary, "https://claude.ai/customize/connectors") {
		t.Fatalf("card %+v %v", card, err)
	}
	out, err := do(toolMCPConnect, args, "")
	if err != nil || !strings.Contains(out, "state=needs_oauth") || !strings.Contains(out, `"opened":true`) ||
		!strings.Contains(out, "https://claude.ai/customize/connectors") || !strings.Contains(out, "Authorize") {
		t.Fatalf("connect %s %v", out, err)
	}
	if _, o, _ := duet.counts(); o != 1 {
		t.Fatalf("opened %d", o)
	}
	// An agent without connectors: unsupported, with why, before any card.
	if _, err := describe(toolMCPConnect, map[string]any{"account_id": gAcct.AccountID}, ""); err == nil || !strings.Contains(err.Error(), "state=unsupported") {
		t.Fatalf("groq connect: %v", err)
	}

	// Starting work with mcp_repos: the card says so (and warns from the last read), the message carries the block.
	startArgs := map[string]any{"account_id": dAcct.AccountID, "text": "修一下 CI", "mcp_repos": []string{"nwverse/ensemble", "https://github.com/nwverse/persona"}}
	d, err := describe(toolStart, startArgs, "")
	if err != nil || !strings.Contains(d.Action.Name, "远端 MCP") || !strings.Contains(d.Action.Name, "needs_oauth") ||
		!strings.Contains(d.Summary, "nwverse/ensemble") || !strings.Contains(d.Summary, "get_me") {
		t.Fatalf("start card %+v %v", d, err)
	}
	if _, err := do(toolStart, startArgs, ""); err != nil {
		t.Fatal(err)
	}
	_, _, texts := duet.counts()
	if len(texts) == 1 && strings.TrimSpace(texts[0]) != d.Summary {
		t.Fatalf("the card showed another text than was sent:\n%s\n---\n%s", d.Summary, texts[0])
	}
	if len(texts) != 1 || !strings.HasPrefix(texts[0], "修一下 CI") || !strings.Contains(texts[0], "https://github.com/nwverse/persona") ||
		!strings.Contains(texts[0], "GitHub MCP 需要重新连接") || !strings.Contains(texts[0], provider.GitHubMCPURL) {
		t.Fatalf("started with %q", texts)
	}

	// A page that was not recognized never says connected, even with a connected GitHub row on it.
	duet.set(provider.MCPInventory{Read: false, SignedIn: true, Connectors: []provider.MCPConnector{{Name: "GitHub", State: provider.MCPConnected, Custom: true}}})
	out, err = do(toolMCPConnect, args, "")
	if err != nil || strings.Contains(out, `"state":"connected"`) || !strings.Contains(out, "state=needs_oauth") || !strings.Contains(out, "没能读出来") {
		t.Fatalf("unrecognized page: %s %v", out, err)
	}
	text, _ = call(toolMCPList, map[string]any{"account_id": dAcct.AccountID})
	// The page was reached (probed) but not recognized, and says why.
	if l = parse(text); l.Accounts[0].State != "unknown" || !l.Accounts[0].Probed || l.Accounts[0].Recognized ||
		l.Accounts[0].ProbeReason != provider.MCPProbeUnrecognized || len(l.Accounts[0].Connectors) != 0 || l.Accounts[0].Connector != nil {
		t.Fatalf("unrecognized list %+v", l.Accounts)
	}
	// The service's own GitHub app is not GitHub's remote MCP.
	duet.set(provider.MCPInventory{Read: true, SignedIn: true, Connectors: []provider.MCPConnector{{Name: "GitHub", State: provider.MCPConnected}}})
	text, _ = call(toolMCPList, map[string]any{"account_id": dAcct.AccountID})
	if l = parse(text); l.Accounts[0].State != "not_configured" {
		t.Fatalf("built-in app %+v", l.Accounts)
	}
	_, opened, _ := duet.counts()

	// Once connected: connect changes nothing and opens nothing; the card warns no more.
	duet.set(provider.MCPInventory{Read: true, SignedIn: true, Connectors: []provider.MCPConnector{{Name: "GitHub", State: provider.MCPConnected, Custom: true}}})
	out, err = do(toolMCPConnect, args, "")
	if err != nil || !strings.Contains(out, `"state":"connected"`) {
		t.Fatalf("connected %s %v", out, err)
	}
	if _, o, _ := duet.counts(); o != opened {
		t.Fatalf("opened again: %d", o)
	}
	if d, err = describe(toolStart, startArgs, ""); err != nil || strings.Contains(d.Action.Name, "注意") {
		t.Fatalf("start card %+v %v", d, err)
	}

	// Sending: the same block; refused for an agent without connectors, a bad repository, repos on a custom server.
	key := core.SessionKey("claude_duet", dAcct.AccountID, "chan_mcp")
	sendArgs := map[string]any{"session_key": key, "text": "继续", "mcp_repos": []string{"nwverse/ensemble"}}
	if _, err := describe(toolSend, sendArgs, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := do(toolSend, sendArgs, ""); err != nil {
		t.Fatal(err)
	}
	_, _, texts = duet.counts()
	if len(texts) != 2 || !strings.Contains(texts[1], "【远端 MCP 上下文】") {
		t.Fatalf("sent %q", texts)
	}
	gKey := core.SessionKey("groq", gAcct.AccountID, "main")
	if err := space.SyncAccount(ctx, gAcct.AccountID); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"groq", map[string]any{"session_key": gKey, "text": "x", "mcp_repos": []string{"nwverse/ensemble"}}, "state=unsupported"},
		{"bad repo", map[string]any{"session_key": key, "text": "x", "mcp_repos": []string{"not a repo/at/all"}}, "不是 GitHub 仓库"},
		{"repos on custom", map[string]any{"session_key": key, "text": "x", "mcp_repos": []string{"a/b"},
			"mcp_server": map[string]any{"preset": "custom", "name": "Sentry", "url": "https://mcp.sentry.dev/mcp"}}, "只能配 GitHub"},
		{"token url", map[string]any{"session_key": key, "text": "x",
			"mcp_server": map[string]any{"preset": "custom", "name": "X", "url": "https://user:pw@mcp.example.com/"}}, "用户名或密码"},
	} {
		if _, err := describe(toolSend, bad.args, ""); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s card: %v", bad.name, err)
		}
		if _, err := do(toolSend, bad.args, ""); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s send: %v", bad.name, err)
		}
	}
	if _, _, texts = duet.counts(); len(texts) != 2 {
		t.Fatalf("a refused send went: %q", texts)
	}

	// Core: a paused account's browser is never driven; an agent without a reader is never read.
	paused := true
	if _, err := space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: dAcct.AccountID, Paused: &paused}); err != nil {
		t.Fatal(err)
	}
	if err := space.OpenMCPSettings(ctx, dAcct.AccountID); err == nil || !strings.Contains(err.Error(), "暂停") {
		t.Fatalf("paused open: %v", err)
	}
	if _, _, read, err := space.AccountRemoteMCP(ctx, dAcct.AccountID); read || err != nil {
		t.Fatalf("paused read: %v %v", read, err)
	}
	if sup, _, read, err := space.AccountRemoteMCP(ctx, gAcct.AccountID); read || err != nil || sup.Usable() {
		t.Fatalf("groq read: %+v %v %v", sup, read, err)
	}
	if space.CanProbeRemoteMCP("groq") || space.CanOpenMCPSettings("groq") || !space.CanProbeRemoteMCP("claude_duet") {
		t.Fatal("Can* wrong")
	}

	// Nothing here ever carries the account's credential.
	for _, s := range append(texts, out, text, card.Summary, d.Summary) {
		if strings.Contains(s, "fixture-duet-mcp-cred") || strings.Contains(s, "fixture-groq-mcp-cred") {
			t.Fatalf("a credential leaked: %s", s)
		}
	}
}
