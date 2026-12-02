package demo

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

func TestDemoClubSeedsUnifiedConversationalHub(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	now := fixed
	club, err := NewClub(ctx, "0.7.19-test", core.Options{
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer club.Close()

	call := func(method string, params, out any) error {
		var raw json.RawMessage
		if params != nil {
			b, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			raw = b
		}
		res, err := club.Call(ctx, core.DefaultSpace, method, raw)
		if err != nil {
			return err
		}
		if out != nil {
			b, _ := json.Marshal(res)
			return json.Unmarshal(b, out)
		}
		return nil
	}

	var status protocol.StatusResult
	if err := call("agentsrc.status", nil, &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Accounts) != 6 {
		t.Fatalf("expected 6 demo accounts, got %d", len(status.Accounts))
	}

	byProvider := map[string]protocol.Account{}
	for _, a := range status.Accounts {
		byProvider[a.Provider] = a
		raw, _ := json.Marshal(a)
		if strings.Contains(string(raw), "synth-cred-") {
			t.Fatalf("demo credential leaked in account view: %s", raw)
		}
	}
	if byProvider["gemini_tasks"].Quota == nil || byProvider["gemini_tasks"].Quota.State != protocol.QuotaOK {
		t.Fatalf("gemini quota: %+v", byProvider["gemini_tasks"].Quota)
	}
	if len(byProvider["gemini_tasks"].AvailableModels) < 3 {
		t.Fatalf("gemini models: %+v", byProvider["gemini_tasks"].AvailableModels)
	}
	if byProvider["claude_duet"].Quota == nil || byProvider["claude_duet"].Quota.State != protocol.QuotaLow {
		t.Fatalf("claude quota: %+v", byProvider["claude_duet"].Quota)
	}
	if byProvider["groq"].Quota == nil || byProvider["groq"].Quota.State != protocol.QuotaExhausted {
		t.Fatalf("groq quota: %+v", byProvider["groq"].Quota)
	}

	var sessions protocol.SessionsResult
	if err := call("agentsrc.sessions", nil, &sessions); err != nil {
		t.Fatal(err)
	}
	if len(sessions.Sessions) < 7 {
		t.Fatalf("expected >=7 sessions, got %d", len(sessions.Sessions))
	}

	unreadTotal := 0
	var geminiAuditKey, groqKey string
	for _, s := range sessions.Sessions {
		unreadTotal += s.UnreadCount
		if s.Provider == "gemini_tasks" && strings.Contains(s.SessionKey, "task-release-audit") {
			geminiAuditKey = s.SessionKey
		}
		if s.Provider == "groq" {
			groqKey = s.SessionKey
		}
	}
	if unreadTotal < 4 {
		t.Fatalf("expected unread sessions in demo hub, got total unread=%d", unreadTotal)
	}
	if geminiAuditKey == "" || groqKey == "" {
		t.Fatalf("missing expected session keys: gemini=%q groq=%q", geminiAuditKey, groqKey)
	}

	var live protocol.LiveState
	if err := call("club.live", protocol.SessionParams{SessionKey: geminiAuditKey}, &live); err != nil {
		t.Fatal(err)
	}
	if !live.Supported || !live.WaitingForUser {
		t.Fatalf("expected waitingForUser on gemini audit session, got %+v", live)
	}

	var leases protocol.ListFollowLeasesResult
	if err := call("club.leases.list", protocol.ListFollowLeasesParams{AccountID: byProvider["gemini_tasks"].AccountID, ActiveOnly: true}, &leases); err != nil {
		t.Fatal(err)
	}
	if len(leases.Leases) != 1 || leases.Leases[0].RemainingTurns != 6 {
		t.Fatalf("expected 1 active FollowLease with 6 remaining turns, got %+v", leases.Leases)
	}

	// Sending into Gemini Tasks succeeds and clears waitingForUser.
	now = now.Add(5 * time.Second)
	var sent protocol.Message
	if err := call("agentsrc.send", protocol.SendParams{
		SessionKey: geminiAuditKey,
		ClientID:   "11111111-2222-4333-8444-555555555555",
		Text:       "A：提交 flake 隔离补丁并重跑全量流水线",
		Model:      "Gemini 2.5 Flash",
	}, &sent); err != nil {
		t.Fatalf("send into gemini: %v", err)
	}

	// Sending into exhausted Groq account triggers real core QUOTA_EXHAUSTED guard.
	err = call("agentsrc.send", protocol.SendParams{
		SessionKey: groqKey,
		ClientID:   "22222222-2222-4333-8444-555555555555",
		Text:       "test exhausted guard",
	}, nil)
	if protocol.ReasonOf(err) != protocol.ReasonQuotaExhausted {
		t.Fatalf("expected QUOTA_EXHAUSTED, got %v (reason=%q)", err, protocol.ReasonOf(err))
	}

	// Starting a new task session works end-to-end.
	var created protocol.Session
	if err := call("club.sessions.start", protocol.StartSessionParams{
		AccountID: byProvider["gemini_tasks"].AccountID,
		Title:     "检查 Standalone UI 截图管线",
		Text:      "验证无头浏览器高分屏渲染与双语切换。",
		Model:     "Gemini 2.5 Pro",
	}, &created); err != nil {
		t.Fatalf("start session: %v", err)
	}
	if created.Kind != protocol.KindTask || created.Title != "检查 Standalone UI 截图管线" {
		t.Fatalf("created session: %+v", created)
	}
}
