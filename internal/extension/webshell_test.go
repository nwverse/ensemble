package extension

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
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

// startWebShellHost is the program under a test hub that offers terminal_sessions and granted machines.exec as
// asked, with a demo account whose cloud computer is paired and online.
func startWebShellHost(t *testing.T, terminalSessions, machinesExec bool) (*exttest.Host, *core.Club, protocol.Account) {
	t.Helper()
	data, err := os.MkdirTemp("", "pac-ext-data-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	h := exttest.StartWith(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(`{"demo_echo":true}`)
		p.Extension.DataDir = data
		if terminalSessions {
			p.Hub.ExtensionPoints = map[string]int{pointTerminalSession: 1}
		}
		if machinesExec {
			p.Hub.Scopes = []string{"machines.read", scopeMachinesExec}
		}
	})
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: "echo-webshell", DisplayName: "Demo VM"})
	if err != nil {
		t.Fatal(err)
	}
	mid := takeoverMachineID(acct)
	h.Answer(methodMachinesStatus, func(raw json.RawMessage) (any, error) {
		var p machineStatusParams
		_ = json.Unmarshal(raw, &p)
		if p.MachineID == mid {
			return machineStatusResult{MachineID: mid, Name: "Demo VM box", Exists: true, Online: true, NodeOnline: true}, nil
		}
		return machineStatusResult{MachineID: p.MachineID}, nil
	})
	return h, club, acct
}

func actionsOf(v *wire.View) map[string]*wire.Action {
	out := map[string]*wire.Action{}
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Action != nil && c.Key != "" {
				out[c.Key] = c.Action
			}
			if c.Action != nil && c.Action.ID == actTermMachineExec {
				out[actTermMachineExec] = c.Action
			}
		}
	}
	return out
}

func viewText(v *wire.View) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestTerminalPageOffersPersonaTerminals(t *testing.T) {
	h, club, acct := startWebShellHost(t, true, true)
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	if err := space.SetAccountSSHTarget(context.Background(), acct.AccountID, core.SSHTarget{Target: "dev@100.64.0.1"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range bothLocales {
		var v wire.View
		if err := h.Call("ui.render", wire.UIParams{Contribution: AccountsUI, Placement: wire.PlacementPluginPage, Size: "full",
			UIVersion: 14, Locale: string(l), State: stateOf(pageState{Page: pageTerminal, Account: acct.AccountID})}, &v); err != nil {
			t.Fatal(err)
		}
		checkView(t, &v)
		acts := actionsOf(&v)
		if a := acts["webshell-open"]; a == nil || a.Open != webShellOpenLink(acct.AccountID, core.SSHTarget{Target: "dev@100.64.0.1"}) {
			t.Fatalf("%s: no WebShell open link: %+v", l, a)
		}
		if a := acts["native-term-"+takeoverMachineID(acct)]; a == nil || a.Open != nativeTerminalLink(takeoverMachineID(acct)) {
			t.Fatalf("%s: no native terminal link: %+v", l, a)
		}
		if acts[actTermMachineExec] == nil || acts[actTermMachineExec].Confirm == "" {
			t.Fatalf("%s: no confirmed machines.exec button", l)
		}
		// The page as the hub fits a full page keeps the links (an extension page may open these targets).
		for _, a := range []*wire.Action{acts["webshell-open"], acts["native-term-"+takeoverMachineID(acct)]} {
			if err := wire.CheckExtensionOpenFor(a.Open, ID); err != nil {
				t.Fatalf("%s: hub would strip %q: %v", l, a.Open, err)
			}
		}
		if strings.Contains(viewText(&v), "Blocker") || strings.Contains(viewText(&v), "卡点") {
			t.Fatalf("%s: the page still lists the blockers #16741 removed", l)
		}
	}
}

func TestTerminalPageOnAnOlderHub(t *testing.T) {
	h, club, acct := startWebShellHost(t, false, false)
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	_ = space.SetAccountSSHTarget(context.Background(), acct.AccountID, core.SSHTarget{Target: "dev@100.64.0.1"})
	v := render(t, h, pageState{Page: pageTerminal, Account: acct.AccountID})
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Action != nil && (strings.HasPrefix(c.Action.Open, "persona://terminal/") || strings.HasPrefix(c.Action.Open, "persona://ext-terminal/") || c.Action.ID == actTermMachineExec) {
				t.Fatalf("an older hub got a terminal action it cannot carry out: %+v", c.Action)
			}
		}
	}
	if !strings.Contains(viewText(v), "更新 Persona") {
		t.Fatal("the page does not say Persona needs an update")
	}
}

func TestMachineExecRunsAfterApproval(t *testing.T) {
	h, _, acct := startWebShellHost(t, true, true)
	mid := takeoverMachineID(acct)
	var mu sync.Mutex
	var got wire.MachinesExecParams
	release := make(chan struct{})
	h.Answer("machines.exec", func(raw json.RawMessage) (any, error) {
		<-release // the owner takes a while to approve on the phone
		mu.Lock()
		defer mu.Unlock()
		if err := json.Unmarshal(raw, &got); err != nil {
			return nil, err
		}
		return wire.MachinesExecResult{MachineID: got.MachineID, ExitCode: 0, Output: "Linux box 6.1\n", DurationMs: 12}, nil
	})
	st := pageState{Page: pageTerminal, Account: acct.AccountID}
	var res wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{Contribution: AccountsUI, Placement: wire.PlacementPluginPage, Size: "full", UIVersion: 14, Locale: "zh-Hans",
		State: stateOf(st), Action: actTermMachineExec, Values: map[string]string{fieldTermMachine: mid, fieldTermMachCmd: "uname -a"}}, &res); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Toast, "手机") {
		t.Fatalf("toast = %q, want it to say the phone asks", res.Toast)
	}
	if !strings.Contains(viewText(res.View), "等你批准") {
		t.Fatal("the pending run is not shown while the owner decides")
	}
	close(release)
	waitUntil(t, "the run's output", func() bool {
		v := render(t, h, st)
		return strings.Contains(viewText(v), "Linux box 6.1")
	})
	mu.Lock()
	defer mu.Unlock()
	if string(got.MachineID) != mid || got.Command != "uname -a" || got.TimeoutMs != 30000 || got.Reason == "" {
		t.Fatalf("machines.exec params = %+v", got)
	}
}

func TestMachineExecRefusals(t *testing.T) {
	h, _, acct := startWebShellHost(t, true, true)
	st := pageState{Page: pageTerminal, Account: acct.AccountID}
	act := func(values map[string]string) wire.ActionResult {
		var res wire.ActionResult
		if err := h.Call("ui.action", wire.UIParams{Contribution: AccountsUI, Placement: wire.PlacementPluginPage, Size: "full", UIVersion: 14, Locale: "en",
			State: stateOf(st), Action: actTermMachineExec, Values: values}, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	if r := act(map[string]string{fieldTermMachine: "someone-elses-box", fieldTermMachCmd: "id"}); !strings.Contains(r.Toast, "not this account") {
		t.Fatalf("another computer: %q", r.Toast)
	}
	if r := act(map[string]string{fieldTermMachine: takeoverMachineID(acct), fieldTermMachCmd: ""}); r.Toast == "" {
		t.Fatal("an empty command was not refused")
	}
	for _, code := range []string{"user_denied", "approval_not_granted", "machine_offline", "node_outdated"} {
		if w := machineExecWords("en", &ext.Error{Code: code, Message: code}); strings.Contains(w, "Did not run:") {
			t.Errorf("%s has no words of its own: %q", code, w)
		}
	}
}
