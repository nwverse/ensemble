// Package geminiapp is the gemini_app provider: the Gemini desktop app on the owner's Mac (/Applications/Gemini.app)
// as a background agent, driven without ever bringing its window forward. It works the way GeminiDock
// (github.com/hejingzhouai/geminidock, MIT) does, and through GeminiDock's own native helper (gemini-ax-helper,
// built from its ax_helper.swift): the helper presses Gemini.app's buttons and reads its sidebar through the macOS
// accessibility API with the app hidden; Gemini.app's task mode then works in a folder connected to it, and writes
// each answer to a file there (tasks.go), which is what Ensemble reads.
//
// An account is one project folder connected in Gemini.app, optionally pinned to one of Gemini.app's signed-in
// Google accounts by its account_config alias (account.go). Its sessions are the tasks Ensemble dispatched there;
// starting one dispatches a task into a conversation reused from the pool (pool.go) or a new one, and a send to a
// task continues it in its own conversation. Four guards keep one task's turn out of another's conversation, and
// one account's out of another's (guard.go).
//
// The provider is registered only on macOS when the helper's path is configured (providers.EnvGeminiApp). On any
// other system every call answers UNAVAILABLE and nothing is run.
package geminiapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Name is the provider's name.
const Name = "gemini_app"

// Helper commands' time limits: a dispatch may cold-start Gemini.app (GeminiDock allows it 30 s) and wait for its
// send button; the others read or press one thing.
const (
	dispatchTimeout = 120 * time.Second
	commandTimeout  = 45 * time.Second
	// maxLiveChecks bounds the pooled conversations checked live before one dispatch (GeminiDock's
	// MAX_LIVE_CONV_CHECKS).
	maxLiveChecks = 3
)

// Error causes (provider.Error.Cause), for logs.
const (
	causeNotMac         = "not macOS"
	causeNoHelper       = "helper not configured"
	causeNoTrust        = "accessibility permission missing"
	causeNoGemini       = "Gemini.app not installed or not running"
	causeNotConnected   = "folder not connected in Gemini.app"
	causeAccount        = "account mismatch"
	causeAliasConflict  = "account_config and helper disagree"
	causeConvBusy       = "conversation busy"
	causeNeedsAttention = "conversation needs attention"
	causeConvReused     = "conversation bound to another task"
	causeConvLost       = "conversation not found"
	causePoolBusy       = "every pooled conversation busy"
)

// Turn errors TurnState reports (TurnState.LastTurnError).
const (
	// TurnStoppedEarly: Gemini stopped working on the turn (the conversation is idle and waits for nothing) before
	// writing DONE. GeminiDock sends "继续…" on its own; Ensemble never sends unasked, so it says so and the owner
	// (or the assistant, through a confirmed send) decides whether to continue.
	TurnStoppedEarly = protocol.TurnStoppedEarly
	// TurnConversationLost: Gemini.app no longer lists the task's conversation.
	TurnConversationLost = "conversation_lost"
)

// Options configure the provider.
type Options struct {
	// Helper runs the native helper; nil: not configured (every call answers UNAVAILABLE).
	Helper Helper
	// StateDir holds the conversation pool (conv_pool.json).
	StateDir string
	// AccountConfig is Gemini.app's account_config file, read to cross-check the active account the helper reports;
	// "" for AccountConfigPath(), "-" not to read it.
	AccountConfig string
	// Supported overrides the platform check (tests); nil: macOS only.
	Supported *bool
	Now       func() time.Time
}

// Provider is the gemini_app provider.
type Provider struct {
	opts Options
	pool *Pool
	// mu serialises this process's dispatches and continues: one Gemini.app window takes one at a time.
	mu sync.Mutex
}

var (
	_ provider.Provider           = (*Provider)(nil)
	_ provider.SessionCreator     = (*Provider)(nil)
	_ provider.TurnStater         = (*Provider)(nil)
	_ provider.Interrupter        = (*Provider)(nil)
	_ provider.CapabilityDeclarer = (*Provider)(nil)
	_ provider.Describer          = (*Provider)(nil)
)

// New is the provider with opts.
func New(opts Options) *Provider {
	p := &Provider{opts: opts}
	p.pool = &Pool{Dir: opts.StateDir, Now: opts.Now}
	return p
}

// DefaultStateDir is where the pool is kept when the shell names no directory: the user's config directory.
func DefaultStateDir() string {
	if d, err := os.UserConfigDir(); err == nil && d != "" {
		return filepath.Join(d, "ensemble", "gemini-app")
	}
	return filepath.Join(os.TempDir(), "ensemble-gemini-app")
}

func (p *Provider) Name() string       { return Name }
func (p *Provider) Connection() string { return protocol.ConnectionServer }

// Capabilities declares what gemini_app offers.
func (p *Provider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapTurnState, provider.CapInterrupt, provider.CapStart}
}

// Describe is how gemini_app introduces itself.
func (p *Provider) Describe() provider.Descriptor {
	return provider.Descriptor{Label: "Gemini.app (macOS)", Origin: provider.OriginBuiltin}
}

func (p *Provider) now() time.Time {
	if p.opts.Now != nil {
		return p.opts.Now()
	}
	return time.Now()
}

// HelperProblem is why the configured helper cannot be run now, in the owner's words ("" when it can, or when the
// helper is not an ExecHelper): what the pairing page shows before anything is tried.
func (p *Provider) HelperProblem() string {
	h, ok := p.opts.Helper.(ExecHelper)
	if !ok {
		return ""
	}
	err := CheckHelper(h.Path)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, os.ErrPermission):
		return "Ensemble 读不到辅助程序（" + h.Path + "）：多半是扩展沙箱挡住了。请在 Persona 里关掉 Ensemble 的沙箱（personad extension sandbox personal-agent-club off）后重启扩展。"
	case errors.Is(err, os.ErrNotExist):
		return "找不到辅助程序：" + h.Path + "。请确认 GeminiDock 已安装，路径填对了。"
	}
	return "辅助程序不能用：" + err.Error()
}

// Supported says whether this system can run gemini_app at all (macOS).
func Supported() bool { return platformSupported }

func (p *Provider) supported() bool {
	if p.opts.Supported != nil {
		return *p.opts.Supported
	}
	return platformSupported
}

// Credential is an account's binding: the project folder tasks run in, and the Gemini.app account it is pinned to
// ("" for whichever account is active, each task then keeping the one it started in).
type Credential struct {
	Dir   string
	Alias string
}

// ParseCredential reads a credential: an absolute folder path, or alias@path ("user2@/Users/ada/work").
func ParseCredential(s string) (Credential, error) {
	s = strings.TrimSpace(s)
	var c Credential
	if alias, dir, ok := strings.Cut(s, "@"); ok && !strings.HasPrefix(s, "/") {
		// Gemini.app's aliases are compared without case (user2 and User2 are one account).
		c.Alias, s = strings.ToLower(strings.TrimSpace(alias)), strings.TrimSpace(dir)
		if c.Alias == "" || strings.ContainsAny(c.Alias, "/ \t") {
			return Credential{}, errors.New("geminiapp: bad account alias")
		}
	}
	if s == "" || !filepath.IsAbs(s) {
		return Credential{}, errors.New("geminiapp: the folder must be an absolute path")
	}
	c.Dir = filepath.Clean(s)
	return c, nil
}

// String is the credential as ParseCredential reads it.
func (c Credential) String() string {
	if c.Alias != "" {
		return c.Alias + "@" + c.Dir
	}
	return c.Dir
}

// account is the credential checked against the machine now: its folder (symbolic links resolved), the folder
// connected in Gemini.app it lies in, and the active Gemini.app account.
type account struct {
	cred   Credential
	dir    string
	mount  string
	alias  string
	helper HelperResult
}

func unavailable(cause string) error {
	return &provider.Error{Code: provider.CodeUnavailable, Cause: cause}
}

// open checks credential against the machine: the platform, the helper, the accessibility grant, Gemini.app, the
// active account (guard 3) and the folder's connection.
func (p *Provider) open(ctx context.Context, credential string) (account, error) {
	if !p.supported() {
		return account{}, unavailable(causeNotMac)
	}
	if p.opts.Helper == nil {
		return account{}, unavailable(causeNoHelper)
	}
	cred, err := ParseCredential(credential)
	if err != nil {
		return account{}, &provider.Error{Code: provider.CodeAuthFailed, Cause: err.Error()}
	}
	dir, err := filepath.EvalSymlinks(cred.Dir)
	if err != nil {
		return account{}, &provider.Error{Code: provider.CodeNotFound, Cause: "folder missing"}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return account{}, &provider.Error{Code: provider.CodeNotFound, Cause: "folder missing"}
	}
	res, err := p.run(ctx, commandTimeout, "check")
	if err != nil {
		return account{}, err
	}
	if res.Trusted != nil && !*res.Trusted || res.Code == exitNoAXTrust {
		return account{}, unavailable(causeNoTrust)
	}
	if res.GeminiInstalled != nil && !*res.GeminiInstalled {
		return account{}, unavailable(causeNoGemini)
	}
	alias, err := p.activeAlias(res)
	if err != nil {
		return account{}, err
	}
	if err := checkAccount(cred.Alias, alias); err != nil {
		return account{}, err
	}
	mount := bestMount(dir, res.ConnectedFolders)
	if mount == "" {
		return account{}, &provider.Error{Code: provider.CodeNotFound, Cause: causeNotConnected}
	}
	return account{cred: cred, dir: dir, mount: mount, alias: alias, helper: res}, nil
}

// activeAlias is the active Gemini.app account as the helper reports it, cross-checked with account_config when that
// can be read: two readings that disagree fail closed (guard 3), since a send could then land in the other account.
func (p *Provider) activeAlias(res HelperResult) (string, error) {
	alias := strings.ToLower(strings.TrimSpace(res.ActiveUserAlias))
	path := p.opts.AccountConfig
	if path == "" {
		path = AccountConfigPath()
	}
	if path == "-" || path == "" {
		return alias, nil
	}
	fromFile, err := ReadActiveAlias(path)
	fromFile = strings.ToLower(fromFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return alias, nil
		}
		return "", &provider.Error{Code: provider.CodeAuthFailed, Cause: causeAliasConflict}
	}
	if alias != "" && fromFile != "" && alias != fromFile {
		return "", &provider.Error{Code: provider.CodeAuthFailed, Cause: causeAliasConflict}
	}
	if alias == "" {
		alias = fromFile
	}
	return alias, nil
}

// run runs one helper command within timeout, mapping a helper that cannot be run to UNAVAILABLE.
func (p *Provider) run(ctx context.Context, timeout time.Duration, args ...string) (HelperResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := p.opts.Helper.Run(ctx, args...)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return HelperResult{}, &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true, Cause: "helper timed out"}
		}
		if ctx.Err() != nil {
			return HelperResult{}, ctx.Err()
		}
		return HelperResult{}, unavailable(err.Error())
	}
	return res, nil
}

// refusal is the provider error for a helper result that did not succeed, nil for one that did.
func refusal(res HelperResult) error {
	if res.OK && res.Code == exitOK {
		return nil
	}
	text := helperText(res)
	if provider.QuotaLimitedText(text) {
		return &provider.Error{Code: provider.CodeRateLimited, Cause: "quota limited"}
	}
	switch res.Code {
	case exitNoAXTrust:
		return unavailable(causeNoTrust)
	case exitNoGemini:
		return &provider.Error{Code: provider.CodeUnavailable, Retryable: true, Cause: causeNoGemini}
	case exitTaskMode:
		return &provider.Error{Code: provider.CodeTaskMode, Cause: text}
	case exitFolderOrSlot:
		if res.PoolAllBusy {
			return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true, Cause: causePoolBusy}
		}
		return &provider.Error{Code: provider.CodeNotFound, Cause: causeNotConnected}
	case exitBadArgs:
		return &provider.Error{Code: provider.CodeBadResponse, Cause: text}
	case exitSendFailed:
		// The helper could not confirm the prompt went (GeminiDock's code 14): it may have.
		return fmt.Errorf("%w: %s", errSendUnknown, text)
	}
	return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true, Cause: text}
}

// AccountID is the account's id: the Gemini.app account and the folder, so one folder under two Gemini accounts is
// two accounts.
func accountID(alias, dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return "gemini_app:" + alias + ":" + hex.EncodeToString(sum[:6])
}

// Verify checks the binding on the machine and names the account after its folder.
func (p *Provider) Verify(ctx context.Context, credential string) (provider.RemoteAccount, error) {
	a, err := p.open(ctx, credential)
	if err != nil {
		return provider.RemoteAccount{}, err
	}
	alias := filepath.Base(a.dir)
	if a.alias != "" {
		alias += " · " + a.alias
	}
	return provider.RemoteAccount{ExternalAccountID: accountID(a.alias, a.dir), Alias: alias}, nil
}

// readAccount is the credential for reads: the folder and the account whose tasks are read. A pinned credential
// reads its own account's; an unpinned one the account active now, from account_config, or from the helper when that
// file cannot be read (so a task is listed under the same account it was dispatched in).
func (p *Provider) readAccount(ctx context.Context, credential string) (Credential, string, error) {
	if !p.supported() {
		return Credential{}, "", unavailable(causeNotMac)
	}
	cred, err := ParseCredential(credential)
	if err != nil {
		return Credential{}, "", &provider.Error{Code: provider.CodeAuthFailed, Cause: err.Error()}
	}
	dir, err := filepath.EvalSymlinks(cred.Dir)
	if err != nil {
		return Credential{}, "", &provider.Error{Code: provider.CodeNotFound, Cause: "folder missing"}
	}
	if cred.Alias != "" {
		return Credential{Dir: dir, Alias: cred.Alias}, cred.Alias, nil
	}
	path := p.opts.AccountConfig
	if path == "" {
		path = AccountConfigPath()
	}
	if path != "" && path != "-" {
		if alias, err := ReadActiveAlias(path); err == nil {
			return Credential{Dir: dir}, strings.ToLower(alias), nil
		}
	}
	if p.opts.Helper == nil {
		return Credential{}, "", unavailable(causeNoHelper)
	}
	res, err := p.run(ctx, commandTimeout, "check")
	if err != nil {
		return Credential{}, "", err
	}
	return Credential{Dir: dir}, strings.ToLower(strings.TrimSpace(res.ActiveUserAlias)), nil
}

// ListSessions are the tasks Ensemble dispatched in the account's folder for its account, newest first.
func (p *Provider) ListSessions(ctx context.Context, credential string) ([]provider.RemoteSession, error) {
	cred, alias, err := p.readAccount(ctx, credential)
	if err != nil {
		return nil, err
	}
	metas := listMetas(cred.Dir, alias)
	done := make([]bool, len(metas))
	for i, m := range metas {
		_, done[i], _ = readResult(m.Dir, m.Task, m.Turns[len(m.Turns)-1].N)
	}
	states := p.listStates(ctx, metas, done)
	var out []provider.RemoteSession
	for i, m := range metas {
		last := m.Turns[len(m.Turns)-1]
		at := last.AtMs
		if fi, err := os.Stat(resultPath(m.Dir, m.Task, last.N)); err == nil && fi.ModTime().UnixMilli() > at {
			at = fi.ModTime().UnixMilli()
		}
		ref := map[string]string{"conv": m.Conv}
		switch st := states[i]; {
		case done[i]:
			ref["status"] = "done"
		case st.WaitingForUser:
			ref["status"] = "waiting"
		case st.Running:
			ref["status"] = "running"
		case st.LastTurnError != "":
			ref["status"], ref["last_turn_error"] = "idle", st.LastTurnError
		}
		// Otherwise not known: no status rather than a guess (a task without its DONE may have stopped).
		out = append(out, provider.RemoteSession{ExternalID: m.Task, Title: cmpOr(m.Title, "Gemini.app 任务"), Kind: protocol.KindTask,
			LastActivityMs: at, CanSend: true, Ref: ref})
	}
	return out, nil
}

// maxListLiveChecks bounds the tasks one list reads live in Gemini.app (the newest unfinished ones); the others show
// what was last read of them.
const maxListLiveChecks = 3

// listStates are the turn states of metas' unfinished tasks for a list: the newest few read live under the pool lock,
// the others as last read. A helper that cannot answer leaves what was last read: a list never fails for it.
func (p *Provider) listStates(ctx context.Context, metas []taskMeta, done []bool) []provider.TurnState {
	out := make([]provider.TurnState, len(metas))
	if p.opts.Helper == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 2*commandTimeout)
	defer cancel()
	_ = p.pool.With(ctx, func(tx *PoolTx) error {
		checks := 0
		for i, m := range metas {
			if done[i] {
				continue
			}
			b, ok := tx.Task(m.Dir, m.Task)
			if !ok {
				continue
			}
			out[i] = provider.TurnState{Running: b.Live == "running", WaitingForUser: b.Live == "waiting", LastTurnError: b.LastError}
			if checks == maxListLiveChecks || ctx.Err() != nil {
				continue
			}
			conv, owned := tx.Owned(m.Dir, m.Task)
			if !owned {
				out[i] = provider.TurnState{LastTurnError: TurnConversationLost}
				tx.NoteLive(m.Dir, m.Task, "idle", TurnConversationLost)
				continue
			}
			checks++
			st, err := p.run(ctx, commandTimeout, "conv-status", "--conv-id", conv)
			if err != nil {
				continue
			}
			out[i] = turnStateOf(st, false)
			noteTurn(tx, m.Dir, m.Task, out[i])
		}
		return nil
	})
	return out
}

// noteTurn keeps ts as what was last read of task.
func noteTurn(tx *PoolTx, dir, task string, ts provider.TurnState) {
	live := "idle"
	switch {
	case ts.WaitingForUser:
		live = "waiting"
	case ts.Running:
		live = "running"
	}
	tx.NoteLive(dir, task, live, ts.LastTurnError)
}

// ListMessages are a task's turns: each brief as the owner's message, each result as Gemini's answer with the
// pictures saved during that turn. An answer without its DONE yet is returned flagged truncated (Gemini is still
// writing it, or stopped early): the club keeps the longest copy and a later read completes it.
func (p *Provider) ListMessages(ctx context.Context, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	cred, alias, err := p.readAccount(ctx, credential)
	if err != nil {
		return provider.RemotePage{}, err
	}
	m, err := readMeta(cred.Dir, session.ExternalID)
	if err != nil || m.Alias != alias {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	images := taskImages(m.Dir, m.Task)
	var out []provider.RemoteMessage
	for i, t := range m.Turns {
		brief, err := readCapped(briefPath(m.Dir, m.Task, t.N), briefMax)
		if err == nil && strings.TrimSpace(string(brief)) != "" {
			out = append(out, provider.RemoteMessage{ExternalID: m.Task + ":" + strconv.Itoa(t.N) + ":u", Role: protocol.RoleUser,
				Blocks: []protocol.Block{protocol.TextBlock(string(brief))}, CreateTimeMs: t.AtMs, Position: t.AtMs})
		}
		text, done, ok := readResult(m.Dir, m.Task, t.N)
		until := int64(1<<62 - 1)
		if i+1 < len(m.Turns) {
			until = m.Turns[i+1].AtMs
		}
		var blocks []protocol.Block
		if ok && text != "" {
			b := protocol.TextBlock(text)
			b.Truncated = !done
			blocks = append(blocks, b)
		}
		for _, img := range images {
			if img.At >= t.AtMs && img.At < until && len(blocks) < maxImagesPerTurn+1 {
				blocks = append(blocks, protocol.Block{Type: "attachment", Kind: img.Kind, Name: img.Path})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		at := t.AtMs + 1
		if fi, err := os.Stat(resultPath(m.Dir, m.Task, t.N)); err == nil {
			at = max(at, fi.ModTime().UnixMilli())
		}
		out = append(out, provider.RemoteMessage{ExternalID: m.Task + ":" + strconv.Itoa(t.N) + ":a", Role: protocol.RoleAssistant,
			Blocks: blocks, CreateTimeMs: at, Position: t.AtMs + 1})
		if done && i == len(m.Turns)-1 {
			p.markDone(ctx, m.Dir, m.Task, "done")
		}
	}
	if opts.Limit > 0 && len(out) > opts.Limit {
		out = out[len(out)-opts.Limit:]
	}
	return provider.RemotePage{Messages: out}, nil
}

// markDone frees the task's conversation in the pool once its newest turn is done (reserved for its follow-ups).
func (p *Provider) markDone(ctx context.Context, dir, task, outcome string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = p.pool.With(ctx, func(tx *PoolTx) error {
		if conv, ok := tx.Owned(dir, task); ok {
			tx.Done(conv, task, outcome)
		}
		return nil
	})
}

// ShowOutgoing implements provider.OutgoingShower: the text is written to a file in the task's folder, and the app is
// told to read it (turnPrompt).
func (p *Provider) ShowOutgoing(text, _ string, _ bool) (string, string) {
	return text, "这段文字写进任务目录的说明文件，再让 Gemini 桌面版读它照做，并把结果写回同一目录"
}

// CreateSession starts a task: a new task directory with the owner's text as its first brief, dispatched into an
// idle pooled conversation of the same folder and account (checked live first) or a new one.
func (p *Provider) CreateSession(ctx context.Context, credential string, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return provider.RemoteSession{}, provider.SendResult{}, errors.New("empty message")
	}
	if len(text) > briefMax {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeBadResponse, Cause: "message too long"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.open(ctx, credential)
	if err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	now := p.now()
	task, err := newTaskDir(a.dir, now)
	if err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable, Cause: "task directory"}
	}
	if err := writeNew(briefPath(a.dir, task, 1), []byte(text+"\n")); err != nil {
		_ = os.RemoveAll(taskDir(a.dir, task))
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable, Cause: "brief"}
	}
	m := taskMeta{V: 1, Task: task, Alias: a.alias, Dir: a.dir, Mount: a.mount,
		Title: cmpOr(strings.TrimSpace(title), titleOf(text)), CreatedMs: now.UnixMilli(), Turns: []taskTurn{{N: 1, AtMs: now.UnixMilli()}}}
	prompt := turnPrompt(a.dir, a.mount, task, 1)
	err = p.pool.With(ctx, func(tx *PoolTx) error {
		preferred, excluded := tx.Candidates(a.mount, a.alias)
		// Guard 2: a pooled conversation is offered only when the app shows it idle and waiting for nothing now.
		var live []string
		for _, conv := range preferred {
			if len(live) == maxLiveChecks {
				excluded = append(excluded, conv)
				continue
			}
			st, err := p.run(ctx, commandTimeout, "conv-status", "--conv-id", conv)
			switch {
			case err != nil:
				excluded = append(excluded, conv)
			case st.ConvFound != nil && !*st.ConvFound:
				tx.Forget(conv)
			case st.InProgress || st.NeedsAttention:
				excluded = append(excluded, conv)
			default:
				live = append(live, conv)
			}
		}
		args := []string{"dispatch", "--dir", a.dir, "--mount-dir", a.mount, "--prompt", prompt, "--skip-post-wait"}
		for _, c := range live {
			args = append(args, "--preferred-conv", c)
		}
		for _, c := range excluded {
			args = append(args, "--exclude-conv", c)
		}
		// From here the task is the pool's to remember, conversation or not: an unconfirmed dispatch keeps its
		// binding without one, so nothing is ever acted on in a conversation it may not own.
		bind := TaskBinding{Alias: a.alias, Mount: a.mount, Turns: 1, AtMs: now.UnixMilli(), Live: "running", CheckedMs: now.UnixMilli()}
		res, err := p.run(ctx, dispatchTimeout, args...)
		if err != nil {
			// Cut off while the helper was typing: whether the turn went is unknown.
			tx.SetTask(a.dir, task, bind)
			return fmt.Errorf("%w: %v", errSendUnknown, err)
		}
		if err := refusal(res); err != nil {
			if sendUnknown(err) {
				tx.SetTask(a.dir, task, bind)
			}
			return err
		}
		if res.ConvID == "" {
			// It says it typed the prompt but not where: unconfirmed, the task owning no conversation.
			tx.SetTask(a.dir, task, bind)
			return fmt.Errorf("%w: no conversation id", errSendUnknown)
		}
		// Guard 1: the conversation is bound to this task under the lock; one excluded above, or held by another
		// live process for another task, is never taken (the helper answered one it was told not to use): the task
		// then owns no conversation, and its turn is unconfirmed.
		if containsString(excluded, res.ConvID) {
			tx.SetTask(a.dir, task, bind)
			return fmt.Errorf("%w: %s", errSendUnknown, causeConvReused)
		}
		if _, err := tx.Bind(res.ConvID, a.mount, a.alias, task); err != nil {
			return err
		}
		bind.Conv = res.ConvID
		tx.SetTask(a.dir, task, bind)
		m.Conv = res.ConvID
		return nil
	})
	rs := provider.RemoteSession{ExternalID: task, Title: m.Title, Kind: protocol.KindTask, LastActivityMs: now.UnixMilli(),
		CanSend: true, Ref: map[string]string{"status": "running"}}
	if m.Conv != "" {
		rs.Ref["conv"] = m.Conv
	}
	if err != nil {
		if !sendUnknown(err) {
			_ = os.RemoveAll(taskDir(a.dir, task))
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		// The task is kept (its brief and record), so a later read shows Gemini's answer if the turn did go; it is
		// never dispatched again on its own.
		if werr := writeMeta(m); werr != nil {
			_ = os.RemoveAll(taskDir(a.dir, task))
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		return rs, provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	if err := writeMeta(m); err != nil {
		return rs, provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeUnavailable}, nil
	}
	return rs, provider.SendResult{Status: provider.Sent, ExternalID: task + ":1:u"}, nil
}

// Send continues a task in its own conversation: the next brief, then the helper types the turn's prompt there.
// Everything from finding the conversation to recording the turn happens under the pool lock.
func (p *Provider) Send(ctx context.Context, credential string, session provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	if len(text) > briefMax {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeBadResponse, Cause: "message too long"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.open(ctx, credential)
	if err != nil {
		return provider.SendResult{}, err
	}
	task := session.ExternalID
	if _, err := readMeta(a.dir, task); err != nil {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	now := p.now()
	n := 0
	err = p.pool.With(ctx, func(tx *PoolTx) error {
		b, ok := tx.Task(a.dir, task)
		if !ok {
			return &provider.Error{Code: provider.CodeNotFound, Cause: causeConvLost}
		}
		// Guard 3: only under the account and in the connected folder the task was started in.
		if err := checkTaskAccount(b, a.alias, a.mount); err != nil {
			return err
		}
		// Guard 1: the task must still own its conversation (a later task may have been given it once its
		// reservation ended, or the pool forgot it): a follow-up never goes into another task's conversation.
		conv, ok := tx.Owned(a.dir, task)
		if !ok {
			return &provider.Error{Code: provider.CodeNotFound, Cause: causeConvReused}
		}
		// Guard 2: not while the conversation is working or waits on a confirmation.
		st, err := p.run(ctx, commandTimeout, "conv-status", "--conv-id", conv)
		if err != nil {
			return err
		}
		if err := liveRefusal(st); err != nil {
			if st.ConvFound != nil && !*st.ConvFound {
				tx.Forget(conv)
			}
			return err
		}
		n = b.Turns + 1
		// Every sender of this task holds the lock until its turn is recorded, so a brief-<n>.md already there is
		// one a sender left when it died before recording it: it never went, and is replaced.
		if err := writePrivate(briefPath(a.dir, task, n), []byte(text+"\n")); err != nil {
			n = 0
			return &provider.Error{Code: provider.CodeUnavailable, Cause: "brief"}
		}
		res, err := p.run(ctx, dispatchTimeout, "continue-conv", "--conv-id", conv, "--mount-dir", a.mount,
			"--prompt", turnPrompt(a.dir, a.mount, task, n))
		b.Turns, b.AtMs = n, now.UnixMilli()
		b.Live, b.LastError, b.CheckedMs = "running", "", now.UnixMilli()
		// A turn whose outcome is unknown is recorded (a later read shows the answer if it went) and never sent
		// again on its own.
		if err != nil {
			tx.SetTask(a.dir, task, b)
			recordTurn(a.dir, task, n, now)
			return fmt.Errorf("%w: %v", errSendUnknown, err)
		}
		if err := refusal(res); err != nil {
			if sendUnknown(err) {
				tx.SetTask(a.dir, task, b)
				recordTurn(a.dir, task, n, now)
			}
			return err
		}
		if !res.Continued {
			return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true, Cause: "not continued"}
		}
		if _, err := tx.Bind(conv, a.mount, a.alias, task); err != nil {
			return err
		}
		tx.SetTask(a.dir, task, b)
		recordTurn(a.dir, task, n, now)
		return nil
	})
	if err != nil && !sendUnknown(err) {
		if n > 0 {
			_ = os.Remove(briefPath(a.dir, task, n))
		}
		return provider.SendResult{}, err
	}
	if err != nil {
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: task + ":" + strconv.Itoa(n) + ":u"}, nil
}

// recordTurn adds turn n to the task's own record (what reads list), under the pool lock like every change of it.
func recordTurn(dir, task string, n int, now time.Time) {
	m, err := readMeta(dir, task)
	if err != nil {
		return
	}
	m.Turns = append(m.Turns, taskTurn{N: n, AtMs: now.UnixMilli()})
	_ = writeMeta(m)
}

// TurnState reads the task's conversation live, under the pool lock (the helper never reads the sidebar while
// another call types): running, waiting on a confirmation in Gemini.app, or stopped early (idle without its DONE).
// A task that no longer owns a conversation has lost it.
func (p *Provider) TurnState(ctx context.Context, credential string, session provider.SessionRef) (provider.TurnState, error) {
	cred, alias, err := p.readAccount(ctx, credential)
	if err != nil {
		return provider.TurnState{}, err
	}
	if p.opts.Helper == nil {
		return provider.TurnState{}, unavailable(causeNoHelper)
	}
	m, err := readMeta(cred.Dir, session.ExternalID)
	if err != nil || m.Alias != alias {
		return provider.TurnState{}, &provider.Error{Code: provider.CodeNotFound}
	}
	last := m.Turns[len(m.Turns)-1]
	if _, done, _ := readResult(m.Dir, m.Task, last.N); done {
		return provider.TurnState{}, nil
	}
	var ts provider.TurnState
	err = p.pool.With(ctx, func(tx *PoolTx) error {
		conv, ok := tx.Owned(m.Dir, m.Task)
		if !ok {
			ts = provider.TurnState{LastTurnError: TurnConversationLost}
			tx.NoteLive(m.Dir, m.Task, "idle", TurnConversationLost)
			return nil
		}
		st, err := p.run(ctx, commandTimeout, "conv-status", "--conv-id", conv)
		if err != nil {
			return err
		}
		ts = turnStateOf(st, false)
		noteTurn(tx, m.Dir, m.Task, ts)
		return nil
	})
	return ts, err
}

// turnStateOf is a conv-status result as a turn state, done saying whether the newest turn wrote its DONE.
func turnStateOf(st HelperResult, done bool) provider.TurnState {
	switch {
	case st.ConvFound != nil && !*st.ConvFound:
		return provider.TurnState{LastTurnError: TurnConversationLost}
	case st.NeedsAttention:
		return provider.TurnState{WaitingForUser: true}
	case st.InProgress:
		return provider.TurnState{Running: true}
	case !done:
		return provider.TurnState{LastTurnError: TurnStoppedEarly}
	}
	return provider.TurnState{}
}

// Interrupt stops the task's conversation (the helper presses its stop button with the window hidden), only while
// the task still owns it and under the pool lock: never another task's turn.
func (p *Provider) Interrupt(ctx context.Context, credential string, session provider.SessionRef) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.open(ctx, credential)
	if err != nil {
		return err
	}
	task := session.ExternalID
	if _, err := readMeta(a.dir, task); err != nil {
		return &provider.Error{Code: provider.CodeNotFound}
	}
	return p.pool.With(ctx, func(tx *PoolTx) error {
		b, ok := tx.Task(a.dir, task)
		if !ok {
			return &provider.Error{Code: provider.CodeNotFound, Cause: causeConvLost}
		}
		if err := checkTaskAccount(b, a.alias, a.mount); err != nil {
			return err
		}
		conv, ok := tx.Owned(a.dir, task)
		if !ok {
			return &provider.Error{Code: provider.CodeNotFound, Cause: causeConvReused}
		}
		res, err := p.run(ctx, commandTimeout, "stop-conv", "--conv-id", conv)
		if err != nil {
			return err
		}
		if err := refusal(res); err != nil {
			return err
		}
		tx.Done(conv, task, "stopped")
		return nil
	})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// String is for logs.
func (a account) String() string { return fmt.Sprintf("%s (%s)", a.dir, a.alias) }
