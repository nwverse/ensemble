package runtime

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

// waiting records what is about to wait for which request: the signal comes after the request was taken and before the
// wait on it, so from then on only its end, or the end of the wait, moves the waiter.
type waiting struct {
	mu   sync.Mutex
	seen []string
}

func (w *waiting) note(where, req string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = append(w.seen, where+" "+req)
}

func (w *waiting) count(where, req string) (n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.seen {
		if s == where+" "+req {
			n++
		}
	}
	return n
}

// refusedForSure checks that a message ended as one that surely did not go out.
func refusedForSure(t *testing.T, err error) {
	t.Helper()
	var re *RPCError
	if !errors.As(err, &re) || re.Code != "send_failed" || string(re.Data) != string(notDelivered) {
		t.Errorf("ended with %v, want send_failed, not delivered", err)
	}
}

// goneWhileStopping is a conversation closed for good after its message B was taken by the service, while the stop that
// met B is still on its way: the service has that cancel and does not answer. The background's own cancels are answered
// 404, and reading the run says that it goes on. Everything is reached by what a user does; only how long closing waits
// is cut short. first answers the held cancel.
type goneWhileStopping struct {
	*cloudEnv
	s     *sessionState
	reqB  string
	run   *cursortest.Run
	first func(cursortest.Fault)
	sent  <-chan error
	held  *Bridge
	waits *waiting
}

func newGoneWhileStopping(t *testing.T) *goneWhileStopping {
	t.Helper()
	c := newCloudEnv(t)
	c.fleetEnv.stop()
	c.gone()
	w := &waiting{}
	c.opts.closeWait, c.opts.waits = 50*time.Millisecond, w.note
	c.run()
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	c.ready("ok")
	g := &goneWhileStopping{cloudEnv: c, waits: w}
	atB, freeB := make(chan struct{}), make(chan struct{})
	atCancel, answer := make(chan struct{}), make(chan cursortest.Fault, 1)
	releaseB := sync.OnceFunc(func() { close(freeB) })
	var once sync.Once
	g.first = func(f cursortest.Fault) { once.Do(func() { answer <- f }) }
	t.Cleanup(func() { releaseB(); g.first(cursortest.Fault{Drop: true}) })
	var cancels atomic.Int32
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		switch {
		case strings.HasSuffix(q.Path, "/cancel"):
			if cancels.Add(1) == 1 {
				close(atCancel)
				return <-answer
			}
			return cursortest.Fault{Status: 404, Code: "agent_not_found"}
		case strings.HasSuffix(q.Text(), "B"):
			close(atB)
			return cursortest.Fault{Hold: freeB}
		}
		return cursortest.Fault{}
	})
	sent := make(chan error, 1)
	g.sent = sent
	go func() { sent <- c.send("B") }()
	within(t, "B at the service", atB)
	if err := c.close(); rpcCode(err) != "stop_unconfirmed" {
		t.Fatalf("first close: %v", err)
	}
	releaseB()
	within(t, "the stop that met B", atCancel)
	g.run = c.srv.Latest()
	c.in(func(_ *Bridge, s *sessionState) {
		k := s.binding.Chat
		g.s, g.reqB = s, k.Req
		if s.req == nil || s.req.id != k.Req || k.Unsure != "" || !k.Awaiting || k.RunID != g.run.ID {
			t.Fatalf("B is not written back with its stop on the way: %+v", k)
		}
	})
	if posts := c.srv.Posts(); posts[len(posts)-1].Path != "/v1/agents/"+g.run.Agent+"/runs/"+g.run.ID+"/cancel" {
		t.Fatalf("held is %s, not the cancel of B's run", posts[len(posts)-1].Path)
	}
	if err := c.close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	g.held = c.bridge()
	eventually(t, "the background's cancel", func() bool { n, _, _ := g.asked(); return n > 0 })
	return g
}

func (g *goneWhileStopping) look(f func(b *Bridge, k *ChatBinding)) {
	b := g.bridge()
	b.mu.Lock()
	defer b.mu.Unlock()
	f(b, g.s.binding.Chat)
}

// asked is how often the service was asked to stop exactly B's run, without the held cancel, and how often exactly its
// record was read. others are cancels of any other run.
func (g *goneWhileStopping) asked() (cancels, reads, others int) {
	run := "/v1/agents/" + g.run.Agent + "/runs/" + g.run.ID
	for _, p := range g.srv.Posts() {
		switch {
		case p.Path == run+"/cancel":
			cancels++
		case strings.HasSuffix(p.Path, "/cancel"):
			others++
		}
	}
	for _, p := range g.srv.Reads() {
		if p == run {
			reads++
		}
	}
	return cancels - 1, reads, others // the held one is B's too: newGoneWhileStopping checked it
}

// exactly compares what the service saw. Only more than is due is REPEATED.
func (g *goneWhileStopping) exactly(when string, wantCancels, wantReads int) {
	g.t.Helper()
	c, r, o := g.asked()
	if c > wantCancels || r > wantReads {
		g.t.Errorf("REPEATED %s: %d cancels and %d reads of B's run, want %d and %d", when, c, r, wantCancels, wantReads)
	}
	if c < wantCancels || r < wantReads {
		g.t.Errorf("TOO FEW %s: %d cancels and %d reads of B's run, want %d and %d", when, c, r, wantCancels, wantReads)
	}
	if o != 0 {
		g.t.Errorf("ANOTHER RUN %s: %d cancels of it", when, o)
	}
}

// quiet looks at the background while B's stop is on its way. That it asks again and again, and that it waits for B, are
// two findings: only REPEATED, with the numbers the service saw, shows the defect. No signal alone shows nothing, and
// neither within the time is no finding at all.
func (g *goneWhileStopping) quiet() {
	g.t.Helper()
	const beyond = 4 // one is due, and a loop that asks on passes this
	seen := func() bool {
		c, r, _ := g.asked()
		return g.waits.count("gone", g.reqB) > 0 || c >= beyond && r >= beyond-1
	}
	for end := time.Now().Add(20 * time.Second); !seen(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			c, r, _ := g.asked()
			g.t.Fatalf("INCONCLUSIVE: %d cancels, %d reads, and no wait", c, r)
		}
	}
	g.exactly("while its stop was on its way", 1, 1)
	if n := g.waits.count("gone", g.reqB); n != 1 {
		g.t.Errorf("NOT WAITING: %d waits for B by name, want 1", n)
	}
	g.look(func(_ *Bridge, k *ChatBinding) {
		if g.s.req == nil || g.s.req.id != g.reqB || k.GaveUp || !k.Closed || k.Req != g.reqB {
			g.t.Errorf("given up, or no longer about B, while its stop was on its way: %+v", k)
		}
	})
}

func TestCloudGoneWhileItsStopIsOnTheWay(t *testing.T) {
	t.Run("stopped after all", func(t *testing.T) {
		g := newGoneWhileStopping(t)
		g.quiet()
		g.first(cursortest.Fault{}) // the held cancel is done
		within(t, "B's end", g.sent)
		g.backgroundDone(g.s)
		g.state(g.run, "CANCELLED")
		g.exactly("in all", 1, 1)
		g.look(func(b *Bridge, _ *ChatBinding) {
			if len(b.closing) != 0 {
				t.Errorf("still kept: %+v", b.closing[0].binding.Chat)
			}
		})
		if cloudRunning(g.update(`"paused":true`)) {
			t.Error("said to go on")
		}
	})
	t.Run("not confirmed", func(t *testing.T) {
		g := newGoneWhileStopping(t)
		g.quiet()
		g.first(cursortest.Fault{Status: 404, Code: "agent_not_found"})
		within(t, "B's end", g.sent)
		g.backgroundDone(g.s)
		// The background once more, as what is open then; and the stop that met B read the run too.
		g.exactly("in all", 2, 3)
		g.onlyTheMark(g.sid, g.reqB, time.Time{})
		if !cloudRunning(g.update(`"paused":true`)) || !g.remove(false) {
			t.Error("said to have stopped")
		}
		if g.run.State() != "RUNNING" {
			t.Errorf("the run is %s", g.run.State())
		}
	})
	t.Run("Ensemble quits", func(t *testing.T) {
		g := newGoneWhileStopping(t)
		g.quiet()
		stopped := make(chan struct{})
		go func() { defer close(stopped); g.fleetEnv.stop() }()
		// It has to end though B has not. That it did not is shown by what it is in: told to quit, waiting for B by name, B
		// still on its way. Only then is B let go, and only after that it ends.
		b := g.held
		eventually(t, "it to be told to quit", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.rootCtx.Err() != nil })
		ended := false
		for end := time.Now().Add(5 * time.Second); !ended && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			b.mu.Lock()
			ended = !g.s.retrying
			b.mu.Unlock()
		}
		b.mu.Lock()
		onItsWay := g.s.req != nil && g.s.req.id == g.reqB
		b.mu.Unlock()
		switch waited := g.waits.count("gone", g.reqB) == 1; {
		case !onItsWay:
			t.Error("INCONCLUSIVE: B ended before it was let go")
		case !ended && waited:
			t.Error("STUCK: told to quit, it still waits for B, which is still on its way")
		case !ended:
			t.Error("INCONCLUSIVE: it did not end, and does not wait for B")
		}
		g.exactly("when it quit", 1, 1)
		g.first(cursortest.Fault{Status: 404, Code: "agent_not_found"})
		within(t, "Ensemble to quit", stopped)
		if k := g.record(g.sid).Chat; !k.Closed || k.GaveUp || !k.open() || k.Req != g.reqB || k.StopSince.IsZero() {
			t.Errorf("saved as %+v", k)
		}
	})
}

// quickClose is a conversation whose closes do not wait long.
func quickClose(t *testing.T, more func(o *Options)) *cloudEnv {
	t.Helper()
	c := newCloudEnv(t)
	c.fleetEnv.stop()
	c.gone()
	c.opts.closeWait = 50 * time.Millisecond
	if more != nil {
		more(&c.opts)
	}
	c.run()
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	c.ready("ok")
	return c
}

// B, with a picture, is refused while the account is being paused or removed, which waits for it. A before it got no
// answer: nothing says that it stopped, and since when it was to be is kept.
func TestCloudAccountOffWaitsForARefusal(t *testing.T) {
	for _, remove := range []bool{false, true} {
		for _, closed := range []bool{false, true} {
			t.Run(map[bool]string{false: "paused", true: "removed"}[remove]+map[bool]string{false: "", true: ", closed"}[closed], func(t *testing.T) {
				w := &waiting{}
				c := quickClose(t, func(o *Options) { o.waits = w.note })
				c.lose(cursortest.Fault{Lose: true})
				if err := c.send("A"); rpcCode(err) != "send_unconfirmed" {
					t.Fatal(err)
				}
				a := c.srv.Latest()
				c.srv.Fault(nil)
				c.stopTurn() // the first time it is asked for
				var since time.Time
				reqA := ""
				c.in(func(_ *Bridge, s *sessionState) { since, reqA = s.binding.Chat.StopSince, s.binding.Chat.Req })
				reads := len(c.srv.Reads())
				at, free := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(free) })
				t.Cleanup(release)
				c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
					if !strings.HasSuffix(q.Text(), "B") {
						return cursortest.Fault{}
					}
					close(at)
					<-free
					return cursortest.Fault{Status: 409, Code: "agent_busy"}
				})
				sent := make(chan error, 1)
				go func() { sent <- c.say(c.p, c.sid, "B", aPicture()) }()
				within(t, "B at the service", at)
				var s *sessionState
				reqB := ""
				c.in(func(_ *Bridge, x *sessionState) { s, reqB = x, x.binding.Chat.Req })
				if closed {
					_, _ = c.close(), c.close()
				}
				b := c.bridge()
				running := make(chan bool, 1)
				go func() {
					if remove {
						running <- c.remove(false)
					} else {
						running <- cloudRunning(c.update(`"paused":true`))
					}
				}()
				// Either it is about to wait for B by name, or it ends while B is still on its way: the latter is the defect.
				early := false
				for end := time.Now().Add(14 * time.Second); !early && w.count("account", reqB) == 0; time.Sleep(5 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("INCONCLUSIVE: it neither ended nor waits for B")
					}
					early = len(running) > 0
				}
				b.mu.Lock()
				onItsWay := s.req != nil && s.req.id == reqB && s.binding.Chat.Req == reqB
				b.mu.Unlock()
				early = early || len(running) > 0
				switch {
				case !onItsWay:
					t.Fatal("INCONCLUSIVE: B ended before it was let go")
				case early:
					t.Error("DID NOT WAIT: it was done while B was still on its way")
				case w.count("account", reqB) != 1:
					t.Errorf("waits for B %d times, want 1", w.count("account", reqB))
				}
				release()
				// Its account goes off, so B's answer can lose the race with its connection. Then it says nothing of B: what is
				// checked below does, in the file, at the service and of the account.
				if err := within(t, "B's end", sent); !errors.Is(err, io.ErrClosedPipe) {
					refusedForSure(t, err)
				}
				if !within(t, "it to be done", running) {
					t.Error("said to have stopped")
				}
				g := c.record(c.sid).Chat
				if g.Req != reqA || g.Unsure != chatSending || !g.StopSince.Equal(since) || g.Closed != closed {
					t.Errorf("kept %+v, want A's %s since %v", g, reqA, since)
				}
				c.leftAlone(a)
				for _, r := range c.srv.Reads()[reads:] {
					if strings.Contains(r, "/runs") {
						t.Errorf("read %s", r)
					}
				}
				c.gone()
				c.wrote("zero", "A", "B") // B went out once, also after its connection was gone
				st, err := c.space.Status(t.Context())
				if err != nil || remove && len(st.Accounts) != 0 || !remove && (len(st.Accounts) != 1 || st.Accounts[0].Status != protocol.AccountPaused) {
					t.Errorf("accounts %+v, %v", st.Accounts, err)
				}
			})
		}
	}
}

// Between what the second close's stop found out and its decision, B is refused. With nothing before it nothing is open, so
// nothing is kept. With A before it, A is, and not B: by its name, with that it is not confirmed and since when it was to be
// stopped, in memory and in the file.
func TestCloudCloseDecidesByWhatIsOpenNow(t *testing.T) {
	for _, x := range []struct {
		name             string
		before, stoppedA bool
	}{{"nothing before", false, false}, {"A before", true, false}, {"A before, to be stopped", true, true}} {
		t.Run(x.name, func(t *testing.T) {
			var closes, ran, answered atomic.Int32
			var between atomic.Pointer[func()]
			c := quickClose(t, func(o *Options) {
				o.closeStopped = func() {
					if closes.Add(1) == 2 {
						if f := between.Load(); f != nil {
							(*f)()
						}
					}
				}
			})
			reqA, agent := "", c.srv.Agents()[0]
			var since time.Time
			if x.before {
				c.lose(cursortest.Fault{Lose: true})
				if err := c.send("A"); rpcCode(err) != "send_unconfirmed" {
					t.Fatal(err)
				}
				c.srv.Fault(nil)
				if x.stoppedA && c.stopTurn() {
					t.Fatal("said to have stopped A")
				}
				// What A is compared with later has to be right itself. Only a stop sets since when: with one it is set here
				// and now, and without one it is not set yet.
				c.in(func(_ *Bridge, s *sessionState) {
					k := s.binding.Chat
					if k.Req == "" || k.Unsure != chatSending || k.UnsureMsg != "m-A" || k.Awaiting || k.StopSince.IsZero() == x.stoppedA || k.Stopped != x.stoppedA {
						t.Fatalf("A before B is %+v", k)
					}
					reqA, since = k.Req, k.StopSince
				})
			}
			at, free := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(free) })
			t.Cleanup(release)
			c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
				if !strings.HasSuffix(q.Text(), "B") {
					return cursortest.Fault{}
				}
				close(at)
				<-free
				answered.Add(1)
				return cursortest.Fault{Status: 409, Code: "agent_busy"}
			})
			sent := make(chan error, 1)
			go func() { sent <- c.say(c.p, c.sid, "B", aPicture()) }()
			within(t, "B at the service", at)
			posts := c.srv.Posts()
			prompt, _ := posts[len(posts)-1].Body["prompt"].(map[string]any)
			if images, _ := prompt["images"].([]any); len(images) != 1 {
				t.Fatalf("B is at the service without its picture: %v", posts[len(posts)-1].Path)
			}
			reqB := ""
			c.in(func(_ *Bridge, s *sessionState) { reqB = s.binding.Chat.Req })
			if reqB == "" || reqB == reqA {
				t.Fatalf("A is %q, B is %q", reqA, reqB)
			}
			if err := c.close(); rpcCode(err) != "stop_unconfirmed" {
				t.Fatalf("first close: %v", err)
			}
			if !x.stoppedA { // the first close is what first asks for it, while B is what is open
				c.in(func(_ *Bridge, s *sessionState) {
					if k := s.binding.Chat; k.Req != reqB || k.StopSince.IsZero() {
						t.Fatalf("after the first close: %+v", k)
					}
					since = s.binding.Chat.StopSince
				})
			}
			var errB error
			ended := make(chan struct{})
			window := func() { // runs in the Bridge: it must not end the test from there
				ran.Add(1)
				if answered.Load() != 0 {
					t.Error("B was answered before the window")
				}
				release()
				select {
				case errB = <-sent:
				case <-time.After(20 * time.Second):
					t.Error("B did not end within the window")
				}
				close(ended)
			}
			between.Store(&window)
			if err := c.close(); err != nil {
				t.Fatalf("second close: %v", err)
			}
			within(t, "the window", ended)
			if closes.Load() != 2 || ran.Load() != 1 || answered.Load() != 1 {
				t.Fatalf("closes %d, window %d, B answered %d; want 2, 1, 1", closes.Load(), ran.Load(), answered.Load())
			}
			refusedForSure(t, errB)

			isA := func(where string, k *ChatBinding) {
				t.Helper()
				if k == nil || k.Req != reqA || k.Req == reqB || k.ID != agent || k.Unsure != chatSending || !k.Closed || k.StopSince.IsZero() || !k.StopSince.Equal(since) {
					t.Errorf("%s: %+v, want A's %s since %v (B is %s)", where, k, reqA, since, reqB)
				}
			}
			b := c.bridge()
			b.mu.Lock()
			var kept []ChatBinding
			for _, s := range b.closing {
				if s.binding.SessionID == c.sid {
					kept = append(kept, *s.binding.Chat)
				}
			}
			if len(b.closing) != len(kept) || b.sessions[c.sid] != nil {
				t.Errorf("%d closing, %d of them this one, still listed %v", len(b.closing), len(kept), b.sessions[c.sid] != nil)
			}
			b.mu.Unlock()
			saved, err := loadState(c.statePath())
			if err != nil {
				t.Fatal(err)
			}
			var inFile []SessionBinding
			for _, sb := range saved {
				if sb.SessionID == c.sid {
					inFile = append(inFile, sb)
				}
			}
			want := 0
			if x.before {
				want = 1
			}
			if len(kept) != want || len(inFile) != want {
				t.Fatalf("KEPT %d in memory and %d in the file, want %d", len(kept), len(inFile), want)
			}
			if x.before {
				isA("in memory", &kept[0])
				isA("in the file", inFile[0].Chat)
				c.wrote("zero", "A", "B")
			} else {
				c.wrote("zero", "B")
			}
			if got := cloudRunning(c.update(`"paused":true`)); got != x.before {
				t.Errorf("said to go on: %v", got)
			}
		})
	}
}

// A given-up record that an earlier file has with what was said is reduced in memory when it is read. Reading writes nothing:
// the file can have what this Bridge does not keep, and saving cuts and changes what it does. The text goes with the next
// ordinary save, which leaves the other records as they are.
func TestCloudReadingOldRecordsWritesNothing(t *testing.T) {
	const words = "synthetic words 91c4"
	since := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	givenUp := func(account string) SessionBinding {
		return SessionBinding{SessionID: "pac-asst-0000000000aa", AccountID: account, Provider: "cursor_cloud", Items: []Item{{ID: "x-1", Seq: 1, Role: "user", Kind: "text", Text: words}},
			Chat: &ChatBinding{Format: chatFormat, ID: "bc-00000000-0000-0000-0000-0000000000aa", Unsure: chatSending, Req: "r", Closed: true, GaveUp: true,
				Stopped: true, StopSince: since, Posted: []string{"m-old"}}}
	}
	active := func(sid, account string) SessionBinding {
		return SessionBinding{SessionID: sid, AccountID: account, Provider: "cursor_cloud", Title: "open", Items: []Item{{ID: "z-1", Seq: 1, Role: "user", Kind: "text", Text: "kept " + account}},
			Chat: &ChatBinding{Format: chatFormat, ID: "bc-00000000-0000-0000-0000-0000000000cc", Unsure: chatSending, UnsureMsg: "m-open", Req: "q", Posted: []string{"m-open"}, Lost: []string{"m-lost"}}}
	}
	same := func(t *testing.T, got, want SessionBinding) {
		t.Helper()
		if len(got.Items) != 1 || got.Items[0].Text != want.Items[0].Text || got.Title != want.Title || got.AccountID != want.AccountID ||
			got.Chat.ID != want.Chat.ID || got.Chat.Req != want.Chat.Req || got.Chat.Unsure != want.Chat.Unsure || got.Chat.UnsureMsg != want.Chat.UnsureMsg ||
			!slices.Equal(got.Chat.Posted, want.Chat.Posted) || !slices.Equal(got.Chat.Lost, want.Chat.Lost) || got.Chat.Closed || got.Chat.GaveUp {
			t.Errorf("the open record became %+v, %+v", got, got.Chat)
		}
	}
	c := newCloudEnv(t)
	c.fleetEnv.stop()
	c.gone()
	member := NewFleet(c.opts).memberOptions(c.acct.AccountID)
	alone := c.opts // what "runtime" uses for one file with all accounts
	alone.StatePath = t.TempDir() + "/all.json"
	for _, x := range []struct {
		name   string
		opts   Options
		file   string // where the records are
		shared bool   // not the file that is saved to
		others []SessionBinding
	}{
		{"its own file, with an open one", member, member.StatePath, false, []SessionBinding{active("pac-asst-0000000000cc", c.acct.AccountID)}},
		{"one file, no account named, two cloud accounts", alone, alone.StatePath, false, []SessionBinding{active("pac-asst-0000000000cc", c.acct.AccountID), active("pac-asst-0000000000dd", "another")}},
		{"the shared file", member, c.opts.StatePath, true, []SessionBinding{active("pac-asst-0000000000dd", "another")}},
	} {
		t.Run(x.name, func(t *testing.T) {
			if x.shared {
				if err := os.Remove(x.opts.StatePath); err != nil && !errors.Is(err, os.ErrNotExist) { // the test's own
					t.Fatal(err)
				}
			}
			if err := saveState(x.file, append([]SessionBinding{givenUp(c.acct.AccountID)}, x.others...)); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(x.file)
			if err != nil || !strings.Contains(string(before), words) {
				t.Fatalf("not the file to begin with: %v", err)
			}
			b := New(x.opts)
			if err := b.loadPersistedState(t.Context()); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(x.file)
			if err != nil || string(after) != string(before) {
				t.Errorf("reading it changed the file: %v", err)
			}
			b.mu.Lock()
			if len(b.closing) != 1 || len(b.closing[0].items)+len(b.closing[0].itemByID)+len(b.closing[0].binding.Items) != 0 || b.closing[0].lastText != "" {
				t.Error("in memory it still has what was said")
			}
			err = b.persistStateLocked()
			b.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			saved, err := loadState(x.opts.StatePath)
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]SessionBinding{}
			for _, sb := range saved {
				found[sb.SessionID] = sb
			}
			g, ok := found["pac-asst-0000000000aa"]
			if !ok || len(g.Items) != 0 || !g.Chat.GaveUp || !g.Chat.open() || !g.Chat.StopSince.Equal(since) {
				t.Errorf("saved as %+v, %+v", g, g.Chat)
			}
			for _, o := range x.others {
				got, ok := found[o.SessionID]
				if x.shared { // stays where it was, for its own account to read
					if ok {
						t.Error("another account's record was taken over")
					}
					continue
				}
				if !ok {
					t.Errorf("%s is gone", o.SessionID)
					continue
				}
				same(t, got, o)
			}
			if raw, err := os.ReadFile(x.file); x.shared && (err != nil || string(raw) != string(before)) {
				t.Errorf("the shared file was written: %v", err)
			}
		})
	}
}

// A record that lacks its agent's id and says that something is not known is not nothing.
func TestCloudUnknownWithoutAnIDIsNotStopped(t *testing.T) {
	for name, k := range map[string]ChatBinding{
		"sending, closed":  {Format: chatFormat, Unsure: chatSending, Closed: true, Stopped: true},
		"starting, closed": {Format: chatFormat, Unsure: chatStarting, Closed: true, Stopped: true},
		"given up":         {Format: chatFormat, Unsure: chatSending, Closed: true, GaveUp: true, Stopped: true},
		"old, awaiting":    {RunID: "run-00000000-0000-0000-0000-0000000000bb", Awaiting: true, Closed: true},
		"open":             {Format: chatFormat, Unsure: chatSending},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.fleetEnv.stop()
			c.gone()
			if err := saveState(c.statePath(), []SessionBinding{{SessionID: "pac-asst-0000000000aa", AccountID: c.acct.AccountID, Provider: "cursor_cloud", Chat: &k}}); err != nil {
				t.Fatal(err)
			}
			c.run()
			c.p = c.peer(c.acct)
			for range 2 {
				if !cloudRunning(c.update(`"paused":true`)) {
					t.Error("UNKNOWN TAKEN FOR STOPPED when it was paused")
				}
				if g := c.record("pac-asst-0000000000aa").Chat; g.Unsure == "" {
					t.Errorf("the mark is gone: %+v", g)
				}
				c.gone()
				c.update(`"paused":false`)
				c.p = c.peer(c.acct)
			}
			if !c.remove(false) {
				t.Error("UNKNOWN TAKEN FOR STOPPED when it was removed")
			}
			c.writes(0)
		})
	}
}

type countWarnings struct {
	slog.Handler
	n *atomic.Int32
}

func (h countWarnings) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn && strings.Contains(r.Message, "not confirmed to have stopped") {
		h.n.Add(1)
	}
	return nil
}
func (countWarnings) Enabled(context.Context, slog.Level) bool { return true }

// The day is over while B is on its way: the background waits for B, and does not turn over and over until it ends.
func TestCloudOverdueWaitsForTheRequest(t *testing.T) {
	var ahead atomic.Int64
	warned, w := new(atomic.Int32), &waiting{}
	c := quickClose(t, func(o *Options) {
		o.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		o.Log, o.waits = slog.New(countWarnings{slog.DiscardHandler, warned}), w.note
	})
	c.atService = func() {
		c.stopTurn()
		ahead.Add(int64(24 * time.Hour))
	}
	s, reqB, answered, release, sent := c.closedInFlight(cursortest.Fault{Status: 409, Code: "agent_busy"})
	eventually(t, "the background to wait or to turn over", func() bool { return w.count("overdue", reqB) > 0 || warned.Load() > 3 })
	if k := warned.Load(); k > 0 {
		t.Errorf("TURNED OVER %d times while B was on its way", k)
	}
	if n := w.count("overdue", reqB); n != 1 {
		t.Errorf("NOT WAITING: %d waits for B by name, want 1", n)
	}
	release()
	refusedForSure(t, within(t, "B's end", sent))
	c.backgroundDone(s)
	if answered.Load() != 1 {
		t.Errorf("B was answered %d times", answered.Load())
	}
}
