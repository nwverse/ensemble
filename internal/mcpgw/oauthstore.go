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

func (s *Store) putClient(ctx context.Context, c Client) error {
	uris, _ := json.Marshal(c.RedirectURIs)
	_, err := s.db.ExecContext(ctx, `INSERT INTO mcp_clients (client_id, secret_hash, auth_method, client_name,
		redirect_uris, created_at) VALUES (?, ?, ?, ?, ?, ?)`, c.ClientID, c.SecretHash, c.AuthMethod, c.Name, string(uris), c.CreatedAt)
	return err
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
// to now+RefreshIdle. A token rotated within RefreshGrace answers once more with another new pair (the earlier
// successor stays valid). Past the grace, a rotated token is reuse and revokes the family. check sees the family
// (client, resource, account) before anything is issued.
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

// accessToken is the live access token's family, or ErrNotFound (unknown, expired, revoked).
func (s *Store) accessToken(ctx context.Context, token string, now time.Time) (Token, error) {
	f, tokExp, _, revoked, err := s.familyByToken(ctx, s.db, hashHex(token), kindAccess)
	if err != nil {
		return Token{}, err
	}
	nowMs := now.UnixMilli()
	if f.Revoked || revoked.Valid || nowMs >= tokExp || nowMs >= f.Expires {
		return Token{}, ErrNotFound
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
