package extension

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

// entryFixture pairs an account through the page (on the test host) and calls the entry settings handler as the hub
// would: the handler directly, as the SDK copy this repository carries predates the test host's lint exemption for an
// entry's schema.
type entryFixture struct {
	h       *exttest.Host
	club    *core.Club
	space   *core.Space
	account string
	handler ext.Handler
	backend atomic.Bool
}

func newEntryFixture(t *testing.T) *entryFixture {
	t.Helper()
	club := core.New(core.Options{Registry: provider.NewRegistry()})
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
	f := &entryFixture{h: h, club: club, space: space, account: status.Accounts[0].AccountID}
	f.backend.Store(true)
	f.handler = entrySettingsHandler(club, &f.backend)
	return f
}

// call is the hub's call method (entry_settings.<method>) with params, its answer decoded into out.
func (f *entryFixture) call(method string, params, out any) error {
	raw, _ := json.Marshal(params)
	res, err := f.handler(context.Background(), method, raw)
	if err != nil || out == nil {
		return err
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}

func (f *entryFixture) list(t *testing.T, locale string) []entrySetting {
	t.Helper()
	var res struct {
		Entries []entrySetting `json:"entries"`
	}
	if err := f.call("list", map[string]any{"contribution": EntrySettingsContribution, "locale": locale}, &res); err != nil {
		t.Fatal(err)
	}
	return res.Entries
}

func (f *entryFixture) entry(t *testing.T) entrySetting {
	t.Helper()
	for _, e := range f.list(t, "zh-Hans") {
		if e.ID == f.account {
			return e
		}
	}
	t.Fatalf("account %s not listed", f.account)
	return entrySetting{}
}

func (f *entryFixture) update(revision string, values map[string]any) error {
	raw := map[string]json.RawMessage{}
	for k, v := range values {
		raw[k], _ = json.Marshal(v)
	}
	return f.call("update", map[string]any{"contribution": EntrySettingsContribution, "entry": f.account,
		"revision": revision, "values": raw}, nil)
}

func (f *entryFixture) acct(t *testing.T) protocol.Account {
	t.Helper()
	a, err := f.space.Account(context.Background(), f.account)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func codeOf(err error) string {
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// The manifest declares the contribution the hub calls, beside the agent source.
func TestEntrySettingsManifest(t *testing.T) {
	var m struct {
		Contributes struct {
			EntrySettings []struct{ ID, Title string } `json:"entry_settings"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Contributes.EntrySettings) != 1 || m.Contributes.EntrySettings[0].ID != EntrySettingsContribution {
		t.Fatalf("entry_settings: %+v", m.Contributes.EntrySettings)
	}
}

// Every paired account is listed with the page's settings, in the page's order, its Assistant control levels the
// page's five, and the page's current values.
func TestEntrySettingsList(t *testing.T) {
	f := newEntryFixture(t)
	e := f.entry(t)
	if e.Revision == "" || e.Title == "" {
		t.Fatalf("entry: %+v", e)
	}
	schema := string(e.Schema)
	order := []string{`"display_name"`, `"paused"`, `"assistant_control"`, `"assistant_backend"`, `"inbox"`}
	last := -1
	for _, k := range order {
		i := strings.Index(schema, k)
		if i <= last {
			t.Fatalf("%s out of the page's order in %s", k, schema)
		}
		last = i
	}
	for _, c := range controlChoices(lang("zh-Hans"), "") {
		if !strings.Contains(schema, `{"const":"`+c.Value+`","title":"`+c.Title+`"}`) {
			t.Errorf("level %s (%s) missing from %s", c.Value, c.Title, schema)
		}
	}
	if e.Values[fieldControl] != "off" || e.Values[fieldPaused] != false || e.Values[fieldInbox] != true {
		t.Fatalf("values: %+v", e.Values)
	}
	if strings.Contains(schema, fieldCredential) {
		t.Fatalf("a credential is offered: %s", schema)
	}
	// English titles for an English owner.
	if en := f.list(t, "en"); len(en) != 1 || !strings.Contains(string(en[0].Schema), `"title":"Assistant control"`) {
		t.Fatalf("English: %+v", en)
	}
	var none []any
	if err := f.call("list", map[string]any{"contribution": "other"}, &none); codeOf(err) == "" {
		t.Fatalf("another contribution answered: %v", err)
	}
}

// A change goes through the page's own path: raising and lowering Assistant control both work, lowering revokes the
// account's follow leases as on the page, and the audit names the hub's entry settings.
func TestEntrySettingsUpdate(t *testing.T) {
	f := newEntryFixture(t)
	ctx := context.Background()
	e := f.entry(t)
	if err := f.update(e.Revision, map[string]any{fieldControl: "follow", fieldName: "工作号"}); err != nil {
		t.Fatal(err)
	}
	if a := f.acct(t); a.AssistantControl != "follow" || a.DisplayName != "工作号" {
		t.Fatalf("after raise: %+v", a)
	}
	sessions, err := f.space.Sessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var key string
	for _, sess := range sessions.Sessions {
		if sess.CanSend {
			key = sess.SessionKey
			break
		}
	}
	if key == "" {
		t.Fatalf("no writable session: %+v", sessions.Sessions)
	}
	if err := call(ctx, f.club, protocol.MethodClubLeasesGrant, protocol.GrantFollowLeaseParams{AccountID: f.account,
		SessionKey: key, TTL: core.FollowTTL2h, MaxTurns: core.DefaultFollowMaxTurns}, nil); err != nil {
		t.Fatal(err)
	}
	active := func() int {
		var res protocol.ListFollowLeasesResult
		if err := call(ctx, f.club, protocol.MethodClubLeasesList, protocol.ListFollowLeasesParams{AccountID: f.account, ActiveOnly: true}, &res); err != nil {
			t.Fatal(err)
		}
		return len(res.Leases)
	}
	if active() != 1 {
		t.Fatal("no active lease to revoke")
	}

	// A stale revision saves nothing.
	if err := f.update(e.Revision, map[string]any{fieldControl: "read"}); codeOf(err) != codeEntryStale || f.acct(t).AssistantControl != "follow" {
		t.Fatalf("stale: %v %s", err, f.acct(t).AssistantControl)
	}
	e = f.entry(t)
	if err := f.update(e.Revision, map[string]any{fieldControl: "confirm", fieldInbox: false, fieldPaused: true}); err != nil {
		t.Fatal(err)
	}
	a := f.acct(t)
	if a.AssistantControl != "confirm" || !a.InboxOff || a.Status != protocol.AccountPaused || active() != 0 {
		t.Fatalf("after lowering: %+v active leases %d", a, active())
	}
	tools := []string{}
	for _, au := range f.space.AuditEntries() {
		if au.AccountID == f.account && au.Operation == core.OpManage {
			tools = append(tools, au.Tool)
		}
	}
	if !slices.Contains(tools, core.EntrySettingsUpdateTool) || slices.Contains(tools, protocol.MethodClubAccountsUpdate) {
		t.Fatalf("audit tools: %v", tools)
	}
}

// Values outside what the page takes are refused with the extension's own words, and nothing changes.
func TestEntrySettingsRefusals(t *testing.T) {
	f := newEntryFixture(t)
	e := f.entry(t)
	for _, bad := range []map[string]any{
		{fieldControl: "everything"}, {fieldControl: ""}, {fieldName: ""}, {fieldName: strings.Repeat("长", maxDisplayName+1)},
		{fieldPaused: "yes"}, {fieldCredential: "sk-0123456789"}, {"unknown": true}, {},
	} {
		if err := f.update(e.Revision, bad); codeOf(err) != codeEntryInvalid {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if err := f.call("update", map[string]any{"contribution": EntrySettingsContribution, "entry": "a000000000000",
		"revision": "x", "values": map[string]any{fieldPaused: true}}, nil); codeOf(err) != codeEntryNotFound {
		t.Fatalf("unknown account: %v", err)
	}
	if a := f.acct(t); a.AssistantControl != "" && a.AssistantControl != "off" || a.Status == protocol.AccountPaused {
		t.Fatalf("changed by a refusal: %+v", a)
	}
}

// The assistant's own tools still never manage an account: OpManage is denied at every level, and no connector tool
// reaches the hub's entry settings namespace.
func TestEntrySettingsNotATool(t *testing.T) {
	for _, level := range []core.Control{core.ControlOff, core.ControlRead, core.ControlConfirm, core.ControlFollow, core.ControlAuto} {
		if core.Decide(level, core.OpManage, false) != core.Deny {
			t.Fatalf("OpManage allowed at %s", level)
		}
	}
	if EntrySettingsNamespace == ext.ConnectorNamespace {
		t.Fatal("entry settings share the connector namespace")
	}
	var m struct {
		Contributes struct {
			Connectors []struct {
				AgentTools []string `json:"agent_tools"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Contributes.Connectors {
		for _, tool := range c.AgentTools {
			if strings.Contains(tool, "entry_settings") || strings.Contains(tool, "accounts_update") || strings.Contains(tool, "assistant_control") {
				t.Fatalf("a tool %s reaches account settings", tool)
			}
		}
	}
}

// Main assistant cannot be switched on while the bridge is off in Ensemble's settings, as on the page.
func TestEntrySettingsMainAssistantNeedsRuntime(t *testing.T) {
	f := newEntryFixture(t)
	f.backend.Store(false)
	e := f.entry(t)
	if err := f.update(e.Revision, map[string]any{fieldAssistantBackend: true}); codeOf(err) != codeEntryInvalid || f.acct(t).AssistantBackend {
		t.Fatalf("switched on without the runtime: %v", err)
	}
}

func TestEntrySettingsValueTypes(t *testing.T) {
	f := newEntryFixture(t)
	before := f.entry(t)
	// Error responses can go through the SDK host without returning an entry schema.
	for _, tc := range []struct {
		key   string
		value any
	}{
		{fieldPaused, nil}, {fieldInbox, nil}, {fieldAssistantBackend, nil},
		{fieldName, nil}, {fieldControl, nil}, {fieldPaused, "false"},
		{fieldInbox, 0}, {fieldName, false}, {fieldControl, []string{"off"}},
	} {
		values := map[string]any{fieldName: "must not persist", fieldPaused: true}
		values[tc.key] = tc.value
		err := f.h.Call("entry_settings.update", map[string]any{
			"contribution": EntrySettingsContribution, "entry": f.account, "revision": before.Revision, "values": values,
		}, nil)
		if codeOf(err) != codeEntryInvalid {
			t.Errorf("%s=%#v: expected invalid input, got %v", tc.key, tc.value, err)
		}
		if f.entry(t).Revision != before.Revision {
			t.Fatalf("partial update for %s=%#v", tc.key, tc.value)
		}
	}
	if err := f.update(before.Revision, map[string]any{fieldInbox: false}); err != nil {
		t.Fatal(err)
	}
	disabled := f.entry(t)
	if disabled.Values[fieldInbox] != false || disabled.Values[fieldName] != before.Values[fieldName] {
		t.Fatalf("explicit false: %+v", disabled.Values)
	}
	if err := f.update(disabled.Revision, map[string]any{fieldName: "  Work  "}); err != nil {
		t.Fatal(err)
	}
	if a := f.acct(t); a.DisplayName != "Work" || !a.InboxOff {
		t.Fatalf("omitted inbox changed or name not saved: %q inboxOff=%v", a.DisplayName, a.InboxOff)
	}
}
