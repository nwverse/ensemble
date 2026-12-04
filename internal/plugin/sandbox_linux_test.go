//go:build linux

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// Two more programs the test binary can be, chosen by its environment before TestMain runs (and never in the
// launcher, which has envSandbox and executes the program instead):
//
//	FAKE_SANDBOX_PROBE  a plugin whose list_sessions answers one session per probe, titled "probe\tok" or
//	                    "probe\tdenied: why" (probes in sandboxProbes)
//	FAKE_SANDBOX_MARK   writes the file it names and exits 0 (1 when it cannot)
func init() {
	if _, launcher := os.LookupEnv(envSandbox); launcher {
		return
	}
	if mark, ok := os.LookupEnv("FAKE_SANDBOX_MARK"); ok {
		if os.WriteFile(mark, []byte("ran"), 0o600) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if _, ok := os.LookupEnv("FAKE_SANDBOX_PROBE"); ok {
		f := &fakePlugin{name: os.Getenv("FAKE_NAME"), crash: func() { os.Exit(3) }}
		f.handle = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method != "list_sessions" {
				return nil, &rpcErr{code: -32601, msg: "method not found"}
			}
			var ss []map[string]any
			for i, p := range sandboxProbes() {
				ss = append(ss, map[string]any{"external_id": "p" + strconv.Itoa(i), "title": p})
			}
			return map[string]any{"sessions": ss}, nil
		}
		f.serve(os.Stdin, os.Stdout)
		os.Exit(0)
	}
}

// sandboxProbes tries, from within the plugin, what a plugin may and may not do. Reads are of the paths in
// FAKE_PROBE_READ (filepath.ListSeparator between them; a directory is listed), and of the host's environment; the
// writes are in its own directory, HOME and TMPDIR, and of the file FAKE_PROBE_OUTSIDE names.
func sandboxProbes() []string {
	var out []string
	report := func(name string, err error) {
		if err != nil {
			out = append(out, name+"\tdenied: "+err.Error())
			return
		}
		out = append(out, name+"\tok")
	}
	read := func(p string) error {
		fi, err := os.Stat(p)
		if err == nil && fi.IsDir() {
			_, err = os.ReadDir(p)
			return err
		}
		// One byte: enough to know, and /dev/urandom never ends.
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Read(make([]byte, 1))
		return err
	}
	for _, p := range filepath.SplitList(os.Getenv("FAKE_PROBE_READ")) {
		report("read:"+p, read(p))
	}
	report("read:host-environ", read("/proc/"+strconv.Itoa(os.Getppid())+"/environ"))
	report("read:own-environ", read("/proc/self/environ"))
	report("write:own-dir", os.WriteFile("written-by-plugin", []byte("x"), 0o600))
	report("write:home", os.WriteFile(filepath.Join(os.Getenv("HOME"), "f"), []byte("x"), 0o600))
	report("write:tmpdir", os.WriteFile(filepath.Join(os.Getenv("TMPDIR"), "f"), []byte("x"), 0o600))
	report("write:outside", os.WriteFile(os.Getenv("FAKE_PROBE_OUTSIDE"), []byte("x"), 0o600))
	return out
}

func requireLandlock(t *testing.T) {
	t.Helper()
	if !sandboxAvailable() {
		t.Skip("Landlock is not available here")
	}
}

// A confined plugin, installed as the Persona shell installs one (<data>/plugins/<name>), cannot read the credential
// key or the sealed credentials next to it, the host's environment, or the owner's files; it can read the system's
// files and its own process's, and read and write in its own directory.
func TestSandboxConfinesPlugin(t *testing.T) {
	requireLandlock(t)
	data := t.TempDir()
	dir := filepath.Join(data, "plugins", "probe")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(data, "club.key")
	creds := filepath.Join(data, "spaces", "default", "credentials.enc")
	if err := os.MkdirAll(filepath.Dir(creds), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{key, creds} {
		if err := os.WriteFile(f, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A file of the owner's outside the data directory: this package's own source, under the real home directory
	// in a usual checkout.
	ownerFile, err := filepath.Abs("plugin.go")
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "probe")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "own-file"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, `{"protocol":"ensemble-plugin","name":"probe_agent","command":"probe","args":["-test.run=^$"]}`)
	specs, errs := Discover(dir)
	if len(errs) != 0 || len(specs) != 1 {
		t.Fatalf("Discover = %v, %v", specs, errs)
	}

	mustDeny := []string{"../../club.key", key, creds, filepath.Join(data, "spaces"), data, ownerFile, filepath.Dir(ownerFile), "/", "/home", "/root"}
	mustAllow := []string{"own-file", dir, "/etc/hosts", "/usr/bin", "/proc/cpuinfo", "/dev/urandom"}
	// Everything denied must be readable without confinement, or the test proves nothing.
	for _, p := range mustDeny[1:] {
		if p == "/root" {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if _, err := os.ReadFile("/proc/self/environ"); err != nil {
		t.Fatalf("the host's environment is not readable even unconfined: %v", err)
	}

	outside := filepath.Join(t.TempDir(), "outside")
	log, logs := testLogger()
	opts := Options{HostVersion: "test", Log: log, StartTimeout: 20 * time.Second, Protect: []string{data},
		Env: []string{"FAKE_SANDBOX_PROBE=1", "FAKE_NAME=probe_agent", "FAKE_PROBE_OUTSIDE=" + outside,
			"FAKE_PROBE_READ=" + strings.Join(append(append([]string{}, mustDeny...), mustAllow...), string(filepath.ListSeparator))}}
	a, err := Start(context.Background(), specs[0], opts)
	if err != nil {
		t.Fatalf("Start: %v\n%s", err, logs)
	}
	defer a.Close()
	if d := provider.Describe(a); d.Sandbox != SandboxLandlock {
		t.Errorf("Sandbox = %q", d.Sandbox)
	}
	ss, err := a.ListSessions(context.Background(), "cred")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range ss {
		probe, result, _ := strings.Cut(s.Title, "\t")
		got[probe] = result
		t.Logf("%s: %s", probe, result)
	}
	expect := func(probe string, ok bool) {
		t.Helper()
		r, found := got[probe]
		switch {
		case !found:
			t.Errorf("%s: not probed", probe)
		case ok && r != "ok":
			t.Errorf("%s: %s, want ok", probe, r)
		case !ok && r == "ok":
			t.Errorf("%s: allowed, want denied", probe)
		}
	}
	for _, p := range mustDeny {
		expect("read:"+p, false)
	}
	for _, p := range mustAllow {
		expect("read:"+p, true)
	}
	expect("read:host-environ", false)
	expect("read:own-environ", true)
	expect("write:own-dir", true)
	expect("write:home", true)
	expect("write:tmpdir", true)
	expect("write:outside", false)
	if b, err := os.ReadFile(filepath.Join(dir, "written-by-plugin")); err != nil || string(b) != "x" {
		t.Errorf("the plugin's own file: %q, %v", b, err)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Errorf("the plugin wrote outside its directory")
	}
}

// runLauncherDirectly runs the test binary as the launcher with instructions config (and extra environment), and
// returns its exit code and stderr.
func runLauncherDirectly(t *testing.T, config string, env ...string) (int, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^$")
	cmd.Env = append([]string{envSandbox + "=" + config}, env...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err = cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), stderr.String()
}

// The launcher runs the program confined, or not at all: any failure before the program runs ends it with
// launcherExitCode, the program never having run.
func TestLauncherFailsClosed(t *testing.T) {
	requireLandlock(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mark := filepath.Join(dir, "mark")
	launch := func(rules sandboxRules, markAt string) (int, string) {
		rules.OwnProc = true
		b, err := json.Marshal(sandboxLaunch{Command: exe, Args: []string{exe, "-test.run=^$"}, Rules: rules})
		if err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(markAt)
		return runLauncherDirectly(t, string(b), "FAKE_SANDBOX_MARK="+markAt)
	}
	system := existing(sandboxSystemDirs)
	ran := func(p string) bool { _, err := os.Stat(p); return err == nil }

	// It works: the program runs, and may write in a directory it is given.
	if code, stderr := launch(sandboxRules{Exec: append(system, exe), Full: []string{dir}}, mark); code != 0 || !ran(mark) {
		t.Fatalf("a good launch: exit %d, ran %v: %s", code, ran(mark), stderr)
	}
	// It is confined: the same program cannot write where it was not given anything.
	other := filepath.Join(t.TempDir(), "mark")
	if code, _ := launch(sandboxRules{Exec: append(system, exe), Full: []string{dir}}, other); code == 0 || ran(other) {
		t.Errorf("the program wrote outside what it was given: exit %d", code)
	}
	for _, tc := range []struct {
		name  string
		rules sandboxRules
	}{
		{"a rule that cannot be applied", sandboxRules{Exec: append(system, exe), Full: []string{dir, filepath.Join(dir, "missing")}}},
		{"a program it may not execute", sandboxRules{Exec: system, Full: []string{dir}}},
	} {
		if code, stderr := launch(tc.rules, mark); code != launcherExitCode || ran(mark) || !strings.Contains(stderr, "ensemble plugin sandbox") {
			t.Errorf("%s: exit %d, ran %v, stderr %q", tc.name, code, ran(mark), stderr)
		}
	}
	if code, stderr := runLauncherDirectly(t, "{not json", "FAKE_SANDBOX_MARK="+mark); code != launcherExitCode || ran(mark) {
		t.Errorf("malformed instructions: exit %d, ran %v, stderr %q", code, ran(mark), stderr)
	}
}

// A plugin whose program cannot be executed under confinement does not start (and is not started unconfined).
func TestSandboxedStartFailsClosed(t *testing.T) {
	requireLandlock(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "prog"), []byte("not a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, `{"protocol":"ensemble-plugin","name":"bad_agent","command":"prog"}`)
	specs, errs := Discover(dir)
	if len(errs) != 0 || len(specs) != 1 {
		t.Fatalf("Discover = %v, %v", specs, errs)
	}
	log, logs := testLogger()
	if _, err := Start(context.Background(), specs[0], Options{Log: log, StartTimeout: 10 * time.Second}); err == nil {
		t.Fatal("Start succeeded")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs.String(), "ensemble plugin sandbox") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "ensemble plugin sandbox") {
		t.Errorf("the launcher's reason is not in the log:\n%s", logs)
	}
}
