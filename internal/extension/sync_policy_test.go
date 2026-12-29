package extension

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/browser"
)

func waitCalls(t *testing.T, e *inboxEnv, want int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for e.prov.calls.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("provider calls = %d, want >= %d", e.prov.calls.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func quietCalls(t *testing.T, e *inboxEnv, want int64, what string) {
	t.Helper()
	deadline := time.Now().Add(80 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := e.prov.calls.Load(); got != want {
			t.Fatalf("%s: provider calls = %d, want %d", what, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The Inbox scan reads every chat from the store only; opening one Inbox item refreshes that chat in the background,
// once per cooldown.
func TestInboxScanNeverRefreshesItemOpenDoes(t *testing.T) {
	e := newInboxEnv(t, inboxOn)
	key := e.sessionKey(0, "main")
	base := e.prov.calls.Load()
	for range 5 {
		_ = e.collect()
	}
	quietCalls(t, e, base, "the Inbox scan reached the provider")

	item := &wire.UIInboxItem{ID: "i1", Extra: map[string]json.RawMessage{"connector": json.RawMessage(`{"thread":"` + key + `"}`)}}
	render := func() {
		var v wire.View
		_ = e.h.Call("ui.render", wire.UIParams{Contribution: InboxItemUI, Placement: wire.PlacementInboxItem, Size: "full", UIVersion: 6,
			Locale: "zh-Hans", Item: item}, &v) // no choices: the page answers unsupported, the refresh still starts
	}
	render()
	waitCalls(t, e, base+1)
	after := e.prov.calls.Load()
	render()
	render()
	quietCalls(t, e, after, "opening the item again inside the cooldown")
	e.now.Add(core.DefaultLazySyncCooldown.Milliseconds() + 1000)
	render()
	waitCalls(t, e, after+1)
}

// The hub's agentsrc.messages (the owner opening a session in Persona) refreshes the newest page only.
func TestHubMessagesRefreshNewestPageOnly(t *testing.T) {
	e := newInboxEnv(t, inboxOn)
	key := e.sessionKey(0, "main")
	base := e.prov.calls.Load()
	// The program's agentsrc handler, as the hub calls it when the owner opens a session.
	handler := program(e.club, pac.Version(), e.push, nil).Namespaces[protocol.AgentSourceNamespace]
	messages := func(cursor string) error {
		raw, _ := json.Marshal(protocol.MessagesParams{Contribution: Contribution, SessionKey: key, Cursor: cursor})
		_, err := handler(context.Background(), protocol.MethodMessages, raw)
		return err
	}
	if err := messages(""); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, e, base+1)
	after := e.prov.calls.Load()
	if err := messages(""); err != nil {
		t.Fatal(err)
	}
	quietCalls(t, e, after, "a second open inside the cooldown")
	e.now.Add(time.Hour.Milliseconds())
	// An older page (scrolling back) is not an open, whether its cursor is good or refused.
	_ = messages("bm90LWEtY3Vyc29y")
	quietCalls(t, e, after, "an older page")
	// The club's own reads (the assistant runtime through Club.Call, tools through Space.Messages) never refresh.
	raw, _ := json.Marshal(protocol.MessagesParams{SessionKey: key})
	if _, err := e.club.Call(context.Background(), core.DefaultSpace, "agentsrc.messages", raw); err != nil {
		t.Fatal(err)
	}
	if _, err := e.space.Messages(context.Background(), protocol.MessagesParams{SessionKey: key}); err != nil {
		t.Fatal(err)
	}
	quietCalls(t, e, after, "the club's own reads")
	if err := messages(""); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, e, after+1)
}

func TestConfigSyncPolicy(t *testing.T) {
	e := newInboxEnv(t, `{"demo_echo":true}`)
	if e.club.BrowserPollInterval() != 0 || !e.club.LazySessionSync() {
		t.Fatalf("defaults: browser poll %v lazy %v", e.club.BrowserPollInterval(), e.club.LazySessionSync())
	}
	if p := e.club.RefreshPolicy(); p.Adaptive || p.Concurrency != 1 || p.Min != 5*time.Minute || p.Max != 2*time.Hour {
		t.Fatalf("default refresh policy = %+v, want fixed", p)
	}
	ea := newInboxEnv(t, `{"demo_echo":true,"browser_refresh_mode":"adaptive","browser_refresh_min":"15m","browser_refresh_max":"60m","browser_refresh_concurrency":3}`)
	if p := ea.club.RefreshPolicy(); !p.Adaptive || p.Concurrency != 3 || p.Min != 15*time.Minute || p.Max != time.Hour {
		t.Fatalf("configured refresh policy = %+v", p)
	}
	eb := newInboxEnv(t, `{"demo_echo":true,"browser_refresh_mode":"adaptive","browser_refresh_min":"60m","browser_refresh_max":"5m"}`)
	if p := eb.club.RefreshPolicy(); p.Adaptive {
		t.Fatalf("a shortest interval past the longest = %+v, want fixed", p)
	}
	gem, ok := e.club.Registry().Get(browser.SiteGeminiTasks.Provider)
	if !ok {
		t.Fatal("browser providers not registered")
	}
	if p := gem.(*browser.Adapter).TabRecycle(); p.Idle != 0 || !p.CloseAfterRead || p.MaxResident != 1 {
		t.Fatalf("default tab policy = %+v", p)
	}

	e2 := newInboxEnv(t, `{"demo_echo":true,"browser_poll_interval":"15m","lazy_session_sync":false,"browser_tab_idle":"0s"}`)
	if e2.club.BrowserPollInterval() != 15*time.Minute || e2.club.LazySessionSync() {
		t.Fatalf("configured: browser poll %v lazy %v", e2.club.BrowserPollInterval(), e2.club.LazySessionSync())
	}
	gem2, _ := e2.club.Registry().Get(browser.SiteGeminiTasks.Provider)
	if p := gem2.(*browser.Adapter).TabRecycle(); !p.CloseAfterRead {
		t.Fatalf("0s tab policy = %+v", p)
	}

	e3 := newInboxEnv(t, `{"demo_echo":true,"browser_poll_interval":"2m","browser_tab_idle":"90s"}`)
	if e3.club.BrowserPollInterval() != 0 {
		t.Fatalf("an invalid interval should leave polling off, got %v", e3.club.BrowserPollInterval())
	}
	gem3, _ := e3.club.Registry().Get(browser.SiteGeminiTasks.Provider)
	if p := gem3.(*browser.Adapter).TabRecycle(); p.Idle != 90*time.Second || p.CloseAfterRead {
		t.Fatalf("90s tab policy = %+v", p)
	}
}

func TestManifestOffersSyncSettings(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Default any `json:"default"`
				OneOf   []struct {
					Const string `json:"const"`
				} `json:"oneOf"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	props := m.Configuration.Properties
	poll, ok := props["browser_poll_interval"]
	if !ok || poll.Default != "off" {
		t.Fatalf("browser_poll_interval = %+v", poll)
	}
	var got []string
	for _, o := range poll.OneOf {
		got = append(got, o.Const)
		if _, err := core.ParseBrowserPollInterval(o.Const); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != len(core.BrowserPollChoices) {
		t.Fatalf("choices %v, want %v", got, core.BrowserPollChoices)
	}
	if lazy, ok := props["lazy_session_sync"]; !ok || lazy.Default != true {
		t.Fatalf("lazy_session_sync = %+v", lazy)
	}
	for name, def := range map[string]any{"browser_refresh_mode": "fixed", "browser_refresh_min": "5m", "browser_refresh_max": "120m",
		"browser_refresh_concurrency": float64(core.DefaultRefreshConcurrency)} {
		if p, ok := props[name]; !ok || p.Default != def {
			t.Fatalf("%s = %+v, want default %v", name, p, def)
		}
	}
	for _, o := range props["browser_refresh_max"].OneOf {
		if _, err := core.ParseRefreshPolicy(protocol.BrowserRefresh{Mode: "adaptive", MinInterval: "1m", MaxInterval: o.Const}); err != nil {
			t.Fatal(err)
		}
	}
	idle, ok := props["browser_tab_idle"]
	if !ok || idle.Default != "auto" {
		t.Fatalf("browser_tab_idle = %+v", idle)
	}
	for _, o := range idle.OneOf {
		if o.Const == "auto" {
			continue
		}
		if _, err := browser.ParseTabIdle(o.Const); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPairedAccountsWithoutGateway(t *testing.T) {
	w := &handoffWatch{}
	p := newPairedAccounts(w)
	if p.paired(context.Background(), "acct") {
		t.Fatal("paired without a gateway")
	}
	w.setDir(t.TempDir())
	if p.paired(context.Background(), "acct") {
		t.Fatal("paired with no gateway database")
	}
}

func TestGlobalCompanionLifecycle(t *testing.T) {
	t.Setenv(browser.EnvTabIdle, "")
	first := newInboxEnv(t, `{"demo_echo":true}`)
	second := newInboxEnv(t, `{"demo_echo":true,"browser_tab_idle":"90s"}`)
	for _, name := range []string{"muse", "claude_duet", "gemini_tasks", "gemini_agent", "aistudio", "dots", "chatgpt_work", "chatgpt_chat", "chatgpt_codex", "claude_chat", "claude_work", "claude_code"} {
		a, ok := first.club.Registry().Get(name)
		b, found := second.club.Registry().Get(name)
		if !ok || !found {
			t.Errorf("missing %s", name)
			continue
		}
		if !a.(*browser.Adapter).MaxMemorySavings() || b.(*browser.Adapter).TabRecycle().Idle != 90*time.Second {
			t.Errorf("host config leaked for %s", name)
		}
	}
	mode := "0s"
	if _, err := second.space.SetSettings(context.Background(), protocol.SettingsParams{BrowserTabIdle: &mode}); err == nil {
		t.Fatal("standalone setting overwrote companion")
	}
}
