package extension

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The button shows only for a confirmed Muse computer that is offline, and a press reads the account once, sending
// nothing. A computer that came back meanwhile is left alone.
func TestMuseWake(t *testing.T) {
	for _, p := range []string{providerMuse, grokBot} {
		t.Run(p, func(t *testing.T) {
			ctx := t.Context()
			fake := &termBoxProvider{quotaTestProvider: quotaTestProvider{name: p}, box: provider.BoxState{State: "running"}}
			club := core.New(core.Options{Registry: provider.NewRegistry(fake), FollowUps: []time.Duration{}, WatchLimit: -1})
			dir := t.TempDir()
			h := exttest.StartWith(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), func(params *wire.InitializeParams) {
				params.Extension.DataDir = dir
				params.Hub.Scopes = []string{"machines.read"}
			})
			sp, err := club.Space(ctx, core.DefaultSpace)
			if err != nil {
				t.Fatal(err)
			}
			acct, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: p, Credential: "fixture-only"})
			if err != nil {
				t.Fatal(err)
			}
			s := store.Session{AccountID: acct.AccountID, Provider: p, ExternalID: "main", Title: "Main", Kind: protocol.KindTask}
			s.SessionKey = core.SessionKey(p, acct.AccountID, s.ExternalID)
			if _, err = sp.Store().UpsertSessions(ctx, []store.Session{s}, 1); err != nil {
				t.Fatal(err)
			}
			mid := taskMachineID(acct, s)
			var state atomic.Pointer[machineStatusResult]
			set := func(st machineStatusResult) { st.MachineID = mid; state.Store(&st) }
			h.Answer(methodMachinesStatus, func(json.RawMessage) (any, error) { return *state.Load(), nil })
			page := pageState{Page: pageCloud, Account: acct.AccountID, CloudSession: s.SessionKey}
			for _, tc := range []struct {
				name string
				st   machineStatusResult
				want bool
			}{
				{"offline", machineStatusResult{Exists: true}, p == providerMuse},
				{"online", machineStatusResult{Exists: true, Online: true, NodeOnline: true}, false},
				{"awaits confirmation", machineStatusResult{Exists: true, Pending: true}, false},
				{"unpaired", machineStatusResult{}, false},
			} {
				set(tc.st)
				if got := strings.Contains(cloudJSON(t, render(t, h, page)), actMuseWake); got != tc.want {
					t.Errorf("%s: button %v, want %v", tc.name, got, tc.want)
				}
			}
			syncedAt := func() int64 {
				a, ok, err := sp.Store().Account(ctx, acct.AccountID)
				if err != nil || !ok {
					t.Fatal("account", err)
				}
				return a.LastSyncedAt
			}
			long := int64(1)
			if err := sp.Store().UpdateAccount(ctx, acct.AccountID, store.AccountPatch{LastSyncedAt: &long}, 1); err != nil {
				t.Fatal(err)
			}
			set(machineStatusResult{Exists: true, Online: true, NodeOnline: true})
			act(t, h, page, actMuseWake, nil)
			if syncedAt() != long {
				t.Fatal("read an account whose computer is online")
			}
			set(machineStatusResult{Exists: true})
			if r := act(t, h, page, actMuseWake, nil); r.Toast == "" {
				t.Fatal("no answer")
			}
			if (syncedAt() != long) != (p == providerMuse) {
				t.Fatalf("read the account: %v", syncedAt() != long)
			}
			if len(fake.sentText) != 0 {
				t.Error("unexpected chat")
			}
		})
	}
}
