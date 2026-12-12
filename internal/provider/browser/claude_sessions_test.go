package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// csArgs is a claude_sessions script's ARGS ("const ARGS = <json>;").
func csArgs(t *testing.T, script string) map[string]any {
	t.Helper()
	i := strings.Index(script, "const ARGS = ")
	if i < 0 {
		t.Fatalf("no ARGS in script")
	}
	rest := script[i+len("const ARGS = "):]
	j := strings.Index(rest, ";\n")
	if j < 0 {
		t.Fatalf("ARGS not terminated")
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(rest[:j]), &out); err != nil {
		t.Fatalf("ARGS: %v", err)
	}
	return out
}

// csDriver answers each claude_sessions script by its marker; a marker without an answer fails the test.
func csDriver(t *testing.T, answers map[string]any) *fakeDriver {
	t.Helper()
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		for _, m := range []string{"claude-sessions:send", "claude-sessions:resolve", "claude-sessions:pending", "claude-sessions:list",
			"claude-sessions:messages", "claude-sessions:models", "claude-sessions:repos", "claude-sessions:mark-read"} {
			if strings.Contains(req.Script, "// "+m+"\n") {
				v, ok := answers[m]
				if !ok {
					t.Errorf("unexpected script %s", m)
					return RunResult{}, errors.New("unexpected script")
				}
				if err, isErr := v.(error); isErr {
					return RunResult{}, err
				}
				return hubOutput(t, v), nil
			}
		}
		if strings.Contains(req.Script, "return { uuid: acct.uuid") {
			if v, ok := answers["verify"]; ok {
				return hubOutput(t, v), nil
			}
		}
		t.Errorf("unexpected script")
		return RunResult{}, errors.New("unexpected script")
	}}
}

func csScriptsWith(fd *fakeDriver, marker string) []string {
	var out []string
	for _, r := range fd.gotReqs {
		if strings.Contains(r.Script, "// "+marker+"\n") {
			out = append(out, r.Script)
		}
	}
	return out
}

var csCred = EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})

var csModels = map[string]any{"current": "claude-fable-5-2", "models": []map[string]any{
	{"id": "claude-opus-5-5", "name": "Opus 5.5", "description": "For complex work"},
	{"id": "claude-fable-5-2", "name": "Fable 5.2"},
	{"id": "claude-sonnet-5-5", "name": "Sonnet 5.5"},
	{"id": "claude-haiku-5-5", "name": "Haiku 5.5"},
}}

func TestClaudeSessionsSitesAndCapabilities(t *testing.T) {
	for _, c := range []struct {
		site Site
		repo bool
	}{{SiteClaudeWork, false}, {SiteClaudeCode, true}} {
		a := New(c.site, &fakeDriver{name: "ego"})
		if !a.SupportsStart() || !a.SupportsModels() || !a.SupportsPendingActions() {
			t.Errorf("%s: start %v models %v actions %v", c.site.Provider, a.SupportsStart(), a.SupportsModels(), a.SupportsPendingActions())
		}
		if !provider.ReportsUnread(a) || !provider.CanClearUnread(a) || provider.ReadingClearsUnread(a) {
			t.Errorf("%s: unread reports %v clears %v readClears %v", c.site.Provider, provider.ReportsUnread(a), provider.CanClearUnread(a), provider.ReadingClearsUnread(a))
		}
		if a.StartsWithRepo() != c.repo {
			t.Errorf("%s: StartsWithRepo %v", c.site.Provider, a.StartsWithRepo())
		}
		if a.MountsRepos() {
			t.Errorf("%s mounts repos", c.site.Provider)
		}
		if _, ok := c.site.impl.(siteMCPReader); ok {
			t.Errorf("%s reads MCP", c.site.Provider)
		}
		if _, ok := c.site.impl.(siteQuotaReader); !ok {
			t.Errorf("%s reads no quota", c.site.Provider)
		}
	}
}

func TestClaudeSessionIDs(t *testing.T) {
	for _, c := range []struct {
		in, cse, sid string
		ok           bool
	}{
		{"cse_01ABCdef", "cse_01ABCdef", "session_01ABCdef", true},
		{"session_01ABCdef", "cse_01ABCdef", "session_01ABCdef", true},
		{" cse_01ABCdef ", "cse_01ABCdef", "session_01ABCdef", true},
		{"main", "", "", false},
		{"", "", "", false},
		{"cse_01AB/../x", "", "", false},
		{"0f8e2b1c-1111-2222-3333-444455556666", "", "", false},
	} {
		cse, sid, ok := claudeSessionIDs(c.in)
		if cse != c.cse || sid != c.sid || ok != c.ok {
			t.Errorf("%q: %q %q %v", c.in, cse, sid, ok)
		}
	}
}

func TestClaudeSessionsVerifyIsKeyedByComputer(t *testing.T) {
	for _, site := range []Site{SiteClaudeWork, SiteClaudeCode} {
		fd := csDriver(t, map[string]any{"verify": map[string]any{"uuid": "acct-1", "name": " Owner "}})
		acct, err := New(site, fd).Verify(context.Background(), csCred)
		if err != nil {
			t.Fatal(err)
		}
		if acct.ExternalAccountID != site.Provider+":mac-1" || acct.Alias != "Owner" {
			t.Errorf("%s: %+v", site.Provider, acct)
		}
	}
	fd := csDriver(t, map[string]any{"verify": map[string]any{"error": "auth"}})
	if _, err := New(SiteClaudeCode, fd).Verify(context.Background(), csCred); codeOf(err) != provider.CodeAuthFailed {
		t.Errorf("signed out: %v", err)
	}
}

func csListAnswer() map[string]any {
	return map[string]any{"sessions": []map[string]any{
		{"id": "cse_work1", "title": "Plan the trip", "status": "active", "bucket": "running", "env": "anthropic_cloud",
			"tags": []string{"cowork-remote"}, "unread": true, "updated_at": "2026-12-12T09:00:00Z", "last_event_at": "2026-12-12T10:00:00Z",
			"model": "claude-opus-5-5"},
		{"id": "cse_code1", "title": "", "status": "active", "worker": "idle", "env": "anthropic_cloud", "tags": []string{},
			"unread": false, "updated_at": "2026-12-12T08:00:00Z", "model": "claude-sonnet-5-5", "repo": "https://github.com/o/r"},
		{"id": "cse_code2", "title": "Old", "status": "archived", "env": "anthropic_cloud", "tags": nil, "unread": nil},
		{"id": "cse_bridge1", "title": "Local CLI", "status": "active", "env": "bridge", "tags": []string{}, "unread": true},
		{"id": "cse_code1", "title": "dup", "env": "anthropic_cloud"},
		{"id": "not-a-session", "env": "anthropic_cloud"},
	}}
}

func TestClaudeSessionsListSplitsCoworkFromClaudeCode(t *testing.T) {
	ctx := context.Background()
	got := map[string][]provider.RemoteSession{}
	for _, site := range []Site{SiteClaudeWork, SiteClaudeCode} {
		fd := csDriver(t, map[string]any{"claude-sessions:list": csListAnswer()})
		list, err := New(site, fd).ListSessions(ctx, csCred)
		if err != nil {
			t.Fatal(err)
		}
		got[site.Provider] = list
		if args := csArgs(t, fd.gotReqs[0].Script); args["work"] != (site.Provider == "claude_work") {
			t.Errorf("%s: ARGS %v", site.Provider, args)
		}
		if fd.gotReqs[0].Slot != "pac-claude" {
			t.Errorf("%s: slot %q", site.Provider, fd.gotReqs[0].Slot)
		}
	}
	work, code := got["claude_work"], got["claude_code"]
	if len(work) != 1 || work[0].ExternalID != "cse_work1" {
		t.Fatalf("work: %+v", work)
	}
	w := work[0]
	if w.Kind != protocol.KindTask || w.Title != "Plan the trip" || !w.CanSend || w.Ref["url"] != "https://claude.ai/cowork/cse_work1" ||
		w.Ref["status"] != "running" || w.Ref["model"] != "claude-opus-5-5" || !w.UnreadKnown || w.Unread != 1 ||
		w.LastActivityMs != parseTimeMs("2026-12-12T10:00:00Z") {
		t.Errorf("work session: %+v", w)
	}
	if len(code) != 2 || code[0].ExternalID != "cse_code1" || code[1].ExternalID != "cse_code2" {
		t.Fatalf("code: %+v", code)
	}
	c1, c2 := code[0], code[1]
	if c1.Title != "Claude Code" || c1.Ref["url"] != "https://claude.ai/code/cse_code1" || c1.Ref["status"] != "idle" ||
		c1.Ref["repo"] != "https://github.com/o/r" || !c1.UnreadKnown || c1.Unread != 0 || !c1.CanSend ||
		c1.LastActivityMs != parseTimeMs("2026-12-12T08:00:00Z") {
		t.Errorf("code session: %+v", c1)
	}
	if c2.CanSend || c2.UnreadKnown || c2.LastActivityMs != 0 || c2.Ref["status"] != "archived" {
		t.Errorf("archived code session: %+v", c2)
	}
	for _, s := range work {
		for _, o := range code {
			if s.ExternalID == o.ExternalID {
				t.Errorf("%s listed by both", s.ExternalID)
			}
		}
	}
	fd := csDriver(t, map[string]any{"claude-sessions:list": map[string]any{"error": "http 429"}})
	_, err := New(SiteClaudeCode, fd).ListSessions(ctx, csCred)
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Code != provider.CodeRateLimited || !pe.ReadLimit {
		t.Errorf("429: %v", err)
	}
}

func TestClaudeSessionsListMessages(t *testing.T) {
	ctx := context.Background()
	fd := csDriver(t, map[string]any{"claude-sessions:messages": map[string]any{"messages": []map[string]any{
		{"id": "u1", "role": "user", "text": "Fix the bug", "created_at": "2026-12-12T10:00:00Z"},
		{"id": "a1", "role": "assistant", "text": "On it.", "created_at": "2026-12-12T10:00:01Z", "truncated": true, "full_chars": 90000},
		{"id": "", "role": "assistant", "text": "no id"},
	}}})
	a := New(SiteClaudeCode, fd)
	page, err := a.ListMessages(ctx, csCred, provider.SessionRef{ExternalID: "cse_code1"}, provider.ListOptions{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 2 || page.Messages[0].Role != protocol.RoleUser || page.Messages[1].Role != protocol.RoleAssistant ||
		page.Messages[0].Blocks[0].Text != "Fix the bug" || page.Messages[0].CreateTimeMs != parseTimeMs("2026-12-12T10:00:00Z") ||
		!page.Messages[1].Blocks[0].Truncated || page.Messages[1].Blocks[0].FullChars != 90000 {
		t.Errorf("messages: %+v", page.Messages)
	}
	args := csArgs(t, fd.gotReqs[0].Script)
	if args["cse"] != "cse_code1" || args["sid"] != "session_code1" || args["limit"] != float64(50) || args["work"] != false {
		t.Errorf("ARGS %v", args)
	}
	s := fd.gotReqs[0].Script
	for _, want := range []string{"__csSessOf(ARGS.cse, ARGS.work)", "/events?limit=", "exclude_types=stream_event", "__fit("} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	// Another entry's session (or a gone one) is NOT_FOUND; a malformed id runs nothing.
	fd = csDriver(t, map[string]any{"claude-sessions:messages": map[string]any{"error": "http 404"}})
	if _, err := New(SiteClaudeWork, fd).ListMessages(ctx, csCred, provider.SessionRef{ExternalID: "cse_code1"}, provider.ListOptions{}); codeOf(err) != provider.CodeNotFound {
		t.Errorf("other entry's session: %v", err)
	}
	fd = csDriver(t, nil)
	for _, id := range []string{"", "main", "0f8e2b1c-1111-2222-3333-444455556666"} {
		if _, err := New(SiteClaudeWork, fd).ListMessages(ctx, csCred, provider.SessionRef{ExternalID: id}, provider.ListOptions{}); codeOf(err) != provider.CodeNotFound {
			t.Errorf("%q: %v", id, err)
		}
	}
	if len(fd.gotReqs) != 0 {
		t.Errorf("ran %d scripts", len(fd.gotReqs))
	}
}

func TestClaudeSessionsListModelsAndPick(t *testing.T) {
	fd := csDriver(t, map[string]any{"claude-sessions:models": csModels})
	cat, err := New(SiteClaudeCode, fd).ListModels(context.Background(), csCred)
	if err != nil {
		t.Fatal(err)
	}
	if cat.Current != "claude-fable-5-2" || len(cat.Models) != 4 || cat.Models[0].Name != "Opus 5.5" || !cat.Models[1].Current {
		t.Errorf("catalog %+v", cat)
	}
	for _, c := range []struct{ want, id string }{
		{"claude-opus-5-5", "claude-opus-5-5"},
		{"Opus 5.5", "claude-opus-5-5"},
		{"opus", "claude-opus-5-5"},
		{"haiku 5.5", "claude-haiku-5-5"},
	} {
		p, err := claudeSessPickModel(c.want, cat.Models)
		if err != nil || p.ID != c.id {
			t.Errorf("%q: %+v %v", c.want, p, err)
		}
	}
	for _, want := range []string{"5.5", "gpt-6", "claude"} {
		if _, err := claudeSessPickModel(want, cat.Models); codeOf(err) != provider.CodeModelUnavailable || provider.CauseOf(err) == "" {
			t.Errorf("%q: %v", want, err)
		}
	}
}

func TestClaudeSessionsSend(t *testing.T) {
	ctx := context.Background()
	ref := provider.SessionRef{ExternalID: "cse_code1"}
	fd := csDriver(t, map[string]any{"claude-sessions:models": csModels,
		"claude-sessions:send": map[string]any{"sent": true, "typed": true, "conv": "cse_code1", "id": "u9", "model": "claude-opus-5-5"}})
	a := New(SiteClaudeCode, fd)
	res, err := a.Send(ctx, csCred, ref, provider.Outgoing{Text: "  Run the tests  ", Model: "opus 5.5"}, provider.SendContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != provider.Sent || res.ExternalID != "u9" || res.Model != "claude-opus-5-5" {
		t.Errorf("result %+v", res)
	}
	sends := csScriptsWith(fd, "claude-sessions:send")
	if len(sends) != 1 {
		t.Fatalf("sends %d", len(sends))
	}
	args := csArgs(t, sends[0])
	m, _ := args["model"].(map[string]any)
	if args["mode"] != "send" || args["kind"] != "code" || args["cse"] != "cse_code1" || args["url"] != "https://claude.ai/code/cse_code1" ||
		args["text"] != "Run the tests" || m["id"] != "claude-opus-5-5" || m["name"] != "Opus 5.5" {
		t.Errorf("ARGS %v", args)
	}
	last := fd.gotReqs[len(fd.gotReqs)-1]
	if last.TimeoutMS != int(claudeSendTimeout/time.Millisecond) || last.Slot != "pac-claude" {
		t.Errorf("run %d ms in %q", last.TimeoutMS, last.Slot)
	}

	// A Cowork task's follow-up is typed into its chat page's composer.
	fd = csDriver(t, map[string]any{"claude-sessions:send": map[string]any{"sent": true, "typed": true, "conv": "cse_work1", "id": "u1", "model": "Fable 5.2 Medium"}})
	res, err = New(SiteClaudeWork, fd).Send(ctx, csCred, provider.SessionRef{ExternalID: "cse_work1"}, provider.Outgoing{Text: "go on"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.Model != "Fable 5.2 Medium" {
		t.Fatalf("work send %+v %v", res, err)
	}
	if args := csArgs(t, fd.gotReqs[0].Script); args["kind"] != "chat" || args["url"] != "https://claude.ai/cowork/cse_work1" || args["model"] != nil {
		t.Errorf("work ARGS %v", args)
	}

	for _, c := range []struct {
		name   string
		answer map[string]any
		code   string
		status provider.SendStatus
	}{
		{"auth", map[string]any{"error": "auth"}, provider.CodeAuthFailed, ""},
		{"auth after typing", map[string]any{"error": "auth", "typed": true}, provider.CodeAuthFailed, ""},
		{"gone", map[string]any{"error": "http 404"}, provider.CodeNotFound, ""},
		{"model", map[string]any{"error": "model unavailable", "cause": "picker shows Haiku 5.5"}, provider.CodeModelUnavailable, ""},
		{"busy", map[string]any{"error": "busy"}, provider.CodeBrowserBusy, ""},
		{"draft", map[string]any{"error": "draft"}, provider.CodeBrowserBusy, ""},
		{"no composer", map[string]any{"error": "no composer"}, provider.CodeUpstreamError, ""},
		{"not typed", map[string]any{"error": "not sent", "cause": "text not typed", "typed": true}, provider.CodeUpstreamError, ""},
		{"throttled", map[string]any{"error": "http 429"}, provider.CodeRateLimited, ""},
		{"not read back", map[string]any{"sent": false, "typed": true, "cause": "not read back"}, "", provider.Unconfirmed},
		{"page failed after typing", map[string]any{"error": "http 500", "typed": true}, "", provider.Unconfirmed},
	} {
		fd := csDriver(t, map[string]any{"claude-sessions:send": c.answer})
		res, err := New(SiteClaudeCode, fd).Send(ctx, csCred, ref, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		if c.code != "" {
			if codeOf(err) != c.code {
				t.Errorf("%s: %v (%+v)", c.name, err, res)
			}
			continue
		}
		if err != nil || res.Status != c.status {
			t.Errorf("%s: %+v %v", c.name, res, err)
		}
	}
	fd = csDriver(t, map[string]any{"claude-sessions:send": map[string]any{"error": "model unavailable", "cause": "picker shows Haiku 5.5"}})
	if _, err := New(SiteClaudeCode, fd).Send(ctx, csCred, ref, provider.Outgoing{Text: "hi"}, provider.SendContext{}); provider.CauseOf(err) != "picker shows Haiku 5.5" {
		t.Errorf("cause: %v", err)
	}

	// Refused before anything runs: no text, a bad session, a model the account does not offer.
	fd = csDriver(t, map[string]any{"claude-sessions:models": csModels})
	a = New(SiteClaudeCode, fd)
	if _, err := a.Send(ctx, csCred, ref, provider.Outgoing{Text: "  "}, provider.SendContext{}); err == nil {
		t.Error("empty text sent")
	}
	if _, err := a.Send(ctx, csCred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); codeOf(err) != provider.CodeNotFound {
		t.Errorf("bad id: %v", err)
	}
	if _, err := a.Send(ctx, csCred, ref, provider.Outgoing{Text: "hi", Model: "gpt-6"}, provider.SendContext{}); codeOf(err) != provider.CodeModelUnavailable {
		t.Errorf("unknown model: %v", err)
	}
	if n := len(csScriptsWith(fd, "claude-sessions:send")); n != 0 {
		t.Errorf("ran %d sends", n)
	}

	// A run that failed in the browser after it may have typed is unconfirmed, never retried.
	fd = &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { return RunResult{}, errors.New("upstream boom") }}
	res, err = New(SiteClaudeCode, fd).Send(ctx, csCred, ref, provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if err != nil || res.Status != provider.Unconfirmed {
		t.Errorf("run failed: %+v %v", res, err)
	}
}

func TestClaudeSessionsStartClaudeCode(t *testing.T) {
	ctx := context.Background()
	fd := csDriver(t, map[string]any{
		"claude-sessions:models": csModels,
		"claude-sessions:repos":  map[string]any{"repos": []string{"https://github.com/other/x", "https://github.com/O/R"}},
		"claude-sessions:send": map[string]any{"sent": true, "typed": true, "conv": "cse_new1", "id": "u1", "at": "2026-12-12T10:00:00Z",
			"model": "claude-opus-5-5", "repo": "Add repository: r", "branch": "Branch: dev"},
	})
	before := time.Now().UnixMilli()
	sess, res, err := New(SiteClaudeCode, fd).CreateSessionWithOptions(ctx, csCred, "Fix the flaky test\nin ci",
		provider.StartOptions{Model: "Opus 5.5", Repo: "https://github.com/o/r.git", Branch: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if sess.ExternalID != "cse_new1" || sess.Kind != protocol.KindTask || !sess.CanSend || sess.Title != "Fix the flaky test" ||
		sess.Ref["url"] != "https://claude.ai/code/cse_new1" || sess.Ref["model"] != "claude-opus-5-5" ||
		sess.Ref["repo"] != "https://github.com/o/r" || sess.Ref["branch"] != "dev" || sess.LastActivityMs < before {
		t.Errorf("session %+v", sess)
	}
	if res.Status != provider.Sent || res.ExternalID != "u1" || res.Model != "claude-opus-5-5" || len(res.Messages) != 1 ||
		res.Messages[0].Role != protocol.RoleUser || res.Messages[0].Blocks[0].Text != "Fix the flaky test\nin ci" ||
		res.Messages[0].CreateTimeMs != parseTimeMs("2026-12-12T10:00:00Z") {
		t.Errorf("result %+v", res)
	}
	sends := csScriptsWith(fd, "claude-sessions:send")
	if len(sends) != 1 {
		t.Fatalf("sends %d", len(sends))
	}
	args := csArgs(t, sends[0])
	if args["mode"] != "start" || args["kind"] != "code" || args["url"] != "https://claude.ai/code" || args["repo"] != "o/r" ||
		args["repoName"] != "r" || args["branch"] != "dev" || args["cse"] != "" {
		t.Errorf("ARGS %v", args)
	}

	// Without a repository asked for, the page's own is kept and reported.
	fd = csDriver(t, map[string]any{"claude-sessions:send": map[string]any{"sent": true, "typed": true, "conv": "cse_new2", "id": "u2",
		"model": "Haiku 5.5 Medium", "repo": "Add repository: ensemble", "branch": "Branch: main"}})
	sess, res, err = New(SiteClaudeCode, fd).CreateSessionWithOptions(ctx, csCred, "hello", provider.StartOptions{Title: "Mine"})
	if err != nil || sess.Title != "Mine" || sess.Ref["repo_shown"] != "Add repository: ensemble" || sess.Ref["branch"] != "main" ||
		sess.Ref["repo"] != "" || res.Model != "Haiku 5.5 Medium" {
		t.Errorf("kept repo: %+v %+v %v", sess, res, err)
	}

	for _, c := range []struct {
		name string
		opts provider.StartOptions
		send map[string]any
		code string
	}{
		{"unauthorized repo", provider.StartOptions{Repo: "someone/else"}, nil, provider.CodeTaskMode},
		{"invalid repo", provider.StartOptions{Repo: "https://gitlab.com/o/r"}, nil, provider.CodeTaskMode},
		{"invalid branch", provider.StartOptions{Branch: "a b"}, nil, provider.CodeTaskMode},
		{"unknown model", provider.StartOptions{Model: "gpt-6"}, nil, provider.CodeModelUnavailable},
		{"repo not shown", provider.StartOptions{}, map[string]any{"error": "repo unavailable", "cause": "repository chip shows Repo: Add repository"}, provider.CodeTaskMode},
		{"picker", provider.StartOptions{}, map[string]any{"error": "model unavailable", "cause": "picker shows Fable 5.2"}, provider.CodeModelUnavailable},
		{"no composer", provider.StartOptions{}, map[string]any{"error": "no composer"}, provider.CodeUpstreamError},
		{"auth", provider.StartOptions{}, map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{"no new session", provider.StartOptions{}, map[string]any{"sent": false, "typed": true, "cause": "no new session"}, provider.CodeStartUnconfirmed},
		{"not read back", provider.StartOptions{}, map[string]any{"sent": false, "typed": true, "conv": "cse_new3", "cause": "not read back"}, provider.CodeStartUnconfirmed},
		{"made-up id", provider.StartOptions{}, map[string]any{"sent": true, "typed": true, "conv": "local-1", "id": "u1"}, provider.CodeStartUnconfirmed},
		{"no message id", provider.StartOptions{}, map[string]any{"sent": true, "typed": true, "conv": "cse_new4"}, provider.CodeStartUnconfirmed},
		{"failed after typing", provider.StartOptions{}, map[string]any{"error": "http 500", "typed": true}, provider.CodeStartUnconfirmed},
	} {
		answers := map[string]any{"claude-sessions:models": csModels,
			"claude-sessions:repos": map[string]any{"repos": []string{"https://github.com/o/r"}}}
		if c.send != nil {
			answers["claude-sessions:send"] = c.send
		}
		fd := csDriver(t, answers)
		_, _, err := New(SiteClaudeCode, fd).CreateSessionWithOptions(ctx, csCred, "hi", c.opts)
		if codeOf(err) != c.code {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.send == nil && len(csScriptsWith(fd, "claude-sessions:send")) != 0 {
			t.Errorf("%s: typed anyway", c.name)
		}
	}
	if _, _, err := New(SiteClaudeCode, csDriver(t, nil)).CreateSessionWithOptions(ctx, csCred, " ", provider.StartOptions{}); err == nil {
		t.Error("empty start")
	}
}

func TestClaudeSessionsStartCoworkTask(t *testing.T) {
	ctx := context.Background()
	fd := csDriver(t, map[string]any{"claude-sessions:send": map[string]any{"sent": true, "typed": true, "conv": "cse_task1", "id": "u1",
		"model": "Fable 5.2 Medium"}})
	sess, res, err := New(SiteClaudeWork, fd).CreateSessionWithOptions(ctx, csCred, "Summarize my week", provider.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sess.ExternalID != "cse_task1" || sess.Ref["url"] != "https://claude.ai/cowork/cse_task1" || sess.Kind != protocol.KindTask ||
		res.Status != provider.Sent || res.ExternalID != "u1" {
		t.Errorf("%+v %+v", sess, res)
	}
	if args := csArgs(t, fd.gotReqs[0].Script); args["kind"] != "task" || args["url"] != "https://claude.ai/task/new" || args["work"] != true {
		t.Errorf("ARGS %v", args)
	}
	for _, c := range []struct {
		name string
		opts provider.StartOptions
		send map[string]any
		code string
	}{
		{"repo", provider.StartOptions{Repo: "o/r"}, nil, provider.CodeTaskMode},
		{"branch", provider.StartOptions{Branch: "main"}, nil, provider.CodeTaskMode},
		{"no task composer", provider.StartOptions{}, map[string]any{"error": "mode", "cause": "no task composer"}, provider.CodeTaskMode},
		{"no new task", provider.StartOptions{}, map[string]any{"sent": false, "typed": true, "cause": "no new session"}, provider.CodeStartUnconfirmed},
	} {
		answers := map[string]any{}
		if c.send != nil {
			answers["claude-sessions:send"] = c.send
		}
		fd := csDriver(t, answers)
		if _, _, err := New(SiteClaudeWork, fd).CreateSessionWithOptions(ctx, csCred, "hi", c.opts); codeOf(err) != c.code {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestClaudeSessionsFingerprint(t *testing.T) {
	fp := ComputeClaudeSessionsFingerprint("cse_a1b2c3", provider.ActionKindRunCommand, "rm -rf build  \r\n", "Bash", "Clean")
	if fp != ComputeClaudeSessionsFingerprint("cse_a1b2c3", "RUN_COMMAND", "rm -rf build", "Bash", "Clean") {
		t.Error("not deterministic over normalized fields")
	}
	if !strings.HasPrefix(fp, "ccs1_") || len(fp) != len("ccs1_")+32 {
		t.Errorf("format %q", fp)
	}
	for _, other := range []string{
		ComputeClaudeSessionsFingerprint("cse_zzzzzz", provider.ActionKindRunCommand, "rm -rf build", "Bash", "Clean"),
		ComputeClaudeSessionsFingerprint("cse_a1b2c3", provider.ActionKindRunCommand, "rm -rf dist", "Bash", "Clean"),
		ComputeClaudeSessionsFingerprint("cse_a1b2c3", provider.ActionKindConfirmAction, "rm -rf build", "Bash", "Clean"),
		ComputeClaudeSessionsFingerprint("cse_a1b2c3", provider.ActionKindRunCommand, "rm -rf build", "Bash", "Other"),
	} {
		if other == fp {
			t.Error("collision")
		}
	}
}

var csCard = map[string]any{"requestId": "req-1", "kind": "run_command", "title": "Bash", "command": "go test ./...", "prompt": "Run the tests"}

func TestClaudeSessionsReadPendingAction(t *testing.T) {
	ctx := context.Background()
	fd := csDriver(t, map[string]any{"claude-sessions:pending": map[string]any{"card": csCard}})
	got, err := New(SiteClaudeCode, fd).ReadPendingAction(ctx, csCred, provider.SessionRef{ExternalID: "cse_code1"})
	if err != nil || got == nil {
		t.Fatalf("%+v %v", got, err)
	}
	want := ComputeClaudeSessionsFingerprint("cse_code1", "run_command", "go test ./...", "Bash", "Run the tests")
	if got.SessionID != "cse_code1" || got.Kind != provider.ActionKindRunCommand || got.Command != "go test ./..." || got.Title != "Bash" ||
		got.Prompt != "Run the tests" || got.Fingerprint != want || got.Summary == "" || got.AllowLabel == "" || got.DenyLabel == "" {
		t.Errorf("card %+v", got)
	}
	if args := csArgs(t, fd.gotReqs[0].Script); args["cse"] != "cse_code1" || args["work"] != false {
		t.Errorf("ARGS %v", args)
	}
	fd = csDriver(t, map[string]any{"claude-sessions:pending": map[string]any{"card": map[string]any{"requestId": "req-2", "kind": "confirm_action",
		"title": "Edit", "prompt": `{"file_path":"a.go"}`}}})
	got, err = New(SiteClaudeWork, fd).ReadPendingAction(ctx, csCred, provider.SessionRef{ExternalID: "cse_work1"})
	if err != nil || got == nil || got.Kind != provider.ActionKindConfirmAction || got.Command != "" || got.Title != "Edit" {
		t.Errorf("confirm card %+v %v", got, err)
	}
	fd = csDriver(t, map[string]any{"claude-sessions:pending": map[string]any{"card": nil}})
	if got, err := New(SiteClaudeCode, fd).ReadPendingAction(ctx, csCred, provider.SessionRef{ExternalID: "cse_code1"}); err != nil || got != nil {
		t.Errorf("no card: %+v %v", got, err)
	}
	fd = csDriver(t, map[string]any{"claude-sessions:pending": map[string]any{"error": "http 404"}})
	if _, err := New(SiteClaudeCode, fd).ReadPendingAction(ctx, csCred, provider.SessionRef{ExternalID: "cse_work1"}); codeOf(err) != provider.CodeNotFound {
		t.Errorf("other entry's session: %v", err)
	}
	if _, err := New(SiteClaudeCode, csDriver(t, nil)).ReadPendingAction(ctx, csCred, provider.SessionRef{ExternalID: "main"}); codeOf(err) != provider.CodeNotFound {
		t.Errorf("bad id: %v", err)
	}
}

func TestClaudeSessionsResolvePendingAction(t *testing.T) {
	ctx := context.Background()
	ref := provider.SessionRef{ExternalID: "cse_code1"}
	fp := ComputeClaudeSessionsFingerprint("cse_code1", "run_command", "go test ./...", "Bash", "Run the tests")

	fd := csDriver(t, map[string]any{"claude-sessions:pending": map[string]any{"card": csCard},
		"claude-sessions:resolve": map[string]any{"resolved": true, "settled": true, "card": csCard}})
	res, err := New(SiteClaudeCode, fd).ResolvePendingAction(ctx, csCred, ref, "Allow", fp)
	if err != nil || !res.Resolved || !res.Settled || res.Decision != "allow" || res.Fingerprint != fp || res.Card == nil {
		t.Fatalf("%+v %v", res, err)
	}
	resolves := csScriptsWith(fd, "claude-sessions:resolve")
	if len(resolves) != 1 {
		t.Fatalf("resolves %d", len(resolves))
	}
	args := csArgs(t, resolves[0])
	if args["requestId"] != "req-1" || args["decision"] != "allow" || args["command"] != "go test ./..." || args["title"] != "Bash" ||
		args["prompt"] != "Run the tests" || args["kind"] != "run_command" || args["url"] != "https://claude.ai/code/cse_code1" {
		t.Errorf("ARGS %v", args)
	}
	if last := fd.gotReqs[len(fd.gotReqs)-1]; last.TimeoutMS != int(claudeSendTimeout/time.Millisecond) {
		t.Errorf("resolve ran as a read: %d ms", last.TimeoutMS)
	}

	changed := map[string]any{"requestId": "req-3", "kind": "run_command", "title": "Bash", "command": "rm -rf /", "prompt": ""}
	changedFP := ComputeClaudeSessionsFingerprint("cse_code1", "run_command", "rm -rf /", "Bash", "")
	for _, c := range []struct {
		name, decision, fp string
		pending            any
		resolve            map[string]any
		code               string
		current            string
		ranResolve         bool
	}{
		{"empty fingerprint", "allow", "", csCard, nil, provider.CodeFingerprintMismatch, "", false},
		{"no card", "allow", fp, nil, nil, provider.CodeNoPendingAction, "", false},
		{"changed before", "deny", fp, changed, nil, provider.CodeFingerprintMismatch, changedFP, false},
		{"changed in the page", "deny", fp, csCard, map[string]any{"error": "fingerprint mismatch", "card": changed}, provider.CodeFingerprintMismatch, changedFP, true},
		{"gone in the page", "allow", fp, csCard, map[string]any{"error": "no pending action"}, provider.CodeNoPendingAction, "", true},
		{"no buttons", "allow", fp, csCard, map[string]any{"error": "not sent", "cause": "no permission prompt on the page", "card": csCard}, provider.CodeUpstreamError, fp, true},
		{"signed out", "allow", fp, csCard, map[string]any{"error": "auth"}, provider.CodeAuthFailed, "", true},
		{"not clicked", "allow", fp, csCard, map[string]any{}, provider.CodeNoPendingAction, "", true},
	} {
		answers := map[string]any{"claude-sessions:pending": map[string]any{"card": c.pending}}
		if c.resolve != nil {
			answers["claude-sessions:resolve"] = c.resolve
		}
		fd := csDriver(t, answers)
		res, err := New(SiteClaudeCode, fd).ResolvePendingAction(ctx, csCred, ref, c.decision, c.fp)
		if codeOf(err) != c.code || res.Resolved {
			t.Errorf("%s: %+v %v", c.name, res, err)
		}
		if res.CurrentFingerprint != c.current {
			t.Errorf("%s: current %q, want %q", c.name, res.CurrentFingerprint, c.current)
		}
		if ran := len(csScriptsWith(fd, "claude-sessions:resolve")) > 0; ran != c.ranResolve {
			t.Errorf("%s: resolve ran %v", c.name, ran)
		}
	}
	if _, err := New(SiteClaudeCode, csDriver(t, nil)).ResolvePendingAction(ctx, csCred, ref, "option:1", fp); err == nil {
		t.Error("an option decision")
	}
	if _, err := New(SiteClaudeCode, csDriver(t, nil)).ResolvePendingAction(ctx, csCred, provider.SessionRef{ExternalID: "x"}, "allow", fp); codeOf(err) != provider.CodeNotFound {
		t.Errorf("bad id: %v", err)
	}
}

func TestClaudeSessionsClearUnread(t *testing.T) {
	ctx := context.Background()
	fd := csDriver(t, map[string]any{"claude-sessions:mark-read": map[string]any{}})
	if err := New(SiteClaudeWork, fd).ClearUnread(ctx, csCred, provider.SessionRef{ExternalID: "cse_work1"}); err != nil {
		t.Fatal(err)
	}
	if len(fd.gotReqs) != 1 {
		t.Fatalf("scripts %d", len(fd.gotReqs))
	}
	s := fd.gotReqs[0].Script
	if args := csArgs(t, s); args["sid"] != "session_work1" {
		t.Errorf("ARGS %v", args)
	}
	if !strings.Contains(s, `"/mark_read", { method: "POST", body: "{}" }`) || strings.Count(s, "__ccr(") != 1 {
		t.Errorf("not one mark_read request:\n%s", s)
	}
	fd = csDriver(t, map[string]any{"claude-sessions:mark-read": map[string]any{"error": "auth"}})
	if err := New(SiteClaudeCode, fd).ClearUnread(ctx, csCred, provider.SessionRef{ExternalID: "cse_code1"}); codeOf(err) != provider.CodeAuthFailed {
		t.Errorf("auth: %v", err)
	}
	fd = csDriver(t, nil)
	if err := New(SiteClaudeCode, fd).ClearUnread(ctx, csCred, provider.SessionRef{ExternalID: "main"}); err != nil || len(fd.gotReqs) != 0 {
		t.Errorf("bad id: %v, %d scripts", err, len(fd.gotReqs))
	}
}

// csAllScripts runs every claude_sessions call once and returns what each ran in the tab.
func csAllScripts(t *testing.T) map[string]string {
	t.Helper()
	ctx := context.Background()
	out := map[string]string{}
	for _, site := range []Site{SiteClaudeWork, SiteClaudeCode} {
		fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
			switch {
			case strings.Contains(req.Script, "// claude-sessions:models\n"):
				return hubOutput(t, csModels), nil
			case strings.Contains(req.Script, "// claude-sessions:repos\n"):
				return hubOutput(t, map[string]any{"repos": []string{"https://github.com/o/r"}}), nil
			case strings.Contains(req.Script, "// claude-sessions:pending\n"):
				return hubOutput(t, map[string]any{"card": csCard}), nil
			}
			return hubOutput(t, map[string]any{}), nil
		}}
		a := New(site, fd)
		ref := provider.SessionRef{ExternalID: "cse_a1b2c3"}
		a.Verify(ctx, csCred)
		a.ListSessions(ctx, csCred)
		a.ListMessages(ctx, csCred, ref, provider.ListOptions{})
		a.ListModels(ctx, csCred)
		a.ReadQuota(ctx, csCred)
		a.ClearUnread(ctx, csCred, ref)
		a.Send(ctx, csCred, ref, provider.Outgoing{Text: "it's \"quoted\" `tick` 100% \\ done\nline 2", Model: "opus 5.5"}, provider.SendContext{})
		opts := provider.StartOptions{Model: "Opus 5.5"}
		if site.Provider == "claude_code" {
			opts.Repo, opts.Branch = "o/r", "feature/x"
		}
		a.CreateSessionWithOptions(ctx, csCred, "start </script> 50%", opts)
		a.ReadPendingAction(ctx, csCred, ref)
		a.ResolvePendingAction(ctx, csCred, ref, "deny", ComputeClaudeSessionsFingerprint("cse_a1b2c3", "run_command", "go test ./...", "Bash", "Run the tests"))
		for i, r := range fd.gotReqs {
			name := site.Provider + "_" + string(rune('a'+i))
			for _, m := range []string{"send", "resolve", "pending", "list", "messages", "models", "repos", "mark-read"} {
				if strings.Contains(r.Script, "// claude-sessions:"+m+"\n") {
					name = site.Provider + "_" + m
				}
			}
			out[name] = r.Script
		}
	}
	for _, m := range []string{"send", "resolve", "pending", "list", "messages", "models", "repos", "mark-read"} {
		found := false
		for name := range out {
			if strings.HasSuffix(name, "_"+m) {
				found = true
			}
		}
		if !found {
			t.Errorf("no %s script ran", m)
		}
	}
	return out
}

func TestClaudeSessionsScriptsPassNodeCheck(t *testing.T) {
	for name, s := range csAllScripts(t) {
		checkNodeSyntax(t, name, "pac-claude", s)
	}
}

// The scripts never read a cookie or a token: every call is the page's own fetch with its credentials.
func TestClaudeSessionsScriptsCarryNoSecrets(t *testing.T) {
	for name, s := range csAllScripts(t) {
		low := strings.ToLower(s)
		for _, bad := range []string{"cookie", "accesstoken", "access_token", "authorization", "bearer"} {
			if strings.Contains(low, bad) {
				t.Errorf("%s mentions %q", name, bad)
			}
		}
	}
}

// Found on the live page (2026-12-12): claude.ai prepends its own context to a Cowork task as a user event wrapped in
// <system-reminder> tags, which is not the owner's message; and a new Claude Code session's address names it
// session_<id> as often as cse_<id>.
func TestClaudeSessionsLiveFindings(t *testing.T) {
	if !strings.Contains(claudeSessionsSendJS, `(?:cse|session)_([A-Za-z0-9]+)`) {
		t.Fatal("a new session's session_<id> address is not taken")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	evs := `[
	  {"event_id":"e1","event_type":"user","created_at":"2026-12-12T18:38:48Z","payload":{"uuid":"u0","message":{"role":"user","content":"<system-reminder>The user's timezone is America/Los_Angeles.</system-reminder>"}}},
	  {"event_id":"e2","event_type":"user","created_at":"2026-12-12T18:38:48Z","payload":{"uuid":"u1","message":{"role":"user","content":"回复 OK"}}},
	  {"event_id":"e3","event_type":"assistant","created_at":"2026-12-12T18:38:50Z","payload":{"uuid":"a1","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}}
	]`
	src := sitePrelude + claudePrelude + claudeSessionsJS + "\nconsole.log(JSON.stringify(__csMessages(" + evs + ")));\n"
	path := filepath.Join(t.TempDir(), "msgs.mjs")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var msgs []siteMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &msgs); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(msgs) != 2 || msgs[0].ID != "u1" || msgs[0].Text != "回复 OK" || msgs[1].Text != "OK" {
		t.Fatalf("messages = %+v", msgs)
	}
}
