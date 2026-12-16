package core

import (
	"context"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// A Claude Duet channel is a side chat whose listing says no status: a read that found the background tasks it
// started settles its status (running while one works) and keeps them, and a read that names none says nothing.
func TestSettleStatusOnAChatFromItsBackgroundTasks(t *testing.T) {
	fx := setupTaskSite(t)
	ctx := context.Background()
	key := SessionKey("tasksite", fx.acct, "side")
	if changed, err := fx.space.settleStatus(ctx, key, provider.RemotePage{Status: "ready"}); err != nil || changed {
		t.Fatalf("a read with no tasks settled a chat: %v, %v", changed, err)
	}
	running := provider.RemotePage{Status: "running", Tasks: []provider.RemoteTask{{ID: "task_1", Title: "Design", Status: "running", URL: "https://claude.ai/code/task_1"}}}
	if changed, err := fx.space.settleStatus(ctx, key, running); err != nil || !changed {
		t.Fatalf("settle running = %v, %v", changed, err)
	}
	s := fx.session(t, "side")
	if s.Status != protocol.SessionStatusRunning || len(s.BackgroundTasks) != 1 || !s.BackgroundTasks[0].Active || s.BackgroundTasks[0].URL != "https://claude.ai/code/task_1" {
		t.Fatalf("session = %+v", s)
	}
	if changed, _ := fx.space.settleStatus(ctx, key, running); changed {
		t.Fatal("settling the same status and tasks again changed the session")
	}
	done := provider.RemotePage{Status: "ready", Tasks: []provider.RemoteTask{{ID: "task_1", Title: "Design", Status: "completed", URL: "https://claude.ai/code/task_1"}}}
	if changed, err := fx.space.settleStatus(ctx, key, done); err != nil || !changed {
		t.Fatalf("settle ready = %v, %v", changed, err)
	}
	s = fx.session(t, "side")
	if s.Status != protocol.SessionStatusIdle || len(s.BackgroundTasks) != 1 || s.BackgroundTasks[0].Active || s.BackgroundTasks[0].Status != "completed" {
		t.Fatalf("session after the task completed = %+v", s)
	}
	// A read that set the status before settles it even when it now finds no task (the endpoint lists none).
	if changed, err := fx.space.settleStatus(ctx, key, provider.RemotePage{Status: "ready"}); err != nil || !changed {
		t.Fatalf("clearing the tasks = %v, %v", changed, err)
	}
	if s = fx.session(t, "side"); len(s.BackgroundTasks) != 0 || s.Status != protocol.SessionStatusIdle {
		t.Fatalf("session after the tasks went = %+v", s)
	}
}

// A listing that does not say a session's status keeps the one a read found (and its tasks); one that says it wins;
// a status the listing itself gave is not kept.
func TestKeptReadStatus(t *testing.T) {
	before := []store.Session{
		{SessionKey: "a", Ref: map[string]string{"url": "u", "status": "running", "status_by": statusByRead, "tasks": `[{"id":"t","status":"running"}]`}},
		{SessionKey: "b", Ref: map[string]string{"status": "running", "status_by": statusByRead}},
		{SessionKey: "c", Ref: map[string]string{"status": "running"}},
	}
	rows := []store.Session{
		{SessionKey: "a", Ref: map[string]string{"url": "u2"}},
		{SessionKey: "b", Ref: map[string]string{"status": "ready"}},
		{SessionKey: "c", Ref: map[string]string{}},
	}
	got := keptReadStatus(rows, before)
	if r := got[0].Ref; r["url"] != "u2" || r["status"] != "running" || r["status_by"] != statusByRead || r["tasks"] == "" {
		t.Errorf("a: %v", r)
	}
	if r := got[1].Ref; r["status"] != "ready" || r["status_by"] != "" {
		t.Errorf("b (listing says it): %v", r)
	}
	if r := got[2].Ref; r["status"] != "" {
		t.Errorf("c (a listing's own status): %v", r)
	}
	if tasks := SessionTasks(got[0].Ref); len(tasks) != 1 || tasks[0].ID != "t" {
		t.Errorf("tasks: %+v", tasks)
	}
}
