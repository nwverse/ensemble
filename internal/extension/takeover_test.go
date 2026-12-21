package extension

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const methodMachinesPairLink = "machines.pair_link"

func TestTaskMachineEntry(t *testing.T) {
	for _, p := range []string{grokBot, providerMuse, cursorcloud.Name} {
		t.Run(p, func(t *testing.T) {
			ctx := t.Context()
			fake := &termBoxProvider{quotaTestProvider: quotaTestProvider{name: p}, box: provider.BoxState{State: "running"}}
			club := core.New(core.Options{Registry: provider.NewRegistry(fake), FollowUps: []time.Duration{}, WatchLimit: -1})
			dir := t.TempDir()
			h := exttest.StartWith(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), func(params *wire.InitializeParams) {
				params.Extension.DataDir = dir
				params.Hub.ExtensionPoints = map[string]int{pointTerminalSession: 1}
				params.Hub.Scopes = []string{"machines.read"}
			})
			sp, err := club.Space(ctx, core.DefaultSpace)
			if err != nil {
				t.Fatal(err)
			}
			acct, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: p, Credential: "fixture-only"})
			if err != nil {
				t.Fatal(err)
			}
			s := store.Session{AccountID: acct.AccountID, Provider: p, ExternalID: "fixture", Title: "My task", Kind: protocol.KindTask}
			if p == cursorcloud.Name {
				s.ExternalID = "bc-11111111-1111-4111-8111-111111111111"
			}
			s.SessionKey = core.SessionKey(p, acct.AccountID, s.ExternalID)
			if _, err = sp.Store().UpsertSessions(ctx, []store.Session{s}, 1); err != nil {
				t.Fatal(err)
			}
			mid := taskMachineID(acct, s)
			if mid == "" {
				t.Fatal("missing machine id")
			}
			list := cloudPageFrom(t, render(t, h, pageState{Page: pageAccount, Account: acct.AccountID}), "")
			detail := cloudPageFrom(t, render(t, h, list), s.SessionKey)
			h.Answer(methodMachinesPairLink, func(json.RawMessage) (any, error) {
				t.Error("unexpected registration")
				return nil, errors.New("denied")
			})
			for _, tc := range []struct {
				want  string
				state machineStatusResult
				deny  bool
			}{
				{"未配对", machineStatusResult{}, false},
				{"待配对", machineStatusResult{Exists: true, Pending: true}, false},
				{"待主人确认", machineStatusResult{Exists: true, Pending: true, Online: true}, false},
				{"已接入 · 在线", machineStatusResult{Exists: true, Online: true, NodeOnline: true}, false},
				{"终端未就绪", machineStatusResult{Exists: true, Online: true}, false},
				{"待重连", machineStatusResult{Exists: true}, false},
				{"已接入 · 在线", machineStatusResult{Exists: true, Online: true, NodeOnline: true}, false},
				{"无法核实", machineStatusResult{MachineID: "other", Exists: true, Online: true, NodeOnline: true}, false},
				{"无法核实", machineStatusResult{}, true},
			} {
				h.Answer(methodMachinesStatus, func(raw json.RawMessage) (any, error) {
					var req machineStatusParams
					if json.Unmarshal(raw, &req) != nil || req.MachineID != mid {
						t.Error("wrong machine")
					}
					if tc.deny {
						return nil, errors.New("private-detail")
					}
					st := tc.state
					if st.MachineID == "" {
						st.MachineID = mid
					}
					return st, nil
				})
				v := act(t, h, detail, actTaskRefresh, nil).View
				data := cloudJSON(t, v)
				if v.State == "" {
					t.Fatal("lost navigation after refresh")
				}
				if tc.want == "未配对" {
					if !strings.Contains(data, `"copy":{"text":"`+mid+`"`) || len(mid) > 40 {
						t.Fatal("missing copyable Link machine name")
					}

					var watch pageState
					for _, section := range v.Sections {
						for _, item := range section.Items {
							if item.Action != nil && item.Action.Push != nil {
								var next pageState
								if json.Unmarshal([]byte(item.Action.Push.State), &next) == nil && next.WatchMachine {
									watch = next
								}
							}
						}
					}
					fake.boxErr = errors.New("provider offline")
					w := render(t, h, watch)
					if w.RefreshAfter != 30 || !strings.Contains(cloudJSON(t, w), mid) {
						t.Fatal("watch must only query Persona")
					}
					fake.boxErr = nil
				}
				if !strings.Contains(data, tc.want) || !strings.Contains(data, mid) || strings.Contains(data, "private-detail") || strings.Contains(data, "fixture-only") {
					t.Fatalf("want %s: %s", tc.want, data)
				}
				if p == grokBot && !strings.Contains(data, "运行中") {
					t.Error("sandbox state missing")
				}
				if tc.want == "已接入 · 在线" && !strings.Contains(data, nativeTerminalLink(mid)) {
					t.Error("missing native link")
				}
				if tc.want != "已接入 · 在线" && strings.Contains(data, "persona://terminal/") {
					t.Error("unexpected terminal")
				}
			}
			if p == grokBot {
				h.Answer(methodMachinesStatus, func(json.RawMessage) (any, error) {
					return machineStatusResult{MachineID: mid, Exists: true, Online: true, NodeOnline: true}, nil
				})
				fake.box.State = "paused"
				data := cloudJSON(t, render(t, h, detail))
				if !strings.Contains(data, "已休眠") || strings.Contains(data, nativeTerminalLink(mid)) {
					t.Fatal("paused sandbox exposed a terminal")
				}
				fake.boxErr = errors.New("revoked")
				if strings.Contains(cloudJSON(t, render(t, h, detail)), mid) {
					t.Fatal("provider revocation ignored")
				}
				fake.boxErr = nil
			}
			for _, id := range []string{actTakeover, actWake, actTermChatSend} {
				act(t, h, detail, id, nil)
			}
			if len(fake.sentText) != 0 {
				t.Error("unexpected chat")
			}
			changed := acct
			changed.ExternalAccountID += "other"
			if taskMachineID(changed, s) == mid {
				t.Error("tenant collision")
			}
			other := s
			other.ExternalID += "2"
			if p == cursorcloud.Name {
				other.SessionKey = core.SessionKey(p, acct.AccountID, other.ExternalID)
				if taskMachineID(acct, other) != "" {
					t.Fatal("malformed agent was matched")
				}
				other.ExternalID = "bc-22222222-2222-4222-8222-222222222222"
			}
			other.SessionKey = core.SessionKey(p, acct.AccountID, other.ExternalID)
			if taskMachineID(acct, other) == "" || (taskMachineID(acct, other) == mid) != (p == grokBot) {
				t.Error("session collision")
			}
			other.AccountID = "a000000000000"
			if taskMachineID(acct, other) != "" {
				t.Error("foreign account")
			}
			paused := protocol.AccountPaused
			if err = sp.Store().UpdateAccount(ctx, acct.AccountID, store.AccountPatch{Status: &paused}, 5); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(cloudJSON(t, render(t, h, detail)), mid) {
				t.Error("paused account retained binding")
			}
		})
	}
}
