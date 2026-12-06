package browser

import (
	"context"
	"fmt"
	"strconv"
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

// A pinned legacy credential reads its own Google account wherever it sits among the browser's signed-in accounts,
// never another one: a tab left on another account is moved to the paired account's /u/<n>, found by e-mail.
func TestGeminiLegacyCredentialPinnedToPairedEmail(t *testing.T) {
	script := geminiListScript(t, EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"}))
	aTasks := []any{[]any{"c_aaaa1111", "A's task", nil, nil, nil, []any{1795681000, 0}}}
	bTasks := []any{[]any{"c_bbbb2222", "B's task", nil, nil, nil, []any{1795681000, 0}}}
	// readsOnly checks every RPC went to /u/<idx> and only a@x's tasks were listed.
	readsOnly := func(name string, r multiGeminiRun, idx string) {
		t.Helper()
		if r.Value["error"] != nil || len(r.FetchURLs) == 0 {
			t.Fatalf("%s: %+v", name, r)
		}
		for _, u := range r.FetchURLs {
			if !strings.HasPrefix(u, "/u/"+idx+"/_/BardChatUi") {
				t.Fatalf("%s: read another account's RPC: %v", name, r.FetchURLs)
			}
		}
		for _, k := range []string{"chats", "tasks"} {
			list, _ := r.Value[k].([]any)
			if len(list) == 0 {
				t.Fatalf("%s: no %s: %+v", name, k, r.Value)
			}
			for _, x := range list {
				if m, _ := x.(map[string]any); m["id"] != "aaaa1111" {
					t.Fatalf("%s: listed another account's task: %+v", name, r.Value)
				}
			}
		}
		if got := r.Value["authUser"]; got != float64(mustAtoi(t, idx)) {
			t.Fatalf("%s: authUser = %v, want %s", name, got, idx)
		}
	}

	// a@x is the default account: the tab is moved back from b@x's /u/1 and a@x's own list is read.
	r := runMultiGeminiScript(t, script, multiGeminiEnv{
		Href:     "https://gemini.google.com/u/1/app",
		Accounts: map[int]multiGeminiAccount{0: {Email: "a@x.com", Tasks: aTasks}, 1: {Email: "b@x.com", Tasks: bTasks}},
		BounceTo: 0,
	})
	readsOnly("a@x on /u/0", r, "0")
	if !strings.Contains(strings.Join(r.Calls, "\n"), "goto https://gemini.google.com/u/0/app") {
		t.Fatalf("tab on /u/1 not moved to /u/0: %v", r.Calls)
	}

	// b@x signed in first, so a@x is /u/1: the default page is not taken for a@x, a@x is read on /u/1.
	r = runMultiGeminiScript(t, script, multiGeminiEnv{
		Href:     "https://gemini.google.com/app",
		Accounts: map[int]multiGeminiAccount{0: {Email: "b@x.com", Tasks: bTasks}, 1: {Email: "a@x.com", Tasks: aTasks}},
		BounceTo: 0,
	})
	readsOnly("a@x on /u/1", r, "1")

	// Only b@x is signed in: nothing is read, the read fails closed.
	r = runMultiGeminiScript(t, script, multiGeminiEnv{
		Href:     "https://gemini.google.com/app",
		Accounts: map[int]multiGeminiAccount{0: {Email: "b@x.com", Tasks: bTasks}},
		BounceTo: 0,
	})
	if r.Value["error"] != "account mismatch" || len(r.FetchURLs) != 0 {
		t.Fatalf("pinned, only another account = %+v", r)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The account the bug was reported on: one browser profile with b@x (English page) on /u/0, nothing on /u/1 and
// the pinned a@x on /u/2 with a Chinese page, whose account button is not labelled "Google Account: …". The pinned
// account is found on /u/2 and read there, whether /u/1 bounces to /u/0 or to the sign-in page, and whether or
// not the page's WIZ data carries the e-mail; b@x's tab and list are never touched.
func TestGeminiPinnedLegacyFindsAccountAfterEmptySlotOnChinesePage(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"})
	aTasks := []any{[]any{"c_aaaa1111", "林的任务", nil, nil, nil, []any{1795681000, 0}}}
	bTasks := []any{[]any{"c_bbbb2222", "B's task", nil, nil, nil, []any{1795681000, 0}}}
	for _, label := range []string{
		"Google 账号：林某 \n(a@x.com)",
		"Google 账号： 林某（a@x.com）",
		"Google 帳戶：林某\na@x.com",
	} {
		for _, bounce := range []int{0, -1} {
			for _, noWiz := range []bool{false, true} {
				env := multiGeminiEnv{
					Href: "https://gemini.google.com/app",
					Accounts: map[int]multiGeminiAccount{
						0: {Email: "b@x.com", Name: "Santos", Tasks: bTasks},
						2: {Email: "a@x.com", Name: "林某", Label: label, NoWizEmail: noWiz, Tasks: aTasks},
					},
					BounceTo: bounce,
				}
				name := fmt.Sprintf("label=%q bounce=%d noWiz=%v", label, bounce, noWiz)
				r := runMultiGeminiScript(t, geminiListScript(t, cred), env)
				if r.Value["error"] != nil || r.Value["authUser"] != float64(2) {
					t.Fatalf("%s: list = %+v", name, r)
				}
				for _, u := range r.FetchURLs {
					if !strings.HasPrefix(u, "/u/2/") {
						t.Fatalf("%s: read another account: %v", name, r.FetchURLs)
					}
				}
				// Verify takes the account as signed in, with its name read from the Chinese label.
				v := runMultiGeminiScript(t, geminiVerifyScript(t, cred), env)
				if v.Value["error"] != nil || v.Value["email"] != "a@x.com" || v.Value["name"] != "林某" || v.Value["authUser"] != float64(2) {
					t.Fatalf("%s: verify = %+v", name, v)
				}
				// Discovery lists both accounts at their own indices.
				d := runMultiGeminiScript(t, geminiDiscoverScript(), env)
				accts, _ := d.Value["accounts"].([]any)
				if len(accts) != 2 {
					t.Fatalf("%s: discover = %+v", name, d.Value)
				}
				if a := accts[1].(map[string]any); a["email"] != "a@x.com" || a["auth_user"] != float64(2) || a["name"] != "林某" {
					t.Fatalf("%s: discover = %+v", name, d.Value)
				}
			}
		}
	}
}

// geminiVerifyScript is the script Verify runs for cred.
func geminiVerifyScript(t *testing.T, cred string) string {
	t.Helper()
	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"error": "auth"}), nil
	}}
	_, _ = New(SiteGeminiTasks, fd).Verify(context.Background(), cred)
	if len(fd.gotReqs) != 1 {
		t.Fatalf("Verify ran %d scripts", len(fd.gotReqs))
	}
	return fd.gotReqs[0].Script
}

// Once found, the pinned account's /u/<n> is kept (per computer, browser and e-mail) for its next runs, its URLs
// and its slot; its tab space and storage keys stay the legacy ones, and another credential's index is not touched.
func TestGeminiPinnedLegacyKeepsFoundIndex(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"})
	other := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "b@x.com"})
	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"email": "a@x.com", "name": "林某", "tasks": 0, "authUser": 2}), nil
	}}
	a := New(SiteGeminiTasks, fd)
	if acct, err := a.Verify(context.Background(), cred); err != nil || acct.ExternalAccountID != "gemini:a@x.com" {
		t.Fatalf("Verify = %+v, %v", acct, err)
	}
	target := a.geminiTarget(cred)
	if target.authUser != 2 || target.effectivePrefix(nil) != "/u/2" || target.mainKey != geminiMainKey ||
		target.startedKey != geminiStartedKey || target.computerKey != geminiComputerKey {
		t.Fatalf("target after verify = %+v", target)
	}
	if slot := a.slotFor(target.cred); slot != SiteGeminiTasks.Slot {
		t.Fatalf("slot = %q", slot)
	}
	if !strings.Contains(geminiSendScriptFor(target, "main", "x"), `"authUser":2`) {
		t.Fatalf("send script does not start at the found /u/2")
	}
	if o := a.geminiTarget(other); o.authUser != 0 {
		t.Fatalf("other credential's index = %d", o.authUser)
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

// Pinning keeps what a legacy credential already had (its slot, its storage keys and its main row); its URLs name
// the /u/<n> its account was found on.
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
		wantPrefix := ""
		if cred == pinned {
			wantPrefix = "/u/0"
		}
		if target.hasExplicitAccount() != (cred == pinned) || target.mainKey != geminiMainKey || target.startedKey != geminiStartedKey ||
			target.computerKey != geminiComputerKey || target.effectivePrefix(nil) != wantPrefix {
			t.Fatalf("target(%s) = %+v", cred, target)
		}
		ss, err := a.ListSessions(context.Background(), cred)
		if err != nil || len(ss) != 2 {
			t.Fatalf("ListSessions(%s) = %+v, %v", cred, ss, err)
		}
		if m := ss[0]; m.ExternalID != "main" || m.Title != geminiMainTitle || m.Ref["url"] != "https://gemini.google.com"+wantPrefix+"/app/c0ffee" {
			t.Fatalf("main(%s) = %+v", cred, m)
		}
		if ss[1].Ref["url"] != "https://gemini.google.com"+wantPrefix+"/app/8857" {
			t.Fatalf("task(%s) = %+v", cred, ss[1])
		}
		// The pinned list looks its account up by e-mail; the unpinned one reads the default page as before.
		hasPin := strings.Contains(scripts[0], `"targetEmail":"a@x.com"`)
		ensures := strings.Contains(scripts[0], "__ensureGeminiAccount(page")
		if hasPin != (cred == pinned) || ensures != (cred == pinned) {
			t.Fatalf("list script(%s): pinned=%v ensures=%v", cred, hasPin, ensures)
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
	if !target.hasExplicitAccount() || target.wantEmail() != "work@company.com" {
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
		"mcp-read": a.mcpReadScript(cred, a.site.impl.(siteMCPReader), false),
		"mcp-main": a.mcpReadScript(cred, a.site.impl.(siteMCPReader), true),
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

// The pinned legacy model list reads only the paired account, on its own /u/<n>: a tab left on another account is
// moved to it, and with only another account signed in the list fails closed.
func TestGeminiPinnedLegacyModelsStayOnPairedAccount(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	pinned := a.geminiTarget(EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", PinnedEmail: "a@x.com"}))
	script := geminiListModelsScriptFor(pinned)
	if !strings.Contains(script, `"targetEmail":"a@x.com"`) {
		t.Fatalf("models script lacks the pinned e-mail")
	}
	// Without a temporary page the main tab itself is used.
	for _, tc := range []struct {
		accounts map[int]multiGeminiAccount
		moveTo   string // "" when the tab already shows a@x
		mismatch bool
	}{
		{map[int]multiGeminiAccount{0: {Email: "a@x.com"}, 1: {Email: "b@x.com"}}, "/u/0/app", false},
		{map[int]multiGeminiAccount{0: {Email: "b@x.com"}, 1: {Email: "a@x.com"}}, "", false},
		{map[int]multiGeminiAccount{0: {Email: "b@x.com"}}, "", true},
	} {
		r := runMultiGeminiScript(t, "return await (async (task) => {\n"+script+"\n})(undefined);", multiGeminiEnv{
			Href: "https://gemini.google.com/u/1/app", Accounts: tc.accounts, BounceTo: 0,
		})
		if tc.moveTo != "" && !strings.Contains(strings.Join(r.Calls, "\n"), "goto https://gemini.google.com"+tc.moveTo) {
			t.Errorf("%v: tab not moved to %s: %+v", tc.accounts, tc.moveTo, r)
		}
		if got := r.Value["error"] == "account mismatch"; got != tc.mismatch {
			t.Errorf("%v: %+v", tc.accounts, r.Value)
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
