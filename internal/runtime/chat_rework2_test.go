package runtime

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

// Like chat_rework_test.go, these use only what the version before had.

// oldState makes the saved conversation one of an earlier draft: nothing says where its run id came from.
func (c *cloudEnv) oldState(change func(chat map[string]any)) {
	c.t.Helper()
	raw, err := os.ReadFile(c.statePath())
	if err != nil {
		c.t.Fatal(err)
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		c.t.Fatal(err)
	}
	chat := env["bindings"].([]any)[0].(map[string]any)["chat"].(map[string]any)
	delete(chat, "req")
	delete(chat, "format")
	change(chat)
	if raw, err = json.Marshal(env); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(c.statePath(), raw, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cloudEnv) leftAlone(r *cursortest.Run) {
	c.t.Helper()
	if got := r.State(); got != "RUNNING" {
		c.t.Errorf("the owner's run is %s", got)
	}
	if slices.ContainsFunc(c.srv.Reads(), func(p string) bool { return strings.Contains(p, r.ID) }) {
		c.t.Error("the owner's run was read")
	}
}

// An earlier draft took a run for a message's own by its time. What it saved may name the owner's run.
func TestCloudOldStateNamesNoRun(t *testing.T) {
	old := func(t *testing.T) (*cloudEnv, *cursortest.Run) {
		c := newCloudEnv(t)
		c.ready("ok")
		c.srv.Auto(func(string) string { return "ok" })
		c.mustSend("hi")
		c.settled("the answer", func(SessionRow) bool { return len(c.srv.Posts()) == 2 })
		c.srv.Auto(nil)
		theirs := c.srv.Outside(c.srv.Agents()[0])
		c.restart(func() {
			c.oldState(func(chat map[string]any) { chat["run_id"], chat["awaiting"] = theirs.ID, true })
		})
		return c, theirs
	}
	t.Run("restart, retry, new message", func(t *testing.T) {
		c, theirs := old(t)
		c.settled("the words", func(r SessionRow) bool { return strings.Contains(r.TurnError, "请到 Cursor 里查看") })
		if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
			t.Errorf("retry: %v", err)
		}
		c.writes(2)
		if err := c.send("new"); rpcCode(err) != "busy" {
			t.Errorf("new message: %v", err)
		}
		c.leftAlone(theirs)
		theirs.End("FINISHED", "theirs")
		c.srv.Auto(func(string) string { return "answer" })
		c.mustSend("new")
		c.answered("answer")
		if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
			t.Errorf("retry after another message: %v", err)
		}
		if got := strings.Join(c.texts(), "|"); strings.Contains(got, "theirs") {
			t.Errorf("conversation = %s", got)
		}
	})
	t.Run("stop and close twice", func(t *testing.T) {
		c, theirs := old(t)
		if c.stopTurn() {
			t.Error("said to have stopped")
		}
		if err := c.close(); err == nil {
			t.Error("closed without a word")
		}
		if err := c.close(); err != nil {
			t.Fatal(err)
		}
		c.restart(nil)
		if !cloudRunning(c.update(`"paused":true`)) {
			t.Error("said to have stopped")
		}
		c.leftAlone(theirs)
	})
	t.Run("switched off", func(t *testing.T) {
		c, theirs := old(t)
		if !cloudRunning(c.update(`"assistant_backend":false`)) {
			t.Error("said to have stopped")
		}
		c.gone()
		c.leftAlone(theirs)
	})
	t.Run("tool", func(t *testing.T) {
		c := newCloudEnv(t)
		c.ready("ok")
		c.restart(func() { c.oldState(func(chat map[string]any) { chat["tool"] = "mail_send" }) })
		c.failed("可能已经执行")
	})
	t.Run("every message is known", func(t *testing.T) {
		c := newCloudEnv(t)
		c.ready("ok")
		c.srv.Auto(func(p string) string { return "re " + p[strings.LastIndex(p, "\n")+1:] })
		for _, m := range []string{"first", "second", "third"} {
			c.mustSend(m)
			c.answered("re " + m)
		}
		c.restart(func() { c.oldState(func(map[string]any) {}) })
		for _, m := range []string{"first", "second", "third"} {
			if err := c.send(m); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("%s again: %v", m, err)
			}
		}
		c.writes(4)
	})
	t.Run("a record of now", func(t *testing.T) {
		c := newCloudEnv(t)
		c.mustSend("hi")
		c.restart(nil)
		c.srv.Latest().End("FINISHED", "read on")
		c.answered("read on")
	})
}

// The start's answer was lost, and its owner began a run in the same agent. That the agent is there proves the agent, not
// which run the start began: an agent can be without one. So no order, time or number of runs makes one its own.
func TestCloudLostStartTakesNoRun(t *testing.T) {
	first := func(l []string) []string { return l[len(l)-1:] }
	for name, list := range map[string]func([]string) ([]string, string){
		"newest first": nil,
		"oldest first": func(l []string) ([]string, string) { slices.Reverse(l); return l, "" },
		"at one time":  func(l []string) ([]string, string) { slices.Reverse(l); return l, "" },
		"own missing":  func(l []string) ([]string, string) { return l[:1], "" },
		"in pages":     func(l []string) ([]string, string) { return first(l), "more" },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.lose(cursortest.Fault{Lose: true, Hide: true})
			if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
				t.Fatal(err)
			}
			c.srv.Fault(nil)
			mine := c.srv.Latest()
			mine.End("FINISHED", "mine")
			theirs := c.srv.Outside(mine.Agent)
			if name == "at one time" {
				c.srv.SameTime()
			}
			c.srv.List(list)
			c.srv.Hide(false)
			if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("retry: %v", err)
			}
			if c.stopTurn() {
				t.Error("said to have stopped")
			}
			c.restart(nil)
			if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
				t.Errorf("retry after a restart: %v", err)
			}
			c.leftAlone(theirs)
			if got := strings.Join(c.texts(), "|"); strings.Contains(got, "mine") || strings.Contains(got, "theirs") {
				t.Errorf("conversation = %s", got)
			}
			c.writes(1)
			theirs.End("FINISHED", "theirs")
			c.srv.Auto(func(string) string { return "goes on" })
			c.mustSend("next") // the agent itself is surely this conversation's
			c.answered("goes on")
			if len(c.srv.Agents()) != 1 {
				t.Errorf("agents = %v", c.srv.Agents())
			}
		})
	}
}

var stopSinceRe = regexp.MustCompile(`"stop_since": "[^"]+"`)

// A stop that was not confirmed stays asked for, since when it was, whatever is sent then.
func TestCloudSendingKeepsTheStop(t *testing.T) {
	kept := func(t *testing.T, c *cloudEnv, send string) {
		t.Helper()
		since := stopSinceRe.FindString(c.saved())
		if since == "" {
			t.Fatal("no stop is saved")
		}
		if err := c.send(send); err == nil {
			t.Errorf("%s was taken", send)
		}
		if got := c.saved(); stopSinceRe.FindString(got) != since || !strings.Contains(got, `"stopped": true`) {
			t.Errorf("after %s: %s, was %s", send, stopSinceRe.FindString(got), since)
		}
	}
	t.Run("known run", func(t *testing.T) {
		c := newCloudEnv(t)
		c.mustSend("A")
		run := c.srv.Latest()
		c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
		if c.stopTurn() {
			t.Fatal("said to have stopped")
		}
		kept(t, c, "B")
		c.srv.Fault(nil)
		c.srv.Auto(func(string) string { return "re B" })
		c.mustSend("B")
		c.answered("re B")
		if run.State() != "CANCELLED" {
			t.Errorf("A's run is %s", run.State())
		}
	})
	t.Run("start that got no answer", func(t *testing.T) {
		c := newCloudEnv(t)
		c.lose(cursortest.Fault{Lose: true, Hide: true})
		_ = c.send("A")
		c.srv.Fault(nil)
		c.stopTurn()
		c.srv.Hide(false)
		kept(t, c, "A")
	})
}

// Closed for good while a picture is on its way. It arrives, and its first stop fails: stopping goes on by itself.
func TestCloudClosedTwiceWhileAPictureIsOnItsWay(t *testing.T) {
	t.Parallel()
	c := newCloudEnv(t)
	c.ready("ok")
	arrived, hold := make(chan struct{}), make(chan struct{})
	var posts, cancels atomic.Int32
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		switch {
		case !strings.HasSuffix(q.Path, "/cancel"):
			if posts.Add(1) == 1 {
				close(arrived)
				return cursortest.Fault{Hold: hold}
			}
		case cancels.Add(1) <= 3:
			return cursortest.Fault{Status: 500, Code: "internal_error"}
		}
		return cursortest.Fault{}
	})
	sent := make(chan error, 1)
	go func() {
		sent <- c.say(c.p, c.sid, "look", map[string]any{"images": []any{map[string]any{"mime": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("picture"))}}})
	}()
	<-arrived
	run := c.srv.Latest()
	closed := make(chan error, 2)
	for range 2 { // both wait for the request as long as closing may
		go func() { closed <- c.close() }()
	}
	if a, b := <-closed, <-closed; (a == nil) == (b == nil) {
		t.Errorf("closed: %v, %v", a, b)
	}
	close(hold)
	<-sent
	c.state(run, "CANCELLED")
}

// A tool's result is refused after Stop: that the tool may have run is said once.
func TestCloudRefusedToolResultIsSaidOnce(t *testing.T) {
	c := newCloudEnv(t)
	c.node.mu.Lock()
	c.node.allow = true
	c.node.mu.Unlock()
	c.mustSend("mail")
	arrived, release := c.holdPost(cursortest.Fault{Status: 400, Code: "validation_error"})
	c.srv.Latest().End("FINISHED", toolCall)
	<-arrived
	c.stopTurn()
	release()
	c.srv.Auto(func(string) string { return "answer" })
	eventually(t, "the next message", func() bool { return c.send("next") == nil })
	c.answered("answer")
	c.restart(nil)
	if n := strings.Count(strings.Join(c.texts(), "|"), "可能已经执行"); n != 1 {
		t.Errorf("said %d times: %q", n, c.texts())
	}
	if r := c.settled("the end", func(SessionRow) bool { return true }); strings.Contains(r.TurnError, "可能已经执行") {
		t.Errorf("said again: %s", r.TurnError)
	}
}

// A closed conversation whose run could not be stopped for a day is not tried again, and not forgotten either.
func TestCloudClosedForADayIsStillNotStopped(t *testing.T) {
	c := newCloudEnv(t)
	var ahead atomic.Int64
	c.fleetEnv.stop()
	c.gone()
	c.opts.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	c.run()
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	c.mustSend("private words")
	run := c.srv.Latest()
	c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
	_, _ = c.close(), c.close()
	c.fleetEnv.stop()
	ahead.Add(int64(24 * time.Hour))
	n := c.srv.Begun()
	for range 2 { // what is kept outlasts another restart
		c.run()
		c.p = c.peer(c.acct)
		time.Sleep(50 * time.Millisecond) // only gives it the chance to try
		c.fleetEnv.stop()
	}
	c.run()
	c.p = c.peer(c.acct)
	if !cloudRunning(c.update(`"paused":true`)) {
		t.Error("said to have stopped when it was paused")
	}
	if !c.remove(false) {
		t.Error("said to have stopped when it was removed")
	}
	if got := c.srv.Begun(); got != n || run.State() != "RUNNING" {
		t.Errorf("tried %d times after the day", got-n)
	}
	if strings.Contains(c.saved(), "private words") {
		t.Errorf("more is kept than needed: %s", c.saved())
	}
}
