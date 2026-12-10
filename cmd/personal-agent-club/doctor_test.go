package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/mcpgw"
)

// fakeTS is a Tailscale that is not installed (or answers a fixed status); it fails the test if asked to change.
type fakeTS struct {
	t         *testing.T
	installed bool
}

func (f fakeTS) Status(context.Context) (mcpgw.TSStatus, error) {
	if !f.installed {
		return mcpgw.TSStatus{}, mcpgw.ErrNoTailscale
	}
	return mcpgw.TSStatus{BackendState: "NeedsLogin"}, nil
}
func (f fakeTS) ServeConfig(context.Context) (mcpgw.TSServeConfig, error) {
	return mcpgw.TSServeConfig{}, nil
}
func (f fakeTS) FunnelOn(context.Context, int, string) error {
	f.t.Error("doctor switched a Funnel on")
	return nil
}
func (f fakeTS) FunnelOff(context.Context, int) error {
	f.t.Error("doctor switched a Funnel off")
	return nil
}

// testDoctorEnv is the real environment with a fake Tailscale and a fixed file system type.
func testDoctorEnv(t *testing.T) doctorEnv {
	env := defaultDoctorEnv()
	env.tailscale = fakeTS{t: t}
	env.fsType = func(string) (string, error) { return "ext4", nil }
	return env
}

// gatewayDir is a 0700 data directory with a mcp-gateway.db at the current schema and a heartbeat written at hb.
func gatewayDir(t *testing.T, hb time.Time) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := mcpgw.OpenStore(filepath.Join(root, mcpgw.DBName))
	if err != nil {
		t.Fatal(err)
	}
	if !hb.IsZero() {
		if err := st.PutGatewayMeta(context.Background(), mcpgw.GatewayMeta{Issuer: "https://mcp.example.com", Version: "t"}, hb); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func runDoctorTest(t *testing.T, env doctorEnv, args ...string) (int, string, doctorReport) {
	t.Helper()
	var out, errOut bytes.Buffer
	d := defaultDeps(&out, &errOut)
	code := runDoctorWith(append([]string{"-json"}, args...), d, env)
	var rep doctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("json: %v\n%s\n%s", err, out.String(), errOut.String())
	}
	if rep.ExitCode != code {
		t.Fatalf("exit_code %d, returned %d", rep.ExitCode, code)
	}
	return code, out.String() + errOut.String(), rep
}

func check(t *testing.T, rep doctorReport, id string) doctorCheck {
	t.Helper()
	for _, c := range rep.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", id, rep.Checks)
	return doctorCheck{}
}

func TestDoctorHealthy(t *testing.T) {
	root := gatewayDir(t, time.Now())
	code, out, rep := runDoctorTest(t, testDoctorEnv(t), "-data", root)
	for _, id := range []string{"run-as", "data-dir", "db-file", "filesystem", "sqlite", "schema-version", "heartbeat", "issuer", "tailscale-funnel", "github-token"} {
		if c := check(t, rep, id); c.Status != doctorOK {
			t.Errorf("%s: %+v", id, c)
		}
	}
	if c := check(t, rep, "endpoints"); c.Status != doctorOK || !strings.Contains(c.Summary, "/mcp/ro is forced read-only") ||
		!strings.Contains(c.Summary, "profile=compact") {
		t.Fatalf("endpoints: %+v", c)
	}
	if !strings.Contains(check(t, rep, "schema-version").Summary, "current") {
		t.Fatalf("schema: %+v", check(t, rep, "schema-version"))
	}
	// Only the missing space warns (this directory has no Persona space).
	if code != 1 || rep.Status != doctorWarn || rep.Counts.Warn != 1 || check(t, rep, "space").Status != doctorWarn {
		t.Fatalf("code %d %+v\n%s", code, rep.Counts, out)
	}
	// Read-only: the database was opened immutable (no -wal/-shm left by the closed store), and nothing was created.
	for _, f := range []string{mcpgw.DBName + "-wal", mcpgw.DBName + "-shm", mcpgw.StagingDirName} {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			t.Fatalf("doctor created %s", f)
		}
	}
}

func TestDoctorJSONShapeAndHuman(t *testing.T) {
	root := gatewayDir(t, time.Now())
	var out bytes.Buffer
	code := runDoctorWith([]string{"-data", root, "-json"}, defaultDeps(&out, &out), testDoctorEnv(t))
	var raw map[string]any
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "data", "space", "status", "exit_code", "counts", "checks"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("no %q in %s", k, out.String())
		}
	}
	checks, _ := raw["checks"].([]any)
	if len(checks) < 10 {
		t.Fatalf("checks: %d", len(checks))
	}
	for _, c := range checks {
		m := c.(map[string]any)
		if m["id"] == "" || (m["status"] != "ok" && m["status"] != "warn" && m["status"] != "fail") || m["summary"] == "" {
			t.Fatalf("check: %v", m)
		}
	}
	if raw["exit_code"].(float64) != float64(code) {
		t.Fatal("exit code mismatch")
	}
	out.Reset()
	if c := runDoctorWith([]string{"-data", root}, defaultDeps(&out, &out), testDoctorEnv(t)); c != code {
		t.Fatalf("human %d json %d", c, code)
	}
	if !strings.Contains(out.String(), "OK    data-dir") || !strings.Contains(out.String(), "result: warn (") {
		t.Fatalf("human:\n%s", out.String())
	}
}

func TestDoctorLooseModes(t *testing.T) {
	root := gatewayDir(t, time.Now())
	db := filepath.Join(root, mcpgw.DBName)
	if err := os.Chmod(db, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, rep := runDoctorTest(t, testDoctorEnv(t), "-data", root)
	if c := check(t, rep, "db-file"); c.Status != doctorWarn || !strings.Contains(c.Summary, "0644") || !strings.Contains(c.Fix, "chmod 600") {
		t.Fatalf("db: %+v", c)
	}
	if c := check(t, rep, "data-dir"); c.Status != doctorWarn || !strings.Contains(c.Fix, "chmod 700") {
		t.Fatalf("dir: %+v", c)
	}
	if code != 1 {
		t.Fatalf("code %d", code)
	}
	if err := os.Chmod(db, 0o666); err != nil {
		t.Fatal(err)
	}
	code, _, rep = runDoctorTest(t, testDoctorEnv(t), "-data", root)
	if c := check(t, rep, "db-file"); c.Status != doctorFail || !strings.Contains(c.Summary, "write") {
		t.Fatalf("db: %+v", c)
	}
	if code != 2 || rep.Status != doctorFail {
		t.Fatalf("code %d", code)
	}
}

func TestDoctorOwners(t *testing.T) {
	root := gatewayDir(t, time.Now())
	db := filepath.Join(root, mcpgw.DBName)
	// The database file is root's (a sudo run left it behind); the user is 1000.
	env := testDoctorEnv(t)
	env.euid = func() (uint32, bool) { return 1000, true }
	env.lstat = func(p string) (os.FileInfo, uint32, bool, error) {
		fi, err := os.Lstat(p)
		if err != nil {
			return nil, 0, false, err
		}
		if p == db {
			return fi, 0, true, nil
		}
		return fi, 1000, true, nil
	}
	code, _, rep := runDoctorTest(t, env, "-data", root)
	c := check(t, rep, "db-file")
	if c.Status != doctorFail || !strings.Contains(c.Summary, "owned by root") || !strings.Contains(c.Fix, "chown") {
		t.Fatalf("db: %+v", c)
	}
	if code != 2 {
		t.Fatalf("code %d", code)
	}
	// Another user's directory.
	env.lstat = func(p string) (os.FileInfo, uint32, bool, error) {
		fi, err := os.Lstat(p)
		return fi, 2000, err == nil, err
	}
	_, _, rep = runDoctorTest(t, env, "-data", root)
	if c := check(t, rep, "data-dir"); c.Status != doctorFail || !strings.Contains(c.Summary, "uid 2000") {
		t.Fatalf("dir: %+v", c)
	}
	// Run as root: refused, and the database is not opened.
	env.euid = func() (uint32, bool) { return 0, true }
	code, _, rep = runDoctorTest(t, env, "-data", root)
	if check(t, rep, "run-as").Status != doctorFail || !strings.Contains(check(t, rep, "sqlite").Summary, "not opened as root") || code != 2 {
		t.Fatalf("root: %d %+v", code, rep.Checks)
	}
}

func TestDoctorStaleHeartbeat(t *testing.T) {
	root := gatewayDir(t, time.Now().Add(-10*time.Minute))
	_, _, rep := runDoctorTest(t, testDoctorEnv(t), "-data", root)
	if c := check(t, rep, "heartbeat"); c.Status != doctorWarn || !strings.Contains(c.Summary, "stale") {
		t.Fatalf("heartbeat: %+v", c)
	}
	// No heartbeat at all.
	root = gatewayDir(t, time.Time{})
	_, _, rep = runDoctorTest(t, testDoctorEnv(t), "-data", root)
	if c := check(t, rep, "heartbeat"); c.Status != doctorWarn || !strings.Contains(c.Summary, "never run") {
		t.Fatalf("heartbeat: %+v", c)
	}
}

func TestDoctorMissingDB(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, rep := runDoctorTest(t, testDoctorEnv(t), "-data", root)
	if check(t, rep, "db-file").Status != doctorWarn || check(t, rep, "sqlite").Status != doctorWarn || code != 1 {
		t.Fatalf("%d %+v", code, rep.Checks)
	}
	if _, err := os.Stat(filepath.Join(root, mcpgw.DBName)); err == nil {
		t.Fatal("doctor created the database")
	}
	code, _, rep = runDoctorTest(t, testDoctorEnv(t), "-data", filepath.Join(root, "nope"))
	if check(t, rep, "data-dir").Status != doctorFail || code != 2 {
		t.Fatalf("%d %+v", code, rep.Checks)
	}
}

func TestDoctorIssuer(t *testing.T) {
	root := gatewayDir(t, time.Now())
	for _, bad := range []string{"http://mcp.example.com", "https://mcp.example.com/path", "ftp://x"} {
		code, _, rep := runDoctorTest(t, testDoctorEnv(t), "-data", root, "-issuer", bad)
		if check(t, rep, "issuer").Status != doctorFail || code != 2 {
			t.Fatalf("%s: %d %+v", bad, code, check(t, rep, "issuer"))
		}
	}
	_, _, rep := runDoctorTest(t, testDoctorEnv(t), "-data", root, "-issuer", "https://other.example.com")
	if c := check(t, rep, "issuer"); c.Status != doctorWarn || !strings.Contains(c.Summary, "differs") {
		t.Fatalf("%+v", c)
	}
}

func TestDoctorProbe(t *testing.T) {
	root := gatewayDir(t, time.Now())
	var got []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "" {
			t.Error("probe sent a credential")
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	env := testDoctorEnv(t)
	env.client = srv.Client()
	_, _, rep := runDoctorTest(t, env, "-data", root, "-issuer", srv.URL, "-probe")
	c := check(t, rep, "issuer-probe")
	if c.Status != doctorOK || !strings.Contains(c.Summary, "404") || !strings.Contains(c.Summary, "pairing window is closed") {
		t.Fatalf("probe: %+v", c)
	}
	if len(got) != 1 || got[0] != "GET /.well-known/oauth-protected-resource" {
		t.Fatalf("requests: %v", got)
	}
	// An open window answers the metadata.
	oldGateway := false
	srv2 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res := "/mcp"
		if strings.HasSuffix(r.URL.Path, "/mcp/ro") {
			if oldGateway {
				http.NotFound(w, r)
				return
			}
			res = "/mcp/ro"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"resource": "https://" + r.Host + res})
	}))
	defer srv2.Close()
	env.client = srv2.Client()
	_, _, rep = runDoctorTest(t, env, "-data", root, "-issuer", srv2.URL, "-probe")
	if c := check(t, rep, "issuer-probe"); c.Status != doctorOK || !strings.Contains(c.Summary, "200") {
		t.Fatalf("probe: %+v", c)
	}
	if c := check(t, rep, "issuer-probe-ro"); c.Status != doctorOK || !strings.Contains(c.Summary, srv2.URL+"/mcp/ro") {
		t.Fatalf("probe ro: %+v", c)
	}
	// A gateway older than /mcp/ro warns.
	oldGateway = true
	_, _, rep = runDoctorTest(t, env, "-data", root, "-issuer", srv2.URL, "-probe")
	if c := check(t, rep, "issuer-probe-ro"); c.Status != doctorWarn || !strings.Contains(c.Summary, "predates") {
		t.Fatalf("probe ro (old gateway): %+v", c)
	}
	// Unreachable.
	srv3 := httptest.NewTLSServer(http.NotFoundHandler())
	u := srv3.URL
	srv3.Close()
	_, _, rep = runDoctorTest(t, env, "-data", root, "-issuer", u, "-probe")
	if c := check(t, rep, "issuer-probe"); c.Status != doctorFail {
		t.Fatalf("probe: %+v", c)
	}
	// Without -probe nothing goes out.
	_, _, rep = runDoctorTest(t, env, "-data", root, "-issuer", u)
	for _, c := range rep.Checks {
		if c.ID == "issuer-probe" {
			t.Fatal("probed without -probe")
		}
	}
}

func TestDoctorTailscale(t *testing.T) {
	root := gatewayDir(t, time.Now())
	env := testDoctorEnv(t)
	_, _, rep := runDoctorTest(t, env, "-data", root)
	if c := check(t, rep, "tailscale-funnel"); c.Status != doctorOK || !strings.Contains(c.Summary, "not installed") {
		t.Fatalf("%+v", c)
	}
	env.tailscale = fakeTS{t: t, installed: true}
	_, _, rep = runDoctorTest(t, env, "-data", root)
	if c := check(t, rep, "tailscale-funnel"); c.Status != doctorOK || !strings.Contains(c.Summary, mcpgw.FunnelMissingLogin) {
		t.Fatalf("%+v", c)
	}
	// The owner asked for the Funnel: what is missing now warns.
	st, err := mcpgw.OpenStore(filepath.Join(root, mcpgw.DBName))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RequestFunnel(context.Background(), true, time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	_, _, rep = runDoctorTest(t, env, "-data", root)
	if c := check(t, rep, "tailscale-funnel"); c.Status != doctorWarn {
		t.Fatalf("%+v", c)
	}
}

func TestDoctorFileSystem(t *testing.T) {
	root := gatewayDir(t, time.Now())
	env := testDoctorEnv(t)
	for fs, want := range map[string]doctorStatus{"nfs": doctorFail, "cifs": doctorFail, "smbfs": doctorFail, "fuse": doctorWarn,
		"macfuse": doctorWarn, "apfs": doctorOK, "btrfs": doctorOK} {
		env.fsType = func(string) (string, error) { return fs, nil }
		_, _, rep := runDoctorTest(t, env, "-data", root)
		if c := check(t, rep, "filesystem"); c.Status != want {
			t.Errorf("%s: %+v", fs, c)
		}
	}
	env.fsType = func(string) (string, error) { return "", errors.New("unsupported") }
	_, _, rep := runDoctorTest(t, env, "-data", root)
	if check(t, rep, "filesystem").Status != doctorWarn {
		t.Fatal("unknown fs")
	}
	// A synced folder by path.
	synced := filepath.Join(t.TempDir(), "Dropbox", "data")
	if err := os.MkdirAll(synced, 0o700); err != nil {
		t.Fatal(err)
	}
	env.fsType = func(string) (string, error) { return "ext4", nil }
	_, _, rep = runDoctorTest(t, env, "-data", synced)
	if c := check(t, rep, "filesystem"); c.Status != doctorWarn || !strings.Contains(c.Summary, "synced") {
		t.Fatalf("%+v", c)
	}
	// The real statfs on this computer answers something.
	if name, err := statFSType(root); err != nil || name == "" {
		t.Logf("statfs: %q %v", name, err)
	}
}

func TestDoctorTokenFileNeverLeaks(t *testing.T) {
	root := gatewayDir(t, time.Now())
	dir := t.TempDir()
	const secret = "S3CRETv4lueDoNotPrint0123456789abcdefXYZ"
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good", "github_pat_"+secret+"\n", 0o600)
	loose := write("loose", "github_pat_"+secret+"\n", 0o644)
	classic := write("classic", "ghp_"+secret+"\n", 0o600)
	junk := write("junk", "github_pat_"+secret+" pairing-code "+secret+"\n", 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path string
		want doctorStatus
		msg  string
	}{
		{good, doctorOK, "github_pat_ form ok"},
		{loose, doctorFail, "0644"},
		{classic, doctorFail, "fine-grained"},
		{junk, doctorFail, "exactly one token"},
		{link, doctorFail, "regular file"},
	}
	for _, c := range cases {
		for _, asJSON := range []bool{true, false} {
			args := []string{"-data", root, "-github-ro-token-file", c.path}
			if asJSON {
				args = append(args, "-json")
			}
			var out bytes.Buffer
			runDoctorWith(args, defaultDeps(&out, &out), testDoctorEnv(t))
			s := out.String()
			if strings.Contains(s, secret) || strings.Contains(s, secret[:8]) {
				t.Fatalf("%s: the token leaked:\n%s", c.path, s)
			}
			if !strings.Contains(s, c.msg) {
				t.Fatalf("%s: want %q in\n%s", c.path, c.msg, s)
			}
		}
		_, _, rep := runDoctorTest(t, testDoctorEnv(t), "-data", root, "-github-ro-token-file", c.path)
		if got := check(t, rep, "github-token").Status; got != c.want {
			t.Fatalf("%s: %s", c.path, got)
		}
	}
}

func TestDoctorFlagsAndRegistration(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"doctor", "-h"}, &out, &errOut); code != 0 || !strings.Contains(errOut.String(), "-probe") {
		t.Fatalf("help: %d %s", code, errOut.String())
	}
	if code := run([]string{"doctor", "extra"}, &out, &errOut); code != 2 {
		t.Fatalf("extra arg: %d", code)
	}
	out.Reset()
	run([]string{"help"}, &out, &errOut)
	if !strings.Contains(out.String(), "personal-agent-club doctor") {
		t.Fatal("usage does not list doctor")
	}
}
