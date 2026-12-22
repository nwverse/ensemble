package browser

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestIdleTabReclamationAndGuards(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	var closedSlots []string
	busy := false
	failErr := ""
	drv := &fakeDriver{
		name: "persona-hub",
		answer: func(req RunRequest) (RunResult, error) {
			if strings.Contains(req.Script, "tabClosed: true") {
				closedSlots = append(closedSlots, req.Slot)
				return hubOutput(t, map[string]any{"tabClosed": true}), nil
			}
			if strings.Contains(req.Script, "bringToFront") {
				return hubOutput(t, map[string]any{"opened": true}), nil
			}
			if failErr != "" {
				return hubOutput(t, map[string]any{"error": failErr}), nil
			}
			return hubOutput(t, map[string]any{
				"email":    "alpha@example.com",
				"name":     "Alpha",
				"tasks":    1,
				"authUser": 0,
				"busy":     busy,
			}), nil
		},
	}

	a := New(SiteGeminiTasks, drv)
	a.SetTabRecycle(TabRecycle{Runs: 60, Age: 15 * time.Minute, Idle: 90 * time.Second, MaxResident: 2})
	a.tabs.now = func() time.Time { return now }

	idx0 := 0
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "alpha@example.com", AuthUser: &idx0})

	// 1. Healthy read marks slot open and eligible once idle expires.
	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	idle := a.IdleTabs(now)
	if len(idle) != 1 || !now.Before(idle[0].IdleExpiry) {
		t.Fatalf("freshly used tab IdleTabs = %+v, want 1 non-expired tab", idle)
	}

	// 2. OpenForUser pins the tab for human interaction on Live Screen; IdleTabs skips it until a healthy read.
	if err := a.OpenForUser(ctx, cred); err != nil {
		t.Fatalf("OpenForUser: %v", err)
	}
	now = now.Add(5 * time.Minute)
	if got := a.IdleTabs(now); len(got) != 0 {
		t.Fatalf("pinned OpenForUser tab exposed in IdleTabs: %+v", got)
	}

	// 3. A busy Gemini tab (writing an answer) is never exposed for idle close.
	busy = true
	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatalf("Verify busy: %v", err)
	}
	now = now.Add(5 * time.Minute)
	if got := a.IdleTabs(now); len(got) != 0 {
		t.Fatalf("busy tab exposed in IdleTabs: %+v", got)
	}

	// 4. A failed read (e.g. auth / human check) keeps the tab open for user recovery.
	busy = false
	failErr = "human check"
	_, _ = a.Verify(ctx, cred)
	now = now.Add(5 * time.Minute)
	if got := a.IdleTabs(now); len(got) != 0 {
		t.Fatalf("failed human-check tab exposed in IdleTabs: %+v", got)
	}

	// 5. A healthy read clears reload, but not a user-owned Live Screen pin.
	failErr = ""
	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatalf("Verify recovered owner: %v", err)
	}
	if got := a.IdleTabs(now.Add(2 * time.Minute)); len(got) != 0 {
		t.Fatalf("owner tab offered after recovery: %+v", got)
	}
	// An independent, automation-owned slot remains eligible for routine expiration.
	ownerCred := cred
	cred = EncodeCredential(Credential{MachineID: "mac-automation", Backend: "ego"})
	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatalf("Verify recovered: %v", err)
	}
	now = now.Add(2 * time.Minute)
	idle = a.IdleTabs(now)
	if len(idle) != 1 || now.Before(idle[0].IdleExpiry) {
		t.Fatalf("expired tab IdleTabs = %+v, want 1 expired tab", idle)
	}
	if !a.CloseIdleTab(ctx, idle[0].Key) || len(closedSlots) != 1 {
		t.Fatalf("CloseIdleTab failed, closedSlots=%v", closedSlots)
	}
	if got := a.IdleTabs(now); len(got) != 0 {
		t.Fatalf("closed tab still listed in IdleTabs: %+v", got)
	}

	// 6. ForgetCredential prunes adapter metadata cleanly.
	a.ForgetCredential(cred)
	a.ForgetCredential(ownerCred)
	a.authUserMu.Lock()
	auLen := len(a.authUsers)
	a.authUserMu.Unlock()
	if auLen != 0 {
		t.Fatalf("ForgetCredential left %d authUsers entries", auLen)
	}
}

func TestHeadTailBufferCapsLargeOutputAndPreservesResultMark(t *testing.T) {
	buf := newHeadTailBuffer(maxDriverOutputBytes)
	noise := strings.Repeat("console noise line 0123456789abcdef\n", 120_000) // ~4.3 MB
	_, _ = buf.Write([]byte(noise))
	wantLine := egoResultMark + `{"value":{"ok":true}}` + "\n"
	_, _ = buf.Write([]byte(wantLine))

	got := buf.String()
	if len(got) > maxDriverOutputBytes+64 {
		t.Fatalf("capped output size = %d, want <= %d", len(got), maxDriverOutputBytes+64)
	}
	if !strings.HasSuffix(got, wantLine) {
		t.Fatalf("result marker lost at tail of capped buffer")
	}
}

func TestDuetMainClearsResourceTimings(t *testing.T) {
	script := `
let cleared = 0;
globalThis.performance = {
  getEntriesByType: () => [
    { name: "https://claude.ai/v1/code/aibo/channels/chan_aibo/tasks?limit=200" },
  ],
  clearResourceTimings: () => { cleared++; },
};
` + duetPrelude + `
const main = await __duetMain();
return { main, cleared };
`
	r := runTabScript(t, script, "https://claude.ai/duet", "complete", map[string]string{
		"/v1/code/channels/chan_aibo": `{"channel":{"id":"chan_aibo","template":"aibo","name":"Aibo"}}`,
	})
	if string(r.Value) != `{"main":"chan_aibo","cleared":1}` {
		t.Fatalf("got %s, want cleared=1", r.Value)
	}
}

var _ provider.IdleTabCloser = (*Adapter)(nil)
