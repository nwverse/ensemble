package runtime

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

func aPicture() map[string]any {
	return map[string]any{"images": []any{map[string]any{"mime": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("picture"))}}}
}

// within is what comes on ch, or the end of the test: a wait that fails must not hang.
func within[T any](t *testing.T, what string, ch <-chan T) (v T) {
	t.Helper()
	select {
	case v = <-ch:
	case <-time.After(45 * time.Second): // closing waits 30 s for a request on its way
		t.Fatalf("timed out waiting for %s", what)
	}
	return v
}

func (c *cloudEnv) bridge() *Bridge {
	c.fleet.mu.Lock()
	defer c.fleet.mu.Unlock()
	return c.fleet.bridges[c.acct.AccountID]
}

// closedInFlight sends B with a picture, and closes twice while the service has B and has not answered. When it returns,
// stopping goes on in the background and it is B it goes on about: that is taken from the record under the lock it was
// begun with, not guessed from what runs. answer is what the service does with B once release is called; answered counts
// that it did.
func (c *cloudEnv) closedInFlight(answer cursortest.Fault) (s *sessionState, reqB string, answered *atomic.Int32, release func(), sent <-chan error) {
	c.t.Helper()
	at, free := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(free) })
	c.t.Cleanup(release)
	answered = new(atomic.Int32)
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		if !strings.HasSuffix(q.Text(), "B") {
			return cursortest.Fault{}
		}
		close(at) // a second B would panic here
		<-free
		answered.Add(1)
		return answer
	})
	out := make(chan error, 1)
	go func() { out <- c.say(c.p, c.sid, "B", aPicture()) }()
	within(c.t, "B at the service", at)
	c.in(func(b *Bridge, x *sessionState) {
		s, reqB = x, x.binding.Chat.Req
		if x.req == nil || x.req.id != reqB || x.binding.Chat.UnsureMsg != "m-B" {
			c.t.Errorf("on its way is not B: %+v", x.binding.Chat)
		}
	})
	if c.atService != nil {
		c.atService()
	}
	closed := make(chan error, 2)
	for range 2 {
		go func() { closed <- c.close() }()
	}
	if x, y := within(c.t, "a close", closed), within(c.t, "the other close", closed); (x == nil) == (y == nil) {
		c.t.Fatalf("closed: %v, %v", x, y)
	}
	b := c.bridge()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.retrying || !s.binding.Chat.Closed || s.binding.Chat.Req != reqB || s.req == nil || s.req.id != reqB {
		c.t.Fatalf("the background is not about B: retrying %v, %+v", s.retrying, s.binding.Chat)
	}
	return s, reqB, answered, release, out
}

func (c *cloudEnv) backgroundDone(s *sessionState) {
	c.t.Helper()
	b := c.bridge()
	eventually(c.t, "the background to be done", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return !s.retrying })
}

// wrote checks what this conversation sent: every text once, no stop, and that no run was read.
func (c *cloudEnv) wrote(texts ...string) {
	c.t.Helper()
	var got []string
	for _, p := range c.srv.Posts() {
		t := p.Text()
		if strings.HasSuffix(p.Path, "/cancel") {
			t = "cancel " + p.Path
		}
		got = append(got, t[strings.LastIndex(t, "\n")+1:])
	}
	if !slices.Equal(got, texts) {
		c.t.Errorf("wrote %q, want %q", got, texts)
	}
}

// B is refused after its conversation was closed for good. That says nothing of A before it, which may run still: A's record
// stays, not B's, and so does since when it was to be stopped.
func TestCloudRefusedAfterCloseKeepsTheOneBefore(t *testing.T) {
	for _, x := range []struct {
		name                           string
		stoppedBefore, restart, remove bool
	}{
		{"paused", false, false, false},
		{"stopped before, paused after a restart", true, true, false},
		{"stopped before, removed", true, false, true},
		{"removed after a restart", false, true, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel() // each waits 30 s for its close
			c := newCloudEnv(t)
			c.ready("ok")
			c.lose(cursortest.Fault{Lose: true})
			if err := c.send("A"); rpcCode(err) != "send_unconfirmed" {
				t.Fatal(err)
			}
			a := c.srv.Latest()
			c.srv.Fault(nil)
			since := time.Time{}
			if x.stoppedBefore {
				if c.stopTurn() {
					t.Fatal("said to have stopped")
				}
				c.in(func(_ *Bridge, s *sessionState) { since = s.binding.Chat.StopSince })
			}
			reqA := ""
			c.in(func(_ *Bridge, s *sessionState) { reqA = s.binding.Chat.Req })
			reads := len(c.srv.Reads())
			s, reqB, answered, release, sent := c.closedInFlight(cursortest.Fault{Status: 409, Code: "agent_busy"})
			if !x.stoppedBefore {
				b := c.bridge()
				b.mu.Lock()
				since = s.binding.Chat.StopSince
				b.mu.Unlock()
			}
			if since.IsZero() || reqA == "" || reqA == reqB || a.State() != "RUNNING" {
				t.Fatalf("since %v, A %q, B %q, A's run %s", since, reqA, reqB, a.State())
			}
			release()
			// Refused for sure, not lost: B is said not to have gone out.
			err := within(t, "B's end", sent)
			var re *RPCError
			if !errors.As(err, &re) || re.Code != "send_failed" || string(re.Data) != string(notDelivered) || answered.Load() != 1 {
				t.Fatalf("B ended with %v, refused %d times", err, answered.Load())
			}
			c.backgroundDone(s)
			kept := func(when string) {
				t.Helper()
				saved, err := loadState(c.statePath())
				if err != nil {
					t.Fatal(err)
				}
				for _, sb := range saved {
					if sb.SessionID == c.sid {
						if g := sb.Chat; !g.Closed || g.Unsure != chatSending || g.Req != reqA || g.ID != a.Agent || !g.StopSince.Equal(since) {
							t.Errorf("%s: kept %+v, want A's %s since %v (B is %s)", when, g, reqA, since, reqB)
						}
						return
					}
				}
				t.Errorf("%s: nothing is kept of A", when)
			}
			kept("after the refusal")
			if x.restart {
				c.restart(nil)
				kept("after a restart")
			}
			if x.remove && !c.remove(false) || !x.remove && !cloudRunning(c.update(`"paused":true`)) {
				t.Error("said to have stopped")
			}
			c.leftAlone(a)
			for _, r := range c.srv.Reads()[reads:] {
				if strings.Contains(r, "/runs") {
					t.Errorf("read %s", r)
				}
			}
			c.wrote("zero", "A", "B")
		})
	}
}

// B arrives after all, and is stopped: nothing is kept, and the account is quiet. So it is after an ordinary close.
func TestCloudClosedAndStoppedIsForgotten(t *testing.T) {
	t.Run("late", func(t *testing.T) {
		t.Parallel()
		c := newCloudEnv(t)
		c.ready("ok")
		_, _, answered, release, sent := c.closedInFlight(cursortest.Fault{})
		release()
		if err := within(t, "B's end", sent); err != nil || answered.Load() != 1 {
			t.Errorf("B ended with %v", err)
		}
		c.state(c.srv.Latest(), "CANCELLED")
		eventually(t, "it to be forgotten", func() bool { return !strings.Contains(c.saved(), `"closed": true`) })
		if cloudRunning(c.update(`"paused":true`)) {
			t.Error("said to go on")
		}
	})
	t.Run("ordinary", func(t *testing.T) {
		c := newCloudEnv(t)
		c.mustSend("hi")
		if err := c.close(); err != nil {
			t.Fatal(err)
		}
		c.state(c.srv.Latest(), "CANCELLED")
		if strings.Contains(c.saved(), `"closed": true`) || cloudRunning(c.update(`"paused":true`)) {
			t.Error("still kept, or said to go on")
		}
	})
}

// The day is over while B is still on its way. It is not given up before B's end, which would bring back what was dropped.
func TestCloudNotGivenUpWithARequestOnItsWay(t *testing.T) {
	t.Parallel()
	c := newCloudEnv(t)
	var ahead atomic.Int64
	c.fleetEnv.stop()
	c.gone()
	c.opts.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	c.run()
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	c.ready("ok")
	c.lose(cursortest.Fault{Lose: true})
	if err := c.send("A"); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	a, reqA := c.srv.Latest(), ""
	c.in(func(_ *Bridge, s *sessionState) { reqA = s.binding.Chat.Req })
	c.atService = func() {
		c.stopTurn() // the day begins
		ahead.Add(int64(24 * time.Hour))
	}
	s, _, answered, release, sent := c.closedInFlight(cursortest.Fault{Status: 409, Code: "agent_busy"})
	if got := c.record(c.sid); got.Chat.GaveUp {
		t.Error("given up with a request on its way")
	}
	release()
	if err := within(t, "B's end", sent); rpcCode(err) != "send_failed" || answered.Load() != 1 {
		t.Errorf("B ended with %v", err)
	}
	c.backgroundDone(s)
	c.onlyTheMark(c.sid, reqA, time.Time{})
	c.leftAlone(a)
	c.wrote("zero", "A", "B")
}

// Whatever was found out, what is kept is only dropped when nothing is open at that moment.
func TestCloudOpenRecordIsNotDropped(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	c.in(func(b *Bridge, s *sessionState) {
		b.closing = append(b.closing, s)
		s.binding.Chat.Closed = true
		b.mu.Unlock()
		b.forgetClosed(s)
		b.mu.Lock()
		if len(b.closing) != 1 {
			t.Error("dropped while a run was open")
		}
		s.binding.Chat.Awaiting = false
		b.mu.Unlock()
		b.forgetClosed(s)
		b.mu.Lock()
		if len(b.closing) != 0 {
			t.Error("kept though nothing is open")
		}
		s.binding.Chat.Closed = false
	})
}

// Closed with nothing to trace: a day later, without a restart or a pause, no more is kept than that it is not confirmed.
// Nothing waits for that day, and a conversation that is not closed still knows what it must not send again.
func TestCloudUntraceableIsReducedWithoutARestart(t *testing.T) {
	c := newCloudEnv(t)
	var ahead atomic.Int64
	c.fleetEnv.stop()
	c.gone()
	c.opts.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	c.run()
	c.p = c.peer(c.acct)
	open := c.start(c.p)
	c.lose(cursortest.Fault{Drop: true})
	if err := c.say(c.p, open, "kept", nil); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	c.sid = c.start(c.p)
	c.srv.Fault(nil)
	c.ready("ok")
	c.lose(cursortest.Fault{Lose: true})
	if err := c.send("private"); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	run := c.srv.Latest()
	c.srv.Fault(nil)
	var closing *sessionState
	c.in(func(_ *Bridge, x *sessionState) { closing = x })
	reqLost := closing.binding.Chat.Req
	if len(closing.items) == 0 {
		t.Fatal("nothing to drop")
	}
	_, _ = c.close(), c.close()
	since := c.record(c.sid).Chat.StopSince
	n := len(c.srv.Posts())
	ahead.Add(int64(24 * time.Hour))
	eventually(t, "it to be reduced", func() bool { return c.record(c.sid).Chat.GaveUp })
	c.backgroundDone(closing) // nothing of it waits for the day
	c.onlyTheMark(c.sid, reqLost, since)
	b := c.bridge()
	b.mu.Lock()
	epoch := closing.turnEpoch
	b.mu.Unlock()
	b.addNotice(closing, epoch, "said too late")
	b.mu.Lock()
	if !slices.Contains(b.closing, closing) || len(closing.items)+len(closing.itemByID) != 0 || closing.lastText+closing.liveText+closing.turnError != "" {
		t.Errorf("in memory still: %d items, %q", len(closing.items), closing.lastText)
	}
	b.mu.Unlock()
	if got := c.record(open); len(got.Items) == 0 || got.Items[0].Text != "kept" || got.Chat.UnsureMsg != "m-kept" || got.Chat.GaveUp {
		t.Errorf("the open conversation is saved as %+v", got)
	}
	if err := c.say(c.p, open, "kept", nil); rpcCode(err) != "send_unconfirmed" {
		t.Errorf("the open conversation's lost message: %v", err)
	}
	c.restart(nil)
	if !cloudRunning(c.update(`"paused":true`)) {
		t.Error("said to have stopped")
	}
	c.leftAlone(run)
	c.writes(n)
}

// record is what the file says of one conversation. A file that cannot be read, or does not name it, ends the test.
func (c *cloudEnv) record(sid string) SessionBinding {
	c.t.Helper()
	saved, err := loadState(c.statePath())
	if err != nil {
		c.t.Fatal(err)
	}
	for _, sb := range saved {
		if sb.SessionID == sid {
			return sb
		}
	}
	c.t.Fatalf("%s is not saved among %d", sid, len(saved))
	return SessionBinding{}
}

// onlyTheMark checks that of a closed conversation the file has what says that it may still run, and nothing it said.
func (c *cloudEnv) onlyTheMark(sid, req string, since time.Time) {
	c.t.Helper()
	got := c.record(sid)
	g := got.Chat
	if g == nil || !g.Closed || !g.GaveUp || !g.open() || req != "" && g.Req != req || g.StopSince.IsZero() || !since.IsZero() && !g.StopSince.Equal(since) {
		c.t.Errorf("not the mark: %+v", g)
		return
	}
	if len(got.Items) != 0 || got.Title+got.Cwd != "" || len(g.Posted)+len(g.Lost)+len(g.Old) != 0 || g.UnsureMsg+g.Tool+g.Error != "" {
		c.t.Errorf("more than the mark: %d items, %+v, %+v", len(got.Items), got, g)
	}
}

// A closed conversation that was saved with what it said: once saved again it has none of it. One whose run is known is
// still tried to be stopped, and forgotten when it is.
func TestCloudClosedRecordLosesItsText(t *testing.T) {
	for _, x := range []struct {
		name  string
		known bool
		mark  map[string]any
	}{
		{"cannot be traced", false, map[string]any{"closed": true, "stopped": true}},
		{"given up", false, map[string]any{"closed": true, "stopped": true, "gave_up": true}},
		{"run is known", true, map[string]any{"closed": true, "stopped": true}},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := newCloudEnv(t)
			const words = "synthetic words 7f3a"
			if !x.known {
				c.lose(cursortest.Fault{Lose: true})
			}
			if err := c.send(words); (err == nil) != x.known {
				t.Fatal(err)
			}
			run := c.srv.Latest()
			c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
			since := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
			closed := c.sid
			c.restart(func() {
				if got := c.record(closed); len(got.Items) == 0 || got.Items[0].Text != words {
					t.Fatalf("saved without what it said: %+v", got)
				}
				c.editChat(func(chat map[string]any) {
					for k, v := range x.mark {
						chat[k] = v
					}
					chat["stop_since"] = since
				})
				if got := c.record(closed); len(got.Items) == 0 || !got.Chat.Closed {
					t.Fatalf("not the record to begin with: %+v", got)
				}
			})
			c.sid = c.start(c.p) // which saves everything, as usual
			c.record(c.sid)
			check := func(when string) {
				t.Helper()
				if got := c.record(closed); len(got.Items) != 0 {
					t.Errorf("%s: still has %q", when, got.Items[0].Text)
				}
				if !x.known {
					c.onlyTheMark(closed, "", since)
				}
			}
			if !x.known {
				eventually(t, "it to be given up", func() bool { return c.record(closed).Chat.GaveUp })
			}
			check("saved again")
			c.restart(nil)
			c.sid = c.start(c.p)
			check("after another restart")
			if x.known {
				if g := c.record(closed).Chat; g.RunID != run.ID || !g.StopSince.Equal(since) {
					t.Errorf("the run is no longer named: %+v", g)
				}
				c.srv.Fault(nil)
				c.state(run, "CANCELLED")
				return
			}
			if !cloudRunning(c.update(`"paused":true`)) {
				t.Error("said to have stopped when it was paused")
			}
			if !c.remove(false) {
				t.Error("said to have stopped when it was removed")
			}
			c.leftAlone(run)
		})
	}
}

// editChat changes the first saved conversation's record of the cloud one, keeping its format.
func (c *cloudEnv) editChat(change func(chat map[string]any)) {
	c.t.Helper()
	c.oldState(func(chat map[string]any) {
		chat["format"], chat["req"] = chatFormat, "a request"
		change(chat)
	})
}

// A start whose outcome is not known, as an earlier draft saved it, closed or to be stopped; and one with a picture.
func TestCloudUnknownStartTable(t *testing.T) {
	for _, x := range []struct {
		name            string
		more            map[string]any
		old             bool
		closed, stopped bool
	}{
		{"old, closed", nil, true, true, true},
		{"old, to be stopped", nil, true, false, true},
		{"old", nil, true, false, false},
		{"picture", aPicture(), false, false, false},
		{"picture, to be stopped", aPicture(), false, false, true},
		{"picture, closed", aPicture(), false, true, true},
		{"old, picture, closed", aPicture(), true, true, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.lose(cursortest.Fault{Lose: true, Hide: true})
			send := func() error { return c.say(c.p, c.sid, "hi", x.more) }
			if err := send(); rpcCode(err) != "send_unconfirmed" {
				t.Fatal(err)
			}
			c.srv.Fault(nil)
			run := c.srv.Latest()
			if !x.old && x.stopped {
				c.stopTurn()
			}
			if !x.old && x.closed {
				_, _ = c.close(), c.close()
			}
			c.srv.Hide(false)
			c.restart(func() {
				if x.old {
					c.oldState(func(chat map[string]any) {
						if chat["unsure"] != "start" {
							t.Errorf("saved as %v", chat["unsure"])
						}
						chat["closed"], chat["stopped"] = x.closed, x.stopped
					})
				}
			})
			want := "send_unconfirmed"
			switch {
			case x.closed && x.more != nil:
				want = "unsupported" // of a conversation that is not there: pictures are refused first
			case x.closed:
				want = "not_found"
			}
			for range 2 {
				if err := send(); rpcCode(err) != want {
					t.Errorf("again: %v", err)
				}
			}
			if !cloudRunning(c.update(`"paused":true`)) {
				t.Error("said to have stopped")
			}
			if !c.remove(false) {
				t.Error("said to have stopped when it was removed")
			}
			c.leftAlone(run)
			c.writes(1)
			if len(c.srv.Agents()) != 1 {
				t.Errorf("agents = %v", c.srv.Agents())
			}
		})
	}
}
