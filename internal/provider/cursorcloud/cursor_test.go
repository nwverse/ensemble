package cursorcloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

const (
	testAgent = "bc-00000000-0000-0000-0000-000000000001"
	testRun   = "run-00000000-0000-0000-0000-000000000002"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}
func stub(t *testing.T, name string, f transportFunc) *Adapter {
	t.Helper()
	return New(&http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		user, pass, ok := r.BasicAuth()
		if r.URL.Host != "api.cursor.com" || r.URL.Scheme != "https" || !ok || user != "fake-cursor-test-key" || pass != "" {
			t.Fatalf("bad destination or auth: %s", r.URL.Host)
		}
		return f(r)
	})}, name)
}
func TestOfficialReadContract(t *testing.T) {
	ctx := context.Background()
	const key = "fake-cursor-test-key"
	a := stub(t, "", func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatalf("read caused %s", r.Method)
		}
		var body string
		switch r.URL.Path {
		case "/v1/me":
			body = `{"userId":42,"userEmail":"reader@example.test"}`
		case "/v1/agents":
			if r.URL.Query().Get("includeArchived") != "false" {
				t.Fatal(r.URL)
			}
			body = fmt.Sprintf(`{"items":[{"id":%q,"name":"mac smoke","status":"ACTIVE","updatedAt":"2026-12-18T11:50:00Z"}]}`, testAgent)
		case "/v1/agents/" + testAgent:
			body = fmt.Sprintf(`{"id":%q,"latestRunId":%q,"status":"ACTIVE"}`, testAgent, testRun)
		case "/v1/agents/" + testAgent + "/runs":
			body = fmt.Sprintf(`{"items":[{"id":%q,"agentId":%q,"status":"FINISHED"}]}`, testRun, testAgent)
		case "/v1/agents/" + testAgent + "/runs/" + testRun:
			body = fmt.Sprintf(`{"id":%q,"agentId":%q,"status":"FINISHED","result":"Darwin arm64","updatedAt":"2026-12-18T11:51:00Z"}`, testRun, testAgent)
		case "/v1/models":
			body = `{"items":[{"id":"composer-2","displayName":"Composer 2"}]}`
		default:
			t.Fatalf("unexpected route %s", r.URL)
		}
		return response(r, 200, body), nil
	})
	acct, err := a.Verify(ctx, key)
	if err != nil || acct.ExternalAccountID != "42" {
		t.Fatalf("account: %+v %v", acct, err)
	}
	sessions, err := a.ListSessions(ctx, key)
	if err != nil || len(sessions) != 1 || sessions[0].ExternalID != testAgent || !sessions[0].CanSend || sessions[0].LastActivityMs == 0 {
		t.Fatalf("sessions: %+v %v", sessions, err)
	}
	s := sessions[0].SessionRef()
	if v, err := a.LiveState(ctx, key, s); err != nil || v.Running {
		t.Fatalf("completed run wrongly active: %+v %v", v, err)
	}
	m, err := a.ListMessages(ctx, key, s, provider.ListOptions{})
	if err != nil || len(m.Messages) != 1 || m.Messages[0].Role != protocol.RoleAssistant || m.Messages[0].Blocks[0].Text != "Darwin arm64" {
		t.Fatalf("run result: %+v %v", m, err)
	}
	if data, err := a.ListModels(ctx, key); err != nil || len(data.Models) != 1 || data.Models[0].ID != "composer-2" {
		t.Fatalf("models: %+v %v", data, err)
	}
}
func TestNamedEnvironmentAndUncertainLaunch(t *testing.T) {
	for _, tc := range []struct {
		label      string
		postStatus int
		reconcile  bool
		wantSent   bool
	}{
		{"accepted", 201, false, true}, {"server error reconciles", 503, true, true}, {"unknown not reposted", 503, false, false}, {"conflict reconciles", 409, true, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			posts, reads := 0, 0
			assigned := ""
			a := stub(t, " mac-smoke ", func(r *http.Request) (*http.Response, error) {
				if r.Method == "POST" {
					posts++
					var b struct {
						AgentID                           string `json:"agentId"`
						Env                               map[string]string
						Prompt                            map[string]string
						Model                             map[string]string
						AutoCreatePR, WorkOnCurrentBranch bool
						Repos                             json.RawMessage
					}
					if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
						t.Fatal(err)
					}
					assigned = b.AgentID
					if r.URL.Path != "/v1/agents" || !agentID(assigned) || b.Env["type"] != "cloud" || b.Env["name"] != "mac-smoke" || b.AutoCreatePR || b.WorkOnCurrentBranch || len(b.Repos) != 0 || b.Prompt["text"] != "Report guest OS only." || b.Model["id"] != "composer-2" {
						t.Fatalf("bad launch contract: %+v", b)
					}
					return response(r, tc.postStatus, fmt.Sprintf(`{"agent":{"id":%q,"status":"ACTIVE"},"run":{"id":%q,"agentId":%q}}`, assigned, testRun, assigned)), nil
				}
				if strings.HasPrefix(r.URL.Path, "/v1/environments") {
					return envFixture(t, r), nil
				}
				reads++
				if r.Method != "GET" || r.URL.Path != "/v1/agents/"+assigned {
					t.Fatalf("unexpected reconciliation %s %s", r.Method, r.URL)
				}
				if !tc.reconcile {
					return response(r, 404, `{}`), nil
				}
				return response(r, 200, fmt.Sprintf(`{"id":%q,"latestRunId":%q,"status":"ACTIVE"}`, assigned, testRun)), nil
			})
			sess, result, err := a.CreateSessionWithOptions(context.Background(), "fake-cursor-test-key", "Report guest OS only.", provider.StartOptions{Title: "Smoke", Model: "composer-2"})
			if tc.wantSent {
				if err != nil || result.Status != provider.Sent || sess.ExternalID != assigned {
					t.Fatalf("result: %+v %+v %v", sess, result, err)
				}
			} else if provider.CodeOf(err) != provider.CodeStartUnconfirmed {
				t.Fatalf("expected unknown, got %v", err)
			}
			if posts != 1 || (tc.postStatus != 201 && reads != 1) {
				t.Fatalf("post=%d read=%d", posts, reads)
			}
		})
	}
}
func TestFailClosedAndGuardedTransport(t *testing.T) {
	a := stub(t, "", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/me" {
			t.Fatalf("unexpected request: %s", r.URL)
		}
		res := response(r, http.StatusTemporaryRedirect, `{}`)
		res.Header.Set("Location", "https://attacker.invalid/")
		return res, nil
	})
	if a.SupportsStart() {
		t.Fatal("start enabled with no selected environment")
	}
	if _, _, err := a.CreateSession(context.Background(), "fake-cursor-test-key", "x", "x"); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Fatal(err)
	}
	if _, err := a.Verify(context.Background(), "fake-cursor-test-key"); err == nil {
		t.Fatal("redirect accepted")
	}
	if _, err := a.Send(context.Background(), "fake-cursor-test-key", provider.SessionRef{ExternalID: "../environments"}, provider.Outgoing{Text: "x"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatal(err)
	}
}
func TestFollowupIsNeverRetried(t *testing.T) {
	count := 0
	a := stub(t, "", func(r *http.Request) (*http.Response, error) {
		count++
		if r.Method != "POST" || r.URL.Path != "/v1/agents/"+testAgent+"/runs" {
			t.Fatal(r.Method, r.URL)
		}
		return nil, errors.New("synthetic transport failure")
	})
	_, err := a.Send(context.Background(), "fake-cursor-test-key", provider.SessionRef{ExternalID: testAgent}, provider.Outgoing{Text: "follow up"}, provider.SendContext{})
	if err == nil || provider.IsRefusal(err) || count != 1 {
		t.Fatalf("expected one unconfirmed follow-up, got calls=%d error=%v", count, err)
	}
}

func TestInterruptOnlyCurrentActiveRun(t *testing.T) {
	for _, status := range []string{"RUNNING", "CREATING", "WAITING_FOR_BACKGROUND_WORK", "FINISHED", "ERROR", "EXPIRED", "CANCELLED"} {
		t.Run(status, func(t *testing.T) {
			const base = "/v1/agents/" + testAgent
			const current = base + "/runs/" + testRun
			var cancels int
			a := stub(t, "", func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + base:
					return response(r, 200, fmt.Sprintf(`{"id":%q,"latestRunId":%q}`, testAgent, testRun)), nil
				case "GET " + current:
					return response(r, 200, fmt.Sprintf(`{"id":%q,"agentId":%q,"status":%q}`, testRun, testAgent, status)), nil
				case "POST " + current + "/cancel":
					cancels++
					return response(r, 200, `{}`), nil
				default:
					t.Fatal(r.Method, r.URL)
					return nil, nil
				}
			})
			want := 0
			if status == "RUNNING" || status == "CREATING" || status == "WAITING_FOR_BACKGROUND_WORK" {
				want = 1
			}
			if err := a.Interrupt(t.Context(), "fake-cursor-test-key", provider.SessionRef{ExternalID: testAgent}); err != nil || cancels != want {
				t.Fatalf("cancels=%d error=%v", cancels, err)
			}
		})
	}
}
