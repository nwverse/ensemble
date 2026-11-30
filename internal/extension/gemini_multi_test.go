package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/names"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

func checkDecodedViewJSON(t *testing.T, where string, raw json.RawMessage) *wire.View {
	t.Helper()
	v, err := wire.DecodeCheckedViewJSON(raw)
	if err != nil {
		t.Fatalf("%s failed DecodeCheckedViewJSON: %v\n%s", where, err, raw)
	}
	return &v
}

func renderRaw(t *testing.T, h *exttest.Host, contribution, placement, locale string, uiVersion int, st pageState) (json.RawMessage, *wire.View) {
	t.Helper()
	var raw json.RawMessage
	if err := h.Call("ui.render", wire.UIParams{
		Contribution: contribution,
		Placement:    placement,
		Size:         "full",
		UIVersion:    uiVersion,
		Locale:       locale,
		State:        stateOf(st),
	}, &raw); err != nil {
		t.Fatalf("ui.render %s %s %+v: %v", contribution, locale, st, err)
	}
	return raw, checkDecodedViewJSON(t, contribution+" "+locale, raw)
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestGeminiMultiAccountDiscoveryPairingAndEmailDisplay(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	h.Answer("browser.machines", func(json.RawMessage) (any, error) {
		return wire.BrowserMachinesResult{Machines: []wire.BrowserMachine{
			{MachineID: "mac-home", Name: "Home Mac", Backend: "ego", Online: true, Ready: true},
		}}, nil
	})
	var slots []string
	h.Answer("browser.run", func(raw json.RawMessage) (any, error) {
		var p wire.BrowserRunParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		slots = append(slots, p.Slot)
		var value any
		switch {
		case p.Slot == "pac-gemini-probe":
			value = map[string]any{"accounts": []map[string]any{
				{"email": "personal@example.com", "name": "Ada Lovelace", "auth_user": 0},
				{"email": "work@example.com", "name": "Ada Lovelace", "auth_user": 1},
			}}
		case strings.Contains(p.Script, "return { email"):
			if strings.Contains(p.Script, `"work@example.com"`) {
				value = map[string]any{"email": "work@example.com", "name": "Ada Lovelace", "tasks": 1, "authUser": 1}
			} else {
				value = map[string]any{"email": "personal@example.com", "name": "Ada Lovelace", "tasks": 0, "authUser": 0}
			}
		case strings.Contains(p.Script, "return { main"):
			if strings.Contains(p.Script, `"work@example.com"`) {
				value = map[string]any{"main": "wmain1234", "authUser": 1, "tasks": []map[string]any{{"id": "wt1", "title": "Work task", "at": 2, "status": "ready"}}}
			} else {
				value = map[string]any{"main": "pmain1234", "authUser": 0, "tasks": []map[string]any{{"id": "pt1", "title": "Personal task", "at": 1, "status": "ready"}}}
			}
		default:
			value = map[string]any{"messages": []any{}}
		}
		out, _ := json.Marshal(map[string]any{"value": value, "url": "https://gemini.google.com/app", "title": "Gemini"})
		return wire.BrowserRunResult{Backend: "ego", Output: string(out)}, nil
	})

	// 1. Initial Gemini pairing page passes DecodeCheckedViewJSON and noJargon in both zh and en.
	st0 := pageState{Page: pageBrowserPair, Provider: providerGemini}
	_, vZh := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "zh-Hans", 11, st0)
	noJargon(t, "gemini pair step1 zh", vZh)
	if !strings.Contains(text(vZh), "查找已登录的 Google 账号") {
		t.Fatalf("step1 zh missing discover button: %s", text(vZh))
	}
	_, vEn := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "en", 11, st0)
	if !strings.Contains(text(vEn), "Find signed-in Google accounts") || hasHan(text(vEn)) {
		t.Fatalf("step1 en = %s", text(vEn))
	}

	// 2. Discover signed-in Google accounts.
	discRes := act(t, h, st0, actBrowserDiscover, map[string]string{fieldMachine: "mac-home|ego"})
	if discRes.View == nil || !strings.Contains(discRes.Toast, "找到 2 个已登录的 Google 账号") {
		t.Fatalf("discover result = %+v", discRes)
	}
	noJargon(t, "gemini pair discovered zh", discRes.View)
	discText := text(discRes.View)
	for _, want := range []string{"Ada Lovelace (personal@example.com)", "Ada Lovelace (work@example.com)", "添加所选账号"} {
		if !strings.Contains(discText, want) {
			t.Errorf("discovered view missing %q: %s", want, discText)
		}
	}
	stDisc := stateFrom(t, discRes.View)
	// English discovered view and UIVersion < 6 fallback both pass DecodeCheckedViewJSON.
	stDiscEn := stDisc
	stDiscEn.Note, stDiscEn.NoteTone = "", ""
	_, vDiscEn := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "en", 11, stDiscEn)
	if !strings.Contains(text(vDiscEn), "personal@example.com") || !strings.Contains(text(vDiscEn), "work@example.com") || hasHan(text(vDiscEn)) {
		t.Fatalf("discovered en = %s", text(vDiscEn))
	}
	_, vDiscOld := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "zh-Hans", 5, stDisc)
	noJargon(t, "gemini pair discovered v5", vDiscOld)

	// 3. Select BOTH Google accounts and bind them independently.
	selJSON, _ := json.Marshal([]string{"personal@example.com", "work@example.com"})
	pairRes := act(t, h, stDisc, actBrowserPair, map[string]string{
		fieldMachine:        "mac-home|ego",
		fieldGeminiAccounts: string(selJSON),
	})
	if pairRes.View == nil || !strings.Contains(pairRes.Toast, "已添加 2 个账号") ||
		!strings.Contains(pairRes.Toast, "personal@example.com") || !strings.Contains(pairRes.Toast, "work@example.com") {
		t.Fatalf("multi pair result = %+v", pairRes)
	}
	noJargon(t, "gemini pair after multi add", pairRes.View)
	if !strings.Contains(text(pairRes.View), "已接入") || !strings.Contains(text(pairRes.View), "都已经添加过了") {
		t.Fatalf("after adding all accounts, view should show Added: %s", text(pairRes.View))
	}
	// Verify all-added state in English as well.
	stAllEn := stateFrom(t, pairRes.View)
	stAllEn.Note, stAllEn.NoteTone = "", ""
	_, vAllEn := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "en", 11, stAllEn)
	if hasHan(text(vAllEn)) || !strings.Contains(text(vAllEn), "Added") {
		t.Fatalf("all-added en = %s", text(vAllEn))
	}

	// Both accounts exist independently in core with distinct ExternalAccountID and slots.
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	st, err := space.Status(ctx)
	if err != nil || len(st.Accounts) != 2 {
		t.Fatalf("accounts = %+v, %v", st.Accounts, err)
	}
	distinctSlots := map[string]bool{}
	for _, sl := range slots {
		if sl != "pac-gemini-probe" {
			distinctSlots[sl] = true
		}
	}
	if len(distinctSlots) < 2 {
		t.Fatalf("expected 2 distinct per-account Gemini slots, got %v", slots)
	}

	// 4. Home page, Accounts page, Account detail page, and club_agents_list clearly display both emails.
	for _, ui := range []struct{ id, placement string }{
		{HomeUI, wire.PlacementNavPage},
		{AccountsUI, wire.PlacementPluginPage},
	} {
		for _, loc := range []string{"zh-Hans", "en"} {
			_, v := renderRaw(t, h, ui.id, ui.placement, loc, 11, pageState{})
			if loc == "zh-Hans" {
				noJargon(t, ui.id+" list", v)
			}
			body := text(v)
			if !strings.Contains(body, "Ada Lovelace (personal@example.com)") || !strings.Contains(body, "Ada Lovelace (work@example.com)") {
				t.Errorf("%s %s missing full email display: %s", ui.id, loc, body)
			}
		}
	}
	for _, acct := range st.Accounts {
		setControl(t, club, acct.AccountID, core.ControlRead)
		_, pv := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "zh-Hans", 11, pageState{Page: pageAccount, Account: acct.AccountID})
		noJargon(t, "gemini detail", pv)
		if infoRow(pv, "邮箱") != acct.Email || acct.Email == "" {
			t.Errorf("detail page email row = %q, acct.Email = %q", infoRow(pv, "邮箱"), acct.Email)
		}
	}

	// club_agents_list returns email in both name and email field, and filters by email via query.
	var listRes wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: Connector, Name: toolList, Args: json.RawMessage(`{"query":"work@example.com"}`),
	}, &listRes); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Accounts []listedAccount `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(strings.SplitN(listRes.Text, "\n", 2)[0]), &listed); err != nil {
		t.Fatalf("unmarshal list: %v (%s)", err, listRes.Text)
	}
	if len(listed.Accounts) != 1 || listed.Accounts[0].Email != "work@example.com" ||
		!strings.Contains(listed.Accounts[0].Name, "work@example.com") {
		t.Fatalf("club_agents_list query by email = %+v", listed.Accounts)
	}
}

func TestLegacyGeminiAccountDisplaysEmailEverywhere(t *testing.T) {
	// Pre-0.7.15 Gemini account stored as "Gemini · Ada Lovelace" (without email in DisplayName),
	// with ExternalAccountID = "gemini:legacy@example.com".
	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := space.Store().InsertAccount(ctx, store.Account{
		AccountID:         "a000000000099",
		Provider:          providerGemini,
		DisplayName:       "Gemini · Ada Lovelace",
		NameSource:        names.SourceAuto,
		ExternalAccountID: "gemini:legacy@example.com",
		Status:            protocol.AccountError,
		LastError:         provider.CodeAuthFailed,
		AssistantControl:  string(core.ControlRead),
		CreatedAt:         now,
		UpdatedAt:         now,
	}); err != nil {
		t.Fatal(err)
	}

	// Home page, Accounts page, Overview card, Account detail page, and club_agents_list all show legacy@example.com.
	for _, tc := range []struct {
		id, placement string
		st            pageState
	}{
		{HomeUI, wire.PlacementNavPage, pageState{}},
		{AccountsUI, wire.PlacementPluginPage, pageState{}},
		{HomeCardUI, wire.PlacementOverviewCard, pageState{}},
		{HomeUI, wire.PlacementNavPage, pageState{Page: pageAccount, Account: "a000000000099"}},
	} {
		_, v := renderRaw(t, h, tc.id, tc.placement, "zh-Hans", 11, tc.st)
		noJargon(t, "legacy "+tc.id, v)
		if !strings.Contains(text(v), "legacy@example.com") {
			t.Errorf("%s did not show legacy Google email: %s", tc.id, text(v))
		}
	}

	var listRes wire.ConnectorCallResult
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{
		Contribution: Connector, Name: toolList, Args: json.RawMessage(`{}`),
	}, &listRes); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Accounts []listedAccount `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(strings.SplitN(listRes.Text, "\n", 2)[0]), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Accounts) != 1 || listed.Accounts[0].Email != "legacy@example.com" ||
		listed.Accounts[0].Name != "Gemini · Ada Lovelace (legacy@example.com)" {
		t.Fatalf("legacy club_agents_list = %+v", listed.Accounts)
	}
}

func TestGeminiPairingEdgeCases(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	h.Answer("browser.machines", func(json.RawMessage) (any, error) {
		return wire.BrowserMachinesResult{Machines: []wire.BrowserMachine{
			{MachineID: "mac-a", Name: "Home Mac", Backend: "ego", Online: true, Ready: true},
			{MachineID: "mac-b", Name: "Office Mac", Backend: "ego", Online: true, Ready: true},
		}}, nil
	})
	humanCheckMode := false
	h.Answer("browser.run", func(raw json.RawMessage) (any, error) {
		var p wire.BrowserRunParams
		_ = json.Unmarshal(raw, &p)
		if humanCheckMode || p.MachineID == "mac-b" {
			out, _ := json.Marshal(map[string]any{"value": map[string]any{"error": "human check"}})
			return wire.BrowserRunResult{Backend: "ego", Output: string(out)}, nil
		}
		var accts []map[string]any
		for i := 0; i < 6; i++ {
			accts = append(accts, map[string]any{"email": fmt.Sprintf("user%d@example.com", i), "name": fmt.Sprintf("User %d", i), "auth_user": i})
		}
		out, _ := json.Marshal(map[string]any{"value": map[string]any{"accounts": accts}})
		return wire.BrowserRunResult{Backend: "ego", Output: string(out)}, nil
	})

	// 1. CodeHumanCheck during step 1 discovery passes noJargon (ego lite named <= 1 time) and references the real
	// discover button name (not 「检查登录并添加」).
	humanCheckMode = true
	st0 := pageState{Page: pageBrowserPair, Provider: providerGemini}
	hcRes := act(t, h, st0, actBrowserDiscover, map[string]string{fieldMachine: "mac-a|ego"})
	noJargon(t, "discover human check zh", hcRes.View)
	if !strings.Contains(hcRes.Toast, "查找已登录的 Google 账号") || strings.Contains(hcRes.Toast, "检查登录并添加") {
		t.Fatalf("human check toast named wrong button: %q", hcRes.Toast)
	}
	rawHC, _ := json.Marshal(hcRes.View)
	checkDecodedViewJSON(t, "discover human check", rawHC)
	humanCheckMode = false

	// 2. Discover 6 accounts on mac-a, then switch to mac-b and try Add selected -> refused and stale list cleared.
	discRes := act(t, h, st0, actBrowserDiscover, map[string]string{fieldMachine: "mac-a|ego"})
	stDisc := stateFrom(t, discRes.View)
	selAll, _ := json.Marshal([]string{"user0@example.com", "user1@example.com", "user2@example.com", "user3@example.com", "user4@example.com", "user5@example.com"})
	switchRes := act(t, h, stDisc, actBrowserPair, map[string]string{
		fieldMachine:        "mac-b|ego",
		fieldGeminiAccounts: string(selAll),
	})
	noJargon(t, "switch machine refuse", switchRes.View)
	if stAfter := stateFrom(t, switchRes.View); stAfter.Discovered != "" || stAfter.Machine != "mac-b|ego" {
		t.Fatalf("switching machine did not clear stale discovered accounts: %+v", stAfter)
	}

	// Switching machines on Find again when new machine fails also clears stale discovered accounts.
	switchDisc := act(t, h, stDisc, actBrowserDiscover, map[string]string{fieldMachine: "mac-b|ego"})
	noJargon(t, "switch machine discover fail", switchDisc.View)
	if stAfter := stateFrom(t, switchDisc.View); stAfter.Discovered != "" || stAfter.Machine != "mac-b|ego" {
		t.Fatalf("switching machine on failed discover left stale accounts: %+v", stAfter)
	}

	// 3. Failing on 6 accounts at once in English and Chinese groups errors, stays <= wire.StringMost, and passes
	// DecodeCheckedViewJSON and noJargon.
	humanCheckMode = true
	for _, loc := range []string{"zh-Hans", "en"} {
		var rawRes json.RawMessage
		if err := h.Call("ui.action", wire.UIParams{
			Contribution: HomeUI, Placement: wire.PlacementNavPage, Size: "full", UIVersion: 11, Locale: loc,
			State: stateOf(stDisc), Action: actBrowserPair,
			Values: map[string]string{fieldMachine: "mac-a|ego", fieldGeminiAccounts: string(selAll)},
		}, &rawRes); err != nil {
			t.Fatalf("ui.action %s: %v", loc, err)
		}
		var ar struct {
			View  json.RawMessage `json:"view"`
			Toast string          `json:"toast"`
		}
		if err := json.Unmarshal(rawRes, &ar); err != nil {
			t.Fatal(err)
		}
		v := checkDecodedViewJSON(t, "6-fail "+loc, ar.View)
		if loc == "zh-Hans" {
			noJargon(t, "6-fail zh", v)
		}
		if len([]rune(ar.Toast)) > wire.StringMost {
			t.Errorf("%s grouped error exceeded StringMost: %d runes", loc, len([]rune(ar.Toast)))
		}
	}

	// 4. Malformed / blank / duplicate st.Discovered sanitizes cleanly, persists back to v.State, and passes
	// DecodeCheckedViewJSON.
	for _, tc := range []struct {
		raw       string
		wantEmpty bool
	}{
		{`[{"e":""}]`, true},
		{`[{"e":"dup@example.com","n":"One","u":0},{"e":"DUP@EXAMPLE.COM","n":"Two","u":1}]`, false},
		{`not-json`, true},
	} {
		_, v := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "zh-Hans", 11, pageState{
			Page: pageBrowserPair, Provider: providerGemini, Machine: "mac-a|ego", Discovered: tc.raw,
		})
		noJargon(t, "sanitized discovered", v)
		stOut := stateFrom(t, v)
		if tc.wantEmpty && stOut.Discovered != "" {
			t.Errorf("malformed %q was not cleared in v.State: %q", tc.raw, stOut.Discovered)
		}
		if !tc.wantEmpty && len(decodeDiscovered(stOut.Discovered)) != 1 {
			t.Errorf("duplicate %q was not deduplicated in v.State: %q", tc.raw, stOut.Discovered)
		}
	}

	// 5. Step 2 Find-again failure on the same computer with CodeHumanCheck names 「重新查找」 (not Step 1's button).
	humanCheckMode = true
	refindHC := act(t, h, stDisc, actBrowserDiscover, map[string]string{fieldMachine: "mac-a|ego"})
	noJargon(t, "step2 refind human check", refindHC.View)
	if !strings.Contains(refindHC.Toast, "重新查找") || strings.Contains(refindHC.Toast, "查找已登录的 Google 账号") {
		t.Fatalf("step2 refind human check named wrong button: %q", refindHC.Toast)
	}
}
