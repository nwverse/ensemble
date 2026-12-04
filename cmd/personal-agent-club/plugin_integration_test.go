package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/providers"
)

// buildEchoAgent builds the example plugin into a directory of its own, with a plugin.json next to it, and returns
// the directory and the program. It skips the test when no Go toolchain can be found to build it with.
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
	manifest := `{"protocol":"ensemble-plugin","name":"echo_agent","command":"./echo-agent"}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, bin
}

// runningPrograms is the pids of the running processes whose program is bin (Linux only: nil elsewhere).
func runningPrograms(bin string) []string {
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

// serve, with the plugins named in PERSONAL_AGENT_CLUB_PLUGINS and the registry the program builds itself (the
// default deps), offers the example plugin as a provider: an account pairs with it, sends through it and reads its
// answer; when serve ends, the plugin's program ends with it.
func TestServeRunsThePluginsInTheEnvironment(t *testing.T) {
	dir, bin := buildEchoAgent(t)
	t.Setenv(providers.EnvPlugins, filepath.Join(dir, "nowhere")+string(filepath.ListSeparator)+dir)
	data := shortDir(t)
	sock := filepath.Join(data, "club.sock")

	var errOut bytes.Buffer
	var mu sync.Mutex
	d := defaultDeps(&bytes.Buffer{}, lockedWriter{&mu, &errOut})
	ctx, cancel := context.WithCancel(context.Background())
	d.ctx = ctx
	ready := make(chan struct{})
	d.listening = func([]net.Addr) { close(ready) }
	code := make(chan int, 1)
	go func() { code <- runWith([]string{"serve", "-data", data, "-poll", "0"}, d) }()
	stopped := false
	stop := func() int {
		if stopped {
			return 0
		}
		stopped = true
		cancel()
		return <-code
	}
	t.Cleanup(func() { stop() })
	select {
	case <-ready:
	case c := <-code:
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("serve ended at once (%d): %s", c, errOut.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not start")
	}
	pids := runningPrograms(bin)
	if runtime.GOOS == "linux" && len(pids) != 1 {
		t.Fatalf("plugin processes while serving: %v", pids)
	}

	c := &rpcClient{t: t, http: serveHTTP(sock)}
	var st protocol.StatusResult
	c.must("agentsrc.status", nil, &st)
	if !slices.ContainsFunc(st.Providers, func(p protocol.Provider) bool {
		return p.Provider == "echo_agent" && p.Available && p.Connection == protocol.ConnectionServer
	}) {
		t.Fatalf("providers: %+v", st.Providers)
	}

	if err := c.call("club.accounts.add", map[string]any{"provider": "echo_agent", "credential": "echo-agent-x"}, nil); protocol.ReasonOf(err) != "AUTH_FAILED" {
		t.Fatalf("a credential the plugin refuses: %v", err)
	}
	var acct protocol.Account
	c.must("club.accounts.add", map[string]any{"provider": "echo_agent", "credential": "echo-agent-serve-0001"}, &acct)
	if acct.Provider != "echo_agent" || acct.Status != protocol.AccountActive {
		t.Fatalf("account: %+v", acct)
	}
	var sessions protocol.SessionsResult
	c.must("agentsrc.sessions", nil, &sessions)
	key := "agent:echo_agent:" + acct.AccountID + ":main"
	if !slices.ContainsFunc(sessions.Sessions, func(s protocol.Session) bool { return s.SessionKey == key && s.CanSend }) {
		t.Fatalf("sessions: %+v", sessions.Sessions)
	}
	if m := send(c, key, "00000000-0000-4000-8000-000000000001", "hello plugin"); m.Local == nil || m.Local.Status != protocol.LocalSent {
		t.Fatalf("send: %+v", m)
	}
	if texts, _ := messageTexts(t, c, key); !slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, "echo: hello plugin") }) {
		t.Fatalf("messages: %q", texts)
	}

	if got := stop(); got != 0 {
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("serve ended with %d: %s", got, errOut.String())
	}
	for _, pid := range pids {
		if _, err := os.Stat(filepath.Join("/proc", pid)); err == nil {
			t.Fatalf("plugin process %s still runs after serve ended", pid)
		}
	}
}
