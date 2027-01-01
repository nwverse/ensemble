package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/drive"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// This file uses nothing newer than the cards themselves, so it also runs on a tree from before they had a preview
// (go test -run TestEveryWriteToolCardCanBeAllowed), where it shows which cards Persona locks.

// cardAgent is a stand-in Gemini: tasks, page cards, models, new sessions. It keeps every text it was handed.
type cardAgent struct {
	*fakeGeminiActions
	texts  []string
	models []string
}

func (f *cardAgent) SupportsStart() bool  { return true }
func (f *cardAgent) SupportsModels() bool { return true }
func (f *cardAgent) ListModels(context.Context, string) (provider.ModelCatalog, error) {
	return provider.ModelCatalog{}, nil
}
func (f *cardAgent) Send(_ context.Context, _ string, _ provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.texts, f.models = append(f.texts, msg.Text), append(f.models, msg.Model)
	return provider.SendResult{Status: provider.Sent}, nil
}
func (f *cardAgent) CreateSession(ctx context.Context, cred, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	return f.CreateSessionWithOptions(ctx, cred, text, provider.StartOptions{Title: title})
}
func (f *cardAgent) CreateSessionWithOptions(_ context.Context, _ string, text string, o provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.texts, f.models = append(f.texts, text), append(f.models, o.Model)
	return provider.RemoteSession{ExternalID: "t_new", Title: o.Title, Kind: protocol.KindTask, CanSend: true}, provider.SendResult{Status: provider.Sent}, nil
}

// cardBench is a club with accounts of both stand-ins, the Drive bridge and the reverse MCP gateway.
type cardBench struct {
	*handoffFixture
	t      *testing.T
	agent  *cardAgent
	duet   *fakeDuet
	drive  string // where the stand-in Drive keeps its files
	gemini string // account ids
	claude string
	wait   string // session key with a page card
	idle   string
	n      int
}

func newCardBench(t *testing.T) *cardBench {
	t.Helper()
	repoRetry.Times, repoRetry.Wait = 2, time.Millisecond
	repoMemos = &repoMemo{inv: map[string]memoInv{}, outcomes: map[string]repoOutcome{}}
	fr := &fakeDriveRclone{root: t.TempDir(), email: "ada@example.com"}
	oldRunner, oldOut := newDriveRunner, driveOutRoot
	outRoot := filepath.Join(t.TempDir(), "out")
	newDriveRunner = func() drive.Runner { return fr }
	driveOutRoot = func() string { return outRoot }
	t.Cleanup(func() { newDriveRunner, driveOutRoot = oldRunner, oldOut })

	b := &cardBench{t: t, drive: fr.root, duet: newFakeDuet(), agent: &cardAgent{fakeGeminiActions: &fakeGeminiActions{
		sessions: []provider.RemoteSession{
			{ExternalID: "t_wait", Title: "终端巡检", Kind: protocol.KindTask, CanSend: true, Ref: map[string]string{"status": "waiting"}},
			{ExternalID: "t_idle", Title: "历史任务", Kind: protocol.KindTask, CanSend: true, Ref: map[string]string{"status": "ready"}},
		},
		messages: map[string][]provider.RemoteMessage{"t_idle": {{ExternalID: "rc_9", Role: protocol.RoleAssistant, CreateTimeMs: 1700000001000, Position: 1,
			Blocks: []protocol.Block{protocol.TextBlock("你点一下想怎么弄就行。\n\n蛋糕和晚饭都要\n只要蛋糕\n已经有安排了")}}}},
	}}}
	b.handoffFixture = newHandoffFixture(t)
	// Each yes comes a minute after the last one, clear of the per-session burst limit.
	club := core.New(core.Options{Registry: provider.NewRegistry(b.agent, b.duet), FollowUps: []time.Duration{}, WatchLimit: -1,
		Now: func() time.Time { return time.Now().Add(time.Duration(b.n) * time.Minute) }})
	t.Cleanup(club.Close)
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	add := func(name, cred string) string {
		a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: name, Credential: cred})
		if err != nil {
			t.Fatal(err)
		}
		setControl(t, club, a.AccountID, core.ControlConfirm)
		return a.AccountID
	}
	b.gemini, b.claude = add("gemini_tasks", "fixture-card-bench-gemini"), add("claude_duet", "fixture-card-bench-duet")
	b.wait, b.idle = core.SessionKey("gemini_tasks", b.gemini, "t_wait"), core.SessionKey("gemini_tasks", b.gemini, "t_idle")
	if _, err := space.Messages(ctx, protocol.MessagesParams{SessionKey: b.idle, Limit: 20}); err != nil {
		t.Fatal(err)
	}
	b.club, b.space = club, space
	// The gateway's own accounts live in the fixture's club; the gateway tools keep using that one.
	b.tools = &tools{club: club}
	club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true})
	return b
}

// toolsFor is the tools a call goes to: the hand-off and proposal ones work on the gateway fixture's club.
func (b *cardBench) toolsFor(name string) *tools {
	if name == toolHandoffResolve || name == toolGHResolve {
		return b.handoffFixture.watch.toolsForTest()
	}
	return b.tools
}

func (w *handoffWatch) toolsForTest() *tools { return &tools{club: w.club, handoffs: w} }

func (b *cardBench) describe(name string, args any) (wire.ConnectorDescribeResult, error) {
	raw, _ := json.Marshal(args)
	return b.toolsFor(name).describe(context.Background(), wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw,
		Track: "main", ConversationID: "conv_owner", OriginDeviceID: attendedOrigin})
}

func (b *cardBench) do(name string, args any) (string, error) {
	raw, _ := json.Marshal(args)
	b.n++
	res, err := b.toolsFor(name).do(context.Background(), wire.ConnectorDoParams{Contribution: Connector, Name: name, Args: raw,
		RequestID: "bench-" + name + "-" + string(rune('a'+b.n)), Track: "main", ConversationID: "conv_owner", OriginDeviceID: attendedOrigin})
	return res.Text, err
}

type benchCard struct {
	Case string          `json:"case"`
	Tool string          `json:"tool"`
	Card json.RawMessage `json:"card"` // the describe answer as it goes over the wire
}

const benchCommand = "cd /srv/app && \\\n  rm -rf build && make release  # 第二行"

// snapshot binds Drive, uploads one snapshot and leaves a result for it.
func (b *cardBench) snapshot() (bind, in map[string]any, ref drive.Ref) {
	b.t.Helper()
	conf := filepath.Join(b.t.TempDir(), "rclone.conf")
	_ = os.WriteFile(conf, []byte("[gd]\ntype = drive\nclient_id = 1-own.apps.googleusercontent.com\nclient_secret = s3cr3t\nscope = drive\n"+
		"root_folder_id = 1AbCdEfGhIjKlMnOp\ntoken = {\"access_token\":\"a\",\"refresh_token\":\"r\"}\n"), 0o600)
	bind = map[string]any{"rclone_config_path": conf, "remote": "gd", "email": "ada@example.com"}
	if _, err := b.do(toolDriveBind, bind); err != nil {
		b.t.Fatal(err)
	}
	_, br, err := b.tools.driveBridge(context.Background())
	if err != nil {
		b.t.Fatal(err)
	}
	bds, err := br.Bindings(context.Background())
	if err != nil || len(bds) != 1 {
		b.t.Fatalf("bindings %v %v", bds, err)
	}
	src := b.t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "main.go"), []byte("package main"), 0o644)
	in = map[string]any{"binding_id": bds[0].ID, "source_dir": src, "account_id": b.gemini}
	out, err := b.do(toolDriveIn, in)
	if err != nil {
		b.t.Fatal(err)
	}
	var res struct {
		Snapshot drive.Snapshot `json:"snapshot"`
	}
	_ = json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &res)
	results := filepath.Join(b.drive, filepath.FromSlash(res.Snapshot.OutPath()))
	_ = os.MkdirAll(results, 0o755)
	_ = os.WriteFile(filepath.Join(results, "report.md"), []byte("ok"), 0o644)
	return bind, in, drive.Ref{BindingID: bds[0].ID, Snapshot: res.Snapshot.ID}
}

// everyCard raises a card with every write tool.
func (b *cardBench) everyCard() []benchCard {
	b.t.Helper()
	bind, in, ref := b.snapshot()
	page := cmdCard(benchCommand, "gcf1_bench")
	safe := cmdCard("git status", "gcf1_safe")
	choice := func() string {
		sess, _, err := b.space.Session(context.Background(), b.idle)
		if err != nil {
			b.t.Fatal(err)
		}
		snap, _ := textChoice(context.Background(), b.space, sess)
		if snap == nil {
			b.t.Fatal("no text choice")
		}
		return snap.Fingerprint
	}()
	h := b.request(b.t, "bench-h", "改完了登录页，请审一下")
	p := b.propose(b.t, "bench-p", "第一行\n\n- 第二行", "")
	multi := "第一行：请修复登录页。\n\n  第二段缩进保留\n- 列表 1\n- 列表 2"
	cases := []struct {
		name, tool string
		page       *provider.PendingAction
		args       map[string]any
	}{
		{"发送", toolSend, nil, map[string]any{"session_key": b.idle, "text": "你好"}},
		{"发送：多行、指定模型", toolSend, nil, map[string]any{"session_key": b.idle, "text": multi, "model": "Carbon"}},
		{"发送：附仓库清单", toolSend, nil, map[string]any{"session_key": b.idle, "text": multi, "mcp_repos": []string{"nwverse/ensemble", "nwverse/persona"}}},
		{"发送：附 Drive 说明", toolSend, nil, map[string]any{"session_key": b.idle, "text": multi, "drive_refs": []drive.Ref{ref}}},
		{"新开会话", toolStart, nil, map[string]any{"account_id": b.gemini, "text": multi, "title": "登录页"}},
		{"新开会话：附仓库和 Drive", toolStart, nil, map[string]any{"account_id": b.gemini, "text": multi, "mcp_repos": []string{"nwverse/ensemble"}, "drive_refs": []drive.Ref{ref}}},
		{"打断并发新指令", toolInterrupt, nil, map[string]any{"session_key": b.idle, "then": multi}},
		{"页内确认：允许", toolActionResolve, page, resolveArgs(b.wait, "allow", page.Fingerprint)},
		{"页内确认：拒绝", toolActionResolve, page, resolveArgs(b.wait, "deny", page.Fingerprint)},
		{"页内确认：允许并开启一直允许", toolActionResolve, page, map[string]any{"session_key": b.wait, "decision": "allow", "card_fingerprint": page.Fingerprint, "always_allow": true}},
		{"回复末尾的选项", toolActionResolve, nil, resolveArgs(b.idle, "option:2", choice)},
		{"放行安全命令", toolActionApproveSafe, safe, map[string]any{"session_key": b.wait, "card_fingerprint": safe.Fingerprint}},
		{"开启一直允许", toolAlwaysAllowGrant, nil, map[string]any{"session_key": b.wait, "scope": "ttl", "ttl": "8h"}},
		{"撤销一直允许", toolAlwaysAllowRevoke, nil, map[string]any{"session_key": b.wait}},
		{"绑定 Drive", toolDriveBind, nil, bind},
		{"上传到 Drive", toolDriveIn, nil, in},
		{"从 Drive 拉回", toolDriveOut, nil, map[string]any{"binding_id": ref.BindingID, "snapshot": ref.Snapshot}},
		{"接远端 MCP 连接器", toolMCPConnect, nil, map[string]any{"account_id": b.gemini}},
		{"挂仓库", toolRepoBind, nil, map[string]any{"account_id": b.claude, "channel": chanLI, "repos": []string{"nwverse/ensemble"}}},
		{"GitHub 增选并挂仓库", toolRepoAuthorize, nil, map[string]any{"account_id": b.claude, "channel": chanLI, "repos": []string{linkedin}}},
		{"批准工作移交", toolHandoffResolve, nil, map[string]any{"handoff_id": h.HandoffID, "decision": "allow", "handoff_fingerprint": h.Fingerprint, "target_account_id": b.dst}},
		{"拒绝工作移交", toolHandoffResolve, nil, map[string]any{"handoff_id": h.HandoffID, "decision": "deny", "handoff_fingerprint": h.Fingerprint}},
		{"批准 GitHub 提议", toolGHResolve, nil, map[string]any{"proposal_id": p.ProposalID, "decision": "allow", "proposal_fingerprint": p.Fingerprint}},
		{"拒绝 GitHub 提议", toolGHResolve, nil, map[string]any{"proposal_id": p.ProposalID, "decision": "deny", "proposal_fingerprint": p.Fingerprint}},
	}
	// Only some agents can be interrupted; a plain interrupt is refused before any card where none can.
	if supported(protocol.MethodClubSessionsInterrupt) {
		cases = append(cases, struct {
			name, tool string
			page       *provider.PendingAction
			args       map[string]any
		}{"只打断", toolInterrupt, nil, map[string]any{"session_key": b.idle}})
	}
	var out []benchCard
	for _, c := range cases {
		b.agent.mu.Lock()
		b.agent.card = c.page
		b.agent.mu.Unlock()
		res, err := b.describe(c.tool, c.args)
		if err != nil {
			b.t.Fatalf("%s（%s）：%v", c.name, c.tool, err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			b.t.Fatal(err)
		}
		out = append(out, benchCard{c.name, c.tool, raw})
	}
	return out
}

// judgeScript runs Persona's own web/src/lib/outbound-body.ts (given by path, never copied here) on each card as the
// hub would build it: extmgr's callConnector with outward_write, the preview from the describe answer.
const judgeScript = `
import { pathToFileURL } from "node:url";
let input = ""; for await (const c of process.stdin) input += c;
const rules = await import(pathToFileURL(process.argv[2]).href);
console.log(JSON.stringify(JSON.parse(input).map(({ tool, card }) => {
  const ix = { id: "ix_1", kind: "permission", tool_name: tool, summary: card.summary, outward_write: true, decision_class: "outward",
    message_preview: card.preview ?? card.action?.preview };
  const review = rules.outboundBodyReview(ix);
  return { allowed: rules.outboundApprovalAllowed(ix), reason: review?.reasonKey ?? "", body: review?.body ?? "" };
})));`

type verdict struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
	Body    string `json:"body"`
}

// judge is Persona's verdict on each card by the outbound-body.ts at rules.
func judge(t *testing.T, rules string, cards []benchCard) []verdict {
	t.Helper()
	script := filepath.Join(t.TempDir(), "judge.mjs")
	if err := os.WriteFile(script, []byte(judgeScript), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "--experimental-strip-types", "--no-warnings", script, rules)
	in, _ := json.Marshal(cards)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	var vs []verdict
	if err := json.Unmarshal(out, &vs); err != nil || len(vs) != len(cards) {
		t.Fatalf("judge: %v\n%s", err, out)
	}
	return vs
}

// personaRules are copies of Persona's outbound-body.ts to judge by, from PERSONA_OUTBOUND_BODY_TS (a path list).
func personaRules() []string {
	return filepath.SplitList(os.Getenv("PERSONA_OUTBOUND_BODY_TS"))
}

func TestEveryWriteToolCardCanBeAllowed(t *testing.T) {
	cards := newCardBench(t).everyCard()
	// A write tool added later has to be added above too.
	for _, w := range writeTools.Tools {
		if !slices.ContainsFunc(cards, func(c benchCard) bool { return c.Tool == w.Name }) {
			t.Errorf("%s raises a card but is not tried here", w.Name)
		}
	}
	for _, c := range cards {
		var d struct {
			Preview *struct {
				Body      string `json:"body"`
				Truncated bool   `json:"truncated"`
			} `json:"preview"`
		}
		if err := json.Unmarshal(c.Card, &d); err != nil {
			t.Fatal(err)
		}
		if d.Preview == nil || strings.TrimSpace(d.Preview.Body) == "" || d.Preview.Truncated {
			t.Errorf("%s（%s）：卡片没有完整的 preview 正文", c.Case, c.Tool)
		}
	}
	rules := personaRules()
	if len(rules) == 0 {
		t.Log("PERSONA_OUTBOUND_BODY_TS is not set: not judged by Persona's own rule")
	}
	for _, r := range rules {
		allowed := 0
		for i, v := range judge(t, r, cards) {
			state := "可批准"
			if v.Allowed {
				allowed++
			} else {
				state = "被拦 " + v.Reason
				t.Errorf("%s：%s（%s）被拦：%s", r, cards[i].Case, cards[i].Tool, v.Reason)
			}
			t.Logf("%s\t%s\t%s", cards[i].Tool, cards[i].Case, state)
		}
		t.Logf("%s：%d 张卡，%d 张可批准", r, len(cards), allowed)
	}
}
