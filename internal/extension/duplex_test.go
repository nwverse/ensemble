package extension

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/ensemble/internal/companion"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/persona/sdk/go/ext"
	_ "modernc.org/sqlite"
)

// fakeDecisions is the hub's decision list: one card per ref, as the hub keeps them.
type fakeDecisions struct {
	mu    sync.Mutex
	cards []ext.OutsideDecision
	refs  map[string]int
}

func (f *fakeDecisions) RaiseDecision(_ context.Context, r ext.RaiseDecisionRequest) (ext.RaiseDecisionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i, ok := f.refs[r.Ref]; ok {
		return ext.RaiseDecisionResult{Decision: f.cards[i]}, nil
	}
	f.refs[r.Ref] = len(f.cards)
	d := ext.OutsideDecision{ID: fmt.Sprintf("odc_%d", len(f.cards)), State: ext.OutsideDecisionPending,
		Source: ext.OutsideDecisionSource{Kind: ext.OutsideDecisionSourceExtension, Name: "personal-agent-club"},
		Title:  r.Title, Background: r.Background, WhyOwner: r.WhyOwner, Options: r.Options, Default: "never"}
	f.cards = append(f.cards, d)
	return ext.RaiseDecisionResult{Decision: d, Inserted: true}, nil
}

func (f *fakeDecisions) GetDecision(_ context.Context, id string) (ext.OutsideDecision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.cards {
		if d.ID == id {
			return d, nil
		}
	}
	return ext.OutsideDecision{}, companion.ErrNotFound
}

func (f *fakeDecisions) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.cards)
}

func (f *fakeDecisions) approve(i int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cards[i].State = ext.OutsideDecisionAnswered
	f.cards[i].Answer = &ext.OutsideDecisionAnswer{Option: "Approve exact text task", AnsweredBy: ext.OutsideAnswerOwner, AnsweredAt: time.Now()}
}

type duplexEnv struct {
	*fakeDecisions
	t       *testing.T
	host    *duplexHost
	account string
	session string
}

const duplexText = "companion fixture text"

// withDuplex runs body on the test's fake clock with one echo account that takes confirmed sends.
func withDuplex(t *testing.T, body func(e *duplexEnv)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "consent.sqlite")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		club := core.New(core.Options{Registry: provider.NewRegistry(echo.New()), FollowUps: []time.Duration{}})
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		defer func() {
			cancel()
			time.Sleep(time.Hour) // the finished jobs' cleanup timers
			club.Close()
			db.Close()
		}()
		space, err := club.Space(ctx, core.DefaultSpace)
		if err != nil {
			t.Fatal(err)
		}
		a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "echo", Credential: "echo-fixture"})
		if err != nil {
			t.Fatal(err)
		}
		journal, err := companion.OpenConsentStore(db)
		if err != nil {
			t.Fatal(err)
		}
		cfg := &Config{CompanionContent: true, CompanionSend: true, CompanionAccountIDs: []string{a.AccountID}}
		e := &duplexEnv{fakeDecisions: &fakeDecisions{refs: map[string]int{}}, t: t, account: a.AccountID,
			session: core.SessionKey("echo", a.AccountID, "main")}
		e.host = &duplexHost{root: ctx, space: space, config: func() *Config { return cfg }, epoch: "run",
			jobs: map[string]companion.Task{}, journal: journal, decisions: e.fakeDecisions}
		e.control("confirm")
		body(e)
	})
}

func (e *duplexEnv) control(level string) {
	e.t.Helper()
	if _, err := e.host.space.UpdateAccount(e.t.Context(), protocol.UpdateAccountParams{AccountID: e.account, AssistantControl: &level}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *duplexEnv) submit(key string) (int, companion.Task) {
	var out companion.Reply
	code := e.host.handle(e.t.Context(), companion.Request{Op: "submit", AccountID: e.account,
		SessionID: companionSessionID(e.account, e.session), IdempotencyKey: key, Text: duplexText}, &out)
	if out.Task == nil {
		return code, companion.Task{}
	}
	return code, *out.Task
}

func (e *duplexEnv) want(id, state string, sent int) {
	e.t.Helper()
	var out companion.Reply
	if code := e.host.handle(e.t.Context(), companion.Request{Op: "task", TaskID: id}, &out); code != http.StatusOK || out.Task.State != state {
		e.t.Fatalf("task: %d %+v, want %s", code, out.Task, state)
	}
	e.wantSent(sent)
}

func (e *duplexEnv) wantSent(want int) {
	e.t.Helper()
	p, err := e.host.space.Messages(e.t.Context(), protocol.MessagesParams{SessionKey: e.session, Limit: 50})
	if err != nil {
		e.t.Fatal(err)
	}
	n := 0
	for _, m := range p.Messages {
		for _, b := range m.Blocks {
			if m.Role == protocol.RoleUser && b.Text == duplexText {
				n++
			}
		}
	}
	if n != want {
		e.t.Fatalf("sent %d times, want %d", n, want)
	}
}

func TestDuplexApprovedInTimeSendsOnce(t *testing.T) {
	withDuplex(t, func(e *duplexEnv) {
		_, j := e.submit("k")
		time.Sleep(9 * time.Minute)
		e.want(j.ID, "pending_approval", 0)
		e.approve(0)
		time.Sleep(10 * time.Second)
		e.want(j.ID, "delivered", 1)
		if code, again := e.submit("k"); code != http.StatusOK || !again.Duplicate || again.ID != j.ID {
			t.Fatalf("repeat after delivery: %d %+v", code, again)
		}
		time.Sleep(time.Hour) // the job is forgotten, the journal is not
		if code, _ := e.submit("k"); code != http.StatusConflict {
			t.Fatalf("repeat after an hour: %d", code)
		}
		time.Sleep(time.Minute)
		e.wantSent(1)
		if e.count() != 1 {
			t.Fatalf("%d cards, want 1", e.count())
		}
	})
}

func TestDuplexApprovalWindow(t *testing.T) {
	// While the first job is still listed, and after it is forgotten.
	for _, wait := range []time.Duration{time.Minute, 31 * time.Minute} {
		t.Run(wait.String(), func(t *testing.T) {
			withDuplex(t, func(e *duplexEnv) {
				_, first := e.submit("k")
				time.Sleep(11 * time.Minute)
				e.approve(0)
				time.Sleep(wait)
				e.wantSent(0)
				code, second := e.submit("k")
				if code != http.StatusOK || second.State != "pending_approval" || second.ID == first.ID || e.count() != 2 {
					t.Fatalf("repeat: %d %+v, %d cards; want a new question", code, second, e.count())
				}
				time.Sleep(time.Minute)
				e.want(second.ID, "pending_approval", 0)
				e.approve(1)
				time.Sleep(10 * time.Second)
				e.want(second.ID, "delivered", 1)
			})
		})
	}
}

func TestDuplexControlOffEndsPendingRequests(t *testing.T) {
	for _, level := range []string{"off", "read"} {
		t.Run(level, func(t *testing.T) {
			withDuplex(t, func(e *duplexEnv) {
				_, j := e.submit("k")
				e.control(level)
				e.control("confirm") // at once: no poll sees the account switched off
				e.approve(0)
				time.Sleep(10 * time.Second)
				e.want(j.ID, "denied", 0)
				if code, _ := e.submit("k"); code != http.StatusConflict {
					t.Fatalf("old request again: %d", code)
				}
				code, next := e.submit("k2")
				if code != http.StatusOK || e.count() != 2 {
					t.Fatalf("new request: %d, %d cards", code, e.count())
				}
				time.Sleep(time.Minute)
				e.want(next.ID, "pending_approval", 0)
				e.approve(1)
				time.Sleep(10 * time.Second)
				e.want(next.ID, "delivered", 1)
			})
		})
	}
}
