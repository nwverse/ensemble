package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// One login's background conversation reads, whichever entry asks, share a budget of chatgptReadBurst reads refilled
// one every chatgptReadEvery: past it a session's read is deferred without a request (a read's limit, no HTTP status,
// cause "paced"), so two entries syncing many old conversations no longer read them back to back into ChatGPT's 429.
func TestChatGPTBackgroundReadsArePacedAcrossEntries(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, "__cgptThread(j).slice") {
			return hubOutput(t, map[string]any{"origin": "", "messages": []any{}}), nil
		}
		return hubOutput(t, map[string]any{"items": []any{}}), nil
	}}
	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	ads := NewChatGPTGroup(fd)
	ads[0].SetClock(func() time.Time { return now })
	work, chat := ads[1], ads[2]
	reads := func() int {
		n := 0
		for _, r := range fd.gotReqs {
			if strings.Contains(r.Script, "__cgptThread(j).slice") {
				n++
			}
		}
		return n
	}
	for i := range chatgptReadBurst {
		a := chat
		if i%2 == 1 {
			a = work
		}
		// The work entry refuses a chat conversation as not its own (NOT_FOUND), after reading it: a read all the same.
		if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "c-chat-1"}, provider.ListOptions{}); err != nil && provider.CodeOf(err) != provider.CodeNotFound {
			t.Fatalf("read %d: %v", i, err)
		}
	}
	if reads() != chatgptReadBurst {
		t.Fatalf("%d reads made, want %d", reads(), chatgptReadBurst)
	}
	var pe *provider.Error
	if _, err := work.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "c-work-1"}, provider.ListOptions{}); !errors.As(err, &pe) || !pe.ReadLimit || pe.HTTPStatus != 0 || pe.Cause != "paced" {
		t.Fatalf("read past the budget: %#v", err)
	}
	if reads() != chatgptReadBurst {
		t.Fatal("a paced read went out")
	}
	// The budget refills one read every chatgptReadEvery.
	now = now.Add(chatgptReadEvery)
	if _, err := chat.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "c-chat-1"}, provider.ListOptions{}); err != nil {
		t.Fatalf("read after a refill: %v", err)
	}
	if _, err := chat.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "c-chat-1"}, provider.ListOptions{}); !errors.As(err, &pe) || pe.Cause != "paced" {
		t.Fatalf("second read after one refill: %#v", err)
	}
	// A list's sidebar lookups take from the same budget, only what leaves chatgptLookupReserve reads to the sessions,
	// and give back what they did not read.
	now = now.Add(time.Hour)
	if _, err := chat.ListSessions(ctx, cred); err != nil {
		t.Fatal(err)
	}
	last := fd.gotReqs[len(fd.gotReqs)-1].Script
	if want := fmt.Sprintf(`"lookups":%d`, min(chatgptLookups, chatgptReadBurst-chatgptLookupReserve)); !strings.Contains(last, want) {
		t.Fatalf("lookups from a full budget: want %s", want)
	}
	for range chatgptReadBurst {
		if _, err := chat.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "c-chat-1"}, provider.ListOptions{}); err != nil {
			t.Fatalf("unused lookups not given back: %v", err)
		}
	}
}

// Each throttle in a row doubles the login's read cooldown (2, 4, 8 … at most 30 minutes); a read that goes through
// starts it afresh.
func TestChatGPTReadCooldownGrowsWithThrottlesInARow(t *testing.T) {
	g := newChatGPTListGate()
	t0 := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	at := t0
	for i, want := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		g.throttled("k", at)
		if !g.cooling("k", at.Add(want-time.Second)) || g.cooling("k", at.Add(want+time.Second)) {
			t.Fatalf("throttle %d: cooldown is not %v", i+1, want)
		}
		if g.take("k", at, 1) != 0 {
			t.Fatalf("throttle %d left read budget", i+1)
		}
		at = at.Add(want + time.Second)
	}
	g.eased("k")
	g.throttled("k", at)
	if g.cooling("k", at.Add(chatgptReadCooldown+time.Second)) {
		t.Fatal("a read that went through did not reset the cooldown")
	}
}

// A start's model is resolved from the entry's last model list before the page is opened (no throttled model list
// read at start), by any name or slug it is listed by; Deep Research, listed or not, is chat mode's composer tool,
// never a picker model.
func TestChatGPTResolvesTheModelAskedFor(t *testing.T) {
	chat := []provider.ModelOption{
		{ID: "gpt-6-2-instant", Name: "6.2 Instant"},
		{ID: "gpt-6-pro", Name: "6 Pro"},
		{ID: "gpt-6-pro", Name: "GPT-6 Pro"},
		{ID: "research", Name: "Deep Research"},
		{ID: "gpt-x", Name: "Twin"},
		{ID: "gpt-y", Name: "Twin"},
	}
	work := []provider.ModelOption{{ID: "gpt-6.2-sol-wm", Name: "GPT-6.2 Sol"}}
	for _, tc := range []struct {
		work  bool
		model string
		list  []provider.ModelOption
		want  chatgptPick
	}{
		{false, "6 Pro", chat, chatgptPick{Model: "6 Pro", Slug: "gpt-6-pro", Names: []string{"6 Pro", "GPT-6 Pro"}}},
		{false, "gpt-6-pro", chat, chatgptPick{Model: "gpt-6-pro", Slug: "gpt-6-pro", Names: []string{"gpt-6-pro", "6 Pro", "GPT-6 Pro"}}},
		{false, "Deep Research", chat, chatgptPick{Model: "Deep Research", Tool: chatgptToolResearch}},
		{false, "deep-research", nil, chatgptPick{Model: "deep-research", Tool: chatgptToolResearch}},
		{false, "深度研究", nil, chatgptPick{Model: "深度研究", Tool: chatgptToolResearch}},
		{false, "Twin", chat, chatgptPick{Model: "Twin"}},
		{false, "7 Ultra", chat, chatgptPick{Model: "7 Ultra"}},
		{false, "6 Pro", nil, chatgptPick{Model: "6 Pro"}},
		{true, "GPT-6.2 Sol", work, chatgptPick{Model: "GPT-6.2 Sol", Slug: "gpt-6.2-sol-wm", Names: []string{"GPT-6.2 Sol"}}},
		{true, "Deep Research", work, chatgptPick{Model: "Deep Research"}},
		{false, "", chat, chatgptPick{}},
	} {
		got := chatgptResolve(tc.work, tc.model, tc.list)
		if got.Model != tc.want.Model || got.Slug != tc.want.Slug || got.Tool != tc.want.Tool || !slices.Equal(got.Names, tc.want.Names) {
			t.Errorf("%v %q = %+v, want %+v", tc.work, tc.model, got, tc.want)
		}
	}
}

// startArgs is the ARGS0 a send script was run with.
func startArgs(t *testing.T, script string) map[string]any {
	t.Helper()
	line := script[strings.Index(script, "const ARGS0 = ")+len("const ARGS0 = "):]
	var args map[string]any
	if err := json.Unmarshal([]byte(line[:strings.Index(line, ";\n")]), &args); err != nil {
		t.Fatalf("args: %v", err)
	}
	return args
}

// After the entry read its models, a start hands the page the resolved slug and names (6 Pro) or the composer tool
// (Deep Research), whose pill the page then checks instead of the model picker.
func TestChatGPTStartUsesTheModelListAndDeepResearchTool(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, "const ARGS0 = ") {
			return hubOutput(t, map[string]any{"sent": true, "conversation": "6b13aaaa-0000-83e8-0000-000000000001", "id": "u1", "origin": "", "originKnown": true, "model": "x"}), nil
		}
		return hubOutput(t, map[string]any{"models": []map[string]any{{"id": "gpt-6-pro", "name": "6 Pro"}, {"id": "research", "name": "Deep Research"}}}), nil
	}}
	chat := NewChatGPTGroup(fd)[2]
	cat, err := chat.ListModels(ctx, cred)
	if err != nil || len(cat.Models) != 2 {
		t.Fatalf("models %+v, %v", cat, err)
	}
	if _, _, err := chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6 Pro"}); err != nil {
		t.Fatal(err)
	}
	args := startArgs(t, fd.gotReqs[len(fd.gotReqs)-1].Script)
	if args["slug"] != "gpt-6-pro" || args["tool"] != "" || args["model"] != "6 Pro" {
		t.Fatalf("6 Pro args %v", args)
	}
	if _, _, err := chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "Deep Research"}); err != nil {
		t.Fatal(err)
	}
	args = startArgs(t, fd.gotReqs[len(fd.gotReqs)-1].Script)
	spec, _ := args["toolSpec"].(map[string]any)
	if args["tool"] != chatgptToolResearch || args["slug"] != "" || !strings.Contains(fmt.Sprint(spec["re"]), "深度研究") || spec["id"] != "deep_research" {
		t.Fatalf("Deep Research args %v", args)
	}
}

// A start refused by the page says why, for the logs: a throttled model list is a read's rate limit (never an upstream
// error, never the account's quota) and cools the login's background reads; a mode switch that did not take is
// TASK_MODE_UNAVAILABLE with its cause.
func TestChatGPTStartRefusalsCarryTheirCause(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	for _, tc := range []struct {
		work   bool
		answer map[string]any
		code   string
		status int
		read   bool
		cause  string
	}{
		{false, map[string]any{"error": "http 429", "cause": "models: http 429"}, provider.CodeRateLimited, 429, true, "models: http 429"},
		{true, map[string]any{"error": "mode", "cause": "no switch"}, provider.CodeTaskMode, 0, false, "no switch"},
		{true, map[string]any{"error": "mode", "cause": "did not take"}, provider.CodeTaskMode, 0, false, "did not take"},
		{false, map[string]any{"error": "model unavailable", "cause": "tool not offered"}, provider.CodeModelUnavailable, 0, false, "tool not offered"},
		{false, map[string]any{"error": "not sent", "cause": "no composer"}, provider.CodeUpstreamError, 0, false, "no composer"},
	} {
		fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.answer), nil }}
		ads := NewChatGPTGroup(fd)
		a := ads[2]
		if tc.work {
			a = ads[1]
		}
		_, _, err := a.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6 Pro"})
		var pe *provider.Error
		if !errors.As(err, &pe) || pe.Code != tc.code || pe.HTTPStatus != tc.status || pe.ReadLimit != tc.read || provider.CauseOf(err) != tc.cause {
			t.Errorf("%v: %#v", tc.answer, err)
			continue
		}
		cooling := ads[0].lists.cooling(chatgptCredKey(cred), time.Now())
		if cooling != (tc.code == provider.CodeRateLimited) {
			t.Errorf("%v: cooling %v", tc.answer, cooling)
		}
	}
}
