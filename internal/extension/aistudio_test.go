package extension

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/provider"
)

// Google AI Studio is added like Gemini: the Google accounts signed in to the computer's browser are found (in a probe
// space of AI Studio's own), and each chosen one is added on its own, bound by its e-mail to its own tab. An account
// that has not allowed AI Studio its Google Drive is refused with what to do there, never as being signed out.
func TestAIStudioMultiAccountPairingAndDriveWords(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	t.Cleanup(club.Close)
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	h.Answer("browser.machines", func(json.RawMessage) (any, error) {
		return wire.BrowserMachinesResult{Machines: []wire.BrowserMachine{
			{MachineID: "mac-home", Name: "Home Mac", Backend: "ego", Online: true, Ready: true},
		}}, nil
	})
	var mu sync.Mutex
	var slots []string
	h.Answer("browser.run", func(raw json.RawMessage) (any, error) {
		var p wire.BrowserRunParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		slots = append(slots, p.Slot)
		mu.Unlock()
		var value any
		switch {
		case p.Slot == "pac-aistudio-probe":
			value = map[string]any{"accounts": []map[string]any{
				{"email": "ada@example.com", "name": "Ada Lovelace", "auth_user": 0},
				{"email": "bo@example.com", "auth_user": 1},
			}}
		case strings.Contains(p.Script, "return { email: __acct.email"):
			if strings.Contains(p.Script, `"want":"bo@example.com"`) {
				value = map[string]any{"error": "drive"}
			} else {
				value = map[string]any{"email": "ada@example.com", "name": "Ada Lovelace", "authUser": 0}
			}
		case strings.Contains(p.Script, "return { prompts }"):
			value = map[string]any{"prompts": []map[string]any{{"id": "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI", "title": "Release notes", "at": 1796731200000}}, "authUser": 0}
		default:
			value = map[string]any{"messages": []any{}, "models": []any{}}
		}
		out, _ := json.Marshal(map[string]any{"value": value, "url": "https://aistudio.google.com/u/0/library", "title": "Google AI Studio"})
		return wire.BrowserRunResult{Backend: "ego", Output: string(out)}, nil
	})

	st0 := pageState{Page: pageBrowserPair, Provider: providerAIStudio}
	_, vZh := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "zh-Hans", 11, st0)
	noJargon(t, "aistudio pair step1 zh", vZh)
	if !strings.Contains(text(vZh), "查找已登录的 Google 账号") || !strings.Contains(text(vZh), "aistudio.google.com") {
		t.Fatalf("step1 zh = %s", text(vZh))
	}
	_, vEn := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "en", 11, st0)
	if !strings.Contains(text(vEn), "Find signed-in Google accounts") || hasHan(text(vEn)) {
		t.Fatalf("step1 en = %s", text(vEn))
	}

	disc := act(t, h, st0, actBrowserDiscover, map[string]string{fieldMachine: "mac-home|ego"})
	if disc.View == nil || !strings.Contains(disc.Toast, "找到 2 个已登录的 Google 账号") {
		t.Fatalf("discover = %+v", disc)
	}
	noJargon(t, "aistudio discovered", disc.View)
	if dt := text(disc.View); !strings.Contains(dt, "Ada Lovelace (ada@example.com)") || !strings.Contains(dt, "bo@example.com") || !strings.Contains(dt, "Allow access") {
		t.Fatalf("discovered view = %s", dt)
	}
	stDisc := stateFrom(t, disc.View)
	stDiscEn := stDisc
	stDiscEn.Note, stDiscEn.NoteTone = "", ""
	if _, v := renderRaw(t, h, HomeUI, wire.PlacementNavPage, "en", 11, stDiscEn); hasHan(text(v)) || !strings.Contains(text(v), "Allow access") {
		t.Fatalf("discovered en = %s", text(v))
	}

	sel, _ := json.Marshal([]string{"ada@example.com", "bo@example.com"})
	res := act(t, h, stDisc, actBrowserPair, map[string]string{fieldMachine: "mac-home|ego", fieldGeminiAccounts: string(sel)})
	if res.View == nil || !strings.Contains(res.Toast, "已添加 1 个账号") || !strings.Contains(res.Toast, "bo@example.com") ||
		!strings.Contains(res.Toast, "Google Drive") || !strings.Contains(res.Toast, "Allow access") || strings.Contains(res.Toast, "没有登录") {
		t.Fatalf("pair = %+v", res)
	}

	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	st, err := space.Status(ctx)
	if err != nil || len(st.Accounts) != 1 {
		t.Fatalf("accounts = %+v, %v", st.Accounts, err)
	}
	acct := st.Accounts[0]
	if acct.Provider != providerAIStudio || acct.Email != "ada@example.com" || acct.ExternalAccountID != "aistudio:ada@example.com" {
		t.Errorf("account = %+v", acct)
	}
	mu.Lock()
	defer mu.Unlock()
	own := false
	for _, s := range slots {
		if strings.HasPrefix(s, "pac-gemini") {
			t.Errorf("AI Studio ran in Gemini's space %q", s)
		}
		own = own || (strings.HasPrefix(s, "pac-aistudio-") && s != "pac-aistudio-probe")
	}
	if !own {
		t.Errorf("no per-account AI Studio space: %v", slots)
	}
}

// DRIVE_ACCESS_REQUIRED is said in words for AI Studio: what is missing (Google Drive), where to allow it and that
// only the owner can, in both languages; and a refused start says so to the assistant.
func TestAIStudioDriveProblemWords(t *testing.T) {
	w := place{Provider: providerAIStudio, Browser: true, MachineID: "mac-home", Machine: "Home Mac", Backend: "ego"}
	for _, l := range []lang{"zh", "en"} {
		p, ok := problemOf(l, provider.CodeDriveAccess, w)
		if !ok || !p.NeedsUser || !p.Recheck {
			t.Fatalf("%s: %+v", l, p)
		}
		all := p.Short + p.Text(l)
		for _, want := range []string{"Google Drive", "aistudio.google.com", "Allow access", "Home Mac"} {
			if !strings.Contains(all, want) {
				t.Errorf("%s: %q lacks %q", l, all, want)
			}
		}
		if l == "en" && hasHan(all) {
			t.Errorf("en words in Chinese: %q", all)
		}
	}
	if !providerCode(provider.CodeDriveAccess) || !needsLiveScreen(provider.CodeDriveAccess, w) {
		t.Error("DRIVE_ACCESS_REQUIRED is not explained or not shown on the computer's screen")
	}
	words, ok := startWords(provider.CodeDriveAccess, providerAIStudio)
	if !ok || !strings.Contains(words, "Google Drive") || !strings.Contains(words, "Allow access") || strings.Contains(words, "ChatGPT") {
		t.Errorf("start words = %q", words)
	}
	if words, ok := startWords(provider.CodeModelUnavailable, providerAIStudio); !ok || !strings.Contains(words, "Google 账号") {
		t.Errorf("model words = %q", words)
	}
	if f := siteOf("zh", providerAIStudio); f.host != "aistudio.google.com" || f.gate != "Google" {
		t.Errorf("site = %+v", f)
	}
}
