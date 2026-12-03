package extension

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

func TestTakeoverAndWakeFlow(t *testing.T) {
	h, club := start(t)
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{
		Provider:    echo.Name,
		Credential:  "echo-takeover",
		DisplayName: "Demo VM",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantMID := takeoverMachineID(acct)

	machineState := machineStatusResult{MachineID: wantMID, Exists: false}
	var pairedReq machinePairLinkParams
	h.Answer(methodMachinesStatus, func(raw json.RawMessage) (any, error) {
		var p machineStatusParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.MachineID != wantMID {
			t.Errorf("machines.status machine_id = %q, want %q", p.MachineID, wantMID)
		}
		return machineState, nil
	})
	h.Answer(methodMachinesPairLink, func(raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &pairedReq); err != nil {
			return nil, err
		}
		machineState = machineStatusResult{
			MachineID: wantMID,
			Name:      "Demo VM",
			Exists:    true,
			Pending:   true,
			Online:    false,
		}
		return machinePairLinkResult{
			MachineID:    wantMID,
			Name:         "Demo VM",
			Link:         "persona://link?token=jp_test&machine=" + wantMID,
			ExpiresAt:    time.Now().Add(10 * time.Minute).UTC(),
			Pending:      true,
			InstallLinux: "curl -fsSL https://example.com/install.sh | sh -s -- --node --pair 'persona://link?token=jp_test&machine=" + wantMID + "'",
		}, nil
	})

	// 1. Account view shows unpaired state + Pair as Machine button.
	st := pageState{Page: pageAccount, Account: acct.AccountID}
	view := render(t, h, st)
	viewJSON, _ := json.Marshal(view)
	if !strings.Contains(string(viewJSON), `"id":"takeover"`) {
		t.Fatalf("expected takeover button in view: %s", viewJSON)
	}

	// 2. Click Pair as Machine -> calls machines.pair_link and sends bootstrap message to session.
	var res wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{
		Contribution: AccountsUI,
		Placement:    wire.PlacementPluginPage,
		Size:         "full",
		UIVersion:    6,
		Locale:       "zh-Hans",
		State:        stateOf(st),
		Action:       actTakeover,
	}, &res); err != nil {
		t.Fatalf("ui.action takeover: %v", err)
	}
	if pairedReq.MachineID != wantMID || pairedReq.OS != "linux" {
		t.Fatalf("machines.pair_link params = %+v", pairedReq)
	}
	if res.View == nil || res.View.RefreshAfter != 10 {
		t.Fatalf("expected RefreshAfter=10 while pending, got %+v", res.View)
	}
	sessions, err := space.Sessions(ctx)
	if err != nil || len(sessions.Sessions) == 0 {
		t.Fatalf("sessions = %+v err=%v", sessions, err)
	}
	// The account has more than one session (echo's main and its read-only notes), listed in no fixed order: look
	// in all of them.
	foundBootstrap := false
	var seen []protocol.Message
	for _, sess := range sessions.Sessions {
		msgs, err := space.Messages(ctx, protocol.MessagesParams{SessionKey: sess.SessionKey})
		if err != nil {
			t.Fatalf("messages: %v", err)
		}
		seen = append(seen, msgs.Messages...)
		for _, m := range msgs.Messages {
			for _, b := range m.Blocks {
				if strings.Contains(b.Text, "persona://link?token=jp_test&machine="+wantMID) {
					foundBootstrap = true
				}
			}
		}
	}
	if !foundBootstrap {
		t.Fatalf("bootstrap prompt not found in messages: %+v", seen)
	}

	// 3. Machine confirmed & then goes offline -> Wake Machine sends wake prompt.
	machineState = machineStatusResult{
		MachineID: wantMID,
		Name:      "Demo VM",
		Exists:    true,
		Pending:   false,
		Online:    false,
	}
	var wakeRes wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{
		Contribution: AccountsUI,
		Placement:    wire.PlacementPluginPage,
		Size:         "full",
		UIVersion:    6,
		Locale:       "zh-Hans",
		State:        stateOf(st),
		Action:       actWake,
	}, &wakeRes); err != nil {
		t.Fatalf("ui.action wake: %v", err)
	}
	if !strings.Contains(wakeRes.Toast, wantMID) || !strings.Contains(wakeRes.Toast, "唤醒消息") {
		t.Fatalf("wake toast = %q", wakeRes.Toast)
	}
	if !strings.Contains(res.Toast, wantMID) || !strings.Contains(res.Toast, "配对指令") || !strings.Contains(res.Toast, "「机器」页") {
		t.Fatalf("takeover toast = %q", res.Toast)
	}
}

func TestMachineSectionStatesBilingualAndNoJargon(t *testing.T) {
	h, club := start(t)
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{
		Provider:    echo.Name,
		Credential:  "echo-takeover-states",
		DisplayName: "云端测试",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantMID := takeoverMachineID(acct)
	page := pageState{Page: pageAccount, Account: acct.AccountID}

	var curState machineStatusResult
	var curErr error
	h.Answer(methodMachinesStatus, func(raw json.RawMessage) (any, error) {
		if curErr != nil {
			return nil, curErr
		}
		return curState, nil
	})

	renderLocale := func(locale string) *wire.View {
		t.Helper()
		var v wire.View
		if err := h.Call("ui.render", wire.UIParams{
			Contribution: AccountsUI,
			Placement:    wire.PlacementPluginPage,
			Size:         "full",
			UIVersion:    11,
			Locale:       locale,
			State:        stateOf(page),
		}, &v); err != nil {
			t.Fatalf("ui.render %s: %v", locale, err)
		}
		checkView(t, &v)
		return &v
	}

	cases := []struct {
		name            string
		state           machineStatusResult
		statusErr       error
		wantRefresh     int
		wantZH          []string
		wantEN          []string
		wantConfirmZH   string
		wantConfirmEN   string
		wantButtonActID string
	}{
		{
			name:        "unpaired",
			state:       machineStatusResult{MachineID: wantMID, Exists: false},
			wantRefresh: 60,
			wantZH: []string{
				"高级：把它的云端电脑作为 Persona 机器",
				"未接入",
				"还没接入 Persona",
				"一次性配对指令",
				"把它的云端电脑接入 Persona",
			},
			wantEN: []string{
				"Advanced: use its cloud computer as a Persona machine",
				"Not connected",
				"Not linked yet",
				"Connect its cloud computer to Persona",
			},
			wantConfirmZH:   "前往「机器」页点「这是我的电脑」确认",
			wantConfirmEN:   "confirm \"This is my computer\" on the Machines page",
			wantButtonActID: actTakeover,
		},
		{
			name:        "pending_waiting",
			state:       machineStatusResult{MachineID: wantMID, Exists: true, Pending: true, Online: false},
			wantRefresh: 10,
			wantZH: []string{
				wantMID,
				"待确认",
				"等待云端电脑连上",
				"「机器」页点「这是我的电脑」确认",
				"重新发送配对指令",
			},
			wantEN: []string{
				wantMID,
				"Pending",
				"Waiting to connect",
				"Resend pairing command",
			},
			wantConfirmZH:   "旧链接随之失效",
			wantConfirmEN:   "invalidating the previous one",
			wantButtonActID: actTakeover,
		},
		{
			name:        "pending_online",
			state:       machineStatusResult{MachineID: wantMID, Exists: true, Pending: true, Online: true},
			wantRefresh: 10,
			wantZH: []string{
				wantMID,
				"待你确认",
				"已连上，请去确认",
				"到「机器」页找到它并点「这是我的电脑」",
				"重新发送配对指令",
			},
			wantEN: []string{
				wantMID,
				"Confirm on Machines",
				"Connected, awaiting confirmation",
				"Resend pairing command",
			},
			wantConfirmZH:   "重新生成一个一次性配对链接",
			wantConfirmEN:   "fresh one-time pairing link",
			wantButtonActID: actTakeover,
		},
		{
			name:        "online_ready",
			state:       machineStatusResult{MachineID: wantMID, Exists: true, Online: true, NodeOnline: true},
			wantRefresh: 60,
			wantZH: []string{
				wantMID,
				"在线可用",
				"已接入并可正常工作",
				"重新连线云端电脑",
			},
			wantEN: []string{
				wantMID,
				"Online & ready",
				"Connected and ready",
				"Reconnect cloud computer",
			},
			wantConfirmZH:   "当前云端电脑已经在线可用",
			wantConfirmEN:   "already online and ready",
			wantButtonActID: actWake,
		},
		{
			name:        "online_not_ready",
			state:       machineStatusResult{MachineID: wantMID, Exists: true, Online: true, NodeOnline: false},
			wantRefresh: 60,
			wantZH: []string{
				wantMID,
				"在线未就绪",
				"通道已连上，后台服务未就绪",
				"唤醒云端电脑恢复可用",
			},
			wantEN: []string{
				wantMID,
				"Connected, not ready",
				"Tunnel up, worker not ready",
				"Wake cloud computer to recover",
			},
			wantConfirmZH:   "重新启动后台连接服务并恢复可用",
			wantConfirmEN:   "restart the background services",
			wantButtonActID: actWake,
		},
		{
			name:        "offline",
			state:       machineStatusResult{MachineID: wantMID, Exists: true, Online: false},
			wantRefresh: 60,
			wantZH: []string{
				wantMID,
				"已离线",
				"云端电脑已断开",
				"回收重建",
				"唤醒云端电脑重新上线",
			},
			wantEN: []string{
				wantMID,
				"Offline",
				"Cloud computer disconnected",
				"Wake cloud computer to reconnect",
			},
			wantConfirmZH:   "使其在「机器」页恢复在线",
			wantConfirmEN:   "comes back online on the Machines page",
			wantButtonActID: actWake,
		},
		{
			name:        "status_error",
			statusErr:   errors.New("status rpc failed"),
			wantRefresh: 60,
			wantZH:      []string{"查不到", "读取失败", "暂时查不到这台云端电脑的状态"},
			wantEN:      []string{"Unknown", "Status unavailable", "Cannot read this cloud computer's status"},
		},
	}

	sectionPlainText := func(s wire.Section) string {
		parts := []string{s.Title, s.Footer}
		for _, c := range s.Items {
			parts = append(parts, c.Title, c.Value, c.Subtitle, c.Text)
			if c.Badge != nil {
				parts = append(parts, c.Badge.Text)
			}
			if c.Action != nil {
				parts = append(parts, c.Action.Confirm)
			}
		}
		return strings.Join(parts, "\n")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			curState = tc.state
			curErr = tc.statusErr

			vZH := renderLocale("zh-Hans")
			noJargon(t, "takeover "+tc.name, vZH)
			if vZH.RefreshAfter != tc.wantRefresh {
				t.Errorf("RefreshAfter = %d, want %d", vZH.RefreshAfter, tc.wantRefresh)
			}
			secIdx := sectionIndex(vZH, "高级：")
			if secIdx < 0 {
				t.Fatalf("missing cloud computer section in zh view: %s", text(vZH))
			}
			secZH := vZH.Sections[secIdx]
			rawZH := sectionPlainText(secZH)
			for _, want := range tc.wantZH {
				if !strings.Contains(rawZH, want) {
					t.Errorf("zh section missing %q:\n%s", want, rawZH)
				}
			}
			if tc.wantButtonActID != "" {
				var btn *wire.Component
				for i := range secZH.Items {
					if secZH.Items[i].Type == "button" {
						btn = &secZH.Items[i]
					}
				}
				if btn == nil || btn.Action == nil || btn.Action.ID != tc.wantButtonActID {
					t.Fatalf("zh button = %+v, want action %q", btn, tc.wantButtonActID)
				}
				if !strings.Contains(btn.Action.Confirm, tc.wantConfirmZH) {
					t.Errorf("zh confirm = %q, want substring %q", btn.Action.Confirm, tc.wantConfirmZH)
				}
			}

			vEN := renderLocale("en")
			secIdxEN := sectionIndex(vEN, "Advanced:")
			if secIdxEN < 0 {
				t.Fatalf("missing cloud computer section in en view: %s", text(vEN))
			}
			secEN := vEN.Sections[secIdxEN]
			rawEN := sectionPlainText(secEN)
			for _, want := range tc.wantEN {
				if !strings.Contains(rawEN, want) {
					t.Errorf("en section missing %q:\n%s", want, rawEN)
				}
			}
			if tc.wantConfirmEN != "" {
				var btn *wire.Component
				for i := range secEN.Items {
					if secEN.Items[i].Type == "button" {
						btn = &secEN.Items[i]
					}
				}
				if btn == nil || btn.Action == nil || !strings.Contains(btn.Action.Confirm, tc.wantConfirmEN) {
					t.Errorf("en confirm = %+v, want substring %q", btn, tc.wantConfirmEN)
				}
			}
		})
	}
}

type exhaustedMuseProvider struct{}

func (exhaustedMuseProvider) Name() string       { return providerMuse }
func (exhaustedMuseProvider) Connection() string { return protocol.ConnectionServer }
func (exhaustedMuseProvider) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{
		ExternalAccountID: "muse-exhausted-1",
		DisplayName:       "额度耗尽号",
		Quota: []provider.QuotaReading{{
			Kind:      protocol.QuotaKindRequests,
			Limit:     100,
			Remaining: 0,
			Window:    "day",
			Exhausted: true,
		}},
	}, nil
}
func (exhaustedMuseProvider) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	return []provider.RemoteSession{{ExternalID: "main", Title: "Main", Kind: protocol.KindMain, CanSend: true}}, nil
}
func (exhaustedMuseProvider) ListMessages(context.Context, string, provider.SessionRef, provider.ListOptions) (provider.RemotePage, error) {
	return provider.RemotePage{}, nil
}
func (exhaustedMuseProvider) Send(context.Context, string, provider.SessionRef, provider.Outgoing, provider.SendContext) (provider.SendResult, error) {
	return provider.SendResult{Status: provider.Sent}, nil
}

func TestMachineSectionExhaustedHintAndHubUnavailable(t *testing.T) {
	// 1. Hub unavailable returns a plain status row without buttons.
	accNoHub := &accounts{hub: new(atomic.Pointer[ext.Hub])}
	acct := protocol.Account{
		AccountID: "acct-1",
		Provider:  echo.Name,
		Quota:     &protocol.Quota{State: protocol.QuotaExhausted},
	}
	secZH, pending := accNoHub.machineSection(context.Background(), "zh-Hans", acct)
	if pending || len(secZH.Items) != 1 || secZH.Items[0].Value != "暂不可用" {
		t.Fatalf("hub=nil zh section = %+v pending=%v", secZH, pending)
	}
	noJargon(t, "hub nil", &wire.View{Title: "测试", Sections: []wire.Section{secZH}})

	// 2. When quota is exhausted, every interactive state's confirm dialog starts with exhaustedHint.
	club := core.New(core.Options{Registry: provider.NewRegistry(exhaustedMuseProvider{}), FollowUps: []time.Duration{}})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), nil)
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	added, err := space.AddAccount(ctx, protocol.AddAccountParams{
		Provider:    providerMuse,
		Credential:  "muse-exhausted-cred",
		DisplayName: "额度用尽测试",
	})
	if err != nil {
		t.Fatal(err)
	}
	mid := takeoverMachineID(added)
	page := pageState{Page: pageAccount, Account: added.AccountID}

	var curState machineStatusResult
	h.Answer(methodMachinesStatus, func(json.RawMessage) (any, error) {
		return curState, nil
	})

	states := []struct {
		name  string
		state machineStatusResult
	}{
		{"unpaired", machineStatusResult{MachineID: mid, Exists: false}},
		{"pending", machineStatusResult{MachineID: mid, Exists: true, Pending: true}},
		{"online_ready", machineStatusResult{MachineID: mid, Exists: true, Online: true, NodeOnline: true}},
		{"online_not_ready", machineStatusResult{MachineID: mid, Exists: true, Online: true, NodeOnline: false}},
		{"offline", machineStatusResult{MachineID: mid, Exists: true, Online: false}},
	}
	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			curState = tc.state
			for _, loc := range []struct {
				locale     string
				secPrefix  string
				wantPrefix string
			}{
				{"zh-Hans", "高级：", "注意：这个账号当前额度已用完，发消息前会被提示拦截。"},
				{"en", "Advanced:", "Note: this account is currently out of allowance, so sending will be blocked. "},
			} {
				var v wire.View
				if err := h.Call("ui.render", wire.UIParams{
					Contribution: AccountsUI,
					Placement:    wire.PlacementPluginPage,
					Size:         "full",
					UIVersion:    11,
					Locale:       loc.locale,
					State:        stateOf(page),
				}, &v); err != nil {
					t.Fatalf("ui.render %s: %v", loc.locale, err)
				}
				checkView(t, &v)
				if loc.locale == "zh-Hans" {
					noJargon(t, "exhausted "+tc.name, &v)
				}
				secIdx := sectionIndex(&v, loc.secPrefix)
				if secIdx < 0 {
					t.Fatalf("%s (%s): missing section %q", tc.name, loc.locale, loc.secPrefix)
				}
				var btn *wire.Component
				for i := range v.Sections[secIdx].Items {
					if v.Sections[secIdx].Items[i].Type == "button" {
						btn = &v.Sections[secIdx].Items[i]
					}
				}
				if btn == nil || btn.Action == nil {
					t.Fatalf("%s (%s): missing button in %+v", tc.name, loc.locale, v.Sections[secIdx].Items)
				}
				if !strings.HasPrefix(btn.Action.Confirm, loc.wantPrefix) {
					t.Errorf("%s (%s): confirm = %q, want prefix %q", tc.name, loc.locale, btn.Action.Confirm, loc.wantPrefix)
				}
			}
		})
	}
}
