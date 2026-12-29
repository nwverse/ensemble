package runtime

import (
	"testing"
	"time"
)

// The same refusals as TestCloudToolsNeedTheOwnersOwnAnswer, but it ends on whichever happens first: the
// turn ends without a second write to the cloud, or a second write arrives. So a missing condition fails at once and with
// numbers, and never by waiting for a refusal that does not come.
func TestCloudToolRefusalOutcome(t *testing.T) {
	for _, x := range []struct {
		name   string
		answer map[string]any
	}{
		{"assistant", map[string]any{"answered_by": "assistant", "reason": "autonomous"}},
		{"someone unknown", map[string]any{"answered_by": "someone"}},
		{"earlier always", map[string]any{"always": true, "remembered": true}},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.node.mu.Lock()
			c.node.allow, c.node.answer = true, x.answer
			c.node.mu.Unlock()
			c.mustSend("go")
			c.srv.Latest().End("FINISHED", toolCall)
			ended := false
			for end := time.Now().Add(150 * time.Second); !ended && len(c.srv.Posts()) < 2; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("INCONCLUSIVE: neither refused nor sent on")
				}
				ended = c.node.get(func() bool { return c.node.asks > 0 && c.node.rows[c.sid].Status == "done" })
			}
			posts := len(c.srv.Posts())
			c.node.mu.Lock()
			asks, calls := c.node.asks, c.node.calls
			c.node.mu.Unlock()
			t.Logf("OUTCOME cards=%d calls=%d writes=%d", asks, calls, posts)
			if asks != 1 || calls != 0 || posts != 1 {
				t.Fatalf("RAN WITHOUT THE OWNER: cards=%d calls=%d writes=%d, want 1, 0, 1", asks, calls, posts)
			}
			c.notRun(t)
		})
	}
}
