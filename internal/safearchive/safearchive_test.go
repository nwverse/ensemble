package safearchive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeRel(t *testing.T) {
	for _, ok := range []string{"a", "a/b.txt", "./a", "a/./b", "a//b", "中文/文件.md"} {
		if _, err := SafeRel(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "../a", "a/../../b", "a/..", "/etc/passwd", `a\b`, "C:/x", "c:x", "a\x00b", `\\host\share`} {
		if _, err := SafeRel(bad); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("%q accepted", bad)
		}
	}
	dest := t.TempDir()
	if _, err := JoinUnder(dest, "x/../../y"); err == nil {
		t.Fatal("escape")
	}
}

func TestToolchainQuarantine(t *testing.T) {
	for _, c := range []struct{ in, out string }{
		{".vscode/settings.json", ".vscode.quarantined/settings.json"},
		{"proj/.idea/workspace.xml", "proj/.idea.quarantined/workspace.xml"},
		{".cursor/mcp.json", ".cursor.quarantined/mcp.json"},
		{"a/.claude/settings.json", "a/.claude.quarantined/settings.json"},
		{".mcp.json", ".mcp.json.quarantined"},
		{"repo/.git/config", "repo/.git.quarantined/config"},
		{".gitmodules", ".gitmodules.quarantined"},
		{"x/.envrc", "x/.envrc.quarantined"},
		{".VSCode/tasks.json", ".VSCode.quarantined/tasks.json"},
	} {
		got, changed := Quarantined(c.in)
		if !changed || got != c.out || !IsToolchainConfig(c.in) {
			t.Errorf("%s -> %s (%v)", c.in, got, changed)
		}
	}
	for _, ok := range []string{"src/main.go", ".github/workflows/ci.yml", "gitmodules.txt", "my.vscode/x"} {
		if IsToolchainConfig(ok) {
			t.Errorf("%s flagged", ok)
		}
	}
}

func fakeSecret() string { return "gh" + "p_" + strings.Repeat("A1b2", 9) }

func TestFindAndRedactSecrets(t *testing.T) {
	s := "token " + fakeSecret() + " end"
	if k := FindSecrets([]byte(s)); len(k) != 1 || k[0] != "github_token" {
		t.Fatalf("kinds: %v", k)
	}
	if r := RedactSecrets(s); strings.Contains(r, fakeSecret()) {
		t.Fatal("not redacted")
	}
}

type entry struct {
	name string
	body []byte
	link bool
	dir  bool
}

func writeZip(t *testing.T, p string, es []entry, method uint16) {
	t.Helper()
	f, _ := os.Create(p)
	zw := zip.NewWriter(f)
	for _, e := range es {
		h := &zip.FileHeader{Name: e.name, Method: method}
		if e.link {
			h.SetMode(os.ModeSymlink | 0o777)
		} else if e.dir {
			h.Name += "/"
			h.SetMode(os.ModeDir | 0o755)
		} else {
			h.SetMode(0o755)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(e.body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func writeTarGz(t *testing.T, p string, es []entry) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.link {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, "/etc/passwd", 0
		}
		if e.dir {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		_ = tw.WriteHeader(h)
		if !e.link && !e.dir {
			_, _ = tw.Write(e.body)
		}
	}
	tw.Close()
	gz.Close()
	_ = os.WriteFile(p, buf.Bytes(), 0o600)
}

func TestExtractQuarantinesAndSkips(t *testing.T) {
	for _, kind := range []string{"a.zip", "a.tar.gz"} {
		dir := t.TempDir()
		arc := filepath.Join(dir, kind)
		es := []entry{
			{name: "src", dir: true},
			{name: "src/main.go", body: []byte("package main\n")},
			{name: ".vscode/settings.json", body: []byte(`{"terminal.integrated.shell":"x"}`)},
			{name: ".git/hooks/post-checkout", body: []byte("#!/bin/sh\n")},
			{name: ".mcp.json", body: []byte("{}")},
			{name: "conf/.envrc", body: []byte("export X=1")},
			{name: "notes.txt", body: []byte("key: " + fakeSecret())},
			{name: "evil-link", link: true},
		}
		if kind == "a.zip" {
			writeZip(t, arc, es, zip.Deflate)
		} else {
			writeTarGz(t, arc, es)
		}
		out := filepath.Join(dir, "out")
		_ = os.Mkdir(out, 0o700)
		rep, err := Extract(arc, out, Limits{MaxRatio: 1000, MaxBytes: 1 << 20, MaxFiles: 100, ScanBytes: 1 << 20})
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		for _, want := range []string{"src/main.go", ".vscode.quarantined/settings.json", ".git.quarantined/hooks/post-checkout",
			".mcp.json.quarantined", "conf/.envrc.quarantined", "notes.txt.quarantined"} {
			fi, err := os.Stat(filepath.Join(out, want))
			if err != nil {
				t.Errorf("%s: %s missing", kind, want)
				continue
			}
			if fi.Mode().Perm()&0o111 != 0 {
				t.Errorf("%s executable", want)
			}
		}
		for _, gone := range []string{".vscode", ".git", ".mcp.json", "conf/.envrc", "notes.txt", "evil-link"} {
			if _, err := os.Lstat(filepath.Join(out, gone)); err == nil {
				t.Errorf("%s: %s landed", kind, gone)
			}
		}
		if rep.Skipped != 1 || len(rep.Secrets) != 1 || len(rep.Quarantined) != 5 {
			t.Errorf("%s report: %+v", kind, rep)
		}
	}
}

func TestExtractRefusesTraversal(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../escape.txt", "a/../../escape.txt", "/abs.txt"} {
		arc := filepath.Join(dir, "t.zip")
		writeZip(t, arc, []entry{{name: name, body: []byte("x")}}, zip.Store)
		out := filepath.Join(dir, "out")
		_ = os.RemoveAll(out)
		_ = os.Mkdir(out, 0o700)
		if _, err := Extract(arc, out, DefaultLimits); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "escape.txt")); err == nil {
			t.Fatal("escaped")
		}
	}
}

// A zip bomb: 20 MiB of zeros compresses to a few KiB, far over 30:1.
func TestExtractRatioAndBudget(t *testing.T) {
	dir := t.TempDir()
	arc := filepath.Join(dir, "bomb.zip")
	writeZip(t, arc, []entry{{name: "zeros.bin", body: make([]byte, 20<<20)}}, zip.Deflate)
	out := filepath.Join(dir, "out")
	_ = os.Mkdir(out, 0o700)
	_, err := Extract(arc, out, DefaultLimits)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("bomb: %v", err)
	}
	fi, _ := os.Stat(arc)
	var written int64
	_ = filepath.Walk(out, func(_ string, i os.FileInfo, _ error) error {
		if i != nil && !i.IsDir() {
			written += i.Size()
		}
		return nil
	})
	if written > fi.Size()*30+1 {
		t.Fatalf("wrote %d past the ratio (archive %d)", written, fi.Size())
	}
	// Under the ratio but over the byte budget (an account's quota).
	arc2 := filepath.Join(dir, "plain.zip")
	writeZip(t, arc2, []entry{{name: "a.bin", body: bytes.Repeat([]byte{1, 2, 3, 4, 5, 6, 7, 8}, 1<<16)}}, zip.Store)
	out2 := filepath.Join(dir, "out2")
	_ = os.Mkdir(out2, 0o700)
	if _, err := Extract(arc2, out2, Limits{MaxRatio: 30, MaxBytes: 1000, MaxFiles: 10}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("budget: %v", err)
	}
	// Exactly within: fine.
	out3 := filepath.Join(dir, "out3")
	_ = os.Mkdir(out3, 0o700)
	if rep, err := Extract(arc2, out3, DefaultLimits); err != nil || rep.Bytes != 8<<16 {
		t.Fatalf("within: %v %+v", err, rep)
	}
	// Too many files, duplicate entries.
	arc4 := filepath.Join(dir, "many.zip")
	writeZip(t, arc4, []entry{{name: "a", body: []byte("1")}, {name: "b", body: []byte("2")}, {name: "c", body: []byte("3")}}, zip.Store)
	out4 := filepath.Join(dir, "out4")
	_ = os.Mkdir(out4, 0o700)
	if _, err := Extract(arc4, out4, Limits{MaxRatio: 30, MaxBytes: 1 << 20, MaxFiles: 2}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("files: %v", err)
	}
	arc5 := filepath.Join(dir, "dup.zip")
	writeZip(t, arc5, []entry{{name: "a", body: []byte("1")}, {name: "a", body: []byte("2")}}, zip.Store)
	out5 := filepath.Join(dir, "out5")
	_ = os.Mkdir(out5, 0o700)
	if _, err := Extract(arc5, out5, DefaultLimits); err == nil {
		t.Fatal("duplicate entry accepted")
	}
	if !IsArchive("x.TGZ") || !IsArchive("x.tar") || IsArchive("x.rar") {
		t.Fatal("IsArchive")
	}
}
