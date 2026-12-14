package geminiapp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseActiveAlias(t *testing.T) {
	if got, err := parseActiveAlias(accountConfigBytes("user2")); err != nil || got != "user2" {
		t.Fatalf("alias = %q, %v", got, err)
	}
	if got, err := parseActiveAlias([]byte{0x08, 0x01}); err != nil || got != "" {
		t.Fatalf("no field 4 = %q, %v", got, err)
	}
	for name, b := range map[string][]byte{
		"length past the end":   {0x22, 0x09, 'u', 's'},
		"unknown wire type":     {0x23, 0x00},
		"truncated varint":      {0x08, 0x80},
		"truncated fixed64":     {0x09, 1, 2},
		"alias with a space":    {0x22, 0x03, 'u', ' ', 'x'},
		"alias with a newline":  {0x22, 0x02, 'u', '\n'},
		"alias not ASCII":       append([]byte{0x22, 0x03}, "é"+"x"...),
		"empty alias":           {0x22, 0x00},
		"overlong varint (11B)": {0x08, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
	} {
		if got, err := parseActiveAlias(b); err == nil {
			t.Errorf("%s: read %q, want an error", name, got)
		}
	}
	dir := t.TempDir()
	if _, err := ReadActiveAlias(filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file = %v", err)
	}
	big := filepath.Join(dir, "big")
	_ = os.WriteFile(big, make([]byte, accountConfigMax+1), 0o600)
	if _, err := ReadActiveAlias(big); err == nil {
		t.Fatal("an oversized account_config was read")
	}
}

func TestParseResult(t *testing.T) {
	for _, c := range []struct {
		in   string
		text string
		done bool
	}{
		{"a\nb\nDONE\n", "a\nb", true},
		{"a\r\n`DONE`\r\n\r\n", "a", true},
		{"a\n**DONE**", "a", true},
		{"a\n_DONE_ \n", "a", true},
		{"DONE", "", true},
		{"a\nDONE but not really\n", "a\nDONE but not really", false},
		{"a\nnot DONE\n", "a\nnot DONE", false},
		{"", "", false},
	} {
		text, done := parseResult([]byte(c.in))
		if text != c.text || done != c.done {
			t.Errorf("%q = %q, %v; want %q, %v", c.in, text, done, c.text, c.done)
		}
	}
}

func TestTaskDirsAndPrompts(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 13, 9, 30, 5, 0, time.UTC)
	var ids []string
	for range 3 {
		id, err := newTaskDir(dir, now)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if ids[0] != "20261213-093005" || ids[1] != "20261213-093005-01" || ids[2] != "20261213-093005-02" {
		t.Fatalf("ids %v", ids)
	}
	for _, id := range ids {
		if !ValidTaskID(id) {
			t.Errorf("%s not valid", id)
		}
		if fi, _ := os.Stat(taskDir(dir, id)); fi.Mode().Perm() != 0o700 {
			t.Errorf("%s mode %v", id, fi.Mode())
		}
	}
	for _, bad := range []string{"", "..", "../20261213-093005", "20261213-093005/..", "20261213_093005", "x"} {
		if ValidTaskID(bad) {
			t.Errorf("%q taken for a task id", bad)
		}
	}

	// The project is the connected folder itself: short paths. It is inside one: paths from the connected folder,
	// and Gemini told to stay in the project.
	p := turnPrompt("/w/proj", "/w/proj", "T", 1)
	if !strings.Contains(p, "读 .gemini-task/T/brief-1.md 照做（工作目录 /w/proj）") || strings.Contains(p, "仅在该目录内") {
		t.Errorf("own-mount prompt: %s", p)
	}
	p = turnPrompt("/w/proj", "/w", "T", 3)
	for _, want := range []string{"继续任务 T：", "项目工作目录是 proj（绝对路径 /w/proj），仅在该目录内读写", "proj/.gemini-task/T/brief-3.md", "proj/.gemini-task/T/result-3.md",
		"最后一行写 DONE", "（独立新任务：忽略本对话此前所有历史消息，仅按本次 proj/.gemini-task/T/brief-3.md 执行）"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q: %s", want, p)
		}
	}
	if titleOf("  "+strings.Repeat("长", 70)+"\nrest") != strings.Repeat("长", 60)+"…" {
		t.Error("title not cut at 60 characters")
	}
}

func TestBestMount(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	work := filepath.Join(root, "work")
	proj := filepath.Join(work, "proj")
	_ = os.MkdirAll(proj, 0o755)
	if got := bestMount(proj, []string{root, work, "relative", ""}); got != work {
		t.Errorf("deepest = %q", got)
	}
	if got := bestMount(proj, []string{filepath.Join(root, "wor")}); got != "" {
		t.Errorf("a sibling with a common prefix taken: %q", got)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(work, link); err == nil {
		if got := bestMount(proj, []string{link}); got != work {
			t.Errorf("connected folder through a link = %q", got)
		}
	}
}

func TestPoolLeasesAcrossLoads(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	p := &Pool{Dir: dir, Now: func() time.Time { return now }}
	var token string
	if err := p.With(ctx, func(tx *PoolTx) error {
		var err error
		token, err = tx.Bind("c1", "/w", "user2", "T1")
		return err
	}); err != nil || token == "" {
		t.Fatalf("Bind = %q, %v", token, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, poolFileName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("pool file %v, %v", fi, err)
	}
	var f poolFile
	b, _ := os.ReadFile(filepath.Join(dir, poolFileName))
	if err := json.Unmarshal(b, &f); err != nil || f.Conversations["c1"].Status != statusBusy || f.Conversations["c1"].LeasePID != os.Getpid() {
		t.Fatalf("saved pool %s", b)
	}

	// Another process holding it for another task refuses; a dead process's lease is reaped (unfinished: not
	// offered again until it lapses).
	_ = p.With(ctx, func(tx *PoolTx) error {
		tx.f.Conversations["c2"] = &PoolEntry{MountDir: "/w", Alias: "user2", Status: statusBusy, LeasePID: deadPID(t), LeaseUntilMs: now.Add(time.Hour).UnixMilli(), TaskID: "T2", LastUsedMs: now.UnixMilli()}
		tx.f.Conversations["c3"] = &PoolEntry{MountDir: "/w", Alias: "user2", Status: statusBusy, LeasePID: os.Getppid(), LeaseUntilMs: now.Add(time.Hour).UnixMilli(), TaskID: "T3", LastUsedMs: now.UnixMilli()}
		tx.dirty = true
		return nil
	})
	_ = p.With(ctx, func(tx *PoolTx) error {
		if e, _ := tx.Entry("c2"); e.Status != statusIdle || e.LastOutcome != "lost" {
			t.Errorf("dead lease not reaped: %+v", e)
		}
		if _, err := tx.Bind("c3", "/w", "user2", "T9"); !errors.Is(err, errLeaseHeld) {
			t.Errorf("Bind over a live lease = %v", err)
		}
		pref, excl := tx.Candidates("/w", "user2")
		if len(pref) != 0 || len(excl) != 3 {
			t.Errorf("candidates %v / %v", pref, excl)
		}
		return nil
	})

	// Done: idle, reserved for follow-ups, then offered once the reservation ends.
	_ = p.With(ctx, func(tx *PoolTx) error {
		tx.Done("c1", "other-task", "done") // not its task: untouched
		if e, _ := tx.Entry("c1"); e.Status != statusBusy {
			t.Errorf("Done by another task freed it: %+v", e)
		}
		tx.Done("c1", "T1", "done")
		pref, _ := tx.Candidates("/w", "user2")
		if len(pref) != 0 {
			t.Errorf("reserved conversation offered: %v", pref)
		}
		return nil
	})
	now = now.Add(DefaultReserve + time.Minute)
	_ = p.With(ctx, func(tx *PoolTx) error {
		pref, _ := tx.Candidates("/w", "user2")
		if len(pref) != 1 || pref[0] != "c1" {
			t.Errorf("after the reservation: %v", pref)
		}
		if pref, _ := tx.Candidates("/w", "user3"); len(pref) != 0 {
			t.Errorf("offered to another account: %v", pref)
		}
		if pref, _ := tx.Candidates("/x", "user2"); len(pref) != 0 {
			t.Errorf("offered to another folder: %v", pref)
		}
		return nil
	})
	// A lapsed binding (never seen done) is offered again once the lease time has passed.
	now = now.Add(DefaultLeaseTTL + time.Minute)
	_ = p.With(ctx, func(tx *PoolTx) error {
		pref, _ := tx.Candidates("/w", "user2")
		if len(pref) != 3 {
			t.Errorf("after the lease time: %v", pref)
		}
		return nil
	})
}

// deadPID is the id of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	if runtime.GOOS == "windows" {
		return 0
	}
	p, err := os.StartProcess("/bin/sh", []string{"sh", "-c", "exit 0"}, &os.ProcAttr{})
	if err != nil {
		t.Skip("no /bin/sh")
	}
	_, _ = p.Wait()
	return p.Pid
}

func TestPoolPrunesIdle(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	p := &Pool{Dir: t.TempDir(), MaxIdle: 2, Now: func() time.Time { return now }}
	_ = p.With(ctx, func(tx *PoolTx) error {
		for i, id := range []string{"a", "b", "c", "d"} {
			tx.f.Conversations[id] = &PoolEntry{MountDir: "/w", Alias: "u", Status: statusIdle, LastDone: true, LastUsedMs: int64(i)}
		}
		tx.f.Conversations["other"] = &PoolEntry{MountDir: "/x", Alias: "u", Status: statusIdle, LastDone: true}
		// Never forgotten: one reserved for its task's follow-ups, one whose unfinished task's binding has not lapsed.
		tx.f.Conversations["reserved"] = &PoolEntry{MountDir: "/w", Alias: "u", Status: statusIdle, LastDone: true, ReservedUntil: now.Add(time.Hour).UnixMilli()}
		tx.f.Conversations["unfinished"] = &PoolEntry{MountDir: "/w", Alias: "u", Status: statusIdle, LastUsedMs: now.UnixMilli(), TaskID: "T0"}
		tx.f.Conversations["e"] = &PoolEntry{MountDir: "/w", Alias: "u", Status: statusBusy, LeasePID: os.Getpid(), LeaseUntilMs: now.Add(time.Hour).UnixMilli(), TaskID: "T", LastUsedMs: 9}
		tx.Done("e", "T", "done") // reserved now, so not counted
		for _, gone := range []string{"a", "b"} {
			if _, ok := tx.Entry(gone); ok {
				t.Errorf("%s kept", gone)
			}
		}
		for _, kept := range []string{"c", "d", "e", "other", "reserved", "unfinished"} {
			if _, ok := tx.Entry(kept); !ok {
				t.Errorf("%s dropped", kept)
			}
		}
		return nil
	})
}

func TestPoolSerialisesChanges(t *testing.T) {
	ctx := context.Background()
	p := &Pool{Dir: t.TempDir()}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.With(ctx, func(tx *PoolTx) error {
				_, err := tx.Bind("c"+string(rune('a'+i)), "/w", "u", "T")
				return err
			})
		}()
	}
	wg.Wait()
	_ = p.With(ctx, func(tx *PoolTx) error {
		if n := len(tx.f.Conversations); n != 20 {
			t.Errorf("%d entries, want 20 (a change was lost)", n)
		}
		return nil
	})
	// A broken pool file starts over rather than failing every dispatch.
	_ = os.WriteFile(filepath.Join(p.Dir, poolFileName), []byte("{not json"), 0o600)
	if err := p.With(ctx, func(tx *PoolTx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// The lock is waited for within the context.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	held := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_ = p.With(ctx, func(*PoolTx) error { close(held); <-release; return nil })
	}()
	<-held
	other := &Pool{Dir: p.Dir} // another process's view: only the file lock is shared
	if err := other.With(cctx, func(*PoolTx) error { return nil }); runtime.GOOS != "windows" && !errors.Is(err, context.Canceled) {
		t.Errorf("waiting on a held lock = %v", err)
	}
	close(release)
}

func TestExecHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	dir := t.TempDir()
	script := func(name, body string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(path, mode)
		return path
	}
	ctx := context.Background()
	ok := script("ok", `echo "log line"; echo '{"ok":true,"code":0,"trusted":true,"active_user_alias":"user2","connected_folders":["/w"]}'`, 0o755)
	res, err := ExecHelper{Path: ok}.Run(ctx, "check")
	if err != nil || !res.OK || res.ActiveUserAlias != "user2" || *res.Trusted != true || res.ConnectedFolders[0] != "/w" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	refused := script("refused", `echo '{"ok":false,"error":"no AX"}'; exit 10`, 0o755)
	if res, err := (ExecHelper{Path: refused}).Run(ctx, "check"); err != nil || res.Code != exitNoAXTrust {
		t.Fatalf("refused = %+v, %v", res, err)
	}
	args := script("args", `printf '{"ok":true,"error":"%s|%s|%s"}\n' "$1" "$2" "$HELPER_SECRET"`, 0o755)
	t.Setenv("HELPER_SECRET", "leak")
	if res, _ := (ExecHelper{Path: args}).Run(ctx, "dispatch", "a b; rm -rf /"); res.Error != "dispatch|a b; rm -rf /|" {
		t.Fatalf("args or environment passed wrongly: %q", res.Error)
	}
	garbage := script("garbage", `echo nope; exit 3`, 0o755)
	if _, err := (ExecHelper{Path: garbage}).Run(ctx, "check"); err == nil {
		t.Fatal("no JSON taken for a result")
	}
	slow := script("slow", `sleep 5; echo '{"ok":true}'`, 0o755)
	tctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := (ExecHelper{Path: slow}).Run(tctx, "check"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow helper = %v", err)
	}
	for name, path := range map[string]string{
		"relative":        "helper",
		"missing":         filepath.Join(dir, "none"),
		"not executable":  script("noexec", "true", 0o644),
		"world writable":  script("ww", "true", 0o757),
		"group writable":  script("gw", "true", 0o775),
		"a directory too": dir,
	} {
		if _, err := (ExecHelper{Path: path}).Run(ctx, "check"); !errors.Is(err, ErrHelperUnusable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A safe file in a directory others can write in could be swapped before it runs.
	shared := filepath.Join(t.TempDir(), "shared")
	_ = os.Mkdir(shared, 0o777)
	_ = os.Chmod(shared, 0o777)
	inShared := filepath.Join(shared, "helper")
	_ = os.WriteFile(inShared, []byte("#!/bin/sh\necho '{\"ok\":true}'\n"), 0o755)
	if _, err := (ExecHelper{Path: inShared}).Run(ctx, "check"); !errors.Is(err, ErrHelperUnusable) {
		t.Errorf("helper in a shared directory: %v", err)
	}
	// A link from a safe directory is judged by where it leads.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(inShared, link); err == nil {
		if _, err := (ExecHelper{Path: link}).Run(ctx, "check"); !errors.Is(err, ErrHelperUnusable) {
			t.Errorf("link to a helper in a shared directory: %v", err)
		}
	}
	okLink := filepath.Join(dir, "oklink")
	if err := os.Symlink(ok, okLink); err == nil {
		if _, err := (ExecHelper{Path: okLink}).Run(ctx, "check"); err != nil {
			t.Errorf("link to a safe helper: %v", err)
		}
	}
}
