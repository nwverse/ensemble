package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

// in runs f with the session's state locked.
func (c *cloudEnv) in(f func(b *Bridge, s *sessionState)) {
	c.t.Helper()
	c.fleet.mu.Lock()
	b := c.fleet.bridges[c.acct.AccountID]
	c.fleet.mu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	f(b, b.sessions[c.sid])
}

// Whatever a request comes back with, it writes, takes back and stops only what is still its own.
func TestCloudRequestTouchesOnlyItsOwnState(t *testing.T) {
	for name, end := range map[string]cursortest.Fault{"accepted": {}, "never arrived": {Drop: true}, "refused": {Status: 400, Code: "validation_error"}} {
		t.Run(name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.ready("ok")
			arrived, release := c.holdPost(end)
			sent := make(chan error, 1)
			go func() { sent <- c.send("A") }()
			<-arrived
			c.stopTurn()
			other := ChatBinding{RunID: "run-00000000-0000-0000-0000-0000000000bb", Awaiting: true, Req: "another request"}
			c.in(func(b *Bridge, s *sessionState) {
				other.ID, other.Posted = s.binding.Chat.ID, s.binding.Chat.Posted
				*s.binding.Chat = other
			})
			release()
			<-sent
			c.in(func(b *Bridge, s *sessionState) {
				got := *s.binding.Chat
				if got.RunID != other.RunID || !got.Awaiting || got.Req != other.Req || got.Stopped || got.Unsure != "" {
					t.Errorf("another request's state became %+v", got)
				}
				if s.req != nil {
					t.Error("the request is still marked as on its way")
				}
			})
			for _, p := range c.srv.Posts() {
				if strings.HasSuffix(p.Path, "/cancel") {
					t.Errorf("stopped %s", p.Path)
				}
			}
		})
	}
}

// The first Stop begins the day, and so it stays over a second one and a restart. Another request has a day of its own.
func TestCloudStopSinceIsTheFirst(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
	since := func() (at time.Time) {
		c.in(func(b *Bridge, s *sessionState) { at = s.binding.Chat.StopSince })
		return at
	}
	c.stopTurn()
	first := since()
	c.stopTurn()
	if first.IsZero() || !since().Equal(first) {
		t.Fatalf("first %v, then %v", first, since())
	}
	c.restart(nil)
	eventually(t, "the state", func() bool { return since().Equal(first) })
	c.srv.Fault(nil)
	eventually(t, "Stop to settle", c.stopTurn)
	if !since().IsZero() {
		t.Error("kept after it stopped")
	}
}

// What a tool may have done is forgotten only once it is in the saved conversation.
func TestCloudToolIsKeptUntilItIsSaved(t *testing.T) {
	c := newCloudEnv(t)
	c.toolTurn(true)
	blocked := c.statePath() + ".tmp"
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	c.stopTurn()
	tool := func() (name string) {
		c.in(func(b *Bridge, s *sessionState) { name = s.binding.Chat.Tool })
		return name
	}
	if err := c.send("next"); err == nil || !strings.Contains(err.Error(), "存不下来") || tool() != "mail_send" {
		t.Errorf("sent without saving: %v, tool %q", err, tool())
	}
	c.writes(1)
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	c.srv.Auto(func(string) string { return "answer" })
	c.mustSend("next")
	c.answered("answer")
	if tool() != "" || strings.Count(strings.Join(c.texts(), "|"), "可能已经执行") != 1 || !strings.Contains(c.saved(), "可能已经执行") {
		t.Errorf("tool %q, conversation %q", tool(), c.texts())
	}
}

func TestCloudCloseWhileAToolRuns(t *testing.T) {
	c := newCloudEnv(t)
	c.toolTurn(true)
	if err := c.close(); err == nil || !strings.Contains(err.Error(), "可能已经执行") {
		t.Fatalf("first close: %v", err)
	}
	if err := c.close(); err != nil {
		t.Fatal(err)
	}
}

// A request that is still on its way when the wait is over has not stopped.
func TestCloudAccountOffDoesNotOutwaitARequest(t *testing.T) {
	c := newCloudEnv(t)
	c.ready("ok")
	arrived, release := c.holdPost(cursortest.Fault{})
	go func() { _ = c.send("A") }()
	<-arrived
	if !cloudRunning(c.update(`"paused":true`)) {
		t.Error("said to have stopped")
	}
	release()
}

// The saved conversations are gone, though there were some.
func TestCloudAccountOffWithoutItsFile(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	c.restart(func() {
		if err := os.Remove(c.statePath()); err != nil {
			t.Fatal(err)
		}
	})
	if !cloudRunning(c.update(`"paused":true`)) {
		t.Error("said to have stopped")
	}
}

// Nothing is sent, and nothing written over, while what was saved cannot be read.
func TestCloudUnreadStateSendsNothing(t *testing.T) {
	c := newCloudEnv(t)
	c.restart(func() {
		if err := os.WriteFile(c.statePath(), []byte("{ not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	c.sid = c.start(c.p)
	if err := c.send("hi"); err == nil || !strings.Contains(err.Error(), "读不出来") {
		t.Errorf("err = %v", err)
	}
	c.writes(0)
	if c.saved() != "{ not json" {
		t.Errorf("written over: %s", c.saved())
	}
}

// What is kept of a closed conversation nobody tries to stop any more goes once its run is read to have ended.
func TestCloudGivenUpRunThatEndedIsForgotten(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	run := c.srv.Latest()
	c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
	_, _ = c.close(), c.close()
	c.fleetEnv.stop()
	saved, err := loadState(c.statePath())
	if err != nil || len(saved) != 1 || !saved[0].Chat.Closed {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	saved[0].Chat.StopSince = time.Now().Add(-25 * time.Hour)
	if err := saveState(c.statePath(), saved); err != nil {
		t.Fatal(err)
	}
	c.run()
	eventually(t, "it to be given up", func() bool { return strings.Contains(c.saved(), `"gave_up": true`) })
	n := len(c.srv.Posts())
	run.End("FINISHED", "by itself")
	if cloudRunning(c.update(`"paused":true`)) {
		t.Error("said to go on")
	}
	c.writes(n)
	if strings.Contains(c.saved(), run.ID) {
		t.Error("still kept")
	}
}

// A Bridge without a Fleet goes on stopping by itself, and leaves a request that came later alone.
func TestCloudBridgeAloneGoesOnStopping(t *testing.T) {
	c := newCloudEnv(t)
	c.fleetEnv.stop()
	c.gone()
	o := c.opts
	o.AccountID, o.StatePath = c.acct.AccountID, filepath.Join(t.TempDir(), "state.json")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	b := New(o)
	go func() { defer close(done); _ = b.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	c.mustSend("hi")
	c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
	if !cloudRunning(c.update(`"paused":true`)) {
		t.Fatal("said to have stopped")
	}
	c.srv.Fault(nil)
	c.state(c.srv.Latest(), "CANCELLED")

	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[c.sid]
	*s.binding.Chat = ChatBinding{Format: chatFormat, ID: s.binding.Chat.ID, RunID: "run-00000000-0000-0000-0000-0000000000bb", Awaiting: true, Req: "later"}
	b.mu.Unlock()
	n := len(c.srv.Posts())
	err := b.stopChat(ctx, s, "earlier")
	b.mu.Lock()
	if !errors.Is(err, errOtherRequest) || len(c.srv.Posts()) != n || !s.binding.Chat.Awaiting {
		t.Errorf("a stop for an earlier request touched a later one, or says that it stopped: %v", err)
	}
}
