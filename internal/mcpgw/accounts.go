package mcpgw

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/store"
)

// ErrAccountInactive is an account that cannot be used through the gateway: removed (or never there), paused, or
// with its assistant control "off".
var ErrAccountInactive = errors.New("the account is removed, paused or switched off")

// ErrAccountReadOnly is an account whose assistant control is "read": it may pair, sign in and use the read-only tools
// (ensemble_inbox_pull, ensemble_context_get), and nothing that writes (status reports, artifacts, uploads,
// hand-offs). It is not ErrAccountInactive; CheckReadable lets it through.
var ErrAccountReadOnly = errors.New("the account's assistant control is read-only")

// CheckReadable is a's answer for an account used only to read: a "read" account passes.
func CheckReadable(ctx context.Context, a AccountChecker, accountID string) error {
	if err := a.CheckAccount(ctx, accountID); err != nil && !errors.Is(err, ErrAccountReadOnly) {
		return err
	}
	return nil
}

// AccountChecker says whether an account may be used now, to write: nil for a usable account, ErrAccountReadOnly
// for a "read" one (see CheckReadable), ErrAccountInactive otherwise. The gateway asks on every request.
type AccountChecker interface {
	CheckAccount(ctx context.Context, accountID string) error
}

// AccountCheckerFunc adapts a function.
type AccountCheckerFunc func(ctx context.Context, accountID string) error

// CheckAccount calls f.
func (f AccountCheckerFunc) CheckAccount(ctx context.Context, accountID string) error {
	return f(ctx, accountID)
}

// SpaceAccounts reads a space's accounts from its club.db, read-only. It neither takes club.lock nor opens club.key
// or credentials.enc: the extension (or a serve) keeps owning the data directory while the gateway runs beside it.
// An unreadable database fails closed.
type SpaceAccounts struct {
	Path string // <data>/spaces/<space>/club.db

	mu sync.Mutex
	ro *store.SQLite
}

// NewSpaceAccounts reads the space under the data directory root.
func NewSpaceAccounts(root, space string) *SpaceAccounts {
	return &SpaceAccounts{Path: filepath.Join(root, "spaces", space, "club.db")}
}

// CheckAccount answers ErrAccountInactive unless the account is there, not paused, and its assistant control is not
// "off".
func (a *SpaceAccounts) CheckAccount(ctx context.Context, accountID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ro == nil {
		ro, err := store.OpenSQLiteReadOnly(a.Path, false)
		if err != nil {
			return errors.Join(ErrAccountInactive, err)
		}
		a.ro = ro
	}
	acct, ok, err := a.ro.Account(ctx, accountID)
	if err != nil {
		// Reopen next time (the owner may have replaced the file).
		_ = a.ro.Close()
		a.ro = nil
		return errors.Join(ErrAccountInactive, err)
	}
	return AccountUsable(acct, ok)
}

// AccountUsable is the rule: the row exists (removed rows are not returned), it is not paused, and its assistant
// control is not "off" (empty counts as off, as it does for a new account). At "read" it is ErrAccountReadOnly: the
// read-only tools only.
func AccountUsable(acct store.Account, ok bool) error {
	if !ok || acct.Status == store.AccountRemoved || acct.Status == protocol.AccountPaused || acct.AssistantControl == "" || acct.AssistantControl == "off" {
		return ErrAccountInactive
	}
	if acct.AssistantControl == "read" {
		return ErrAccountReadOnly
	}
	return nil
}

// Close closes the read-only database.
func (a *SpaceAccounts) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ro == nil {
		return nil
	}
	err := a.ro.Close()
	a.ro = nil
	return err
}
