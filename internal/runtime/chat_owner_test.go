package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

// lost is a conversation whose last message was lost, and whose owner then, later, began a run of their own in Cursor.
func lost(t *testing.T) (*cloudEnv, *cursortest.Run) {
	t.Helper()
	c := newCloudEnv(t)
	c.ready("ok")
	c.lose(cursortest.Fault{Drop: true})
	if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	c.srv.Fault(nil)
	c.srv.Advance(10 * time.Minute)
	return c, c.srv.Outside(c.srv.Agents()[0])
}

// A run the owner began after a message was lost is not that message's: it is not stopped, not shown, and does not make
// the message count as sent.
func TestCloudOwnersLaterRunIsNotTheLostMessage(t *testing.T) {
	check := func(t *testing.T, c *cloudEnv, theirs *cursortest.Run) {
		t.Helper()
		if theirs.State() != "RUNNING" {
			t.Error("the owner's run was stopped")
		}
		theirs.End("FINISHED", "theirs")
		if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
			t.Errorf("the lost message again: %v", err)
		}
		if got := strings.Join(c.texts(), "|"); strings.Contains(got, "theirs") {
			t.Errorf("the owner's run was shown: %s", got)
		}
	}
	t.Run("stop", func(t *testing.T) {
		c, theirs := lost(t)
		if c.stopTurn() {
			t.Error("reported as stopped")
		}
		check(t, c, theirs)
	})
	t.Run("retry", func(t *testing.T) {
		c, theirs := lost(t)
		if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
			t.Errorf("err = %v", err)
		}
		check(t, c, theirs)
	})
	t.Run("new message", func(t *testing.T) {
		c, theirs := lost(t)
		if err := c.send("new"); rpcCode(err) != "busy" {
			t.Errorf("err = %v", err)
		}
		check(t, c, theirs)
		c.srv.Auto(func(string) string { return "answer" })
		c.mustSend("new")
		c.answered("answer")
		check2 := strings.Join(c.texts(), "|")
		if strings.Contains(check2, "theirs") {
			t.Errorf("shown: %s", check2)
		}
	})
	t.Run("closed twice", func(t *testing.T) {
		c, theirs := lost(t)
		if err := c.close(); err == nil {
			t.Error("closed without a word")
		}
		if err := c.close(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond) // the background tries many times: the poll is 10 ms here
		if theirs.State() != "RUNNING" {
			t.Error("the owner's run was stopped in the background")
		}
		c.restart(nil)
		time.Sleep(200 * time.Millisecond)
		if theirs.State() != "RUNNING" {
			t.Error("the owner's run was stopped after a restart")
		}
	})
	t.Run("restart", func(t *testing.T) {
		c, theirs := lost(t)
		c.restart(nil)
		c.failed("没有重发")
		check(t, c, theirs)
	})
}

// Persona's run did arrive, and only its answer was lost. Nothing tells it from one its owner began, so it is not shown and
// the message stays unconfirmed: its owner is sent to Cursor. (It used to be taken for Persona's by when it began.)
func TestCloudLostAnswerOfAFollowUpStaysUnconfirmed(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	c.lose(cursortest.Fault{Lose: true})
	if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" || !strings.Contains(err.Error(), "请到 Cursor 里查看") {
		t.Fatal(err)
	}
	c.srv.Fault(nil)
	mine := c.srv.Latest()
	if err := c.send("next"); rpcCode(err) != "busy" { // the service says so: the agent has a run
		t.Errorf("err = %v", err)
	}
	c.says("认不出它对应 Cursor 里的哪次运行")
	mine.End("FINISHED", "mine")
	if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
		t.Errorf("err = %v", err)
	}
	if got := strings.Join(c.texts(), "|"); strings.Contains(got, "mine") {
		t.Errorf("conversation = %s", got)
	}
}

// Two runs right after the message was sent: which is its own cannot be told, so neither is touched.
func TestCloudTwoCandidatesStayUnconfirmed(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	c.lose(cursortest.Fault{Lose: true, Hide: true})
	_ = c.send("hi")
	c.srv.Fault(nil)
	c.srv.Latest().End("FINISHED", "one")
	two := c.srv.Outside(c.srv.Agents()[0])
	c.srv.Hide(false)
	if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
		t.Errorf("err = %v", err)
	}
	if c.stopTurn() || two.State() != "RUNNING" {
		t.Error("stopped one of two that could not be told apart")
	}
}

func (c *cloudEnv) update(patch string) protocol.Account {
	c.t.Helper()
	res, err := c.club.Call(c.t.Context(), core.DefaultSpace, protocol.MethodClubAccountsUpdate, []byte(`{"account_id":"`+c.acct.AccountID+`",`+patch+`}`))
	if err != nil {
		c.t.Fatal(err)
	}
	return res.(protocol.Account)
}

func (c *cloudEnv) gone() {
	c.t.Helper()
	eventually(c.t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
}

// Pausing an account or switching it off stops what runs in the cloud. When that fails it is said, and tried on in the
// background, while the account is off and after a restart too, also for a conversation that was closed.
func TestCloudAccountPausedOrSwitchedOff(t *testing.T) {
	for name, patch := range map[string][2]string{"paused": {`"paused":true`, `"paused":false`}, "off": {`"assistant_backend":false`, `"assistant_backend":true`}} {
		t.Run(name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.mustSend("hi")
			if a := c.update(patch[0]); cloudRunning(a) {
				t.Error("said to be running still")
			}
			c.gone()
			if got := c.srv.Latest().State(); got != "CANCELLED" {
				t.Fatalf("the run is %s", got)
			}
			c.update(patch[1])
			c.p = c.peer(c.acct)
			c.failed("暂停或关掉")
			c.srv.Auto(func(string) string { return "back" })
			c.mustSend("again")
			c.answered("back")
			if len(c.srv.Agents()) != 1 {
				t.Errorf("agents = %v", c.srv.Agents())
			}
		})
		for _, closed := range []bool{false, true} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, cannot be stopped, closed=%v restart=%v", name, closed, restart), func(t *testing.T) {
					c := newCloudEnv(t)
					c.mustSend("hi")
					c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
					if closed {
						_, _ = c.close(), c.close()
					}
					if a := c.update(patch[0]); !cloudRunning(a) {
						t.Error("nothing was said about the run")
					}
					c.gone()
					if restart {
						c.fleetEnv.stop()
						c.srv.Fault(nil)
						c.run()
					} else {
						c.srv.Fault(nil)
					}
					c.state(c.srv.Latest(), "CANCELLED")
				})
			}
		}
	}
}

func cloudRunning(a protocol.Account) bool {
	raw, _ := json.Marshal(a)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	on, _ := m["cloudRunning"].(bool)
	return on
}

// pressing calls then at the second change of the backing sessions: after a start got no answer, and before the request
// counts as dealt with.
type pressing struct {
	*DirectClient
	n    atomic.Int32
	then atomic.Pointer[func()]
}

func (p *pressing) SetAssistantSessions(ctx context.Context, keys []string) error {
	if f := p.then.Load(); f != nil && p.n.Add(1) == 2 {
		(*f)()
	}
	return p.DirectClient.SetAssistantSessions(ctx, keys)
}

// Stop pressed after a request returned, and before it was marked as dealt with, is not lost.
func TestCloudStopBetweenAnswerAndMark(t *testing.T) {
	c := newCloudEnv(t)
	c.fleetEnv.stop()
	c.gone()
	p := &pressing{DirectClient: c.opts.Client.(*DirectClient)}
	c.opts.Client = p
	c.run()
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	settled := make(chan bool, 1)
	press := func() {
		c.srv.Hide(false)
		c.srv.Fault(nil)
		settled <- c.stopTurn()
	}
	p.then.Store(&press)
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault { return cursortest.Fault{Lose: true, Hide: true} })
	_ = c.send("hi")
	if <-settled || c.srv.Latest().State() != "RUNNING" {
		t.Errorf("settled, or a run was taken for the start's: %s", c.srv.Latest().State())
	}
	c.says("没能确认云端已经停下")
}

// Ensemble quits while a tool that was allowed runs, or its result is on the way. It may have done its work, so its
// owner is not told to ask again.
func TestCloudExitAfterAToolStarted(t *testing.T) {
	for _, at := range []string{"card open", "tool running", "result lost"} {
		t.Run(at, func(t *testing.T) {
			c := newCloudEnv(t)
			c.node.mu.Lock()
			c.node.allow = true
			c.node.hold = at == "card open"
			c.node.toolHangs = at == "tool running"
			c.node.mu.Unlock()
			c.mustSend("mail")
			if at == "result lost" {
				c.lose(cursortest.Fault{Drop: true})
			}
			c.srv.Latest().End("FINISHED", toolCall)
			eventually(t, at, func() bool {
				return c.node.get(func() bool {
					return c.node.asks == 1 && (at == "card open" || c.node.calls == 1)
				})
			})
			if at == "result lost" {
				eventually(t, "the result", func() bool { return len(c.srv.Posts()) == 2 })
			}
			c.restart(func() { c.srv.Fault(nil) })
			if at == "card open" {
				c.failed("没有执行")
				return
			}
			if r := c.failed("可能已经执行"); !strings.Contains(r.TurnError, "先核对") || strings.Contains(r.TurnError, "再说一次") {
				t.Errorf("said: %s", r.TurnError)
			}
		})
	}
}

// A lost message is known however many followed it.
func TestCloudLostMessageIsNeverForgotten(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	c.lose(cursortest.Fault{Drop: true})
	_ = c.send("lost")
	c.srv.Fault(nil)
	c.srv.Auto(func(p string) string { return "re " + p[strings.LastIndex(p, "\n")+1:] })
	for i := range 230 {
		m := fmt.Sprintf("n%d", i)
		c.mustSend(m)
		c.answered("re " + m)
	}
	before := len(c.srv.Posts())
	if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
		t.Errorf("err = %v", err)
	}
	c.writes(before)
}

// With no room left to remember one more lost message, nothing more is sent.
func TestCloudFullListOfLostMessagesRefuses(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	c.fleetEnv.stop()
	c.gone()
	path := NewFleet(c.opts).memberOptions(c.acct.AccountID).StatePath
	saved, err := loadState(path)
	if err != nil || len(saved) != 1 {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	for i := range maxLostIDs {
		saved[0].Chat.Lost = append(saved[0].Chat.Lost, fmt.Sprintf("m-old%d", i))
	}
	if err := saveState(path, saved); err != nil {
		t.Fatal(err)
	}
	c.run()
	c.p = c.peer(c.acct)
	c.lose(cursortest.Fault{Drop: true})
	if err := c.send("last"); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	c.srv.Fault(nil)
	if err := c.send("new"); err == nil || !strings.Contains(err.Error(), "新建一个 Persona 对话") {
		t.Errorf("err = %v", err)
	}
	for _, m := range []string{"last", "old0"} {
		if err := c.send(m); rpcCode(err) != "send_unconfirmed" {
			t.Errorf("%s: %v", m, err)
		}
	}
	c.writes(2)
}
