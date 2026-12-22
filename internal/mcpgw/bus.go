package mcpgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Inbox origins: who put an item in an account's inbox.
const (
	OriginPersona = "persona" // the owner, through Persona (an approved hand-off, a note)
	OriginAgent   = "agent"   // another agent's words, always inside an Envelope
)

// InboxItem is one item in an account's inbox.
type InboxItem struct {
	Seq       int64           `json:"seq"`
	TaskID    string          `json:"task_id,omitempty"`
	Kind      string          `json:"kind"`
	Body      json.RawMessage `json:"body"`
	CreatedAt string          `json:"created_at"`
}

// PostInbox appends an item to an account's inbox (the extension writes these; body is any JSON value).
func (s *Store) PostInbox(ctx context.Context, accountID, taskID, kind string, body any, now time.Time) (int64, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	return execInsert(ctx, s.db, `INSERT INTO mcp_inbox (account_id, task_id, kind, body, created_at) VALUES (?, ?, ?, ?, ?)`,
		accountID, taskID, kind, string(b), now.UnixMilli())
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func execInsert(ctx context.Context, q execer, query string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// PullInbox is the account's items after a cursor, oldest first; taskID "" is every task.
func (s *Store) PullInbox(ctx context.Context, accountID, taskID string, after int64, limit int) ([]InboxItem, bool, error) {
	q := `SELECT seq, task_id, kind, body, created_at FROM mcp_inbox WHERE account_id = ? AND seq > ?`
	a := []any{accountID, after}
	if taskID != "" {
		q += ` AND task_id = ?`
		a = append(a, taskID)
	}
	q += ` ORDER BY seq LIMIT ?`
	a = append(a, limit+1)
	rows, err := s.db.QueryContext(ctx, q, a...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []InboxItem
	for rows.Next() {
		var it InboxItem
		var body string
		var at int64
		if err := rows.Scan(&it.Seq, &it.TaskID, &it.Kind, &body, &at); err != nil {
			return nil, false, err
		}
		it.Body = json.RawMessage(body)
		it.CreatedAt = time.UnixMilli(at).UTC().Format(time.RFC3339)
		out = append(out, it)
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, rows.Err()
}

// ContextRef is a piece of context an account may read.
type ContextRef struct {
	RefID     string
	AccountID string
	Title     string
	Untrusted bool
	Content   []byte
}

// PutContext stores a piece of context readable by one account only (the extension writes these).
func (s *Store) PutContext(ctx context.Context, c ContextRef, now time.Time) (string, error) {
	if c.RefID == "" {
		c.RefID = newID("ctx_")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO mcp_context (ref_id, account_id, title, untrusted, content, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, c.RefID, c.AccountID, c.Title, boolInt(c.Untrusted), c.Content, now.UnixMilli())
	return c.RefID, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// contextFor is the account's own context row. Another account's row is ErrNotFound, exactly as a missing one.
func (s *Store) contextFor(ctx context.Context, accountID, refID string) (ContextRef, error) {
	var c ContextRef
	var untrusted int
	err := s.db.QueryRowContext(ctx, `SELECT ref_id, account_id, title, untrusted, content FROM mcp_context
		WHERE ref_id = ? AND account_id = ?`, refID, accountID).Scan(&c.RefID, &c.AccountID, &c.Title, &untrusted, &c.Content)
	if errors.Is(err, sql.ErrNoRows) {
		return ContextRef{}, ErrNotFound
	}
	c.Untrusted = untrusted != 0
	return c, err
}

// Status is a status report.
type Status struct {
	StatusID  string   `json:"status_id"`
	AccountID string   `json:"account_id"`
	ClientID  string   `json:"client_id"`
	TaskID    string   `json:"task_id,omitempty"`
	State     string   `json:"state"`
	Summary   Envelope `json:"summary"`
	// Sequence is the reporter's own order within the task; 0 when the report came without one.
	Sequence  int64  `json:"sequence,omitempty"`
	CreatedAt string `json:"created_at"`
}

const statusCols = `status_id, account_id, client_id, task_id, state, summary, sequence, created_at`

func scanStatus(r scanner) (Status, error) {
	var st Status
	var sum string
	var at int64
	if err := r.Scan(&st.StatusID, &st.AccountID, &st.ClientID, &st.TaskID, &st.State, &sum, &st.Sequence, &at); err != nil {
		return Status{}, err
	}
	st.Summary = ParseEnvelope(sum)
	st.CreatedAt = time.UnixMilli(at).UTC().Format(time.RFC3339)
	return st, nil
}

// errRateLimited is a report over the per-minute limit.
var errRateLimited = errors.New("rate limited")

// staleSequenceError is a sequenced report that is not newer than the task's latest sequenced one.
type staleSequenceError struct{ latest int64 }

func (e *staleSequenceError) Error() string {
	return fmt.Sprintf("sequence must be greater than %d", e.latest)
}

// reportStatus stores a report unless the account's latest report for the task is the same (then that one is
// answered, duplicate true, and nothing counts against the limit); more than max new reports in per is refused.
//
// Content alone cannot tell a late copy of "running" from a real return to running after the owner's answer, so only
// the reporter can order its reports. One with a Sequence is a duplicate of the stored report with the same sequence
// and content, however late it comes, and is otherwise stored only if its sequence is above every one the account has
// used for the task (staleSequenceError if not). One without keeps the behaviour above.
func (s *Store) reportStatus(ctx context.Context, st Status, dedupe string, max int, per time.Duration, now time.Time) (id string, duplicate bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback() }()
	handoff := IsHandoffID(st.TaskID)
	if handoff {
		var ok bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mcp_handoffs WHERE handoff_id=? AND target_account_id=? AND status='approved' AND resolved_at<=?)`, st.TaskID, st.AccountID, now.UnixMilli()).Scan(&ok); err != nil {
			return "", false, err
		}
		if !ok {
			return "", false, ErrNotFound
		}
	}
	if st.Sequence > 0 {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT status_id FROM mcp_status WHERE account_id = ? AND task_id = ? AND
			sequence = ? AND dedupe = ?`, st.AccountID, st.TaskID, st.Sequence, dedupe).Scan(&id)
		if err == nil {
			return id, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", false, err
		}
	}
	var lastID, lastDedupe, lastState string
	err = tx.QueryRowContext(ctx, `SELECT status_id, dedupe, state FROM mcp_status WHERE account_id = ? AND task_id = ?
		ORDER BY rowid DESC LIMIT 1`, st.AccountID, st.TaskID).Scan(&lastID, &lastDedupe, &lastState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	if err == nil && st.Sequence == 0 && lastDedupe == dedupe {
		return lastID, true, nil
	}
	if handoff && lastID != "" && (lastState == "done" || lastState == "failed" || st.State == "delivered") {
		return "", false, ErrHandoffChanged
	}
	if st.Sequence > 0 {
		var latest int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(MAX(sequence), 0) FROM mcp_status WHERE account_id = ? AND
			task_id = ?`, st.AccountID, st.TaskID).Scan(&latest); err != nil {
			return "", false, err
		}
		if st.Sequence <= latest {
			return "", false, &staleSequenceError{latest: latest}
		}
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_status WHERE account_id = ? AND created_at > ?`,
		st.AccountID, now.Add(-per).UnixMilli()).Scan(&n); err != nil {
		return "", false, err
	}
	if n >= max {
		return "", false, errRateLimited
	}
	id = newID("st_")
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_status (status_id, account_id, client_id, task_id, state, summary,
		dedupe, sequence, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, st.AccountID, st.ClientID, st.TaskID, st.State,
		st.Summary.JSON(), dedupe, st.Sequence, now.UnixMilli()); err != nil {
		return "", false, err
	}
	return id, false, tx.Commit()
}

// HandoffStatus is the latest report the target account made on an approved hand-off, nil when there is none. Like
// the sender's receipt, it never takes another account's report on the same task id.
func (s *Store) HandoffStatus(ctx context.Context, h Handoff) (*Status, error) {
	if h.Status != HandoffApproved {
		return nil, nil
	}
	st, err := scanStatus(s.db.QueryRowContext(ctx, `SELECT `+statusCols+` FROM mcp_status WHERE account_id = ? AND
		task_id = ? AND created_at >= ? ORDER BY rowid DESC LIMIT 1`, h.TargetAccountID, h.HandoffID, h.ResolvedAt))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// Statuses are an account's latest reports, newest first.
func (s *Store) Statuses(ctx context.Context, accountID string, limit int) ([]Status, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+statusCols+`
		FROM mcp_status WHERE account_id = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Status
	for rows.Next() {
		st, err := scanStatus(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}
