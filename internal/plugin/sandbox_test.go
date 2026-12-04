package plugin

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

// The test programs keep state in files of a test's temporary directory rather than in the plugin's (the fake
// program's start count, FAKE_STATE; the scripts of rpc_fix_test.go, STALL_STATE and WRAP_SLOW), and a script may run
// the test binary (WRAP_EXE), which is outside the plugin's directory: a confined program may reach those too (tests
// only).
func init() {
	testSandboxRules = func(env []string, r *sandboxRules) {
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			if v == "" {
				continue
			}
			switch k {
			case "FAKE_STATE", "STALL_STATE", "WRAP_SLOW":
				r.Full = append(r.Full, filepath.Dir(v))
			case "WRAP_EXE":
				if exe, err := filepath.EvalSymlinks(v); err == nil {
					r.Exec = append(r.Exec, exe)
				}
			}
		}
	}
}

// withoutSandbox makes the host believe this system cannot confine a plugin, for the rest of the test.
func withoutSandbox(t *testing.T) {
	t.Helper()
	old := sandboxAvailable
	sandboxAvailable = func() bool { return false }
	t.Cleanup(func() { sandboxAvailable = old })
}

// testSpec is a valid spec of a plugin in dir that is never meant to run.
func testSpec(dir string) Spec {
	return Spec{Path: filepath.Join(dir, manifestFile), Dir: dir,
		Manifest: pluginsdk.Manifest{Protocol: pluginsdk.ProtocolName, Name: "guarded", Command: "never-run"}}
}

// A plugin directory that is, or holds, a protected path, the root, or the home directory is refused, whether or not
// the system can confine the plugin: a plugin has every right in its own directory.
func TestProtectRefusesPluginDirectory(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	plugins := filepath.Join(data, "plugins")
	if err := os.MkdirAll(filepath.Join(plugins, "ok"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link-to-data")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for _, confined := range []bool{true, false} {
		if !confined {
			withoutSandbox(t)
		}
		for _, tc := range []struct {
			name, dir, want string
		}{
			{"data dir", data, "no plugin may reach"},
			{"ancestor", root, "no plugin may reach"},
			{"link to the data dir", link, "no plugin may reach"},
			{"root", "/", "root directory"},
			{"home", home, "home directory"},
		} {
			log, _ := testLogger()
			_, err := Start(context.Background(), testSpec(tc.dir), Options{Log: log, Protect: []string{data}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("confined=%v %s: Start = %v, want an error about %q", confined, tc.name, err, tc.want)
			}
		}
	}
	// A directory beneath the protected one is the expected place of a plugin: it is refused only because its
	// program does not exist.
	log, _ := testLogger()
	if _, err := Start(context.Background(), testSpec(filepath.Join(plugins, "ok")), Options{Log: log, Protect: []string{data}}); err == nil ||
		strings.Contains(err.Error(), "no plugin may reach") {
		t.Errorf("a plugin beneath the data directory: %v", err)
	}
}

// A plugin's HOME and TMPDIR are always private directories in its own directory, never Ensemble's, and its extra
// environment cannot change them.
func TestPrivateHomeAndTmp(t *testing.T) {
	ownersTmp := t.TempDir()
	t.Setenv("HOME", "/the/owners/home")
	t.Setenv("TMPDIR", ownersTmp)
	for _, confined := range []bool{true, false} {
		if !confined {
			withoutSandbox(t)
		} else if !sandboxAvailable() {
			continue
		}
		log, _ := testLogger()
		opts, _ := fakeOpts(t, "env", "home_agent", log, "HOME=/elsewhere", "TMPDIR=/elsewhere")
		spec := fakeSpec(t, "home_agent")
		a, err := Start(context.Background(), spec, opts)
		if err != nil {
			t.Fatal(err)
		}
		ss, err := a.ListSessions(context.Background(), "cred")
		_ = a.Close()
		if err != nil {
			t.Fatal(err)
		}
		dir, _ := filepath.EvalSymlinks(spec.Dir)
		var titles []string
		for _, s := range ss {
			titles = append(titles, s.Title)
		}
		for _, want := range []string{"HOME=" + filepath.Join(dir, privateHome), "TMPDIR=" + filepath.Join(dir, privateTmp)} {
			if !slices.Contains(titles, want) {
				t.Errorf("confined=%v: the plugin lacks %s: %v", confined, want, titles)
			}
		}
		for _, d := range []string{privateHome, privateTmp} {
			if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v, %v", d, fi, err)
			}
		}
	}
}

// Without confinement a plugin runs, with one warning, and its descriptor says so; RequireSandbox refuses it.
func TestUnconfined(t *testing.T) {
	withoutSandbox(t)
	log, logs := testLogger()
	opts, _ := fakeOpts(t, "env", "loose_agent", log)
	spec := fakeSpec(t, "loose_agent")
	for range 2 {
		a, err := Start(context.Background(), spec, opts)
		if err != nil {
			t.Fatal(err)
		}
		if d := provider.Describe(a); d.Sandbox != SandboxNone {
			t.Errorf("Sandbox = %q", d.Sandbox)
		}
		_ = a.Close()
	}
	if n := strings.Count(logs.String(), "plugin runs without OS confinement"); n != 1 {
		t.Errorf("%d warnings:\n%s", n, logs)
	}
	opts.RequireSandbox = true
	if _, err := Start(context.Background(), spec, opts); err == nil || !strings.Contains(err.Error(), "confinement is required") {
		t.Errorf("RequireSandbox: %v", err)
	}
}

// A system directory that holds a protected path is granted without the branch leading to it; links are left out.
func TestSandboxSplit(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"a/b/c/d", "a/b/x", "a/y", "z"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "a", "b", "c"), filepath.Join(root, "a", "link")); err != nil {
		t.Fatal(err)
	}
	j := func(p string) string { return filepath.Join(root, p) }
	got := sandboxSplit([]string{j("a"), j("z"), j("a/b/c/d")}, []string{j("a/b/c")})
	want := []string{j("a/b/x"), j("a/y"), j("z")}
	if !slices.Equal(got, want) {
		t.Errorf("sandboxSplit = %v, want %v", got, want)
	}
}
