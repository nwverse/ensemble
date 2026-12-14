package geminiapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// fakeHelper stands in for gemini-ax-helper: it answers each command from its fields and records what it was asked.
// It runs nothing, so these tests are the same on every system.
type fakeHelper struct {
	mu       sync.Mutex
	calls    [][]string
	check    HelperResult
	status   map[string]HelperResult // conv-status by conv id
	dispatch func(args []string) HelperResult
	cont     func(args []string) HelperResult
	stop     HelperResult
	err      error // every command fails to run
}

func (f *fakeHelper) Run(_ context.Context, args ...string) (HelperResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, slices.Clone(args))
	if f.err != nil {
		return HelperResult{}, f.err
	}
	switch args[0] {
	case "check":
		return f.check, nil
	case "conv-status":
		if st, ok := f.status[argOf(args, "--conv-id")]; ok {
			return st, nil
		}
		return HelperResult{OK: true, ConvFound: ptr(true)}, nil
	case "dispatch":
		return f.dispatch(args), nil
	case "continue-conv":
		return f.cont(args), nil
	case "stop-conv":
		return f.stop, nil
	}
	return HelperResult{Code: exitBadArgs, Error: "unknown command"}, nil
}

func (f *fakeHelper) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c[0])
	}
	return out
}

func (f *fakeHelper) last(cmd string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i][0] == cmd {
			return f.calls[i]
		}
	}
	return nil
}

func argOf(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func argsOf(args []string, name string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			out = append(out, args[i+1])
		}
	}
	return out
}

func ptr[T any](v T) *T { return &v }

type rig struct {
	t      *testing.T
	p      *Provider
	h      *fakeHelper
	dir    string // the project folder (symbolic links resolved)
	mount  string // the folder connected in Gemini.app
	cred   string
	now    time.Time
	config string // account_config path
}

// newRig is a provider on a fake Mac: a connected folder ~/work holding the project ~/work/proj, Gemini.app trusted
// and signed in as user2, account_config saying the same.
func newRig(t *testing.T) *rig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mount := filepath.Join(root, "work")
	dir := filepath.Join(mount, "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "account_config")
	if err := os.WriteFile(config, accountConfigBytes("user2"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, dir: dir, mount: mount, cred: "user2@" + dir, now: time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC), config: config}
	r.h = &fakeHelper{
		check:  HelperResult{OK: true, Trusted: ptr(true), GeminiInstalled: ptr(true), GeminiRunning: ptr(true), ConnectedFolders: []string{mount}, ActiveUserAlias: "user2"},
		status: map[string]HelperResult{},
		dispatch: func(args []string) HelperResult {
			return HelperResult{OK: true, ConvID: "conv-new", DispatchMode: "new_menu", MountDir: mount}
		},
		cont: func([]string) HelperResult { return HelperResult{OK: true, Continued: true} },
		stop: HelperResult{OK: true, Stopped: true},
	}
	r.p = New(Options{Helper: r.h, StateDir: filepath.Join(root, "state"), AccountConfig: config, Supported: ptr(true),
		Now: func() time.Time { return r.now }})
	return r
}

// accountConfigBytes is an account_config as Gemini.app writes it: a few fields, the alias in field 4.
func accountConfigBytes(alias string) []byte {
	b := []byte{0x08, 0x96, 0x01}            // field 1, varint 150
	b = append(b, 0x12, 0x03, 'a', 'b', 'c') // field 2, "abc"
	b = append(b, 0x1d, 1, 2, 3, 4)          // field 3, fixed32
	b = append(b, 0x22, byte(len(alias)))    // field 4, the alias
	b = append(b, alias...)
	return append(b, 0x29, 1, 2, 3, 4, 5, 6, 7, 8) // field 5, fixed64
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	var pe *provider.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error %v is not a provider error", err)
	}
	return pe.Code
}

func TestParseCredential(t *testing.T) {
	for _, c := range []struct {
		in    string
		dir   string
		alias string
		bad   bool
	}{
		{in: "/Users/ada/work/", dir: "/Users/ada/work"},
		{in: "user2@/Users/ada/work", dir: "/Users/ada/work", alias: "user2"},
		{in: "/Users/ada/my@folder", dir: "/Users/ada/my@folder"},
		{in: "relative/dir", bad: true},
		{in: "user2@relative", bad: true},
		{in: "@/Users/ada", bad: true},
		{in: "us er@/Users/ada", bad: true},
		{in: "", bad: true},
	} {
		got, err := ParseCredential(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("%q: parsed as %+v", c.in, got)
			}
			continue
		}
		if err != nil || got.Dir != c.dir || got.Alias != c.alias {
			t.Errorf("%q = %+v, %v", c.in, got, err)
		}
		if again, err := ParseCredential(got.String()); err != nil || again != got {
			t.Errorf("%q does not read back: %+v, %v", got.String(), again, err)
		}
	}
}

// On a system that is not macOS nothing is run and every call is UNAVAILABLE, so Linux CI exercises the fallback.
func TestUnsupportedPlatformRunsNothing(t *testing.T) {
	r := newRig(t)
	r.p.opts.Supported = ptr(false)
	ctx := context.Background()
	if _, err := r.p.Verify(ctx, r.cred); codeOf(t, err) != provider.CodeUnavailable {
		t.Fatalf("Verify = %v", err)
	}
	if _, err := r.p.ListSessions(ctx, r.cred); codeOf(t, err) != provider.CodeUnavailable {
		t.Fatalf("ListSessions = %v", err)
	}
	if _, _, err := r.p.CreateSession(ctx, r.cred, "", "hi"); codeOf(t, err) != provider.CodeUnavailable {
		t.Fatalf("CreateSession = %v", err)
	}
	if n := len(r.h.commands()); n != 0 {
		t.Fatalf("ran %d helper commands", n)
	}
	if Supported() != platformSupported {
		t.Fatal("Supported disagrees with the build")
	}
}

func TestVerify(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	acct, err := r.p.Verify(ctx, r.cred)
	if err != nil || acct.Alias != "proj · user2" || !strings.HasPrefix(acct.ExternalAccountID, "gemini_app:user2:") {
		t.Fatalf("Verify = %+v, %v", acct, err)
	}
	// The same folder under another account is another account.
	other := newRig(t)
	other.h.check.ActiveUserAlias = "user3"
	_ = os.WriteFile(other.config, accountConfigBytes("user3"), 0o600)
	a2, err := other.p.Verify(ctx, other.dir)
	if err != nil || a2.ExternalAccountID == acct.ExternalAccountID {
		t.Fatalf("other account = %+v, %v", a2, err)
	}

	for _, c := range []struct {
		name  string
		setup func(r *rig)
		code  string
	}{
		{"no helper", func(r *rig) { r.p.opts.Helper = nil }, provider.CodeUnavailable},
		{"helper broken", func(r *rig) { r.h.err = errors.New("exec: no such file") }, provider.CodeUnavailable},
		{"no accessibility", func(r *rig) { r.h.check.Trusted = ptr(false) }, provider.CodeUnavailable},
		{"not installed", func(r *rig) { r.h.check.GeminiInstalled = ptr(false) }, provider.CodeUnavailable},
		{"pinned account not active", func(r *rig) {
			r.h.check.ActiveUserAlias = "user3"
			_ = os.WriteFile(r.config, accountConfigBytes("user3"), 0o600)
		}, provider.CodeAuthFailed},
		{"helper and account_config disagree", func(r *rig) { _ = os.WriteFile(r.config, accountConfigBytes("user9"), 0o600) }, provider.CodeAuthFailed},
		{"account_config unreadable", func(r *rig) { _ = os.WriteFile(r.config, []byte{0x22, 0x05, 'u'}, 0o600) }, provider.CodeAuthFailed},
		{"folder not connected", func(r *rig) { r.h.check.ConnectedFolders = []string{filepath.Join(r.mount, "other")} }, provider.CodeNotFound},
		{"folder missing", func(r *rig) { r.cred = "user2@" + filepath.Join(r.dir, "gone") }, provider.CodeNotFound},
		{"bad credential", func(r *rig) { r.cred = "not a path" }, provider.CodeAuthFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.setup(r)
			if _, err := r.p.Verify(ctx, r.cred); codeOf(t, err) != c.code {
				t.Fatalf("Verify = %v, want %s", err, c.code)
			}
		})
	}
}

// A task's whole life: dispatched into a new conversation, read while Gemini writes, read done (the conversation is
// then free in the pool, reserved for follow-ups), continued, stopped early, interrupted.
func TestTaskLifecycle(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	rs, sr, err := r.p.CreateSession(ctx, r.cred, "", "画一只猫\n第二行")
	if err != nil || sr.Status != provider.Sent || rs.Kind != protocol.KindTask || rs.Title != "画一只猫" || rs.Ref["conv"] != "conv-new" {
		t.Fatalf("CreateSession = %+v, %+v, %v", rs, sr, err)
	}
	task := rs.ExternalID
	if task != "20261213-093000" || sr.ExternalID != task+":1:u" {
		t.Fatalf("task %q, sent %q", task, sr.ExternalID)
	}
	d := r.h.last("dispatch")
	if argOf(d, "--dir") != r.dir || argOf(d, "--mount-dir") != r.mount || !slices.Contains(d, "--skip-post-wait") {
		t.Fatalf("dispatch args %q", d)
	}
	prompt := argOf(d, "--prompt")
	for _, want := range []string{"proj/.gemini-task/" + task + "/brief-1.md", "result-1.md", "DONE", "绝对路径 " + r.dir, "独立新任务", "原始分辨率"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q: %s", want, prompt)
		}
	}
	if strings.Contains(prompt, "画一只猫") {
		t.Error("the owner's text is typed into the window; it belongs in the brief")
	}
	if b, _ := os.ReadFile(briefPath(r.dir, task, 1)); string(b) != "画一只猫\n第二行\n" {
		t.Fatalf("brief = %q", b)
	}
	if fi, _ := os.Stat(briefPath(r.dir, task, 1)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("brief mode %v", fi.Mode())
	}

	// Nothing written yet: only the owner's turn.
	pg, err := r.p.ListMessages(ctx, r.cred, provider.SessionRef{ExternalID: task}, provider.ListOptions{})
	if err != nil || len(pg.Messages) != 1 || pg.Messages[0].Role != protocol.RoleUser {
		t.Fatalf("messages = %+v, %v", pg, err)
	}
	// Half written: returned, flagged truncated.
	writeFile(t, resultPath(r.dir, task, 1), "第一步：草图\n")
	pg, _ = r.p.ListMessages(ctx, r.cred, provider.SessionRef{ExternalID: task}, provider.ListOptions{})
	if len(pg.Messages) != 2 || !pg.Messages[1].Blocks[0].Truncated || pg.Messages[1].Blocks[0].Text != "第一步：草图" {
		t.Fatalf("partial answer = %+v", pg.Messages)
	}
	// The list reads the unfinished task live: working, then idle without DONE (stopped early, said as such, not
	// shown running), and when the helper cannot answer, what was last read.
	r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(true), InProgress: true}
	ss, _ := r.p.ListSessions(ctx, r.cred)
	if len(ss) != 1 || ss[0].Ref["status"] != "running" || ss[0].Ref["last_turn_error"] != "" {
		t.Fatalf("sessions = %+v", ss)
	}
	r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(true)}
	ss, _ = r.p.ListSessions(ctx, r.cred)
	if ss[0].Ref["status"] != "idle" || ss[0].Ref["last_turn_error"] != TurnStoppedEarly {
		t.Fatalf("stopped early in the list = %+v", ss[0].Ref)
	}
	r.h.err = errors.New("helper gone")
	if ss, err := r.p.ListSessions(ctx, r.cred); err == nil || len(ss) != 0 {
		// Unpinned accounts need the helper to know whose tasks to list; pinned ones (this rig) do not.
		if err != nil || ss[0].Ref["last_turn_error"] != TurnStoppedEarly {
			t.Fatalf("list with the helper failing = %+v, %v", ss, err)
		}
	}
	r.h.err = nil
	// Done, with a picture saved during the turn.
	r.now = r.now.Add(time.Minute)
	writeFile(t, resultPath(r.dir, task, 1), "第一步：草图\n第二步：上色\n\n**DONE**\n")
	img := filepath.Join(taskDir(r.dir, task), "cat.png")
	writeFile(t, img, "png")
	_ = os.Chtimes(img, r.now, r.now)
	pg, _ = r.p.ListMessages(ctx, r.cred, provider.SessionRef{ExternalID: task}, provider.ListOptions{})
	ans := pg.Messages[1]
	if len(ans.Blocks) != 2 || ans.Blocks[0].Truncated || ans.Blocks[0].Text != "第一步：草图\n第二步：上色" ||
		ans.Blocks[1].Type != "attachment" || ans.Blocks[1].Name != img || ans.Blocks[1].Kind != "image/png" {
		t.Fatalf("done answer = %+v", ans.Blocks)
	}
	ss, _ = r.p.ListSessions(ctx, r.cred)
	if ss[0].Ref["status"] != "done" {
		t.Fatalf("sessions = %+v", ss)
	}
	e := poolEntry(t, r, "conv-new")
	if e.Status != statusIdle || !e.LastDone || e.TaskID != task || e.ReservedUntil <= r.now.UnixMilli() {
		t.Fatalf("pool entry after done = %+v", e)
	}

	// A follow-up goes into the task's own conversation, after a live check.
	r.now = r.now.Add(time.Minute)
	sr, err = r.p.Send(ctx, r.cred, provider.SessionRef{ExternalID: task}, provider.Outgoing{Text: "再画一只狗"}, provider.SendContext{})
	if err != nil || sr.Status != provider.Sent || sr.ExternalID != task+":2:u" {
		t.Fatalf("Send = %+v, %v", sr, err)
	}
	c := r.h.last("continue-conv")
	if argOf(c, "--conv-id") != "conv-new" || !strings.Contains(argOf(c, "--prompt"), "继续任务 "+task) || !strings.Contains(argOf(c, "--prompt"), "brief-2.md") {
		t.Fatalf("continue args %q", c)
	}
	cmds := r.h.commands()
	if i := slices.Index(cmds, "continue-conv"); i < 1 || cmds[i-1] != "conv-status" {
		t.Fatalf("continued without a live check: %v", cmds)
	}
	if e := poolEntry(t, r, "conv-new"); e.Status != statusBusy || e.Turns != 2 || e.LastDone {
		t.Fatalf("pool entry after follow-up = %+v", e)
	}

	// Gemini went idle without DONE: stopped early, said, never continued on its own.
	writeFile(t, resultPath(r.dir, task, 2), "狗画了一半\n")
	r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(true)}
	before := len(r.h.commands())
	ts, err := r.p.TurnState(ctx, r.cred, provider.SessionRef{ExternalID: task})
	if err != nil || ts.LastTurnError != TurnStoppedEarly || ts.Running {
		t.Fatalf("TurnState = %+v, %v", ts, err)
	}
	if slices.Contains(r.h.commands()[before:], "continue-conv") {
		t.Fatal("continued a stopped turn on its own")
	}
	r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(true), InProgress: true}
	if ts, _ := r.p.TurnState(ctx, r.cred, provider.SessionRef{ExternalID: task}); !ts.Running {
		t.Fatalf("running TurnState = %+v", ts)
	}
	r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(true), NeedsAttention: true}
	if ts, _ := r.p.TurnState(ctx, r.cred, provider.SessionRef{ExternalID: task}); !ts.WaitingForUser {
		t.Fatalf("waiting TurnState = %+v", ts)
	}
	r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(false)}
	if ts, _ := r.p.TurnState(ctx, r.cred, provider.SessionRef{ExternalID: task}); ts.LastTurnError != TurnConversationLost {
		t.Fatalf("lost TurnState = %+v", ts)
	}

	if err := r.p.Interrupt(ctx, r.cred, provider.SessionRef{ExternalID: task}); err != nil {
		t.Fatal(err)
	}
	if argOf(r.h.last("stop-conv"), "--conv-id") != "conv-new" {
		t.Fatalf("stop args %q", r.h.last("stop-conv"))
	}
	if e := poolEntry(t, r, "conv-new"); e.Status != statusIdle || e.LastOutcome != "stopped" || e.LastDone {
		t.Fatalf("pool entry after stop = %+v", e)
	}
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func poolEntry(t *testing.T, r *rig, conv string) PoolEntry {
	t.Helper()
	var e PoolEntry
	var ok bool
	if err := r.p.pool.With(context.Background(), func(tx *PoolTx) error {
		e, ok = tx.Entry(conv)
		return nil
	}); err != nil || !ok {
		t.Fatalf("pool entry %s: %v, %v", conv, ok, err)
	}
	return e
}

// Guard 1 and 2 on a new task: a free pooled conversation is offered only after it is seen idle; busy ones,
// another account's and another folder's are excluded; an answer naming an excluded one is not trusted.
func TestDispatchReusesOnlyFreeConversations(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	otherMount := filepath.Join(filepath.Dir(r.mount), "elsewhere")
	if err := r.p.pool.With(ctx, func(tx *PoolTx) error {
		tx.f.Conversations = map[string]*PoolEntry{
			"idle-a":      {MountDir: r.mount, Alias: "user2", Status: statusIdle, LastDone: true, Turns: 3, LastUsedMs: 1},
			"idle-b":      {MountDir: r.mount, Alias: "user2", Status: statusIdle, LastDone: true, Turns: 1, LastUsedMs: 2},
			"working":     {MountDir: r.mount, Alias: "user2", Status: statusIdle, LastDone: true, Turns: 0, LastUsedMs: 3},
			"reserved":    {MountDir: r.mount, Alias: "user2", Status: statusIdle, LastDone: true, ReservedUntil: r.now.Add(time.Hour).UnixMilli()},
			"other-acct":  {MountDir: r.mount, Alias: "user3", Status: statusIdle, LastDone: true},
			"other-mount": {MountDir: otherMount, Alias: "user2", Status: statusIdle, LastDone: true},
			"held":        {MountDir: r.mount, Alias: "user2", Status: statusBusy, LeasePID: os.Getpid(), LeaseUntilMs: r.now.Add(time.Hour).UnixMilli(), TaskID: "x"},
			"unfinished":  {MountDir: r.mount, Alias: "user2", Status: statusIdle, LastUsedMs: r.now.UnixMilli()},
		}
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.h.status["working"] = HelperResult{OK: true, ConvFound: ptr(true), InProgress: true}
	r.h.dispatch = func(args []string) HelperResult {
		return HelperResult{OK: true, ConvID: argsOf(args, "--preferred-conv")[0]}
	}
	rs, sr, err := r.p.CreateSession(ctx, r.cred, "", "任务")
	if err != nil || sr.Status != provider.Sent {
		t.Fatalf("CreateSession = %+v, %v", sr, err)
	}
	d := r.h.last("dispatch")
	if got := argsOf(d, "--preferred-conv"); !slices.Equal(got, []string{"idle-b", "idle-a"}) {
		t.Errorf("preferred %v (fewest turns first; the working one dropped)", got)
	}
	excluded := argsOf(d, "--exclude-conv")
	for _, id := range []string{"working", "reserved", "other-acct", "other-mount", "held", "unfinished"} {
		if !slices.Contains(excluded, id) {
			t.Errorf("%s not excluded: %v", id, excluded)
		}
	}
	if rs.Ref["conv"] != "idle-b" {
		t.Fatalf("session conv %q", rs.Ref["conv"])
	}
	if e := poolEntry(t, r, "idle-b"); e.Status != statusBusy || e.TaskID != rs.ExternalID || e.LeasePID != os.Getpid() {
		t.Fatalf("bound entry = %+v", e)
	}

	// The helper answering a conversation it was told to exclude: typed somewhere it must not be, so unconfirmed,
	// the task kept for a look, and the excluded conversation left to its own task.
	r.now = r.now.Add(time.Second)
	r.h.dispatch = func([]string) HelperResult { return HelperResult{OK: true, ConvID: "held"} }
	rs2, sr, err := r.p.CreateSession(ctx, r.cred, "", "第二个")
	if err != nil || sr.Status != provider.Unconfirmed || rs2.ExternalID == "" {
		t.Fatalf("CreateSession into excluded = %+v, %+v, %v", rs2, sr, err)
	}
	if e := poolEntry(t, r, "held"); e.TaskID != "x" {
		t.Fatalf("excluded conversation rebound: %+v", e)
	}
}

func TestDispatchRefusals(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		res    HelperResult
		code   string
		status provider.SendStatus
	}{
		{"pool all busy", HelperResult{Code: exitFolderOrSlot, PoolAllBusy: true, Error: "所有槽位忙"}, provider.CodeBrowserBusy, ""},
		{"folder not connected", HelperResult{Code: exitFolderOrSlot, Error: "目录未连"}, provider.CodeNotFound, ""},
		{"task mode", HelperResult{Code: exitTaskMode, Error: "任务模式失败"}, provider.CodeTaskMode, ""},
		{"quota limited", HelperResult{Code: exitSendFailed, Error: "You've reached your limit. Try again in 2 hours."}, provider.CodeRateLimited, ""},
		{"send not confirmed", HelperResult{Code: exitSendFailed, Error: "发送失败"}, "", provider.Unconfirmed},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.h.dispatch = func([]string) HelperResult { return c.res }
			rs, sr, err := r.p.CreateSession(ctx, r.cred, "", "hi")
			if c.status != "" {
				if err != nil || sr.Status != c.status || rs.ExternalID == "" {
					t.Fatalf("= %+v, %+v, %v", rs, sr, err)
				}
				if _, err := readMeta(r.dir, rs.ExternalID); err != nil {
					t.Fatalf("unconfirmed task not kept: %v", err)
				}
				return
			}
			if codeOf(t, err) != c.code {
				t.Fatalf("err = %v, want %s", err, c.code)
			}
			if ents, _ := os.ReadDir(taskRoot(r.dir)); len(ents) != 0 {
				t.Fatalf("refused task left behind: %v", ents)
			}
		})
	}
}

// Guards 1–3 on a follow-up: never typed into a conversation that is working, waiting on a confirmation, gone, or
// bound to another task since, nor under another account.
func TestSendGuards(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		setup func(r *rig, task string)
		code  string
	}{
		{"working", func(r *rig, _ string) {
			r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(true), InProgress: true}
		}, provider.CodeBrowserBusy},
		{"needs attention", func(r *rig, _ string) {
			r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(true), NeedsAttention: true}
		}, provider.CodeBrowserBusy},
		{"conversation gone", func(r *rig, _ string) { r.h.status["conv-new"] = HelperResult{OK: true, ConvFound: ptr(false)} }, provider.CodeNotFound},
		{"conversation reused by another task", func(r *rig, _ string) {
			_ = r.p.pool.With(ctx, func(tx *PoolTx) error {
				tx.f.Conversations["conv-new"].TaskID = "20261213-120000"
				tx.dirty = true
				return nil
			})
		}, provider.CodeNotFound},
		{"another account active", func(r *rig, _ string) {
			r.cred = r.dir // unpinned: whoever is active, but the task keeps its own account
			r.h.check.ActiveUserAlias = "user3"
			_ = os.WriteFile(r.config, accountConfigBytes("user3"), 0o600)
		}, provider.CodeNotFound},
		{"unknown task", func(r *rig, task string) { _ = os.Remove(filepath.Join(taskDir(r.dir, task), taskMetaName)) }, provider.CodeNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			rs, _, err := r.p.CreateSession(ctx, r.cred, "", "hi")
			if err != nil {
				t.Fatal(err)
			}
			c.setup(r, rs.ExternalID)
			_, err = r.p.Send(ctx, r.cred, provider.SessionRef{ExternalID: rs.ExternalID}, provider.Outgoing{Text: "next"}, provider.SendContext{})
			if c.name == "another account active" {
				// The task is not even listed under the other account.
				if codeOf(t, err) != provider.CodeAuthFailed && codeOf(t, err) != provider.CodeNotFound {
					t.Fatalf("err = %v", err)
				}
			} else if codeOf(t, err) != c.code {
				t.Fatalf("err = %v, want %s", err, c.code)
			}
			if slices.Contains(r.h.commands(), "continue-conv") {
				t.Fatal("typed into a guarded conversation")
			}
			if _, err := os.Stat(briefPath(r.dir, rs.ExternalID, 2)); err == nil {
				t.Fatal("refused turn's brief left behind")
			}
		})
	}
}

func TestSendUnconfirmedKeepsTheTurn(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	rs, _, _ := r.p.CreateSession(ctx, r.cred, "", "hi")
	r.h.cont = func([]string) HelperResult { return HelperResult{Code: exitSendFailed, Error: "未确认送达"} }
	sr, err := r.p.Send(ctx, r.cred, provider.SessionRef{ExternalID: rs.ExternalID}, provider.Outgoing{Text: "next"}, provider.SendContext{})
	if err != nil || sr.Status != provider.Unconfirmed {
		t.Fatalf("Send = %+v, %v", sr, err)
	}
	m, _ := readMeta(r.dir, rs.ExternalID)
	if len(m.Turns) != 2 {
		t.Fatalf("turns = %+v", m.Turns)
	}
	if _, err := os.Stat(briefPath(r.dir, rs.ExternalID, 2)); err != nil {
		t.Fatal("unconfirmed turn's brief dropped")
	}
}

// Only tasks Ensemble started, for the account active now, are listed: GeminiDock's own task directories, another
// account's tasks and a meta naming another folder are not.
func TestListSessionsShowsOnlyOwnTasks(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	rs, _, _ := r.p.CreateSession(ctx, r.cred, "", "mine")
	if err := os.MkdirAll(taskDir(r.dir, "20261201-000000"), 0o700); err != nil { // GeminiDock's own
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(taskDir(r.dir, "20261201-000000"), "result.md"), "DONE")
	for task, m := range map[string]taskMeta{
		"20261202-000000": {V: 1, Task: "20261202-000000", Conv: "c", Alias: "user3", Dir: r.dir, Turns: []taskTurn{{N: 1}}},
		"20261203-000000": {V: 1, Task: "20261203-000000", Conv: "c", Alias: "user2", Dir: "/elsewhere", Turns: []taskTurn{{N: 1}}},
	} {
		_ = os.MkdirAll(taskDir(r.dir, task), 0o700)
		m2 := m
		m2.Dir = r.dir
		_ = writeMeta(m2)
		if m.Dir != r.dir { // rewrite with the foreign folder
			b, _ := os.ReadFile(filepath.Join(taskDir(r.dir, task), taskMetaName))
			writeFile(t, filepath.Join(taskDir(r.dir, task), taskMetaName), strings.Replace(string(b), r.dir, m.Dir, 1))
		}
	}
	ss, err := r.p.ListSessions(ctx, r.cred)
	if err != nil || len(ss) != 1 || ss[0].ExternalID != rs.ExternalID {
		t.Fatalf("sessions = %+v, %v", ss, err)
	}
	for _, bad := range []string{"../../etc", "20261202-000000", "x"} {
		if _, err := r.p.ListMessages(ctx, r.cred, provider.SessionRef{ExternalID: bad}, provider.ListOptions{}); codeOf(t, err) != provider.CodeNotFound {
			t.Errorf("ListMessages(%q) = %v", bad, err)
		}
	}
}

func TestHelperFailureIsUnavailableOrBusy(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.h.err = context.DeadlineExceeded
	if _, err := r.p.Verify(ctx, r.cred); codeOf(t, err) != provider.CodeBrowserBusy {
		t.Fatalf("timed-out helper = %v", err)
	}
}

// An unpinned account lists the tasks of the account active now: from account_config, or from the helper when that
// file cannot be read, as the task was dispatched.
func TestUnpinnedReadsFollowTheActiveAccount(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.cred = r.dir
	rs, _, err := r.p.CreateSession(ctx, r.cred, "", "hi")
	if err != nil {
		t.Fatal(err)
	}
	r.p.opts.AccountConfig = "-"
	ss, err := r.p.ListSessions(ctx, r.cred)
	if err != nil || len(ss) != 1 || ss[0].ExternalID != rs.ExternalID {
		t.Fatalf("sessions via the helper = %+v, %v", ss, err)
	}
	r.h.check.ActiveUserAlias = "user3"
	if ss, _ := r.p.ListSessions(ctx, r.cred); len(ss) != 0 {
		t.Fatalf("another account lists user2's task: %+v", ss)
	}
}

// Review fixes: what a task acts on comes from the pool's binding, never from the task's own directory, and a task
// that no longer owns its conversation (forgotten by the pool, or given to another task) neither continues, stops
// nor reads another task's turn there.
func TestActionsFollowThePoolBindingOnly(t *testing.T) {
	ctx := context.Background()
	ref := func(task string) provider.SessionRef { return provider.SessionRef{ExternalID: task} }

	t.Run("tampered ensemble.json", func(t *testing.T) {
		r := newRig(t)
		rs, _, _ := r.p.CreateSession(ctx, r.cred, "", "hi")
		m, _ := readMeta(r.dir, rs.ExternalID)
		m.Conv = "victim"
		_ = writeMeta(m)
		if _, err := r.p.Send(ctx, r.cred, ref(rs.ExternalID), provider.Outgoing{Text: "next"}, provider.SendContext{}); err != nil {
			t.Fatal(err)
		}
		if got := argOf(r.h.last("continue-conv"), "--conv-id"); got != "conv-new" {
			t.Fatalf("continued in %q", got)
		}
		_ = r.p.Interrupt(ctx, r.cred, ref(rs.ExternalID))
		if got := argOf(r.h.last("stop-conv"), "--conv-id"); got != "conv-new" {
			t.Fatalf("stopped %q", got)
		}
	})

	t.Run("forgotten by the pool", func(t *testing.T) {
		r := newRig(t)
		rs, _, _ := r.p.CreateSession(ctx, r.cred, "", "hi")
		_ = r.p.pool.With(ctx, func(tx *PoolTx) error { tx.Forget("conv-new"); return nil })
		if _, err := r.p.Send(ctx, r.cred, ref(rs.ExternalID), provider.Outgoing{Text: "next"}, provider.SendContext{}); codeOf(t, err) != provider.CodeNotFound {
			t.Fatalf("Send = %v", err)
		}
		if ts, err := r.p.TurnState(ctx, r.cred, ref(rs.ExternalID)); err != nil || ts.LastTurnError != TurnConversationLost {
			t.Fatalf("TurnState = %+v, %v", ts, err)
		}
		if slices.Contains(r.h.commands(), "continue-conv") {
			t.Fatal("continued a conversation the task no longer owns")
		}
	})

	t.Run("given to another task", func(t *testing.T) {
		r := newRig(t)
		a, _, _ := r.p.CreateSession(ctx, r.cred, "", "A")
		_ = r.p.pool.With(ctx, func(tx *PoolTx) error {
			tx.f.Conversations["conv-new"].TaskID = "20261213-120000"
			tx.dirty = true
			return nil
		})
		before := len(r.h.commands())
		if err := r.p.Interrupt(ctx, r.cred, ref(a.ExternalID)); codeOf(t, err) != provider.CodeNotFound {
			t.Fatalf("Interrupt = %v", err)
		}
		if ts, _ := r.p.TurnState(ctx, r.cred, ref(a.ExternalID)); ts.LastTurnError != TurnConversationLost {
			t.Fatalf("TurnState reads another task's turn: %+v", ts)
		}
		for _, c := range r.h.commands()[before:] {
			if c == "stop-conv" || c == "conv-status" {
				t.Fatalf("acted on another task's conversation: %v", r.h.commands()[before:])
			}
		}
	})

	t.Run("unconfirmed dispatch into an excluded conversation", func(t *testing.T) {
		r := newRig(t)
		_ = r.p.pool.With(ctx, func(tx *PoolTx) error {
			tx.f.Conversations["held"] = &PoolEntry{MountDir: r.mount, Alias: "user2", Status: statusBusy, LeasePID: os.Getpid(),
				LeaseUntilMs: r.now.Add(time.Hour).UnixMilli(), TaskID: "20261213-000000", LastUsedMs: r.now.UnixMilli()}
			tx.dirty = true
			return nil
		})
		r.h.dispatch = func([]string) HelperResult { return HelperResult{OK: true, ConvID: "held"} }
		rs, sr, err := r.p.CreateSession(ctx, r.cred, "", "hi")
		if err != nil || sr.Status != provider.Unconfirmed || rs.Ref["conv"] != "" {
			t.Fatalf("CreateSession = %+v, %+v, %v", rs, sr, err)
		}
		if m, _ := readMeta(r.dir, rs.ExternalID); m.Conv != "" {
			t.Fatalf("recorded the other task's conversation: %+v", m)
		}
		if err := r.p.Interrupt(ctx, r.cred, ref(rs.ExternalID)); codeOf(t, err) != provider.CodeNotFound {
			t.Fatalf("Interrupt = %v", err)
		}
		if slices.Contains(r.h.commands(), "stop-conv") {
			t.Fatal("stopped the other task's turn")
		}
	})
}

// A brief-<n>.md left by a sender that died before recording its turn never blocks the task: it is replaced.
func TestSendReplacesAStaleBrief(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	rs, _, _ := r.p.CreateSession(ctx, r.cred, "", "hi")
	writeFile(t, briefPath(r.dir, rs.ExternalID, 2), "left by a dead sender\n")
	sr, err := r.p.Send(ctx, r.cred, provider.SessionRef{ExternalID: rs.ExternalID}, provider.Outgoing{Text: "mine"}, provider.SendContext{})
	if err != nil || sr.Status != provider.Sent {
		t.Fatalf("Send = %+v, %v", sr, err)
	}
	if b, _ := os.ReadFile(briefPath(r.dir, rs.ExternalID, 2)); string(b) != "mine\n" {
		t.Fatalf("brief = %q", b)
	}
	if m, _ := readMeta(r.dir, rs.ExternalID); len(m.Turns) != 2 || m.Turns[1].N != 2 {
		t.Fatalf("turns = %+v", m.Turns)
	}
}

// A dispatch the helper says went, without saying where: unconfirmed (never reported failed, which would invite a
// second send), the task kept and owning no conversation.
func TestDispatchWithoutConversationIsUnconfirmed(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.h.dispatch = func([]string) HelperResult { return HelperResult{OK: true} }
	rs, sr, err := r.p.CreateSession(ctx, r.cred, "", "hi")
	if err != nil || sr.Status != provider.Unconfirmed || rs.ExternalID == "" || rs.Ref["conv"] != "" {
		t.Fatalf("CreateSession = %+v, %+v, %v", rs, sr, err)
	}
	if _, err := r.p.Send(ctx, r.cred, provider.SessionRef{ExternalID: rs.ExternalID}, provider.Outgoing{Text: "x"}, provider.SendContext{}); codeOf(t, err) != provider.CodeNotFound {
		t.Fatalf("Send = %v", err)
	}
}

// Gemini.app's account aliases are one account whatever their case.
func TestAliasCase(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.cred = "User2@" + r.dir
	r.h.check.ActiveUserAlias = "USER2"
	rs, sr, err := r.p.CreateSession(ctx, r.cred, "", "hi")
	if err != nil || sr.Status != provider.Sent {
		t.Fatalf("CreateSession = %+v, %v", sr, err)
	}
	ss, err := r.p.ListSessions(ctx, r.cred)
	if err != nil || len(ss) != 1 || ss[0].ExternalID != rs.ExternalID {
		t.Fatalf("sessions = %+v, %v", ss, err)
	}
	if _, err := r.p.Send(ctx, r.cred, provider.SessionRef{ExternalID: rs.ExternalID}, provider.Outgoing{Text: "next"}, provider.SendContext{}); err != nil {
		t.Fatal(err)
	}
}
