package extension

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	linkUp       = machineStatusResult{Exists: true, Online: true, NodeOnline: true}
	linkNodeDown = machineStatusResult{Exists: true, Online: true}
	linkDown     = machineStatusResult{Exists: true}
	linkPending  = machineStatusResult{Exists: true, Pending: true, Online: true, NodeOnline: true}
	linkGone     = machineStatusResult{}
)

func TestObserveLink(t *testing.T) {
	const step = 30 * time.Second
	for _, tc := range []struct {
		name  string
		reads []machineStatusResult
		seen  string
		gap   time.Duration
	}{
		{"first pairing is no change", []machineStatusResult{linkGone, linkPending, linkUp}, watchUp, 0},
		{"first pairing before the node is ready", []machineStatusResult{linkGone, linkPending, linkNodeDown, linkDown, linkUp}, watchUp, 0},
		{"first pairing, then interrupted", []machineStatusResult{linkPending, linkUp, linkDown, linkUp}, watchUp, step},
		{"steady", []machineStatusResult{linkUp, linkUp}, watchUp, 0},
		{"interrupted", []machineStatusResult{linkUp, linkDown, linkDown}, watchDown, 0},
		{"recovered", []machineStatusResult{linkUp, linkDown, linkDown, linkUp, linkUp}, watchUp, 2 * step},
		{"opened while down", []machineStatusResult{linkDown, linkUp}, watchUp, step},
		{"link back before the node", []machineStatusResult{linkUp, linkDown, linkNodeDown, linkUp}, watchUp, 2 * step},
		{"node alone hangs", []machineStatusResult{linkUp, linkNodeDown}, watchDown, 0},
		{"error while online", []machineStatusResult{linkUp, {Exists: true, Online: true, NodeOnline: true, Error: "x"}}, watchDown, 0},
		{"down again forgets the last recovery", []machineStatusResult{linkDown, linkUp, linkDown}, watchDown, 0},
		{"removed", []machineStatusResult{linkUp, linkGone}, watchRecheck, 0},
		{"removed while down", []machineStatusResult{linkUp, linkDown, linkGone}, watchRecheck, 0},
		{"registered anew", []machineStatusResult{linkUp, linkGone, linkPending, linkUp}, watchRecheck, 0},
		{"waiting for confirmation again", []machineStatusResult{linkDown, linkPending, linkUp}, watchRecheck, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var st pageState
			now := time.UnixMilli(1_700_000_000_000)
			for _, m := range tc.reads {
				st.observeLink(m, now)
				now = now.Add(step)
			}
			if st.WatchSeen != tc.seen || st.WatchGapMs != tc.gap.Milliseconds() {
				t.Fatalf("seen %q gap %dms, want %q %s", st.WatchSeen, st.WatchGapMs, tc.seen, tc.gap)
			}
		})
	}
	// A clock that went back never yields a negative or absent duration.
	st := pageState{WatchSeen: watchDown, WatchSinceMs: 2000}
	if st.observeLink(linkUp, time.UnixMilli(1000)); st.WatchGapMs != 1 {
		t.Fatalf("gap = %d", st.WatchGapMs)
	}
}

func TestGapText(t *testing.T) {
	for ms, want := range map[int64]string{1: "1 秒", 59_000: "59 秒", 59_001: "1 分 0 秒", 200_000: "3 分 20 秒", 3_725_000: "1 小时 2 分"} {
		if got := gapText(lang("zh-Hans"), ms); got != want {
			t.Errorf("%d: %q, want %q", ms, got, want)
		}
	}
}

// The watch page against a scripted hub: every refresh sends back the state the page returned, as Persona does.
func TestWatchPageRecovery(t *testing.T) {
	for _, p := range []string{grokBot, providerMuse, cursorcloud.Name} {
		t.Run(p, func(t *testing.T) {
			ctx := t.Context()
			fake := &termBoxProvider{quotaTestProvider: quotaTestProvider{name: p}, box: provider.BoxState{State: "running"}}
			club := core.New(core.Options{Registry: provider.NewRegistry(fake), FollowUps: []time.Duration{}, WatchLimit: -1})
			dir := t.TempDir()
			h := exttest.StartWith(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), func(params *wire.InitializeParams) {
				params.Extension.DataDir = dir
				params.Hub.ExtensionPoints = map[string]int{pointTerminalSession: 1}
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
			s := store.Session{AccountID: acct.AccountID, Provider: p, ExternalID: "bc-11111111-1111-4111-8111-111111111111", Title: "My task", Kind: protocol.KindTask}
			s.SessionKey = core.SessionKey(p, acct.AccountID, s.ExternalID)
			if _, err = sp.Store().UpsertSessions(ctx, []store.Session{s}, 1); err != nil {
				t.Fatal(err)
			}
			mid := taskMachineID(acct, s)
			h.Answer(methodMachinesPairLink, func(json.RawMessage) (any, error) {
				t.Error("the watch page asked for a pairing")
				return nil, errors.New("denied")
			})
			reads, polls := 0, 0
			poll := func(st pageState, m machineStatusResult, fail bool) (pageState, string) {
				t.Helper()
				polls++
				h.Answer(methodMachinesStatus, func(json.RawMessage) (any, error) {
					reads++
					if fail {
						return nil, errors.New("private-detail")
					}
					m.MachineID = mid
					return m, nil
				})
				v := render(t, h, st)
				data := cloudJSON(t, v)
				if v.RefreshAfter != 30 || strings.Contains(data, "persona://terminal/") || strings.Contains(data, "copy_machine_id") {
					t.Fatalf("watch page must only watch: %s", data)
				}
				var next pageState
				if err := json.Unmarshal([]byte(v.State), &next); err != nil {
					t.Fatal(err)
				}
				return next, data
			}
			want := func(data, text string, shown bool) {
				t.Helper()
				if strings.Contains(data, text) != shown {
					t.Fatalf("%q shown = %v, want %v: %s", text, !shown, shown, data)
				}
			}
			start := pageState{Page: pageCloud, Account: acct.AccountID, CloudSession: s.SessionKey, WatchMachine: true}

			st, data := poll(start, linkUp, false)
			want(data, "断线与恢复", false)
			st, data = poll(st, linkDown, false)
			want(data, "等待恢复", true)
			want(data, "在供应商处恢复原机后，等待", true)
			st.WatchSinceMs -= 200_000 // the interruption began 200 s earlier
			since := st.WatchSinceMs
			st, data = poll(st, linkUp, true)
			want(data, "无法核实", true)
			want(data, "等待恢复", true)
			want(data, "已恢复", false)
			if st.WatchSinceMs != since {
				t.Fatal("a failed read changed the record")
			}
			st, data = poll(st, linkNodeDown, false)
			want(data, "终端未就绪", true)
			want(data, "在供应商处恢复原机后，等待", false)
			want(data, "等待恢复", true)
			st, data = poll(st, linkUp, false)
			want(data, "已恢复 · 约 3 分 2", true)
			st, data = poll(st, linkUp, false)
			want(data, "已恢复", true)

			st, data = poll(st, linkGone, false)
			want(data, "登记有变化", true)
			for _, m := range []machineStatusResult{linkPending, {Exists: true, Pending: true}, linkDown} {
				st, data = poll(st, m, false)
				want(data, "登记有变化", true)
				for _, advice := range []string{"完成 Persona Link 配对", "更新原配对", "页确认", "重连 Persona Link 后刷新"} {
					want(data, advice, false)
				}
			}
			st, data = poll(st, linkUp, false)
			want(data, "登记有变化", true)
			want(data, "已恢复", false)

			// The task page keeps no history, and the watch page it opens starts over.
			task := start
			task.WatchMachine = false
			h.Answer(methodMachinesStatus, func(json.RawMessage) (any, error) {
				return machineStatusResult{MachineID: mid, Exists: true}, nil
			})
			v := render(t, h, task)
			want(cloudJSON(t, v), "断线与恢复", false)
			want(cloudJSON(t, v), "watch_seen", false)
			var reopened pageState
			for _, sec := range v.Sections {
				for _, c := range sec.Items {
					if c.Action != nil && c.Action.Push != nil {
						var next pageState
						if json.Unmarshal([]byte(c.Action.Push.State), &next) == nil && next.WatchMachine {
							reopened = next
						}
					}
				}
			}
			if reopened != start {
				t.Fatalf("the watch button opens %+v, want %+v", reopened, start)
			}
			_, data = poll(reopened, linkUp, false)
			want(data, "断线与恢复", false)
			if reads != polls {
				t.Errorf("%d hub reads for %d refreshes", reads, polls)
			}
			if len(fake.sentText) != 0 {
				t.Error("watching sent a message")
			}
		})
	}
}
