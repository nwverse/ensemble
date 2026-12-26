package runtime

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

const toolCall = `<persona-tool-call>{"name":"mail_send","args":{}}</persona-tool-call>`

func (c *cloudEnv) lose(f cursortest.Fault) {
	c.srv.Fault(func(cursortest.Request) cursortest.Fault { return f })
}

// holdPost makes the next write wait at the server. arrived says it is there; release lets it go on with f.
func (c *cloudEnv) holdPost(f cursortest.Fault) (arrived <-chan struct{}, release func()) {
	at, free := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		if strings.HasSuffix(q.Path, "/cancel") || held.Swap(true) {
			return cursortest.Fault{}
		}
		close(at)
		<-free
		return f
	})
	release = sync.OnceFunc(func() { close(free) })
	c.t.Cleanup(release) // a test that fails must not leave the server held
	return at, release
}

func (c *cloudEnv) says(words string) {
	c.t.Helper()
	eventually(c.t, "the words "+words, func() bool {
		return slices.ContainsFunc(c.texts(), func(s string) bool { return strings.Contains(s, words) })
	})
}

func (c *cloudEnv) close() error {
	return c.p.Call(context.Background(), "session.close", map[string]any{"session_id": c.sid}, nil)
}

func (c *cloudEnv) state(r *cursortest.Run, want string) {
	c.t.Helper()
	eventually(c.t, "the run to be "+want, func() bool { return r.State() == want })
}

func (c *cloudEnv) ready(text string) {
	c.t.Helper()
	c.srv.Auto(func(string) string { return text })
	c.mustSend("zero")
	c.answered(text)
	c.srv.Auto(nil)
}

// Stop while the message is on its way, and its answer is lost.
func TestCloudStopWhileSendingAndTheAnswerIsLost(t *testing.T) {
	c := newCloudEnv(t)
	c.srv.Hide(true)
	arrived, release := c.holdPost(cursortest.Fault{Lose: true})
	sent := make(chan error, 1)
	go func() { sent <- c.send("hi") }()
	<-arrived
	if c.stopTurn() {
		t.Error("settled before anything was known")
	}
	release()
	<-sent
	c.says("没能确认云端已经停下")
	c.srv.Hide(false)
	if c.stopTurn() || c.srv.Latest().State() != "RUNNING" {
		t.Error("a run was taken for the start's and stopped")
	}
	c.writes(1)
}

// Stop when it is not known whether the message arrived.
func TestCloudStopWhenUnsure(t *testing.T) {
	c := newCloudEnv(t)
	c.srv.Hide(true)
	c.lose(cursortest.Fault{Lose: true})
	if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	c.srv.Fault(nil)
	if c.stopTurn() {
		t.Error("reported as stopped while the run may go on")
	}
	c.says("没能确认云端已经停下")
	c.srv.Hide(false)
	if c.stopTurn() || c.srv.Latest().State() != "RUNNING" {
		t.Error("a run was taken for the start's and stopped")
	}
	c.writes(1)
}

// Closing says when it cannot stop the run, closes all the same the second time, and goes on trying.
func TestCloudCloseIsNotSilent(t *testing.T) {
	for name, unsure := range map[string]bool{"cancel fails": false, "unsure": true} {
		for _, restart := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				c := newCloudEnv(t)
				if unsure {
					c.srv.Hide(true)
					c.lose(cursortest.Fault{Lose: true})
					_ = c.send("hi")
				} else {
					c.mustSend("hi")
					c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
				}
				if err := c.close(); err == nil || !strings.Contains(err.Error(), "再关闭一次") {
					t.Fatalf("first close: %v", err)
				}
				if err := c.close(); err != nil {
					t.Fatalf("it cannot be closed: %v", err)
				}
				if err := c.send("gone"); rpcCode(err) != "not_found" {
					t.Fatalf("still there: %v", err)
				}
				heal := func() { c.srv.Fault(nil); c.srv.Hide(false) }
				if restart {
					c.restart(heal)
				} else {
					heal()
				}
				if unsure { // no run is surely the start's: nothing is stopped for it, and its account is not said to be quiet
					if !cloudRunning(c.update(`"paused":true`)) || c.srv.Latest().State() != "RUNNING" {
						t.Errorf("the run is %s", c.srv.Latest().State())
					}
				} else {
					c.state(c.srv.Latest(), "CANCELLED")
				}
				if len(c.srv.Agents()) != 1 {
					t.Fatalf("agents = %v", c.srv.Agents())
				}
			})
		}
	}
}

// Closed while the message is on its way.
func TestCloudCloseWhileSending(t *testing.T) {
	c := newCloudEnv(t)
	arrived, release := c.holdPost(cursortest.Fault{})
	sent := make(chan error, 1)
	go func() { sent <- c.send("hi") }()
	<-arrived
	closed := make(chan error, 1)
	go func() { closed <- c.close() }()
	time.Sleep(50 * time.Millisecond)
	release()
	<-sent
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	c.state(c.srv.Latest(), "CANCELLED")
	c.writes(2)
}

// Ensemble quits in an orderly way while a request is on its way. Nothing in the saved
// state is touched here.
func TestCloudOrderlyExitWhileSending(t *testing.T) {
	for _, what := range []string{"first", "later", "tool result"} {
		for _, arrives := range []bool{true, false} {
			t.Run(what, func(t *testing.T) {
				c := newCloudEnv(t)
				want := 1
				switch what {
				case "later":
					c.ready("ok")
					want = 2
				case "tool result":
					c.node.mu.Lock()
					c.node.allow = true
					c.node.mu.Unlock()
					c.mustSend("mail")
					want = 2
				}
				arrived, release := c.holdPost(cursortest.Fault{Drop: !arrives})
				if what == "tool result" {
					c.srv.Latest().End("FINISHED", toolCall)
				} else {
					go func() { _ = c.send("hi") }()
				}
				<-arrived
				c.restart(func() { release(); c.srv.Fault(nil) })
				eventually(t, "the write", func() bool { return len(c.srv.Posts()) == want })
				switch {
				case arrives && what == "first": // the agent is there, but which run is the start's cannot be told
					c.failed("认不出它对应 Cursor 里的哪次运行")
				case what == "tool result":
					c.failed("可能已经执行")
				case what == "later":
					c.failed("没有重发")
				default:
					c.failed("不会再开一个")
				}
				c.writes(want)
			})
		}
	}
}

// A message nothing is known of stays unconfirmed, however often it comes again.
func TestCloudRetryOfALostMessageStaysUnconfirmed(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	c.lose(cursortest.Fault{Drop: true})
	if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	c.srv.Fault(nil)
	again := func(when string) {
		t.Helper()
		for i := range 3 {
			if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("%s, retry %d: %v", when, i+1, err)
			}
			if err := c.p.Call(t.Context(), "session.send_unseen", map[string]any{"session_id": c.sid, "text": "lost", "client_msg_id": "m-lost"}, nil); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("%s, Retry %d: %v", when, i+1, err)
			}
		}
	}
	again("at once")
	c.writes(2)
	c.srv.Auto(func(string) string { return "other answer" })
	c.mustSend("other")
	c.answered("other answer")
	again("after another message")
	c.writes(3)
	c.restart(nil)
	again("after a restart")
	c.writes(3)
	if err := c.send("other"); err != nil { // that one did arrive
		t.Error(err)
	}
	c.writes(3)
}

// The owner uses the same agent in Cursor. Those runs are neither shown nor stopped.
func TestCloudLeavesTheOwnersRunsAlone(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	mine := c.srv.Latest()
	c.srv.RejectKey(true)
	c.srv.CutStreams()
	c.failed("API Key 失效")
	c.srv.RejectKey(false)
	mine.End("FINISHED", "mine")
	theirs := c.srv.Outside(mine.Agent)
	if err := c.send("next"); rpcCode(err) != "busy" {
		t.Fatalf("err = %v", err)
	}
	c.says("text:mine")
	c.stopTurn()
	if theirs.State() != "RUNNING" {
		t.Error("stopped a run that is not Persona's")
	}
	theirs.End("FINISHED", "theirs")

	// One of theirs since the last message is not taken for a message that got lost.
	c.lose(cursortest.Fault{Drop: true})
	if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
		t.Errorf("err = %v", err)
	}
	c.srv.Fault(nil)
	if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
		t.Errorf("again: %v", err)
	}
	if got := c.texts(); slices.Contains(got, "text:theirs") {
		t.Errorf("shown as Persona's: %q", got)
	}
}

// plainChats holds cloud conversations and has no OnAccountOff.
type plainChats struct {
	ClubClient
	chatClient
}

// Consent taken back while a card is open: allowing it then runs nothing. bridge -account has no Fleet to disconnect it.
func TestCloudConsentWithdrawnWhileTheCardIsOpen(t *testing.T) {
	for _, alone := range []bool{false, true} {
		c := newCloudEnv(t)
		if alone {
			c.fleetEnv.stop()
			eventually(t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
			o := c.opts
			o.Client = plainChats{c.opts.Client, c.opts.Client.(chatClient)} // nothing says beforehand that it goes off
			o.AccountID, o.StatePath = c.acct.AccountID, filepath.Join(t.TempDir(), "state.json")
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); _ = New(o).Run(ctx) }()
			t.Cleanup(func() { cancel(); <-done })
			c.p = c.peer(c.acct)
			c.sid = c.start(c.p)
		}
		gate := make(chan struct{})
		c.node.mu.Lock()
		c.node.allow, c.node.gate = true, gate
		c.node.mu.Unlock()
		c.mustSend("mail")
		c.srv.Latest().End("FINISHED", toolCall)
		eventually(t, "the card", func() bool { return c.node.get(func() bool { return c.node.asks == 1 }) })
		off := false
		if _, err := c.space.UpdateAccount(t.Context(), protocol.UpdateAccountParams{AccountID: c.acct.AccountID, AssistantBackend: &off}); err != nil {
			t.Fatal(err)
		}
		close(gate)
		if alone {
			c.says("不再是主助手")
		} else {
			eventually(t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
		}
		if n := c.node.get(func() bool { return c.node.calls == 0 }); !n {
			t.Errorf("alone=%v: the tool ran", alone)
		}
		c.writes(1)
	}
}

// Started in a way that cannot hold cloud conversations (runtime against another process), with some saved.
func TestCloudConversationsWithoutAChatClient(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	c.fleetEnv.stop()
	eventually(t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
	o := NewFleet(c.opts).memberOptions(c.acct.AccountID)
	o.Client, o.setSessions = noChats{c.opts.Client}, nil
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = New(o).Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "the connection", func() bool {
		return c.node.get(func() bool {
			for _, p := range c.node.peers {
				c.p = p
			}
			return len(c.node.peers) == 1
		})
	})
	c.failed("启动方式")
	if err := c.send("more"); err == nil || !strings.Contains(err.Error(), "启动方式") {
		t.Errorf("send: %v", err)
	}
	if c.stopTurn() {
		t.Error("Stop was reported as done")
	}
	if err := c.close(); err == nil {
		t.Error("closed without a word")
	}
	if err := c.close(); err != nil {
		t.Errorf("cannot be closed: %v", err)
	}
	c.writes(1)
}

func TestCloudPausedAccountSendsNothing(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	id := c.srv.Agents()[0]
	paused := true
	if _, err := c.space.UpdateAccount(t.Context(), protocol.UpdateAccountParams{AccountID: c.acct.AccountID, Paused: &paused}); err != nil {
		t.Fatal(err)
	}
	dc := c.opts.Client.(*DirectClient)
	if _, err := dc.StartAssistantChat(t.Context(), c.acct.AccountID, "bc-00000000-0000-0000-0000-000000000001", chatText("x")); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("start: %v", err)
	}
	if _, err := dc.SendAssistantChat(t.Context(), c.acct.AccountID, id, chatText("x")); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("send: %v", err)
	}
	c.writes(1)
}

func chatText(s string) provider.ChatMessage { return provider.ChatMessage{Text: s} }
