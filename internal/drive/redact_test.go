package drive

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// The credentials below are made up. They are put together at run time so no source line looks like a real one.
const (
	fakeBody   = "FAKEq7Zx2Lm9Rt4Vb8Nc3Hd6Jf1Ks5Pw0Gy"
	fakeOpaque = "opaqueFAKE" + "u3Xe8Ti1Bo6Ya4Mz9Qk2Dn7Cv5Wl0Sr"
)

func fakeAccess() string       { return "ya" + "29." + fakeBody }
func fakeRefresh() string      { return "1" + "//" + fakeBody }
func fakeClientSecret() string { return "GOC" + "SPX-" + fakeBody }

// runFailing is the error of CLI.Run when rclone writes stderr and exits 1.
func runFailing(t *testing.T, stderr string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "rclone")
	if err := os.WriteFile(bin+".stderr", []byte(stderr), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat \"$0.stderr\" >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := (CLI{Bin: bin}).Run(context.Background(), filepath.Join(dir, "none.conf"), "lsjson")
	if err == nil {
		t.Fatal("the fake rclone did not fail")
	}
	if !strings.HasPrefix(err.Error(), "rclone lsjson: exit status 1: ") {
		t.Fatalf("the fake rclone did not run: %v", err)
	}
	return err.Error()
}

// leaked is a run of 12 characters of secret found in s, "" when there is none.
func leaked(s, secret string) string {
	for i := 0; i+12 <= len(secret); i++ {
		if strings.Contains(s, secret[i:i+12]) {
			return secret[i : i+12]
		}
	}
	return ""
}

// A credential lying across the point where the message is clipped must not leave its second half in the error.
func TestRcloneErrorClippedInsideCredential(t *testing.T) {
	const limit = 600
	const reason = "Failed to lsjson: googleapi: Error 403: rateLimitExceeded"
	for _, c := range []struct{ name, before, secret, after string }{
		{"access token", "request with ", fakeAccess(), " was refused\n"},
		{"refresh token", "refreshing with ", fakeRefresh(), " was refused\n"},
		{"client secret", "client ", fakeClientSecret(), " was refused\n"},
		{"config token line", `token = {"access_token":"`, fakeOpaque, `","token_type":"Bearer"}` + "\n"},
	} {
		// keep is how many of the credential's last characters are within the last 600 bytes of stderr.
		for _, keep := range []int{12, len(c.secret) / 2, len(c.secret) - 1} {
			pad := limit - keep - len(c.after) - len(reason)
			stderr := strings.Repeat("early noise\n", 40) + c.before + c.secret + c.after + strings.Repeat(".", pad) + reason
			if at := len(stderr) - limit; stderr[at:at+keep] != c.secret[len(c.secret)-keep:] {
				t.Fatalf("%s: the clip point is not inside the credential", c.name)
			}
			got := runFailing(t, stderr)
			if l := leaked(got, c.secret); l != "" {
				t.Errorf("%s, last %d characters kept: %q is in the error: %.120s...", c.name, keep, l, got)
			}
			if !strings.HasSuffix(got, reason) {
				t.Errorf("%s: the reason is gone: %s", c.name, got)
			}
		}
	}
}

// Naming a key early on must not cost the reason rclone gives at the end.
func TestRcloneErrorKeepsReasonAfterKey(t *testing.T) {
	const reason = "Failed to lsjson: directory not found"
	for _, filler := range []int{1, 100} {
		got := runFailing(t, `NOTICE: loaded {"access_token":"`+fakeOpaque+`"}`+"\n"+strings.Repeat("retrying\n", filler)+reason)
		if leaked(got, fakeOpaque) != "" || !strings.HasSuffix(got, reason) {
			t.Errorf("%d lines between: got %s", filler, got)
		}
	}
}

func TestRedactOnlyTheValue(t *testing.T) {
	a, b := fakeOpaque, "second"+fakeOpaque[10:]
	for _, c := range []struct{ name, in, want string }{
		{"json", `x {"access_token":"` + a + `","expiry":"2026"} reason`, `x {"access_token":[redacted],"expiry":"2026"} reason`},
		{"spaced json", `{"refresh_token" : "` + a + `"} reason`, `{"refresh_token" : [redacted]} reason`},
		{"escaped json", `"{\"access_token\":\"` + a + `\",\"expiry\":\"2026\"}" reason`, `"{\"access_token\":[redacted],\"expiry\":\"2026\"}" reason`},
		{"quote inside a value", `{"client_secret":"q\"` + a + `"} reason`, `{"client_secret":[redacted]} reason`},
		{"config lines", "client_secret = " + a + "\nscope = drive\nreason", "client_secret = [redacted]\nscope = drive\nreason"},
		{"empty config value", "client_secret = \nscope = drive", "client_secret = \nscope = drive"},
		{"form", "client_secret=" + a + "&refresh_token=" + b + "&grant_type=x: reason", "client_secret=[redacted]&refresh_token=[redacted]&grant_type=x: reason"},
		{"same key twice", "access_token=" + a + " then access_token=" + b + " reason", "access_token=[redacted] then access_token=[redacted] reason"},
		{"unfinished value", `{"access_token":"` + a + "\nreason", `{"access_token":[redacted]` + "\nreason"},
		{"go struct", "{AccessToken:" + a + " TokenType:Bearer RefreshToken:" + b + " Expiry:x} reason", "{AccessToken:[redacted] TokenType:Bearer RefreshToken:[redacted] Expiry:x} reason"},
		{"id token", `{"id_token":"` + a + `"} reason`, `{"id_token":[redacted]} reason`},
		{"bare tokens", fakeAccess() + " and " + fakeRefresh() + " reason", "[redacted] and [redacted] reason"},
		{"key without a value", "empty refresh_token found, run rclone config reconnect", "empty refresh_token found, run rclone config reconnect"},
	} {
		if got := redact(c.in); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// Clipping never leaves part of a character at the start of the message.
func TestRcloneErrorClipKeepsUTF8(t *testing.T) {
	for pad := 0; pad < 4; pad++ {
		for _, r := range []string{"é", "错", "🙂"} {
			got := runFailing(t, strings.Repeat(r, 400)+strings.Repeat("x", pad))
			if !utf8.ValidString(got) {
				t.Errorf("%s with %d more bytes: invalid UTF-8 in %.60q", r, pad, got)
			}
			msg := strings.TrimPrefix(got, "rclone lsjson: exit status 1: ")
			if len(msg) > 600 || len(msg) < 597 {
				t.Errorf("%s with %d more bytes: %d bytes kept", r, pad, len(msg))
			}
		}
	}
}
