package extension

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/grokbot"
	"github.com/nwverse/ensemble/internal/store"
)

// cloudService is a fake of the services behind cloud_hosts. Every account is one key: SECRET-KEY-<n>. It keeps the
// requests made, and fails the test on any, once the accounts are added, that is not a known read of a machine.
type cloudService struct {
	t       *testing.T
	mu      sync.Mutex
	calls   []string
	agents  map[string][]string // the key's agents, as JSON
	status  map[string]int      // the key's answer, 200 when absent
	pairing bool                // an account is being added, which reads its chats and allowance too
}

var cloudReads = regexp.MustCompile(`^(GET api\.cursor\.com/v1/(agents|agents/[^/]+|agents/[^/]+/runs/[^/]+|environments|environments/[^/]+)|POST api2\.cursor\.sh/aiserver\.v1\.SandBoxService/GetSandBoxRunState)$`)

func (s *cloudService) RoundTrip(r *http.Request) (*http.Response, error) {
	line := r.Method + " " + r.URL.Host + r.URL.Path
	key, _, basic := r.BasicAuth()
	if !basic {
		key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pairing && !cloudReads.MatchString(line) {
		s.t.Errorf("not a read of a machine: %s", line)
	}
	s.calls = append(s.calls, key+" "+line)
	code, body := cmpStatus(s.status[key]), `{}`
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case code != 200:
		body = `{"error":{"code":"x","message":"SECRET-UPSTREAM ` + key + `"}}`
	case strings.HasSuffix(r.URL.Path, "/GetMe"):
		body = `{"authId":"grok-` + key[len(key)-1:] + `","email":"SECRET-MAIL@example.test"}`
	case strings.HasSuffix(r.URL.Path, "/ListGrokBotAgents"): // two Bots, one computer
		body = `{"agents":[{"agentId":"b1","name":"SECRET-BOT","viewerSessionId":"s1"},{"agentId":"b2","name":"SECRET-BOT","viewerSessionId":"s2"}]}`
	case strings.HasSuffix(r.URL.Path, "/GetSandBoxRunState"):
		body = `{"state":"SANDBOX_RUN_STATE_PAUSED","image":"SECRET-IMAGE"}`
	case r.URL.Path == "/v1/me":
		body = `{"userId":7` + key[len(key)-1:] + `,"userEmail":"SECRET-MAIL@example.test"}`
	case r.URL.Path == "/v1/models": // the pairing's, not a listing's
		body = `{"items":[]}`
	case r.URL.Path == "/v1/agents":
		body = `{"items":[` + strings.Join(s.agents[key], ",") + `]}`
	case len(parts) == 3 && parts[1] == "agents":
		code, body = 404, `{}`
		for _, a := range s.agents[key] {
			if strings.Contains(a, `"id":"`+parts[2]+`"`) {
				code, body = 200, a
			}
		}
	case len(parts) == 4 && parts[3] == "runs":
		body = `{"items":[]}`
	case len(parts) == 5:
		body = fmt.Sprintf(`{"id":%q,"agentId":%q,"status":"RUNNING","result":"SECRET-REPLY"}`, parts[4], parts[2])
	case r.URL.Path == "/v1/environments":
		body = `{"items":[{"id":"8f14e45f-ceea-4e6b-9c3a-1d2e3f4a5b6c","name":"Web app"}]}`
	case len(parts) == 3 && parts[1] == "environments":
		body = `{"id":"8f14e45f-ceea-4e6b-9c3a-1d2e3f4a5b6c","environmentJson":"{\"platform\":\"macos\",\"install\":\"SECRET-SETUP\"}","updatedAt":"2026-01-01T00:00:00Z"}`
	}
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func cmpStatus(code int) int {
	if code == 0 {
		return 200
	}
	return code
}

func (s *cloudService) set(key string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[key] = status
}

func (s *cloudService) pair(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairing = on
}

// since is how many requests key made since the last call of since.
func (s *cloudService) since(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if strings.HasPrefix(c, key) {
			n++
		}
	}
	s.calls = slices.DeleteFunc(s.calls, func(c string) bool { return strings.HasPrefix(c, key) })
	return n
}

func cloudAgent(n int, status string) string {
	return fmt.Sprintf(`{"id":"bc-00000000-0000-0000-0000-%012d","name":"SECRET-TITLE","status":%q,"env":{"type":"cloud","name":"Web app"},"url":"https://cursor.com/agents/x?token=SECRET","createdAt":"2026-12-01T00:00:00Z","updatedAt":"2026-12-%02dT00:00:00Z","latestRunId":"run-00000000-0000-0000-0000-%012d"}`, n, status, n, n)
}

const (
	cloudKey1 = "SECRET-KEY-1"
	cloudKey2 = "SECRET-KEY-2"
	grokKey1  = "SECRET-GROK-1"
	grokKey2  = "SECRET-GROK-2"
)

func newCloudService(t *testing.T) *cloudService {
	return &cloudService{t: t, status: map[string]int{}, agents: map[string][]string{
		cloudKey1: {cloudAgent(3, "ACTIVE"), cloudAgent(1, "IDLE")},
		cloudKey2: {cloudAgent(2, "IDLE")},
	}}
}

// cloudHub runs the extension as the hub does, with an account for each key. The SDK's host holds every call's
// params and answer to cloud.schema.json.
func cloudHub(t *testing.T, s *cloudService, keys ...string) (*exttest.Host, *core.Space, []string) {
	t.Helper()
	club := core.New(core.Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: s}, ""),
		grokbot.New(grokbot.Options{Client: &http.Client{Transport: s}})), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":false}`))
	space, err := club.Space(t.Context(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	s.pair(true)
	defer s.pair(false)
	for _, k := range keys {
		service := cursorcloud.Name
		if strings.HasPrefix(k, "SECRET-GROK") {
			service = grokBot
		}
		a, err := space.AddAccount(t.Context(), protocol.AddAccountParams{Provider: service, Credential: k})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.AccountID)
		s.since(k)
	}
	return h, space, ids
}

func listCloud(t *testing.T, h *exttest.Host, contribution string, refresh bool) (wire.CloudInstanceList, error) {
	var out wire.CloudInstanceList
	err := h.Call("cloud.instances", wire.CloudInstancesParams{Contribution: contribution, Locale: "zh-Hans", Refresh: refresh}, &out)
	noSecret(t, out, err)
	return out, err
}

func readCloudOne(t *testing.T, h *exttest.Host, contribution, account, id string) (wire.CloudInstance, error) {
	var out wire.CloudInstance
	err := h.Call("cloud.instance", wire.CloudInstanceParams{Contribution: contribution, Locale: "en",
		Instance: wire.CloudInstanceRef{Account: wire.CloudAccountID(account), ID: wire.CloudInstanceID(id)}, Refresh: true}, &out)
	noSecret(t, out, err)
	return out, err
}

// noSecret fails the test when an answer or its error holds a key, a title, a reply, an e-mail address, a setup script
// or a service's own words.
func noSecret(t *testing.T, v any, err error) {
	t.Helper()
	raw, _ := json.Marshal(v)
	if s := fmt.Sprintf("%s %v", raw, err); strings.Contains(s, "SECRET") {
		t.Errorf("an answer holds a secret: %s", s)
	}
}

func wantCode(t *testing.T, err error, code wire.CloudErrorCode) {
	t.Helper()
	var e *ext.Error
	if !errors.As(err, &e) || e.Code != string(code) || e.Message == "" {
		t.Errorf("err = %v, want %s", err, code)
	}
}

func TestCloudHostsAccounts(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	s := newCloudService(t)
	h, _, ids := cloudHub(t, s, cloudKey1, cloudKey2)
	got, err := listCloud(t, h, "cursor", false)
	if err != nil || got.Partial || got.Detail != "" || len(got.Instances) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	for i, want := range []struct {
		account, name string
		state         wire.CloudInstanceState
	}{ // the last used first, across accounts
		{ids[0], "Web app · macOS · 00000003", wire.CloudInstanceStateRunning},
		{ids[1], "Web app · macOS · 00000002", wire.CloudInstanceStateUnknown},
		{ids[0], "Web app · macOS · 00000001", wire.CloudInstanceStateUnknown},
	} {
		in := got.Instances[i]
		if string(in.Account) != want.account || in.DisplayName != want.name || in.State != want.state || in.StateDetail == "" ||
			in.ConsoleURL != "https://cursor.com/agents/"+string(in.ID) || in.Spec == nil || in.Spec.OS != "macOS" ||
			!slices.Equal(in.Actions, []wire.CloudActionKind{wire.CloudActionKindConsole}) || in.ObservedAt.IsZero() {
			t.Errorf("%d: %+v", i, in)
		}
	}
	// A second look soon after asks nothing; a refresh does.
	s.since(cloudKey1)
	if _, err := listCloud(t, h, "cursor", false); err != nil || s.since(cloudKey1) != 0 {
		t.Errorf("a fresh list was read again (%v)", err)
	}
	if _, err := listCloud(t, h, "cursor", true); err != nil || s.since(cloudKey1) == 0 {
		t.Errorf("a refresh read nothing (%v)", err)
	}
	// Its page is the one action; anything else is refused before any service hears of it.
	ref := wire.CloudInstanceRef{Account: wire.CloudAccountID(ids[0]), ID: got.Instances[0].ID}
	for _, kind := range wire.CloudActionKinds {
		var res wire.CloudActionResult
		err := h.Call("cloud.action", wire.CloudActionParams{Contribution: "cursor", Locale: "en", Instance: ref, Action: kind, RequestID: "r1"}, &res)
		if kind == wire.CloudActionKindConsole {
			if err != nil || res.Status != wire.CloudActionStatusDone || res.URL != got.Instances[0].ConsoleURL {
				t.Errorf("console: %+v %v", res, err)
			}
			continue
		}
		noSecret(t, res, err)
		wantCode(t, err, wire.CloudErrorCodeUnsupported)
	}
	if n := s.since(cloudKey1); n != 0 {
		t.Errorf("the actions made %d requests", n)
	}
	if strings.Contains(logs.String(), "SECRET") {
		t.Errorf("the log holds a secret: %s", logs.String())
	}
}

func TestCloudHostsWithoutAccounts(t *testing.T) {
	s := newCloudService(t)
	h, _, _ := cloudHub(t, s)
	got, err := listCloud(t, h, "cursor", true)
	if err != nil || got.Partial || len(got.Instances) != 0 || len(s.calls) != 0 {
		t.Errorf("%+v %v, calls %v", got, err, s.calls)
	}
	_, err = readCloudOne(t, h, "cursor", "a000000000000", "bc-00000000-0000-0000-0000-000000000001")
	wantCode(t, err, wire.CloudErrorCodeNotFound)
}

func TestCloudHostsOneAccountFails(t *testing.T) {
	s := newCloudService(t)
	h, space, ids := cloudHub(t, s, cloudKey1, cloudKey2)
	s.set(cloudKey1, 401)
	got, err := listCloud(t, h, "cursor", true)
	if err != nil || !got.Partial || got.Detail == "" || len(got.Instances) != 1 || string(got.Instances[0].Account) != ids[1] {
		t.Errorf("one refused key: %+v %v", got, err)
	}
	_, err = readCloudOne(t, h, "cursor", ids[0], "bc-00000000-0000-0000-0000-000000000001")
	wantCode(t, err, wire.CloudErrorCodeNotSignedIn)
	s.set(cloudKey2, 403)
	_, err = listCloud(t, h, "cursor", true)
	wantCode(t, err, wire.CloudErrorCodeNotSignedIn)
	s.set(cloudKey2, 500)
	_, err = listCloud(t, h, "cursor", true) // for two reasons: neither is the whole truth
	wantCode(t, err, wire.CloudErrorCodeFailed)

	// A paused account is not asked, and its older answer is not shown.
	s.set(cloudKey2, 200)
	paused := protocol.AccountPaused
	if err := space.Store().UpdateAccount(t.Context(), ids[1], store.AccountPatch{Status: &paused}, 1); err != nil {
		t.Fatal(err)
	}
	s.set(cloudKey1, 200)
	s.since(cloudKey2)
	got, err = listCloud(t, h, "cursor", true)
	if err != nil || !got.Partial || len(got.Instances) != 2 || s.since(cloudKey2) != 0 {
		t.Errorf("paused: %+v %v", got, err)
	}
	_, err = readCloudOne(t, h, "cursor", ids[1], "bc-00000000-0000-0000-0000-000000000002")
	wantCode(t, err, wire.CloudErrorCodeNotSignedIn)
	if s.since(cloudKey2) != 0 {
		t.Error("a paused account was asked")
	}
}

func TestCloudHostsRateLimit(t *testing.T) {
	s := newCloudService(t)
	h, space, ids := cloudHub(t, s, cloudKey1)
	s.set(cloudKey1, 429)
	for range 3 { // held after the first, even when asked to refresh
		_, err := listCloud(t, h, "cursor", true)
		wantCode(t, err, wire.CloudErrorCodeRateLimited)
	}
	_, err := readCloudOne(t, h, "cursor", ids[0], "bc-00000000-0000-0000-0000-000000000001")
	wantCode(t, err, wire.CloudErrorCodeRateLimited)
	if n := s.since(cloudKey1); n != 1 {
		t.Errorf("%d requests after a 429", n)
	}
	// Looking at machines must not hold back the account's own messages.
	st, err := space.Status(t.Context())
	if err != nil || len(st.Accounts) != 1 || st.Accounts[0].Status != protocol.AccountActive || st.Accounts[0].Quota != nil {
		t.Errorf("the 429 changed the account: %+v %v", st.Accounts, err)
	}
}

func TestCloudHostGoneAndForeign(t *testing.T) {
	s := newCloudService(t)
	h, _, ids := cloudHub(t, s, cloudKey1, cloudKey2)
	const id = "bc-00000000-0000-0000-0000-000000000001"
	if in, err := readCloudOne(t, h, "cursor", ids[0], id); err != nil || string(in.ID) != id || !strings.Contains(in.StateDetail, "hibernated") {
		t.Errorf("%+v %v", in, err)
	}
	_, err := readCloudOne(t, h, "cursor", ids[1], id) // the other account's
	wantCode(t, err, wire.CloudErrorCodeNotFound)
	s.mu.Lock()
	s.agents[cloudKey1] = []string{cloudAgent(3, "ARCHIVED")}
	s.mu.Unlock()
	_, err = readCloudOne(t, h, "cursor", ids[0], id)
	wantCode(t, err, wire.CloudErrorCodeNotFound)
	if got, err := listCloud(t, h, "cursor", true); err != nil || len(got.Instances) != 1 {
		t.Errorf("an archived machine is listed: %+v %v", got, err)
	}
	var e *ext.Error
	if _, err := listCloud(t, h, "muse", true); !errors.As(err, &e) || e.Code != wire.ErrorCodeNoContribution {
		t.Errorf("a contribution the manifest does not have: %v", err)
	}
}

func TestCloudHostsGrokBot(t *testing.T) {
	s := newCloudService(t)
	h, space, ids := cloudHub(t, s, grokKey1, grokKey2, cloudKey1)
	sessions, err := space.Store().AccountSessions(t.Context(), ids[0])
	if err != nil || len(sessions) != 2 {
		t.Fatalf("the fixture's two Bots: %+v %v", sessions, err)
	}
	got, err := listCloud(t, h, "grok-bot", true)
	if err != nil || got.Partial || len(got.Instances) != 2 { // one for each account, not for each Bot
		t.Fatalf("%+v %v", got, err)
	}
	if got.Instances[0].Account == got.Instances[1].Account {
		t.Errorf("one account twice: %+v", got.Instances)
	}
	for _, in := range got.Instances { // in either order: neither says when it was last used
		if !slices.Contains(ids[:2], string(in.Account)) || in.ID != "computer" || in.DisplayName != "Grok Bot 的电脑" || in.State != wire.CloudInstanceStateStopped ||
			in.StateDetail != "机器已休眠" || in.ConsoleURL != grokbot.MachineURL || in.Spec != nil {
			t.Errorf("%+v", in)
		}
	}
	if n := s.since(grokKey1); n != 1 {
		t.Errorf("%d requests for one look", n)
	}
	_, err = readCloudOne(t, h, "grok-bot", ids[0], "other")
	wantCode(t, err, wire.CloudErrorCodeNotFound)
	// Each service answers for itself: what fails in one leaves the other as it is, and an account is only its own's.
	s.set(cloudKey1, 500)
	_, err = listCloud(t, h, "cursor", true)
	wantCode(t, err, wire.CloudErrorCodeFailed)
	if got, err := listCloud(t, h, "grok-bot", true); err != nil || len(got.Instances) != 2 {
		t.Errorf("Cursor's failure reached Grok Bot: %+v %v", got, err)
	}
	s.set(cloudKey1, 200)
	s.set(grokKey1, 429)
	s.set(grokKey2, 429)
	_, err = listCloud(t, h, "grok-bot", true)
	wantCode(t, err, wire.CloudErrorCodeRateLimited)
	if got, err := listCloud(t, h, "cursor", true); err != nil || len(got.Instances) != 2 {
		t.Errorf("Grok Bot's failure reached Cursor: %+v %v", got, err)
	}
	_, err = readCloudOne(t, h, "cursor", ids[0], "computer")
	wantCode(t, err, wire.CloudErrorCodeNotFound)
}

// The manifest and the program name the same providers, and nobody else's machines are offered.
func TestCloudHostsManifest(t *testing.T) {
	var m struct {
		Contributes struct {
			CloudHosts []wire.CloudHostItem `json:"cloud_hosts"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Contributes.CloudHosts) != len(cloudHostProviders) {
		t.Errorf("manifest %+v, program %v", m.Contributes.CloudHosts, cloudHostProviders)
	}
	for _, it := range m.Contributes.CloudHosts {
		if cloudHostProviders[string(it.ID)] == "" || len(it.CustomActions) != 0 {
			t.Errorf("%+v", it)
		}
	}
	if err := wire.ValidateJSON("Manifest", pac.Manifest); err != nil {
		t.Error(err)
	}
}
