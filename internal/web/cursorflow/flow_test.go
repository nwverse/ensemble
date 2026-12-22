package cursorflow

import (
	"context"
	"encoding/json"
	"github.com/nwverse/ensemble/internal/conformance"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReviewScopeExpiryAndConcurrentConsume(t *testing.T) {
	f := New(nil, "one", nil)
	g := New(nil, "two", nil)
	newReview := func() string { return f.issue(review{account: "a"}) }
	ticket := newReview()
	if _, ok := g.take(ticket, "a"); ok {
		t.Fatal("foreign space")
	}
	if _, ok := f.take(ticket, "other"); ok {
		t.Fatal("other account")
	}
	ticket = newReview()
	f.pending[ticket] = review{account: "a", expires: time.Now().Add(-time.Second)}
	if _, ok := f.take(ticket, "a"); ok {
		t.Fatal("expired review")
	}
	ticket = newReview()
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, ok := f.take(ticket, "a"); ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("consumed %d times", wins.Load())
	}
}

func TestRejectUnconfirmedOrChangedSelection(t *testing.T) {
	club, _ := conformance.NewClub(t)
	f := New(club, "default", func(context.Context, string, json.RawMessage) error { return nil })
	for _, p := range []input{{Account: "a"}, {Account: "a", Confirm: true, Name: "different"}, {Account: "a", Confirm: true, Platform: "ubuntu"}} {
		p.Ticket = f.issue(review{account: "a"})
		raw, _ := json.Marshal(p)
		got, err := f.Call(context.Background(), Start, raw)
		if err != nil || got.(result).Blocked != "expired" {
			t.Fatal("accepted unreviewed launch")
		}
	}
}
