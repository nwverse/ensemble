package providers

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

// fakePluginArg, as the test binary's first argument, makes it a plugin instead of running the tests: the second
// argument is the name it answers as. It lets a test start a plugin of any name without building one.
const fakePluginArg = "providers-fake-plugin"

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == fakePluginArg {
		if err := pluginsdk.Serve(namedAgent(os.Args[2])); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// namedAgent is the smallest plugin: it answers as its name and has no accounts.
type namedAgent string

func (n namedAgent) Info() pluginsdk.Info { return pluginsdk.Info{Name: string(n)} }
func (namedAgent) Verify(context.Context, string) (pluginsdk.Account, error) {
	return pluginsdk.Account{}, pluginsdk.Refuse(pluginsdk.ReasonAuthFailed)
}
func (namedAgent) ListSessions(context.Context, string) ([]pluginsdk.Session, error) { return nil, nil }
func (namedAgent) ListMessages(context.Context, pluginsdk.ListMessagesParams) ([]pluginsdk.Message, error) {
	return nil, nil
}
func (namedAgent) Send(context.Context, pluginsdk.SendParams) (pluginsdk.SendResult, error) {
	return pluginsdk.SendResult{}, nil
}

// buildEchoAgent builds examples/plugins/echo-agent into dir/echo-agent, next to its plugin.json, and returns dir.
func buildEchoAgent(t *testing.T, dir string) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool to build the echo-agent plugin with")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gobin, "build", "-o", filepath.Join(dir, "echo-agent"), "github.com/nwverse/ensemble/examples/plugins/echo-agent")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building echo-agent: %v\n%s", err, out)
	}
	writeManifest(t, dir, `{"protocol":"ensemble-plugin","name":"echo_agent","command":"./echo-agent"}`)
	return dir
}

func writeManifest(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeManifest is the manifest of the test binary as a plugin named name.
func fakeManifest(t *testing.T, name string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"protocol":"ensemble-plugin","name":%q,"command":%q,"args":[%q,%q]}`, name, exe, fakePluginArg, name)
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The plugins in PluginPaths come after every built-in provider and before echo; a broken one, and one that takes a
// built-in provider's name, are logged and left out without failing the registry.
func TestRegistryRegistersPlugins(t *testing.T) {
	root := t.TempDir()
	buildEchoAgent(t, filepath.Join(root, "echo"))
	writeManifest(t, filepath.Join(root, "broken"), `{"protocol":"ensemble-plugin","name":"broken_one","command":"./missing"}`)
	writeManifest(t, filepath.Join(root, "groq"), fakeManifest(t, "groq"))
	writeManifest(t, filepath.Join(root, "malformed"), `{"protocol":`)
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, nil))

	r, err := Registry(Config{Proxy: "socks5h://127.0.0.1:1080", PluginPaths: []string{root, filepath.Join(root, "nowhere")},
		HostVersion: "9.9.9", Log: log, DemoEcho: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	names := r.Names()
	if want := []string{"cue", "grok_bot", "cursor_cloud", "groq", "gemini_native", "echo_agent", "echo"}; !slices.Equal(names, want) {
		t.Fatalf("names %v, want %v", names, want)
	}
	a, _ := r.Get("echo_agent")
	d := provider.Describe(a)
	if d.Origin != provider.OriginPlugin || d.Label != "Echo Agent" || d.Version != "0.1.0" ||
		!slices.Contains(d.Capabilities, provider.CapQuota) {
		t.Fatalf("echo_agent %+v", d)
	}
	acct, err := a.Verify(context.Background(), "echo-agent-12345678")
	if err != nil || acct.ExternalAccountID == "" {
		t.Fatalf("verify: %+v %v", acct, err)
	}
	if g, _ := r.Get("groq"); provider.Describe(g).Origin != provider.OriginBuiltin {
		t.Fatal("a plugin took groq's place")
	}
	out := logs.String()
	for _, want := range []string{"broken_one", "built in", "malformed"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not mention %q:\n%s", want, out)
		}
	}
}

// Without plugin paths nothing is looked for, and the proxy reaches the plugins only when the club has its own.
func TestPluginEnv(t *testing.T) {
	if env := pluginEnv(Config{PluginEnv: []string{"A=1"}}); !slices.Equal(env, []string{"A=1"}) {
		t.Fatalf("%v", env)
	}
	env := pluginEnv(Config{Proxy: " socks5h://127.0.0.1:1080 "})
	for _, want := range []string{"HTTP_PROXY=socks5h://127.0.0.1:1080", "https_proxy=socks5h://127.0.0.1:1080", "NO_PROXY="} {
		if !slices.Contains(env, want) {
			t.Errorf("%q missing from %v", want, env)
		}
	}
}

func TestFromEnvPlugins(t *testing.T) {
	sep := string(filepath.ListSeparator)
	t.Setenv(EnvPlugins, " /a/plugins "+sep+sep+"  "+sep+"/b/one/plugin.json")
	if got := FromEnv().PluginPaths; !slices.Equal(got, []string{"/a/plugins", "/b/one/plugin.json"}) {
		t.Fatalf("%q", got)
	}
	t.Setenv(EnvPlugins, "")
	if got := FromEnv().PluginPaths; got != nil {
		t.Fatalf("%q", got)
	}
}
