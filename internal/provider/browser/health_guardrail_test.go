package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// TestSlotHealthSlowMedianTriggersSafeIdleSelfHeal verifies that a sliding window of slow read latencies
// marks the slot degraded and causes IdleTabs + CloseIdleTab to immediately reclaim and rotate the slot
// on the next safe idle window.
func TestSlotHealthSlowMedianTriggersSafeIdleSelfHeal(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})

	var mu sync.Mutex
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	// Simulate 5 slow reads with durations 12s, 16s, 18s, 20s, 14s (median = 16s > 15s).
	durs := []time.Duration{12 * time.Second, 16 * time.Second, 18 * time.Second, 20 * time.Second, 14 * time.Second}
	callIdx := 0
	var usedSlots []string
	var closedSlots []string

	drv := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.TrimSpace(req.Script) == strings.TrimSpace(closeIdleTabScript) {
			closedSlots = append(closedSlots, req.Slot)
			return hubOutput(t, map[string]any{"tabClosed": true}), nil
		}
		usedSlots = append(usedSlots, req.Slot)
		if callIdx < len(durs) {
			advance(durs[callIdx])
			callIdx++
		} else {
			advance(1 * time.Second)
		}
		return hubOutput(t, map[string]any{"ok": true}), nil
	}}

	a := New(SiteGeminiTasks, drv)
	a.SetClock(clock)
	a.SetTabRecycle(TabRecycle{Runs: 60, Age: 15 * time.Minute, Idle: 90 * time.Second, MaxResident: 2})
	a.SetHealthPolicy(HealthPolicy{
		WindowSize:    5,
		SlowMedian:    15 * time.Second,
		TimeoutStreak: 2,
		MaxSlotUptime: 6 * time.Hour,
		HealCooldown:  10 * time.Minute,
	})

	for i := 0; i < 5; i++ {
		var out map[string]any
		if err := a.run(ctx, cred, "return { ok: true };", &out); err != nil {
			t.Fatalf("read %d failed: %v", i, err)
		}
	}

	st := a.HealthSnapshot(cred)
	if !st.Degraded || st.Reason != HealthReasonSlowMedian || st.Samples != 5 || st.Median != 16*time.Second {
		t.Fatalf("unexpected health snapshot after 5 slow reads: %+v", st)
	}

	// Even though Idle is 90s and the tab was just used, IdleTabs must mark the degraded tab due now.
	idle := a.IdleTabs(clock())
	if len(idle) != 1 || idle[0].IdleExpiry.After(clock()) {
		t.Fatalf("degraded idle tab should be immediately due for safe self-heal: %+v", idle)
	}

	if !a.CloseIdleTab(ctx, idle[0].Key) {
		t.Fatal("CloseIdleTab failed on degraded idle tab")
	}
	if len(closedSlots) != 1 || closedSlots[0] != "pac-gemini" {
		t.Fatalf("expected old slot pac-gemini closed, got %v", closedSlots)
	}

	stAfter := a.HealthSnapshot(cred)
	if stAfter.Degraded || stAfter.HealCount != 1 || !stAfter.InCooldown || stAfter.LastHealCause != HealthReasonSlowMedian {
		t.Fatalf("health snapshot after safe idle heal = %+v", stAfter)
	}

	// Next read must run on the rotated fresh slot pac-gemini-r1.
	var out map[string]any
	if err := a.run(ctx, cred, "return { ok: true };", &out); err != nil {
		t.Fatalf("post-heal read failed: %v", err)
	}
	if last := usedSlots[len(usedSlots)-1]; last != "pac-gemini-r1" {
		t.Fatalf("post-heal read ran on %q, want pac-gemini-r1 (all=%v)", last, usedSlots)
	}
}

// TestSlotHealthTimeoutStreakTriggersPreOpSelfHealOnIdleRead verifies that consecutive timeout failures
// trigger opportunistic pre-op slot rotation + old-slot cleanup on the next idle read.
func TestSlotHealthTimeoutStreakTriggersPreOpSelfHealOnIdleRead(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})

	now := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	var calls []string
	failNext := 2
	drv := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.TrimSpace(req.Script) == strings.TrimSpace(closeIdleTabScript) {
			calls = append(calls, "close:"+req.Slot)
			return hubOutput(t, map[string]any{"tabClosed": true}), nil
		}
		calls = append(calls, "run:"+req.Slot)
		if failNext > 0 {
			failNext--
			return RunResult{}, context.DeadlineExceeded
		}
		return hubOutput(t, map[string]any{"ok": true}), nil
	}}

	a := New(SiteGeminiTasks, drv)
	a.SetClock(clock)
	a.SetTabRecycle(TabRecycle{Runs: 60, Age: 15 * time.Minute, Idle: 90 * time.Second, MaxResident: 2})

	for i := 0; i < 2; i++ {
		var out map[string]any
		err := a.run(ctx, cred, "return { ok: true };", &out)
		if provider.CodeOf(err) != provider.CodeBrowserBusy {
			t.Fatalf("timeout %d: got %v, want BROWSER_BUSY", i, err)
		}
	}

	st := a.HealthSnapshot(cred)
	if !st.Degraded || st.Reason != HealthReasonTimeoutStreak || st.TimeoutStreak != 2 {
		t.Fatalf("expected timeout_streak degradation, got %+v", st)
	}

	// Next idle read should self-heal BEFORE running the read script, closing the old open slot and rotating to -r1.
	var out map[string]any
	if err := a.run(ctx, cred, "return { ok: true };", &out); err != nil {
		t.Fatalf("post-timeout read failed: %v", err)
	}
	want := []string{"run:pac-gemini", "run:pac-gemini", "close:pac-gemini", "run:pac-gemini-r1"}
	if strings.Join(calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	st = a.HealthSnapshot(cred)
	if st.Degraded || st.HealCount != 1 || st.LastHealCause != HealthReasonTimeoutStreak {
		t.Fatalf("post-heal health = %+v", st)
	}
}

// TestSlotHealthNeverHealsBusyOrUserOpenTab verifies that safe self-heal NEVER rotates or closes a tab
// that is actively writing an answer (busy) or pinned for Live Screen (userOpen).
func TestSlotHealthNeverHealsBusyOrUserOpenTab(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	busyReply := true
	var usedSlots []string
	drv := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.TrimSpace(req.Script) == strings.TrimSpace(closeIdleTabScript) {
			return hubOutput(t, map[string]any{"tabClosed": true}), nil
		}
		usedSlots = append(usedSlots, req.Slot)
		advance(20 * time.Second)
		return hubOutput(t, map[string]any{"ok": true, "busy": busyReply}), nil
	}}

	a := New(SiteGeminiTasks, drv)
	a.SetClock(clock)
	a.SetTabRecycle(TabRecycle{Runs: 60, Age: 15 * time.Minute, Idle: 90 * time.Second, MaxResident: 2})
	a.SetHealthPolicy(HealthPolicy{WindowSize: 2, SlowMedian: 10 * time.Second, HealCooldown: 5 * time.Minute})

	// 2 slow reads while page reports busy=true -> degraded, but must NOT heal while busy.
	for i := 0; i < 3; i++ {
		var out map[string]any
		if err := a.run(ctx, cred, "return { ok: true };", &out); err != nil {
			t.Fatalf("busy read %d failed: %v", i, err)
		}
	}
	if len(a.IdleTabs(clock())) != 0 {
		t.Fatal("busy degraded tab must not be exposed by IdleTabs")
	}
	if st := a.HealthSnapshot(cred); !st.Degraded || st.HealCount != 0 {
		t.Fatalf("busy tab must stay unhealed while busy: %+v", st)
	}
	for _, s := range usedSlots {
		if s != "pac-gemini" {
			t.Fatalf("slot rotated while busy: %v", usedSlots)
		}
	}

	// Now finish answering (busy=false) -> next read is still protected by the prior busy flag, clears busy,
	// and then the subsequent idle read safely heals!
	busyReply = false
	var out map[string]any
	if err := a.run(ctx, cred, "return { ok: true };", &out); err != nil {
		t.Fatalf("clearing busy read failed: %v", err)
	}
	if err := a.run(ctx, cred, "return { ok: true };", &out); err != nil {
		t.Fatalf("post-busy idle read failed: %v", err)
	}
	if last := usedSlots[len(usedSlots)-1]; last != "pac-gemini-r1" {
		t.Fatalf("expected safe rotation after busy cleared, got %v", usedSlots)
	}

	// OpenForUser pins the tab (userOpen=true); advance past cooldown + max uptime -> must NOT heal while userOpen.
	advance(7 * time.Hour)
	if err := a.OpenForUser(ctx, cred); err != nil {
		t.Fatalf("OpenForUser failed: %v", err)
	}
	if len(a.IdleTabs(clock())) != 0 {
		t.Fatal("userOpen Live Screen tab must not be exposed by IdleTabs even when degraded")
	}
	if err := a.run(ctx, cred, "return { ok: true };", &out); err != nil {
		t.Fatalf("read while userOpen failed: %v", err)
	}
	if last := usedSlots[len(usedSlots)-1]; last != "pac-gemini-r1" {
		t.Fatalf("userOpen tab must not rotate under Live Screen read: %v", usedSlots)
	}
}

// TestSlotHealthMaxUptimeAndCooldown verifies proactive max-uptime refresh and heal cooldown suppression.
func TestSlotHealthMaxUptimeAndCooldown(t *testing.T) {
	now := time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)
	h := newSlotHealthTracker(HealthPolicy{
		WindowSize:    5,
		SlowMedian:    15 * time.Second,
		TimeoutStreak: 2,
		MaxSlotUptime: 6 * time.Hour,
		HealCooldown:  10 * time.Minute,
	}, func() time.Time { return now })

	h.record("k1", true, 2*time.Second, false, now)
	if st := h.evaluate("k1", now.Add(5*time.Hour)); st.Degraded {
		t.Fatalf("should not be degraded before MaxSlotUptime: %+v", st)
	}
	if st := h.evaluate("k1", now.Add(6*time.Hour)); !st.Degraded || st.Reason != HealthReasonMaxUptime {
		t.Fatalf("should be degraded at MaxSlotUptime: %+v", st)
	}

	healAt := now.Add(6 * time.Hour)
	h.markHealed("k1", healAt, HealthReasonMaxUptime)

	// Within cooldown, even 2 consecutive timeouts must NOT trigger another heal yet.
	h.record("k1", true, 30*time.Second, true, healAt.Add(1*time.Minute))
	h.record("k1", true, 30*time.Second, true, healAt.Add(2*time.Minute))
	if st := h.evaluate("k1", healAt.Add(5*time.Minute)); st.Degraded || !st.InCooldown {
		t.Fatalf("cooldown must suppress heal: %+v", st)
	}
	// Once cooldown expires, timeout_streak triggers immediately.
	if st := h.evaluate("k1", healAt.Add(10*time.Minute)); !st.Degraded || st.Reason != HealthReasonTimeoutStreak || st.InCooldown {
		t.Fatalf("after cooldown, timeout_streak must trigger: %+v", st)
	}
}

type concurrentTestDriver struct {
	run func(RunRequest) (RunResult, error)
}

func (d *concurrentTestDriver) Name() string                                { return "concurrent-fake" }
func (d *concurrentTestDriver) Machines(context.Context) ([]Machine, error) { return nil, nil }
func (d *concurrentTestDriver) Run(_ context.Context, req RunRequest) (RunResult, error) {
	return d.run(req)
}

// TestSlotHealthConcurrentRace exercises concurrent reads, IdleTabs, CloseIdleTab, HealthSnapshot, and
// ForgetCredential under the race detector.
func TestSlotHealthConcurrentRace(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-race", Backend: "ego"})

	var n atomic.Int64
	drv := &concurrentTestDriver{run: func(req RunRequest) (RunResult, error) {
		if strings.TrimSpace(req.Script) == strings.TrimSpace(closeIdleTabScript) {
			return hubOutput(t, map[string]any{"tabClosed": true}), nil
		}
		if n.Add(1)%5 == 0 {
			return RunResult{}, errors.New("timeout waiting for selector")
		}
		return hubOutput(t, map[string]any{"ok": true}), nil
	}}

	a := New(SiteGeminiTasks, drv)
	a.SetHealthPolicy(HealthPolicy{
		WindowSize:    3,
		SlowMedian:    1 * time.Millisecond,
		TimeoutStreak: 2,
		MaxSlotUptime: 1 * time.Hour,
		HealCooldown:  1 * time.Millisecond,
	})

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				var out map[string]any
				_ = a.run(ctx, cred, "return { ok: true };", &out)
				_ = a.HealthSnapshot(cred)
				for _, rt := range a.IdleTabs(time.Now().Add(time.Hour)) {
					_ = a.CloseIdleTab(ctx, rt.Key)
				}
				if id == 0 && i == 7 {
					a.ForgetCredential(cred)
				}
			}
		}(g)
	}
	wg.Wait()
}

// TestGeminiStartTaskShortLockReleasesQuicklyWhenAddressConfirmed verifies that starting a long-running
// Gemini Task releases the UI lock promptly (~geminiTaskStartWaitMs = 5s) once the new conversation ID is
// confirmed in the URL, instead of holding the machine browser gate for the full 60s geminiAnswerWaitMs.
func TestGeminiStartTaskShortLockReleasesQuicklyWhenAddressConfirmed(t *testing.T) {
	const taskID = "task_shortlock_1234"
	r := runGeminiScript(t, geminiStartTaskScript("Long task", "run full suite", 1795681464152), geminiPage{
		Href:        "https://gemini.google.com/app",
		ClickTakes:  true,
		AnswerLooks: 1000, // stays busy for much longer than 5s or 60s
		NewID:       taskID,
		Record:      "r_short",
	})
	if r.Value["sent"] != true || r.Value["answered"] != false || r.Value["conversation"] != taskID || r.Value["id"] != "r_short" {
		t.Fatalf("short-lock start = %+v", r)
	}
	if !strings.Contains(r.Storage[geminiStartedKey], `"id":"`+taskID+`"`) {
		t.Fatalf("started task not recorded: %q", r.Storage[geminiStartedKey])
	}
}

// runGeminiGuardrailScript runs a Gemini send script against a customizable Node stand-in that supports
// sidebar MaZiqc task statuses (running [2] / waiting [3,5]) and simulated post-typing route drift.
func runGeminiGuardrailScript(t *testing.T, script string, env map[string]any) geminiRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	envJSON, _ := json.Marshal(env)
	sels, _ := json.Marshal(map[string]string{
		"composer":  geminiComposerSel,
		"send":      geminiSendSel,
		"stop":      geminiStopSel,
		"query":     geminiQuerySel,
		"queryText": geminiQueryTextSel,
		"chatMode":  geminiChatModeSel,
		"taskMode":  geminiTaskModeSel,
	})
	src := `
const P = ` + string(envJSON) + `, S = ` + string(sels) + `;
const calls = [];
let href = P.href, draft = "", turns = (P.turns || []).slice();
let runningLeft = P.sidebarRunningLooks || 0;
let waitingIDs = P.sidebarWaiting || [];
let runningIDs = P.sidebarRunning || [];
let now = Date.parse("2026-12-11T00:00:00Z");
Date.now = () => (now += 1000);
const __setTimeout = setTimeout;
globalThis.setTimeout = (fn, ms, ...rest) => __setTimeout(fn, 0, ...rest);
globalThis.window = globalThis;
window.WIZ_global_data = { SNlM0e: "tok" };
const storage = P.storage || {};
globalThis.localStorage = { getItem: k => (k in storage ? storage[k] : null), setItem: (k, v) => { storage[k] = String(v); }, removeItem: k => { delete storage[k]; } };
Object.defineProperty(globalThis, "location", { get: () => { const u = new URL(href); return { href, origin: u.origin, hostname: u.hostname, pathname: u.pathname }; } });
const composer = { focus() {}, get innerText() { return draft || "\n"; } };
globalThis.getSelection = () => ({ removeAllRanges() {}, addRange() {} });
globalThis.document = {
  readyState: "complete", title: "", body: { innerText: "" }, documentElement: { lang: "zh" },
  createRange: () => ({ selectNodeContents() {} }),
  execCommand: c => { if (c === "delete") draft = ""; },
  querySelector: s => {
    if (s === S.composer) return composer;
    if (s === S.stop) return null; // DOM stop button deliberately absent to test MaZiqc double-check
    return null;
  },
  querySelectorAll: s => {
    if (s !== S.query) return [];
    return turns.map(t => ({ innerText: t, querySelectorAll: q => q === S.queryText ? [{ innerText: t }] : [] }));
  },
};
globalThis.fetch = async (url, opts) => {
  const body = decodeURIComponent(String((opts && opts.body) || ""));
  let payload = null;
  if (body.includes("MaZiqc")) {
    calls.push("rpc MaZiqc");
    let ids = [];
    if (body.includes("[3,5]")) {
      ids = waitingIDs;
    } else if (body.includes("[2]")) {
      if (runningLeft > 0) { runningLeft--; ids = runningIDs; }
    }
    payload = [null, null, ids.map(id => ["c_" + id, "Task", null, null, null, [1, 0]])];
  } else if (body.includes("hNvQHb")) {
    payload = [[[["c_x", "r_ok"], null, [[turns[turns.length - 1]]], [], [1, 0]]]];
  }
  const rpcId = body.includes("hNvQHb") ? "hNvQHb" : "MaZiqc";
  const text = ")]}'\n" + JSON.stringify([["wrb.fr", rpcId, JSON.stringify(payload)]]);
  return { status: 200, ok: true, url: String(url), text: async () => text };
};
const page = {
  goto: async u => { calls.push("goto " + u); href = u; },
  waitForLoadState: async () => {},
  waitForSelector: async () => {},
  waitForFunction: async () => {},
  evaluate: async (fn, arg) => (new Function("arg", "return (" + fn.toString() + ")(arg)"))(arg),
  url: () => href,
  title: async () => "",
  click: async (sel) => {
    calls.push("click " + sel);
    if (sel === "loc=css:" + S.send) { calls.push("sent click"); turns.push(draft); draft = ""; return; }
    if (sel === "loc=css:" + S.composer) return;
  },
  press: async (sel, key) => { calls.push("press " + key); },
  keyboard: {
    insertText: async t => {
      calls.push("type");
      draft += t;
      if (P.driftAfterTypeHref) href = P.driftAfterTypeHref;
    },
  },
};
(async () => {
  let v;
  try { v = await (async () => {
` + script + `
  })(); } catch (e) { v = { thrown: String(e && e.message || e) }; }
  console.log(JSON.stringify({ v, calls, storage, turns, draft }));
})();
`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node guardrail script failed: %v\n%s", err, out)
	}
	var run geminiRun
	if err := json.Unmarshal(out, &run); err != nil {
		t.Fatalf("bad node json: %v\n%s", err, out)
	}
	return run
}

// TestGeminiSendDoubleCheckRefusesNeedsAttentionWithoutTyping verifies that when a task is waiting for
// user confirmation ("需要注意" / MaZiqc [3,5]), Send refuses BEFORE typing anything and NEVER auto-clicks
// any confirmation card (preserving PR #137 AlwaysAllowLease).
func TestGeminiSendDoubleCheckRefusesNeedsAttentionWithoutTyping(t *testing.T) {
	const cid = "79c7d8b1b42ae8ad"
	r := runGeminiGuardrailScript(t, geminiSendScript(cid, "follow up"), map[string]any{
		"href":           "https://gemini.google.com/app/" + cid,
		"turns":          []string{"earlier"},
		"sidebarWaiting": []string{cid},
	})
	if r.Value["error"] != "needs attention" {
		t.Fatalf("expected error=needs attention, got %+v (calls=%v)", r.Value, r.Calls)
	}
	if r.called("type") != 0 || r.called("sent ") != 0 {
		t.Fatalf("must not type or send while waiting on confirmation card: calls=%v", r.Calls)
	}

	// Verify Go layer maps "needs attention" to retryable CodeBrowserBusy.
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"error": "needs attention"}), nil
	}}
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	_, err := New(SiteGeminiTasks, fd).Send(context.Background(), cred, provider.SessionRef{ExternalID: cid}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Code != provider.CodeBrowserBusy || !pe.Retryable {
		t.Fatalf("needs attention error = %v, want retryable CodeBrowserBusy", err)
	}
}

// TestGeminiSendDoubleCheckRefusesSidebarRunningWhenStopButtonAbsent verifies that even if the DOM stop
// button is absent/flickering, MaZiqc [2] (running) prevents interrupting an active remote task.
func TestGeminiSendDoubleCheckRefusesSidebarRunningWhenStopButtonAbsent(t *testing.T) {
	const cid = "79c7d8b1b42ae8ad"
	r := runGeminiGuardrailScript(t, geminiSendScript(cid, "follow up"), map[string]any{
		"href":                "https://gemini.google.com/app/" + cid,
		"turns":               []string{"earlier"},
		"sidebarRunning":      []string{cid},
		"sidebarRunningLooks": 100, // stays running past the 10s wait
	})
	if r.Value["error"] != "busy" {
		t.Fatalf("expected error=busy when MaZiqc reports running, got %+v (calls=%v)", r.Value, r.Calls)
	}
	if r.called("type") != 0 || r.called("sent ") != 0 {
		t.Fatalf("must not type or send into a running task: calls=%v", r.Calls)
	}
}

// TestGeminiSendPreSendRouteDriftGuardRefusesAndClearsDraft verifies that if the tab drifts to another
// conversation (e.g. a user's private chat) after typing, the pre-send route guard clears the draft and
// refuses before clicking Send.
func TestGeminiSendPreSendRouteDriftGuardRefusesAndClearsDraft(t *testing.T) {
	const cid = "79c7d8b1b42ae8ad"
	r := runGeminiGuardrailScript(t, geminiSendScript(cid, "follow up"), map[string]any{
		"href":               "https://gemini.google.com/app/" + cid,
		"turns":              []string{"earlier"},
		"driftAfterTypeHref": "https://gemini.google.com/app/private_user_chat_9999",
	})
	if r.Value["error"] != "not sent" || r.Value["cause"] != "conversation drift" {
		t.Fatalf("expected conversation drift refusal, got %+v (calls=%v)", r.Value, r.Calls)
	}
	if r.Draft != "" || r.called("sent ") != 0 {
		t.Fatalf("draft must be cleared and nothing sent on route drift: draft=%q calls=%v", r.Draft, r.Calls)
	}
}
