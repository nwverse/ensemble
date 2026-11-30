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

func TestGeminiStartTaskScriptRefusesWhileAnAnswerIsWritten(t *testing.T) {
	r := runGeminiScript(t, geminiStartTaskScript("t", "hello", 1), geminiPage{Href: geminiConv, BusyLooks: 1000})
	if r.Value["error"] != "busy" || r.called("goto") != 0 {
		t.Fatalf("%+v", r)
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
		{map[string]any{"error": "busy"}, provider.CodeUpstreamError},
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
	r := runGeminiScript(t, geminiStartTaskScript("t", "跑 df -h", 1795681464152), geminiPage{
		Href: "https://gemini.google.com/app", ClickTakes: true, Record: "r_old",
	})
	if r.Value["sent"] != true || r.Value["conversation"] != "" || r.Storage[geminiStartedKey] != "" {
		t.Fatalf("%+v", r)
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
