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

func TestBindExistingMachine(t *testing.T) {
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
			s := store.Session{AccountID: acct.AccountID, Provider: p, ExternalID: "bc-11111111-1111-4111-8111-111111111111", Title: "My task", Kind: protocol.KindTask}
			s.SessionKey = core.SessionKey(p, acct.AccountID, s.ExternalID)
			if _, err = sp.Store().UpsertSessions(ctx, []store.Session{s}, 1); err != nil {
				t.Fatal(err)
			}
			scope := taskMachineID(acct, s)
			// Another account's task, paired the usual way: registered in the hub under its derived ID, with no binding.
			elsewhere := acct
			elsewhere.ExternalAccountID += "other"
			othersID := taskMachineID(elsewhere, s)
			machines := map[string]machineStatusResult{
				othersID:  {Exists: true, Online: true, NodeOnline: true, Name: "Other"},
				"my-mac":  {Exists: true, Online: true, NodeOnline: true, Name: "Studio Mac"},
				"waiting": {Exists: true, Online: true, Pending: true, Name: "Waiting"},
			}
			h.Answer(methodMachinesStatus, func(raw json.RawMessage) (any, error) {
				var req machineStatusParams
				_ = json.Unmarshal(raw, &req)
				if req.MachineID == "foreign" {
					return nil, errors.New("private-detail")
				}
				st := machines[req.MachineID]
				st.MachineID = req.MachineID
				return st, nil
			})
			h.Answer(methodMachinesPairLink, func(json.RawMessage) (any, error) {
				t.Error("binding asked for a pairing")
				return nil, errors.New("denied")
			})
			if othersTask(ctx, sp, acct, scope) || othersTask(ctx, sp, acct, "my-mac") || !othersTask(ctx, sp, acct, othersID) {
				t.Fatal("tasks of one account may share a computer, those of two may not")
			}
			bound := func() string {
				t.Helper()
				id, err := sp.TaskMachine(ctx, acct.AccountID, scope)
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			stateOfView := func(v *wire.View) (st pageState) {
				t.Helper()
				if err := json.Unmarshal([]byte(v.State), &st); err != nil {
					t.Fatal(err)
				}
				return st
			}
			page := pageState{Page: pageCloud, Account: acct.AccountID, CloudSession: s.SessionKey}
			if data := cloudJSON(t, render(t, h, page)); !strings.Contains(data, "使用已有机器") || !strings.Contains(data, "copy_machine_id") {
				t.Fatalf("no way to use an existing computer: %s", data)
			}
			// The apps send what is typed only with an action that submits the page's fields.
			if a := buttonAction(render(t, h, page), actMachineFind); a == nil || !a.Submit {
				t.Fatalf("the machine ID typed on the page never reaches the lookup: %+v", a)
			}
			for id, want := range map[string]string{"": "只填机器编号", "persona://link?code=secret-code": "只填机器编号", "missing": "没有这个编号", "waiting": "等待主人确认", "foreign": "无法核实", othersID: "属于另一个账号"} {
				res := act(t, h, page, actMachineFind, map[string]string{fieldHubMachine: id})
				data := cloudJSON(t, res)
				if !strings.Contains(res.Toast, want) || strings.Contains(data, "secret-code") || strings.Contains(data, "private-detail") || bound() != "" {
					t.Fatalf("%q: %s", id, data)
				}
			}
			found := act(t, h, page, actMachineFind, map[string]string{fieldHubMachine: " my-mac "}).View
			if data := cloudJSON(t, found); !strings.Contains(data, "Studio Mac") || !strings.Contains(data, "确认「Studio Mac」") || bound() != "" {
				t.Fatalf("found: %s", data)
			}
			candidate := stateOfView(found)
			if st := stateOfView(act(t, h, candidate, actMachineBindCancel, nil).View); st.BindMachine != "" {
				t.Fatal("cancel kept the candidate")
			}

			// The hub's answer at the time of the bind counts, not the one the page showed.
			machines["my-mac"] = machineStatusResult{Exists: true, Pending: true}
			if act(t, h, candidate, actMachineBind, nil); bound() != "" {
				t.Fatal("bound a computer that awaits confirmation")
			}
			machines["my-mac"] = machineStatusResult{Exists: true, Online: true, NodeOnline: true, Name: "Studio Mac"}
			machines[scope] = machineStatusResult{Exists: true}
			if act(t, h, candidate, actMachineBind, nil); bound() != "" {
				t.Fatal("bound a second computer beside the task's own registration")
			}
			delete(machines, scope)

			v := act(t, h, candidate, actMachineBind, nil).View
			data := cloudJSON(t, v)
			if bound() != "my-mac" || stateOfView(v).BindMachine != "" || !strings.Contains(data, "已绑定的机器") ||
				!strings.Contains(data, nativeTerminalLink("my-mac")) || strings.Contains(data, "使用已有机器") || strings.Contains(data, "copy_machine_id") {
				t.Fatalf("bound page: %s", data)
			}

			// Its registration goes away: stop, offer neither a terminal nor the ID to pair again.
			for _, gone := range []machineStatusResult{{}, {Exists: true, Pending: true, Online: true, NodeOnline: true}} {
				machines["my-mac"] = gone
				data = cloudJSON(t, render(t, h, page))
				if !strings.Contains(data, "登记已变化") || strings.Contains(data, "persona://terminal/") || strings.Contains(data, "copy_machine_id") || strings.Contains(data, "使用已有机器") {
					t.Fatalf("changed registration: %s", data)
				}
			}
			machines["my-mac"] = machineStatusResult{Exists: true, Online: true, NodeOnline: true, Name: "Studio Mac"}

			// Opened while the bound computer is gone, the watch page warns at once and does not take it back.
			watch := page
			watch.WatchMachine = true
			machines["my-mac"] = machineStatusResult{}
			wv := render(t, h, watch)
			machines["my-mac"] = machineStatusResult{Exists: true, Online: true, NodeOnline: true, Name: "Studio Mac"}
			for _, data = range []string{cloudJSON(t, wv), cloudJSON(t, render(t, h, stateOfView(wv)))} {
				if !strings.Contains(data, "登记有变化") {
					t.Fatalf("no lasting warning: %s", data)
				}
			}
			for _, sec := range v.Sections { // v shows the note of the bind
				for _, c := range sec.Items {
					if c.Action != nil && c.Action.Push != nil && strings.Contains(c.Action.Push.State, "已绑定") {
						t.Fatal("the note of the bind goes to the watch page")
					}
				}
			}

			// The watch page follows the bound computer, and a binding changed meanwhile is no recovery.
			wv = render(t, h, watch)
			if data = cloudJSON(t, wv); !strings.Contains(data, "my-mac") || strings.Contains(data, actMachineUnbind) {
				t.Fatalf("watch page: %s", data)
			}
			if act(t, h, page, actMachineUnbind, nil); bound() != "" {
				t.Fatal("still bound")
			}
			machines[scope] = machineStatusResult{Exists: true, Online: true, NodeOnline: true}
			if data = cloudJSON(t, render(t, h, stateOfView(wv))); !strings.Contains(data, "绑定已更改") || strings.Contains(data, "登记曾失效") {
				t.Fatalf("another computer passed as the first: %s", data)
			}
			delete(machines, scope)

			// The changed identity of the provider account does not inherit the choice.
			if err := sp.SetTaskMachine(ctx, acct.AccountID, scope, "my-mac"); err != nil {
				t.Fatal(err)
			}
			other := acct
			other.ExternalAccountID += "other"
			if id, _ := sp.TaskMachine(ctx, acct.AccountID, taskMachineID(other, s)); id != "" {
				t.Fatal("a changed account kept the computer")
			}
			paused := protocol.AccountPaused
			if err = sp.Store().UpdateAccount(ctx, acct.AccountID, store.AccountPatch{Status: &paused}, 5); err != nil {
				t.Fatal(err)
			}
			if act(t, h, page, actMachineUnbind, nil); bound() != "my-mac" {
				t.Fatal("a paused account changed its binding")
			}
			// Its own page is out of reach now, but the account's list still lets the computer go.
			list := pageState{Page: pageCloud, Account: acct.AccountID}
			if data = cloudJSON(t, render(t, h, list)); !strings.Contains(data, actMachineUnbindAll) {
				t.Fatalf("no way to let the computer go: %s", data)
			}
			if data = cloudJSON(t, act(t, h, list, actMachineUnbindAll, nil).View); bound() != "" || strings.Contains(data, actMachineUnbindAll) {
				t.Fatalf("still held: %s", data)
			}
			if len(fake.sentText) != 0 {
				t.Error("binding sent a message")
			}
		})
	}
}

// buttonAction is the action of the button on v that runs id, nil when there is none.
func buttonAction(v *wire.View, id string) *wire.Action {
	for _, sec := range v.Sections {
		for _, c := range sec.Items {
			if c.Type == "button" && c.Action != nil && c.Action.ID == id {
				return c.Action
			}
		}
	}
	return nil
}
