package serve

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
)

type checkpointFixture struct {
	t                    *testing.T
	space                *core.Space
	sends, closes, reads atomic.Int32
}

func (*checkpointFixture) Name() string { return "persona-hub" }
func (*checkpointFixture) Machines(context.Context) ([]browser.Machine, error) {
	return []browser.Machine{{MachineID: "fixture", Backend: "ego", Online: true, Ready: true}}, nil
}
func (d *checkpointFixture) Run(ctx context.Context, r browser.RunRequest) (browser.RunResult, error) {
	v := map[string]any{}
	switch {
	case strings.Contains(r.Script, `"text":"fixture-start"`):
		d.sends.Add(1)
		v = map[string]any{"sent": true, "clicked": true, "id": "r_7", "conversation": "c_task_5a5a5a5a5a5a"}
	case strings.Contains(r.Script, "tabClosed: true"):
		d.closes.Add(1)
		list, err := d.space.Sessions(ctx)
		if err != nil || len(list.Sessions) != 2 || !strings.Contains(list.Sessions[0].SessionKey, "task_5a5a5a5a5a5a") {
			d.t.Errorf("missing task before close: %+v %v", list, err)
		}
		v["tabClosed"] = true
	case strings.Contains(r.Script, `"task":"task_5a5a5a5a5a5a"`):
		d.reads.Add(1)
		if !strings.Contains(r.Script, "__v.tabRecycled = true") {
			d.t.Error("refresh did not request recycling")
		}
		v["messages"] = []any{map[string]any{"id": "rc_1", "at": time.Now().Add(time.Second).UnixMilli(), "text": "fixture-reply"}}
	case strings.Contains(r.Script, "return { email"):
		v["email"] = "test@example.com"
	default:
		v["chats"] = []any{}
		v["tasks"] = []any{}
	}
	if strings.Contains(r.Script, "__v.tabRecycled = true") {
		v["tabRecycled"] = true
	}
	b, _ := json.Marshal(map[string]any{"value": v})
	return browser.RunResult{Backend: "ego", Output: string(b)}, nil
}

func TestGeminiCheckpointRPC(t *testing.T) {
	t.Setenv(browser.EnvTabIdle, "")
	d := &checkpointFixture{t: t}
	a := browser.New(browser.SiteGeminiTasks, d)
	club := core.New(core.Options{Registry: provider.NewRegistry(a), FollowUps: []time.Duration{}, BrowserSyncStagger: -1})
	defer club.Close()
	var err error
	d.space, err = club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(club, nil).Handler())
	defer srv.Close()
	c := &client{t: t, http: srv.Client(), base: srv.URL}
	cred := browser.EncodeCredential(browser.Credential{MachineID: "fixture", Backend: "ego"})
	var acct protocol.Account
	if err := c.Call("club.accounts.add", protocol.AddAccountParams{Provider: "gemini_tasks", Credential: cred}, &acct); err != nil {
		t.Fatal(err)
	}
	var s protocol.Session
	if err := c.Call("club.sessions.start", protocol.StartSessionParams{AccountID: acct.AccountID, Text: "fixture-start"}, &s); err != nil {
		t.Fatal(err)
	}
	if err := c.Call("club.sessions.refresh", protocol.SessionParams{SessionKey: s.SessionKey}, nil); err != nil {
		t.Fatal(err)
	}
	var l protocol.SessionsResult
	for deadline := time.Now().Add(2 * time.Second); ; {
		if err := c.Call("agentsrc.sessions", nil, &l); err != nil {
			t.Fatal(err)
		}
		if len(l.Sessions) > 0 && l.Sessions[0].PreviewText == "fixture-reply" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reply not persisted: %+v", l)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(l.Sessions) != 2 || l.Sessions[0].SessionKey != s.SessionKey || d.sends.Load() != 1 || d.closes.Load() != 1 || d.reads.Load() != 1 {
		t.Fatalf("sessions=%+v sends=%d closes=%d reads=%d", l, d.sends.Load(), d.closes.Load(), d.reads.Load())
	}
}
