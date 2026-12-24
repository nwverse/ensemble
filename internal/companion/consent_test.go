package companion

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	_ "modernc.org/sqlite"
)

type decisionsFixture struct {
	last      ext.RaiseDecisionRequest
	decision  ext.OutsideDecision
	raises    int
	afterGet  func()
	loseFirst bool
}

func (f *decisionsFixture) RaiseDecision(_ context.Context, r ext.RaiseDecisionRequest) (ext.RaiseDecisionResult, error) {
	f.raises++
	if f.decision.ID == "" {
		f.last = r
		f.decision = ext.OutsideDecision{ID: "odc_fixture", Source: ext.OutsideDecisionSource{Kind: ext.OutsideDecisionSourceExtension, Name: consentSource},
			State: ext.OutsideDecisionPending, Title: r.Title, Background: r.Background, WhyOwner: r.WhyOwner, Options: r.Options, Default: "never"}
	}
	if f.loseFirst && f.raises == 1 {
		return ext.RaiseDecisionResult{}, errors.New("simulated lost HTTP response")
	}
	return ext.RaiseDecisionResult{Decision: f.decision, Inserted: f.raises == 1}, nil
}
func (f *decisionsFixture) GetDecision(_ context.Context, id string) (ext.OutsideDecision, error) {
	if f.afterGet != nil {
		f.afterGet()
	}
	if id != f.decision.ID {
		return ext.OutsideDecision{}, ErrNotFound
	}
	return f.decision, nil
}

func TestExactConsentOwnerOnlyScopeAndRestart(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "consent.fixture.sqlite")
	setup := func() (*ConsentStore, *sql.DB) {
		t.Helper()
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		s, err := OpenConsentStore(db)
		if err != nil {
			t.Fatal(err)
		}
		return s, db
	}
	st, db := setup()
	f := &decisionsFixture{loseFirst: true}
	epoch := "grant1"
	authorizer := func(_ context.Context, scope, account, session string) (Target, error) {
		if scope != "workspaceA" {
			return Target{}, ErrDenied
		}
		if epoch == "" {
			return Target{}, ErrDenied
		}
		return Target{AccountID: account, SessionID: session, Label: "Test Gemini", GrantEpoch: epoch}, nil
	}
	in := Request{Op: "submit", AccountID: "accountA", SessionID: "sessionA", IdempotencyKey: "draft-123", Text: "fixture text only"}
	first, err := st.Request(ctx, authorizer, f, "workspaceA", in)
	if !errors.Is(err, ErrUnavailable) || first.TaskID == "" || first.DecisionID != "" {
		t.Fatalf("simulated lost decision: %+v %v", first, err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	st, db = setup()
	defer db.Close()
	after, err := st.Request(ctx, authorizer, f, "workspaceA", in)
	if err != nil || !after.Duplicate || after.TaskID != first.TaskID || after.DecisionID != "odc_fixture" || f.raises != 2 {
		t.Fatalf("restart replay: %+v %v", after, err)
	}
	if *f.last.AllowDefault || *f.last.Reversible || f.last.Ref != first.TaskID {
		t.Fatalf("unsafe native approval: %+v", f.last)
	}
	if _, err = st.Request(ctx, authorizer, f, "workspaceA", in); err != nil || f.raises != 2 {
		t.Fatal("existing decision was raised again")
	}
	b := in
	b.SessionID = "otherSession"
	if _, err = st.Request(ctx, authorizer, f, "workspaceA", b); !errors.Is(err, ErrConflict) {
		t.Fatal("new session reused approval key", err)
	}
	b = in
	b.AccountID = "otherAccount"
	if _, err = st.Request(ctx, authorizer, f, "workspaceA", b); !errors.Is(err, ErrConflict) {
		t.Fatal("new account reused approval key", err)
	}
	if _, err = st.Claim(ctx, authorizer, f, "otherWorkspace", first.TaskID, in); !errors.Is(err, ErrDenied) {
		t.Fatal("other workspace saw task", err)
	}
	if _, err = st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, b); !errors.Is(err, ErrNotFound) {
		t.Fatal("other account claimed consent", err)
	}
	if _, err = st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, in); !errors.Is(err, ErrDenied) {
		t.Fatal("pending approval was treated as owner consent", err)
	}
	f.decision.State = ext.OutsideDecisionAnswered
	f.decision.Answer = &ext.OutsideDecisionAnswer{AnsweredBy: ext.OutsideAnswerDefault, Option: approveExact}
	if _, err = st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, in); !errors.Is(err, ErrDenied) {
		t.Fatal("synthetic default bypassed owner", err)
	}
	f.decision.Answer = &ext.OutsideDecisionAnswer{AnsweredBy: ext.OutsideAnswerOwner, Text: approveExact}
	if _, err = st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, in); !errors.Is(err, ErrDenied) {
		t.Fatal("free text became exact button approval", err)
	}
	f.decision.Answer = &ext.OutsideDecisionAnswer{AnsweredBy: ext.OutsideAnswerOwner, Option: approveExact}
	f.decision.Background += " tampered"
	if _, err = st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, in); !errors.Is(err, ErrUnavailable) {
		t.Fatal("changed card was accepted", err)
	}
	f.decision.Background = f.last.Background
	f.afterGet = func() { epoch = "grant2" }
	if _, err = st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, in); !errors.Is(err, ErrDenied) {
		t.Fatal("late revocation was ignored", err)
	}
	epoch = "grant1"
	f.afterGet = nil
	got, err := st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, in)
	if err != nil || !got.Claimed || got.TaskID != first.TaskID {
		t.Fatalf("exact fixture consent: %+v %v", got, err)
	}
	if _, err = st.Claim(ctx, authorizer, f, "workspaceA", first.TaskID, in); !errors.Is(err, ErrConflict) {
		t.Fatal("consent was claimed twice", err)
	}
}

func TestConsentNeverApprovesTruncatedOrNormalizedText(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	st, err := OpenConsentStore(db)
	if err != nil {
		t.Fatal(err)
	}
	fi := &decisionsFixture{}
	authorize := func(_ context.Context, _, a, s string) (Target, error) {
		return Target{AccountID: a, SessionID: s, Label: "Fixture", GrantEpoch: "epoch"}, nil
	}
	for _, text := range []string{"line one\nline two", " padded ", "with  whitespace", "invisible\u200e input", string(make([]byte, 201))} {
		req := Request{Op: "submit", AccountID: "account", SessionID: "session", IdempotencyKey: "draft", Text: text}
		if _, err = st.Request(ctx, authorize, fi, "scope", req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("normalized text %q accepted: %v", text, err)
		}
	}
	if fi.raises != 0 {
		t.Fatal("partial proposal rendered")
	}
}

func TestConsentJournalWithoutRequestTime(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE ensemble_companion_consent(
  task_id TEXT PRIMARY KEY, scope_key TEXT UNIQUE NOT NULL, binding TEXT NOT NULL,
  decision_id TEXT NOT NULL DEFAULT '', claimed INTEGER NOT NULL DEFAULT 0,
  scope_hash TEXT NOT NULL DEFAULT '', request_body BLOB)`); err != nil {
		t.Fatal(err)
	}
	authorize := func(_ context.Context, _, a, s string) (Target, error) {
		return Target{AccountID: a, SessionID: s, Label: "Fixture", GrantEpoch: "epoch"}, nil
	}
	in := Request{Op: "submit", AccountID: "account", SessionID: "session", IdempotencyKey: "draft", Text: "fixture"}
	_, key, binding, err := bind(ctx, authorize, "scope", in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO ensemble_companion_consent(task_id,scope_key,binding,decision_id) VALUES('pct_old',?,?,'odc_old')", key, binding); err != nil {
		t.Fatal(err)
	}
	for range 2 { // opening again finds the column
		if _, err = OpenConsentStore(db); err != nil {
			t.Fatal(err)
		}
	}
	st := &ConsentStore{db: db}
	f := &decisionsFixture{}
	if _, err = st.Claim(ctx, authorize, f, "scope", "pct_old", in); !errors.Is(err, ErrDenied) {
		t.Fatal("request of unknown age claimed", err)
	}
	c, err := st.Request(ctx, authorize, f, "scope", in)
	if err != nil || c.TaskID == "pct_old" || c.DecisionID != "odc_fixture" || f.raises != 1 {
		t.Fatalf("request of unknown age repeated: %+v %v", c, err)
	}
}
