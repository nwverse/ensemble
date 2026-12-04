package core

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// A session has two unread states, as Open Lark keeps a chat's local read position next to Feishu's: Ensemble's own
// (store.Session.UnreadCount, the replies the owner has not seen in Ensemble) and the service's (PlatformUnread, what
// the service's own app shows: a Gemini task's unread badge, a Dot room's unread mark, a Duet channel's unread count,
// a Grok Bot's unread count). The space's unread sync mode says whether a read on one side clears the other.

// UnreadSync is how a session's two unread states follow each other.
type UnreadSync string

const (
	// UnreadSyncTwoWay: a read on either side clears the other.
	UnreadSyncTwoWay UnreadSync = "two_way"
	// UnreadSyncFromPlatform: Ensemble follows the service (a session read in the service's app is read in
	// Ensemble); a read in Ensemble leaves the service's mark alone.
	UnreadSyncFromPlatform UnreadSync = "platform_to_ensemble"
	// UnreadSyncToPlatform: a session read in Ensemble is cleared in the service's app; a read there leaves
	// Ensemble's unread alone.
	UnreadSyncToPlatform UnreadSync = "ensemble_to_platform"
	// UnreadSyncIndependent: each side keeps its own unread state.
	UnreadSyncIndependent UnreadSync = "independent"

	// DefaultUnreadSync is two-way: the owner asked for one unread state across Ensemble and the services' apps, and
	// the clearing it adds is light (one request, or one page open for Muse) and rate-limited, only for a session the
	// service shows unread when the owner read it in Ensemble, never a message sent or a session changed.
	DefaultUnreadSync = UnreadSyncTwoWay
)

// UnreadSyncModes are the modes, the default first.
var UnreadSyncModes = []UnreadSync{UnreadSyncTwoWay, UnreadSyncFromPlatform, UnreadSyncToPlatform, UnreadSyncIndependent}

// ParseUnreadSync reads a mode; "" is the default, anything unknown is not ok.
func ParseUnreadSync(v string) (UnreadSync, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultUnreadSync, true
	}
	for _, m := range UnreadSyncModes {
		if string(m) == v {
			return m, true
		}
	}
	return DefaultUnreadSync, false
}

// FollowsPlatform says a read in the service's app clears Ensemble's unread.
func (m UnreadSync) FollowsPlatform() bool {
	return m == UnreadSyncTwoWay || m == UnreadSyncFromPlatform
}

// ClearsPlatform says a read in Ensemble clears the service's own unread mark.
func (m UnreadSync) ClearsPlatform() bool {
	return m == UnreadSyncTwoWay || m == UnreadSyncToPlatform
}

// SetUnreadSync sets every space's unread sync mode (the extension's unread_sync setting); an unknown mode is the
// default.
func (c *Club) SetUnreadSync(m UnreadSync) {
	if _, ok := ParseUnreadSync(string(m)); !ok || m == "" {
		m = DefaultUnreadSync
	}
	c.unreadSync.Store(string(m))
}

// UnreadSync is the unread sync mode in force.
func (c *Club) UnreadSync() UnreadSync {
	if v, ok := c.unreadSync.Load().(string); ok && v != "" {
		return UnreadSync(v)
	}
	return DefaultUnreadSync
}

// The limits of clearing the services' unread marks: a cleared mark is one request (or, for Muse, one page open) on
// the owner's account, so at most one every unreadClearGap per account and unreadClearPerHour an hour; a read the
// service has not shown unread yet waits at most unreadWantTTL for a list to show it.
const (
	unreadClearGap     = 10 * time.Second
	unreadClearPerHour = 60
	unreadClearTimeout = 90 * time.Second
	unreadWantTTL      = 30 * time.Minute
)

// unreadClears is a space's pending and running clears of the services' unread marks.
type unreadClears struct {
	want    map[string]int64   // session key -> when the owner read it in Ensemble
	running map[string]bool    // session key -> a clear is running
	recent  map[string][]int64 // account id -> when its clears started, the last hour
}

func (u *unreadClears) init() {
	if u.want == nil {
		u.want, u.running, u.recent = map[string]int64{}, map[string]bool{}, map[string][]int64{}
	}
}

// noteEnsembleRead is a session the owner read in Ensemble (mark_read, or a send): when the mode clears the
// service's mark and the service can, it is cleared now if the service shows it unread, or as soon as a list shows
// it (until unreadWantTTL).
func (s *Space) noteEnsembleRead(ctx context.Context, sess store.Session, now int64) {
	if !s.club.UnreadSync().ClearsPlatform() {
		return
	}
	adapter, ok := s.club.opts.Registry.Get(sess.Provider)
	if !ok || !provider.CanClearUnread(adapter) {
		return
	}
	s.mu.Lock()
	s.unread.init()
	s.unread.want[sess.SessionKey] = now
	s.mu.Unlock()
	if sess.PlatformUnreadKnown && sess.PlatformUnread > 0 {
		s.clearPlatformUnread(ctx, adapter, sess, now)
	}
}

// reconcileUnread applies the unread sync mode to an account's sessions after a sync read its list at listAt
// (listed): a session the service now shows read clears Ensemble's unread up to listAt (platform → Ensemble), and a
// session the owner read in Ensemble that the service still shows unread is cleared there (Ensemble → platform). It
// answers the sessions whose Ensemble unread it cleared.
func (s *Space) reconcileUnread(ctx context.Context, adapter provider.Adapter, acct store.Account, listAt int64,
	listed []provider.RemoteSession) ([]string, error) {
	reported := map[string]provider.RemoteSession{}
	for _, r := range listed {
		if r.UnreadKnown {
			reported[SessionKey(acct.Provider, acct.AccountID, r.ExternalID)] = r
		}
	}
	if len(reported) == 0 {
		return nil, nil
	}
	mode := s.club.UnreadSync()
	sessions, err := s.store.AccountSessions(ctx, acct.AccountID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	var read []string
	for _, x := range sessions {
		r, ok := reported[x.SessionKey]
		if !ok {
			continue
		}
		// Platform → Ensemble. A service whose sync reads open the session (Muse) clears its own mark at every read,
		// so its "read" says nothing about the owner and is never followed.
		if mode.FollowsPlatform() && r.Unread <= 0 && x.UnreadCount > 0 && !provider.ReadingClearsUnread(adapter) {
			changed, err := s.store.MarkReadThrough(ctx, x.SessionKey, listAt, now)
			if err != nil {
				return read, err
			}
			if changed {
				read = append(read, x.SessionKey)
			}
		}
		// Ensemble → platform.
		s.mu.Lock()
		s.unread.init()
		at, wanted := s.unread.want[x.SessionKey]
		switch {
		case !wanted:
		case !mode.ClearsPlatform() || now-at > unreadWantTTL.Milliseconds() || r.Unread <= 0:
			delete(s.unread.want, x.SessionKey)
			wanted = false
		case x.RankTimeMs > at:
			// Something came after the owner's read: the service's mark is for it, and it stays unread.
			delete(s.unread.want, x.SessionKey)
			wanted = false
		}
		s.mu.Unlock()
		if wanted {
			s.clearPlatformUnread(ctx, adapter, x, now)
		}
	}
	return read, nil
}

// clearPlatformUnread clears the service's own unread mark of sess in the background, within the per-account
// limits; a clear the limits hold back stays wanted for the next list.
func (s *Space) clearPlatformUnread(_ context.Context, adapter provider.Adapter, sess store.Session, now int64) {
	clearer, ok := provider.As[provider.UnreadClearer](adapter, provider.CapUnread)
	if !ok || !provider.CanClearUnread(adapter) {
		return
	}
	s.mu.Lock()
	s.unread.init()
	if s.unread.running[sess.SessionKey] {
		s.mu.Unlock()
		return
	}
	var recent []int64
	for _, t := range s.unread.recent[sess.AccountID] {
		if now-t < time.Hour.Milliseconds() {
			recent = append(recent, t)
		}
	}
	s.unread.recent[sess.AccountID] = recent
	if len(recent) >= unreadClearPerHour || (len(recent) > 0 && now-recent[len(recent)-1] < unreadClearGap.Milliseconds()) {
		s.mu.Unlock()
		return
	}
	s.unread.recent[sess.AccountID] = append(recent, now)
	s.unread.running[sess.SessionKey] = true
	s.mu.Unlock()
	s.club.goTracked(func() {
		defer func() {
			s.mu.Lock()
			delete(s.unread.running, sess.SessionKey)
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(s.club.ctx, unreadClearTimeout)
		defer cancel()
		if !s.syncable(ctx, sess.AccountID) {
			return
		}
		cred, found, err := s.vault.Get(ctx, sess.AccountID)
		if err != nil || !found {
			return
		}
		err = s.withBrowserOp(ctx, adapter, cred, sess.AccountID, false, func() error {
			return clearer.ClearUnread(ctx, cred, provider.SessionRef{ExternalID: sess.ExternalID, Ref: sess.Ref})
		})
		if err != nil {
			code := provider.CodeOf(err)
			s.log().Warn("unread clear failed", "space", s.name, "account", sess.AccountID, "provider", sess.Provider,
				"session", sess.SessionKey, "code", code)
			// A refused credential or a human check waits for the owner: nothing is retried until they act.
			if code == provider.CodeAuthFailed || code == provider.CodeHumanCheck {
				s.mu.Lock()
				delete(s.unread.want, sess.SessionKey)
				s.mu.Unlock()
			}
			return
		}
		s.mu.Lock()
		delete(s.unread.want, sess.SessionKey)
		s.mu.Unlock()
		if err := s.store.SetPlatformUnread(ctx, sess.SessionKey, 0, s.now()); err == nil {
			s.notify([]string{sess.SessionKey})
		}
	})
}

// UnreadSyncInfo is the unread sync state club.info-like callers show: the mode and, per provider, whether its
// lists report the service's unread state and whether Ensemble can clear it there.
type UnreadSyncInfo struct {
	Mode      UnreadSync
	Reads     bool
	Clears    bool
	SelfReads bool // reading a session in a sync clears the service's mark (Muse)
}

// UnreadSyncFor is the unread sync state of provider name.
func (s *Space) UnreadSyncFor(name string) UnreadSyncInfo {
	info := UnreadSyncInfo{Mode: s.club.UnreadSync()}
	if a, ok := s.club.opts.Registry.Get(name); ok {
		info.Reads, info.Clears, info.SelfReads = provider.ReportsUnread(a), provider.CanClearUnread(a), provider.ReadingClearsUnread(a)
	}
	return info
}
