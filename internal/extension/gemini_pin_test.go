package extension

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/provider"
)

// A Gemini account is only paired as one of the discovered Google accounts: a pairing without discovery (a
// replayed action) is refused with the discovery guidance, and nothing is added or run in the browser.
func TestGeminiPairWithoutDiscoveryIsRefused(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	t.Cleanup(club.Close)
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	h.Answer("browser.machines", func(json.RawMessage) (any, error) {
		return wire.BrowserMachinesResult{Machines: []wire.BrowserMachine{
			{MachineID: "mac-home", Name: "Home Mac", Backend: "ego", Online: true, Ready: true}}}, nil
	})
	var runs atomic.Int32
	h.Answer("browser.run", func(json.RawMessage) (any, error) {
		runs.Add(1)
		out, _ := json.Marshal(map[string]any{"value": map[string]any{"email": "ada@example.com", "name": "Ada", "tasks": 0},
			"url": "https://gemini.google.com/app", "title": "Gemini"})
		return wire.BrowserRunResult{Backend: "ego", Output: string(out)}, nil
	})
	for _, values := range []map[string]string{
		{fieldMachine: "mac-home|ego"},
		{fieldMachine: "mac-home|ego", fieldGeminiAccounts: " "},
	} {
		res := act(t, h, pageState{Page: pageBrowserPair, Provider: providerGemini}, actBrowserPair, values)
		if res.Pop || !strings.Contains(res.Toast, "查找已登录的 Google 账号") {
			t.Fatalf("pairing without discovery = %+v", res)
		}
	}
	space, err := club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := space.Status(context.Background()); err != nil || len(st.Accounts) != 0 {
		t.Fatalf("accounts = %+v, %v", st.Accounts, err)
	}
	if n := runs.Load(); n != 0 {
		t.Fatalf("the browser ran %d scripts", n)
	}
}

// Two Gemini accounts each have their own main chat titled "Gemini": the rows look alike but their session_key
// tells them apart, and the tool says to compare session_key only.
func TestTwoGeminiAccountsListDistinctSessionKeysForMain(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	t.Cleanup(club.Close)
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	h.Answer("browser.machines", func(json.RawMessage) (any, error) {
		return wire.BrowserMachinesResult{Machines: []wire.BrowserMachine{
			{MachineID: "mac-home", Name: "Home Mac", Backend: "ego", Online: true, Ready: true}}}, nil
	})
	h.Answer("browser.run", func(raw json.RawMessage) (any, error) {
		var p wire.BrowserRunParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		work := strings.Contains(p.Script, `"work@example.com"`)
		var value any
		switch {
		case p.Slot == "pac-gemini-probe":
			value = map[string]any{"accounts": []map[string]any{
				{"email": "personal@example.com", "name": "Ada", "auth_user": 0},
				{"email": "work@example.com", "name": "Ada", "auth_user": 1}}}
		case strings.Contains(p.Script, "return { email") && work:
			value = map[string]any{"email": "work@example.com", "name": "Ada", "tasks": 0, "authUser": 1}
		case strings.Contains(p.Script, "return { email"):
			value = map[string]any{"email": "personal@example.com", "name": "Ada", "tasks": 0, "authUser": 0}
		case strings.Contains(p.Script, "return { main") && work:
			value = map[string]any{"main": "", "authUser": 1}
		case strings.Contains(p.Script, "return { main"):
			value = map[string]any{"main": "", "authUser": 0}
		default:
			value = map[string]any{"messages": []any{}}
		}
		out, _ := json.Marshal(map[string]any{"value": value, "url": "https://gemini.google.com/app", "title": "Gemini"})
		return wire.BrowserRunResult{Backend: "ego", Output: string(out)}, nil
	})
	st0 := pageState{Page: pageBrowserPair, Provider: providerGemini}
	disc := act(t, h, st0, actBrowserDiscover, map[string]string{fieldMachine: "mac-home|ego"})
	sel, _ := json.Marshal([]string{"personal@example.com", "work@example.com"})
	if res := act(t, h, stateFrom(t, disc.View), actBrowserPair, map[string]string{fieldMachine: "mac-home|ego", fieldGeminiAccounts: string(sel)}); !strings.Contains(res.Toast, "已添加 2 个账号") {
		t.Fatalf("pair = %+v", res)
	}
	space, err := club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	st, err := space.Status(context.Background())
	if err != nil || len(st.Accounts) != 2 {
		t.Fatalf("accounts = %+v, %v", st.Accounts, err)
	}
	for _, a := range st.Accounts {
		setControl(t, club, a.AccountID, core.ControlRead)
		if err := space.SyncAccount(context.Background(), a.AccountID); err != nil {
			t.Fatal(err)
		}
	}
	var res wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: toolList, Args: json.RawMessage(`{}`)}, &res); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Accounts []listedAccount `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(strings.SplitN(res.Text, "\n", 2)[0]), &listed); err != nil {
		t.Fatalf("%v: %s", err, res.Text)
	}
	mains := map[string]string{} // session_key -> account_id
	for _, a := range listed.Accounts {
		for _, s := range a.Sessions {
			if s.Title == "Gemini" {
				mains[s.SessionKey] = a.AccountID
			}
		}
	}
	if len(listed.Accounts) != 2 || len(mains) != 2 {
		t.Fatalf("main rows = %v in %+v", mains, listed.Accounts)
	}
	owners := map[string]bool{}
	for _, id := range mains {
		owners[id] = true
	}
	if len(owners) != 2 {
		t.Fatalf("both main rows belong to one account: %v", mains)
	}
	if d := readTools.Tools[0].Description; readTools.Tools[0].Name != toolList || !strings.Contains(d, "只看 session_key") {
		t.Fatalf("list tool description: %s", d)
	}
}
