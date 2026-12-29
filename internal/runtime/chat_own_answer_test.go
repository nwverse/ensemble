package runtime

import (
	"strings"
	"testing"
)

// A cloud agent's tool call runs only after the owner's own answer to this very card, and then once. An allow that
// somebody else gave for them, or that Persona repeats from an earlier "always allow", runs nothing, sends nothing back to
// the cloud and leaves no mark that a tool may have run.
func TestCloudToolsNeedTheOwnersOwnAnswer(t *testing.T) {
	for _, x := range []struct {
		name   string
		allow  bool
		answer map[string]any
		runs   bool
	}{
		{name: "refused"},
		{name: "allowed by the owner", allow: true, runs: true},
		{name: "always allowed by the owner", allow: true, answer: map[string]any{"always": true}, runs: true},
		{name: "allowed for the owner by the assistant", allow: true, answer: map[string]any{"answered_by": "assistant", "reason": "autonomous"}},
		{name: "allowed by someone unknown", allow: true, answer: map[string]any{"answered_by": "someone"}},
		{name: "allowed from an earlier always", allow: true, answer: map[string]any{"always": true, "remembered": true}},
		{name: "both", allow: true, answer: map[string]any{"answered_by": "assistant", "remembered": true}},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := newCloudEnv(t)
			c.node.mu.Lock()
			c.node.allow, c.node.answer = x.allow, x.answer
			c.node.mu.Unlock()
			c.mustSend("go")
			c.srv.Latest().End("FINISHED", toolCall)
			posts, calls := 1, 0
			if x.runs {
				posts, calls = 2, 1
				eventually(t, "the result to be sent", func() bool { return len(c.srv.Posts()) == 2 })
				if p := c.srv.Posts()[1]; !strings.HasPrefix(p.Text(), "<persona-tool-result") {
					t.Fatalf("sent %s", p.Raw)
				}
				c.srv.Latest().End("FINISHED", "sent it")
				c.answered("sent it")
			} else {
				c.settled("the refusal", func(SessionRow) bool { return c.node.asks == 1 })
				c.notRun(t)
			}
			c.asked(t, 1, calls)
			c.writes(posts)

			// The same message once more, as after a reconnect, neither asks nor runs again.
			if err := c.send("go"); err != nil {
				t.Fatal(err)
			}
			c.asked(t, 1, calls)
			c.writes(posts)
		})
	}

	// The owner's answer counts for one call: the next one in the same turn needs its own.
	t.Run("the next call is allowed by the assistant", func(t *testing.T) {
		c := newCloudEnv(t)
		c.node.mu.Lock()
		c.node.allow = true
		c.node.mu.Unlock()
		c.mustSend("go")
		c.srv.Latest().End("FINISHED", toolCall)
		eventually(t, "the result to be sent", func() bool { return len(c.srv.Posts()) == 2 })
		c.node.mu.Lock()
		c.node.answer = map[string]any{"answered_by": "assistant", "reason": "autonomous"}
		c.node.mu.Unlock()
		c.srv.Latest().End("FINISHED", toolCall)
		c.settled("the refusal", func(SessionRow) bool { return c.node.asks == 2 })
		c.notRun(t)
		c.asked(t, 2, 1)
		c.writes(2)
	})
}

// asked checks how many cards were shown and how many tools ran.
func (c *cloudEnv) asked(t *testing.T, asks, calls int) {
	t.Helper()
	c.node.mu.Lock()
	defer c.node.mu.Unlock()
	if c.node.asks != asks || c.node.calls != calls {
		t.Errorf("cards=%d calls=%d, want %d, %d", c.node.asks, c.node.calls, asks, calls)
	}
}

// notRun checks that the conversation says that the tool did not run, and that nothing saved says that it may have.
func (c *cloudEnv) notRun(t *testing.T) {
	t.Helper()
	if got := c.texts(); len(got) == 0 || !strings.Contains(got[len(got)-1], "没有执行工具「mail_send」：你没有亲自同意") {
		t.Errorf("conversation = %q", got)
	}
	if tool := c.record(c.sid).Chat.Tool; tool != "" {
		t.Errorf("saved as if %q may have run", tool)
	}
}
