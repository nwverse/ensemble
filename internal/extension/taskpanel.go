package extension

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/store"
)

// The task panel: work the Persona assistant hands an Ensemble account (club_agent_start, club_agent_send) shows in
// Persona's to-do list like a coding Agent's, through the hub's generic external-run binding
// (PUT /api/v1/todos/{id}/external-run, scope todos.write, nwverse/persona#16160). Each dispatch is one run on a
// to-do (the one the assistant named with todo_id, else one made for the session and reused while it is open). The
// run's status and one line of summary follow the session:
//
//	启动中  running   sent, no answer yet
//	工作中  running   the agent is answering (the summary is its latest line)
//	等确认  waiting   a confirmation card, a permission card or choices at the end of its answer wait for the owner
//	启动失败 failed    the send failed, or nothing came back in time
//	已停止  cancelled the account stopped: allowance used up, signed out, computer offline, paused
//	完成    done      it answered and went quiet
//
// A terminal run is final (the hub's contract); the next dispatch to the same session links a new run. So is closing
// the to-do: a run whose to-do was closed under it ends there, and only work handed over since makes a new to-do.

// panelSource is the external-run source slug.
const panelSource = "ensemble"

const (
	runRunning   = "running"
	runWaiting   = "waiting"
	runDone      = "done"
	runFailed    = "failed"
	runCancelled = "cancelled"
)

var (
	// panelStartTimeout is how long a dispatch may go without any answer before it counts as failed to start.
	panelStartTimeout = 20 * time.Minute
	// panelQuiet is how long an answer must stay unchanged, for a provider that does not say when a turn ends,
	// before the run counts as done.
	panelQuiet = 3 * time.Minute
	// panelEvery is how often the runs are looked at besides the club's changes.
	panelEvery = 30 * time.Second
	// panelSummaryChars caps the summary line.
	panelSummaryChars = 120
	// panelKeepTerminal is how long a finished run is remembered (so a late change does not relink it).
	panelKeepTerminal = 24 * time.Hour
)

// todoAPI is the part of the hub's HTTP API the panel uses (ext.HubHTTPClient).
type todoAPI interface {
	CreateTodo(ctx context.Context, req ext.CreateTodoRequest) (ext.Todo, error)
	PutTodoExternalRun(ctx context.Context, todoID string, run wire.TodoEventExternalRun) (ext.TodoExternalRunResult, error)
	DeleteTodoExternalRun(ctx context.Context, todoID string) (ext.TodoExternalRunResult, error)
}

// panelRun is one dispatch followed on the panel.
type panelRun struct {
	SessionKey string `json:"session_key"`
	AccountID  string `json:"account_id"`
	Provider   string `json:"provider"`
	Title      string `json:"title"`
	TodoID     string `json:"todo_id"`
	RunID      string `json:"run_id"`
	ClientID   string `json:"client_id,omitempty"`
	StartedMs  int64  `json:"started_ms"`
	// What was last reported (and when), so only a change is told.
	Status     string `json:"status,omitempty"`
	Summary    string `json:"summary,omitempty"`
	ReportedMs int64  `json:"reported_ms,omitempty"`
	// The newest answer seen since the dispatch, and when it last changed.
	LastAnswer   string `json:"last_answer,omitempty"`
	LastChangeMs int64  `json:"last_change_ms,omitempty"`
	// Linked: the run is on the to-do (a failed link is tried again).
	Linked bool `json:"linked,omitempty"`
	// NewWork: work was handed over that no open to-do is known to have taken yet. Finding the to-do closed then means
	// a new one; without it the owner closed the run's own to-do.
	NewWork bool `json:"new_work,omitempty"`
	// Closed: the owner closed (or deleted) the to-do under the run, which is no longer followed.
	Closed bool `json:"closed,omitempty"`

	making bool // dispatch is making the to-do: not looked at until it has
}

// renew makes r a run the hub has not seen: a run id stays bound to the to-do it was first linked to, even closed.
func (r *panelRun) renew(nowMs int64) {
	id := panelRunID(r.SessionKey, nowMs)
	if id == r.RunID {
		id = panelRunID(r.SessionKey, nowMs+1)
	}
	r.RunID, r.Status, r.Summary, r.ReportedMs, r.Linked, r.Closed = id, "", "", 0, false, false
}

func panelRunID(sessionKey string, ms int64) string { return fmt.Sprintf("%s@%d", sessionKey, ms) }

func (r *panelRun) terminal() bool {
	if r.Closed {
		return true
	}
	switch r.Status {
	case runDone, runFailed, runCancelled:
		return r.Linked
	}
	return false
}

// taskPanel keeps the runs and reports them.
type taskPanel struct {
	club    *core.Club
	browser browser.Driver
	api     func() todoAPI // nil result: not granted (no todos.write) or no hub yet
	path    string         // where the runs are kept ("" in memory)
	now     func() time.Time
	log     *slog.Logger

	mu       sync.Mutex
	runs     map[string]*panelRun // by session key: the latest run of each session
	disabled string               // why the hub refused for good (todos_v2 off, no scope)
	kick     chan struct{}
	evalMu   sync.Mutex
}

func newTaskPanel(club *core.Club, drv browser.Driver, api func() todoAPI, path string) *taskPanel {
	p := &taskPanel{club: club, browser: drv, api: api, path: path, now: club.Now, log: slog.Default(),
		runs: map[string]*panelRun{}, kick: make(chan struct{}, 1)}
	p.load()
	return p
}

// setPath sets where the runs are kept and reads the ones kept there (once, before run).
func (p *taskPanel) setPath(path string) {
	p.mu.Lock()
	p.path = path
	p.mu.Unlock()
	p.load()
}

func (p *taskPanel) load() {
	if p.path == "" {
		return
	}
	b, err := os.ReadFile(p.path)
	if err != nil {
		return
	}
	var runs map[string]*panelRun
	if json.Unmarshal(b, &runs) == nil && runs != nil {
		p.mu.Lock()
		for k, r := range runs {
			if _, ok := p.runs[k]; !ok {
				p.runs[k] = r
			}
		}
		p.mu.Unlock()
	}
}

// saveLocked writes the runs. p.mu is held.
func (p *taskPanel) saveLocked() {
	if p.path == "" {
		return
	}
	b, err := json.Marshal(p.runs)
	if err != nil {
		return
	}
	tmp := p.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, p.path)
	}
}

// dispatch records work handed to sessionKey (clientID is the send's outbox row; todoID, if any, the to-do the
// assistant named) and reports it at once.
func (p *taskPanel) dispatch(ctx context.Context, sessionKey, clientID, todoID, text string) {
	if p == nil || sessionKey == "" || p.api() == nil {
		return // nowhere to report to (no hub access or todos.write not granted): nothing is kept either
	}
	p.mu.Lock()
	off := p.disabled != ""
	p.mu.Unlock()
	if off {
		return
	}
	space, err := p.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return
	}
	sess, ok, err := space.Session(ctx, sessionKey)
	if err != nil || !ok {
		return
	}
	now := p.now().UnixMilli()
	p.mu.Lock()
	prev := p.runs[sessionKey]
	run := &panelRun{SessionKey: sessionKey, AccountID: sess.AccountID, Provider: sess.Provider, Title: sess.Title,
		ClientID: clientID, StartedMs: now, LastChangeMs: now}
	switch {
	case prev != nil && !prev.terminal() && (todoID == "" || todoID == prev.TodoID):
		// More work for a run that is still going: the same run follows the new message.
		prev.ClientID, prev.StartedMs, prev.LastChangeMs, prev.LastAnswer = clientID, now, now, ""
		prev.NewWork = true
		p.saveLocked()
		p.mu.Unlock()
		p.poke()
		return
	case todoID != "":
		run.TodoID, run.NewWork = todoID, true
	case prev != nil:
		// The session's to-do, while it is open (a closed one is replaced when linking).
		run.TodoID, run.NewWork = prev.TodoID, true
	}
	run.RunID = panelRunID(sessionKey, now)
	run.making = run.TodoID == ""
	p.runs[sessionKey] = run
	p.saveLocked()
	mine := *run // run belongs to the map (and its lock) from here
	p.mu.Unlock()
	if mine.TodoID == "" {
		p.ensureTodo(ctx, &mine, text)
		p.mu.Lock()
		run.making = false
		p.mu.Unlock()
	}
	p.poke()
}

func (p *taskPanel) poke() {
	if p == nil {
		return
	}
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// run looks at the runs on the club's changes (poke) and every panelEvery until ctx ends, then closes done.
func (p *taskPanel) run(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(panelEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.kick:
		case <-t.C:
		}
		p.evaluateAll(ctx)
	}
}

func (p *taskPanel) evaluateAll(ctx context.Context) {
	p.evalMu.Lock()
	defer p.evalMu.Unlock()
	p.mu.Lock()
	if p.disabled != "" {
		p.mu.Unlock()
		return
	}
	var keys []string
	now := p.now()
	for k, r := range p.runs {
		if r.terminal() {
			if now.Sub(time.UnixMilli(r.ReportedMs)) > panelKeepTerminal {
				delete(p.runs, k)
			}
			continue
		}
		keys = append(keys, k)
	}
	p.mu.Unlock()
	space, err := p.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return
	}
	for _, k := range keys {
		if ctx.Err() != nil {
			return
		}
		p.evaluate(ctx, space, k)
	}
	if len(keys) == 0 || ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	p.saveLocked()
	p.mu.Unlock()
}

// evaluate works out run k's status and reports it when it changed.
func (p *taskPanel) evaluate(ctx context.Context, space *core.Space, k string) {
	p.mu.Lock()
	r := p.runs[k]
	if r == nil || r.making {
		p.mu.Unlock()
		return
	}
	cur := *r
	p.mu.Unlock()
	status, summary := p.state(ctx, space, &cur)
	if cur.TodoID == "" {
		p.ensureTodo(ctx, &cur, "")
		if cur.TodoID == "" {
			p.store(k, cur)
			return
		}
	}
	if cur.Linked && !cur.NewWork && status == cur.Status && summary == cur.Summary {
		p.store(k, cur)
		return
	}
	if p.report(ctx, &cur, status, summary) {
		cur.Status, cur.Summary, cur.Linked = status, summary, true
	}
	p.store(k, cur)
}

// store puts back what evaluate worked out, unless a newer dispatch replaced the run meanwhile.
func (p *taskPanel) store(k string, r panelRun) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur := p.runs[k]; cur != nil && cur.RunID == r.RunID {
		if cur.StartedMs != r.StartedMs || cur.ClientID != r.ClientID { // the run took more work meanwhile: keep its new start
			r.ClientID, r.StartedMs, r.LastChangeMs, r.LastAnswer = cur.ClientID, cur.StartedMs, cur.LastChangeMs, cur.LastAnswer
			r.NewWork = true
			if r.terminal() { // it ended without that work, which goes on as a run of its own
				r.renew(p.now().UnixMilli())
				p.poke()
			}
		}
		*cur = r
	}
}

// state is how run r stands now. It updates r's answer tracking.
func (p *taskPanel) state(ctx context.Context, space *core.Space, r *panelRun) (string, string) {
	now := p.now().UnixMilli()
	label := providerName("zh", r.Provider)
	if stop := p.stopReason(ctx, space, r.AccountID); stop != "" {
		return runCancelled, "已停止：" + stop
	}
	sess, ok, err := space.Session(ctx, r.SessionKey)
	if err != nil {
		return orText(r.Status, runRunning), orText(r.Summary, "启动中：已发给 "+label)
	}
	if !ok {
		return runCancelled, "已停止：会话已不在了"
	}
	if r.ClientID != "" {
		if o, found, err := space.Store().Outbox(ctx, r.ClientID); err == nil && found {
			switch o.Status {
			case protocol.LocalFailed:
				if o.LastError == core.CodeUnconfirmedSettled {
					return runFailed, "启动失败：发出后一直无法确认送达"
				}
				return runFailed, "启动失败：" + p.failWords(ctx, space, r.AccountID, o.LastError)
			case protocol.LocalPending, protocol.LocalClaimed:
				return runRunning, "启动中：正在发给 " + label
			}
		}
	}
	answer, user := p.latest(ctx, space, r.SessionKey, r.StartedMs)
	if answer != r.LastAnswer {
		r.LastAnswer, r.LastChangeMs = answer, now
	}
	// Waiting for the owner: a card on the page, or choices at the end of the latest answer with nothing said since.
	if sess.Status == protocol.SessionStatusWaiting {
		return runWaiting, "等你确认：" + orText(strings.TrimSpace(sess.PendingActionSummary), firstLine(answer), label+" 在等你确认")
	}
	// Stopped before it was done, without failing or asking anything: the owner decides whether it goes on, so the
	// run waits on them rather than counting as done.
	if sess.LastTurnError == protocol.TurnStoppedEarly && !user {
		return runWaiting, "等你决定：" + label + " 没做完就停下了，回复「继续」可让它接着做"
	}
	if answer != "" && !user {
		if opts := parseOptions(answer); len(opts) > 0 {
			labels := make([]string, 0, len(opts))
			for _, o := range opts {
				labels = append(labels, o.Label)
			}
			return runWaiting, "等你确认：" + strings.Join(labels, " / ")
		}
	}
	if answer == "" {
		if sess.Status == protocol.SessionStatusRunning {
			return runRunning, "工作中：" + label + " 已开始处理"
		}
		if now-r.StartedMs > panelStartTimeout.Milliseconds() {
			return runFailed, fmt.Sprintf("启动失败：发出后 %d 分钟没有回应", int(panelStartTimeout.Minutes()))
		}
		return runRunning, "启动中：已发给 " + label + "，等它接手"
	}
	switch {
	case sess.Status == protocol.SessionStatusRunning:
		return runRunning, "工作中：" + lastLine(answer)
	case sess.Status == protocol.SessionStatusIdle, now-r.LastChangeMs >= panelQuiet.Milliseconds():
		return runDone, "完成：" + firstLine(answer)
	}
	return runRunning, "工作中：" + lastLine(answer)
}

// latest is the newest answer in key since sinceMs (its text) and whether the owner said something after it.
func (p *taskPanel) latest(ctx context.Context, space *core.Space, key string, sinceMs int64) (string, bool) {
	msgs, _, err := space.Store().Messages(ctx, key, 40, nil)
	if err != nil {
		return "", false
	}
	var answer string
	var answerAt int64 = -1
	user := false
	for _, m := range msgs {
		if m.CreateTimeMs < sinceMs-5_000 {
			continue
		}
		text := strings.TrimSpace(store.BlocksText(m.Blocks))
		if text == "" {
			continue
		}
		switch m.Role {
		case protocol.RoleAssistant:
			if m.CreateTimeMs >= answerAt {
				answer, answerAt, user = text, m.CreateTimeMs, false
			}
		case protocol.RoleUser:
			if answerAt >= 0 && m.CreateTimeMs > answerAt {
				user = true
			}
		}
	}
	return answer, user
}

// stopReason is why the account cannot go on ("" when it can): paused, allowance used up, signed out, computer
// offline.
func (p *taskPanel) stopReason(ctx context.Context, space *core.Space, accountID string) string {
	acct, err := space.Account(ctx, accountID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return ""
		}
		var pe *protocol.Error
		if errors.As(err, &pe) && pe.Reason == protocol.ReasonAccountNotFound {
			return "账号已移除"
		}
		return ""
	}
	switch {
	case acct.Status == protocol.AccountPaused:
		return "账号已暂停"
	case acct.Quota != nil && acct.Quota.State == protocol.QuotaExhausted:
		return "额度用尽"
	case acct.LastError == provider.CodeAuthFailed:
		return "登录过期，需要重新登录"
	case acct.LastError == provider.CodeHumanCheck:
		return "要先过一次人机验证"
	case acct.LastError == provider.CodeDriveAccess:
		return "要先允许 AI Studio 访问 Google Drive"
	case acct.LastError != "":
		if _, isBrowser := browserProviderLabel(acct.Provider); isBrowser && p.browser != nil {
			if w := newPlacer(space, p.browser).of(ctx, acct, acct.LastError); w.Offline {
				if w.Machine != "" {
					return "电脑离线（" + w.Machine + "）"
				}
				return "电脑离线"
			}
		}
	}
	return ""
}

// failWords is a send's failure code in a few words.
func (p *taskPanel) failWords(ctx context.Context, space *core.Space, accountID, code string) string {
	if code == "" {
		return "没有发出去"
	}
	acct, err := space.Account(ctx, accountID)
	if err != nil {
		acct = protocol.Account{AccountID: accountID}
	}
	if pr, ok := problemOf("zh", code, newPlacer(space, p.browser).of(ctx, acct, code)); ok && providerCode(code) {
		return orText(strings.TrimSuffix(pr.Short, "。"), strings.TrimSuffix(pr.What, "。"))
	}
	return code
}

// ensureTodo makes the run's to-do when it has none (best effort: retried on the next look).
func (p *taskPanel) ensureTodo(ctx context.Context, r *panelRun, text string) {
	api := p.api()
	if api == nil || r.TodoID != "" {
		return
	}
	title := providerName("zh", r.Provider) + "：" + clipRunes(orText(strings.TrimSpace(r.Title), "新会话"), 60)
	notes := "Ensemble 派活（" + r.SessionKey + "）"
	if t := strings.TrimSpace(text); t != "" {
		notes += "\n\n" + clipRunes(t, 400)
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	todo, err := api.CreateTodo(cctx, ext.CreateTodoRequest{Title: title, Notes: notes})
	if err != nil {
		p.refused(err)
		p.log.Warn("task panel: to-do not made", "err", err)
		return
	}
	r.TodoID, r.NewWork = todo.ID, false
	p.mu.Lock()
	if cur := p.runs[r.SessionKey]; cur != nil && cur.RunID == r.RunID {
		cur.TodoID, cur.NewWork = todo.ID, false
		p.saveLocked()
	}
	p.mu.Unlock()
}

// renewRun gives r a new run id, on todoID ("" to have one made), here and in the kept runs. False when a newer
// dispatch replaced the run meanwhile.
func (p *taskPanel) renewRun(r *panelRun, todoID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur := p.runs[r.SessionKey]
	if cur == nil || cur.RunID != r.RunID {
		return false
	}
	now := p.now().UnixMilli()
	r.renew(now)
	cur.renew(now)
	r.TodoID, cur.TodoID = todoID, todoID
	p.saveLocked()
	return true
}

// report links or updates the run on its to-do. A to-do with another run linked has it unlinked first (the
// session's earlier run, ended). A closed to-do is replaced by a new one when there is new work for it; else the
// owner closed it on this run, which ends there.
func (p *taskPanel) report(ctx context.Context, r *panelRun, status, summary string) bool {
	api := p.api()
	if api == nil {
		return false
	}
	at := p.now().UTC().Truncate(time.Millisecond)
	if last := time.UnixMilli(r.ReportedMs).UTC(); r.ReportedMs > 0 && !at.After(last) {
		at = last.Add(time.Millisecond)
	}
	run := wire.TodoEventExternalRun{Source: panelSource, RunID: wire.TodoEventExternalRunID(r.RunID),
		Status: wire.TodoEventExternalRunStatus(status), Summary: clipRunes(summary, panelSummaryChars), UpdatedAt: at}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	unlinked := false
	for attempt := 0; attempt < 3; attempt++ {
		_, err := api.PutTodoExternalRun(cctx, r.TodoID, run)
		if err == nil {
			r.ReportedMs, r.NewWork = at.UnixMilli(), false
			return true
		}
		code := hubCode(err)
		switch code {
		case "external_run_linked", "external_run_terminal", "external_run_stale":
			r.NewWork = false // the to-do is open: the hub looks at that first
		}
		switch code {
		case "external_run_linked":
			if unlinked { // not this to-do's earlier run then: another to-do holds this run id
				if !p.renewRun(r, r.TodoID) {
					return false
				}
				run.RunID = wire.TodoEventExternalRunID(r.RunID)
				continue
			}
			if _, derr := api.DeleteTodoExternalRun(cctx, r.TodoID); derr != nil {
				p.log.Warn("task panel: old run not unlinked", "err", derr)
				return false
			}
			unlinked = true
			continue
		case "todo_closed", "todo_not_found", "not_found":
			if !r.NewWork {
				r.Closed, r.ReportedMs = true, at.UnixMilli()
				return false
			}
			if !p.renewRun(r, "") {
				return false
			}
			p.ensureTodo(ctx, r, "")
			if r.TodoID == "" {
				return false
			}
			run.RunID = wire.TodoEventExternalRunID(r.RunID)
			continue
		case "external_run_terminal":
			return true // already final as told
		case "external_run_stale":
			at = at.Add(time.Second)
			run.UpdatedAt = at
			continue
		}
		p.refused(err)
		p.log.Warn("task panel: run not reported", "err", err)
		return false
	}
	return false
}

// refused turns the panel off for good when the hub says it never will (no todos_v2, no scope).
func (p *taskPanel) refused(err error) {
	var he *ext.HubHTTPError
	if !errors.As(err, &he) {
		return
	}
	why := ""
	switch {
	case he.Code == "todos_v2_required":
		why = "todos_v2 is off on this hub"
	case he.StatusCode == http.StatusForbidden || he.StatusCode == http.StatusUnauthorized:
		why = "todos.write not granted"
	}
	if why == "" {
		return
	}
	p.mu.Lock()
	if p.disabled == "" {
		p.log.Warn("task panel off", "why", why)
	}
	p.disabled = why
	p.mu.Unlock()
}

func hubCode(err error) string {
	var he *ext.HubHTTPError
	if errors.As(err, &he) {
		return he.Code
	}
	return ""
}

// hubTodoAPI is the HTTP client for the hub URL and token the hub gave this run, when it granted todos.write.
func hubTodoAPI(api func() hubAPI, scopes func() []string) func() todoAPI {
	var mu sync.Mutex
	var cached *ext.HubHTTPClient
	var key string
	return func() todoAPI {
		a := api()
		if a.URL == "" || a.Token == "" || !hasScope(scopes(), "todos.write") {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if cached == nil || key != a.URL+"\x00"+a.Token {
			c, err := ext.NewHubHTTPClient(a.URL, a.Token, ext.WithHTTPClient(&http.Client{Timeout: 20 * time.Second}))
			if err != nil {
				return nil
			}
			cached, key = c, a.URL+"\x00"+a.Token
		}
		return cached
	}
}

func hasScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want || s == "hub_api" {
			return true
		}
	}
	return false
}

func panelStatePath(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "task-panel.json")
}

func orText(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return clipRunes(l, panelSummaryChars)
		}
	}
	return ""
}

func lastLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return clipRunes(l, panelSummaryChars)
		}
	}
	return ""
}
