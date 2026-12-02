package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
)

// openerProvider is a browser-driven provider that records the credentials OpenForUser was given.
type openerProvider struct {
	fakeActionProvider
	omu     sync.Mutex
	opened  []string
	openErr error
}

func (o *openerProvider) OpenForUser(_ context.Context, credential string) error {
	o.omu.Lock()
	defer o.omu.Unlock()
	o.opened = append(o.opened, credential)
	return o.openErr
}

func callJSON(t *testing.T, c *Club, method string, params any) (map[string]any, error) {
	t.Helper()
	raw, _ := json.Marshal(params)
	res, err := c.Call(context.Background(), DefaultSpace, method, raw)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(res)
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s answer %s: %v", method, b, err)
	}
	return out, nil
}

func TestOrcaRPCMethodsAreAnswered(t *testing.T) {
	for _, m := range []string{protocol.MethodClubBrowserMachines, protocol.MethodClubAccountsOpenBrowser,
		protocol.MethodClubActionsRead, protocol.MethodClubActionsResolve} {
		if !slices.Contains(protocol.ClubMethods, m) || slices.Contains(protocol.ClubStubMethods, m) {
			t.Errorf("%s is not an answered club method", m)
		}
	}
}

func TestClubInfoReportsBrowser(t *testing.T) {
	none := New(Options{})
	defer none.Close()
	if none.Info().Browser {
		t.Fatal("club without browser providers reports browser")
	}
	withBrowser := New(Options{Registry: provider.NewRegistry(&fakeActionProvider{})})
	defer withBrowser.Close()
	out, err := callJSON(t, withBrowser, protocol.MethodClubInfo, nil)
	if err != nil || out["browser"] != true {
		t.Fatalf("club.info = %v, %v", out, err)
	}
}

type machinesDriver struct {
	ms  []browser.Machine
	err error
}

func (d *machinesDriver) Name() string { return "stub" }
func (d *machinesDriver) Machines(context.Context) ([]browser.Machine, error) {
	return d.ms, d.err
}
func (d *machinesDriver) Run(context.Context, browser.RunRequest) (browser.RunResult, error) {
	return browser.RunResult{}, errors.New("not used")
}

func TestClubBrowserMachines(t *testing.T) {
	drv := &machinesDriver{ms: []browser.Machine{
		{MachineID: browser.OrcaMachineID, Name: "Orca 浏览器（本机）", Backend: browser.OrcaBackendName, Online: true, Ready: true},
		{MachineID: "local", Name: "Local ego lite", Backend: "ego"},
	}}
	// Two sites sharing one driver list each machine once.
	c := New(Options{Registry: provider.NewRegistry(browser.New(browser.SiteMuse, drv), browser.New(browser.SiteGeminiTasks, drv))})
	defer c.Close()
	out, err := callJSON(t, c, protocol.MethodClubBrowserMachines, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := out["machines"].([]any)
	if len(ms) != 2 {
		t.Fatalf("machines = %v", out)
	}
	first := ms[0].(map[string]any)
	if first["machine_id"] != browser.OrcaMachineID || first["backend"] != browser.OrcaBackendName || first["ready"] != true {
		t.Fatalf("first machine = %v", first)
	}

	// No browser providers: an empty list, not an error.
	empty := New(Options{})
	defer empty.Close()
	out, err = callJSON(t, empty, protocol.MethodClubBrowserMachines, nil)
	if err != nil || len(out["machines"].([]any)) != 0 {
		t.Fatalf("no browsers = %v, %v", out, err)
	}

	// Every driver failing is BROWSER_UNAVAILABLE.
	down := New(Options{Registry: provider.NewRegistry(browser.New(browser.SiteMuse, &machinesDriver{err: errors.New("persona hub not connected")}))})
	defer down.Close()
	if _, err := callJSON(t, down, protocol.MethodClubBrowserMachines, nil); protocol.ReasonOf(err) != protocol.ReasonBrowserUnavailable {
		t.Fatalf("all down = %v", err)
	}
}

func TestClubAccountsOpenBrowser(t *testing.T) {
	ctx := context.Background()
	op := &openerProvider{fakeActionProvider: fakeActionProvider{supportsAct: true}}
	c := New(Options{Registry: provider.NewRegistry(op), FollowUps: []time.Duration{}, WatchLimit: -1})
	defer c.Close()
	space, err := c.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}

	// Before pairing: the credential opens the sign-in page and is not stored.
	cred := browser.EncodeCredential(browser.Credential{MachineID: browser.OrcaMachineID, Backend: browser.OrcaBackendName, ProfileID: "work"})
	out, err := callJSON(t, c, protocol.MethodClubAccountsOpenBrowser, map[string]any{"provider": "gemini_tasks", "credential": cred})
	if err != nil || out["opened"] != true {
		t.Fatalf("open before pairing = %v, %v", out, err)
	}
	st, _ := space.Status(ctx)
	if len(st.Accounts) != 0 || len(op.opened) != 1 || op.opened[0] != cred {
		t.Fatalf("pre-pairing open stored an account or lost the credential: %v %q", st.Accounts, op.opened)
	}

	// A paired account: its own stored credential is used (2FA / human check recovery).
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	if out, err = callJSON(t, c, protocol.MethodClubAccountsOpenBrowser, map[string]any{"account_id": acct.AccountID}); err != nil || out["opened"] != true {
		t.Fatalf("open account = %v, %v", out, err)
	}
	if len(op.opened) != 2 || op.opened[1] != cred {
		t.Fatalf("opened = %q", op.opened)
	}

	// Refusals.
	if _, err := callJSON(t, c, protocol.MethodClubAccountsOpenBrowser, map[string]any{}); !isCode(err, protocol.CodeInvalid) {
		t.Fatalf("no params = %v", err)
	}
	if _, err := callJSON(t, c, protocol.MethodClubAccountsOpenBrowser, map[string]any{"provider": "gemini_tasks"}); !isCode(err, protocol.CodeInvalid) {
		t.Fatalf("no credential = %v", err)
	}
	if _, err := callJSON(t, c, protocol.MethodClubAccountsOpenBrowser, map[string]any{"account_id": "nope"}); !isCode(err, protocol.CodeNotFound) {
		t.Fatalf("unknown account = %v", err)
	}
	op.openErr = &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	if _, err := callJSON(t, c, protocol.MethodClubAccountsOpenBrowser, map[string]any{"provider": "gemini_tasks", "credential": cred}); protocol.ReasonOf(err) != provider.CodeBrowserBusy {
		t.Fatalf("busy browser = %v (%q)", err, protocol.ReasonOf(err))
	}

	// A provider that does not run in a browser.
	plain := New(Options{Registry: provider.NewRegistry(&apiOnly{})})
	defer plain.Close()
	if _, err := callJSON(t, plain, protocol.MethodClubAccountsOpenBrowser, map[string]any{"provider": "api_only", "credential": "x"}); !isCode(err, protocol.CodeUnsupported) {
		t.Fatalf("api provider = %v", err)
	}
}

type apiOnly struct{ fakeActionProvider }

func (*apiOnly) Name() string       { return "api_only" }
func (*apiOnly) Connection() string { return "api" }

func isCode(err error, code string) bool {
	var pe *protocol.Error
	return errors.As(err, &pe) && pe.Code == code
}

func TestClubActionsReadAndResolve(t *testing.T) {
	ctx := context.Background()
	fp := &fakeActionProvider{
		supportsAct: true,
		sessions: []provider.RemoteSession{
			{ExternalID: "t_wait", Title: "Deploy check", Kind: protocol.KindTask, CanSend: true, Ref: map[string]string{"status": "waiting"}},
			{ExternalID: "t_idle", Title: "Idle", Kind: protocol.KindTask, CanSend: true, Ref: map[string]string{"status": "ready"}},
		},
		card: &provider.PendingAction{SessionID: "t_wait", Kind: provider.ActionKindRunCommand, Title: "Run Command",
			Command: "rm -rf build", Summary: "Run Command: rm -rf build", AllowLabel: "Allow", DenyLabel: "Don't allow",
			Fingerprint: "gcf1_feedface"},
	}
	c := New(Options{Registry: provider.NewRegistry(fp), FollowUps: []time.Duration{}, WatchLimit: -1})
	defer c.Close()
	space, _ := c.Space(ctx, DefaultSpace)
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "cred-gemini-123456"})
	if err != nil {
		t.Fatal(err)
	}
	kWait := SessionKey("gemini_tasks", acct.AccountID, "t_wait")

	out, err := callJSON(t, c, protocol.MethodClubActionsRead, map[string]any{"session_key": kWait})
	if err != nil {
		t.Fatal(err)
	}
	action, _ := out["action"].(map[string]any)
	if action == nil || action["card_fingerprint"] != "gcf1_feedface" || action["command"] != "rm -rf build" ||
		action["safe_eligible"] != false || action["session_title"] != "Deploy check" {
		t.Fatalf("club.actions.read = %v", out)
	}

	// A card that changed since it was read is never clicked.
	if _, err := callJSON(t, c, protocol.MethodClubActionsResolve, map[string]any{"session_key": kWait, "decision": "allow", "card_fingerprint": "gcf1_old"}); protocol.ReasonOf(err) != protocol.ReasonFingerprintMismatch {
		t.Fatalf("stale fingerprint = %v", err)
	}
	if len(fp.resolved) != 0 {
		t.Fatalf("clicked on mismatch: %v", fp.resolved)
	}
	if _, err := callJSON(t, c, protocol.MethodClubActionsResolve, map[string]any{"session_key": kWait, "decision": "maybe", "card_fingerprint": "gcf1_feedface"}); !isCode(err, protocol.CodeInvalid) {
		t.Fatalf("bad decision = %v", err)
	}
	if _, err := callJSON(t, c, protocol.MethodClubActionsResolve, map[string]any{"session_key": kWait, "decision": "deny"}); !isCode(err, protocol.CodeInvalid) {
		t.Fatalf("no fingerprint = %v", err)
	}

	out, err = callJSON(t, c, protocol.MethodClubActionsResolve, map[string]any{"session_key": kWait, "decision": "deny", "card_fingerprint": "gcf1_feedface"})
	if err != nil || out["resolved"] != true || out["decision"] != "deny" || out["cardFingerprint"] != "gcf1_feedface" || out["settled"] != true {
		t.Fatalf("club.actions.resolve = %v, %v", out, err)
	}
	if strings.Join(fp.resolved, ",") != "deny:gcf1_feedface" {
		t.Fatalf("resolved = %v", fp.resolved)
	}

	// No card now: read answers null; resolve answers NO_PENDING_ACTION.
	out, err = callJSON(t, c, protocol.MethodClubActionsRead, map[string]any{"session_key": kWait})
	if err != nil || out["action"] != nil {
		t.Fatalf("read without card = %v, %v", out, err)
	}
	if _, err := callJSON(t, c, protocol.MethodClubActionsResolve, map[string]any{"session_key": kWait, "decision": "allow", "card_fingerprint": "gcf1_feedface"}); protocol.ReasonOf(err) != protocol.ReasonNoPendingAction {
		t.Fatalf("resolve without card = %v", err)
	}
	if _, err := callJSON(t, c, protocol.MethodClubActionsRead, map[string]any{}); !isCode(err, protocol.CodeInvalid) {
		t.Fatalf("read without session = %v", err)
	}
	if _, err := callJSON(t, c, protocol.MethodClubActionsRead, map[string]any{"session_key": "agent:gemini_tasks:nope:x"}); !isCode(err, protocol.CodeNotFound) {
		t.Fatalf("read unknown session = %v", err)
	}
}
