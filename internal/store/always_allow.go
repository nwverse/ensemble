package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// AlwaysAllowLease scopes.
const (
	// AlwaysAllowScopeSession lasts for the current session only (bounded by core's session cap).
	AlwaysAllowScopeSession = "session"
	// AlwaysAllowScopeTTL lasts for an explicit duration.
	AlwaysAllowScopeTTL = "ttl"
	// AlwaysAllowScopeTurns lasts for an explicit number of auto-allowed cards.
	AlwaysAllowScopeTurns = "turns"
	// AlwaysAllowScopeUntilRevoked lasts until the owner revokes it.
	AlwaysAllowScopeUntilRevoked = "until_revoked"
)

// AlwaysAllowLease is the owner's explicit "always allow" for development command cards of one session (or, account
// wide, of every session of one account): while it is active, a card that clears core.EvaluateAlwaysAllowCard may be
// allowed through the hub's guarded auto-confirm without a phone card. It never lifts a hard red line.
type AlwaysAllowLease struct {
	LeaseID    string
	AccountID  string
	SessionKey string // "" for an account-wide lease
	Scope      string
	CreatedAt  int64
	ExpiresAt  int64 // 0: no expiry
	MaxTurns   int   // 0: no turn cap
	UsedTurns  int
	// GrantedVia is how the owner granted it: the phone card of club_agent_action_resolve (always_allow) or of
	// club_agent_always_allow_grant.
	GrantedVia   string
	RevokedAt    int64
	RevokeReason string
	Note         string
	UpdatedAt    int64
}

// AccountWide reports whether the lease covers every session of its account.
func (l AlwaysAllowLease) AccountWide() bool { return l.SessionKey == "" }

// Status is the lease's effective status at now (Unix ms): LeaseActive, LeaseExpired, LeaseExhausted or LeaseRevoked.
func (l AlwaysAllowLease) Status(now int64) string {
	switch {
	case l.RevokedAt > 0:
		return LeaseRevoked
	case l.ExpiresAt > 0 && l.ExpiresAt <= now:
		return LeaseExpired
	case l.MaxTurns > 0 && l.UsedTurns >= l.MaxTurns:
		return LeaseExhausted
	default:
		return LeaseActive
	}
}

// IsActive reports whether the lease is unrevoked, unexpired at now and has turns left.
func (l AlwaysAllowLease) IsActive(now int64) bool { return l.Status(now) == LeaseActive }

// Covers reports whether the lease applies to sessionKey of accountID.
func (l AlwaysAllowLease) Covers(accountID, sessionKey string) bool {
	return l.AccountID == accountID && sessionKey != "" && (l.SessionKey == "" || l.SessionKey == sessionKey)
}

// RemainingTurns is how many turns are left, or -1 with no turn cap.
func (l AlwaysAllowLease) RemainingTurns() int {
	if l.MaxTurns <= 0 {
		return -1
	}
	return max(0, l.MaxTurns-l.UsedTurns)
}

// compareAlwaysAllowDesc orders newest first.
func compareAlwaysAllowDesc(a, b AlwaysAllowLease) int {
	return cmp.Or(cmp.Compare(b.CreatedAt, a.CreatedAt), strings.Compare(b.LeaseID, a.LeaseID))
}

// pickAlwaysAllow is the lease that decides for sessionKey among active ones: the session's own lease before an
// account-wide one, newest first.
func pickAlwaysAllow(rows []AlwaysAllowLease, accountID, sessionKey string, now int64) (AlwaysAllowLease, bool) {
	var best AlwaysAllowLease
	found := false
	for _, l := range rows {
		if !l.Covers(accountID, sessionKey) || !l.IsActive(now) {
			continue
		}
		if !found || (best.AccountWide() && !l.AccountWide()) ||
			(best.AccountWide() == l.AccountWide() && compareAlwaysAllowDesc(l, best) < 0) {
			best, found = l, true
		}
	}
	return best, found
}

// ---- Memory ----

func (m *Memory) aalLocked() map[string]AlwaysAllowLease {
	if m.aals == nil {
		m.aals = map[string]AlwaysAllowLease{}
	}
	return m.aals
}

func (m *Memory) PutAlwaysAllowLease(_ context.Context, l AlwaysAllowLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l.UpdatedAt == 0 {
		l.UpdatedAt = l.CreatedAt
	}
	rows := m.aalLocked()
	for id, old := range rows {
		if old.AccountID == l.AccountID && old.SessionKey == l.SessionKey && id != l.LeaseID && old.RevokedAt == 0 {
			old.RevokedAt, old.RevokeReason, old.UpdatedAt = l.CreatedAt, "replaced", l.CreatedAt
			rows[id] = old
		}
	}
	rows[l.LeaseID] = l
	return nil
}

func (m *Memory) AlwaysAllowLease(_ context.Context, leaseID string) (AlwaysAllowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.aalLocked()[leaseID]
	return l, ok, nil
}

func (m *Memory) AlwaysAllowLeases(_ context.Context, accountID string) ([]AlwaysAllowLease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AlwaysAllowLease
	for _, l := range m.aalLocked() {
		if accountID == "" || l.AccountID == accountID {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, compareAlwaysAllowDesc)
	return out, nil
}

func (m *Memory) ActiveAlwaysAllowLease(_ context.Context, accountID, sessionKey string, now int64) (AlwaysAllowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := make([]AlwaysAllowLease, 0, len(m.aals))
	for _, l := range m.aalLocked() {
		rows = append(rows, l)
	}
	l, ok := pickAlwaysAllow(rows, accountID, sessionKey, now)
	return l, ok, nil
}

func (m *Memory) ConsumeAlwaysAllowLease(_ context.Context, leaseID string, now int64) (AlwaysAllowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := m.aalLocked()
	l, ok := rows[leaseID]
	if !ok || !l.IsActive(now) {
		return AlwaysAllowLease{}, false, nil
	}
	l.UsedTurns++
	l.UpdatedAt = now
	rows[leaseID] = l
	return l, true, nil
}

func (m *Memory) RevokeAlwaysAllowLease(_ context.Context, leaseID, reason string, now int64) (AlwaysAllowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows := m.aalLocked()
	l, ok := rows[leaseID]
	if !ok || l.RevokedAt != 0 {
		return AlwaysAllowLease{}, false, nil
	}
	l.RevokedAt, l.RevokeReason, l.UpdatedAt = now, cmp.Or(reason, "manual"), now
	rows[leaseID] = l
	return l, true, nil
}

func (m *Memory) RevokeAlwaysAllowLeases(_ context.Context, accountID, sessionKey, reason string, now int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	rows := m.aalLocked()
	for id, l := range rows {
		if l.RevokedAt != 0 || (accountID != "" && l.AccountID != accountID) || (sessionKey != "" && l.SessionKey != sessionKey) {
			continue
		}
		l.RevokedAt, l.RevokeReason, l.UpdatedAt = now, cmp.Or(reason, "manual"), now
		rows[id] = l
		n++
	}
	return n, nil
}

// ---- SQLite ----

const alwaysAllowSchema = `
CREATE TABLE IF NOT EXISTS agent_always_allow_leases (
  lease_id text PRIMARY KEY NOT NULL,
  account_id text NOT NULL,
  session_key text NOT NULL DEFAULT '',
  scope text NOT NULL,
  created_at integer NOT NULL,
  expires_at integer NOT NULL DEFAULT 0,
  max_turns integer NOT NULL DEFAULT 0,
  used_turns integer NOT NULL DEFAULT 0,
  granted_via text NOT NULL DEFAULT '',
  revoked_at integer NOT NULL DEFAULT 0,
  revoke_reason text NOT NULL DEFAULT '',
  note text NOT NULL DEFAULT '',
  updated_at integer NOT NULL
);
CREATE INDEX IF NOT EXISTS agent_always_allow_leases_account_idx ON agent_always_allow_leases (account_id, session_key, created_at DESC);
`

const alwaysAllowColumns = `lease_id, account_id, session_key, scope, created_at, expires_at, max_turns, used_turns,
  granted_via, revoked_at, revoke_reason, note, updated_at`

// alwaysAllowActiveSQL is the active-lease condition (?1 = now).
const alwaysAllowActiveSQL = `revoked_at = 0 AND (expires_at = 0 OR expires_at > ?1) AND (max_turns = 0 OR used_turns < max_turns)`

func isNoAlwaysAllowTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: agent_always_allow_leases")
}

func scanAlwaysAllow(r scanner) (AlwaysAllowLease, error) {
	var l AlwaysAllowLease
	err := r.Scan(&l.LeaseID, &l.AccountID, &l.SessionKey, &l.Scope, &l.CreatedAt, &l.ExpiresAt, &l.MaxTurns, &l.UsedTurns,
		&l.GrantedVia, &l.RevokedAt, &l.RevokeReason, &l.Note, &l.UpdatedAt)
	return l, err
}

type sqlQuerier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

func alwaysAllowRows(ctx context.Context, db sqlQuerier, q string, args ...any) ([]AlwaysAllowLease, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		if isNoAlwaysAllowTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []AlwaysAllowLease
	for rows.Next() {
		l, err := scanAlwaysAllow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func oneAlwaysAllow(ctx context.Context, db sqlQuerier, q string, args ...any) (AlwaysAllowLease, bool, error) {
	rows, err := alwaysAllowRows(ctx, db, q, args...)
	if err != nil || len(rows) == 0 {
		return AlwaysAllowLease{}, false, err
	}
	return rows[0], true, nil
}

func (s *SQLite) PutAlwaysAllowLease(ctx context.Context, l AlwaysAllowLease) error {
	if l.UpdatedAt == 0 {
		l.UpdatedAt = l.CreatedAt
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_always_allow_leases SET revoked_at = ?1, revoke_reason = 'replaced', updated_at = ?1
			WHERE account_id = ?2 AND session_key = ?3 AND lease_id <> ?4 AND revoked_at = 0`,
			l.CreatedAt, l.AccountID, l.SessionKey, l.LeaseID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO agent_always_allow_leases (`+alwaysAllowColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, l.LeaseID, l.AccountID, l.SessionKey, l.Scope, l.CreatedAt,
			l.ExpiresAt, l.MaxTurns, l.UsedTurns, l.GrantedVia, l.RevokedAt, l.RevokeReason,
			l.Note, l.UpdatedAt)
		return err
	})
}

func (s *SQLite) AlwaysAllowLease(ctx context.Context, leaseID string) (AlwaysAllowLease, bool, error) {
	return oneAlwaysAllow(ctx, s.db, `SELECT `+alwaysAllowColumns+` FROM agent_always_allow_leases WHERE lease_id = ?`, leaseID)
}

func (s *SQLite) AlwaysAllowLeases(ctx context.Context, accountID string) ([]AlwaysAllowLease, error) {
	return alwaysAllowRows(ctx, s.db, `SELECT `+alwaysAllowColumns+` FROM agent_always_allow_leases
		WHERE ?1 = '' OR account_id = ?1 ORDER BY created_at DESC, lease_id DESC`, accountID)
}

func (s *SQLite) ActiveAlwaysAllowLease(ctx context.Context, accountID, sessionKey string, now int64) (AlwaysAllowLease, bool, error) {
	if sessionKey == "" {
		return AlwaysAllowLease{}, false, nil
	}
	return oneAlwaysAllow(ctx, s.db, `SELECT `+alwaysAllowColumns+` FROM agent_always_allow_leases
		WHERE account_id = ?2 AND (session_key = ?3 OR session_key = '') AND `+alwaysAllowActiveSQL+`
		ORDER BY (session_key = '') ASC, created_at DESC, lease_id DESC LIMIT 1`, now, accountID, sessionKey)
}

func (s *SQLite) ConsumeAlwaysAllowLease(ctx context.Context, leaseID string, now int64) (AlwaysAllowLease, bool, error) {
	return oneAlwaysAllow(ctx, s.db, `UPDATE agent_always_allow_leases SET used_turns = used_turns + 1, updated_at = ?1
		WHERE lease_id = ?2 AND `+alwaysAllowActiveSQL+` RETURNING `+alwaysAllowColumns, now, leaseID)
}

func (s *SQLite) RevokeAlwaysAllowLease(ctx context.Context, leaseID, reason string, now int64) (AlwaysAllowLease, bool, error) {
	return oneAlwaysAllow(ctx, s.db, `UPDATE agent_always_allow_leases SET revoked_at = ?1, revoke_reason = ?2, updated_at = ?1
		WHERE lease_id = ?3 AND revoked_at = 0 RETURNING `+alwaysAllowColumns, now, cmp.Or(reason, "manual"), leaseID)
}

func (s *SQLite) RevokeAlwaysAllowLeases(ctx context.Context, accountID, sessionKey, reason string, now int64) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE agent_always_allow_leases SET revoked_at = ?1, revoke_reason = ?2, updated_at = ?1
		WHERE revoked_at = 0 AND (?3 = '' OR account_id = ?3) AND (?4 = '' OR session_key = ?4)`,
		now, cmp.Or(reason, "manual"), accountID, sessionKey)
	if err != nil {
		if isNoAlwaysAllowTable(err) {
			return 0, nil
		}
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// RevokeAlwaysAllowInFile revokes always-allow leases straight in the store file at path, while another process (the
// extension or a serve) may own the data directory: it neither creates nor migrates anything, and runs one UPDATE
// that SQLite serializes with that process's writes (busy_timeout). The owner reads leases from the store at every
// decision, so the revocation holds from its next card on. leaseID, when set, revokes that lease only; otherwise
// accountID and sessionKey filter ("" matches any). It returns the leases revoked.
func RevokeAlwaysAllowInFile(ctx context.Context, path, leaseID, accountID, sessionKey, reason string, now int64) ([]AlwaysAllowLease, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Set("mode", "rw")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if version != schemaVersion {
		return nil, fmt.Errorf("open %s: schema version %d, this program reads %d", path, version, schemaVersion)
	}
	reason = cmp.Or(reason, "manual")
	if leaseID != "" {
		return alwaysAllowRows(ctx, db, `UPDATE agent_always_allow_leases SET revoked_at = ?1, revoke_reason = ?2, updated_at = ?1
			WHERE lease_id = ?3 AND revoked_at = 0 RETURNING `+alwaysAllowColumns, now, reason, leaseID)
	}
	return alwaysAllowRows(ctx, db, `UPDATE agent_always_allow_leases SET revoked_at = ?1, revoke_reason = ?2, updated_at = ?1
		WHERE revoked_at = 0 AND (?3 = '' OR account_id = ?3) AND (?4 = '' OR session_key = ?4) RETURNING `+alwaysAllowColumns,
		now, reason, accountID, sessionKey)
}
