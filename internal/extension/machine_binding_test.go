package extension

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestBindExistingMachine(t *testing.T) {
	for _, p := range []string{grokBot, providerMuse, cursorcloud.Name} {
		t.Run(p, func(t *testing.T) {
			ctx := t.Context()
			fake := &perCredentialProvider{termBoxProvider{quotaTestProvider: quotaTestProvider{name: p}, box: provider.BoxState{State: "running"}}}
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
			_, _, othersID := pairTask(t, sp, p, "theirs-fixture", s.ExternalID)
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

// perCredentialProvider has one remote account per credential, so that a test can pair two accounts, or one twice.
type perCredentialProvider struct{ termBoxProvider }

func (p *perCredentialProvider) Verify(_ context.Context, cred string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: p.name + "-" + cred}, nil
}

// pairTask pairs the remote account behind cred and gives it one task; it returns both and the machine ID made for it.
func pairTask(t *testing.T, sp *core.Space, p, cred, externalID string) (protocol.Account, store.Session, string) {
	t.Helper()
	acct, err := sp.AddAccount(t.Context(), protocol.AddAccountParams{Provider: p, Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	s := store.Session{AccountID: acct.AccountID, Provider: p, ExternalID: externalID, Title: "My task", Kind: protocol.KindTask}
	s.SessionKey = core.SessionKey(p, acct.AccountID, s.ExternalID)
	if _, err = sp.Store().UpsertSessions(t.Context(), []store.Session{s}, 1); err != nil {
		t.Fatal(err)
	}
	id := taskMachineID(acct, s)
	if id == "" {
		t.Fatal("no machine ID for the task")
	}
	return acct, s, id
}

// Pairing an account again changes its local ID and with it the machine IDs of its tasks. The computer registered under
// the old one is still its own, and stays out of reach of every other account.
func TestBindMachineOfAccountPairedAgain(t *testing.T) {
	const task, othersTaskID = "bc-11111111-1111-4111-8111-111111111111", "bc-22222222-2222-4222-8222-222222222222"
	for _, p := range []string{grokBot, providerMuse, cursorcloud.Name} {
		t.Run(p, func(t *testing.T) {
			ctx := t.Context()
			fake := &perCredentialProvider{termBoxProvider{quotaTestProvider: quotaTestProvider{name: p}, box: provider.BoxState{State: "running"}}}
			club := core.New(core.Options{Registry: provider.NewRegistry(fake), FollowUps: []time.Duration{}, WatchLimit: -1})
			dir := t.TempDir()
			h := exttest.StartWith(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), func(params *wire.InitializeParams) {
				params.Extension.DataDir = dir
				params.Hub.Scopes = []string{"machines.read"}
			})
			sp, err := club.Space(ctx, core.DefaultSpace)
			if err != nil {
				t.Fatal(err)
			}
			registered := map[string]bool{}
			h.Answer(methodMachinesStatus, func(raw json.RawMessage) (any, error) {
				var req machineStatusParams
				_ = json.Unmarshal(raw, &req)
				return machineStatusResult{MachineID: req.MachineID, Exists: registered[req.MachineID], Online: true, Name: "Original"}, nil
			})
			// bind goes through the page as the owner does, and says what the account's task is bound to afterwards.
			bind := func(acct protocol.Account, s store.Session, id string) (got, toast string) {
				t.Helper()
				page := pageState{Page: pageCloud, Account: acct.AccountID, CloudSession: s.SessionKey}
				toast = act(t, h, page, actMachineFind, map[string]string{fieldHubMachine: id}).Toast
				page.BindMachine = id // a bind sent without the lookup is checked as well
				act(t, h, page, actMachineBind, nil)
				got, err := sp.TaskMachine(ctx, acct.AccountID, taskMachineID(acct, s))
				if err != nil {
					t.Fatal(err)
				}
				return got, toast
			}
			refused := func(when string, acct protocol.Account, s store.Session, id string) {
				t.Helper()
				if got, toast := bind(acct, s, id); got != "" || !strings.Contains(toast, "属于另一个账号") {
					t.Errorf("%s: bound to %q, said %q", when, got, toast)
				}
				if _, err := sp.ClearTaskMachines(ctx, acct.AccountID); err != nil {
					t.Fatal(err)
				}
			}
			remove := func(id string, purge bool) {
				t.Helper()
				if err := sp.RemoveAccount(ctx, protocol.RemoveAccountParams{AccountID: id, DeleteData: purge}); err != nil {
					t.Fatal(err)
				}
			}

			first, _, oldID := pairTask(t, sp, p, "mine-fixture", task)
			other, otherTask, otherID := pairTask(t, sp, p, "theirs-fixture", othersTaskID)
			registered[oldID] = true // the other's own is not: that would refuse it a second computer whatever its ID
			refused("in use by a paired account", other, otherTask, oldID)

			remove(first.AccountID, false)
			refused("its account is removed, but this is another one", other, otherTask, oldID)

			again, s, newID := pairTask(t, sp, p, "mine-fixture", task)
			if again.AccountID == first.AccountID || newID == oldID {
				t.Fatal("pairing again kept the machine ID")
			}
			refused("its account is back, and this is another one", other, otherTask, oldID)

			// What another account holds stays its own, whether or not its task can be opened now.
			registered[otherID] = true
			refused("another account", again, s, otherID)
			hidden := otherTask
			hidden.ExternalID = "bc-33333333-3333-4333-8333-333333333333"
			hidden.SessionKey = core.SessionKey(p, other.AccountID, hidden.ExternalID)
			hiddenID := taskMachineID(other, hidden)
			registered[hiddenID] = true
			hidden.IsHidden = true
			if _, err := sp.Store().UpsertSessions(ctx, []store.Session{hidden}, 2); err != nil {
				t.Fatal(err)
			}
			if rows, err := sp.Store().AccountSessions(ctx, other.AccountID); err != nil || !slices.ContainsFunc(rows, func(x store.Session) bool { return x.IsHidden }) {
				t.Fatalf("the task is not hidden: %v", err)
			}
			refused("another account's hidden task", again, s, hiddenID)
			paused := protocol.AccountPaused
			if err := sp.Store().UpdateAccount(ctx, other.AccountID, store.AccountPatch{Status: &paused}, 4); err != nil {
				t.Fatal(err)
			}
			refused("another account, paused", again, s, otherID)
			remove(other.AccountID, false)
			refused("another account, removed", again, s, otherID)

			if got, toast := bind(again, s, oldID); got != oldID {
				t.Fatalf("its own computer from before: bound to %q, said %q", got, toast)
			}

			// With its data deleted, nothing tells whose computer it was.
			remove(again.AccountID, true)
			if err := sp.Store().RemoveAccount(ctx, first.AccountID, true, 5); err != nil {
				t.Fatal(err)
			}
			last, s, _ := pairTask(t, sp, p, "mine-fixture", task)
			refused("no record of the account it was made for", last, s, oldID)
		})
	}
}

// unreadableStore fails to list the removed accounts, or the sessions of one account.
type unreadableStore struct {
	store.Store
	noRemoved  bool
	noSessions string
}

func (s *unreadableStore) RemovedAccounts(ctx context.Context) ([]store.Account, error) {
	if s.noRemoved {
		return nil, errors.New("unreadable")
	}
	return s.Store.RemovedAccounts(ctx)
}

func (s *unreadableStore) AccountSessions(ctx context.Context, id string) ([]store.Session, error) {
	if id == s.noSessions {
		return nil, errors.New("unreadable")
	}
	return s.Store.AccountSessions(ctx, id)
}

func TestOthersTaskOnlyTrustsWhatItCanRead(t *testing.T) {
	const task = "bc-11111111-1111-4111-8111-111111111111"
	ctx := t.Context()
	st := &unreadableStore{Store: store.NewMemory()}
	open := func(string) (store.Store, vault.Vault, error) { return st, vault.NewMemory(), nil }
	registry := provider.NewRegistry(&perCredentialProvider{termBoxProvider{quotaTestProvider: quotaTestProvider{name: providerMuse}}})
	club := core.New(core.Options{Registry: registry, OpenSpace: open, FollowUps: []time.Duration{}, WatchLimit: -1})
	t.Cleanup(club.Close)
	sp, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	first, s, oldID := pairTask(t, sp, providerMuse, "mine-fixture", task)
	hidden := s
	hidden.ExternalID = "bc-33333333-3333-4333-8333-333333333333"
	hidden.SessionKey = core.SessionKey(providerMuse, first.AccountID, hidden.ExternalID)
	hiddenID := taskMachineID(first, hidden)
	main := s
	main.ExternalID = "main" // every Muse account has it
	main.SessionKey = core.SessionKey(providerMuse, first.AccountID, main.ExternalID)
	mainID := taskMachineID(first, main)
	hidden.IsHidden = true
	if _, err := sp.Store().UpsertSessions(ctx, []store.Session{hidden, main}, 2); err != nil {
		t.Fatal(err)
	}
	remove := func(id string) {
		t.Helper()
		if err := sp.RemoveAccount(ctx, protocol.RemoveAccountParams{AccountID: id}); err != nil {
			t.Fatal(err)
		}
	}
	remove(first.AccountID)

	// The browser on that computer is signed in to another Muse account now: the external account ID is the same.
	swapped, _, _ := pairTask(t, sp, providerMuse, "mine-fixture", "bc-22222222-2222-4222-8222-222222222222")
	if swapped.ExternalAccountID != first.ExternalAccountID {
		t.Fatal("not the same external account ID")
	}
	for _, id := range []string{oldID, hiddenID, mainID} {
		if !othersTask(ctx, sp, swapped, id) {
			t.Fatal("another Muse account in the same browser got the computer")
		}
	}
	remove(swapped.AccountID)

	again, _, _ := pairTask(t, sp, providerMuse, "mine-fixture", task)
	for _, id := range []string{oldID, hiddenID, mainID} {
		if othersTask(ctx, sp, again, id) {
			t.Fatal("the account does not get its own computer back")
		}
	}
	for what, broken := range map[string]unreadableStore{"removed accounts": {noRemoved: true}, "its sessions before": {noSessions: first.AccountID}, "its sessions": {noSessions: again.AccountID}} {
		st.noRemoved, st.noSessions = broken.noRemoved, broken.noSessions
		if !othersTask(ctx, sp, again, oldID) {
			t.Fatalf("allowed without reading %s", what)
		}
	}
	st.noRemoved, st.noSessions = false, ""

	nameless := again
	nameless.ExternalAccountID = ""
	if !othersTask(ctx, sp, nameless, oldID) {
		t.Fatal("allowed without knowing whose account it is")
	}
}

// A page shown earlier still has its buttons after the sandbox stopped. The lookup and the bind are refused then, as the
// page would no longer offer them; letting a computer go is not.
func TestBindMachineNeedsTheSandboxRunning(t *testing.T) {
	const task = "bc-11111111-1111-4111-8111-111111111111"
	ctx := t.Context()
	fake := &perCredentialProvider{termBoxProvider{quotaTestProvider: quotaTestProvider{name: grokBot}, box: provider.BoxState{State: "running"}}}
	club := core.New(core.Options{Registry: provider.NewRegistry(fake), FollowUps: []time.Duration{}, WatchLimit: -1})
	dir := t.TempDir()
	h := exttest.StartWith(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), func(params *wire.InitializeParams) {
		params.Extension.DataDir = dir
		params.Hub.Scopes = []string{"machines.read"}
	})
	sp, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	h.Answer(methodMachinesStatus, func(raw json.RawMessage) (any, error) {
		var req machineStatusParams
		_ = json.Unmarshal(raw, &req)
		return machineStatusResult{MachineID: req.MachineID, Exists: req.MachineID == "my-mac", Online: true, Name: "Studio Mac"}, nil
	})
	acct, s, scope := pairTask(t, sp, grokBot, "mine-fixture", task)
	page := pageState{Page: pageCloud, Account: acct.AccountID, CloudSession: s.SessionKey}
	bound := func() string {
		t.Helper()
		id, err := sp.TaskMachine(ctx, acct.AccountID, scope)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	var shown pageState
	found := act(t, h, page, actMachineFind, map[string]string{fieldHubMachine: "my-mac"}).View
	if err := json.Unmarshal([]byte(found.State), &shown); err != nil || buttonAction(found, actMachineBind) == nil {
		t.Fatalf("no bind offered while the sandbox runs: %v", err)
	}
	for _, c := range []struct {
		name string
		box  provider.BoxState
		err  error
		want string
	}{
		{"stopped", provider.BoxState{State: "stopped"}, nil, "已停止"},
		{"paused", provider.BoxState{State: "paused"}, nil, "已休眠"},
		{"unknown", provider.BoxState{}, nil, "状态未知"},
		{"unreadable", provider.BoxState{}, errors.New("private-detail"), "无法核实沙箱"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake.box, fake.boxErr = c.box, c.err
			for id, res := range map[string]*wire.ActionResult{
				actMachineFind: act(t, h, page, actMachineFind, map[string]string{fieldHubMachine: "my-mac"}),
				actMachineBind: act(t, h, shown, actMachineBind, nil),
			} {
				if data := cloudJSON(t, res); !strings.Contains(res.Toast, c.want) || strings.Contains(data, "private-detail") {
					t.Errorf("%s said %q, want %q", id, res.Toast, c.want)
				}
			}
			if got := bound(); got != "" {
				t.Errorf("bound to %q", got)
			}

			for _, unbind := range []struct {
				id   string
				page pageState
			}{{actMachineUnbind, page}, {actMachineUnbindAll, pageState{Page: pageCloud, Account: acct.AccountID}}} {
				if err := sp.SetTaskMachine(ctx, acct.AccountID, scope, "my-mac"); err != nil {
					t.Fatal(err)
				}
				if act(t, h, unbind.page, unbind.id, nil); bound() != "" {
					t.Errorf("%s did not let the computer go", unbind.id)
				}
			}
		})
	}

	fake.box, fake.boxErr = provider.BoxState{State: "running"}, nil
	if act(t, h, shown, actMachineBind, nil); bound() != "my-mac" {
		t.Fatal("the same page does not bind once the sandbox runs again")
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
