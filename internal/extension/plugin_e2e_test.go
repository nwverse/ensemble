package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/plugin"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

const (
	echoAgentName       = "echo_agent"
	echoAgentCredential = "echo-agent-e2e-0001"
)

// buildEchoAgent builds the example plugin (examples/plugins/echo-agent) into a directory of its own with a
// plugin.json next to it, and returns that directory and the program's path. It skips the test when no Go toolchain
// can be found to build it with.
func buildEchoAgent(t *testing.T) (dir, bin string) {
	t.Helper()
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(goBin); err != nil {
		if goBin, err = exec.LookPath("go"); err != nil {
			t.Skip("no go toolchain to build the example plugin with")
		}
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	bin = filepath.Join(dir, "echo-agent")
	cmd := exec.Command(goBin, "build", "-o", bin, "./examples/plugins/echo-agent")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the example plugin: %v\n%s", err, out)
	}
	manifest := `{"protocol":"ensemble-plugin","name":"` + echoAgentName + `","command":"./echo-agent"}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, bin
}

// pidsOf is the pids of the running processes whose program is bin (Linux only: nil elsewhere).
func pidsOf(bin string) []string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []string
	for _, e := range entries {
		if exe, err := os.Readlink(filepath.Join("/proc", e.Name(), "exe")); err == nil && exe == bin {
			pids = append(pids, e.Name())
		}
	}
	return pids
}

// The example plugin, run as its own process, behind every gate of the assistant connector: each control level
// lets the assistant do exactly what it does with a built-in provider, and nothing a gate refuses ever reaches the
// plugin. What reached it is read from the plugin itself, through its adapter.
func TestPluginBehindTheAssistantGates(t *testing.T) {
	dir, bin := buildEchoAgent(t)
	ctx := context.Background()

	specs, errs := plugin.Discover(dir)
	if len(errs) != 0 || len(specs) != 1 || specs[0].Manifest.Name != echoAgentName {
		t.Fatalf("discover: %+v %v", specs, errs)
	}
	adapter, err := plugin.Start(ctx, specs[0], plugin.Options{HostVersion: "test", Log: discard()})
	if err != nil {
		t.Fatal(err)
	}
	// Registered first, so it runs last: a call after the club closed starts the program again.
	t.Cleanup(func() { _ = adapter.Close() })
	if d := adapter.Describe(); d.Origin != provider.OriginPlugin || d.Version != "0.1.0" ||
		!slices.Contains(d.Capabilities, provider.CapStart) || !slices.Contains(d.Capabilities, provider.CapConfirmSend) {
		t.Fatalf("descriptor: %+v", d)
	}

	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}, WatchLimit: -1})
	if err := club.Registry().Add(adapter); err != nil {
		t.Fatal(err)
	}
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))

	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: echoAgentName, Credential: echoAgentCredential})
	if err != nil {
		t.Fatal(err)
	}
	id := acct.AccountID
	mainKey := core.SessionKey(echoAgentName, id, "main")
	notesKey := core.SessionKey(echoAgentName, id, "notes")
	if _, ok, _ := space.Session(ctx, mainKey); !ok {
		t.Fatalf("no main session after pairing")
	}

	// userMessages is what the plugin itself stored in a session as sent by the user.
	userMessages := func(session string) []string {
		t.Helper()
		page, err := adapter.ListMessages(ctx, echoAgentCredential, provider.SessionRef{ExternalID: session}, provider.ListOptions{})
		if err != nil {
			t.Fatalf("reading %s from the plugin: %v", session, err)
		}
		var out []string
		for _, m := range page.Messages {
			if m.Role == protocol.RoleUser {
				out = append(out, m.Blocks[0].Text)
			}
		}
		return out
	}
	nothingSent := func(when string) {
		t.Helper()
		if got := userMessages("main"); len(got) != 0 {
			t.Fatalf("%s: the plugin received %q", when, got)
		}
		if got := userMessages("notes"); len(got) != 0 {
			t.Fatalf("%s: the plugin received %q in notes", when, got)
		}
	}

	callTool := func(name string, args any) (string, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorCallResult
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res)
		return res.Text, err
	}
	describeAs := func(trackKind, name string, args any) (wire.ConnectorDescribeResult, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorDescribeResult
		err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw,
			TrackKind: trackKind, OriginDeviceID: attendedOrigin}, &res)
		return res, err
	}
	doAs := func(trackKind, requestID, name string, args any) (string, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorCallResult
		err := h.Call("connector.actions.do", wire.ConnectorDoParams{Contribution: Connector, Name: name, Args: raw,
			RequestID: requestID, TrackKind: trackKind, OriginDeviceID: attendedOrigin}, &res)
		return res.Text, err
	}
	describe := func(name string, args any) (wire.ConnectorDescribeResult, error) { return describeAs("", name, args) }
	// do is the owner's yes to a card of the same call; a card that cannot be drawn leaves do to say why.
	do := func(requestID, name string, args any) (string, error) {
		_, _ = describe(name, args)
		return doAs("", requestID, name, args)
	}
	send := func(key, text string) map[string]any { return map[string]any{"session_key": key, "text": text} }

	// tools.call is read-only whatever the level: a write tool's name is not a tool there
	for _, name := range []string{toolSend, toolStart, toolInterrupt} {
		if _, err := callTool(name, send(mainKey, "via tools.call")); err == nil {
			t.Fatalf("tools.call answered %s", name)
		}
	}

	// off (the default): the plugin's account does not exist for the assistant
	if out, err := callTool(toolList, map[string]any{}); err != nil || strings.Contains(out, id) || strings.Contains(out, mainKey) {
		t.Fatalf("list at off: %q %v", out, err)
	}
	if _, err := callTool(toolRead, map[string]any{"session_key": mainKey}); err == nil {
		t.Fatal("read at off answered")
	}
	if _, err := describe(toolSend, send(mainKey, "hi")); err == nil {
		t.Fatal("send described at off")
	}
	if _, err := do("off-1", toolSend, send(mainKey, "hi")); err == nil {
		t.Fatal("send done at off")
	}
	if _, err := do("off-2", toolStart, map[string]any{"account_id": id, "text": "hi"}); err == nil {
		t.Fatal("start done at off")
	}
	nothingSent("off")

	// read: list and read, no writes
	setControl(t, club, id, core.ControlRead)
	if out, err := callTool(toolList, map[string]any{"provider": echoAgentName}); err != nil || !strings.Contains(out, mainKey) || !strings.Contains(out, notesKey) {
		t.Fatalf("list at read: %q %v", out, err)
	}
	if out, err := callTool(toolRead, map[string]any{"session_key": notesKey}); err != nil || !strings.Contains(out, "This session is read-only.") {
		t.Fatalf("read notes at read: %q %v", out, err)
	}
	if _, err := describe(toolSend, send(mainKey, "hi")); err == nil {
		t.Fatal("send described at read")
	}
	if _, err := do("read-1", toolSend, send(mainKey, "hi")); err == nil {
		t.Fatal("send done at read")
	}
	if _, err := do("read-2", toolStart, map[string]any{"account_id": id, "text": "hi"}); err == nil {
		t.Fatal("start done at read")
	}
	nothingSent("read")

	// confirm: writes, after the gate
	setControl(t, club, id, core.ControlConfirm)
	if d, err := describe(toolSend, send(mainKey, "hello")); err != nil || d.Summary != "hello" {
		t.Fatalf("describe send: %+v %v", d, err)
	}
	if _, err := describe(toolSend, send(notesKey, "hello")); err == nil {
		t.Fatal("send to a read-only session described")
	}
	if _, err := do("confirm-notes", toolSend, send(notesKey, "hello")); err == nil {
		t.Fatal("send to a read-only session done")
	}
	nothingSent("describing at confirm")
	out, err := do("confirm-1", toolSend, send(mainKey, "hello"))
	if err != nil || !strings.Contains(out, "已发出") {
		t.Fatalf("send: %q %v", out, err)
	}
	if again, err := do("confirm-1", toolSend, send(mainKey, "hello")); err != nil || again != out {
		t.Fatalf("the same request again: %q %v", again, err)
	}
	if got := userMessages("main"); !slices.Equal(got, []string{"hello"}) {
		t.Fatalf("the plugin received %q, want hello once", got)
	}
	if got := userMessages("notes"); len(got) != 0 {
		t.Fatalf("the read-only session received %q", got)
	}
	if out, err := callTool(toolRead, map[string]any{"session_key": mainKey}); err != nil || !strings.Contains(out, "echo: hello") {
		t.Fatalf("read after send: %q %v", out, err)
	}

	// an unattended track is never let through at confirm: nobody is there to confirm
	if _, err := describeAs("background", toolSend, send(mainKey, "from the background")); err == nil {
		t.Fatal("unattended send described at confirm")
	}
	if _, err := doAs("background", "confirm-bg", toolSend, send(mainKey, "from the background")); err == nil {
		t.Fatal("unattended send done at confirm")
	}
	if got := userMessages("main"); len(got) != 1 {
		t.Fatalf("an unattended send reached the plugin: %q", got)
	}

	// start: the plugin declared it, so the list says so and the session opens
	if out, err := callTool(toolList, map[string]any{}); err != nil || !strings.Contains(out, `"can_start":true`) {
		t.Fatalf("list at confirm: %q %v", out, err)
	}
	if d, err := describe(toolStart, map[string]any{"account_id": id, "text": "x"}); err != nil || d.Summary != "x" {
		t.Fatalf("describe start: %+v %v", d, err)
	}
	out, err = do("confirm-start", toolStart, map[string]any{"account_id": id, "text": "new task", "title": "派活"})
	if err != nil || !strings.Contains(out, "已新开会话") || !strings.Contains(out, `"title":"派活"`) {
		t.Fatalf("start done: %q %v", out, err)
	}
	var started struct {
		SessionKey string `json:"sessionKey"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, "已新开会话：")), &started); err != nil || started.SessionKey == "" {
		t.Fatalf("started session: %q %v", out, err)
	}
	if got := userMessages("s1"); !slices.Equal(got, []string{"new task"}) {
		t.Fatalf("the started session in the plugin: %q", got)
	}

	// an unconfirmed send is reported as such, never sent again; the next write settles it with the plugin's
	// confirm_send (the echo plugin stored it, so it answers "sent") and goes out
	out, err = do("confirm-unconfirmed", toolSend, send(mainKey, "maybe #unconfirmed"))
	if err != nil || !strings.Contains(out, "没有得到确认") {
		t.Fatalf("unconfirmed send: %q %v", out, err)
	}
	if row, unconfirmed, err := space.HasUnconfirmedSend(ctx, mainKey); err != nil || !unconfirmed || row.Text != "maybe #unconfirmed" {
		t.Fatalf("unconfirmed row: %+v %v %v", row, unconfirmed, err)
	}
	if out, err := do("confirm-after-unconfirmed", toolSend, send(mainKey, "next")); err != nil || !strings.Contains(out, "已发出") {
		t.Fatalf("send after the unconfirmed one: %q %v", out, err)
	}
	if _, unconfirmed, _ := space.HasUnconfirmedSend(ctx, mainKey); unconfirmed {
		t.Fatal("the unconfirmed send was not settled by confirm_send")
	}
	if got := userMessages("main"); !slices.Equal(got, []string{"hello", "maybe #unconfirmed", "next"}) {
		t.Fatalf("the plugin received %q", got)
	}

	// auto: no confirmation, but an unattended write is still denied, and the burst guard still applies
	setControl(t, club, id, core.ControlAuto)
	if _, err := doAs("background", "auto-bg", toolSend, send(started.SessionKey, "from the background")); err == nil {
		t.Fatal("unattended send done at auto")
	}
	// A card drawn before the burst, allowed after it.
	if _, err := describe(toolSend, send(started.SessionKey, "one too many")); err != nil {
		t.Fatal(err)
	}
	for i := range core.BurstMaxWrites {
		if _, err := do(fmt.Sprintf("auto-%d", i), toolSend, send(started.SessionKey, fmt.Sprintf("auto %d", i))); err != nil {
			t.Fatalf("auto send %d: %v", i, err)
		}
	}
	if _, err := do("auto-overflow", toolSend, send(started.SessionKey, "one too many")); err == nil || !strings.Contains(err.Error(), "突发频率限制") {
		t.Fatalf("burst limit: %v", err)
	}
	got := userMessages("s1")
	if len(got) != 1+core.BurstMaxWrites || slices.Contains(got, "one too many") || slices.Contains(got, "from the background") {
		t.Fatalf("the started session in the plugin after the burst: %q", got)
	}

	// Close stops the plugin's program. A later call starts a new one, which (keeping everything in memory) has
	// none of the first one's messages.
	pids := pidsOf(bin)
	if runtime.GOOS == "linux" && len(pids) != 1 {
		t.Fatalf("plugin processes before close: %v", pids)
	}
	club.Close()
	for _, pid := range pids {
		if _, err := os.Stat(filepath.Join("/proc", pid)); err == nil {
			t.Fatalf("plugin process %s still runs after the club closed", pid)
		}
	}
	if got := userMessages("main"); len(got) != 0 {
		t.Fatalf("a call after close reached the old program: %q", got)
	}
	if after := pidsOf(bin); runtime.GOOS == "linux" && (len(after) != 1 || slices.Contains(pids, after[0])) {
		t.Fatalf("plugin processes after the restart: %v (before %v)", after, pids)
	}
}
