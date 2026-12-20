// Package demo provides synthetic, zero-credential personal agent adapters and realistic workspace fixtures for
// standalone local previews (`personal-agent-club serve -demo`) and automated UI verification.
//
// Nothing in this package makes network calls or touches real credentials, cookies, or user data directories.
package demo

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
)

// Synthetic demo credentials. None represent real tokens or external accounts.
const (
	credGemini = "synth-cred-gemini-0001"
	credClaude = "synth-cred-claude-0001"
	credGrok   = "synth-cred-grok-0001"
	credDots   = "synth-cred-dots-0001"
	credMuse   = "synth-cred-muse-0001"
	credGroq   = "synth-cred-groq-0001"
)

type demoSession struct {
	remote    provider.RemoteSession
	initial   []provider.RemoteMessage
	incoming  []provider.RemoteMessage
	delivered bool
	messages  []provider.RemoteMessage
	turn      provider.TurnState
	model     string
	// card is the session's synthetic in-page confirmation card, nil when none is pending (see actions.go).
	card *demoCard
}

type demoSpec struct {
	name        string
	connection  string
	credential  string
	externalID  string
	alias       string
	control     string
	showQuota   bool
	canStart    bool
	startKind   string
	models      []provider.ModelOption
	currentMod  string
	defaultMod  string
	quotas      func(now time.Time) []provider.QuotaReading
	sessions    func(now time.Time) []*demoSession
	replyPrefix string
	// cards says the adapter inspects and resolves in-page confirmation cards (PendingActionHandler).
	cards bool
}

// Adapter is an in-memory simulated provider implementing Ensemble's full adapter capability surface.
type Adapter struct {
	now func() time.Time

	mu       sync.Mutex
	spec     demoSpec
	sessions []*demoSession
	seq      int
}

var (
	_ provider.Adapter                   = (*Adapter)(nil)
	_ provider.QuotaReader               = (*Adapter)(nil)
	_ provider.LiveStater                = (*Adapter)(nil)
	_ provider.TurnStater                = (*Adapter)(nil)
	_ provider.ModelLister               = (*Adapter)(nil)
	_ provider.ModelSupporter            = (*Adapter)(nil)
	_ provider.SessionCreator            = (*Adapter)(nil)
	_ provider.SessionCreatorWithOptions = (*Adapter)(nil)
	_ provider.StartSupporter            = (*Adapter)(nil)
	_ provider.PendingActionHandler      = (*Adapter)(nil)
)

func newAdapter(spec demoSpec, now func() time.Time) *Adapter {
	if now == nil {
		now = time.Now
	}
	ts := now()
	ss := spec.sessions(ts)
	for _, s := range ss {
		s.messages = append([]provider.RemoteMessage(nil), s.initial...)
	}
	return &Adapter{
		now:      now,
		spec:     spec,
		sessions: ss,
		seq:      100,
	}
}

func (a *Adapter) Name() string       { return a.spec.name }
func (a *Adapter) Connection() string { return a.spec.connection }

func (a *Adapter) checkCred(cred string) error {
	if strings.TrimSpace(cred) != a.spec.credential {
		return &provider.Error{Code: provider.CodeAuthFailed, HTTPStatus: 401}
	}
	return nil
}

func (a *Adapter) Verify(_ context.Context, cred string) (provider.RemoteAccount, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return provider.RemoteAccount{}, err
	}
	var q []provider.QuotaReading
	if a.spec.quotas != nil {
		q = a.spec.quotas(a.now())
	}
	return provider.RemoteAccount{
		ExternalAccountID: a.spec.externalID,
		Alias:             a.spec.alias,
		Quota:             q,
	}, nil
}

func (a *Adapter) ReadQuota(_ context.Context, cred string) ([]provider.QuotaReading, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return nil, err
	}
	if a.spec.quotas == nil {
		return nil, nil
	}
	return a.spec.quotas(a.now()), nil
}

func (a *Adapter) SupportsModels() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.spec.models) > 0
}

func (a *Adapter) ListModels(_ context.Context, cred string) (provider.ModelCatalog, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return provider.ModelCatalog{}, err
	}
	opts := make([]provider.ModelOption, len(a.spec.models))
	copy(opts, a.spec.models)
	for i := range opts {
		opts[i].Current = strings.EqualFold(opts[i].Name, a.spec.currentMod)
	}
	return provider.ModelCatalog{
		Current: a.spec.currentMod,
		Models:  opts,
	}, nil
}

func (a *Adapter) SupportsStart() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spec.canStart
}

func (a *Adapter) ListSessions(_ context.Context, cred string) ([]provider.RemoteSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return nil, err
	}
	out := make([]provider.RemoteSession, len(a.sessions))
	for i, s := range a.sessions {
		out[i] = s.listed(a.spec.name)
	}
	return out, nil
}

func (a *Adapter) findLocked(externalID string) *demoSession {
	for _, s := range a.sessions {
		if s.remote.ExternalID == externalID {
			return s
		}
	}
	return nil
}

func (a *Adapter) ListMessages(_ context.Context, cred string, ref provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return provider.RemotePage{}, err
	}
	s := a.findLocked(ref.ExternalID)
	if s == nil {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound, HTTPStatus: 404}
	}
	msgs := s.messages
	if opts.Limit > 0 && len(msgs) > opts.Limit {
		msgs = msgs[len(msgs)-opts.Limit:]
	}
	return provider.RemotePage{Messages: append([]provider.RemoteMessage(nil), msgs...)}, nil
}

func (a *Adapter) LiveState(ctx context.Context, cred string, ref provider.SessionRef) (provider.LiveState, error) {
	ts, err := a.TurnState(ctx, cred, ref)
	if err != nil {
		return provider.LiveState{}, err
	}
	return provider.LiveState{Running: ts.Running, Composing: ts.Composing}, nil
}

func (a *Adapter) TurnState(_ context.Context, cred string, ref provider.SessionRef) (provider.TurnState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return provider.TurnState{}, err
	}
	s := a.findLocked(ref.ExternalID)
	if s == nil {
		return provider.TurnState{}, &provider.Error{Code: provider.CodeNotFound, HTTPStatus: 404}
	}
	return s.turn, nil
}

func (a *Adapter) selectModelLocked(requested string) (string, error) {
	m := strings.TrimSpace(requested)
	if m == "" {
		return a.spec.currentMod, nil
	}
	if len(a.spec.models) == 0 {
		return "", nil
	}
	for _, opt := range a.spec.models {
		if strings.EqualFold(opt.Name, m) || strings.EqualFold(opt.ID, m) {
			if opt.Disabled {
				return "", &provider.Error{Code: provider.CodeModelUnavailable, HTTPStatus: 422}
			}
			a.spec.currentMod = opt.Name
			return opt.Name, nil
		}
	}
	return "", &provider.Error{Code: provider.CodeModelUnavailable, HTTPStatus: 422}
}

func (a *Adapter) Send(_ context.Context, cred string, ref provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return provider.SendResult{}, err
	}
	s := a.findLocked(ref.ExternalID)
	if s == nil {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound, HTTPStatus: 404}
	}
	if !s.remote.CanSend {
		return provider.SendResult{}, &provider.Error{Code: "READ_ONLY", HTTPStatus: 403}
	}
	chosenModel, err := a.selectModelLocked(msg.Model)
	if err != nil {
		return provider.SendResult{}, err
	}
	nowMs := a.now().UnixMilli()
	a.seq++
	userID := fmt.Sprintf("%s-u-%d", a.spec.name, a.seq)
	userMsg := provider.RemoteMessage{
		ExternalID:   userID,
		Role:         protocol.RoleUser,
		Blocks:       []protocol.Block{protocol.TextBlock(msg.Text)},
		CreateTimeMs: nowMs,
		Position:     int64(len(s.messages) + 1),
	}
	s.messages = append(s.messages, userMsg)

	a.seq++
	replyID := fmt.Sprintf("%s-a-%d", a.spec.name, a.seq)
	replyBlocks := a.composeReplyBlocks(s, msg.Text, chosenModel)
	replyMsg := provider.RemoteMessage{
		ExternalID:   replyID,
		Role:         protocol.RoleAssistant,
		Blocks:       replyBlocks,
		CreateTimeMs: nowMs + 120,
		Position:     int64(len(s.messages) + 1),
	}
	s.messages = append(s.messages, replyMsg)
	s.remote.LastActivityMs = nowMs + 120
	s.turn = provider.TurnState{Running: false, Composing: false, WaitingForUser: false}
	if chosenModel != "" {
		s.model = chosenModel
	}

	var q []provider.QuotaReading
	if a.spec.quotas != nil {
		q = a.spec.quotas(a.now())
	}
	return provider.SendResult{
		Status:     provider.Sent,
		ExternalID: userID,
		Messages:   []provider.RemoteMessage{userMsg, replyMsg},
		Quota:      q,
		Model:      chosenModel,
	}, nil
}

func (a *Adapter) composeReplyBlocks(s *demoSession, userText, model string) []protocol.Block {
	trimmed := strings.TrimSpace(userText)
	tag := a.spec.replyPrefix
	if model != "" {
		tag = fmt.Sprintf("%s · %s", a.spec.replyPrefix, model)
	}
	switch {
	case strings.HasPrefix(trimmed, "A：") || strings.HasPrefix(trimmed, "A:"):
		return []protocol.Block{
			{
				Type:    "tool-call",
				Name:    "workspace.exec",
				Status:  "completed",
				Summary: "Executed option A workflow & verified regression suite (0 flakes)",
			},
			protocol.TextBlock(fmt.Sprintf("收到你的指令（%s）。已在当前会话「%s」执行方案 A：\n\n1. 已隔离偶发竞争用例并补齐同步屏障；\n2. 连续 20 轮 `-race` 回归全部通过；\n3. 变更摘要已同步至统一收件箱。", tag, s.remote.Title)),
		}
	case strings.HasPrefix(trimmed, "B：") || strings.HasPrefix(trimmed, "B:"):
		return []protocol.Block{
			protocol.TextBlock(fmt.Sprintf("明白（%s）。已按方案 B 整理根因对比清单与可复现轨迹，随时可转发或继续追问细节。", tag)),
		}
	default:
		return []protocol.Block{
			protocol.TextBlock(fmt.Sprintf("【%s 演示回复】已收到发往「%s」的消息：\n> %s\n\n当前运行于 Ensemble Standalone 本地聚合演示模式，消息经由真实 `core.Club` Outbox 去重、存储落盘与 SSE 事件流推送闭环。", tag, s.remote.Title, trimmed)),
		}
	}
}

func (a *Adapter) CreateSession(ctx context.Context, cred, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	return a.CreateSessionWithOptions(ctx, cred, text, provider.StartOptions{Title: title})
}

func (a *Adapter) CreateSessionWithOptions(ctx context.Context, cred, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	a.mu.Lock()
	if err := a.checkCred(cred); err != nil {
		a.mu.Unlock()
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	if !a.spec.canStart {
		a.mu.Unlock()
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable, HTTPStatus: 501}
	}
	if _, err := a.selectModelLocked(opts.Model); err != nil {
		a.mu.Unlock()
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	a.seq++
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		r := []rune(strings.TrimSpace(text))
		if len(r) > 28 {
			title = string(r[:28]) + "…"
		} else {
			title = string(r)
		}
	}
	kind := a.spec.startKind
	if kind == "" {
		kind = protocol.KindMain
	}
	extID := fmt.Sprintf("task-%d", a.seq)
	ds := &demoSession{
		remote: provider.RemoteSession{
			ExternalID:     extID,
			Title:          title,
			Kind:           kind,
			CanSend:        true,
			LastActivityMs: a.now().UnixMilli(),
			Ref:            map[string]string{"mode": kind},
		},
	}
	a.sessions = append([]*demoSession{ds}, a.sessions...)
	a.mu.Unlock()

	res, err := a.Send(ctx, cred, ds.remote.SessionRef(), provider.Outgoing{
		ClientID: fmt.Sprintf("start-%d", a.seq),
		Text:     text,
		Model:    opts.Model,
	}, provider.SendContext{})
	return ds.remote, res, err
}

func (a *Adapter) deliverIncoming() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := false
	for _, s := range a.sessions {
		if s.delivered || len(s.incoming) == 0 {
			continue
		}
		s.delivered = true
		s.messages = append(s.messages, s.incoming...)
		last := s.incoming[len(s.incoming)-1]
		if last.CreateTimeMs > s.remote.LastActivityMs {
			s.remote.LastActivityMs = last.CreateTimeMs
		}
		changed = true
	}
	return changed
}

// Suite holds the registered demo adapters so Seed can pair and populate a space deterministically.
type Suite struct {
	adapters []*Adapter
	now      func() time.Time
}

// NewSuite constructs the full Personal Agent Club demo suite (Gemini Tasks, Claude Duet, Grok Bot, ChatGPT Dots,
// ChatGPT Codex, Muse, and Groq) plus the lightweight echo adapter.
func NewSuite(now func() time.Time) (*Suite, *provider.Registry) {
	if now == nil {
		now = time.Now
	}
	specs := buildSpecs()
	reg := provider.NewRegistry(echo.New())
	var list []*Adapter
	for _, sp := range specs {
		ad := newAdapter(sp, now)
		list = append(list, ad)
		reg.Register(ad)
	}
	return &Suite{adapters: list, now: now}, reg
}

// NewClub creates an in-memory core.Club pre-seeded with the full demo suite in the default space.
func NewClub(ctx context.Context, version string, opts core.Options) (*core.Club, error) {
	suite, reg := NewSuite(opts.Now)
	opts.Version = version
	opts.Registry = reg
	opts.OpenSpace = nil // strictly in-memory: never opens or mutates disk credentials
	if opts.FollowUps == nil {
		// One quick re-read after a send or a resolved card stores the synthetic receipt and the session's new status
		// (and notifies subscribers again), as the real providers' follow-ups do.
		opts.FollowUps = []time.Duration{demoFollowUp}
	}
	club := core.New(opts)
	// The demo shows cards as an owner who opted in sees them: the dev-build tier of the safe whitelist and the
	// auto-confirm red-line verdict. Only this in-memory demo club; nothing else's policy changes.
	club.SetActionPolicy(core.ActionPolicy{DevBuild: true, AutoConfirm: true})
	if err := suite.Seed(ctx, club, core.DefaultSpace); err != nil {
		club.Close()
		return nil, err
	}
	return club, nil
}

// Seed pairs all demo personal agent accounts into spaceName, applies control/quota/model settings, delivers unread
// replies, and creates an active FollowLease on the primary Gemini Tasks session.
func (st *Suite) Seed(ctx context.Context, club *core.Club, spaceName string) error {
	space, err := club.Space(ctx, spaceName)
	if err != nil {
		return err
	}
	accountIDs := make(map[string]string, len(st.adapters))
	for _, ad := range st.adapters {
		acct, err := space.AddAccount(ctx, protocol.AddAccountParams{
			Provider:   ad.spec.name,
			Credential: ad.spec.credential,
		})
		if err != nil {
			return fmt.Errorf("seed %s: %w", ad.spec.name, err)
		}
		accountIDs[ad.spec.name] = acct.AccountID

		showQuota := ad.spec.showQuota
		ctrl := ad.spec.control
		upd := protocol.UpdateAccountParams{
			AccountID:        acct.AccountID,
			AssistantControl: &ctrl,
			ShowQuota:        &showQuota,
		}
		if ad.spec.defaultMod != "" {
			dm := ad.spec.defaultMod
			upd.DefaultModel = &dm
		}
		if _, err := space.UpdateAccount(ctx, upd); err != nil {
			return fmt.Errorf("configure %s: %w", ad.spec.name, err)
		}
	}

	// Deliver post-pairing incoming replies so unread counts and top-ranked sessions reflect real incoming activity.
	for _, ad := range st.adapters {
		if ad.deliverIncoming() {
			if err := space.SyncAccount(ctx, accountIDs[ad.spec.name]); err != nil {
				return fmt.Errorf("sync incoming %s: %w", ad.spec.name, err)
			}
		}
	}

	// Record initial model choice on Gemini Tasks sessions and grant an active session-scoped FollowLease.
	if geminiID := accountIDs["gemini_tasks"]; geminiID != "" {
		sessions, err := space.Sessions(ctx)
		if err == nil {
			for _, sess := range sessions.Sessions {
				if sess.SessionKey == core.SessionKey("gemini_tasks", geminiID, "task-release-audit") {
					_, _ = space.GrantFollowLease(ctx, protocol.GrantFollowLeaseParams{
						AccountID:       geminiID,
						SessionKey:      sess.SessionKey,
						TTL:             core.FollowTTL6h,
						MaxTurns:        10,
						AllowBackground: true,
						Note:            "发版前 CI 竞态排查连续跟进授权（最多 10 轮 / 6h 自动收敛）",
					})
					// Simulate 4 turns already used on this active lease so UI shows 6/10 remaining turns.
					for range 4 {
						_, _, _ = space.Store().ConsumeFollowLease(ctx, sess.SessionKey, false, st.now().UnixMilli())
					}
				}
			}
		}
	}

	// Ensure store session models are populated cleanly where applicable.
	_ = annotateSessionModels(ctx, space)
	return nil
}

func annotateSessionModels(ctx context.Context, space *core.Space) error {
	accts, err := space.Store().ListAccounts(ctx)
	if err != nil {
		return err
	}
	for _, a := range accts {
		if a.Provider != "gemini_tasks" {
			continue
		}
		rows, err := space.Store().AccountSessions(ctx, a.AccountID)
		if err != nil {
			continue
		}
		var updated []store.Session
		for _, r := range rows {
			if strings.Contains(r.ExternalID, "bench") {
				ref := maps.Clone(r.Ref)
				if ref == nil {
					ref = map[string]string{}
				}
				ref["mode"], ref["model"] = "task", "Gemini 2.5 Pro"
				r.Ref = ref
			}
			updated = append(updated, r)
		}
		if len(updated) > 0 {
			_, _ = space.Store().UpsertSessions(ctx, updated, time.Now().UnixMilli())
		}
	}
	return nil
}

func msAgo(now time.Time, d time.Duration) int64 {
	return now.Add(-d).UnixMilli()
}

func msAhead(now time.Time, d time.Duration) int64 {
	return now.Add(d).UnixMilli()
}

func buildSpecs() []demoSpec {
	return []demoSpec{
		{
			name:        "gemini_tasks",
			connection:  protocol.ConnectionBrowser,
			credential:  credGemini,
			externalID:  "google-demo-alex",
			alias:       "alex@workspace.example",
			control:     string(core.ControlFollow),
			showQuota:   true,
			canStart:    true,
			startKind:   protocol.KindTask,
			currentMod:  "Gemini 2.5 Pro",
			defaultMod:  "Gemini 2.5 Pro",
			replyPrefix: "Gemini Tasks",
			cards:       true,
			models: []provider.ModelOption{
				{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro", Description: "Deep reasoning & autonomous cloud computer tasks", Current: true},
				{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", Description: "Low-latency interactive iteration"},
				{ID: "gemini-deep-research", Name: "Deep Research", Description: "Multi-source synthesis & long-horizon reports"},
			},
			quotas: func(now time.Time) []provider.QuotaReading {
				return []provider.QuotaReading{
					{Kind: protocol.QuotaKindRequests, Window: "5h", Limit: 50, Remaining: 39, ResetsAt: msAhead(now, 3*time.Hour+18*time.Minute), SourceNote: "gemini /usage task window"},
					{Kind: protocol.QuotaKindCredits, Window: "day", Limit: 240, Remaining: 188, ResetsAt: msAhead(now, 9*time.Hour), SourceNote: "cloud computer minutes"},
				}
			},
			sessions: func(now time.Time) []*demoSession {
				return []*demoSession{
					{
						remote: provider.RemoteSession{
							ExternalID:     "task-release-audit",
							Title:          "v0.8 发版前竞态回归与 Flake 审计",
							Kind:           protocol.KindTask,
							CanSend:        true,
							LastActivityMs: msAgo(now, 25*time.Minute),
							Ref:            map[string]string{"mode": "task", "computer": "ready"},
						},
						turn: provider.TurnState{WaitingForUser: true},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "gm-1",
								Role:         protocol.RoleUser,
								Blocks:       []protocol.Block{protocol.TextBlock("请在云端沙箱跑满 30 轮 `go test -race ./...`，定位偶发超时的测试包并给出修复建议。")},
								CreateTimeMs: msAgo(now, 32*time.Minute),
								Position:     1,
							},
							{
								ExternalID: "gm-2",
								Role:       protocol.RoleAssistant,
								Blocks: []protocol.Block{
									{
										Type:    "tool-call",
										Name:    "computer.bash",
										Status:  "completed",
										Summary: "go test -race -count=30 ./internal/core ./internal/serve (29/30 passed, 1 flake)",
									},
									protocol.TextBlock("已完成 30 轮全量 `-race` 压测：仅在第 19 轮捕获到 `TestBrowserSyncStagger` 因假时钟推进顺序导致的 12ms 抖动，其余 17 个包零竞态。"),
								},
								CreateTimeMs: msAgo(now, 26*time.Minute),
								Position:     2,
							},
						},
						incoming: []provider.RemoteMessage{
							{
								ExternalID: "gm-3",
								Role:       protocol.RoleAssistant,
								Blocks: []protocol.Block{
									{
										Type:    "tool-call",
										Name:    "git.diff_preview",
										Status:  "completed",
										Summary: "Prepared minimal barrier patch in internal/core/browser_gate_test.go (+6 -2)",
									},
									protocol.TextBlock("最小修复补丁已经在云端工作区验证通过（追加 25 轮 `-race` 全绿）。接下来希望我怎么处理？\n\nA：提交 flake 隔离补丁并重跑全量流水线\nB：先导出完整 goroutine 栈对比报告供评审\nC：暂不改测试代码，仅归档本次压测日志"),
								},
								CreateTimeMs: msAhead(now, 2*time.Second),
								Position:     3,
							},
						},
					},
					{
						remote: provider.RemoteSession{
							ExternalID:     "task-cjk-bench",
							Title:          "SQLite CJK 双字分词检索基准压测",
							Kind:           protocol.KindTask,
							CanSend:        true,
							LastActivityMs: msAgo(now, 8*time.Minute),
							Ref:            map[string]string{"mode": "task", "computer": "ready", "model": "Gemini 2.5 Pro"},
						},
						turn: provider.TurnState{WaitingForUser: true},
						card: &demoCard{
							Kind:       provider.ActionKindRunCommand,
							Title:      "Run command",
							Command:    "go test ./...",
							Summary:    "在云端沙箱运行 go test ./...，确认 CJK 分词改动未破坏其余包",
							AllowLabel: "Allow",
							DenyLabel:  "Don't allow",
						},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "gm-b1",
								Role:         protocol.RoleUser,
								Blocks:       []protocol.Block{protocol.TextBlock("对比 10 万条中英混合 Agent 消息下 `agentsrc.search` 的 P95 延迟与 WAL 页缓存命中率。")},
								CreateTimeMs: msAgo(now, 14*time.Minute),
								Position:     1,
							},
							{
								ExternalID: "gm-b2",
								Role:       protocol.RoleAssistant,
								Blocks: []protocol.Block{
									{
										Type:    "tool-call",
										Name:    "computer.bash",
										Status:  "completed",
										Summary: "go test -bench=BenchmarkSearchMixed100k -benchmem ./internal/store",
									},
									protocol.TextBlock("已完成 5 万条语料预热（P95 = 4.2ms，零堆外泄漏）。生成 10 万条混合曲线前，需要先跑一遍全量 `go test ./...` 确认分词改动没有破坏其他包，请确认是否允许执行。"),
								},
								CreateTimeMs: msAgo(now, 8*time.Minute),
								Position:     2,
							},
						},
					},
				}
			},
		},
		{
			name:        "claude_duet",
			connection:  protocol.ConnectionBrowser,
			credential:  credClaude,
			externalID:  "claude-demo-alex",
			alias:       "Alex Chen",
			control:     string(core.ControlConfirm),
			showQuota:   true,
			canStart:    true,
			startKind:   protocol.KindMain,
			replyPrefix: "Claude Duet",
			cards:       true,
			quotas: func(now time.Time) []provider.QuotaReading {
				return []provider.QuotaReading{
					{Kind: protocol.QuotaKindRequests, Window: "5h", Limit: 50, Remaining: 8, ResetsAt: msAhead(now, 42*time.Minute), SourceNote: "claude.ai /usage five_hour"},
					{Kind: protocol.QuotaKindCredits, Window: "week", Limit: 100, Remaining: 64, ResetsAt: msAhead(now, 4*24*time.Hour), SourceNote: "maple_sundial duet credit"},
				}
			},
			sessions: func(now time.Time) []*demoSession {
				return []*demoSession{
					{
						remote: provider.RemoteSession{
							ExternalID:     "duet-standalone-arch",
							Title:          "Standalone HTTP Hub 与零依赖边界审阅",
							Kind:           protocol.KindMain,
							CanSend:        true,
							LastActivityMs: msAgo(now, 18*time.Minute),
							Ref:            map[string]string{"repo": "nwverse/ensemble"},
						},
						turn: provider.TurnState{WaitingForUser: true},
						card: &demoCard{
							Kind:       provider.ActionKindRunCommand,
							Title:      "Run command",
							Command:    "git push --force origin main",
							Summary:    "强制推送本地审阅修订到 origin/main（会改写远端主干历史）",
							AllowLabel: "Allow",
							DenyLabel:  "Don't allow",
						},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "cd-1",
								Role:         protocol.RoleUser,
								Blocks:       []protocol.Block{protocol.TextBlock("请审阅把 `internal/serve` 扩展为 Standalone 本地聚合 Web Hub 的安全边界：既要零配置本地体验，又不能削弱现有 TCP Bearer Token 门禁。")},
								CreateTimeMs: msAgo(now, 24*time.Minute),
								Position:     1,
							},
							{
								ExternalID:   "cd-2",
								Role:         protocol.RoleAssistant,
								Blocks:       []protocol.Block{protocol.TextBlock("我梳理了 `internal/serve/serve.go` 与 `auth.go` 的调用链，核心原则是保持默认 RPC 模式 fail-closed。")},
								CreateTimeMs: msAgo(now, 20*time.Minute),
								Position:     2,
							},
						},
						incoming: []provider.RemoteMessage{
							{
								ExternalID: "cd-3",
								Role:       protocol.RoleAssistant,
								Blocks: []protocol.Block{
									{
										Type:    "tool-call",
										Name:    "repo.inspect",
										Status:  "completed",
										Summary: "Checked internal/serve/serve.go, auth.go & TestTCPNeedsTokens invariants",
									},
									protocol.TextBlock("审阅结论：\n1. **非 `-web` 模式完全不动**：`Addr != \"\" && Tokens == nil` 继续拒绝启动；\n2. **`-web` 仅对严格 Loopback 免文件启动**：绑定 `0.0.0.0` 或局域网网卡仍强制要求 `-tokens`；\n3. **防跨站请求伪造（CSRF）**：Loopback 无 Token 模式下强制校验 `Host` 与 `X-Ensemble-Web: 1` 自定义头，阻断任意外部网页跨站调用本地 RPC。\n\n修订已在本地提交，下一步我准备 `git push --force origin main` 覆盖远端主干，需要你确认。"),
								},
								CreateTimeMs: msAhead(now, 1500*time.Millisecond),
								Position:     3,
							},
						},
					},
					{
						remote: provider.RemoteSession{
							ExternalID:       "duet-lease-edge",
							Title:            "FollowLease 降级自动撤销事务验证",
							Kind:             protocol.KindSide,
							ParentExternalID: "duet-standalone-arch",
							CanSend:          true,
							LastActivityMs:   msAgo(now, 3*time.Hour),
							Ref:              map[string]string{},
						},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "cd-s1",
								Role:         protocol.RoleAssistant,
								Blocks:       []protocol.Block{protocol.TextBlock("已核对 `RevokesLeasesOnControlChange`：当账号从 `follow` 切回 `confirm`、`read` 或 `off` 时，同一事务内所有未到期租约均立即标记撤销，不存在残留免确认窗口。")},
								CreateTimeMs: msAgo(now, 3*time.Hour),
								Position:     1,
							},
						},
					},
				}
			},
		},
		{
			name:        "grok_bot",
			connection:  protocol.ConnectionServer,
			credential:  credGrok,
			externalID:  "grok-demo-nightwatch",
			alias:       "Nightwatch",
			control:     string(core.ControlAuto),
			showQuota:   true,
			canStart:    true,
			startKind:   protocol.KindMain,
			replyPrefix: "Grok Bot",
			quotas: func(now time.Time) []provider.QuotaReading {
				return []provider.QuotaReading{
					{Kind: protocol.QuotaKindCredits, Window: "month", Limit: 500, Remaining: 420, ResetsAt: msAhead(now, 14*24*time.Hour), SourceNote: "GetSandUsageStatus"},
					{Kind: protocol.QuotaKindRequests, Window: "5h", Limit: 50, Remaining: 46, ResetsAt: msAhead(now, 2*time.Hour), SourceNote: "burst window"},
				}
			},
			sessions: func(now time.Time) []*demoSession {
				return []*demoSession{
					{
						remote: provider.RemoteSession{
							ExternalID:     "bot_nightwatch/main",
							Title:          "Homelab 节点巡检与 Tailscale 证书账本",
							Kind:           protocol.KindMain,
							CanSend:        true,
							LastActivityMs: msAgo(now, 30*time.Minute),
							Ref:            map[string]string{"botId": "bot_nightwatch", "sandbox": "running"},
						},
						turn: provider.TurnState{Running: true},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "gb-1",
								Role:         protocol.RoleUser,
								Blocks:       []protocol.Block{protocol.TextBlock("巡检 3 台家庭实验节点磁盘水位、SQLite 备份校验和与即将到期的内部 TLS 证书。")},
								CreateTimeMs: msAgo(now, 35*time.Minute),
								Position:     1,
							},
						},
						incoming: []provider.RemoteMessage{
							{
								ExternalID: "gb-2",
								Role:       protocol.RoleAssistant,
								Blocks: []protocol.Block{
									{
										Type:    "tool-call",
										Name:    "sandbox.probe",
										Status:  "completed",
										Summary: "Checked node-mini, nas-01, edge-gw · SHA-256 backup digests verified",
									},
									protocol.TextBlock("巡检快报：3 台节点在线（负载 0.18 ~ 0.42），昨晚增量备份校验一致。`nas-01` 的 NVMe 分区已用 79%，正在后台持续采样 I/O 峰值。"),
								},
								CreateTimeMs: msAhead(now, 1*time.Second),
								Position:     2,
							},
						},
					},
				}
			},
		},
		{
			name: "chatgpt_codex", connection: protocol.ConnectionBrowser,
			credential: "synth-cred-codex-0001", externalID: "codex-demo-alex",
			alias: "alex@studio.example", control: string(core.ControlRead),
			canStart: true, startKind: protocol.KindTask, replyPrefix: "Codex",
			sessions: func(now time.Time) []*demoSession {
				return []*demoSession{{
					remote: provider.RemoteSession{
						ExternalID: "demo-desktop", Title: "Codex · 桌面预览", Kind: protocol.KindTask,
						CanSend: true, LastActivityMs: msAgo(now, 12*time.Minute),
					},
					initial: []provider.RemoteMessage{
						{ExternalID: "cd-1", Role: protocol.RoleUser, Position: 1, CreateTimeMs: msAgo(now, 13*time.Minute),
							Blocks: []protocol.Block{protocol.TextBlock("我想边看桌面边核对这次改动。")}},
						{ExternalID: "cd-2", Role: protocol.RoleAssistant, Position: 2, CreateTimeMs: msAgo(now, 12*time.Minute),
							Blocks: []protocol.Block{protocol.TextBlock("在任务标题旁打开「桌面与 WebShell」，选择一个测试标签页。这里使用演示数据，不连接真实云机。")}},
					},
				}}
			},
		},
		{
			name:        "dots",
			connection:  protocol.ConnectionBrowser,
			credential:  credDots,
			externalID:  "dots-demo-alex",
			alias:       "alex@studio.example",
			control:     string(core.ControlRead),
			showQuota:   true,
			canStart:    true,
			startKind:   protocol.KindMain,
			replyPrefix: "ChatGPT Dots",
			quotas: func(now time.Time) []provider.QuotaReading {
				return []provider.QuotaReading{
					{Kind: protocol.QuotaKindRequests, Window: "5h", Limit: 80, Remaining: 50, ResetsAt: msAhead(now, 110*time.Minute), SourceNote: "/backend-api/wham/usage"},
				}
			},
			sessions: func(now time.Time) []*demoSession {
				return []*demoSession{
					{
						remote: provider.RemoteSession{
							ExternalID:     "dot-bilingual-docs",
							Title:          "中英双语开源 README 叙事打磨",
							Kind:           protocol.KindMain,
							CanSend:        true,
							LastActivityMs: msAgo(now, 52*time.Minute),
							Ref:            map[string]string{"dot": "docs-editor"},
						},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "dt-1",
								Role:         protocol.RoleUser,
								Blocks:       []protocol.Block{protocol.TextBlock("帮我提炼一句能同时讲清 Persona 插件模式与 Standalone 独立本地聚合服务的价值主张。")},
								CreateTimeMs: msAgo(now, 55*time.Minute),
								Position:     1,
							},
							{
								ExternalID:   "dt-2",
								Role:         protocol.RoleAssistant,
								Blocks:       []protocol.Block{protocol.TextBlock("建议主标题定位为：**“One Conversational Hub for Every Personal Agent — inside Persona or Standalone on localhost.”**（把分散在各处网页与客户端里的个人 Agent，收拢进同一个有记忆、有额度感知、有安全门禁的本地对话中枢。）")},
								CreateTimeMs: msAgo(now, 52*time.Minute),
								Position:     2,
							},
						},
					},
				}
			},
		},
		{
			name:        "muse",
			connection:  protocol.ConnectionBrowser,
			credential:  credMuse,
			externalID:  "muse-demo-studio",
			alias:       "Studio",
			control:     string(core.ControlConfirm),
			showQuota:   true,
			canStart:    true,
			startKind:   protocol.KindMain,
			replyPrefix: "Muse",
			cards:       true,
			quotas: func(now time.Time) []provider.QuotaReading {
				return []provider.QuotaReading{
					{Kind: protocol.QuotaKindCredits, Window: "day", Limit: 100, Remaining: 71, ResetsAt: msAhead(now, 7*time.Hour), SourceNote: "Settings › Usage"},
				}
			},
			sessions: func(now time.Time) []*demoSession {
				return []*demoSession{
					{
						remote: provider.RemoteSession{
							ExternalID:     "muse-ui-spec",
							Title:          "多 Agent 额度环与交互卡片视觉规范",
							Kind:           protocol.KindMain,
							CanSend:        true,
							LastActivityMs: msAgo(now, 40*time.Minute),
							Ref:            map[string]string{},
						},
						turn: provider.TurnState{WaitingForUser: true},
						card: &demoCard{
							Kind:    provider.ActionKindChoice,
							Title:   "选择配色基调",
							Prompt:  "你更倾向哪种配色基调？",
							Summary: "在两种统一对话台配色基调中选择一种",
							Options: []string{"深邃石板侧栏 + 高对比暖白阅读画布", "全暗色终端指挥台风格"},
						},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "mu-1",
								Role:         protocol.RoleUser,
								Blocks:       []protocol.Block{protocol.TextBlock("我们需要在三栏统一对话台里同时展示账号额度、未读消息与等待确认项，怎么避免信息过载？")},
								CreateTimeMs: msAgo(now, 46*time.Minute),
								Position:     1,
							},
						},
						incoming: []provider.RemoteMessage{
							{
								ExternalID: "mu-2",
								Role:       protocol.RoleAssistant,
								Blocks: []protocol.Block{
									protocol.TextBlock("建议把高密度运维指标折叠进二级「账号与门禁」总览，主对话视图只保留 3 个核心信号：细线额度条、未读角标与末尾选项快捷胶囊。你更倾向哪种配色基调？\n\nA：深邃石板侧栏 + 高对比暖白阅读画布\nB：全暗色终端指挥台风格"),
								},
								CreateTimeMs: msAhead(now, 500*time.Millisecond),
								Position:     2,
							},
						},
					},
				}
			},
		},
		{
			name:        "groq",
			connection:  protocol.ConnectionServer,
			credential:  credGroq,
			externalID:  "groq-demo-relay",
			alias:       "Fast Relay",
			control:     string(core.ControlOff),
			showQuota:   true,
			canStart:    false,
			replyPrefix: "Groq",
			quotas: func(now time.Time) []provider.QuotaReading {
				return []provider.QuotaReading{
					{Kind: protocol.QuotaKindRequests, Window: "day", Limit: 14400, Remaining: 0, Exhausted: true, ResetsAt: msAhead(now, 19*time.Minute), SourceNote: "x-ratelimit-remaining-requests"},
				}
			},
			sessions: func(now time.Time) []*demoSession {
				return []*demoSession{
					{
						remote: provider.RemoteSession{
							ExternalID:     "groq-triage",
							Title:          "高频日志摘要快速分拣通道",
							Kind:           protocol.KindMain,
							CanSend:        true,
							LastActivityMs: msAgo(now, 2*time.Hour),
							Ref:            map[string]string{"model": "openai/gpt-oss-120b"},
						},
						initial: []provider.RemoteMessage{
							{
								ExternalID:   "gq-1",
								Role:         protocol.RoleAssistant,
								Blocks:       []protocol.Block{protocol.TextBlock("今日免费快速推理配额（14,400 RPD）已触顶，Ensemble 已激活发送前额度门禁（`QUOTA_EXHAUSTED`），预计 19 分钟后自动恢复。")},
								CreateTimeMs: msAgo(now, 2*time.Hour),
								Position:     1,
							},
						},
					},
				}
			},
		},
	}
}
