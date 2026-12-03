package browser

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

func TestGeminiStartCapability(t *testing.T) {
	if !New(SiteGeminiTasks, nil).SupportsStart() || !provider.CanStart(New(SiteGeminiTasks, nil)) {
		t.Fatal("Gemini Tasks should start sessions")
	}
	for _, site := range []Site{SiteMuse, SiteClaudeDuet, SiteDots} {
		a := New(site, nil)
		if a.SupportsStart() || provider.CanStart(a) {
			t.Errorf("%s should not start sessions", site.Provider)
		}
		if _, _, err := a.CreateSession(context.Background(), "mac-1", "", "hi"); provider.CodeOf(err) != provider.CodeUnavailable {
			t.Errorf("%s CreateSession = %v, want %s", site.Provider, err, provider.CodeUnavailable)
		}
	}
}

func TestGeminiStartTitle(t *testing.T) {
	long := strings.Repeat("任", geminiTitleRunes+5)
	for _, tc := range []struct{ title, text, want string }{
		{"  巡检脚本 ", "x", "巡检脚本"},
		{"", "  看看 uname -a\n然后汇报", "看看 uname -a"},
		{"", long, strings.Repeat("任", geminiTitleRunes) + "…"},
		{"", "\n\n", geminiTaskTitle},
	} {
		if got := geminiStartTitle(tc.title, tc.text); got != tc.want {
			t.Errorf("geminiStartTitle(%q, %q) = %q, want %q", tc.title, tc.text, got, tc.want)
		}
	}
}

// A start opens a new conversation, switches it to 任务 mode (never 对话), sends the first message there and keeps the
// new task among the started ones, leaving the main chat's and the remote computer's conversations alone.
func TestGeminiStartTaskScriptSwitchesToTaskMode(t *testing.T) {
	storage := map[string]string{geminiMainKey: "main_chat_c0ffee", geminiComputerKey: "comp_9876543210ab",
		geminiStartedKey: `[{"id":"older_task_1234","at":1,"title":"older"}]`}
	r := runGeminiScript(t, geminiStartTaskScript("巡检", "在终端里跑 uname -a", 1795681464152), geminiPage{
		Href: geminiConv, Turns: []string{"earlier"}, Storage: storage, ClickTakes: true, AnswerLooks: 2,
		NewID: "task_5a5a5a5a5a5a", Record: "r_t1",
	})
	if r.Value["sent"] != true || r.Value["answered"] != true || r.Value["id"] != "r_t1" || r.Value["conversation"] != "task_5a5a5a5a5a5a" {
		t.Fatalf("start = %+v", r)
	}
	if r.called("goto https://gemini.google.com/app") != 1 || r.called("goto https://gemini.google.com/app/") != 0 {
		t.Fatalf("a start opens one new conversation: %v", r.Calls)
	}
	if r.called("click loc=css:"+geminiTaskModeSel) != 1 || r.called("click loc=css:"+geminiChatModeSel) != 0 {
		t.Fatalf("mode clicks: %v", r.Calls)
	}
	if r.Storage[geminiMainKey] != "main_chat_c0ffee" || r.Storage[geminiComputerKey] != "comp_9876543210ab" {
		t.Fatalf("main or computer conversation disturbed: %+v", r.Storage)
	}
	var started []geminiStarted
	if err := json.Unmarshal([]byte(r.Storage[geminiStartedKey]), &started); err != nil || len(started) != 2 ||
		started[0] != (geminiStarted{ID: "task_5a5a5a5a5a5a", At: 1795681464152, Title: "巡检"}) || started[1].ID != "older_task_1234" {
		t.Fatalf("started tasks = %s (%v)", r.Storage[geminiStartedKey], err)
	}
	// Typing comes after the switch.
	typed, switched := -1, -1
	for i, c := range r.Calls {
		if c == "type" && typed < 0 {
			typed = i
		}
		if c == "click loc=css:"+geminiTaskModeSel {
			switched = i
		}
	}
	if switched < 0 || typed < switched {
		t.Fatalf("typed before switching to 任务 mode: %v", r.Calls)
	}
}

// Gemini keeping 任务 mode selected on a new conversation: it is not clicked again.
func TestGeminiStartTaskScriptKeepsASelectedTaskMode(t *testing.T) {
	r := runGeminiScript(t, geminiStartTaskScript("t", "hello", 1), geminiPage{
		Href: "https://gemini.google.com/app", ClickTakes: true, TaskModeOn: true, NewID: "task_abcdef012345", Record: "r_1",
	})
	if r.Value["sent"] != true || r.called("click loc=css:"+geminiTaskModeSel) != 0 {
		t.Fatalf("start = %+v", r)
	}
}

// No 任务 switch, or one that does not take: refused before anything is typed or kept, never a plain chat instead.
func TestGeminiStartTaskScriptRefusesWithoutTaskMode(t *testing.T) {
	for name, p := range map[string]geminiPage{
		"missing": {NoTaskMode: true},
		"stuck":   {TaskModeStuck: true},
	} {
		p.Href, p.ClickTakes, p.NewID = "https://gemini.google.com/app", true, "plain_chat_0001"
		r := runGeminiScript(t, geminiStartTaskScript("t", "hello", 1), p)
		if r.Value["error"] != "task mode" || r.called("type") != 0 || r.called("sent") != 0 || r.Storage[geminiStartedKey] != "" ||
			r.called("click loc=css:"+geminiChatModeSel) != 0 {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// Starting a new task while the current tab still displays a running task (STOP button mounted) switches directly to
// /app in the same tab without waiting for idle or clicking STOP, remembers the prior conversation id, and starts the
// new task cleanly.
func TestGeminiStartTaskScriptSwitchesDirectlyFromBusyTaskWithoutClickingStop(t *testing.T) {
	r := runGeminiScript(t, geminiStartTaskScript("t", "hello", 1), geminiPage{
		Href: geminiConv, Turns: []string{"earlier"}, BusyLooks: 1000, ClickTakes: true, NewID: "task_new_12345678", Record: "r_new",
	})
	if r.Value["sent"] != true || r.Value["conversation"] != "task_new_12345678" || r.Value["id"] != "r_new" {
		t.Fatalf("start from busy tab = %+v", r)
	}
	if r.called("goto https://gemini.google.com/app") != 1 {
		t.Fatalf("expected direct navigation to /app: %v", r.Calls)
	}
	for _, c := range r.Calls {
		if strings.Contains(c, geminiStopSel) || strings.Contains(c, "停止") || strings.Contains(strings.ToLower(c), "stop") {
			t.Fatalf("must never click STOP on previous running task: %v", r.Calls)
		}
	}
}

func TestGeminiStartTaskScriptNotTaken(t *testing.T) {
	r := runGeminiScript(t, geminiStartTaskScript("t", "hello", 1), geminiPage{Href: "https://gemini.google.com/app"})
	if r.Value["error"] != "not sent" || r.Draft != "" || r.Storage[geminiStartedKey] != "" {
		t.Fatalf("%+v", r)
	}
}

func TestGeminiCreateSession(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"sent": true, "clicked": true, "answered": false, "id": "r_7", "conversation": "c_task_5a5a5a5a5a5a"}), nil
	}}
	before := time.Now().UnixMilli()
	sess, res, err := New(SiteGeminiTasks, fd).CreateSession(ctx, cred, "", "  在终端里跑 df -h  ")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.ExternalID != "task_5a5a5a5a5a5a" || sess.Kind != protocol.KindTask || !sess.CanSend || sess.ParentExternalID != "" ||
		sess.Title != "在终端里跑 df -h" || sess.Ref["url"] != "https://gemini.google.com/app/task_5a5a5a5a5a5a" ||
		sess.Ref["status"] != geminiRunning || sess.LastActivityMs < before {
		t.Fatalf("session = %+v", sess)
	}
	if res.Status != provider.Sent || res.ExternalID != "r_7:u" || len(res.Messages) != 1 || res.Messages[0].Role != protocol.RoleUser ||
		res.Messages[0].Blocks[0].Text != "在终端里跑 df -h" {
		t.Fatalf("result = %+v", res)
	}
	sc := fd.gotReqs[0].Script
	for _, want := range []string{strconv.Quote(geminiTaskModeSel), `"ensemble.gemini.tasks"`, `"text":"在终端里跑 df -h"`} {
		if !strings.Contains(sc, want) {
			t.Errorf("start script missing %q", want)
		}
	}
	// It reads the main chat's id only through the shared prelude's __mainID, and keeps neither it nor the computer's.
	for _, unwanted := range []string{strconv.Quote(geminiChatModeSel), "MAIN_KEY", "COMP_KEY", strconv.Quote(geminiComputerKey)} {
		if strings.Contains(sc, unwanted) {
			t.Errorf("start script names %q", unwanted)
		}
	}

	for _, tc := range []struct {
		value any
		code  string
	}{
		{map[string]any{"error": "task mode", "mode": "missing"}, provider.CodeTaskMode},
		{map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{map[string]any{"error": "human check"}, provider.CodeHumanCheck},
		{map[string]any{"error": "http 429"}, provider.CodeRateLimited},
		{map[string]any{"error": "busy"}, provider.CodeBrowserBusy},
		{map[string]any{"error": "not sent", "cause": "page.waitForSelector: Timeout 15000ms exceeded"}, provider.CodeBrowserBusy},
		{map[string]any{"error": "not sent", "clicked": true}, provider.CodeUpstreamError},
		// Possibly gone, but not named: not reported as a failure to start again.
		{map[string]any{"sent": false, "clicked": true}, provider.CodeStartUnconfirmed},
		{map[string]any{"sent": true, "id": "r_1"}, provider.CodeStartUnconfirmed},
	} {
		d := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.value), nil }}
		if _, _, err := New(SiteGeminiTasks, d).CreateSession(ctx, cred, "t", "x"); provider.CodeOf(err) != tc.code {
			t.Errorf("%v: %v, want %s", tc.value, err, tc.code)
		}
	}
	timeout := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return RunResult{Error: "timeout"}, nil }}
	if _, _, err := New(SiteGeminiTasks, timeout).CreateSession(ctx, cred, "t", "x"); provider.CodeOf(err) != provider.CodeStartUnconfirmed {
		t.Fatalf("timeout: %v", err)
	}
	if _, _, err := New(SiteGeminiTasks, timeout).CreateSession(ctx, cred, "t", "  "); err == nil {
		t.Fatal("empty first message started")
	}
}

// The tasks Ensemble started, and the remote computer's conversation, are tasks even while the sidebar lists them as
// plain chats; one it does not list yet stays listed for a while; the main chat and other chats are unchanged.
func TestGeminiListSessionsKnowsStartedTasks(t *testing.T) {
	now := time.Now().UnixMilli()
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{
			"main":     "c0ffee",
			"computer": "comp_9876543210ab",
			"started": []map[string]any{
				{"id": "task_listed_as_chat", "at": now - 1000, "title": "巡检"},
				{"id": "task_not_listed_yet", "at": now - 2000, "title": "新任务"},
				{"id": "task_long_gone", "at": now - 2*geminiStartedGrace.Milliseconds(), "title": "旧"},
				{"id": "task_in_tasks", "at": now - 3000, "title": "mine"},
				{"id": "c0ffee", "at": now, "title": "not main"},
			},
			"chats": []map[string]any{
				{"id": "c0ffee", "title": "kept", "at": 10},
				{"id": "task_listed_as_chat", "title": "", "at": 20},
				{"id": "comp_9876543210ab", "title": "远程计算机", "at": 30},
				{"id": "task_in_tasks", "title": "chat view", "at": 35},
				{"id": "aa11", "title": "旅行", "at": 40},
			},
			"tasks": []map[string]any{
				{"id": "task_in_tasks", "title": "Gemini's title", "at": 50, "status": "waiting"},
			},
		}), nil
	}}
	ss, err := New(SiteGeminiTasks, fd).ListSessions(context.Background(), EncodeCredential(Credential{MachineID: "mac-1"}))
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	got := map[string]provider.RemoteSession{}
	var order []string
	for _, s := range ss {
		if _, dup := got[s.ExternalID]; dup {
			t.Fatalf("%s listed twice: %+v", s.ExternalID, ss)
		}
		got[s.ExternalID] = s
		order = append(order, s.ExternalID)
	}
	want := []string{"main", "aa11", "task_in_tasks", "task_listed_as_chat", "comp_9876543210ab", "task_not_listed_yet"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("sessions = %v, want %v", order, want)
	}
	if m := got["main"]; m.Kind != protocol.KindMain || m.LastActivityMs != 10 {
		t.Fatalf("main = %+v", m)
	}
	if s := got["aa11"]; s.Kind != protocol.KindSide || s.ParentExternalID != "main" {
		t.Fatalf("plain chat = %+v", s)
	}
	if s := got["task_in_tasks"]; s.Kind != protocol.KindTask || s.Title != "Gemini's title" || s.Ref["status"] != "waiting" || s.LastActivityMs != 50 {
		t.Fatalf("Gemini's own listing comes first: %+v", s)
	}
	if s := got["task_listed_as_chat"]; s.Kind != protocol.KindTask || s.ParentExternalID != "" || s.Title != "巡检" || s.LastActivityMs != 20 {
		t.Fatalf("started task listed as a chat = %+v", s)
	}
	if s := got["comp_9876543210ab"]; s.Kind != protocol.KindTask || s.Title != "远程计算机" {
		t.Fatalf("remote computer conversation = %+v", s)
	}
	if s := got["task_not_listed_yet"]; s.Kind != protocol.KindTask || s.Title != "新任务" || !s.CanSend || s.Ref["status"] != "" ||
		s.Ref["url"] != "https://gemini.google.com/app/task_not_listed_yet" {
		t.Fatalf("started task not listed yet = %+v", s)
	}
	sc := fd.gotReqs[0].Script
	if !strings.Contains(sc, `"startedKey":"ensemble.gemini.tasks"`) || !strings.Contains(sc, `"computerKey":"ensemble.gemini.computer"`) {
		t.Fatalf("list script does not read the started tasks")
	}
}

// A task Ensemble started is continued as any task: the send opens it and never switches a mode.
func TestGeminiSendContinuesAStartedTask(t *testing.T) {
	r := runGeminiScript(t, geminiSendScript("task_5a5a5a5a5a5a", "再跑一次"), geminiPage{
		Href: "https://gemini.google.com/app", Turns: []string{"在终端里跑 df -h"}, ClickTakes: true, Record: "r_2",
		Storage: map[string]string{geminiMainKey: "main_chat_c0ffee"},
	})
	if r.Value["sent"] != true || r.called("goto https://gemini.google.com/app/task_5a5a5a5a5a5a") != 1 ||
		r.called("click loc=css:"+geminiTaskModeSel) != 0 || r.called("click loc=css:"+geminiChatModeSel) != 0 ||
		r.Storage[geminiMainKey] != "main_chat_c0ffee" {
		t.Fatalf("%+v", r)
	}
}

// A failure before anything is typed (the page does not load) did not send: refused as not sent, not unconfirmed.
func TestGeminiStartTaskScriptFailingBeforeTypingDidNotSend(t *testing.T) {
	r := runGeminiScript(t, geminiStartTaskScript("t", "hello", 1), geminiPage{Href: geminiConv, GotoFails: true})
	if r.Value["error"] != "not sent" || r.called("type") != 0 || r.Value["thrown"] != nil {
		t.Fatalf("%+v", r)
	}
}

// The address not showing the new task, an older task's turn with the same text is not taken for it: the start is
// unconfirmed rather than attached to the wrong task.
func TestGeminiStartTaskScriptDoesNotTakeAnOlderTask(t *testing.T) {
	const at = 1795681464152
	const previous = "task_previous_1234"
	const stored = `[{"id":"task_previous_1234","at":1795681449152,"title":"Earlier task"}]`
	r := runGeminiScript(t, geminiStartTaskScript("New task", "Check the build", at), geminiPage{
		Href: "https://gemini.google.com/app", ClickTakes: true,
		RecentID: previous, Record: "r_old", RecordAt: at - 15000,
		Storage: map[string]string{geminiStartedKey: stored},
	})
	if r.Value["sent"] != true || r.Value["conversation"] != "" || r.Storage[geminiStartedKey] != stored || r.called("sent ") != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestGeminiStartTaskScriptWaitsForLateTaskAddress(t *testing.T) {
	const task = "task_delayed_1234"
	r := runGeminiScript(t, geminiStartTaskScript("Delayed address", "Check the build", 1795681464152), geminiPage{
		Href: "https://gemini.google.com/app", ClickTakes: true, AnswerLooks: 2,
		NewID: task, NewIDAfterLooks: 13, Record: "r_new",
	})
	if r.Value["sent"] != true || r.Value["conversation"] != task || r.Value["id"] != "r_new" || r.called("sent ") != 1 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Storage[geminiStartedKey], `"id":"`+task+`"`) {
		t.Fatalf("new task was not kept: %q", r.Storage[geminiStartedKey])
	}
}

// The post-answer address re-check (the second 10-iteration poll after
// waitIdle) must itself be covered: with NewIDAfterLooks=25 the address does
// not appear during the first 20-iteration poll (the harness decrements its
// reveal counter on every turn read), so binding the delayed id depends on the
// re-check block. At NewIDAfterLooks=13 the id lands inside the first poll and
// never exercises that block (review on #71, sweep 25/30 vs 13/21).
func TestGeminiStartTaskScriptRechecksAddressAfterAnswerWait(t *testing.T) {
	const task = "task_delayed_after_answer_1234"
	r := runGeminiScript(t, geminiStartTaskScript("Delayed address after answer", "Check the build", 1795681464152), geminiPage{
		Href: "https://gemini.google.com/app", ClickTakes: true, AnswerLooks: 2,
		NewID: task, NewIDAfterLooks: 25, Record: "r_new",
	})
	if r.Value["sent"] != true || r.Value["conversation"] != task || r.Value["id"] != "r_new" || r.called("sent ") != 1 {
		t.Fatalf("post-answer re-check must bind the address that lands after the first poll: %+v", r.Value)
	}
	if !strings.Contains(r.Storage[geminiStartedKey], `"id":"`+task+`"`) {
		t.Fatalf("new task was not kept after the re-check: %q", r.Storage[geminiStartedKey])
	}
}

// The address-only identity fix holds on the multi-account /u/<n>/app shape too: when the new task id never
// appears in the address, the start is unconfirmed and the account-scoped started key is left untouched (no
// guessed id is kept), even though the page's record could name a turn for the same text. The positive /u/ path
// (id captured after the /u/<n> prefix, scoped key written, model/authUser returned) is covered by
// TestGeminiStartTaskWithModelMultiAccountAndDrift.
func TestGeminiStartTaskScriptDoesNotAttachToRecentTaskOnUPath(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@company.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)
	stored := `[{"id":"task_previous_1234","at":1795681449152,"title":"Earlier task"}]`
	r := runMultiGeminiScript(t, geminiStartTaskScriptFor(target, "New task", "Check the build", 1795681464152), multiGeminiEnv{
		Accounts:   map[int]multiGeminiAccount{1: {Email: "work@company.com", Name: "Work"}},
		BounceTo:   0,
		Href:       "https://gemini.google.com/u/1/app",
		ClickTakes: true,
		Turns:      []string{"Check the build"},
		RecentID:   "task_previous_1234",
		Record:     "r_old",
		RecordAt:   1795681464152 - 15000,
		Storage:    map[string]string{target.startedKey: stored},
	})
	if r.Value["sent"] != true || r.Value["conversation"] != "" || r.Value["id"] != "" || r.Value["model"] != nil {
		t.Fatalf("address-less /u/ start must be unconfirmed with no identity: %+v", r.Value)
	}
	if r.Storage[target.startedKey] != stored {
		t.Fatalf("scoped started key must not be rewritten with a guessed id: %q", r.Storage[target.startedKey])
	}
	sends := 0
	for _, c := range r.Calls {
		if strings.HasPrefix(c, "sent ") {
			sends++
		}
	}
	if sends != 1 {
		t.Fatalf("the message must be sent exactly once: %v", r.Calls)
	}
}

// A start whose script never reached the browser did not send: its own error, not START_UNCONFIRMED.
func TestGeminiCreateSessionThatDidNotRun(t *testing.T) {
	_, _, err := New(SiteGeminiTasks, nil).CreateSession(context.Background(), EncodeCredential(Credential{MachineID: "mac-1"}), "t", "x")
	if code := provider.CodeOf(err); code == provider.CodeStartUnconfirmed || code != provider.CodeUpstreamError || !didNotRun(err) {
		t.Fatalf("no driver: %v (%s)", err, code)
	}
}

// The list script itself, run on a page keeping started tasks and the computer's conversation: it answers them for
// the Go side to merge.
func TestGeminiListSessionsScriptReadsStartedTasks(t *testing.T) {
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{}), nil }}
	if _, err := New(SiteGeminiTasks, fd).ListSessions(context.Background(), EncodeCredential(Credential{MachineID: "mac-1"})); err != nil {
		t.Fatal(err)
	}
	r := runGeminiScript(t, fd.gotReqs[0].Script, geminiPage{Href: geminiConv, Storage: map[string]string{
		geminiMainKey: "c0ffee", geminiComputerKey: "comp_9876543210ab",
		geminiStartedKey: `[{"id":"task_a","at":12,"title":"巡检"},{"bad":1},"junk",{"id":"task_b"}]`,
	}})
	b, _ := json.Marshal(r.Value)
	var got struct {
		Error    string          `json:"error"`
		Main     string          `json:"main"`
		Computer string          `json:"computer"`
		Started  []geminiStarted `json:"started"`
	}
	if err := json.Unmarshal(b, &got); err != nil || got.Error != "" || got.Main != "c0ffee" || got.Computer != "comp_9876543210ab" ||
		len(got.Started) != 2 || got.Started[0] != (geminiStarted{ID: "task_a", At: 12, Title: "巡检"}) || got.Started[1].ID != "task_b" {
		t.Fatalf("list script = %s (%v)", b, err)
	}
	// Kept as something other than a list, it is no started task at all.
	r = runGeminiScript(t, fd.gotReqs[0].Script, geminiPage{Href: geminiConv, Storage: map[string]string{geminiStartedKey: `{"id":"x"}`}})
	if s, ok := r.Value["started"].([]any); !ok || len(s) != 0 {
		t.Fatalf("list script = %+v", r.Value)
	}
}

// Regression: starting a second and third task while an earlier long-running Gemini Task is still active (STOP button
// mounted) in the primary tab switches directly to /u/<n>/app in the SAME tab (never opening task.newPage() and never
// clicking STOP), keeps Carbon selected without reopening the model menu, preserves all started tasks in scoped
// localStorage, and returns the exact new task IDs (never prevConvID).
func TestGeminiStartTaskConsecutiveStartsWhilePreviousTaskRunning(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "owner@example.com", AuthUser: intPtr(0)})
	target := a.geminiTarget(cred)

	storage := map[string]string{
		target.startedKey: `[{"id":"task_first_00001","at":1796000000000,"title":"First running task"}]`,
	}

	// Start task #2 while task #1 is still running (busy=true) in the primary tab on /u/0/app/task_first_00001.
	// Also simulate task #2 itself staying busy (long-running, answered=false) after being sent.
	r2 := runGeminiModelHarness(t, geminiStartTaskScriptWithModelFor(target, "Second task", "audit memory usage", "Carbon", 1796000060000), geminiModelEnv{
		Slots:          map[int]geminiModelSlot{0: {Email: "owner@example.com", Name: "Owner", SignedIn: true}},
		InitialHref:    "https://gemini.google.com/u/0/app/task_first_00001",
		Turns:          []string{"first task prompt"},
		MainBusy:       true,
		WithNewPage:    true, // even when task.newPage is available, start must stay in the same tab
		MainBusyOnSend: true,
		CurrentModel:   "Carbon",
		Models: []geminiModelTestOpt{
			{ID: "hydrogen", Name: "Hydrogen"},
			{ID: "carbon", Name: "Carbon"},
		},
		NewID:   "task_second_0002",
		Record:  "r_second",
		Storage: storage,
	})
	if r2.Value["sent"] != true || r2.Value["conversation"] != "task_second_0002" || r2.Value["id"] != "r_second" ||
		r2.Value["model"] != "Carbon" || r2.Value["authUser"] != float64(0) || r2.Value["answered"] != false {
		t.Fatalf("second start while first running failed: %+v (calls=%v)", r2.Value, r2.Calls)
	}
	if r2.MainHref != "https://gemini.google.com/u/0/app/task_second_0002" {
		t.Fatalf("primary tab should now be on second task: mainHref=%q calls=%v", r2.MainHref, r2.Calls)
	}
	for _, c := range r2.Calls {
		if c == "task.newPage" || strings.HasPrefix(c, "temp:") {
			t.Fatalf("must not open a new tab when starting consecutive task: %v", r2.Calls)
		}
		if strings.Contains(c, geminiStopSel) || strings.Contains(c, "停止") {
			t.Fatalf("must not click STOP on previous running task: %v", r2.Calls)
		}
		if strings.Contains(c, "bard-mode-menu-button") {
			t.Fatalf("should not reopen model menu when already on Carbon: %v", r2.Calls)
		}
	}

	// Start task #3 consecutively while task #2 is still busy in the primary tab.
	r3 := runGeminiModelHarness(t, geminiStartTaskScriptWithModelFor(target, "Third task", "check benchmarks", "Carbon", 1796000120000), geminiModelEnv{
		Slots:        map[int]geminiModelSlot{0: {Email: "owner@example.com", Name: "Owner", SignedIn: true}},
		InitialHref:  r2.MainHref,
		Turns:        r2.Turns,
		MainBusy:     true,
		WithNewPage:  true,
		CurrentModel: "Carbon",
		Models: []geminiModelTestOpt{
			{ID: "hydrogen", Name: "Hydrogen"},
			{ID: "carbon", Name: "Carbon"},
		},
		NewID:   "task_third_00003",
		Record:  "r_third",
		Storage: r2.Storage,
	})
	if r3.Value["sent"] != true || r3.Value["conversation"] != "task_third_00003" || r3.Value["model"] != "Carbon" {
		t.Fatalf("third consecutive start failed: %+v (calls=%v)", r3.Value, r3.Calls)
	}
	for _, c := range r3.Calls {
		if c == "task.newPage" || strings.HasPrefix(c, "temp:") {
			t.Fatalf("third start must not open a new tab: %v", r3.Calls)
		}
	}
	var started []geminiStarted
	if err := json.Unmarshal([]byte(r3.Storage[target.startedKey]), &started); err != nil || len(started) != 3 ||
		started[0].ID != "task_third_00003" || started[1].ID != "task_second_0002" || started[2].ID != "task_first_00001" {
		t.Fatalf("started tasks storage = %s (%v)", r3.Storage[target.startedKey], err)
	}
}

// Regression: starting a new task must strictly exclude prevConvID (and prior started task IDs) so an earlier task
// with identical prompt text is never misattributed as the new task, and if navigation stays stuck on the old
// conversation route even after retry it fails closed before typing anything.
func TestGeminiStartTaskNeverReturnsPreviousConvIDAndRefusesStuckRoute(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "owner@example.com", AuthUser: intPtr(0)})
	target := a.geminiTarget(cred)

	// 1. New URL never updates (NewID="") and sidebar only lists the previous running task (same prompt within since).
	// Because prevConvID is remembered before leaving, conversation must remain "" (never task_first_00001).
	atMs := int64(1796000060000)
	noReuse := runGeminiModelHarness(t, geminiStartTaskScriptWithModelFor(target, "Dup prompt", "same prompt", "Carbon", atMs), geminiModelEnv{
		Slots:        map[int]geminiModelSlot{0: {Email: "owner@example.com", SignedIn: true}},
		InitialHref:  "https://gemini.google.com/u/0/app/task_first_00001",
		Turns:        []string{"same prompt"},
		MainBusy:     true,
		CurrentModel: "Carbon",
		Models:       []geminiModelTestOpt{{ID: "carbon", Name: "Carbon"}},
		NewID:        "",
		Record:       "r_old_dup",
		RecordAtSec:  atMs / 1000,
		SidebarTasks: []geminiTask{
			{ID: "task_first_00001", Title: "First", At: atMs},
		},
		Storage: map[string]string{
			target.startedKey: `[{"id":"task_first_00001","at":1796000000000,"title":"First"}]`,
		},
	})
	if noReuse.Value["sent"] != true || noReuse.Value["conversation"] != "" {
		t.Fatalf("must never return prevConvID when new URL is missing: val=%+v", noReuse.Value)
	}

	// 2. If page stays permanently stuck on the old conversation route even after retry, fail closed before typing.
	stuck := runGeminiModelHarness(t, geminiStartTaskScriptWithModelFor(target, "Stuck", "do not send here", "Carbon", atMs), geminiModelEnv{
		Slots:            map[int]geminiModelSlot{0: {Email: "owner@example.com", SignedIn: true}},
		InitialHref:      "https://gemini.google.com/u/0/app/old_task_123456",
		Turns:            []string{"old prompt"},
		MainBusy:         true,
		StickyAlwaysGoto: true,
		CurrentModel:     "Carbon",
		Models:           []geminiModelTestOpt{{ID: "carbon", Name: "Carbon"}},
	})
	if stuck.Value["error"] != "not sent" || stuck.Value["cause"] != "stale conversation route" || len(stuck.Turns) != 1 {
		t.Fatalf("expected stale route refusal before typing: val=%+v turns=%v calls=%v", stuck.Value, stuck.Turns, stuck.Calls)
	}
	for _, c := range stuck.Calls {
		if c == "type" || strings.HasPrefix(c, "sent:") {
			t.Fatalf("typed/sent into stuck old conversation: %v", stuck.Calls)
		}
	}
}

// Regression: if a navigation to /app initially leaves the tab on an earlier conversation route, prep re-navigates to
// /app and never mistakes the old conversation id for the new task; if Gemini has not updated location.pathname yet
// after sending and temporarily lists the new task under sidebar plain chats ([1]), found locates it via MaZiqc [1]
// while respecting the start timestamp and skipping main and prevConvID.
func TestGeminiStartTaskStaleRouteRecoveryAndSidebarPlainChatFallback(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "owner@example.com", AuthUser: intPtr(0)})
	target := a.geminiTarget(cred)

	// 1. First goto sticks on the previous task URL with existing turns: prep retries /app and starts a fresh task.
	staleRes := runGeminiModelHarness(t, geminiStartTaskScriptWithModelFor(target, "Fresh task", "run check", "Carbon", 1796000060000), geminiModelEnv{
		Slots:           map[int]geminiModelSlot{0: {Email: "owner@example.com", SignedIn: true}},
		InitialHref:     "https://gemini.google.com/u/0/app/old_task_123456",
		Turns:           []string{"old prompt"},
		MainBusy:        true,
		StickyFirstGoto: true,
		InitialExpanded: true,
		CurrentModel:    "Carbon",
		Models:          []geminiModelTestOpt{{ID: "carbon", Name: "Carbon"}},
		NewID:           "fresh_task_9999",
		Record:          "r_fresh",
	})
	if staleRes.Value["sent"] != true || staleRes.Value["conversation"] != "fresh_task_9999" || staleRes.MenuExpanded {
		t.Fatalf("stale route recovery failed: val=%+v menuExpanded=%v calls=%v", staleRes.Value, staleRes.MenuExpanded, staleRes.Calls)
	}

	// 2. URL does not update after send (NewID="") even though the sidebar temporarily lists the new task under
	// [1] (plain chats). Under the #75/#71 address-only binding (per review on #71: no __allTasks/__tasks([1])
	// same-text/sidebar fallback, which could bind an older identical task), the start stays unconfirmed with an
	// empty conversation rather than guessing the sidebar id; the hub's account sync discovers the task later.
	atMs := int64(1796000060000)
	chatFallback := runGeminiModelHarness(t, geminiStartTaskScriptWithModelFor(target, "Lagged URL task", "deploy check", "Carbon", atMs), geminiModelEnv{
		Slots:        map[int]geminiModelSlot{0: {Email: "owner@example.com", SignedIn: true}},
		InitialHref:  "https://gemini.google.com/u/0/app/old_task_123456",
		Turns:        []string{"old prompt"},
		MainBusy:     true,
		CurrentModel: "Carbon",
		Models:       []geminiModelTestOpt{{ID: "carbon", Name: "Carbon"}},
		NewID:        "",
		Record:       "r_lag1",
		RecordAtSec:  atMs / 1000,
		SidebarChats: []geminiTask{
			{ID: "old_task_123456", Title: "Old task", At: atMs + 2000},
			{ID: "main_chat_000001", Title: "Main", At: atMs + 1000},
			{ID: "new_task_in_chat1", Title: "Lagged URL task", At: atMs + 500},
		},
		Storage: map[string]string{
			geminiMainKey: "main_chat_000001",
		},
	})
	if chatFallback.Value["sent"] != true || chatFallback.Value["conversation"] != "" || chatFallback.Value["id"] != "" {
		t.Fatalf("address-only binding must stay unconfirmed when the URL never resolves despite sidebar [1]: val=%+v calls=%v", chatFallback.Value, chatFallback.Calls)
	}
}

// Review #71 variant: an older same-text computer/task exists but is NOT in this machine's started-key storage
// (started in the Gemini web UI or another machine on the account). The address-only script must not bind it via
// the recent-task list and must leave the stored started key untouched.
func TestGeminiStartTaskScriptDoesNotTakeOlderTaskNotInStartedKey(t *testing.T) {
	const at = 1795681464152
	const previous = "task_previous_1234"
	r := runGeminiScript(t, geminiStartTaskScript("New task", "Check the build", at), geminiPage{
		Href: "https://gemini.google.com/app", ClickTakes: true,
		RecentID: previous, Record: "r_old", RecordAt: at - 15000,
		// No geminiStartedKey storage: the older task was never recorded on this machine.
	})
	if r.Value["sent"] != true || r.Value["conversation"] != "" || r.Value["id"] != "" {
		t.Fatalf("older same-text task outside the started key must not be bound: %+v", r.Value)
	}
	if r.Storage[geminiStartedKey] != "" {
		t.Fatalf("started key must not be rewritten with a guessed id: %q", r.Storage[geminiStartedKey])
	}
	if r.called("sent ") != 1 {
		t.Fatalf("the command must be sent exactly once: %v", r.Calls)
	}
}
