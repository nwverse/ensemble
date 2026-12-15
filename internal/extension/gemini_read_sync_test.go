package extension

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// geminiTaskSite stands in for a Gemini account whose tasks finish hours after they are started: a read of one task
// says its status, and its sidebar can gain a task made on the web (or by a start left unconfirmed).
type geminiTaskSite struct {
	mu       sync.Mutex
	sessions []provider.RemoteSession
	messages map[string][]provider.RemoteMessage
	status   map[string]string
	reads    int
}

func (f *geminiTaskSite) Name() string       { return "gemini_tasks" }
func (f *geminiTaskSite) Connection() string { return protocol.ConnectionBrowser }
func (f *geminiTaskSite) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "gemini:ada@example.com", Alias: "Ada"}, nil
}
func (f *geminiTaskSite) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sessions), nil
}
func (f *geminiTaskSite) ListMessages(_ context.Context, _ string, ref provider.SessionRef, _ provider.ListOptions) (provider.RemotePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return provider.RemotePage{Messages: slices.Clone(f.messages[ref.ExternalID]), Status: f.status[ref.ExternalID]}, nil
}
func (f *geminiTaskSite) Send(context.Context, string, provider.SessionRef, provider.Outgoing, provider.SendContext) (provider.SendResult, error) {
	return provider.SendResult{Status: provider.Sent}, nil
}

// stepClock is a clock the test moves.
type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Millisecond)
	return c.t
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type geminiReadEnv struct {
	f     listFixture
	site  *geminiTaskSite
	clock *stepClock
}

func startGeminiReadEnv(t *testing.T) geminiReadEnv {
	t.Helper()
	site := &geminiTaskSite{
		sessions: []provider.RemoteSession{
			{ExternalID: "main", Title: "Gemini", Kind: protocol.KindMain, CanSend: true},
			{ExternalID: "fd2b26fe454c4664", Title: "OpenOntology Persona Spaces 开发", Kind: protocol.KindTask, CanSend: true,
				LastActivityMs: 1_800_000_000_000, Ref: map[string]string{"status": "running"}},
		},
		messages: map[string][]provider.RemoteMessage{
			"fd2b26fe454c4664": {{ExternalID: "r_1:u", Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock("开始研发")},
				CreateTimeMs: 1_800_000_000_000, Position: 1_800_000_000_000}},
		},
		status: map[string]string{"fd2b26fe454c4664": "running"},
	}
	clk := &stepClock{t: time.UnixMilli(1_800_000_000_000)}
	club := core.New(core.Options{Registry: provider.NewRegistry(site), Now: clk.Now, FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "fixture-gemini-read-cred"})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, club, acct.AccountID, core.ControlRead)
	return geminiReadEnv{f: listFixture{h: h, club: club, space: space, id: acct.AccountID}, site: site, clock: clk}
}

func (e geminiReadEnv) read(t *testing.T, key string, args map[string]any) readResult {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	args["session_key"] = key
	text, err := e.f.call(toolRead, args)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var r readResult
	_, js, _ := strings.Cut(text, "\n")
	if err := json.Unmarshal([]byte(js), &r); err != nil {
		t.Fatalf("read: %v in %q", err, text)
	}
	return r
}

func (r readResult) answers() []string {
	var out []string
	for _, m := range r.Messages {
		if m.Role == protocol.RoleAssistant {
			out = append(out, m.Text)
		}
	}
	return out
}

// The field report: a Gemini task finished on the web hours ago, yet club_agent_read (with or without
// include_pending_action) kept answering "running" with only the owner's first message until a send. Now the read
// reads the task again first: the answer comes, and the status settles to idle, in the read and in the listing.
func TestReadFetchesAFinishedGeminiTaskWithoutASend(t *testing.T) {
	e := startGeminiReadEnv(t)
	key := core.SessionKey("gemini_tasks", e.f.id, "fd2b26fe454c4664")
	if r := e.read(t, key, nil); r.Status != protocol.SessionStatusRunning || len(r.answers()) != 0 {
		t.Fatalf("before it finished: status %q, answers %q", r.Status, r.answers())
	}
	// Hours later the task is done on the web.
	e.site.mu.Lock()
	e.site.messages["fd2b26fe454c4664"] = append(e.site.messages["fd2b26fe454c4664"], provider.RemoteMessage{ExternalID: "rc_1",
		Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("研发完成：全部通过")}, CreateTimeMs: 1_800_000_100_000, Position: 1_800_000_100_000})
	e.site.status["fd2b26fe454c4664"] = "ready"
	e.site.mu.Unlock()
	e.clock.advance(3 * time.Hour)
	r := e.read(t, key, map[string]any{"include_pending_action": true})
	if !slices.Contains(r.answers(), "研发完成：全部通过") {
		t.Fatalf("answers = %q, want the finished answer", r.answers())
	}
	if r.Status != protocol.SessionStatusIdle || r.State != "" {
		t.Fatalf("status %q state %q, want idle and no run state", r.Status, r.State)
	}
	if s, ok, err := e.f.space.Session(context.Background(), key); err != nil || !ok || s.Status != protocol.SessionStatusIdle {
		t.Fatalf("the stored session (what club_agents_list shows) = %+v, %v, %v; want idle", s.Status, ok, err)
	}
	// A continuation of a message already read is answered from the store: no read of the service.
	e.site.mu.Lock()
	before := e.site.reads
	e.site.mu.Unlock()
	e.clock.advance(time.Hour)
	_ = e.read(t, key, map[string]any{"message_id": "rc_1"})
	e.site.mu.Lock()
	after := e.site.reads
	e.site.mu.Unlock()
	if after != before {
		t.Fatalf("a message_id read read the service %d times", after-before)
	}
}

// The field report: a task in the web sidebar (made between two tasks Ensemble started) never showed in
// club_agents_list. A listing now lists a stale account again in the background, so it shows from then on.
func TestListFindsATaskMadeOutsideEnsemble(t *testing.T) {
	e := startGeminiReadEnv(t)
	e.site.mu.Lock()
	e.site.sessions = append(e.site.sessions, provider.RemoteSession{ExternalID: "realitykit", Title: "OpenUI RealityKit 渲染器构建",
		Kind: protocol.KindTask, CanSend: true, LastActivityMs: 1_800_000_050_000, Ref: map[string]string{"status": "ready"}})
	e.site.mu.Unlock()
	key := core.SessionKey("gemini_tasks", e.f.id, "realitykit")
	has := func() bool {
		out, _ := e.f.list(t, map[string]any{"provider": "gemini_tasks"})
		return slices.Contains(out.keys(), key)
	}
	// Just paired: fresh, nothing listed again.
	if has() {
		t.Fatal("listed before any sync could have seen it")
	}
	e.clock.advance(core.ListSyncCooldown + time.Minute)
	deadline := time.Now().Add(5 * time.Second)
	for !has() {
		if time.Now().After(deadline) {
			t.Fatal("club_agents_list never showed the task made outside Ensemble")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
