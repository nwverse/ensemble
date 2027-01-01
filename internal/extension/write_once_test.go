package extension

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

func benchParams(id, tool string, args any) wire.ConnectorDoParams {
	raw, _ := json.Marshal(args)
	return wire.ConnectorDoParams{Contribution: Connector, Name: tool, Args: raw, RequestID: id, Track: "main",
		ConversationID: "conv_owner", OriginDeviceID: attendedOrigin}
}

// restart is a new run of the program on the same data: cards and answers kept in memory are gone.
func (b *cardBench) restart() { b.tools = &tools{club: b.club} }

func (b *cardBench) defaultModel(m string) {
	b.t.Helper()
	if _, err := b.space.UpdateAccount(context.Background(), protocol.UpdateAccountParams{AccountID: b.gemini, DefaultModel: &m}); err != nil {
		b.t.Fatal(err)
	}
}

// textWrites is a call of every write that sends a text.
func (b *cardBench) textWrites() map[string]benchCall {
	b.t.Helper()
	sess, _, err := b.space.Session(context.Background(), b.idle)
	if err != nil {
		b.t.Fatal(err)
	}
	snap, _ := textChoice(context.Background(), b.space, sess)
	if snap == nil {
		b.t.Fatal("no choice")
	}
	return map[string]benchCall{
		"发送":    {toolSend, map[string]any{"session_key": b.idle, "text": "继续", "mcp_repos": []string{"nwverse/ensemble"}}},
		"新开会话":  {toolStart, map[string]any{"account_id": b.gemini, "text": "新任务", "title": "登录页"}},
		"打断并发送": {toolInterrupt, map[string]any{"session_key": b.idle, "then": "换个方向"}},
		"选选项":   {toolActionResolve, resolveArgs(b.idle, "option:2", snap.Fingerprint)},
	}
}

type benchCall struct {
	tool string
	args map[string]any
}

// eachTextWrite runs f on a fresh bench for each of them.
func eachTextWrite(t *testing.T, f func(t *testing.T, b *cardBench, c benchCall)) {
	for _, name := range []string{"发送", "新开会话", "打断并发送", "选选项"} {
		t.Run(name, func(t *testing.T) {
			b := newCardBench(t)
			b.defaultModel("Carbon")
			f(t, b, b.textWrites()[name])
		})
	}
}

// No card on record, no send: never drawn, drawn before a restart, drawn more than half an hour ago.
func TestNoSendWithoutACardOnRecord(t *testing.T) {
	eachTextWrite(t, func(t *testing.T, b *cardBench, c benchCall) {
		refused := func(why string) {
			t.Helper()
			_, err := b.do(c.tool, c.args)
			if err == nil || !strings.Contains(err.Error(), "没有发送") || !strings.Contains(err.Error(), "请重新发起一次，让用户看新的批准卡") {
				t.Fatalf("%s: %v", why, err)
			}
			if got := b.sent(); len(got) != 0 {
				t.Fatalf("%s: sent %q", why, got)
			}
		}
		draw := func() {
			t.Helper()
			if _, err := b.describe(c.tool, c.args); err != nil {
				t.Fatal(err)
			}
		}
		refused("no card")
		draw()
		b.restart()
		refused("approved after a restart")
		draw()
		b.n += 31 // the bench's clock: a minute each
		refused("approved after 31 minutes")
		draw()
		if _, err := b.do(c.tool, c.args); err != nil || len(b.sent()) != 1 {
			t.Fatalf("a new card: %v, sent %q", err, b.sent())
		}
	})
}

// The same request again is answered as the first time and sends nothing more, in this run and after a restart.
func TestARepeatedRequestGetsTheFirstAnswer(t *testing.T) {
	eachTextWrite(t, func(t *testing.T, b *cardBench, c benchCall) {
		ctx := context.Background()
		if _, err := b.describe(c.tool, c.args); err != nil {
			t.Fatal(err)
		}
		p := benchParams("same-1", c.tool, c.args)
		first, err := b.tools.do(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, when := range []string{"at once", "after a restart"} {
			again, err := b.tools.do(ctx, p)
			if err != nil || strings.Contains(again.Text, "没有发送") {
				t.Fatalf("%s: %q %v", when, again.Text, err)
			}
			// What picking a choice says first is not kept over a restart; the outcome is.
			if again.Text != first.Text && !(c.tool == toolActionResolve && when != "at once" && strings.HasSuffix(first.Text, again.Text)) {
				t.Fatalf("%s: %q, first %q", when, again.Text, first.Text)
			}
			if got := b.sent(); len(got) != 1 {
				t.Fatalf("%s: sent %d times", when, len(got))
			}
			b.restart()
		}
		// The id does not vouch for anything else.
		other := map[string]any{}
		for k, v := range c.args {
			other[k] = v
		}
		switch c.tool {
		case toolSend, toolStart:
			other["text"] = "别的内容"
		case toolInterrupt:
			other["then"] = "别的内容"
		default:
			return // the arguments of a choice do not say its text
		}
		if _, err := b.tools.do(ctx, benchParams("same-1", c.tool, other)); err == nil || !strings.Contains(err.Error(), "内容不同") || len(b.sent()) != 1 {
			t.Fatalf("another text under the same id: %v", err)
		}
	})
}

// A repeat that comes while the first is still running waits for it.
func TestARepeatWaitsForTheFirst(t *testing.T) {
	var w writtenOnce
	p := benchParams("r", toolSend, map[string]any{"session_key": "k", "text": "x"})
	release, runs := make(chan struct{}), 0
	started := make(chan struct{})
	run := func() (wire.ConnectorCallResult, error) {
		runs++
		close(started)
		<-release
		return wire.ConnectorCallResult{Text: "已发出"}, nil
	}
	var wg sync.WaitGroup
	got := make([]string, 4)
	wg.Go(func() { r, _ := w.do(context.Background(), p, time.Now, run); got[0] = r.Text })
	<-started
	for i := 1; i < len(got); i++ {
		wg.Go(func() { r, _ := w.do(context.Background(), p, time.Now, run); got[i] = r.Text })
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.do(ctx, p, time.Now, run); err == nil || strings.Contains(err.Error(), "没有发送") {
		t.Fatalf("gone caller: %v", err)
	}
	close(release)
	wg.Wait()
	if runs != 1 || !slices.Equal(got, []string{"已发出", "已发出", "已发出", "已发出"}) {
		t.Fatalf("runs %d, answers %q", runs, got)
	}
	// Bounded, and a running one is never dropped.
	for i := range writtenMost + 50 {
		_, _ = w.do(context.Background(), benchParams("r"+string(rune(i+1000)), toolSend, map[string]any{}), time.Now, func() (wire.ConnectorCallResult, error) { return wire.ConnectorCallResult{}, nil })
	}
	if len(w.m) > writtenMost {
		t.Fatalf("%d answers kept", len(w.m))
	}
}

// A start cut off by a restart has an open receipt: the repeat must not say nothing was sent, nor start again.
func TestAnInterruptedStartIsNotStartedAgain(t *testing.T) {
	b := newCardBench(t)
	p := benchParams("cut-1", toolStart, map[string]any{"account_id": b.gemini, "text": "新任务"})
	if err := b.tools.noteStart(context.Background(), b.space, p); err != nil {
		t.Fatal(err)
	}
	b.restart()
	_, err := b.tools.do(context.Background(), p)
	if err == nil || strings.Contains(err.Error(), "没有发送") || !strings.Contains(err.Error(), "不要重新派活") || len(b.sent()) != 0 {
		t.Fatalf("%v, sent %q", err, b.sent())
	}
}

// The model on the card is the one asked for, also for an interrupt with then and for a picked choice.
func TestModelChangedAfterTheCard(t *testing.T) {
	eachTextWrite(t, func(t *testing.T, b *cardBench, c benchCall) {
		if d, err := b.describe(c.tool, c.args); err != nil || !strings.Contains(d.Preview.TargetName, "模型：Carbon") {
			t.Fatalf("%+v %v", d.Preview, err)
		}
		b.defaultModel("Hydrogen")
		if _, err := b.do(c.tool, c.args); err == nil || !strings.Contains(err.Error(), "不一样了") || len(b.sent()) != 0 {
			t.Fatalf("model changed: %v, sent %q", err, b.sent())
		}
		if d, err := b.describe(c.tool, c.args); err != nil || !strings.Contains(d.Preview.TargetName, "模型：Hydrogen") {
			t.Fatalf("%+v %v", d.Preview, err)
		}
		if _, err := b.do(c.tool, c.args); err != nil {
			t.Fatal(err)
		}
		b.agent.mu.Lock()
		defer b.agent.mu.Unlock()
		if !slices.Equal(b.agent.models, []string{"Hydrogen"}) {
			t.Fatalf("models %q", b.agent.models)
		}
	})
}

// Renaming the session is no reason to refuse: the message goes to the same one.
func TestRenamedSessionStillGetsTheMessage(t *testing.T) {
	b := newCardBench(t)
	ctx := context.Background()
	args := map[string]any{"session_key": b.idle, "text": "继续"}
	if _, err := b.describe(toolSend, args); err != nil {
		t.Fatal(err)
	}
	b.agent.mu.Lock()
	b.agent.sessions[1].Title = "改过的名字"
	b.agent.mu.Unlock()
	if err := b.space.SyncAccount(ctx, b.gemini); err != nil {
		t.Fatal(err)
	}
	if sess, _, _ := b.space.Session(ctx, b.idle); sess.Title != "改过的名字" {
		t.Fatalf("not renamed: %q", sess.Title)
	}
	if _, err := b.do(toolSend, args); err != nil || len(b.sent()) != 1 {
		t.Fatalf("%v, sent %q", err, b.sent())
	}
}

// Guarded auto-confirm still sends without a card: it describes the write first, like every way the hub lets one
// through, so it has its record and needs no exception. Its repeat gets the first answer although the credential is
// used up, and a credential does not outlive a restart.
func TestAutoConfirmStillSends(t *testing.T) {
	for _, level := range []core.Control{core.ControlAuto, core.ControlFollow} {
		t.Run(string(level), func(t *testing.T) {
			b := newCardBench(t)
			ctx := context.Background()
			setControl(t, b.club, b.gemini, level)
			calls := b.textWrites()
			delete(calls, "选选项") // never auto-confirmed
			if level == core.ControlFollow {
				delete(calls, "新开会话") // a lease is for one session
				if _, err := b.space.GrantFollowLease(ctx, protocol.GrantFollowLeaseParams{AccountID: b.gemini, SessionKey: b.idle, TTL: "2h", MaxTurns: 5}); err != nil {
					t.Fatal(err)
				}
			}
			approved := func(id string, c benchCall) wire.ConnectorDoParams {
				t.Helper()
				p := benchParams(id, c.tool, c.args)
				d, err := b.tools.describe(ctx, wire.ConnectorCallParams{Contribution: Connector, Name: c.tool, Args: p.Args, Track: "main",
					OriginDeviceID: attendedOrigin, ApprovalProtocol: autoConfirmProtocolV1})
				if err != nil || d.AutoConfirm == nil {
					t.Fatalf("%s: %+v %v", c.tool, d, err)
				}
				p.ApprovalMode, p.ApprovalToken = wire.ConnectorApprovalModeAutoConfirm, d.AutoConfirm.Token
				return p
			}
			n := 0
			for name, c := range calls {
				p := approved("auto-"+name, c)
				first, err := b.tools.do(ctx, p)
				n++
				if err != nil || len(b.sent()) != n {
					t.Fatalf("%s: %v, sent %d", name, err, len(b.sent()))
				}
				if again, err := b.tools.do(ctx, p); err != nil || again.Text != first.Text || len(b.sent()) != n {
					t.Fatalf("%s again: %q %v, sent %d", name, again.Text, err, len(b.sent()))
				}
			}
			p := approved("auto-restart", calls["发送"])
			b.restart()
			if _, err := b.tools.do(ctx, p); err == nil || len(b.sent()) != n {
				t.Fatalf("a credential from before the restart: %v", err)
			}
		})
	}
}
