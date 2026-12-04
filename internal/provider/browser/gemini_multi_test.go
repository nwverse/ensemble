package browser

import (
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// multiGeminiAccount simulates one Google account at index /u/<idx> in a shared browser.
type multiGeminiAccount struct {
	Email       string  `json:"email"`
	Name        string  `json:"name"`
	UsageCur    float64 `json:"usageCur"`
	UsageWeekly float64 `json:"usageWeekly"`
	NoUsageInfo bool    `json:"noUsageInfo"`
	// Tasks is what this account's MaZiqc answers (Gemini's raw rows), so a test can tell whose list was read.
	Tasks []any `json:"tasks,omitempty"`
	// Label is the account button's aria-label as a localized page writes it (default: the English
	// "Google Account: <name> (<email>)"); NoWizEmail drops the e-mail from WIZ_global_data, so the label is all
	// there is to tell whose page it is.
	Label      string `json:"label,omitempty"`
	NoWizEmail bool   `json:"noWizEmail,omitempty"`
}

// multiGeminiEnv simulates a multi-login Chrome/ego-lite browser where /u/0, /u/1, ... map to different Google
// accounts, out-of-range indices bounce back to /u/0 (as Google MultiLogin does), and all accounts share one
// origin-wide localStorage on gemini.google.com.
type multiGeminiEnv struct {
	Accounts   map[int]multiGeminiAccount `json:"accounts"`
	BounceTo   int                        `json:"bounceTo"` // index out-of-range /u/N redirects to (-1 = signed out)
	Href       string                     `json:"href"`
	Storage    map[string]string          `json:"storage"`
	Turns      []string                   `json:"turns"`
	ClickTakes bool                       `json:"clickTakes"`
	NewID      string                     `json:"newId"`
	Record     string                     `json:"record"`
	Answer     string                     `json:"answer"`
	HumanCheck bool                       `json:"humanCheck"`
	BusyLooks  int                        `json:"busyLooks"`
}

type multiGeminiRun struct {
	Value     map[string]any    `json:"v"`
	Calls     []string          `json:"calls"`
	FetchURLs []string          `json:"fetchUrls"`
	Storage   map[string]string `json:"storage"`
	Finished  bool              `json:"finished"`
}

func runMultiGeminiScript(t *testing.T, script string, env multiGeminiEnv) multiGeminiRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	if env.Storage == nil {
		env.Storage = map[string]string{}
	}
	if env.Href == "" {
		env.Href = "about:blank"
	}
	rawEnv, _ := json.Marshal(env)
	sels, _ := json.Marshal(map[string]string{
		"composer": geminiComposerSel, "send": geminiSendSel, "stop": geminiStopSel,
		"query": geminiQuerySel, "queryText": geminiQueryTextSel,
		"chatMode": geminiChatModeSel, "taskMode": geminiTaskModeSel,
	})
	src := `
const ENV = ` + string(rawEnv) + `, S = ` + string(sels) + `;
const calls = [], fetchUrls = [];
let finished = false;
let now = Date.parse("2026-11-30T05:00:00Z");
Date.now = () => (now += 1000);
const __setTimeout = setTimeout;
globalThis.setTimeout = (fn, ms, ...rest) => __setTimeout(fn, 0, ...rest);
globalThis.window = globalThis;
globalThis.localStorage = {
  getItem: k => (k in ENV.storage ? ENV.storage[k] : null),
  setItem: (k, v) => { ENV.storage[k] = String(v); },
};

const makePageState = (initialHref) => {
  const st = {
    href: initialHref,
    draft: "",
    turns: (ENV.turns || []).slice(),
    mode: 0,
    acctIdx: -1,
    signedIn: false,
    busyLooks: ENV.busyLooks || 0,
  };
  const applyURL = (u) => {
    calls.push("goto " + u);
    if (ENV.humanCheck) {
      st.href = "https://www.google.com/sorry/index";
      st.signedIn = false;
      st.acctIdx = -1;
      return;
    }
    const parsed = new URL(u);
    const m = parsed.pathname.match(/^\/u\/(\d+)(\/.*)?$/);
    let idx = m ? parseInt(m[1], 10) : 0;
    const rest = m ? (m[2] || "/app") : parsed.pathname;
    if (ENV.accounts && String(idx) in ENV.accounts) {
      st.acctIdx = idx;
      st.signedIn = true;
      st.href = "https://gemini.google.com/u/" + idx + rest + parsed.search;
    } else if (ENV.bounceTo >= 0 && ENV.accounts && String(ENV.bounceTo) in ENV.accounts) {
      st.acctIdx = ENV.bounceTo;
      st.signedIn = true;
      st.href = "https://gemini.google.com/u/" + ENV.bounceTo + rest + parsed.search;
    } else {
      st.acctIdx = -1;
      st.signedIn = false;
      st.href = "https://accounts.google.com/ServiceLogin";
    }
    if (/\/app\/?$/.test(new URL(st.href).pathname)) {
      st.turns = [];
      st.mode = 0;
    }
  };
  if (initialHref && initialHref.startsWith("https://gemini.google.com")) {
    const parsed = new URL(initialHref);
    const m = parsed.pathname.match(/^\/u\/(\d+)(?:\/|$)/);
    const idx = m ? parseInt(m[1], 10) : 0;
    if (ENV.accounts && String(idx) in ENV.accounts) {
      st.acctIdx = idx;
      st.signedIn = true;
    }
  }
  const withEnv = async (fn, arg) => {
    const u = new URL(st.href);
    const acct = (st.signedIn && ENV.accounts) ? ENV.accounts[String(st.acctIdx)] : null;
    const isUsage = /\/usage\b/.test(u.pathname);
    // noUsageInfo: the /usage page says nowhere whose it is (no WIZ e-mail, no account button).
    window.WIZ_global_data = (st.signedIn && acct) ? (isUsage && acct.noUsageInfo ? { SNlM0e: "tok-" + st.acctIdx } : (acct.noWizEmail ? { SNlM0e: "tok-" + st.acctIdx } : { SNlM0e: "tok-" + st.acctIdx, oPEP7c: acct.email })) : {};
    Object.defineProperty(globalThis, "location", {
      configurable: true,
      get: () => ({ href: st.href, origin: u.origin, hostname: u.hostname, pathname: u.pathname, search: u.search }),
    });
    const composer = { focus() {}, get innerText() { return st.draft || "\n"; } };
    const taskButton = { getAttribute: a => a === "aria-pressed" ? String(st.mode === 40) : null };
    const bodyText = isUsage && acct
      ? ("Usage limits\nCurrent usage\n" + acct.usageCur + "% used\nResets at 3:00 PM\nWeekly limit\n" + acct.usageWeekly + "% used\nResets on Dec 2 at 8:00 AM\n")
      : "";
    globalThis.getSelection = () => ({ removeAllRanges() {}, addRange() {} });
    globalThis.document = {
      readyState: "complete",
      title: "Gemini",
      body: { innerText: bodyText },
      documentElement: { lang: "en" },
      createRange: () => ({ selectNodeContents() {} }),
      execCommand: c => { if (c === "delete") st.draft = ""; },
      querySelector: s => {
        if (s === S.composer) return composer;
        if (s === S.stop) { if (st.busyLooks > 0) { st.busyLooks--; return {}; } return null; }
        if (s === S.taskMode) return taskButton;
        if (s === "main") return { innerText: bodyText };
        return null;
      },
      querySelectorAll: s => {
        if (s === S.query) {
          return st.turns.map(t => ({ innerText: t, querySelectorAll: q => q === S.queryText ? [{ innerText: t }] : [] }));
        }
        if (s.includes("SignOutOptions") && acct && !(isUsage && acct.noUsageInfo)) {
          const lbl = acct.label ? acct.label : acct.name ? ("Google Account: " + acct.name + " (" + acct.email + ")") : ("Google Account: (" + acct.email + ")");
          return [{ getAttribute: a => a === "aria-label" ? lbl : null }];
        }
        return [];
      },
    };
    globalThis.fetch = async (url, opts) => {
      fetchUrls.push(String(url));
      const body = String((opts && opts.body) || "");
      let rpcId = "MaZiqc", payload = [null, null, []];
      if (body.includes("W8adn")) {
        rpcId = "W8adn";
        payload = [[true]];
      } else if (body.includes("hNvQHb")) {
        rpcId = "hNvQHb";
        const cands = ENV.answer ? [[["rc_1", [ENV.answer]]]] : [];
        const txt = st.turns[st.turns.length - 1] || "hello";
        payload = ENV.record ? [[[["c_x", ENV.record], null, [[txt]], cands, [1, 0]]]] : [];
      } else if (acct && acct.tasks) {
        payload = [null, null, acct.tasks];
      }
      const text = ")]}'\n" + JSON.stringify([["wrb.fr", rpcId, JSON.stringify(payload)]]);
      return { status: 200, ok: true, url: String(url), text: async () => text };
    };
    return await fn(arg);
  };
  const send = (how) => {
    calls.push("sent " + how + " @" + st.acctIdx);
    st.turns.push(st.draft);
    st.draft = "";
    const parsed = new URL(st.href);
    if (/\/app\/?$/.test(parsed.pathname) && ENV.newId) {
      const pfx = st.acctIdx >= 0 ? ("/u/" + st.acctIdx) : "";
      st.href = "https://gemini.google.com" + pfx + "/app/" + ENV.newId;
    }
  };
  return {
    goto: async u => applyURL(u),
    waitForLoadState: async () => {},
    waitForSelector: async () => {},
    waitForFunction: async () => {},
    evaluate: async (fn, arg) => withEnv(fn, arg),
    url: () => st.href,
    title: async () => "Gemini",
    close: async () => { calls.push("close-temp"); },
    click: async sel => {
      calls.push("click " + sel);
      if (sel === "loc=css:" + S.send) { if (ENV.clickTakes) send("click"); return; }
      if (sel === "loc=css:" + S.chatMode) { st.mode = 0; return; }
      if (sel === "loc=css:" + S.taskMode) { st.mode = 40; return; }
      if (sel === "loc=css:" + S.composer) return;
      throw new Error("no such element");
    },
    press: async (sel, key) => { calls.push("press " + key); },
    keyboard: { insertText: async t => { calls.push("type @" + st.acctIdx); st.draft += t; } },
  };
};

const page = makePageState(ENV.href);
const task = {
  newPage: async () => makePageState("about:blank"),
  finish: async () => { finished = true; },
};
(async () => {
  let v;
  try { v = await (async () => {
` + script + `
  })(); } catch (e) { v = { thrown: String(e && e.message || e) }; }
  console.log(JSON.stringify({ v, calls, fetchUrls, storage: ENV.storage, finished }));
})();
`
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r multiGeminiRun
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &r); err != nil {
		t.Fatalf("node output: %v\n%s", err, out)
	}
	return r
}

func intPtr(n int) *int { return &n }

func TestGeminiMultiAccountSlotAndCredentialIsolation(t *testing.T) {
	slotRe := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	a := New(SiteGeminiTasks, nil)

	legacy := Credential{MachineID: "mac-1", Backend: "ego"}
	if got := a.slotFor(legacy); got != "pac-gemini" {
		t.Fatalf("legacy slot = %q, want pac-gemini", got)
	}
	c0 := Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "Personal@Gmail.com", AuthUser: intPtr(0)}
	c1 := Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@company.com", AuthUser: intPtr(1)}
	s0, s1 := a.slotFor(c0), a.slotFor(c1)
	if s0 == "pac-gemini" || s1 == "pac-gemini" || s0 == s1 {
		t.Fatalf("slots not isolated: s0=%q s1=%q", s0, s1)
	}
	for _, s := range []string{s0, s1, geminiProbeSlot} {
		if !slotRe.MatchString(s) {
			t.Errorf("slot %q violates Persona slot pattern", s)
		}
	}
	// Round-trip credential encoding normalizes email and preserves auth_user.
	parsed, err := ParseCredential(EncodeCredential(c0))
	if err != nil || parsed.AccountEmail != "personal@gmail.com" || parsed.AuthUser == nil || *parsed.AuthUser != 0 {
		t.Fatalf("ParseCredential round-trip = %+v, %v", parsed, err)
	}
	// Negative auth_user is rejected.
	if _, err := ParseCredential(`{"machine_id":"mac-1","auth_user":-1}`); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Fatalf("negative auth_user err = %v", err)
	}
}

func TestGeminiDiscoverAccountsFindsMultipleAndStopsOnBounce(t *testing.T) {
	r := runMultiGeminiScript(t, geminiDiscoverScript(), multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "personal@example.com", Name: "Ada Lovelace"},
			1: {Email: "work@example.com", Name: "Ada Work"},
		},
		BounceTo: 0,
	})
	if !r.Finished {
		t.Fatalf("probe task space was not finished/cleaned up: %+v", r)
	}
	b, _ := json.Marshal(r.Value)
	var out struct {
		Error    string              `json:"error"`
		Accounts []DiscoveredAccount `json:"accounts"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Error != "" || len(out.Accounts) != 2 {
		t.Fatalf("discover = %s (%v)", b, err)
	}
	if out.Accounts[0] != (DiscoveredAccount{Email: "personal@example.com", Name: "Ada Lovelace", AuthUser: 0}) ||
		out.Accounts[1] != (DiscoveredAccount{Email: "work@example.com", Name: "Ada Work", AuthUser: 1}) {
		t.Fatalf("accounts = %+v", out.Accounts)
	}
	// Stopped after /u/2 and /u/3 bounced to /u/0 (two empty slots in a row) instead of probing /u/4..7.
	if len(r.Calls) != 4 {
		t.Fatalf("expected 4 probes (/u/0, /u/1, /u/2 and /u/3 bounce), got %v", r.Calls)
	}

	// Via DiscoverGeminiAccounts Go API: uses dedicated pac-gemini-probe slot and normalizes results.
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		if req.Slot != geminiProbeSlot {
			t.Errorf("discover slot = %q, want %q", req.Slot, geminiProbeSlot)
		}
		return hubOutput(t, map[string]any{"accounts": []map[string]any{
			{"email": "Personal@Example.com", "name": "Ada Lovelace", "auth_user": 0},
			{"email": "work@example.com", "name": "Ada Work", "auth_user": 1},
			{"email": "personal@example.com", "name": "dup", "auth_user": 0},
		}}), nil
	}}
	got, err := DiscoverGeminiAccounts(context.Background(), fd, "mac-1", "ego")
	if err != nil || len(got) != 2 || got[0].Email != "personal@example.com" || got[1].AuthUser != 1 {
		t.Fatalf("DiscoverGeminiAccounts = %+v, %v", got, err)
	}

	// Human check is surfaced cleanly.
	rHuman := runMultiGeminiScript(t, geminiDiscoverScript(), multiGeminiEnv{HumanCheck: true, BounceTo: -1})
	if rHuman.Value["error"] != "human check" {
		t.Fatalf("human check = %+v", rHuman.Value)
	}
	// Signed out returns auth error.
	rAuth := runMultiGeminiScript(t, geminiDiscoverScript(), multiGeminiEnv{BounceTo: -1})
	if rAuth.Value["error"] != "auth" {
		t.Fatalf("signed out = %+v", rAuth.Value)
	}
}

func TestGeminiMultiAccountRoutingPrefixAndDriftHealing(t *testing.T) {
	// Account "work@company.com" was originally bound at /u/1, but drifted to /u/2.
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@company.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)

	script := geminiScriptFor(target, map[string]any{
		"chats":             10,
		"mainKey":           target.mainKey,
		"startedKey":        target.startedKey,
		"computerKey":       target.computerKey,
		"legacyStartedKey":  geminiStartedKey,
		"legacyComputerKey": geminiComputerKey,
	}, `
    return { main: __mainID(), chats: await __tasks([1], ARGS.chats), tasks: await __allTasks(10) };
`)
	r := runMultiGeminiScript(t, script, multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "personal@gmail.com", Name: "Personal"},
			1: {Email: "other@gmail.com", Name: "Other"},
			2: {Email: "work@company.com", Name: "Work"},
		},
		BounceTo: 0,
	})
	if r.Value["error"] != nil || r.Value["authUser"] != float64(2) {
		t.Fatalf("drift healing failed: %+v", r)
	}
	// Every batchexecute RPC must hit /u/2/_/BardChatUi/data/batchexecute, never bare /_/BardChatUi/...
	if len(r.FetchURLs) == 0 {
		t.Fatalf("expected RPC fetches")
	}
	for _, u := range r.FetchURLs {
		if !strings.HasPrefix(u, "/u/2/_/BardChatUi/data/batchexecute?") {
			t.Errorf("RPC hit wrong account prefix: %s", u)
		}
	}

	// Adapter caches healed index so subsequent targets start at /u/2 directly.
	a.noteAuthUser(target.cred, intPtr(2))
	if healed := a.geminiTarget(cred); healed.authUser != 2 {
		t.Fatalf("cached authUser = %d, want 2", healed.authUser)
	}
}

func TestGeminiAntiCrossAccountGuardBlocksWrongAccount(t *testing.T) {
	// work@company.com is signed out; only personal@gmail.com at /u/0 is signed in.
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@company.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)
	env := multiGeminiEnv{
		Accounts:   map[int]multiGeminiAccount{0: {Email: "personal@gmail.com", Name: "Personal", UsageCur: 15, UsageWeekly: 5}},
		BounceTo:   0,
		ClickTakes: true,
		NewID:      "should_never_happen",
	}

	// 1. Send must fail closed with "account mismatch" and NEVER type or click send.
	rSend := runMultiGeminiScript(t, geminiSendScriptFor(target, "main", "secret work msg"), env)
	if rSend.Value["error"] != "account mismatch" {
		t.Fatalf("send mismatch = %+v", rSend)
	}
	for _, c := range rSend.Calls {
		if strings.HasPrefix(c, "type") || strings.HasPrefix(c, "sent") {
			t.Fatalf("send touched composer on wrong account: %v", rSend.Calls)
		}
	}

	// 2. Start task (club_agent_start) must fail closed with "account mismatch" and NEVER type or send.
	rStart := runMultiGeminiScript(t, geminiStartTaskScriptFor(target, "work task", "run uname", 1795681464152), env)
	if rStart.Value["error"] != "account mismatch" {
		t.Fatalf("start task mismatch = %+v", rStart)
	}
	for _, c := range rStart.Calls {
		if strings.HasPrefix(c, "type") || strings.HasPrefix(c, "sent") {
			t.Fatalf("start task touched composer on wrong account: %v", rStart.Calls)
		}
	}

	// 3. Remote computer WebShell must fail closed with "account mismatch" and NEVER type or send.
	rComp := runMultiGeminiScript(t, geminiComputerRunScriptFor(target, "ls -la"), env)
	if rComp.Value["error"] != "account mismatch" {
		t.Fatalf("computer run mismatch = %+v", rComp)
	}
	for _, c := range rComp.Calls {
		if strings.HasPrefix(c, "type") || strings.HasPrefix(c, "sent") {
			t.Fatalf("computer run touched composer on wrong account: %v", rComp.Calls)
		}
	}

	// 4. Go layer maps "account mismatch" to CodeAuthFailed (never Unconfirmed / CodeStartUnconfirmed).
	fd := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"error": "account mismatch"}), nil
	}}
	ad := New(SiteGeminiTasks, fd)
	if _, err := ad.Send(context.Background(), cred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("Send mismatch err = %v, want AUTH_FAILED", err)
	}
	if _, _, err := ad.CreateSession(context.Background(), cred, "t", "hi"); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("CreateSession mismatch err = %v, want AUTH_FAILED", err)
	}
	if _, err := ad.RunComputer(context.Background(), cred, "ls"); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("RunComputer mismatch err = %v, want AUTH_FAILED", err)
	}
	if _, err := ad.BoxState(context.Background(), cred); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("BoxState mismatch err = %v, want AUTH_FAILED", err)
	}
}

func TestGeminiLocalStorageIsolationAndLegacyMigration(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred0 := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "personal@gmail.com", AuthUser: intPtr(0)})
	cred1 := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@company.com", AuthUser: intPtr(1)})
	t0, t1 := a.geminiTarget(cred0), a.geminiTarget(cred1)

	if t0.mainKey == t1.mainKey || t0.startedKey == t1.startedKey || t0.computerKey == t1.computerKey {
		t.Fatalf("scoped keys collided: t0=%+v t1=%+v", t0, t1)
	}
	if t0.mainKey == geminiMainKey || t1.mainKey == geminiMainKey {
		t.Fatalf("scoped keys did not get account suffix: %q %q", t0.mainKey, t1.mainKey)
	}

	// Browser starts with pre-upgrade unscoped legacy keys from /u/0.
	storage := map[string]string{
		geminiMainKey:     "legacy_main_0001",
		geminiStartedKey:  `[{"id":"legacy_task_0001","at":100,"title":"legacy task"}]`,
		geminiComputerKey: "legacy_comp_0001",
	}

	// 1. Secondary /u/1 account MUST NOT inherit /u/0's legacy keys!
	listScript1 := geminiScriptFor(t1, map[string]any{
		"mainKey": t1.mainKey, "startedKey": t1.startedKey, "computerKey": t1.computerKey,
		"legacyStartedKey": geminiStartedKey, "legacyComputerKey": geminiComputerKey,
	}, `
    return {
      main: __mainID(),
      started: __readScoped(ARGS.startedKey, ARGS.legacyStartedKey),
      computer: __readScoped(ARGS.computerKey, ARGS.legacyComputerKey),
    };
`)
	r1 := runMultiGeminiScript(t, listScript1, multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "personal@gmail.com", Name: "Personal"},
			1: {Email: "work@company.com", Name: "Work"},
		},
		BounceTo: 0,
		Storage:  storage,
	})
	if r1.Value["main"] != "" || r1.Value["started"] != "" || r1.Value["computer"] != "" {
		t.Fatalf("/u/1 leaked /u/0 legacy storage: %+v", r1.Value)
	}
	if r1.Storage[t1.mainKey] != "" || r1.Storage[geminiLegacyOwnerKey] != "" {
		t.Fatalf("/u/1 wrote or claimed legacy keys: %+v", r1.Storage)
	}

	// 2. Default /u/0 account migrates legacy keys once into its own scoped keys and records legacy_owner.
	listScript0 := geminiScriptFor(t0, map[string]any{
		"mainKey": t0.mainKey, "startedKey": t0.startedKey, "computerKey": t0.computerKey,
		"legacyStartedKey": geminiStartedKey, "legacyComputerKey": geminiComputerKey,
	}, `
    return {
      main: __mainID(),
      started: __readScoped(ARGS.startedKey, ARGS.legacyStartedKey),
      computer: __readScoped(ARGS.computerKey, ARGS.legacyComputerKey),
    };
`)
	r0 := runMultiGeminiScript(t, listScript0, multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "personal@gmail.com", Name: "Personal"},
			1: {Email: "work@company.com", Name: "Work"},
		},
		BounceTo: 0,
		Storage:  r1.Storage,
	})
	if r0.Value["main"] != "legacy_main_0001" || !strings.Contains(r0.Value["started"].(string), "legacy_task_0001") || r0.Value["computer"] != "legacy_comp_0001" {
		t.Fatalf("/u/0 did not smoothly migrate legacy storage: %+v", r0.Value)
	}
	if r0.Storage[t0.mainKey] != "legacy_main_0001" || r0.Storage[t0.computerKey] != "legacy_comp_0001" ||
		r0.Storage[geminiLegacyOwnerKey] != "personal@gmail.com" {
		t.Fatalf("migrated storage = %+v", r0.Storage)
	}

	// 3. Even if work@company.com later shifts to /u/0, legacy_owner blocks it from adopting personal's legacy keys!
	r1Shifted := runMultiGeminiScript(t, listScript1, multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "work@company.com", Name: "Work"},
		},
		BounceTo: 0,
		Storage:  r0.Storage,
	})
	if r1Shifted.Value["main"] != "" || r1Shifted.Value["computer"] != "" {
		t.Fatalf("work@company.com stole legacy keys after drifting to /u/0: %+v", r1Shifted.Value)
	}

	// 4. Sending on /u/1 writes only to work's scoped main key without disturbing personal's main key.
	rSend1 := runMultiGeminiScript(t, geminiSendScriptFor(t1, "main", "hello work"), multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "personal@gmail.com", Name: "Personal"},
			1: {Email: "work@company.com", Name: "Work"},
		},
		BounceTo:   0,
		Storage:    r0.Storage,
		ClickTakes: true,
		NewID:      "abcdef0123456789",
		Record:     "r_work1",
	})
	if rSend1.Value["sent"] != true || rSend1.Storage[t1.mainKey] != "abcdef0123456789" || rSend1.Storage[t0.mainKey] != "legacy_main_0001" {
		t.Fatalf("isolated send storage = %+v, val = %+v", rSend1.Storage, rSend1.Value)
	}
}

func TestGeminiMultiAccountURLsForSessionsQuotaAndComputer(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@company.com", AuthUser: intPtr(1)})

	// ListSessions, CreateSession, BoxState, RunComputer all produce /u/1/... URLs.
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		switch {
		case strings.Contains(req.Script, `"W8adn"`):
			return hubOutput(t, map[string]any{
				"taskMode": true, "internet": true, "ready": 1,
				"sessionId": "comp12345678", "sessionTitle": "Work VM", "authUser": 1,
			}), nil
		case strings.Contains(req.Script, "COMP_KEY"):
			return hubOutput(t, map[string]any{
				"sent": true, "clicked": true, "answered": true, "id": "r_c1",
				"conversation": "comp12345678", "answer": "```text\nok\n```", "authUser": 1,
			}), nil
		case strings.Contains(req.Script, "STARTED_KEY"):
			return hubOutput(t, map[string]any{
				"sent": true, "clicked": true, "answered": true, "id": "r_t1",
				"conversation": "task12345678", "authUser": 1,
			}), nil
		case strings.Contains(req.Script, "return { main"):
			return hubOutput(t, map[string]any{
				"main": "main12345678", "authUser": 1,
				"chats": []map[string]any{{"id": "side12345678", "title": "Side", "at": 10}},
				"tasks": []map[string]any{{"id": "task12345678", "title": "Task", "at": 20, "status": "ready"}},
			}), nil
		}
		return hubOutput(t, map[string]any{"error": "unexpected"}), nil
	}}
	a := New(SiteGeminiTasks, fd)

	ss, err := a.ListSessions(ctx, cred)
	if err != nil || len(ss) != 3 {
		t.Fatalf("ListSessions = %+v, %v", ss, err)
	}
	if ss[0].Ref["url"] != "https://gemini.google.com/u/1/app/main12345678" ||
		ss[1].Ref["url"] != "https://gemini.google.com/u/1/app/side12345678" ||
		ss[2].Ref["url"] != "https://gemini.google.com/u/1/app/task12345678" {
		t.Fatalf("session URLs not scoped to /u/1: %+v", ss)
	}
	if sess, _, err := a.CreateSession(ctx, cred, "Work task", "df -h"); err != nil ||
		sess.Ref["url"] != "https://gemini.google.com/u/1/app/task12345678" || sess.Kind != protocol.KindTask {
		t.Fatalf("CreateSession = %+v, %v", sess, err)
	}
	if box, err := a.BoxState(ctx, cred); err != nil ||
		box.SettingsURL != "https://gemini.google.com/u/1/gemini-spark" ||
		box.SessionURL != "https://gemini.google.com/u/1/app/comp12345678" {
		t.Fatalf("BoxState = %+v, %v", box, err)
	}
	if comp, err := a.RunComputer(ctx, cred, "uname -a"); err != nil ||
		comp.SessionURL != "https://gemini.google.com/u/1/app/comp12345678" {
		t.Fatalf("RunComputer = %+v, %v", comp, err)
	}

	// ReadQuota script routes to /u/1/usage?hl=en and heals drift / blocks cross-account leakage.
	var quotaScript string
	qfd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		quotaScript = req.Script
		return hubOutput(t, map[string]any{"current": map[string]any{"used": 30}, "weekly": map[string]any{"used": 10}, "authUser": 1}), nil
	}}
	if readings, err := New(SiteGeminiTasks, qfd).ReadQuota(ctx, cred); err != nil || len(readings) != 2 || readings[0].Remaining != 70 {
		t.Fatalf("ReadQuota = %+v, %v", readings, err)
	}
	// Run the generated quota script in node against a 2-account browser where work@company.com drifted to /u/2!
	rQuota := runMultiGeminiScript(t, quotaScript, multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "personal@gmail.com", Name: "Personal", UsageCur: 99, UsageWeekly: 99},
			1: {Email: "other@gmail.com", Name: "Other", UsageCur: 88, UsageWeekly: 88},
			2: {Email: "work@company.com", Name: "Work", UsageCur: 25, UsageWeekly: 12},
		},
		BounceTo: 0,
	})
	curMap, _ := rQuota.Value["current"].(map[string]any)
	if curMap == nil || curMap["used"] != float64(25) || rQuota.Value["authUser"] != float64(2) {
		t.Fatalf("quota drift healing failed: %+v", rQuota.Value)
	}
	// When work@company.com is signed out, quota script refuses with account mismatch (never leaks personal's 99%).
	rQuotaMismatch := runMultiGeminiScript(t, quotaScript, multiGeminiEnv{
		Accounts: map[int]multiGeminiAccount{
			0: {Email: "personal@gmail.com", Name: "Personal", UsageCur: 99, UsageWeekly: 99, NoUsageInfo: true},
		},
		BounceTo: 0,
	})
	if rQuotaMismatch.Value["error"] != "account mismatch" {
		t.Fatalf("quota mismatch should refuse, got %+v", rQuotaMismatch.Value)
	}
}

func TestGeminiBusyTabProtectedEvenWithPacReload(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)
	script := recycleScript(reloadScript(geminiScriptFor(target, nil, `return { ok: true };`)))
	r := runMultiGeminiScript(t, script, multiGeminiEnv{
		Href:      "https://gemini.google.com/u/1/app/conv12345678",
		Accounts:  map[int]multiGeminiAccount{1: {Email: "work@example.com", Name: "Work"}},
		BounceTo:  -1,
		BusyLooks: 3,
	})
	if r.Value["ok"] != true || r.Value["busy"] != true || len(r.Calls) != 0 || r.Finished {
		t.Fatalf("busy multi-account tab was navigated or recycled under __pacReload: %+v", r)
	}
}

func TestGeminiAuthUserOnlyCredentialIsolation(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)
	if target.mainKey != geminiMainKey+".u1" || target.startedKey != geminiStartedKey+".u1" || target.computerKey != geminiComputerKey+".u1" {
		t.Fatalf("auth_user-only keys not isolated from legacy /u/0: %+v", target)
	}
	// When /u/1 bounces to /u/0, Send and RunComputer must fail closed with "account mismatch".
	env := multiGeminiEnv{
		Accounts:   map[int]multiGeminiAccount{0: {Email: "personal@example.com", Name: "Personal"}},
		BounceTo:   0,
		ClickTakes: true,
	}
	if r := runMultiGeminiScript(t, geminiSendScriptFor(target, "main", "hi"), env); r.Value["error"] != "account mismatch" {
		t.Fatalf("auth_user-only send bounce = %+v", r)
	}
	if r := runMultiGeminiScript(t, geminiComputerRunScriptFor(target, "ls"), env); r.Value["error"] != "account mismatch" {
		t.Fatalf("auth_user-only computer bounce = %+v", r)
	}
}

func TestGeminiRecoversFromStaleHumanCheckTab(t *testing.T) {
	// Tab was left on www.google.com/sorry/index from an earlier human check; once solved in ego lite, a recheck
	// (with __pacReload = true) or normal read navigates back to /u/1/app instead of wedging on the stale /sorry tab.
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)
	script := reloadScript(geminiScriptFor(target, nil, `return { ok: true };`))
	r := runMultiGeminiScript(t, script, multiGeminiEnv{
		Href:     "https://www.google.com/sorry/index",
		Accounts: map[int]multiGeminiAccount{1: {Email: "work@example.com", Name: "Work"}},
		BounceTo: -1,
	})
	if r.Value["ok"] != true || r.Value["authUser"] != float64(1) {
		t.Fatalf("failed to recover from stale /sorry tab: %+v", r)
	}
}
