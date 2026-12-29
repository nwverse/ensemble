package runtime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Fleet runs one Bridge, so one runtime connection, for every account that may be an assistant. Persona takes only a
// connection's own launcher (runtime.hello's "launcher") for an assistant and names no launcher when it starts a
// conversation, so accounts sharing one connection could neither all be picked nor be told apart. An account that is
// switched off, paused or removed is disconnected: nothing more is sent to it.
type Fleet struct {
	opts Options

	mu   sync.Mutex
	keys map[string][]string // by account: the chats that back assistant conversations
	// bridges are the accounts' Bridges, those that only stop what an account that is off left running included.
	bridges map[string]*Bridge
}

// fleetPoll is how often the accounts are read when no event says they changed.
const fleetPoll = 15 * time.Second

// NewFleet takes the options every Bridge gets. AccountID, Launcher and RuntimeID are set for each.
func NewFleet(opts Options) *Fleet {
	if strings.TrimSpace(opts.RuntimeID) == "" {
		opts.RuntimeID = defaultRuntimeID
	}
	return &Fleet{opts: opts, keys: map[string][]string{}, bridges: map[string]*Bridge{}}
}

// Run keeps the connections in step with the accounts until ctx ends.
func (f *Fleet) Run(ctx context.Context) error {
	type member struct {
		cancel context.CancelFunc
		done   chan struct{}
	}
	members, leftovers := map[string]member{}, map[string]member{}
	begin := func(in map[string]member, id string, run func(context.Context, *Bridge)) {
		bctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		b := New(f.memberOptions(id))
		in[id] = member{cancel, done}
		f.mu.Lock()
		f.bridges[id] = b
		f.mu.Unlock()
		go func() {
			defer close(done)
			run(bctx, b)
		}()
	}
	end := func(in map[string]member, id string) {
		m := in[id]
		m.cancel()
		<-m.done
		delete(in, id)
		f.mu.Lock()
		delete(f.bridges, id)
		f.mu.Unlock()
	}
	stop := func(id string) {
		end(members, id)
		f.setKeys(context.WithoutCancel(ctx), id, nil)
	}
	defer func() {
		for _, in := range []map[string]member{members, leftovers} {
			for _, m := range in {
				m.cancel()
			}
			for _, m := range in {
				<-m.done
			}
		}
	}()
	if h, ok := f.opts.Client.(accountOffer); ok {
		h.OnAccountOff(f.accountOff)
		defer h.OnAccountOff(nil)
	}
	events, unsubscribe := f.opts.Client.Subscribe(ctx)
	defer unsubscribe()
	tick := time.NewTicker(fleetPoll)
	defer tick.Stop()
	for {
		if st, err := f.opts.Client.Status(ctx); err == nil {
			want, off := map[string]bool{}, map[string]bool{}
			for _, a := range st.Accounts {
				if !mayAssist(f.opts.Client, a, f.opts.AllAccounts) {
					off[a.AccountID] = a.AssistantChat
					continue
				}
				want[a.AccountID] = true
				if _, on := members[a.AccountID]; on {
					continue
				}
				if _, on := leftovers[a.AccountID]; on {
					end(leftovers, a.AccountID)
				}
				begin(members, a.AccountID, func(ctx context.Context, b *Bridge) { _ = b.Run(ctx) })
			}
			for id := range members {
				if !want[id] {
					stop(id)
				}
			}
			for id := range leftovers {
				if !off[id] {
					end(leftovers, id)
				}
			}
			for id, chat := range off {
				if _, on := leftovers[id]; chat && !on {
					begin(leftovers, id, func(ctx context.Context, b *Bridge) {
						if b.loadPersistedState(ctx) == nil {
							b.stopLeftovers(ctx)
						}
					})
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-events:
			if !ok {
				events = nil
			}
		case <-tick.C:
		}
	}
}

// DeleteSaved deletes the file of one account's conversations next to statePath, while no Fleet does it. The file that all
// accounts once shared is left alone.
func DeleteSaved(statePath string) func(accountID string) {
	return func(accountID string) {
		if statePath != "" {
			_ = os.Remove(NewFleet(Options{StatePath: statePath}).memberOptions(accountID).StatePath)
		}
	}
}

func (f *Fleet) memberOptions(accountID string) Options {
	o := f.opts
	o.AccountID, o.Launcher = accountID, ""
	o.RuntimeID = f.opts.RuntimeID + "-" + badLauncherCharsRe.ReplaceAllString(accountID, "-")
	if o.StatePath != "" {
		o.sharedStatePath = o.StatePath
		o.StatePath = filepath.Join(filepath.Dir(o.StatePath), "runtime-state-"+badLauncherCharsRe.ReplaceAllString(accountID, "-")+".json")
	}
	o.setSessions = func(ctx context.Context, keys []string) { f.setKeys(ctx, accountID, keys) }
	return o
}

// setKeys keeps the club's list of backing chats whole: each Bridge knows only its own account's.
func (f *Fleet) setKeys(ctx context.Context, accountID string, keys []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(keys) == 0 {
		delete(f.keys, accountID)
	} else {
		f.keys[accountID] = slices.Clone(keys)
	}
	var all []string
	for _, k := range f.keys {
		all = append(all, k...)
	}
	_ = f.opts.Client.SetAssistantSessions(ctx, all)
}
