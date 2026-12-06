package mcpgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Artifact limits.
const (
	MaxTextBytes       = 65536
	MaxUploadBytes     = 209715200 // 200 MiB
	AccountQuotaBytes  = 1 << 30   // 1 GiB per account: stored, unpacked, and reserved by live tickets
	UploadTicketTTL    = 5 * time.Minute
	maxPendingTickets  = 10
	maxArtifactNameLen = 200
	maxRelPathLen      = 512
	// uploadingHold is how long a claimed ticket keeps its reservation (and its place among maxPendingTickets) if the
	// upload never finishes (a crash). It is longer than uploadReadTimeout, so a live upload never loses it.
	uploadingHold = 15 * time.Minute
)

// Artifact kinds.
const (
	KindText    = "text"
	KindFile    = "file"
	KindArchive = "archive"
)

// Artifact is an artifact row.
type Artifact struct {
	ArtifactID  string          `json:"artifact_id"`
	AccountID   string          `json:"account_id"`
	ClientID    string          `json:"client_id"`
	TaskID      string          `json:"task_id,omitempty"`
	Kind        string          `json:"kind"`
	Name        string          `json:"name"`
	SizeBytes   int64           `json:"size_bytes"`
	StoredBytes int64           `json:"stored_bytes"`
	SHA256      string          `json:"sha256"`
	Report      json.RawMessage `json:"report,omitempty"`
	CreatedAt   string          `json:"created_at"`
}

// quotaUsed is what an account holds: artifacts' stored bytes plus the sizes live tickets reserve.
func (s *Store) quotaUsed(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account string, now time.Time) (int64, error) {
	var stored, reserved int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(stored_bytes), 0) FROM mcp_artifacts WHERE account_id = ?`, account).Scan(&stored); err != nil {
		return 0, err
	}
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes), 0) FROM mcp_upload_tickets WHERE account_id = ?
		AND ((status = 'uploading' AND created_at > ?) OR (status = 'pending' AND expires_at > ?))`, account,
		now.Add(-uploadingHold).UnixMilli(), now.UnixMilli()).Scan(&reserved); err != nil {
		return 0, err
	}
	return stored + reserved, nil
}

var errQuota = errors.New("quota exceeded")

func (s *Store) insertArtifact(ctx context.Context, q execer, a Artifact, now time.Time) error {
	if len(a.Report) == 0 {
		a.Report = json.RawMessage("{}")
	}
	_, err := q.ExecContext(ctx, `INSERT INTO mcp_artifacts (artifact_id, account_id, client_id, task_id, kind, name, size_bytes,
		stored_bytes, sha256, report, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ArtifactID, a.AccountID, a.ClientID,
		a.TaskID, a.Kind, a.Name, a.SizeBytes, a.StoredBytes, a.SHA256, string(a.Report), now.UnixMilli())
	return err
}

// putArtifactWithin inserts an artifact if the account's quota still has room for it, in one transaction.
func (s *Store) putArtifactWithin(ctx context.Context, a Artifact, quota int64, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	used, err := s.quotaUsed(ctx, tx, a.AccountID, now)
	if err != nil {
		return err
	}
	if used+a.StoredBytes > quota {
		return errQuota
	}
	if err := s.insertArtifact(ctx, tx, a, now); err != nil {
		return err
	}
	return tx.Commit()
}

// Artifact is an account's artifact; another account's is ErrNotFound.
func (s *Store) Artifact(ctx context.Context, account, id string) (Artifact, error) {
	var a Artifact
	var report string
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT artifact_id, account_id, client_id, task_id, kind, name, size_bytes, stored_bytes,
		sha256, report, created_at FROM mcp_artifacts WHERE artifact_id = ? AND account_id = ?`, id, account).Scan(&a.ArtifactID,
		&a.AccountID, &a.ClientID, &a.TaskID, &a.Kind, &a.Name, &a.SizeBytes, &a.StoredBytes, &a.SHA256, &report, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, ErrNotFound
	}
	if err != nil {
		return Artifact{}, err
	}
	a.Report = json.RawMessage(report)
	a.CreatedAt = time.UnixMilli(at).UTC().Format(time.RFC3339)
	return a, nil
}

// uploadTicket is a ticket row.
type uploadTicket struct {
	TicketID, AccountID, ClientID, TaskID, Filename, SHA256, Status, ArtifactID string
	SizeBytes, ExpiresAt                                                        int64
}

// issueTicket reserves size bytes of the account's quota for a one-time upload.
func (s *Store) issueTicket(ctx context.Context, t uploadTicket, secret string, quota int64, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Tickets being uploaded count too: claiming a ticket must not free its place for another one.
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_upload_tickets WHERE account_id = ? AND
		((status = 'pending' AND expires_at > ?) OR (status = 'uploading' AND created_at > ?))`, t.AccountID, now.UnixMilli(),
		now.Add(-uploadingHold).UnixMilli()).Scan(&pending); err != nil {
		return err
	}
	if pending >= maxPendingTickets {
		return errQuota
	}
	used, err := s.quotaUsed(ctx, tx, t.AccountID, now)
	if err != nil {
		return err
	}
	if used+t.SizeBytes > quota {
		return errQuota
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_upload_tickets (ticket_hash, ticket_id, account_id, client_id, task_id,
		filename, size_bytes, sha256, status, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
		hashHex(secret), t.TicketID, t.AccountID, t.ClientID, t.TaskID, t.Filename, t.SizeBytes, t.SHA256, t.ExpiresAt,
		now.UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// claimTicket takes a pending, unexpired ticket for its one upload: from here no second request can use it.
func (s *Store) claimTicket(ctx context.Context, secret string, now time.Time) (uploadTicket, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return uploadTicket{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var t uploadTicket
	hash := hashHex(secret)
	err = tx.QueryRowContext(ctx, `SELECT ticket_id, account_id, client_id, task_id, filename, size_bytes, sha256, status,
		expires_at FROM mcp_upload_tickets WHERE ticket_hash = ?`, hash).Scan(&t.TicketID, &t.AccountID, &t.ClientID,
		&t.TaskID, &t.Filename, &t.SizeBytes, &t.SHA256, &t.Status, &t.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return uploadTicket{}, ErrNotFound
	}
	if err != nil {
		return uploadTicket{}, err
	}
	if t.Status != "pending" || now.UnixMilli() >= t.ExpiresAt {
		return uploadTicket{}, ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_upload_tickets SET status = 'uploading' WHERE ticket_hash = ? AND status = 'pending'`, hash); err != nil {
		return uploadTicket{}, err
	}
	return t, tx.Commit()
}

// finishTicket records how an upload ended (done with its artifact, or failed); the artifact row is written in the
// same transaction so the reservation and the stored bytes never count twice.
func (s *Store) finishTicket(ctx context.Context, ticketID string, a *Artifact, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	status, artifact := "failed", ""
	if a != nil {
		if err := s.insertArtifact(ctx, tx, *a, now); err != nil {
			return err
		}
		status, artifact = "done", a.ArtifactID
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_upload_tickets SET status = ?, artifact_id = ? WHERE ticket_id = ?`, status, artifact, ticketID); err != nil {
		return err
	}
	return tx.Commit()
}
