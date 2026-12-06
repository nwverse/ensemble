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
	fx.club = core.New(core.Options{Registry: provider.NewRegistry(fx.duet, fx.gemini, echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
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
	// The code signs an agent in, once.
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
