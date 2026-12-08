package mcpgw

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fastWaits makes one wait_sec 100 ms and a poll 5 ms, so the long-poll tests take well under a second.
func fastWaits(e *env) {
	e.gw.inboxPollEvery = 5 * time.Millisecond
	e.gw.inboxWaitUnit = 100 * time.Millisecond
}

type pullResult struct {
	items []InboxItem
	next  int64
	err   error
	took  time.Duration
}

func (e *env) pull(ctx context.Context, account string, args map[string]any) pullResult {
	raw, _ := json.Marshal(args)
	start := time.Now()
	out, err := e.gw.inboxPull(ctx, caller{Token: Token{AccountID: account, Tier: TierL0}}, raw)
	r := pullResult{err: err, took: time.Since(start)}
	if err == nil {
		m := out.(map[string]any)
		r.items, r.next = m["items"].([]InboxItem), m["next_cursor"].(int64)
	}
	return r
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestInboxPullWaitWakesOnNewItem(t *testing.T) {
	e := newEnv(t)
	fastWaits(e)
	ctx := context.Background()
	first, _ := e.store.PostInbox(ctx, "acct_a", "t1", "note", map[string]any{"text": "old"}, e.clock.Now())
	done := make(chan pullResult, 1)
	go func() { done <- e.pull(ctx, "acct_a", map[string]any{"ack_cursor": first, "wait_sec": 25}) }()
	waitFor(t, "the pull to wait", func() bool { return e.gw.inboxWaits.inFlight("acct_a") == 1 })
	// Another account's item and another task's item do not wake it.
	_, _ = e.store.PostInbox(ctx, "acct_b", "t1", "note", map[string]any{"text": "b"}, e.clock.Now())
	seq, _ := e.store.PostInbox(ctx, "acct_a", "t1", "note", map[string]any{"text": "new"}, e.clock.Now())
	r := <-done
	if r.err != nil || len(r.items) != 1 || r.items[0].Seq != seq || r.next != seq {
		t.Fatalf("woken pull: %+v", r)
	}
	if r.took >= 25*e.gw.inboxWaitUnit {
		t.Fatalf("not woken early: %v", r.took)
	}
	if n := e.gw.inboxWaits.inFlight("acct_a"); n != 0 {
		t.Fatalf("slot not released: %d", n)
	}
}

func TestInboxPullWaitTaskFilter(t *testing.T) {
	e := newEnv(t)
	fastWaits(e)
	ctx := context.Background()
	done := make(chan pullResult, 1)
	go func() { done <- e.pull(ctx, "acct_a", map[string]any{"task_id": "t2", "wait_sec": 25}) }()
	waitFor(t, "the pull to wait", func() bool { return e.gw.inboxWaits.inFlight("acct_a") == 1 })
	_, _ = e.store.PostInbox(ctx, "acct_a", "t1", "note", map[string]any{"text": "other task"}, e.clock.Now())
	time.Sleep(20 * time.Millisecond)
	seq, _ := e.store.PostInbox(ctx, "acct_a", "t2", "note", map[string]any{"text": "mine"}, e.clock.Now())
	if r := <-done; r.err != nil || len(r.items) != 1 || r.items[0].Seq != seq {
		t.Fatalf("task-filtered pull: %+v", r)
	}
}

func TestInboxPullWaitTimesOut(t *testing.T) {
	e := newEnv(t)
	fastWaits(e)
	ctx := context.Background()
	seq, _ := e.store.PostInbox(ctx, "acct_a", "", "note", map[string]any{"text": "seen"}, e.clock.Now())
	r := e.pull(ctx, "acct_a", map[string]any{"ack_cursor": seq, "wait_sec": 2})
	if r.err != nil || len(r.items) != 0 || r.next != seq {
		t.Fatalf("timed-out pull: %+v", r)
	}
	if r.took < 2*e.gw.inboxWaitUnit || r.took > 2*time.Second {
		t.Fatalf("waited %v for wait_sec=2 (unit %v)", r.took, e.gw.inboxWaitUnit)
	}
	if n := e.gw.inboxWaits.inFlight("acct_a"); n != 0 {
		t.Fatalf("slot not released: %d", n)
	}
}

func TestInboxPullWaitCancelled(t *testing.T) {
	e := newEnv(t)
	e.gw.inboxPollEvery = 5 * time.Millisecond // a wait_sec stays a real second: 25 s unless cancelled
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan pullResult, 1)
	go func() { done <- e.pull(ctx, "acct_a", map[string]any{"ack_cursor": 7, "wait_sec": 25}) }()
	waitFor(t, "the pull to wait", func() bool { return e.gw.inboxWaits.inFlight("acct_a") == 1 })
	cancel()
	select {
	case r := <-done:
		if r.err != nil || len(r.items) != 0 || r.next != 7 {
			t.Fatalf("cancelled pull: %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled pull did not return")
	}
	if n := e.gw.inboxWaits.inFlight("acct_a"); n != 0 {
		t.Fatalf("slot not released: %d", n)
	}
}

func TestInboxPullWaitPerAccountLimit(t *testing.T) {
	e := newEnv(t)
	e.gw.inboxPollEvery = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	results := make([]pullResult, maxInboxWaiters)
	for i := 0; i < maxInboxWaiters; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = e.pull(ctx, "acct_a", map[string]any{"wait_sec": 25})
		}(i)
	}
	waitFor(t, "two pulls to wait", func() bool { return e.gw.inboxWaits.inFlight("acct_a") == maxInboxWaiters })

	// The third waiting pull of the same account is refused at once, with a retry hint.
	r := e.pull(context.Background(), "acct_a", map[string]any{"wait_sec": 1})
	var te *toolError
	if !errors.As(r.err, &te) || te.Code != toolErrRateLimit || te.RetryAfter <= 0 || !strings.Contains(te.Message, "wait_sec=0") {
		t.Fatalf("third waiter: %+v", r)
	}
	if r.took > time.Second {
		t.Fatalf("refusal took %v", r.took)
	}
	// A pull without waiting, and a pull that finds something at once, need no slot.
	if r := e.pull(context.Background(), "acct_a", map[string]any{}); r.err != nil {
		t.Fatalf("wait_sec=0 while full: %v", r.err)
	}
	// Another account has its own slots.
	e.gw.inboxWaitUnit = 10 * time.Millisecond
	if r := e.pull(context.Background(), "acct_b", map[string]any{"wait_sec": 1}); r.err != nil {
		t.Fatalf("other account refused: %v", r.err)
	}

	// Once the waiters return, the slots are free again.
	cancel()
	wg.Wait()
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("waiter %d: %v", i, r.err)
		}
	}
	if n := e.gw.inboxWaits.inFlight("acct_a"); n != 0 {
		t.Fatalf("slots not released: %d", n)
	}
	if r := e.pull(context.Background(), "acct_a", map[string]any{"wait_sec": 1}); r.err != nil {
		t.Fatalf("after release: %v", r.err)
	}
	seq, _ := e.store.PostInbox(context.Background(), "acct_a", "", "note", map[string]any{"text": "x"}, e.clock.Now())
	if r := e.pull(context.Background(), "acct_a", map[string]any{"wait_sec": 1}); r.err != nil || len(r.items) != 1 || r.next != seq {
		t.Fatalf("pull with an item: %+v", r)
	}
}

func TestInboxPullWaitArguments(t *testing.T) {
	e := newEnv(t)
	fastWaits(e)
	_, tok := e.connect("acct_a", TierL0)
	at := tok["access_token"].(string)
	for _, bad := range []any{-1, 26, 1000, "5", 1.5} {
		if code := errCode(t, e.call(at, ToolInboxPull, map[string]any{"wait_sec": bad})); code != toolErrInvalid {
			t.Fatalf("wait_sec=%v: %s", bad, code)
		}
	}
	// wait_sec=0 (and absent) answers at once, as before.
	for _, args := range []map[string]any{{"wait_sec": 0}, {}} {
		start := time.Now()
		sc, isErr := structured(t, e.call(at, ToolInboxPull, args))
		if isErr || len(sc["items"].([]any)) != 0 || sc["next_cursor"].(float64) != 0 || time.Since(start) > time.Second {
			t.Fatalf("%v: %v", args, sc)
		}
	}
	// Over HTTP: a short wait with nothing new answers no items and the same cursor.
	sc, isErr := structured(t, e.call(at, ToolInboxPull, map[string]any{"ack_cursor": 3, "wait_sec": 1}))
	if isErr || len(sc["items"].([]any)) != 0 || sc["next_cursor"].(float64) != 3 {
		t.Fatalf("http wait: %v", sc)
	}
	if n := e.gw.inboxWaits.inFlight("acct_a"); n != 0 {
		t.Fatalf("slot not released: %d", n)
	}
	// tools/list shows the bounded parameter.
	def, _ := e.gw.toolByName(ToolInboxPull)
	var schema struct {
		Properties map[string]struct {
			Minimum *int `json:"minimum"`
			Maximum *int `json:"maximum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(def.Schema), &schema); err != nil {
		t.Fatal(err)
	}
	ws, ok := schema.Properties["wait_sec"]
	if !ok || ws.Minimum == nil || *ws.Minimum != 0 || ws.Maximum == nil || *ws.Maximum != maxInboxWaitSec {
		t.Fatalf("wait_sec schema: %s", def.Schema)
	}
	if !strings.Contains(def.Description, "wait_sec") {
		t.Fatal("description does not mention wait_sec")
	}
}

func TestWaitersReleaseOnce(t *testing.T) {
	var w waiters
	r1, ok1 := w.acquire("a", 2)
	r2, ok2 := w.acquire("a", 2)
	if _, ok3 := w.acquire("a", 2); !ok1 || !ok2 || ok3 {
		t.Fatal("limit not enforced")
	}
	r1()
	r1() // twice: still only one slot back
	if w.inFlight("a") != 1 {
		t.Fatalf("double release: %d", w.inFlight("a"))
	}
	// A panic inside the wait still gives the slot back (the release is deferred).
	func() {
		defer func() { _ = recover() }()
		defer r2()
		panic("boom")
	}()
	if w.inFlight("a") != 0 {
		t.Fatalf("after panic: %d", w.inFlight("a"))
	}
}
