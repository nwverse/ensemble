package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
)

// Zero resident browser tabs and on-demand session refresh (#102).
//
// A browser-backed account costs a tab in the owner's browser each time it is read, so it is no longer read on a
// fixed schedule by default: BrowserPollInterval is off unless the owner picks one (1m … 60m), pure-API accounts keep
// PollInterval, and the idle-tab reaper keeps running whatever the poll settings. Instead a session is refreshed when
// the owner looks at it (stale-while-revalidate): the stored messages are answered at once and, at most once per
// cooldown, one background sync of that session only reads what is new and announces it as agentsrc.updated.
//
// The refresh is started only from the owner's explicit entry points (WithUserFacing on an agentsrc.messages call for
// a session's newest page, the Inbox item page, club.sessions.refresh), never inside Space.Messages: the club reads
// messages for itself too (the Inbox scan, the assistant runtime, tools), and a refresh there would open a tab per
// session scanned.

// DefaultLazySyncCooldown is how long a session read (by a refresh or any sync) stays fresh enough not to refresh it
// again when it is opened.
const DefaultLazySyncCooldown = 45 * time.Second

// PairedLazySyncCooldown is that cooldown for an account paired with the reverse MCP gateway: its agent reports
// through the gateway's callbacks, so opening one of its sessions reads the browser more rarely.
const PairedLazySyncCooldown = 5 * time.Minute

// ManualRefreshDebounce is the shortest gap between two refreshes of one session asked for explicitly
// (club.sessions.refresh): a burst of taps reads the page once.
const ManualRefreshDebounce = 3 * time.Second

// DefaultReapInterval is how often idle browser tabs are reclaimed in the background.
const DefaultReapInterval = 10 * time.Second

// BrowserPollChoices are the browser poll intervals the settings offer, in order; "off" is the default.
var BrowserPollChoices = []string{"off", "1m", "5m", "15m", "30m", "60m"}

// ParseBrowserPollInterval reads a browser poll setting: "" or "off" is 0 (off), otherwise one of
// BrowserPollChoices.
func ParseBrowserPollInterval(raw string) (time.Duration, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	switch raw {
	case "", "off", "0", "0s":
		return 0, nil
	}
	for _, c := range BrowserPollChoices[1:] {
		if raw == c {
			d, _ := time.ParseDuration(c)
			return d, nil
		}
	}
	return 0, fmt.Errorf("invalid browser poll interval %q: want one of %s", raw, strings.Join(BrowserPollChoices, ", "))
}

// FormatBrowserPollInterval is d as a setting ("off", "5m", …).
func FormatBrowserPollInterval(d time.Duration) string {
	if d <= 0 {
		return "off"
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return d.String()
}

// SetBrowserPollInterval changes how often browser-backed accounts are synced in the background, live: every open
// space's schedule reads it again at its next tick. 0 (or negative) is off.
func (c *Club) SetBrowserPollInterval(d time.Duration) {
	c.browserPoll.Store(int64(max(d, 0)))
}

// BrowserPollInterval is the browser poll interval in force (0 off).
func (c *Club) BrowserPollInterval() time.Duration { return time.Duration(c.browserPoll.Load()) }

// SetLazySessionSync turns the on-demand session refresh on or off, live.
func (c *Club) SetLazySessionSync(on bool) { c.lazyOff.Store(!on) }

// LazySessionSync says whether opening a session refreshes it in the background.
func (c *Club) LazySessionSync() bool { return !c.lazyOff.Load() }

// SetMCPPaired sets who says whether an account is paired with the reverse MCP gateway (its agent reports through
// the gateway's callbacks): such an account is left out of the browser poll and refreshed on open more rarely. f must
// be quick (cache what it reads); nil says no account is.
func (c *Club) SetMCPPaired(f func(ctx context.Context, accountID string) bool) {
	if f == nil {
		c.mcpPaired.Store(nil)
		return
	}
	c.mcpPaired.Store(&f)
}

func (c *Club) mcpPairedAccount(ctx context.Context, accountID string) bool {
	f := c.mcpPaired.Load()
	return f != nil && (*f)(ctx, accountID)
}

func (c *Club) lazyCooldown() time.Duration {
	if c.opts.LazySyncCooldown > 0 {
		return c.opts.LazySyncCooldown
	}
	return DefaultLazySyncCooldown
}

type userFacingKey struct{}

// WithUserFacing marks ctx as the owner's own request (a shell answering the app's agentsrc.messages for the screen
// the owner opened): a call for a session's newest page then refreshes the session in the background
// (RefreshSession). The club's own reads never carry it.
func WithUserFacing(ctx context.Context) context.Context {
	return context.WithValue(ctx, userFacingKey{}, true)
}

// UserFacing says whether ctx was marked by WithUserFacing.
func UserFacing(ctx context.Context) bool {
	v, _ := ctx.Value(userFacingKey{}).(bool)
	return v
}

// RefreshSession refreshes one session in the background, stale-while-revalidate: it returns at once, and a sync of
// that session only (syncs of other accounts and sessions are untouched) reads what is new and announces it as
// agentsrc.updated. Unless manual, it does nothing while lazy session sync is off, and nothing when the session was
// read (by any sync) or refreshed less than the cooldown ago (PairedLazySyncCooldown for an account paired with the
// reverse MCP gateway). A manual refresh (club.sessions.refresh) ignores both, and is only debounced. started says
// whether a refresh was started.
func (s *Space) RefreshSession(ctx context.Context, key string, manual bool) (started bool, err error) {
	done, err := s.refreshSession(ctx, key, manual, false)
	return done != nil, err
}

// RefreshSessionWait is RefreshSession (not manual: the same switch and cooldown) for a caller that reads the
// session right after, such as club_agent_read: it waits up to wait for the refresh it started to end, so what the
// caller then reads from the store is what the service has now rather than what the last sync saw. Polling is off by
// default for browser accounts and a send's follow-ups stop after 45 s, so without it a task that finished long after
// it was started (a Gemini task runs for hours) would never be read again until the next send. started says whether
// a refresh was started; one still running when wait passes goes on in the background.
//
// Its cooldown is the plain lazy one even for an account paired with the reverse MCP gateway: the caller asked for
// the session's content now, and what such an agent posts in its own conversation (a Claude Duet background task's
// result, posted to the channel hours later) never comes through the gateway's callbacks, so PairedLazySyncCooldown
// would answer two reads a minute apart from a store that missed it.
func (s *Space) RefreshSessionWait(ctx context.Context, key string, wait time.Duration) (started bool, err error) {
	done, err := s.refreshSession(ctx, key, false, true)
	if done == nil || err != nil {
		return false, err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
	return true, nil
}

// refreshSession is RefreshSession; the channel it answers closes when the refresh it started ends (nil: none). read
// (RefreshSessionWait) keeps the plain cooldown for an account paired with the reverse MCP gateway.
func (s *Space) refreshSession(ctx context.Context, key string, manual, read bool) (<-chan struct{}, error) {
	if !manual && !s.club.LazySessionSync() {
		return nil, nil
	}
	sess, err := s.requireSession(ctx, key)
	if err != nil {
		return nil, err
	}
	acct, ok, err := s.store.Account(ctx, sess.AccountID)
	if err != nil || !ok {
		return nil, err
	}
	if acct.Status == protocol.AccountPaused {
		return nil, nil
	}
	if !manual && acct.Status != protocol.AccountActive {
		return nil, nil // an account in error is retried by RefreshStaleAccounts, the poll, or by hand
	}
	cool := s.club.lazyCooldown()
	if manual {
		cool = ManualRefreshDebounce
	} else if !read && s.club.mcpPairedAccount(ctx, acct.AccountID) {
		cool = max(cool, PairedLazySyncCooldown)
	}
	now := s.now()
	s.mu.Lock()
	last := s.lazyAt[key]
	if !manual {
		last = max(last, s.readAt[key])
	}
	if last > 0 && now-last < cool.Milliseconds() {
		s.mu.Unlock()
		return nil, nil
	}
	s.lazyAt[key] = now
	s.lazyRuns++
	s.mu.Unlock()
	c := s.club
	id := acct.AccountID
	done := make(chan struct{})
	c.goTracked(func() {
		defer close(done)
		s.sync(c.ctx, id, key)
		// A tab opened only for this refresh goes as soon as the policy allows.
		s.reapBrowserTabs(c.ctx, false)
	})
	return done, nil
}

// ListSyncCooldown is how old an account's last full sync (its sessions listed) may be before a listing of the
// club's sessions (club_agents_list) syncs it again in the background.
const ListSyncCooldown = 10 * time.Minute

// RefreshStaleAccounts syncs in the background, stale-while-revalidate, every account whose sessions were last
// listed more than ListSyncCooldown ago (and not refreshed so since): the accounts the poll does not keep fresh, which
// with browser polling off (the default) are every browser account. Only a full sync lists an account's sessions, so
// without it a session made on the service itself, or one whose start was left unconfirmed (the message may have
// gone), would never show up. Nothing while lazy session sync is off. It reports how many syncs it started.
//
// An account in error is tried again too, at the slower pace of the poll (authRetryMs): with browser polling off
// nothing else would, so one failed sign-in check kept an account in error for days after its owner was signed in
// again, until somebody pressed "Check again".
func (s *Space) RefreshStaleAccounts(ctx context.Context, ids []string) int {
	if !s.club.LazySessionSync() {
		return 0
	}
	now := s.now()
	cool := ListSyncCooldown.Milliseconds()
	n := 0
	for _, id := range ids {
		acct, ok, err := s.store.Account(ctx, id)
		if err != nil || !ok {
			continue
		}
		wait := cool
		switch acct.Status {
		case protocol.AccountActive:
		case protocol.AccountError:
			wait = max(cool, authRetryMs)
		default:
			continue
		}
		if now-acct.LastSyncedAt < wait {
			continue
		}
		s.mu.Lock()
		if last := s.lazyAcctAt[id]; last > 0 && now-last < wait {
			s.mu.Unlock()
			continue
		}
		s.lazyAcctAt[id] = now
		s.mu.Unlock()
		n++
		if s.club.budget.submit(ctx, s, id) {
			continue // the assistant listing sessions is background work too: it waits for its turn, and for memory
		}
		c := s.club
		c.goTracked(func() {
			s.sync(c.ctx, id, "")
			s.reapBrowserTabs(c.ctx, false)
		})
	}
	return n
}

// lazyRefreshes is how many refreshes RefreshSession started (tests).
func (s *Space) lazyRefreshes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lazyRuns
}
