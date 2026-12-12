package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

const (
	codexTestThread = "0b9f1e2a-1c2d-4e5f-8a9b-0c1d2e3f4a5b"
	codexTestNew    = "11111111-2222-4333-8444-555555555555"
)

func codexTestCred() string { return EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"}) }

// codexMarkers are the markers each Codex script carries, one per script.
var codexMarkers = []string{"codex:verify", "codex:list", "codex:messages", "codex:models", "codex:send", "codex:action-read", "codex:action-resolve"}

// codexDriver answers each Codex script by its marker with answers[marker]: a value (the script's answer) or an error
// (the driver's); a script without an answer fails the run.
func codexDriver(t *testing.T, answers map[string]any) *fakeDriver {
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		for _, m := range codexMarkers {
			if !strings.Contains(req.Script, "/* "+m+" */") {
				continue
			}
			v, ok := answers[m]
			if !ok {
				return RunResult{}, errors.New("unexpected script " + m)
			}
			if err, isErr := v.(error); isErr {
				return RunResult{}, err
			}
			return hubOutput(t, v), nil
		}
		return RunResult{}, errors.New("unexpected script")
	}}
}

func codexScriptsWith(fd *fakeDriver, marker string) []string {
	var out []string
	for _, r := range fd.gotReqs {
		if strings.Contains(r.Script, "/* "+marker+" */") {
			out = append(out, r.Script)
		}
	}
	return out
}

func TestCodexSiteAndCapabilities(t *testing.T) {
	a := New(SiteChatGPTCodex, &fakeDriver{name: "ego"})
	if a.Name() != "chatgpt_codex" || SiteChatGPTCodex.Slot != "pac-dots" || SiteChatGPTCodex.SendTimeout != codexSendTimeout {
		t.Fatalf("site = %+v", SiteChatGPTCodex)
	}
	if !a.SupportsStart() || !a.SupportsModels() || !a.SupportsPendingActions() || !provider.SupportsPendingActions(a) {
		t.Fatal("Codex starts tasks, lists models and reads approval cards")
	}
	if a.ReportsUnread() || a.SupportsUnreadClear() || a.ReadingClearsUnread() || provider.ReportsUnread(a) || provider.CanClearUnread(a) {
		t.Fatal("Codex keeps no unread state")
	}
	if a.StartsWithRepo() || provider.SupportsStartRepo(a) {
		t.Fatal("Codex starts in its default environment, never in a repository asked for")
	}
	if _, ok := SiteChatGPTCodex.impl.(siteQuotaReader); !ok {
		t.Fatal("Codex reads ChatGPT's quota")
	}
	if _, ok := SiteChatGPTCodex.impl.(siteMCPReader); ok {
		t.Fatal("Codex reads no MCP connectors")
	}
	in := false
	for _, s := range ChatGPTSites {
		in = in || s.Provider == SiteChatGPTCodex.Provider
	}
	if !in {
		t.Fatal("Codex is not in the ChatGPT group")
	}
}

// Codex's account id is Dots' and the ChatGPT entries' with its own provider: one login, told apart by provider.
func TestCodexVerify(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		answer map[string]any
		id     string
		alias  string
		code   string
	}{
		{"workspace", map[string]any{"userId": "user-X", "accountId": "acc-1", "name": "Ada", "email": "ada@example.com"}, "chatgpt_codex:user-X:acc-1", "Ada", ""},
		{"personal", map[string]any{"userId": "user-X", "accountId": "", "name": "", "email": "ada@example.com"}, "chatgpt_codex:user-X", "ada@example.com", ""},
		{"signed out", map[string]any{"error": "auth"}, "", "", provider.CodeAuthFailed},
		{"no user", map[string]any{}, "", "", provider.CodeAuthFailed},
		{"no codex", map[string]any{"error": "http 502"}, "", "", provider.CodeUpstreamError},
		{"human check", map[string]any{"error": "human check"}, "", "", provider.CodeHumanCheck},
	} {
		fd := codexDriver(t, map[string]any{"codex:verify": tc.answer})
		acct, err := New(SiteChatGPTCodex, fd).Verify(ctx, codexTestCred())
		if codeOf(err) != tc.code || acct.ExternalAccountID != tc.id || acct.Alias != tc.alias {
			t.Errorf("%s: %+v, %v", tc.name, acct, err)
		}
		if len(fd.gotReqs) != 1 || fd.gotReqs[0].Slot != "pac-dots" {
			t.Errorf("%s: reqs %+v", tc.name, fd.gotReqs)
		}
	}
	// The same id shape as the ChatGPT entries of that login.
	if chatgptExternalID(SiteChatGPTCodex.Provider, "user-X", "acc-1") != "chatgpt_codex:user-X:acc-1" {
		t.Fatal("id format")
	}
}

func TestCodexListSessions(t *testing.T) {
	ctx := context.Background()
	threads := []map[string]any{
		{"id": codexTestThread, "name": "修复登录", "preview": "fix login", "status": "active", "originator": "codex_cloud", "model": "gpt-6.2-sol", "updatedAt": 1765500000},
		{"id": codexTestNew, "name": "", "preview": "  " + strings.Repeat("长", 90) + "\nsecond line", "status": "idle", "originator": "codex_work_cca", "updatedAt": 0},
		{"id": "22222222-2222-4333-8444-555555555555", "name": "", "preview": "", "status": "", "originator": "codex_cloud", "updatedAt": 1765500000123.0},
		{"id": "33333333-2222-4333-8444-555555555555", "name": "local cli", "originator": "codex_cli_rs", "updatedAt": 1765500000},
		{"id": "local-abc", "name": "placeholder", "originator": "codex_cloud"},
		{"id": codexTestThread, "name": "dup", "originator": "codex_cloud"},
	}
	fd := codexDriver(t, map[string]any{"codex:list": map[string]any{"threads": threads}})
	ss, err := New(SiteChatGPTCodex, fd).ListSessions(ctx, codexTestCred())
	if err != nil || len(ss) != 3 {
		t.Fatalf("sessions = %+v, %v", ss, err)
	}
	s := ss[0]
	if s.ExternalID != codexTestThread || s.Title != "修复登录" || s.Kind != protocol.KindTask || !s.CanSend || s.LastActivityMs != 1765500000000 ||
		s.Ref["url"] != "https://chatgpt.com/local/"+codexTestThread || s.Ref["status"] != "active" || s.Ref["model"] != "gpt-6.2-sol" {
		t.Fatalf("session = %+v", s)
	}
	if ss[1].Title != strings.Repeat("长", codexTitleRunes)+"…" || ss[1].LastActivityMs != 0 || ss[1].Kind != protocol.KindTask {
		t.Fatalf("untitled = %+v", ss[1])
	}
	if ss[2].Title != "Codex" || ss[2].LastActivityMs != 1765500000123 {
		t.Fatalf("blank = %+v", ss[2])
	}
	for _, s := range ss {
		if s.UnreadKnown || s.Unread != 0 {
			t.Fatalf("%s reports unread", s.ExternalID)
		}
	}
	// One read, through the Codex connection, from whatever chatgpt.com page the tab shows (no reload of another
	// entry's page), asking for the cloud tasks only.
	if len(fd.gotReqs) != 1 || !strings.Contains(fd.gotReqs[0].Script, `const __stay = new RegExp("^https://chatgpt\\.com/")`) ||
		!strings.Contains(fd.gotReqs[0].Script, `originators: __cxOriginators`) || !strings.Contains(fd.gotReqs[0].Script, `["codex_cloud", "codex_work_cca"]`) {
		t.Fatal("the list script is not the Codex read")
	}

	// At most codexSessionsMax.
	var many []map[string]any
	for i := 0; i < 60; i++ {
		many = append(many, map[string]any{"id": fmt.Sprintf("%08x-2222-4333-8444-555555555555", i), "originator": "codex_cloud"})
	}
	fd = codexDriver(t, map[string]any{"codex:list": map[string]any{"threads": many}})
	if ss, err := New(SiteChatGPTCodex, fd).ListSessions(ctx, codexTestCred()); err != nil || len(ss) != codexSessionsMax {
		t.Fatalf("capped = %d, %v", len(ss), err)
	}

	for _, tc := range []struct{ answer, code string }{{"auth", provider.CodeAuthFailed}, {"http 429", provider.CodeRateLimited}, {"codex timeout", provider.CodeUpstreamError}} {
		fd := codexDriver(t, map[string]any{"codex:list": map[string]any{"error": tc.answer}})
		_, err := New(SiteChatGPTCodex, fd).ListSessions(ctx, codexTestCred())
		if codeOf(err) != tc.code {
			t.Errorf("%s: %v", tc.answer, err)
		}
		var pe *provider.Error
		if tc.answer == "http 429" && (!errors.As(err, &pe) || !pe.ReadLimit) {
			t.Errorf("a throttled list is a read's limit: %v", err)
		}
	}
}

// The Codex entry and the ChatGPT entries of one login never list one session twice, and none reads another's.
func TestCodexAndChatGPTEntriesDoNotOverlap(t *testing.T) {
	ctx := context.Background()
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		switch {
		case strings.Contains(req.Script, "/* codex:list */"):
			return hubOutput(t, map[string]any{"threads": []map[string]any{{"id": codexTestThread, "originator": "codex_cloud"}}}), nil
		case strings.Contains(req.Script, "/* codex:messages */"):
			// A ChatGPT conversation's id is no Codex thread.
			return hubOutput(t, map[string]any{"error": "no thread"}), nil
		case strings.Contains(req.Script, "/backend-api/conversations?"):
			return hubOutput(t, map[string]any{"items": chatgptConversations}), nil
		}
		return RunResult{}, errors.New("unexpected script")
	}}
	ads := NewChatGPTGroup(fd)
	var codex *Adapter
	ids := map[string]string{}
	for _, a := range ads {
		if a.Name() == SiteChatGPTCodex.Provider {
			codex = a
		}
		if a.Name() == SiteDots.Provider {
			continue
		}
		ss, err := a.ListSessions(ctx, codexTestCred())
		if err != nil {
			t.Fatalf("%s: %v", a.Name(), err)
		}
		for _, s := range ss {
			if other, dup := ids[s.ExternalID]; dup {
				t.Fatalf("%s is listed by %s and %s", s.ExternalID, other, a.Name())
			}
			ids[s.ExternalID] = a.Name()
		}
	}
	if codex == nil || ids[codexTestThread] != SiteChatGPTCodex.Provider {
		t.Fatalf("codex entry = %v, ids = %v", codex, ids)
	}
	// A ChatGPT conversation read as a Codex task: not this entry's.
	for _, id := range []string{"c-chat-1", "main", "", "6b12ef21-0000-4000-8000-000000000000"} {
		if _, err := codex.ListMessages(ctx, codexTestCred(), provider.SessionRef{ExternalID: id}, provider.ListOptions{}); codeOf(err) != provider.CodeNotFound {
			t.Errorf("%q: %v", id, err)
		}
	}
}

func TestCodexListMessages(t *testing.T) {
	ctx := context.Background()
	answer := map[string]any{"originator": "codex_cloud", "messages": []map[string]any{
		{"id": "u1", "role": "user", "text": "修一下登录", "created_at": "2026-12-12T01:00:00Z"},
		{"id": "a1", "role": "assistant", "text": "已修好", "created_at": "2026-12-12T01:05:00.5Z"},
		{"id": "a2", "role": "assistant", "text": "   "},
	}}
	fd := codexDriver(t, map[string]any{"codex:messages": answer})
	a := New(SiteChatGPTCodex, fd)
	page, err := a.ListMessages(ctx, codexTestCred(), provider.SessionRef{ExternalID: codexTestThread}, provider.ListOptions{Limit: 5})
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	u, m := page.Messages[0], page.Messages[1]
	if u.ExternalID != "u1" || u.Role != protocol.RoleUser || u.Blocks[0].Text != "修一下登录" || u.CreateTimeMs != 1797037200000 {
		t.Fatalf("user = %+v", u)
	}
	if m.ExternalID != "a1" || m.Role != protocol.RoleAssistant || m.CreateTimeMs != 1797037500500 {
		t.Fatalf("assistant = %+v", m)
	}
	s := fd.gotReqs[0].Script
	if !strings.Contains(s, `"limit":5}`) || !strings.Contains(s, `"id":"`+codexTestThread+`"`) || !strings.Contains(s, "__fit(all, 40000)") {
		t.Fatal("the read does not carry its limit, its thread or its budget")
	}
	if _, err := a.ListMessages(ctx, codexTestCred(), provider.SessionRef{ExternalID: codexTestThread}, provider.ListOptions{Limit: 500}); err != nil ||
		!strings.Contains(fd.gotReqs[1].Script, `"limit":50}`) {
		t.Fatalf("limit not clamped: %v", err)
	}

	for _, tc := range []struct {
		name   string
		answer map[string]any
		code   string
	}{
		{"gone", map[string]any{"error": "no thread"}, provider.CodeNotFound},
		{"another originator", map[string]any{"originator": "codex_cli_rs", "messages": []any{}}, provider.CodeNotFound},
		{"no originator", map[string]any{"messages": []any{}}, provider.CodeNotFound},
		{"signed out", map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{"throttled", map[string]any{"error": "http 429"}, provider.CodeRateLimited},
		{"socket", map[string]any{"error": "http 502"}, provider.CodeUpstreamError},
	} {
		fd := codexDriver(t, map[string]any{"codex:messages": tc.answer})
		_, err := New(SiteChatGPTCodex, fd).ListMessages(ctx, codexTestCred(), provider.SessionRef{ExternalID: codexTestThread}, provider.ListOptions{})
		if codeOf(err) != tc.code {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	// A bad id runs nothing.
	fd = codexDriver(t, nil)
	if _, err := New(SiteChatGPTCodex, fd).ListMessages(ctx, codexTestCred(), provider.SessionRef{ExternalID: "local-1"}, provider.ListOptions{}); codeOf(err) != provider.CodeNotFound || len(fd.gotReqs) != 0 {
		t.Fatalf("bad id: %v, %d runs", err, len(fd.gotReqs))
	}
}

var codexTestModels = map[string]any{"models": []map[string]any{
	{"id": "gpt-6.2-sol", "name": "GPT-6.2-Sol", "isDefault": true},
	{"id": "gpt-6.3-astra", "name": "GPT-6.3-Astra"},
	{"id": "gpt-6.2-astra", "name": "GPT-6.2-Astra"},
	{"id": "gpt-6-sol", "name": "GPT-6-Sol"},
	{"id": "gpt-5.6-luna", "name": "GPT-5.6-Luna"},
}}

func TestCodexListModels(t *testing.T) {
	fd := codexDriver(t, map[string]any{"codex:models": codexTestModels})
	cat, err := New(SiteChatGPTCodex, fd).ListModels(context.Background(), codexTestCred())
	if err != nil || len(cat.Models) != 5 || cat.Current != "gpt-6.2-sol" || !cat.Models[0].Current || cat.Models[1].Current ||
		cat.Models[0].Name != "GPT-6.2-Sol" || cat.Models[4].ID != "gpt-5.6-luna" {
		t.Fatalf("catalog = %+v, %v", cat, err)
	}
	fd = codexDriver(t, map[string]any{"codex:models": map[string]any{"error": "auth"}})
	if _, err := New(SiteChatGPTCodex, fd).ListModels(context.Background(), codexTestCred()); codeOf(err) != provider.CodeAuthFailed {
		t.Fatalf("signed out: %v", err)
	}
}

// A model is resolved from Codex's own list before the page is touched: by id, name or the one model containing it;
// anything else is refused without a send script.
func TestCodexResolvesTheModelAskedFor(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ ask, want, code string }{
		{"gpt-6.2-sol", "GPT-6.2-Sol", ""},
		{"GPT-6.2 Sol", "GPT-6.2-Sol", ""},
		{"gpt 6.3", "GPT-6.3-Astra", ""},
		{"luna", "GPT-5.6-Luna", ""},
		{"astra", "", provider.CodeModelUnavailable}, // two models
		{"gpt-7", "", provider.CodeModelUnavailable},
	} {
		fd := codexDriver(t, map[string]any{"codex:models": codexTestModels,
			"codex:send": map[string]any{"sent": true, "thread": codexTestThread, "id": "u-new", "model": tc.want}})
		a := New(SiteChatGPTCodex, fd)
		res, err := a.Send(ctx, codexTestCred(), provider.SessionRef{ExternalID: codexTestThread}, provider.Outgoing{Text: "hi", Model: tc.ask}, provider.SendContext{})
		if codeOf(err) != tc.code {
			t.Errorf("%q: %v", tc.ask, err)
			continue
		}
		sends := codexScriptsWith(fd, "codex:send")
		if tc.code != "" {
			if len(sends) != 0 || provider.CauseOf(err) == "" {
				t.Errorf("%q: refused after a send script ran (%d), cause %q", tc.ask, len(sends), provider.CauseOf(err))
			}
			continue
		}
		args := startArgs(t, sends[0])
		if args["model"] != tc.want || res.Model != tc.want || len(args["names"].([]any)) != 5 {
			t.Errorf("%q: args %v, result %+v", tc.ask, args, res)
		}
	}
	// The list read once is kept: a second send resolves from it.
	fd := codexDriver(t, map[string]any{"codex:models": codexTestModels,
		"codex:send": map[string]any{"sent": true, "thread": codexTestThread, "id": "u-new", "model": "GPT-6-Sol"}})
	a := New(SiteChatGPTCodex, fd)
	for i := 0; i < 2; i++ {
		if _, err := a.Send(ctx, codexTestCred(), provider.SessionRef{ExternalID: codexTestThread}, provider.Outgoing{Text: "hi", Model: "gpt-6-sol"}, provider.SendContext{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(codexScriptsWith(fd, "codex:models")); n != 1 {
		t.Fatalf("models read %d times", n)
	}
	// Without a model asked for, the page's own stays, and the names known are handed over to read it.
	_, _ = a.Send(ctx, codexTestCred(), provider.SessionRef{ExternalID: codexTestThread}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
	sends := codexScriptsWith(fd, "codex:send")
	if args := startArgs(t, sends[len(sends)-1]); args["model"] != "" || len(args["names"].([]any)) != 5 {
		t.Fatalf("args = %v", args)
	}
}

func TestCodexSend(t *testing.T) {
	ctx := context.Background()
	ref := provider.SessionRef{ExternalID: codexTestThread}
	fd := codexDriver(t, map[string]any{"codex:send": map[string]any{"sent": true, "thread": codexTestThread, "id": "u-9", "model": "GPT-6.2-Sol", "clicked": true}})
	res, err := New(SiteChatGPTCodex, fd).Send(ctx, codexTestCred(), ref, provider.Outgoing{Text: "  回复 OK \n"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.ExternalID != "u-9" || res.Model != "GPT-6.2-Sol" {
		t.Fatalf("send = %+v, %v", res, err)
	}
	req := fd.gotReqs[0]
	if req.Slot != "pac-dots" || req.TimeoutMS != int(codexSendTimeout/time.Millisecond) {
		t.Fatalf("slot %q timeout %d", req.Slot, req.TimeoutMS)
	}
	args := startArgs(t, req.Script)
	if args["thread"] != codexTestThread || args["url"] != "https://chatgpt.com/local/"+codexTestThread || args["text"] != "回复 OK" ||
		args["confirmMs"] != float64(codexConfirmMs) || args["budgetMs"] != float64(codexBudgetMs) ||
		args["pollReserveMs"] != float64(codexPollReserveMs) || args["typeReserveMs"] != float64(codexTypeReserveMs) {
		t.Fatalf("args = %v", args)
	}
	// The flow answers before the driver gives up on it, with time left for a poll and for typing.
	if codexBudgetMs >= int(codexSendTimeout/time.Millisecond) || codexTypeReserveMs <= codexPollReserveMs || codexPollReserveMs >= codexBudgetMs {
		t.Fatalf("budget %d, type reserve %d, poll reserve %d", codexBudgetMs, codexTypeReserveMs, codexPollReserveMs)
	}

	// Refused before anything is typed: an error, nothing sent.
	for _, tc := range []struct{ answer, code string }{
		{"auth", provider.CodeAuthFailed},
		{"human check", provider.CodeHumanCheck},
		{"model unavailable", provider.CodeModelUnavailable},
		{"not sent", provider.CodeUpstreamError},
		{"busy", provider.CodeBrowserBusy},
		{"draft", provider.CodeBrowserBusy},
		{"no thread", provider.CodeNotFound},
		{"http 429", provider.CodeRateLimited},
		{"codex timeout", provider.CodeUpstreamError},
	} {
		fd := codexDriver(t, map[string]any{"codex:send": map[string]any{"error": tc.answer, "cause": "picker shows GPT-6-Sol"}})
		res, err := New(SiteChatGPTCodex, fd).Send(ctx, codexTestCred(), ref, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		if codeOf(err) != tc.code || res.Status != "" {
			t.Errorf("%s: %+v, %v", tc.answer, res, err)
		}
		if tc.answer == "model unavailable" && provider.CauseOf(err) != "picker shows GPT-6-Sol" {
			t.Errorf("model refusal lost its cause: %q", provider.CauseOf(err))
		}
	}
	// Clicked but not read back, or the run lost: unconfirmed, never an error that invites a resend.
	for _, tc := range []struct {
		name   string
		answer any
	}{
		{"not read back", map[string]any{"sent": false, "thread": codexTestThread, "cause": "not read back"}},
		{"no id", map[string]any{"sent": true, "thread": codexTestThread}},
		{"run lost", errors.New("browser.run: script failed")},
	} {
		fd := codexDriver(t, map[string]any{"codex:send": tc.answer})
		res, err := New(SiteChatGPTCodex, fd).Send(ctx, codexTestCred(), ref, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		if err != nil || res.Status != provider.Unconfirmed || res.Error == "" {
			t.Errorf("%s: %+v, %v", tc.name, res, err)
		}
	}
	// Refused before any script.
	fd = codexDriver(t, nil)
	a := New(SiteChatGPTCodex, fd)
	if _, err := a.Send(ctx, codexTestCred(), ref, provider.Outgoing{Text: "  "}, provider.SendContext{}); err == nil {
		t.Fatal("an empty message was sent")
	}
	for _, id := range []string{"", "main", "local-abc", "c-chat-1"} {
		if _, err := a.Send(ctx, codexTestCred(), provider.SessionRef{ExternalID: id}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); codeOf(err) != provider.CodeNotFound {
			t.Errorf("%q: %v", id, err)
		}
	}
	if len(fd.gotReqs) != 0 {
		t.Fatalf("%d scripts ran", len(fd.gotReqs))
	}
}

func TestCodexCreateSession(t *testing.T) {
	ctx := context.Background()
	fd := codexDriver(t, map[string]any{"codex:models": codexTestModels,
		"codex:send": map[string]any{"sent": true, "thread": codexTestNew, "id": "u-1", "model": "GPT-6-Sol", "originator": "codex_cloud"}})
	before := time.Now().UnixMilli()
	sess, res, err := New(SiteChatGPTCodex, fd).CreateSessionWithOptions(ctx, codexTestCred(), "修复登录页的重定向\n细节如下", provider.StartOptions{Model: "gpt-6-sol"})
	if err != nil {
		t.Fatal(err)
	}
	if sess.ExternalID != codexTestNew || sess.Title != "修复登录页的重定向" || sess.Kind != protocol.KindTask || !sess.CanSend ||
		sess.LastActivityMs < before || sess.Ref["url"] != "https://chatgpt.com/local/"+codexTestNew || sess.Ref["model"] != "GPT-6-Sol" {
		t.Fatalf("session = %+v", sess)
	}
	if res.Status != provider.Sent || res.ExternalID != "u-1" || res.Model != "GPT-6-Sol" || len(res.Messages) != 1 ||
		res.Messages[0].Role != protocol.RoleUser || res.Messages[0].Blocks[0].Text != "修复登录页的重定向\n细节如下" {
		t.Fatalf("result = %+v", res)
	}
	sends := codexScriptsWith(fd, "codex:send")
	args := startArgs(t, sends[0])
	if args["thread"] != "" || args["home"] != "https://chatgpt.com/" || args["model"] != "GPT-6-Sol" {
		t.Fatalf("args = %v", args)
	}
	if fd.gotReqs[len(fd.gotReqs)-1].TimeoutMS != int(codexSendTimeout/time.Millisecond) {
		t.Fatal("the start does not run as a send")
	}

	// A title asked for; a task sent but whose message did not read back yet.
	fd = codexDriver(t, map[string]any{"codex:send": map[string]any{"sent": true, "thread": codexTestNew, "cause": "not read back"}})
	sess, res, err = New(SiteChatGPTCodex, fd).CreateSessionWithOptions(ctx, codexTestCred(), strings.Repeat("x", 60), provider.StartOptions{Title: "My task"})
	if err != nil || sess.Title != "My task" || res.Status != provider.Sent || res.ExternalID != "" || len(res.Messages) != 0 {
		t.Fatalf("unread-back start = %+v %+v %v", sess, res, err)
	}
	fd = codexDriver(t, map[string]any{"codex:send": map[string]any{"sent": true, "thread": codexTestNew, "id": "u"}})
	if sess, _, err := New(SiteChatGPTCodex, fd).CreateSessionWithOptions(ctx, codexTestCred(), strings.Repeat("y", 60), provider.StartOptions{}); err != nil ||
		sess.Title != strings.Repeat("y", chatgptTitleRunes)+"…" {
		t.Fatalf("long title = %q, %v", sess.Title, err)
	}

	for _, tc := range []struct {
		name   string
		answer any
		code   string
	}{
		{"model refused", map[string]any{"error": "model unavailable", "cause": "picker shows GPT-6.2-Sol"}, provider.CodeModelUnavailable},
		{"mode", map[string]any{"error": "mode", "cause": "did not take"}, provider.CodeTaskMode},
		{"auth", map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{"draft", map[string]any{"error": "draft"}, provider.CodeBrowserBusy},
		{"not typed", map[string]any{"error": "not sent", "cause": "text not typed"}, provider.CodeUpstreamError},
		{"no address", map[string]any{"sent": false, "cause": "no task address"}, provider.CodeStartUnconfirmed},
		{"not read", map[string]any{"sent": false, "thread": codexTestNew, "cause": "task not read"}, provider.CodeStartUnconfirmed},
		{"placeholder", map[string]any{"sent": true, "thread": "local-1a2b"}, provider.CodeStartUnconfirmed},
		{"run lost", errors.New("browser.run: script failed"), provider.CodeStartUnconfirmed},
		// Sent and a task made, just not one this entry lists: never a refusal (that would invite a duplicate start).
		{"filed elsewhere", map[string]any{"sent": true, "thread": codexTestNew, "id": "u", "originator": "codex_cli_rs"}, provider.CodeStartUnconfirmed},
	} {
		fd := codexDriver(t, map[string]any{"codex:send": tc.answer})
		sess, _, err := New(SiteChatGPTCodex, fd).CreateSessionWithOptions(ctx, codexTestCred(), "hi", provider.StartOptions{})
		if codeOf(err) != tc.code || sess.ExternalID != "" {
			t.Errorf("%s: %+v, %v", tc.name, sess, err)
		}
	}
	// Refused before any script: an empty message, a repository, a model Codex does not offer.
	fd = codexDriver(t, map[string]any{"codex:models": codexTestModels})
	a := New(SiteChatGPTCodex, fd)
	if _, _, err := a.CreateSessionWithOptions(ctx, codexTestCred(), " ", provider.StartOptions{}); err == nil {
		t.Fatal("an empty start ran")
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, codexTestCred(), "hi", provider.StartOptions{Repo: "nwverse/ensemble"}); codeOf(err) != provider.CodeUnavailable {
		t.Fatalf("repo: %v", err)
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, codexTestCred(), "hi", provider.StartOptions{Model: "claude"}); codeOf(err) != provider.CodeModelUnavailable {
		t.Fatalf("unknown model: %v", err)
	}
	if n := len(codexScriptsWith(fd, "codex:send")); n != 0 {
		t.Fatalf("%d send scripts ran", n)
	}
}

func TestCodexCardFingerprint(t *testing.T) {
	// The vector __cxFingerprint (codexCardJS) gives in a page: kept bit for bit.
	if got := codexCardFingerprint(" 0b9f ", "RUN_COMMAND", "git status  \r\n", " Run? ", "line1 \nline2\t"); got != "ccx1_7ebf6b8d8b36cd50b7dcb37fe53051bd" {
		t.Fatalf("fingerprint = %s", got)
	}
	base := codexCardFingerprint(codexTestThread, provider.ActionKindRunCommand, "git push", "Run command?", "")
	if !strings.HasPrefix(base, codexCardFingerprintPrefix) || len(base) != len(codexCardFingerprintPrefix)+32 {
		t.Fatalf("format = %s", base)
	}
	for _, other := range []string{
		codexCardFingerprint(codexTestNew, provider.ActionKindRunCommand, "git push", "Run command?", ""),
		codexCardFingerprint(codexTestThread, provider.ActionKindConfirmAction, "git push", "Run command?", ""),
		codexCardFingerprint(codexTestThread, provider.ActionKindRunCommand, "git push --force", "Run command?", ""),
		codexCardFingerprint(codexTestThread, provider.ActionKindRunCommand, "git push", "Apply patch?", ""),
		codexCardFingerprint(codexTestThread, provider.ActionKindRunCommand, "git push", "Run command?", "in /repo"),
	} {
		if other == base {
			t.Fatal("a different card has the same fingerprint")
		}
	}
}

// The page's __cxFingerprint and Go's codexCardFingerprint agree on every card.
func TestCodexCardFingerprintMatchesThePage(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	cases := [][5]string{
		{codexTestThread, "run_command", "git status", "Run command?", "Codex wants to run"},
		{codexTestThread, "confirm_action", "", "批准文件更改", "修改 3 个文件\r\n  细节  "},
		{" " + codexTestNew + " ", "RUN_COMMAND", "rm -rf build \t\nmake", "", ""},
		{codexTestThread, "run_command", "echo \"引号\" 'x' && ls ~", "运行？", "😀 emoji"},
	}
	in, _ := json.Marshal(cases)
	prog := "const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;\n" +
		"if (!globalThis.crypto || !globalThis.crypto.subtle) globalThis.crypto = (await import(\"node:crypto\")).webcrypto;\n" +
		"const fp = new AsyncFunction(\"c\", " + codexJSString(codexCardJS+"\nreturn await __cxFingerprint(c[0], c[1], c[2], c[3], c[4]);") + ");\n" +
		"const out = [];\nfor (const c of " + string(in) + ") out.push(await fp(c));\nconsole.log(JSON.stringify(out));\n"
	path := filepath.Join(t.TempDir(), "fp.mjs")
	if err := os.WriteFile(path, []byte(prog), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &got); err != nil || len(got) != len(cases) {
		t.Fatalf("node output %q: %v", out, err)
	}
	for i, c := range cases {
		if want := codexCardFingerprint(c[0], c[1], c[2], c[3], c[4]); got[i] != want {
			t.Errorf("case %d: page %s, Go %s", i, got[i], want)
		}
	}
}

func codexJSString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestCodexPendingActions(t *testing.T) {
	ctx := context.Background()
	ref := provider.SessionRef{ExternalID: codexTestThread}
	rawCard := map[string]any{"sessionId": codexTestThread, "kind": "run_command", "title": "Run command?", "command": "git push\r\n",
		"prompt": "Codex wants to run this in /repo", "allowLabel": "批准", "denyLabel": "拒绝", "fingerprint": "page-says"}
	want := codexCardFingerprint(codexTestThread, provider.ActionKindRunCommand, "git push", "Run command?", "Codex wants to run this in /repo")

	// Read.
	fd := codexDriver(t, map[string]any{"codex:action-read": map[string]any{"card": rawCard, "live": true}})
	a := New(SiteChatGPTCodex, fd)
	pa, err := a.ReadPendingAction(ctx, codexTestCred(), ref)
	if err != nil || pa == nil || pa.SessionID != codexTestThread || pa.Kind != provider.ActionKindRunCommand || pa.Command != "git push" ||
		pa.Title != "Run command?" || pa.AllowLabel != "批准" || pa.DenyLabel != "拒绝" || pa.Fingerprint != want || pa.Summary == "" {
		t.Fatalf("pending = %+v, %v", pa, err)
	}
	if args := startArgs(t, fd.gotReqs[0].Script); args["url"] != "https://chatgpt.com/local/"+codexTestThread || args["waitMs"] != float64(codexCardWaitMs) {
		t.Fatalf("read args = %v", args)
	}
	// It opens the task's page in the tab the ChatGPT group shares: it runs as a send (runSend), never alongside one
	// and never recycling the tab.
	if req := fd.gotReqs[0]; req.TimeoutMS != int(codexSendTimeout/time.Millisecond) || strings.Contains(req.Script, "task.finish") {
		t.Fatalf("the approval read runs as a read: timeout %d", req.TimeoutMS)
	}
	for _, tc := range []struct {
		name   string
		answer map[string]any
		code   string
	}{
		{"no card", map[string]any{"card": nil, "live": false}, ""},
		{"signed out", map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{"gone", map[string]any{"error": "no thread"}, provider.CodeNotFound},
	} {
		fd := codexDriver(t, map[string]any{"codex:action-read": tc.answer})
		pa, err := New(SiteChatGPTCodex, fd).ReadPendingAction(ctx, codexTestCred(), ref)
		if codeOf(err) != tc.code || pa != nil {
			t.Errorf("%s: %+v, %v", tc.name, pa, err)
		}
	}

	// Resolve.
	for _, tc := range []struct {
		name     string
		decision string
		expected string
		answer   any
		code     string
		resolved bool
		current  string
	}{
		{"allowed", "allow", want, map[string]any{"resolved": true, "decision": "allow", "fingerprint": want, "settled": true, "card": rawCard}, "", true, ""},
		{"denied, any case", " DENY ", want, map[string]any{"resolved": true, "decision": "deny", "fingerprint": want, "card": rawCard}, "", true, ""},
		{"changed card", "allow", "ccx1_old", map[string]any{"error": "fingerprint mismatch", "currentFingerprint": "page-says", "card": rawCard}, provider.CodeFingerprintMismatch, false, want},
		{"no card", "allow", want, map[string]any{"error": "no pending action"}, provider.CodeNoPendingAction, false, ""},
		{"not clicked", "allow", want, map[string]any{"resolved": false}, provider.CodeNoPendingAction, false, ""},
		{"signed out", "allow", want, map[string]any{"error": "auth"}, provider.CodeAuthFailed, false, ""},
	} {
		fd := codexDriver(t, map[string]any{"codex:action-resolve": tc.answer})
		res, err := New(SiteChatGPTCodex, fd).ResolvePendingAction(ctx, codexTestCred(), ref, tc.decision, tc.expected)
		if codeOf(err) != tc.code || res.Resolved != tc.resolved || res.CurrentFingerprint != tc.current {
			t.Errorf("%s: %+v, %v", tc.name, res, err)
			continue
		}
		if tc.resolved && (res.Fingerprint != want || res.Card == nil || res.Card.Fingerprint != want) {
			t.Errorf("%s: %+v", tc.name, res)
		}
		req := fd.gotReqs[0]
		args := startArgs(t, req.Script)
		if args["decision"] != strings.ToLower(strings.TrimSpace(tc.decision)) || args["expected"] != tc.expected || req.TimeoutMS != int(codexSendTimeout/time.Millisecond) {
			t.Errorf("%s: args %v timeout %d", tc.name, args, req.TimeoutMS)
		}
	}
	// Refused before any script.
	fd = codexDriver(t, nil)
	a = New(SiteChatGPTCodex, fd)
	if _, err := a.ResolvePendingAction(ctx, codexTestCred(), ref, "allow", " "); codeOf(err) != provider.CodeFingerprintMismatch {
		t.Fatalf("empty fingerprint: %v", err)
	}
	for _, d := range []string{"option:1", "maybe", ""} {
		if _, err := a.ResolvePendingAction(ctx, codexTestCred(), ref, d, want); err == nil {
			t.Errorf("decision %q accepted", d)
		}
	}
	if _, err := a.ResolvePendingAction(ctx, codexTestCred(), provider.SessionRef{ExternalID: "main"}, "allow", want); codeOf(err) != provider.CodeNotFound {
		t.Fatalf("bad id: %v", err)
	}
	if _, err := a.ReadPendingAction(ctx, codexTestCred(), provider.SessionRef{ExternalID: "local-1"}); codeOf(err) != provider.CodeNotFound {
		t.Fatalf("bad id: %v", err)
	}
	if len(fd.gotReqs) != 0 {
		t.Fatalf("%d scripts ran", len(fd.gotReqs))
	}
}

// codexAllScripts are every script the Codex entry runs.
func codexAllScripts(t *testing.T) map[string]string {
	t.Helper()
	ctx := context.Background()
	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{}), nil }}
	a := New(SiteChatGPTCodex, fd)
	cred := codexTestCred()
	ref := provider.SessionRef{ExternalID: codexTestThread}
	_, _ = a.Verify(ctx, cred)
	_, _ = a.ListSessions(ctx, cred)
	_, _ = a.ListMessages(ctx, cred, ref, provider.ListOptions{})
	_, _ = a.ListModels(ctx, cred)
	_, _ = a.Send(ctx, cred, ref, provider.Outgoing{Text: "回复 OK\n第二行 `x` %d 100%"}, provider.SendContext{})
	_, _, _ = a.CreateSessionWithOptions(ctx, cred, "hi", provider.StartOptions{})
	_, _ = a.ReadPendingAction(ctx, cred, ref)
	_, _ = a.ResolvePendingAction(ctx, cred, ref, "allow", "ccx1_0123")
	out := map[string]string{
		"send with model": codexSendScript(codexTestThread, "hi", "GPT-6.2-Sol", []string{"GPT-6.2-Sol", "GPT-6-Sol"}),
		"start nil names": codexSendScript("", "hi", "", nil),
	}
	for i, r := range fd.gotReqs {
		out[fmt.Sprintf("run %d", i)] = r.Script
	}
	for _, m := range codexMarkers {
		found := false
		for _, s := range out {
			found = found || strings.Contains(s, "/* "+m+" */")
		}
		if !found {
			t.Fatalf("no script carries %s", m)
		}
	}
	return out
}

func TestCodexScriptsPassNodeCheck(t *testing.T) {
	for name, s := range codexAllScripts(t) {
		checkNodeSyntax(t, "codex "+name, SiteChatGPTCodex.Slot, s)
	}
}

// No script carries a cookie or a token: the session's token is read inside the page (dotsPrelude's __session, as
// Dots does) and only handed to the Codex socket there, never returned.
func TestCodexScriptsCarryNoSecrets(t *testing.T) {
	for name, s := range codexAllScripts(t) {
		if strings.Contains(s, "/*@") {
			t.Errorf("%s: a placeholder was left", name)
		}
		rest := strings.ReplaceAll(s, dotsPrelude, "")
		rest = strings.ReplaceAll(rest, `"openai-bearer." + s.accessToken`, "")
		for _, bad := range []string{"cookie", "accessToken", "Bearer", "Authorization"} {
			if strings.Contains(strings.ToLower(rest), strings.ToLower(bad)) {
				t.Errorf("%s carries %q outside the session helper", name, bad)
			}
		}
	}
	// What the verify returns names the user, never the token.
	if strings.Contains(codexRPCJS, "return s") || strings.Contains(codexNodeJS, "accessToken") {
		t.Fatal("a helper returns the session")
	}
}

// The reads (verify, list, messages, models) stay on whatever chatgpt.com page the tab shows: they never load a page.
func TestCodexReadsNeverMoveTheTab(t *testing.T) {
	for name, s := range codexAllScripts(t) {
		read := false
		for _, m := range []string{"codex:verify", "codex:list", "codex:messages", "codex:models"} {
			read = read || strings.Contains(s, "/* "+m+" */")
		}
		if !read {
			continue
		}
		if !strings.Contains(s, `const __stay = new RegExp("^https://chatgpt\\.com/")`) || strings.Contains(s, "/local/") ||
			strings.Count(s, "page.goto(") != 1 {
			t.Errorf("%s may move the tab", name)
		}
	}
}

// The read scripts, run in node against a stand-in page and Codex socket: the protocol as the page speaks it
// (initialize, then initialized; requests with ids; notifications and the server's own requests ignored), the task
// list asked for the cloud tasks only, a task's owner messages and agent texts only, and every socket closed.
func TestCodexReadScriptsSpeakTheAppServerProtocol(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	ctx := context.Background()
	var scripts []string
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		scripts = append(scripts, req.Script)
		return hubOutput(t, map[string]any{}), nil
	}}
	a := New(SiteChatGPTCodex, fd)
	_, _ = a.ListSessions(ctx, codexTestCred())
	_, _ = a.ListMessages(ctx, codexTestCred(), provider.SessionRef{ExternalID: codexTestThread}, provider.ListOptions{})
	_, _ = a.ListModels(ctx, codexTestCred())
	if len(scripts) != 3 {
		t.Fatalf("scripts = %d", len(scripts))
	}
	harness := `
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const TID = "` + codexTestThread + `";
const sent = [];
const sockets = [];
class FakeWS {
  constructor(url, protos) { this.url = url; this.protos = protos; this.closed = false; sockets.push(this); setTimeout(() => this.onopen && this.onopen(), 1); }
  send(s) {
    const m = JSON.parse(s);
    sent.push(m);
    if (m.id === undefined) return;
    const reply = (result, error) => setTimeout(() => {
      this.onmessage({ data: JSON.stringify({ method: "thread/status/changed", params: {} }) });
      this.onmessage({ data: JSON.stringify({ id: 7, method: "item/commandExecution/requestApproval", params: {} }) });
      this.onmessage({ data: JSON.stringify(error ? { id: m.id, error } : { id: m.id, result }) });
    }, 1);
    switch (m.method) {
      case "initialize": return reply({ userAgent: "codex" });
      case "thread/list": return reply({ data: [{ id: TID, name: "t", status: { type: "idle" }, originator: "codex_cloud", updatedAt: 1765500000 }], nextCursor: null });
      case "thread/read": return reply({ thread: { id: TID, originator: "codex_cloud", status: { type: "idle" } }, archived: false });
      case "thread/items/list": return reply({ data: [
        { item: { type: "userMessage", id: "u1", content: [{ type: "text", text: "fix" }, { type: "image", url: "x" }] }, startedAtMs: 1765500000000 },
        { item: { type: "reasoning", id: "r1", summary: ["think"] } },
        { item: { type: "commandExecution", id: "c1", command: "ls" } },
        { item: { type: "agentMessage", id: "a1", text: "done", phase: "final" }, startedAtMs: 1765500001000 }], nextCursor: null });
      case "model/list": return reply({ data: [{ id: "gpt-6.2-sol", displayName: "GPT-6.2-Sol", isDefault: true }, { id: "h", displayName: "H", hidden: true }] });
    }
    reply(null, { code: -32601, message: "unknown method" });
  }
  close() { this.closed = true; }
}
globalThis.WebSocket = FakeWS;
globalThis.fetch = async () => ({ ok: true, status: 200, json: async () => ({ user: { id: "user-1", name: "Ada" }, account: { id: "acc" }, accessToken: "TOKEN" }) });
globalThis.document = { cookie: "", querySelector: () => null, querySelectorAll: () => [] };
const page = { evaluate: async (fn, arg) => fn(arg), url: () => "https://chatgpt.com/", waitForLoadState: async () => {}, goto: async () => { throw new Error("navigated"); } };
const outs = [];
for (const s of SCRIPTS) outs.push(await new AsyncFunction("task", "page", "taskSpace", "\"use strict\";\n" + s)(null, page, null));
console.log(JSON.stringify({ outs, sent, protos: sockets.map(s => s.protos), closed: sockets.every(s => s.closed) }));
`
	in, _ := json.Marshal(scripts)
	path := filepath.Join(t.TempDir(), "codex.mjs")
	if err := os.WriteFile(path, []byte("const SCRIPTS = "+string(in)+";\n"+harness), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r struct {
		Outs []struct {
			Error      string        `json:"error"`
			Threads    []codexThread `json:"threads"`
			Originator string        `json:"originator"`
			Messages   []siteMessage `json:"messages"`
			Models     []struct {
				ID        string `json:"id"`
				IsDefault bool   `json:"isDefault"`
			} `json:"models"`
		} `json:"outs"`
		Sent []struct {
			ID     *string         `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		} `json:"sent"`
		Protos [][]string `json:"protos"`
		Closed bool       `json:"closed"`
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &r); err != nil || len(r.Outs) != 3 {
		t.Fatalf("node output %s: %v", out, err)
	}
	list, msgs, models := r.Outs[0], r.Outs[1], r.Outs[2]
	if list.Error != "" || len(list.Threads) != 1 || list.Threads[0].ID != codexTestThread || list.Threads[0].Status != "idle" || list.Threads[0].UpdatedAt != 1765500000 {
		t.Fatalf("list = %+v", list)
	}
	if msgs.Error != "" || msgs.Originator != "codex_cloud" || len(msgs.Messages) != 2 || msgs.Messages[0].ID != "u1" || msgs.Messages[0].Role != "user" ||
		msgs.Messages[0].Text != "fix" || msgs.Messages[1].ID != "a1" || msgs.Messages[1].Role != "assistant" || msgs.Messages[1].CreatedAt != "2025-12-12T00:40:01.000Z" {
		t.Fatalf("messages = %+v", msgs)
	}
	if models.Error != "" || len(models.Models) != 1 || models.Models[0].ID != "gpt-6.2-sol" || !models.Models[0].IsDefault {
		t.Fatalf("models = %+v", models)
	}
	if !r.Closed || len(r.Protos) != 3 {
		t.Fatalf("sockets: %d, closed %v", len(r.Protos), r.Closed)
	}
	for _, p := range r.Protos {
		if strings.Join(p, ",") != "codex-app-server,codex-client.browser,openai-product-sku.codex,openai-bearer.TOKEN" {
			t.Fatalf("subprotocols = %v", p)
		}
	}
	// initialize, then the initialized notification (no id), on every socket; the task list asks for the cloud tasks.
	var methods []string
	for _, m := range r.Sent {
		methods = append(methods, m.Method)
		if (m.Method == "initialized") != (m.ID == nil) {
			t.Fatalf("%s id = %v", m.Method, m.ID)
		}
		if m.Method == "thread/list" {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			if p["archived"] != false || p["sortKey"] != "updated_at" || p["useStateDbOnly"] != true || fmt.Sprint(p["originators"]) != "[codex_cloud codex_work_cca]" {
				t.Fatalf("thread/list params = %v", p)
			}
		}
	}
	if got := strings.Join(methods, ","); got != "initialize,initialized,thread/list,initialize,initialized,thread/read,thread/items/list,initialize,initialized,model/list" {
		t.Fatalf("methods = %s", got)
	}
}

func TestCodexErrors(t *testing.T) {
	for _, tc := range []struct{ msg, code string }{
		{"model unavailable", provider.CodeModelUnavailable},
		{"mode", provider.CodeTaskMode},
		{"busy", provider.CodeBrowserBusy},
		{"draft", provider.CodeBrowserBusy},
		{"not sent", provider.CodeUpstreamError},
		{"no thread", provider.CodeNotFound},
		{"fingerprint mismatch", provider.CodeFingerprintMismatch},
		{"no pending action", provider.CodeNoPendingAction},
		{"auth", provider.CodeAuthFailed},
		{"codex: boom", provider.CodeUpstreamError},
	} {
		if got := codeOf(codexError(tc.msg, "why")); got != tc.code {
			t.Errorf("%s: %s", tc.msg, got)
		}
	}
	if codexError("", "") != nil {
		t.Fatal("no error is an error")
	}
	if provider.CauseOf(codexError("codex: boom", "")) != "codex: boom" || provider.CauseOf(codexError("mode", "no switch")) != "no switch" {
		t.Fatal("causes lost")
	}
	var pe *provider.Error
	if err := codexError("http 429", ""); !errors.As(err, &pe) || !pe.ReadLimit || pe.HTTPStatus != 429 {
		t.Fatalf("429 = %v", err)
	}
}

// The approval card's button labels: a task's approve / deny buttons, never a consent banner's or a yes / no prompt's.
func TestCodexCardLabels(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	labels := []string{"批准", "允许", "运行", "Approve", "Allow", "Run", "Accept", "Accept all", "Allow all", "Yes",
		"拒绝", "Deny", "Decline", "Reject", "Reject all", "No", "Don't allow", "全部拒绝", "Always allow"}
	in, _ := json.Marshal(labels)
	prog := "const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;\n" +
		"const f = new AsyncFunction(\"L\", " + codexJSString(codexDOMJS+codexCardJS+
		"\nreturn L.map(l => (__cxWideRe.test(l) ? \"-\" : __cxAllowRe.test(l) && !__cxAlwaysRe.test(l) ? \"A\" : __cxDenyRe.test(l) ? \"D\" : \"-\")).join(\"\");") + ");\n" +
		"console.log(await f(" + string(in) + "));\n"
	path := filepath.Join(t.TempDir(), "labels.mjs")
	if err := os.WriteFile(path, []byte(prog), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	if got, want := strings.TrimSpace(string(out)), "AAAAAA----DDDD--D--"; got != want {
		t.Fatalf("labels %v read as %s, want %s", labels, got, want)
	}
	for _, sel := range []string{`[role="dialog"]`, `[aria-modal="true"]`, `[role="banner"]`, "footer"} {
		if !strings.Contains(codexCardJS, sel) {
			t.Errorf("a card may sit in %s", sel)
		}
	}
}

// A start's flow, run in node against a stand-in page: text the click and Enter did not send is cleared (never left
// for the next send to refuse as a draft), and the header switched to Codex is switched back to ChatGPT, whether the
// start went or not.
func TestCodexStartFlowClearsUnsentTextAndRestoresMode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	script := codexSendScript("", "hello", "", nil)
	fast := strings.Replace(script, fmt.Sprintf(`"stuckMs":%d`, codexStuckMs), `"stuckMs":300`, 1)
	if fast == script {
		t.Fatal("no stuckMs in the start's arguments")
	}
	harness := `
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const mk = (scenario) => {
  const st = { composer: "", url: "https://chatgpt.com/", codex: false, want: null, modes: [] };
  const page = {
    url: () => st.url,
    goto: async (u) => { st.url = u; },
    waitForLoadState: async () => {},
    fill: async (sel, v) => { st.composer = v; },
    press: async () => {},
    click: async (sel) => {
      if (sel.includes("data-pac-cx-item")) { st.codex = st.want; st.modes.push(st.want); }
      if (sel === "loc=css:S" && scenario === "sends") { st.composer = ""; st.url = "https://chatgpt.com/local/` + codexTestNew + `"; }
    },
    keyboard: { press: async () => {} },
    evaluate: async (fn, arg) => {
      const f = String(fn);
      if (arg && arg.what) {
        if (arg.what === "ids") return { ids: [] };
        if (arg.what === "find") return scenario === "sends" ? { exists: true, originator: "codex_cloud", id: "u1" } : { exists: true, id: "" };
        return { error: "codex: bad call" };
      }
      if (arg && arg.names) return { found: true, label: "", text: "" };
      if (f.includes("data-pac-cx-item")) { st.want = arg; return true; }
      if (f.includes("data-pac-cx-mode\")")) return { found: true, codex: st.codex };
      if (f.includes("提出后续变更要求")) return "C";
      if (f.includes("stop-button")) return false;
      if (f.includes("发送")) return "S";
      if (typeof arg === "string") return st.composer;
      return null;
    },
  };
  return { st, page };
};
const outs = [];
for (const scenario of ["stuck", "sends"]) {
  const { st, page } = mk(scenario);
  const out = await new AsyncFunction("task", "page", "taskSpace", "\"use strict\";\n" + SCRIPT)(null, page, null);
  outs.push({ out, composer: st.composer, modes: st.modes });
}
console.log(JSON.stringify(outs));
`
	in, _ := json.Marshal(fast)
	path := filepath.Join(t.TempDir(), "start.mjs")
	if err := os.WriteFile(path, []byte("const SCRIPT = "+string(in)+";\n"+harness), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r []struct {
		Out struct {
			Error        string `json:"error"`
			Sent         bool   `json:"sent"`
			Thread       string `json:"thread"`
			ID           string `json:"id"`
			Cleared      bool   `json:"cleared"`
			ModeRestored bool   `json:"modeRestored"`
		} `json:"out"`
		Composer string `json:"composer"`
		Modes    []bool `json:"modes"`
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &r); err != nil || len(r) != 2 {
		t.Fatalf("node output %s: %v", out, err)
	}
	stuck, sent := r[0], r[1]
	if stuck.Out.Error != "" || stuck.Out.Sent || !stuck.Out.Cleared || stuck.Composer != "" {
		t.Fatalf("unsent start = %+v", stuck)
	}
	if sent.Out.Error != "" || !sent.Out.Sent || sent.Out.Thread != codexTestNew || sent.Out.ID != "u1" || sent.Out.Cleared {
		t.Fatalf("start = %+v", sent)
	}
	for _, x := range r {
		if !x.Out.ModeRestored || fmt.Sprint(x.Modes) != "[true false]" {
			t.Errorf("mode not put back: %+v", x)
		}
	}
	// A follow-up never touches the header's mode.
	if follow := codexSendScript(codexTestThread, "hi", "", nil); !strings.Contains(follow, "if (isNew) {\n  const why = await __cxEnsureCodex();") {
		t.Fatal("a follow-up may switch the mode")
	}
}
