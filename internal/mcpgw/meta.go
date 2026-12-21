package mcpgw

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sort"
	"time"
)

// The gateway's live metadata. Persona's extension runs sandboxed without network, so it cannot ask the gateway
// whether it is up or what its public URL is. The gateway writes both into mcp-gateway.db instead (one row,
// mcp_gateway_meta): when it starts, then every HeartbeatEvery while it runs, and once more (stopped_at) when it shuts
// down cleanly. The extension reads the row: a heartbeat older than MetaStaleAfter means the gateway is not running
// (crashed, the computer asleep), whatever the row says.
const (
	HeartbeatEvery = 60 * time.Second
	MetaStaleAfter = 3 * HeartbeatEvery
)

// GatewayMeta is the running gateway's live metadata. It holds nothing secret: no token, no key, no code.
type GatewayMeta struct {
	Issuer           string `json:"issuer"`
	Resource         string `json:"resource"`
	Version          string `json:"version"`
	HasGitHubROToken bool   `json:"has_github_ro_token"`
	StartedAt        int64  `json:"started_at"`
	UpdatedAt        int64  `json:"updated_at"`
	StoppedAt        int64  `json:"stopped_at,omitempty"`
}

// MCPURL is the URL clients connect to (the protected resource): <issuer>/mcp.
func (m GatewayMeta) MCPURL() string {
	if m.Resource != "" {
		return m.Resource
	}
	if m.Issuer == "" {
		return ""
	}
	return m.Issuer + "/mcp"
}

// Live says whether the gateway is running at now: started, not stopped, and its heartbeat recent.
func (m GatewayMeta) Live(now time.Time) bool {
	if m.UpdatedAt == 0 || m.StoppedAt != 0 {
		return false
	}
	age := now.UnixMilli() - m.UpdatedAt
	return age < MetaStaleAfter.Milliseconds() && age > -MetaStaleAfter.Milliseconds()
}

// PutGatewayMeta records a starting gateway (replacing any earlier row).
func (s *Store) PutGatewayMeta(ctx context.Context, m GatewayMeta, now time.Time) error {
	if _, err := CheckIssuer(m.Issuer); err != nil {
		return err
	}
	if m.Resource == "" {
		m.Resource = m.Issuer + "/mcp"
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO mcp_gateway_meta (id, issuer, resource, version, has_github_ro_token,
		started_at, updated_at, stopped_at) VALUES (1, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT (id) DO UPDATE SET issuer = excluded.issuer, resource = excluded.resource, version = excluded.version,
		has_github_ro_token = excluded.has_github_ro_token, started_at = excluded.started_at,
		updated_at = excluded.updated_at, stopped_at = 0`,
		m.Issuer, m.Resource, clip(m.Version, 64), boolInt(m.HasGitHubROToken), now.UnixMilli(), now.UnixMilli())
	return err
}

// TouchGatewayMeta moves the heartbeat to now; ErrNotFound when there is no row to move (RunHeartbeat then writes it
// whole again).
func (s *Store) TouchGatewayMeta(ctx context.Context, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE mcp_gateway_meta SET updated_at = ?, stopped_at = 0 WHERE id = 1`, now.UnixMilli())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// StopGatewayMeta records a clean shutdown.
func (s *Store) StopGatewayMeta(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE mcp_gateway_meta SET stopped_at = ? WHERE id = 1`, now.UnixMilli())
	return err
}

// GatewayMeta is the gateway's live metadata, ErrNotFound when no gateway ever started on this database.
func (s *Store) GatewayMeta(ctx context.Context) (GatewayMeta, error) {
	var m GatewayMeta
	var tok int
	err := s.db.QueryRowContext(ctx, `SELECT issuer, resource, version, has_github_ro_token, started_at, updated_at,
		stopped_at FROM mcp_gateway_meta WHERE id = 1`).Scan(&m.Issuer, &m.Resource, &m.Version, &tok, &m.StartedAt,
		&m.UpdatedAt, &m.StoppedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return GatewayMeta{}, ErrNotFound
	}
	if err != nil {
		return GatewayMeta{}, err
	}
	m.HasGitHubROToken = tok != 0
	return m, nil
}

// Meta is what this gateway writes to mcp_gateway_meta.
func (g *Gateway) Meta() GatewayMeta {
	return GatewayMeta{Issuer: g.issuer, Resource: g.resource, Version: g.cfg.Version, HasGitHubROToken: g.cfg.GitHubToken != ""}
}

// RunHeartbeat records the gateway as started, refreshes the heartbeat every `every` (HeartbeatEvery when <= 0)
// until ctx ends, then records a clean stop. A failed write is logged and tried again next tick: the gateway serves
// on regardless (only the extension's view of it goes stale).
func (g *Gateway) RunHeartbeat(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = HeartbeatEvery
	}
	if err := g.cfg.Store.PutGatewayMeta(context.WithoutCancel(ctx), g.Meta(), g.now()); err != nil {
		g.log.Warn("mcp gateway: metadata not written", "err", err)
	}
	// This gateway enforces the write freeze: the page tells an older one (which never writes this) apart.
	if err := g.cfg.Store.markFreezeEnforcer(context.WithoutCancel(ctx), g.now()); err != nil && !isMissingTable(err) {
		g.log.Warn("mcp gateway: write freeze support not recorded", "err", err)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := g.cfg.Store.StopGatewayMeta(sctx, g.now()); err != nil {
				g.log.Warn("mcp gateway: stop not recorded", "err", err)
			}
			cancel()
			return
		case <-t.C:
			if err := g.cfg.Store.TouchGatewayMeta(ctx, g.now()); err != nil {
				// The row may be gone (an owner reset the table): write it whole again.
				if perr := g.cfg.Store.PutGatewayMeta(ctx, g.Meta(), g.now()); perr != nil {
					g.log.Warn("mcp gateway: heartbeat not written", "err", err)
				}
			}
		}
	}
}

// PairedAccount summarizes one account's live pairings: never a token, a hash, a client secret or a family id.
type PairedAccount struct {
	AccountID string `json:"account_id"`
	// Families is how many live refresh-token families (one per connected client sign-in) the account has.
	Families int `json:"active_families"`
	// Tier is the highest tier among them.
	Tier Tier `json:"tier"`
	// CreatedAt is when the oldest live family was issued; LastUsedAt when any of them last issued or rotated a token
	// (a sign-in or a refresh: the access token itself is not tracked per use).
	CreatedAt  int64 `json:"created_at"`
	LastUsedAt int64 `json:"last_used_at"`
	// ExpiresAt is when the last of them lapses without another refresh.
	ExpiresAt int64 `json:"expires_at"`
	// Resources are the gateway addresses (<issuer>/mcp) its live pairings were made at, sorted.
	Resources []string `json:"resources,omitempty"`
}

// PairedAccounts lists every account with at least one live (unrevoked, unexpired) token family at now, by account.
func (s *Store) PairedAccounts(ctx context.Context, now time.Time) ([]PairedAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.account_id, f.tier, f.resource, f.created_at, f.expires_at,
		COALESCE((SELECT MAX(t.created_at) FROM mcp_tokens t WHERE t.family_id = f.family_id), f.created_at)
		FROM mcp_token_families f WHERE f.revoked_at IS NULL AND f.expires_at > ?`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	by := map[string]*PairedAccount{}
	for rows.Next() {
		var acct, tier, res string
		var created, expires, used int64
		if err := rows.Scan(&acct, &tier, &res, &created, &expires, &used); err != nil {
			return nil, err
		}
		p := by[acct]
		if p == nil {
			p = &PairedAccount{AccountID: acct, Tier: Tier(tier), CreatedAt: created}
			by[acct] = p
		}
		p.Families++
		if !slices.Contains(p.Resources, res) {
			p.Resources = append(p.Resources, res)
			slices.Sort(p.Resources)
		}
		if Tier(tier).rank() > p.Tier.rank() {
			p.Tier = Tier(tier)
		}
		p.CreatedAt = min(p.CreatedAt, created)
		p.LastUsedAt = max(p.LastUsedAt, used)
		p.ExpiresAt = max(p.ExpiresAt, expires)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]PairedAccount, 0, len(by))
	for _, p := range by {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AccountID < out[j].AccountID })
	return out, nil
}

// RevokeResult is what RevokeAccountTokens took away.
type RevokeResult struct {
	Families     int `json:"families"`
	PairTickets  int `json:"pair_tickets"`
	PendingCodes int `json:"pending_codes"`
}

// RevokeAccountTokens disconnects every client paired as accountID, in one transaction: each live token family is
// revoked with all its access and refresh tokens, and the account's unused pairing codes and unredeemed authorization
// codes are spent, so a sign-in already under way cannot complete either. The repository allowlist is left alone.
func (s *Store) RevokeAccountTokens(ctx context.Context, accountID string, now time.Time) (RevokeResult, error) {
	var out RevokeResult
	if accountID == "" {
		return out, errors.New("account is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := revokePending(ctx, tx, accountID, now); err != nil {
		return out, err
	}
	nowMs := now.UnixMilli()
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ? WHERE revoked_at IS NULL AND family_id IN
		(SELECT family_id FROM mcp_token_families WHERE account_id = ?)`, nowMs, accountID); err != nil {
		return out, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE mcp_token_families SET revoked_at = ? WHERE account_id = ? AND revoked_at IS NULL`,
		nowMs, accountID)
	if err != nil {
		return out, err
	}
	n, _ := res.RowsAffected()
	out.Families = int(n)
	res, err = tx.ExecContext(ctx, `UPDATE mcp_pair_tickets SET used_at = ? WHERE account_id = ? AND used_at IS NULL`,
		nowMs, accountID)
	if err != nil {
		return out, err
	}
	n, _ = res.RowsAffected()
	out.PairTickets = int(n)
	res, err = tx.ExecContext(ctx, `UPDATE mcp_auth_codes SET used_at = ? WHERE account_id = ? AND used_at IS NULL`,
		nowMs, accountID)
	if err != nil {
		return out, err
	}
	n, _ = res.RowsAffected()
	out.PendingCodes = int(n)
	return out, tx.Commit()
}

// CancelPair spends an unused pairing ticket (an automated pairing that stopped before typing its code); it says
// whether there was one to spend.
func (s *Store) CancelPair(ctx context.Context, ticketID string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE mcp_pair_tickets SET used_at = ? WHERE ticket_id = ? AND used_at IS NULL`,
		now.UnixMilli(), ticketID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}
