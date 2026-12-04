package grokbot

import (
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/providertest"
)

// The Grok Bot app keeps one unread count per bot (ListGrokBotAgentStatuses' client state, as the app's sidebar
// badge reads it): the bot's main session carries it, its side sessions say nothing, and a bot without a client
// state is unknown. Proto3 JSON leaves a zero count out.
func TestListsEachBotsUnreadCountOnItsMainSession(t *testing.T) {
	base := routes(t)
	var statuses []providertest.Call
	up := providertest.Serve(t, func(c providertest.Call) providertest.Answer {
		switch method(c) {
		case "ListGrokBotAgents":
			return providertest.Answer{Body: map[string]any{"agents": []any{
				map[string]any{"agentId": "bot_alpha", "name": "Alpha", "viewerSessionId": ""},
				map[string]any{"agentId": "bot_beta", "name": "Beta", "viewerSessionId": "v1"},
				map[string]any{"agentId": "bot_gamma", "name": "Gamma", "viewerSessionId": "v2"},
			}}}
		case "ListGrokBotAgentStatuses":
			statuses = append(statuses, c)
			return providertest.Answer{Body: map[string]any{"statuses": []any{
				map[string]any{"agentId": "bot_alpha", "client": map[string]any{"agentId": "bot_alpha", "unreadCount": 3, "lastViewedAtMs": "1761700000000"}},
				map[string]any{"agentId": "bot_beta", "client": map[string]any{"agentId": "bot_beta", "lastViewedAtMs": "1761800000000"}},
				map[string]any{"agentId": "bot_gamma", "isRunning": true},
			}}}
		case "ListGrokBotAgentSessions":
			return base(c)
		}
		return providertest.Answer{Status: 404}
	})
	sessions, err := New(Options{Origin: up.URL}).ListSessions(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || string(statuses[0].Body) != `{"agentIds":["bot_alpha","bot_beta","bot_gamma"]}` {
		t.Fatalf("one statuses request for every bot: %+v", statuses)
	}
	got := map[string][2]any{}
	for _, s := range sessions {
		got[s.ExternalID] = [2]any{s.Unread, s.UnreadKnown}
	}
	want := map[string][2]any{"bot_alpha/": {3, true}, "bot_alpha/sess-side-42": {0, false}, "bot_beta/v1": {0, true}, "bot_gamma/v2": {0, false}}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: %v, want %v", id, got[id], w)
		}
	}
	// Statuses that cannot be read leave every bot unknown; the list itself still answers.
	broken := providertest.Serve(t, func(c providertest.Call) providertest.Answer {
		if method(c) == "ListGrokBotAgentStatuses" {
			return providertest.Answer{Status: 500}
		}
		return base(c)
	})
	sessions, err = New(Options{Origin: broken.URL}).ListSessions(ctx, key)
	if err != nil || len(sessions) == 0 {
		t.Fatal(sessions, err)
	}
	for _, s := range sessions {
		if s.UnreadKnown {
			t.Fatalf("%+v", s)
		}
	}
}

// ClearUnread is the app's own SetGrokBotAgentClientState {agentId, markRead: true}: nothing else is called.
func TestClearUnreadMarksTheBotRead(t *testing.T) {
	up := providertest.Serve(t, func(providertest.Call) providertest.Answer {
		return providertest.Answer{Body: map[string]any{"state": map[string]any{"agentId": "bot_alpha"}}}
	})
	a := New(Options{Origin: up.URL})
	if !provider.CanClearUnread(a) || !provider.ReportsUnread(a) || provider.ReadingClearsUnread(a) {
		t.Fatal("capabilities")
	}
	if err := a.ClearUnread(ctx, key, session); err != nil {
		t.Fatal(err)
	}
	calls := up.Calls()
	if len(calls) != 1 || calls[0].Path != "/aiserver.v1.GrokBotService/SetGrokBotAgentClientState" ||
		string(calls[0].Body) != `{"agentId":"bot_alpha","markRead":true}` {
		t.Fatalf("%+v", calls)
	}
	if err := a.ClearUnread(ctx, key, provider.SessionRef{ExternalID: "x", Ref: map[string]string{"botId": "bad id!"}}); err != nil || len(up.Calls()) != 1 {
		t.Fatal("a session without a bot called the service", err)
	}
	expired := providertest.Serve(t, func(providertest.Call) providertest.Answer { return providertest.Answer{Status: 401} })
	if err := New(Options{Origin: expired.URL}).ClearUnread(ctx, key, session); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Fatal(err)
	}
}
