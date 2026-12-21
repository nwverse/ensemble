package mcpgw

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Lifetimes of what the authorization server issues.
const (
	AuthCodeTTL    = 5 * time.Minute
	AccessTokenTTL = time.Hour
	// RefreshIdle is the sliding lifetime of a refresh token family: every rotation moves it to now+RefreshIdle.
	RefreshIdle = 90 * 24 * time.Hour
	// RefreshGrace is how long a rotated refresh token still answers (a client's retry after a lost response, or two
	// requests racing). Past it, presenting a rotated token is reuse: the whole family is revoked.
	RefreshGrace = 60 * time.Second
)

// Token kinds.
const (
	kindAccess  = "access"
	kindRefresh = "refresh"
)

func equalHash(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// Client is a registered OAuth client.
type Client struct {
	ClientID     string
	SecretHash   string
	AuthMethod   string
	Name         string
	RedirectURIs []string
	CreatedAt    int64
}

func (s *Store) client(ctx context.Context, id string) (Client, error) {
	var c Client
	var uris string
	err := s.db.QueryRowContext(ctx, `SELECT client_id, secret_hash, auth_method, client_name, redirect_uris, created_at
		FROM mcp_clients WHERE client_id = ?`, id).Scan(&c.ClientID, &c.SecretHash, &c.AuthMethod, &c.Name, &uris, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Client{}, ErrNotFound
	}
	if err != nil {
		return Client{}, err
	}
	_ = json.Unmarshal([]byte(uris), &c.RedirectURIs)
	return c, nil
}

func (s *Store) countClients(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_clients`).Scan(&n)
	return n, err
}

// orphanAfter is how long a registered client may go without pairing before registration reclaims it.
const orphanAfter = 7 * 24 * time.Hour

// errRegistryFull is a registry of max clients that all hold live tokens.
var errRegistryFull = errors.New("client registry is full")

// clientIdle is the SQL condition (on mcp_clients c, with ? = now in ms) of a client holding no live token family.
const clientIdle = `NOT EXISTS (SELECT 1 FROM mcp_token_families f WHERE f.client_id = c.client_id AND f.revoked_at IS NULL
	AND f.expires_at > ?)`

// registerClient stores c, making room first: clients older than orphanAfter with no unexpired authorization code
// and no live token family are removed; if the registry is still at max, the oldest clients without a live token
// family go, oldest first. Only max clients that all hold live tokens refuse a new one (errRegistryFull).
// Registration needs no credentials, so without this anyone could fill the registry for good.
func (s *Store) registerClient(ctx context.Context, c Client, max int, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	nowMs := now.UnixMilli()
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_clients WHERE client_id IN (SELECT c.client_id FROM mcp_clients c
		WHERE c.created_at < ? AND NOT EXISTS (SELECT 1 FROM mcp_auth_codes a WHERE a.client_id = c.client_id
		AND a.expires_at > ?) AND `+clientIdle+`)`,
		now.Add(-orphanAfter).UnixMilli(), nowMs, nowMs); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_clients`).Scan(&n); err != nil {
		return err
	}
	if n >= max {
		if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_clients WHERE client_id IN (SELECT c.client_id FROM mcp_clients c
			WHERE `+clientIdle+` ORDER BY c.created_at, c.client_id LIMIT ?)`, nowMs, n-max+1); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_clients`).Scan(&n); err != nil {
			return err
		}
		if n >= max {
			return errRegistryFull
		}
	}
	// What the removed clients left behind (codes, dead families and their tokens) goes with them.
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_auth_codes WHERE client_id NOT IN (SELECT client_id FROM mcp_clients)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_tokens WHERE family_id IN (SELECT family_id FROM mcp_token_families
		WHERE client_id NOT IN (SELECT client_id FROM mcp_clients))`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_token_families WHERE client_id NOT IN (SELECT client_id FROM mcp_clients)`); err != nil {
		return err
	}
	uris, _ := json.Marshal(c.RedirectURIs)
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_clients (client_id, secret_hash, auth_method, client_name,
		redirect_uris, created_at) VALUES (?, ?, ?, ?, ?, ?)`, c.ClientID, c.SecretHash, c.AuthMethod, c.Name, string(uris),
		c.CreatedAt); err != nil {
		return err
	}
	return tx.Commit()
}

// authCode is an issued authorization code, by hash.
type authCode struct {
	ClientID, RedirectURI, Challenge, Resource, AccountID string
	Tier                                                  Tier
	ExpiresAt                                             int64
	Used                                                  bool
	FamilyID                                              string
}

func (s *Store) putAuthCode(ctx context.Context, hash string, c authCode) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO mcp_auth_codes (code_hash, client_id, redirect_uri, code_challenge,
		resource, account_id, tier, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, hash, c.ClientID, c.RedirectURI,
		c.Challenge, c.Resource, c.AccountID, string(c.Tier), c.ExpiresAt)
	return err
}

// Token is a token as the resource server checks it.
type Token struct {
	FamilyID  string
	ClientID  string
	AccountID string
	Tier      Tier
	Resource  string
	ExpiresAt int64
}

// issued is a pair of new tokens (shown once, then only their hashes exist).
type issued struct {
	Access, Refresh string
	AccessExpires   int64
	Tier            Tier
}

// insertPair stores a new access and refresh token in family.
func insertPair(ctx context.Context, tx *sql.Tx, family string, tier Tier, now time.Time) (issued, error) {
	out := issued{Access: randomToken("egw_at_", 32), Refresh: randomToken("egw_rt_", 32), Tier: tier,
		AccessExpires: now.Add(AccessTokenTTL).UnixMilli()}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_tokens (token_hash, kind, family_id, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?), (?, ?, ?, ?, ?)`,
		hashHex(out.Access), kindAccess, family, now.UnixMilli(), out.AccessExpires,
		hashHex(out.Refresh), kindRefresh, family, now.UnixMilli(), now.Add(RefreshIdle).UnixMilli()); err != nil {
		return issued{}, err
	}
	return out, nil
}

// Token-endpoint errors (the OAuth error codes they map to are in oauth.go).
var (
	errInvalidGrant = errors.New("invalid_grant")
)

// redeemCode trades an authorization code for a new family's first pair. check validates the stored code against the
// request (client, redirect, PKCE, resource) before anything is issued. A code used twice revokes what it issued.
func (s *Store) redeemCode(ctx context.Context, code string, now time.Time, check func(authCode) error) (issued, authCode, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return issued{}, authCode{}, err
	}
	defer func() { _ = tx.Rollback() }()
	hash := hashHex(code)
	var c authCode
	var tier string
	var used sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT client_id, redirect_uri, code_challenge, resource, account_id, tier, expires_at,
		used_at, family_id FROM mcp_auth_codes WHERE code_hash = ?`, hash).Scan(&c.ClientID, &c.RedirectURI, &c.Challenge,
		&c.Resource, &c.AccountID, &tier, &c.ExpiresAt, &used, &c.FamilyID)
	if errors.Is(err, sql.ErrNoRows) {
		return issued{}, authCode{}, errInvalidGrant
	}
	if err != nil {
		return issued{}, authCode{}, err
	}
	c.Tier, c.Used = Tier(tier), used.Valid
	if c.Used {
		// RFC 6749 4.1.2: a code used twice; what it issued is revoked.
		if c.FamilyID != "" {
			if err := revokeFamily(ctx, tx, c.FamilyID, now); err != nil {
				return issued{}, authCode{}, err
			}
			if err := tx.Commit(); err != nil {
				return issued{}, authCode{}, err
			}
		}
		return issued{}, authCode{}, errInvalidGrant
	}
	if now.UnixMilli() >= c.ExpiresAt {
		return issued{}, authCode{}, errInvalidGrant
	}
	if err := check(c); err != nil {
		// A code presented with the wrong client, redirect, verifier or resource is burnt, not left to guess at.
		if _, uerr := tx.ExecContext(ctx, `UPDATE mcp_auth_codes SET used_at = ? WHERE code_hash = ?`, now.UnixMilli(), hash); uerr != nil {
			return issued{}, authCode{}, uerr
		}
		if cerr := tx.Commit(); cerr != nil {
			return issued{}, authCode{}, cerr
		}
		return issued{}, authCode{}, err
	}
	family := newID("fam_")
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_token_families (family_id, client_id, account_id, tier, resource,
		created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, family, c.ClientID, c.AccountID, string(c.Tier), c.Resource,
		now.UnixMilli(), now.Add(RefreshIdle).UnixMilli()); err != nil {
		return issued{}, authCode{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_auth_codes SET used_at = ?, family_id = ? WHERE code_hash = ?`,
		now.UnixMilli(), family, hash); err != nil {
		return issued{}, authCode{}, err
	}
	out, err := insertPair(ctx, tx, family, c.Tier, now)
	if err != nil {
		return issued{}, authCode{}, err
	}
	c.FamilyID = family
	return out, c, tx.Commit()
}

func revokeFamily(ctx context.Context, tx *sql.Tx, family string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_handoffs SET status='revoked',resolved_at=? WHERE status='pending_approval' AND (account_id,client_id) IN (SELECT account_id,client_id FROM mcp_token_families WHERE family_id=?)`, now.UnixMilli(), family); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_token_families SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`,
		now.UnixMilli(), family); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`, now.UnixMilli(), family)
	return err
}

// family is a token family row.
type family struct {
	Token
	Expires int64
	Revoked bool
}

func (s *Store) familyByToken(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, hash, kind string) (family, int64, sql.NullInt64, sql.NullInt64, error) {
	var f family
	var tier string
	var tokExp int64
	var rotated, revoked, famRevoked sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT f.family_id, f.client_id, f.account_id, f.tier, f.resource, f.expires_at,
		f.revoked_at, t.expires_at, t.rotated_at, t.revoked_at FROM mcp_tokens t JOIN mcp_token_families f ON f.family_id = t.family_id
		WHERE t.token_hash = ? AND t.kind = ?`, hash, kind).Scan(&f.FamilyID, &f.ClientID, &f.AccountID, &tier,
		&f.Resource, &f.Expires, &famRevoked, &tokExp, &rotated, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return family{}, 0, rotated, revoked, ErrNotFound
	}
	if err != nil {
		return family{}, 0, rotated, revoked, err
	}
	f.Tier, f.Revoked, f.ExpiresAt = Tier(tier), famRevoked.Valid, tokExp
	return f, tokExp, rotated, revoked, nil
}

// refresh rotates a refresh token: a live one is marked rotated and a new pair issued, and the family's expiry slides
// to now+RefreshIdle. A token rotated within RefreshGrace answers once more (a client retrying after a lost
// response), and only once: the retry moves the token's rotated_at past the grace and also marks every other live
// refresh token of the family (the successor the lost response carried) rotated past the grace. So the family stays
// a single chain: whoever presents any of those again (the second party of a stolen token racing the owner) revokes
// the whole family. check sees the family (client, resource, account) before anything is issued.
func (s *Store) refresh(ctx context.Context, token string, now time.Time, check func(Token) error) (issued, Token, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return issued{}, Token{}, err
	}
	defer func() { _ = tx.Rollback() }()
	hash := hashHex(token)
	f, tokExp, rotated, revoked, err := s.familyByToken(ctx, tx, hash, kindRefresh)
	if errors.Is(err, ErrNotFound) {
		return issued{}, Token{}, errInvalidGrant
	}
	if err != nil {
		return issued{}, Token{}, err
	}
	nowMs := now.UnixMilli()
	switch {
	case f.Revoked || revoked.Valid:
		return issued{}, Token{}, errInvalidGrant
	case nowMs >= f.Expires || nowMs >= tokExp:
		return issued{}, Token{}, errInvalidGrant
	case rotated.Valid && nowMs-rotated.Int64 > RefreshGrace.Milliseconds():
		if err := revokeFamily(ctx, tx, f.FamilyID, now); err != nil {
			return issued{}, Token{}, err
		}
		if err := tx.Commit(); err != nil {
			return issued{}, Token{}, err
		}
		return issued{}, Token{}, errInvalidGrant
	}
	if err := check(f.Token); err != nil {
		return issued{}, Token{}, err
	}
	if !rotated.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET rotated_at = ? WHERE token_hash = ?`, nowMs, hash); err != nil {
			return issued{}, Token{}, err
		}
	} else {
		// The one grace retry: this token and its live siblings are spent; presenting any of them again is reuse.
		spent := nowMs - RefreshGrace.Milliseconds() - 1
		if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET rotated_at = ? WHERE family_id = ? AND kind = ? AND
			(token_hash = ? OR rotated_at IS NULL) AND revoked_at IS NULL`, spent, f.FamilyID, kindRefresh, hash); err != nil {
			return issued{}, Token{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_token_families SET expires_at = ? WHERE family_id = ?`,
		now.Add(RefreshIdle).UnixMilli(), f.FamilyID); err != nil {
		return issued{}, Token{}, err
	}
	out, err := insertPair(ctx, tx, f.FamilyID, f.Tier, now)
	if err != nil {
		return issued{}, Token{}, err
	}
	return out, f.Token, tx.Commit()
}

// errTokenStale is an access token the gateway issued to a pairing that is still live, but which itself expired or
// was revoked: its client holds a real credential and should refresh.
var errTokenStale = errors.New("access token expired")

// accessToken is the live access token's family; errTokenStale for an expired or revoked token of a live family,
// ErrNotFound for anything else (unknown, or its family revoked or lapsed).
func (s *Store) accessToken(ctx context.Context, token string, now time.Time) (Token, error) {
	f, tokExp, _, revoked, err := s.familyByToken(ctx, s.db, hashHex(token), kindAccess)
	if err != nil {
		return Token{}, err
	}
	nowMs := now.UnixMilli()
	if f.Revoked || nowMs >= f.Expires {
		return Token{}, ErrNotFound
	}
	if revoked.Valid || nowMs >= tokExp {
		return f.Token, errTokenStale
	}
	return f.Token, nil
}

// RevokeAccount revokes every token family bound to account (the owner removed or paused it).
func (s *Store) RevokeAccount(ctx context.Context, accountID string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := revokePending(ctx, tx, accountID, now); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT family_id FROM mcp_token_families WHERE account_id = ? AND revoked_at IS NULL`, accountID)
	if err != nil {
		return err
	}
	var fams []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			rows.Close()
			return err
		}
		fams = append(fams, f)
	}
	rows.Close()
	for _, f := range fams {
		if err := revokeFamily(ctx, tx, f, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}
