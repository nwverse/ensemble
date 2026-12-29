// Package cursorcloud connects Ensemble to Cursor's public Cloud Agents API.
package cursorcloud

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

const (
	Name          = "cursor_cloud"
	origin        = "https://api.cursor.com"
	maxAgentPages = 5
	maxRunReads   = 12
)

type Adapter struct {
	client      *http.Client
	chat        chatTiming
	environment atomic.Pointer[selection]
	// Compare metadata before POST. Cursor still resolves the environment by name.
	beforeCreate func(provider.StartTarget, string) error
	// Called with an empty run before the POST and with the launched run after it.
	onLaunch func(agent, run string) error
	// Called when Cursor answered the POST with a definite refusal, so no agent exists.
	onRefused func()
}

func New(client *http.Client, environment string) *Adapter {
	if client == nil {
		client, _ = web.NewClient("")
	}
	a := &Adapter{client: web.UseClient(client), chat: defaultChatTiming}
	a.SetTarget(environment, "")
	return a
}
func (*Adapter) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapLiveState, provider.CapInterrupt, provider.CapStart, provider.CapStartOptions, provider.CapModels, provider.CapStoredTexts, provider.CapAssistantChat}
}
func (*Adapter) Describe() provider.Descriptor {
	return provider.Descriptor{Label: "Cursor Cloud", Origin: provider.OriginBuiltin}
}
func (*Adapter) WantsStoredTexts() bool { return true }
func (*Adapter) Name() string           { return Name }
func (*Adapter) Connection() string     { return protocol.ConnectionServer }

// Store both settings together so a concurrent preflight cannot combine
// one environment's name with a different platform.
type selection struct{ name, platform string }

func (a *Adapter) SetTarget(name, platform string) {
	if platform == "" {
		platform = "macos"
	} // compatible with pre-platform settings
	a.environment.Store(&selection{strings.TrimSpace(name), platform})
}

// ForTask returns a request-local adapter. It never reconfigures other accounts.
func (a *Adapter) ForTask(name, platform string, beforeCreate func(provider.StartTarget, string) error) *Adapter {
	task := &Adapter{client: a.client, beforeCreate: beforeCreate}
	task.SetTarget(name, platform)
	return task
}

// OnLaunch reports the agent and run of a launch made by a ForTask adapter.
// An error before the POST stops the launch. Later errors are the caller's.
func (a *Adapter) OnLaunch(f func(agent, run string) error) { a.onLaunch = f }

// OnRefused reports a launch Cursor definitely refused.
func (a *Adapter) OnRefused(f func()) { a.onRefused = f }

func (a *Adapter) Target() (string, string) {
	v := a.environment.Load()
	return v.name, v.platform
}
func PlatformLabel(p string) string {
	switch p {
	case "macos":
		return "macOS"
	case "windows":
		return "Windows"
	case "ubuntu":
		return "Ubuntu"
	}
	return ""
}
func (a *Adapter) SupportsStart() bool {
	v := a.environment.Load()
	return v.name != "" && PlatformLabel(v.platform) != ""
}

func (a *Adapter) request(ctx context.Context, key, method, path string, body any) web.Result {
	return web.Request(ctx, a.client, method, origin+path, map[string]string{
		"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(strings.TrimSpace(key)+":")), "Content-Type": "application/json", "Accept": "application/json",
	}, body, web.DefaultTimeout)
}
func (a *Adapter) read(ctx context.Context, key, path string) (map[string]any, error) {
	r := a.request(ctx, key, http.MethodGet, path, nil)
	if !r.OK {
		e := web.ReadError(r)
		if r.Status == http.StatusNotFound {
			e.Code = provider.CodeNotFound
		}
		e.ReadLimit = r.Status == http.StatusTooManyRequests
		return nil, e
	}
	m, ok := r.Data.(map[string]any)
	if !ok {
		return nil, badResponse()
	}
	return m, nil
}
func badResponse() error    { return &provider.Error{Code: provider.CodeBadResponse} }
func agentID(s string) bool { return typedID(s, "bc-") }
func runID(s string) bool   { return typedID(s, "run-") }
func typedID(s, prefix string) bool {
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	v := strings.TrimPrefix(s, prefix)
	id, err := uuid.Parse(v)
	return err == nil && v == id.String()
}
func field(m map[string]any, k string) string { return web.Text(m[k]) }
func records(m map[string]any) ([]map[string]any, error) {
	if !web.IsArray(m["items"]) {
		return nil, badResponse()
	}
	return web.Records(m["items"]), nil
}
func timestamp(s string) int64 {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

func (a *Adapter) Verify(ctx context.Context, key string) (provider.RemoteAccount, error) {
	m, err := a.read(ctx, key, "/v1/me")
	if err != nil {
		return provider.RemoteAccount{}, err
	}
	// Use the stable user id, not the key name or a changing email address.
	uid, ok := web.Integer(m["userId"])
	if !ok || uid <= 0 {
		return provider.RemoteAccount{}, badResponse()
	}
	return provider.RemoteAccount{ExternalAccountID: strconv.FormatInt(uid, 10), Alias: field(m, "userEmail")}, nil
}

func session(m map[string]any) provider.RemoteSession {
	return provider.RemoteSession{
		ExternalID: field(m, "id"), Title: field(m, "name"), Kind: protocol.KindTask,
		LastActivityMs: timestamp(field(m, "updatedAt")), CanSend: field(m, "status") != "ARCHIVED",
	}
}
func (a *Adapter) ListSessions(ctx context.Context, key string) ([]provider.RemoteSession, error) {
	var out []provider.RemoteSession
	seen := map[string]bool{}
	cursors := map[string]bool{}
	cursor := ""
	for page := 0; page < maxAgentPages; page++ {
		q := url.Values{"limit": {"100"}, "includeArchived": {"false"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		m, err := a.read(ctx, key, "/v1/agents?"+q.Encode())
		if err != nil {
			return nil, err
		}
		items, err := records(m)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			s := session(item)
			if agentID(s.ExternalID) && !seen[s.ExternalID] {
				seen[s.ExternalID] = true
				out = append(out, s)
			}
		}
		cursor = field(m, "nextCursor")
		if cursor == "" {
			break
		}
		if cursors[cursor] || len(cursor) > 1024 {
			return nil, badResponse()
		}
		cursors[cursor] = true
	}
	return out, nil
}

func (a *Adapter) agent(ctx context.Context, key, id string) (map[string]any, error) {
	if !agentID(id) {
		return nil, &provider.Error{Code: provider.CodeNotFound}
	}
	m, err := a.read(ctx, key, "/v1/agents/"+id)
	if err == nil && field(m, "id") != id {
		return nil, badResponse()
	}
	return m, err
}
func (a *Adapter) run(ctx context.Context, key, id, rid string) (map[string]any, error) {
	if !agentID(id) || !runID(rid) {
		return nil, &provider.Error{Code: provider.CodeNotFound}
	}
	m, err := a.read(ctx, key, "/v1/agents/"+id+"/runs/"+rid)
	if err == nil && (field(m, "id") != rid || field(m, "agentId") != id) {
		return nil, badResponse()
	}
	return m, err
}
func running(status string) bool {
	switch status {
	case "CREATING", "RUNNING", "WAITING_FOR_BACKGROUND_WORK":
		return true
	default:
		return false
	}
}
func (a *Adapter) LiveState(ctx context.Context, key string, s provider.SessionRef) (provider.LiveState, error) {
	m, err := a.agent(ctx, key, s.ExternalID)
	if err != nil {
		return provider.LiveState{}, err
	}
	rid := field(m, "latestRunId")
	if rid == "" || field(m, "status") == "ARCHIVED" {
		return provider.LiveState{}, nil
	}
	r, err := a.run(ctx, key, s.ExternalID, rid)
	if err != nil {
		return provider.LiveState{}, err
	}
	return provider.LiveState{Running: running(field(r, "status"))}, nil
}

// ListMessages projects the public v1 terminal run answers, not a complete Cursor transcript. Prompts not
// sent by Ensemble, thinking and tool arguments are deliberately not synthesized or copied.
func (a *Adapter) ListMessages(ctx context.Context, key string, s provider.SessionRef, o provider.ListOptions) (provider.RemotePage, error) {
	if !agentID(s.ExternalID) {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	n := o.Limit
	if n <= 0 || n > maxRunReads {
		n = maxRunReads
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	q := url.Values{"limit": {strconv.Itoa(n)}}
	m, err := a.read(ctx, key, "/v1/agents/"+s.ExternalID+"/runs?"+q.Encode())
	if err != nil {
		return provider.RemotePage{}, err
	}
	items, err := records(m)
	if err != nil {
		return provider.RemotePage{}, err
	}
	if len(items) > n {
		items = items[:n]
	}
	var out provider.RemotePage
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		rid := field(item, "id")
		if !runID(rid) || field(item, "agentId") != s.ExternalID || running(field(item, "status")) {
			continue
		}
		if _, known := o.Known[rid]; known {
			continue
		}
		run, err := a.run(ctx, key, s.ExternalID, rid)
		if err != nil {
			return provider.RemotePage{}, err
		}
		if result := field(run, "result"); strings.TrimSpace(result) != "" {
			out.Messages = append(out.Messages, provider.RemoteMessage{ExternalID: rid, Role: protocol.RoleAssistant,
				Blocks: []protocol.Block{protocol.TextBlock(result)}, CreateTimeMs: timestamp(field(run, "updatedAt"))})
		}
	}
	return out, nil
}
func (a *Adapter) ListModels(ctx context.Context, key string) (provider.ModelCatalog, error) {
	m, err := a.read(ctx, key, "/v1/models")
	if err != nil {
		return provider.ModelCatalog{}, err
	}
	list, err := records(m)
	if err != nil {
		return provider.ModelCatalog{}, err
	}
	var out provider.ModelCatalog
	for _, v := range list {
		if id := field(v, "id"); id != "" {
			out.Models = append(out.Models, provider.ModelOption{ID: id, Name: field(v, "displayName")})
		}
	}
	return out, nil
}
func writeError(r web.Result) error {
	if r.Transport || r.Status < 400 || r.Status == http.StatusRequestTimeout || r.Status >= 500 {
		// Not a provider.Error: the write may have been accepted. Never retry it automatically.
		return errors.New("cursor cloud: write outcome unknown")
	}
	return web.ReadError(r)
}

func (a *Adapter) Send(ctx context.Context, key string, s provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	if !agentID(s.ExternalID) {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	if msg.Model != "" {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeModelUnavailable}
	}
	if strings.TrimSpace(msg.Text) == "" {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeRequestFailed}
	}
	r := a.request(ctx, key, http.MethodPost, "/v1/agents/"+s.ExternalID+"/runs", map[string]any{"prompt": map[string]string{"text": msg.Text}})
	if !r.OK {
		return provider.SendResult{}, writeError(r)
	}
	run := web.Record(web.Record(r.Data)["run"])
	if !runID(field(run, "id")) || field(run, "agentId") != s.ExternalID {
		return provider.SendResult{}, errors.New("cursor cloud: write outcome unknown")
	}
	// Run id belongs to the reply, not the user's locally recorded message, so don't use it as ExternalID.
	return provider.SendResult{Status: provider.Sent}, nil
}
func (a *Adapter) CreateSession(ctx context.Context, key, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	return a.CreateSessionWithOptions(ctx, key, text, provider.StartOptions{Title: title})
}
func (a *Adapter) CreateSessionWithOptions(ctx context.Context, key, text string, o provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	if !a.SupportsStart() {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	if strings.TrimSpace(text) == "" || len([]rune(o.Title)) > 100 || o.Repo != "" || o.Branch != "" {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeRequestFailed}
	}
	target, err := a.CheckStart(ctx, key)
	if err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	id := "bc-" + uuid.NewString()
	launched := func(string) error { return nil }
	if a.onLaunch != nil {
		launched = func(run string) error { return a.onLaunch(id, run) }
	}
	if err := launched(""); err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	if a.beforeCreate != nil {
		if err := a.beforeCreate(target, id); err != nil {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
	}
	env := target.Name
	body := map[string]any{"agentId": id, "prompt": map[string]string{"text": text},
		"env": map[string]string{"type": "cloud", "name": env}, "autoCreatePR": false, "workOnCurrentBranch": false}
	if o.Title != "" {
		body["name"] = o.Title
	}
	if o.Model != "" {
		body["model"] = map[string]string{"id": o.Model}
	}
	r := a.request(ctx, key, http.MethodPost, "/v1/agents", body)
	if !r.OK && !r.Transport && r.Status >= 400 && r.Status < 500 && r.Status != http.StatusConflict && r.Status != http.StatusRequestTimeout {
		if a.onRefused != nil {
			a.onRefused()
		}
		return provider.RemoteSession{}, provider.SendResult{}, writeError(r)
	}
	m := web.Record(r.Data)
	ag, sr := web.Record(m["agent"]), web.Record(m["run"])
	if r.OK && field(ag, "id") == id && runID(field(sr, "id")) && field(sr, "agentId") == id {
		_ = launched(field(sr, "id"))
		return session(ag), provider.SendResult{Status: provider.Sent, Model: o.Model}, nil
	}
	// Reconcile only by the client-assigned id; no second POST even if the reconciliation read also fails.
	if found, err := a.agent(ctx, key, id); err == nil && runID(field(found, "latestRunId")) {
		_ = launched(field(found, "latestRunId"))
		return session(found), provider.SendResult{Status: provider.Sent, Model: o.Model}, nil
	}
	return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
}

func (a *Adapter) Interrupt(ctx context.Context, key string, s provider.SessionRef) error {
	m, err := a.agent(ctx, key, s.ExternalID)
	if err != nil {
		return err
	}
	rid := field(m, "latestRunId")
	if !runID(rid) {
		return &provider.Error{Code: provider.CodeNotFound}
	}
	run, err := a.run(ctx, key, s.ExternalID, rid)
	if err != nil {
		return err
	}
	if !running(field(run, "status")) {
		return nil
	}
	r := a.request(ctx, key, http.MethodPost, "/v1/agents/"+s.ExternalID+"/runs/"+rid+"/cancel", nil)
	if !r.OK {
		return writeError(r)
	}
	return nil
}

// ConfirmAgent only reads the exact client-assigned ID. A missing or malformed
// response never proves absence, completion or a particular guest build.
func (a *Adapter) ConfirmAgent(ctx context.Context, key, id string) bool {
	found, err := a.agent(ctx, key, id)
	return err == nil && runID(field(found, "latestRunId"))
}
