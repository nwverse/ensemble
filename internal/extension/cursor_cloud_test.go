package extension

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
)

type cursorFixtureHTTP func(*http.Request) (*http.Response, error)

func (f cursorFixtureHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCursorCloudAccountAndAttendedOnlyLaunch(t *testing.T) {
	const run = "run-00000000-0000-0000-0000-000000000002"
	const key = "fixture-cursor-key"
	var posts atomic.Int32
	a := cursorcloud.New(&http.Client{Transport: cursorFixtureHTTP(func(r *http.Request) (*http.Response, error) {
		user, pass, ok := r.BasicAuth()
		if r.URL.Host != "api.cursor.com" || !ok || user != key || pass != "" {
			t.Errorf("request not isolated to fixture")
		}
		body := `{}`
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/me":
			body = `{"userId":73,"userEmail":"owner@example.test"}`
		case r.Method == "GET" && r.URL.Path == "/v1/models":
			body = `{"items":[]}`
		case r.Method == "GET" && r.URL.Path == "/v1/agents":
			body = `{"items":[]}`
		case r.Method == "POST" && r.URL.Path == "/v1/agents":
			posts.Add(1)
			var b struct {
				AgentID string `json:"agentId"`
				Env     map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Env["name"] != "mac-test" {
				t.Errorf("not the configured environment: %+v", b)
			}
			body = fmt.Sprintf(`{"agent":{"id":%q,"status":"ACTIVE","name":"Smoke"},"run":{"id":%q,"agentId":%q}}`, b.AgentID, run, b.AgentID)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/runs"):
			body = `{"items":[]}`
		default:
			t.Errorf("unexpected fixture route %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}, "")
	club := core.New(core.Options{Registry: provider.NewRegistry(a), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"cursor_cloud_environment":"mac-test"}`))
	act(t, h, pageState{Page: pagePair, Provider: cursorcloud.Name}, actPair, map[string]string{fieldCredential: key})
	space, err := club.Space(t.Context(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	status, err := space.Status(t.Context())
	if err != nil || len(status.Accounts) != 1 || status.Accounts[0].Provider != cursorcloud.Name {
		t.Fatalf("account did not pair from Ensemble UI: %+v %v", status, err)
	}
	id := status.Accounts[0].AccountID
	setControl(t, club, id, core.ControlAuto)
	raw, _ := json.Marshal(map[string]string{"account_id": id, "text": "Report only guest OS", "title": "Smoke"})
	describe := wire.ConnectorCallParams{Contribution: Connector, Name: toolStart, Args: raw, Track: "main", ApprovalProtocol: autoConfirmProtocolV1}
	var result wire.ConnectorDescribeResult
	if err := h.Call("connector.actions.describe", describe, &result); err == nil || posts.Load() != 0 {
		t.Fatalf("unattended allowed: %v", err)
	}
	describe.OriginDeviceID = attendedOrigin
	if err := h.Call("connector.actions.describe", describe, &result); err != nil || result.AutoConfirm != nil || !strings.Contains(result.Action.Name, "mac-test") || !strings.Contains(result.Action.Name, "计费") {
		t.Fatalf("expected target billing confirmation: %+v %v", result, err)
	}
	var reply wire.ConnectorCallResult
	call := wire.ConnectorDoParams{Contribution: Connector, Name: toolStart, Args: raw, Track: "main", RequestID: "cursor-launch-test", OriginDeviceID: attendedOrigin}
	if err := h.Call("connector.actions.do", call, &reply); err != nil || posts.Load() != 1 || !strings.Contains(reply.Text, "已新开会话") {
		t.Fatalf("fixture launch: %+v %v, posts=%d", reply, err, posts.Load())
	}
	sessions, err := space.Sessions(t.Context())
	if err != nil || len(sessions.Sessions) != 1 || sessions.Sessions[0].Kind != protocol.KindTask {
		t.Fatalf("missing task: %+v %v", sessions, err)
	}
}
