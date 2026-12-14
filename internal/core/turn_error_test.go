package core

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// A session's last turn error is shown only while it is neither running nor waiting: a new turn under way clears it.
func TestSessionViewLastTurnError(t *testing.T) {
	for _, c := range []struct {
		ref  map[string]string
		want string
	}{
		{map[string]string{"status": "idle", "last_turn_error": protocol.TurnStoppedEarly}, protocol.TurnStoppedEarly},
		{map[string]string{"last_turn_error": "conversation_lost"}, "conversation_lost"},
		{map[string]string{"status": "running", "last_turn_error": protocol.TurnStoppedEarly}, ""},
		{map[string]string{"status": "waiting", "last_turn_error": protocol.TurnStoppedEarly}, ""},
		{map[string]string{"status": "done"}, ""},
	} {
		if got := sessionView(store.Session{Ref: c.ref}).LastTurnError; got != c.want {
			t.Errorf("%v: %q, want %q", c.ref, got, c.want)
		}
	}
}

// A send held back after the service refused in its answer says so, not a bare "used up".
func TestExhaustedSendMessageFromAnswer(t *testing.T) {
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC).UnixMilli()
	acct := store.Account{Provider: "gemini_tasks", DisplayName: "Gemini · ada"}
	q := &protocol.Quota{State: protocol.QuotaExhausted, SourceNote: provider.QuotaLimitedSource, ResetsAt: now + 2*3600_000}
	if got := exhaustedSendMessage(acct, q, now); !strings.Contains(got, "上一次回答提示已达用量上限") || !strings.Contains(got, "2 小时后") {
		t.Fatalf("with a reset = %q", got)
	}
	q.ResetsAt = 0
	if got := exhaustedSendMessage(acct, q, now); !strings.Contains(got, "上一次回答提示已达用量上限") {
		t.Fatalf("without = %q", got)
	}
	other := &protocol.Quota{State: protocol.QuotaExhausted, Details: []protocol.Quota{{State: protocol.QuotaExhausted, SourceNote: provider.QuotaLimitedSource}}}
	if !quotaFromAnswer(other) || quotaFromAnswer(&protocol.Quota{State: protocol.QuotaExhausted, SourceNote: "gemini:usage"}) || quotaFromAnswer(nil) {
		t.Fatal("quotaFromAnswer")
	}
}
