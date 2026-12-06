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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// A GitHub write proposal is an agent asking for a change on GitHub: an issue, a comment, or a pull request. The
// gateway holds no credential that can write and never sends GitHub anything but a GET, so it only records the
// proposal (one row) and answers pending_approval. Persona's extension wakes the owner's assistant, and only the
// owner's yes on the phone (club_mcp_gh_resolve, confirm_always) approves it; carrying an approved proposal out is
// then the owner's own act, with their own GitHub access, outside the gateway. The row's fingerprint (ghp2_) covers
// every field the owner is shown, including the attached artifact's id and SHA-256, so what is approved is exactly
// what was proposed.

// GitHub proposal kinds.
const (
	GHCreateIssue = "create_issue"
	GHComment     = "comment"
	GHCreatePR    = "create_pr"
)

// GitHub proposal limits.
const (
	maxGHProposalTitle    = 256 // runes
	MaxGHProposalBody     = 65536
	maxGHProposalArtifact = 1 << 20
	maxPendingGHProposals = 20
	maxGHProposalsPerHour = 30
	// MaxGHNoteRunes is the owner's note on a decision.
	MaxGHNoteRunes = 500
)

var (
	// ErrGHProposalChanged says the proposal was already resolved, or is not the one the fingerprint names.
	ErrGHProposalChanged = errors.New("proposal already resolved or changed")
	// ErrGHRepoRevoked says the proposal's repository is no longer on its account's allowlist.
	ErrGHRepoRevoked      = errors.New("the repository is no longer on the account's allowlist")
	errGHProposalConflict = errors.New("idempotency key reused for a different proposal")
	headRe                = regexp.MustCompile(`^(?:[A-Za-z0-9-]{1,39}:)?([A-Za-z0-9._/+-]{1,200})$`)
)

// GHProposal is a proposal row.
type GHProposal struct {
	ProposalID     string   `json:"proposal_id"`
	AccountID      string   `json:"account_id"`
	ClientID       string   `json:"client_id"`
	Kind           string   `json:"kind"`
	Repo           string   `json:"repo"`
	Number         int64    `json:"number,omitempty"`
	Base           string   `json:"base,omitempty"`
	Head           string   `json:"head,omitempty"`
	Title          Envelope `json:"title"`
	Body           Envelope `json:"body"`
	ArtifactID     string   `json:"artifact_id,omitempty"`
	ArtifactSHA256 string   `json:"artifact_sha256,omitempty"`
	IdempotencyKey string   `json:"idempotency_key"`
	Fingerprint    string   `json:"proposal_fingerprint"`
	Status         string   `json:"status"`
	NotifiedAt     int64    `json:"notified_at,omitempty"`
	ResolvedAt     int64    `json:"resolved_at,omitempty"`
	Note           string   `json:"note,omitempty"`
	CreatedAt      int64    `json:"created_at"`
}

// GHProposalFingerprint is the SHA-256 over every field of the proposal the owner is shown (ghp2_ + hex).
func GHProposalFingerprint(p GHProposal) string {
	b, _ := json.Marshal([]any{"mcp-gh-proposal-v2", p.ProposalID, p.AccountID, p.ClientID, p.Kind, p.Repo, p.Number,
		p.Base, p.Head, p.Title.Text, p.Body.Text, p.ArtifactID, p.ArtifactSHA256, p.IdempotencyKey, p.CreatedAt})
	s := sha256.Sum256(b)
	return "ghp2_" + hex.EncodeToString(s[:])
}

// LiveGHFingerprint is the fingerprint recomputed with the attached artifact's SHA-256 as the store holds it now
// (an artifact removed counts as an empty digest): a replaced or removed artifact changes it.
func (s *Store) LiveGHFingerprint(ctx context.Context, p GHProposal) (string, error) {
	return liveGHFingerprint(ctx, s.db, p)
}

func liveGHFingerprint(ctx context.Context, q queryRower, p GHProposal) (string, error) {
	if p.ArtifactID != "" {
		var sum string
		err := q.QueryRowContext(ctx, `SELECT sha256 FROM mcp_artifacts WHERE artifact_id = ? AND account_id = ?`, p.ArtifactID,
			p.AccountID).Scan(&sum)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		p.ArtifactSHA256 = sum
	}
	return GHProposalFingerprint(p), nil
}

const ghProposalCols = `proposal_id, account_id, client_id, kind, repo, number, base, head, title, body, artifact_id,
	artifact_sha256, idempotency_key, fingerprint, status, notified_at, resolved_at, note, created_at`

func scanGHProposal(r scanner) (GHProposal, error) {
	var p GHProposal
	var title, body string
	if err := r.Scan(&p.ProposalID, &p.AccountID, &p.ClientID, &p.Kind, &p.Repo, &p.Number, &p.Base, &p.Head, &title, &body,
		&p.ArtifactID, &p.ArtifactSHA256, &p.IdempotencyKey, &p.Fingerprint, &p.Status, &p.NotifiedAt, &p.ResolvedAt, &p.Note,
		&p.CreatedAt); err != nil {
		return GHProposal{}, err
	}
	p.Title, p.Body = ParseEnvelope(title), ParseEnvelope(body)
	return p, nil
}

// ProposeGH records a proposal, or answers the one already recorded under its idempotency key. The attached
// artifact, if any, must still have the SHA-256 the caller scanned.
func (s *Store) ProposeGH(ctx context.Context, p GHProposal, now time.Time) (GHProposal, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GHProposal{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	old, err := scanGHProposal(tx.QueryRowContext(ctx, `SELECT `+ghProposalCols+` FROM mcp_gh_proposals WHERE account_id = ?
		AND idempotency_key = ?`, p.AccountID, p.IdempotencyKey))
	if err == nil {
		if old.Kind != p.Kind || old.Repo != p.Repo || old.Number != p.Number || old.Base != p.Base || old.Head != p.Head ||
			old.Title.Text != p.Title.Text || old.Body.Text != p.Body.Text || old.ArtifactID != p.ArtifactID ||
			old.ArtifactSHA256 != p.ArtifactSHA256 {
			return GHProposal{}, false, errGHProposalConflict
		}
		return old, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return GHProposal{}, false, err
	}
	var pending, recent int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE status = ?), COUNT(*) FILTER (WHERE created_at > ?)
		FROM mcp_gh_proposals WHERE account_id = ?`, HandoffPending, now.Add(-time.Hour).UnixMilli(), p.AccountID).Scan(&pending, &recent); err != nil {
		return GHProposal{}, false, err
	}
	if pending >= maxPendingGHProposals || recent >= maxGHProposalsPerHour {
		return GHProposal{}, false, errRateLimited
	}
	if p.ArtifactID != "" {
		var sum string
		err := tx.QueryRowContext(ctx, `SELECT sha256 FROM mcp_artifacts WHERE artifact_id = ? AND account_id = ?`, p.ArtifactID,
			p.AccountID).Scan(&sum)
		if errors.Is(err, sql.ErrNoRows) || err == nil && sum != p.ArtifactSHA256 {
			return GHProposal{}, false, ErrNotFound
		}
		if err != nil {
			return GHProposal{}, false, err
		}
	}
	p.ProposalID, p.Status, p.CreatedAt = newID("ghq_"), HandoffPending, now.UnixMilli()
	p.Fingerprint = GHProposalFingerprint(p)
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_gh_proposals (proposal_id, account_id, client_id, kind, repo, number, base,
		head, title, body, artifact_id, artifact_sha256, idempotency_key, fingerprint, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.ProposalID, p.AccountID, p.ClientID, p.Kind, p.Repo, p.Number,
		p.Base, p.Head, p.Title.JSON(), p.Body.JSON(), p.ArtifactID, p.ArtifactSHA256, p.IdempotencyKey, p.Fingerprint, p.Status,
		p.CreatedAt); err != nil {
		return GHProposal{}, false, err
	}
	return p, false, tx.Commit()
}

// GHProposal is one proposal by id.
func (s *Store) GHProposal(ctx context.Context, id string) (GHProposal, error) {
	p, err := scanGHProposal(s.db.QueryRowContext(ctx, `SELECT `+ghProposalCols+` FROM mcp_gh_proposals WHERE proposal_id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return GHProposal{}, ErrNotFound
	}
	return p, err
}

// GHProposals are proposals, oldest first: only those waiting when pendingOnly, else the latest of every state.
func (s *Store) GHProposals(ctx context.Context, pendingOnly bool, limit int) ([]GHProposal, error) {
	q := `SELECT ` + ghProposalCols + ` FROM mcp_gh_proposals WHERE status = ? ORDER BY created_at, proposal_id LIMIT ?`
	a := []any{HandoffPending, limit}
	if !pendingOnly {
		q = `SELECT ` + ghProposalCols + ` FROM (SELECT * FROM mcp_gh_proposals ORDER BY created_at DESC LIMIT ?) ORDER BY created_at, proposal_id`
		a = []any{limit}
	}
	rows, err := s.db.QueryContext(ctx, q, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GHProposal{}
	for rows.Next() {
		p, err := scanGHProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MarkGHProposalNotified records that the owner was told of a proposal.
func (s *Store) MarkGHProposalNotified(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE mcp_gh_proposals SET notified_at = ? WHERE proposal_id = ? AND notified_at = 0`,
		now.UnixMilli(), id)
	return err
}

// GHResolution is the owner's decision on a proposal.
type GHResolution struct {
	ProposalID  string
	Fingerprint string
	Approve     bool
	Note        string
}

// ResolveGHProposal applies the owner's decision once, and only to the proposal the fingerprint names: the row must
// still be pending, and its stored fingerprint must equal both the one confirmed and the one recomputed from its
// fields and its artifact as they are now. An approval also needs the repository still on the account's allowlist.
// The status change and the decision in the source account's inbox are one transaction. Nothing is sent to GitHub.
func (s *Store) ResolveGHProposal(ctx context.Context, r GHResolution, now time.Time) (GHProposal, error) {
	if utf8.RuneCountInString(r.Note) > MaxGHNoteRunes {
		return GHProposal{}, errors.New("note too long")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GHProposal{}, err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := scanGHProposal(tx.QueryRowContext(ctx, `SELECT `+ghProposalCols+` FROM mcp_gh_proposals WHERE proposal_id = ?`, r.ProposalID))
	if errors.Is(err, sql.ErrNoRows) {
		return GHProposal{}, ErrNotFound
	}
	if err != nil {
		return GHProposal{}, err
	}
	live, err := liveGHFingerprint(ctx, tx, p)
	if err != nil {
		return GHProposal{}, err
	}
	if p.Status != HandoffPending || r.Fingerprint == "" || p.Fingerprint != r.Fingerprint || live != p.Fingerprint {
		return GHProposal{}, ErrGHProposalChanged
	}
	status := HandoffDenied
	if r.Approve {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_account_repos WHERE account_id = ? AND repo = ?`, p.AccountID,
			p.Repo).Scan(&n); err != nil {
			return GHProposal{}, err
		}
		if n != 1 {
			return GHProposal{}, ErrGHRepoRevoked
		}
		status = HandoffApproved
	}
	res, err := tx.ExecContext(ctx, `UPDATE mcp_gh_proposals SET status = ?, resolved_at = ?, note = ? WHERE proposal_id = ? AND
		status = ? AND fingerprint = ?`, status, now.UnixMilli(), r.Note, p.ProposalID, HandoffPending, r.Fingerprint)
	if err != nil {
		return GHProposal{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return GHProposal{}, ErrGHProposalChanged
	}
	decision := map[string]any{"origin": OriginPersona, "proposal_id": p.ProposalID, "decision": status, "kind": p.Kind,
		"repo": p.Repo, "proposal_fingerprint": p.Fingerprint,
		"note": "The gateway never writes to GitHub. An approved proposal is carried out by the owner with their own access; do not resend it."}
	if r.Note != "" {
		decision["owner_note"] = r.Note
	}
	if err := insertInbox(ctx, tx, p.AccountID, "", "gh_proposal_decision", decision, now); err != nil {
		return GHProposal{}, err
	}
	if err := tx.Commit(); err != nil {
		return GHProposal{}, err
	}
	p.Status, p.ResolvedAt, p.Note = status, now.UnixMilli(), r.Note
	return p, nil
}

func ghProposeTool() toolDef {
	return toolDef{Name: ToolGHPropose, Title: "Propose a GitHub change", Tier: TierL2, ReadOnly: false, Idempotent: true,
		Description: "Propose a change on a GitHub repository on this account's allowlist for the owner to approve: kind " +
			"create_issue (title, body), comment (number, body) or create_pr (title, base, head, body), optionally with an " +
			"uploaded .patch/.diff artifact_id. Asynchronous: it is recorded and answered status=pending_approval at once " +
			"(202 Accepted semantics); the gateway itself never writes to GitHub. Text or artifacts carrying credentials " +
			"are refused. The decision arrives in ensemble_inbox_pull as a gh_proposal_decision item. Same " +
			"idempotency_key (or, without one, the same proposal), same answer.",
		Schema: `{"type":"object","properties":{"kind":{"type":"string","enum":["create_issue","comment","create_pr"]},"repo":{"type":"string","pattern":"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$"},"number":{"type":"integer","minimum":1},"base":{"type":"string","maxLength":200},"head":{"type":"string","maxLength":240},"title":{"type":"string","maxLength":256},"body":{"type":"string","maxLength":65536},"artifact_id":{"type":"string","maxLength":64},"idempotency_key":{"type":"string","pattern":"^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$"}},"required":["kind","repo"],"additionalProperties":false}`,
		Run:    (*Gateway).ghPropose}
}

// checkTitle validates a proposal title: one line of text.
func checkTitle(s string) error {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxGHProposalTitle {
		return invalid("title must be at most %d characters", maxGHProposalTitle)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return invalid("title must be one line without control characters")
		}
	}
	return nil
}

// proposalArtifact checks an attached artifact: the caller's, a .patch or .diff of UTF-8 text up to 1 MiB, not
// quarantined, its stored bytes matching its SHA-256 and free of credentials. It returns the SHA-256.
func (g *Gateway) proposalArtifact(ctx context.Context, account, id string) (string, error) {
	if !strings.HasPrefix(id, "art_") || len(id) > 64 {
		return "", invalid("artifact_id must be an id from this account's artifact tools")
	}
	a, err := g.cfg.Store.Artifact(ctx, account, id)
	if errors.Is(err, ErrNotFound) {
		return "", &toolError{Code: toolErrNotFound, Message: "artifact_id is not one of this account's artifacts"}
	}
	if err != nil {
		return "", err
	}
	name := strings.ToLower(a.Name)
	if a.Kind == KindArchive || !(strings.HasSuffix(name, ".patch") || strings.HasSuffix(name, ".diff")) {
		return "", invalid("artifact_id must be a .patch or .diff file, not an archive or another kind of file")
	}
	if a.SizeBytes > maxGHProposalArtifact {
		return "", invalid("the attached patch must be at most %d bytes", maxGHProposalArtifact)
	}
	var rep safearchive.Report
	_ = json.Unmarshal(a.Report, &rep)
	if len(rep.Quarantined) > 0 || len(rep.Secrets) > 0 || safearchive.HasQuarantineName(a.Name) {
		return "", &toolError{Code: toolErrBlocked, Message: "the attached artifact is quarantined or carries credentials"}
	}
	if g.cfg.StagingDir == "" {
		return "", errors.New("no staging directory")
	}
	p, err := safearchive.JoinUnder(filepath.Join(ArtifactDir(g.cfg.StagingDir, account, id), "files"), a.Name)
	if err != nil {
		return "", &toolError{Code: toolErrBlocked, Message: "bad artifact path"}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", &toolError{Code: toolErrNotFound, Message: "the attached artifact's file is gone"}
	}
	sum := sha256.Sum256(b)
	if len(b) > maxGHProposalArtifact || hex.EncodeToString(sum[:]) != a.SHA256 {
		return "", &toolError{Code: toolErrBlocked, Message: "the attached artifact does not match its recorded SHA-256"}
	}
	if !utf8.Valid(b) {
		return "", invalid("the attached patch must be UTF-8 text")
	}
	if kinds := safearchive.FindSecrets(b); len(kinds) > 0 {
		return "", &toolError{Code: toolErrBlocked, Message: "the attached patch carries credentials (" + strings.Join(kinds, ", ") + "); remove them first"}
	}
	return a.SHA256, nil
}

func (g *Gateway) ghPropose(ctx context.Context, c caller, raw json.RawMessage) (any, error) {
	var a struct {
		Kind           string `json:"kind"`
		Repo           string `json:"repo"`
		Number         *int64 `json:"number"`
		Base           string `json:"base"`
		Head           string `json:"head"`
		Title          string `json:"title"`
		Body           string `json:"body"`
		ArtifactID     string `json:"artifact_id"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	a.Title = strings.TrimSpace(a.Title)
	if err := checkTitle(a.Title); err != nil {
		return nil, err
	}
	if !utf8.ValidString(a.Body) || len(a.Body) > MaxGHProposalBody {
		return nil, invalid("body must be at most %d bytes of UTF-8", MaxGHProposalBody)
	}
	var number int64
	if a.Number != nil {
		number = *a.Number
		if number < 1 {
			return nil, invalid("number must be >= 1")
		}
	}
	switch a.Kind {
	case GHCreateIssue:
		if a.Title == "" || number != 0 || a.Base != "" || a.Head != "" {
			return nil, invalid("create_issue takes a title and a body, and no number, base or head")
		}
	case GHComment:
		if number == 0 || strings.TrimSpace(a.Body) == "" || a.Title != "" || a.Base != "" || a.Head != "" {
			return nil, invalid("comment takes a number and a body, and no title, base or head")
		}
	case GHCreatePR:
		if a.Title == "" || number != 0 || a.Base == "" || a.Head == "" {
			return nil, invalid("create_pr takes a title, base, head and body, and no number")
		}
		if err := checkRef(a.Base); err != nil {
			return nil, invalid("base must be a branch name")
		}
		m := headRe.FindStringSubmatch(a.Head)
		if m == nil || checkRef(m[1]) != nil {
			return nil, invalid("head must be a branch name, optionally owner:branch")
		}
	default:
		return nil, invalid("kind must be create_issue, comment or create_pr")
	}
	for _, f := range []struct{ name, v string }{{"title", a.Title}, {"body", a.Body}, {"base", a.Base}, {"head", a.Head}} {
		if kinds := safearchive.FindSecrets([]byte(f.v)); len(kinds) > 0 {
			return nil, &toolError{Code: toolErrBlocked, Message: f.name + " carries credentials (" + strings.Join(kinds, ", ") + "); remove them first"}
		}
	}
	if a.IdempotencyKey != "" && !idempotencyRe.MatchString(a.IdempotencyKey) {
		return nil, invalid("idempotency_key must match %s", idempotencyRe)
	}
	repo, err := g.ghRepo(ctx, c, a.Repo, true)
	if err != nil {
		return nil, err
	}
	var artSHA string
	if a.ArtifactID != "" {
		if artSHA, err = g.proposalArtifact(ctx, c.AccountID, a.ArtifactID); err != nil {
			return nil, err
		}
	}
	key := a.IdempotencyKey
	if key == "" {
		b, _ := json.Marshal([]any{a.Kind, repo, number, a.Base, a.Head, a.Title, a.Body, a.ArtifactID, artSHA})
		s := sha256.Sum256(b)
		key = "auto:" + hex.EncodeToString(s[:16])
	}
	now := g.now()
	p, dup, err := g.cfg.Store.ProposeGH(ctx, GHProposal{AccountID: c.AccountID, ClientID: c.ClientID, Kind: a.Kind, Repo: repo,
		Number: number, Base: a.Base, Head: a.Head, Title: Wrap(c.source(ToolGHPropose, "title"), a.Title, now),
		Body: Wrap(c.source(ToolGHPropose, "body"), a.Body, now), ArtifactID: a.ArtifactID, ArtifactSHA256: artSHA,
		IdempotencyKey: key}, now)
	switch {
	case errors.Is(err, errGHProposalConflict):
		return nil, &toolError{Code: toolErrConflict, Message: "this idempotency_key was used for a different proposal"}
	case errors.Is(err, errRateLimited):
		return nil, &toolError{Code: toolErrRateLimit, Message: "too many proposals waiting or in the last hour", RetryAfter: 300}
	case errors.Is(err, ErrNotFound):
		return nil, &toolError{Code: toolErrConflict, Message: "the attached artifact changed while it was checked; try again"}
	case err != nil:
		return nil, err
	}
	return map[string]any{"proposal_id": p.ProposalID, "status": p.Status, "accepted": true, "http_status_semantics": 202,
		"duplicate": dup, "idempotency_key": p.IdempotencyKey, "proposal_fingerprint": p.Fingerprint,
		"next": "Poll ensemble_inbox_pull for a gh_proposal_decision item; do not resend. The gateway never writes to GitHub itself."}, nil
}
