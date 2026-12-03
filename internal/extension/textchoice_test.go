package extension

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

// Choices at the end of a reply (Muse draws its quick replies as plain lines) are a pending action: read, inspected
// and picked with option:N, which sends the option back as the owner's reply; a stale fingerprint is refused.
func TestReplyTextChoiceReadInspectResolve(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"demo_echo":true}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: demoCredential})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, club, acct.AccountID, core.ControlConfirm)
	key := core.SessionKey(echo.Name, acct.AccountID, "main")
	// echo answers "echo: <text>": its reply ends with the bare choices.
	if _, err := space.Send(ctx, protocol.SendParams{SessionKey: key, ClientID: "00000000-0000-4000-8000-000000000001",
		Text: "你点一下想怎么弄就行。\n\n蛋糕和晚饭都要\n只要蛋糕\n已经有安排了"}); err != nil {
		t.Fatal(err)
	}
	call := func(method, name, reqID string, args any) (string, error) {
		raw, _ := json.Marshal(args)
		switch method {
		case "describe":
			var res wire.ConnectorDescribeResult
			err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res)
			return res.Action.Name + "\n" + res.Summary, err
		case "do":
			var res wire.ConnectorCallResult
			err := h.Call("connector.actions.do", wire.ConnectorDoParams{Contribution: Connector, Name: name, Args: raw, RequestID: reqID}, &res)
			return res.Text, err
		}
		var res wire.ConnectorCallResult
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res)
		return res.Text, err
	}
	read, err := call("tool", toolRead, "", map[string]any{"session_key": key})
	if err != nil || !strings.Contains(read, `"source":"reply_text"`) || !strings.Contains(read, `"options":["蛋糕和晚饭都要","只要蛋糕","已经有安排了"]`) || !strings.Contains(read, `"status":"waiting"`) {
		t.Fatalf("read: %v\n%s", err, read)
	}
	insp, err := call("tool", toolActionInspect, "", map[string]any{"session_key": key})
	if err != nil || !strings.Contains(insp, "option:N") {
		t.Fatalf("inspect: %v\n%s", err, insp)
	}
	fp := regexp.MustCompile(`"card_fingerprint":"(tcf1_[0-9a-f]+)"`).FindStringSubmatch(insp)
	if fp == nil {
		t.Fatalf("no fingerprint: %s", insp)
	}
	args := map[string]any{"session_key": key, "decision": "option:2", "card_fingerprint": fp[1]}
	if d, err := call("describe", toolActionResolve, "", args); err != nil || !strings.Contains(d, "只要蛋糕") {
		t.Fatalf("describe: %v\n%s", err, d)
	}
	if _, err := call("describe", toolActionResolve, "", map[string]any{"session_key": key, "decision": "allow", "card_fingerprint": fp[1]}); err == nil {
		t.Fatal("allow on a choice accepted")
	}
	out, err := call("do", toolActionResolve, "req-pick-1", args)
	if err != nil || !strings.Contains(out, "已选「只要蛋糕」") {
		t.Fatalf("do: %v\n%s", err, out)
	}
	msgs, _, _ := space.Store().Messages(ctx, key, 5, nil)
	sent := false
	for _, m := range msgs {
		if m.Role == protocol.RoleUser && strings.TrimSpace(textOf(m.Blocks)) == "只要蛋糕" {
			sent = true
		}
	}
	if !sent {
		t.Fatalf("the option was not sent: %+v", msgs)
	}
	// The reply changed (echo answered the pick): the old fingerprint is refused.
	if _, err := call("describe", toolActionResolve, "", args); err == nil {
		t.Fatal("stale fingerprint accepted")
	}
}

func textOf(blocks []protocol.Block) string {
	var b strings.Builder
	for _, x := range blocks {
		b.WriteString(x.Text)
	}
	return b.String()
}
