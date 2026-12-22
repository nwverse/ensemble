package browser

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// The reaper collects ResidentTabs before waiting for the machine gate.
// Deliver those same work items after foreground activity, without sleeps.
func TestQueuedCleanupForegroundHandoff(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	var queued provider.ResidentTab
	var closes, opens int
	var ownedSlot string
	live, open := false, false
	d := &fakeDriver{answer: func(r RunRequest) (RunResult, error) {
		if r.Script == closeIdleTabScript {
			if r.Slot != ownedSlot || live || !open {
				t.Fatalf("unsafe close of %q during foreground=%v", r.Slot, live)
			}
			open = false
			closes++
			return hubOutput(t, map[string]any{"tabClosed": true}), nil
		}
		if r.ProfileID == "owned" {
			if ownedSlot == "" {
				ownedSlot = r.Slot
			}
			if !open {
				open = true
				opens++
			}
			if ownedSlot != r.Slot {
				t.Fatal("unexpected slot rotation")
			}
			if live {
				// A simulated relay holds a real adapter lease while the queued close runs.
				if queued.Closer.CloseIdleTab(ctx, queued.Key) {
					t.Fatal("in-flight close")
				}
			}
		}
		return hubOutput(t, map[string]any{"busy": live, "opened": strings.Contains(r.Script, "bringToFront")}), nil
	}}
	a := New(SiteGeminiTasks, d)
	a.SetTabRecycle(TabRecycle{Idle: 30 * time.Second})
	a.tabs.now = func() time.Time { return now }
	credential := func(profile string) string {
		return EncodeCredential(Credential{MachineID: "fixture", Backend: "ego", ProfileID: profile})
	}
	owned, manual := credential("owned"), credential("manual")
	if err := a.OpenForUser(ctx, manual); err != nil {
		t.Fatal(err)
	}
	read := func() {
		t.Helper()
		if err := a.run(ctx, owned, "return {busy: fixtureBusy}", &struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	due := func() provider.ResidentTab {
		t.Helper()
		now = now.Add(30 * time.Second)
		rows := a.IdleTabs(now)
		if len(rows) != 1 || rows[0].IdleExpiry.After(now) {
			t.Fatalf("expected only owned page due: %+v", rows)
		}
		return rows[0]
	}
	read()
	queued = due()
	live = true
	read()
	if queued.Closer.CloseIdleTab(ctx, queued.Key) || len(a.IdleTabs(now)) != 0 || closes != 0 {
		t.Fatal("protected page was eligible")
	}
	live = false
	read()
	if queued.Closer.CloseIdleTab(ctx, queued.Key) {
		t.Fatal("stale queued close skipped the new idle interval")
	}
	rows := a.IdleTabs(now)
	if len(rows) != 1 || !rows[0].IdleExpiry.Equal(now.Add(30*time.Second)) {
		t.Fatalf("lost fresh idle deadline: %+v", rows)
	}
	fresh := due()
	if !fresh.Closer.CloseIdleTab(ctx, fresh.Key) || fresh.Closer.CloseIdleTab(ctx, fresh.Key) || closes != 1 || opens != 1 || len(a.IdleTabs(now)) != 0 {
		t.Fatal("expected exactly one owned close")
	}
	// Rebinding the same slot must not revive the old cleanup or inherit a pin.
	if err := a.OpenForUser(ctx, owned); err != nil {
		t.Fatal(err)
	}
	if len(a.IdleTabs(now)) != 0 {
		t.Fatal("owner pin lost")
	}
	a.ForgetCredential(owned)
	read()
	if fresh.Closer.CloseIdleTab(ctx, fresh.Key) {
		t.Fatal("old cleanup crossed credential lifetime")
	}
	next := due()
	if !next.Closer.CloseIdleTab(ctx, next.Key) || closes != 2 || opens != 2 || len(d.gotReqs) != 8 || len(a.IdleTabs(now)) != 0 {
		t.Fatal("replacement page not independently reclaimable")
	}
}
