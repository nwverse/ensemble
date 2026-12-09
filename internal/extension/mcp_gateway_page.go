package extension

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/mcpgw"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
)

// The 反向 MCP 网关 page: Ensemble's reverse MCP gateway (internal/mcpgw, docs/mcp-gateway.md) set up from inside
// Ensemble, without a shell. The gateway runs beside Persona and shares only mcp-gateway.db with this sandboxed
// extension: the page reads the gateway's live metadata (mcp_gateway_meta: heartbeat, public URL, version, read-only
// token mode), the pairings (Store.PairedAccounts: counts and tiers, never a token) and the repository allowlist from
// it, and writes there what the owner asks for, each behind a confirmation:
//
//   - a one-time pairing code for an account (Store.IssuePair: 10 minutes, one sign-in, L0/L1/L2), shown on this page
//     only and kept in memory, never in the page state or a tool's answer;
//   - disconnecting an account (Store.RevokeAccountTokens: its tokens, unused codes and pending sign-ins);
//   - granting repositories to one account or to every eligible account at once (Store.GrantRepo, exact owner/name,
//     mcpgw.CanonicalRepo, all-or-nothing validation), and taking one off (Store.RevokeRepo);
//   - pairing accounts automatically in the owner's own browser, one account or every unpaired one, as a
//     background job (the 20-second ui.action limit is never waited out): the agent's connector page gets the
//     gateway as a custom connector and its sign-in reaches the gateway's authorization page; only there, with the
//     page's origin checked against the gateway's issuer, is a fresh code minted and typed (provider.RunMCPAutoPair).
//     A sign-in, a human check, a busy browser or an unknown page stops that account with the manual steps instead.

const pageMCPGateway = "mcp_gateway"

const (
	actGWRefresh     = "gw_refresh"
	actGWIssue       = "gw_issue"
	actGWDisconnect  = "gw_disconnect"
	actGWGrant       = "gw_grant"
	actGWRepoRevoke  = "gw_repo_revoke"
	actGWAutoPair    = "gw_autopair"
	actGWAutoPairAll = "gw_autopair_all"
	// The pairing window (mcpgw/window.go) and the one-click Tailscale Funnel (mcpgw/funnel.go).
	actGWWindowOpen    = "gw_window_open"
	actGWWindowClose   = "gw_window_close"
	actGWFunnelOn      = "gw_funnel_on"
	actGWFunnelOff     = "gw_funnel_off"
	actGWFunnelDefault = "gw_funnel_default"
)

// gwActions are every action of the page (accounts.go routes them here).
var gwActions = []string{actGWRefresh, actGWIssue, actGWDisconnect, actGWGrant, actGWRepoRevoke, actGWAutoPair, actGWAutoPairAll,
	actGWWindowOpen, actGWWindowClose, actGWFunnelOn, actGWFunnelOff, actGWFunnelDefault, actGWFreeze, actGWUnfreeze}

const (
	fieldGWAccount = "gw_account"
	fieldGWTier    = "gw_tier"
	fieldGWRepos   = "gw_repos"
	fieldGWScope   = "gw_scope"
	fieldGWRepo    = "gw_repo"
	fieldGWMinutes = "gw_minutes"
	fieldGWCloseOn = "gw_close_on_pair"
	fieldGWIssuer  = "gw_issuer"
	gwIssuerFunnel = "funnel"
	gwScopeAll     = "__all__"
	// gwConnectorName is the connector's default name on the agents' pages.
	gwConnectorName = "Ensemble"
	// gwMaxGrant is how many repositories one grant takes.
	gwMaxGrant = 20
	// gwJobRowsMost bounds a job's remembered rows (and so the page and the tool's answer).
	gwJobRowsMost = 40
	// gwPairPerAccount bounds one account's automated pairing (both browser steps and the check after).
	gwPairPerAccount = 4 * time.Minute
	// gwConfirmWait is how long the job looks for the new pairing in mcp-gateway.db after the code was accepted.
	gwConfirmWait = 30 * time.Second
)

// gwAutoProviders are the agents whose accounts can be paired automatically (browser.MCPPairSupported).
var gwAutoProviders = []string{browser.SiteClaudeDuet.Provider, browser.SiteGeminiTasks.Provider, browser.SiteDots.Provider,
	browser.SiteChatGPTWork.Provider, browser.SiteChatGPTChat.Provider}

// gwStore is the gateway database the page and the tool use (the hand-off watcher's handle).
type gwStore interface {
	store() (*mcpgw.Store, string, error)
}

// gwCode is a pairing code issued on the page, shown until it expires. Memory only.
type gwCode struct {
	Code    string
	Tier    mcpgw.Tier
	Expires time.Time
}

// gwRow is one account's automated pairing outcome.
type gwRow struct {
	AccountID   string    `json:"account_id"`
	Name        string    `json:"name"`
	State       string    `json:"state"`
	Detail      string    `json:"detail,omitempty"`
	SettingsURL string    `json:"settings_url,omitempty"`
	At          time.Time `json:"at"`
}

// gwJob is the page's automated pairing job: at most one runs at a time.
type gwJob struct {
	Running  bool      `json:"running"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
	Tier     string    `json:"tier"`
	Total    int       `json:"total"`
	Rows     []gwRow   `json:"rows"`
}

// gwState is the page's memory: issued codes and the job. It lives with the extension's process; nothing of it goes
// into a page's state.
type gwState struct {
	mu    sync.Mutex
	codes map[string]gwCode
	job   gwJob
	// pair runs one account's automated pairing (tests replace it); nil is core.Space.AutoPairRemoteMCP.
	pair func(ctx context.Context, space *core.Space, accountID string, req provider.MCPPairRequest, mint provider.MCPPairMint) (provider.MCPPairStage, error)
	// changed is told when the job moves (the page is redrawn where it is shown).
	changed func()
	now     func() time.Time
	// confirmEvery is how often the job looks for the new pairing (tests shorten it).
	confirmEvery time.Duration
}

func newGWState() *gwState {
	return &gwState{codes: map[string]gwCode{}, now: time.Now, confirmEvery: time.Second}
}

func (g *gwState) code(account string) (gwCode, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.codes[account]
	if !ok || !g.now().Before(c.Expires) {
		delete(g.codes, account)
		return gwCode{}, false
	}
	return c, true
}

func (g *gwState) setCode(account string, c gwCode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.codes[account] = c
}

func (g *gwState) dropCode(account string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.codes, account)
}

// snapshot is the job as it is now (a copy).
func (g *gwState) snapshot() gwJob {
	g.mu.Lock()
	defer g.mu.Unlock()
	j := g.job
	j.Rows = slices.Clone(g.job.Rows)
	return j
}

func (g *gwState) setRow(r gwRow) {
	g.mu.Lock()
	r.At = g.now()
	r.Detail = clipRunes(r.Detail, 120)
	if !httpsURL(r.SettingsURL) {
		r.SettingsURL = ""
	}
	i := slices.IndexFunc(g.job.Rows, func(x gwRow) bool { return x.AccountID == r.AccountID })
	if i >= 0 {
		g.job.Rows[i] = r
	} else if len(g.job.Rows) < gwJobRowsMost {
		g.job.Rows = append(g.job.Rows, r)
	}
	changed := g.changed
	g.mu.Unlock()
	if changed != nil {
		changed()
	}
}

// gwAccount is an account as the page and the tool see it.
type gwAccount struct {
	Acct     protocol.Account
	Control  core.Control
	Eligible bool // not paused, assistant control not off: the gateway lets it pair and use its tools
	Auto     bool // its agent can be paired automatically in the browser
	Level    provider.MCPSupportLevel
	Paired   *mcpgw.PairedAccount
	Repos    []string
}

// gwView is what the page and the tool read: the gateway's metadata, the accounts with their pairings and repositories,
// the pairing window, the Tailscale Funnel and the last day's audit.
type gwView struct {
	Set      bool // the database is there (the gateway ran at least once)
	Meta     *mcpgw.GatewayMeta
	Live     bool
	Accounts []gwAccount
	Window   mcpgw.PairingWindow
	Funnel   mcpgw.FunnelState
	Audit    mcpgw.AuditSummary
	// Freeze is the owner's emergency write freeze; Calls the gateway's call audit for the last day (mcpgw/freeze.go).
	Freeze mcpgw.GatewayFreeze
	Calls  mcpgw.CallAuditSummary
}

// issuer is the default address new pairings are given: the live Funnel's when the owner made it the default, else
// the gateway's -issuer.
func (v gwView) issuer() string {
	if v.Funnel.On() && v.Funnel.DefaultIssuer == v.Funnel.URL {
		return v.Funnel.URL
	}
	if v.Meta == nil {
		return ""
	}
	return v.Meta.Issuer
}

func (v gwView) mcpURL() string {
	if v.Meta == nil {
		return ""
	}
	if iss := v.issuer(); iss != v.Meta.Issuer {
		return iss + "/mcp"
	}
	return v.Meta.MCPURL()
}

// funnelDefault says whether the Funnel address is the default.
func (v gwView) funnelDefault() bool { return v.Meta != nil && v.issuer() != v.Meta.Issuer }

// needsRepair are the paired accounts none of whose live pairings were made at issuer: switching the default to
// issuer leaves them connected where they are, and they need pairing again to use issuer.
func (v gwView) needsRepair(issuer string) []gwAccount {
	var out []gwAccount
	for _, ga := range v.Accounts {
		if ga.Paired != nil && !slices.Contains(ga.Paired.Resources, issuer+"/mcp") {
			out = append(out, ga)
		}
	}
	return out
}

// pairedAt are the paired accounts with a live pairing made at issuer.
func (v gwView) pairedAt(issuer string) []gwAccount {
	var out []gwAccount
	for _, ga := range v.Accounts {
		if ga.Paired != nil && slices.Contains(ga.Paired.Resources, issuer+"/mcp") {
			out = append(out, ga)
		}
	}
	return out
}

// readGW reads the gateway's view. A missing database is not an error (Set false).
func readGW(ctx context.Context, club *core.Club, gw gwStore, now time.Time) (gwView, *mcpgw.Store, error) {
	var out gwView
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return out, nil, err
	}
	status, err := space.Status(ctx)
	if err != nil {
		return out, nil, err
	}
	var st *mcpgw.Store
	if gw != nil {
		st, _, err = gw.store()
		if err != nil && !errors.Is(err, errNoGateway) {
			return out, nil, err
		}
	}
	paired := map[string]mcpgw.PairedAccount{}
	repos := map[string][]string{}
	if st != nil {
		out.Set = true
		if m, err := st.GatewayMeta(ctx); err == nil {
			out.Meta = &m
			out.Live = m.Live(now)
		}
		if list, err := st.PairedAccounts(ctx, now); err == nil {
			for _, p := range list {
				paired[p.AccountID] = p
			}
		}
		if list, err := st.AccountRepos(ctx, ""); err == nil {
			for _, r := range list {
				repos[r.AccountID] = append(repos[r.AccountID], r.Repo)
			}
		}
		if w, err := st.PairingWindow(ctx, now); err == nil {
			out.Window = w
		}
		if f, err := st.Funnel(ctx); err == nil {
			out.Funnel = f
		}
		if a, err := st.PairingAudit(ctx, now.Add(-24*time.Hour)); err == nil {
			out.Audit = a
		}
		// An older database without the freeze table reads not frozen (Available false): the page says so.
		if f, err := st.GatewayFreeze(ctx); err == nil {
			out.Freeze = f
		}
		if c, err := st.CallAudit(ctx, now.Add(-24*time.Hour), nil); err == nil {
			out.Calls = c
		}
	}
	for _, a := range status.Accounts {
		control, err := space.AssistantControl(ctx, a.AccountID)
		if err != nil || control == "" {
			control = core.ControlOff
		}
		ga := gwAccount{Acct: a, Control: control, Repos: repos[a.AccountID],
			Eligible: a.Status != protocol.AccountPaused && control != core.ControlOff,
			Auto:     slices.Contains(gwAutoProviders, a.Provider) && space.CanAutoPairMCP(a.Provider),
			Level:    space.RemoteMCPSupport(a.Provider).Level}
		if p, ok := paired[a.AccountID]; ok {
			ga.Paired = &p
		}
		out.Accounts = append(out.Accounts, ga)
	}
	return out, st, nil
}

func (v gwView) account(id string) (gwAccount, bool) {
	i := slices.IndexFunc(v.Accounts, func(a gwAccount) bool { return a.Acct.AccountID == id })
	if i < 0 {
		return gwAccount{}, false
	}
	return v.Accounts[i], true
}

// gatewayEntry is the section that opens the page: on the home, on 账号 and (for one account) on its page.
func gatewayEntry(l lang, at, account string) wire.Section {
	title := l.t("反向 MCP 网关", "Reverse MCP gateway")
	footer := l.t("让云端 Agent 反过来连回 Ensemble：查看网关是否在线、生成配对码、自动配对浏览器账号、放行代码仓库。",
		"Let cloud agents connect back to Ensemble: gateway status, pairing codes, automatic pairing of browser accounts, GitHub repositories.")
	button := l.t("打开反向 MCP 网关", "Open the reverse MCP gateway")
	if at == AccountsUI && account == "" {
		// 账号 and the home never draw the same section (pages_test.go): the settings list says it as a setting.
		title = l.t("外部 Agent 连回（反向 MCP 网关）", "Agents connecting back (reverse MCP gateway)")
		footer = l.t("管理反向 MCP 网关：网关状态、各账号的配对与断开、配对码、自动配对，以及每个账号或全部账号放行的代码仓库。",
			"Manage the reverse MCP gateway: its status, each account's pairing, pairing codes, automatic pairing, and the code repositories granted per account or to all.")
		button = l.t("管理反向 MCP 网关", "Manage the reverse MCP gateway")
	}
	if account != "" {
		title = l.t("反向 MCP", "Reverse MCP")
		footer = l.t("这个账号通过反向 MCP 网关连回 Ensemble 的配对状态、权限档位和放行的代码仓库。",
			"This account's pairing with the reverse MCP gateway, its tier and its GitHub repositories.")
		button = l.t("查看这个账号的反向 MCP", "This account's reverse MCP")
	}
	return wire.Section{Title: title, Footer: footer, Items: []wire.Component{{Type: "button", Title: button,
		Action: &wire.Action{ID: "open", Push: &wire.Push{UI: at, Title: l.t("反向 MCP 网关", "Reverse MCP gateway"),
			State: ext.EncodeState(pageState{Page: pageMCPGateway, Account: account})}}}}}
}

// gatewayListEntry is gatewayEntry on the home and on 账号 with a line on the gateway as it is now (online or not,
// paired accounts, accounts one tap can pair) once the gateway has run. The two pages word it differently: they never
// draw the same section (pages_test.go).
func (a *accounts) gatewayListEntry(ctx context.Context, l lang, c clock, at string) wire.Section {
	sec := gatewayEntry(l, at, "")
	view, _, err := readGW(ctx, a.club, a.gw, c.now)
	if err != nil || !view.Set || view.Meta == nil {
		return sec
	}
	paired := 0
	for _, ga := range view.Accounts {
		if ga.Paired != nil {
			paired++
		}
	}
	auto := len(gwAutoTargets(view))
	row := wire.Component{Type: "row", Key: "gw-summary", Icon: "link", Badge: gwLiveBadge(l, view)}
	if at == AccountsUI {
		row.Title = l.t("网关概况", "Gateway overview")
		row.Value = fmt.Sprintf(l.t("已配对 %d 个账号", "%d paired"), paired)
		row.Subtitle = fmt.Sprintf(l.t("还有 %d 个账号可以一键自动配对", "%d more can pair with one tap"), auto)
	} else {
		row.Title = l.t("网关现在", "Gateway now")
		row.Value = fmt.Sprintf(l.t("%d 个已连回 · %d 个可一键配对", "%d connected · %d one-tap"), paired, auto)
	}
	sec.Items = append([]wire.Component{row}, sec.Items...)
	return sec
}

// gwConnectorNameFor picks the connector label on each agent's settings page so sibling entries sharing one
// ChatGPT web login register and manage distinct connectors instead of colliding on one.
func gwConnectorNameFor(providerName string) string {
	switch providerName {
	case browser.SiteChatGPTWork.Provider:
		return gwConnectorName + " Work"
	case browser.SiteChatGPTChat.Provider:
		return gwConnectorName + " Chat"
	}
	return gwConnectorName
}

// gwAutoPairTitle is the one-click pairing button on an account's page.
func gwAutoPairTitle(l lang, ga gwAccount) string {
	if ga.Paired != nil {
		return l.t("重新一键自动配对", "Auto pair again")
	}
	return l.t("一键自动配对", "One-click auto pair")
}

// accountGatewaySection is the 反向 MCP block of an account's own page: its pairing as the gateway sees it now, its
// row of a running or finished automatic pairing, and the one step that pairs it from here (one tap in the browser
// for an automatic agent, a code by hand for a manual one), with the full gateway page one tap away. Its buttons
// carry their own values and never submit the page: the account page's other fields (name, model, assistant control)
// are not theirs to send. refresh says the page should be drawn again soon (this account's pairing is under way).
func (a *accounts) accountGatewaySection(ctx context.Context, l lang, c clock, at string, acct protocol.Account) (sec wire.Section, refresh bool) {
	id := acct.AccountID
	manage := wire.Component{Type: "button", Title: l.t("管理反向 MCP（档位、配对码与仓库）", "Manage reverse MCP (tier, code & repos)"),
		Action: &wire.Action{ID: "open", Push: &wire.Push{UI: at, Title: l.t("反向 MCP 网关", "Reverse MCP gateway"),
			State: ext.EncodeState(pageState{Page: pageMCPGateway, Account: id})}}}
	sec = wire.Section{Title: l.t("反向 MCP", "Reverse MCP"),
		Footer: l.t("让这个账号的云端 Agent 通过反向 MCP 网关连回 Ensemble：读收件箱、上报状态、提交产物。配对码只显示在管理页上，从不写进页面状态。",
			"Lets this account's cloud agent connect back to Ensemble through the reverse MCP gateway: inbox, status, artifacts. A pairing code shows only on the management page and never in the page state.")}
	view, _, err := readGW(ctx, a.club, a.gw, c.now)
	ga, ok := view.account(id)
	if err != nil || !ok {
		sec.Items = []wire.Component{manage}
		return sec, false
	}
	var job gwJob
	if a.gwState != nil {
		job = a.gwState.snapshot()
	}
	set := view.Set && view.Meta != nil
	manual := ga.Level == provider.MCPSupported || ga.Level == provider.MCPPartial
	if !set {
		sec.Items = append(sec.Items,
			wire.Component{Type: "row", Title: l.t("连接状态", "Connection"), Value: l.t("网关还没运行过", "Gateway not started"),
				Badge: &wire.Badge{Text: l.t("未启动", "Not started"), Tone: wire.ToneNeutral}},
			wire.Component{Type: "text", Style: "secondary", Text: l.t("在运行 Persona 的电脑上启动反向 MCP 网关后，这里会显示这个账号的配对状态，并能直接配对。",
				"Once the reverse MCP gateway runs on the computer with Persona, this shows the account's pairing and pairs it from here.")})
	} else {
		words, badge := pairedWords(l, c, ga.Paired)
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: l.t("连接状态", "Connection"), Value: words, Badge: badge})
		switch {
		case !ga.Eligible:
			sec.Items = append(sec.Items, wire.Component{Type: "text", Style: "secondary", Text: l.t("这个账号已暂停或助手指挥为「关」，网关不让它配对：先在上面打开助手指挥。",
				"This account is paused or its assistant control is off, so the gateway does not pair it: turn on assistant control above first.")})
		case !view.Live:
			sec.Items = append(sec.Items, wire.Component{Type: "text", Style: "secondary", Text: l.t("网关现在离线（超过 3 分钟没有心跳），等它重新在线后才能配对。",
				"The gateway is offline (no heartbeat for 3 minutes); pairing waits until it is back.")})
		}
	}
	// This account's row of the automatic pairing job, live.
	if i := slices.IndexFunc(job.Rows, func(r gwRow) bool { return r.AccountID == id }); i >= 0 {
		r := job.Rows[i]
		words, tone := gwStateWords(l, r.State)
		row := wire.Component{Type: "row", Key: "gwjob-" + id, Title: l.t("自动配对", "Automatic pairing"), Value: c.at(l, r.At.UnixMilli()),
			Subtitle: r.Detail, Badge: &wire.Badge{Text: words, Tone: tone}}
		sec.Items = append(sec.Items, row)
		if r.State == "running" || r.State == "queued" {
			refresh = true
		}
		if gwNeedsManual(r.State) {
			if httpsURL(r.SettingsURL) {
				sec.Items = append(sec.Items, wire.Component{Type: "link", Title: l.t("打开连接器设置页", "Open the connector settings"), URL: r.SettingsURL})
			}
			if view.mcpURL() != "" {
				sec.Items = append(sec.Items, wire.Component{Type: "text", Text: gwManual(l, view.mcpURL())})
			}
		}
	}
	switch {
	case set && ga.Eligible && ga.Auto && view.Live && !job.Running:
		sec.Items = append(sec.Items, wire.Component{Type: "button", Title: gwAutoPairTitle(l, ga),
			Action: &wire.Action{ID: actGWAutoPair, Values: map[string]string{fieldGWAccount: id, fieldGWTier: string(mcpgw.TierL2)},
				Confirm: l.t("会在你电脑上 Persona 控制的浏览器里给这个账号添加你自己的 Ensemble 连接器（按需确认服务商的自定义连接器信任提示），并在到达本网关授权页后自动填入新配对码（L2 档位，后台进行，进度显示在这页）。遇到登录或人机验证会停下。继续吗？",
					"In the browser Persona controls on your computer, adds your Ensemble connector to this account (confirming the service's custom-connector trust prompt when shown) and, once on this gateway's authorization page, enters a fresh code (tier L2, in the background, progress on this page). A sign-in or human check stops it. Continue?")}})
	case set && ga.Eligible && ga.Auto && view.Live && job.Running:
		sec.Items = append(sec.Items, wire.Component{Type: "text", Style: "secondary", Text: l.t("自动配对正在进行，结束后才能再一键自动配对。",
			"An automatic pairing is running; one-click pairing is available again once it ends.")})
	case set && ga.Eligible && !ga.Auto && manual:
		sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("生成配对码（手动配对）", "Generate pairing code (manual)"),
			Action: &wire.Action{ID: actGWIssue, Values: map[string]string{fieldGWAccount: id, fieldGWTier: string(mcpgw.TierL2)},
				Confirm: l.t("为这个账号生成一个 10 分钟内有效、只能用一次的配对码（L2），只显示在接下来打开的反向 MCP 页上，再按那里的步骤在该服务里手动添加连接器。继续吗？",
					"Generate a one-time pairing code (L2, 10 minutes) for this account, shown only on the reverse MCP page that opens next, then add the connector by hand in the service as described there. Continue?")}})
	}
	if !ga.Auto && !manual {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Style: "secondary", Text: l.t("这个服务不支持添加自定义远端 MCP 连接器，所以不能和反向 MCP 网关配对。",
			"This service does not support custom remote MCP connectors, so it cannot pair with the reverse MCP gateway.")})
	}
	sec.Items = append(sec.Items, manage)
	return sec, refresh
}

func tierChoices(l lang) []wire.Choice {
	return []wire.Choice{
		{Value: string(mcpgw.TierL2), Title: l.t("L2：收件箱、上报、产物、申请交接", "L2: inbox, status, artifacts, hand-offs")},
		{Value: string(mcpgw.TierL1), Title: l.t("L1：收件箱、上报、产物", "L1: inbox, status, artifacts")},
		{Value: string(mcpgw.TierL0), Title: l.t("L0：只读收件箱与上报状态", "L0: inbox and status only")},
	}
}

func gwStateWords(l lang, s string) (string, string) {
	switch provider.MCPPairState(s) {
	case "running":
		return l.t("进行中", "Running"), wire.ToneNeutral
	case "queued":
		return l.t("排队中", "Queued"), wire.ToneNeutral
	case "paired":
		return l.t("已配对", "Paired"), wire.TonePositive
	case provider.MCPPairAlready:
		return l.t("已连接", "Connected"), wire.TonePositive
	case provider.MCPPairSubmitted:
		return l.t("待核对", "Check"), wire.ToneCaution
	case provider.MCPPairSignedOut:
		return l.t("没登录", "Signed out"), wire.ToneCaution
	case provider.MCPPairHumanCheck:
		return l.t("人机验证", "Human check"), wire.ToneCaution
	case provider.MCPPairBrowserBusy:
		return l.t("浏览器忙", "Browser busy"), wire.ToneCaution
	case provider.MCPPairPlanBlocked:
		return l.t("套餐/开发者模式", "Plan / dev mode"), wire.ToneCaution
	case provider.MCPPairOriginMismatch:
		return l.t("地址不符已停", "Wrong host"), wire.ToneDanger
	case provider.MCPPairWrongAccount:
		return l.t("账号不符", "Wrong account"), wire.ToneDanger
	case provider.MCPPairCodeRejected:
		return l.t("配对码被拒", "Code refused"), wire.ToneDanger
	case provider.MCPPairUnrecognized:
		return l.t("页面不认识", "Unknown page"), wire.ToneCaution
	case provider.MCPPairUnsupported:
		return l.t("不支持", "Unsupported"), wire.ToneNeutral
	}
	return l.t("没成功", "Failed"), wire.ToneDanger
}

// gwManual is the manual fallback for an account: where to add the connector and what to fill in.
func gwManual(l lang, mcpURL string) string {
	return fmt.Sprintf(l.t("手动配对：在该 Agent 的连接器设置页添加自定义连接器，名称填 %s，服务器地址填 %s，点连接后在 Ensemble 的授权页填入下面「生成配对码」得到的码。",
		"Manual pairing: on the agent's connector settings page add a custom connector named %s with server URL %s, connect, and enter a code from Generate a pairing code on Ensemble's authorization page."),
		gwConnectorName, mcpURL)
}

func (a *accounts) mcpGatewayView(ctx context.Context, r *ext.UIRequest, l lang, st *pageState) *wire.View {
	at := ui(r)
	v := &wire.View{Title: l.t("反向 MCP 网关", "Reverse MCP gateway"), RefreshAfter: 60}
	c := a.clock(r)
	view, _, err := readGW(ctx, a.club, a.gw, c.now)
	if err != nil {
		v.Sections = []wire.Section{{Items: []wire.Component{{Type: "text", Text: reason(l, err, "")}}}}
		return v
	}
	job := a.gwState.snapshot()
	if job.Running {
		v.RefreshAfter = 5
	} else if view.Window.Open || view.Funnel.State == mcpgw.FunnelPending {
		v.RefreshAfter = 30 // the window's countdown, the Funnel's outcome
	}
	var sections []wire.Section
	status := wire.Section{Title: l.t("网关状态", "Gateway")}
	switch {
	case !view.Set || view.Meta == nil:
		status.Items = []wire.Component{{Type: "empty", Icon: "link", Title: l.t("网关还没有运行过", "The gateway has not run yet"),
			Detail: l.t("在运行 Persona 的电脑上启动它：personal-agent-club mcp-gateway -data <扩展的数据目录> -issuer https://<你的公网地址>（前面放 HTTPS 反向代理或隧道）。启动后这里会显示在线和连接地址，不用再登录服务器。",
				"Start it on the computer running Persona: personal-agent-club mcp-gateway -data <the extension's data folder> -issuer https://<your public address> (behind an HTTPS proxy or tunnel). Once it runs, this page shows it online with its address; no shell needed after that.")}}
	default:
		m := view.Meta
		badge := gwLiveBadge(l, view)
		token := l.t("未启用（只能读公开仓库）", "Off (public repositories only)")
		if m.HasGitHubROToken {
			token = l.t("已启用（只读）", "On (read-only)")
		}
		status.Items = []wire.Component{
			{Type: "row", Title: l.t("状态", "Status"), Value: c.at(l, m.UpdatedAt), Badge: badge},
			{Type: "row", Title: l.t("连接地址", "Server URL"), Value: view.mcpURL()},
			{Type: "row", Title: l.t("版本", "Version"), Value: cmpOr(m.Version, "-")},
			{Type: "row", Title: l.t("GitHub 只读令牌", "GitHub read-only token"), Value: token},
		}
		if !view.Live {
			status.Footer = l.t("超过 3 分钟没有心跳：网关没在运行（或那台电脑睡眠了）。配对码和自动配对要等它重新在线。",
				"No heartbeat for 3 minutes: the gateway is not running (or its computer sleeps). Pairing waits until it is back.")
		}
	}
	status.Items = append(status.Items, wire.Component{Type: "button", Title: l.t("刷新", "Refresh"), Action: &wire.Action{ID: actGWRefresh}})
	sections = append(sections, status)
	if st.Account != "" {
		// An account's own page shows its own row of the job only.
		job.Rows = slices.DeleteFunc(job.Rows, func(r gwRow) bool { return r.AccountID != st.Account })
	}
	if len(job.Rows) > 0 {
		sections = append(sections, a.gwJobSection(l, c, job, view))
	}
	if st.Account != "" {
		acct, ok := view.account(st.Account)
		if !ok {
			v.Sections = append(sections, wire.Section{Items: []wire.Component{{Type: "empty", Icon: "warning",
				Title: l.t("这个账号已不在", "This account is gone")}}})
			return v
		}
		v.Title = l.t("反向 MCP · ", "Reverse MCP · ") + accountTitle(l, acct.Acct)
		v.Sections = append(sections, a.gwAccountSections(l, c, view, acct, job.Running)...)
		return v
	}
	// One-click pairing comes right below the gateway's state (and a running job's progress), above the accounts, so
	// it is on the first screen of a phone; the global grant follows the accounts.
	set := view.Set && view.Meta != nil
	if set {
		// The emergency freeze right under the gateway's state, then the pairing window: new pairings, by hand or
		// automatic, start there.
		sections = append(sections, a.gwFreezeSection(l, c, view), a.gwWindowSection(l, c, view), a.gwAutoPairSection(l, view, job.Running))
	}
	sections = append(sections, a.gwAccountsSection(l, c, at, view))
	if set {
		sections = append(sections, a.gwFunnelSection(l, c, view), a.gwGlobalGrantSection(l, view))
	}
	v.Sections = sections
	return v
}

// gwLiveBadge is the gateway's state in a word: online, offline, or stopped.
func gwLiveBadge(l lang, view gwView) *wire.Badge {
	switch {
	case view.Live:
		return &wire.Badge{Text: l.t("在线", "Online"), Tone: wire.TonePositive}
	case view.Meta != nil && view.Meta.StoppedAt != 0:
		return &wire.Badge{Text: l.t("已停止", "Stopped"), Tone: wire.ToneCaution}
	}
	return &wire.Badge{Text: l.t("离线", "Offline"), Tone: wire.ToneDanger}
}

func cmpOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func (a *accounts) gwJobSection(l lang, c clock, job gwJob, view gwView) wire.Section {
	done := 0
	for _, r := range job.Rows {
		if r.State != "running" && r.State != "queued" {
			done++
		}
	}
	title := fmt.Sprintf(l.t("自动配对进度（%d/%d）", "Automatic pairing (%d/%d)"), done, job.Total)
	if !job.Running {
		title = fmt.Sprintf(l.t("上次自动配对（%d 个账号）", "Last automatic pairing (%d accounts)"), job.Total)
	}
	sec := wire.Section{Title: title, Footer: l.t("在你电脑上 Persona 控制的浏览器里逐个进行。遇到登录、人机验证、浏览器正忙或认不出的页面会立刻停下这个账号，改用手动配对。",
		"Runs one account at a time in the browser Persona controls on your computer. A sign-in, human check, busy browser or unknown page stops that account; pair it by hand instead.")}
	manualShown := false
	for _, r := range job.Rows {
		words, tone := gwStateWords(l, r.State)
		row := wire.Component{Type: "row", Key: "gwjob-" + r.AccountID, Title: cmpOr(r.Name, r.AccountID), Value: c.at(l, r.At.UnixMilli()),
			Badge: &wire.Badge{Text: words, Tone: tone}}
		if r.Detail != "" {
			row.Subtitle = r.Detail
		}
		sec.Items = append(sec.Items, row)
		if gwNeedsManual(r.State) {
			if httpsURL(r.SettingsURL) {
				sec.Items = append(sec.Items, wire.Component{Type: "link", Title: l.t("打开连接器设置页", "Open the connector settings"), URL: r.SettingsURL})
			}
			if !manualShown && view.mcpURL() != "" {
				sec.Items = append(sec.Items, wire.Component{Type: "text", Text: gwManual(l, view.mcpURL())})
				manualShown = true
			}
			sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("生成配对码", "Generate a pairing code"),
				Action: &wire.Action{ID: actGWIssue, Values: map[string]string{fieldGWAccount: r.AccountID},
					Confirm: l.t("为这个账号生成一个 10 分钟内有效、只能用一次的配对码（L2），只显示在这页上。继续吗？",
						"Generate a one-time pairing code (L2, 10 minutes) for this account, shown on this page only. Continue?")}})
		}
	}
	return sec
}

// gwNeedsManual says whether a job row ended short of a pairing the owner can finish by hand.
func gwNeedsManual(state string) bool {
	switch state {
	case "running", "queued", "paired", string(provider.MCPPairAlready), string(provider.MCPPairUnsupported):
		return false
	}
	return true
}

func pairedWords(l lang, c clock, p *mcpgw.PairedAccount) (string, *wire.Badge) {
	if p == nil {
		return l.t("未配对", "Not paired"), &wire.Badge{Text: l.t("未配对", "Not paired"), Tone: wire.ToneNeutral}
	}
	return fmt.Sprintf(l.t("%s · %d 个连接 · 最近 %s", "%s · %d connection(s) · last %s"), p.Tier, p.Families, c.at(l, p.LastUsedAt)),
		&wire.Badge{Text: l.t("已配对 ", "Paired ") + string(p.Tier), Tone: wire.TonePositive}
}

func gwLevelWords(l lang, ga gwAccount) string {
	switch {
	case ga.Auto:
		return l.t("可自动配对", "Automatic pairing")
	case ga.Level == provider.MCPSupported || ga.Level == provider.MCPPartial:
		return l.t("可手动配对", "Manual pairing")
	}
	return l.t("可手动配对（看该服务是否支持自定义连接器）", "Manual (if the service takes custom connectors)")
}

func (a *accounts) gwAccountsSection(l lang, c clock, at string, view gwView) wire.Section {
	sec := wire.Section{Title: l.t("账号", "Accounts"),
		Footer: l.t("点开一个账号：生成配对码、自动配对、断开，或放行 / 移除 GitHub 仓库。助手指挥为「关」或已暂停的账号不能配对。",
			"Open an account to generate a code, pair it automatically, disconnect it, or grant and remove GitHub repositories. Accounts that are paused or whose assistant control is off cannot pair.")}
	for _, ga := range view.Accounts {
		words, badge := pairedWords(l, c, ga.Paired)
		if !ga.Eligible && ga.Paired == nil {
			badge = &wire.Badge{Text: l.t("不能配对", "Cannot pair"), Tone: wire.ToneNeutral}
		}
		sub := providerName(l, ga.Acct.Provider) + " · " + gwLevelWords(l, ga) + " · " + fmt.Sprintf(l.t("%d 个仓库", "%d repositories"), len(ga.Repos))
		sec.Items = append(sec.Items, wire.Component{Type: "row", Key: "gwacct-" + ga.Acct.AccountID, Icon: "person",
			Title: accountTitle(l, ga.Acct), Subtitle: sub, Value: words, Badge: badge,
			Action: &wire.Action{ID: "open", Push: &wire.Push{UI: at, Title: l.t("反向 MCP 网关", "Reverse MCP gateway"),
				State: ext.EncodeState(pageState{Page: pageMCPGateway, Account: ga.Acct.AccountID})}}})
	}
	if len(sec.Items) == 0 {
		sec.Items = []wire.Component{{Type: "empty", Icon: "person", Title: l.t("还没有接入任何账号", "No accounts yet")}}
	}
	return sec
}

// gwAutoTargets are the accounts the global automatic pairing would run on: eligible, automatic, not paired.
func gwAutoTargets(view gwView) []gwAccount {
	var out []gwAccount
	for _, ga := range view.Accounts {
		if ga.Eligible && ga.Auto && ga.Paired == nil {
			out = append(out, ga)
		}
	}
	return out
}

// gwGrantTargets are the accounts a global grant goes to: every eligible or paired account.
func gwGrantTargets(view gwView) []gwAccount {
	var out []gwAccount
	for _, ga := range view.Accounts {
		if ga.Eligible || ga.Paired != nil {
			out = append(out, ga)
		}
	}
	return out
}

// gwAutoPairSection is the top-level page's one-click pairing of every unpaired automatic account.
func (a *accounts) gwAutoPairSection(l lang, view gwView, running bool) wire.Section {
	targets := gwAutoTargets(view)
	auto := wire.Section{Title: l.t("一键自动配对", "Pair all automatically"),
		Footer: l.t("在电脑上 Persona 控制的浏览器里，给每个还没配对的 Claude、Gemini、ChatGPT 账号添加名为 Ensemble 的连接器并完成授权，一个接一个在后台进行。只在浏览器到达本网关自己的授权页、且地址核对一致后才生成配对码；从不输入密码、两步验证码或通行密钥，也不绕过人机验证。",
			"In the browser Persona controls on your computer, adds a connector named Ensemble to each unpaired Claude, Gemini and ChatGPT account and signs it in, one after another in the background. A code is generated only once the browser is on this gateway's own authorization page with its address checked; it never types a password, 2FA code or passkey, nor gets past a human check.")}
	switch {
	case running:
		auto.Items = []wire.Component{{Type: "text", Text: l.t("自动配对正在进行，进度见上方。", "Automatic pairing is running; see above.")}}
	case !view.Live:
		auto.Items = []wire.Component{{Type: "text", Text: l.t("网关离线，等它在线后再自动配对。", "The gateway is offline; pair once it is back.")}}
	case len(targets) == 0:
		auto.Items = []wire.Component{{Type: "text", Text: l.t("没有可以自动配对的未配对账号。", "No unpaired account can be paired automatically.")}}
	default:
		names := make([]string, 0, len(targets))
		for _, t := range targets {
			names = append(names, accountTitle(l, t.Acct))
		}
		auto.Items = []wire.Component{
			{Type: "row", Title: fmt.Sprintf(l.t("将配对 %d 个账号", "%d accounts to pair"), len(targets)), Value: joinFit(l, names, 400)},
			{Type: "field", Name: fieldGWTier, Label: l.t("权限档位", "Tier"), Kind: wire.FieldKindChoice, Choices: tierChoices(l), Value: string(mcpgw.TierL2)},
			{Type: "button", Title: l.t("一键自动配对全部", "Pair all automatically"), Action: &wire.Action{ID: actGWAutoPairAll, Submit: true,
				Confirm: fmt.Sprintf(l.t("会在你电脑的浏览器里依次为 %d 个账号添加你自己的 Ensemble 连接器（按需确认信任提示）并授权（后台进行，可离开这页）。遇到登录或人机验证会停下该账号。继续吗？",
					"Adds your Ensemble connector to %d accounts in your computer's browser (confirming the custom-connector trust prompt when shown), one by one in the background (you may leave this page). A sign-in or human check stops that account. Continue?"), len(targets))}},
		}
	}
	return auto
}

// gwGlobalGrantSection grants repositories to every account that can pair or is paired.
func (a *accounts) gwGlobalGrantSection(l lang, view gwView) wire.Section {
	grant := wire.Section{Title: l.t("全局放行 GitHub 仓库", "Grant GitHub repositories to all"),
		Footer: l.t("写 owner/name，一行或逗号分隔一个；不接受网址、通配符或带令牌的写法，有一个不合格就全部不放行。放行给所有能配对或已配对的账号；网关只读 GitHub，写操作仍要你在手机上批准。",
			"Write owner/name, one per line or comma-separated; no URLs, wildcards or tokens, and one bad entry grants nothing. Granted to every account that can pair or is paired; the gateway only reads GitHub, and writes still need your approval on the phone."),
		Items: []wire.Component{
			{Type: "field", Name: fieldGWRepos, Label: l.t("仓库", "Repositories"), Kind: wire.FieldKindMultiline, Placeholder: "octo-org/app, octo-org/docs"},
			{Type: "button", Title: l.t("放行给全部账号", "Grant to all accounts"), Action: &wire.Action{ID: actGWGrant, Submit: true,
				Values: map[string]string{fieldGWScope: gwScopeAll},
				Confirm: fmt.Sprintf(l.t("把这些仓库放行给 %d 个账号：它们配对的 Agent 可以通过网关读取这些仓库、提交需要你批准的修改建议。继续吗？",
					"Grant these repositories to %d accounts: their paired agents may read them through the gateway and propose changes for your approval. Continue?"), len(gwGrantTargets(view)))}},
		}}
	return grant
}

func (a *accounts) gwAccountSections(l lang, c clock, view gwView, ga gwAccount, running bool) []wire.Section {
	id := ga.Acct.AccountID
	words, badge := pairedWords(l, c, ga.Paired)
	info := wire.Section{Items: []wire.Component{
		{Type: "row", Title: l.t("服务", "Service"), Value: providerName(l, ga.Acct.Provider)},
		{Type: "row", Title: l.t("配对", "Pairing"), Value: words, Badge: badge},
		{Type: "row", Title: l.t("支持", "Support"), Value: gwLevelWords(l, ga)},
	}}
	if ga.Paired != nil {
		info.Items = append(info.Items, wire.Component{Type: "row", Title: l.t("首次配对", "First paired"), Value: c.at(l, ga.Paired.CreatedAt)})
	}
	if !ga.Eligible {
		info.Footer = l.t("这个账号已暂停或助手指挥为「关」：网关不让它配对，也不让已配对的连接使用。先在账号页打开助手指挥。",
			"This account is paused or its assistant control is off: the gateway neither pairs it nor serves its connections. Turn on assistant control on its page first.")
	}
	sections := []wire.Section{info}
	if !view.Set || view.Meta == nil {
		return sections
	}
	pair := wire.Section{Title: l.t("配对", "Pair")}
	if code, ok := a.gwState.code(id); ok {
		pair.Items = append(pair.Items,
			wire.Component{Type: "row", Title: l.t("配对码", "Pairing code"), Value: code.Code,
				Badge: &wire.Badge{Text: string(code.Tier), Tone: wire.ToneNeutral}},
			wire.Component{Type: "row", Title: l.t("有效到", "Valid until"), Value: c.at(l, code.Expires.UnixMilli())},
			wire.Component{Type: "text", Text: l.t("只能用一次，只显示在这页上。在 Agent 连接 Ensemble 时打开的授权页里填入。",
				"One use, shown only here. Enter it on the authorization page the agent opens when connecting to Ensemble.")})
	}
	pair.Items = append(pair.Items, wire.Component{Type: "row", Title: l.t("连接地址", "Server URL"), Value: view.mcpURL()})
	if view.Window.Open {
		pair.Items = append(pair.Items, wire.Component{Type: "row", Title: l.t("配对窗口", "Pairing window"),
			Badge: &wire.Badge{Text: l.t("开放中", "Open"), Tone: wire.ToneCaution}, Value: c.at(l, view.Window.OpenUntil) + l.t("关闭", "")})
	} else {
		pair.Items = append(pair.Items, wire.Component{Type: "text", Text: l.t("配对窗口关着：用配对码手动配对前，先在反向 MCP 网关页「开启配对」（一键自动配对会自己开关）。",
			"Pairing is closed: before pairing by hand with a code, open it on the reverse MCP gateway page (automatic pairing opens and closes it by itself).")})
	}
	if ga.Eligible {
		pair.Items = append(pair.Items,
			wire.Component{Type: "field", Name: fieldGWTier, Label: l.t("权限档位", "Tier"), Kind: wire.FieldKindChoice, Choices: tierChoices(l), Value: string(mcpgw.TierL2)})
		// One-click pairing first, right below the tier it submits; a code by hand after it.
		if ga.Auto {
			switch {
			case !view.Live:
				pair.Items = append(pair.Items, wire.Component{Type: "text", Text: l.t("网关离线，暂时不能一键自动配对：等它重新在线，或先用下面的配对码手动配对。",
					"The gateway is offline, so one-click pairing waits until it is back; meanwhile pair by hand with a code below.")})
			case running:
				pair.Items = append(pair.Items, wire.Component{Type: "text", Text: l.t("已有一个自动配对正在进行（进度见上方），结束后才能再一键自动配对。",
					"An automatic pairing is running (see above); one-click pairing is available again once it ends.")})
			default:
				pair.Items = append(pair.Items, wire.Component{Type: "button", Title: l.t("一键自动配对", "One-click auto pair"),
					Action: &wire.Action{ID: actGWAutoPair, Submit: true, Values: map[string]string{fieldGWAccount: id},
						Confirm: l.t("会在你电脑上 Persona 控制的浏览器里给这个账号添加你自己的 Ensemble 连接器（按需确认信任提示），并在浏览器到达本网关的授权页后自动填入新配对码（后台进行）。遇到登录或人机验证会停下。继续吗？",
							"In the browser Persona controls on your computer, adds your Ensemble connector to this account (confirming the custom-connector trust prompt when shown) and, once on this gateway's authorization page, enters a fresh code (in the background). A sign-in or human check stops it. Continue?")}})
			}
		}
		pair.Items = append(pair.Items,
			wire.Component{Type: "button", Title: l.t("生成配对码", "Generate a pairing code"), Action: &wire.Action{ID: actGWIssue, Submit: true,
				Values: map[string]string{fieldGWAccount: id},
				Confirm: l.t("生成一个 10 分钟内有效、只能用一次的配对码。拿到它的人可以让一个 Agent 以这个账号的身份、按所选档位连接 Ensemble。继续吗？",
					"Generate a one-time pairing code valid for 10 minutes. Whoever holds it can connect one agent to Ensemble as this account at the chosen tier. Continue?")}})
		pair.Footer = gwManual(l, view.mcpURL())
	}
	if ga.Paired != nil {
		pair.Items = append(pair.Items, wire.Component{Type: "button", Title: l.t("断开配对", "Disconnect"), Role: "destructive",
			Action: &wire.Action{ID: actGWDisconnect, Values: map[string]string{fieldGWAccount: id},
				Confirm: l.t("断开后这个账号的所有 Agent 连接立刻失效（令牌作废，未用的配对码也作废），要再用需重新配对。放行的仓库保留。继续吗？",
					"Every agent connection of this account stops at once (tokens and unused codes revoked); pair again to reconnect. Granted repositories stay. Continue?")}})
	}
	sections = append(sections, pair)
	repos := wire.Section{Title: fmt.Sprintf(l.t("放行的 GitHub 仓库（%d 个）", "GitHub repositories (%d)"), len(ga.Repos)),
		Footer: l.t("网关只为这些仓库读 GitHub；没放行的一律拒绝。写 owner/name，一行或逗号分隔一个。",
			"The gateway reads GitHub only for these; anything else is refused. Write owner/name, one per line or comma-separated.")}
	for _, r := range ga.Repos {
		repos.Items = append(repos.Items, wire.Component{Type: "row", Key: "gwrepo-" + r, Title: r,
			Action: &wire.Action{ID: actGWRepoRevoke, Values: map[string]string{fieldGWAccount: id, fieldGWRepo: r},
				Confirm: l.t("从这个账号移除 "+r+"：它的 Agent 之后不能再通过网关读这个仓库。继续吗？", "Remove "+r+" from this account: its agents can no longer read it through the gateway. Continue?")}})
	}
	if len(ga.Repos) == 0 {
		repos.Items = append(repos.Items, wire.Component{Type: "text", Text: l.t("还没有放行任何仓库。", "None granted yet.")})
	}
	if ga.Eligible || ga.Paired != nil {
		repos.Items = append(repos.Items,
			wire.Component{Type: "field", Name: fieldGWRepos, Label: l.t("放行仓库", "Grant repositories"), Kind: wire.FieldKindMultiline, Placeholder: "octo-org/app"},
			wire.Component{Type: "button", Title: l.t("放行给这个账号", "Grant to this account"), Action: &wire.Action{ID: actGWGrant, Submit: true,
				Values: map[string]string{fieldGWScope: id},
				Confirm: l.t("这个账号配对的 Agent 可以通过网关读取这些仓库、提交需要你批准的修改建议。继续吗？",
					"This account's paired agents may read these repositories through the gateway and propose changes for your approval. Continue?")}})
	}
	sections = append(sections, repos)
	return sections
}

// parseGWRepos reads a grant's repositories: every one must be an exact owner/name (mcpgw.CanonicalRepo) or the grant
// is refused whole.
func parseGWRepos(raw string) ([]string, []string) {
	var good, bad []string
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == '\t' || r == '，' || r == '、' }) {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		c, err := mcpgw.CanonicalRepo(f)
		if err != nil {
			bad = append(bad, clipRunes(f, 60))
			continue
		}
		if !slices.Contains(good, c) {
			good = append(good, c)
		}
	}
	return good, bad
}

// gwAction handles the page's actions.
func (a *accounts) gwAction(ctx context.Context, r *ext.UIRequest, l lang, st pageState) (*wire.ActionResult, error) {
	note := func(text, tone string) (*wire.ActionResult, error) {
		st.Note, st.NoteTone = clipRunes(text, wire.StringMost), tone
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
	}
	refuse := func(text string) (*wire.ActionResult, error) { return note(text, wire.ToneDanger) }
	now := a.gwState.now()
	view, gst, err := readGW(ctx, a.club, a.gw, now)
	if err != nil {
		return refuse(reason(l, err, ""))
	}
	if r.Action == actGWRefresh {
		return &wire.ActionResult{View: a.view(ctx, r, st)}, nil
	}
	if gst == nil || view.Meta == nil {
		return refuse(l.t("反向 MCP 网关还没有运行过：先在电脑上启动 personal-agent-club mcp-gateway", "The reverse MCP gateway has not run yet: start personal-agent-club mcp-gateway first"))
	}
	areq := actionReq{ctx: ctx, l: l, now: now, loc: a.clock(r).loc, action: r.Action, values: r.Values}
	if msg, tone, ok, err := a.gwFreezeAction(areq, view, gst); ok {
		if err != nil {
			return refuse(reason(l, err, ""))
		}
		return note(msg, tone)
	}
	if msg, tone, ok, err := a.gwWindowAction(areq, view, gst); ok {
		if err != nil {
			return refuse(reason(l, err, ""))
		}
		return note(msg, tone)
	}
	account := strings.TrimSpace(r.Values[fieldGWAccount])
	if account == "" {
		account = st.Account
	}
	tier := mcpgw.TierL2
	if t := strings.TrimSpace(r.Values[fieldGWTier]); t != "" {
		pt, err := mcpgw.ParseTier(t)
		if err != nil {
			return refuse(l.t("权限档位只能是 L0、L1 或 L2", "The tier must be L0, L1 or L2"))
		}
		tier = pt
	}
	switch r.Action {
	case actGWIssue:
		ga, ok := view.account(account)
		if !ok {
			return refuse(l.t("这个账号已不在", "This account is gone"))
		}
		if !ga.Eligible {
			return refuse(l.t("这个账号已暂停或助手指挥为「关」，不能配对：先在账号页打开助手指挥", "This account is paused or its assistant control is off: turn it on first"))
		}
		t, err := gst.IssuePair(ctx, account, tier, now)
		if err != nil {
			return refuse(reason(l, err, ""))
		}
		a.gwState.setCode(account, gwCode{Code: t.Code, Tier: t.Tier, Expires: t.ExpiresAt})
		st.Page, st.Account = pageMCPGateway, account
		msg := l.t("配对码已生成，10 分钟内有效、只能用一次", "Pairing code generated: one use, 10 minutes")
		if !view.Window.Open {
			msg += l.t("。配对窗口现在关着：在反向 MCP 网关页「开启配对」后，Agent 才能连上来", ". Pairing is closed now: open it on the reverse MCP gateway page before the agent connects")
		}
		if !view.Live {
			msg += l.t("（网关现在离线，要等它在线才能用）", " (the gateway is offline now; it works once it is back)")
		}
		return note(msg, wire.TonePositive)
	case actGWDisconnect:
		if account == "" {
			return refuse(l.t("没选账号", "No account chosen"))
		}
		res, err := gst.RevokeAccountTokens(ctx, account, now)
		if err != nil {
			return refuse(reason(l, err, ""))
		}
		a.gwState.dropCode(account)
		return note(fmt.Sprintf(l.t("已断开：作废了 %d 个连接", "Disconnected: %d connection(s) revoked"), res.Families), wire.TonePositive)
	case actGWRepoRevoke:
		repo := strings.TrimSpace(r.Values[fieldGWRepo])
		ok, err := gst.RevokeRepo(ctx, account, repo)
		if err != nil {
			return refuse(reason(l, err, ""))
		}
		if !ok {
			return refuse(l.t("这个仓库本来就没有放行给这个账号", "That repository was not granted to this account"))
		}
		return note(l.t("已移除 ", "Removed ")+strings.ToLower(repo), wire.TonePositive)
	case actGWGrant:
		repos, bad := parseGWRepos(r.Values[fieldGWRepos])
		if len(bad) > 0 {
			return refuse(l.t("这些不是 owner/name 形式的仓库，一个都没放行：", "Not owner/name repositories, nothing granted: ") + strings.Join(bad, ", "))
		}
		if len(repos) == 0 {
			return refuse(l.t("先填至少一个仓库（owner/name）", "Name at least one repository (owner/name)"))
		}
		if len(repos) > gwMaxGrant {
			return refuse(fmt.Sprintf(l.t("一次最多 %d 个仓库", "At most %d repositories at a time"), gwMaxGrant))
		}
		var targets []gwAccount
		if scope := strings.TrimSpace(r.Values[fieldGWScope]); scope == gwScopeAll {
			targets = gwGrantTargets(view)
		} else {
			if scope != "" {
				account = scope
			}
			ga, ok := view.account(account)
			if !ok {
				return refuse(l.t("这个账号已不在", "This account is gone"))
			}
			if !ga.Eligible && ga.Paired == nil {
				return refuse(l.t("这个账号已暂停或助手指挥为「关」", "This account is paused or its assistant control is off"))
			}
			targets = []gwAccount{ga}
		}
		if len(targets) == 0 {
			return refuse(l.t("没有能放行的账号（都已暂停或助手指挥为「关」）", "No account to grant to (all paused or switched off)"))
		}
		granted, failed := 0, []string{}
		for _, t := range targets {
			ok := true
			for _, repo := range repos {
				if err := gst.GrantRepo(ctx, t.Acct.AccountID, repo, now); err != nil {
					failed = append(failed, accountTitle(l, t.Acct)+": "+clipRunes(err.Error(), 80))
					ok = false
					break
				}
			}
			if ok {
				granted++
			}
		}
		msg := fmt.Sprintf(l.t("已放行 %d 个仓库给 %d 个账号", "Granted %d repositories to %d accounts"), len(repos), granted)
		if len(failed) > 0 {
			return note(msg+l.t("；没成功：", "; failed: ")+strings.Join(failed, "; "), wire.ToneCaution)
		}
		return note(msg, wire.TonePositive)
	case actGWAutoPair, actGWAutoPairAll:
		if !view.Live {
			return refuse(l.t("网关离线：等它在线后再自动配对", "The gateway is offline: pair once it is back"))
		}
		var targets []gwAccount
		if r.Action == actGWAutoPairAll {
			targets = gwAutoTargets(view)
		} else {
			ga, ok := view.account(account)
			switch {
			case !ok:
				return refuse(l.t("这个账号已不在", "This account is gone"))
			case !ga.Eligible:
				return refuse(l.t("这个账号已暂停或助手指挥为「关」，不能配对", "This account is paused or switched off and cannot pair"))
			case !ga.Auto:
				return refuse(l.t("这个账号的服务不能自动配对：请用配对码手动配对", "This service cannot be paired automatically: use a pairing code"))
			}
			targets = []gwAccount{ga}
		}
		if len(targets) == 0 {
			return refuse(l.t("没有可以自动配对的未配对账号", "No unpaired account can be paired automatically"))
		}
		if !a.startGWJob(view, targets, tier) {
			return refuse(l.t("已经有一个自动配对在进行，等它结束", "An automatic pairing is already running; wait for it"))
		}
		// The page stays where it was (an account's own page included): it is drawn again with the toast and the job's
		// first row, and redraws itself while the job runs.
		return note(fmt.Sprintf(l.t("已开始在后台自动配对 %d 个账号，进度会显示在这页", "Pairing %d account(s) in the background; progress shows here"), len(targets)), wire.ToneNeutral)
	}
	return refuse(l.t("不认识的操作", "Unknown action"))
}

// startGWJob starts the background pairing of targets, unless one runs. It never waits for the browser.
func (a *accounts) startGWJob(view gwView, targets []gwAccount, tier mcpgw.Tier) bool {
	g := a.gwState
	g.mu.Lock()
	if g.job.Running {
		g.mu.Unlock()
		return false
	}
	if len(targets) > gwJobRowsMost {
		targets = targets[:gwJobRowsMost]
	}
	g.job = gwJob{Running: true, Started: g.now(), Tier: string(tier), Total: len(targets)}
	for _, t := range targets {
		g.job.Rows = append(g.job.Rows, gwRow{AccountID: t.Acct.AccountID, Name: accountTitle("zh", t.Acct), State: "queued", At: g.now()})
	}
	g.mu.Unlock()
	issuer := view.issuer()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(len(targets))*gwPairPerAccount)
	go func() {
		defer cancel()
		// The job opens the pairing window for itself, one account at a time, and closes it when done (restoring a
		// window the owner had open, if it has time left).
		win := &gwJobWindow{a: a}
		defer func() {
			g.mu.Lock()
			g.job.Running, g.job.Finished = false, g.now()
			changed := g.changed
			g.mu.Unlock()
			if changed != nil {
				changed()
			}
		}()
		defer win.done() // before the job reads finished
		for _, t := range targets {
			if ctx.Err() != nil {
				g.setRow(gwRow{AccountID: t.Acct.AccountID, Name: accountTitle("zh", t.Acct), State: string(provider.MCPPairFailed), Detail: "timeout"})
				continue
			}
			win.open()
			a.runGWPair(ctx, issuer, t, tier)
		}
	}()
	return true
}

// runGWPair pairs one account and records the outcome.
func (a *accounts) runGWPair(ctx context.Context, issuer string, t gwAccount, tier mcpgw.Tier) {
	g := a.gwState
	id, name := t.Acct.AccountID, accountTitle("zh", t.Acct)
	g.setRow(gwRow{AccountID: id, Name: name, State: "running"})
	actx, cancel := context.WithTimeout(ctx, gwPairPerAccount)
	defer cancel()
	stop := func(state provider.MCPPairState, detail, settings string) {
		g.setRow(gwRow{AccountID: id, Name: name, State: string(state), Detail: detail, SettingsURL: settings})
	}
	gst, _, err := a.gw.store()
	if err != nil {
		stop(provider.MCPPairFailed, "gateway database", "")
		return
	}
	issuerOrigin := provider.OriginOf(issuer)
	if issuerOrigin == "" || issuerOrigin != strings.TrimRight(issuer, "/") {
		stop(provider.MCPPairFailed, "issuer", "")
		return
	}
	req := provider.MCPPairRequest{ServerURL: issuerOrigin + "/mcp", IssuerOrigin: issuerOrigin, Name: gwConnectorNameFor(t.Acct.Provider)}
	space, err := a.club.Space(actx, core.DefaultSpace)
	if err != nil {
		stop(provider.MCPPairFailed, "space", "")
		return
	}
	started := g.now()
	// The code exists only from here on: the browser is on the gateway's authorization page (checked by
	// provider.RunMCPAutoPair) and the gateway is still the one at this issuer, live.
	mint := func(mctx context.Context) (string, func(), error) {
		m, err := gst.GatewayMeta(mctx)
		if err != nil || !m.Live(g.now()) || provider.OriginOf(gwIssuerOf(mctx, gst, m)) != issuerOrigin {
			return "", nil, errors.New("the gateway is offline or its address changed")
		}
		ticket, err := gst.IssuePair(mctx, id, tier, g.now())
		if err != nil {
			return "", nil, err
		}
		return ticket.Code, func() { _, _ = gst.CancelPair(context.WithoutCancel(mctx), ticket.TicketID, g.now()) }, nil
	}
	pair := g.pair
	if pair == nil {
		pair = func(ctx context.Context, space *core.Space, accountID string, req provider.MCPPairRequest, mint provider.MCPPairMint) (provider.MCPPairStage, error) {
			return space.AutoPairRemoteMCP(ctx, accountID, req, mint)
		}
	}
	stage, err := pair(actx, space, id, req, mint)
	detail := stage.Detail
	if err != nil && detail == "" {
		detail = provider.CodeOf(err)
		if detail == "" {
			detail = "error"
		}
	}
	if stage.State != provider.MCPPairSubmitted {
		if stage.State == "" {
			stage.State = provider.MCPPairFailed
		}
		if stage.State == provider.MCPPairOriginMismatch && stage.Origin != "" {
			detail = "stopped at " + stage.Origin
		}
		stop(stage.State, detail, stage.SettingsURL)
		return
	}
	// The code was accepted: the agent's service now trades it for tokens. The pairing counts once the gateway's
	// database has a new live family for the account.
	deadline := g.now().Add(gwConfirmWait)
	for {
		if list, err := gst.PairedAccounts(actx, g.now()); err == nil {
			for _, p := range list {
				if p.AccountID == id && p.LastUsedAt >= started.UnixMilli() {
					stop("paired", string(p.Tier), stage.SettingsURL)
					return
				}
			}
		}
		if !g.now().Before(deadline) || actx.Err() != nil {
			stop(provider.MCPPairSubmitted, "code accepted; the agent has not connected yet", stage.SettingsURL)
			return
		}
		select {
		case <-actx.Done():
		case <-time.After(g.confirmEvery):
		}
	}
}

// gwIssuerOf is the default address for new pairings as the database says now (gwView.issuer).
func gwIssuerOf(ctx context.Context, gst *mcpgw.Store, m mcpgw.GatewayMeta) string {
	v := gwView{Meta: &m}
	if f, err := gst.Funnel(ctx); err == nil {
		v.Funnel = f
	}
	return v.issuer()
}

// gwJobWindow is the pairing window an automated pairing job opens for itself.
type gwJobWindow struct {
	a    *accounts
	prev mcpgw.PairingWindow // the window before the job, read once
	read bool
	gen  int64 // the job's own window
}

// gwJobWindowFor is how long one account's window stays open: its pairing and the check after, with room to spare.
const gwJobWindowFor = gwPairPerAccount + gwConfirmWait + 30*time.Second

// open opens (or extends) the job's window for the next account.
func (w *gwJobWindow) open() {
	gst, _, err := w.a.gw.store()
	if err != nil {
		return
	}
	ctx := context.Background()
	now := w.a.gwState.now()
	if !w.read {
		if p, err := gst.PairingWindow(ctx, now); err == nil {
			w.prev = p
		}
		w.read = true
	}
	until := now.Add(gwJobWindowFor)
	if w.prev.Open && time.UnixMilli(w.prev.OpenUntil).After(until) {
		until = time.UnixMilli(w.prev.OpenUntil)
	}
	if nw, err := gst.OpenPairingWindowUntil(ctx, until, mcpgw.WindowByAutoPair, false, now); err == nil {
		w.gen = nw.Gen
	}
}

// done closes the job's window as soon as the job ends, or gives back the owner's window it replaced while that one
// still has time left. A window someone opened since is left alone.
func (w *gwJobWindow) done() {
	if w.gen == 0 {
		return
	}
	gst, _, err := w.a.gw.store()
	if err != nil {
		return
	}
	ctx := context.Background()
	now := w.a.gwState.now()
	cur, err := gst.PairingWindow(ctx, now)
	if err != nil || cur.Gen != w.gen {
		return
	}
	if w.prev.Open && w.prev.OpenedBy != mcpgw.WindowByAutoPair && time.UnixMilli(w.prev.OpenUntil).After(now) {
		_, _ = gst.OpenPairingWindowUntil(ctx, time.UnixMilli(w.prev.OpenUntil), w.prev.OpenedBy, w.prev.CloseOnPair, now)
		return
	}
	_, _ = gst.ClosePairingWindowGen(ctx, w.gen, mcpgw.WindowClosedAutoPair, now)
}
