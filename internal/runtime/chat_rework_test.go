package runtime

import (
	"encoding/base64"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

// These use only what the assistant had before the rework, so that they can be run against that version too.

func (c *cloudEnv) statePath() string {
	return NewFleet(c.opts).memberOptions(c.acct.AccountID).StatePath
}

// A follow-up that got no answer, and right after it, in any window there could be, the only new run of the agent, which
// its owner began in Cursor. Nothing Cursor says tells it from the follow-up's own, so it is not read, not shown, not
// stopped and does not make the follow-up count as delivered.
func TestCloudOnlyRunInTheWindowMayBeTheOwners(t *testing.T) {
	picture := map[string]any{"images": []any{map[string]any{"mime": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("picture"))}}}
	for kind, more := range map[string]map[string]any{"text": nil, "picture": picture} {
		lostNow := func(t *testing.T) (*cloudEnv, *cursortest.Run, func() error) {
			t.Helper()
			c := newCloudEnv(t)
			c.ready("ok")
			c.lose(cursortest.Fault{Drop: true})
			send := func() error { return c.say(c.p, c.sid, "lost", more) }
			if err := send(); rpcCode(err) != "send_unconfirmed" {
				t.Fatal(err)
			}
			c.srv.Fault(nil)
			return c, c.srv.Outside(c.srv.Agents()[0]), send // the clock is not moved
		}
		untouched := func(t *testing.T, c *cloudEnv, theirs *cursortest.Run) {
			t.Helper()
			if got := theirs.State(); got != "RUNNING" {
				t.Errorf("the owner's run is %s", got)
			}
			for _, r := range c.srv.Reads() {
				if strings.Contains(r, theirs.ID) {
					t.Errorf("the owner's run was read: %s", r)
					break
				}
			}
		}
		unclaimed := func(t *testing.T, c *cloudEnv, theirs *cursortest.Run, send func() error) {
			t.Helper()
			theirs.End("FINISHED", "theirs")
			if err := send(); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("the lost message counts as delivered: %v", err)
			}
			if got := strings.Join(c.texts(), "|"); strings.Contains(got, "theirs") {
				t.Errorf("the owner's run was shown: %s", got)
			}
		}
		t.Run(kind+"/retry", func(t *testing.T) {
			c, theirs, send := lostNow(t)
			if err := send(); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("err = %v", err)
			}
			untouched(t, c, theirs)
			unclaimed(t, c, theirs, send)
		})
		t.Run(kind+"/stop", func(t *testing.T) {
			c, theirs, send := lostNow(t)
			if c.stopTurn() {
				t.Error("reported as stopped")
			}
			untouched(t, c, theirs)
			unclaimed(t, c, theirs, send)
		})
		t.Run(kind+"/closed twice, background and restart", func(t *testing.T) {
			c, theirs, _ := lostNow(t)
			if err := c.close(); err == nil {
				t.Error("closed without a word")
			}
			if err := c.close(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				time.Sleep(100 * time.Millisecond) // only gives the background, which polls every 10 ms, the chance to do harm
				untouched(t, c, theirs)
				c.restart(nil)
			}
		})
		t.Run(kind+"/restart", func(t *testing.T) {
			c, theirs, send := lostNow(t)
			c.restart(nil)
			c.settled("the end", func(r SessionRow) bool { return r.TurnError != "" })
			untouched(t, c, theirs)
			unclaimed(t, c, theirs, send)
		})
		t.Run(kind+"/new message", func(t *testing.T) {
			c, theirs, send := lostNow(t)
			if err := c.send("new"); rpcCode(err) != "busy" {
				t.Errorf("err = %v", err)
			}
			untouched(t, c, theirs)
			unclaimed(t, c, theirs, send)
			c.srv.Auto(func(string) string { return "answer" })
			c.mustSend("new")
			c.answered("answer")
			if err := send(); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("after another message: %v", err)
			}
		})
		t.Run(kind+"/paused", func(t *testing.T) {
			c, theirs, _ := lostNow(t)
			if !cloudRunning(c.update(`"paused":true`)) {
				t.Error("said to have stopped")
			}
			c.gone()
			untouched(t, c, theirs)
		})
		t.Run(kind+"/removed", func(t *testing.T) {
			c, theirs, _ := lostNow(t)
			if !c.remove(true) {
				t.Error("said to have stopped")
			}
			untouched(t, c, theirs)
		})
		t.Run(kind+"/ends with a tool call", func(t *testing.T) {
			c, theirs, send := lostNow(t)
			c.node.mu.Lock()
			c.node.allow = true
			c.node.mu.Unlock()
			theirs.End("FINISHED", toolCall)
			_ = send()
			c.restart(nil)
			c.settled("the end", func(SessionRow) bool { return true })
			if c.node.get(func() bool { return c.node.asks+c.node.calls != 0 }) {
				t.Error("the owner's run could use a tool")
			}
			if got := strings.Join(c.texts(), "|"); strings.Contains(got, "它要求使用") {
				t.Errorf("the owner's run was read: %s", got)
			}
		})
	}
}

// Message A is on its way, Stop is pressed, and B follows at once. A's late end, whatever it is, must not touch B: B is
// refused until A and its stop are dealt with, and is then a turn like any other, which Stop reaches.
func TestCloudLateEndOfAStoppedRequestLeavesTheNextAlone(t *testing.T) {
	for _, how := range []string{"accepted", "answer lost", "never arrived", "refused"} {
		t.Run(how, func(t *testing.T) {
			c := newCloudEnv(t)
			c.ready("ok")
			// A's own run ends at once, so that the service would take B.
			c.srv.Auto(func(p string) string {
				if strings.HasSuffix(p, "A") {
					return "answer to A"
				}
				return ""
			})
			arrived, hold := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			t.Cleanup(release)
			var first atomic.Bool
			c.srv.Fault(func(cursortest.Request) cursortest.Fault {
				if first.Swap(true) {
					return cursortest.Fault{}
				}
				close(arrived)
				switch how {
				case "accepted", "answer lost":
					return cursortest.Fault{Hold: hold, Lose: how == "answer lost"}
				}
				<-hold
				return map[string]cursortest.Fault{"never arrived": {Drop: true}, "refused": {Status: 400, Code: "validation_error"}}[how]
			})
			sentA := make(chan error, 1)
			go func() { sentA <- c.send("A") }()
			<-arrived
			if c.stopTurn() {
				t.Error("settled while the request was on its way")
			}
			errB := c.send("B")
			if rpcCode(errB) != "busy" {
				t.Errorf("B while A was on its way: %v", errB)
			}
			if err := c.send("A"); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("A again while it was on its way: %v", err)
			}
			release()
			<-sentA // what A wrote back is written
			if errB != nil {
				eventually(t, "B to be taken", func() bool { return c.send("B") == nil })
			}
			b := c.srv.Latest()
			if b.State() != "RUNNING" {
				t.Fatalf("B's run is %s: A's end stopped it", b.State())
			}
			b.Write("B so far")
			if !c.stopTurn() {
				t.Error("Stop did not settle")
			}
			if b.State() != "CANCELLED" {
				t.Errorf("B's run is %s after Stop: A's end took its place", b.State())
			}
			n := 0
			for _, p := range c.srv.Posts() {
				if strings.HasSuffix(p.Text(), "A") || strings.HasSuffix(p.Text(), "B") {
					n++
				}
			}
			if n != 2 {
				t.Errorf("A and B were written %d times", n)
			}
		})
	}
}

// B while A's stop is on its way.
func TestCloudNewMessageWaitsForTheStop(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("A")
	a := c.srv.Latest()
	arrived, hold := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		if strings.HasSuffix(q.Path, "/cancel") {
			close(arrived)
			return cursortest.Fault{Hold: hold}
		}
		return cursortest.Fault{}
	})
	stopped := make(chan bool, 1)
	go func() { stopped <- c.stopTurn() }()
	<-arrived
	if err := c.send("B"); rpcCode(err) != "busy" {
		t.Errorf("B while A was being stopped: %v", err)
	}
	c.writes(2)
	release()
	if !<-stopped || a.State() != "CANCELLED" {
		t.Errorf("A's run is %s", a.State())
	}
	c.srv.Fault(nil)
	c.srv.Auto(func(string) string { return "re B" })
	c.mustSend("B")
	c.answered("re B")
}

// Ensemble quits after Stop, with A on its way.
func TestCloudRestartAfterAStoppedRequest(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	c.srv.Auto(func(string) string { return "answer" })
	arrived, hold := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	var first atomic.Bool
	c.srv.Fault(func(cursortest.Request) cursortest.Fault {
		if first.Swap(true) {
			return cursortest.Fault{}
		}
		close(arrived)
		return cursortest.Fault{Hold: hold}
	})
	go func() { _ = c.send("A") }()
	<-arrived
	c.stopTurn()
	c.restart(release)
	eventually(t, "B to be taken", func() bool { return c.send("B") == nil })
	c.settled("B's answer", func(SessionRow) bool { return strings.HasSuffix(strings.Join(c.texts(), "|"), "text:answer") })
	if err := c.send("A"); rpcCode(err) != "send_unconfirmed" {
		t.Errorf("A again: %v", err)
	}
	c.writes(3)
}

func (c *cloudEnv) toolTurn(running bool) {
	c.t.Helper()
	c.node.mu.Lock()
	c.node.allow, c.node.toolHangs, c.node.hold = true, true, !running
	c.node.mu.Unlock()
	c.mustSend("mail")
	c.srv.Latest().End("FINISHED", toolCall)
	eventually(c.t, "the tool", func() bool {
		return c.node.get(func() bool { return c.node.asks == 1 && (!running || c.node.calls == 1) })
	})
}

// Stop while a tool that was allowed runs says that it may have done its work, for good. One whose card is still open
// did nothing, and that is what is said.
func TestCloudStopWhileATool(t *testing.T) {
	t.Run("runs", func(t *testing.T) {
		c := newCloudEnv(t)
		c.toolTurn(true)
		c.stopTurn()
		c.says("可能已经执行")
		c.srv.Auto(func(string) string { return "next answer" })
		c.mustSend("next")
		c.answered("next answer")
		c.restart(nil)
		c.says("可能已经执行")
		if n := strings.Count(strings.Join(c.texts(), "|"), "可能已经执行"); n != 1 {
			t.Errorf("said %d times", n)
		}
	})
	t.Run("runs, and it cannot be saved", func(t *testing.T) {
		c := newCloudEnv(t)
		c.toolTurn(true)
		blocked := c.statePath() + ".tmp" // a directory where the file is written first
		if err := os.Mkdir(blocked, 0o700); err != nil {
			t.Fatal(err)
		}
		c.stopTurn()
		if err := os.Remove(blocked); err != nil {
			t.Fatal(err)
		}
		c.restart(nil) // what is left is what was saved before
		c.settled("the words", func(r SessionRow) bool {
			return strings.Contains(r.TurnError, "可能已经执行") || strings.Contains(strings.Join(c.texts(), "|"), "可能已经执行")
		})
		c.srv.Auto(func(string) string { return "next answer" })
		c.mustSend("next")
		c.answered("next answer")
		c.says("可能已经执行")
	})
	t.Run("waits for its card", func(t *testing.T) {
		c := newCloudEnv(t)
		c.toolTurn(false)
		c.stopTurn()
		c.says("还在等你确认，没有执行")
		if got := strings.Join(c.texts(), "|"); strings.Contains(got, "可能已经执行") {
			t.Errorf("conversation = %s", got)
		}
	})
}

// What cannot be known is not reported as stopped.
func TestCloudAccountOffWhenItIsNotKnown(t *testing.T) {
	for name, content := range map[string]string{"unreadable": "{ not json", "of another version": `{"version":99,"bindings":[]}`} {
		t.Run("state "+name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.mustSend("hi")
			c.restart(func() {
				if err := os.WriteFile(c.statePath(), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			})
			if !cloudRunning(c.update(`"paused":true`)) {
				t.Error("said to have stopped")
			}
			c.gone()
			if got := c.saved(); got != content {
				t.Errorf("what could not be read was written over: %s", got)
			}
			if !c.remove(false) {
				t.Error("said to have stopped when it was removed")
			}
		})
	}
	t.Run("state is never read", func(t *testing.T) {
		c := newCloudEnv(t)
		c.mustSend("hi")
		c.fleetEnv.stop()
		c.gone()
		b := New(NewFleet(c.opts).memberOptions(c.acct.AccountID))
		if stopped, done := b.accountOff(t.Context(), c.acct.AccountID); stopped {
			t.Error("said to have stopped")
		} else {
			done(false, false)
		}
	})
	t.Run("nobody to ask", func(t *testing.T) {
		c := newCloudEnv(t)
		c.mustSend("hi")
		c.fleetEnv.stop()
		if !cloudRunning(c.update(`"paused":true`)) {
			t.Error("said to have stopped")
		}
		if !c.remove(true) {
			t.Error("said to have stopped when it was removed")
		}
	})
}

// No alarm for an account that never had a cloud conversation, or cannot have one.
func TestCloudAccountOffRaisesNoFalseAlarm(t *testing.T) {
	srv := cursortest.New(t)
	c := &cloudEnv{srv: srv, fleetEnv: newFleetEnv(t, srv.Adapter(""), dotLike{newScriptedAsync("dots")})}
	dots := c.account("dots")
	c.set(dots, true)
	p := c.peer(dots)
	if err := c.say(p, c.start(p), "hi", nil); err != nil {
		t.Fatal(err)
	}
	var err error
	if c.acct, err = c.space.AddAccount(t.Context(), protocol.AddAccountParams{Provider: cursorcloud.Name, Credential: cursortest.Key}); err != nil {
		t.Fatal(err)
	}
	cursor := c.acct
	c.set(cursor, true)
	c.peer(cursor)
	c.fleetEnv.stop() // nobody to ask
	if cloudRunning(c.update(`"paused":true`)) || c.remove(true) {
		t.Error("alarm for a Cursor account without a conversation")
	}
	c.acct = dots
	if err := os.WriteFile(c.statePath(), []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.run()
	if cloudRunning(c.update(`"paused":true`)) || c.remove(true) {
		t.Error("alarm for an account that is not a cloud one")
	}
}

// The day in which a run is tried to be stopped begins when that was first asked for, not when the conversation was last
// used, and a restart does not begin it anew.
func TestCloudStoppingIsTriedForADay(t *testing.T) {
	c := newCloudEnv(t)
	var ahead atomic.Int64
	c.fleetEnv.stop()
	c.gone()
	c.opts.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	c.run()
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	c.mustSend("an old conversation")
	run := c.srv.Latest()
	ahead.Add(int64(72 * time.Hour))
	var cancels atomic.Int32
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		if !strings.HasSuffix(q.Path, "/cancel") {
			return cursortest.Fault{}
		}
		cancels.Add(1)
		return cursortest.Fault{Status: 500, Code: "internal_error"}
	})
	if !cloudRunning(c.update(`"paused":true`)) {
		t.Fatal("said to have stopped")
	}
	tried := func(what string) {
		t.Helper()
		n := cancels.Load()
		eventually(t, "more tries "+what, func() bool { return cancels.Load() >= n+3 })
	}
	tried("in an old conversation")
	c.fleetEnv.stop()
	ahead.Add(int64(24*time.Hour - time.Minute))
	c.run()
	tried("a minute before the day is over")
	c.fleetEnv.stop()
	ahead.Add(int64(time.Minute))
	n := cancels.Load()
	c.run()
	eventually(t, "the end of the tries", func() bool { return strings.Contains(c.saved(), "不再自动尝试") })
	if cancels.Load() != n || run.State() != "RUNNING" {
		t.Errorf("tried after the day was over: %d, run %s", cancels.Load()-n, run.State())
	}
}
