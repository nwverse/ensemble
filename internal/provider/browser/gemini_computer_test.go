package browser

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestGeminiComputerCapabilities(t *testing.T) {
	gemini := New(SiteGeminiTasks, nil)
	if !gemini.SupportsBoxState() || !gemini.SupportsComputer() {
		t.Fatalf("SiteGeminiTasks capabilities: box=%v computer=%v", gemini.SupportsBoxState(), gemini.SupportsComputer())
	}
	for _, site := range []Site{SiteMuse, SiteClaudeDuet, SiteDots} {
		a := New(site, nil)
		if a.SupportsBoxState() || a.SupportsComputer() {
			t.Errorf("%s should not report Gemini computer capabilities", site.Provider)
		}
		if _, err := a.RunComputer(context.Background(), "mac-1", "uname -a"); provider.CodeOf(err) != provider.CodeUnavailable {
			t.Errorf("%s RunComputer error = %v, want %s", site.Provider, err, provider.CodeUnavailable)
		}
	}
}

func TestGeminiBoxStateReadOnly(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})

	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{
			"taskMode":     true,
			"internet":     true,
			"running":      1,
			"waiting":      0,
			"ready":        2,
			"sessionId":    "c_b8f40e9a12c3d456",
			"sessionTitle": "云电脑环境探查",
			"computerBusy": true,
		}), nil
	}}
	a := New(SiteGeminiTasks, fd)
	st, err := a.BoxState(ctx, cred)
	if err != nil {
		t.Fatalf("BoxState error: %v", err)
	}
	if st.State != "running" || st.TaskMode == nil || !*st.TaskMode || st.InternetAccess == nil || !*st.InternetAccess {
		t.Fatalf("BoxState = %+v", st)
	}
	if st.Running != 1 || st.Ready != 2 || st.SettingsURL != "https://gemini.google.com/gemini-spark" ||
		st.SessionID != "b8f40e9a12c3d456" || st.SessionURL != "https://gemini.google.com/app/b8f40e9a12c3d456" ||
		st.SessionTitle != "云电脑环境探查" || !strings.Contains(st.Image, "Debian 12") {
		t.Fatalf("BoxState metadata = %+v", st)
	}
	sc := fd.gotReqs[0].Script
	for _, want := range []string{`"W8adn"`, `"ensemble.gemini.computer"`, openJS("https://gemini.google.com/app", geminiStay)} {
		if !strings.Contains(sc, want) {
			t.Errorf("BoxState script missing %q", want)
		}
	}

	// Internet off & idle tasks -> paused state, InternetAccess=false.
	fdOff := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{
			"taskMode":  true,
			"internet":  false,
			"running":   0,
			"waiting":   0,
			"ready":     1,
			"sessionId": "b8f40e9a12c3d456",
		}), nil
	}}
	stOff, err := New(SiteGeminiTasks, fdOff).BoxState(ctx, cred)
	if err != nil || stOff.State != "paused" || stOff.InternetAccess == nil || *stOff.InternetAccess {
		t.Fatalf("BoxState (internet off) = %+v, %v", stOff, err)
	}

	// Task mode disabled -> stopped.
	fdDisabled := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{
			"taskMode": false,
			"internet": false,
		}), nil
	}}
	stDis, err := New(SiteGeminiTasks, fdDisabled).BoxState(ctx, cred)
	if err != nil || stDis.State != "stopped" || stDis.TaskMode == nil || *stDis.TaskMode {
		t.Fatalf("BoxState (task mode off) = %+v, %v", stDis, err)
	}

	// Auth, human check, rate limit errors are classified accurately.
	for _, tc := range []struct {
		errStr string
		code   string
	}{
		{"auth", provider.CodeAuthFailed},
		{"human check", provider.CodeHumanCheck},
		{"http 429", provider.CodeRateLimited},
	} {
		d := &fakeDriver{answer: func(RunRequest) (RunResult, error) {
			return hubOutput(t, map[string]any{"error": tc.errStr}), nil
		}}
		if _, err := New(SiteGeminiTasks, d).BoxState(ctx, cred); provider.CodeOf(err) != tc.code {
			t.Errorf("BoxState error(%q) = %v, want %s", tc.errStr, err, tc.code)
		}
	}
}

func TestGeminiComputerRunScriptUsesTaskModeAndIsolatesFromMain(t *testing.T) {
	// 1. Fresh computer run: clicks Task mode (data-value="40"), never Chat mode (data-value="0"),
	// and writes new conversation id to ensemble.gemini.computer without touching ensemble.gemini.main.
	r := runGeminiScript(t, geminiComputerRunScript("uname -srm"), geminiPage{
		Href:        "https://gemini.google.com/app",
		Storage:     map[string]string{geminiMainKey: "main_chat_c0ffee"},
		ClickTakes:  true,
		AnswerLooks: 2,
		NewID:       "comp_9876543210ab",
		Record:      "r_comp_1",
		Answer:      "```text\nLinux localhost 6.6.137+ x86_64\n```",
	})
	if r.Value["sent"] != true || r.Value["answered"] != true || r.Value["id"] != "r_comp_1" {
		t.Fatalf("fresh computer run = %+v", r)
	}
	if r.Storage[geminiComputerKey] != "comp_9876543210ab" {
		t.Fatalf("computer key = %q, want comp_9876543210ab", r.Storage[geminiComputerKey])
	}
	if r.Storage[geminiMainKey] != "main_chat_c0ffee" {
		t.Fatalf("main key was disturbed: %q", r.Storage[geminiMainKey])
	}
	if r.called("click loc=css:"+geminiTaskModeSel) != 1 || r.called("click loc=css:"+geminiChatModeSel) != 0 {
		t.Fatalf("mode clicks: task=%d chat=%d", r.called("click loc=css:"+geminiTaskModeSel), r.called("click loc=css:"+geminiChatModeSel))
	}

	// 2. Subsequent computer run: reuses ensemble.gemini.computer without opening a new conversation.
	r2 := runGeminiScript(t, geminiComputerRunScript("df -h"), geminiPage{
		Href: "https://gemini.google.com/app",
		Storage: map[string]string{
			geminiMainKey:     "main_chat_c0ffee",
			geminiComputerKey: "comp_9876543210ab",
		},
		Turns:      []string{"uname -srm"},
		ClickTakes: true,
		Record:     "r_comp_2",
		Answer:     "```text\n/dev/root 49G 8.0G 41G 17% /\n```",
	})
	if r2.Value["sent"] != true || r2.called("goto https://gemini.google.com/app/comp_9876543210ab") != 1 ||
		r2.called("click loc=css:"+geminiTaskModeSel) != 0 {
		t.Fatalf("subsequent computer run = %+v", r2)
	}

	// 3. If task mode cannot be activated on a new conversation, abort before typing or saving COMP_KEY.
	r3 := runGeminiScript(t, geminiComputerRunScript("uname -srm"), geminiPage{
		Href:       "https://gemini.google.com/app",
		Storage:    map[string]string{geminiMainKey: "main_chat_c0ffee"},
		ClickTakes: true,
		NoTaskMode: true,
		NewID:      "plain_chat_id",
	})
	if r3.Value["error"] != "no task" || r3.called("type") != 0 || r3.Storage[geminiComputerKey] != "" {
		t.Fatalf("missing task mode should abort before typing: %+v", r3)
	}
}

// The computer start script must bind a fresh run only to the conversation the current address names. Unlike the
// task starter (fixed in #71), the WebShell starter still scanned __allTasks(5) for an older task carrying the same
// command text when the address id was missing after the answer; that could bind the new command to an old computer
// task and even overwrite ensemble.gemini.computer with the old id. The fallback loop is gone.
func TestGeminiComputerRunScriptHasNoRecentTaskSameTextFallback(t *testing.T) {
	script := geminiComputerRunScript("echo webshell-identity-check")
	if strings.Contains(script, "for (const c of await __allTasks(5))") {
		t.Fatal("computer start script still falls back to a recent same-text task scan")
	}
}

// A brand-new computer conversation whose address never shows the new id (the id wait timed out and the post-answer
// address read is still /app) while __allTasks lists an older computer task with the same command text and a turn:
// the run must come back unbound (empty conversation/turn) and must not overwrite COMP_KEY with the old task.
func TestGeminiComputerRunScriptDoesNotBindAnOlderSameTextTask(t *testing.T) {
	const oldComputer = "comp_old_same_text_01"
	r := runGeminiScript(t, geminiComputerRunScript("echo webshell-identity-check"), geminiPage{
		Href:        "https://gemini.google.com/app",
		Storage:     map[string]string{geminiMainKey: "main_chat_c0ffee"},
		ClickTakes:  true,
		AnswerLooks: 2,
		RecentID:    oldComputer,
		Record:      "r_old_comp_turn",
		RecordAt:    1795681449152,
		Answer:      "```text\nold computer output\n```",
	})
	if r.Value["sent"] != true {
		t.Fatalf("the command should have been sent and its own turn seen: %+v", r.Value)
	}
	if r.Value["conversation"] != "" || r.Value["id"] != "" {
		t.Fatalf("unresolved new computer address was bound to an older same-text task: conversation=%v id=%v (full=%+v)",
			r.Value["conversation"], r.Value["id"], r.Value)
	}
	if got := r.Storage[geminiComputerKey]; got != "" {
		t.Fatalf("%s overwritten with %q, want it untouched", geminiComputerKey, got)
	}
	if r.Storage[geminiMainKey] != "main_chat_c0ffee" {
		t.Fatalf("main key was disturbed: %q", r.Storage[geminiMainKey])
	}
	if r.called("sent ") != 1 {
		t.Fatalf("the command must be sent exactly once: %v", r.Calls)
	}
}

// The new computer conversation's address can appear late (after the first id wait exhausted): the post-answer
// address re-check finds it and binds the turn to that address even though an older same-text computer task is
// present in __allTasks.
func TestGeminiComputerRunScriptWaitsForLateComputerAddress(t *testing.T) {
	const computer = "comp_delayed_1234"
	r := runGeminiScript(t, geminiComputerRunScript("df -h"), geminiPage{
		Href:            "https://gemini.google.com/app",
		ClickTakes:      true,
		AnswerLooks:     2,
		NewID:           computer,
		NewIDAfterLooks: 13,
		RecentID:        "comp_old_same_text_01",
		Record:          "r_new_comp_turn",
		RecordAt:        1795681464152,
		Answer:          "```text\n/dev/root 49G 8.0G 41G 17% /\n```",
	})
	if r.Value["sent"] != true || r.Value["conversation"] != computer || r.Value["id"] != "r_new_comp_turn" {
		t.Fatalf("late address binding = %+v", r.Value)
	}
	if r.Storage[geminiComputerKey] != computer {
		t.Fatalf("%s = %q, want %s", geminiComputerKey, r.Storage[geminiComputerKey], computer)
	}
	if r.called("sent ") != 1 {
		t.Fatalf("the command must be sent exactly once: %v", r.Calls)
	}
}

// A fresh computer run whose address id only appears after the script gives up leaves COMP_KEY empty and records
// a pending marker. The next run, started while the tab is still on that first conversation and showing its turn,
// adopts the pending address instead of opening a second computer conversation (ryanlee2014 review on #75).
func TestGeminiComputerRunScriptAdoptsPendingConversationAfterLateAddress(t *testing.T) {
	const first = "comp_first_run_1234"
	const second = "comp_second_run_5678"
	pendingKey := geminiComputerKey + ".pending"

	// Run 1: the new address is delayed beyond the script's look budget, so the run ends unbound but the command
	// was sent and the page later lands on /app/<first>.
	run1 := runGeminiScript(t, geminiComputerRunScript("cd /work && make build"), geminiPage{
		Href:            "https://gemini.google.com/app",
		ClickTakes:      true,
		AnswerLooks:     2,
		NewID:           first,
		NewIDAfterLooks: 1000,
	})
	if run1.Value["sent"] != true {
		t.Fatalf("run1 should send: %+v", run1.Value)
	}
	if run1.Value["conversation"] != "" || run1.Storage[geminiComputerKey] != "" {
		t.Fatalf("run1 should leave the key unbound: conv=%v storage=%+v", run1.Value["conversation"], run1.Storage)
	}
	marker, ok := run1.Storage[pendingKey]
	if !ok || !strings.Contains(marker, "cd /work && make build") {
		t.Fatalf("pending marker not recorded: %q (storage=%+v)", marker, run1.Storage)
	}

	// Run 2 starts on the first run's conversation with its turn visible, carrying run 1's storage.
	run2 := runGeminiScript(t, geminiComputerRunScript("ls /work/out"), geminiPage{
		Href:        "https://gemini.google.com/app/" + first,
		Storage:     run1.Storage,
		Turns:       []string{"cd /work && make build"},
		ClickTakes:  true,
		AnswerLooks: 2,
		NewID:       second,
	})
	if run2.Value["conversation"] != first {
		t.Fatalf("run2 conversation = %v, want adopted %s (value=%+v calls=%v)",
			run2.Value["conversation"], first, run2.Value, run2.Calls)
	}
	if run2.Storage[geminiComputerKey] != first {
		t.Fatalf("COMP_KEY = %q, want %s", run2.Storage[geminiComputerKey], first)
	}
	if _, stillPending := run2.Storage[pendingKey]; stillPending {
		t.Fatalf("pending marker should be consumed after adoption: %+v", run2.Storage)
	}
	for _, c := range run2.Calls {
		if strings.HasPrefix(c, "goto ") && strings.Contains(c, "/app") && !strings.Contains(c, first) {
			t.Fatalf("run2 navigated to a fresh app instead of adopting the pending conversation: %v", run2.Calls)
		}
	}
}

// When the pending marker's command does not match the first turn on the current address, the marker is not
// adopted: the run follows the normal fresh-conversation path and binds its own new id.
func TestGeminiComputerRunScriptIgnoresStalePendingMarker(t *testing.T) {
	const first = "comp_first_run_1234"
	const second = "comp_second_run_5678"
	storage := map[string]string{
		geminiComputerKey + ".pending": `{"at":1795681464152,"text":"cd /work && make build"}`,
	}
	r := runGeminiScript(t, geminiComputerRunScript("ls /work/out"), geminiPage{
		Href:        "https://gemini.google.com/app/" + first,
		Storage:     storage,
		Turns:       []string{"a completely different earlier command"},
		ClickTakes:  true,
		AnswerLooks: 2,
		NewID:       second,
	})
	// No adoption: the mismatched marker is ignored and the fresh run resolves its own new address.
	if r.Storage[geminiComputerKey] == first {
		t.Fatalf("stale marker was adopted: COMP_KEY=%q", r.Storage[geminiComputerKey])
	}
	if r.Value["conversation"] != second {
		t.Fatalf("conversation = %v, want fresh %s (value=%+v)", r.Value["conversation"], second, r.Value)
	}
}

// When the script saw the command's own turn but could not name the new conversation from the address (the fixed
// script returns empty conversation/turn instead of a same-text older task), RunComputer maps the run to
// Unconfirmed with START_UNCONFIRMED and no session/turn id, so the extension tells the owner to check the session
// rather than reporting a bound result.
func TestGeminiRunComputerUnconfirmedWhenAddressUnresolved(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{
			"sent":         true,
			"clicked":      true,
			"answered":     true,
			"id":           "",
			"conversation": "",
			"answer":       "old computer output",
		}), nil
	}}
	res, err := New(SiteGeminiTasks, fd).RunComputer(ctx, cred, "echo webshell-identity-check")
	if err != nil {
		t.Fatalf("RunComputer should report the unconfirmed outcome, not an error: %v", err)
	}
	if res.Status != provider.Unconfirmed || res.SessionID != "" || res.SessionURL != "" || res.TurnID != "" {
		t.Fatalf("unresolved address result = %+v, want Unconfirmed with no session/turn", res)
	}
	if res.Error != provider.CodeStartUnconfirmed {
		t.Fatalf("res.Error = %q, want %s", res.Error, provider.CodeStartUnconfirmed)
	}
}

func TestGeminiRunComputerAndExtractOutput(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})

	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{
			"sent":         true,
			"clicked":      true,
			"answered":     true,
			"id":           "r_12",
			"conversation": "comp_9876543210ab",
			"answer":       "已为你执行命令：\n```sh\nuname -srm\n```\n输出如下：\n```text\nLinux localhost 6.6.137+ x86_64\n```",
		}), nil
	}}
	res, err := New(SiteGeminiTasks, fd).RunComputer(ctx, cred, "uname -srm")
	if err != nil {
		t.Fatalf("RunComputer: %v", err)
	}
	if res.Status != provider.Sent || !res.Answered || res.SessionID != "comp_9876543210ab" ||
		res.SessionURL != "https://gemini.google.com/app/comp_9876543210ab" || res.TurnID != "r_12:u" ||
		res.Output != "Linux localhost 6.6.137+ x86_64" || res.ExitCode != 0 {
		t.Fatalf("RunComputer result = %+v", res)
	}
	if code := parseGeminiComputerExitCode("```text\ncmd not found\nExit code: 127\n```"); code != 127 {
		t.Fatalf("parseGeminiComputerExitCode = %d, want 127", code)
	}

	for _, tc := range []struct {
		value  any
		status provider.SendStatus
		code   string
	}{
		{map[string]any{"sent": false, "clicked": true}, provider.Unconfirmed, ""},
		{map[string]any{"error": "auth"}, "", provider.CodeAuthFailed},
		{map[string]any{"error": "human check"}, "", provider.CodeHumanCheck},
		{map[string]any{"error": "http 429"}, "", provider.CodeRateLimited},
		{map[string]any{"error": "busy"}, "", provider.CodeUpstreamError},
		{map[string]any{"error": "not sent"}, "", provider.CodeUpstreamError},
	} {
		d := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.value), nil }}
		got, err := New(SiteGeminiTasks, d).RunComputer(ctx, cred, "ls -la")
		if tc.code != "" {
			if provider.CodeOf(err) != tc.code {
				t.Errorf("%v: err=%v, want %s", tc.value, err, tc.code)
			}
			continue
		}
		if err != nil || got.Status != tc.status {
			t.Errorf("%v: got=%+v, err=%v", tc.value, got, err)
		}
	}

	timeoutDriver := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return RunResult{Error: "timeout"}, nil }}
	got, err := New(SiteGeminiTasks, timeoutDriver).RunComputer(ctx, cred, "ls -la")
	if err != nil || got.Status != provider.Unconfirmed {
		t.Fatalf("timeout RunComputer = %+v, %v", got, err)
	}
}
