package extension

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
)

type autoConfirmEnv struct {
	t         *testing.T
	h         *exttest.Host
	club      *core.Club
	space     *core.Space
	accountID string
	mainKey   string
	otherKey  string
	nowMs     *atomic.Int64
}

func newAutoConfirmEnv(t *testing.T) *autoConfirmEnv {
	return newAutoConfirmEnvWithRegistry(t, provider.NewRegistry())
}

func newAutoConfirmEnvWithRegistry(t *testing.T, registry *provider.Registry) *autoConfirmEnv {
	t.Helper()
	now := &atomic.Int64{}
	now.Store(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC).UnixMilli())
	club := core.New(core.Options{Registry: registry, FollowUps: []time.Duration{},
		Now: func() time.Time { return time.UnixMilli(now.Load()) }})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"demo_echo":true}`))
	act(t, h, pageState{Page: pagePair, Provider: echo.Name}, actPair, map[string]string{fieldCredential: demoCredential})
	space, err := club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	status, err := space.Status(context.Background())
	if err != nil || len(status.Accounts) != 1 {
		t.Fatalf("accounts: %+v %v", status.Accounts, err)
	}
	id := status.Accounts[0].AccountID
	sessions, err := space.Sessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var mainKey string
	for _, sess := range sessions.Sessions {
		if sess.CanSend {
			mainKey = sess.SessionKey
			break
		}
	}
	if mainKey == "" {
		t.Fatalf("no writable session: %+v", sessions.Sessions)
	}
	otherKey := core.SessionKey(echo.Name, id, "second")
	if _, err := space.Store().UpsertSessions(context.Background(), []store.Session{{
		SessionKey: otherKey,
		AccountID:  id,
		Provider:   echo.Name,
		ExternalID: "second",
		Title:      "第二对话",
		Kind:       protocol.KindMain,
		CanSend:    true,
		RankTimeMs: now.Load(),
	}}, now.Load()); err != nil {
		t.Fatal(err)
	}
	return &autoConfirmEnv{t: t, h: h, club: club, space: space, accountID: id,
		mainKey: mainKey, otherKey: otherKey, nowMs: now}
}

func (e *autoConfirmEnv) describe(name string, args any, approvalProtocol string) (wire.ConnectorDescribeResult, error) {
	return e.describeAs(name, args, approvalProtocol, "", "", attendedOrigin)
}

func (e *autoConfirmEnv) describeAs(name string, args any, approvalProtocol, track, trackKind string,
	origin wire.ConnectorOriginDeviceID) (wire.ConnectorDescribeResult, error) {
	e.t.Helper()
	raw, _ := json.Marshal(args)
	var out wire.ConnectorDescribeResult
	err := e.h.Call("connector.actions.describe", wire.ConnectorCallParams{
		Contribution: Connector, Name: name, Args: raw, ApprovalProtocol: approvalProtocol,
		Track: track, TrackKind: trackKind, OriginDeviceID: origin,
	}, &out)
	return out, err
}

func (e *autoConfirmEnv) do(name, requestID, approvalMode, approvalToken string, args any, trackKind string) (wire.ConnectorCallResult, error) {
	return e.doAs(name, requestID, approvalMode, approvalToken, args, "", trackKind, attendedOrigin)
}

func (e *autoConfirmEnv) doAs(name, requestID, approvalMode, approvalToken string, args any, track, trackKind string,
	origin wire.ConnectorOriginDeviceID) (wire.ConnectorCallResult, error) {
	e.t.Helper()
	raw, _ := json.Marshal(args)
	var out wire.ConnectorCallResult
	err := e.h.Call("connector.actions.do", wire.ConnectorDoParams{
		Contribution: Connector, Name: name, Args: raw, RequestID: requestID,
		ApprovalMode: approvalMode, ApprovalToken: approvalToken, Track: track, TrackKind: trackKind,
		OriginDeviceID: origin,
	}, &out)
	return out, err
}

func (e *autoConfirmEnv) setControl(level core.Control) {
	e.t.Helper()
	setControl(e.t, e.club, e.accountID, level)
}

func (e *autoConfirmEnv) grantLease(sessionKey string, maxTurns int, background bool) protocol.FollowLease {
	e.t.Helper()
	lease, err := e.space.GrantFollowLease(context.Background(), protocol.GrantFollowLeaseParams{
		AccountID: e.accountID, SessionKey: sessionKey, TTL: "2h", MaxTurns: maxTurns, AllowBackground: background,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return lease
}

func (e *autoConfirmEnv) usedTurns(leaseID string) int {
	e.t.Helper()
	lease, ok, err := e.space.Store().FollowLease(context.Background(), leaseID)
	if err != nil || !ok {
		e.t.Fatalf("lease %s: %+v %v", leaseID, lease, err)
	}
	return lease.UsedTurns
}

func (e *autoConfirmEnv) messageCount(sessionKey string) int {
	e.t.Helper()
	page, err := e.space.Messages(context.Background(), protocol.MessagesParams{SessionKey: sessionKey, Limit: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	return len(page.Messages)
}

func TestManifestConfirmFloorCoversEveryClubWrite(t *testing.T) {
	var manifest struct {
		Contributes struct {
			Connectors []struct {
				ID            string   `json:"id"`
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(pac.Manifest, &manifest); err != nil {
		t.Fatal(err)
	}
	var patterns []string
	for _, connector := range manifest.Contributes.Connectors {
		if connector.ID == Connector {
			patterns = connector.ConfirmAlways
		}
	}
	if len(patterns) == 0 {
		t.Fatal("club has no confirm_always floor")
	}
	always := func(action string) bool {
		for _, pattern := range patterns {
			if ok, _ := path.Match(pattern, action); ok {
				return true
			}
		}
		return false
	}
	// A broad connector_gate allow can only be clamped by this manifest list. The confirm floor must therefore cover
	// every advertised write, not just repository writes, at every control level that may reach the hub gate.
	var writes wire.ConnectorTools
	if err := startHost(t, pac.Manifest, exttest.Serve(t, Program(
		core.New(core.Options{Registry: provider.NewRegistry()}), pac.Version())), nil).
		Call("connector.actions.list", wire.ConnectorParams{Contribution: Connector}, &writes); err != nil {
		t.Fatal(err)
	}
	if len(writes.Tools) == 0 {
		t.Fatal("club advertises no writes")
	}
	for _, level := range []core.Control{core.ControlConfirm, core.ControlFollow, core.ControlAuto} {
		for _, tool := range writes.Tools {
			if !strings.HasPrefix(tool.Name, "club_agent_") && !strings.HasPrefix(tool.Name, "club_drive_") &&
				!strings.HasPrefix(tool.Name, "club_mcp_") {
				t.Errorf("%s write %q escaped the club_agent_/club_drive_/club_mcp_ namespace", level, tool.Name)
			}
			// club_agent_action_approve_safe is intentionally excluded from confirm_always because Go's deterministic
			// read-only command whitelist and live DOM fingerprint guard it directly (see action_tools_test.go).
			// club_agent_always_allow_revoke only takes a permission back: it needs no card, by design.
			if tool.Name == toolActionApproveSafe || tool.Name == toolAlwaysAllowRevoke {
				continue
			}
			if !always(tool.Name) {
				t.Errorf("%s: a broad allow rule would bypass confirmation for %s (confirm_always %v)",
					level, tool.Name, patterns)
			}
		}
	}
}

func TestAutoConfirmControlLevels(t *testing.T) {
	e := newAutoConfirmEnv(t)

	e.setControl(core.ControlConfirm)
	if got, err := e.describe(toolSend, map[string]any{"session_key": e.mainKey, "text": "confirm"},
		autoConfirmProtocolV1); err != nil || got.AutoConfirm != nil {
		t.Fatalf("confirm must never issue an auto-confirm credential: %+v %v", got.AutoConfirm, err)
	}

	e.setControl(core.ControlFollow)
	if got, err := e.describe(toolSend, map[string]any{"session_key": e.mainKey, "text": "no lease"},
		autoConfirmProtocolV1); err != nil || got.AutoConfirm != nil {
		t.Fatalf("follow without a lease must fall back to the card: %+v %v", got.AutoConfirm, err)
	}

	e.grantLease(e.mainKey, 5, false)
	got, err := e.describe(toolSend, map[string]any{"session_key": e.mainKey, "text": "leased"},
		autoConfirmProtocolV1)
	if err != nil || got.AutoConfirm == nil || got.AutoConfirm.Token == "" {
		t.Fatalf("follow with an exact lease should negotiate a credential: %+v %v", got, err)
	}
	if !got.AutoConfirm.ExpiresAt.After(time.UnixMilli(e.nowMs.Load())) ||
		got.AutoConfirm.ExpiresAt.After(time.UnixMilli(e.nowMs.Load()).Add(autoConfirmTTL)) {
		t.Fatalf("credential expiry %s is outside the short TTL", got.AutoConfirm.ExpiresAt)
	}
	if got, err := e.describe(toolSend, map[string]any{"session_key": e.mainKey, "text": "not negotiated"},
		""); err != nil || got.AutoConfirm != nil {
		t.Fatalf("no approval_protocol must never return a credential: %+v %v", got.AutoConfirm, err)
	}
	if got, err := e.describe(toolSend, map[string]any{"session_key": e.otherKey, "text": "other session"},
		autoConfirmProtocolV1); err != nil || got.AutoConfirm != nil {
		t.Fatalf("a lease on another session must not issue a credential: %+v %v", got.AutoConfirm, err)
	}

	e.setControl(core.ControlAuto)
	if got, err := e.describe(toolSend, map[string]any{"session_key": e.mainKey, "text": "auto"},
		autoConfirmProtocolV1); err != nil || got.AutoConfirm == nil {
		t.Fatalf("auto with a hub policy should negotiate a credential: %+v %v", got, err)
	}
}

func TestPermissionToolCopyDistinguishesUnattendedRefusal(t *testing.T) {
	for _, level := range []core.Control{core.ControlFollow, core.ControlAuto} {
		got := levelWords(level)
		for _, want := range []string{"有在线设备来源的调用仍逐次确认", "无人值守写入拒绝"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s copy lacks %q: %s", level, want, got)
			}
		}
	}
}

func TestAutoConfirmCredentialBindingAndOneUse(t *testing.T) {
	e := newAutoConfirmEnv(t)
	e.setControl(core.ControlAuto)
	args := map[string]any{"session_key": e.mainKey, "text": "bound text"}

	tokenFor := func() string {
		e.t.Helper()
		got, err := e.describe(toolSend, args, autoConfirmProtocolV1)
		if err != nil || got.AutoConfirm == nil {
			e.t.Fatalf("describe: %+v %v", got, err)
		}
		return got.AutoConfirm.Token
	}

	// The same token cannot be replayed on another action.
	if _, err := e.do(toolRead, "wrong-action", wire.ConnectorApprovalModeAutoConfirm, tokenFor(),
		map[string]any{"session_key": e.mainKey}, ""); err == nil {
		t.Fatal("a credential was accepted for another action")
	}

	// The exact raw args are bound too; a mismatch consumes the credential and writes nothing.
	if _, err := e.do(toolSend, "wrong-args", wire.ConnectorApprovalModeAutoConfirm, tokenFor(),
		map[string]any{"session_key": e.mainKey, "text": "changed"}, ""); err == nil {
		t.Fatal("a credential was accepted for different raw args")
	}
	if _, err := e.do(toolSend, "mismatch-replay", wire.ConnectorApprovalModeAutoConfirm, tokenFor(),
		args, ""); err != nil {
		t.Fatalf("a fresh credential should still work after a mismatched one: %v", err)
	}

	token := tokenFor()
	if _, err := e.do(toolSend, "one-use", wire.ConnectorApprovalModeAutoConfirm, token, args, ""); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if _, err := e.do(toolSend, "one-use-replay", wire.ConnectorApprovalModeAutoConfirm, token, args, ""); err == nil {
		t.Fatal("a single-use credential was accepted twice")
	}

	expired := tokenFor()
	e.nowMs.Add(int64(autoConfirmTTL/time.Millisecond) + 1)
	if _, err := e.do(toolSend, "expired", wire.ConnectorApprovalModeAutoConfirm, expired, args, ""); err == nil {
		t.Fatal("an expired credential was accepted")
	}

	if _, err := e.do(toolSend, "partial-approval", wire.ConnectorApprovalModeAutoConfirm, "", args, ""); err == nil {
		t.Fatal("approval_mode without approval_token was accepted")
	}
}

func TestFollowLeaseTurnConsumedOnlyForAcceptedAutoConfirm(t *testing.T) {
	e := newAutoConfirmEnv(t)
	e.setControl(core.ControlFollow)
	lease := e.grantLease(e.mainKey, 3, false)
	args := map[string]any{"session_key": e.mainKey, "text": "leased turn"}

	// The ordinary card path does not consume a lease turn.
	if _, err := e.describe(toolSend, args, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.do(toolSend, "card-confirmed", "", "", args, ""); err != nil {
		t.Fatal(err)
	}
	if used := e.usedTurns(lease.LeaseID); used != 0 {
		t.Fatalf("a phone-confirmed send consumed %d lease turn(s)", used)
	}

	// An accepted guarded auto-confirm consumes exactly one.
	got, err := e.describe(toolSend, args, autoConfirmProtocolV1)
	if err != nil || got.AutoConfirm == nil {
		t.Fatalf("describe: %+v %v", got, err)
	}
	if _, err := e.do(toolSend, "auto-confirmed", wire.ConnectorApprovalModeAutoConfirm,
		got.AutoConfirm.Token, args, ""); err != nil {
		t.Fatal(err)
	}
	if used := e.usedTurns(lease.LeaseID); used != 1 {
		t.Fatalf("accepted auto-confirm used %d lease turns, want 1", used)
	}

	// A rejected token does not consume a lease turn.
	got, err = e.describe(toolSend, args, autoConfirmProtocolV1)
	if err != nil || got.AutoConfirm == nil {
		t.Fatalf("describe again: %+v %v", got, err)
	}
	if _, err := e.do(toolSend, "bad-bind", wire.ConnectorApprovalModeAutoConfirm, got.AutoConfirm.Token,
		map[string]any{"session_key": e.mainKey, "text": "different"}, ""); err == nil {
		t.Fatal("mismatched auto-confirm succeeded")
	}
	if used := e.usedTurns(lease.LeaseID); used != 1 {
		t.Fatalf("rejected auto-confirm consumed a lease turn: %d", used)
	}
}

func TestGuardedAutoConfirmCoversAllThreeWrites(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry()})
	tool := &tools{club: club}
	now := club.Now()
	cases := []struct {
		name    string
		args    string
		op      core.Operation
		session string
		lease   string
	}{
		{toolSend, `{"session_key":"s","text":"x"}`, core.OpSend, "s", "fl_1"},
		{toolStart, `{"account_id":"a","text":"x"}`, core.OpStart, "", ""},
		{toolInterrupt, `{"session_key":"s"}`, core.OpInterrupt, "s", "fl_1"},
	}
	for _, tc := range cases {
		for _, level := range []core.Control{core.ControlAuto, core.ControlFollow} {
			if level == core.ControlFollow && tc.op == core.OpStart {
				continue
			}
			grant := tool.issueAutoConfirm(wire.ConnectorCallParams{
				Name: tc.name, Args: json.RawMessage(tc.args), ApprovalProtocol: autoConfirmProtocolV1,
			}, autoConfirmRecord{
				accountID: "a", sessionKey: tc.session, leaseID: tc.lease, level: level, operation: tc.op,
			}, core.Allow)
			if grant == nil {
				t.Fatalf("%s at %s did not issue a credential", tc.name, level)
			}
			if _, ok := tool.autoConfirms.take(grant.Token, tc.name, json.RawMessage(tc.args),
				now); !ok {
				t.Fatalf("%s at %s credential did not bind", tc.name, level)
			}
		}
	}
}

func TestUnattendedNeedsPositiveOrigin(t *testing.T) {
	if !isUnattended("main", "", "") {
		t.Fatal("a main-track call without a hub-verified origin was treated as attended")
	}
	if isUnattended("main", "", string(attendedOrigin)) {
		t.Fatal("a main-track call with a paired-device origin was treated as unattended")
	}
	if !isUnattended("main", "scheduled", string(attendedOrigin)) {
		t.Fatal("an explicitly scheduled call was treated as attended")
	}
}

func TestScheduledMainWithoutOriginCannotAutoConfirmFollow(t *testing.T) {
	e := newAutoConfirmEnv(t)
	e.setControl(core.ControlFollow)
	lease := e.grantLease(e.mainKey, 2, false)
	args := map[string]any{"session_key": e.mainKey, "text": "scheduled follow"}
	before := e.messageCount(e.mainKey)

	d, err := e.describeAs(toolSend, args, autoConfirmProtocolV1, "main", "", "")
	if err == nil {
		t.Fatalf("scheduled main without origin was described: %+v", d)
	}
	if d.AutoConfirm != nil {
		t.Fatal("scheduled main without origin received an auto-confirm credential")
	}
	if _, err := e.doAs(toolSend, "scheduled-main", "", "", args, "main", "", ""); err == nil {
		t.Fatal("scheduled main without origin wrote a follow message")
	}
	if used := e.usedTurns(lease.LeaseID); used != 0 {
		t.Fatalf("scheduled follow consumed %d lease turn(s)", used)
	}
	if after := e.messageCount(e.mainKey); after != before {
		t.Fatalf("scheduled follow wrote a message: %d -> %d", before, after)
	}
}

func TestFollowAutoSwitchUsesCurrentLevelLeaseBinding(t *testing.T) {
	e := newAutoConfirmEnv(t)
	e.setControl(core.ControlFollow)
	lease := e.grantLease(e.mainKey, 3, false)
	followArgs := map[string]any{"session_key": e.mainKey, "text": "follow before auto"}
	oldFollow, err := e.describe(toolSend, followArgs, autoConfirmProtocolV1)
	if err != nil || oldFollow.AutoConfirm == nil {
		t.Fatalf("follow describe: %+v %v", oldFollow, err)
	}

	e.setControl(core.ControlAuto)
	if active, ok, err := e.space.Store().ActiveFollowLease(context.Background(), e.mainKey, e.nowMs.Load()); err != nil || !ok {
		t.Fatalf("switch to auto should leave the lease active: %+v %v", active, err)
	}
	autoArgs := map[string]any{"session_key": e.mainKey, "text": "auto after follow"}
	auto, err := e.describe(toolSend, autoArgs, autoConfirmProtocolV1)
	if err != nil || auto.AutoConfirm == nil {
		t.Fatalf("auto describe: %+v %v", auto, err)
	}
	if _, err := e.do(toolSend, "follow-to-auto", wire.ConnectorApprovalModeAutoConfirm,
		auto.AutoConfirm.Token, autoArgs, ""); err != nil {
		t.Fatalf("auto send after follow: %v", err)
	}
	if used := e.usedTurns(lease.LeaseID); used != 0 {
		t.Fatalf("auto send consumed the leftover follow lease: %d", used)
	}
	if _, err := e.do(toolSend, "stale-follow-token", wire.ConnectorApprovalModeAutoConfirm,
		oldFollow.AutoConfirm.Token, followArgs, ""); err == nil {
		t.Fatal("a follow credential was accepted after switching to auto")
	}

	e.setControl(core.ControlFollow)
	followArgs = map[string]any{"session_key": e.mainKey, "text": "follow again"}
	again, err := e.describe(toolSend, followArgs, autoConfirmProtocolV1)
	if err != nil || again.AutoConfirm == nil {
		t.Fatalf("follow describe after auto: %+v %v", again, err)
	}
	if _, err := e.do(toolSend, "auto-to-follow", wire.ConnectorApprovalModeAutoConfirm,
		again.AutoConfirm.Token, followArgs, ""); err != nil {
		t.Fatalf("follow send after auto: %v", err)
	}
	if used := e.usedTurns(lease.LeaseID); used != 1 {
		t.Fatalf("follow send after auto used %d lease turns, want 1", used)
	}
}

type interruptibleEcho struct {
	*echo.Provider
	interrupted atomic.Int64
}

func (p *interruptibleEcho) Capabilities() []provider.Capability {
	return append(p.Provider.Capabilities(), provider.CapInterrupt)
}

func (p *interruptibleEcho) Interrupt(context.Context, string, provider.SessionRef) error {
	p.interrupted.Add(1)
	return nil
}

func TestInterruptThenBindsTheSendOperation(t *testing.T) {
	old := slices.Clone(protocol.ClubStubMethods)
	t.Cleanup(func() { protocol.ClubStubMethods = old })
	protocol.ClubStubMethods = slices.DeleteFunc(protocol.ClubStubMethods, func(method string) bool {
		return method == protocol.MethodClubSessionsInterrupt
	})

	prov := &interruptibleEcho{Provider: echo.New()}
	e := newAutoConfirmEnvWithRegistry(t, provider.NewRegistry(prov))
	e.setControl(core.ControlAuto)
	args := map[string]any{"session_key": e.mainKey, "then": "follow up after interrupt"}
	before := e.messageCount(e.mainKey)
	d, err := e.describe(toolInterrupt, args, autoConfirmProtocolV1)
	if err != nil || d.AutoConfirm == nil {
		t.Fatalf("interrupt+then describe: %+v %v", d, err)
	}
	if _, err := e.do(toolInterrupt, "interrupt-then", wire.ConnectorApprovalModeAutoConfirm,
		d.AutoConfirm.Token, args, ""); err != nil {
		t.Fatalf("interrupt+then do: %v", err)
	}
	if got := prov.interrupted.Load(); got != 1 {
		t.Fatalf("interrupt called %d times, want 1", got)
	}
	if after := e.messageCount(e.mainKey); after <= before {
		t.Fatalf("interrupt+then did not send its follow-up: %d -> %d", before, after)
	}
}

func TestBackgroundFollowNeedsGuardedAutoConfirm(t *testing.T) {
	e := newAutoConfirmEnv(t)
	e.setControl(core.ControlFollow)
	lease := e.grantLease(e.mainKey, 2, true)
	args := map[string]any{"session_key": e.mainKey, "text": "background follow"}

	if _, err := e.do(toolSend, "background-no-token", "", "", args, "background"); err == nil {
		t.Fatal("a background follow write ran without a guarded auto-confirm credential")
	}
	if used := e.usedTurns(lease.LeaseID); used != 0 {
		t.Fatalf("rejected background write consumed %d lease turns", used)
	}

	got, err := e.describeAs(toolSend, args, autoConfirmProtocolV1, "", "background", "")
	if err != nil || got.AutoConfirm == nil {
		t.Fatalf("background describe: %+v %v", got, err)
	}
	if _, err := e.doAs(toolSend, "background-token", wire.ConnectorApprovalModeAutoConfirm,
		got.AutoConfirm.Token, args, "", "background", ""); err != nil {
		t.Fatal(err)
	}
	if used := e.usedTurns(lease.LeaseID); used != 1 {
		t.Fatalf("background auto-confirm used %d lease turns, want 1", used)
	}
}
