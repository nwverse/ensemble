package pluginsdk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

const secret = "sk-very-secret-credential-123"

// fakeAgent implements every optional capability; hooks let a test take over a method.
type fakeAgent struct {
	send    func(ctx context.Context, p SendParams) (SendResult, error)
	verify  func(ctx context.Context, credential string) (Account, error)
	history bool
}

func (f *fakeAgent) Info() Info {
	return Info{Name: "fake_agent", Label: "Fake", Version: "1.2.3", CredentialHint: "a key"}
}

func (f *fakeAgent) Verify(ctx context.Context, credential string) (Account, error) {
	if f.verify != nil {
		return f.verify(ctx, credential)
	}
	return Account{ExternalAccountID: "acct", Alias: "Ann"}, nil
}

func (f *fakeAgent) ListSessions(context.Context, string) ([]Session, error) {
	return []Session{{ExternalID: "s1", Title: "One", CanSend: true}}, nil
}

func (f *fakeAgent) ListMessages(_ context.Context, p ListMessagesParams) ([]Message, error) {
	return []Message{{ExternalID: "m1", Role: RoleUser, Blocks: []Block{TextBlock(p.Session.ExternalID)}}}, nil
}

func (f *fakeAgent) Send(ctx context.Context, p SendParams) (SendResult, error) {
	if f.send != nil {
		return f.send(ctx, p)
	}
	return SendResult{ExternalID: "x-" + p.ClientID}, nil
}

func (f *fakeAgent) ReadQuota(context.Context, string) ([]Quota, error) {
	return []Quota{{Kind: "requests", Limit: 10, Remaining: 4}}, nil
}

func (f *fakeAgent) ConfirmSend(_ context.Context, p ConfirmSendParams) (Confirmation, error) {
	return Confirmation{Status: ConfirmSent, Error: p.ClientID}, nil
}

func (f *fakeAgent) LiveState(context.Context, SessionParams) (LiveState, error) {
	return LiveState{Running: true}, nil
}

func (f *fakeAgent) TurnState(context.Context, SessionParams) (TurnState, error) {
	return TurnState{WaitingForUser: true}, nil
}

func (f *fakeAgent) Interrupt(context.Context, SessionParams) error { return nil }

func (f *fakeAgent) StartSession(_ context.Context, p StartParams) (Session, SendResult, error) {
	return Session{ExternalID: "new", Title: p.Title, CanSend: true}, SendResult{Model: p.Model}, nil
}

func (f *fakeAgent) ListModels(context.Context, string) (ModelCatalog, error) {
	return ModelCatalog{Current: "a", Models: []ModelOption{{ID: "a", Current: true}}}, nil
}

func (f *fakeAgent) WantsHistory() bool { return f.history }

func (f *fakeAgent) RefreshCredential(_ context.Context, credential string) (string, error) {
	return credential + "-fresh", nil
}

// minimalAgent has the core interface only.
type minimalAgent struct{}

func (minimalAgent) Info() Info { return Info{Name: "minimal"} }
func (minimalAgent) Verify(context.Context, string) (Account, error) {
	return Account{ExternalAccountID: "a"}, nil
}
func (minimalAgent) ListSessions(context.Context, string) ([]Session, error) { return nil, nil }
func (minimalAgent) ListMessages(context.Context, ListMessagesParams) ([]Message, error) {
	return nil, nil
}
func (minimalAgent) Send(context.Context, SendParams) (SendResult, error) { return SendResult{}, nil }

// declaringAgent narrows fakeAgent's capabilities.
type declaringAgent struct{ fakeAgent }

func (*declaringAgent) Capabilities() []string {
	return []string{CapModels, "browser", CapQuota, CapHistory, CapTurnState}
}

// partialDeclarer declares a capability it does not implement.
type partialDeclarer struct{ minimalAgent }

func (partialDeclarer) Capabilities() []string { return []string{CapQuota, CapHistory} }

// conn is the host's end of a served connection.
type conn struct {
	t      *testing.T
	in     *io.PipeWriter
	inR    *io.PipeReader
	out    *bufio.Reader
	done   chan error
	logs   *syncBuffer
	cancel context.CancelFunc
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func serve(t *testing.T, a Agent) *conn {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	c := &conn{t: t, in: inW, inR: inR, out: bufio.NewReaderSize(outR, 64<<10), done: make(chan error, 1),
		logs: &syncBuffer{}, cancel: cancel}
	go func() {
		err := serveConn(ctx, a, inR, outW, log.New(c.logs, "", 0))
		outW.Close()
		c.done <- err
	}()
	t.Cleanup(func() {
		cancel()
		inW.Close()
		inR.Close()
		outR.Close()
	})
	return c
}

func (c *conn) sendRaw(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func (c *conn) request(id any, method string, params any) {
	c.t.Helper()
	m := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	b, _ := json.Marshal(m)
	c.sendRaw(string(b))
}

func (c *conn) notify(method string, params any) {
	c.t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	c.sendRaw(string(b))
}

type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func (c *conn) read() reply {
	c.t.Helper()
	type res struct {
		line []byte
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		line, err := c.out.ReadBytes('\n')
		ch <- res{line, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			c.t.Fatalf("read: %v", r.err)
		}
		var rep reply
		if err := json.Unmarshal(r.line, &rep); err != nil {
			c.t.Fatalf("bad answer %q: %v", r.line, err)
		}
		if rep.JSONRPC != "2.0" {
			c.t.Fatalf("answer without jsonrpc 2.0: %s", r.line)
		}
		return rep
	case <-time.After(5 * time.Second):
		c.t.Fatal("no answer")
	}
	return reply{}
}

func (c *conn) call(id any, method string, params any, result any) *rpcError {
	c.t.Helper()
	c.request(id, method, params)
	rep := c.read()
	want, _ := json.Marshal(id)
	if string(rep.ID) != string(want) {
		c.t.Fatalf("answer id %s, want %s", rep.ID, want)
	}
	if rep.Error != nil {
		return rep.Error
	}
	if result != nil {
		if err := json.Unmarshal(rep.Result, result); err != nil {
			c.t.Fatalf("result %s: %v", rep.Result, err)
		}
	}
	return nil
}

func (c *conn) initialize() InitializeResult {
	c.t.Helper()
	var r InitializeResult
	if e := c.call(0, MethodInitialize, InitializeParams{ProtocolVersions: []int{1}, Host: "ensemble"}, &r); e != nil {
		c.t.Fatalf("initialize: %+v", e)
	}
	return r
}

func (c *conn) wait() error {
	c.t.Helper()
	select {
	case err := <-c.done:
		return err
	case <-time.After(5 * time.Second):
		c.t.Fatal("ServeConn did not return")
	}
	return nil
}

func TestInitializeNegotiatesVersion(t *testing.T) {
	c := serve(t, &fakeAgent{})
	var r InitializeResult
	if e := c.call(1, MethodInitialize, InitializeParams{ProtocolVersions: []int{0, 1, 7}}, &r); e != nil {
		t.Fatalf("initialize: %+v", e)
	}
	if r.ProtocolVersion != 1 || r.Name != "fake_agent" || r.Label != "Fake" || r.Version != "1.2.3" || r.CredentialHint != "a key" {
		t.Fatalf("result %+v", r)
	}
	want := []string{CapQuota, CapConfirmSend, CapLiveState, CapTurnState, CapInterrupt, CapStart, CapModels,
		CapCredentialRefresh}
	if fmt.Sprint(r.Capabilities) != fmt.Sprint(want) {
		t.Fatalf("capabilities %v, want %v", r.Capabilities, want)
	}
	if e := c.call(2, MethodInitialize, InitializeParams{ProtocolVersions: []int{1}}, nil); e == nil || e.Code != CodeInvalidRequest {
		t.Fatalf("second initialize: %+v", e)
	}
}

func TestInitializeWithoutCommonVersion(t *testing.T) {
	c := serve(t, &fakeAgent{})
	e := c.call("a", MethodInitialize, InitializeParams{ProtocolVersions: []int{2, 3}}, nil)
	if e == nil || e.Code != CodeInvalidParams || !strings.Contains(e.Message, "versions 1 to 1") {
		t.Fatalf("error %+v", e)
	}
	// Still not initialized, and a later initialize that agrees works.
	if e := c.call("b", MethodVerify, CredentialParams{Credential: "k"}, nil); e == nil || e.Code != CodeInvalidRequest {
		t.Fatalf("verify: %+v", e)
	}
	c.initialize()
}

func TestNotInitialized(t *testing.T) {
	c := serve(t, &fakeAgent{})
	for i, m := range []string{MethodVerify, MethodSend, MethodShutdown, "nope"} {
		e := c.call(i, m, nil, nil)
		if e == nil || e.Code != CodeInvalidRequest || !strings.Contains(e.Message, "not initialized") {
			t.Fatalf("%s: %+v", m, e)
		}
	}
}

func TestCapabilities(t *testing.T) {
	cases := []struct {
		name string
		a    Agent
		want []string
	}{
		{"minimal", minimalAgent{}, []string{}},
		{"history", &fakeAgent{history: true}, PluginCapabilities},
		{"declarer", &declaringAgent{}, []string{CapQuota, CapTurnState, CapModels, CapHistory}},
		{"declarer unimplemented", partialDeclarer{}, []string{CapHistory}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := serve(t, tc.a)
			c.request(0, MethodInitialize, InitializeParams{ProtocolVersions: []int{1}})
			rep := c.read()
			var r struct {
				Capabilities []string `json:"capabilities"`
			}
			if err := json.Unmarshal(rep.Result, &r); err != nil || r.Capabilities == nil {
				t.Fatalf("result %s", rep.Result)
			}
			if fmt.Sprint(r.Capabilities) != fmt.Sprint(tc.want) {
				t.Fatalf("capabilities %v, want %v", r.Capabilities, tc.want)
			}
		})
	}
}

func TestUndeclaredCapabilityIsNotRouted(t *testing.T) {
	c := serve(t, &declaringAgent{})
	c.initialize()
	if e := c.call(1, MethodReadQuota, CredentialParams{Credential: "k"}, nil); e != nil {
		t.Fatalf("read_quota: %+v", e)
	}
	if e := c.call(2, MethodLiveState, SessionParams{Credential: "k"}, nil); e == nil || e.Code != CodeMethodNotFound {
		t.Fatalf("live_state: %+v", e)
	}
	m := serve(t, minimalAgent{})
	m.initialize()
	if e := m.call(1, MethodReadQuota, CredentialParams{Credential: "k"}, nil); e == nil || e.Code != CodeMethodNotFound {
		t.Fatalf("minimal read_quota: %+v", e)
	}
	var sessions map[string]json.RawMessage
	if e := m.call(2, MethodListSessions, CredentialParams{Credential: "k"}, &sessions); e != nil || string(sessions["sessions"]) != "[]" {
		t.Fatalf("minimal list_sessions: %+v %s", e, sessions["sessions"])
	}
	var send SendResult
	if e := m.call(3, MethodSend, SendParams{Credential: "k", ClientID: "c"}, &send); e != nil || send.Status != StatusSent {
		t.Fatalf("minimal send: %+v %+v", e, send)
	}
}

func TestMethodsAreRouted(t *testing.T) {
	c := serve(t, &fakeAgent{})
	c.initialize()
	sess := SessionRef{ExternalID: "s1"}
	check := func(id int, method string, params any, result any, ok func() bool) {
		t.Helper()
		if e := c.call(id, method, params, result); e != nil {
			t.Fatalf("%s: %+v", method, e)
		}
		if !ok() {
			t.Fatalf("%s: result %+v", method, result)
		}
	}
	var acct Account
	check(1, MethodVerify, CredentialParams{Credential: "k"}, &acct, func() bool { return acct.ExternalAccountID == "acct" })
	var sessions SessionsResult
	check(2, MethodListSessions, CredentialParams{Credential: "k"}, &sessions, func() bool { return len(sessions.Sessions) == 1 })
	var msgs MessagesResult
	check(3, MethodListMessages, ListMessagesParams{Credential: "k", Session: sess}, &msgs,
		func() bool { return len(msgs.Messages) == 1 && msgs.Messages[0].Blocks[0].Text == "s1" })
	var send SendResult
	check(4, MethodSend, SendParams{Credential: "k", Session: sess, ClientID: "c1", Text: "hi"}, &send,
		func() bool { return send.Status == StatusSent && send.ExternalID == "x-c1" })
	var quota QuotaResult
	check(5, MethodReadQuota, CredentialParams{Credential: "k"}, &quota, func() bool { return len(quota.Quota) == 1 && quota.Quota[0].Remaining == 4 })
	var conf Confirmation
	check(6, MethodConfirmSend, ConfirmSendParams{Credential: "k", Session: sess, ClientID: "c9"}, &conf,
		func() bool { return conf.Status == ConfirmSent && conf.Error == "c9" })
	var live LiveState
	check(7, MethodLiveState, SessionParams{Credential: "k", Session: sess}, &live, func() bool { return live.Running })
	var turn TurnState
	check(8, MethodTurnState, SessionParams{Credential: "k", Session: sess}, &turn, func() bool { return turn.WaitingForUser })
	var empty map[string]any
	check(9, MethodInterrupt, SessionParams{Credential: "k", Session: sess}, &empty, func() bool { return empty != nil && len(empty) == 0 })
	var start StartResult
	check(10, MethodStartSession, StartParams{Credential: "k", Title: "T", Text: "x", Model: "m"}, &start,
		func() bool {
			return start.Session.ExternalID == "new" && start.Session.Title == "T" && start.Result.Status == StatusSent && start.Result.Model == "m"
		})
	var models ModelCatalog
	check(11, MethodListModels, CredentialParams{Credential: "k"}, &models, func() bool { return models.Current == "a" && len(models.Models) == 1 })
	var fresh RefreshResult
	check(12, MethodRefreshCredential, CredentialParams{Credential: "k"}, &fresh, func() bool { return fresh.Credential == "k-fresh" })
}

func TestUnknownMethodAndBadMessages(t *testing.T) {
	c := serve(t, &fakeAgent{})
	c.initialize()
	if e := c.call(1, "teleport", nil, nil); e == nil || e.Code != CodeMethodNotFound {
		t.Fatalf("unknown: %+v", e)
	}
	c.sendRaw(`{not json`)
	if rep := c.read(); rep.Error == nil || rep.Error.Code != CodeParseError || string(rep.ID) != "null" {
		t.Fatalf("parse error: %+v", rep)
	}
	c.sendRaw(`[{"jsonrpc":"2.0","id":1,"method":"verify"}]`)
	if rep := c.read(); rep.Error == nil || rep.Error.Code != CodeInvalidRequest {
		t.Fatalf("batch: %+v", rep)
	}
	c.sendRaw(`{"jsonrpc":"1.0","id":"v","method":"verify"}`)
	if rep := c.read(); rep.Error == nil || rep.Error.Code != CodeInvalidRequest || string(rep.ID) != `"v"` {
		t.Fatalf("wrong version: %+v", rep)
	}
	c.sendRaw(`{"jsonrpc":"2.0","id":{"x":1},"method":"verify"}`)
	if rep := c.read(); rep.Error == nil || rep.Error.Code != CodeInvalidRequest || string(rep.ID) != "null" {
		t.Fatalf("object id: %+v", rep)
	}
	c.sendRaw(`{"jsonrpc":"2.0","id":5,"method":"verify","params":"oops"}`)
	if rep := c.read(); rep.Error == nil || rep.Error.Code != CodeInvalidParams {
		t.Fatalf("bad params: %+v", rep)
	}
	// A notification is never answered, not even for a request method: the next answer is the next request's.
	c.sendRaw(`{"jsonrpc":"2.0","method":"send","params":{"credential":"k","client_id":"c"}}`)
	c.sendRaw(`{"jsonrpc":"2.0","method":"whatever"}`)
	c.sendRaw(``)
	// Ids are echoed verbatim, strings and numbers alike.
	c.sendRaw(`{"jsonrpc":"2.0","id":"req-é","method":"verify","params":{"credential":"k"}}`)
	if rep := c.read(); rep.Error != nil || string(rep.ID) != `"req-é"` {
		t.Fatalf("string id: %+v %s", rep.Error, rep.ID)
	}
	c.sendRaw(`{"jsonrpc":"2.0","id":12.5,"method":"verify","params":{"credential":"k"}}`)
	if rep := c.read(); rep.Error != nil || string(rep.ID) != `12.5` {
		t.Fatalf("number id: %+v %s", rep.Error, rep.ID)
	}
}

func TestRefusalMapping(t *testing.T) {
	refusals := []error{
		&Error{Code: ReasonRateLimited, HTTPStatus: 429, Retryable: true, RetryAfter: 1500 * time.Millisecond},
		fmt.Errorf("wrapped: %w", &Error{Code: ReasonRateLimited, HTTPStatus: 429, Retryable: true, RetryAfter: 1500 * time.Millisecond}),
	}
	for i, refusal := range refusals {
		c := serve(t, &fakeAgent{send: func(context.Context, SendParams) (SendResult, error) { return SendResult{}, refusal }})
		c.initialize()
		e := c.call(i, MethodSend, SendParams{Credential: secret, ClientID: "c"}, nil)
		if e == nil || e.Code != CodeRefused || e.Data == nil {
			t.Fatalf("error %+v", e)
		}
		want := ErrorData{Code: ReasonRateLimited, HTTPStatus: 429, Retryable: true, RetryAfterMs: 1500}
		if *e.Data != want || e.Message != "refused: RATE_LIMITED (HTTP 429)" {
			t.Fatalf("error %+v data %+v", e, *e.Data)
		}
	}
	// A code that is not a reason code is not passed on.
	c := serve(t, &fakeAgent{send: func(_ context.Context, p SendParams) (SendResult, error) {
		return SendResult{}, Refuse("bad key " + p.Credential)
	}})
	c.initialize()
	e := c.call(1, MethodSend, SendParams{Credential: secret, ClientID: "c"}, nil)
	if e == nil || e.Code != CodeRefused || e.Data.Code != ReasonUpstreamError || strings.Contains(e.Message, secret) {
		t.Fatalf("error %+v", e)
	}
}

func TestInternalErrorsDoNotLeakTheCredential(t *testing.T) {
	c := serve(t, &fakeAgent{
		send: func(_ context.Context, p SendParams) (SendResult, error) {
			return SendResult{}, fmt.Errorf("service said: bad token %s", p.Credential)
		},
		verify: func(_ context.Context, credential string) (Account, error) {
			panic("cannot use " + credential)
		},
	})
	c.initialize()
	c.request(1, MethodSend, SendParams{Credential: secret, ClientID: "c"})
	rep := c.read()
	if rep.Error == nil || rep.Error.Code != CodeInternalError || rep.Error.Data != nil {
		t.Fatalf("send: %+v", rep.Error)
	}
	c.request(2, MethodVerify, CredentialParams{Credential: secret})
	rep2 := c.read()
	if rep2.Error == nil || rep2.Error.Code != CodeInternalError {
		t.Fatalf("verify: %+v", rep2.Error)
	}
	for _, s := range []string{rep.Error.Message, rep2.Error.Message, c.logs.String()} {
		if strings.Contains(s, secret) {
			t.Fatalf("credential leaked: %q", s)
		}
	}
	if !strings.Contains(c.logs.String(), "bad token [credential]") || !strings.Contains(c.logs.String(), "panicked") {
		t.Fatalf("log %q", c.logs.String())
	}
	// The server survived the panic.
	if e := c.call(3, MethodListSessions, CredentialParams{Credential: "k"}, nil); e != nil {
		t.Fatalf("after panic: %+v", e)
	}
}

func TestCancelCancelsTheHandler(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan error, 1)
	c := serve(t, &fakeAgent{send: func(ctx context.Context, _ SendParams) (SendResult, error) {
		close(started)
		select {
		case <-ctx.Done():
			canceled <- ctx.Err()
			return SendResult{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return SendResult{}, errors.New("not canceled")
		}
	}})
	c.initialize()
	c.request("slow", MethodSend, SendParams{Credential: "k", ClientID: "c"})
	<-started
	c.notify(NotifyCancel, map[string]any{"id": "other"}) // not in flight: ignored
	c.notify(NotifyCancel, map[string]any{"id": "slow"})
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx error %v", err)
	}
	if rep := c.read(); rep.Error == nil || rep.Error.Code != CodeInternalError || string(rep.ID) != `"slow"` {
		t.Fatalf("answer %+v", rep)
	}
}

func TestShutdownWaitsForInFlightRequests(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	c := serve(t, &fakeAgent{send: func(ctx context.Context, p SendParams) (SendResult, error) {
		close(started)
		<-release
		if ctx.Err() != nil {
			return SendResult{}, ctx.Err()
		}
		return SendResult{ExternalID: p.ClientID}, nil
	}})
	c.initialize()
	c.request(1, MethodSend, SendParams{Credential: "k", ClientID: "c"})
	<-started
	c.request(2, MethodShutdown, nil)
	select {
	case err := <-c.done:
		t.Fatalf("ServeConn returned before the send finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if rep := c.read(); string(rep.ID) != "1" || rep.Error != nil {
		t.Fatalf("send answer %+v", rep)
	}
	if rep := c.read(); string(rep.ID) != "2" || rep.Error != nil || string(rep.Result) != "{}" {
		t.Fatalf("shutdown answer %+v %s", rep, rep.Result)
	}
	if err := c.wait(); err != nil {
		t.Fatalf("ServeConn: %v", err)
	}
}

func TestEndOfInputCancelsInFlightRequests(t *testing.T) {
	started := make(chan struct{})
	c := serve(t, &fakeAgent{send: func(ctx context.Context, _ SendParams) (SendResult, error) {
		close(started)
		<-ctx.Done()
		return SendResult{}, ctx.Err()
	}})
	c.initialize()
	c.request(1, MethodSend, SendParams{Credential: "k", ClientID: "c"})
	<-started
	c.in.Close()
	go io.Copy(io.Discard, c.out) // the canceled send still answers
	if err := c.wait(); err != nil {
		t.Fatalf("ServeConn: %v", err)
	}
}

func TestContextEndStopsServing(t *testing.T) {
	c := serve(t, &fakeAgent{})
	c.initialize()
	c.cancel()
	if err := c.wait(); !errors.Is(err, context.Canceled) {
		t.Fatalf("ServeConn: %v", err)
	}
}

func TestOversizeLineEndsTheServer(t *testing.T) {
	c := serve(t, &fakeAgent{})
	c.initialize()
	go func() {
		line := bytes.Repeat([]byte("a"), MaxFrameBytes+10)
		c.in.Write(append(line, '\n')) // fails once the server stops reading
	}()
	rep := c.read()
	if rep.Error == nil || rep.Error.Code != CodeParseError || string(rep.ID) != "null" {
		t.Fatalf("answer %+v", rep)
	}
	if err := c.wait(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("ServeConn: %v", err)
	}
}

func TestLineAtTheLimitIsRead(t *testing.T) {
	c := serve(t, &fakeAgent{})
	c.initialize()
	head := `{"jsonrpc":"2.0","id":1,"method":"verify","params":{"credential":"`
	tail := `"}}`
	line := head + strings.Repeat("k", MaxFrameBytes-len(head)-len(tail)) + tail
	go c.sendRaw(line)
	if rep := c.read(); rep.Error != nil || string(rep.ID) != "1" {
		t.Fatalf("answer %+v", rep)
	}
}

func TestConcurrentRequests(t *testing.T) {
	const n = 20
	var arrived sync.WaitGroup
	arrived.Add(n)
	all := make(chan struct{})
	go func() { arrived.Wait(); close(all) }()
	c := serve(t, &fakeAgent{send: func(ctx context.Context, p SendParams) (SendResult, error) {
		arrived.Done()
		// Every send waits until all n are being handled at once: served one at a time, this would never end.
		select {
		case <-all:
		case <-ctx.Done():
			return SendResult{}, ctx.Err()
		}
		return SendResult{ExternalID: p.ClientID}, nil
	}})
	c.initialize()
	for i := range n {
		c.request(i+1, MethodSend, SendParams{Credential: "k", ClientID: fmt.Sprint(i + 1)})
	}
	seen := map[string]bool{}
	for range n {
		rep := c.read()
		var r SendResult
		if rep.Error != nil || json.Unmarshal(rep.Result, &r) != nil || r.ExternalID != string(rep.ID) {
			t.Fatalf("answer %+v %s", rep.Error, rep.Result)
		}
		seen[string(rep.ID)] = true
	}
	if len(seen) != n {
		t.Fatalf("answers for %d ids, want %d", len(seen), n)
	}
}

func TestInvalidName(t *testing.T) {
	for _, name := range []string{"", "Echo", "x", "9lives", "has-dash"} {
		a := &namedAgent{name: name}
		if err := ServeConn(context.Background(), a, strings.NewReader(""), io.Discard); err == nil {
			t.Fatalf("name %q accepted", name)
		}
	}
}

type namedAgent struct {
	minimalAgent
	name string
}

func (n *namedAgent) Info() Info { return Info{Name: n.name} }
