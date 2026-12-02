package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/drive"
)

// cliRclone is just enough rclone for the command: the account, listing and copies into a local "Drive".
type cliRclone struct{ root string }

func (c cliRclone) Run(_ context.Context, cfg string, args ...string) ([]byte, error) {
	if fi, err := os.Stat(cfg); err != nil || fi.Mode().Perm() != 0o600 {
		return nil, os.ErrPermission
	}
	switch args[0] {
	case "config":
		return []byte(`{"email":"me@example.com"}`), nil
	case "lsjson":
		return []byte(`[]`), nil
	case "copy":
		dst := filepath.Join(c.root, strings.TrimPrefix(args[2], "ensemble:"))
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return nil, err
		}
		ents, _ := os.ReadDir(args[1])
		for _, e := range ents {
			b, _ := os.ReadFile(filepath.Join(args[1], e.Name()))
			_ = os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644)
		}
	}
	return nil, nil
}

func TestDriveCommand(t *testing.T) {
	fake := cliRclone{root: t.TempDir()}
	old := driveRunner
	driveRunner = func(string) drive.Runner { return fake }
	t.Cleanup(func() { driveRunner = old })
	data := t.TempDir()
	runD := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := runWith(append([]string{"drive"}, args...), deps{stdout: &out, stderr: &errb, ctx: context.Background()})
		return code, out.String(), errb.String()
	}
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	_ = os.WriteFile(conf, []byte("[gd]\ntype = drive\nclient_id = 1-own.apps.googleusercontent.com\nclient_secret = s\n"+
		"root_folder_id = 1AbCdEfGhIjKlMnOp\ntoken = {\"access_token\":\"a\"}\n"), 0o600)

	if code, out, _ := runD("bind", "-data", data, "-rclone-config", conf, "-remote", "gd"); code != 0 || !strings.Contains(out, "dry run") {
		t.Fatalf("bind dry run: %d %s", code, out)
	}
	if code, out, _ := runD("list", "-data", data); code != 0 || strings.Contains(out, "drv_") {
		t.Fatalf("a dry run bound: %s", out)
	}
	code, out, errs := runD("bind", "-data", data, "-rclone-config", conf, "-remote", "gd", "-yes")
	if code != 0 {
		t.Fatalf("bind: %d %s", code, errs)
	}
	var bd drive.Binding
	_ = json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &bd)
	if bd.Email != "me@example.com" {
		t.Fatalf("bound %s", out)
	}
	// The credentials file holds the OAuth material sealed: never in clear.
	creds, _ := os.ReadFile(filepath.Join(data, "spaces", "default", "credentials.enc"))
	if bytes.Contains(creds, []byte("1-own.apps")) || bytes.Contains(creds, []byte("access_token")) {
		t.Fatal("OAuth material stored in clear")
	}

	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "main.go"), []byte("package main"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "id_rsa"), []byte("k"), 0o600)
	if code, out, _ := runD("sync-in", "-data", data, "-binding", bd.ID, "-source", src, "-target-email", "someone@example.com"); code == 0 {
		t.Fatalf("sync-in to another account: %s", out)
	}
	code, out, _ = runD("sync-in", "-data", data, "-binding", bd.ID, "-source", src, "-target-email", "me@example.com")
	if code != 0 || !strings.Contains(out, `"files": 1`) || !strings.Contains(out, "dry run") {
		t.Fatalf("sync-in dry run: %d %s", code, out)
	}
	if code, _, errs := runD("sync-in", "-data", data, "-binding", bd.ID, "-source", src, "-target-email", "me@example.com", "-yes"); code != 0 {
		t.Fatalf("sync-in: %s", errs)
	}
	_ = os.WriteFile(filepath.Join(src, "notes.txt"), []byte("AKIAABCDEFGHIJKLMNOP"), 0o644)
	if code, _, errs := runD("sync-in", "-data", data, "-binding", bd.ID, "-source", src, "-target-email", "me@example.com", "-yes"); code == 0 || !strings.Contains(errs, "notes.txt") {
		t.Fatalf("a secret did not stop sync-in: %d %s", code, errs)
	}
	repo := t.TempDir()
	_ = os.Mkdir(filepath.Join(repo, ".git"), 0o755)
	if code, _, _ := runD("pull-out", "-data", data, "-binding", bd.ID, "-snapshot", "20200101-000000-abcdef", "-out", repo); code == 0 {
		t.Fatal("pull-out of an unknown snapshot into a work tree succeeded")
	}
	if code, _, _ := runD("nope", "-data", data); code != 2 {
		t.Fatal("unknown subcommand")
	}
}
