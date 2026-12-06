package safearchive

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func extractTo(t *testing.T, kind string, es []entry, lim Limits) (string, Report, error) {
	t.Helper()
	dir := t.TempDir()
	arc := filepath.Join(dir, kind)
	if strings.HasSuffix(kind, ".zip") {
		writeZip(t, arc, es, zip.Deflate)
	} else {
		writeTarGz(t, arc, es)
	}
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	rep, err := Extract(arc, out, lim)
	return out, rep, err
}

var testLimits = Limits{MaxRatio: 100000, MaxBytes: 16 << 20, MaxFiles: 100, ScanBytes: DefaultLimits.ScanBytes}

// An archive cannot bring its own *.quarantined names: they would pose as, or collide with, quarantined files.
func TestExtractRefusesQuarantinedNames(t *testing.T) {
	for _, kind := range []string{"a.zip", "a.tar.gz"} {
		for _, name := range []string{"notes.txt.quarantined", ".vscode.quarantined/settings.json", "a/B.QUARANTINED"} {
			_, _, err := extractTo(t, kind, []entry{{name: "ok.txt", body: []byte("x")}, {name: name, body: []byte("x")}}, testLimits)
			if !errors.Is(err, ErrBlocked) {
				t.Errorf("%s %s: %v", kind, name, err)
			}
		}
		// A real toolchain folder next to a pretend quarantined one fails too, in either order.
		_, _, err := extractTo(t, kind, []entry{{name: ".vscode/settings.json", body: []byte("{}")},
			{name: ".vscode.quarantined/settings.json", body: []byte("{}")}}, testLimits)
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("%s collision: %v", kind, err)
		}
	}
}

// Entries differing only in case are one file on case-insensitive file systems: the second fails the archive.
func TestExtractCaseInsensitiveDuplicates(t *testing.T) {
	for _, kind := range []string{"a.zip", "a.tar.gz"} {
		for _, pair := range [][2]string{{"Readme.md", "README.md"}, {".VSCODE/settings.json", ".vscode/settings.json"}, {"dir/A.txt", "DIR/a.txt"}} {
			_, _, err := extractTo(t, kind, []entry{{name: pair[0], body: []byte("1")}, {name: pair[1], body: []byte("2")}}, testLimits)
			if !errors.Is(err, ErrBlocked) || !strings.Contains(err.Error(), "twice") {
				t.Errorf("%s %v: %v", kind, pair, err)
			}
		}
	}
}

// A toolchain file that also carries a credential is renamed once, and its secret is still reported.
func TestExtractNoDoubleQuarantine(t *testing.T) {
	out, rep, err := extractTo(t, "a.zip", []entry{{name: ".mcp.json", body: []byte(`{"token":"` + fakeSecret() + `"}`)},
		{name: ".claude/settings.json", body: []byte(fakeSecret())}}, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".mcp.json.quarantined", ".claude.quarantined/settings.json.quarantined"} {
		if _, err := os.Stat(filepath.Join(out, want)); err != nil {
			t.Errorf("%s missing", want)
		}
	}
	if _, err := os.Stat(filepath.Join(out, ".mcp.json.quarantined.quarantined")); err == nil {
		t.Fatal("renamed twice")
	}
	if len(rep.Secrets) != 1 || rep.Secrets[0] != "github_token" {
		t.Fatalf("secrets: %v", rep.Secrets)
	}
	for _, q := range rep.Quarantined {
		if strings.Contains(q, QuarantineSuffix+QuarantineSuffix) {
			t.Errorf("double suffix reported: %s", q)
		}
	}
}

// The newer editor, agent and git configuration names are quarantined too.
func TestExtendedToolchainNames(t *testing.T) {
	for _, n := range []string{".gitattributes", ".gitconfig", ".zed/settings.json", ".codex/config.toml", ".gemini/settings.json", "x/.GEMINI/a"} {
		if !IsToolchainConfig(n) {
			t.Errorf("%s not toolchain configuration", n)
		}
	}
	out, _, err := extractTo(t, "a.tar.gz", []entry{{name: ".gitattributes", body: []byte("* filter=x")},
		{name: ".codex/config.toml", body: []byte("x")}}, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".gitattributes.quarantined", ".codex.quarantined/config.toml"} {
		if _, err := os.Stat(filepath.Join(out, want)); err != nil {
			t.Errorf("%s missing", want)
		}
	}
}

// The gateway's own token formats are credentials, and 2 MiB of each file is scanned.
func TestGatewayTokensAndScanDepth(t *testing.T) {
	for _, p := range []string{"at", "rt", "cs", "ac", "up"} {
		tok := "egw_" + p + "_" + strings.Repeat("Ab3-_", 5)
		if k := FindSecrets([]byte("x " + tok + " y")); len(k) != 1 || k[0] != "ensemble_gateway_token" {
			t.Errorf("%s: %v", tok, k)
		}
		if strings.Contains(RedactSecrets(tok), tok) {
			t.Errorf("%s not redacted", tok)
		}
	}
	if k := FindSecrets([]byte("egw_xx_" + strings.Repeat("a", 30))); len(k) != 0 {
		t.Errorf("unknown prefix matched: %v", k)
	}
	if DefaultLimits.ScanBytes != 2<<20 {
		t.Fatalf("ScanBytes %d", DefaultLimits.ScanBytes)
	}
	// A secret 1.5 MiB into a file is found with the default scan depth.
	body := append([]byte(strings.Repeat("a", 3<<19)), []byte(" "+fakeSecret())...)
	out, rep, err := extractTo(t, "a.zip", []entry{{name: "big.txt", body: body}}, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Secrets) != 1 {
		t.Fatalf("deep secret missed: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(out, "big.txt.quarantined")); err != nil {
		t.Fatal("deep secret not quarantined")
	}
}
