package mcpgw

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The repository allowlist is per account and fails closed: a paired account starts with none, so every GitHub tool
// refuses until the owner runs `personal-agent-club mcp-repos grant` (or pairs with -repo). Entries are exact
// owner/name pairs; there are no wildcards, no prefixes and no URLs. GitHub treats names case-insensitively, so the
// stored and compared form is lower case.

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// Repository name limits (GitHub's own: 39 for an owner, 100 for a repository).
const (
	maxRepoOwnerLen = 39
	maxRepoNameLen  = 100
	// MaxAccountRepos is how many repositories one account may be granted.
	MaxAccountRepos = 100
)

// ErrRepoNotAllowed is a repository that is not on the account's allowlist.
var ErrRepoNotAllowed = errors.New("the repository is not on this account's allowlist")

// CanonicalRepo validates an owner/name pair and returns it in its stored (lower-case) form. Anything else (a URL, a
// wildcard, a credential, a path with more parts, "." or "..") is refused.
func CanonicalRepo(s string) (string, error) {
	if !repoRe.MatchString(s) {
		return "", fmt.Errorf("repository must be exactly owner/name (letters, digits, _ . -), not %q", clip(s, 120))
	}
	owner, name, _ := strings.Cut(s, "/")
	for _, part := range []string{owner, name} {
		if strings.Trim(part, ".") == "" { // ".", ".." and the like
			return "", fmt.Errorf("repository %q is not a repository name", clip(s, 120))
		}
	}
	if len(owner) > maxRepoOwnerLen || len(name) > maxRepoNameLen {
		return "", fmt.Errorf("repository %q is too long", clip(s, 120))
	}
	if strings.HasPrefix(owner, "-") || strings.HasSuffix(name, ".git") {
		return "", fmt.Errorf("repository %q is not a repository name (no leading '-' owner, no .git suffix)", clip(s, 120))
	}
	return strings.ToLower(s), nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// GrantRepo puts a repository on an account's allowlist (granting it twice is not an error).
func (s *Store) GrantRepo(ctx context.Context, account, repo string, now time.Time) error {
	if strings.TrimSpace(account) == "" {
		return errors.New("account is required")
	}
	r, err := CanonicalRepo(repo)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_account_repos WHERE account_id = ? AND repo != ?`, account, r).Scan(&n); err != nil {
		return err
	}
	if n >= MaxAccountRepos {
		return fmt.Errorf("an account may be granted at most %d repositories", MaxAccountRepos)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO mcp_account_repos (account_id, repo, created_at) VALUES (?, ?, ?)`,
		account, r, now.UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// RevokeRepo takes a repository off an account's allowlist; it says whether it was there.
func (s *Store) RevokeRepo(ctx context.Context, account, repo string) (bool, error) {
	r, err := CanonicalRepo(repo)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM mcp_account_repos WHERE account_id = ? AND repo = ?`, account, r)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// AccountRepo is one allowlist entry.
type AccountRepo struct {
	AccountID string `json:"account_id"`
	Repo      string `json:"repo"`
	CreatedAt int64  `json:"created_at"`
}

// AccountRepos lists allowlist entries, of one account or (account "") of all, sorted.
func (s *Store) AccountRepos(ctx context.Context, account string) ([]AccountRepo, error) {
	q := `SELECT account_id, repo, created_at FROM mcp_account_repos ORDER BY account_id, repo`
	var a []any
	if account != "" {
		q = `SELECT account_id, repo, created_at FROM mcp_account_repos WHERE account_id = ? ORDER BY repo`
		a = []any{account}
	}
	rows, err := s.db.QueryContext(ctx, q, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccountRepo{}
	for rows.Next() {
		var r AccountRepo
		if err := rows.Scan(&r.AccountID, &r.Repo, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RepoAllowed says whether repo (any case) is on the account's allowlist. A malformed name is never allowed.
func (s *Store) RepoAllowed(ctx context.Context, account, repo string) (bool, error) {
	r, err := CanonicalRepo(repo)
	if err != nil {
		return false, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_account_repos WHERE account_id = ? AND repo = ?`, account, r).Scan(&n); err != nil {
		return false, err
	}
	return n == 1, nil
}
