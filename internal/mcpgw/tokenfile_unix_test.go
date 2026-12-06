//go:build unix

package mcpgw

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testPAT = "github_pat_11TESTONLY0000000000_abcdefghijklmnopqrstuvwxyz0123456789"

func TestLoadGitHubTokenFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("ro.token", testPAT+"\n", 0o600)
	if tok, err := LoadGitHubTokenFile(good, dir); err != nil || tok != testPAT {
		t.Fatalf("good: %v", err)
	}
	if tok, err := LoadGitHubTokenFile(write("ro400.token", testPAT, 0o400), dir); err != nil || tok != testPAT {
		t.Fatalf("0400: %v", err)
	}
	link := filepath.Join(dir, "link.token")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"group readable": write("g.token", testPAT, 0o640),
		"world readable": write("w.token", testPAT, 0o604),
		"group writable": write("gw.token", testPAT, 0o620),
		"a link":         link,
		"a directory":    dir,
		"missing":        filepath.Join(dir, "none"),
		"empty":          write("empty.token", "\n", 0o600),
		"classic token":  write("classic.token", "ghp_0123456789abcdefghij0123456789abcdef", 0o600),
		"oauth token":    write("oauth.token", "gho_0123456789abcdefghij0123456789abcdef", 0o600),
		"two tokens":     write("two.token", testPAT+"\n"+testPAT, 0o600),
		"header inject":  write("inj.token", testPAT+"\r\nX-Evil: 1", 0o600),
		"huge":           write("huge.token", "github_pat_"+strings.Repeat("a", 600), 0o600),
	}
	for name, p := range cases {
		_, err := LoadGitHubTokenFile(p, dir)
		if err == nil {
			t.Errorf("%s accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "TESTONLY") || strings.Contains(err.Error(), "0123456789abcdef") {
			t.Errorf("%s: the error echoes the token: %v", name, err)
		}
	}
	// Owner checks: a file owned by another user than the data directory's, or a data directory not the current
	// user's, are refused.
	euid := uint32(os.Geteuid())
	if _, err := loadTokenFile(good, euid+1, euid); err == nil {
		t.Fatal("data directory of another user accepted")
	}
	if _, err := loadTokenFile(good, euid, euid); err != nil {
		t.Fatalf("same user: %v", err)
	}
	if _, err := LoadGitHubTokenFile(good, filepath.Join(dir, "nodir")); err == nil {
		t.Fatal("missing data directory accepted")
	}
}
