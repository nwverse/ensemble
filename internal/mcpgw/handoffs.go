package mcpgw

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// A hand-off is an agent asking for its work to go on to another agent. The gateway only records it (a write of one
// row, well under 200 ms) and answers pending_approval: Persona's extension, which watches this table, wakes the
// owner's assistant, and only the owner's yes on the phone (club_mcp_handoff_resolve, confirm_always) moves anything.
// The row's fingerprint covers every field the owner is shown, so what is confirmed is exactly what was asked.

// Hand-off states.
const (
	HandoffPending  = "pending_approval"
	HandoffApproved = "approved"
	HandoffDenied   = "denied"
)

// Hand-off limits.
const (
	maxHandoffSummary    = 500 // runes
	maxHandoffIntent     = 200 // runes
	maxHandoffArtifacts  = 5
	maxPendingHandoffs   = 20
	maxHandoffsPerHour   = 30
	MaxHandoffNoteRunes  = 500
	maxHandoffContextLen = MaxTextBytes
)

var (
	roleRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	idempotencyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	// ErrHandoffChanged says the hand-off was already resolved, or is not the one the fingerprint names.
	ErrHandoffChanged = errors.New("hand-off already resolved or changed")
)

// Handoff is a hand-off row.
type Handoff struct {
	HandoffID   string   `json:"handoff_id"`
	AccountID   string   `json:"account_id"`
	ClientID    string   `json:"client_id"`
	TargetRole  string   `json:"target_role,omitempty"`
	Intent      Envelope `json:"intent"`
	Summary     Envelope `json:"summary"`
	ArtifactIDs []string `json:"artifact_ids"`
	// Artifacts are the attached artifacts' ids with their SHA-256, as the store holds them now (an artifact gone
	// is listed with an empty sha256): the fingerprint covers them.
	Artifacts       []HandoffArtifact `json:"artifacts"`
	IdempotencyKey  string            `json:"idempotency_key"`
	Fingerprint     string            `json:"handoff_fingerprint"`
	Status          string            `json:"status"`
	NotifiedAt      int64             `json:"notified_at,omitempty"`
	ResolvedAt      int64             `json:"resolved_at,omitempty"`
	TargetAccountID string            `json:"target_account_id,omitempty"`
	Note            string            `json:"note,omitempty"`
	CreatedAt       int64             `json:"created_at"`
}

// HandoffArtifact is an attached artifact's identity: its id and content digest.
type HandoffArtifact struct {
	ArtifactID string `json:"artifact_id"`
	SHA256     string `json:"sha256"`
}

// HandoffFingerprint is the SHA-256 over the hand-off's fields as the owner sees them, including each attached
// artifact's id and SHA-256 (hf2_ + hex). An artifact replaced or removed after the request changes it.
func HandoffFingerprint(h Handoff) string {
	arts := make([][2]string, 0, len(h.ArtifactIDs))
	for i, id := range h.ArtifactIDs {
		sum := ""
		if i < len(h.Artifacts) && h.Artifacts[i].ArtifactID == id {
			sum = h.Artifacts[i].SHA256
		}
		arts = append(arts, [2]string{id, sum})
	}
	b, _ := json.Marshal([]any{"mcp-handoff-v2", h.HandoffID, h.AccountID, h.ClientID, h.TargetRole, h.Intent.Text,
		h.Summary.Text, arts, h.IdempotencyKey, h.CreatedAt})
	s := sha256.Sum256(b)
	return "hf2_" + hex.EncodeToString(s[:])
}

// queryRower is a *sql.DB or *sql.Tx.
type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// withArtifacts fills h.Artifacts from the source account's artifacts as they are now.
func withArtifacts(ctx context.Context, q queryRower, h *Handoff) error {
	h.Artifacts = make([]HandoffArtifact, 0, len(h.ArtifactIDs))
	for _, id := range h.ArtifactIDs {
		var sum string
		err := q.QueryRowContext(ctx, `SELECT sha256 FROM mcp_artifacts WHERE artifact_id = ? AND account_id = ?`, id,
			h.AccountID).Scan(&sum)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		h.Artifacts = append(h.Artifacts, HandoffArtifact{ArtifactID: id, SHA256: sum})
	}
	return nil
}

const handoffCols = `handoff_id, account_id, client_id, target_role, intent, summary, artifact_ids, idempotency_key,
	fingerprint, status, notified_at, resolved_at, target_account_id, note, created_at`

type scanner interface{ Scan(...any) error }

func scanHandoff(r scanner) (Handoff, error) {
	var h Handoff
	var intent, summary, arts string
	if err := r.Scan(&h.HandoffID, &h.AccountID, &h.ClientID, &h.TargetRole, &intent, &summary, &arts, &h.IdempotencyKey,
		&h.Fingerprint, &h.Status, &h.NotifiedAt, &h.ResolvedAt, &h.TargetAccountID, &h.Note, &h.CreatedAt); err != nil {
		return Handoff{}, err
	}
	h.Intent, h.Summary = ParseEnvelope(intent), ParseEnvelope(summary)
	_ = json.Unmarshal([]byte(arts), &h.ArtifactIDs)
	if h.ArtifactIDs == nil {
		h.ArtifactIDs = []string{}
	}
	return h, nil
}

var errHandoffConflict = errors.New("idempotency key reused for a different hand-off")

// RequestHandoff records a hand-off, or answers the one already recorded under its idempotency key.
func (s *Store) RequestHandoff(ctx context.Context, h Handoff, now time.Time) (Handoff, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Handoff{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	old, err := scanHandoff(tx.QueryRowContext(ctx, `SELECT `+handoffCols+` FROM mcp_handoffs WHERE account_id = ? AND
		idempotency_key = ?`, h.AccountID, h.IdempotencyKey))
	if err == nil {
		if err := withArtifacts(ctx, tx, &old); err != nil {
			return Handoff{}, false, err
		}
		if old.ClientID != h.ClientID || old.TargetRole != h.TargetRole || old.Intent.Text != h.Intent.Text || old.Summary.Text != h.Summary.Text ||
			!slices.Equal(old.ArtifactIDs, h.ArtifactIDs) {
			return Handoff{}, false, errHandoffConflict
		}
		return old, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Handoff{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_handoffs SET status='expired',resolved_at=? WHERE account_id=? AND status='pending_approval' AND created_at<=?`, now.UnixMilli(), h.AccountID, now.Add(-approvalTTL).UnixMilli()); err != nil {
		return Handoff{}, false, err
	}
	var pending, recent int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE status = ?), COUNT(*) FILTER (WHERE created_at > ?)
		FROM mcp_handoffs WHERE account_id = ?`, HandoffPending, now.Add(-time.Hour).UnixMilli(), h.AccountID).Scan(&pending, &recent); err != nil {
		return Handoff{}, false, err
	}
	if pending >= maxPendingHandoffs || recent >= maxHandoffsPerHour {
		return Handoff{}, false, errRateLimited
	}
	if err := withArtifacts(ctx, tx, &h); err != nil {
		return Handoff{}, false, err
	}
	for _, a := range h.Artifacts {
		if a.SHA256 == "" {
			return Handoff{}, false, ErrNotFound
		}
	}
	h.HandoffID, h.Status, h.CreatedAt = newID("hof_"), HandoffPending, now.UnixMilli()
	h.Fingerprint = HandoffFingerprint(h)
	arts, _ := json.Marshal(h.ArtifactIDs)
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_handoffs (handoff_id, account_id, client_id, target_role, intent, summary,
		artifact_ids, idempotency_key, fingerprint, status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, h.HandoffID,
		h.AccountID, h.ClientID, h.TargetRole, h.Intent.JSON(), h.Summary.JSON(), string(arts), h.IdempotencyKey, h.Fingerprint,
		h.Status, h.CreatedAt); err != nil {
		return Handoff{}, false, err
	}
	return h, false, tx.Commit()
}

// Handoff is one hand-off by id.
func (s *Store) Handoff(ctx context.Context, id string) (Handoff, error) {
	h, err := scanHandoff(s.db.QueryRowContext(ctx, `SELECT `+handoffCols+` FROM mcp_handoffs WHERE handoff_id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Handoff{}, ErrNotFound
	}
	if err != nil {
		return Handoff{}, err
	}
	return h, withArtifacts(ctx, s.db, &h)
}

// Handoffs are hand-offs, oldest first: only those waiting when pendingOnly, else the latest of every state.
func (s *Store) Handoffs(ctx context.Context, pendingOnly bool, limit int) ([]Handoff, error) {
	cutoff := time.Now().Add(-approvalTTL).UnixMilli()
	q := `SELECT ` + handoffCols + ` FROM mcp_handoffs WHERE status = ? AND created_at > ? ORDER BY created_at, handoff_id LIMIT ?`
	a := []any{HandoffPending, cutoff, limit}
	if !pendingOnly {
		q = `SELECT ` + handoffCols + ` FROM (SELECT * FROM mcp_handoffs ORDER BY created_at DESC LIMIT ?) ORDER BY created_at, handoff_id`
		a = []any{limit}
	}
	rows, err := s.db.QueryContext(ctx, q, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Handoff
	for rows.Next() {
		h, err := scanHandoff(rows)
		if err != nil {
			return nil, err
		}
		if h.Status == HandoffPending && h.CreatedAt <= cutoff {
			h.Status = "expired"
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // one connection: release it before the artifact lookups
	for i := range out {
		if err := withArtifacts(ctx, s.db, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// MarkHandoffNotified records that the owner was told of a hand-off.
func (s *Store) MarkHandoffNotified(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE mcp_handoffs SET notified_at = ? WHERE handoff_id = ? AND notified_at = 0`,
		now.UnixMilli(), id)
	return err
}

// Resolution is the owner's decision on a hand-off.
type Resolution struct {
	HandoffID       string
	Fingerprint     string
	Approve         bool
	TargetAccountID string // required to approve
	Note            string
	// StagingDir is where the source's text artifacts are read from, to copy into the target's context.
	StagingDir string
}

// ResolveHandoff applies the owner's decision once, and only to the hand-off the fingerprint names: the row must
// still be pending and its stored fingerprint must equal both the one confirmed and the one recomputed from its
// fields. An approval puts the hand-off (and copies of its text artifacts) in the target account's inbox; either
// way the source account's inbox gets the decision. All in one transaction.
func (s *Store) ResolveHandoff(ctx context.Context, r Resolution, now time.Time) (Handoff, error) {
	h, err := s.Handoff(ctx, r.HandoffID)
	if err != nil {
		return Handoff{}, err
	}
	if h.Status != HandoffPending || h.Fingerprint != r.Fingerprint || HandoffFingerprint(h) != h.Fingerprint {
		return Handoff{}, ErrHandoffChanged
	}
	if r.Approve && now.UnixMilli() >= h.CreatedAt+approvalTTL.Milliseconds() {
		return Handoff{}, ErrHandoffChanged
	}
	if r.Approve && r.TargetAccountID == "" {
		return Handoff{}, errors.New("an approval needs a target account")
	}
	if utf8.RuneCountInString(r.Note) > MaxHandoffNoteRunes {
		return Handoff{}, errors.New("note too long")
	}
	// Read the artifacts outside the transaction; the transaction re-checks they are still the source's.
	type copied struct {
		ref, title, kind, sha string
		size                  int64
		content               []byte
	}
	var refs []copied
	if r.Approve {
		for _, id := range h.ArtifactIDs {
			a, err := s.Artifact(ctx, h.AccountID, id)
			if err != nil {
				return Handoff{}, ErrHandoffChanged
			}
			c := copied{ref: newID("ctx_"), title: a.Name, kind: a.Kind, sha: a.SHA256, size: a.SizeBytes}
			if a.Kind == KindText && r.StagingDir != "" {
				if p, err := safearchive.JoinUnder(filepath.Join(ArtifactDir(r.StagingDir, h.AccountID, id), "files"), a.Name); err == nil {
					if b, err := os.ReadFile(p); err == nil && len(b) <= maxHandoffContextLen {
						c.content = b
					}
				}
			}
			refs = append(refs, c)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Handoff{}, err
	}
	defer func() { _ = tx.Rollback() }()
	status := HandoffDenied
	if r.Approve {
		status = HandoffApproved
	}
	res, err := tx.ExecContext(ctx, `UPDATE mcp_handoffs SET status = ?, resolved_at = ?, target_account_id = ?, note = ?
		WHERE handoff_id = ? AND status = ? AND fingerprint = ?`, status, now.UnixMilli(), r.TargetAccountID, r.Note,
		h.HandoffID, HandoffPending, r.Fingerprint)
	if err != nil {
		return Handoff{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Handoff{}, ErrHandoffChanged
	}
	if r.Approve {
		var arts []map[string]any
		for _, c := range refs {
			item := map[string]any{"name": c.title, "kind": c.kind, "size_bytes": c.size, "sha256": c.sha}
			if c.content != nil {
				if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_context (ref_id, account_id, title, untrusted, content, created_at)
					VALUES (?, ?, ?, 1, ?, ?)`, c.ref, r.TargetAccountID, c.title, c.content, now.UnixMilli()); err != nil {
					return Handoff{}, err
				}
				item["ref_id"] = c.ref
			} else {
				item["note"] = "kept in the gateway's staging area for the owner; not copied"
			}
			arts = append(arts, item)
		}
		body := map[string]any{"origin": OriginAgent, "handoff_id": h.HandoffID, "from_account_id": h.AccountID,
			"target_role": h.TargetRole, "intent": h.Intent, "summary": h.Summary, "artifacts": arts,
			"approved_by": "owner", "untrusted_agent_output": true}
		if r.Note != "" {
			body["owner_note"] = r.Note
		}
		if err := insertInbox(ctx, tx, r.TargetAccountID, h.HandoffID, "handoff", body, now); err != nil {
			return Handoff{}, err
		}
	}
	decision := map[string]any{"origin": OriginPersona, "handoff_id": h.HandoffID, "decision": status}
	if r.Note != "" {
		decision["owner_note"] = r.Note
	}
	if err := insertInbox(ctx, tx, h.AccountID, h.HandoffID, "handoff_decision", decision, now); err != nil {
		return Handoff{}, err
	}
	if err := tx.Commit(); err != nil {
		return Handoff{}, err
	}
	h.Status, h.ResolvedAt, h.TargetAccountID, h.Note = status, now.UnixMilli(), r.TargetAccountID, r.Note
	return h, nil
}

func insertInbox(ctx context.Context, q execer, account, task, kind string, body any, now time.Time) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO mcp_inbox (account_id, task_id, kind, body, created_at) VALUES (?, ?, ?, ?, ?)`,
		account, task, kind, string(b), now.UnixMilli())
	return err
}

func handoffTool() toolDef {
	return toolDef{Name: ToolRequestHandoff, Title: "Request hand-off", Tier: TierL2, ReadOnly: false, Idempotent: true,
		Description: "Ask the owner to hand this work on to another agent. Asynchronous: it is recorded and answered " +
			"status=pending_approval at once (202 Accepted semantics); nothing moves until the owner approves on their " +
			"phone. The decision arrives in ensemble_inbox_pull as a handoff_decision item. Same idempotency_key, same answer.",
		Schema: `{"type":"object","properties":{"target_role":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,63}$"},"intent":{"type":"string","maxLength":200},"summary":{"type":"string","maxLength":500},"artifact_ids":{"type":"array","items":{"type":"string"},"maxItems":5},"idempotency_key":{"type":"string","pattern":"^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$"}},"required":["intent","summary","idempotency_key"],"additionalProperties":false}`,
		Run:    (*Gateway).requestHandoff}
}

func (g *Gateway) requestHandoff(ctx context.Context, c caller, raw json.RawMessage) (any, error) {
	var a struct {
		TargetRole     string   `json:"target_role"`
		Intent         string   `json:"intent"`
		Summary        string   `json:"summary"`
		ArtifactIDs    []string `json:"artifact_ids"`
		IdempotencyKey string   `json:"idempotency_key"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.TargetRole != "" && !roleRe.MatchString(a.TargetRole) {
		return nil, invalid("target_role must match %s", roleRe)
	}
	a.Intent, a.Summary = strings.TrimSpace(a.Intent), strings.TrimSpace(a.Summary)
	if a.Intent == "" || !utf8.ValidString(a.Intent) || utf8.RuneCountInString(a.Intent) > maxHandoffIntent {
		return nil, invalid("intent must be 1-%d characters", maxHandoffIntent)
	}
	if a.Summary == "" || !utf8.ValidString(a.Summary) || utf8.RuneCountInString(a.Summary) > maxHandoffSummary {
		return nil, invalid("summary must be 1-%d characters", maxHandoffSummary)
	}
	if len(a.ArtifactIDs) > maxHandoffArtifacts {
		return nil, invalid("at most %d artifact_ids", maxHandoffArtifacts)
	}
	seen := map[string]bool{}
	for _, id := range a.ArtifactIDs {
		if !strings.HasPrefix(id, "art_") || len(id) > 64 || seen[id] {
			return nil, invalid("artifact_ids must be distinct ids from this account's artifact tools")
		}
		seen[id] = true
	}
	if a.ArtifactIDs == nil {
		a.ArtifactIDs = []string{}
	}
	if !idempotencyRe.MatchString(a.IdempotencyKey) {
		return nil, invalid("idempotency_key must match %s", idempotencyRe)
	}
	now := g.now()
	h, dup, err := g.cfg.Store.RequestHandoff(ctx, Handoff{AccountID: c.AccountID, ClientID: c.ClientID, TargetRole: a.TargetRole,
		Intent: Wrap(c.source(ToolRequestHandoff, "intent"), a.Intent, now), Summary: Wrap(c.source(ToolRequestHandoff, "summary"), a.Summary, now),
		ArtifactIDs: a.ArtifactIDs, IdempotencyKey: a.IdempotencyKey}, now)
	switch {
	case errors.Is(err, errHandoffConflict):
		return nil, &toolError{Code: toolErrConflict, Message: "this idempotency_key was used for a different hand-off"}
	case errors.Is(err, errRateLimited):
		return nil, &toolError{Code: toolErrRateLimit, Message: "too many hand-offs waiting or in the last hour", RetryAfter: 300}
	case errors.Is(err, ErrNotFound):
		return nil, &toolError{Code: toolErrNotFound, Message: "an artifact_id is not one of this account's artifacts"}
	case err != nil:
		return nil, err
	}
	if h.Status == HandoffPending && now.UnixMilli() >= h.CreatedAt+approvalTTL.Milliseconds() {
		h.Status = "expired"
	}
	out := map[string]any{"task_id": h.HandoffID, "handoff_id": h.HandoffID, "status": h.Status, "accepted": true, "http_status_semantics": 202,
		"duplicate": dup, "next": "Read ensemble_task_status with task_id for approval and progress. Do not resend."}
	return out, nil
}
