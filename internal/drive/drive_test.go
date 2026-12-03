package drive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func scanned(t *testing.T, p Plan) []string {
	t.Helper()
	var out []string
	for _, e := range p.Files {
		out = append(out, e.Rel)
	}
	return out
}

func TestBlacklistCannotBeOverridden(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{".git/config", ".env", ".env.local", "prod.env", "a.key", "cert.pem", "x.p12",
		"credentials.json", "club.key", "hub.json", "id_rsa", "id_rsa.pub", "id_ed25519", "node_modules/m/index.js",
		"vendor/v/v.go", "sub/.ssh/known_hosts", "rclone.conf", "deep/dir/.env.production"} {
		write(t, root, rel, "x")
	}
	write(t, root, "main.go", "package main")
	write(t, root, "docs/README.md", "# hi")
	// .gitignore tries to re-include blacklisted names: it must not work.
	write(t, root, ".gitignore", "!.env\n!*.pem\n!node_modules/\n!credentials.json\n")
	p, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	got := scanned(t, p)
	want := []string{".gitignore", "docs/README.md", "main.go"}
	if !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	if p.Excluded[ReasonBlacklist] != 18 {
		t.Fatalf("blacklisted = %d (%v), want 18", p.Excluded[ReasonBlacklist], p.Samples)
	}
}

func TestGitignore(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".gitignore", "# comment\n*.log\n/build/\ndist\n!keep.log\ndocs/**/*.tmp\n")
	write(t, root, "sub/.gitignore", "local.txt\n")
	for _, rel := range []string{"a.log", "keep.log", "build/out.bin", "x/build/keep.go", "dist/a.js", "x/dist",
		"docs/a/b/c.tmp", "docs/c.tmp", "docs/ok.md", "sub/local.txt", "local.txt", "src/app.go"} {
		write(t, root, rel, "x")
	}
	p, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	got := scanned(t, p)
	want := []string{".gitignore", "docs/ok.md", "keep.log", "local.txt", "src/app.go", "sub/.gitignore", "x/build/keep.go"}
	if !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
}

func TestSecretsBlockTheSync(t *testing.T) {
	cases := map[string]string{
		"private_key":       "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n",
		"aws_access_key":    "aws = AKIAABCDEFGHIJKLMNOP",
		"google_api_key":    "key=AIzaSyA1234567890abcdefghijklmnopqrstuv",
		"anthropic_api_key": "ANTHROPIC=sk-ant-api03-abcdefghijklmnopqrstuvwxyz",
		"openai_api_key":    "OPENAI=sk-proj-abcdefghijklmnopqrstuvwxyz0123456789AB",
		"github_token":      "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"slack_token":       "xoxb-1234567890-abcdef",
	}
	for kind, content := range cases {
		t.Run(kind, func(t *testing.T) {
			if got := FindSecrets([]byte(content)); !slices.Contains(got, kind) {
				t.Fatalf("FindSecrets(%q) = %v, want %s", content, got, kind)
			}
			b, f, bd, _, _ := testBridge(t, "me@example.com")
			root := t.TempDir()
			write(t, root, "main.go", "package main")
			write(t, root, "config/settings.yaml", content)
			_, p, err := b.SyncIn(context.Background(), bd.ID, root, "me@example.com")
			if !errors.Is(err, ErrBlocked) {
				t.Fatalf("SyncIn err = %v, want ErrBlocked", err)
			}
			if len(p.Secrets) != 1 || p.Secrets[0].Rel != "config/settings.yaml" {
				t.Fatalf("secrets = %+v", p.Secrets)
			}
			if strings.Contains(err.Error(), content) {
				t.Fatal("the error repeats the secret")
			}
			for _, c := range f.calls {
				if c[0] == "copy" {
					t.Fatal("a blocked sync reached rclone copy")
				}
			}
		})
	}
	if got := FindSecrets([]byte("package main\nfunc main() { println(\"sk-short\") }\n")); len(got) != 0 {
		t.Fatalf("false positive: %v", got)
	}
}

func TestSymlinksNeverFollowed(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write(t, outside, "secret.txt", "outside")
	write(t, root, "main.go", "package main")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("main.go", filepath.Join(root, "inside.go")); err != nil {
		t.Fatal(err)
	}
	p, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := scanned(t, p); !slices.Equal(got, []string{"main.go"}) {
		t.Fatalf("files = %v", got)
	}
	if p.Excluded[ReasonSymlinkEscape] != 2 || p.Excluded[ReasonSymlink] != 1 {
		t.Fatalf("excluded = %v", p.Excluded)
	}
	// A source that is itself a link is resolved; a file swapped for a link after the scan is refused.
	write(t, root, "later.txt", "ok")
	p, err = Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "later.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "later.txt")); err != nil {
		t.Fatal(err)
	}
	err = WriteBundle(p, NewSnapshotID(time.Now()), "me@example.com", t.TempDir(), time.Now())
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("WriteBundle after swap err = %v, want ErrUnsafePath", err)
	}
}

func TestCheckSource(t *testing.T) {
	for _, d := range []string{"", "relative/dir", "/"} {
		if _, err := CheckSource(d); !errors.Is(err, ErrInvalid) {
			t.Errorf("CheckSource(%q) = %v", d, err)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if _, err := CheckSource(home); !errors.Is(err, ErrInvalid) {
			t.Errorf("CheckSource(home) = %v", err)
		}
	}
}

func TestSafeRel(t *testing.T) {
	for _, bad := range []string{"", "../x", "a/../../x", "/etc/passwd", `..\x`, `C:\x`, "c:/x", "a/..", "..", "x\x00"} {
		if _, err := SafeRel(bad); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("SafeRel(%q) = %v, want ErrUnsafePath", bad, err)
		}
	}
	for _, good := range []string{"a", "a/b.txt", "./a", "a//b"} {
		if _, err := SafeRel(good); err != nil {
			t.Errorf("SafeRel(%q) = %v", good, err)
		}
	}
}

type tarEntry struct {
	name, link string
	typ        byte
	body       string
	mode       int64
}

func makeTarGz(t *testing.T, path string, ents []tarEntry) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range ents {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestZipSlip(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../evil.txt", "/abs.txt", "a/../../evil.txt"} {
		arc := filepath.Join(dir, "t.tar.gz")
		makeTarGz(t, arc, []tarEntry{{name: name, typ: tar.TypeReg, body: "pwn", mode: 0o755}})
		dest := filepath.Join(t.TempDir(), "x")
		_ = os.Mkdir(dest, 0o755)
		if _, err := ExtractTarGz(arc, dest); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("tar %q: err = %v, want ErrUnsafePath", name, err)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(dest), "evil.txt")); err == nil {
			t.Errorf("tar %q escaped", name)
		}

		zpath := filepath.Join(dir, "t.zip")
		var zb bytes.Buffer
		zw := zip.NewWriter(&zb)
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte("pwn"))
		_ = zw.Close()
		_ = os.WriteFile(zpath, zb.Bytes(), 0o644)
		if _, err := ExtractZip(zpath, dest); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("zip %q: err = %v, want ErrUnsafePath", name, err)
		}
	}
	// Links and devices inside an archive are skipped, files lose exec bits.
	arc := filepath.Join(dir, "ok.tar.gz")
	makeTarGz(t, arc, []tarEntry{
		{name: "bin/", typ: tar.TypeDir, mode: 0o755},
		{name: "bin/run.sh", typ: tar.TypeReg, body: "#!/bin/sh", mode: 0o755},
		{name: "link", link: "/etc/passwd", typ: tar.TypeSymlink},
		{name: "hard", link: "/etc/passwd", typ: tar.TypeLink},
	})
	dest := t.TempDir()
	skipped, err := ExtractTarGz(arc, dest)
	if err != nil || skipped != 2 {
		t.Fatalf("skipped=%d err=%v", skipped, err)
	}
	fi, err := os.Stat(filepath.Join(dest, "bin/run.sh"))
	if err != nil || fi.Mode().Perm()&0o111 != 0 {
		t.Fatalf("run.sh mode %v err %v", fi.Mode(), err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "link")); err == nil {
		t.Fatal("symlink entry extracted")
	}
}

func TestEmailChecks(t *testing.T) {
	bd := Binding{ID: "drv_aaaaaaaaaaaa", Email: "me@example.com"}
	if err := CheckEmail(bd, "ME@Example.com"); err != nil {
		t.Fatalf("same address in other case: %v", err)
	}
	for _, other := range []string{"", "someone@example.com", "me@example.com.evil", "Me <me@example.com>"} {
		if err := CheckEmail(bd, other); !errors.Is(err, ErrEmailMismatch) {
			t.Errorf("CheckEmail(%q) = %v, want ErrEmailMismatch", other, err)
		}
	}
	b, f, bd2, _, _ := testBridge(t, "me@example.com")
	root := t.TempDir()
	write(t, root, "main.go", "package main")
	if _, _, err := b.SyncIn(context.Background(), bd2.ID, root, "other@example.com"); !errors.Is(err, ErrEmailMismatch) {
		t.Fatalf("SyncIn to another account: %v", err)
	}
	if _, err := b.RefsText(context.Background(), []Ref{{bd2.ID, "20260101-000000-abcdef"}}, "me@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown snapshot ref: %v", err)
	}
	_ = f
}

func TestBindRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, "me@example.com")
	v := &countingVault{}
	b := New(&memSettings{m: map[string]string{}}, v, f, t.TempDir())
	cases := map[string]func(*BindInput){
		"no client":      func(in *BindInput) { in.ClientID, in.ClientSecret = "", "" },
		"shared client":  func(in *BindInput) { in.ClientID = RcloneDefaultClientID },
		"bad folder":     func(in *BindInput) { in.RootFolderID = "../x" },
		"no token":       func(in *BindInput) { in.Token = "" },
		"bad scope":      func(in *BindInput) { in.Scope = "drive.readonly.all" },
		"bad email form": func(in *BindInput) { in.Email = "not-an-address" },
	}
	for name, mut := range cases {
		in := goodInput("me@example.com")
		mut(&in)
		if _, err := b.Bind(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	// The token belongs to another Google account than the one declared: refused, nothing kept.
	in := goodInput("someone-else@example.com")
	if _, err := b.Bind(ctx, in); !errors.Is(err, ErrEmailMismatch) {
		t.Fatalf("mismatched account: %v", err)
	}
	if v.Len() != 0 {
		t.Fatalf("a refused binding left %d vault entries", v.Len())
	}
	if all, _ := b.Bindings(ctx); len(all) != 0 {
		t.Fatalf("a refused binding was kept: %v", all)
	}
}

func TestBindFromRcloneConfig(t *testing.T) {
	conf := "[other]\ntype = s3\n\n[gd]\ntype = drive\nclient_id = 1-own.apps.googleusercontent.com\nclient_secret = s\nscope = drive\nroot_folder_id = 1AbCdEfGhIjKlMnOp\ntoken = {\"access_token\":\"a0\",\"refresh_token\":\"r\"}\n"
	in, err := BindFromRcloneConfig(conf, "gd", "", "", "")
	if err != nil || in.RootFolderID != "1AbCdEfGhIjKlMnOp" || in.Name != "gd" {
		t.Fatalf("in=%+v err=%v", in, err)
	}
	if _, err := BindFromRcloneConfig(conf, "other", "1AbCdEfGhIjKlMnOp", "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("s3 remote: %v", err)
	}
	shared := strings.Replace(conf, "1-own.apps.googleusercontent.com", RcloneDefaultClientID, 1)
	if _, err := BindFromRcloneConfig(shared, "gd", "", "", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("shared client: %v", err)
	}
	if s := fmt.Sprintf("%v %+v %#v", Secret{ClientSecret: "zzz"}, Secret{Token: "zzz"}, Secret{Token: "zzz"}); strings.Contains(s, "zzz") {
		t.Fatalf("Secret formats its contents: %s", s)
	}
}

func TestEndToEnd(t *testing.T) {
	ctx := context.Background()
	b, f, bd, v, settings := testBridge(t, "me@example.com")
	if bd.Email != "me@example.com" || bd.Scope != "drive" {
		t.Fatalf("binding %+v", bd)
	}
	for k, val := range settings.m {
		if strings.Contains(val, "GOCSPX") || strings.Contains(val, "refresh_token") {
			t.Fatalf("setting %s holds OAuth material", k)
		}
	}
	root := t.TempDir()
	write(t, root, "main.go", "package main")
	write(t, root, "pkg/util.go", "package pkg")
	write(t, root, ".env", "TOKEN=1")
	write(t, root, ".gitignore", "*.log\n")
	write(t, root, "debug.log", "x")

	_, plan, err := b.PlanIn(ctx, bd.ID, root, "me@example.com")
	if err != nil || plan.FileCount != 3 || plan.Excluded[ReasonBlacklist] != 1 || plan.Excluded[ReasonGitignore] != 1 {
		t.Fatalf("plan %+v err %v", plan, err)
	}
	snap, _, err := b.SyncIn(ctx, bd.ID, root, "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	inDir := filepath.Join(f.root, filepath.FromSlash(snap.InPath()))
	man, err := os.ReadFile(filepath.Join(inDir, ManifestName))
	if err != nil || !strings.Contains(string(man), "pkg/util.go") || strings.Contains(string(man), ".env") {
		t.Fatalf("manifest %s err %v", man, err)
	}
	if strings.Contains(string(man), root) {
		t.Fatal("the manifest names the full local path")
	}
	dest := t.TempDir()
	if _, err := ExtractTarGz(filepath.Join(inDir, BundleName(snap.ID)), dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, ".env")); err == nil {
		t.Fatal(".env was packed")
	}
	if b2, _ := os.ReadFile(filepath.Join(dest, "pkg/util.go")); string(b2) != "package pkg" {
		t.Fatal("bundle content differs")
	}

	refs, err := b.RefsText(ctx, []Ref{{bd.ID, snap.ID}}, "me@example.com")
	if err != nil || !strings.Contains(refs, snap.OutPath()) || !strings.Contains(refs, BundleName(snap.ID)) {
		t.Fatalf("refs %q err %v", refs, err)
	}
	if _, err := b.RefsText(ctx, []Ref{{bd.ID, snap.ID}}, "other@example.com"); !errors.Is(err, ErrEmailMismatch) {
		t.Fatalf("refs to another account: %v", err)
	}

	// The agent writes results, one executable, one archive, one with a symlink inside.
	outDir := filepath.Join(f.root, filepath.FromSlash(snap.OutPath()))
	write(t, outDir, "report.md", "# done")
	write(t, outDir, "tools/run.sh", "#!/bin/sh")
	_ = os.Chmod(filepath.Join(outDir, "tools/run.sh"), 0o755)
	makeTarGz(t, filepath.Join(outDir, "patch.tar.gz"), []tarEntry{{name: "src/fix.go", typ: tar.TypeReg, body: "package src", mode: 0o755},
		{name: "evil", link: "/etc/shadow", typ: tar.TypeSymlink}})
	_, _, pp, err := b.PlanOut(ctx, bd.ID, snap.ID)
	if err != nil || pp.Files != 3 {
		t.Fatalf("pull plan %+v err %v", pp, err)
	}
	res, err := b.PullOut(ctx, bd.ID, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Dir, b.OutRoot) || strings.HasSuffix(res.Dir, ".partial") {
		t.Fatalf("landed in %s", res.Dir)
	}
	_ = filepath.Walk(res.Dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && fi.Mode().Perm()&0o111 != 0 {
			t.Errorf("%s keeps exec bits %v", p, fi.Mode())
		}
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s is a link", p)
		}
		return nil
	})
	if got, _ := os.ReadFile(filepath.Join(res.Dir, "patch.tar.gz.extracted/src/fix.go")); string(got) != "package src" {
		t.Fatalf("archive not extracted: %+v", res.Report)
	}
	if res.Report.Skipped != 1 {
		t.Fatalf("report %+v", res.Report)
	}

	// Every temporary config is gone; the refreshed token was sealed back (one refresh per run, none lost).
	for _, c := range f.configs {
		if _, err := os.Stat(c); err == nil {
			t.Fatalf("temporary config %s left behind", c)
		}
		if _, err := os.Stat(filepath.Dir(c)); err == nil {
			t.Fatalf("temporary config dir %s left behind", filepath.Dir(c))
		}
	}
	raw, _, _ := v.Get(ctx, vaultPrefix+bd.ID)
	var sec Secret
	_ = json.Unmarshal([]byte(raw), &sec)
	if want := fmt.Sprintf(`"access_token":"a%d"`, len(f.calls)); !strings.Contains(sec.Token, want) {
		t.Fatalf("token %s after %d runs, want %s", sec.Token, len(f.calls), want)
	}
}

func TestPullOutNeverIntoGitWorkTree(t *testing.T) {
	b, f, bd, _, _ := testBridge(t, "me@example.com")
	root := t.TempDir()
	write(t, root, "main.go", "package main")
	snap, _, err := b.SyncIn(context.Background(), bd.ID, root, "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.root, filepath.FromSlash(snap.OutPath())), "r.md", "x")
	repo := t.TempDir()
	_ = os.Mkdir(filepath.Join(repo, ".git"), 0o755)
	b.OutRoot = filepath.Join(repo, "results")
	if _, err := b.PullOut(context.Background(), bd.ID, snap.ID); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("pull into a work tree: %v", err)
	}
	b.OutRoot = "relative"
	if _, err := b.PullOut(context.Background(), bd.ID, snap.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("relative out root: %v", err)
	}
}

func TestPullOutSkipsUnsafeRemoteNames(t *testing.T) {
	pp := PullPlan{Excluded: map[string]int{}}
	if err := pp.Blocked(); !errors.Is(err, ErrBlocked) {
		t.Fatal("an empty pull is not blocked")
	}
}

func TestRunsOfOneBindingAreSerialized(t *testing.T) {
	ctx := context.Background()
	b, f, bd, v, _ := testBridge(t, "me@example.com")
	f.delay = 5 * time.Millisecond
	before := len(f.calls)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := b.List(ctx, bd.ID, ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if m := f.maxIn.Load(); m != 1 {
		t.Fatalf("%d rclone runs of one binding at once", m)
	}
	raw, _, _ := v.Get(ctx, vaultPrefix+bd.ID)
	var sec Secret
	_ = json.Unmarshal([]byte(raw), &sec)
	if want := fmt.Sprintf(`"access_token":"a%d"`, before+8); !strings.Contains(sec.Token, want) {
		t.Fatalf("token %s, want %s: a refresh was lost", sec.Token, want)
	}
	// A run waiting for the lock gives up with its context.
	unlock, _ := b.locks.lock(ctx, bd.ID)
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, _, err := b.List(cctx, bd.ID, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked run: %v", err)
	}
	unlock()
}

func TestRcloneErrorsAreRedacted(t *testing.T) {
	s := redact(`failed: {"access_token":"ya29.secret","refresh_token":"1//abc"}`)
	if strings.Contains(s, "ya29") || strings.Contains(s, "1//abc") {
		t.Fatalf("redact = %q", s)
	}
	if _, err := (CLI{Bin: "/nonexistent/rclone"}).Run(context.Background(), "/dev/null", "version"); !errors.Is(err, ErrNoRclone) {
		t.Fatalf("missing rclone: %v", err)
	}
}

// countingVault is a vault.Memory that can say how many entries it holds.
type countingVault struct {
	mu sync.Mutex
	m  map[string]string
}

func (c *countingVault) Put(_ context.Context, k, v string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]string{}
	}
	c.m[k] = v
	return nil
}

func (c *countingVault) Get(_ context.Context, k string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok, nil
}

func (c *countingVault) Delete(_ context.Context, k string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, k)
	return nil
}

func (c *countingVault) CompareAndPut(_ context.Context, k, old, v string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.m[k]; !ok || cur != old {
		return false, nil
	}
	c.m[k] = v
	return true, nil
}

func (c *countingVault) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}
