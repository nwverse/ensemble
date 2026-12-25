// Package store keeps one space's accounts, sessions, messages and outbox. Store is the interface the core uses;
// SQLite keeps a space in one file with the same tables and columns as the Lark gateway's agent_accounts /
// agent_sessions / agent_messages / agent_outbox, and Memory keeps it in memory for tests. One test suite runs
// against both.
package store

import (
	"context"
	"errors"

	"github.com/nwverse/ensemble/internal/protocol"
)

// ErrNotFound is returned by updates of a row that does not exist.
var ErrNotFound = errors.New("store: not found")

// AccountRemoved is the status of an unpaired account whose data was kept: it and its sessions are no longer
// listed, as in the Lark gateway.
const AccountRemoved = "removed"

// Who chose an account's display name (Account.NameSource).
const (
	NameAuto  = "auto"
	NameOwner = "owner"
)

// Account is a paired account. Credentials are not here: they live in the vault.
type Account struct {
	AccountID   string
	Provider    string
	DisplayName string
	// NameSource says who chose DisplayName: NameOwner (shown as it is, never renamed or numbered), NameAuto (club
	// composed it from the provider's brand and the account's alias), or "" for a row stored before club kept this.
	NameSource        string
	ExternalAccountID string
	Status            string // protocol.AccountActive, AccountPaused, AccountError, or AccountRemoved
	LastSyncedAt      int64
	LastError         string
	// AssistantControl is the account's assistant control level (core.Control), "off" when new.
	AssistantControl string
	ShowQuota        bool
	QuotaDisplay     string
	CreatedAt        int64
	UpdatedAt        int64
}

// AccountPatch changes the fields that are set.
type AccountPatch struct {
	Status           *string
	PreservePaused   bool // Leave a paused account's status alone when applying Status.
	DisplayName      *string
	NameSource       *string
	LastSyncedAt     *int64
	LastError        *string
	AssistantControl *string
	ShowQuota        *bool
	QuotaDisplay     *string
}

// AccountMatch is what UpdateAccountIf requires of the row: its display name and name source as they were read.
type AccountMatch struct {
	DisplayName, NameSource string
}

// Session is one stored session.
type Session struct {
	SessionKey       string
	AccountID        string
	Provider         string
	ExternalID       string
	Title            string
	Kind             string
	ParentSessionKey string
	CanSend          bool
	AvatarURL        string
	Ref              map[string]string
	RankTimeMs       int64
	OnTopRankTimeMs  int64
	ReadTimeMs       int64
	UnreadCount      int
	IsHidden         bool
	PreviewText      string
	PreviewIsMine    bool
	UpdatedAt        int64
	// PlatformUnread is the service's own unread count for the session (what its app shows: a badge, a dot, a
	// count), as the service's list last reported it; PlatformUnreadKnown says a list ever reported it (a service
	// that keeps no unread state, or one no list read yet, leaves it false) and PlatformUnreadAt is when it was read
	// (Unix ms). UnreadCount is Ensemble's own unread count, which these never change by themselves: core's unread
	// sync decides, by the space's unread sync mode, whether one side's read clears the other.
	PlatformUnread      int
	PlatformUnreadKnown bool
	PlatformUnreadAt    int64
}

// Message is one stored message.
type Message struct {
	SessionKey   string
	ExternalID   string
	Role         string
	Blocks       []protocol.Block
	CreateTimeMs int64
	Position     int64
	// FirstSeenMs, not stored, is the time to record for a message the provider gives no time (CreateTimeMs 0) when
	// the store does not have it yet (0: the time of the write; never later than it). A message the store already
	// has keeps the time it was first recorded with, whatever FirstSeenMs says: an estimate read again at every sync
	// must not rewrite it, which would rank the session anew and count its replies unread again.
	FirstSeenMs int64
}

// firstSeen is the time recorded for a new message without a time of its own: the caller's estimate, when it has
// one no later than now, else now.
func firstSeen(estimate, now int64) int64 {
	if estimate > 0 && estimate <= now {
		return estimate
	}
	return now
}

// anyTruncated says some block's text is flagged truncated (protocol.Block.Truncated).
func anyTruncated(blocks []protocol.Block) bool {
	for _, b := range blocks {
		if b.Truncated {
			return true
		}
	}
	return false
}

// keepStored says the stored blocks must not be replaced by the incoming ones: the incoming text is flagged
// truncated and the stored text is at least as long and not itself truncated (or longer still when it is). Only a
// flagged incoming text keeps the stored one, so an upstream edit that shortens a message is still applied.
func keepStored(stored, incoming []protocol.Block) bool {
	if !anyTruncated(incoming) || len(stored) == 0 {
		return false
	}
	have, got := len16(BlocksText(stored)), len16(BlocksText(incoming))
	if anyTruncated(stored) {
		return have > got
	}
	return have >= got
}

// len16 is s's length in UTF-16 code units, as protocol.Block.FullChars counts it.
func len16(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x10000 {
			n++
		}
	}
	return n
}

// Text is the message's searchable text (search_text).
func (m Message) Text() string { return BlocksText(m.Blocks) }

// Cursor is a position in a session's messages: the page before it is older.
type Cursor struct {
	CreateTimeMs int64
	Position     int64
	ExternalID   string
}

// Outbox is one send. Status is one of protocol.LocalPending, LocalClaimed, LocalSent, LocalUnconfirmed,
// LocalFailed.
type Outbox struct {
	ClientID     string
	SessionKey   string
	AccountID    string
	Text         string
	Status       string
	LastError    string
	AttemptCount int
	CreatedAt    int64
	UpdatedAt    int64
}

// Counts are what one account holds.
type Counts struct {
	Sessions        int
	Messages        int
	LatestMessageMs int64
}

// FollowLease status values.
const (
	LeaseActive    = "active"
	LeaseExpired   = "expired"
	LeaseExhausted = "exhausted"
	LeaseRevoked   = "revoked"
)

// FollowLease is a session-scoped lease authorizing the assistant to continue turns in one session without asking each
// time, bounded by both MaxTurns and ExpiresAt.
type FollowLease struct {
	LeaseID         string
	AccountID       string
	SessionKey      string
	CreatedAt       int64
	ExpiresAt       int64
	MaxTurns        int
	UsedTurns       int
	AllowBackground bool
	RevokedAt       int64
	RevokeReason    string
	Note            string
	UpdatedAt       int64
}

// Status returns the lease's effective status at now (Unix ms).
func (l FollowLease) Status(now int64) string {
	switch {
	case l.RevokedAt > 0:
		return LeaseRevoked
	case l.ExpiresAt <= now:
		return LeaseExpired
	case l.UsedTurns >= l.MaxTurns:
		return LeaseExhausted
	default:
		return LeaseActive
	}
}

// IsActive reports whether the lease is unrevoked, unexpired at now, and has remaining turns.
func (l FollowLease) IsActive(now int64) bool {
	return l.Status(now) == LeaseActive
}

// RemainingTurns returns how many turns are left before exhaustion.
func (l FollowLease) RemainingTurns() int {
	if l.UsedTurns >= l.MaxTurns {
		return 0
	}
	return l.MaxTurns - l.UsedTurns
}

// Import is rows to write as they are (club.import). Accounts and sessions replace rows with the same key, messages
// are upserted, and outbox rows whose client id is taken are left alone.
type Import struct {
	Accounts []Account
	Sessions []Session
	Messages []Message
	Outbox   []Outbox
}

// Store is one space's data.
type Store interface {
	// ListAccounts are the paired accounts (not removed), oldest first.
	ListAccounts(ctx context.Context) ([]Account, error)
	// RemovedAccounts are the accounts removed with their data kept, oldest first; AccountSessions still answers for them.
	RemovedAccounts(ctx context.Context) ([]Account, error)
	// Account is a paired account; a removed one is not found.
	Account(ctx context.Context, accountID string) (Account, bool, error)
	InsertAccount(ctx context.Context, a Account) error
	UpdateAccount(ctx context.Context, accountID string, p AccountPatch, now int64) error
	// UpdateAccountIf is UpdateAccount only while the row still matches m (a compare-and-set); ok says whether it
	// was applied.
	UpdateAccountIf(ctx context.Context, accountID string, m AccountMatch, p AccountPatch, now int64) (ok bool, err error)
	// RemoveAccount unpairs the account: with deleteData its sessions, messages and outbox go too; otherwise it is
	// marked removed and its data stays (unlisted) for a later export.
	RemoveAccount(ctx context.Context, accountID string, deleteData bool, now int64) error

	// UpsertSessions writes the sessions an account lists; it returns how many were new or changed. A new session
	// starts read, so a backfill does not light up as unread. A session listed without PlatformUnreadKnown keeps the
	// service's unread state it had.
	UpsertSessions(ctx context.Context, sessions []Session, now int64) (int, error)
	// UpsertMessages writes one page of a session's messages and refreshes the session's rank, preview and unread
	// count; it returns how many were new or changed. A message without a time keeps the time it was first seen.
	UpsertMessages(ctx context.Context, sessionKey string, messages []Message, now int64) (int, error)
	// Session is a session of a listed account.
	Session(ctx context.Context, sessionKey string) (Session, bool, error)
	// Sessions are the listed accounts' sessions that are not hidden: pinned first, then most recent.
	Sessions(ctx context.Context, limit int) ([]Session, error)
	// AccountSessions are all of an account's sessions, most recent first.
	AccountSessions(ctx context.Context, accountID string) ([]Session, error)
	// ActiveSessionKeys are the account's sessions with a stored message or a send since `since`.
	ActiveSessionKeys(ctx context.Context, accountID string, since int64) ([]string, error)
	// Messages is the page of limit messages before the cursor (nil: the newest), oldest first.
	Messages(ctx context.Context, sessionKey string, limit int, before *Cursor) (page []Message, hasMore bool, err error)
	MarkRead(ctx context.Context, sessionKey string, now int64) error
	// MarkReadThrough marks read the session's messages up to through (Unix ms) only: its read time becomes at
	// least through and its unread count is counted again, so a reply newer than through stays unread. changed says
	// the unread count went down.
	MarkReadThrough(ctx context.Context, sessionKey string, through, now int64) (changed bool, err error)
	// SetPlatformUnread records the service's own unread count for the session as read at `at` (a clear that the
	// service accepted); the session is not found when it does not exist.
	SetPlatformUnread(ctx context.Context, sessionKey string, unread int, at int64) error
	// Counts are an account's sessions and messages, removed or not.
	Counts(ctx context.Context, accountID string) (Counts, error)
	// CountUserMessagesSince returns how many user messages or confirmed sends this account has since `since` (Unix ms),
	// used for local activity estimation when a provider does not expose real-time quota numbers.
	CountUserMessagesSince(ctx context.Context, accountID string, since int64) (int, error)

	// EnqueueOutbox writes a pending send; inserted is false when its client id is taken (the existing row is
	// returned).
	EnqueueOutbox(ctx context.Context, o Outbox) (row Outbox, inserted bool, err error)
	Outbox(ctx context.Context, clientID string) (Outbox, bool, error)
	// ClaimOutbox moves pending to claimed once; a second claimer gets ok false.
	ClaimOutbox(ctx context.Context, clientID string, now int64) (Outbox, bool, error)
	SettleOutbox(ctx context.Context, clientID, status, lastError string, now int64) error
	// CancelOutbox fails a pending send of the session; ok is false when there is none.
	CancelOutbox(ctx context.Context, clientID, sessionKey string, now int64) (bool, error)
	// DismissOutbox deletes a failed send of the session, releasing its client id; ok is false when there is none.
	DismissOutbox(ctx context.Context, clientID, sessionKey string) (bool, error)
	// AbandonClaimedOutbox marks every claimed send unconfirmed (after a restart it may have gone out).
	AbandonClaimedOutbox(ctx context.Context, now int64) ([]Outbox, error)
	// ConfirmOutbox moves an unconfirmed send to sent or failed; ok is false when it was not unconfirmed.
	ConfirmOutbox(ctx context.Context, clientID, status, lastError string, now int64) (bool, error)
	PendingOutbox(ctx context.Context) ([]Outbox, error)
	// LocalMessages are the session's sends the agent has not echoed yet: not sent, or sent since `since`, with no
	// user message of the same text from a minute before the send on.
	LocalMessages(ctx context.Context, sessionKey string, since int64) ([]Outbox, error)

	// Search finds messages of listed accounts, newest first: full-text matches of the query's words or of its
	// CJK n-grams, then substring matches among the most recent messages.
	Search(ctx context.Context, q string, limit int) ([]protocol.SearchHit, error)

	// PutFollowLease stores a follow lease for a session, automatically revoking any prior unrevoked lease for the
	// same session_key with reason "replaced" at l.CreatedAt.
	PutFollowLease(ctx context.Context, l FollowLease) error
	// FollowLease looks up one lease by id.
	FollowLease(ctx context.Context, leaseID string) (FollowLease, bool, error)
	// ActiveFollowLease returns the active (unrevoked, unexpired at now, used_turns < max_turns) lease for sessionKey.
	ActiveFollowLease(ctx context.Context, sessionKey string, now int64) (FollowLease, bool, error)
	// AccountFollowLeases returns all follow leases for accountID, newest first.
	AccountFollowLeases(ctx context.Context, accountID string) ([]FollowLease, error)
	// ConsumeFollowLease atomically increments used_turns by 1 on the active lease for sessionKey at now if and only if
	// the lease is unrevoked, expires_at > now, used_turns < max_turns, and (!unattended || allow_background).
	// Returns the updated lease and ok=true when a turn was consumed, or ok=false when no eligible active lease exists.
	ConsumeFollowLease(ctx context.Context, sessionKey string, unattended bool, now int64) (FollowLease, bool, error)
	// RevokeFollowLease revokes leaseID at now with reason; ok is false when not found or already revoked.
	RevokeFollowLease(ctx context.Context, leaseID, reason string, now int64) (FollowLease, bool, error)
	// RevokeAccountFollowLeases revokes all unrevoked leases for accountID at now with reason, returning the count revoked.
	RevokeAccountFollowLeases(ctx context.Context, accountID, reason string, now int64) (int, error)

	// PutAlwaysAllowLease stores an always-allow lease, revoking with reason "replaced" any prior unrevoked lease of the
	// same account and session_key ("" for account-wide) at l.CreatedAt.
	PutAlwaysAllowLease(ctx context.Context, l AlwaysAllowLease) error
	// AlwaysAllowLease looks up one always-allow lease by id.
	AlwaysAllowLease(ctx context.Context, leaseID string) (AlwaysAllowLease, bool, error)
	// AlwaysAllowLeases lists always-allow leases of accountID ("" for every account), newest first.
	AlwaysAllowLeases(ctx context.Context, accountID string) ([]AlwaysAllowLease, error)
	// ActiveAlwaysAllowLease is the active lease covering sessionKey of accountID at now: the session's own before an
	// account-wide one.
	ActiveAlwaysAllowLease(ctx context.Context, accountID, sessionKey string, now int64) (AlwaysAllowLease, bool, error)
	// ConsumeAlwaysAllowLease atomically counts one turn on leaseID if and only if it is active at now; ok is false
	// otherwise.
	ConsumeAlwaysAllowLease(ctx context.Context, leaseID string, now int64) (AlwaysAllowLease, bool, error)
	// RevokeAlwaysAllowLease revokes leaseID at now; ok is false when not found or already revoked.
	RevokeAlwaysAllowLease(ctx context.Context, leaseID, reason string, now int64) (AlwaysAllowLease, bool, error)
	// RevokeAlwaysAllowLeases revokes every unrevoked lease matching accountID and sessionKey ("" matches any).
	RevokeAlwaysAllowLeases(ctx context.Context, accountID, sessionKey, reason string, now int64) (int, error)

	// Setting is a space setting's JSON, ok false when unset.
	Setting(ctx context.Context, key string) (value string, ok bool, err error)
	PutSetting(ctx context.Context, key, value string) error

	// Import writes rows as they are.
	Import(ctx context.Context, rows Import) error
}

// listed says whether an account's sessions are shown.
func listed(status string) bool {
	return status == protocol.AccountActive || status == protocol.AccountPaused || status == protocol.AccountError
}
