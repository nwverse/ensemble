package cursorcloud_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

func start(t *testing.T, a *cursorcloud.Adapter, text string) (string, provider.ChatRun) {
	t.Helper()
	id := a.NewChatID()
	run, err := a.StartChat(t.Context(), cursortest.Key, id, provider.ChatMessage{Text: text})
	if err != nil || !run.Active {
		t.Fatalf("start = %+v, %v", run, err)
	}
	return id, run
}

// What a conversation is created and continued with: no repository, no environment, nothing that could carry a credential
// or a tool server, even when an environment is saved for ordinary jobs.
func TestChatRequestsCarryNoRepoEnvOrCredential(t *testing.T) {
	srv := cursortest.New(t)
	a := srv.Adapter("saved-environment")
	id := a.NewChatID()
	msg := provider.ChatMessage{Text: "hi", Model: "composer-2", Images: []provider.ChatImage{{Mime: "image/png", Data: "aGk="}}}
	if _, err := a.StartChat(t.Context(), cursortest.Key, id, msg); err != nil {
		t.Fatal(err)
	}
	srv.Latest().End("FINISHED", "hello")
	if _, err := a.SendChat(t.Context(), cursortest.Key, id, provider.ChatMessage{Text: "more", ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	posts := srv.Posts()
	want := []string{
		`{"agentId":"` + id + `","autoCreatePR":false,"mode":"agent","model":{"id":"composer-2"},"name":"Persona","prompt":{"images":[{"data":"aGk=","mimeType":"image/png"}],"text":"hi"}}`,
		`{"mode":"plan","prompt":{"text":"more"}}`,
	}
	if len(posts) != 2 || posts[0].Path != "/v1/agents" || posts[1].Path != "/v1/agents/"+id+"/runs" {
		t.Fatalf("posts = %+v", posts)
	}
	for i, p := range posts {
		if p.Raw != want[i] {
			t.Errorf("request %d = %s\nwant %s", i, p.Raw, want[i])
		}
		for _, k := range []string{"repos", "env", "envVars", "mcpServers", "customSubagents", "workOnCurrentBranch"} {
			if _, has := p.Body[k]; has {
				t.Errorf("request %d carries %s", i, k)
			}
		}
		if strings.Contains(p.Raw, cursortest.Key) {
			t.Errorf("request %d carries the key", i)
		}
	}
	for _, r := range srv.Reads() {
		if strings.Contains(r, "environments") {
			t.Errorf("a chat read %s", r)
		}
	}
}

// A lost connection goes on after the last event, so nothing is missing and nothing is there twice.
func TestChatStreamGoesOnAfterALostConnection(t *testing.T) {
	srv := cursortest.New(t)
	a := srv.Adapter("")
	id, run := start(t, a, "hi")
	r := srv.Latest()
	texts := make(chan string, 100)
	done := make(chan provider.ChatRun, 1)
	go func() {
		got, err := a.WatchRun(t.Context(), cursortest.Key, id, run.ID, func(s string) { texts <- s })
		if err != nil {
			t.Error(err)
		}
		done <- got
	}()
	until := func(want string) {
		t.Helper()
		for end := time.After(5 * time.Second); ; {
			select {
			case s := <-texts:
				if s == want {
					return
				}
			case <-end:
				t.Fatalf("never showed %q", want)
			}
		}
	}
	r.Write("one ")
	until("one ")
	srv.CutStreams()
	r.Write("two")
	until("one two")
	r.Tool()
	r.Write("three")
	until("one two\n\nthree")
	r.End("FINISHED", "")
	if got := <-done; got.Text != "one two\n\nthree" || got.Failed != "" || got.Active {
		t.Fatalf("run = %+v", got)
	}
	ids := srv.Resumed()
	if len(ids) < 2 || ids[0] != "" || ids[1] == "" {
		t.Fatalf("Last-Event-ID sent = %q", ids)
	}
	if n := len(srv.Posts()); n != 1 {
		t.Fatalf("watching wrote: %d posts", n)
	}
}

// Without a stream the run's own record is read until it ended.
func TestChatFallsBackToTheRunsRecord(t *testing.T) {
	srv := cursortest.New(t)
	a := srv.Adapter("")
	id, run := start(t, a, "hi")
	r := srv.Latest()
	r.ExpireStream()
	time.AfterFunc(50*time.Millisecond, func() { r.End("FINISHED", "from the record") })
	got, err := a.WatchRun(t.Context(), cursortest.Key, id, run.ID, nil)
	if err != nil || got.Text != "from the record" {
		t.Fatalf("run = %+v, %v", got, err)
	}
	if n := len(srv.Resumed()); n != 1 {
		t.Fatalf("an expired stream was asked for %d times", n)
	}
}

func TestChatRunsThatFail(t *testing.T) {
	for status, want := range map[string]string{"ERROR": provider.ChatRunError, "CANCELLED": provider.ChatRunCancelled, "EXPIRED": provider.ChatRunExpired} {
		srv := cursortest.New(t)
		a := srv.Adapter("")
		id, run := start(t, a, "hi")
		srv.Latest().End(status, "")
		if got, err := a.WatchRun(t.Context(), cursortest.Key, id, run.ID, nil); err != nil || got.Failed != want {
			t.Errorf("%s: %+v, %v", status, got, err)
		}
	}
}

func TestChatStopsExactlyItsRun(t *testing.T) {
	srv := cursortest.New(t)
	a := srv.Adapter("")
	id, run := start(t, a, "hi")
	for range 2 { // the second time it is over already, which is as good
		if err := a.CancelRun(t.Context(), cursortest.Key, id, run.ID); err != nil {
			t.Fatal(err)
		}
	}
	if srv.Latest().State() != "CANCELLED" || srv.Posts()[1].Path != "/v1/agents/"+id+"/runs/"+run.ID+"/cancel" {
		t.Fatalf("posts = %+v", srv.Posts())
	}
	id, run = start(t, a, "again")
	srv.Fault(func(cursortest.Request) cursortest.Fault {
		return cursortest.Fault{Status: 500, Code: "internal_error"}
	})
	if err := a.CancelRun(t.Context(), cursortest.Key, id, run.ID); err == nil {
		t.Fatal("a stop that failed was reported as done")
	}
}

// A write whose answer is lost is looked for by reading, and never made again.
func TestChatNeverRepeatsAWrite(t *testing.T) {
	for _, first := range []bool{true, false} {
		for name, fault := range map[string]cursortest.Fault{
			"lost answer": {Lose: true},
			"no trace":    {Drop: true},
			"server side": {Status: 503, Code: "upstream_error"},
			"timeout":     {Status: 408, Code: "x"},
			"id is there": {Status: 409, Code: "agent_id_conflict"},
		} {
			if !first && name == "id is there" {
				continue
			}
			srv := cursortest.New(t)
			a := srv.Adapter("")
			id, code := a.NewChatID(), provider.CodeStartUnconfirmed
			if !first {
				id, _ = start(t, a, "hi")
				srv.Latest().End("FINISHED", "ok")
				code = provider.CodeSendUnconfirmed
			}
			before, reads := len(srv.Posts()), len(srv.Reads())
			srv.Fault(func(cursortest.Request) cursortest.Fault { return fault })
			var err error
			if first {
				_, err = a.StartChat(t.Context(), cursortest.Key, id, provider.ChatMessage{Text: "x"})
			} else {
				_, err = a.SendChat(t.Context(), cursortest.Key, id, provider.ChatMessage{Text: "x"})
			}
			if provider.CodeOf(err) != code {
				t.Errorf("first=%v %s: %v", first, name, err)
			}
			if n := len(srv.Posts()) - before; n != 1 {
				t.Errorf("first=%v %s: %d writes", first, name, n)
			}
			if n := len(srv.Reads()) - reads; n != 0 {
				t.Errorf("first=%v %s: %d reads that could only find somebody's run", first, name, n)
			}
		}
	}
}

// That an agent is there is read without its runs.
func TestChatExists(t *testing.T) {
	srv := cursortest.New(t)
	a := srv.Adapter("")
	id, _ := start(t, a, "hi")
	if err := a.ChatExists(t.Context(), cursortest.Key, id); err != nil {
		t.Error(err)
	}
	if err := a.ChatExists(t.Context(), cursortest.Key, a.NewChatID()); provider.CodeOf(err) != provider.CodeChatGone {
		t.Errorf("one that is not there: %v", err)
	}
	for _, r := range srv.Reads() {
		if strings.Contains(r, "/runs") {
			t.Errorf("read %s", r)
		}
	}
}

func TestChatRefusalsAreNamed(t *testing.T) {
	for _, c := range []struct {
		status     int
		code, want string
	}{
		{409, "agent_busy", provider.CodeChatBusy},
		{409, "agent_archived", provider.CodeChatGone},
		{404, "agent_not_found", provider.CodeChatGone},
		{403, "plan_required", provider.CodePlanRequired},
		{403, "feature_unavailable", provider.CodeForbidden},
		{402, "usage_limit_exceeded", provider.CodeUsageLimit},
		{429, "usage_limit_exceeded", provider.CodeUsageLimit},
		{429, "rate_limit_exceeded", provider.CodeRateLimited},
		{400, "invalid_model", provider.CodeModelUnavailable},
		{400, "validation_error", provider.CodeRequestFailed},
		{401, "unauthorized", provider.CodeAuthFailed},
	} {
		srv := cursortest.New(t)
		a := srv.Adapter("")
		id, _ := start(t, a, "hi")
		srv.Latest().End("FINISHED", "ok")
		srv.Fault(func(cursortest.Request) cursortest.Fault { return cursortest.Fault{Status: c.status, Code: c.code} })
		_, err := a.SendChat(t.Context(), cursortest.Key, id, provider.ChatMessage{Text: "x"})
		if provider.CodeOf(err) != c.want || strings.Contains(err.Error(), "secret") {
			t.Errorf("%d %s = %v, want %s", c.status, c.code, err, c.want)
		}
		if n := len(srv.Posts()); n != 2 {
			t.Errorf("%s: %d writes", c.code, n)
		}
	}
	srv := cursortest.New(t)
	a := srv.Adapter("")
	id, run := start(t, a, "hi")
	srv.RejectKey(true)
	if _, err := a.WatchRun(t.Context(), cursortest.Key, id, run.ID, nil); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("a key that stopped working while waiting: %v", err)
	}
}

func TestChatWatchEndsWithItsContext(t *testing.T) {
	srv := cursortest.New(t)
	a := srv.Adapter("")
	id, run := start(t, a, "hi")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := a.WatchRun(ctx, cursortest.Key, id, run.ID, nil); err != context.DeadlineExceeded {
		t.Fatalf("err = %v", err)
	}
}

// Ordinary jobs still need the saved environment and its check: chats changed nothing about them.
func TestJobsStillNeedACheckedEnvironment(t *testing.T) {
	srv := cursortest.New(t)
	if _, _, err := srv.Adapter("").CreateSession(t.Context(), cursortest.Key, "t", "x"); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Fatalf("without an environment: %v", err)
	}
	if _, _, err := srv.Adapter("mac").CreateSession(t.Context(), cursortest.Key, "t", "x"); err == nil {
		t.Fatal("started without the check passing")
	}
	if n := len(srv.Posts()); n != 0 {
		t.Fatalf("%d writes", n)
	}
}
