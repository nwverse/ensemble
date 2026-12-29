// Package core is club itself, behind both shells: spaces, accounts, one sync round, the outbox, read state, search
// and change events. Both the Persona extension shell and the serve shell call it through Club.Call, so they answer
// the same protocol by construction.
package core

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/ensemble/internal/mempressure"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// DefaultFollowUps are when a sent message's session is synced again, and an unconfirmed send asked about.
var DefaultFollowUps = []time.Duration{4 * time.Second, 15 * time.Second, 45 * time.Second}

// Options configure a Club.
type Options struct {
	StandaloneLifecycle bool
	// Version is the program's version, reported by club.info.
	Version string
	// Registry holds the provider adapters (required).
	Registry *provider.Registry
	// OpenSpace opens a space's store and vault; nil keeps every space in memory.
	OpenSpace func(name string) (store.Store, vault.Vault, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// FollowUps are the follow-up delays; nil is DefaultFollowUps, an empty non-nil slice turns them off.
	FollowUps []time.Duration
	// Log receives operational messages (never credentials or message text); nil discards them.
	Log *slog.Logger
	// PollInterval is how often every open space's accounts are synced; 0 turns polling off (sync then happens on
	// pairing, on club.accounts.sync and after sends).
	PollInterval time.Duration
	// NoRecovery opens spaces without recovering their outboxes (claimed sends become unconfirmed, pending ones go
	// out): for a tool that opens a data directory offline (an import) and must never send. The next owner recovers.
	NoRecovery bool
	// WatchLimit is how long a provider's push stays open after a send; 0 is DefaultWatchLimit, negative turns
	// watching off.
	WatchLimit time.Duration
	// BrowserSyncStagger is the minimum quiet gap between background syncs of different browser-backed accounts
	// sharing the same computer's browser; 0 uses DefaultBrowserSyncStagger, negative turns staggering off
	// (per-machine browser serialization still applies).
	BrowserSyncStagger time.Duration
	// AsyncInitialSyncDelay is the quiet delay before asynchronous post-pairing background syncs start; 0 uses
	// DefaultAsyncInitialSyncDelay, negative starts immediately.
	AsyncInitialSyncDelay time.Duration
	// BrowserPollInterval is how often browser-backed accounts are synced in the background, apart from PollInterval
	// (which then covers the pure-API accounts only); 0 is off (#102's default): a browser account is then read only
	// on demand (pairing, club.accounts.sync, after sends, lazy session refresh) and its reverse-MCP callbacks.
	// SetBrowserPollInterval changes it live.
	BrowserPollInterval time.Duration
	// MemoryPressure reads how short of memory this computer is (mempressure.Host) for the adaptive refresh policy; nil
	// when it is not this computer's browsers that accounts use. LocalMachines are the machine ids of the browsers that
	// do run on this computer: together one computer, whatever their backends. Any other machine's pressure is unknown.
	MemoryPressure func() (mempressure.Reading, error)
	LocalMachines  []string
	// LazySyncCooldown is how long after a session was read that opening it again does not trigger another
	// background refresh (RefreshSession); 0 is DefaultLazySyncCooldown, negative turns lazy session sync off
	// (SetLazySessionSync changes that live).
	LazySyncCooldown time.Duration
	// ReapInterval is how often idle browser tabs are reclaimed, whatever the poll intervals (polling off included);
	// 0 is DefaultReapInterval, negative turns the background reaper off.
	ReapInterval time.Duration
	// OnClose runs once, at the end of the first Close, when nothing the club runs is left: a shell releases there
	// what OpenSpace opened (a data directory). A later or concurrent Close returns after it.
	OnClose func()
}

// DefaultWatchLimit is how long a provider's push stays open after a send, at most.
const DefaultWatchLimit = 90 * time.Second

// MinPollInterval is the shortest poll interval a shell should configure.
const MinPollInterval = 15 * time.Second

// DefaultPollInterval is the poll interval of both shells unless told otherwise.
const DefaultPollInterval = 60 * time.Second

// Club is one club: its spaces and their events.
type Club struct {
	lifecycleMu  sync.Mutex
	lifecycle    string
	opts         Options
	events       broker
	browserGates *browserGates
	budget       *browserBudget
	ctx          context.Context
	stop         context.CancelFunc
	// unreadSync is the UnreadSync in force (SetUnreadSync), "" for the default.
	unreadSync atomic.Value
	// sendFailed is SetSendFailed's function, nil for none.
	sendFailed atomic.Pointer[func(space string, row store.Outbox)]
	// browserPoll is the browser poll interval in force (nanoseconds, 0 off); lazyOff turns lazy session sync off;
	// mcpPaired is SetMCPPaired's function, nil for none (sync_policy.go).
	browserPoll atomic.Int64
	lazyOff     atomic.Bool
	mcpPaired   atomic.Pointer[func(ctx context.Context, accountID string) bool]
	// actionPolicy is SetActionPolicy's owner opt-ins for in-page confirmation cards, nil for the default (all off).
	actionPolicy atomic.Pointer[ActionPolicy]

	mu      sync.Mutex
	spaces  map[string]*Space
	timers  map[*time.Timer]struct{}
	closed  bool
	wg      sync.WaitGroup
	onClose sync.Once
}

// New is a club.
func New(opts Options) *Club {
	if opts.Registry == nil {
		opts.Registry = provider.NewRegistry()
	}
	if opts.OpenSpace == nil {
		opts.OpenSpace = func(string) (store.Store, vault.Vault, error) { return store.NewMemory(), vault.NewMemory(), nil }
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.FollowUps == nil {
		opts.FollowUps = DefaultFollowUps
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	if opts.WatchLimit == 0 {
		opts.WatchLimit = DefaultWatchLimit
	}
	stagger := opts.BrowserSyncStagger
	if stagger == 0 {
		stagger = DefaultBrowserSyncStagger
	} else if stagger < 0 {
		stagger = 0
	}
	if opts.AsyncInitialSyncDelay == 0 {
		opts.AsyncInitialSyncDelay = DefaultAsyncInitialSyncDelay
	}
	if opts.LazySyncCooldown == 0 {
		opts.LazySyncCooldown = DefaultLazySyncCooldown
	}
	if opts.ReapInterval == 0 {
		opts.ReapInterval = DefaultReapInterval
	}
	ctx, stop := context.WithCancel(context.Background())
	c := &Club{
		opts:         opts,
		browserGates: newBrowserGates(stagger, nil),
		ctx:          ctx,
		stop:         stop,
		spaces:       map[string]*Space{},
		timers:       map[*time.Timer]struct{}{},
	}
	c.budget = newBrowserBudget(c)
	c.SetBrowserPollInterval(opts.BrowserPollInterval)
	c.lazyOff.Store(opts.LazySyncCooldown < 0)
	return c
}

func (c *Club) asyncInitialSyncDelay() time.Duration {
	if c.opts.AsyncInitialSyncDelay < 0 {
		return 0
	}
	return c.opts.AsyncInitialSyncDelay
}

// Registry is the club's providers.
func (c *Club) Registry() *provider.Registry { return c.opts.Registry }

func (c *Club) now() int64 { return c.opts.Now().UnixMilli() }

// Now is the club's clock (Options.Now), for what is written relative to it ("3 minutes ago").
func (c *Club) Now() time.Time { return c.opts.Now() }

// Info is club.info's answer.
func (c *Club) Info() protocol.ClubInfo {
	return protocol.ClubInfo{Version: c.opts.Version, ProtocolVersion: protocol.Version,
		Providers: c.opts.Registry.List(), Browser: c.opts.Registry.HasBrowser()}
}

// Space opens a space (once; later calls get the same one). Opening recovers its outbox: sends claimed before a
// restart become unconfirmed and are never sent again.
func (c *Club) Space(ctx context.Context, name string) (*Space, error) {
	if !ValidSpace(name) {
		return nil, protocol.Invalid(fmt.Sprintf("invalid space name %q", name))
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("club is closed")
	}
	if s := c.spaces[name]; s != nil {
		c.mu.Unlock()
		return s, nil
	}
	st, v, err := c.opts.OpenSpace(name)
	if err != nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("open space %s: %w", name, err)
	}
	if name == DefaultSpace && c.opts.StandaloneLifecycle {
		raw, _, e := st.Setting(ctx, lifecycleSetting)
		if e != nil {
			c.mu.Unlock()
			return nil, e
		}
		if e = c.ApplyBrowserLifecycle(raw); e != nil {
			c.mu.Unlock()
			return nil, e
		}
	}
	s := newSpace(name, c, st, v)
	c.spaces[name] = s
	c.mu.Unlock()
	if !s.refreshLocked() {
		c.loadRefreshPolicy(ctx, st)
	}
	if !c.opts.NoRecovery {
		if err := s.recover(ctx); err != nil {
			c.opts.Log.Warn("outbox recovery failed", "space", name, "err", err)
		}
	}
	// Always: with every poll off the loop still reclaims idle browser tabs opened on demand (#102).
	c.goTracked(func() { s.poll(c.ctx, c.opts.PollInterval) })
	// The sibling entries a newer version adds to logins paired before: without waiting for the login's next sync,
	// which for a browser account (no background poll by default) may be a long while.
	c.goTracked(func() { s.ensureAllSiblings(c.ctx) })
	return s, nil
}

// goTracked runs f in the background; Close waits for it. f must return once the club's context ends.
func (c *Club) goTracked(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		f()
	}()
}

// Subscribe receives a space's change events ("" for every space).
func (c *Club) Subscribe(space string) *Subscription { return c.events.subscribe(space) }

func (c *Club) publish(e Event) { c.events.publish(e) }

// after runs f after d unless the club closes first.
func (c *Club) after(d time.Duration, f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	var t *time.Timer
	c.wg.Add(1)
	t = time.AfterFunc(d, func() {
		defer c.wg.Done()
		c.mu.Lock()
		_, live := c.timers[t]
		delete(c.timers, t)
		closed := c.closed
		c.mu.Unlock()
		if live && !closed {
			f()
		}
	})
	c.timers[t] = struct{}{}
}

// Close stops polling, follow-ups and watches, waits for those running, then runs Options.OnClose and closes the
// registry's providers that hold something open (an out-of-process plugin's program), so a plugin stops with the club.
// Closing a built-in provider is a no-op, so clubs that share a registry are unaffected; the registry is closed once,
// however often Close is called, and a plugin closed this way would only start its program again if it were called.
func (c *Club) Close() {
	c.stop()
	c.mu.Lock()
	c.closed = true
	for t := range c.timers {
		if t.Stop() {
			c.wg.Done()
		}
		delete(c.timers, t)
	}
	c.mu.Unlock()
	c.wg.Wait()
	c.onClose.Do(func() {
		if c.opts.OnClose != nil {
			c.opts.OnClose()
		}
		// The club is going away whatever a provider answers, so a provider that fails to close is only logged.
		if err := c.opts.Registry.Close(); err != nil {
			c.opts.Log.Warn("closing providers", "err", err)
		}
	})
}

// SetSendFailed sets who is told of a send that failed after its sender had its answer (a send recovered after a
// restart, an unconfirmed send the provider or a later check found not delivered), which nobody else sees fail.
// f must not block; nil tells nobody.
func (c *Club) SetSendFailed(f func(space string, row store.Outbox)) {
	if f == nil {
		c.sendFailed.Store(nil)
		return
	}
	c.sendFailed.Store(&f)
}
