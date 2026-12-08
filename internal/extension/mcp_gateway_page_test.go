package extension

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/mcpgw"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

const gwTestIssuer = "https://gw.example.test"

// pairTestProvider is a browser agent whose connector page "works": BeginMCPPair answers what stage says for the
// account's credential, and FinishMCPPair does what the agent's service would with the code: sign in to the real
// gateway (authorize, then trade the code for tokens), unless told to refuse.
type pairTestProvider struct {
	quotaTestProvider
	mu       sync.Mutex
	stage    map[string]provider.MCPPairStage // by credential
	gate     chan struct{}                    // non-nil: BeginMCPPair waits for it
	gw       http.Handler
	codes    []string
	finishes int
}

// Verify tells accounts apart by their credential (two Claude accounts here).
func (p *pairTestProvider) Verify(_ context.Context, cred string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: p.name + "-" + cred}, nil
}

func (p *pairTestProvider) BeginMCPPair(ctx context.Context, cred string, req provider.MCPPairRequest) (provider.MCPPairStage, error) {
	p.mu.Lock()
	gate := p.gate
	st, ok := p.stage[cred]
	p.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return provider.MCPPairStage{}, ctx.Err()
		}
	}
	if !ok {
		st = provider.MCPPairStage{State: provider.MCPPairAuthorize, Origin: req.IssuerOrigin, Path: "/oauth/authorize",
			SettingsURL: "https://claude.ai/plugins"}
	}
	return st, nil
}

func (p *pairTestProvider) FinishMCPPair(_ context.Context, _ string, _ provider.MCPPairRequest, code string) (provider.MCPPairStage, error) {
	p.mu.Lock()
	p.codes = append(p.codes, code)
	p.finishes++
	gw := p.gw
	p.mu.Unlock()
	if gw == nil || !signInWithCode(gw, code) {
		return provider.MCPPairStage{State: provider.MCPPairCodeRejected}, nil
	}
	return provider.MCPPairStage{State: provider.MCPPairSubmitted, Origin: "https://claude.ai", Path: "/api/mcp/auth_callback"}, nil
}

// signInWithCode is what an agent's service does with a pairing code typed on the gateway's page: register, authorize,
// trade the authorization code for tokens.
func signInWithCode(h http.Handler, code string) bool {
	do := func(r *http.Request) *httptest.ResponseRecorder {
		r.RemoteAddr = "192.0.2.10:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const redirect = "https://claude.ai/api/mcp/auth_callback"
	const verifier = "verifier-0123456789-0123456789-0123456789-abcdef"
	body, _ := json.Marshal(map[string]any{"redirect_uris": []string{redirect}, "client_name": "Claude", "token_endpoint_auth_method": "none"})
	w := do(httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(string(body))))
	var reg map[string]any
	if json.Unmarshal(w.Body.Bytes(), &reg) != nil || reg["client_id"] == nil {
		return false
	}
	id := reg["client_id"].(string)
	form := url.Values{"response_type": {"code"}, "client_id": {id}, "redirect_uri": {redirect}, "code_challenge": {mcpgw.S256(verifier)},
		"code_challenge_method": {"S256"}, "state": {"s"}, "resource": {gwTestIssuer + "/mcp"}, "pair_code": {code}}
	r := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = do(r)
	loc, _ := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusFound || loc == nil || loc.Query().Get("code") == "" {
		return false
	}
	tok := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "client_id": {id},
		"redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {gwTestIssuer + "/mcp"}}
	r = httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(tok.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return do(r).Code == http.StatusOK
}

type gwFixture struct {
	club     *core.Club
	space    *core.Space
	watch    *handoffWatch
	st       *mcpgw.Store
	gw       *mcpgw.Gateway
	a        *accounts
	duet     *pairTestProvider
	gemini   *pairTestProvider
	duetID   string
	geminiID string
	echoID   string
	offID    string
}

// newGWFixture is a club with a Claude and a Gemini account (automatic pairing), an echo account (manual only) and an
// account with assistant control off, and a running gateway sharing the extension's data folder.
func newGWFixture(t *testing.T, live bool) *gwFixture {
	t.Helper()
	fx := &gwFixture{}
	dir := t.TempDir()
	fx.duet = &pairTestProvider{quotaTestProvider: quotaTestProvider{name: "claude_duet"}, stage: map[string]provider.MCPPairStage{}}
	fx.gemini = &pairTestProvider{quotaTestProvider: quotaTestProvider{name: "gemini_tasks"}, stage: map[string]provider.MCPPairStage{}}
	// cue (remote MCP partial, no automatic pairing) is registered for the manual-pairing tests; no account by default.
	fx.club = core.New(core.Options{Registry: provider.NewRegistry(fx.duet, fx.gemini, echo.New(), &quotaTestProvider{name: "cue"}), FollowUps: []time.Duration{}, WatchLimit: -1})
	t.Cleanup(fx.club.Close)
	ctx := context.Background()
	space, err := fx.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	fx.space = space
	add := func(p, cred string, control core.Control) string {
		a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p, Credential: cred})
		if err != nil {
			t.Fatal(err)
		}
		if control != core.ControlOff {
			setControl(t, fx.club, a.AccountID, control)
		}
		return a.AccountID
	}
	fx.duetID = add("claude_duet", "cred-duet-0001", core.ControlConfirm)
	fx.geminiID = add("gemini_tasks", "cred-gemini-0001", core.ControlRead)
	fx.echoID = add(echo.Name, demoCredential, core.ControlConfirm)
	fx.offID = add("claude_duet", "cred-duet-off-0002", core.ControlOff)
	fx.st, err = mcpgw.OpenStore(filepath.Join(dir, mcpgw.DBName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fx.st.Close() })
	checker := mcpgw.AccountCheckerFunc(func(ctx context.Context, id string) error {
		acct, err := space.Account(ctx, id)
		if err != nil || acct.Status == protocol.AccountPaused {
			return mcpgw.ErrAccountInactive
		}
		if c, _ := space.AssistantControl(ctx, id); c == core.ControlOff || c == "" {
			return mcpgw.ErrAccountInactive
		}
		return nil
	})
	fx.gw, err = mcpgw.New(mcpgw.Config{Issuer: gwTestIssuer, Store: fx.st, Accounts: checker, StagingDir: filepath.Join(dir, mcpgw.StagingDirName),
		Version: "0.7.42-test", Log: discard()})
	if err != nil {
		t.Fatal(err)
	}
	if live {
		if err := fx.st.PutGatewayMeta(ctx, fx.gw.Meta(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	fx.duet.gw, fx.gemini.gw = fx.gw.Handler(), fx.gw.Handler()
	fx.watch = newHandoffWatch(fx.club, nil, nil)
	fx.watch.setDir(dir)
	t.Cleanup(fx.watch.close)
	fx.watch.jobs.confirmEvery = 10 * time.Millisecond
	fx.a = &accounts{club: fx.club, terms: newTermState(), gw: fx.watch, gwState: fx.watch.jobs}
	return fx
}

func gwRequest(l lang, ui string, st pageState, action string, values map[string]string) *ext.UIRequest {
	placement := wire.PlacementPluginPage
	if ui == HomeUI {
		placement = wire.PlacementNavPage
	}
	return &ext.UIRequest{UIParams: wire.UIParams{Contribution: ui, Placement: placement, Size: "full", UIVersion: 11,
		Locale: string(l), State: stateOf(st), Action: action, Values: values}}
}

func (fx *gwFixture) render(t *testing.T, l lang, ui string, st pageState) *wire.View {
	t.Helper()
	r := gwRequest(l, ui, st, "", nil)
	v, err := fx.a.render(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v)
	segmentedFits(t, "gateway page", v)
	if len(v.State) >= wire.StateMost/4 {
		t.Fatalf("page state is %d bytes", len(v.State))
	}
	return v
}

func (fx *gwFixture) act(t *testing.T, st pageState, action string, values map[string]string) *wire.ActionResult {
	t.Helper()
	res, err := fx.a.action(context.Background(), gwRequest("zh-Hans", AccountsUI, st, action, values))
	if err != nil {
		t.Fatal(err)
	}
	if res.View != nil {
		checkView(t, res.View)
	}
	return res
}

// buttons are the actions of a view, by id.
func buttons(v *wire.View) map[string][]*wire.Action {
	out := map[string][]*wire.Action{}
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Action != nil {
				out[c.Action.ID] = append(out[c.Action.ID], c.Action)
			}
		}
	}
	return out
}

// Every state of the gateway page, in both languages, on the home and on 账号, holds to what the hub draws, keeps
// its page state small, and asks before every change; the entries open it from the home, 账号 and an account's page.
func TestMCPGatewayPageViews(t *testing.T) {
	// No database at all: the page says how to start the gateway.
	empty := newGWFixture(t, false)
	empty.watch.setDir(t.TempDir())
	empty.watch.close()
	v := empty.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway})
	if !strings.Contains(text(v), "mcp-gateway") {
		t.Fatalf("no start hint: %s", text(v))
	}

	fx := newGWFixture(t, true)
	ctx := context.Background()
	if err := fx.st.GrantRepo(ctx, fx.duetID, "octo/app", time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.a.gwState.setRow(gwRow{AccountID: fx.geminiID, Name: "Gemini", State: string(provider.MCPPairHumanCheck), SettingsURL: "https://gemini.google.com/u/0/apps"})
	for _, l := range bothLocales {
		for _, ui := range []string{HomeUI, AccountsUI} {
			for _, st := range []pageState{{Page: pageMCPGateway}, {Page: pageMCPGateway, Account: fx.duetID},
				{Page: pageMCPGateway, Account: fx.geminiID}, {Page: pageMCPGateway, Account: fx.echoID},
				{Page: pageMCPGateway, Account: fx.offID}, {Page: pageMCPGateway, Account: "gone"}} {
				v := fx.render(t, l, ui, st)
				for id, acts := range buttons(v) {
					if id == actGWRefresh || id == "open" {
						continue
					}
					for _, a := range acts {
						if a.Confirm == "" {
							t.Errorf("%s %s %+v: %s asks no confirmation", l, ui, st, id)
						}
					}
				}
			}
		}
	}
	overview := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway})
	for _, want := range []string{"在线", gwTestIssuer + "/mcp", "0.7.42-test", "未启用", actGWAutoPairAll, actGWGrant, "人机验证",
		"https://gemini.google.com/u/0/apps", "生成配对码"} {
		if !strings.Contains(text(overview), want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	// The global pairing lists the unpaired automatic accounts that may pair, never the switched-off one.
	view, _, _ := readGW(ctx, fx.club, fx.watch, time.Now())
	ids := []string{}
	for _, ga := range gwAutoTargets(view) {
		ids = append(ids, ga.Acct.AccountID)
	}
	slices.Sort(ids)
	want := []string{fx.duetID, fx.geminiID}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("auto targets %v, want %v", ids, want)
	}
	duet := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway, Account: fx.duetID})
	for _, want := range []string{actGWIssue, actGWAutoPair, actGWRepoRevoke, "octo/app"} {
		if !strings.Contains(text(duet), want) {
			t.Errorf("account page lacks %q", want)
		}
	}
	echoPage := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway, Account: fx.echoID})
	if strings.Contains(text(echoPage), actGWAutoPair+`"`) || !strings.Contains(text(echoPage), actGWIssue) {
		t.Errorf("echo (manual) page: %s", text(echoPage))
	}
	off := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway, Account: fx.offID})
	if strings.Contains(text(off), actGWIssue) {
		t.Errorf("a switched-off account offers a code: %s", text(off))
	}
	// Stale and stopped heartbeats.
	if err := fx.st.TouchGatewayMeta(ctx, time.Now().Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if v := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway}); !strings.Contains(text(v), "离线") || strings.Contains(text(v), actGWAutoPairAll) {
		t.Errorf("stale gateway: %s", text(v))
	}
	_ = fx.st.StopGatewayMeta(ctx, time.Now())
	if v := fx.render(t, "en", HomeUI, pageState{Page: pageMCPGateway}); !strings.Contains(text(v), "Stopped") {
		t.Errorf("stopped gateway: %s", text(v))
	}

	// The entries: home, 账号 and the account page each open the gateway page.
	h, club := start(t)
	space, _ := club.Space(ctx, core.DefaultSpace)
	acct, _ := space.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: demoCredential})
	for _, c := range []struct {
		ui string
		st pageState
	}{{HomeUI, pageState{}}, {AccountsUI, pageState{}}, {HomeUI, pageState{Page: pageAccount, Account: acct.AccountID}}} {
		v := renderPage(t, h, c.ui, "zh-Hans", c.st)
		if !strings.Contains(text(v), `\"p\":\"`+pageMCPGateway) {
			t.Errorf("%s %+v has no entry to the gateway page", c.ui, c.st)
		}
	}
	_ = pac.Manifest
}

// A pairing code generated on the page: shown there, never in the page state, works once at the chosen tier; and
// disconnecting revokes the account's tokens and unused codes.
func TestMCPGatewayIssueAndDisconnect(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	st := pageState{Page: pageMCPGateway, Account: fx.duetID}
	res := fx.act(t, st, actGWIssue, map[string]string{fieldGWAccount: fx.duetID, fieldGWTier: "L1"})
	code, ok := fx.a.gwState.code(fx.duetID)
	if !ok || code.Tier != mcpgw.TierL1 || res.View == nil || !strings.Contains(text(res.View), code.Code) || strings.Contains(res.View.State, code.Code) {
		t.Fatalf("issue: %+v %v %s", code, ok, text(res.View))
	}
	// A bad tier and a switched-off account are refused.
	if r := fx.act(t, st, actGWIssue, map[string]string{fieldGWAccount: fx.duetID, fieldGWTier: "L9"}); !strings.Contains(r.Toast, "L0") {
		t.Fatalf("bad tier: %s", r.Toast)
	}
	if r := fx.act(t, st, actGWIssue, map[string]string{fieldGWAccount: fx.offID}); !strings.Contains(r.Toast, "助手指挥") {
		t.Fatalf("off account: %s", r.Toast)
	}
	// The status tool never shows it.
	out, err := (&tools{club: fx.club, handoffs: fx.watch}).gatewayStatus(ctx, json.RawMessage(`{}`))
	if err != nil || strings.Contains(out.Text, code.Code) {
		t.Fatalf("tool shows the code: %v %s", err, out.Text)
	}
	// While the pairing window is closed the gateway is not there for a new agent; the code waits.
	if signInWithCode(fx.gw.Handler(), code.Code) {
		t.Fatal("signed in with the pairing window closed")
	}
	if !strings.Contains(res.Toast, "配对窗口现在关着") {
		t.Fatalf("issue toast does not say the window is closed: %s", res.Toast)
	}
	// Opened on the page (without closing after the first pairing), the code signs an agent in, once.
	fx.act(t, pageState{Page: pageMCPGateway}, actGWWindowOpen, map[string]string{fieldGWMinutes: "5", fieldGWCloseOn: "false"})
	if !signInWithCode(fx.gw.Handler(), code.Code) || signInWithCode(fx.gw.Handler(), code.Code) {
		t.Fatal("the code did not work exactly once")
	}
	paired, _ := fx.st.PairedAccounts(ctx, time.Now())
	if len(paired) != 1 || paired[0].AccountID != fx.duetID || paired[0].Tier != mcpgw.TierL1 {
		t.Fatalf("paired %+v", paired)
	}
	v := fx.render(t, "zh-Hans", AccountsUI, st)
	if !strings.Contains(text(v), "已配对 L1") || len(buttons(v)[actGWDisconnect]) != 1 {
		t.Fatalf("paired page: %s", text(v))
	}
	// A second code, then disconnect: the tokens and that unused code are gone.
	fx.act(t, st, actGWIssue, map[string]string{fieldGWAccount: fx.duetID})
	second, _ := fx.a.gwState.code(fx.duetID)
	res = fx.act(t, st, actGWDisconnect, map[string]string{fieldGWAccount: fx.duetID})
	if !strings.Contains(res.Toast, "1") {
		t.Fatalf("disconnect: %s", res.Toast)
	}
	if paired, _ := fx.st.PairedAccounts(ctx, time.Now()); len(paired) != 0 {
		t.Fatalf("still paired: %+v", paired)
	}
	if signInWithCode(fx.gw.Handler(), second.Code) {
		t.Fatal("a code issued before the disconnect still works")
	}
	if _, ok := fx.a.gwState.code(fx.duetID); ok {
		t.Fatal("the page still shows the code")
	}
}

// Grants: exact owner/name only (one bad entry grants nothing), to one account or to every account that can pair or is
// paired (never a switched-off one); one tap removes a repository.
func TestMCPGatewayGrantAndRevoke(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	st := pageState{Page: pageMCPGateway, Account: fx.duetID}
	for _, bad := range []string{"octo/app, https://github.com/octo/x", "octo/*", "octo/app\n../etc", "ghp_token@octo/app"} {
		res := fx.act(t, st, actGWGrant, map[string]string{fieldGWScope: fx.duetID, fieldGWRepos: bad})
		if res.View == nil || !strings.Contains(res.Toast, "owner/name") {
			t.Fatalf("%q: %s", bad, res.Toast)
		}
		if list, _ := fx.st.AccountRepos(ctx, ""); len(list) != 0 {
			t.Fatalf("%q granted something: %+v", bad, list)
		}
	}
	fx.act(t, st, actGWGrant, map[string]string{fieldGWScope: fx.duetID, fieldGWRepos: "Octo/App, octo/docs\nocto/app"})
	if list, _ := fx.st.AccountRepos(ctx, fx.duetID); len(list) != 2 || list[0].Repo != "octo/app" || list[1].Repo != "octo/docs" {
		t.Fatalf("single grant: %+v", list)
	}
	// Global: every account that can pair (Claude, Gemini at read, echo), not the switched-off one.
	res := fx.act(t, pageState{Page: pageMCPGateway}, actGWGrant, map[string]string{fieldGWScope: gwScopeAll, fieldGWRepos: "octo/shared"})
	if !strings.Contains(res.Toast, "3") {
		t.Fatalf("global grant: %s", res.Toast)
	}
	for _, id := range []string{fx.duetID, fx.geminiID, fx.echoID} {
		if ok, _ := fx.st.RepoAllowed(ctx, id, "octo/shared"); !ok {
			t.Fatalf("%s not granted", id)
		}
	}
	if ok, _ := fx.st.RepoAllowed(ctx, fx.offID, "octo/shared"); ok {
		t.Fatal("a switched-off account was granted")
	}
	if r := fx.act(t, st, actGWGrant, map[string]string{fieldGWScope: fx.offID, fieldGWRepos: "octo/x"}); !strings.Contains(r.Toast, "助手指挥") {
		t.Fatalf("grant to off account: %s", r.Toast)
	}
	fx.act(t, st, actGWRepoRevoke, map[string]string{fieldGWAccount: fx.duetID, fieldGWRepo: "octo/docs"})
	if ok, _ := fx.st.RepoAllowed(ctx, fx.duetID, "octo/docs"); ok {
		t.Fatal("not revoked")
	}
	if r := fx.act(t, st, actGWRepoRevoke, map[string]string{fieldGWAccount: fx.duetID, fieldGWRepo: "octo/docs"}); !strings.Contains(r.Toast, "没有放行") {
		t.Fatalf("revoke twice: %s", r.Toast)
	}
}

// waitJob waits for the background job to finish.
func waitJob(t *testing.T, g *gwState) gwJob {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if j := g.snapshot(); !j.Running {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the job never finished: %+v", g.snapshot())
	return gwJob{}
}

func rowOf(j gwJob, id string) gwRow {
	for _, r := range j.Rows {
		if r.AccountID == id {
			return r
		}
	}
	return gwRow{}
}

func ticketsOf(t *testing.T, st *mcpgw.Store, id string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM mcp_pair_tickets WHERE account_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The automated pairing runs in the background: the action answers at once while the browser is still working, the
// page shows the progress, and the account ends paired in the gateway's own database (a new live token family).
func TestMCPGatewayAutoPairSingleIsAsync(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	gate := make(chan struct{})
	fx.duet.gate = gate
	st := pageState{Page: pageMCPGateway, Account: fx.duetID}
	began := time.Now()
	res := fx.act(t, st, actGWAutoPair, map[string]string{fieldGWAccount: fx.duetID, fieldGWTier: "L2"})
	if time.Since(began) > 2*time.Second || !strings.Contains(res.Toast, "后台") {
		t.Fatalf("the action waited for the browser (%v): %s", time.Since(began), res.Toast)
	}
	if j := fx.a.gwState.snapshot(); !j.Running || rowOf(j, fx.duetID).State == "" {
		t.Fatalf("job %+v", j)
	}
	v := fx.render(t, "zh-Hans", HomeUI, st)
	if v.RefreshAfter == 0 || v.RefreshAfter > 10 || !strings.Contains(text(v), "自动配对进度") {
		t.Fatalf("running page: %d %s", v.RefreshAfter, text(v))
	}
	// A second job is refused while one runs.
	if r := fx.act(t, pageState{Page: pageMCPGateway}, actGWAutoPairAll, nil); !strings.Contains(r.Toast, "已经有") {
		t.Fatalf("second job: %s", r.Toast)
	}
	if n := ticketsOf(t, fx.st, fx.duetID); n != 0 {
		t.Fatalf("a code was minted before the browser reached the gateway: %d", n)
	}
	close(gate)
	j := waitJob(t, fx.a.gwState)
	if r := rowOf(j, fx.duetID); r.State != "paired" || r.Detail != "L2" {
		t.Fatalf("row %+v", r)
	}
	if paired, _ := fx.st.PairedAccounts(ctx, time.Now()); len(paired) != 1 || paired[0].AccountID != fx.duetID || paired[0].Tier != mcpgw.TierL2 {
		t.Fatalf("paired %+v", paired)
	}
	if fx.duet.finishes != 1 || ticketsOf(t, fx.st, fx.duetID) != 1 {
		t.Fatalf("finishes %d tickets %d", fx.duet.finishes, ticketsOf(t, fx.st, fx.duetID))
	}
	// Manual-only and switched-off accounts are refused.
	if r := fx.act(t, st, actGWAutoPair, map[string]string{fieldGWAccount: fx.echoID}); !strings.Contains(r.Toast, "不能自动配对") {
		t.Fatalf("echo: %s", r.Toast)
	}
	if r := fx.act(t, st, actGWAutoPair, map[string]string{fieldGWAccount: fx.offID}); !strings.Contains(r.Toast, "不能配对") {
		t.Fatalf("off: %s", r.Toast)
	}
}

// The global pairing goes through every unpaired automatic account: one whose browser ends on another host gets no
// code at all (nothing minted, nothing typed) and stops with the manual steps; one signed out stops too; the others
// pair. An offline gateway refuses to start.
func TestMCPGatewayAutoPairAllOriginGuard(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	fx.gemini.stage["cred-gemini-0001"] = provider.MCPPairStage{State: provider.MCPPairAuthorize, Origin: "https://evil.example",
		Path: "/oauth/authorize", SettingsURL: "https://gemini.google.com/u/0/apps"}
	res := fx.act(t, pageState{Page: pageMCPGateway}, actGWAutoPairAll, map[string]string{fieldGWTier: "L0"})
	if !strings.Contains(res.Toast, "2") {
		t.Fatalf("start: %s", res.Toast)
	}
	j := waitJob(t, fx.a.gwState)
	if r := rowOf(j, fx.duetID); r.State != "paired" || r.Detail != "L0" {
		t.Fatalf("duet %+v", r)
	}
	g := rowOf(j, fx.geminiID)
	if g.State != string(provider.MCPPairOriginMismatch) || !strings.Contains(g.Detail, "evil.example") {
		t.Fatalf("gemini %+v", g)
	}
	if n := ticketsOf(t, fx.st, fx.geminiID); n != 0 || fx.gemini.finishes != 0 {
		t.Fatalf("a code was minted for another host: tickets %d finishes %d", n, fx.gemini.finishes)
	}
	if rowOf(j, fx.offID).AccountID != "" || rowOf(j, fx.echoID).AccountID != "" {
		t.Fatal("ineligible accounts were tried")
	}
	v := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway})
	for _, want := range []string{"地址不符已停", "https://gemini.google.com/u/0/apps", "手动配对", gwTestIssuer + "/mcp"} {
		if !strings.Contains(text(v), want) {
			t.Errorf("result page lacks %q", want)
		}
	}
	// Signed out and human check stop at once, and nothing is minted.
	fx2 := newGWFixture(t, true)
	fx2.duet.stage["cred-duet-0001"] = provider.MCPPairStage{State: provider.MCPPairSignedOut}
	fx2.gemini.stage["cred-gemini-0001"] = provider.MCPPairStage{State: provider.MCPPairHumanCheck}
	fx2.act(t, pageState{Page: pageMCPGateway}, actGWAutoPairAll, nil)
	j = waitJob(t, fx2.a.gwState)
	if rowOf(j, fx2.duetID).State != string(provider.MCPPairSignedOut) || rowOf(j, fx2.geminiID).State != string(provider.MCPPairHumanCheck) ||
		ticketsOf(t, fx2.st, fx2.duetID)+ticketsOf(t, fx2.st, fx2.geminiID) != 0 {
		t.Fatalf("stops: %+v", j)
	}
	// A code the gateway refuses is spent again.
	fx3 := newGWFixture(t, true)
	fx3.duet.gw = http.NotFoundHandler()
	fx3.act(t, pageState{Page: pageMCPGateway, Account: fx3.duetID}, actGWAutoPair, map[string]string{fieldGWAccount: fx3.duetID})
	j = waitJob(t, fx3.a.gwState)
	var used int
	_ = fx3.st.DB().QueryRow(`SELECT COUNT(*) FROM mcp_pair_tickets WHERE account_id = ? AND used_at IS NOT NULL`, fx3.duetID).Scan(&used)
	if rowOf(j, fx3.duetID).State != string(provider.MCPPairCodeRejected) || used != 1 {
		t.Fatalf("refused code: %+v used %d", j, used)
	}
	// Offline: refused before anything.
	off := newGWFixture(t, false)
	if err := off.st.PutGatewayMeta(ctx, off.gw.Meta(), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r := off.act(t, pageState{Page: pageMCPGateway}, actGWAutoPairAll, nil); !strings.Contains(r.Toast, "离线") || off.a.gwState.snapshot().Running {
		t.Fatalf("offline: %s", r.Toast)
	}
}

// club_mcp_gateway_status is a read tool, outside confirm_always, and answers the gateway's state, each visible
// account's pairing and repositories, and the last job, with no token, hash or code.
func TestMCPGatewayStatusTool(t *testing.T) {
	if !slices.ContainsFunc(readTools.Tools, func(c wire.ConnectorTool) bool { return c.Name == toolGatewayStatus }) ||
		slices.ContainsFunc(writeTools.Tools, func(c wire.ConnectorTool) bool { return c.Name == toolGatewayStatus }) {
		t.Fatal("club_mcp_gateway_status is not a read tool")
	}
	if strings.Contains(string(pac.Manifest), toolGatewayStatus) {
		t.Fatal("club_mcp_gateway_status is in the manifest's confirm_always")
	}
	fx := newGWFixture(t, true)
	ctx := context.Background()
	tl := &tools{club: fx.club, handoffs: fx.watch}
	_ = fx.st.GrantRepo(ctx, fx.duetID, "octo/app", time.Now())
	fx.act(t, pageState{Page: pageMCPGateway}, actGWIssue, map[string]string{fieldGWAccount: fx.duetID})
	code, _ := fx.a.gwState.code(fx.duetID)
	fx.act(t, pageState{Page: pageMCPGateway}, actGWWindowOpen, nil)
	if !signInWithCode(fx.gw.Handler(), code.Code) {
		t.Fatal("sign in")
	}
	res, err := tl.call(ctx, wire.ConnectorCallParams{Contribution: Connector, Name: toolGatewayStatus, Args: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	var out gatewayStatusAnswer
	if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.Gateway.State != "online" || out.Gateway.MCPURL != gwTestIssuer+"/mcp" || out.Gateway.Version != "0.7.42-test" || out.Gateway.HasGitHubROToken {
		t.Fatalf("gateway %+v", out.Gateway)
	}
	byID := map[string]gatewayStatusAccount{}
	for _, a := range out.Accounts {
		byID[a.AccountID] = a
	}
	d := byID[fx.duetID]
	if !d.Paired || d.Tier != "L2" || d.Connections != 1 || !d.AutoPair || !slices.Equal(d.Repos, []string{"octo/app"}) {
		t.Fatalf("duet %+v", d)
	}
	if _, ok := byID[fx.offID]; ok {
		t.Fatal("an account hidden from the assistant is listed")
	}
	for _, bad := range []string{code.Code, "egw_", "fam_", "hash", "secret\":"} {
		if strings.Contains(res.Text, bad) {
			t.Fatalf("the answer carries %q: %s", bad, res.Text)
		}
	}
	// Without a gateway.
	none := newGWFixture(t, false)
	none.watch.close()
	none.watch.setDir(t.TempDir())
	res, _ = (&tools{club: none.club, handoffs: none.watch}).gatewayStatus(ctx, json.RawMessage(`{}`))
	if !strings.Contains(res.Text, `"state":"not_set_up"`) {
		t.Fatalf("no gateway: %s", res.Text)
	}
}

// gwWriteActions are the gateway's actions that change something: each asks first.
var gwWriteActions = []string{actGWAutoPair, actGWAutoPairAll, actGWIssue, actGWDisconnect, actGWGrant, actGWRepoRevoke,
	actGWWindowOpen, actGWFunnelOn, actGWFunnelOff, actGWFunnelDefault, actGWFreeze, actGWUnfreeze}

// gwSection is the first section of v whose title starts with title, or nil.
func gwSection(v *wire.View, title string) *wire.Section {
	if i := sectionIndex(v, title); i >= 0 {
		return &v.Sections[i]
	}
	return nil
}

// actionIn is the first action with id among items, and its index; -1 when there is none.
func actionIn(items []wire.Component, id string) (*wire.Action, int) {
	for i, c := range items {
		if c.Action != nil && c.Action.ID == id {
			return c.Action, i
		}
	}
	return nil, -1
}

// allConfirm holds every write action of v to a confirmation.
func allConfirm(t *testing.T, where string, v *wire.View) {
	t.Helper()
	for id, acts := range buttons(v) {
		if !slices.Contains(gwWriteActions, id) {
			continue
		}
		for _, a := range acts {
			if a.Confirm == "" {
				t.Errorf("%s: %s asks no confirmation", where, id)
			}
		}
	}
}

// decodeChecked holds v to wire.DecodeCheckedViewJSON as the hub reads it.
func decodeChecked(t *testing.T, where string, v *wire.View) {
	t.Helper()
	raw, _ := json.Marshal(v)
	if _, err := wire.DecodeCheckedViewJSON(raw); err != nil {
		t.Fatalf("%s: DecodeCheckedViewJSON: %v\n%s", where, err, raw)
	}
}

// An account's own page pairs it in one tap: the button carries its own account and tier and never submits the page's
// other fields, starts the job in the background, stays on the account page with the job's row, and redraws every 5
// seconds while the pairing is queued or running; once paired it offers to pair again.
func TestAccountPageOneClickAutoPair(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	acctPage := pageState{Page: pageAccount, Account: fx.duetID}
	for _, l := range bothLocales {
		for _, ui := range []string{HomeUI, AccountsUI} {
			v := fx.render(t, l, ui, acctPage)
			decodeChecked(t, string(l)+" "+ui, v)
			allConfirm(t, string(l)+" "+ui+" account page", v)
			sec := gwSection(v, l.t("反向 MCP", "Reverse MCP"))
			if sec == nil {
				t.Fatalf("%s %s: no reverse MCP block: %s", l, ui, text(v))
			}
			auto, _ := actionIn(sec.Items, actGWAutoPair)
			if auto == nil || auto.Submit || auto.Confirm == "" || auto.Values[fieldGWAccount] != fx.duetID || auto.Values[fieldGWTier] != string(mcpgw.TierL2) {
				t.Fatalf("%s %s: one-click button %+v", l, ui, auto)
			}
			raw, _ := json.Marshal(sec)
			for _, want := range []string{l.t("一键自动配对", "One-click auto pair"), l.t("未配对", "Not paired"), `\"p\":\"` + pageMCPGateway,
				l.t("管理反向 MCP（档位、配对码与仓库）", "Manage reverse MCP (tier, code")} {
				if !strings.Contains(string(raw), want) {
					t.Errorf("%s %s: the block lacks %q: %s", l, ui, want, raw)
				}
			}
			if v.RefreshAfter == 5 {
				t.Errorf("%s %s: refreshes every 5 s with nothing running", l, ui)
			}
		}
	}

	// A tap: the action answers at once and the page stays the account's, showing the queued or running row.
	gate := make(chan struct{})
	fx.duet.gate = gate
	v := fx.render(t, "zh-Hans", HomeUI, acctPage)
	auto, _ := actionIn(gwSection(v, "反向 MCP").Items, actGWAutoPair)
	began := time.Now()
	res := fx.act(t, acctPage, actGWAutoPair, auto.Values)
	if time.Since(began) > 2*time.Second || !strings.Contains(res.Toast, "后台") {
		t.Fatalf("the action waited (%v): %s", time.Since(began), res.Toast)
	}
	acct, _ := fx.space.Account(ctx, fx.duetID)
	if res.View == nil || res.View.Title != accountTitle("zh-Hans", acct) || gwSection(res.View, "反向 MCP") == nil || gwSection(res.View, "网关状态") != nil {
		t.Fatalf("left the account page: %s", text(res.View))
	}
	if res.View.RefreshAfter != 5 || !strings.Contains(text(res.View), "gwjob-"+fx.duetID) {
		t.Fatalf("no live progress in place: %d %s", res.View.RefreshAfter, text(res.View))
	}
	if acct.OwnerName != "" {
		t.Fatalf("the tap changed the account's name: %q", acct.OwnerName)
	}
	if v := fx.render(t, "en", AccountsUI, acctPage); v.RefreshAfter != 5 || !strings.Contains(text(v), "Automatic pairing") {
		t.Fatalf("running page: %d %s", v.RefreshAfter, text(v))
	}
	// Another automatic account's page waits for the running job: no button, a line saying why, no 5-second redraw.
	other := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageAccount, Account: fx.geminiID})
	if a, _ := actionIn(gwSection(other, "反向 MCP").Items, actGWAutoPair); a != nil || !strings.Contains(text(other), "自动配对正在进行") || other.RefreshAfter == 5 {
		t.Fatalf("other account while running: %d %s", other.RefreshAfter, text(other))
	}
	close(gate)
	if r := rowOf(waitJob(t, fx.a.gwState), fx.duetID); r.State != "paired" {
		t.Fatalf("row %+v", r)
	}
	done := fx.render(t, "zh-Hans", HomeUI, acctPage)
	sec := gwSection(done, "反向 MCP")
	again, _ := actionIn(sec.Items, actGWAutoPair)
	raw, _ := json.Marshal(sec)
	if done.RefreshAfter == 5 || again == nil || again.Submit || again.Confirm == "" || !strings.Contains(string(raw), "重新一键自动配对") ||
		!strings.Contains(string(raw), "已配对 L2") || !strings.Contains(string(raw), "已配对") {
		t.Fatalf("paired account page: %d %s", done.RefreshAfter, raw)
	}
	if en := fx.render(t, "en", HomeUI, acctPage); !strings.Contains(text(en), "Auto pair again") {
		t.Fatalf("en paired: %s", text(en))
	}

	// A stopped row shows the manual way inline: the connector page and the steps.
	fx.a.gwState.setRow(gwRow{AccountID: fx.geminiID, Name: "Gemini", State: string(provider.MCPPairHumanCheck), SettingsURL: "https://gemini.google.com/u/0/apps"})
	g := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageAccount, Account: fx.geminiID})
	for _, want := range []string{"人机验证", "https://gemini.google.com/u/0/apps", "手动配对", gwTestIssuer + "/mcp"} {
		if !strings.Contains(text(g), want) {
			t.Errorf("stopped row lacks %q: %s", want, text(g))
		}
	}

	// A switched-off account is told to turn on assistant control, with no pairing button.
	off := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageAccount, Account: fx.offID})
	if a, _ := actionIn(gwSection(off, "反向 MCP").Items, actGWAutoPair); a != nil || !strings.Contains(text(off), "先在上面打开助手指挥") {
		t.Fatalf("off account: %s", text(off))
	}
}

// An offline gateway offers no tap on the account page, and a gateway that never ran leaves the block as an entry
// with a short note: the account page draws either way.
func TestAccountPageGatewayOfflineAndNotStarted(t *testing.T) {
	fx := newGWFixture(t, true)
	if err := fx.st.TouchGatewayMeta(context.Background(), time.Now().Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	v := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageAccount, Account: fx.duetID})
	if a, _ := actionIn(gwSection(v, "反向 MCP").Items, actGWAutoPair); a != nil || !strings.Contains(text(v), "网关现在离线") {
		t.Fatalf("offline: %s", text(v))
	}

	empty := newGWFixture(t, false)
	empty.watch.close()
	empty.watch.setDir(t.TempDir())
	for _, l := range bothLocales {
		v := empty.render(t, l, HomeUI, pageState{Page: pageAccount, Account: empty.duetID})
		decodeChecked(t, "not started "+string(l), v)
		sec := gwSection(v, l.t("反向 MCP", "Reverse MCP"))
		if sec == nil {
			t.Fatalf("%s: no block: %s", l, text(v))
		}
		raw, _ := json.Marshal(sec)
		if a, _ := actionIn(sec.Items, actGWAutoPair); a != nil || !strings.Contains(string(raw), l.t("未启动", "Not started")) ||
			!strings.Contains(string(raw), `\"p\":\"`+pageMCPGateway) {
			t.Fatalf("%s not started: %s", l, raw)
		}
	}
}

// A manual-only service with custom remote MCP connectors gets a code by hand from its page (opening the account's
// gateway page with the code, which never enters the page state); a service without them is told so honestly.
func TestAccountPageManualPairAndUnsupported(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	cue, err := fx.space.AddAccount(ctx, protocol.AddAccountParams{Provider: "cue", Credential: "cred-cue-0001"})
	if err != nil {
		t.Fatal(err)
	}
	setControl(t, fx.club, cue.AccountID, core.ControlConfirm)
	st := pageState{Page: pageAccount, Account: cue.AccountID}
	for _, l := range bothLocales {
		v := fx.render(t, l, AccountsUI, st)
		decodeChecked(t, "cue "+string(l), v)
		allConfirm(t, "cue "+string(l), v)
		sec := gwSection(v, l.t("反向 MCP", "Reverse MCP"))
		issue, _ := actionIn(sec.Items, actGWIssue)
		if a, _ := actionIn(sec.Items, actGWAutoPair); a != nil || issue == nil || issue.Submit || issue.Confirm == "" ||
			issue.Values[fieldGWAccount] != cue.AccountID || issue.Values[fieldGWTier] != string(mcpgw.TierL2) ||
			!strings.Contains(text(v), l.t("生成配对码（手动配对）", "Generate pairing code (manual)")) {
			t.Fatalf("%s cue block: %s", l, text(v))
		}
	}
	v := fx.render(t, "zh-Hans", HomeUI, st)
	issue, _ := actionIn(gwSection(v, "反向 MCP").Items, actGWIssue)
	res := fx.act(t, st, actGWIssue, issue.Values)
	code, ok := fx.a.gwState.code(cue.AccountID)
	if !ok || code.Tier != mcpgw.TierL2 || !strings.Contains(text(res.View), code.Code) || strings.Contains(res.View.State, code.Code) ||
		!strings.HasPrefix(res.View.Title, "反向 MCP · ") || !strings.Contains(text(res.View), gwTestIssuer+"/mcp") || !strings.Contains(text(res.View), "手动配对") {
		t.Fatalf("manual code page: %+v %s", code, text(res.View))
	}

	for _, l := range bothLocales {
		e := fx.render(t, l, HomeUI, pageState{Page: pageAccount, Account: fx.echoID})
		sec := gwSection(e, l.t("反向 MCP", "Reverse MCP"))
		raw, _ := json.Marshal(sec)
		if a, _ := actionIn(sec.Items, actGWAutoPair); a != nil {
			t.Fatalf("echo offers automatic pairing: %s", raw)
		}
		if a, _ := actionIn(sec.Items, actGWIssue); a != nil {
			t.Fatalf("echo offers a code: %s", raw)
		}
		if !strings.Contains(string(raw), l.t("不支持添加自定义远端 MCP 连接器", "does not support custom remote MCP connectors")) {
			t.Fatalf("echo has no honest note: %s", raw)
		}
	}
}

// The account's gateway page puts one-click pairing right below the tier and above the code by hand, and says why
// when it cannot (offline, a job running); the gateway page puts one-click pairing below the gateway's state and above
// the accounts, with the global grant after them.
func TestMCPGatewayOneClickPlacement(t *testing.T) {
	fx := newGWFixture(t, true)
	pairOrder := func(v *wire.View) (field, auto, issue int) {
		sec := gwSection(v, "配对")
		if sec == nil {
			t.Fatalf("no 配对: %s", text(v))
		}
		field = slices.IndexFunc(sec.Items, func(c wire.Component) bool { return c.Name == fieldGWTier })
		_, auto = actionIn(sec.Items, actGWAutoPair)
		_, issue = actionIn(sec.Items, actGWIssue)
		return
	}
	duet := pageState{Page: pageMCPGateway, Account: fx.duetID}
	v := fx.render(t, "zh-Hans", HomeUI, duet)
	if field, auto, issue := pairOrder(v); field < 0 || auto != field+1 || issue <= auto {
		t.Fatalf("order tier %d auto %d issue %d: %s", field, auto, issue, text(v))
	}
	if !strings.Contains(text(v), `"一键自动配对"`) || strings.Contains(text(v), "在浏览器里自动配对") {
		t.Fatalf("button title: %s", text(v))
	}
	if a := buttons(v)[actGWAutoPair]; len(a) != 1 || !a[0].Submit {
		t.Fatalf("the subpage button must submit the tier: %+v", a)
	}
	for _, l := range bothLocales {
		v := fx.render(t, l, AccountsUI, duet)
		decodeChecked(t, "subpage "+string(l), v)
		allConfirm(t, "subpage "+string(l), v)
	}

	// The gateway page: 网关状态 < 紧急冻结写入 < 配对窗口 < 一键自动配对 < 账号 < 对外地址 < 全局放行.
	for _, l := range bothLocales {
		top := fx.render(t, l, HomeUI, pageState{Page: pageMCPGateway})
		decodeChecked(t, "top "+string(l), top)
		allConfirm(t, "top "+string(l), top)
		s, z, w, a, acc, f, g := sectionIndex(top, l.t("网关状态", "Gateway")), sectionIndex(top, l.t("紧急冻结写入", "Emergency write freeze")),
			sectionIndex(top, l.t("配对窗口", "Pairing window")),
			sectionIndex(top, l.t("一键自动配对", "Pair all automatically")), sectionIndex(top, l.t("账号", "Accounts")),
			sectionIndex(top, l.t("对外地址", "Public address")), sectionIndex(top, l.t("全局放行 GitHub 仓库", "Grant GitHub repositories to all"))
		if s != 0 || z != 1 || w != 2 || a != 3 || acc != 4 || f != 5 || g != 6 {
			t.Fatalf("%s: status %d freeze %d window %d auto %d accounts %d funnel %d grant %d", l, s, z, w, a, acc, f, g)
		}
	}

	// Running: the subpage says why instead of the button; the gateway page shows the job between the state and the
	// one-click block.
	gate := make(chan struct{})
	fx.gemini.gate = gate
	fx.act(t, pageState{Page: pageMCPGateway, Account: fx.geminiID}, actGWAutoPair, map[string]string{fieldGWAccount: fx.geminiID})
	v = fx.render(t, "zh-Hans", HomeUI, duet)
	sec := gwSection(v, "配对")
	why := slices.IndexFunc(sec.Items, func(c wire.Component) bool { return strings.Contains(c.Text, "已有一个自动配对正在进行") })
	if _, auto, issue := pairOrder(v); auto >= 0 || why < 0 || why > issue {
		t.Fatalf("running subpage: why %d issue %d: %s", why, issue, text(v))
	}
	top := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway})
	if s, j, z, w, a, acc := sectionIndex(top, "网关状态"), sectionIndex(top, "自动配对进度"), sectionIndex(top, "紧急冻结写入"), sectionIndex(top, "配对窗口"), sectionIndex(top, "一键自动配对"), sectionIndex(top, "账号"); s != 0 || j != 1 || z != 2 || w != 3 || a != 4 || acc != 5 {
		t.Fatalf("running top: status %d job %d freeze %d window %d auto %d accounts %d", s, j, z, w, a, acc)
	}
	// The job opened the pairing window for itself, and closes it when it ends.
	if w, _ := fx.st.PairingWindow(context.Background(), time.Now()); !w.Open || w.OpenedBy != mcpgw.WindowByAutoPair {
		t.Fatalf("window while the job runs: %+v", w)
	}
	close(gate)
	waitJob(t, fx.a.gwState)
	if w, _ := fx.st.PairingWindow(context.Background(), time.Now()); w.Open || w.CloseReason != mcpgw.WindowClosedAutoPair {
		t.Fatalf("window after the job: %+v", w)
	}

	// Offline: the subpage says why, above the code by hand.
	if err := fx.st.TouchGatewayMeta(context.Background(), time.Now().Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	v = fx.render(t, "zh-Hans", HomeUI, duet)
	sec = gwSection(v, "配对")
	why = slices.IndexFunc(sec.Items, func(c wire.Component) bool {
		return strings.Contains(c.Text, "网关离线，暂时不能一键自动配对")
	})
	if _, auto, issue := pairOrder(v); auto >= 0 || why < 0 || why > issue {
		t.Fatalf("offline subpage: why %d issue %d: %s", why, issue, text(v))
	}
}

// With a gateway, the home's and 账号's entries carry a line on it (online, paired, one-tap pairable), worded
// differently so the two pages still never draw the same section or title.
func TestGatewayEntrySummaryOnHomeAndAccounts(t *testing.T) {
	fx := newGWFixture(t, true)
	for _, l := range bothLocales {
		home := fx.render(t, l, HomeUI, pageState{})
		list := fx.render(t, l, AccountsUI, pageState{})
		decodeChecked(t, "home "+string(l), home)
		decodeChecked(t, "accounts "+string(l), list)
		for _, v := range []*wire.View{home, list} {
			if !strings.Contains(text(v), `"key":"gw-summary"`) || !strings.Contains(text(v), l.t("在线", "Online")) {
				t.Fatalf("%s: no gateway summary: %s", l, text(v))
			}
		}
		if !strings.Contains(text(home), l.t("0 个已连回 · 2 个可一键配对", "0 connected · 2 one-tap")) ||
			!strings.Contains(text(list), l.t("还有 2 个账号可以一键自动配对", "2 more can pair with one tap")) {
			t.Fatalf("%s summary counts: home %s\nlist %s", l, text(home), text(list))
		}
		for _, a := range sectionJSON(home) {
			for _, b := range sectionJSON(list) {
				if a == b {
					t.Errorf("%s: both draw %s", l, a)
				}
			}
		}
		for _, hs := range home.Sections {
			for _, ls := range list.Sections {
				if hs.Title != "" && hs.Title == ls.Title {
					t.Errorf("%s: both have a section titled %q", l, hs.Title)
				}
			}
		}
	}
	// Offline shows in the summary.
	if err := fx.st.TouchGatewayMeta(context.Background(), time.Now().Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if v := fx.render(t, "zh-Hans", HomeUI, pageState{}); !strings.Contains(text(v), "离线") {
		t.Fatalf("offline summary: %s", text(v))
	}
}

func TestGWConnectorNameForSiblings(t *testing.T) {
	cases := map[string]string{
		"claude_duet":  "Ensemble",
		"gemini_tasks": "Ensemble",
		"dots":         "Ensemble",
		"chatgpt_work": "Ensemble Work",
		"chatgpt_chat": "Ensemble Chat",
	}
	for prov, want := range cases {
		if got := gwConnectorNameFor(prov); got != want {
			t.Errorf("%s: got %q, want %q", prov, got, want)
		}
	}
}
