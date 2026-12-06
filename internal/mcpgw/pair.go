package mcpgw

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Pairing replaces any shared password: `personal-agent-club mcp-pair -account <id> -tier L0|L1|L2` issues one code
// for one account and tier, good for PairTTL and for one sign-in. The code is <ticket>-<secret>: the ticket part
// finds the ticket, the secret part is checked against its hash, and wrong secrets count against that ticket only
// (MaxPairAttempts burns it). Nothing global is ever locked: other tickets and other clients are unaffected.
const (
	PairTTL         = 10 * time.Minute
	MaxPairAttempts = 5
	pairTicketBytes = 5  // 8 characters
	pairSecretBytes = 10 // 16 characters, 80 bits
)

// PairTicket is an issued pairing code. Code is shown once and never stored.
type PairTicket struct {
	TicketID  string    `json:"ticket_id"`
	Code      string    `json:"code"`
	AccountID string    `json:"account_id"`
	Tier      Tier      `json:"tier"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Pairing errors.
var (
	ErrPairInvalid = errors.New("the pairing code is wrong, used or expired")
)

// IssuePair stores a new pairing ticket for account at tier.
func (s *Store) IssuePair(ctx context.Context, accountID string, tier Tier, now time.Time) (PairTicket, error) {
	if accountID == "" {
		return PairTicket{}, errors.New("account is required")
	}
	if _, err := ParseTier(string(tier)); err != nil {
		return PairTicket{}, err
	}
	ticket := randomCode(pairTicketBytes)
	secret := randomCode(pairSecretBytes)
	code := ticket + "-" + secret
	exp := now.Add(PairTTL)
	_, err := s.db.ExecContext(ctx, `INSERT INTO mcp_pair_tickets (ticket_id, code_hash, account_id, tier, expires_at,
		created_at) VALUES (?, ?, ?, ?, ?, ?)`, ticket, hashHex(code), accountID, string(tier), exp.UnixMilli(), now.UnixMilli())
	if err != nil {
		return PairTicket{}, err
	}
	return PairTicket{TicketID: ticket, Code: code, AccountID: accountID, Tier: tier, ExpiresAt: exp}, nil
}

// normalizeCode makes a typed code comparable: upper case, no spaces, the usual misreadings fixed.
func normalizeCode(code string) string {
	code = strings.ToUpper(strings.Join(strings.Fields(code), ""))
	return strings.NewReplacer("O", "0", "I", "1", "L", "1").Replace(code)
}

// ConsumePair checks a typed code and uses up its ticket: the account and tier it was issued for. A wrong secret
// counts against the ticket it names.
func (s *Store) ConsumePair(ctx context.Context, code string, now time.Time) (accountID string, tier Tier, err error) {
	code = normalizeCode(code)
	ticket, _, ok := strings.Cut(code, "-")
	if !ok || ticket == "" {
		return "", "", ErrPairInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback() }()
	var hash, acct, t string
	var exp int64
	var attempts int
	var used sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT code_hash, account_id, tier, expires_at, attempts, used_at FROM mcp_pair_tickets
		WHERE ticket_id = ?`, ticket).Scan(&hash, &acct, &t, &exp, &attempts, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrPairInvalid
	}
	if err != nil {
		return "", "", err
	}
	if used.Valid || attempts >= MaxPairAttempts || now.UnixMilli() >= exp {
		return "", "", ErrPairInvalid
	}
	if !equalHash(hash, hashHex(code)) {
		if _, err := tx.ExecContext(ctx, `UPDATE mcp_pair_tickets SET attempts = attempts + 1 WHERE ticket_id = ?`, ticket); err != nil {
			return "", "", err
		}
		if err := tx.Commit(); err != nil {
			return "", "", err
		}
		return "", "", ErrPairInvalid
	}
	res, err := tx.ExecContext(ctx, `UPDATE mcp_pair_tickets SET used_at = ? WHERE ticket_id = ? AND used_at IS NULL`, now.UnixMilli(), ticket)
	if err != nil {
		return "", "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", "", ErrPairInvalid
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	tr, err := ParseTier(t)
	if err != nil {
		return "", "", fmt.Errorf("stored ticket: %w", err)
	}
	return acct, tr, nil
}
