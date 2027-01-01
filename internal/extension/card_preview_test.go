package extension

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/drive"
	"github.com/nwverse/ensemble/internal/mcpgw"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

func (b *cardBench) sent() []string {
	b.agent.mu.Lock()
	defer b.agent.mu.Unlock()
	return slices.Clone(b.agent.texts)
}

// The card's body is the text the agent's service gets, to the character, with everything Ensemble adds.
func TestCardBodyIsTheTextThatIsSent(t *testing.T) {
	b := newCardBench(t)
	_, _, ref := b.snapshot()
	multi := "第一行：请修复登录页。\n\n  第二段缩进保留\n\t制表符\n- 列表 1 <b>不是 HTML</b> **也不是 Markdown**"
	chinese := strings.Repeat("这是一条很长的中文派活说明，里面写清楚要做什么。", 110) // over 2000 characters
	if utf8.RuneCountInString(chinese) < 2000 {
		t.Fatal("the long text is not long")
	}
	for _, c := range []struct {
		name, tool string
		args       map[string]any
		has        []string // what the body also holds
		target     []string
		subject    string
	}{
		{"短消息", toolSend, map[string]any{"session_key": b.idle, "text": "你好"}, nil, []string{"ada@example.com", "「历史任务」", "模型"}, ""},
		{"两头有空白", toolSend, map[string]any{"session_key": b.idle, "text": "  \n你好\n "}, nil, nil, ""},
		{"多行", toolSend, map[string]any{"session_key": b.idle, "text": multi, "model": "Carbon"}, nil, []string{"模型：Carbon"}, ""},
		{"2000 字以上中文", toolSend, map[string]any{"session_key": b.idle, "text": chinese}, nil, nil, ""},
		{"附仓库", toolSend, map[string]any{"session_key": b.idle, "text": multi, "mcp_repos": []string{"nwverse/ensemble", "nwverse/persona"}},
			[]string{"【远端 MCP 上下文】", "nwverse/ensemble", "nwverse/persona"}, nil, ""},
		{"附仓库和 Drive", toolSend, map[string]any{"session_key": b.idle, "text": multi, "mcp_repos": []string{"nwverse/ensemble"}, "drive_refs": []drive.Ref{ref}},
			[]string{"【远端 MCP 上下文】", drive.BundleName(ref.Snapshot)}, nil, ""},
		{"新开会话", toolStart, map[string]any{"account_id": b.gemini, "text": multi, "title": "登录页", "model": "Carbon"}, nil, []string{"ada@example.com", "模型：Carbon"}, "标题「登录页」"},
		{"新开会话附仓库和 Drive", toolStart, map[string]any{"account_id": b.gemini, "text": multi, "mcp_repos": []string{"nwverse/ensemble"}, "drive_refs": []drive.Ref{ref}},
			[]string{"【远端 MCP 上下文】", drive.BundleName(ref.Snapshot)}, nil, "新开一个会话"},
		{"打断并发新指令", toolInterrupt, map[string]any{"session_key": b.idle, "then": multi}, nil, []string{"「历史任务」"}, "当前这一轮"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, err := b.describe(c.tool, c.args)
			if err != nil {
				t.Fatal(err)
			}
			p := d.Preview
			if p == nil || p.Truncated || p.Operation == previewOpOperation || d.Summary != p.Body {
				t.Fatalf("preview %+v", p)
			}
			for _, w := range c.has {
				if !strings.Contains(p.Body, w) {
					t.Errorf("正文少了自动附带的 %q：\n%s", w, p.Body)
				}
			}
			for _, w := range c.target {
				if !strings.Contains(p.TargetName, w) {
					t.Errorf("收件信息 %q 少了 %q", p.TargetName, w)
				}
			}
			if !strings.Contains(p.Subject, c.subject) {
				t.Errorf("subject %q", p.Subject)
			}
			before := len(b.sent())
			if _, err := b.do(c.tool, c.args); err != nil {
				t.Fatal(err)
			}
			got := b.sent()
			if len(got) != before+1 || got[before] != p.Body {
				t.Fatalf("卡上是\n%q\n发出的是\n%q", p.Body, got[before:])
			}
		})
	}
}

// Picking a choice at the end of a reply sends its text: the card has that text, not only the label.
func TestChoiceCardShowsTheReplyItSends(t *testing.T) {
	b := newCardBench(t)
	sess, _, _ := b.space.Session(context.Background(), b.idle)
	snap, _ := textChoice(context.Background(), b.space, sess)
	args := resolveArgs(b.idle, "option:2", snap.Fingerprint)
	d, err := b.describe(toolActionResolve, args)
	if err != nil || d.Preview.Body != "只要蛋糕" || !strings.Contains(d.Preview.Subject, "第 2 项") {
		t.Fatalf("%+v %v", d.Preview, err)
	}
	if _, err := b.do(toolActionResolve, args); err != nil {
		t.Fatal(err)
	}
	if got := b.sent(); len(got) != 1 || got[0] != d.Preview.Body {
		t.Fatalf("sent %q", got)
	}
}

// A text that does not fit is refused before there is a card, in Chinese, with a length that does fit.
func TestTooLongTextIsRefusedBeforeTheCard(t *testing.T) {
	b := newCardBench(t)
	tail := map[string]any{"mcp_repos": []string{"nwverse/ensemble"}}
	with := func(tool, text string, more map[string]any) map[string]any {
		a := map[string]any{"session_key": b.idle, "text": text}
		switch tool {
		case toolStart:
			a = map[string]any{"account_id": b.gemini, "text": text}
		case toolInterrupt:
			a = map[string]any{"session_key": b.idle, "then": text}
		}
		for k, v := range more {
			a[k] = v
		}
		return a
	}
	for _, tool := range []string{toolSend, toolStart, toolInterrupt} {
		// Right at the limit it still goes, whole.
		at := strings.Repeat("长", maxCardRunes)
		d, err := b.describe(tool, with(tool, at, nil))
		if err != nil || d.Preview.Body != at || d.Preview.Truncated || d.Summary != at {
			t.Fatalf("%s at the limit: %v", tool, err)
		}
		for name, c := range map[string]struct {
			text string
			more map[string]any
		}{
			"超一个字":     {strings.Repeat("长", maxCardRunes+1), nil},
			"远超":       {strings.Repeat("长", 60000), nil},
			"表情占两个单位":  {strings.Repeat("🎂", protocol.MaxText/2+1), nil},
			"加上附带说明才超": {strings.Repeat("长", maxCardRunes-10), tail},
		} {
			if c.more != nil && tool == toolInterrupt {
				continue // interrupt takes no attachments
			}
			d, err := b.describe(tool, with(tool, c.text, c.more))
			if err == nil {
				t.Fatalf("%s %s: a card was raised (truncated=%v)", tool, name, d.Preview.Truncated)
			}
			msg := err.Error()
			for _, w := range []string{"没有弹出批准卡", "没有发送", "拆成几条", "缩短到"} {
				if !strings.Contains(msg, w) {
					t.Errorf("%s %s: %q 里没有 %q", tool, name, msg, w)
				}
			}
			if c.more != nil && !strings.Contains(msg, "自动附带") {
				t.Errorf("没说附带内容占了多少字：%s", msg)
			}
			if errors.Is(err, context.Canceled) || utf8.RuneCountInString(msg) > 600 {
				t.Errorf("the refusal quotes the text: %d characters", utf8.RuneCountInString(msg))
			}
			// The length it names does fit.
			_, rest, _ := strings.Cut(msg, "缩短到 ")
			num, _, _ := strings.Cut(rest, " 字")
			n, err := strconv.Atoi(num)
			if err != nil || n <= 0 {
				t.Fatalf("no length in %q", msg)
			}
			short := string([]rune(c.text)[:n])
			if _, err := b.describe(tool, with(tool, short, c.more)); err != nil {
				t.Errorf("%s %s：照提示缩短到 %d 字还是被拒：%v", tool, name, n, err)
			}
		}
	}
	if got := b.sent(); len(got) != 0 {
		t.Fatalf("something was sent: %d", len(got))
	}
}

func TestEmptyTextHasNoCard(t *testing.T) {
	b := newCardBench(t)
	for _, text := range []string{"", "  \n\t "} {
		for tool, args := range map[string]map[string]any{
			toolSend:      {"session_key": b.idle, "text": text},
			toolStart:     {"account_id": b.gemini, "text": text},
			toolInterrupt: {"session_key": b.idle, "then": text},
		} {
			if d, err := b.describe(tool, args); err == nil {
				t.Errorf("%s %q: %+v", tool, text, d.Preview)
			}
		}
	}
}

// Anything that is not a message says so and says what will be done, with the whole command.
func TestOperationCardsDoNotPoseAsMessages(t *testing.T) {
	b := newCardBench(t)
	messages := []string{"发送", "发送：多行、指定模型", "发送：附仓库清单", "发送：附 Drive 说明", "新开会话", "新开会话：附仓库和 Drive", "打断并发新指令", "回复末尾的选项"}
	for _, c := range b.everyCard() {
		var d wire.ConnectorDescribeResult
		if err := json.Unmarshal(c.Card, &d); err != nil {
			t.Fatal(err)
		}
		p := d.Preview
		if d.AutoConfirm != nil {
			t.Errorf("%s: an auto-confirm credential at the confirm level", c.Case)
		}
		if !slices.Equal(p.Attachments, []string{ownerOnlyNote}) {
			t.Errorf("%s: Persona could answer this card for the owner: %q", c.Case, p.Attachments)
		}
		if slices.Contains(messages, c.Case) {
			if p.Operation == previewOpOperation || strings.Contains(p.Body, operationHead) || p.TargetName == "" {
				t.Errorf("%s: %+v", c.Case, p)
			}
			continue
		}
		if p.Operation != previewOpOperation || !strings.HasPrefix(p.Body, operationHead+"\n将要做："+d.Action.Name) ||
			!strings.Contains(p.Body, strings.TrimSpace(d.Summary)) || p.TargetName != "" || p.Subject != "操作："+d.Action.Name {
			t.Errorf("%s: %+v", c.Case, p)
		}
		if strings.HasPrefix(c.Case, "页内确认") && !strings.Contains(p.Body, "命令正文：\n"+benchCommand+"\n") {
			t.Errorf("%s: 没有命令原文\n%s", c.Case, p.Body)
		}
	}
}

func TestLongCommandsAndProposals(t *testing.T) {
	b := newCardBench(t)
	setCard := func(c *provider.PendingAction) {
		b.agent.mu.Lock()
		defer b.agent.mu.Unlock()
		b.agent.card = c
	}
	long := strings.Repeat("echo 一段很长的命令 && ", 700) + "true" // under the limit
	setCard(cmdCard(long, "gcf1_long"))
	d, err := b.describe(toolActionResolve, resolveArgs(b.wait, "allow", "gcf1_long"))
	if err != nil || !strings.Contains(d.Preview.Body, long) {
		t.Fatalf("a long command is not whole on the card: %v", err)
	}
	huge := strings.Repeat("echo 一段很长的命令 && ", 2000) + "true"
	setCard(cmdCard(huge, "gcf1_huge"))
	if _, err = b.describe(toolActionResolve, resolveArgs(b.wait, "allow", "gcf1_huge")); err == nil ||
		!strings.Contains(err.Error(), "没有执行任何操作") || !strings.Contains(err.Error(), "decision=deny") {
		t.Fatalf("allow: %v", err)
	}
	// A no can always be given, and the card says the quote is not all of it.
	if d, err = b.describe(toolActionResolve, resolveArgs(b.wait, "deny", "gcf1_huge")); err != nil || !strings.Contains(d.Preview.Body, "以上是节选") {
		t.Fatalf("deny: %v", err)
	}
	// Words that were cut when the page was read: no yes without a command, a warning with one.
	words := strings.Repeat("字", 1000)
	setCard(&provider.PendingAction{SessionID: "t_wait", Kind: "confirm_action", Title: "Confirm", Prompt: words, Summary: "Confirm", Fingerprint: "gcf1_cut"})
	if _, err = b.describe(toolActionResolve, resolveArgs(b.wait, "allow", "gcf1_cut")); err == nil || !strings.Contains(err.Error(), "没能读全") {
		t.Fatalf("cut words: %v", err)
	}
	if _, err = b.describe(toolActionResolve, resolveArgs(b.wait, "deny", "gcf1_cut")); err != nil {
		t.Fatal(err)
	}
	withCommand := cmdCard("make", "gcf1_cut2")
	withCommand.Prompt = words
	setCard(withCommand)
	if d, err = b.describe(toolActionResolve, resolveArgs(b.wait, "allow", "gcf1_cut2")); err != nil || !strings.Contains(d.Preview.Body, "只读到了开头") {
		t.Fatalf("cut words beside a command: %v", err)
	}

	gh := func(decision string, p mcpgw.GHProposal) (wire.ConnectorDescribeResult, error) {
		return b.describe(toolGHResolve, map[string]any{"proposal_id": p.ProposalID, "decision": decision, "proposal_fingerprint": p.Fingerprint})
	}
	// Longer than the 1500 characters a notice quotes: the card has all of it.
	text := strings.Repeat("提案正文。", 1000) + "结尾"
	if d, err = gh("allow", b.propose(t, "long", text, "")); err != nil || !strings.Contains(d.Preview.Body, text) {
		t.Fatalf("proposal not whole: %v", err)
	}
	over := b.propose(t, "over", strings.Repeat("提案正文。", 4000), "")
	if _, err = gh("allow", over); err == nil || !strings.Contains(err.Error(), "没有弹出批准卡") {
		t.Fatalf("over: %v", err)
	}
	if d, err = gh("deny", over); err != nil || !strings.Contains(d.Preview.Body, "以上是节选") {
		t.Fatalf("deny over: %v", err)
	}
}

// What the owner saw is what goes out: when the model changed after the card, nothing does.
func TestSendRefusedWhenTheCardNoLongerMatches(t *testing.T) {
	b := newCardBench(t)
	ctx := context.Background()
	model := func(m string) {
		t.Helper()
		if _, err := b.space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: b.gemini, DefaultModel: &m}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{toolSend, map[string]any{"session_key": b.idle, "text": "继续"}},
		{toolStart, map[string]any{"account_id": b.gemini, "text": "继续"}},
	} {
		model("Carbon")
		if d, err := b.describe(c.tool, c.args); err != nil || !strings.Contains(d.Preview.TargetName, "模型：Carbon") {
			t.Fatalf("%+v %v", d.Preview, err)
		}
		model("Hydrogen")
		before := len(b.sent())
		for range 2 { // and not on a second try either
			if _, err := b.do(c.tool, c.args); err == nil || !strings.Contains(err.Error(), "没有发送") {
				t.Fatalf("%s: %v", c.tool, err)
			}
		}
		if len(b.sent()) != before {
			t.Fatal("sent")
		}
		// A new card, and it goes.
		if d, err := b.describe(c.tool, c.args); err != nil || !strings.Contains(d.Preview.TargetName, "模型：Hydrogen") {
			t.Fatalf("%+v %v", d.Preview, err)
		}
		if _, err := b.do(c.tool, c.args); err != nil {
			t.Fatal(err)
		}
		b.agent.mu.Lock()
		last := b.agent.models[len(b.agent.models)-1]
		b.agent.mu.Unlock()
		if len(b.sent()) != before+1 || last != "Hydrogen" {
			t.Fatalf("sent with %q", last)
		}
	}
}

// Only a card Ensemble issued a guarded auto-confirm credential for may go without the owner (the hub refuses the
// credential when the preview lists an attachment).
func TestOwnerOnlyUnlessAutoConfirmIsNegotiated(t *testing.T) {
	b := newCardBench(t)
	setControl(t, b.club, b.gemini, core.ControlAuto)
	raw, _ := json.Marshal(map[string]any{"session_key": b.idle, "text": "继续"})
	p := wire.ConnectorCallParams{Contribution: Connector, Name: toolSend, Args: raw, Track: "main", OriginDeviceID: attendedOrigin}
	d, err := b.tools.describe(context.Background(), p)
	if err != nil || d.AutoConfirm != nil || len(d.Preview.Attachments) != 1 {
		t.Fatalf("no policy on the hub: %+v %v", d, err)
	}
	p.ApprovalProtocol = autoConfirmProtocolV1
	if d, err = b.tools.describe(context.Background(), p); err != nil || d.AutoConfirm == nil || len(d.Preview.Attachments) != 0 || d.Preview.Body != "继续" {
		t.Fatalf("negotiated: %+v %v", d, err)
	}
}

func TestShownCards(t *testing.T) {
	var s shownCards
	now := time.Unix(1_800_000_000, 0)
	a, b := shownDigest("x", ""), shownDigest("y", "")
	if shownKey("t", json.RawMessage(`{"a":1,"b":"中"}`)) != shownKey("t", json.RawMessage(` {"b":"中", "a":1}`)) ||
		shownKey("t", json.RawMessage(`{"a":1}`)) == shownKey("u", json.RawMessage(`{"a":1}`)) {
		t.Fatal("key")
	}
	k := shownKey("t", nil)
	take := func(d [32]byte, at time.Time) bool {
		_, err := s.take(k, d, at)
		if err != nil && (!strings.Contains(err.Error(), "没有发送") || !strings.Contains(err.Error(), showAgain)) {
			t.Errorf("refusal: %v", err)
		}
		return err == nil
	}
	if take(a, now) {
		t.Fatal("nothing was shown")
	}
	// Two cards of the same call that say different things: which one was allowed is not known.
	s.show(k, a, "", now)
	s.show(k, b, "", now)
	if take(b, now) || take(b, now) {
		t.Fatal("two different cards")
	}
	s.show(k, b, "", now)
	s.show(k, b, "", now)
	if !take(b, now) || !take(b, now) || take(b, now) || len(s.m) != 0 {
		t.Fatal("two equal cards")
	}
	s.show(k, b, "", now)
	if take(b, now.Add(shownCardTTL+time.Second)) {
		t.Fatal("an old card still counts")
	}
	s.show(k, b, "", now)
	if !take(b, now.Add(shownCardTTL)) {
		t.Fatal("the limit itself")
	}
	// The verify tag: one for the cards waiting, used up by one launch.
	n := 0
	fresh := func() string { n++; return "tag" + strconv.Itoa(n) }
	if s.tagFor(k, now, fresh) != "tag1" {
		t.Fatal("tag")
	}
	s.show(k, a, "tag1", now)
	if s.tagFor(k, now, fresh) != "tag1" {
		t.Fatal("tag reuse")
	}
	if tag, err := s.take(k, a, now); err != nil || tag != "tag1" || take(a, now) || s.tagFor(k, now, fresh) != "tag2" {
		t.Fatalf("tag %q %v", tag, err)
	}
}

// Providers that wrap the text say so on the card.
func TestShowOutgoing(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(named{"groq"}), FollowUps: []time.Duration{}, WatchLimit: -1})
	t.Cleanup(club.Close)
	space, err := club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	if text, note := space.ShowOutgoing("groq", "你好", "", false); text != "你好" || note != "" {
		t.Fatalf("%q %q", text, note)
	}
	if text, note := space.ShowOutgoing("没有这个", "你好", "", false); text != "你好" || note != "" {
		t.Fatalf("%q %q", text, note)
	}
}
