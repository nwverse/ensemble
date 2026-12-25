package companion

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/safearchive"
	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	consentSource = "personal-agent-club"
	approveExact  = "Approve exact text task"
	declineExact  = "Do not queue"

	// ApprovalWindow is how long after the request the owner's approval can be used.
	ApprovalWindow = 10 * time.Minute
)

// Target is returned from the live Persona grant and existing session registry,
// not built from a browser's permissions, labels, or an assumed task alias.
type Target struct {
	AccountID  string
	SessionID  string
	SessionKey string // native session identity, never supplied by the browser
	Label      string
	GrantEpoch string // changes on revoke/regrant, including when the same IDs return
}

type TargetAuthorizer func(context.Context, string, string, string) (Target, error)

type OwnerDecisions interface {
	RaiseDecision(context.Context, ext.RaiseDecisionRequest) (ext.RaiseDecisionResult, error)
	GetDecision(context.Context, string) (ext.OutsideDecision, error)
}

type ConsentStore struct{ db *sql.DB }

type Consent struct {
	TaskID     string
	DecisionID string
	Claimed    bool
	Duplicate  bool
}

type consentRow struct {
	id, binding, decision string
	claimed               bool
	requestedAt           int64 // Unix milliseconds
}

func (r consentRow) expired(now time.Time) bool {
	age := now.UnixMilli() - r.requestedAt
	return age < 0 || age >= ApprovalWindow.Milliseconds()
}

// OpenConsentStore initializes a durable consent journal in an operator-owned
// database. No provider runs or messages are stored here. Integration into a live
// extension requires an explicit decisions.raise grant and a reviewed target resolver.
func OpenConsentStore(db *sql.DB) (*ConsentStore, error) {
	if db == nil {
		return nil, ErrInvalid
	}
	_, e := db.Exec(`CREATE TABLE IF NOT EXISTS ensemble_companion_consent(
  task_id TEXT PRIMARY KEY, scope_key TEXT UNIQUE NOT NULL, binding TEXT NOT NULL,
  decision_id TEXT NOT NULL DEFAULT '', claimed INTEGER NOT NULL DEFAULT 0,
  scope_hash TEXT NOT NULL DEFAULT '', request_body BLOB, requested_at INTEGER NOT NULL DEFAULT 0
 );`)
	if e != nil {
		return nil, e
	}
	var n int
	if e = db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('ensemble_companion_consent') WHERE name='requested_at'").Scan(&n); e != nil {
		return nil, e
	}
	if n == 0 { // a journal from before the column: its open requests count as expired
		if _, e = db.Exec("ALTER TABLE ensemble_companion_consent ADD COLUMN requested_at INTEGER NOT NULL DEFAULT 0"); e != nil {
			return nil, e
		}
	}
	return &ConsentStore{db: db}, nil
}

func consentDigest(v ...string) string {
	b, _ := json.Marshal(v)
	x := sha256.Sum256(b)
	return hex.EncodeToString(x[:])
}

// bind rejects any text or label that Persona would rewrite or truncate in its
// current outside-decision card: the owner must see the whole exact proposal.
func bind(ctx context.Context, authorizer TargetAuthorizer, scope string, in Request) (Target, string, string, error) {
	if authorizer == nil || !idRE.MatchString(scope) || in.Op != "submit" || !in.Valid() {
		return Target{}, "", "", ErrInvalid
	}
	if !canonicalLine(in.Text, 200) || len(safearchive.FindSecrets([]byte(in.Text))) > 0 {
		return Target{}, "", "", ErrInvalid
	}
	t, err := authorizer(ctx, scope, in.AccountID, in.SessionID)
	if err != nil || t.AccountID != in.AccountID || t.SessionID != in.SessionID || !idRE.MatchString(t.GrantEpoch) || !canonicalLine(t.Label, 55) {
		return Target{}, "", "", ErrDenied
	}
	k := consentDigest("ensemble-consent-v1", scope, in.IdempotencyKey)
	binding := consentDigest("ensemble-exact-target-v1", scope, t.GrantEpoch, t.AccountID, t.SessionID, t.SessionKey, t.Label, in.Text)
	return t, k, binding, nil
}

func canonicalLine(s string, limit int) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > limit || strings.Join(strings.Fields(s), " ") != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return false
		}
	}
	return true
}

func requestConsent(row consentRow, t Target, text string) ext.RaiseDecisionRequest {
	irreversible, noDefault := false, false
	return ext.RaiseDecisionRequest{
		Ref: row.id, Title: "Review an Ensemble text task",
		Background: "Target " + t.Label + " [" + t.AccountID + "/" + t.SessionID + "]. Exact text: " + text + " | Binding: " + row.binding,
		WhyOwner:   "irreversible", Recommend: declineExact, CostOfWaiting: "This text task will remain unqueued.",
		Options: []ext.OutsideDecisionOption{
			{Label: declineExact, LeadsTo: "No work will be queued."},
			{Label: approveExact, LeadsTo: "Consent may be recorded for this exact target and text. No other session is authorized."},
		},
		Reversible: &irreversible, AllowDefault: &noDefault,
	}
}

func validDecision(d ext.OutsideDecision, req ext.RaiseDecisionRequest) bool {
	if !idRE.MatchString(d.ID) || d.Source.Kind != ext.OutsideDecisionSourceExtension || d.Source.Name != consentSource ||
		d.Title != req.Title || d.Background != req.Background || d.WhyOwner != req.WhyOwner || d.Reversible || d.Default != "never" ||
		len(d.Options) != 2 {
		return false
	}
	return d.Options[0].Label == declineExact && d.Options[1].Label == approveExact &&
		d.Options[0].LeadsTo == req.Options[0].LeadsTo && d.Options[1].LeadsTo == req.Options[1].LeadsTo
}

func (s *ConsentStore) row(ctx context.Context, key string) (consentRow, error) {
	var r consentRow
	var claimed int
	err := s.db.QueryRowContext(ctx, "SELECT task_id,binding,decision_id,claimed,requested_at FROM ensemble_companion_consent WHERE scope_key=?", key).
		Scan(&r.id, &r.binding, &r.decision, &claimed, &r.requestedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	r.claimed = claimed != 0
	return r, err
}

// Request records one immutable text/target tuple and raises one owner decision.
// A lost response leaves the same durable task/ref pending. Only an explicit retry
// of the same tuple is safe; there is no worker translating a timeout into a new task.
// Repeating an unclaimed request after ApprovalWindow starts over: a new task id and a new owner decision.
func (s *ConsentStore) Request(ctx context.Context, authorizer TargetAuthorizer, decisions OwnerDecisions, scope string, in Request) (Consent, error) {
	t, key, binding, err := bind(ctx, authorizer, scope, in)
	if err != nil {
		return Consent{}, err
	}
	if decisions == nil {
		return Consent{}, ErrUnavailable
	}
	id := "pct_" + key[:32]
	res, err := s.db.ExecContext(ctx, `INSERT INTO ensemble_companion_consent(task_id,scope_key,binding,requested_at) VALUES(?,?,?,?) ON CONFLICT(scope_key) DO NOTHING`, id, key, binding, time.Now().UnixMilli())
	if err != nil {
		return Consent{}, err
	}
	n, _ := res.RowsAffected()
	r, err := s.row(ctx, key)
	if err != nil {
		return Consent{}, err
	}
	if r.binding != binding {
		return Consent{}, ErrConflict
	}
	if now := time.Now(); !r.claimed && r.expired(now) {
		next := "pct_" + consentDigest("ensemble-consent-renew-v1", key, r.id)[:32]
		res, err = s.db.ExecContext(ctx, "UPDATE ensemble_companion_consent SET task_id=?,decision_id='',requested_at=? WHERE task_id=? AND binding=? AND claimed=0", next, now.UnixMilli(), r.id, binding)
		if err != nil {
			return Consent{}, err
		}
		n, _ = res.RowsAffected()
		if r, err = s.row(ctx, key); err != nil {
			return Consent{}, err
		}
		if r.binding != binding {
			return Consent{}, ErrConflict
		}
	}
	out := Consent{TaskID: r.id, DecisionID: r.decision, Claimed: r.claimed, Duplicate: n == 0}
	if r.decision != "" {
		return out, nil
	}
	req := requestConsent(r, t, in.Text)
	if !canonicalLine(req.Background, 500) {
		return out, ErrInvalid
	}
	d, err := decisions.RaiseDecision(ctx, req)
	if err != nil || !validDecision(d.Decision, req) {
		return out, ErrUnavailable
	}
	_, err = s.db.ExecContext(ctx, "UPDATE ensemble_companion_consent SET decision_id=? WHERE scope_key=? AND task_id=? AND decision_id=''", d.Decision.ID, key, r.id)
	if err != nil {
		return out, err
	}
	r, err = s.row(ctx, key)
	if err != nil || r.id != out.TaskID || r.decision != d.Decision.ID {
		return out, ErrConflict
	}
	out.DecisionID = r.decision
	return out, nil
}

// Claim records one checked owner grant, not queued/delivered/provider activity.
// It cannot send anything. Actual dispatch must reapply the owner-grant epoch and
// account/session controls in the existing outbox immediately before handoff.
func (s *ConsentStore) Claim(ctx context.Context, authorizer TargetAuthorizer, decisions OwnerDecisions, scope, taskID string, in Request) (Consent, error) {
	t, key, binding, err := bind(ctx, authorizer, scope, in)
	if err != nil {
		return Consent{}, err
	}
	if decisions == nil {
		return Consent{}, ErrUnavailable
	}
	r, err := s.row(ctx, key)
	if err != nil || r.id != taskID || r.binding != binding {
		return Consent{}, ErrNotFound
	}
	if r.claimed {
		return Consent{}, ErrConflict
	}
	if r.expired(time.Now()) {
		return Consent{}, ErrDenied
	}
	if r.decision == "" {
		return Consent{}, ErrUnavailable
	}
	d, err := decisions.GetDecision(ctx, r.decision)
	if err != nil || d.ID != r.decision || !validDecision(d, requestConsent(r, t, in.Text)) {
		return Consent{}, ErrUnavailable
	}
	if d.State != ext.OutsideDecisionAnswered || d.Answer == nil || d.Answer.AnsweredBy != ext.OutsideAnswerOwner ||
		d.Answer.Option != approveExact || d.Answer.Response != "" || d.Answer.Text != "" {
		return Consent{}, ErrDenied
	}
	_, recheckedKey, rechecked, err := bind(ctx, authorizer, scope, in)
	if err != nil || recheckedKey != key || rechecked != r.binding {
		return Consent{}, ErrDenied
	}
	if r.expired(time.Now()) { // the checks above may have taken a while
		return Consent{}, ErrDenied
	}
	res, err := s.db.ExecContext(ctx, "UPDATE ensemble_companion_consent SET claimed=1 WHERE task_id=? AND binding=? AND decision_id=? AND claimed=0", r.id, r.binding, r.decision)
	if err != nil {
		return Consent{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Consent{}, ErrConflict
	}
	return Consent{TaskID: r.id, DecisionID: r.decision, Claimed: true}, nil
}
