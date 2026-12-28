package core

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// proofCursor is a synthetic Cursor. No request leaves the process.
type proofCursor struct {
	agent, prompt, tag string
	latest             string
	at                 string
	lose               bool
	runs               []string // newest first, nil when the list is unreadable
	next               string
	body               map[string]any
}

const (
	proofEnv   = "8f14e45f-ceea-4e6b-9c3a-1d2e3f4a5b6c"
	proofBuild = "bld-20260930-3c59dc04-8a1d-4b6e-9f2a-7e5d1c0b9a8f"
	proofRun   = "run-00000000-0000-0000-0000-000000000002"
	proofNext  = "run-00000000-0000-0000-0000-000000000003"
)

func (c *proofCursor) RoundTrip(r *http.Request) (*http.Response, error) {
	type obj = map[string]any
	env := "/v1/environments/" + proofEnv
	var body any = obj{"items": []obj{}}
	switch p := r.URL.Path; {
	case p == "/v1/environments":
		body = obj{"items": []obj{{"id": proofEnv, "name": "box"}}}
	case p == env:
		body = obj{"id": proofEnv, "name": "box", "environmentJson": `{"platform":"ubuntu"}`}
	case p == env+"/builds":
		body = obj{"items": []obj{{"id": proofBuild, "environmentId": proofEnv, "status": "SUCCEEDED", "draft": false}}}
	case p == env+"/builds/active":
		body = obj{"type": "build", "buildId": proofBuild}
	case p == "/v1/agents" && r.Method == http.MethodPost:
		c.body = obj{}
		if err := json.NewDecoder(r.Body).Decode(&c.body); err != nil {
			return nil, err
		}
		c.agent, _ = c.body["agentId"].(string)
		c.prompt, _ = c.body["prompt"].(map[string]any)["text"].(string)
		if m := regexp.MustCompile(`e2e-([a-z0-9]{12})-`).FindStringSubmatch(c.prompt); m != nil {
			c.tag = m[1]
		}
		c.latest = proofRun
		if c.lose {
			return nil, io.ErrUnexpectedEOF
		}
		body = obj{"agent": obj{"id": c.agent, "status": "ACTIVE"}, "run": obj{"id": proofRun, "agentId": c.agent}}
	case c.agent != "" && p == "/v1/agents/"+c.agent:
		if c.lose {
			return nil, io.ErrUnexpectedEOF
		}
		body = obj{"id": c.agent, "status": "IDLE", "latestRunId": c.latest}
	case c.agent != "" && p == "/v1/agents/"+c.agent+"/runs":
		if c.runs == nil {
			return nil, io.ErrUnexpectedEOF
		}
		items := []obj{}
		for _, id := range c.runs {
			items = append(items, obj{"id": id, "agentId": c.agent, "status": "FINISHED"})
		}
		body = obj{"items": items, "nextCursor": c.next}
	case c.agent != "" && strings.HasPrefix(p, "/v1/agents/"+c.agent+"/runs/"):
		body = obj{"id": c.latest, "agentId": c.agent, "status": "FINISHED", "createdAt": "2026-04-13T18:30:00Z", "updatedAt": "2026-04-13T18:45:00Z", "result": "ok\nENSEMBLE_E2E " + c.tag + " PASS"}
	case c.agent != "" && p == "/v1/agents/"+c.agent+"/artifacts":
		body = obj{"items": []obj{{"path": "artifacts/e2e-" + c.tag + "-after.png", "sizeBytes": 9, "updatedAt": c.at}}}
	}
	b, _ := json.Marshal(body)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
}

func proofSpace(t *testing.T, c http.RoundTripper, path string) *Space {
	t.Helper()
	v := vault.NewMemory()
	club := New(Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: c}, "")), NoRecovery: true, FollowUps: []time.Duration{}, WatchLimit: -1,
		OpenSpace: func(string) (store.Store, vault.Vault, error) { db, err := store.OpenSQLite(path); return db, v, err }})
	t.Cleanup(func() { club.Close() })
	s, err := club.Space(context.Background(), DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put(t.Context(), "local", "fixture-key"); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCursorLaunchWithVerification(t *testing.T) {
	c := &proofCursor{at: "2026-04-13T18:40:00Z"}
	path := filepath.Join(t.TempDir(), "club.db")
	s := proofSpace(t, c, path)
	if err := s.store.InsertAccount(t.Context(), store.Account{AccountID: "local", Provider: cursorcloud.Name, Status: protocol.AccountActive}); err != nil {
		t.Fatal(err)
	}
	target, err := s.CheckCursor(t.Context(), "local", "box", "ubuntu")
	if err != nil {
		t.Fatal(err)
	}
	launch := func(previous string, verify bool) (protocol.Session, error) {
		return s.StartCursor(t.Context(), protocol.StartSessionParams{AccountID: "local", Text: "改一个标题", Verify: verify}, target, previous, func() bool { return true })
	}
	verdict := func(s *Space, key string) string {
		t.Helper()
		r, err := s.InspectCloud(t.Context(), "local", key)
		if err != nil {
			t.Fatal(err)
		}
		return r.Proof
	}
	first, err := launch("", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"改一个标题", "录屏", "截图", "操作步骤", "实际结果", "同一个草稿 PR", "不要合并", "e2e-" + c.tag + "-after.png"} {
		if !strings.Contains(c.prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if c.tag == "" || c.body["autoCreatePR"] != false {
		t.Fatalf("tag %q, body %v", c.tag, c.body)
	}
	if got := verdict(s, first.SessionKey); got != provider.ProofReported {
		t.Fatal(got)
	}
	// The expectation survives a restart, and old evidence does not pass.
	again := proofSpace(t, c, path)
	c.at = "2026-04-13T18:00:00Z"
	if got := verdict(again, first.SessionKey); got != provider.ProofStale {
		t.Fatal(got)
	}
	c.at, c.latest = "2026-04-13T18:40:00Z", proofNext
	if got := verdict(again, first.SessionKey); got != provider.ProofOtherRun {
		t.Fatal(got)
	}
	firstTag := c.tag
	_, revision, err := s.CursorReceipt(t.Context(), "local", false, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	plain, err := launch(revision, false)
	if err != nil || c.prompt != "改一个标题" {
		t.Fatalf("plain launch changed: %q %v", c.prompt, err)
	}
	if got := verdict(s, plain.SessionKey); got != "" {
		t.Fatal(got)
	}
	_, revision, _ = s.CursorReceipt(t.Context(), "local", false, func() bool { return true })
	if _, err = launch(revision, true); err != nil || c.tag == firstTag {
		t.Fatalf("tag reused: %v", err)
	}
}

// A launch whose answer was lost is settled only by a complete list holding a
// single run, which creation always starts. Anything else stays unattributed.
func TestCursorLostLaunchSettlesOnlyOnProvenFirstRun(t *testing.T) {
	yes := func() bool { return true }
	lost := func(t *testing.T) (*proofCursor, *Space, func() string) {
		t.Helper()
		c := &proofCursor{at: "2026-04-13T18:40:00Z", lose: true}
		s := proofSpace(t, c, filepath.Join(t.TempDir(), "club.db"))
		acct := store.Account{AccountID: "local", Provider: cursorcloud.Name, Status: protocol.AccountActive}
		if err := s.store.InsertAccount(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
		target, err := s.CheckCursor(t.Context(), "local", "box", "ubuntu")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.StartCursor(t.Context(), protocol.StartSessionParams{AccountID: "local", Text: "x", Verify: true}, target, "", yes); err == nil {
			t.Fatal("lost launch reported as started")
		}
		c.lose = false
		rows := sessionRows(acct, []provider.RemoteSession{{ExternalID: c.agent, Kind: protocol.KindTask}})
		if _, err := s.store.UpsertSessions(t.Context(), rows, 1); err != nil {
			t.Fatal(err)
		}
		return c, s, func() string {
			t.Helper()
			r, err := s.InspectCloud(t.Context(), "local", rows[0].SessionKey)
			if err != nil {
				t.Fatal(err)
			}
			return r.Proof
		}
	}
	recheck := func(t *testing.T, s *Space) {
		t.Helper()
		if r, _, err := s.CursorReceipt(t.Context(), "local", true, yes); err != nil || !r.Verified {
			t.Fatalf("receipt %+v %v", r, err)
		}
	}
	saved := func(t *testing.T, c *proofCursor, s *Space) string {
		t.Helper()
		p, err := s.cursorProof(t.Context(), "local", c.agent)
		if err != nil || p == nil {
			t.Fatal(p, err)
		}
		return p.Run
	}
	t.Run("receipt records the only run", func(t *testing.T) {
		c, s, verdict := lost(t)
		c.runs = []string{proofRun}
		recheck(t, s)
		if got := saved(t, c, s); got != proofRun {
			t.Fatalf("run %q", got)
		}
		if got := verdict(); got != provider.ProofReported {
			t.Fatal(got)
		}
	})
	t.Run("a later read can still settle it", func(t *testing.T) {
		c, s, verdict := lost(t)
		recheck(t, s) // the list is unreadable
		if got := verdict(); got != provider.ProofUntracked {
			t.Fatal(got)
		}
		c.runs = []string{proofRun}
		if got := verdict(); got != provider.ProofReported || saved(t, c, s) != proofRun {
			t.Fatal(got)
		}
	})
	t.Run("a follow-up is never taken for the launch", func(t *testing.T) {
		c, s, verdict := lost(t)
		c.runs, c.latest = []string{proofNext, proofRun}, proofNext
		recheck(t, s)
		if got := verdict(); got != provider.ProofOtherRun || saved(t, c, s) != "" {
			t.Fatal(got)
		}
	})
	for name, set := range map[string]func(*proofCursor){
		"incomplete list": func(c *proofCursor) { c.runs, c.next = []string{proofRun}, "more" },
		"empty list":      func(c *proofCursor) { c.runs = []string{} },
		"malformed run":   func(c *proofCursor) { c.runs = []string{"../bad"} },
	} {
		t.Run(name, func(t *testing.T) {
			c, s, verdict := lost(t)
			set(c)
			recheck(t, s)
			if got := verdict(); got != provider.ProofUntracked || saved(t, c, s) != "" {
				t.Fatal(got)
			}
		})
	}
}

func TestVerifyIsCursorOnly(t *testing.T) {
	c := new(proofCursor)
	s := proofSpace(t, c, filepath.Join(t.TempDir(), "club.db"))
	if err := s.store.InsertAccount(t.Context(), store.Account{AccountID: "local", Provider: "other", Status: protocol.AccountActive}); err != nil {
		t.Fatal(err)
	}
	_, err := s.StartSession(t.Context(), protocol.StartSessionParams{AccountID: "local", Text: "x", Verify: true})
	var pe *protocol.Error
	if !errors.As(err, &pe) || c.agent != "" {
		t.Fatal(err)
	}
}
