package companion

import "testing"

func TestCompanionThreadIsolation(t *testing.T) {
	r := Reply{Mode: "persona-companion", Available: true, Turns: make([]Turn, 1)}
	thread := Request{Op: "thread"}
	if !r.ValidFor(thread) {
		t.Fatal("valid thread rejected")
	}
	for _, op := range []string{"capabilities", "sessions", "task", "submit"} {
		if r.ValidFor(Request{Op: op}) {
			t.Fatalf("conversation leaked through %s", op)
		}
	}
	r.Accounts = []Account{{}}
	if r.ValidFor(thread) {
		t.Fatal("unexpected account payload accepted")
	}
	r.Accounts = nil
	r.Turns = make([]Turn, 101)
	if r.ValidFor(thread) {
		t.Fatal("oversized response accepted")
	}
}
