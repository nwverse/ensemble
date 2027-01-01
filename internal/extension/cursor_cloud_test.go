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
	"github.com/nwverse/ensemble/internal/store"
)

type cursorFixtureHTTP func(*http.Request) (*http.Response, error)

func (f cursorFixtureHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCursorCloudAccountAndAttendedOnlyLaunch(t *testing.T) {
	for _, platform := range []string{"macos", "ubuntu", "windows"} {
		t.Run(platform, func(t *testing.T) { testCursorCloudEntry(t, platform) })
	}
}
func testCursorCloudEntry(t *testing.T, platform string) {
	name := platform + "-test"
	label := cursorcloud.PlatformLabel(platform)
	const run = "run-00000000-0000-0000-0000-000000000002"
	const key = "fixture-cursor-key"
	const env = "8f14e45f-ceea-4e6b-9c3a-1d2e3f4a5b6c"
	const build = "bld-20260930-3c59dc04-8a1d-4b6e-9f2a-7e5d1c0b9a8f"
	const path = "/v1/environments/" + env
	var posts, checks, artifacts atomic.Int32
	var ready atomic.Bool
	var agent atomic.Value
	agent.Store("")
	var prompt atomic.Value
	a := cursorcloud.New(&http.Client{Transport: cursorFixtureHTTP(func(r *http.Request) (*http.Response, error) {
		user, pass, ok := r.BasicAuth()
		if r.URL.Host != "api.cursor.com" || !ok || user != key || pass != "" {
			t.Errorf("request not isolated to fixture")
		}
		body := `{}`
		agentID := agent.Load().(string)
		ap := "/v1/agents/" + agentID
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/environments":
			checks.Add(1)
			body = fmt.Sprintf(`{"items":[{"name":%q,"id":%q}]}`, name, env)
		case r.Method == "GET" && r.URL.Path == path:
			cfg := fmt.Sprintf(`{"platform":%q,"install":"private-setup"}`, platform)
			if !ready.Load() {
				cfg = `{"platform":"unknown"}`
			}
			body = fmt.Sprintf(`{"name":%q,"id":%q,"environmentJson":%q}`, name, env, cfg)
		case r.Method == "GET" && r.URL.Path == path+"/builds":
			body = fmt.Sprintf(`{"items":[{"id":%q,"environmentId":%q,"status":"SUCCEEDED","draft":false}]}`, build, env)
		case r.Method == "GET" && r.URL.Path == path+"/builds/active":
			body = fmt.Sprintf(`{"type":"build","buildId":%q}`, build)
		case r.Method == "GET" && r.URL.Path == ap:
			body = fmt.Sprintf(`{"id":%q,"status":"ACTIVE","latestRunId":%q}`, agentID, run)
		case r.Method == "GET" && r.URL.Path == ap+"/artifacts":
			artifacts.Add(1)
			body = `{"items":[{"path":"private-file.png","sizeBytes":23,"updatedAt":"2026-12-17T15:11:00Z"}]}`
		case r.Method == "GET" && r.URL.Path == ap+"/runs/"+run:
			body = fmt.Sprintf(`{"id":%q,"agentId":%q,"status":"FINISHED","result":"fixture Darwin arm64","createdAt":"2026-12-18T11:50:59Z","updatedAt":"2026-12-18T11:51:00Z"}`, run, agentID)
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
				Prompt  map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Env["name"] != name || b.Env["type"] != "cloud" || len(b.Env) != 2 {
				t.Errorf("not the configured environment: %+v", b)
			}
			if !strings.Contains(b.Prompt["text"], "Report only guest OS") || !strings.Contains(b.Prompt["text"], "端到端验证要求") {
				t.Error("verification request not attached")
			}
			prompt.Store(b.Prompt["text"])
			agent.Store(b.AgentID)
			body = fmt.Sprintf(`{"agent":{"id":%q,"status":"ACTIVE","name":"Smoke"},"run":{"id":%q,"agentId":%q}}`, b.AgentID, run, b.AgentID)
		case r.Method == "GET" && r.URL.Path == ap+"/runs":
			body = fmt.Sprintf(`{"items":[{"id":%q,"agentId":%q,"status":"FINISHED"}]}`, run, agentID)
		default:
			t.Errorf("unexpected fixture route %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}, "")
	club := core.New(core.Options{Registry: provider.NewRegistry(a), FollowUps: []time.Duration{}, WatchLimit: -1})
	config := map[string]string{"cursor_cloud_environment": name}
	if platform != "macos" {
		config["cursor_cloud_platform"] = platform
	}
	rawConfig, _ := json.Marshal(config)
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), rawConfig)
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
	page := pageState{Page: pageAccount, Account: id}
	view, _ := json.Marshal(render(t, h, page))
	if !strings.Contains(string(view), actCursorCheck) || !strings.Contains(string(view), name) || !strings.Contains(string(view), label) || strings.Contains(string(view), key) || checks.Load() != 0 {
		t.Fatal("account should show target without probing or revealing the key")
	}
	if res := act(t, h, page, actCursorCheck, nil); !strings.Contains(res.Toast, "平台不匹配") {
		t.Fatal(res.Toast)
	}
	ready.Store(true)
	res := act(t, h, page, actCursorCheck, nil)
	data, _ := json.Marshal(res)
	if !strings.Contains(res.Toast, label) || !strings.Contains(res.Toast, build) || strings.Contains(string(data), "private-setup") || strings.Contains(string(data), key) || posts.Load() != 0 || checks.Load() != 2 {
		t.Fatal("read-only check failed or exposed private setup")
	}
	setControl(t, club, id, core.ControlAuto)
	raw, _ := json.Marshal(map[string]any{"account_id": id, "text": "Report only guest OS", "title": "Smoke", "verify": true})
	describe := wire.ConnectorCallParams{Contribution: Connector, Name: toolStart, Args: raw, Track: "main", ApprovalProtocol: autoConfirmProtocolV1}
	var result wire.ConnectorDescribeResult
	if err := h.Call("connector.actions.describe", describe, &result); err == nil || posts.Load() != 0 {
		t.Fatalf("unattended allowed: %v", err)
	}
	describe.OriginDeviceID = attendedOrigin
	if err := h.Call("connector.actions.describe", describe, &result); err != nil || result.AutoConfirm != nil || !strings.Contains(result.Action.Name, name) || !strings.Contains(result.Action.Name, label) || !strings.Contains(result.Action.Name, "计费") || !strings.Contains(result.Action.Name, "端到端验证") || !strings.Contains(result.Action.Name, "无需登录") {
		t.Fatalf("expected target billing confirmation: %+v %v", result, err)
	}
	var reply wire.ConnectorCallResult
	call := wire.ConnectorDoParams{Contribution: Connector, Name: toolStart, Args: raw, Track: "main", RequestID: "cursor-launch-test", OriginDeviceID: attendedOrigin}
	if err := h.Call("connector.actions.do", call, &reply); err != nil || posts.Load() != 1 || !strings.Contains(reply.Text, "已新开会话") {
		t.Fatalf("fixture launch: %+v %v, posts=%d", reply, err, posts.Load())
	}
	if result.Preview == nil || prompt.Load() != result.Preview.Body { // with the verify request and its tag
		t.Fatalf("the card showed\n%+v\nCursor got\n%v", result.Preview, prompt.Load())
	}
	sessions, err := space.Sessions(t.Context())
	if err != nil || len(sessions.Sessions) != 1 || sessions.Sessions[0].Kind != protocol.KindTask {
		t.Fatalf("missing task: %+v %v", sessions, err)
	}

	if checks.Load() != 3 {
		t.Fatal("launch must recheck the target")
	}
	read, _ := json.Marshal(readArgs{SessionKey: sessions.Sessions[0].SessionKey})
	if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: toolRead, Args: read, Track: "main", OriginDeviceID: attendedOrigin}, &reply); err != nil || !strings.Contains(reply.Text, "fixture Darwin arm64") {
		t.Fatalf("read: %s %v", reply.Text, err)
	}
	list := cloudPageFrom(t, render(t, h, page), "")
	detail := cloudPageFrom(t, render(t, h, list), sessions.Sessions[0].SessionKey)
	lookup := act(t, h, list, actCloudFind, map[string]string{"cloud_agent_id": agent.Load().(string), "cloud_source": "Slack @Build"})
	var found pageState
	if lookup.View == nil || json.Unmarshal([]byte(lookup.View.State), &found) != nil || found.CloudSession != detail.CloudSession || !strings.Contains(cloudJSON(t, lookup), "团队服务账号") {
		t.Fatal("could not find the same task from a Slack agent ID")
	}
	for _, bad := range []string{"bc-11111111-1111-1111-1111-111111111111", "../bad", "https://invalid.example/abc"} {
		if res := act(t, h, list, actCloudFind, map[string]string{"cloud_agent_id": bad}); res.Toast == "" || strings.Contains(cloudJSON(t, res), bad) {
			t.Fatal("unknown or invalid ID opened")
		}
	}
	preview := cloudJSON(t, render(t, h, detail))
	if !strings.Contains(preview, "接入 Persona") || !strings.Contains(preview, "PowerShell") || !strings.Contains(preview, "https://cursor.com/agents/"+agent.Load().(string)) || artifacts.Load() != 0 {
		t.Fatal("render contacted Cursor or lost agent link")
	}
	resultView := cloudJSON(t, act(t, h, detail, actCloudInspect, nil))
	if !strings.Contains(resultView, run) || !strings.Contains(resultView, "FINISHED") || !strings.Contains(resultView, "早于本次运行") || !strings.Contains(resultView, "未验证，只有旧制品") || strings.Contains(resultView, "自报通过") || strings.Contains(resultView, "private-file") || strings.Contains(resultView, key) || artifacts.Load() != 1 {
		t.Fatalf("inspection failed %s", resultView)
	}
	if act(t, h, page, actCloudInspect, nil).Toast == "" || artifacts.Load() != 1 {
		t.Fatal("wrong page issued read")
	}
	paused := protocol.AccountPaused
	if err := space.Store().UpdateAccount(t.Context(), id, store.AccountPatch{Status: &paused}, 2); err != nil {
		t.Fatal(err)
	}
	if act(t, h, detail, actCloudInspect, nil).Toast == "" || artifacts.Load() != 1 {
		t.Fatal("paused account issued read")
	}
	active := protocol.AccountActive
	if err := space.Store().UpdateAccount(t.Context(), id, store.AccountPatch{Status: &active}, 3); err != nil {
		t.Fatal(err)
	}
	var pairs atomic.Int32
	h.Answer(methodMachinesPairLink, func(json.RawMessage) (any, error) { pairs.Add(1); return nil, fmt.Errorf("unexpected machine request") })
	for _, action := range []string{actTakeover, actWake} {
		act(t, h, page, action, nil)
	}
	if pairs.Load() != 0 || posts.Load() != 1 {
		t.Fatal("unexpected pairing or wake-up")
	}
}
