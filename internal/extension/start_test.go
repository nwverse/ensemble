package extension

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// taskStarter is a stand-in Gemini Tasks: it opens a task (kind task) with the first message, or refuses with err.
type taskStarter struct {
	named
	err     error
	started *[]string
}

func (s taskStarter) SupportsStart() bool { return true }

func (s taskStarter) CreateSession(_ context.Context, _ string, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	if s.err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, s.err
	}
	*s.started = append(*s.started, text)
	return provider.RemoteSession{ExternalID: "task_5a5a5a5a", Title: title, Kind: protocol.KindTask, CanSend: true},
		provider.SendResult{Status: provider.Sent}, nil
}

// club_agents_list says per account whether club_agent_start can open a session there: Gemini Tasks can (a task in
// its task mode), Grok Bot cannot and is refused in words; a task mode that does not switch on is said in words too.
func TestAgentStartIsPerProvider(t *testing.T) {
	var started []string
	gemini := &taskStarter{named: named{"gemini_tasks"}, started: &started}
	club := core.New(core.Options{Registry: provider.NewRegistry(gemini, named{grokBot}), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	gAcct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "fixture-credential-gemini"})
	if err != nil {
		t.Fatal(err)
	}
	grok, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: grokBot, Credential: grokCredential})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, club, gAcct.AccountID, core.ControlConfirm)
	setControl(t, club, grok.AccountID, core.ControlConfirm)
	if !space.CanStart("gemini_tasks") || space.CanStart(grokBot) || space.CanStart("nonexistent") {
		t.Fatalf("CanStart: gemini=%v grok=%v", space.CanStart("gemini_tasks"), space.CanStart(grokBot))
	}

	call := func(method, name string, args any, out any) error {
		raw, _ := json.Marshal(args)
		if method == "connector.actions.do" {
			return h.Call(method, wire.ConnectorDoParams{Contribution: Connector, Name: name, Args: raw, OriginDeviceID: attendedOrigin, RequestID: "req-" + name + string(raw)}, out)
		}
		return h.Call(method, wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw, OriginDeviceID: attendedOrigin}, out)
	}
	var listed wire.ConnectorCallResult
	if err := call("connector.tools.call", toolList, map[string]any{}, &listed); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Accounts []listedAccount `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(listed.Text[:strings.LastIndex(listed.Text, "}")+1]), &list); err != nil {
		t.Fatalf("list: %v\n%s", err, listed.Text)
	}
	can := map[string]bool{}
	for _, a := range list.Accounts {
		can[a.Provider] = a.CanStart
		for _, s := range a.Sessions {
			if s.CanStart != a.CanStart {
				t.Errorf("%s session %s: can_start %v, account %v", a.Provider, s.SessionKey, s.CanStart, a.CanStart)
			}
		}
	}
	if !can["gemini_tasks"] || can[grokBot] || len(can) != 2 {
		t.Fatalf("can_start = %v", can)
	}

	var d wire.ConnectorDescribeResult
	if err := call("connector.actions.describe", toolStart, map[string]any{"account_id": grok.AccountID, "text": "x"}, &d); err == nil || !strings.Contains(err.Error(), "不支持新开会话") {
		t.Fatalf("grok start described: %+v %v", d, err)
	}
	var res wire.ConnectorCallResult
	if err := call("connector.actions.do", toolStart, map[string]any{"account_id": grok.AccountID, "text": "x"}, &res); err == nil || !strings.Contains(err.Error(), "不支持新开会话") {
		t.Fatalf("grok start done: %+v %v", res, err)
	}
	if err := call("connector.actions.describe", toolStart, map[string]any{"account_id": gAcct.AccountID, "text": "跑 uname -a", "title": "巡检"}, &d); err != nil ||
		!strings.Contains(d.Action.Name, "任务模式") || d.Summary != "跑 uname -a" {
		t.Fatalf("gemini start described: %+v %v", d, err)
	}
	if err := call("connector.actions.do", toolStart, map[string]any{"account_id": gAcct.AccountID, "text": "跑 uname -a", "title": "巡检"}, &res); err != nil ||
		!strings.Contains(res.Text, "已新开会话") || !strings.Contains(res.Text, `"kind":"task"`) || len(started) != 1 {
		t.Fatalf("gemini start done: %+v %v (%v)", res, err, started)
	}
	key := core.SessionKey("gemini_tasks", gAcct.AccountID, "task_5a5a5a5a")
	if sess, ok, err := space.Store().Session(ctx, key); err != nil || !ok || sess.Kind != protocol.KindTask || sess.ParentSessionKey != "" || !sess.CanSend {
		t.Fatalf("started session %+v %v %v", sess, ok, err)
	}

	for code, words := range map[string]string{provider.CodeTaskMode: "没能切换到「任务」模式", provider.CodeStartUnconfirmed: "不要重新派活"} {
		gemini.err = &provider.Error{Code: code}
		again := map[string]any{"account_id": gAcct.AccountID, "text": "again " + code}
		if err := call("connector.actions.describe", toolStart, again, &d); err != nil {
			t.Fatal(err)
		}
		err := call("connector.actions.do", toolStart, again, &res)
		if err == nil || !strings.Contains(err.Error(), words) || strings.Contains(err.Error(), "start session failed") {
			t.Errorf("%s: %v", code, err)
		}
	}
	if len(started) != 1 {
		t.Fatalf("a refused start started: %v", started)
	}
}

func TestGeminiStartKeepsConfirmationRules(t *testing.T) {
	var started []string
	gemini := &taskStarter{named: named{"gemini_tasks"}, started: &started}
	club := core.New(core.Options{Registry: provider.NewRegistry(gemini), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	space, err := club.Space(t.Context(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(t.Context(), protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "fixture-credential-gemini"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{"account_id": acct.AccountID, "text": "Verify fixture"})
	if err != nil {
		t.Fatal(err)
	}
	describe := wire.ConnectorCallParams{Contribution: Connector, Name: toolStart, Args: raw, Track: "main", ApprovalProtocol: autoConfirmProtocolV1}
	var result wire.ConnectorDescribeResult
	setControl(t, club, acct.AccountID, core.ControlConfirm)
	if err := h.Call("connector.actions.describe", describe, &result); err == nil || !strings.Contains(err.Error(), "后台无人值守") {
		t.Fatalf("background start was not refused: %v", err)
	}
	describe.OriginDeviceID = attendedOrigin
	if err := h.Call("connector.actions.describe", describe, &result); err != nil || result.AutoConfirm != nil || !strings.Contains(result.Action.Name, "任务模式") {
		t.Fatalf("attended confirm should describe the task without auto-confirm: %v", err)
	}
	setControl(t, club, acct.AccountID, core.ControlAuto)
	if err := h.Call("connector.actions.describe", describe, &result); err != nil || result.AutoConfirm == nil {
		t.Fatalf("auto start could not describe its guarded approval: %v", err)
	}
	setControl(t, club, acct.AccountID, core.ControlConfirm)
	var reply wire.ConnectorCallResult
	call := wire.ConnectorDoParams{
		Contribution: Connector, Name: toolStart, Args: raw, Track: "main", OriginDeviceID: attendedOrigin,
		ApprovalMode: wire.ConnectorApprovalModeAutoConfirm, ApprovalToken: result.AutoConfirm.Token, RequestID: "fixture-start",
	}
	if err := h.Call("connector.actions.do", call, &reply); err == nil || !strings.Contains(err.Error(), "no longer matches") || len(started) != 0 {
		t.Fatalf("a changed approval policy reached the provider: starts=%d err=%v", len(started), err)
	}
}
