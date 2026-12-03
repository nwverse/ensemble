package browser

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

// A legacy (unscoped) Gemini credential is pinned once to the Google account it was paired as; scoped, already
// pinned and non-Gemini credentials, and account ids that do not name a Google account, are left alone.
func TestGeminiPinCredentialIsIdempotentAndScoped(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	legacy := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	pinned, changed := a.PinCredential(legacy, "gemini:A@X.com")
	if !changed || !strings.Contains(pinned, `"pinned_email":"a@x.com"`) {
		t.Fatalf("PinCredential(legacy) = %q, %v", pinned, changed)
	}
	if again, changed := a.PinCredential(pinned, "gemini:a@x.com"); changed || again != pinned {
		t.Fatalf("PinCredential(pinned) = %q, %v", again, changed)
	}
	if again, changed := a.PinCredential(pinned, "gemini:b@x.com"); changed || again != pinned {
		t.Fatalf("PinCredential(pinned, other) = %q, %v", again, changed)
	}
	// A plain machine id (the oldest credential form) is pinned too.
	if got, changed := a.PinCredential("mac-1", "gemini:a@x.com"); !changed || !strings.Contains(got, `"pinned_email":"a@x.com"`) || !strings.Contains(got, `"machine_id":"mac-1"`) {
		t.Fatalf("PinCredential(plain) = %q, %v", got, changed)
	}
	scoped := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "a@x.com"})
	if got, changed := a.PinCredential(scoped, "gemini:a@x.com"); changed || got != scoped {
		t.Fatalf("PinCredential(scoped) = %q, %v", got, changed)
	}
	byIndex := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AuthUser: intPtr(1)})
	if got, changed := a.PinCredential(byIndex, "gemini:a@x.com"); changed || got != byIndex {
		t.Fatalf("PinCredential(auth_user) = %q, %v", got, changed)
	}
	for _, ext := range []string{"", "a@x.com", "dots:a@x.com", "gemini:", "gemini:nobody"} {
		if got, changed := a.PinCredential(legacy, ext); changed || got != legacy {
			t.Fatalf("PinCredential(legacy, %q) = %q, %v", ext, got, changed)
		}
	}
	if got, changed := New(SiteDots, &fakeDriver{}).PinCredential(legacy, "gemini:a@x.com"); changed || got != legacy {
		t.Fatalf("non-Gemini PinCredential = %q, %v", got, changed)
	}
	c, err := ParseCredential(pinned)
	if err != nil || c.PinnedEmail != "a@x.com" || c.MachineID != "mac-1" || c.AccountEmail != "" || c.AuthUser != nil {
		t.Fatalf("ParseCredential(pinned) = %+v, %v", c, err)
	}
	if back, err := ParseCredential(EncodeCredential(Credential{MachineID: "m", PinnedEmail: " B@X.com "})); err != nil || back.PinnedEmail != "b@x.com" {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
}

// geminiListScript is the script ListSessions runs for cred.
func geminiListScript(t *testing.T, cred string) string {
	t.Helper()
	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"error": "auth"}), nil
	}}
	_, _ = New(SiteGeminiTasks, fd).ListSessions(context.Background(), cred)
	if len(fd.gotReqs) != 1 {
		t.Fatalf("ListSessions ran %d scripts", len(fd.gotReqs))
	}
	return fd.gotReqs[0].Script
}

// A legacy tab that drifted to another signed-in account's /u/1 is never read as that account: the pinned list
// moves back to the default account and reads it only when it is the paired one, else it fails closed.
func TestGeminiLegacyCredentialPinnedToPairedEmail(t *testing.T) {
	script := geminiListScript(t, EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"}))
	aTasks := []any{[]any{"c_aaaa1111", "A's task", nil, nil, nil, []any{1795681000, 0}}}
	bTasks := []any{[]any{"c_bbbb2222", "B's task", nil, nil, nil, []any{1795681000, 0}}}
	noB := func(r multiGeminiRun) {
		t.Helper()
		for _, u := range r.FetchURLs {
			if strings.Contains(u, "/u/1/_/BardChatUi") {
				t.Fatalf("read /u/1's RPC: %v", r.FetchURLs)
			}
		}
		for _, k := range []string{"chats", "tasks"} {
			list, _ := r.Value[k].([]any)
			for _, x := range list {
				if m, _ := x.(map[string]any); m["id"] == "bbbb2222" {
					t.Fatalf("listed b@x's task: %+v", r.Value)
				}
			}
		}
	}

	// a@x is the default account: the tab is moved back from /u/1 and a@x's own list is read.
	r := runMultiGeminiScript(t, script, multiGeminiEnv{
		Href:     "https://gemini.google.com/u/1/app",
		Accounts: map[int]multiGeminiAccount{0: {Email: "a@x.com", Tasks: aTasks}, 1: {Email: "b@x.com", Tasks: bTasks}},
		BounceTo: 0,
	})
	noB(r)
	if r.Value["error"] != nil || !strings.Contains(strings.Join(r.Calls, "\n"), "goto https://gemini.google.com/app") {
		t.Fatalf("pinned default account = %+v", r)
	}
	tasks, _ := r.Value["tasks"].([]any)
	if len(tasks) == 0 || tasks[0].(map[string]any)["id"] != "aaaa1111" {
		t.Fatalf("pinned default account tasks = %+v", r.Value)
	}

	// b@x is the default account now: nothing is read, the read fails closed.
	r = runMultiGeminiScript(t, script, multiGeminiEnv{
		Href:     "https://gemini.google.com/u/1/app",
		Accounts: map[int]multiGeminiAccount{0: {Email: "b@x.com", Tasks: bTasks}, 1: {Email: "a@x.com", Tasks: aTasks}},
		BounceTo: 0,
	})
	noB(r)
	if r.Value["error"] != "account mismatch" || len(r.FetchURLs) != 0 {
		t.Fatalf("pinned, other default account = %+v", r)
	}
}

// The legacy stay pattern keeps a tab on the default account's pages and moves it back from another account's
// /u/<n> (n > 0).
func TestGeminiLegacyStayRegexRejectsOtherAccountIndex(t *testing.T) {
	script := openJS(geminiOrigin+"/app", geminiStay) + "\nreturn { ok: true };"
	accounts := map[int]multiGeminiAccount{0: {Email: "a@x.com"}, 1: {Email: "b@x.com"}, 12: {Email: "c@x.com"}}
	for href, moves := range map[string]bool{
		"https://gemini.google.com/u/1/app/conv":  true,
		"https://gemini.google.com/u/12/app/conv": true,
		"https://gemini.google.com/u/1":           true,
		"https://gemini.google.com/u/1?hl=en":     true,
		"https://gemini.google.com/u/3#x":         true,
		"https://gemini.google.com/u/0":           false,
		"https://gemini.google.com/u/0?hl=en":     false,
		"https://gemini.google.com/app/conv":      false,
		"https://gemini.google.com/u/0/app/conv":  false,
		"https://gemini.google.com/usage":         false,
	} {
		r := runMultiGeminiScript(t, script, multiGeminiEnv{Href: href, Accounts: accounts, BounceTo: 0})
		moved := strings.Contains(strings.Join(r.Calls, "\n"), "goto https://gemini.google.com/app")
		if moved != moves || r.Value["ok"] != true {
			t.Errorf("%s: moved=%v want %v (%+v)", href, moved, moves, r)
		}
	}
}

// Pinning changes nothing a legacy credential already had: its slot, its storage keys, its URLs and its main row.
func TestGeminiPinnedCredentialKeepsLegacySlotKeysAndURLs(t *testing.T) {
	legacy := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	pinned := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"})
	for _, cred := range []string{legacy, pinned} {
		var scripts []string
		fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
			scripts = append(scripts, req.Script)
			return hubOutput(t, map[string]any{"main": "c0ffee", "chats": []any{}, "tasks": []map[string]any{
				{"id": "8857", "title": "t", "at": 1795681477385, "status": "ready"}}}), nil
		}}
		a := New(SiteGeminiTasks, fd)
		c, _ := ParseCredential(cred)
		if slot := a.slotFor(c); slot != "pac-gemini" || slot != SiteGeminiTasks.Slot {
			t.Fatalf("slotFor(%s) = %q", cred, slot)
		}
		target := a.geminiTarget(cred)
		if target.hasExplicitAccount() || target.mainKey != geminiMainKey || target.startedKey != geminiStartedKey ||
			target.computerKey != geminiComputerKey || target.effectivePrefix(nil) != "" {
			t.Fatalf("target(%s) = %+v", cred, target)
		}
		ss, err := a.ListSessions(context.Background(), cred)
		if err != nil || len(ss) != 2 {
			t.Fatalf("ListSessions(%s) = %+v, %v", cred, ss, err)
		}
		if m := ss[0]; m.ExternalID != "main" || m.Title != geminiMainTitle || m.Ref["url"] != "https://gemini.google.com/app/c0ffee" {
			t.Fatalf("main(%s) = %+v", cred, m)
		}
		if ss[1].Ref["url"] != "https://gemini.google.com/app/8857" {
			t.Fatalf("task(%s) = %+v", cred, ss[1])
		}
		if hasPin := strings.Contains(scripts[0], `"targetEmail":"a@x.com"`); hasPin != (cred == pinned) || strings.Contains(scripts[0], "__ensureGeminiAccount(page") {
			t.Fatalf("list script(%s): pinned=%v", cred, hasPin)
		}
	}
	// Unpinned, a legacy read still takes whichever account the default page shows (unchanged behaviour).
	r := runMultiGeminiScript(t, geminiListScript(t, legacy), multiGeminiEnv{
		Href: "https://gemini.google.com/app", Accounts: map[int]multiGeminiAccount{0: {Email: "b@x.com"}}, BounceTo: 0,
	})
	if r.Value["error"] != nil {
		t.Fatalf("unpinned legacy read = %+v", r)
	}
}

// A pinned legacy credential fails closed like a scoped one when only another Google account is signed in: send,
// start, pending-action read and resolve, the remote computer, the model list and the connector settings (read and
// open) never type, send or read that account.
func TestGeminiAntiCrossAccountGuardBlocksPinnedLegacy(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "work@company.com"})
	target := a.geminiTarget(cred)
	if target.hasExplicitAccount() || target.wantEmail() != "work@company.com" {
		t.Fatalf("target = %+v", target)
	}
	env := multiGeminiEnv{
		Accounts:   map[int]multiGeminiAccount{0: {Email: "personal@gmail.com", Name: "Personal"}},
		BounceTo:   0,
		ClickTakes: true,
		NewID:      "should_never_happen",
	}
	for name, script := range map[string]string{
		"send":     geminiSendScriptFor(target, "main", "secret work msg"),
		"send-id":  geminiSendScriptFor(target, "abcdef123456", "secret work msg"),
		"start":    geminiStartTaskScriptFor(target, "work task", "run uname", 1795681464152),
		"read":     geminiReadPendingActionScriptFor(target, "abcdef123456"),
		"resolve":  geminiResolvePendingActionScriptFor(target, "abcdef123456", "allow", "fp-1"),
		"computer": geminiComputerRunScriptFor(target, "ls -la"),
		"models":   geminiListModelsScriptFor(target),
		"mcp-read": a.mcpReadScript(cred, a.site.impl.(siteMCPReader)),
		"mcp-open": geminiOpenMCPSettingsScript(t, cred),
	} {
		r := runMultiGeminiScript(t, script, env)
		if r.Value["error"] != "account mismatch" {
			t.Errorf("%s = %+v", name, r)
		}
		for _, c := range r.Calls {
			if strings.HasPrefix(c, "type") || strings.HasPrefix(c, "sent") || strings.HasPrefix(c, "click") {
				t.Errorf("%s touched the page of the wrong account: %v", name, r.Calls)
			}
		}
	}
}

// Verify of a pinned legacy credential refuses a page signed in as another Google account.
func TestGeminiVerifyRejectsPinnedMismatch(t *testing.T) {
	email := "b@x.com"
	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"email": email, "name": "B", "tasks": 0}), nil
	}}
	a := New(SiteGeminiTasks, fd)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"})
	if _, err := a.Verify(context.Background(), cred); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Fatalf("Verify(pinned a, page b) err = %v, want AUTH_FAILED", err)
	}
	email = "A@x.com"
	if acct, err := a.Verify(context.Background(), cred); err != nil || acct.ExternalAccountID != "gemini:a@x.com" {
		t.Fatalf("Verify(pinned a, page a) = %+v, %v", acct, err)
	}
	// Unpinned, the page's account is taken as before.
	email = "b@x.com"
	if acct, err := a.Verify(context.Background(), EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})); err != nil || acct.ExternalAccountID != "gemini:b@x.com" {
		t.Fatalf("Verify(legacy) = %+v, %v", acct, err)
	}
	// The pinned script itself carries the guard.
	if !strings.Contains(fd.gotReqs[0].Script, `"targetEmail":"a@x.com"`) || !strings.Contains(fd.gotReqs[0].Script, `throw new Error("account mismatch")`) {
		t.Fatalf("pinned verify script lacks the account guard")
	}
}

// geminiOpenMCPSettingsScript is the script OpenMCPSettings runs for cred.
func geminiOpenMCPSettingsScript(t *testing.T, cred string) string {
	t.Helper()
	fd := &fakeDriver{name: "persona-hub", answer: mcpAnswer(map[string]any{"opened": true})}
	if err := New(SiteGeminiTasks, fd).OpenMCPSettings(context.Background(), cred); err != nil || len(fd.gotReqs) == 0 {
		t.Fatalf("OpenMCPSettings = %v (%d scripts)", err, len(fd.gotReqs))
	}
	return fd.gotReqs[len(fd.gotReqs)-1].Script
}

// The pinned legacy model list reads only the paired account, and only on the default account's /app: a tab left on
// another account's /u/1/app is moved back first.
func TestGeminiPinnedLegacyModelsStayOnPairedAccount(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	pinned := a.geminiTarget(EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"}))
	script := geminiListModelsScriptFor(pinned)
	if !strings.Contains(script, `"targetEmail":"a@x.com"`) {
		t.Fatalf("models script lacks the pinned e-mail")
	}
	// Without a temporary page the main tab itself is used: one left on /u/1/app goes back to /app first.
	for _, tc := range []struct {
		accounts map[int]multiGeminiAccount
		mismatch bool
	}{
		{map[int]multiGeminiAccount{0: {Email: "a@x.com"}, 1: {Email: "b@x.com"}}, false},
		{map[int]multiGeminiAccount{0: {Email: "b@x.com"}, 1: {Email: "a@x.com"}}, true},
	} {
		r := runMultiGeminiScript(t, "return await (async (task) => {\n"+script+"\n})(undefined);", multiGeminiEnv{
			Href: "https://gemini.google.com/u/1/app", Accounts: tc.accounts, BounceTo: 0,
		})
		if !strings.Contains(strings.Join(r.Calls, "\n"), "goto https://gemini.google.com/app") {
			t.Errorf("default %v: tab on /u/1/app not moved back: %+v", tc.accounts[0].Email, r)
		}
		if got := r.Value["error"] == "account mismatch"; got != tc.mismatch {
			t.Errorf("default %v: %+v", tc.accounts[0].Email, r.Value)
		}
	}
}

// The pinned legacy quota read fails closed when /usage shows another account or does not say whose it is.
func TestGeminiPinnedLegacyQuotaFailsClosed(t *testing.T) {
	quotaScript := func(cred string) string {
		var script string
		fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
			script = req.Script
			return hubOutput(t, map[string]any{"unavailable": true}), nil
		}}
		_, _ = New(SiteGeminiTasks, fd).ReadQuota(context.Background(), cred)
		return script
	}
	pinned := quotaScript(EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"}))
	for name, tc := range map[string]struct {
		acct     multiGeminiAccount
		mismatch bool
	}{
		"paired":   {multiGeminiAccount{Email: "a@x.com", UsageCur: 25, UsageWeekly: 12}, false},
		"other":    {multiGeminiAccount{Email: "b@x.com", UsageCur: 99, UsageWeekly: 99}, true},
		"no email": {multiGeminiAccount{Email: "b@x.com", UsageCur: 99, UsageWeekly: 99, NoUsageInfo: true}, true},
	} {
		r := runMultiGeminiScript(t, pinned, multiGeminiEnv{Accounts: map[int]multiGeminiAccount{0: tc.acct}, BounceTo: 0})
		if got := r.Value["error"] == "account mismatch"; got != tc.mismatch || (!tc.mismatch && r.Value["current"] == nil) {
			t.Errorf("%s: %+v", name, r.Value)
		}
	}
	// Unpinned, a legacy read still takes whichever account /usage shows (unchanged behaviour).
	legacy := quotaScript(EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"}))
	r := runMultiGeminiScript(t, legacy, multiGeminiEnv{Accounts: map[int]multiGeminiAccount{
		0: {Email: "b@x.com", UsageCur: 99, UsageWeekly: 99, NoUsageInfo: true}}, BounceTo: 0})
	if r.Value["error"] != nil || r.Value["current"] == nil {
		t.Fatalf("unpinned legacy quota = %+v", r.Value)
	}
}
