package browser

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

// chatgptOnSim is a login's ChatGPT chat entry whose send and start scripts run on the simulated page (sim.mjs) in
// scenario, its model list read before and still naming the old "6 Pro". last is what the page shows after a script.
func chatgptOnSim(t *testing.T, scenario string) (chat *Adapter, cred string, last *simResult) {
	t.Helper()
	last = &simResult{}
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if !strings.Contains(req.Script, "const ARGS0 = ") {
			return hubOutput(t, map[string]any{"models": []map[string]any{{"id": "gpt-6-3-astra", "name": "6.3 Astra"},
				{"id": "gpt-6-pro", "name": "6 Pro"}, {"id": "gpt-6-pro", "name": "GPT-6 Pro"}}}), nil
		}
		*last = runChatGPTSim(t, scenario, req.Script)
		return hubOutput(t, last.Out), nil
	}}
	chat = NewChatGPTGroup(fd)[2]
	cred = EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	if _, err := chat.ListModels(context.Background(), cred); err != nil {
		t.Fatal(err)
	}
	return chat, cred, last
}

const chatgptSimConv = "11111111-2222-3333-4444-555555555555"

// Pro is the 6th stop of 6.3 Astra's effort slider now: asked by its name or by an old one, a start (from a home page in
// Codex mode or not) and a follow-up select it, read it back and say what it went to.
func TestChatGPTProIsTheSlidersLastStop(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"slider", "slider-codex", "slider-othermodel", "slider-codex-othermodel"} {
		for _, model := range []string{"6 Pro", "GPT-6 Pro", "gpt-6-pro", "6.3 Astra Pro"} {
			chat, cred, last := chatgptOnSim(t, scenario)
			_, res, err := chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: model})
			if err != nil || res.Status != provider.Sent || res.Model != "6.3 Astra Pro" || last.SentOn != "6.3 Astra Pro" || last.Sent != "回复 OK" {
				t.Errorf("%s, start on %s: %+v, %#v\n%+v", scenario, model, res, err, *last)
			}
			if last.Picker != "6.3 Astra 中" {
				t.Errorf("%s, start on %s: the picker is left at %q", scenario, model, last.Picker)
			}
			if last.Codex {
				t.Errorf("%s, start on %s: sent in Codex mode", scenario, model)
			}
		}
	}
	for _, scenario := range []string{"slider", "slider-othermodel"} {
		chat, cred, last := chatgptOnSim(t, scenario)
		res, err := chat.Send(ctx, cred, provider.SessionRef{ExternalID: chatgptSimConv}, provider.Outgoing{Text: "继续", Model: "6 Pro"}, provider.SendContext{})
		if err != nil || res.Status != provider.Sent || res.Model != "6.3 Astra Pro" || last.SentOn != "6.3 Astra Pro" || last.Sent != "继续" {
			t.Errorf("%s, follow-up: %+v, %#v\n%+v", scenario, res, err, *last)
		}
	}
}

// A Pro that cannot be selected and read back is refused before anything is typed, and the code says why.
func TestChatGPTProRefusalsSayWhy(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ scenario, code string }{
		{"slider-codexstuck", "CODEX_MODE_ACTIVE"},
		{"slider-nopro", "PRO_NOT_OFFERED"},
	} {
		chat, cred, last := chatgptOnSim(t, tc.scenario)
		_, _, err := chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6 Pro"})
		if provider.CodeOf(err) != tc.code || last.Sent != "" || slices.Contains(last.Log, "fill") || last.Composer != "" {
			t.Errorf("%s, start: %#v\n%+v", tc.scenario, err, *last)
		}
	}
	// A start without a model is refused for the same reason, not for a missing switch.
	chat, cred, last := chatgptOnSim(t, "slider-codexstuck")
	if _, _, err := chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{}); provider.CodeOf(err) != "CODEX_MODE_ACTIVE" || last.Sent != "" {
		t.Errorf("start without a model: %#v\n%+v", err, *last)
	}
	chat, cred, last = chatgptOnSim(t, "slider-nopro")
	_, err := chat.Send(ctx, cred, provider.SessionRef{ExternalID: chatgptSimConv}, provider.Outgoing{Text: "继续", Model: "GPT-6 Pro"}, provider.SendContext{})
	if provider.CodeOf(err) != "PRO_NOT_OFFERED" || last.Sent != "" || slices.Contains(last.Log, "fill") {
		t.Errorf("follow-up without Pro: %#v\n%+v", err, *last)
	}
}

// The other way round: 6.3 Astra asked for while the owner's picker stands at Pro is refused, never sent with Pro; and
// the list offers Pro by today's name, once.
func TestChatGPTProIsNeverSentUnasked(t *testing.T) {
	ctx := context.Background()
	chat, cred, last := chatgptOnSim(t, "slider-atpro")
	_, _, err := chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6.3 Astra"})
	if provider.CodeOf(err) != provider.CodeModelUnavailable || provider.CauseOf(err) != "picker shows 6.3 Astra Pro" || last.Sent != "" {
		t.Errorf("6.3 Astra with the picker at Pro: %#v\n%+v", err, *last)
	}
	cat, err := chat.ListModels(ctx, cred)
	if err != nil || len(cat.Models) != 2 || cat.Models[0].Name != "6.3 Astra" || cat.Models[1].Name != "6.3 Astra Pro" {
		t.Errorf("offered models: %+v, %v", cat.Models, err)
	}
}

// Names of Pro: today's, and those from before it became a stop of 6.3 Astra's slider; no other version's.
func TestChatGPTProNames(t *testing.T) {
	for _, tc := range []struct {
		work     bool
		model    string
		pro, old bool
	}{
		{false, "6 Pro", true, true}, {false, "GPT-6 Pro", true, true}, {false, "gpt-6-pro", true, true},
		{false, "6.3 Astra Pro", true, false}, {false, "GPT-6.3 Astra Pro", true, false},
		{false, "6.3 Astra", false, false}, {false, "7 Pro", false, false}, {false, "5.5 Pro", false, false}, {false, "", false, false},
		{true, "6 Pro", false, false},
	} {
		if pro, old := chatgptProOf(tc.work, tc.model); pro != tc.pro || old != tc.old {
			t.Errorf("%v %q = %v, %v", tc.work, tc.model, pro, old)
		}
	}
}

// The dialog the first Pro send opens is the owner's to answer: never clicked, the message not reported as sent, and
// no draft left that a later click or retry could send a second time.
func TestChatGPTProDialogIsLeftToTheOwner(t *testing.T) {
	ctx := context.Background()
	check := func(what string, err error, last *simResult) {
		t.Helper()
		var pe *provider.Error
		if !errors.As(err, &pe) || pe.Code != "PAGE_CONFIRM_REQUIRED" || pe.Retryable {
			t.Errorf("%s: %#v\n%+v", what, err, *last)
		}
		if last.Sent != "" || slices.Contains(last.Log, "click 知道了") || last.Composer != "" {
			t.Errorf("%s: %+v", what, *last)
		}
	}
	chat, cred, last := chatgptOnSim(t, "slider-dialog")
	_, _, err := chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6 Pro"})
	check("start", err, last)
	_, err = chat.Send(ctx, cred, provider.SessionRef{ExternalID: chatgptSimConv}, provider.Outgoing{Text: "继续", Model: "6 Pro"}, provider.SendContext{})
	check("follow-up", err, last)

	// The composer emptied as well: whether the page kept the text to send is not known, so it is not called unsent.
	chat, cred, last = chatgptOnSim(t, "slider-dialogempty")
	res, err := chat.Send(ctx, cred, provider.SessionRef{ExternalID: chatgptSimConv}, provider.Outgoing{Text: "继续", Model: "6 Pro"}, provider.SendContext{})
	if err != nil || res.Status != provider.Unconfirmed || res.Error != "PAGE_CONFIRM_REQUIRED" || slices.Contains(last.Log, "click 知道了") {
		t.Errorf("emptied composer: %+v, %#v\n%+v", res, err, *last)
	}
	_, _, err = chat.CreateSessionWithOptions(ctx, cred, "回复 OK", provider.StartOptions{Model: "6 Pro"})
	if provider.CodeOf(err) != provider.CodeStartUnconfirmed {
		t.Errorf("emptied composer, start: %#v", err)
	}
}
