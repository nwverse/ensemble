package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/drive"
)

// fakeDriveRclone is rclone over a local directory standing for the bound Drive folder.
type fakeDriveRclone struct {
	root  string
	email string
	mu    sync.Mutex
	calls []string
}

func (f *fakeDriveRclone) Run(_ context.Context, cfg string, args ...string) ([]byte, error) {
	fi, err := os.Stat(cfg)
	if err != nil || fi.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("fake rclone: config missing or not 0600")
	}
	f.mu.Lock()
	f.calls = append(f.calls, args[0])
	f.mu.Unlock()
	local := func(r string) string {
		return filepath.Join(f.root, filepath.FromSlash(strings.TrimPrefix(r, "ensemble:")))
	}
	switch args[0] {
	case "config":
		return json.Marshal(map[string]string{"email": f.email})
	case "lsjson":
		var out []drive.RemoteEntry
		dir := local(args[1])
		_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err != nil || p == dir || fi.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(dir, p)
			out = append(out, drive.RemoteEntry{Path: filepath.ToSlash(rel), Name: fi.Name(), Size: fi.Size()})
			return nil
		})
		if out == nil {
			out = []drive.RemoteEntry{}
		}
		return json.Marshal(out)
	case "copy":
		src, dst := args[1], args[2]
		if strings.HasPrefix(src, "ensemble:") {
			src = local(src)
		} else {
			dst = local(dst)
		}
		return nil, filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			if fi.IsDir() {
				return os.MkdirAll(filepath.Join(dst, rel), 0o755)
			}
			in, _ := os.Open(p)
			defer in.Close()
			o, err := os.Create(filepath.Join(dst, rel))
			if err != nil {
				return err
			}
			defer o.Close()
			_, err = io.Copy(o, in)
			return err
		})
	}
	return nil, fmt.Errorf("fake rclone: %v", args)
}

func TestDriveToolsGatedAndEndToEnd(t *testing.T) {
	fr := &fakeDriveRclone{root: t.TempDir(), email: "ada@example.com"}
	oldRunner, oldOut := newDriveRunner, driveOutRoot
	outRoot := filepath.Join(t.TempDir(), "out")
	newDriveRunner = func() drive.Runner { return fr }
	driveOutRoot = func() string { return outRoot }
	t.Cleanup(func() { newDriveRunner, driveOutRoot = oldRunner, oldOut })

	// Manifest: every Drive write is confirmed on the phone; the read is not.
	var m wire.Manifest
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	var confirm []string
	for _, c := range m.Contributes.Connectors {
		if c.ID == Connector {
			confirm = c.ConfirmAlways
		}
	}
	for _, w := range []string{toolDriveBind, toolDriveIn, toolDriveOut} {
		if !slices.Contains(confirm, w) {
			t.Fatalf("%s is not in confirm_always: %v", w, confirm)
		}
	}
	if slices.Contains(confirm, toolDriveList) {
		t.Fatal("the read tool is in confirm_always")
	}

	h, club, _, acctID, _, kWait, _ := startGeminiActionEnv(t, nil)
	var reads, writes wire.ConnectorTools
	_ = h.Call("connector.tools.list", wire.ConnectorParams{Contribution: Connector}, &reads)
	_ = h.Call("connector.actions.list", wire.ConnectorParams{Contribution: Connector}, &writes)
	has := func(ts wire.ConnectorTools, n string) bool {
		return slices.ContainsFunc(ts.Tools, func(x wire.ConnectorTool) bool { return x.Name == n })
	}
	if !has(reads, toolDriveList) || has(reads, toolDriveIn) || !has(writes, toolDriveBind) || !has(writes, toolDriveIn) || !has(writes, toolDriveOut) {
		t.Fatalf("reads %v writes %v", reads, writes)
	}
	for _, w := range writes.Tools {
		if (w.Name == toolStart || w.Name == toolSend) && !strings.Contains(string(w.InputSchema), `"drive_refs"`) {
			t.Fatalf("%s schema has no drive_refs: %s", w.Name, w.InputSchema)
		}
		if w.Name == toolStart || w.Name == toolSend {
			var v any
			if err := json.Unmarshal(w.InputSchema, &v); err != nil {
				t.Fatalf("%s schema is not JSON: %v", w.Name, err)
			}
		}
	}
	call := func(name string, args any) (string, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorCallResult
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res)
		return res.Text, err
	}
	describe := func(name string, args any, track string) (wire.ConnectorDescribeResult, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorDescribeResult
		err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw, TrackKind: track}, &res)
		return res, err
	}
	do := func(name string, args any, track string) (string, error) {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorCallResult
		err := h.Call("connector.actions.do", wire.ConnectorDoParams{Contribution: Connector, Name: name, Args: raw, RequestID: "r-" + name, TrackKind: track}, &res)
		return res.Text, err
	}

	// Writes never run through tools.call.
	for _, w := range []string{toolDriveBind, toolDriveIn, toolDriveOut} {
		if _, err := call(w, map[string]any{}); err == nil {
			t.Fatalf("tools.call ran %s", w)
		}
	}

	// Bind from an rclone config with the user's own OAuth client.
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	_ = os.WriteFile(conf, []byte("[gd]\ntype = drive\nclient_id = 1-own.apps.googleusercontent.com\nclient_secret = s3cr3t\nscope = drive\n"+
		"root_folder_id = 1AbCdEfGhIjKlMnOp\ntoken = {\"access_token\":\"a\",\"refresh_token\":\"r\"}\n"), 0o600)
	bindArgs := map[string]any{"rclone_config_path": conf, "remote": "gd", "email": "ada@example.com"}
	if _, err := describe(toolDriveBind, bindArgs, "background"); err == nil {
		t.Fatal("an unattended run reached the Drive bind card")
	}
	if _, err := do(toolDriveBind, bindArgs, "background"); err == nil {
		t.Fatal("an unattended run bound Drive")
	}
	card, err := describe(toolDriveBind, bindArgs, "")
	if err != nil || !strings.Contains(card.Summary, "1AbCdEfGhIjKlMnOp") || strings.Contains(card.Summary, "s3cr3t") {
		t.Fatalf("bind card %+v err %v", card, err)
	}
	out, err := do(toolDriveBind, bindArgs, "")
	if err != nil || strings.Contains(out, "s3cr3t") {
		t.Fatalf("bind: %s %v", out, err)
	}
	listed, err := call(toolDriveList, map[string]any{})
	if err != nil || strings.Contains(listed, "s3cr3t") || strings.Contains(listed, "refresh_token") {
		t.Fatalf("list: %s %v", listed, err)
	}
	var bl struct {
		Bindings []drive.Binding `json:"bindings"`
	}
	_ = json.Unmarshal([]byte(listed), &bl)
	if len(bl.Bindings) != 1 || bl.Bindings[0].Email != "ada@example.com" {
		t.Fatalf("bindings %s", listed)
	}
	bid := bl.Bindings[0].ID

	// Sync in: the account must be handed to the assistant and its e-mail must be the binding's.
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "main.go"), []byte("package main"), 0o644)
	_ = os.WriteFile(filepath.Join(src, ".env"), []byte("X=1"), 0o644)
	inArgs := map[string]any{"binding_id": bid, "source_dir": src, "account_id": acctID}
	if _, err := describe(toolDriveIn, inArgs, ""); err == nil {
		t.Fatal("sync-in card for an account at off")
	}
	setControl(t, club, acctID, core.ControlConfirm)
	card, err = describe(toolDriveIn, inArgs, "")
	if err != nil || !strings.Contains(card.Summary, "1 个文件") || !strings.Contains(card.Summary, "blacklist 1") {
		t.Fatalf("sync-in card %+v err %v", card, err)
	}
	if _, err := describe(toolDriveIn, inArgs, "background"); err == nil {
		t.Fatal("unattended sync-in card")
	}
	_ = os.WriteFile(filepath.Join(src, "leak.txt"), []byte("-----BEGIN RSA PRIVATE KEY-----"), 0o644)
	if _, err := describe(toolDriveIn, inArgs, ""); err == nil || !strings.Contains(err.Error(), "leak.txt") {
		t.Fatalf("a private key did not block the card: %v", err)
	}
	if _, err := do(toolDriveIn, inArgs, ""); err == nil {
		t.Fatal("a private key did not block the sync")
	}
	_ = os.Remove(filepath.Join(src, "leak.txt"))
	out, err = do(toolDriveIn, inArgs, "")
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Snapshot drive.Snapshot `json:"snapshot"`
	}
	_ = json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &res)
	if !drive.ValidSnapshot(res.Snapshot.ID) {
		t.Fatalf("sync-in result %s", out)
	}
	ref := []drive.Ref{{BindingID: bid, Snapshot: res.Snapshot.ID}}

	// drive_refs: added to the message for the same Google account, refused for another.
	sendCard, err := describe(toolSend, map[string]any{"session_key": kWait, "text": "请处理", "drive_refs": ref}, "")
	if err != nil || !strings.Contains(sendCard.Summary, res.Snapshot.OutPath()) || !strings.Contains(sendCard.Summary, drive.BundleName(res.Snapshot.ID)) {
		t.Fatalf("send card %+v err %v", sendCard, err)
	}
	if _, err := do(toolSend, map[string]any{"session_key": kWait, "text": "请处理", "drive_refs": ref}, ""); err != nil {
		t.Fatalf("send with refs: %v", err)
	}
	bogus := []drive.Ref{{BindingID: bid, Snapshot: "20200101-000000-abcdef"}}
	if _, err := describe(toolSend, map[string]any{"session_key": kWait, "text": "x", "drive_refs": bogus}, ""); err == nil {
		t.Fatal("an unknown snapshot was referenced")
	}

	// Pull out: lands in a fresh directory under the out root.
	_ = os.MkdirAll(filepath.Join(fr.root, filepath.FromSlash(res.Snapshot.OutPath())), 0o755)
	_ = os.WriteFile(filepath.Join(fr.root, filepath.FromSlash(res.Snapshot.OutPath()), "report.md"), []byte("ok"), 0o755)
	outArgs := map[string]any{"binding_id": bid, "snapshot": res.Snapshot.ID}
	card, err = describe(toolDriveOut, outArgs, "")
	if err != nil || !strings.Contains(card.Summary, "1 个文件") {
		t.Fatalf("pull card %+v err %v", card, err)
	}
	out, err = do(toolDriveOut, outArgs, "")
	if err != nil {
		t.Fatal(err)
	}
	var pr drive.PullResult
	_ = json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &pr)
	fi, err := os.Stat(filepath.Join(pr.Dir, "report.md"))
	if err != nil || fi.Mode().Perm()&0o111 != 0 || !strings.HasPrefix(pr.Dir, outRoot) {
		t.Fatalf("pulled %+v: %v %v", pr, fi, err)
	}

	// The audit trail: confirm_always, never bypassed; the unattended attempts denied.
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	sawConfirm, sawUnattended := false, false
	for _, e := range space.AuditEntries() {
		if strings.HasPrefix(e.Tool, "club_drive_") && e.Bypass {
			t.Fatalf("Drive write bypassed: %+v", e)
		}
		sawConfirm = sawConfirm || (e.Guard == "drive_confirm_always" && e.Verdict == core.Confirm)
		sawUnattended = sawUnattended || (e.Guard == "drive_confirm_always_unattended" && e.Verdict == core.Deny)
	}
	if !sawConfirm || !sawUnattended {
		t.Fatalf("audit: confirm %v unattended %v", sawConfirm, sawUnattended)
	}
}

func TestDriveRefsRefuseAnotherGoogleAccount(t *testing.T) {
	fr := &fakeDriveRclone{root: t.TempDir(), email: "bob@example.com"}
	oldRunner := newDriveRunner
	newDriveRunner = func() drive.Runner { return fr }
	t.Cleanup(func() { newDriveRunner = oldRunner })
	h, club, _, acctID, _, kWait, _ := startGeminiActionEnv(t, nil)
	setControl(t, club, acctID, core.ControlConfirm)
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	_ = os.WriteFile(conf, []byte("[gd]\ntype = drive\nclient_id = 1-own.apps.googleusercontent.com\nclient_secret = s\n"+
		"root_folder_id = 1AbCdEfGhIjKlMnOp\ntoken = {\"access_token\":\"a\"}\n"), 0o600)
	raw, _ := json.Marshal(map[string]any{"rclone_config_path": conf, "remote": "gd"})
	var res wire.ConnectorCallResult
	if err := h.Call("connector.actions.do", wire.ConnectorDoParams{Contribution: Connector, Name: toolDriveBind, Args: raw, RequestID: "b"}, &res); err != nil {
		t.Fatal(err)
	}
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	_, b, _ := (&tools{club: club}).driveBridge(context.Background())
	bds, _ := b.Bindings(context.Background())
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "a.go"), []byte("package a"), 0o644)
	raw, _ = json.Marshal(map[string]any{"binding_id": bds[0].ID, "source_dir": src, "account_id": acctID})
	var desc wire.ConnectorDescribeResult
	err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: Connector, Name: toolDriveIn, Args: raw}, &desc)
	if err == nil || !strings.Contains(err.Error(), "不是同一个") {
		t.Fatalf("a Drive of bob was offered to ada's Gemini: %v", err)
	}
	// A snapshot recorded for bob's binding cannot be referenced in ada's session either.
	_ = space
	raw, _ = json.Marshal(map[string]any{"session_key": kWait, "text": "x",
		"drive_refs": []drive.Ref{{BindingID: bds[0].ID, Snapshot: "20200101-000000-abcdef"}}})
	if err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: Connector, Name: toolSend, Args: raw}, &desc); err == nil {
		t.Fatal("drive_refs to another account accepted")
	}
}
