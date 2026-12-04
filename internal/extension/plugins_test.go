package extension

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/plugin"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/providers"
	"github.com/nwverse/ensemble/pluginsdk"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
)

// pluginHint is what testAgent asks the owner to paste.
const pluginHint = "A token from Acme's settings page, starting with acme-."

// testAgent is a plugin served in-process: one account per credential, nothing to send to.
type testAgent struct{}

func (testAgent) Info() pluginsdk.Info {
	return pluginsdk.Info{Name: "acme_agent", Label: "Acme Agent", Version: "1.2.3", CredentialHint: pluginHint}
}
func (testAgent) Verify(_ context.Context, credential string) (pluginsdk.Account, error) {
	if !strings.HasPrefix(credential, "acme-") {
		return pluginsdk.Account{}, pluginsdk.Refuse(pluginsdk.ReasonAuthFailed)
	}
	return pluginsdk.Account{ExternalAccountID: "acme-account-1", Alias: "Ada"}, nil
}
func (testAgent) ListSessions(context.Context, string) ([]pluginsdk.Session, error) { return nil, nil }
func (testAgent) ListMessages(context.Context, pluginsdk.ListMessagesParams) ([]pluginsdk.Message, error) {
	return nil, nil
}
func (testAgent) Send(context.Context, pluginsdk.SendParams) (pluginsdk.SendResult, error) {
	return pluginsdk.SendResult{}, pluginsdk.Refuse(pluginsdk.ReasonReadOnly)
}

// inProcessPlugin is testAgent as a provider, over an in-memory connection.
func inProcessPlugin(t *testing.T) *plugin.Adapter {
	t.Helper()
	host, side := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = pluginsdk.ServeConn(ctx, testAgent{}, side, side)
		side.Close()
	}()
	a, err := plugin.NewConn(context.Background(), "acme_agent", host, plugin.Options{Log: discard()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = a.Close()
		cancel()
		<-done
	})
	return a
}

// A plugin is added from its own row under 插件, which opens the pairing page with the plugin's own words for what to
// paste; without a plugin there is no such section.
func TestAccountsPagePairsAPlugin(t *testing.T) {
	h, _ := start(t)
	if v := text(render(t, h, pageState{Page: pageAdd})); strings.Contains(v, "插件") || strings.Contains(v, "pair-acme_agent") {
		t.Fatalf("a plugin section without plugins: %s", v)
	}

	reg := provider.NewRegistry()
	if err := reg.Add(inProcessPlugin(t)); err != nil {
		t.Fatal(err)
	}
	club := core.New(core.Options{Registry: reg, FollowUps: []time.Duration{}})
	h = startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"demo_echo":true}`))

	for _, locale := range []string{"zh-Hans", "en"} {
		v := renderAt(t, h, 6, locale, pageState{Page: pageAdd})
		var row *wire.Component
		var title string
		for _, s := range v.Sections {
			for i, c := range s.Items {
				if c.Key == "pair-acme_agent" {
					row, title = &s.Items[i], s.Title
				}
			}
		}
		wantTitle, wantSub := "插件", "第三方插件 · acme_agent 1.2.3"
		if locale == "en" {
			wantTitle, wantSub = "Plugins", "Third-party plugin · acme_agent 1.2.3"
		}
		if row == nil || title != wantTitle || row.Title != "Acme Agent" || row.Subtitle != wantSub ||
			row.Action == nil || row.Action.Push == nil || row.Avatar == nil || row.Avatar.Text != "A" {
			t.Fatalf("%s: plugin row %+v in section %q", locale, row, title)
		}
	}

	pair := pageState{Page: pagePair, Provider: "acme_agent"}
	for _, locale := range []string{"zh-Hans", "en"} {
		v := renderAt(t, h, 6, locale, pair)
		label := "凭据"
		if locale == "en" {
			label = "Credential"
		}
		var field *wire.Component
		for _, s := range v.Sections {
			for i, c := range s.Items {
				if c.Type == "field" && c.Name == fieldCredential {
					field = &s.Items[i]
				}
			}
		}
		if !strings.Contains(v.Title, "Acme Agent") || field == nil || field.Label != label || field.Detail != pluginHint ||
			!strings.Contains(v.Sections[0].Footer, "Acme Agent") {
			t.Fatalf("%s: pair page %s", locale, text(v))
		}
	}

	res := act(t, h, pair, actPair, map[string]string{fieldCredential: "acme-0123456789"})
	if !pairedDone(res) {
		t.Fatalf("pairing failed: %+v", res)
	}
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	status, _ := space.Status(context.Background())
	if len(status.Accounts) != 1 || status.Accounts[0].Provider != "acme_agent" || status.Accounts[0].Status != protocol.AccountActive {
		t.Fatalf("accounts %+v", status.Accounts)
	}
}

// A plugin in <data>/plugins is started with the club and stopped when the club closes.
func TestNewClubRunsThePluginsInTheDataDirectory(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool to build the echo-agent plugin with")
	}
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("no /proc to see the plugin's program in")
	}
	data := t.TempDir()
	dir := filepath.Join(data, PluginsDir, "echo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "echo-agent")
	if out, err := exec.Command(gobin, "build", "-o", bin, "github.com/nwverse/ensemble/examples/plugins/echo-agent").CombinedOutput(); err != nil {
		t.Fatalf("building echo-agent: %v\n%s", err, out)
	}
	manifest := `{"protocol":"ensemble-plugin","name":"echo_agent","command":"./echo-agent"}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_EXTENSION_DATA", data)
	t.Setenv(providers.EnvPlugins, "")

	club, _, err := NewClub("0.0.0", discard())
	if err != nil {
		t.Fatal(err)
	}
	a, ok := club.Registry().Get("echo_agent")
	if !ok || provider.Describe(a).Origin != provider.OriginPlugin {
		club.Close()
		t.Fatalf("echo_agent: %v", ok)
	}
	if running(bin) == 0 {
		club.Close()
		t.Fatal("the plugin's program is not running")
	}
	club.Close()
	deadline := time.Now().Add(10 * time.Second)
	for running(bin) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the plugin's program outlived the club")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// running is how many processes run the program at path (Linux: /proc/<pid>/exe).
func running(path string) int {
	want, err := filepath.EvalSymlinks(path)
	if err != nil {
		return 0
	}
	entries, _ := os.ReadDir("/proc")
	n := 0
	for _, e := range entries {
		if exe, err := os.Readlink(filepath.Join("/proc", e.Name(), "exe")); err == nil && exe == want {
			n++
		}
	}
	return n
}
