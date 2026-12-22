package browser

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// A page kept open for an approval, a sign-in or a running turn stays protected on every later read that still sees
// that state, not only on the first one: those reads no longer carry recycleScript, which is where the page itself
// turns the state into busy.
func TestProtectedPageStaysOpenAcrossReads(t *testing.T) {
	for name, state := range map[string]map[string]any{
		"approval card":  {"card": map[string]any{"fingerprint": "f"}},
		"pending action": {"pendingAction": map[string]any{"id": "p"}},
		"needs approval": {"needsApproval": true},
		"signed out":     {"signedOut": true},
		"not signed in":  {"signedIn": false},
		"live turn":      {"live": true},
		"waiting":        {"status": "waiting"},
	} {
		for _, send := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				cred := EncodeCredential(Credential{MachineID: "fixture", Backend: "ego"})
				answer, closes := state, 0
				a := New(SiteChatGPTCodex, &fakeDriver{answer: func(r RunRequest) (RunResult, error) {
					if r.Script == closeIdleTabScript {
						closes++
						return hubOutput(t, map[string]any{"tabClosed": true}), nil
					}
					return hubOutput(t, answer), nil
				}})
				a.SetTabIdle(0)
				var out struct{}
				for i := range 3 {
					var err error
					if send {
						err = a.runSend(ctx, cred, "fixture", &out)
					} else {
						err = a.run(ctx, cred, "fixture", &out)
					}
					if err != nil {
						t.Fatal(err)
					}
					if n := len(a.IdleTabs(time.Now().Add(time.Hour))); n != 0 {
						t.Fatalf("run %d exposed the protected page to the reaper", i+1)
					}
				}
				// Once a read no longer sees the state the page is reclaimable again.
				answer = map[string]any{"card": nil, "live": false, "signedIn": true, "status": "idle"}
				if err := a.run(ctx, cred, "fixture", &out); err != nil {
					t.Fatal(err)
				}
				tabs := a.IdleTabs(time.Now().Add(time.Hour))
				if len(tabs) != 1 || !tabs[0].Closer.CloseIdleTab(ctx, tabs[0].Key) || closes != 1 {
					t.Fatalf("settled page not reclaimed: %+v closes=%d", tabs, closes)
				}
			})
		}
	}
}

// A send whose page then waits for the owner's approval is not closed by its own saved receipt either.
func TestCheckpointKeepsApprovalPage(t *testing.T) {
	ctx := provider.WithBrowserCheckpoint(context.Background())
	cred := EncodeCredential(Credential{MachineID: "fixture", Backend: "ego"})
	a := New(SiteChatGPTCodex, &fakeDriver{answer: func(r RunRequest) (RunResult, error) {
		if r.Script == closeIdleTabScript {
			t.Fatal("closed a page waiting for approval")
		}
		return hubOutput(t, map[string]any{"card": map[string]any{"fingerprint": "f"}}), nil
	}})
	a.SetTabIdle(0)
	var out struct{}
	if err := a.runSend(ctx, cred, "fixture", &out); err != nil {
		t.Fatal(err)
	}
	a.CloseAfterCheckpoint(ctx, cred)
}
