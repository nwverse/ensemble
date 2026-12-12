package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/store"
)

// Always-allow lease limits. A lease is the owner's explicit "always allow development command cards of this session"
// (store.AlwaysAllowLease), granted only through a phone card; see EvaluateAlwaysAllowCard for what it covers.
const (
	// AlwaysAllowSessionTTLMs caps a "session" scope lease: the current working session, not forever.
	AlwaysAllowSessionTTLMs = 24 * 3_600_000
	MinAlwaysAllowTTLMs     = 60_000
	MaxAlwaysAllowTTLMs     = 30 * 24 * 3_600_000
	MaxAlwaysAllowTurns     = 1000
)

// AlwaysAllowScopes are the scopes a lease may have.
var AlwaysAllowScopes = []string{store.AlwaysAllowScopeSession, store.AlwaysAllowScopeTTL, store.AlwaysAllowScopeTurns,
	store.AlwaysAllowScopeUntilRevoked}

// NewAlwaysAllowLeaseID is a random always-allow lease id ("aal_" + 16 hex digits).
func NewAlwaysAllowLeaseID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "aal_" + hex.EncodeToString(b[:])
}

// AlwaysAllowGrant asks for a new always-allow lease.
type AlwaysAllowGrant struct {
	AccountID  string
	SessionKey string
	// AccountWide covers every session of AccountID (SessionKey then must be empty or of that account; it is only
	// used to find the account).
	AccountWide bool
	Scope       string
	TTL         string
	TTLMs       int64
	MaxTurns    int
	Note        string
	// GrantedVia and Tool are recorded in the lease and the audit.
	GrantedVia string
	Tool       string
}

// AlwaysAllowLeaseView is a lease as tools, the CLI and the audit show it.
type AlwaysAllowLeaseView struct {
	LeaseID        string `json:"lease_id"`
	AccountID      string `json:"account_id"`
	SessionKey     string `json:"session_key,omitempty"`
	SessionTitle   string `json:"session_title,omitempty"`
	AccountWide    bool   `json:"account_wide"`
	Scope          string `json:"scope"`
	Status         string `json:"status"`
	CreatedAt      int64  `json:"created_at"`
	ExpiresAt      int64  `json:"expires_at,omitempty"`
	MaxTurns       int    `json:"max_turns,omitempty"`
	UsedTurns      int    `json:"used_turns"`
	RemainingTurns int    `json:"remaining_turns"`
	GrantedVia     string `json:"granted_via,omitempty"`
	RevokedAt      int64  `json:"revoked_at,omitempty"`
	RevokeReason   string `json:"revoke_reason,omitempty"`
	Note           string `json:"note,omitempty"`
}

// AlwaysAllowView is l as shown at now.
func AlwaysAllowView(l store.AlwaysAllowLease, sessionTitle string, now int64) AlwaysAllowLeaseView {
	return AlwaysAllowLeaseView{LeaseID: l.LeaseID, AccountID: l.AccountID, SessionKey: l.SessionKey, SessionTitle: sessionTitle,
		AccountWide: l.AccountWide(), Scope: l.Scope, Status: l.Status(now), CreatedAt: l.CreatedAt, ExpiresAt: l.ExpiresAt,
		MaxTurns: l.MaxTurns, UsedTurns: l.UsedTurns, RemainingTurns: l.RemainingTurns(),
		GrantedVia: l.GrantedVia, RevokedAt: l.RevokedAt, RevokeReason: l.RevokeReason, Note: l.Note}
}

// ParseAlwaysAllowTTL is ttl ("90m", "8h", "7d" or a Go duration) or ttlMs in milliseconds, 0 when neither is set.
func ParseAlwaysAllowTTL(ttl string, ttlMs int64) (int64, error) {
	ttl = strings.TrimSpace(ttl)
	ms := ttlMs
	if ttl != "" {
		if days, ok := strings.CutSuffix(ttl, "d"); ok {
			n := 0
			if _, err := fmt.Sscanf(days, "%d", &n); err != nil || fmt.Sprint(n) != days {
				return 0, badInput(fmt.Sprintf("invalid always-allow ttl %q (use e.g. 30m, 8h or 7d)", ttl))
			}
			ms = int64(n) * 24 * 3_600_000
		} else {
			d, err := time.ParseDuration(ttl)
			if err != nil {
				return 0, badInput(fmt.Sprintf("invalid always-allow ttl %q (use e.g. 30m, 8h or 7d)", ttl))
			}
			ms = d.Milliseconds()
		}
	}
	if ms == 0 {
		return 0, nil
	}
	if ms < MinAlwaysAllowTTLMs || ms > MaxAlwaysAllowTTLMs {
		return 0, badInput("always-allow ttl must be between 1m and 30d")
	}
	return ms, nil
}

// NormalizeAlwaysAllow checks a grant's scope, ttl and turn cap and fills in the defaults: the scope ("" is session,
// or until_revoked account wide) and the lease's ttl in ms (0: no expiry).
func NormalizeAlwaysAllow(scope string, accountWide bool, ttl string, ttlMs int64, maxTurns int) (string, int64, error) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		scope = store.AlwaysAllowScopeSession
		if accountWide {
			scope = store.AlwaysAllowScopeUntilRevoked
		}
	}
	if !slices.Contains(AlwaysAllowScopes, scope) {
		return "", 0, badInput("scope must be session, ttl, turns or until_revoked")
	}
	if accountWide && scope == store.AlwaysAllowScopeSession {
		return "", 0, badInput("an account-wide lease cannot have the session scope")
	}
	ms, err := ParseAlwaysAllowTTL(ttl, ttlMs)
	if err != nil {
		return "", 0, err
	}
	if maxTurns < 0 || maxTurns > MaxAlwaysAllowTurns {
		return "", 0, badInput(fmt.Sprintf("max_turns must be between 1 and %d", MaxAlwaysAllowTurns))
	}
	switch scope {
	case store.AlwaysAllowScopeSession:
		if ms == 0 || ms > AlwaysAllowSessionTTLMs {
			ms = AlwaysAllowSessionTTLMs
		}
	case store.AlwaysAllowScopeTTL:
		if ms == 0 {
			return "", 0, badInput("the ttl scope needs ttl (e.g. 8h)")
		}
	case store.AlwaysAllowScopeTurns:
		if maxTurns == 0 {
			return "", 0, badInput("the turns scope needs max_turns")
		}
	case store.AlwaysAllowScopeUntilRevoked:
		if ms != 0 || maxTurns != 0 {
			return "", 0, badInput("until_revoked takes neither ttl nor max_turns")
		}
	}
	return scope, ms, nil
}

// GrantAlwaysAllow creates (or replaces) an always-allow lease. The caller has the owner's yes on a phone card; the
// space only checks the request is well-formed and the session can be written to.
func (s *Space) GrantAlwaysAllow(ctx context.Context, g AlwaysAllowGrant) (AlwaysAllowLeaseView, error) {
	scope, ttlMs, err := NormalizeAlwaysAllow(g.Scope, g.AccountWide, g.TTL, g.TTLMs, g.MaxTurns)
	if err != nil {
		return AlwaysAllowLeaseView{}, err
	}
	accountID := strings.TrimSpace(g.AccountID)
	key := strings.TrimSpace(g.SessionKey)
	title := ""
	if key != "" {
		sess, err := s.requireSession(ctx, key)
		if err != nil {
			return AlwaysAllowLeaseView{}, err
		}
		if accountID != "" && accountID != sess.AccountID {
			return AlwaysAllowLeaseView{}, protocol.Conflict("session does not belong to account").Because(protocol.ReasonAccountMismatch)
		}
		if !sess.CanSend {
			return AlwaysAllowLeaseView{}, protocol.Conflict("this session is read-only").Because(protocol.ReasonSessionReadOnly)
		}
		if active, err := s.AssistantSessionKeys(ctx); err == nil && active[sess.SessionKey] {
			return AlwaysAllowLeaseView{}, badInput("cannot grant always-allow on the main assistant's backing session")
		}
		accountID, title = sess.AccountID, sess.Title
	}
	if accountID == "" {
		return AlwaysAllowLeaseView{}, badInput("session_key is required (or account_id with account_wide)")
	}
	acct, err := s.requireAccount(ctx, accountID)
	if err != nil {
		return AlwaysAllowLeaseView{}, err
	}
	if g.AccountWide {
		key, title = "", ""
	} else if key == "" {
		return AlwaysAllowLeaseView{}, badInput("session_key is required unless account_wide is set")
	}
	note := strings.TrimSpace(g.Note)
	if len(utf16.Encode([]rune(note))) > maxLeaseNoteChars {
		return AlwaysAllowLeaseView{}, badInput("note is longer than 200 characters")
	}
	now := s.now()
	row := store.AlwaysAllowLease{LeaseID: NewAlwaysAllowLeaseID(), AccountID: acct.AccountID, SessionKey: key, Scope: scope,
		CreatedAt: now, MaxTurns: g.MaxTurns, GrantedVia: g.GrantedVia, Note: note,
		UpdatedAt: now}
	if ttlMs > 0 {
		row.ExpiresAt = now + ttlMs
	}
	if err := s.store.PutAlwaysAllowLease(ctx, row); err != nil {
		return AlwaysAllowLeaseView{}, err
	}
	ctrl, _ := ParseControl(acct.AssistantControl)
	s.RecordAudit(AuditEntry{TimeMs: now, AccountID: acct.AccountID, SessionKey: key, Tool: g.Tool, Operation: OpManage,
		Level: ctrl, Verdict: Allow, LeaseID: row.LeaseID, LeaseMax: row.MaxTurns, Guard: "always_allow_granted",
		Mode: scope, Reason: "owner_grant_always_allow_via_" + g.GrantedVia})
	if key != "" {
		s.notify([]string{key})
	}
	return AlwaysAllowView(row, title, now), nil
}

// AlwaysAllowLeases lists leases of accountID ("" for every account), only those covering sessionKey when it is
// set, only active ones when activeOnly; newest first.
func (s *Space) AlwaysAllowLeases(ctx context.Context, accountID, sessionKey string, activeOnly bool) ([]AlwaysAllowLeaseView, error) {
	rows, err := s.store.AlwaysAllowLeases(ctx, strings.TrimSpace(accountID))
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]AlwaysAllowLeaseView, 0, len(rows))
	titles := map[string]string{}
	sessionKey = strings.TrimSpace(sessionKey)
	sessionAccount := ""
	if sessionKey != "" {
		if sess, ok, _ := s.store.Session(ctx, sessionKey); ok {
			sessionAccount = sess.AccountID
		}
	}
	for _, r := range rows {
		if activeOnly && !r.IsActive(now) {
			continue
		}
		if sessionKey != "" && r.SessionKey != sessionKey && !(r.AccountWide() && r.AccountID == sessionAccount) {
			continue
		}
		title, seen := titles[r.SessionKey]
		if !seen && r.SessionKey != "" {
			if sess, ok, _ := s.store.Session(ctx, r.SessionKey); ok {
				title = sess.Title
			}
			titles[r.SessionKey] = title
		}
		out = append(out, AlwaysAllowView(r, title, now))
	}
	return out, nil
}

// ActiveAlwaysAllow is the active lease covering sessionKey of accountID now, if any.
func (s *Space) ActiveAlwaysAllow(ctx context.Context, accountID, sessionKey string) (store.AlwaysAllowLease, bool, error) {
	if strings.TrimSpace(sessionKey) == "" || strings.TrimSpace(accountID) == "" {
		return store.AlwaysAllowLease{}, false, nil
	}
	return s.store.ActiveAlwaysAllowLease(ctx, accountID, sessionKey, s.now())
}

// ConsumeAlwaysAllow atomically counts one auto-allowed card on leaseID, only while it is active. A retry of the same
// non-empty requestID returns the lease as it is without counting again.
func (s *Space) ConsumeAlwaysAllow(ctx context.Context, leaseID, requestID string) (store.AlwaysAllowLease, bool, error) {
	now := s.now()
	s.mu.Lock()
	if requestID != "" {
		if s.consumedReqAAL == nil {
			s.consumedReqAAL = map[string]consumedLeaseEntry{}
		}
		for k, e := range s.consumedReqAAL {
			if now-e.at > localEchoWindowMs {
				delete(s.consumedReqAAL, k)
			}
		}
		if entry, ok := s.consumedReqAAL[requestID]; ok && entry.leaseID == leaseID {
			s.mu.Unlock()
			l, found, err := s.store.AlwaysAllowLease(ctx, leaseID)
			return l, found && l.RevokedAt == 0, err
		}
	}
	row, ok, err := s.store.ConsumeAlwaysAllowLease(ctx, leaseID, now)
	if err != nil || !ok {
		s.mu.Unlock()
		return store.AlwaysAllowLease{}, false, err
	}
	if requestID != "" {
		s.consumedReqAAL[requestID] = consumedLeaseEntry{leaseID: row.LeaseID, at: now}
	}
	s.mu.Unlock()
	return row, true, nil
}

// AlwaysAllowRevoke asks to revoke leases: one by LeaseID, else every lease of SessionKey and/or AccountID, else (All)
// every lease of the space.
type AlwaysAllowRevoke struct {
	LeaseID    string
	AccountID  string
	SessionKey string
	All        bool
	Reason     string
	Tool       string
}

// RevokeAlwaysAllow revokes leases at once (no confirmation: taking a permission back is always the owner's to do,
// and safe). It returns how many it revoked.
func (s *Space) RevokeAlwaysAllow(ctx context.Context, r AlwaysAllowRevoke) (int, error) {
	reason := strings.TrimSpace(r.Reason)
	if reason == "" {
		reason = "manual"
	}
	leaseID, accountID, key := strings.TrimSpace(r.LeaseID), strings.TrimSpace(r.AccountID), strings.TrimSpace(r.SessionKey)
	now := s.now()
	if leaseID != "" {
		cur, ok, err := s.store.AlwaysAllowLease(ctx, leaseID)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, protocol.NotFound("no such always-allow lease").Because(protocol.ReasonLeaseNotFound)
		}
		if accountID != "" && cur.AccountID != accountID {
			return 0, protocol.Conflict("lease does not belong to account").Because(protocol.ReasonAccountMismatch)
		}
		row, changed, err := s.store.RevokeAlwaysAllowLease(ctx, leaseID, reason, now)
		if err != nil {
			return 0, err
		}
		if !changed {
			return 0, nil
		}
		s.RecordAudit(AuditEntry{TimeMs: now, AccountID: row.AccountID, SessionKey: row.SessionKey, Tool: r.Tool,
			Operation: OpManage, Verdict: Allow, LeaseID: row.LeaseID, LeaseUsed: row.UsedTurns, LeaseMax: row.MaxTurns,
			Guard: "always_allow_revoked", Mode: row.Scope, Reason: "owner_revoke_always_allow:" + reason})
		if row.SessionKey != "" {
			s.notify([]string{row.SessionKey})
		}
		return 1, nil
	}
	if accountID == "" && key == "" && !r.All {
		return 0, badInput("lease_id, session_key, account_id or all is required")
	}
	n, err := s.store.RevokeAlwaysAllowLeases(ctx, accountID, key, reason, now)
	if err != nil {
		return 0, err
	}
	s.RecordAudit(AuditEntry{TimeMs: now, AccountID: accountID, SessionKey: key, Tool: r.Tool, Operation: OpManage,
		Verdict: Allow, Guard: "always_allow_revoked", Reason: fmt.Sprintf("owner_revoke_always_allow:%s(%d)", reason, n)})
	if n > 0 {
		s.notify(nil)
	}
	return n, nil
}
