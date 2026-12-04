package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/pluginsdk"
)

const cred = "echo-agent-12345678"

// client is the host's end of the plugin, served in-process.
type client struct {
	t   *testing.T
	in  *io.PipeWriter
	out *bufio.Scanner
	id  int
}

type rpcError struct {
	Code    int                  `json:"code"`
	Message string               `json:"message"`
	Data    *pluginsdk.ErrorData `json:"data"`
}

func start(t *testing.T) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := pluginsdk.ServeConn(context.Background(), newEchoAgent(), inR, outW)
		outW.Close()
		done <- err
	}()
	c := &client{t: t, in: inW, out: bufio.NewScanner(outR)}
	c.out.Buffer(nil, pluginsdk.MaxFrameBytes+1)
	t.Cleanup(func() {
		inW.Close()
		if err := <-done; err != nil {
			t.Errorf("ServeConn: %v", err)
		}
	})
	var init pluginsdk.InitializeResult
	if e := c.call(pluginsdk.MethodInitialize, pluginsdk.InitializeParams{ProtocolVersions: []int{1}}, &init); e != nil {
		t.Fatalf("initialize: %+v", e)
	}
	if init.Name != "echo_agent" || init.Label != "Echo Agent" || init.Version != "0.1.0" || init.CredentialHint == "" ||
		strings.Join(init.Capabilities, " ") != "quota confirm_send live_state start models" {
		t.Fatalf("initialize result %+v", init)
	}
	return c
}

// call makes one request and waits for its answer: requests go one at a time here, so answers come in order.
func (c *client) call(method string, params, result any) *rpcError {
	c.t.Helper()
	c.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.t.Fatalf("write: %v", err)
	}
	if !c.out.Scan() {
		c.t.Fatalf("no answer: %v", c.out.Err())
	}
	var rep struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(c.out.Bytes(), &rep); err != nil || rep.ID != c.id {
		c.t.Fatalf("answer %s: %v", c.out.Bytes(), err)
	}
	if rep.Error == nil && result != nil {
		if err := json.Unmarshal(rep.Result, result); err != nil {
			c.t.Fatalf("result %s: %v", rep.Result, err)
		}
	}
	return rep.Error
}

// refused checks that e is a refusal with code and status.
func refused(t *testing.T, what string, e *rpcError, code string, status int) {
	t.Helper()
	if e == nil || e.Code != pluginsdk.CodeRefused || e.Data == nil || e.Data.Code != code || e.Data.HTTPStatus != status {
		t.Fatalf("%s: got %+v, want refusal %s (%d)", what, e, code, status)
	}
}

func send(text, clientID string) pluginsdk.SendParams {
	return pluginsdk.SendParams{Credential: cred, Session: pluginsdk.SessionRef{ExternalID: "main"}, ClientID: clientID,
		Text: text}
}

func TestVerifyAndSessions(t *testing.T) {
	c := start(t)
	for _, bad := range []string{"", "echo-agent-", "wrong-prefix-12345678"} {
		refused(t, "verify "+bad, c.call(pluginsdk.MethodVerify, pluginsdk.CredentialParams{Credential: bad}, nil),
			pluginsdk.ReasonAuthFailed, 401)
	}
	var acct pluginsdk.Account
	if e := c.call(pluginsdk.MethodVerify, pluginsdk.CredentialParams{Credential: cred}, &acct); e != nil {
		t.Fatalf("verify: %+v", e)
	}
	if acct.ExternalAccountID == "" || strings.Contains(acct.ExternalAccountID, "12345678") {
		t.Fatalf("account %+v", acct)
	}
	var other pluginsdk.Account
	c.call(pluginsdk.MethodVerify, pluginsdk.CredentialParams{Credential: cred + "9"}, &other)
	if other.ExternalAccountID == acct.ExternalAccountID {
		t.Fatal("two credentials share an account")
	}

	var sessions pluginsdk.SessionsResult
	c.call(pluginsdk.MethodListSessions, pluginsdk.CredentialParams{Credential: cred}, &sessions)
	if len(sessions.Sessions) != 2 || !sessions.Sessions[0].CanSend || sessions.Sessions[1].CanSend ||
		sessions.Sessions[1].Kind != pluginsdk.KindSide {
		t.Fatalf("sessions %+v", sessions)
	}
	var msgs pluginsdk.MessagesResult
	c.call(pluginsdk.MethodListMessages, pluginsdk.ListMessagesParams{Credential: cred,
		Session: pluginsdk.SessionRef{ExternalID: "notes"}}, &msgs)
	if len(msgs.Messages) != 1 || msgs.Messages[0].Blocks[0].Text != "This session is read-only." {
		t.Fatalf("notes %+v", msgs)
	}
}

func TestSend(t *testing.T) {
	c := start(t)
	var r pluginsdk.SendResult
	if e := c.call(pluginsdk.MethodSend, send("hello", "c1"), &r); e != nil {
		t.Fatalf("send: %+v", e)
	}
	if r.Status != pluginsdk.StatusSent || len(r.Messages) != 2 || r.Messages[1].Blocks[0].Text != "echo: hello" ||
		r.ExternalID != r.Messages[0].ExternalID {
		t.Fatalf("send result %+v", r)
	}
	// The same client id again is stored once.
	var again pluginsdk.SendResult
	c.call(pluginsdk.MethodSend, send("hello", "c1"), &again)
	if again.Status != pluginsdk.StatusSent || again.ExternalID != r.ExternalID {
		t.Fatalf("resend %+v", again)
	}
	var msgs pluginsdk.MessagesResult
	c.call(pluginsdk.MethodListMessages, pluginsdk.ListMessagesParams{Credential: cred,
		Session: pluginsdk.SessionRef{ExternalID: "main"}}, &msgs)
	if len(msgs.Messages) != 2 {
		t.Fatalf("messages %+v", msgs)
	}

	refused(t, "#fail", c.call(pluginsdk.MethodSend, send("please #fail", "c2"), nil), "ECHO_REFUSED", 400)
	ro := send("hi", "c3")
	ro.Session.ExternalID = "notes"
	refused(t, "read-only", c.call(pluginsdk.MethodSend, ro, nil), pluginsdk.ReasonReadOnly, 403)
	missing := send("hi", "c4")
	missing.Session.ExternalID = "nope"
	refused(t, "unknown session", c.call(pluginsdk.MethodSend, missing, nil), pluginsdk.ReasonNotFound, 404)
	badModel := send("hi", "c5")
	badModel.Model = "echo-huge"
	refused(t, "unknown model", c.call(pluginsdk.MethodSend, badModel, nil), pluginsdk.ReasonModelUnavailable, 400)
	goodModel := send("hi", "c6")
	goodModel.Model = "echo-large"
	var withModel pluginsdk.SendResult
	if c.call(pluginsdk.MethodSend, goodModel, &withModel); withModel.Model != "echo-large" {
		t.Fatalf("model %+v", withModel)
	}

	// An unconfirmed send is stored, and confirm_send then finds it.
	var unconfirmed pluginsdk.SendResult
	c.call(pluginsdk.MethodSend, send("maybe #unconfirmed", "c7"), &unconfirmed)
	if unconfirmed.Status != pluginsdk.StatusUnconfirmed || unconfirmed.Error != "ECHO_UNCONFIRMED" {
		t.Fatalf("unconfirmed %+v", unconfirmed)
	}
	for clientID, want := range map[string]string{"c7": pluginsdk.ConfirmSent, "c2": pluginsdk.ConfirmUnknown} {
		var conf pluginsdk.Confirmation
		c.call(pluginsdk.MethodConfirmSend, pluginsdk.ConfirmSendParams{Credential: cred,
			Session: pluginsdk.SessionRef{ExternalID: "main"}, ClientID: clientID}, &conf)
		if conf.Status != want {
			t.Fatalf("confirm %s: %+v, want %s", clientID, conf, want)
		}
	}

	// Three messages were stored (c1, c6, c7).
	var quota pluginsdk.QuotaResult
	c.call(pluginsdk.MethodReadQuota, pluginsdk.CredentialParams{Credential: cred}, &quota)
	if len(quota.Quota) != 1 || quota.Quota[0].Kind != "requests" || quota.Quota[0].Limit != 100 ||
		quota.Quota[0].Remaining != 97 || quota.Quota[0].Window != "day" {
		t.Fatalf("quota %+v", quota)
	}
	var live pluginsdk.LiveState
	if e := c.call(pluginsdk.MethodLiveState, pluginsdk.SessionParams{Credential: cred,
		Session: pluginsdk.SessionRef{ExternalID: "main"}}, &live); e != nil || live.Running {
		t.Fatalf("live state %+v %+v", e, live)
	}
}

func TestStartAndModels(t *testing.T) {
	c := start(t)
	var models pluginsdk.ModelCatalog
	c.call(pluginsdk.MethodListModels, pluginsdk.CredentialParams{Credential: cred}, &models)
	if models.Current != "echo-small" || len(models.Models) != 2 || !models.Models[0].Current || models.Models[1].ID != "echo-large" {
		t.Fatalf("models %+v", models)
	}
	refused(t, "start unknown model", c.call(pluginsdk.MethodStartSession, pluginsdk.StartParams{Credential: cred,
		Text: "hi", Model: "echo-huge"}, nil), pluginsdk.ReasonModelUnavailable, 400)

	var r pluginsdk.StartResult
	if e := c.call(pluginsdk.MethodStartSession, pluginsdk.StartParams{Credential: cred, Text: "first",
		Model: "echo-small"}, &r); e != nil {
		t.Fatalf("start: %+v", e)
	}
	if r.Session.ExternalID != "s1" || r.Session.Title != "Echo" || !r.Session.CanSend || r.Result.Model != "echo-small" ||
		len(r.Result.Messages) != 2 || r.Result.Messages[1].Blocks[0].Text != "echo: first" {
		t.Fatalf("start result %+v", r)
	}
	var titled pluginsdk.StartResult
	c.call(pluginsdk.MethodStartSession, pluginsdk.StartParams{Credential: cred, Title: "Plans", Text: "x"}, &titled)
	if titled.Session.ExternalID != "s2" || titled.Session.Title != "Plans" {
		t.Fatalf("titled %+v", titled)
	}
	var sessions pluginsdk.SessionsResult
	c.call(pluginsdk.MethodListSessions, pluginsdk.CredentialParams{Credential: cred}, &sessions)
	if len(sessions.Sessions) != 4 {
		t.Fatalf("sessions %+v", sessions)
	}
}
