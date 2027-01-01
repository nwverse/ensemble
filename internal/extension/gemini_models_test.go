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
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

// fakeModelGemini simulates a Gemini Tasks adapter with model discovery, default/explicit model selection, and
// Task-mode session creation.
type fakeModelGemini struct {
	mu           sync.Mutex
	catalog      provider.ModelCatalog
	listErr      error
	startErr     error
	sendErr      error
	startedCalls []provider.StartOptions
	sentCalls    []provider.Outgoing
	sessions     []provider.RemoteSession
}

func (f *fakeModelGemini) Name() string       { return providerGemini }
func (f *fakeModelGemini) Connection() string { return protocol.ConnectionBrowser }
func (f *fakeModelGemini) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{
		ExternalAccountID: "gemini:work@example.com",
		Alias:             "Ada Lovelace (work@example.com)",
	}, nil
}
func (f *fakeModelGemini) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []provider.RemoteSession{{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true}}
	out = append(out, f.sessions...)
	return out, nil
}
func (f *fakeModelGemini) ListMessages(context.Context, string, provider.SessionRef, provider.ListOptions) (provider.RemotePage, error) {
	return provider.RemotePage{}, nil
}
func (f *fakeModelGemini) Send(_ context.Context, _ string, _ provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sentCalls = append(f.sentCalls, msg)
	if f.sendErr != nil {
		return provider.SendResult{}, f.sendErr
	}
	used := msg.Model
	if used == "" {
		used = f.catalog.Current
	}
	if used != "" {
		f.catalog.Current = used
	}
	return provider.SendResult{Status: provider.Sent, Model: used}, nil
}
func (f *fakeModelGemini) SupportsStart() bool  { return true }
func (f *fakeModelGemini) SupportsModels() bool { return true }
func (f *fakeModelGemini) ListModels(context.Context, string) (provider.ModelCatalog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return provider.ModelCatalog{}, f.listErr
	}
	return f.catalog, nil
}
func (f *fakeModelGemini) CreateSession(ctx context.Context, cred, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	return f.CreateSessionWithOptions(ctx, cred, text, provider.StartOptions{Title: title})
}
func (f *fakeModelGemini) CreateSessionWithOptions(_ context.Context, _ string, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startedCalls = append(f.startedCalls, opts)
	if f.startErr != nil {
		return provider.RemoteSession{}, provider.SendResult{}, f.startErr
	}
	used := opts.Model
	if used == "" {
		used = f.catalog.Current
	}
	if used != "" {
		f.catalog.Current = used
	}
	id := "task_model_" + strings.ToLower(strings.ReplaceAll(used, " ", "_"))
	ref := map[string]string{"url": "https://gemini.google.com/u/1/app/" + id, "status": "running"}
	if used != "" {
		ref["model"] = used
	}
	// Sidebar sync later lists this session WITHOUT Ref["model"] to verify core.keptModels preserves it.
	f.sessions = append(f.sessions, provider.RemoteSession{
		ExternalID: id,
		Title:      opts.Title,
		Kind:       protocol.KindTask,
		CanSend:    true,
		Ref:        map[string]string{"url": ref["url"]},
	})
	return provider.RemoteSession{
		ExternalID: id,
		Title:      opts.Title,
		Kind:       protocol.KindTask,
		CanSend:    true,
		Ref:        ref,
	}, provider.SendResult{Status: provider.Sent, Model: used}, nil
}

func renderGeminiChecked(t *testing.T, h *exttest.Host, contribution, placement, locale string, st pageState) *wire.View {
	t.Helper()
	_, v := renderRaw(t, h, contribution, placement, locale, 11, st)
	return v
}

func actWithLocale(t *testing.T, h *exttest.Host, contribution, locale string, st pageState, actionID string, vals map[string]string) *wire.ActionResult {
	t.Helper()
	var res wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{
		Contribution: contribution,
		Placement:    wire.PlacementNavPage,
		Size:         "full",
		UIVersion:    11,
		Locale:       locale,
		State:        stateOf(st),
		Action:       actionID,
		Values:       vals,
	}, &res); err != nil {
		t.Fatalf("ui.action %s %s: %v", actionID, locale, err)
	}
	if res.View != nil {
		raw, _ := json.Marshal(res.View)
		checkDecodedViewJSON(t, "action "+actionID+" "+locale, raw)
	}
	return &res
}

func TestGeminiModelUIAndDefaultModelConfig(t *testing.T) {
	fg := &fakeModelGemini{
		// Start with empty catalog (e.g. offline at first pair) to exercise the text-field fallback first.
		catalog: provider.ModelCatalog{},
	}
	club := core.New(core.Options{Registry: provider.NewRegistry(fg, named{grokBot}), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)

	gAcct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: providerGemini, Credential: "fixture-gemini-cred"})
	if err != nil {
		t.Fatal(err)
	}
	grok, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: grokBot, Credential: grokCredential})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Before any models are fetched, Gemini account page shows text field + Refresh button; Grok Bot has no model section.
	for _, locale := range []string{"zh-Hans", "en"} {
		v := renderGeminiChecked(t, h, HomeUI, wire.PlacementNavPage, locale, pageState{Page: pageAccount, Account: gAcct.AccountID})
		if locale == "zh-Hans" {
			noJargon(t, "gemini account before model fetch", v)
		}
		raw := text(v)
		if !strings.Contains(raw, `"name":"`+fieldDefaultModel+`"`) || !strings.Contains(raw, `"kind":"text"`) || !strings.Contains(raw, `"id":"`+actRefreshModels+`"`) {
			t.Fatalf("%s before refresh: expected text model field + refresh button, got %s", locale, raw)
		}
		gv := renderGeminiChecked(t, h, HomeUI, wire.PlacementNavPage, locale, pageState{Page: pageAccount, Account: grok.AccountID})
		if strings.Contains(text(gv), `"name":"`+fieldDefaultModel+`"`) {
			t.Fatalf("%s: non-model provider must not show default_model section", locale)
		}
	}

	// 2. Refresh models populates catalog and switches the account page to FieldKindChoice (omitting disabled models).
	fg.mu.Lock()
	fg.catalog = provider.ModelCatalog{
		Current: "Hydrogen",
		Models: []provider.ModelOption{
			{ID: "hydrogen", Name: "Hydrogen", Current: true},
			{ID: "carbon", Name: "Carbon"},
			{ID: "pro", Name: "Pro"},
			{ID: "legacy", Name: "Legacy", Disabled: true},
		},
	}
	fg.mu.Unlock()

	refreshRes := actWithLocale(t, h, HomeUI, "zh-Hans", pageState{Page: pageAccount, Account: gAcct.AccountID}, actRefreshModels, nil)
	if !strings.Contains(refreshRes.Toast, "已读取 3 个可用模型") || !strings.Contains(refreshRes.Toast, "Hydrogen") {
		t.Fatalf("refresh toast = %q", refreshRes.Toast)
	}
	for _, locale := range []string{"zh-Hans", "en"} {
		v := renderGeminiChecked(t, h, HomeUI, wire.PlacementNavPage, locale, pageState{Page: pageAccount, Account: gAcct.AccountID})
		if locale == "zh-Hans" {
			noJargon(t, "gemini account after model fetch", v)
		} else {
			if idx := sectionIndex(v, "Default model"); idx < 0 {
				t.Fatalf("en account page missing Default model section")
			} else if rawSec, _ := json.Marshal(v.Sections[idx]); hasHan(string(rawSec)) {
				t.Fatalf("en Default model section has stray Han characters: %s", rawSec)
			}
		}
		raw := text(v)
		if !strings.Contains(raw, `"kind":"choice"`) || !strings.Contains(raw, `"value":"Carbon"`) || strings.Contains(raw, `"value":"Legacy"`) {
			t.Fatalf("%s after refresh: unexpected choices: %s", locale, raw)
		}
	}

	// 3. Save default model "Carbon", verify Home & Accounts list show it and clearing via __auto__ works.
	saveRes := actWithLocale(t, h, HomeUI, "zh-Hans", pageState{Page: pageAccount, Account: gAcct.AccountID}, actDefaultModel, map[string]string{fieldDefaultModel: "Carbon"})
	if !strings.Contains(saveRes.Toast, "Carbon") {
		t.Fatalf("save toast = %q", saveRes.Toast)
	}
	homeZh := renderGeminiChecked(t, h, HomeUI, wire.PlacementNavPage, "zh-Hans", pageState{})
	noJargon(t, "home with default model", homeZh)
	if !strings.Contains(text(homeZh), "默认模型：Carbon") {
		t.Fatalf("home should show default model: %s", text(homeZh))
	}
	acctEn := renderGeminiChecked(t, h, AccountsUI, wire.PlacementPluginPage, "en", pageState{})
	if !strings.Contains(text(acctEn), "model: Carbon") {
		t.Fatalf("accounts en should show model: Carbon: %s", text(acctEn))
	}

	// 4. Even if the live model list drops Carbon later, the saved default stays a valid choice so wire.CheckView passes.
	fg.mu.Lock()
	fg.catalog = provider.ModelCatalog{Current: "Hydrogen", Models: []provider.ModelOption{{Name: "Hydrogen", Current: true}}}
	fg.mu.Unlock()
	actWithLocale(t, h, HomeUI, "zh-Hans", pageState{Page: pageAccount, Account: gAcct.AccountID}, actRefreshModels, nil)
	for _, locale := range []string{"zh-Hans", "en"} {
		v := renderGeminiChecked(t, h, HomeUI, wire.PlacementNavPage, locale, pageState{Page: pageAccount, Account: gAcct.AccountID})
		if !strings.Contains(text(v), `"value":"Carbon"`) {
			t.Fatalf("%s: saved model missing from choices: %s", locale, text(v))
		}
	}

	// 5. Clearing via __auto__ resets default_model to "".
	clearRes := actWithLocale(t, h, HomeUI, "zh-Hans", pageState{Page: pageAccount, Account: gAcct.AccountID}, actDefaultModel, map[string]string{fieldDefaultModel: modelChoiceAuto})
	if !strings.Contains(clearRes.Toast, "沿用页面当前模型") {
		t.Fatalf("clear toast = %q", clearRes.Toast)
	}
	gotAcct, _ := space.Account(ctx, gAcct.AccountID)
	if gotAcct.DefaultModel != "" {
		t.Fatalf("expected empty DefaultModel after clear, got %q", gotAcct.DefaultModel)
	}

	// 6. Non-model provider refuses setting default_model.
	bad := "Carbon"
	if _, err := space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: grok.AccountID, DefaultModel: &bad}); protocol.ReasonOf(err) != provider.CodeModelUnavailable {
		t.Fatalf("expected MODEL_UNAVAILABLE for grok_bot default_model, got %v", err)
	}

	// 7. Overlong DOM model names (>2000 runes) and sentinel "__auto__" are sanitized/clipped so DecodeCheckedViewJSON never fails.
	fg.mu.Lock()
	fg.catalog = provider.ModelCatalog{
		Current: strings.Repeat("LongModel", 400),
		Models: []provider.ModelOption{
			{Name: modelChoiceAuto},
			{Name: "  " + strings.Repeat("X", 2500) + "\n\t"},
			{Name: "Carbon", Current: true},
		},
	}
	fg.mu.Unlock()
	actWithLocale(t, h, HomeUI, "zh-Hans", pageState{Page: pageAccount, Account: gAcct.AccountID}, actRefreshModels, nil)
	for _, locale := range []string{"zh-Hans", "en"} {
		v := renderGeminiChecked(t, h, HomeUI, wire.PlacementNavPage, locale, pageState{Page: pageAccount, Account: gAcct.AccountID})
		autoCount := 0
		for _, s := range v.Sections {
			for _, it := range s.Items {
				if it.Type == "field" && it.Name == fieldDefaultModel {
					for _, ch := range it.Choices {
						if ch.Value == modelChoiceAuto {
							autoCount++
						}
					}
				}
			}
		}
		if autoCount != 1 {
			t.Fatalf("%s: expected exactly one __auto__ choice, got %d: %s", locale, autoCount, text(v))
		}
	}

	// 8. Refresh failure with MODEL_UNAVAILABLE returns a non-circular toast about missing picker.
	fg.mu.Lock()
	fg.listErr = &provider.Error{Code: provider.CodeModelUnavailable}
	fg.mu.Unlock()
	failRes := actWithLocale(t, h, HomeUI, "zh-Hans", pageState{Page: pageAccount, Account: gAcct.AccountID}, actRefreshModels, nil)
	if !strings.Contains(failRes.Toast, "没找到模型选择器") {
		t.Fatalf("unexpected refresh failure toast: %q", failRes.Toast)
	}
}

func TestGeminiModelToolsListStartSendAndRefusal(t *testing.T) {
	fg := &fakeModelGemini{
		catalog: provider.ModelCatalog{
			Current: "Hydrogen",
			Models: []provider.ModelOption{
				{ID: "hydrogen", Name: "Hydrogen", Current: true},
				{ID: "carbon", Name: "Carbon"},
				{ID: "pro", Name: "Pro"},
				{ID: "disabled_one", Name: "Locked", Disabled: true},
			},
		},
	}
	club := core.New(core.Options{Registry: provider.NewRegistry(fg, named{grokBot}, echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true,"demo_echo":true}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)

	gAcct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: providerGemini, Credential: "fixture-gemini-cred"})
	if err != nil {
		t.Fatal(err)
	}
	grok, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: grokBot, Credential: grokCredential})
	if err != nil {
		t.Fatal(err)
	}
	demo, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: demoCredential})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, club, gAcct.AccountID, core.ControlConfirm)
	setControl(t, club, grok.AccountID, core.ControlConfirm)
	setControl(t, club, demo.AccountID, core.ControlConfirm)
	def := "Carbon"
	if _, err := space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: gAcct.AccountID, DefaultModel: &def}); err != nil {
		t.Fatal(err)
	}

	invoke := func(method, name string, args any, out any) error {
		raw, _ := json.Marshal(args)
		// #67's origin-aware confirmation floor treats a call without a hub-verified device as unattended and refuses
		// writes at every level; these model-selection cases exercise an attended owner call (the same attendedOrigin
		// harness signal the shared shell/repos/quota tests use).
		if method == "connector.actions.do" {
			return h.Call(method, wire.ConnectorDoParams{Contribution: Connector, Name: name, Args: raw, RequestID: "req-" + name + string(raw), OriginDeviceID: attendedOrigin}, out)
		}
		return h.Call(method, wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw, OriginDeviceID: attendedOrigin}, out)
	}

	// 1. club_agents_list exposes default_model, current_model, and selectable available_models (without disabled "Locked").
	var listed wire.ConnectorCallResult
	if err := invoke("connector.tools.call", toolList, map[string]any{}, &listed); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Accounts []listedAccount `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(listed.Text[:strings.LastIndex(listed.Text, "}")+1]), &list); err != nil {
		t.Fatalf("parse list: %v\n%s", err, listed.Text)
	}
	var gListed *listedAccount
	for i := range list.Accounts {
		if list.Accounts[i].Provider == providerGemini {
			gListed = &list.Accounts[i]
		}
	}
	if gListed == nil || gListed.DefaultModel != "Carbon" || gListed.CurrentModel != "Hydrogen" ||
		strings.Join(gListed.AvailableModels, ",") != "Hydrogen,Carbon,Pro" {
		t.Fatalf("unexpected listed Gemini account: %+v", gListed)
	}

	// 2. club_agent_start without explicit model inherits account default "Carbon", shows it in confirm card, and sends it.
	var desc wire.ConnectorDescribeResult
	if err := invoke("connector.actions.describe", toolStart, map[string]any{"account_id": gAcct.AccountID, "text": "check kernel", "title": "Kernel"}, &desc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(desc.Action.Name, "work@example.com") || !strings.Contains(desc.Action.Name, "模型：Carbon") {
		t.Fatalf("describe missing email or model: %+v", desc)
	}
	var res wire.ConnectorCallResult
	if err := invoke("connector.actions.do", toolStart, map[string]any{"account_id": gAcct.AccountID, "text": "check kernel", "title": "Kernel"}, &res); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, `"model":"Carbon"`) {
		t.Fatalf("start result missing model: %s", res.Text)
	}
	// Subsequent sidebar sync without Ref["model"] must preserve session.Model == "Carbon".
	if err := space.SyncAccount(ctx, gAcct.AccountID); err != nil {
		t.Fatal(err)
	}
	sessKey := core.SessionKey(providerGemini, gAcct.AccountID, "task_model_carbon")
	if sess, ok, _ := space.Store().Session(ctx, sessKey); !ok || sess.Ref["model"] != "Carbon" {
		t.Fatalf("expected keptModels to preserve Carbon across sync, got %+v (ok=%v)", sess, ok)
	}

	// 3. Explicit model overrides account default on club_agent_start.
	if err := invoke("connector.actions.describe", toolStart, map[string]any{"account_id": gAcct.AccountID, "text": "override", "title": "Pro Task", "model": "Pro"}, &desc); err != nil || !strings.Contains(desc.Action.Name, "模型：Pro") {
		t.Fatalf("describe explicit override: %+v %v", desc, err)
	}
	if err := invoke("connector.actions.do", toolStart, map[string]any{"account_id": gAcct.AccountID, "text": "override", "title": "Pro Task", "model": "Pro"}, &res); err != nil {
		t.Fatal(err)
	}
	fg.mu.Lock()
	gotStarts := append([]provider.StartOptions(nil), fg.startedCalls...)
	fg.mu.Unlock()
	if len(gotStarts) != 2 || gotStarts[0].Model != "Carbon" || gotStarts[1].Model != "Pro" {
		t.Fatalf("startedCalls = %+v", gotStarts)
	}

	// 4. MODEL_UNAVAILABLE on club_agent_start returns clear Chinese refusal without silent fallback.
	fg.mu.Lock()
	fg.startErr = &provider.Error{Code: provider.CodeModelUnavailable}
	fg.mu.Unlock()
	bad := map[string]any{"account_id": gAcct.AccountID, "text": "bad", "model": "Missing"}
	if err := invoke("connector.actions.describe", toolStart, bad, &desc); err != nil {
		t.Fatal(err)
	}
	if err := invoke("connector.actions.do", toolStart, bad, &res); err == nil || !strings.Contains(err.Error(), "没能切换到指定的模型") || !strings.Contains(err.Error(), "静默改用别的模型") {
		t.Fatalf("expected clear MODEL_UNAVAILABLE refusal, got %v", err)
	}
	fg.mu.Lock()
	fg.startErr = nil
	fg.mu.Unlock()

	// 5. club_agent_send honors explicit model and reports MODEL_UNAVAILABLE cleanly without marking account error.
	if err := invoke("connector.actions.describe", toolSend, map[string]any{"session_key": sessKey, "text": "follow up", "model": "Carbon"}, &desc); err != nil || !strings.Contains(desc.Action.Name, "模型：Carbon") {
		t.Fatalf("send describe: %+v %v", desc, err)
	}
	if err := invoke("connector.actions.do", toolSend, map[string]any{"session_key": sessKey, "text": "follow up", "model": "Carbon"}, &res); err != nil || !strings.Contains(res.Text, "已发出") {
		t.Fatalf("send with model: %+v %v", res, err)
	}
	fg.mu.Lock()
	fg.sendErr = &provider.Error{Code: provider.CodeModelUnavailable}
	fg.mu.Unlock()
	if err := invoke("connector.actions.describe", toolSend, map[string]any{"session_key": sessKey, "text": "bad model send", "model": "Missing"}, &desc); err != nil {
		t.Fatal(err)
	}
	if err := invoke("connector.actions.do", toolSend, map[string]any{"session_key": sessKey, "text": "bad model send", "model": "Missing"}, &res); err != nil || !strings.Contains(res.Text, "没有发出去") || !strings.Contains(res.Text, "没能切换到指定的模型") {
		t.Fatalf("send model unavailable: %+v %v", res, err)
	}
	if acctAfter, _ := space.Account(ctx, gAcct.AccountID); acctAfter.Status != protocol.AccountActive {
		t.Fatalf("MODEL_UNAVAILABLE on send must not mark account broken: %+v", acctAfter)
	}

	// 6. Passing model to a non-model provider refuses on both describe and do.
	grokMain := core.SessionKey(grokBot, grok.AccountID, "main")
	if err := invoke("connector.actions.describe", toolSend, map[string]any{"session_key": grokMain, "text": "hi", "model": "Carbon"}, &desc); err == nil || !strings.Contains(err.Error(), "不支持指定模型") {
		t.Fatalf("expected grok send model refusal on describe, got %+v %v", desc, err)
	}
	if err := invoke("connector.actions.do", toolSend, map[string]any{"session_key": grokMain, "text": "hi", "model": "Carbon"}, &res); err == nil || !strings.Contains(err.Error(), "不支持指定模型") {
		t.Fatalf("expected grok send model refusal on do, got %+v %v", res, err)
	}
	// 7. Passing model to a CanStart && !SupportsModels provider (echo) refuses on both describe and do.
	if err := invoke("connector.actions.describe", toolStart, map[string]any{"account_id": demo.AccountID, "text": "hi", "model": "Carbon"}, &desc); err == nil || !strings.Contains(err.Error(), "不支持指定模型") {
		t.Fatalf("expected echo start model refusal on describe, got %+v %v", desc, err)
	}
	if err := invoke("connector.actions.do", toolStart, map[string]any{"account_id": demo.AccountID, "text": "hi", "model": "Carbon"}, &res); err == nil || !strings.Contains(err.Error(), "不支持指定模型") {
		t.Fatalf("expected echo start model refusal on do, got %+v %v", res, err)
	}
}
