package extension

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

// fakeTodos is the hub's to-do API as the panel uses it, with the hub's external-run rules that matter here.
type fakeTodos struct {
	mu      sync.Mutex
	todos   map[string]*wire.TodoEventExternalRun // by to-do id; nil value: none linked
	closed  map[string]bool
	created []ext.CreateTodoRequest
	puts    []wire.TodoEventExternalRun
	deletes int
	v2Off   bool

	putDown, deleteDown bool   // the hub answers those calls with a 502
	onCreate, onPut     func() // run once, before the next such call is answered
}

// hook runs *fn once, outside f.mu: what happens elsewhere while a call is on its way.
func (f *fakeTodos) hook(fn *func()) {
	f.mu.Lock()
	h := *fn
	*fn = nil
	f.mu.Unlock()
	if h != nil {
		h()
	}
}

func newFakeTodos() *fakeTodos {
	return &fakeTodos{todos: map[string]*wire.TodoEventExternalRun{}, closed: map[string]bool{}}
}

func (f *fakeTodos) CreateTodo(_ context.Context, req ext.CreateTodoRequest) (ext.Todo, error) {
	f.hook(&f.onCreate)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, req)
	id := fmt.Sprintf("todo_%d", len(f.created))
	f.todos[id] = nil
	return ext.Todo{ID: id, Title: req.Title}, nil
}

func (f *fakeTodos) PutTodoExternalRun(_ context.Context, id string, run wire.TodoEventExternalRun) (ext.TodoExternalRunResult, error) {
	f.hook(&f.onPut)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.putDown {
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 502, Code: "bad_gateway"}
	}
	if f.v2Off {
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 409, Code: "todos_v2_required"}
	}
	cur, ok := f.todos[id]
	switch {
	case !ok:
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 404, Code: "not_found"}
	case f.closed[id]:
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 409, Code: "todo_closed"}
	case cur != nil && cur.RunID != run.RunID:
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 409, Code: "external_run_linked"}
	case f.boundElsewhere(id, run.RunID):
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 409, Code: "external_run_linked"}
	case cur != nil && !run.UpdatedAt.After(cur.UpdatedAt):
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 409, Code: "external_run_stale"}
	case cur != nil && (cur.Status == runDone || cur.Status == runFailed || cur.Status == runCancelled):
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 409, Code: "external_run_terminal"}
	}
	r := run
	f.todos[id] = &r
	f.puts = append(f.puts, run)
	return ext.TodoExternalRunResult{Todo: ext.Todo{ID: id}, Changed: true}, nil
}

// boundElsewhere: a run belongs to one to-do, and a closed to-do keeps its run (the hub's unique index covers both).
func (f *fakeTodos) boundElsewhere(id string, runID wire.TodoEventExternalRunID) bool {
	for other, r := range f.todos {
		if other != id && r != nil && r.RunID == runID {
			return true
		}
	}
	return false
}

func (f *fakeTodos) close(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed[id] = true
}

func (f *fakeTodos) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeTodos) DeleteTodoExternalRun(_ context.Context, id string) (ext.TodoExternalRunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteDown {
		return ext.TodoExternalRunResult{}, &ext.HubHTTPError{StatusCode: 502, Code: "bad_gateway"}
	}
	f.todos[id] = nil
	f.deletes++
	return ext.TodoExternalRunResult{Todo: ext.Todo{ID: id}, Changed: true}, nil
}

func (f *fakeTodos) run(id string) wire.TodoEventExternalRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.todos[id]; r != nil {
		return *r
	}
	return wire.TodoEventExternalRun{}
}

type panelFixture struct {
	club  *core.Club
	space *core.Space
	panel *taskPanel
	hub   *fakeTodos
	main  string
	now   time.Time
	mu    sync.Mutex
}

func (fx *panelFixture) clock() time.Time {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.now = fx.now.Add(time.Millisecond)
	return fx.now
}

func (fx *panelFixture) advance(d time.Duration) {
	fx.mu.Lock()
	fx.now = fx.now.Add(d)
	fx.mu.Unlock()
}

func newPanelFixture(t *testing.T) *panelFixture {
	t.Helper()
	fx := &panelFixture{now: time.UnixMilli(1_800_000_000_000), hub: newFakeTodos()}
	e := echo.New()
	e.Now = fx.clock
	fx.club = core.New(core.Options{Registry: provider.NewRegistry(e), FollowUps: []time.Duration{}, WatchLimit: -1, Now: fx.clock})
	t.Cleanup(fx.club.Close)
	ctx := context.Background()
	space, err := fx.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	fx.space = space
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: demoCredential})
	if err != nil {
		t.Fatal(err)
	}
	fx.main = core.SessionKey(echo.Name, acct.AccountID, "main")
	fx.panel = newTaskPanel(fx.club, nil, func() todoAPI { return fx.hub }, "")
	fx.panel.now = fx.clock
	return fx
}

// send sends text into the main session as a dispatch and looks at the runs.
func (fx *panelFixture) send(t *testing.T, n int, text, todoID string) {
	t.Helper()
	ctx := context.Background()
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
	if _, err := fx.space.Send(ctx, protocol.SendParams{SessionKey: fx.main, ClientID: id, Text: text}); err != nil {
		t.Fatal(err)
	}
	fx.panel.dispatch(ctx, fx.main, id, todoID, text)
	fx.panel.evaluateAll(ctx)
}

func (fx *panelFixture) look() { fx.panel.evaluateAll(context.Background()) }

func TestTaskPanelWorkingThenDone(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "查一下明天的天气", "")
	if len(fx.hub.created) != 1 || !strings.HasPrefix(fx.hub.created[0].Title, "演示账号：") && !strings.Contains(fx.hub.created[0].Title, "：") {
		t.Fatalf("to-do made: %+v", fx.hub.created)
	}
	r := fx.hub.run("todo_1")
	if r.Source != panelSource || r.Status != runRunning || !strings.HasPrefix(r.Summary, "工作中：") {
		t.Fatalf("after the answer: %+v", r)
	}
	fx.advance(panelQuiet + time.Second)
	fx.look()
	if r := fx.hub.run("todo_1"); r.Status != runDone || !strings.HasPrefix(r.Summary, "完成：echo: 查一下明天的天气") {
		t.Fatalf("after quiet: %+v", r)
	}
	// The next dispatch to the same session is a new run on the same to-do (the ended one unlinked first).
	fx.send(t, 2, "再查后天", "")
	r2 := fx.hub.run("todo_1")
	if r2.RunID == r.RunID || r2.Status != runRunning || fx.hub.deletes != 1 || len(fx.hub.created) != 1 {
		t.Fatalf("second run: %+v deletes=%d created=%d", r2, fx.hub.deletes, len(fx.hub.created))
	}
}

func TestTaskPanelStartingAndFailedToStart(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "丢了 "+echo.MarkLost, "")
	if r := fx.hub.run("todo_1"); r.Status != runRunning || !strings.HasPrefix(r.Summary, "启动中：") {
		t.Fatalf("no answer yet: %+v", r)
	}
	fx.advance(panelStartTimeout + time.Minute)
	fx.look()
	if r := fx.hub.run("todo_1"); r.Status != runFailed || !strings.HasPrefix(r.Summary, "启动失败：") {
		t.Fatalf("no answer in time: %+v", r)
	}
	fx.send(t, 2, "坏了 "+echo.MarkFail, "")
	if r := fx.hub.run("todo_1"); r.Status != runFailed || !strings.HasPrefix(r.Summary, "启动失败：") {
		t.Fatalf("failed send: %+v", r)
	}
}

func TestTaskPanelWaitsForChoices(t *testing.T) {
	fx := newPanelFixture(t)
	fx.hub.todos["todo_given"] = nil
	fx.send(t, 1, "你想怎么做？\nA：继续\nB：停下", "todo_given")
	if len(fx.hub.created) != 0 {
		t.Fatalf("made a to-do although one was given: %+v", fx.hub.created)
	}
	if r := fx.hub.run("todo_given"); r.Status != runWaiting || !strings.Contains(r.Summary, "等你确认：A：继续 / B：停下") {
		t.Fatalf("choices: %+v", r)
	}
}

func TestTaskPanelStoppedWithReason(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "开始", "")
	sess, _, _ := fx.space.Session(context.Background(), fx.main)
	_ = fx.space.Store().UpdateAccount(context.Background(), sess.AccountID, storeStatus(protocol.AccountError, provider.CodeAuthFailed), 1)
	fx.look()
	if r := fx.hub.run("todo_1"); r.Status != runCancelled || r.Summary != "已停止：登录过期，需要重新登录" {
		t.Fatalf("signed out: %+v", r)
	}
}

func TestTaskPanelClosedTodoGetsANewOne(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "一", "")
	fx.advance(panelQuiet + time.Second)
	fx.look()
	fx.hub.close("todo_1")
	fx.send(t, 2, "二", "")
	if len(fx.hub.created) != 2 || fx.hub.run("todo_2").Status != runRunning {
		t.Fatalf("closed to-do: created=%d run=%+v", len(fx.hub.created), fx.hub.run("todo_2"))
	}
}

// finish lets the session go quiet, then looks at the runs a few times more.
func (fx *panelFixture) finish() {
	fx.advance(panelQuiet + time.Second)
	for range 3 {
		fx.look()
		fx.advance(panelEvery)
	}
}

func (fx *panelFixture) wantTodos(t *testing.T, n int) {
	t.Helper()
	if len(fx.hub.created) != n {
		t.Fatalf("to-dos made: %d, want %d", len(fx.hub.created), n)
	}
}

// The owner closes the to-do while the session still works: the run ends there, also after a restart. Only new work
// makes the next to-do, one, with a run of its own.
func TestTaskPanelClosedWhileWorkingStaysClosed(t *testing.T) {
	fx := newPanelFixture(t)
	fx.panel.setPath(filepath.Join(t.TempDir(), "task-panel.json"))
	fx.send(t, 1, "一", "")
	first := fx.hub.run("todo_1")
	fx.hub.close("todo_1")
	fx.finish()
	fx.wantTodos(t, 1)

	restarted := newTaskPanel(fx.club, nil, func() todoAPI { return fx.hub }, fx.panel.path)
	restarted.now = fx.clock
	fx.panel = restarted
	fx.finish()
	fx.wantTodos(t, 1)

	fx.send(t, 2, "二", "")
	fx.wantTodos(t, 2)
	if r := fx.hub.run("todo_2"); r.Status != runRunning || r.RunID == first.RunID {
		t.Fatalf("new work: %+v (first %+v)", r, first)
	}
	fx.finish()
	fx.wantTodos(t, 2)
	if r := fx.hub.run("todo_2"); r.Status != runDone {
		t.Fatalf("new work done: %+v", r)
	}
}

// Closed before the run was ever linked to it.
func TestTaskPanelClosedBeforeLinkedStaysClosed(t *testing.T) {
	fx := newPanelFixture(t)
	fx.hub.putDown = true
	fx.send(t, 1, "一", "")
	fx.wantTodos(t, 1)
	fx.hub.close("todo_1")
	fx.hub.set(func() { fx.hub.putDown = false })
	fx.finish()
	fx.wantTodos(t, 1)
}

// The session's to-do was open when the next run came, but the earlier run could not be unlinked before it was closed.
func TestTaskPanelClosedBeforeRelinkedStaysClosed(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "一", "")
	fx.finish()
	fx.hub.deleteDown = true
	fx.send(t, 2, "二", "")
	fx.hub.close("todo_1")
	fx.hub.set(func() { fx.hub.deleteDown = false })
	fx.finish()
	fx.wantTodos(t, 1)
}

// A to-do deleted on the hub is gone like a closed one.
func TestTaskPanelDeletedTodo(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "一", "")
	fx.hub.set(func() { delete(fx.hub.todos, "todo_1") })
	fx.finish()
	fx.wantTodos(t, 1)
	fx.send(t, 2, "二", "")
	fx.wantTodos(t, 2)
	if r := fx.hub.run("todo_2"); r.Status != runRunning {
		t.Fatalf("new work: %+v", r)
	}
}

// New work for a run still going, its to-do closed just before: one new to-do, and the run links to it.
func TestTaskPanelNewWorkAfterCloseLinksOneTodo(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "一", "")
	first := fx.hub.run("todo_1")
	fx.hub.close("todo_1")
	fx.send(t, 2, "二", "")
	fx.wantTodos(t, 2)
	if r := fx.hub.run("todo_2"); r.Status != runRunning || r.RunID == first.RunID {
		t.Fatalf("new work: %+v", r)
	}
	fx.finish()
	fx.wantTodos(t, 2)
	if r := fx.hub.run("todo_2"); r.Status != runDone || !strings.Contains(r.Summary, "二") {
		t.Fatalf("new work done: %+v", r)
	}
}

// More work that reads the same on the panel was still taken by the open to-do: closing it later is final.
func TestTaskPanelMoreWorkThenClosedStaysClosed(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "丢了 "+echo.MarkLost, "")
	fx.send(t, 2, "又丢了 "+echo.MarkLost, "")
	fx.hub.close("todo_1")
	fx.advance(panelStartTimeout + time.Minute)
	fx.finish()
	fx.wantTodos(t, 1)
}

// New work handed over while the report of the old one is on its way is not lost with it.
func TestTaskPanelNewWorkDuringReport(t *testing.T) {
	for _, closed := range []bool{true, false} {
		t.Run(fmt.Sprintf("closed=%v", closed), func(t *testing.T) {
			fx := newPanelFixture(t)
			fx.send(t, 1, "一", "")
			first := fx.hub.run("todo_1")
			todo, n := "todo_1", 1
			if closed {
				fx.hub.close("todo_1")
				todo, n = "todo_2", 2
			}
			fx.advance(panelQuiet + time.Second)
			fx.hub.onPut = func() {
				id := "00000000-0000-4000-8000-000000000002"
				if _, err := fx.space.Send(context.Background(), protocol.SendParams{SessionKey: fx.main, ClientID: id, Text: "二"}); err != nil {
					t.Error(err)
				}
				fx.panel.dispatch(context.Background(), fx.main, id, "", "二")
			}
			fx.look()
			fx.look()
			fx.wantTodos(t, n)
			if r := fx.hub.run(todo); r.Status != runRunning || r.RunID == first.RunID {
				t.Fatalf("new work: %+v", r)
			}
			fx.finish()
			fx.wantTodos(t, n)
			if r := fx.hub.run(todo); r.Status != runDone || !strings.Contains(r.Summary, "二") {
				t.Fatalf("new work done: %+v", r)
			}
		})
	}
}

// The runs are looked at while a dispatch is still making its to-do: one is made, not two.
func TestTaskPanelLookWhileTodoIsMade(t *testing.T) {
	fx := newPanelFixture(t)
	fx.hub.onCreate = fx.look
	fx.send(t, 1, "一", "")
	fx.wantTodos(t, 1)
	if r := fx.hub.run("todo_1"); r.Status != runRunning {
		t.Fatalf("run: %+v", r)
	}
}

// What earlier versions left behind: a remade to-do whose run is still held by the closed one. It links with a run of
// its own, and closing it is final.
func TestTaskPanelLinksARemadeTodo(t *testing.T) {
	fx := newPanelFixture(t)
	fx.send(t, 1, "一", "")
	fx.hub.close("todo_1")
	fx.hub.todos["todo_left"] = nil
	fx.panel.runs[fx.main].TodoID = "todo_left"
	fx.finish()
	if r := fx.hub.run("todo_left"); r.Status != runDone {
		t.Fatalf("remade to-do: %+v", r)
	}
	fx.wantTodos(t, 1)
}

func TestTaskPanelTurnsOffWithoutTodosV2(t *testing.T) {
	fx := newPanelFixture(t)
	fx.hub.v2Off = true
	fx.send(t, 1, "一", "")
	if fx.panel.disabled == "" {
		t.Fatal("still on")
	}
	n := len(fx.hub.puts)
	fx.send(t, 2, "二", "")
	if len(fx.hub.puts) != n {
		t.Fatal("reported after the hub refused for good")
	}
}

func TestDecisionFitsTheCard(t *testing.T) {
	choice := &core.PendingActionSnapshot{Kind: provider.ActionKindChoice, Options: []string{"甲", "乙"}}
	perm := &core.PendingActionSnapshot{Kind: provider.ActionKindConfirmAction}
	for _, c := range []struct {
		snap     *core.PendingActionSnapshot
		decision string
		ok       bool
	}{
		{choice, "option:1", true}, {choice, "option:2", true}, {choice, "option:3", false}, {choice, "allow", false},
		{perm, "allow", true}, {perm, "deny", true}, {perm, "option:1", false},
	} {
		if err := decisionFits(c.snap, c.decision); (err == nil) != c.ok {
			t.Errorf("%s on %s: %v", c.decision, c.snap.Kind, err)
		}
	}
	if optionLabel(choice, "option:2") != "乙" {
		t.Fatal("option label")
	}
}
