package core

import (
	"fmt"
	"testing"
)

func TestStartReceipts(t *testing.T) {
	c := New(Options{WatchLimit: -1})
	t.Cleanup(c.Close)
	s, err := c.Space(t.Context(), DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.StartReceipt(t.Context(), "r0"); ok || err != nil {
		t.Fatalf("empty: %v %v", ok, err)
	}
	for i := range startReceiptsMost + 5 {
		if err := s.PutStartReceipt(t.Context(), StartReceipt{ID: fmt.Sprintf("r%d", i), Call: "c"}); err != nil {
			t.Fatal(err)
		}
	}
	last := fmt.Sprintf("r%d", startReceiptsMost+4)
	if err := s.PutStartReceipt(t.Context(), StartReceipt{ID: last, Call: "c", Text: "done"}); err != nil {
		t.Fatal(err)
	}
	if r, ok, err := s.StartReceipt(t.Context(), last); err != nil || !ok || r.Text != "done" {
		t.Fatalf("replaced: %+v %v %v", r, ok, err)
	}
	if _, ok, _ := s.StartReceipt(t.Context(), "r0"); ok {
		t.Fatal("the oldest was kept")
	}
	if _, ok, _ := s.StartReceipt(t.Context(), "r5"); !ok {
		t.Fatal("one of the latest was dropped")
	}
}
