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

// chatgptConversations is /backend-api/conversations as the list script hands it on: chats, Work conversations
// (origin tpp, and flora, which the page also counts as Work) and a temporary chat.
var chatgptConversations = []map[string]any{
	{"id": "c-chat-1", "title": "解释一岁宝宝黏人", "origin": "", "update_time": "2026-12-03T16:29:59.470128Z"},
	{"id": "c-work-1", "title": "茂宜出发简报", "origin": "tpp", "update_time": "2026-09-19T04:29:32.732459Z"},
	{"id": "c-chat-2", "title": "", "origin": "", "update_time": "2026-12-02T10:00:00Z"},
	{"id": "c-work-2", "title": "PDF重排方案", "origin": "flora", "update_time": "2026-08-29T22:42:45Z"},
	{"id": "c-temp", "title": "temp", "origin": "", "temporary": true},
	{"id": "c-chat-1", "title": "dup", "origin": ""},
}

func chatgptDriver(t *testing.T, conv map[string]any) *fakeDriver {
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		switch {
		case strings.Contains(req.Script, "/backend-api/conversations?"):
			return hubOutput(t, map[string]any{"items": chatgptConversations}), nil
		case strings.Contains(req.Script, "__cgptThread(j).slice"):
			return hubOutput(t, conv), nil
		case strings.Contains(req.Script, "return { userId"):
			return hubOutput(t, map[string]any{"userId": "user-X", "accountId": "acc-1", "name": "Ada"}), nil
		}
		return RunResult{}, errors.New("unexpected script")
	}}
}

func TestChatGPTEntriesListOnlyTheirOwnConversations(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	ads := NewChatGPTGroup(chatgptDriver(t, nil))
	work, chat := ads[1], ads[2]

	acct, err := work.Verify(ctx, cred)
	if err != nil || acct.ExternalAccountID != "chatgpt_work:user-X:acc-1" || acct.Alias != "Ada" {
		t.Fatalf("work Verify = %+v, %v", acct, err)
	}
	if acct, err := chat.Verify(ctx, cred); err != nil || acct.ExternalAccountID != "chatgpt_chat:user-X:acc-1" {
		t.Fatalf("chat Verify = %+v, %v", acct, err)
	}

	ws, err := work.ListSessions(ctx, cred)
	if err != nil || len(ws) != 2 || ws[0].ExternalID != "c-work-1" || ws[1].ExternalID != "c-work-2" {
		t.Fatalf("work sessions = %+v, %v", ws, err)
	}
	for _, s := range ws {
		if s.Kind != protocol.KindTask || s.Ref["mode"] != "work" || !s.CanSend || s.Ref["url"] != "https://chatgpt.com/c/"+s.ExternalID {
			t.Fatalf("work session = %+v", s)
		}
	}
	cs, err := chat.ListSessions(ctx, cred)
	if err != nil || len(cs) != 2 || cs[0].ExternalID != "c-chat-1" || cs[1].ExternalID != "c-chat-2" {
		t.Fatalf("chat sessions = %+v, %v", cs, err)
	}
	if cs[0].Kind != protocol.KindMain || cs[1].Kind != protocol.KindSide || cs[1].Title != "ChatGPT 聊天" || cs[0].Ref["mode"] != "chat" ||
		cs[0].LastActivityMs != 1796315399470 {
		t.Fatalf("chat sessions = %+v", cs)
	}
	// Each asks the list for its own: Work only tpp, chat everything but tpp.
	var lists []string
	for _, r := range chatgptDriverReqs(ads) {
		if strings.Contains(r.Script, "/backend-api/conversations?") {
			lists = append(lists, r.Script)
		}
	}
	if len(lists) != 2 || !strings.Contains(lists[0], `"filter":"\u0026conversation_origin=tpp"`) ||
		!strings.Contains(lists[1], `"filter":"\u0026exclude_conversation_origin=tpp"`) {
		t.Fatalf("list filters: %d scripts", len(lists))
	}
}

func chatgptDriverReqs(ads []*Adapter) []RunRequest { return ads[0].driver.(*fakeDriver).gotReqs }

func TestChatGPTReadsItsConversationAndRefusesTheOtherModes(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	conv := map[string]any{"origin": "tpp", "messages": []map[string]any{
		{"id": "u1", "owner": true, "text": "回复 OK", "at": 1796380000000},
		{"id": "a1", "owner": false, "text": "OK", "at": 1796380005000},
		{"id": "a0", "owner": false, "text": "   ", "at": 1796380006000},
	}}
	ads := NewChatGPTGroup(chatgptDriver(t, conv))
	ref := provider.SessionRef{ExternalID: "c-work-1"}
	pg, err := ads[1].ListMessages(ctx, cred, ref, provider.ListOptions{Limit: 10})
	if err != nil || len(pg.Messages) != 2 {
		t.Fatalf("work read = %+v, %v", pg, err)
	}
	if m := pg.Messages[0]; m.Role != protocol.RoleUser || m.ExternalID != "u1" || m.CreateTimeMs != 1796380000000 || m.Position != m.CreateTimeMs {
		t.Fatalf("first = %+v", m)
	}
	if m := pg.Messages[1]; m.Role != protocol.RoleAssistant || m.Blocks[0].Text != "OK" {
		t.Fatalf("second = %+v", m)
	}
	// The chat entry does not read a Work conversation (nor Work a chat): it is not its session.
	if _, err := ads[2].ListMessages(ctx, cred, ref, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("chat reading a Work conversation: %v", err)
	}
	conv["origin"] = ""
	if _, err := ads[1].ListMessages(ctx, cred, ref, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("Work reading a chat: %v", err)
	}
	if _, err := ads[1].ListMessages(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("main: %v", err)
	}
}

func TestChatGPTStartRefusesWhatItCannotDoAsAsked(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	for _, tc := range []struct {
		name  string
		work  bool
		model string
		value any
		code  string
		kind  string
	}{
		{"unknown model", false, "7 Ultra", map[string]any{"error": "model unavailable", "cause": "unknown model"}, provider.CodeModelUnavailable, ""},
		{"picker shows another", true, "GPT-6.2 Sol", map[string]any{"error": "model unavailable", "cause": "picker shows gpt-6.2-astra-wm"}, provider.CodeModelUnavailable, ""},
		{"no mode switch", true, "", map[string]any{"error": "mode"}, provider.CodeTaskMode, ""},
		{"signed out", false, "", map[string]any{"error": "auth"}, provider.CodeAuthFailed, ""},
		{"nothing typed", false, "", map[string]any{"error": "not sent", "cause": "no composer"}, provider.CodeUpstreamError, ""},
		{"filed in the other mode", true, "", map[string]any{"sent": true, "conversation": "6b13aaaa-0000-83e8-0000-000000000001", "id": "u1", "origin": "", "originKnown": true}, provider.CodeTaskMode, ""},
		{"no conversation seen", true, "", map[string]any{"sent": false, "unknown": true, "cause": "no conversation"}, provider.CodeStartUnconfirmed, ""},
		{"not read back", false, "", map[string]any{"sent": false, "conversation": "6b13aaaa-0000-83e8-0000-000000000001"}, provider.CodeStartUnconfirmed, ""},
		{"work started", true, "GPT-6.2 Sol", map[string]any{"sent": true, "conversation": "6b13aaaa-0000-83e8-0000-000000000001", "id": "u1", "origin": "tpp", "originKnown": true, "model": "gpt-6.2-sol-wm"}, "", protocol.KindTask},
		{"chat started", false, "6 Pro", map[string]any{"sent": true, "conversation": "6b13aaaa-0000-83e8-0000-000000000001", "id": "u1", "origin": "", "originKnown": true, "model": "gpt-6-pro"}, "", protocol.KindSide},
	} {
		fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.value), nil }}
		site := SiteChatGPTChat
		if tc.work {
			site = SiteChatGPTWork
		}
		a := New(site, fd)
		sess, res, err := a.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: tc.model})
		if codeOf(err) != tc.code {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.code)
			continue
		}
		script := fd.gotReqs[0].Script
		var args struct {
			Mode, Conv, Model, Text string
		}
		line := script[strings.Index(script, "const ARGS0 = ")+len("const ARGS0 = "):]
		if err := json.Unmarshal([]byte(line[:strings.Index(line, ";\n")]), &args); err != nil {
			t.Fatalf("%s: args: %v", tc.name, err)
		}
		wantMode := "chat"
		if tc.work {
			wantMode = "work"
		}
		if args.Mode != wantMode || args.Conv != "" || args.Model != tc.model || args.Text != "回复 OK" {
			t.Errorf("%s: args %+v", tc.name, args)
		}
		if fd.gotReqs[0].Slot != "pac-dots" || fd.gotReqs[0].TimeoutMS != int(chatgptSendTimeout/time.Millisecond) {
			t.Errorf("%s: slot %q timeout %d", tc.name, fd.gotReqs[0].Slot, fd.gotReqs[0].TimeoutMS)
		}
		if tc.code != "" {
			continue
		}
		v := tc.value.(map[string]any)
		if sess.ExternalID != "6b13aaaa-0000-83e8-0000-000000000001" || sess.Kind != tc.kind || sess.Ref["model"] != v["model"] || sess.Ref["mode"] != wantMode ||
			sess.Ref["url"] != "https://chatgpt.com/c/6b13aaaa-0000-83e8-0000-000000000001" || sess.Title != "回复 OK" || !sess.CanSend {
			t.Errorf("%s: session %+v", tc.name, sess)
		}
		if res.Status != provider.Sent || res.ExternalID != "u1" || res.Model != v["model"] || len(res.Messages) != 1 || res.Messages[0].Role != protocol.RoleUser {
			t.Errorf("%s: result %+v", tc.name, res)
		}
	}
}

func TestChatGPTSend(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	ref := provider.SessionRef{ExternalID: "c-chat-1"}
	for _, tc := range []struct {
		value  any
		status provider.SendStatus
		id     string
		code   string
	}{
		{map[string]any{"sent": true, "id": "u9", "conversation": "c-chat-1", "model": "gpt-6-pro"}, provider.Sent, "u9", ""},
		{map[string]any{"sent": false, "conversation": "c-chat-1"}, provider.Unconfirmed, "", ""},
		{map[string]any{"error": "model unavailable"}, "", "", provider.CodeModelUnavailable},
		{map[string]any{"error": "auth"}, "", "", provider.CodeAuthFailed},
	} {
		fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.value), nil }}
		a := New(SiteChatGPTChat, fd)
		res, err := a.Send(ctx, cred, ref, provider.Outgoing{Text: "回复 OK", Model: "6 Pro"}, provider.SendContext{})
		if codeOf(err) != tc.code || res.Status != tc.status || res.ExternalID != tc.id {
			t.Errorf("%v: %+v, %v", tc.value, res, err)
		}
		if s := fd.gotReqs[0].Script; !strings.Contains(s, `"conv":"c-chat-1"`) || !strings.Contains(s, `"model":"6 Pro"`) {
			t.Errorf("%v: script args", tc.value)
		}
	}
	if _, err := New(SiteChatGPTChat, &fakeDriver{}).Send(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "x"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("send to main: %v", err)
	}
}

// One login's three entries share one tab: one slot, one lease (a send of one waits for another's), one recovery
// generation, and the tab is reported resident once.
func TestChatGPTGroupSharesOneTab(t *testing.T) {
	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{"items": []any{}}), nil }}
	ads := NewChatGPTGroup(fd)
	if len(ads) != 4 || ads[0].Name() != "dots" || ads[1].Name() != "chatgpt_work" || ads[2].Name() != "chatgpt_chat" ||
		ads[3].Name() != "chatgpt_codex" {
		t.Fatalf("group = %v", ads)
	}
	for _, a := range ads[1:] {
		if a.tabs != ads[0].tabs || a.slots != ads[0].slots {
			t.Fatal("the entries do not share the tab")
		}
	}
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	ctx := context.Background()
	for _, a := range ads {
		if _, err := a.ListSessions(ctx, cred); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range fd.gotReqs {
		if r.Slot != "pac-dots" {
			t.Fatalf("slot %q", r.Slot)
		}
		// Reads stay on whatever chatgpt.com page the tab shows: none reloads another's page (#46).
		if !strings.Contains(r.Script, `const __stay = new RegExp("^https://chatgpt\\.com/")`) {
			t.Fatalf("a read that does not stay on the page:\n%s", r.Script[:300])
		}
	}
	// A send of one entry holds the tab: another entry's send waits for it.
	c, k := ParseCredential(cred)
	_ = k
	_, key := ads[1].slotLeaseKey(c)
	l, err := ads[1].tabs.begin(ctx, key, false)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := ads[0].tabs.begin(waitCtx, key, false); err == nil {
		t.Fatal("a Dots send ran while a Work send held the tab")
	}
	ads[1].tabs.end(l, false, false)
	// Reported once, by the first entry only.
	later := time.Now().Add(time.Hour)
	n := 0
	for _, a := range ads {
		n += len(a.IdleTabs(later))
	}
	if n != 1 {
		t.Fatalf("the shared tab is reported %d times", n)
	}
	// Unpairing one entry does not forget the tab the others use.
	ads[2].ForgetCredential(cred)
	if len(ads[0].IdleTabs(later)) != 1 {
		t.Fatal("unpairing the chat entry dropped the shared tab")
	}
}

func TestChatGPTSiblings(t *testing.T) {
	ads := NewChatGPTGroup(&fakeDriver{})
	if got := strings.Join(ads[0].Siblings(), ","); got != "chatgpt_work,chatgpt_chat,chatgpt_codex" {
		t.Fatalf("dots siblings = %q", got)
	}
	if len(ads[1].Siblings()) != 0 || len(New(SiteGeminiTasks, nil).Siblings()) != 0 {
		t.Fatal("only Dots brings siblings")
	}
}

// __cgptThread, run in node on a conversation as /backend-api/conversation answers it: the thread only (not another
// branch), the owner's text and the final answer, no thoughts, tool calls, commentary or hidden turns.
func TestChatGPTThreadKeepsWhatAPersonReads(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	msg := func(id, parent, role, ct string, parts []any, extra map[string]any) map[string]any {
		m := map[string]any{"id": id, "author": map[string]any{"role": role}, "content": map[string]any{"content_type": ct, "parts": parts},
			"create_time": 1796380000.5, "status": "finished_successfully", "recipient": "all", "metadata": map[string]any{}}
		for k, v := range extra {
			m[k] = v
		}
		return map[string]any{"id": id, "parent": parent, "message": m}
	}
	conv := map[string]any{"current_node": "final", "mapping": map[string]any{
		"root":    map[string]any{"id": "root", "parent": nil},
		"sys":     msg("sys", "root", "system", "text", []any{""}, map[string]any{"metadata": map[string]any{"is_visually_hidden_from_conversation": true}}),
		"u1":      msg("u1", "sys", "user", "text", []any{"回复 OK"}, nil),
		"other":   msg("other", "u1", "assistant", "text", []any{"another branch"}, map[string]any{"channel": "final"}),
		"thought": msg("thought", "u1", "assistant", "thoughts", nil, nil),
		"comm":    msg("comm", "thought", "assistant", "text", []any{"我先看看"}, map[string]any{"channel": "commentary"}),
		"call":    msg("call", "comm", "assistant", "code", nil, map[string]any{"recipient": "api_tool.call_tool"}),
		"tool":    msg("tool", "call", "tool", "code", nil, nil),
		"final":   msg("final", "tool", "assistant", "text", []any{"OK"}, map[string]any{"channel": "final", "metadata": map[string]any{"model_slug": "gpt-6.2-sol-wm"}}),
	}}
	b, _ := json.Marshal(conv)
	src := chatgptThreadJS + "\nconsole.log(JSON.stringify(__cgptThread(" + string(b) + ")));\n"
	path := filepath.Join(t.TempDir(), "thread.js")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got []struct {
		ID    string `json:"id"`
		Owner bool   `json:"owner"`
		Text  string `json:"text"`
		At    int64  `json:"at"`
		Model string `json:"model"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if len(got) != 2 || got[0].ID != "u1" || !got[0].Owner || got[0].Text != "回复 OK" || got[0].At != 1796380000500 ||
		got[1].ID != "final" || got[1].Owner || got[1].Text != "OK" || got[1].Model != "gpt-6.2-sol-wm" {
		t.Fatalf("thread = %+v", got)
	}
}

func TestChatGPTScriptsPassNodeCheck(t *testing.T) {
	for _, mode := range []string{"work", "chat"} {
		checkNodeSyntax(t, "chatgpt start "+mode, "pac-dots", chatgptSendScript(mode, "", chatgptPick{Model: "GPT-6.2 Sol"}, "回复 OK", 1))
		checkNodeSyntax(t, "chatgpt start resolved "+mode, "pac-dots", chatgptSendScript(mode, "", chatgptPick{Model: "6 Pro", Slug: "gpt-6-pro", Names: []string{"6 Pro", "GPT-6 Pro"}}, "回复 OK", 1))
		checkNodeSyntax(t, "chatgpt start tool "+mode, "pac-dots", chatgptSendScript(mode, "", chatgptPick{Model: "Deep Research", Tool: chatgptToolResearch}, "回复 OK", 1))
		checkNodeSyntax(t, "chatgpt send "+mode, "pac-dots", chatgptSendScript(mode, "c-1", chatgptPick{}, "回复 OK", 1))
	}
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	// An answer without an error, so no read is marked to reload its page (the reload prefix is checked above).
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{}), nil }}
	for _, site := range []Site{SiteChatGPTWork, SiteChatGPTChat} {
		a := New(site, fd)
		_, _ = a.Verify(ctx, cred)
		_, _ = a.ListSessions(ctx, cred)
		_, _ = a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "c-1"}, provider.ListOptions{})
		_, _ = a.ListModels(ctx, cred)
		_, _ = a.ReadQuota(ctx, cred)
	}
	for i, r := range fd.gotReqs {
		checkNodeSyntax(t, "chatgpt read "+string(rune('a'+i)), r.Slot, r.Script)
	}
}

// codeOf is err's provider code, "" for no error.
func codeOf(err error) string {
	if err == nil {
		return ""
	}
	return provider.CodeOf(err)
}

// ChatGPT's conversation list is read at most every chatgptListEvery per entry; a 429 backs it off (10, 20, … 60 min)
// and meanwhile the entry answers what it knows, without an error. Without anything known it is a read's limit, never
// the account's quota.
func TestChatGPTListBacksOffItsThrottleAndKeepsItsLastList(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	limited := false
	lists := 0
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if !strings.Contains(req.Script, "/backend-api/conversations?") {
			return RunResult{}, errors.New("unexpected script")
		}
		if !strings.Contains(req.Script, `"list":true`) {
			return hubOutput(t, map[string]any{"items": []any{}}), nil
		}
		lists++
		if limited {
			return hubOutput(t, map[string]any{"items": []any{}, "listError": "http 429"}), nil
		}
		return hubOutput(t, map[string]any{"items": chatgptConversations}), nil
	}}
	t0 := time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC)
	now := t0
	ads := NewChatGPTGroup(fd)
	work := ads[1]
	work.SetClock(func() time.Time { return now })
	list := func(at time.Duration, wantLists int) {
		t.Helper()
		now = t0.Add(at)
		ss, err := work.ListSessions(ctx, cred)
		if err != nil || len(ss) != 2 {
			t.Fatalf("at %v: %d sessions, %v", at, len(ss), err)
		}
		if lists != wantLists {
			t.Fatalf("at %v: %d list reads, want %d", at, lists, wantLists)
		}
	}
	list(0, 1)
	list(5*time.Minute, 1) // within chatgptListEvery: what it knows
	limited = true
	list(11*time.Minute, 2) // throttled: what it knows, backoff 10 min
	list(20*time.Minute, 2) // backing off
	list(21*time.Minute, 3) // throttled again: backoff 20 min
	list(40*time.Minute, 3) // backing off
	limited = false
	list(41*time.Minute, 4) // read again, backoff cleared
	list(50*time.Minute, 4) // within chatgptListEvery
	list(51*time.Minute, 5)
	// The chat entry has its own list and its own backoff.
	chat := ads[2]
	if _, err := chat.ListSessions(ctx, cred); err != nil || lists != 6 {
		t.Fatalf("chat list: %v, %d reads", err, lists)
	}

	// Throttled with no list read yet: a read's limit, not the account's quota.
	_, err := New(SiteChatGPTChat, &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"items": []any{}, "listError": "http 429"}), nil
	}}).ListSessions(ctx, cred)
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Code != provider.CodeRateLimited || !pe.ReadLimit {
		t.Fatalf("first list throttled: %#v", err)
	}
	// Reads of a conversation and of the models throttled the same way are a read's limit too, as are Dots' reads.
	fresh := New(SiteChatGPTChat, &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"error": "http 429"}), nil
	}})
	ref := provider.SessionRef{ExternalID: "c-1", Ref: map[string]string{"room": "r"}}
	if _, err := fresh.ListMessages(ctx, cred, ref, provider.ListOptions{}); !errors.As(err, &pe) || !pe.ReadLimit {
		t.Fatalf("conversation read throttled: %#v", err)
	}
	if _, err := fresh.ListModels(ctx, cred); !errors.As(err, &pe) || !pe.ReadLimit {
		t.Fatalf("models read throttled: %#v", err)
	}
	dots := New(SiteDots, &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"error": "http 429"}), nil
	}})
	if _, err := dots.ListSessions(ctx, cred); !errors.As(err, &pe) || !pe.ReadLimit {
		t.Fatalf("Dots list throttled: %#v", err)
	}
	if _, err := dots.ListMessages(ctx, cred, ref, provider.ListOptions{}); !errors.As(err, &pe) || !pe.ReadLimit {
		t.Fatalf("Dots room throttled: %#v", err)
	}
	// The page never retries a 429 by itself: under the throttle a retry only keeps it saturated.
	if strings.Contains(dotsPrelude, "429") && strings.Contains(dotsPrelude, "setTimeout") {
		t.Fatal("the page retries a 429")
	}
}

// A Work start whose page shows the new conversation (its address, the send's answer or a new sidebar link) but whose
// message does not read back yet is sent, not unconfirmed, and the entry lists it at once, list throttled or not.
// The conversations the page's sidebar links to are learned too, each listed by its own entry.
func TestChatGPTKnowsWhatItStartedAndWhatTheSidebarShows(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, "const ARGS0 = ") {
			return hubOutput(t, map[string]any{"sent": true, "conversation": "6b12ef21-28c4-83e8-b983-2804bfd913ba", "via": "sidebar", "model": "gpt-6.2-sol-wm"}), nil
		}
		return hubOutput(t, map[string]any{"items": []any{}, "looked": []map[string]any{
			{"id": "c-side-work", "title": "侧栏工作", "origin": "tpp", "update_time": "2026-12-04T10:00:00Z"},
			{"id": "c-side-chat", "title": "侧栏聊天", "origin": "", "update_time": "2026-12-04T09:00:00Z"},
		}}), nil
	}}
	ads := NewChatGPTGroup(fd)
	work, chat := ads[1], ads[2]
	sess, res, err := work.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{})
	if err != nil || res.Status != provider.Sent || sess.ExternalID != "6b12ef21-28c4-83e8-b983-2804bfd913ba" || sess.Kind != protocol.KindTask || res.ExternalID != "" {
		t.Fatalf("start = %+v, %+v, %v", sess, res, err)
	}
	ws, err := work.ListSessions(ctx, cred)
	if err != nil || len(ws) != 2 || ws[0].ExternalID != "6b12ef21-28c4-83e8-b983-2804bfd913ba" || ws[0].Title != "回复 OK" || ws[1].ExternalID != "c-side-work" {
		t.Fatalf("work sessions = %+v, %v", ws, err)
	}
	cs, err := chat.ListSessions(ctx, cred)
	if err != nil || len(cs) != 1 || cs[0].ExternalID != "c-side-chat" {
		t.Fatalf("chat sessions = %+v, %v", cs, err)
	}
	// What is known is handed to the next read, so a sidebar conversation is looked up once.
	last := fd.gotReqs[len(fd.gotReqs)-1].Script
	if !strings.Contains(last, `"6b12ef21-28c4-83e8-b983-2804bfd913ba"`) || !strings.Contains(last, `"c-side-work"`) {
		t.Fatalf("the read does not hand on what is known")
	}
}

// A throttled read of a ChatGPT conversation (or a sidebar lookup) quiets the login's background reads for
// chatgptReadCooldown: they ask nothing meanwhile, answer what is known, and say a read's limit, not the account's.
func TestChatGPTReadsCoolDownAfterAThrottle(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	throttle := true
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, "__cgptThread(j).slice") {
			if throttle {
				return hubOutput(t, map[string]any{"error": "http 429"}), nil
			}
			return hubOutput(t, map[string]any{"origin": "tpp", "messages": []any{}}), nil
		}
		return hubOutput(t, map[string]any{"items": chatgptConversations}), nil
	}}
	t0 := time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)
	now := t0
	ads := NewChatGPTGroup(fd)
	ads[0].SetClock(func() time.Time { return now })
	work, chat := ads[1], ads[2]
	if _, err := work.ListSessions(ctx, cred); err != nil {
		t.Fatal(err)
	}
	ref := provider.SessionRef{ExternalID: "c-work-1"}
	var pe *provider.Error
	if _, err := work.ListMessages(ctx, cred, ref, provider.ListOptions{}); !errors.As(err, &pe) || !pe.ReadLimit {
		t.Fatalf("throttled read: %#v", err)
	}
	asked := len(fd.gotReqs)
	now = t0.Add(time.Minute)
	if _, err := work.ListMessages(ctx, cred, ref, provider.ListOptions{}); !errors.As(err, &pe) || !pe.ReadLimit {
		t.Fatalf("read while cooling: %#v", err)
	}
	if ss, err := chat.ListSessions(ctx, cred); err != nil || len(ss) != 2 {
		t.Fatalf("chat list while cooling: %d, %v", len(ss), err)
	}
	if len(fd.gotReqs) != asked {
		t.Fatalf("%d reads asked while cooling", len(fd.gotReqs)-asked)
	}
	throttle = false
	now = t0.Add(chatgptReadCooldown + time.Second)
	if _, err := work.ListMessages(ctx, cred, ref, provider.ListOptions{}); err != nil || len(fd.gotReqs) != asked+1 {
		t.Fatalf("read after cooling: %v, %d asked", err, len(fd.gotReqs)-asked)
	}
}

// ChatGPT's own conversations keep no unread mark the page exposes (#97): the Work and Chat entries report the service's
// unread as unknown (never 0, which would read as "read in ChatGPT") and never clear anything there, while Dots, the
// same login and tab, keeps its rooms' marks.
func TestChatGPTEntriesKeepNoPlatformUnread(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"items": chatgptConversations}), nil
	}}
	ads := NewChatGPTGroup(fd)
	if !provider.ReportsUnread(ads[0]) || !provider.CanClearUnread(ads[0]) {
		t.Fatal("Dots lost its unread support")
	}
	// Codex's tasks keep no unread mark either; its list is read over another protocol (chatgpt_codex_test.go).
	if c := ads[3]; provider.ReportsUnread(c) || provider.CanClearUnread(c) || provider.ReadingClearsUnread(c) {
		t.Fatalf("%s claims ChatGPT unread support", c.Name())
	}
	for _, a := range ads[1:3] {
		if provider.ReportsUnread(a) || provider.CanClearUnread(a) || provider.ReadingClearsUnread(a) {
			t.Fatalf("%s claims ChatGPT unread support", a.Name())
		}
		ss, err := a.ListSessions(ctx, cred)
		if err != nil || len(ss) == 0 {
			t.Fatalf("%s: %v", a.Name(), err)
		}
		for _, s := range ss {
			if s.UnreadKnown || s.Unread != 0 {
				t.Fatalf("%s: %s reports unread %d/%v", a.Name(), s.ExternalID, s.Unread, s.UnreadKnown)
			}
		}
		n := len(fd.gotReqs)
		if err := a.ClearUnread(ctx, cred, provider.SessionRef{ExternalID: ss[0].ExternalID}); err != nil || len(fd.gotReqs) != n {
			t.Fatalf("%s: ClearUnread ran a script (%v)", a.Name(), err)
		}
	}
}

// Chat mode first routes a new conversation to a placeholder address (/c/local-…) before ChatGPT names it: a start
// that only saw that is unconfirmed, never a session under the placeholder. The page's own id checks take only UUIDs.
func TestChatGPTStartNeverReturnsAPlaceholderID(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	for _, conv := range []string{"local-chatgpt", "local-1a2b3c4d", "6b12ef21", ""} {
		a := New(SiteChatGPTChat, &fakeDriver{answer: func(RunRequest) (RunResult, error) {
			return hubOutput(t, map[string]any{"sent": true, "conversation": conv, "via": "address", "model": "gpt-6-pro"}), nil
		}})
		sess, _, err := a.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6 Pro"})
		if codeOf(err) != provider.CodeStartUnconfirmed || sess.ExternalID != "" {
			t.Errorf("%q: %+v, %v", conv, sess, err)
		}
	}
	real := "6b1321b7-50a0-83e8-9a1a-ae8bd309ed3d"
	a := New(SiteChatGPTChat, &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"sent": true, "conversation": real, "id": "u1", "originKnown": true, "model": "gpt-6-pro"}), nil
	}})
	if sess, _, err := a.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6 Pro"}); err != nil || sess.ExternalID != real {
		t.Fatalf("real id: %+v, %v", sess, err)
	}
	// In the page: the address, the streamed conversation_id and the sidebar take a UUID only.
	if strings.Count(chatgptPageJS+chatgptSidebarJS, chatgptConvIDPattern) < 3 || strings.Contains(chatgptPageJS+chatgptSidebarJS, "[0-9A-Za-z-]{8,}") {
		t.Fatal("a page check still takes any id")
	}
}
