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

// duetSiteFake stands in for a Claude Duet account: one session per channel, a channel's read names the background
// tasks it started (RemotePage.Tasks) and says running while one is at work, as browser.duetSite's read does; the
// listing says nothing of them.
type duetSiteFake struct {
	mu       sync.Mutex
	messages map[string][]provider.RemoteMessage
	tasks    map[string][]provider.RemoteTask
	reads    int
}

func (f *duetSiteFake) Name() string       { return "claude_duet" }
func (f *duetSiteFake) Connection() string { return protocol.ConnectionBrowser }
func (f *duetSiteFake) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "claude_duet:mac-1", Alias: "Claude Duet"}, nil
}
func (f *duetSiteFake) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	return []provider.RemoteSession{
		{ExternalID: "main", Title: "Claude Duet", Kind: protocol.KindMain, CanSend: true, Ref: map[string]string{"url": "https://claude.ai/duet"}},
		{ExternalID: "chan_persona", Title: "persona", Kind: protocol.KindSide, ParentExternalID: "main", CanSend: true,
			LastActivityMs: duetAck, Ref: map[string]string{"url": "https://claude.ai/duet/chan_persona"}},
	}, nil
}
func (f *duetSiteFake) ListMessages(_ context.Context, _ string, ref provider.SessionRef, _ provider.ListOptions) (provider.RemotePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	page := provider.RemotePage{Messages: slices.Clone(f.messages[ref.ExternalID])}
	if ts, ok := f.tasks[ref.ExternalID]; ok {
		page.Tasks, page.Status = slices.Clone(ts), "ready"
		for _, t := range ts {
			if provider.TaskActive(t.Status) {
				page.Status = "running"
			}
		}
	}
	return page, nil
}
func (f *duetSiteFake) Send(context.Context, string, provider.SessionRef, provider.Outgoing, provider.SendContext) (provider.SendResult, error) {
	return provider.SendResult{Status: provider.Sent}, nil
}

// The field report's times: the owner's request, Duet's acknowledgement at 19:59:11Z, its result card at 23:12Z.
var (
	duetAsk  = time.Date(2026, 12, 15, 19, 58, 40, 0, time.UTC).UnixMilli()
	duetAck  = time.Date(2026, 12, 15, 19, 59, 11, 0, time.UTC).UnixMilli()
	duetDone = time.Date(2026, 12, 15, 23, 12, 0, 0, time.UTC).UnixMilli()
)

const (
	duetTaskURL = "https://claude.ai/code/task_01Muster"
	duetDocURL  = "https://docs.example.com/muster-pipeline"
)

func duetText(id, role string, at int64, text string) provider.RemoteMessage {
	return provider.RemoteMessage{ExternalID: id, Role: role, Blocks: []protocol.Block{protocol.TextBlock(text)}, CreateTimeMs: at, Position: at}
}

type duetReadEnv struct {
	geminiReadEnv
	duet *duetSiteFake
}

// startDuetReadEnv pairs a Claude Duet account with the reverse MCP gateway (its connector reports through the
// gateway's callbacks, which is what made a read refresh only every 5 minutes) and reads at the owner's level.
func startDuetReadEnv(t *testing.T) duetReadEnv {
	t.Helper()
	site := &duetSiteFake{
		messages: map[string][]provider.RemoteMessage{"chan_persona": {
			duetText("m_ask", protocol.RoleUser, duetAsk, "按这份资料出一个基于 Muster 的动态角色流水线方案"),
			duetText("m_ack", protocol.RoleAssistant, duetAck, "好，就按你给的这份资料来做方案，不读仓库。"),
		}},
		tasks: map[string][]provider.RemoteTask{"chan_persona": {
			{ID: "task_01Muster", Title: "Design Muster-based dynamic role pipeline", Status: "running", URL: duetTaskURL},
		}},
	}
	clk := &stepClock{t: time.UnixMilli(duetAck + 1000)}
	club := core.New(core.Options{Registry: provider.NewRegistry(site), Now: clk.Now, FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	club.SetMCPPaired(func(context.Context, string) bool { return true })
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "claude_duet", Credential: "fixture-duet-read-cred"})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, club, acct.AccountID, core.ControlRead)
	return duetReadEnv{geminiReadEnv{f: listFixture{h: h, club: club, space: space, id: acct.AccountID}, clock: clk}, site}
}

func (r readResult) last() readMessage {
	if len(r.Messages) == 0 {
		return readMessage{}
	}
	return r.Messages[len(r.Messages)-1]
}

// The field report, part 1: Duet acknowledged the request and went on in a background task; club_agent_read said no
// run state, so Persona took the run for done a minute later. The read now says running (state and status) while the
// channel's task is at work, and names the task with its link.
func TestDuetReadSaysRunningWhileABackgroundTaskWorks(t *testing.T) {
	e := startDuetReadEnv(t)
	key := core.SessionKey("claude_duet", e.f.id, "chan_persona")
	r := e.read(t, key, map[string]any{"turns": 2})
	if r.last().ID != "m_ack" {
		t.Fatalf("newest message %q, want the acknowledgement", r.last().ID)
	}
	if r.State != "running" || r.Status != protocol.SessionStatusRunning {
		t.Fatalf("state %q status %q, want running while the background task works", r.State, r.Status)
	}
	if len(r.Tasks) != 1 || !r.Tasks[0].Active || r.Tasks[0].Title != "Design Muster-based dynamic role pipeline" || r.Tasks[0].URL != duetTaskURL {
		t.Fatalf("tasks = %+v", r.Tasks)
	}
	// A listing of the account (which says nothing of tasks) keeps what the read found.
	if err := e.f.space.SyncAccount(context.Background(), e.f.id); err != nil {
		t.Fatal(err)
	}
	if s, ok, _ := e.f.space.Session(context.Background(), key); !ok || s.Status != protocol.SessionStatusRunning || len(s.BackgroundTasks) != 1 {
		t.Fatalf("after a listing: %+v", s)
	}
}

// The field report, part 2: the task's result was posted to the channel at 23:12Z, yet two club_agent_read calls a
// minute apart (15:13 and 15:14 PT) still answered the 19:59:11Z acknowledgement as the newest message. Each read now
// reads the channel again (the plain read cooldown, not the MCP-paired account's 5 minutes): the result card comes
// with its links, the task settles, and the state is no longer running.
func TestDuetReadFetchesTheBackgroundTaskResult(t *testing.T) {
	e := startDuetReadEnv(t)
	key := core.SessionKey("claude_duet", e.f.id, "chan_persona")
	if r := e.read(t, key, map[string]any{"turns": 4}); r.State != "running" {
		t.Fatalf("state %q before the result", r.State)
	}
	// 15:13 PT: three hours on, and a read still before the result lands (it is posted right after).
	e.clock.advance(time.Duration(duetDone-duetAck)*time.Millisecond + time.Minute)
	if r := e.read(t, key, map[string]any{"turns": 1}); r.last().ID != "m_ack" || r.State != "running" {
		t.Fatalf("before the result: newest %q state %q", r.last().ID, r.State)
	}
	e.duet.mu.Lock()
	e.duet.messages["chan_persona"] = append(e.duet.messages["chan_persona"], duetText("m_done", protocol.RoleAssistant, duetDone,
		"[卡片] 方案完成：Muster 动态角色流水线\n文档："+duetDocURL+"\n任务："+duetTaskURL))
	e.duet.tasks["chan_persona"][0].Status = "completed"
	e.duet.mu.Unlock()
	// 15:14 PT: one minute later.
	e.clock.advance(time.Minute)
	for _, turns := range []int{1, 4} {
		r := e.read(t, key, map[string]any{"turns": turns})
		got := r.last()
		if got.ID != "m_done" || !strings.Contains(got.Text, duetDocURL) || !strings.Contains(got.Text, duetTaskURL) {
			t.Fatalf("turns %d: newest message %+v, want the result card with its links", turns, got)
		}
		if r.State != "" || r.Status == protocol.SessionStatusRunning {
			t.Fatalf("turns %d: state %q status %q after the task completed", turns, r.State, r.Status)
		}
		if len(r.Tasks) != 1 || r.Tasks[0].Active || r.Tasks[0].Status != "completed" || r.Tasks[0].URL != duetTaskURL {
			t.Fatalf("turns %d: tasks = %+v", turns, r.Tasks)
		}
	}
}

// With wait_seconds the read listens and reads the channel too, with the read's own cooldown.
func TestDuetReadWithWaitReadsTheChannel(t *testing.T) {
	e := startDuetReadEnv(t)
	key := core.SessionKey("claude_duet", e.f.id, "chan_persona")
	_ = e.read(t, key, nil)
	e.duet.mu.Lock()
	e.duet.messages["chan_persona"] = append(e.duet.messages["chan_persona"], duetText("m_done", protocol.RoleAssistant, duetDone, "完成 "+duetDocURL))
	e.duet.tasks["chan_persona"][0].Status = "completed"
	e.duet.mu.Unlock()
	e.clock.advance(time.Minute)
	r := e.read(t, key, map[string]any{"wait_seconds": 1})
	if r.last().ID != "m_done" || r.State != "" {
		t.Fatalf("newest %q state %q", r.last().ID, r.State)
	}
}
