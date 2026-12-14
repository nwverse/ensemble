package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/geminiapp"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// What the assistant is told of a task that stopped early, and of a reply's pictures: club_agents_list and
// club_agent_read carry last_turn_error with a hint (never shown as a plain idle), read's state says the run waits on
// the owner (Persona's task runs read it), and attachments come with their full-size address.
func TestToolsTellStoppedEarlyAndAttachments(t *testing.T) {
	h, club, fg, acctID, _, _, kIdle := startGeminiActionEnv(t, nil)
	fg.sessions[2].Ref = map[string]string{"status": "idle", "last_turn_error": protocol.TurnStoppedEarly}
	fg.messages["t_idle"] = []provider.RemoteMessage{
		{ExternalID: "r_1:u", Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock("画一只猫")}, CreateTimeMs: 1700000000000, Position: 1},
		{ExternalID: "rc_1", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("画到一半：[图片 1]"),
			{Type: "attachment", Kind: "image", Name: "Gemini 生成的图片 1", URL: "https://lh3.googleusercontent.com/gg/x=s0"}}, CreateTimeMs: 1700000001000, Position: 2},
	}
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	if err := space.SyncAccount(ctx, acctID); err != nil {
		t.Fatal(err)
	}
	setControl(t, club, acctID, core.ControlRead)
	call := func(name string, args any) string {
		raw, _ := json.Marshal(args)
		var res wire.ConnectorCallResult
		if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Text
	}
	list := call(toolList, map[string]any{})
	if !strings.Contains(list, `"last_turn_error":"stopped_early"`) || !strings.Contains(list, `"turn_hint":"Agent 这一轮还没做完就停下了`) {
		t.Fatalf("club_agents_list does not tell the stopped task: %s", list)
	}
	if strings.Count(list, `"last_turn_error"`) != 1 {
		t.Fatalf("other sessions carry a turn error: %s", list)
	}
	read := call(toolRead, map[string]any{"session_key": kIdle})
	var r struct {
		State         string `json:"state"`
		LastTurnError string `json:"last_turn_error"`
		TurnHint      string `json:"turn_hint"`
		Messages      []struct {
			Text        string           `json:"text"`
			Attachments []readAttachment `json:"attachments"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(read[strings.IndexByte(read, '{'):]), &r); err != nil {
		t.Fatalf("%v: %s", err, read)
	}
	if r.State != "waiting" || r.LastTurnError != protocol.TurnStoppedEarly || !strings.Contains(r.TurnHint, "club_agent_send") {
		t.Fatalf("read = %+v", r)
	}
	last := r.Messages[len(r.Messages)-1]
	if len(last.Attachments) != 1 || last.Attachments[0].URL != "https://lh3.googleusercontent.com/gg/x=s0" {
		t.Fatalf("attachments = %+v", last)
	}
	for _, d := range []string{toolRead, toolList} {
		for _, tl := range readTools.Tools {
			if tl.Name == d && !strings.Contains(tl.Description, "stopped_early") {
				t.Errorf("%s's description does not mention stopped_early", d)
			}
		}
	}
}

func TestReadStateAndHint(t *testing.T) {
	for _, c := range []struct{ status, lastErr, want string }{
		{protocol.SessionStatusRunning, "", "running"},
		{protocol.SessionStatusWaiting, "", "waiting"},
		{protocol.SessionStatusIdle, protocol.TurnStoppedEarly, "waiting"},
		{protocol.SessionStatusIdle, "", ""},
		{"", "", ""},
	} {
		if got := readState(c.status, c.lastErr); got != c.want {
			t.Errorf("readState(%q, %q) = %q, want %q", c.status, c.lastErr, got, c.want)
		}
	}
	if turnHint("") != "" || turnHint(geminiapp.TurnConversationLost) == "" || !strings.Contains(turnHint(protocol.TurnStoppedEarly), "不要自行续跑") {
		t.Fatal("turn hints")
	}
}

// The task panel does not call a task that stopped early done: it waits on the owner's decision.
func TestTaskPanelStoppedEarlyWaitsForTheOwner(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "画一只猫", "")
	ctx := context.Background()
	sess, ok, err := fx.space.Store().Session(ctx, fx.main)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	sess.Ref = map[string]string{"status": "idle", "last_turn_error": protocol.TurnStoppedEarly}
	if _, err := fx.space.Store().UpsertSessions(ctx, []store.Session{sess}, fx.clock().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	fx.advance(panelQuiet + time.Second)
	fx.look()
	if r := fx.hub.run("todo_1"); r.Status != runWaiting || !strings.Contains(r.Summary, "没做完就停下了") {
		t.Fatalf("stopped early: %+v", r)
	}
}

// A picture-only answer is not an empty Inbox row; a local file shows by its base name.
func TestInboxMessageTextShowsAttachments(t *testing.T) {
	m := protocol.Message{Blocks: []protocol.Block{
		{Type: "attachment", Kind: "image", Name: "Gemini 生成的图片 1", URL: "https://lh3.googleusercontent.com/gg/x=s0"},
		{Type: "attachment", Kind: "image/png", Name: "/Users/ada/work/proj/.gemini-task/T/cat.png"},
		{Type: "attachment", Kind: "application/pdf", Name: "report.pdf"},
	}}
	if got := messageText(m); got != "[图片] Gemini 生成的图片 1\n[图片] cat.png\n[附件] report.pdf" {
		t.Fatalf("messageText = %q", got)
	}
}

func TestQuotaLimitedWords(t *testing.T) {
	q := &protocol.Quota{State: protocol.QuotaExhausted, Source: protocol.QuotaSourceProvider, SourceNote: provider.QuotaLimitedSource}
	if got := quotaSourceLabel("zh", "gemini_tasks", q); !strings.Contains(got, "在回答里提示已达用量上限") {
		t.Fatalf("source label = %q", got)
	}
	if got := quotaEstimateMethod("zh", geminiapp.Name); !strings.Contains(got, "Gemini 桌面版") {
		t.Fatalf("estimate method = %q", got)
	}
}

// gemini_app_helper: registered only on macOS with an absolute path, never over the environment's helper, its pool
// in the extension's data directory.
func TestGeminiAppFromSettings(t *testing.T) {
	data := t.TempDir()
	empty := provider.NewRegistry()
	if p, why := geminiAppFromSettings(empty, " ", data, true); p != nil || why != "" {
		t.Fatalf("empty = %v, %q", p, why)
	}
	if p, why := geminiAppFromSettings(empty, "/opt/helper", data, false); p != nil || why != "not macOS" {
		t.Fatalf("off macOS = %v, %q", p, why)
	}
	if p, why := geminiAppFromSettings(empty, "helper", data, true); p != nil || why == "" {
		t.Fatalf("relative = %v, %q", p, why)
	}
	envProv := geminiapp.New(geminiapp.Options{StateDir: t.TempDir()})
	if p, why := geminiAppFromSettings(provider.NewRegistry(envProv), "/opt/helper", data, true); p != nil || !strings.Contains(why, "wins") {
		t.Fatalf("with the environment's = %v, %q", p, why)
	}
	p, why := geminiAppFromSettings(empty, "/opt/geminidock/../geminidock/gemini-ax-helper", data, true)
	if p == nil || why != "" {
		t.Fatalf("set = %v, %q", p, why)
	}
	// Its helper is checked before every use: a missing one says so on the pairing page.
	if prob := p.HelperProblem(); !strings.Contains(prob, "找不到辅助程序：/opt/geminidock/gemini-ax-helper") {
		t.Fatalf("problem = %q", prob)
	}
}

// The setting as the hub validates it: a plain string (no format: a path is not a URI) that takes an absolute path
// or nothing.
func TestManifestOffersGeminiAppHelper(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	f, ok := m.Configuration.Properties["gemini_app_helper"]
	if !ok || f["type"] != "string" || f["format"] != nil || f["default"] != nil {
		t.Fatalf("gemini_app_helper = %v", f)
	}
	re := regexp.MustCompile(fmt.Sprint(f["pattern"]))
	for in, want := range map[string]bool{"": true, "/Users/a/.local/share/geminidock/gemini-ax-helper": true, "gemini-ax-helper": false, "~/x": false} {
		if re.MatchString(in) != want {
			t.Errorf("pattern on %q = %v", in, !want)
		}
	}
	for _, w := range []string{"personad extension sandbox personal-agent-club off", "PERSONAL_AGENT_CLUB_GEMINI_APP", "Mac"} {
		if !strings.Contains(fmt.Sprint(f["description"]), w) {
			t.Errorf("description lacks %q", w)
		}
	}
	var cfg Config
	if err := json.Unmarshal([]byte(`{"gemini_app_helper":"/opt/h"}`), &cfg); err != nil || cfg.GeminiAppHelper != "/opt/h" {
		t.Fatalf("config = %+v, %v", cfg, err)
	}
}

// gemini_app's problems speak of Gemini.app on this Mac, never of a key or a computer's browser.
func TestGeminiAppProblems(t *testing.T) {
	for code, want := range map[string]string{
		provider.CodeAuthFailed:  "Gemini.app 登录的不是这个账号",
		provider.CodeUnavailable: "personad extension sandbox personal-agent-club off",
		provider.CodeNotFound:    "在 Gemini.app 里连接",
		provider.CodeBrowserBusy: "Gemini.app 正忙",
	} {
		p, ok := problemOf("zh", code, place{Provider: geminiapp.Name})
		if !ok || !strings.Contains(p.Short+p.What+p.Do, want) || strings.Contains(p.What+p.Do, "密钥") || p.Code != code {
			t.Errorf("%s = %+v", code, p)
		}
	}
	// Anything else keeps the generic words.
	if p, ok := problemOf("zh", provider.CodeRateLimited, place{Provider: geminiapp.Name}); !ok || p.Short == "" {
		t.Errorf("rate limited = %+v, %v", p, ok)
	}
}
