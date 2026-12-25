package runtime

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
)

// Fleet runs one Bridge, so one runtime connection, for every account that may be an assistant. Persona takes only a
// connection's own launcher (runtime.hello's "launcher") for an assistant and names no launcher when it starts a
// conversation, so accounts sharing one connection could neither all be picked nor be told apart. An account that is
// switched off, paused or removed is disconnected: nothing more is sent to it.
type Fleet struct {
	opts Options

	mu   sync.Mutex
	keys map[string][]string // by account: the chats that back assistant conversations
}

// fleetPoll is how often the accounts are read when no event says they changed.
const fleetPoll = 15 * time.Second

// NewFleet takes the options every Bridge gets. AccountID, Launcher and RuntimeID are set for each.
func NewFleet(opts Options) *Fleet {
	if strings.TrimSpace(opts.RuntimeID) == "" {
		opts.RuntimeID = defaultRuntimeID
	}
	return &Fleet{opts: opts, keys: map[string][]string{}}
}

// Run keeps the connections in step with the accounts until ctx ends.
func (f *Fleet) Run(ctx context.Context) error {
	type member struct {
		cancel context.CancelFunc
		done   chan struct{}
	}
	members := map[string]member{}
	stop := func(id string) {
		m := members[id]
		m.cancel()
		<-m.done
		delete(members, id)
		f.setKeys(context.WithoutCancel(ctx), id, nil)
	}
	defer func() {
		for _, m := range members {
			m.cancel()
		}
		for _, m := range members {
			<-m.done
		}
	}()
	events, unsubscribe := f.opts.Client.Subscribe(ctx)
	defer unsubscribe()
	tick := time.NewTicker(fleetPoll)
	defer tick.Stop()
	for {
		if st, err := f.opts.Client.Status(ctx); err == nil {
			want := map[string]bool{}
			for _, a := range st.Accounts {
				if a.Status == protocol.AccountPaused || !f.opts.AllAccounts && !a.AssistantBackend {
					continue
				}
				want[a.AccountID] = true
				if _, on := members[a.AccountID]; on {
					continue
				}
				bctx, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				b := New(f.memberOptions(a.AccountID))
				members[a.AccountID] = member{cancel, done}
				go func() {
					defer close(done)
					_ = b.Run(bctx)
				}()
			}
			for id := range members {
				if !want[id] {
					stop(id)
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
