package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

type cloudEnv struct {
	*fleetEnv
	srv  *cursortest.Server
	acct protocol.Account
	p    *Peer
	sid  string
	// atService runs in closedInFlight once the service has the request, before it is closed.
	atService func()
}

// newCloudEnv is a Cursor Cloud account that is an assistant, with a conversation begun, against a fake Cursor. An
// environment for ordinary jobs is saved, so that a chat taking their way would show.
func newCloudEnv(t *testing.T) *cloudEnv {
	t.Helper()
	srv := cursortest.New(t)
	c := &cloudEnv{srv: srv, fleetEnv: newFleetEnv(t, srv.Adapter("saved-environment"))}
	var err error
	c.acct, err = c.space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: cursorcloud.Name, Credential: cursortest.Key})
	if err != nil {
		t.Fatal(err)
	}
	c.set(c.acct, true)
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	return c
}

func (c *cloudEnv) send(text string) error { return c.say(c.p, c.sid, text, nil) }

func (c *cloudEnv) mustSend(text string) {
	c.t.Helper()
	if err := c.send(text); err != nil {
		c.t.Fatalf("send %q: %v", text, err)
	}
}

func (c *cloudEnv) settled(what string, f func(SessionRow) bool) SessionRow {
	c.t.Helper()
	var r SessionRow
	eventually(c.t, what, func() bool {
		return c.node.get(func() bool { r = c.node.rows[c.sid]; return r.Status != "working" && r.Status != "" && f(r) })
	})
	return r
}

func (c *cloudEnv) answered(text string) {
	c.t.Helper()
	if r := c.settled("the answer "+text, func(r SessionRow) bool { return r.LastText == text }); r.TurnError != "" {
		c.t.Fatalf("answered with an error: %+v", r)
	}
}

func (c *cloudEnv) failed(words string) SessionRow {
	c.t.Helper()
	return c.settled("the failure "+words, func(r SessionRow) bool { return strings.Contains(r.TurnError, words) })
}

func (c *cloudEnv) restart(between func()) {
	c.t.Helper()
	c.fleetEnv.stop()
	eventually(c.t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
	c.node.mu.Lock()
	c.node.rows = map[string]SessionRow{}
	c.node.mu.Unlock()
	if between != nil {
		between()
	}
	c.run()
	c.p = c.peer(c.acct)
}

func (c *cloudEnv) texts() []string {
	c.t.Helper()
	var out []string
	for _, it := range c.items(c.p, c.sid) {
		out = append(out, it.Kind+":"+it.Text)
	}
	return out
}

func (c *cloudEnv) writes(want int) []cursortest.Request {
	c.t.Helper()
	posts := c.srv.Posts()
	if len(posts) != want {
		c.t.Fatalf("writes = %d, want %d: %+v", len(posts), want, posts)
	}
	return posts
}

func (c *cloudEnv) watch() {
	c.t.Helper()
	if err := c.p.Call(c.t.Context(), "session.watch", map[string]any{"session_id": c.sid}, nil); err != nil {
		c.t.Fatal(err)
	}
}

// shows waits until text is the reply being written on Persona's screen, "" for none.
func (c *cloudEnv) shows(text string) {
	c.t.Helper()
	eventually(c.t, "live "+text, func() bool {
		return c.node.get(func() bool { return len(c.node.deltas) > 0 && c.node.deltas[len(c.node.deltas)-1] == text })
	})
}

func rpcCode(err error) string {
	var re *RPCError
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// Off until its owner agreed, then several turns in one cloud agent that has no repository and no environment.
func TestCloudConversation(t *testing.T) {
	srv := cursortest.New(t)
	c := &cloudEnv{srv: srv, fleetEnv: newFleetEnv(t, srv.Adapter("saved-environment"))}
	var err error
	if c.acct, err = c.space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: cursorcloud.Name, Credential: cursortest.Key}); err != nil {
		t.Fatal(err)
	}
	if c.acct.AssistantBackend || !c.acct.AssistantChat {
		t.Fatalf("a new account = %+v", c.acct)
	}
	on := true
	if _, err := c.space.UpdateAccount(t.Context(), protocol.UpdateAccountParams{AccountID: c.acct.AccountID, AssistantBackend: &on}); err == nil {
		t.Fatal("switched on without consent")
	}
	if _, _, err := c.space.NewAssistantChatID(t.Context(), c.acct.AccountID); err == nil {
		t.Fatal("a conversation could begin without consent")
	}
	c.set(c.acct, true)
	c.p = c.peer(c.acct)
	c.sid = c.start(c.p)
	c.writes(0) // choosing it costs nothing

	srv.Auto(func(p string) string { return "re " + p[strings.LastIndex(p, "\n")+1:] })
	for _, m := range []string{"one", "two", "three"} {
		c.mustSend(m)
		c.answered("re " + m)
	}
	posts := c.writes(3)
	id := srv.Agents()[0]
	if len(srv.Agents()) != 1 || posts[0].Path != "/v1/agents" || posts[1].Path != "/v1/agents/"+id+"/runs" || posts[2].Path != posts[1].Path {
		t.Fatalf("not one agent: %v %+v", srv.Agents(), posts)
	}
	for _, p := range posts {
		for _, k := range []string{"repos", "env", "envVars", "mcpServers"} {
			if _, has := p.Body[k]; has {
				t.Errorf("%s carries %s", p.Path, k)
			}
		}
		if strings.Contains(p.Raw, cursortest.Key) || strings.Contains(p.Raw, c.opts.SocketPath) || strings.Contains(p.Raw, "/tmp") {
			t.Errorf("%s carries a credential or a local address: %s", p.Path, p.Raw)
		}
	}
	if posts[0].Body["autoCreatePR"] != false {
		t.Errorf("autoCreatePR = %v", posts[0].Body["autoCreatePR"])
	}
	for _, r := range srv.Reads() {
		if strings.Contains(r, "environments") {
			t.Errorf("a chat went the way of a job: read %s", r)
		}
	}
	if got := c.texts(); !slices.Equal(got, []string{"text:one", "text:re one", "text:two", "text:re two", "text:three", "text:re three"}) {
		t.Fatalf("conversation = %q", got)
	}
	// Each Persona conversation has an agent of its own.
	c.sid = c.start(c.p)
	c.mustSend("other")
	c.answered("re other")
	if len(srv.Agents()) != 2 {
		t.Fatalf("agents = %v", srv.Agents())
	}
	// The assistant's own tools do not see its conversations as chats to write to.
	keys, _ := c.space.AssistantSessionKeys(t.Context())
	if len(keys) != 2 {
		t.Fatalf("backing sessions = %v", keys)
	}
	// Switched off, it is gone.
	c.set(c.acct, false)
	eventually(t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
}

func TestCloudReplyShowsWhileWritten(t *testing.T) {
	c := newCloudEnv(t)
	c.watch()
	c.mustSend("hi")
	r := c.srv.Latest()
	r.Write("Hel")
	c.shows("Hel")
	c.srv.CutStreams()
	r.Write("lo")
	c.shows("Hello")
	r.End("FINISHED", "Hello")
	c.answered("Hello")
	c.shows("") // the live text gives way to the finished one
	if ids := c.srv.Resumed(); len(ids) < 2 || ids[len(ids)-1] == "" {
		t.Fatalf("Last-Event-ID sent = %q", ids)
	}
	if got := c.texts(); !slices.Equal(got, []string{"text:hi", "text:Hello"}) {
		t.Fatalf("conversation = %q", got)
	}
	c.writes(1)

	// A tool call being written is not shown.
	c.node.mu.Lock()
	c.node.deltas = nil
	c.node.mu.Unlock()
	c.mustSend("mail")
	r = c.srv.Latest()
	r.Write("<persona-tool")
	r.Write("-call>{\"name\":\"mail_send\"}")
	r.End("FINISHED", `<persona-tool-call>{"name":"mail_send","args":{}}</persona-tool-call>`)
	c.settled("the refusal", func(SessionRow) bool { return c.node.asks == 1 })
	if c.node.get(func() bool { return len(c.node.deltas) != 0 }) {
		t.Fatalf("live text = %q", c.node.deltas)
	}
}

func (c *cloudEnv) stopTurn() bool {
	c.t.Helper()
	var out struct{ Settled bool }
	if err := c.p.Call(context.Background(), "session.interrupt", map[string]any{"session_id": c.sid}, &out); err != nil {
		c.t.Fatal(err)
	}
	return out.Settled
}

func TestCloudStop(t *testing.T) {
	c := newCloudEnv(t)
	c.watch()
	c.mustSend("long")
	r := c.srv.Latest()
	r.Write("half an ans")
	c.shows("half an ans")
	if !c.stopTurn() || r.State() != "CANCELLED" {
		t.Fatalf("after Stop the run is %s", r.State())
	}
	if got := c.texts(); !slices.Equal(got, []string{"text:long", "text:half an ans"}) {
		t.Fatalf("conversation = %q", got)
	}
	c.srv.Auto(func(string) string { return "ok" })
	c.mustSend("next")
	c.answered("ok")
	if posts := c.writes(3); !strings.HasSuffix(posts[1].Path, "/cancel") || len(c.srv.Agents()) != 1 {
		t.Fatalf("posts = %+v", posts)
	}

	// Stop that Cursor does not take is said, not claimed.
	c.srv.Auto(nil)
	c.mustSend("more")
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		return cursortest.Fault{Status: 500, Code: "internal_error"}
	})
	if c.stopTurn() {
		t.Fatal("a failed stop was reported as settled")
	}
	if got := c.texts(); !strings.Contains(got[len(got)-1], "没能确认云端已经停下") {
		t.Fatalf("conversation = %q", got)
	}
	// The run goes on, so the next message is not sent into it: stopping is tried once more instead.
	before := len(c.srv.Posts())
	if err := c.send("next again"); rpcCode(err) != "busy" {
		t.Fatalf("err = %v", err)
	}
	if posts := c.writes(before + 1); !strings.HasSuffix(posts[before].Path, "/cancel") {
		t.Fatalf("wrote %s", posts[before].Path)
	}
	c.srv.Latest().End("FINISHED", "late")
	c.srv.Fault(nil)
	c.srv.Auto(func(string) string { return "goes on" })
	c.mustSend("next again")
	c.answered("goes on")
	c.says("text:late")
}

// Stop while the message is on its way: the run it starts is stopped as soon as it is known.
func TestCloudStopWhileSending(t *testing.T) {
	c := newCloudEnv(t)
	arrived, release := make(chan struct{}), make(chan struct{})
	c.srv.Fault(func(q cursortest.Request) cursortest.Fault {
		if q.Path == "/v1/agents" {
			close(arrived)
			<-release
		}
		return cursortest.Fault{}
	})
	sent := make(chan error, 1)
	go func() { sent <- c.send("hi") }()
	<-arrived
	if c.stopTurn() {
		t.Error("settled before anything could be stopped") // not Fatal: the server is still held
	}
	close(release)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if got := c.srv.Latest().State(); got != "CANCELLED" {
		t.Fatalf("the run is %s", got)
	}
	c.writes(2)
}

func TestCloudCloseStopsTheRun(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("long")
	if err := c.p.Call(t.Context(), "session.close", map[string]any{"session_id": c.sid}, nil); err != nil {
		t.Fatal(err)
	}
	if got := c.srv.Latest().State(); got != "CANCELLED" {
		t.Fatalf("the run is %s", got)
	}
}

// A restart in the middle reads the answer that was being written, and the conversation goes on in the same agent.
func TestCloudConversationSurvivesARestart(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("before")
	c.restart(nil)
	c.srv.Latest().Write("written after")
	c.srv.Latest().End("FINISHED", "written after the restart")
	c.answered("written after the restart")
	c.writes(1)
	// Persona sends the same message again after a reconnect: it is known.
	if err := c.send("before"); err != nil {
		t.Fatal(err)
	}
	c.writes(1)
	c.srv.Auto(func(string) string { return "same agent" })
	c.mustSend("after")
	c.answered("same agent")
	if posts := c.writes(2); len(c.srv.Agents()) != 1 || posts[1].Path == "/v1/agents" {
		t.Fatalf("posts = %+v", posts)
	}
	// One that ended while Ensemble was away.
	c.srv.Auto(nil)
	c.mustSend("away")
	c.restart(func() { c.srv.Latest().End("FINISHED", "ended meanwhile") })
	c.answered("ended meanwhile")
	c.writes(3)
	// A tool asked for across a restart is not run: its card's offer is gone.
	c.mustSend("tool")
	c.node.mu.Lock()
	c.node.allow = true
	c.node.mu.Unlock()
	c.restart(func() {
		c.srv.Latest().End("FINISHED", `<persona-tool-call>{"name":"mail_send","args":{}}</persona-tool-call>`)
	})
	c.settled("the end", func(SessionRow) bool { return true })
	if got := c.texts(); !strings.Contains(got[len(got)-1], "没有执行") || c.node.get(func() bool { return c.node.asks+c.node.calls != 0 }) {
		t.Fatalf("conversation = %q", got)
	}
	c.writes(4)
}

// The start got no answer. It is looked for, over a restart too, and never made again.
func TestCloudUnknownStartIsNeverRepeated(t *testing.T) {
	c := newCloudEnv(t)
	c.srv.Hide(true)
	c.srv.Fault(func(cursortest.Request) cursortest.Fault { return cursortest.Fault{Lose: true} })
	if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
		t.Fatalf("err = %v", err)
	}
	c.srv.Fault(nil)
	c.failed("不确定 Cursor 有没有收到")
	if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" { // Persona sends it again by itself
		t.Fatalf("the same message again: %v", err)
	}
	if err := c.p.Call(t.Context(), "session.send_unseen", map[string]any{"session_id": c.sid, "text": "hi", "client_msg_id": "m-hi"}, nil); rpcCode(err) != "send_unconfirmed" {
		t.Fatalf("Retry: %v", err)
	}
	if err := c.send("another"); rpcCode(err) != "send_failed" {
		t.Fatalf("another message: %v", err)
	}
	c.failed("不会再开一个")
	c.writes(1)
	c.restart(nil)
	c.failed("不会再开一个")
	if err := c.send("third"); rpcCode(err) != "send_failed" {
		t.Fatalf("after a restart: %v", err)
	}
	c.writes(1)
	// Now its agent can be seen. Which run the start began cannot: it stays unconfirmed, and the conversation goes on.
	c.srv.Hide(false)
	if err := c.send("hi"); rpcCode(err) != "send_unconfirmed" {
		t.Fatal(err)
	}
	if err := c.send("fourth"); rpcCode(err) != "busy" {
		t.Fatalf("while its run goes on: %v", err)
	}
	c.srv.Latest().End("FINISHED", "not shown")
	c.srv.Auto(func(string) string { return "on" })
	c.mustSend("fourth")
	c.answered("on")
	if c.writes(3); len(c.srv.Agents()) != 1 {
		t.Fatalf("agents = %v", c.srv.Agents())
	}
}

// Ensemble went down with the request on its way.
func TestCloudRestartWithAnUnansweredRequest(t *testing.T) {
	for _, first := range []bool{true, false} {
		for _, arrived := range []bool{true, false} {
			c := newCloudEnv(t)
			n := 1
			if !first {
				c.srv.Auto(func(string) string { return "ok" })
				c.mustSend("zero")
				c.answered("ok")
				c.srv.Auto(nil)
				n = 2
			}
			c.srv.Fault(func(cursortest.Request) cursortest.Fault {
				return cursortest.Fault{Lose: arrived, Drop: !arrived, Hide: true}
			})
			_ = c.send("hi")
			c.srv.Fault(nil)
			c.fleetEnv.stop()
			// As it is saved the moment before the request: working, and unsure.
			path := strings.TrimSuffix(c.opts.StatePath, ".json") + "-" + c.acct.AccountID + ".json"
			saved, err := loadState(path)
			if err != nil || len(saved) != 1 || saved[0].Chat.Unsure == "" {
				t.Fatalf("saved = %+v, %v", saved, err)
			}
			saved[0].Working = true
			if err := saveState(path, saved); err != nil {
				t.Fatal(err)
			}
			c.restart(func() { c.srv.Hide(false) })
			switch {
			case arrived && first: // the agent is there, but which run is the start's cannot be told
				c.failed("认不出它对应 Cursor 里的哪次运行")
			case first:
				c.failed("不会再开一个")
			default:
				c.failed("没有重发")
			}
			c.writes(n)
		}
	}
}

func TestCloudBusy(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("one")
	if err := c.send("two"); rpcCode(err) != "busy" || !strings.Contains(err.Error(), "还在写") {
		t.Fatalf("err = %v", err)
	}
	if got := c.texts(); !slices.Equal(got, []string{"text:one"}) {
		t.Fatalf("conversation = %q", got)
	}
	c.srv.Latest().End("FINISHED", "first")
	c.answered("first") // the refusal did not disturb the turn it waits for
	c.writes(1)
	// Its owner uses the same agent in Cursor.
	c.srv.Fault(func(cursortest.Request) cursortest.Fault { return cursortest.Fault{Status: 409, Code: "agent_busy"} })
	if err := c.send("three"); rpcCode(err) != "busy" || !strings.Contains(string(err.(*RPCError).Data), "none") {
		t.Fatalf("err = %v", err)
	}
	c.failed("正在忙")
	c.writes(2)
	c.srv.Fault(nil)
	c.srv.Auto(func(string) string { return "ok" })
	c.mustSend("three") // not delivered before, so the same message may go now
	c.answered("ok")
}

func TestCloudRefusalsAreSaid(t *testing.T) {
	for _, x := range []struct {
		status                   int
		code, words, kind, tcode string
	}{
		{401, "unauthorized", "API Key 失效", "user", "not_logged_in"},
		{403, "plan_required", "套餐", "user", ""},
		{403, "role_forbidden", "没有权限", "user", ""},
		{402, "usage_limit_exceeded", "用量或消费上限", "usage_limit", "usage_limit"},
		{429, "rate_limit_exceeded", "太频繁", "usage_limit", "rate_limited"},
		{400, "invalid_model", "模型", "user", ""},
	} {
		c := newCloudEnv(t)
		c.srv.Fault(func(cursortest.Request) cursortest.Fault { return cursortest.Fault{Status: x.status, Code: x.code} })
		if err := c.send("hi"); rpcCode(err) != "send_failed" || !strings.Contains(err.Error(), x.words) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", x.code, err)
		}
		if r := c.failed(x.words); r.TurnErrorKind != x.kind || r.TurnErrorCode != x.tcode || !strings.Contains(r.TurnError, "没有转给别的助手") {
			t.Errorf("%s: %+v", x.code, r)
		}
		c.writes(1)
	}
}

func TestCloudKeyStopsWorkingWhileWaiting(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	c.srv.RejectKey(true)
	c.srv.CutStreams()
	if r := c.failed("API Key 失效"); r.TurnErrorCode != "not_logged_in" {
		t.Fatalf("row = %+v", r)
	}
	c.srv.RejectKey(false)
	c.srv.Latest().End("FINISHED", "was there all along")
	c.srv.Auto(func(string) string { return "new" })
	c.mustSend("again")
	c.answered("new")
	got := c.texts()
	if !slices.Contains(got, "text:was there all along") {
		t.Fatalf("the answer nobody waited for is missing: %q", got)
	}
	c.writes(2)
}

func TestCloudLongWait(t *testing.T) {
	c := newCloudEnv(t)
	c.fleetEnv.stop()
	c.opts.MaxTurnWait = 100 * time.Millisecond
	c.restart(nil)
	c.mustSend("hi")
	c.failed("已经不再等")
	if c.srv.Latest().State() != "RUNNING" {
		t.Fatal("stopped without being asked")
	}
	if !c.stopTurn() || c.srv.Latest().State() != "CANCELLED" {
		t.Fatal("Stop did not reach a run nobody waited for any more")
	}
	c.writes(2)
}

// Every tool call asks. No, no answer, and a lost connection are no.
func TestCloudToolsAskEachTime(t *testing.T) {
	const call = `<persona-tool-call>{"name":"mail_send","args":{"to":"x"}}</persona-tool-call>`
	c := newCloudEnv(t)
	c.srv.Auto(func(p string) string {
		if strings.HasPrefix(p, "<persona-tool-result") {
			return "sent it"
		}
		return call
	})
	c.mustSend("refused")
	c.settled("the refusal", func(SessionRow) bool { return c.node.asks == 1 })
	if got := c.texts(); !strings.Contains(got[len(got)-1], "没有执行工具") {
		t.Fatalf("conversation = %q", got)
	}
	c.writes(1)

	c.node.mu.Lock()
	c.node.allow = true
	c.node.mu.Unlock()
	c.mustSend("allowed")
	c.answered("sent it")
	if posts := c.writes(3); !strings.HasPrefix(posts[2].Text(), "<persona-tool-result") || len(c.srv.Agents()) != 1 {
		t.Fatalf("posts = %+v", posts)
	}
	if c.node.get(func() bool { return c.node.asks != 2 || c.node.calls != 1 }) {
		t.Fatalf("asks %d, calls %d", c.node.asks, c.node.calls)
	}

	// Plan mode offers none, and tells the cloud agent so.
	if err := c.say(c.p, c.sid, "plan", map[string]any{"mode": "plan"}); err != nil {
		t.Fatal(err)
	}
	c.settled("the end", func(SessionRow) bool { return len(c.srv.Posts()) == 4 })
	if p := c.srv.Posts()[3]; p.Body["mode"] != "plan" || strings.Contains(p.Text(), "<persona-tools") {
		t.Fatalf("plan mode sent %s", p.Raw)
	}

	// The connection goes while the card is open.
	c.node.mu.Lock()
	c.node.hold = true
	c.node.mu.Unlock()
	c.mustSend("unanswered")
	eventually(t, "the card", func() bool { return c.node.get(func() bool { return c.node.asks == 3 }) })
	c.p.Close(nil)
	c.p = nil
	eventually(t, "the way back", func() bool {
		return c.node.get(func() bool { c.p = c.node.peers[LauncherName(c.acct.Provider, c.acct.AccountID)]; return c.p != nil })
	})
	c.settled("the end", func(SessionRow) bool { return true })
	if c.node.get(func() bool { return c.node.calls != 1 }) {
		t.Fatal("a tool ran without an answer")
	}
	c.writes(5)
}

func TestCloudPictures(t *testing.T) {
	c := newCloudEnv(t)
	c.srv.Auto(func(string) string { return "a cat" })
	png := map[string]any{"mime": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("picture"))}
	for name, images := range map[string][]any{
		"six":      {png, png, png, png, png, png},
		"kind":     {map[string]any{"mime": "image/heic", "data": "aGk="}},
		"broken":   {png, map[string]any{"mime": "image/png", "data": "%%"}},
		"too long": {map[string]any{"mime": "image/png", "data": strings.Repeat("AAAA", 5<<20+1)}},
	} {
		if name == "too long" { // larger than one frame on Persona's socket may be
			raw, _ := json.Marshal(images[0])
			if _, err := chatImages([]json.RawMessage{raw}); err == nil || !strings.Contains(err.Error(), "15 MB") {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err := c.say(c.p, c.sid, "look", map[string]any{"images": images}); err == nil || !strings.Contains(err.Error(), "图片") {
			t.Errorf("%s: %v", name, err)
		}
	}
	c.writes(0)
	if err := c.say(c.p, c.sid, "look", map[string]any{"images": []any{png}}); err != nil {
		t.Fatal(err)
	}
	c.answered("a cat")
	prompt := c.writes(1)[0].Body["prompt"].(map[string]any)
	images, _ := prompt["images"].([]any)
	if len(images) != 1 || images[0].(map[string]any)["mimeType"] != "image/png" || images[0].(map[string]any)["data"] != png["data"] {
		t.Fatalf("prompt = %+v", prompt)
	}
	if got := c.texts(); got[0] != "text:look\n［图片 ×1］" {
		t.Fatalf("conversation = %q", got)
	}
}

// What was kept from a cloud agent that is gone at Cursor is said, and no other agent takes its place.
func TestCloudAgentDeleted(t *testing.T) {
	c := newCloudEnv(t)
	c.srv.Auto(func(string) string { return "ok" })
	c.mustSend("hi")
	c.answered("ok")
	c.srv.Forget(c.srv.Agents()[0])
	if err := c.send("still there?"); rpcCode(err) != "send_failed" {
		t.Fatalf("err = %v", err)
	}
	c.failed("归档或删除")
	c.writes(2) // refused by the service: its newest run is not read first, as that may be its owner's
}

type noChats struct{ ClubClient }

func TestCloudAccountsNeedConsentAndAChatClient(t *testing.T) {
	a := protocol.Account{AssistantChat: true}
	if mayAssist(&DirectClient{}, a, true) {
		t.Error("offered without the owner's consent")
	}
	a.AssistantBackend = true
	if !mayAssist(&DirectClient{}, a, false) || mayAssist(noChats{&DirectClient{}}, a, true) || mayAssist(&ServeClient{}, a, true) {
		t.Error("offered through a client that cannot hold its conversations, or not at all")
	}
	a.Status = protocol.AccountPaused
	if mayAssist(&DirectClient{}, a, true) {
		t.Error("offered while paused")
	}
}
