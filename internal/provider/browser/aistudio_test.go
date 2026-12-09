package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// aistudioSimResult is what testdata/aistudio/sim.mjs reports of a script run on its simulated aistudio.google.com.
type aistudioSimResult struct {
	Out      map[string]any `json:"out"`
	Log      []string       `json:"log"`
	Composer string         `json:"composer"`
	Model    string         `json:"model"`
	Path     string         `json:"path"`
	Chunks   []string       `json:"chunks"`
}

func runAIStudioSim(t *testing.T, scenario, script string) aistudioSimResult {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	sim, err := filepath.Abs(filepath.Join("testdata", "aistudio", "sim.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "script.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", sim, path, scenario).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	var r aistudioSimResult
	if err := json.Unmarshal(out[strings.LastIndex(strings.TrimSpace(string(out)), "\n")+1:], &r); err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	return r
}

// aistudioSimDriver runs every script on the simulated page of scenario, as browser.run would, and keeps the runs.
func aistudioSimDriver(t *testing.T, scenario string) (*fakeDriver, *[]aistudioSimResult) {
	runs := &[]aistudioSimResult{}
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		r := runAIStudioSim(t, scenario, req.Script)
		*runs = append(*runs, r)
		if th, ok := r.Out["thrown"]; ok {
			return RunResult{}, errors.New("script threw: " + th.(string))
		}
		return hubOutput(t, r.Out), nil
	}}, runs
}

func aistudioCred(email string, authUser int) string {
	return EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: email, AuthUser: &authUser})
}

func logHas(log []string, prefix string) bool {
	return slices.ContainsFunc(log, func(l string) bool { return strings.HasPrefix(l, prefix) })
}

// A start opens /prompts/new_chat on the account's own /u/<n>, picks the model asked for in the page's picker (checked
// on its card), types, runs, waits for the answer and names the prompt AI Studio saved, with the owner's turn read
// back from it; the composer is left empty.
func TestAIStudioStartPicksTheModelAndReadsTheTurnBack(t *testing.T) {
	r := runAIStudioSim(t, "ok", aistudioSendScript(aistudioTarget{authUser: 0, email: "ada@example.com"}, "", "Reply with exactly OK", "gemini-4-neon"))
	if r.Out["sent"] != true || r.Out["conv"] != "9newPromptIdABCDEFGHIJKLMNOP" || r.Out["id"] != "c0" || r.Out["model"] != "gemini-4-neon" {
		t.Fatalf("out = %v\nlog %v", r.Out, r.Log)
	}
	if !logHas(r.Log, "goto /u/0/prompts/new_chat") || !logHas(r.Log, "pick gemini-4-neon") || !logHas(r.Log, "CreatePrompt") {
		t.Errorf("log = %v", r.Log)
	}
	if r.Composer != "" || !slices.Equal(r.Chunks, []string{"user:Reply with exactly OK", "model:OK"}) || r.Out["answered"] != true {
		t.Errorf("composer %q chunks %v out %v", r.Composer, r.Chunks, r.Out)
	}
	if i, j := slices.IndexFunc(r.Log, func(l string) bool { return l == "pick gemini-4-neon" }), slices.IndexFunc(r.Log, func(l string) bool { return strings.HasPrefix(l, "fill composer") }); i < 0 || j < i {
		t.Errorf("the model was not picked before typing: %v", r.Log)
	}
}

// A send to an existing prompt continues it: its turn is the one after what the prompt held (c3 after three chunks,
// a thought among them), on the prompt's own model when none is asked for.
func TestAIStudioSendContinuesThePrompt(t *testing.T) {
	r := runAIStudioSim(t, "ok", aistudioSendScript(aistudioTarget{authUser: 0, email: "ada@example.com"}, "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI", "And the risks?", ""))
	if r.Out["sent"] != true || r.Out["id"] != "c3" || r.Out["conv"] != "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI" || r.Out["model"] != "gemini-4-hydrogen" {
		t.Fatalf("out = %v\nlog %v", r.Out, r.Log)
	}
	if logHas(r.Log, "open picker") || !logHas(r.Log, "UpdatePrompt") || r.Composer != "" {
		t.Errorf("log %v composer %q", r.Log, r.Composer)
	}
}

// Refused before anything is typed: Drive not allowed to AI Studio, another account at /u/<n>, a model the picker does
// not have, a prompt that is gone, and the owner's own draft in the composer (never overwritten).
func TestAIStudioSendRefusesBeforeTyping(t *testing.T) {
	ada := aistudioTarget{authUser: 0, email: "ada@example.com"}
	for _, tc := range []struct {
		name, scenario string
		target         aistudioTarget
		conv, model    string
		want           string
	}{
		{"drive", "drive", ada, "", "", "drive"},
		{"account", "ok", aistudioTarget{authUser: 1, email: "ada@example.com"}, "", "", "account mismatch"},
		{"model", "ok", ada, "", "gemini-9-ultra", "model unavailable"},
		{"gone", "ok", ada, "Zzzzzzzzzzzzzzzzzzzzzzzzzzzz", "", "no prompt"},
		{"draft", "draft", ada, "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI", "", "draft"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runAIStudioSim(t, tc.scenario, aistudioSendScript(tc.target, tc.conv, "hello", tc.model))
			if r.Out["error"] != tc.want {
				t.Fatalf("out = %v\nlog %v", r.Out, r.Log)
			}
			if logHas(r.Log, "fill composer") || logHas(r.Log, "run") {
				t.Errorf("typed or ran: %v", r.Log)
			}
			if tc.name == "draft" && r.Composer != "my own unfinished thought" {
				t.Errorf("the owner's draft was touched: %q", r.Composer)
			}
		})
	}
}

// The page does not always save a chat on its own after the answer (observed live): the send then saves it through
// the page's own "View more actions" menu ("Save prompt"), never its other items, and reads the turn back.
func TestAIStudioSaveFallsBackToThePagesMenu(t *testing.T) {
	ada := aistudioTarget{authUser: 0, email: "ada@example.com"}
	for _, conv := range []string{"", "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI"} {
		r := runAIStudioSim(t, "manualsave", aistudioSendScript(ada, conv, "hello", ""))
		if r.Out["sent"] != true || !logHas(r.Log, "menu save") || r.Composer != "" {
			t.Errorf("conv %q: out %v log %v composer %q", conv, r.Out, r.Log, r.Composer)
		}
	}
}

// A run whose turn AI Studio never saves is not reported sent, and the text typed is not left in the composer as a
// draft.
func TestAIStudioSendNotReadBackIsUnconfirmedAndLeavesNoDraft(t *testing.T) {
	for _, conv := range []string{"", "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI"} {
		r := runAIStudioSim(t, "nosave", aistudioSendScript(aistudioTarget{authUser: 0, email: "ada@example.com"}, conv, "hello", ""))
		if r.Out["sent"] == true || r.Out["error"] != nil {
			t.Fatalf("conv %q: out = %v", conv, r.Out)
		}
		if r.Composer != "" {
			t.Errorf("conv %q: left a draft: %q", conv, r.Composer)
		}
	}
	// The adapter says unconfirmed, never sent.
	fd, _ := aistudioSimDriver(t, "nosave")
	a := New(SiteAIStudio, fd)
	res, err := a.Send(context.Background(), aistudioCred("ada@example.com", 0), provider.SessionRef{ExternalID: "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI"}, provider.Outgoing{Text: "hello"}, provider.SendContext{})
	if err != nil || res.Status != provider.Unconfirmed {
		t.Fatalf("send = %+v, %v", res, err)
	}
}

// Verify, the list, a read and the models, on the simulated page through the Adapter: the account is told by its
// e-mail (found at another /u/<n> when the browser's accounts moved), prompts are listed newest first, a read keeps the
// owner's and the model's turns but never the thoughts, and the models are the chat models AI Studio offers.
func TestAIStudioReadsThroughThePagesRPCs(t *testing.T) {
	ctx := context.Background()
	fd, runs := aistudioSimDriver(t, "ok")
	a := New(SiteAIStudio, fd)
	cred := aistudioCred("ada@example.com", 0)

	acct, err := a.Verify(ctx, cred)
	if err != nil || acct.ExternalAccountID != "aistudio:ada@example.com" || acct.Alias != "Name0" {
		t.Fatalf("verify = %+v, %v (%v)", acct, err, *runs)
	}
	sessions, err := a.ListSessions(ctx, cred)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("list = %+v, %v", sessions, err)
	}
	if s := sessions[0]; s.ExternalID != "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI" || s.Title != "Release notes" || s.Kind != protocol.KindMain ||
		!s.CanSend || s.Ref["url"] != "https://aistudio.google.com/u/0/prompts/1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI" || s.LastActivityMs == 0 {
		t.Errorf("first = %+v", s)
	}
	if s := sessions[1]; s.Title != SiteAIStudio.Label || s.Kind != protocol.KindSide {
		t.Errorf("untitled = %+v", s)
	}
	page, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI"}, provider.ListOptions{Priority: true})
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("read = %+v, %v", page, err)
	}
	if m := page.Messages; m[0].ExternalID != "c0" || m[0].Role != protocol.RoleUser || m[0].Blocks[0].Text != "Summarize the release" ||
		m[1].ExternalID != "c2" || m[1].Role != protocol.RoleAssistant || m[1].Blocks[0].Text != "Here is the summary." || m[1].Position <= m[0].Position {
		t.Errorf("messages = %+v", m)
	}
	cat, err := a.ListModels(ctx, cred)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range cat.Models {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []string{"gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon"}) {
		t.Errorf("models = %v (video and embedding models left out)", ids)
	}
	for _, r := range *runs {
		if logHas(r.Log, "goto ") {
			t.Errorf("a read moved the tab off the AI Studio page it was on: %v", r.Log)
		}
	}

	// Another Google account signed in first: the paired one is now /u/2, found by its e-mail and remembered.
	cred2 := aistudioCred("cy@example.com", 0)
	acct, err = a.Verify(ctx, cred2)
	if err != nil || acct.ExternalAccountID != "aistudio:cy@example.com" {
		t.Fatalf("verify moved = %+v, %v", acct, err)
	}
	if got := a.aistudioTarget(cred2).authUser; got != 2 {
		t.Errorf("healed index = %d", got)
	}
	// An account no longer signed in at all is a mismatch, never another account's prompts.
	if _, err := a.Verify(ctx, aistudioCred("zed@example.com", 0)); codeOf(err) != protocol.ReasonAccountMismatch {
		t.Errorf("gone account = %v", err)
	}
}

// Drive not allowed to AI Studio is its own error (DRIVE_ACCESS_REQUIRED), never taken for being signed out, at pairing
// and at a sync alike.
func TestAIStudioDriveNotAllowedIsItsOwnError(t *testing.T) {
	ctx := context.Background()
	fd, _ := aistudioSimDriver(t, "drive")
	a := New(SiteAIStudio, fd)
	cred := aistudioCred("ada@example.com", 0)
	if _, err := a.Verify(ctx, cred); codeOf(err) != provider.CodeDriveAccess {
		t.Errorf("verify = %v", err)
	}
	if _, err := a.ListSessions(ctx, cred); codeOf(err) != provider.CodeDriveAccess {
		t.Errorf("list = %v", err)
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, cred, "hi", provider.StartOptions{}); codeOf(err) != provider.CodeDriveAccess {
		t.Errorf("start = %v", err)
	}
}

// A throttled list (429) answers the prompts last read rather than none, and cools the account's reads: a background
// read waits, a priority read still tries.
func TestAIStudioThrottledListKeepsTheLastList(t *testing.T) {
	ctx := context.Background()
	cred := aistudioCred("ada@example.com", 0)
	ok, _ := aistudioSimDriver(t, "ok")
	a := New(SiteAIStudio, ok)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	a.SetClock(func() time.Time { return now })
	first, err := a.ListSessions(ctx, cred)
	if err != nil || len(first) != 2 {
		t.Fatalf("first = %v, %v", first, err)
	}
	throttled, _ := aistudioSimDriver(t, "throttled")
	a.driver = throttled
	again, err := a.ListSessions(ctx, cred)
	if err != nil || len(again) != 2 || again[0].ExternalID != first[0].ExternalID {
		t.Fatalf("throttled = %v, %v", again, err)
	}
	ref := provider.SessionRef{ExternalID: first[0].ExternalID}
	if _, err := a.ListMessages(ctx, cred, ref, provider.ListOptions{}); !isReadLimitErr(err) {
		t.Errorf("background read while cooling = %v", err)
	}
	a.driver = ok
	if _, err := a.ListMessages(ctx, cred, ref, provider.ListOptions{Priority: true}); err != nil {
		t.Errorf("priority read while cooling = %v", err)
	}
	// The cooldown over, reads go again, paced by the account's budget.
	now = now.Add(time.Hour)
	for i := 0; i < chatgptReadBurst; i++ {
		if _, err := a.ListMessages(ctx, cred, ref, provider.ListOptions{}); err != nil {
			t.Fatalf("read %d = %v", i, err)
		}
	}
	if _, err := a.ListMessages(ctx, cred, ref, provider.ListOptions{}); !isReadLimitErr(err) {
		t.Errorf("read past the budget = %v", err)
	}
}

// A start through the Adapter: the session is the saved prompt (never "new_chat" or a made-up id) with the first
// message's turn, the model it ran on in its Ref, and it is listed at once.
func TestAIStudioCreateSession(t *testing.T) {
	ctx := context.Background()
	fd, _ := aistudioSimDriver(t, "ok")
	a := New(SiteAIStudio, fd)
	cred := aistudioCred("ada@example.com", 0)
	sess, res, err := a.CreateSessionWithOptions(ctx, cred, "Reply with exactly OK", provider.StartOptions{Model: "Gemini 4 Neon"})
	if err != nil {
		t.Fatal(err)
	}
	if sess.ExternalID != "9newPromptIdABCDEFGHIJKLMNOP" || sess.Ref["model"] != "gemini-4-neon" || !sess.CanSend ||
		sess.Ref["url"] != "https://aistudio.google.com/u/0/prompts/9newPromptIdABCDEFGHIJKLMNOP" {
		t.Errorf("session = %+v", sess)
	}
	if res.Status != provider.Sent || res.ExternalID != "c0" || len(res.Messages) != 1 || res.Messages[0].Role != protocol.RoleUser {
		t.Errorf("result = %+v", res)
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, cred, "hi", provider.StartOptions{Model: "gemini-9-ultra"}); codeOf(err) != provider.CodeModelUnavailable {
		t.Errorf("unknown model = %v", err)
	}
}

// A start that went out but whose prompt cannot be named is START_UNCONFIRMED, never a made-up session.
func TestAIStudioStartWithoutAPromptIsUnconfirmed(t *testing.T) {
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, `"ListModels"`) {
			return hubOutput(t, map[string]any{"models": []map[string]any{}}), nil
		}
		return hubOutput(t, map[string]any{"sent": false, "cause": "no prompt id"}), nil
	}}
	a := New(SiteAIStudio, fd)
	if _, _, err := a.CreateSessionWithOptions(context.Background(), aistudioCred("ada@example.com", 0), "hi", provider.StartOptions{}); codeOf(err) != provider.CodeStartUnconfirmed {
		t.Errorf("start = %v", err)
	}
	fd.answer = func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"sent": true, "conv": "new_chat", "id": "c0"}), nil
	}
	if _, _, err := a.CreateSessionWithOptions(context.Background(), aistudioCred("ada@example.com", 0), "hi", provider.StartOptions{}); codeOf(err) != provider.CodeStartUnconfirmed {
		t.Errorf("placeholder id = %v", err)
	}
}

func TestAIStudioModelPick(t *testing.T) {
	models := []provider.ModelOption{{ID: "gemini-4-hydrogen", Name: "Gemini 4 Hydrogen"}, {ID: "gemini-4-neon", Name: "Gemini 4 Neon"},
		{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash"}, {ID: "gemini-3.5-flash-lite", Name: "Gemini 3.5 Flash-Lite"}}
	for _, tc := range []struct {
		want, id string
		ok       bool
	}{
		{"gemini-4-neon", "gemini-4-neon", true},
		{"models/gemini-4-neon", "", false}, // resolveModel strips the prefix before
		{"Gemini 4 Neon", "gemini-4-neon", true},
		{"neon", "gemini-4-neon", true},
		{"Hydrogen", "gemini-4-hydrogen", true},
		{"gemini 3.8 flash", "gemini-3.8-flash", true},
		{"flash", "", false}, // two models: never a guess
		{"gemini-9", "", false},
		{"", "", false},
	} {
		id, ok := aistudioPick(tc.want, models)
		if id != tc.id || ok != tc.ok {
			t.Errorf("%q: %q %v, want %q %v", tc.want, id, ok, tc.id, tc.ok)
		}
	}
}

func TestAIStudioErrors(t *testing.T) {
	for msg, want := range map[string]string{
		"drive": provider.CodeDriveAccess, "auth": provider.CodeAuthFailed, "human check": provider.CodeHumanCheck,
		"account mismatch": protocol.ReasonAccountMismatch, "model unavailable": provider.CodeModelUnavailable,
		"no prompt": provider.CodeNotFound, "http 429": provider.CodeRateLimited, "busy": provider.CodeBrowserBusy,
		"http 500": provider.CodeUpstreamError,
	} {
		if got := codeOf(aistudioError(msg)); got != want {
			t.Errorf("%q: %s, want %s", msg, got, want)
		}
	}
	if aistudioError("") != nil {
		t.Error("no error is an error")
	}
	var pe *provider.Error
	if !errors.As(aistudioReadError("http 429"), &pe) || !pe.ReadLimit {
		t.Error("a read's 429 is not a read limit")
	}
	if got := codeOf(aistudioSendError(aistudioSendAnswer{Error: "draft"})); got != provider.CodeBrowserBusy {
		t.Errorf("draft = %s", got)
	}
}

// Each Google account keeps its own tab, apart from Gemini's, and slots stay within Persona's slot rules.
func TestAIStudioSlots(t *testing.T) {
	a := New(SiteAIStudio, nil)
	g := New(SiteGeminiTasks, nil)
	two := 2
	ada := Credential{MachineID: "m", AccountEmail: "ada@example.com"}
	bo := Credential{MachineID: "m", AccountEmail: "bo@example.com"}
	u2 := Credential{MachineID: "m", AuthUser: &two}
	prof := Credential{MachineID: "m", AccountEmail: "ada@example.com", ProfileID: "work"}
	seen := map[string]bool{}
	for _, c := range []Credential{ada, bo, u2, prof, {MachineID: "m"}} {
		s := a.slotFor(c)
		if !strings.HasPrefix(s, "pac-aistudio") || seen[s] || !personaBrowserSlotRe.MatchString(slotWithGen(s, 99)) {
			t.Errorf("%+v: slot %q", c, s)
		}
		seen[s] = true
		if s == g.slotFor(c) {
			t.Errorf("AI Studio shares Gemini's slot %q", s)
		}
	}
	if !personaBrowserSlotRe.MatchString(aistudioProbeSlot) {
		t.Errorf("probe slot %q", aistudioProbeSlot)
	}
}

func TestAIStudioSiteAndCapabilities(t *testing.T) {
	a := New(SiteAIStudio, nil)
	if a.Name() != "aistudio" || a.Connection() != protocol.ConnectionBrowser || provider.Describe(a).Label != "Google AI Studio" {
		t.Errorf("%s %s %+v", a.Name(), a.Connection(), provider.Describe(a))
	}
	if !a.SupportsStart() || !a.SupportsModels() || a.SupportsPendingActions() || a.ReportsUnread() || a.WantsStoredTexts() ||
		a.SupportsBoxState() || a.SupportsComputer() || a.MountsRepos() || a.SupportsMCPPair() || len(a.Siblings()) != 0 {
		t.Error("AI Studio offers what it cannot do, or not what it can")
	}
	if got := a.aistudioOpenURL(aistudioCred("ada@example.com", 1)); got != "https://aistudio.google.com/u/1/library" {
		t.Errorf("open url %q", got)
	}
}

// Discovery lists the browser's signed-in Google accounts from /u/0 up, each with its index, in its own task space.
func TestDiscoverAIStudioAccounts(t *testing.T) {
	fd, _ := aistudioSimDriver(t, "ok")
	found, err := DiscoverAIStudioAccounts(context.Background(), fd, "mac-1", "ego")
	if err != nil {
		t.Fatal(err)
	}
	want := []DiscoveredAccount{{Email: "ada@example.com", Name: "Name0", AuthUser: 0}, {Email: "bo@example.com", AuthUser: 1}, {Email: "cy@example.com", AuthUser: 2}}
	if !slices.Equal(found, want) {
		t.Errorf("found %+v", found)
	}
	if fd.gotReqs[0].Slot != aistudioProbeSlot {
		t.Errorf("slot %q", fd.gotReqs[0].Slot)
	}
}

// What the scripts send to the page never carries a key, a cookie or an account's data of its own: they read the
// page's at run time.
func TestAIStudioScriptsCarryNoSecrets(t *testing.T) {
	for _, s := range []string{aistudioPrelude, aistudioSendJS, aistudioDiscoverJS, aistudioFindJS} {
		if strings.Contains(s, "AIza") {
			t.Error("a script carries an API key")
		}
		if strings.Contains(s, "@gmail") || strings.Contains(s, "SAPISID=") {
			t.Error("a script carries an account or a cookie")
		}
	}
}

func TestAIStudioScriptsPassNodeCheck(t *testing.T) {
	ada := aistudioTarget{authUser: 0, email: "ada@example.com"}
	checkNodeSyntax(t, "aistudio start", "pac-aistudio", aistudioSendScript(ada, "", "回复 OK", "gemini-4-neon"))
	checkNodeSyntax(t, "aistudio send", "pac-aistudio", aistudioSendScript(ada, "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI", "回复 OK", ""))
	ctx := context.Background()
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, map[string]any{}), nil }}
	a := New(SiteAIStudio, fd)
	cred := aistudioCred("ada@example.com", 0)
	_, _ = a.Verify(ctx, cred)
	_, _ = a.ListSessions(ctx, cred)
	_, _ = a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI"}, provider.ListOptions{Priority: true})
	_, _ = a.ListModels(ctx, cred)
	_, _ = DiscoverAIStudioAccounts(ctx, fd, "mac-1", "ego")
	for i, r := range fd.gotReqs {
		checkNodeSyntax(t, "aistudio read "+string(rune('a'+i)), r.Slot, r.Script)
	}
}
