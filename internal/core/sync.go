package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// The sync schedule, as the Lark gateway's agent bridge has it.
const (
	sessionsPerSync = 20
	hotWindowMs     = 30 * 60_000
	rotatePerSync   = 3
	authRetryMs     = 15 * 60_000
)

// poll runs a space's background schedule until ctx ends:
//   - every apiEvery (PollInterval, 0 off) the pure-API accounts are synced;
//   - every BrowserPollInterval in force (0 off, the default; re-read at each tick, so a change applies live) the
//     browser-backed accounts are, except those paired with the reverse MCP gateway, whose agents report through
//     their callbacks instead; with the adaptive refresh policy on, browserBudget schedules them instead of this
//     loop (browser_budget.go);
//   - every ReapInterval idle browser tabs are reclaimed, polling off included, so tabs opened on demand (a lazy
//     session refresh, a send, a manual sync) do not stay resident.
func (s *Space) poll(ctx context.Context, apiEvery time.Duration) {
	var apiTick <-chan time.Time
	if apiEvery > 0 {
		t := time.NewTicker(apiEvery)
		defer t.Stop()
		apiTick = t.C
		s.pollRound(ctx, pollAPI)
	}
	tickEvery := s.club.opts.ReapInterval
	if tickEvery <= 0 {
		// No reaper, but a browser poll switched on later must still be noticed.
		tickEvery = DefaultReapInterval
	}
	tick := time.NewTicker(tickEvery)
	defer tick.Stop()
	var lastBrowser time.Time
	browserDue := func() bool {
		if s.club.budget.on() {
			lastBrowser = s.club.Now() // back to the fixed interval, a whole one passes first
			return false
		}
		every := s.club.BrowserPollInterval()
		return every > 0 && (lastBrowser.IsZero() || s.club.Now().Sub(lastBrowser) >= every)
	}
	if browserDue() {
		lastBrowser = s.club.Now()
		s.pollRound(ctx, pollBrowser)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if s.club.opts.ReapInterval > 0 {
				s.reapBrowserTabs(ctx, true)
			}
			if browserDue() {
				lastBrowser = s.club.Now()
				s.pollRound(ctx, pollBrowser)
			}
		case <-apiTick:
			s.pollRound(ctx, pollAPI)
		}
	}
}

// SyncAll is one sync round of every account: every active account, and every account in error whose last attempt
// is more than 15 minutes old (a refused credential is not retried at every poll; club.accounts.sync still retries at
// once). The background schedule (poll) runs it split by kind (pollRound).
func (s *Space) SyncAll(ctx context.Context) { s.pollRound(ctx, pollAll) }

// pollKind picks the accounts of a round.
type pollKind int

const (
	pollAll     pollKind = iota // every account (SyncAll)
	pollAPI                     // pure-API accounts only (PollInterval)
	pollBrowser                 // browser-backed accounts not paired with the reverse MCP gateway (BrowserPollInterval)
)

func (s *Space) pollRound(ctx context.Context, kind pollKind) {
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		s.log().Warn("list accounts failed", "space", s.name, "err", err)
		return
	}
	for _, a := range accounts {
		if ctx.Err() != nil {
			return
		}
		if a.Status != protocol.AccountActive && a.Status != protocol.AccountError {
			continue
		}
		if a.Status == protocol.AccountError && a.LastSyncedAt > s.now()-authRetryMs {
			continue
		}
		if kind != pollAll {
			browserAcct := s.providerIsBrowser(a.Provider)
			if (kind == pollAPI) == browserAcct {
				continue
			}
			if kind == pollBrowser && s.club.mcpPairedAccount(ctx, a.AccountID) {
				continue
			}
		}
		s.sync(ctx, a.AccountID, "")
		s.reapBrowserTabs(ctx, false)
	}
	s.pruneSessionWatermarks(ctx)
}

// providerIsBrowser says whether a provider reaches its service through a computer's browser.
func (s *Space) providerIsBrowser(name string) bool {
	ad, ok := s.club.opts.Registry.Get(name)
	return ok && ad.Connection() == protocol.ConnectionBrowser
}

// ReapIdleBrowserTabs closes browser tabs that have exceeded their idle TTL or per-machine resident tab budget,
// returning the number of tabs closed.
func (s *Space) ReapIdleBrowserTabs(ctx context.Context) int {
	return s.reapBrowserTabs(ctx, false)
}

func (s *Space) reapBrowserTabs(ctx context.Context, idleOnly bool) int {
	if s.club == nil || s.club.opts.Registry == nil || ctx.Err() != nil {
		return 0
	}
	now := s.club.Now()
	byMachine := map[string][]provider.ResidentTab{}
	for _, ad := range s.club.opts.Registry.Adapters() {
		closer, ok := provider.As[provider.IdleTabCloser](ad, provider.CapIdleTabs)
		if !ok {
			continue
		}
		for _, rt := range closer.IdleTabs(now) {
			mk := rt.MachineID + "\x00" + rt.Backend
			byMachine[mk] = append(byMachine[mk], rt)
		}
	}
	closed := 0
	for _, tabs := range byMachine {
		if ctx.Err() != nil {
			break
		}
		slices.SortFunc(tabs, func(a, b provider.ResidentTab) int {
			return a.LastUsed.Compare(b.LastUsed)
		})
		var toClose []provider.ResidentTab
		var keep []provider.ResidentTab
		maxKeep := 0
		for _, rt := range tabs {
			if rt.MaxKeep > 0 && (maxKeep == 0 || rt.MaxKeep < maxKeep) {
				maxKeep = rt.MaxKeep
			}
			if !rt.IdleExpiry.IsZero() && !now.Before(rt.IdleExpiry) {
				toClose = append(toClose, rt)
			} else {
				keep = append(keep, rt)
			}
		}
		if !idleOnly && maxKeep > 0 && len(keep) > maxKeep {
			excess := len(keep) - maxKeep
			toClose = append(toClose, keep[:excess]...)
		}
		for _, rt := range toClose {
			if ctx.Err() != nil {
				break
			}
			_ = s.club.WithBrowserGate(ctx, rt.MachineID, rt.Backend, false, func() error {
				if rt.Closer.CloseIdleTab(ctx, rt.Key) {
					closed++
				}
				return nil
			})
		}
	}
	return closed
}

func (s *Space) pruneSessionWatermarks(ctx context.Context) {
	s.mu.Lock()
	need := len(s.fetchedAt) > 256 || len(s.readAt) > 256 || len(s.lazyAt) > 256
	s.mu.Unlock()
	if !need {
		return
	}
	all, err := s.store.Sessions(ctx, 0)
	if err != nil {
		return
	}
	valid := make(map[string]struct{}, len(all))
	for _, sess := range all {
		valid[sess.SessionKey] = struct{}{}
	}
	s.mu.Lock()
	for k := range s.fetchedAt {
		if _, ok := valid[k]; !ok {
			delete(s.fetchedAt, k)
		}
	}
	for k := range s.readAt {
		if _, ok := valid[k]; !ok {
			delete(s.readAt, k)
		}
	}
	for k := range s.lazyAt {
		if _, ok := valid[k]; !ok {
			delete(s.lazyAt, k)
		}
	}
	s.mu.Unlock()
}

// SyncAccount is club.accounts.sync: one high-priority sync round of the account now. A provider failure is recorded
// on the account (lastError); a caller-timeout while waiting on a busy browser gate returns CodeBrowserBusy without
// corrupting existing account state. Manual sync also forces a fresh read from any QuotaReader.
func (s *Space) SyncAccount(ctx context.Context, id string) error {
	if _, err := s.requireAccount(ctx, id); err != nil {
		return err
	}
	_, err := s.syncAccount(ctx, id, "", true, true)
	return err
}

// RecheckAccount runs a user-initiated "Check again" for id: one high-priority sync now, and only if it joined a
// background sync that was already running before the user's tap (and that joined sync still ended with an error),
// follows it with one fresh high-priority sync.
func (s *Space) RecheckAccount(ctx context.Context, id string) error {
	if _, err := s.requireAccount(ctx, id); err != nil {
		return err
	}
	joined, err := s.syncAccount(ctx, id, "", true, true)
	if err != nil || !joined {
		return err
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	acct, rerr := s.requireAccount(readCtx, id)
	cancel()
	if rerr != nil || acct.LastError == "" {
		return rerr
	}
	if ctx.Err() != nil {
		if s.isBrowserAccount(ctx, id) {
			return protocol.Failure(provider.CodeBrowserBusy, "browser is busy or timed out").Because(provider.CodeBrowserBusy)
		}
		return ctx.Err()
	}
	_, err = s.syncAccount(ctx, id, "", true, true)
	return err
}

// sync is one background sync of an account, or of one of its sessions only; a second caller joins the one running.
func (s *Space) sync(ctx context.Context, id, only string) {
	_, _ = s.syncAccount(ctx, id, only, false, false)
}

func (s *Space) syncAccount(ctx context.Context, id, only string, forceQuota, high bool) (bool, error) {
	key := id + "|" + only
	browserAcct, machineKey, maxSavings := s.browserAccountMachine(ctx, id)
	ticket := ticketFrom(ctx)
	if !high && machineKey != "" {
		// Deduplicate background syncs and acquire the per-machine background turn + stagger BEFORE registering
		// s.syncing[key], so an interactive RecheckAccount/SyncAccount never gets trapped joining a sleeping
		// background stagger wait (preventing priority inversion).
		s.mu.Lock()
		if s.bgSyncing[key] || (maxSavings && s.pollFailures[id].until > s.now()) {
			s.mu.Unlock()
			return true, nil
		}
		if ticket == nil {
			// A background check is not registered: it may still be sent back to its queue while it waits here, and
			// whoever must not be held back (a follow-up, an account just resumed) would have been dropped for it.
			s.bgSyncing[key] = true
		}
		s.mu.Unlock()
		defer func() {
			if ticket == nil {
				s.mu.Lock()
				delete(s.bgSyncing, key)
				s.mu.Unlock()
			}
		}()
		wait, waited := ticket.waiting(ctx)
		releaseBG, err := s.club.browserGates.acquireBGSync(wait, machineKey, id, maxSavings)
		waited()
		if err != nil {
			if ticket.halted() {
				return false, errBudgetHalted
			}
			return false, nil
		}
		defer releaseBG()
		if ticket.halted() || ticket != nil && s.pageHold(ctx, id) != "" {
			return false, errBudgetHalted // the turn and the slot both go back; the queue keeps the account
		}
		if !s.syncable(ctx, id) {
			return false, nil
		}
	}
	_, joined, err := joinCtx(ctx, &s.mu, s.syncing, key, func() (struct{}, error) {
		if err := s.runSync(ctx, id, only, false, forceQuota, high); err != nil {
			var bbe browserBusyError
			if errors.As(err, &bbe) {
				return struct{}{}, protocol.Failure(provider.CodeBrowserBusy, "browser is busy or timed out").Because(provider.CodeBrowserBusy)
			}
			if errors.Is(err, errBudgetHalted) {
				return struct{}{}, err
			}
			if browserAcct && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
				return struct{}{}, protocol.Failure(provider.CodeBrowserBusy, "browser is busy or timed out").Because(provider.CodeBrowserBusy)
			}
			s.log().Warn("sync failed", "space", s.name, "account", id, "err", err)
		} else {
			s.settleName(ctx, id, high)
			s.ensureSiblings(ctx, id)
		}
		return struct{}{}, nil
	})
	if joined && ticket == nil && errors.Is(err, errBudgetHalted) {
		// It joined a background check that memory pressure stopped: a caller that is not held back does its own.
		return s.syncAccount(ctx, id, only, forceQuota, high)
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			if browserAcct {
				return joined, protocol.Failure(provider.CodeBrowserBusy, "browser is busy or timed out").Because(provider.CodeBrowserBusy)
			}
		}
		return joined, err
	}
	return joined, nil
}

func (s *Space) isBrowserAccount(ctx context.Context, id string) bool {
	ok, _, _ := s.browserAccountMachine(ctx, id)
	return ok
}

// browserAccountMachine reports whether id is a browser-backed account and its per-machine browser gate key, using a
// short WithoutCancel read context so an already-expired caller ctx never breaks classification on SQLite.
func (s *Space) browserAccountMachine(ctx context.Context, id string) (bool, string, bool) {
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	acct, ok, err := s.store.Account(readCtx, id)
	if err != nil || !ok {
		return false, "", false
	}
	adapter, ok := s.club.opts.Registry.Get(acct.Provider)
	if !ok || adapter.Connection() != protocol.ConnectionBrowser {
		return false, "", false
	}
	cred, found, err := s.vault.Get(readCtx, id)
	if err != nil || !found {
		return true, "", false
	}
	mode, _ := adapter.(interface{ MaxMemorySavings() bool })
	return true, browserMachineKey(adapter, cred), mode != nil && mode.MaxMemorySavings()
}

// syncable says whether the account may still be written by a sync (it was not paused or unpaired meanwhile).
func (s *Space) syncable(ctx context.Context, id string) bool {
	a, ok, err := s.store.Account(ctx, id)
	return err == nil && ok && a.Status != protocol.AccountPaused
}

// runSync reads the account's sessions, then the messages of the sessions due. A provider's failure is recorded on
// the account; an AUTH_FAILED is retried once with a refreshed credential. The returned error is the store's or a
// transient browser-gate timeout (browserBusyError) that should surface to an interactive caller without overwriting
// stored account state.
func (s *Space) runSync(ctx context.Context, id, only string, refreshed, forceQuota, high bool) error {
	acct, ok, err := s.store.Account(ctx, id)
	if err != nil || !ok || acct.Status == protocol.AccountPaused {
		return err
	}
	adapter, ok := s.club.opts.Registry.Get(acct.Provider)
	cred, found, err := s.vault.Get(ctx, id)
	if err != nil || !ok || !found {
		return err
	}
	// A credential that does not yet say which remote account it was paired as is bound to it (best effort and
	// idempotent: a failed write keeps the old credential and is retried by the next sync). The pinned copy is only
	// stored while the account may still be synced, and by a compare-and-put that holds only while the vault still
	// has the credential it was made from, so a credential replaced meanwhile (a new sign-in, a re-pairing) is never
	// overwritten with the old one and one deleted with its account is never recreated.
	if p, ok := provider.As[provider.CredentialPinner](adapter, provider.CapCredentialPin); ok {
		if fresh, changed := p.PinCredential(cred, acct.ExternalAccountID); changed && s.syncable(ctx, id) {
			if stored, err := s.vault.CompareAndPut(ctx, id, cred, fresh); err == nil && stored {
				cred = fresh
			}
		}
	}
	before, err := s.store.AccountSessions(ctx, id)
	if err != nil {
		return err
	}
	var touched []string
	listChanged := 0
	perr := func() error {
		if wantsHistory(adapter) {
			// Nothing remote to poll: the session only has to exist. On a manual sync while quota-blocked,
			// re-verify once to refresh rate-limit headers or clear an old cooldown when the account is healthy.
			if len(before) > 0 {
				if forceQuota && s.hasActiveQuotaBlock(id) {
					var remoteAcct provider.RemoteAccount
					if err := s.withBrowserOp(ctx, adapter, cred, id, high, func() error {
						var verr error
						remoteAcct, verr = adapter.Verify(ctx, cred)
						return verr
					}); err != nil {
						return err
					}
					// The credential now reaches another remote account than the one paired: refuse it. Only adapters
					// that want history get here; Gemini does not, and its drift to another Google account is refused
					// by its own scripts (the pinned or scoped e-mail checked on every read), as AUTH_FAILED.
					if remoteAcct.ExternalAccountID != "" && acct.ExternalAccountID != "" && remoteAcct.ExternalAccountID != acct.ExternalAccountID {
						return &provider.Error{Code: protocol.ReasonAccountMismatch}
					}
					if len(remoteAcct.Quota) > 0 {
						s.noteQuota(id, remoteAcct.Quota)
					} else {
						s.clearExhaustedQuota(id)
					}
				}
				return nil
			}
			var remote []provider.RemoteSession
			if err := s.withBrowserOp(ctx, adapter, cred, id, high, func() error {
				var lerr error
				remote, lerr = adapter.ListSessions(ctx, cred)
				return lerr
			}); err != nil {
				return err
			}
			if !s.syncable(ctx, id) {
				return nil
			}
			if listChanged, err = s.store.UpsertSessions(ctx, sessionRows(acct, remote), s.now()); err != nil {
				return storeError{err}
			}
			return nil
		}
		sessions := before
		activity := map[string]int64{}
		approx := map[string]bool{}
		var liveRemote map[string]bool
		var listed []provider.RemoteSession
		var listAt int64
		if only == "" {
			var remote []provider.RemoteSession
			listAt = s.now()
			if err := s.withBrowserOp(ctx, adapter, cred, id, high, func() error {
				var lerr error
				remote, lerr = adapter.ListSessions(ctx, cred)
				return lerr
			}); err != nil {
				return err
			}
			listed = remote
			liveRemote = make(map[string]bool, len(remote))
			for _, r := range remote {
				liveRemote[r.ExternalID] = true
				if r.LastActivityMs > 0 {
					activity[r.ExternalID] = r.LastActivityMs
					approx[r.ExternalID] = r.ActivityApprox
				}
			}
			if !s.syncable(ctx, id) {
				return nil
			}
			latestBefore := before
			if freshRows, err := s.store.AccountSessions(ctx, id); err == nil {
				latestBefore = freshRows
			}
			if listChanged, err = s.store.UpsertSessions(ctx, keptReadStatus(keptPendingActions(keptModels(keptAvatars(knownRanks(sessionRows(acct, remote), remote, before), remote, before), latestBefore), latestBefore), latestBefore), s.now()); err != nil {
				return storeError{err}
			}
			if sessions, err = s.store.AccountSessions(ctx, id); err != nil {
				return storeError{err}
			}
		}
		var due []store.Session
		var hotKeys map[string]bool
		if only != "" {
			for _, x := range sessions {
				if x.SessionKey == only {
					due = append(due, x)
				}
			}
		} else {
			pollSessions := make([]store.Session, 0, len(sessions))
			for _, x := range sessions {
				if liveRemote[x.ExternalID] {
					pollSessions = append(pollSessions, x)
				}
			}
			if due, hotKeys, err = s.sessionsDue(ctx, acct, before, pollSessions, activity, liveRemote); err != nil {
				return storeError{err}
			}
			if ticketFrom(ctx).afterPause() {
				due = waitingFirst(due, pollSessions, hotKeys)
			}
		}
		succeeded := 0
		var firstSessionErr error
		deferred, deferredCause := 0, ""
		for _, x := range due {
			known, partial := s.storedHints(ctx, adapter, x.SessionKey)
			// A session synced on demand, or one just sent to, is read first by a provider that paces its reads.
			opts := provider.ListOptions{Limit: messagePage, Known: known, Partial: partial, Priority: only != "" || hotKeys[x.SessionKey]}
			var page provider.RemotePage
			err := s.withBrowserOp(ctx, adapter, cred, id, high, func() error {
				var lerr error
				page, lerr = adapter.ListMessages(ctx, cred, provider.SessionRef{ExternalID: x.ExternalID, Ref: x.Ref}, opts)
				return lerr
			})
			if err != nil {
				if only != "" || errors.Is(err, errBudgetHalted) || !isSessionIsolatedError(err) {
					return err
				}
				s.mu.Lock()
				s.fetchedAt[x.SessionKey] = s.now()
				s.mu.Unlock()
				if firstSessionErr == nil {
					firstSessionErr = err
				}
				if isReadLimit(err) {
					// A read the site throttles (or the adapter paces) for the whole login: counted, and said once
					// for the round below rather than once per session.
					deferred++
					if deferredCause == "" {
						deferredCause = provider.CauseOf(err)
					}
					continue
				}
				s.log().Warn("session sync skipped", "space", s.name, "account", id, "provider", acct.Provider,
					"session", x.SessionKey, "code", provider.CodeOf(err), "http_status", providerHTTPStatus(err))
				continue
			}
			succeeded++
			if !s.syncable(ctx, id) {
				return nil
			}
			fresh, err := s.neverRead(ctx, x.SessionKey)
			if err != nil {
				return storeError{err}
			}
			n, err := s.store.UpsertMessages(ctx, x.SessionKey, storeMessages(x.SessionKey, page.Messages,
				firstSeenEstimate(x, fresh, activity[x.ExternalID], approx[x.ExternalID])), s.now())
			if err != nil {
				return storeError{err}
			}
			if x.Provider == "gemini_tasks" {
				if err := s.receiveGroupReplies(ctx, x.SessionKey, page.Messages); err != nil {
					return storeError{err}
				}
			}
			settled, err := s.settleStatus(ctx, x.SessionKey, page)
			if err != nil {
				return storeError{err}
			}
			if settled {
				listChanged++
				n++
			}
			s.mu.Lock()
			s.fetchedAt[x.SessionKey] = s.now()
			s.readAt[x.SessionKey] = s.fetchedAt[x.SessionKey]
			s.mu.Unlock()
			if n > 0 {
				touched = append(touched, x.SessionKey)
			}
		}
		if deferred > 0 {
			s.log().Warn("session sync deferred", "space", s.name, "account", id, "provider", acct.Provider,
				"deferred", deferred, "read", succeeded, "code", provider.CodeRateLimited, "cause", deferredCause)
		}
		if firstSessionErr != nil && succeeded == 0 && len(due) > 0 && !isReadLimit(firstSessionErr) {
			// Only reads the site throttled: not the account's error, the sessions are read at their next turn.
			return firstSessionErr
		}
		if !s.syncable(ctx, id) {
			return nil
		}
		if only == "" {
			read, err := s.reconcileUnread(ctx, adapter, acct, listAt, listed)
			if err != nil {
				return storeError{err}
			}
			touched = append(touched, read...)
		}
		active, empty, now := protocol.AccountActive, "", s.now()
		patch := store.AccountPatch{Status: &active, PreservePaused: true, LastError: &empty}
		if only == "" {
			patch.LastSyncedAt = &now
		}
		if err := s.store.UpdateAccount(ctx, id, patch, now); err != nil {
			return storeError{err}
		}
		if only == "" && !ticketFrom(ctx).halted() {
			s.refreshQuota(ctx, id, adapter, cred, forceQuota, high)
			if s.refreshModels(ctx, id, adapter, cred, forceQuota, high) {
				listChanged++
			}
		}
		return nil
	}()
	if se, ok := perr.(storeError); ok {
		return se.err
	}
	if errors.Is(perr, errBudgetHalted) {
		// Not the account's failure, and not a finished sync either: what was read is announced, LastSyncedAt stays, and
		// the queue runs the account again.
		if listChanged > 0 || len(touched) > 0 {
			s.notify(changedKeys(listChanged, touched))
		}
		return perr
	}
	if mode, ok := adapter.(interface{ MaxMemorySavings() bool }); ok && mode.MaxMemorySavings() {
		s.recordPoll(id, perr)
	}
	if perr != nil {
		s.observe(id, perr)
		code := provider.CodeOf(perr)
		// Never overwrite an actionable AccountError (HUMAN_CHECK / AUTH_FAILED) with transient BROWSER_BUSY, so Live
		// Screen recovery guidance stays visible. For interactive callers return browserBusyError for crisp Toast
		// feedback; for background polls advance LastSyncedAt so backoff continues cleanly.
		if code == provider.CodeBrowserBusy {
			if high && (ctx.Err() != nil || acct.Status == protocol.AccountError) {
				return browserBusyError{err: perr}
			}
			if acct.Status == protocol.AccountError {
				if only == "" && s.syncable(ctx, id) {
					now := s.now()
					_ = s.store.UpdateAccount(ctx, id, store.AccountPatch{LastSyncedAt: &now}, now)
				}
				return nil
			}
		}
		auth := code == provider.CodeAuthFailed
		if auth && !refreshed {
			if fresh := s.refresh(ctx, id, adapter, cred); fresh != "" {
				return s.runSync(ctx, id, only, true, forceQuota, high)
			}
		}
		if acct.Status == protocol.AccountError {
			s.log().Debug("sync failed", "space", s.name, "account", id, "provider", acct.Provider, "code", code, "http_status", providerHTTPStatus(perr))
		} else {
			s.log().Warn("sync failed", "space", s.name, "account", id, "provider", acct.Provider, "code", code, "http_status", providerHTTPStatus(perr))
		}
		if !s.syncable(ctx, id) {
			return nil
		}
		patch := store.AccountPatch{LastError: &code}
		// A human check, like a refused credential or Drive not allowed to AI Studio, waits for the user: the account
		// is in error, so polling backs off to every 15 minutes instead of knocking on the blocked site each round; the
		// next sync that gets through clears it.
		if auth || code == provider.CodeHumanCheck || code == provider.CodeDriveAccess || code == protocol.ReasonAccountMismatch {
			st := protocol.AccountError
			patch.Status = &st
			patch.PreservePaused = true
		}
		if (patch.Status != nil || acct.Status == protocol.AccountError) && only == "" {
			now := s.now()
			patch.LastSyncedAt = &now
		}
		if err := s.store.UpdateAccount(ctx, id, patch, s.now()); err != nil {
			return err
		}
		s.notify(changedKeys(1, touched))
		return nil
	}
	if listChanged > 0 || len(touched) > 0 || acct.Status != protocol.AccountActive || acct.LastError != "" {
		s.notify(changedKeys(listChanged, touched))
	}
	return nil
}

// settleStatus records on a session the run status a read of it found (provider.RemotePage.Status), so a session
// synced by itself (a read, a send's follow-ups, a lazy refresh: syncs that do not list the account) does not keep the
// status its start or its last listing gave it, such as a Gemini task left "running" hours after it was done. A task
// takes it as its own status. Any other session (a Claude Duet channel, whose listing says no status) takes it only
// from a read that found background tasks it started (RemotePage.Tasks, kept in Ref "tasks"), or to settle a status
// an earlier read set; it is marked as the read's (Ref "status_by": "read") so a later listing keeps it
// (keptReadStatus). It reports whether the session changed.
func (s *Space) settleStatus(ctx context.Context, key string, page provider.RemotePage) (bool, error) {
	status := page.Status
	if status == "" {
		return false, nil
	}
	cur, ok, err := s.store.Session(ctx, key)
	if err != nil || !ok {
		return false, err
	}
	var tasks string
	if cur.Kind != protocol.KindTask {
		if page.Tasks == nil && cur.Ref["status_by"] != statusByRead {
			return false, nil // a read that names no task says nothing of a chat's run (Gemini's side chats)
		}
		tasks = encodeTasks(page.Tasks)
		if cur.Ref["status"] == status && cur.Ref["status_by"] == statusByRead && cur.Ref["tasks"] == tasks {
			return false, nil
		}
	} else if cur.Ref["status"] == status {
		return false, nil
	}
	ref := maps.Clone(cur.Ref)
	if ref == nil {
		ref = map[string]string{}
	}
	ref["status"] = status
	if cur.Kind != protocol.KindTask {
		ref["status_by"] = statusByRead
		if tasks != "" {
			ref["tasks"] = tasks
		} else {
			delete(ref, "tasks")
		}
	}
	cur.Ref = ref
	n, err := s.store.UpsertSessions(ctx, []store.Session{cur}, s.now())
	return n > 0, err
}

// statusByRead marks a session's Ref "status" as one a read of the session found rather than its listing.
const statusByRead = "read"

// maxRefTasks is how many background tasks a session's Ref "tasks" keeps (the newest).
const maxRefTasks = 10

// encodeTasks is tasks as a session's Ref "tasks" keeps them (JSON, the newest maxRefTasks; "" for none).
func encodeTasks(tasks []provider.RemoteTask) string {
	if len(tasks) == 0 {
		return ""
	}
	b, err := json.Marshal(tasks[:min(len(tasks), maxRefTasks)])
	if err != nil {
		return ""
	}
	return string(b)
}

// SessionTasks are the background tasks a read of the session last found (Ref "tasks"), newest first.
func SessionTasks(ref map[string]string) []provider.RemoteTask {
	raw := strings.TrimSpace(ref["tasks"])
	if raw == "" {
		return nil
	}
	var out []provider.RemoteTask
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// keptReadStatus keeps what a read of a session found of its run (Ref "status" marked status_by=read, and its
// "tasks") when a listing, which does not say it, rewrites the session's ref: a Claude Duet channel's listing reads
// no tasks, so without it every listing would drop a channel back from "running" while its task still works.
func keptReadStatus(rows []store.Session, before []store.Session) []store.Session {
	had := map[string]store.Session{}
	for _, x := range before {
		if x.Ref["status_by"] == statusByRead && x.Ref["status"] != "" {
			had[x.SessionKey] = x
		}
	}
	if len(had) == 0 {
		return rows
	}
	for i := range rows {
		x, ok := had[rows[i].SessionKey]
		if !ok || strings.TrimSpace(rows[i].Ref["status"]) != "" {
			continue // nothing kept, or the listing says it afresh
		}
		ref := maps.Clone(rows[i].Ref)
		if ref == nil {
			ref = map[string]string{}
		}
		for _, k := range []string{"status", "status_by", "tasks"} {
			if v := x.Ref[k]; v != "" {
				ref[k] = v
			}
		}
		rows[i].Ref = ref
	}
	return rows
}

type storeError struct{ err error }

func (e storeError) Error() string { return e.err.Error() }

type browserBusyError struct{ err error }

func (e browserBusyError) Error() string { return e.err.Error() }

func providerHTTPStatus(err error) int {
	var pe *provider.Error
	if errors.As(err, &pe) {
		return pe.HTTPStatus
	}
	return 0
}

// isReadLimit says err is a read's own throttle (provider.Error.ReadLimit), not the account's.
func isReadLimit(err error) bool {
	var pe *provider.Error
	return errors.As(err, &pe) && pe.ReadLimit
}

func isSessionIsolatedError(err error) bool {
	var pe *provider.Error
	if isReadLimit(err) {
		// One conversation's read throttled (ChatGPT): that session waits its next turn, the others are read.
		return true
	}
	if errors.As(err, &pe) && pe.Retryable {
		return false
	}
	switch provider.CodeOf(err) {
	case provider.CodeAuthFailed, provider.CodeRateLimited, provider.CodeNetworkError, provider.CodeBrowserBusy, provider.CodeUpstreamError, provider.CodeHumanCheck,
		provider.CodeDriveAccess:
		return false
	default:
		return true
	}
}

func sessionRows(acct store.Account, remote []provider.RemoteSession) []store.Session {
	rows := make([]store.Session, len(remote))
	for i, r := range remote {
		rows[i] = store.Session{SessionKey: SessionKey(acct.Provider, acct.AccountID, r.ExternalID), AccountID: acct.AccountID,
			Provider: acct.Provider, ExternalID: r.ExternalID, Title: r.Title, Kind: cmpOr(r.Kind, protocol.KindMain),
			CanSend: r.CanSend, AvatarURL: r.AvatarURL, Ref: r.Ref, RankTimeMs: r.LastActivityMs,
			PlatformUnread: max(r.Unread, 0), PlatformUnreadKnown: r.UnreadKnown}
		if r.ParentExternalID != "" {
			rows[i].ParentSessionKey = SessionKey(acct.Provider, acct.AccountID, r.ParentExternalID)
		}
	}
	return rows
}

// knownRanks keeps a coarse activity reading (RemoteSession.ActivityApprox) from raising the rank of a session the
// club already has: such a reading moves with the clock while nothing happens ("2h" read an hour later, "今天" read
// as now), and ranking by it put an idle chat back on top at every sync. It still places a session seen for the first
// time, and sessionsDue still reads it to tell which sessions to read.
func knownRanks(rows []store.Session, remote []provider.RemoteSession, before []store.Session) []store.Session {
	known := make(map[string]bool, len(before))
	for _, x := range before {
		known[x.SessionKey] = true
	}
	for i := range rows {
		if remote[i].ActivityApprox && known[rows[i].SessionKey] {
			rows[i].RankTimeMs = 0
		}
	}
	return rows
}

// keptAvatars keeps the picture a session already has when its service says it still has one of its own that this
// read could not make (RemoteSession.AvatarPending): a Dot's picture, made in the page within a byte budget, stays on
// while the next syncs make it again (after a restart, or a fetch that failed) instead of falling back to the icon.
func keptAvatars(rows []store.Session, remote []provider.RemoteSession, before []store.Session) []store.Session {
	had := make(map[string]string, len(before))
	for _, x := range before {
		had[x.SessionKey] = x.AvatarURL
	}
	for i := range rows {
		if remote[i].AvatarPending && rows[i].AvatarURL == "" {
			rows[i].AvatarURL = had[rows[i].SessionKey]
		}
	}
	return rows
}

// keptModels preserves what a start recorded in a session's Ref (keptStartRefKeys: its model, and the composer tool it
// was started with) when a later sidebar sync does not report them per session.
func keptModels(rows []store.Session, before []store.Session) []store.Session {
	had := make(map[string]map[string]string, len(before))
	for _, x := range before {
		for _, k := range keptStartRefKeys {
			if v := strings.TrimSpace(x.Ref[k]); v != "" {
				if had[x.SessionKey] == nil {
					had[x.SessionKey] = map[string]string{}
				}
				had[x.SessionKey][k] = v
			}
		}
	}
	if len(had) == 0 {
		return rows
	}
	for i := range rows {
		kept := had[rows[i].SessionKey]
		var ref map[string]string
		for _, k := range keptStartRefKeys {
			if kept[k] == "" || strings.TrimSpace(rows[i].Ref[k]) != "" {
				continue // nothing kept, or the listing says it afresh
			}
			if ref == nil {
				ref = make(map[string]string, len(rows[i].Ref)+len(kept))
				for k2, v := range rows[i].Ref {
					ref[k2] = v
				}
			}
			ref[k] = kept[k]
		}
		if ref != nil {
			rows[i].Ref = ref
		}
	}
	return rows
}

// keptStartRefKeys are what a start (or a send) learned of a session that its listing does not say again: the model it
// runs on, and the composer tool it was started with (ChatGPT's Deep Research) and whether the page showed it
// selected. A sync keeps them rather than clear them with the listing's ref.
var keptStartRefKeys = []string{"model", "tool", "tool_verified"}

// keptPendingActions preserves cached pending confirmation card summary/fingerprint across sidebar syncs ONLY while
// the session remains in the waiting state; once the session transitions to running or idle, stale card metadata is
// automatically cleared.
func keptPendingActions(rows []store.Session, before []store.Session) []store.Session {
	type cachedAction struct {
		summary string
		fp      string
	}
	had := make(map[string]cachedAction, len(before))
	for _, x := range before {
		sum := strings.TrimSpace(x.Ref["pending_action_summary"])
		fp := strings.TrimSpace(x.Ref["pending_action_fingerprint"])
		if sum != "" || fp != "" {
			had[x.SessionKey] = cachedAction{summary: sum, fp: fp}
		}
	}
	if len(had) == 0 {
		return rows
	}
	for i := range rows {
		if NormalizeSessionStatus(rows[i].Ref["status"]) != protocol.SessionStatusWaiting {
			continue
		}
		if strings.TrimSpace(rows[i].Ref["pending_action_summary"]) != "" || strings.TrimSpace(rows[i].Ref["pending_action_fingerprint"]) != "" {
			continue
		}
		prev, ok := had[rows[i].SessionKey]
		if !ok {
			continue
		}
		ref := make(map[string]string, len(rows[i].Ref)+2)
		for k, v := range rows[i].Ref {
			ref[k] = v
		}
		if prev.summary != "" {
			ref["pending_action_summary"] = prev.summary
		}
		if prev.fp != "" {
			ref["pending_action_fingerprint"] = prev.fp
		}
		rows[i].Ref = ref
	}
	return rows
}

// neverRead says whether no sync has read the session's messages yet: none read since the club started and none
// stored. What such a read finds is the session's history, not news.
func (s *Space) neverRead(ctx context.Context, key string) (bool, error) {
	s.mu.Lock()
	read := s.readAt[key] > 0
	s.mu.Unlock()
	if read {
		return false, nil
	}
	page, _, err := s.store.Messages(ctx, key, 1, nil)
	return len(page) == 0, err
}

// storedWindow is how many of a session's newest stored messages a sync tells the provider about (storedTexts): a
// little more than one read of the only provider that asks (Gemini Tasks reads its newest 20 turns, 40 messages), so
// what one read can return is covered without decoding a long session's whole history each sync.
const storedWindow = 64

// storedHints is storedTexts for a provider that asks for it (provider.StoredTextsWanter), nil for the others. What
// the store cannot tell is only a hint lost: the sync goes on without it.
func (s *Space) storedHints(ctx context.Context, a provider.Adapter, key string) (known map[string]int, partial map[string]string) {
	if w, ok := provider.As[provider.StoredTextsWanter](a, provider.CapStoredTexts); !ok || !w.WantsStoredTexts() {
		return nil, nil
	}
	known, partial, err := s.storedTexts(ctx, key)
	if err != nil {
		s.log().Warn("stored texts unread", "space", s.name, "session", key, "err", err)
		return nil, nil
	}
	return known, partial
}

// storedTexts is what the store already keeps of the session's newest storedWindow messages, for
// provider.ListOptions: the UTF-16 length of each message kept in full (Known) and the text of each kept only in part,
// a block flagged truncated (Partial). A provider that reads long messages in extra requests skips or resumes them.
func (s *Space) storedTexts(ctx context.Context, key string) (known map[string]int, partial map[string]string, err error) {
	page, _, err := s.store.Messages(ctx, key, storedWindow, nil)
	if err != nil || len(page) == 0 {
		return nil, nil, err
	}
	known = make(map[string]int, len(page))
	for _, m := range page {
		if m.ExternalID == "" {
			continue
		}
		text := m.Text()
		if slices.ContainsFunc(m.Blocks, func(b protocol.Block) bool { return b.Truncated }) {
			if partial == nil {
				partial = map[string]string{}
			}
			partial[m.ExternalID] = text
			continue
		}
		n := 0
		for _, r := range text {
			n += utf16.RuneLen(r)
		}
		known[m.ExternalID] = n
	}
	return known, partial, nil
}

// firstSeenEstimate is the time a message without a time of its own is recorded at when a sync first sees it (0: the
// time of the write). The first read of a session finds its history: the list's time for it, no later than the
// session's read time (when the club found it; a coarse "今天" read later says now), so it neither jumps to the top nor counts its old replies unread, however many
// syncs later that read comes. Afterwards a new message arrived since the last read: the list's time when it is
// exact, else (none, or a coarse "2h" that may be earlier than the message) the time of the write.
func firstSeenEstimate(x store.Session, fresh bool, activity int64, approx bool) int64 {
	switch {
	case fresh && activity > 0 && x.ReadTimeMs > 0:
		return min(activity, x.ReadTimeMs)
	case fresh:
		return cmp.Or(activity, x.ReadTimeMs)
	case approx:
		return 0
	default:
		return activity
	}
}

// sessionsDue are the sessions a sync reads, at most 20, in priority order: up to half of them sessions whose list
// gives no time (Muse's main chat, a site read from its links: nothing else tells when they change, so they are read
// at every sync, as when they were listed at the time of the read), sessions whose activity moved since the session
// was last read (or new ones), sessions with a message or send in the last 30 minutes (a bot's profile time does not
// move when it posts), then other sessions among the three read least recently (which have reserved slots), then the
// other timeless ones. Within each group the ones read least recently go first, and a session stays due until it is
// read, so sessions take turns when more are due than one sync reads (twenty side chats dated "今天" are always due).
// activity is the time each session's list row gave (by external id), which counts even when it is too coarse to rank
// by; listed are the sessions the list named.
func (s *Space) sessionsDue(ctx context.Context, acct store.Account, before, sessions []store.Session, activity map[string]int64, listed map[string]bool) ([]store.Session, map[string]bool, error) {
	known := map[string]bool{}
	for _, x := range before {
		known[x.ExternalID] = true
	}
	activeKeys, err := s.store.ActiveSessionKeys(ctx, acct.AccountID, s.now()-hotWindowMs)
	if err != nil {
		return nil, nil, err
	}
	var hot []store.Session
	hotKeys := map[string]bool{}
	for _, x := range sessions {
		if slices.Contains(activeKeys, x.SessionKey) {
			hot = append(hot, x)
			hotKeys[x.SessionKey] = true
		}
	}
	s.mu.Lock()
	var untimed, changed []store.Session
	for _, x := range sessions {
		// Against the session's last successful read: a read that failed saw nothing, so what made it due still does.
		since, read := s.readAt[x.SessionKey]
		if !read {
			since = acct.LastSyncedAt
		}
		switch {
		case listed[x.ExternalID] && activity[x.ExternalID] == 0:
			untimed = append(untimed, x)
		case acct.LastSyncedAt == 0 || !known[x.ExternalID] || x.RankTimeMs >= since || activity[x.ExternalID] >= since:
			changed = append(changed, x)
		}
	}
	leastRecent := func(a, b store.Session) int {
		return cmp.Compare(s.fetchedAt[a.SessionKey], s.fetchedAt[b.SessionKey])
	}
	slices.SortStableFunc(untimed, leastRecent)
	slices.SortStableFunc(changed, leastRecent)
	rotating := slices.Clone(sessions)
	slices.SortStableFunc(rotating, func(a, b store.Session) int {
		return cmp.Or(leastRecent(a, b), strings.Compare(a.SessionKey, b.SessionKey))
	})
	s.mu.Unlock()
	rotating = rotating[:min(len(rotating), rotatePerSync)]
	share := min(len(untimed), sessionsPerSync/2)
	// Kept a place whatever comes before them: the rotation, a share of the sessions the listing gives no time for
	// (whose news only a read finds), and the sessions the owner waits on (hot: just sent to).
	reserved := make(map[string]bool, len(rotating)+share+len(hot))
	for _, x := range slices.Concat(rotating, untimed[:share], hot[:min(len(hot), sessionsPerSync/2)]) {
		reserved[x.SessionKey] = true
	}
	var out []store.Session
	seen := map[string]bool{}
	// In order of who waits: the sessions the owner waits on first, then what changed, then the old sessions the
	// listing gives no time for. A site that paces its reads (ChatGPT) defers whatever comes late in the round, and that
	// must never be the session waiting for its answer (0.7.50 read the untimed old sessions first).
	for _, x := range slices.Concat(hot, changed, untimed[:share], rotating, untimed[share:]) {
		if seen[x.SessionKey] {
			continue
		}
		if !reserved[x.SessionKey] && len(out)+len(reserved) >= sessionsPerSync {
			continue
		}
		delete(reserved, x.SessionKey)
		seen[x.SessionKey] = true
		out = append(out, x)
	}
	return out, hotKeys, nil
}

// changedKeys is what an updated event names: nil (the list) when sessions were added or changed.
func changedKeys(listChanged int, touched []string) []string {
	if listChanged > 0 {
		return nil
	}
	return touched
}
