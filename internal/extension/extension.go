// Package extension is the Persona shell: club as a Persona extension program. It contributes the agent source "pac"
// (the hub's agentsrc.* calls go to the club's default space through the same core.Club.Call the serve shell uses,
// and the space's changes go back as agentsrc.updated), its pages (the home, its card and the accounts page, all
// drawn by accounts.go) and the
// connector "club" carrying the assistant's club_agent_* tools (tools.go). Its data lives in the extension's data
// directory (storage.go).
package extension

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/names"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/provider/geminiapp"
	"github.com/nwverse/ensemble/internal/provider/muse2api"
	"github.com/nwverse/ensemble/internal/provider/web"
	"github.com/nwverse/ensemble/internal/runtime"
	"github.com/nwverse/ensemble/internal/store"
)

// ID is the extension's id; Contribution is its agent_sources contribution, the prefix of its session ids in
// Persona (<contribution>:<sessionKey>), which must never change.
const (
	ID           = "personal-agent-club"
	Contribution = "pac"
)

// Config is the extension's configuration (persona-extension.json "configuration").
type Config struct {
	CursorCloudPlatform    string  `json:"cursor_cloud_platform"`
	CursorCloudEnvironment *string `json:"cursor_cloud_environment"`
	DemoEcho               bool    `json:"demo_echo"`
	// BrowserProviders adds Muse, Claude Duet, Gemini Tasks and Dots through a paired computer's browser. On unless
	// switched off (as the manifest's default says): nothing is reached until an account is paired on a computer.
	BrowserProviders *bool `json:"browser_providers"`
	AssistantRuntime *bool `json:"assistant_runtime"`
	TaskPanel        *bool `json:"task_panel"`
	// Muse2APIURL is the address of the owner's muse2api server; set, the muse2api provider is added. The manifest's
	// "config:muse2api_url:http" lets the egress proxy through to that address only.
	Muse2APIURL   string `json:"muse2api_url"`
	Muse2APIModel string `json:"muse2api_model"`
	// InboxConversations puts each chat of the paired accounts into Persona's Inbox as one row (off unless switched
	// on); InboxReply lets the owner answer there (on); InboxViaSubscription has a subscription read the rows
	// instead of the Inbox itself; TriageRules are the owner's own words for sorting them.
	InboxConversations   bool   `json:"inbox_conversations"`
	InboxReply           *bool  `json:"inbox_reply"`
	InboxViaSubscription bool   `json:"inbox_via_subscription"`
	InboxPush            *bool  `json:"inbox_push"`
	TriageRules          string `json:"triage_rules"`
	// UnreadSync is how a session's Ensemble unread and its service's own unread follow each other (core.UnreadSync:
	// two_way, platform_to_ensemble, ensemble_to_platform, independent); "" or an unknown value is the default.
	UnreadSync string `json:"unread_sync"`
	// ActionDevBuildWhitelist (off unless switched on) widens club_agent_action_approve_safe's deterministic
	// whitelist to local offline build / test commands (core.EvaluateDevBuildCommand).
	ActionDevBuildWhitelist bool `json:"action_dev_build_whitelist"`
	// ActionAutoConfirm (off unless switched on) lets club_agent_action_resolve offer the hub a guarded-auto-confirm-v1
	// credential for a run_command card clear of the Go red lines (core.EvaluateActionAutoConfirmRedline).
	ActionAutoConfirm bool `json:"action_auto_confirm"`
	// ActionAlwaysAllow (off unless switched on) is the master switch of session always-allow leases
	// (club_agent_always_allow_grant, club_agent_action_resolve's always_allow): with an active lease, a development
	// card clear of core.EvaluateAlwaysAllowCard may be offered a guarded-auto-confirm-v1 credential bound to it.
	ActionAlwaysAllow bool `json:"action_always_allow"`
	// BrowserPollInterval is how often browser-backed accounts are synced in the background (core.BrowserPollChoices;
	// "" or "off", the default: read on demand only). Pure-API accounts keep core.DefaultPollInterval.
	BrowserPollInterval string `json:"browser_poll_interval"`
	// BrowserRefreshMode "adaptive" ("fixed" unless chosen) replaces that interval by one between BrowserRefreshMin and
	// BrowserRefreshMax, with at most BrowserRefreshConcurrency accounts at once per computer (core/browser_budget.go).
	// Here every browser is on another computer whose memory pressure cannot be read, so it runs as for an unknown one.
	BrowserRefreshMode        string `json:"browser_refresh_mode"`
	BrowserRefreshMin         string `json:"browser_refresh_min"`
	BrowserRefreshMax         string `json:"browser_refresh_max"`
	BrowserRefreshConcurrency int    `json:"browser_refresh_concurrency"`
	// LazySessionSync (on unless switched off) refreshes a session in the background when the owner opens it.
	LazySessionSync *bool `json:"lazy_session_sync"`
	// GeminiAppHelper is the absolute path of the Gemini.app accessibility helper (gemini_app, macOS only); the
	// environment's PERSONAL_AGENT_CLUB_GEMINI_APP, when set, wins (geminiAppFromSettings).
	GeminiAppHelper string `json:"gemini_app_helper"`
	// BrowserTabIdle is "auto" by default (global extreme memory saver).
	// An explicit 0s / 30s / 90s keeps the existing policy override; PERSONAL_AGENT_CLUB_TAB_IDLE wins.
	BrowserTabIdle string `json:"browser_tab_idle"`
}

// syncPolicy applies the background sync settings to club (live: the poll loops read them at their next tick) and
// the tab idle setting to every browser provider registered.
func (c Config) syncPolicy(club *core.Club) {
	d, err := core.ParseBrowserPollInterval(c.BrowserPollInterval)
	if err != nil {
		slog.Warn("browser_poll_interval ignored", "err", err)
	}
	club.SetBrowserPollInterval(d)
	refresh, err := core.ParseRefreshPolicy(protocol.BrowserRefresh{Mode: c.BrowserRefreshMode, MinInterval: c.BrowserRefreshMin,
		MaxInterval: c.BrowserRefreshMax, MaxConcurrency: c.BrowserRefreshConcurrency})
	if err != nil {
		slog.Warn("browser_refresh ignored", "err", err)
		refresh, _ = core.ParseRefreshPolicy(protocol.BrowserRefresh{})
	}
	club.SetRefreshPolicy(refresh)
	club.SetLazySessionSync(c.LazySessionSync == nil || *c.LazySessionSync)
	if err := club.ApplyBrowserLifecycle(c.BrowserTabIdle); err != nil {
		slog.Warn("browser_tab_idle ignored", "err", err)
	}
}

// actionPolicy is the owner's opt-ins for in-page confirmation cards.
func (c Config) actionPolicy() core.ActionPolicy {
	return core.ActionPolicy{DevBuild: c.ActionDevBuildWhitelist, AutoConfirm: c.ActionAutoConfirm, AlwaysAllow: c.ActionAlwaysAllow}
}

// unreadSync is the unread sync mode the settings ask for.
func (c Config) unreadSync() core.UnreadSync {
	m, _ := core.ParseUnreadSync(c.UnreadSync)
	return m
}

func (c Config) browserProvidersEnabled() bool {
	return c.BrowserProviders == nil || *c.BrowserProviders
}

func (c Config) taskPanelEnabled() bool {
	return c.TaskPanel == nil || *c.TaskPanel
}

func (c Config) assistantRuntimeEnabled() bool {
	return c.AssistantRuntime == nil || *c.AssistantRuntime
}

func resolveRuntimeSocket() string {
	if sock := strings.TrimSpace(os.Getenv("PERSONA_RUNTIME_SOCKET")); sock != "" {
		return sock
	}
	// Never dial the machine's live ~/.persona/runtime.sock from go test by default.
	if testing.Testing() {
		return ""
	}
	return runtime.DefaultPersonaSocketPath()
}

// Program is the extension program serving club. The club is closed when the program ends.
func Program(club *core.Club, version string) ext.Program { return program(club, version, nil, nil) }

// program is Program with the phone-alert sender given (tests); nil sends through the hub's notify route with the
// token the hub gave this run. onRound, if any, is called after each round of alerts.
func program(club *core.Club, version string, push pushFunc, onRound func()) ext.Program {
	var hubAPIPtr atomic.Pointer[hubAPI]
	hubAPIPtr.Store(&hubAPI{})
	if push == nil {
		push = hubPush(HTTPClient(), func() hubAPI { return *hubAPIPtr.Load() })
	}
	var hubPtr atomic.Pointer[ext.Hub]
	driver := browser.NewPersonaHubDriver(&hubPtr)
	var runtimeOn atomic.Bool
	runtimeOn.Store(true)
	var cfgPtr atomic.Pointer[Config]
	cfgPtr.Store(&Config{})
	inboxCfg := func() inboxConfig { return cfgPtr.Load().inbox() }
	in := newInbox(club, driver, inboxCfg)
	note := newNotifier(in, hubPtr.Load, push)
	note.onRound = onRound
	var hubCreds atomic.Pointer[hubAPI]
	hubCreds.Store(&hubAPI{})
	var hubScopes atomic.Pointer[[]string]
	hubScopes.Store(&[]string{})
	panel := newTaskPanel(club, driver, hubTodoAPI(func() hubAPI { return *hubCreds.Load() }, func() []string { return *hubScopes.Load() }), "")
	var eventsOK atomic.Bool
	waits := newWaitWatch(club, hubEvent(hubPtr.Load, eventsOK.Load), push)
	handoffs := newHandoffWatch(club, hubEvent(hubPtr.Load, eventsOK.Load), push)
	var caps atomic.Pointer[hubCaps]
	caps.Store(&hubCaps{})
	page := accountsPage(club, &hubPtr, driver, &runtimeOn, inboxCfg, handoffs, &caps)
	shells := newWebShells(club, hubPtr.Load)
	tool := toolsHandler(club, driver, panel, waits, handoffs)
	return ext.Program{
		ID:       ID,
		Version:  version,
		Manifest: json.RawMessage(pac.Manifest),
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			hubPtr.Store(hub)
			c := hubCapsOf(init)
			caps.Store(&c)
			go func() { <-ctx.Done(); shells.closeAll(5 * time.Second) }() // the program is stopping: hang up its terminals
			var cfg Config
			if err := init.Config(&cfg); err != nil {
				return nil, err
			}
			runtimeOn.Store(cfg.assistantRuntimeEnabled())
			cfgPtr.Store(&cfg)
			club.SetUnreadSync(cfg.unreadSync())
			club.SetActionPolicy(cfg.actionPolicy())
			if slices.Contains(init.Hub.Scopes, "notify") { // only when the owner granted it
				hubAPIPtr.Store(&hubAPI{URL: init.Hub.URL, Token: init.Hub.Token})
			}
			hubCreds.Store(&hubAPI{URL: init.Hub.URL, Token: init.Hub.Token})
			scopes := slices.Clone(init.Hub.Scopes)
			hubScopes.Store(&scopes)
			eventsOK.Store(eventsGranted(init.Granted, scopes))
			var panelDone chan struct{}
			if cfg.taskPanelEnabled() {
				panel.setPath(panelStatePath(cmp.Or(init.Info().DataDir, ext.Env().Data)))
				panelDone = make(chan struct{})
				go panel.run(ctx, panelDone)
			}
			waits.setPath(waitStatePath(cmp.Or(init.Info().DataDir, ext.Env().Data)))
			waitsDone := make(chan struct{})
			go waits.run(ctx, waitsDone)
			handoffs.setDir(cmp.Or(init.Info().DataDir, ext.Env().Data))
			handoffsDone := make(chan struct{})
			go handoffs.run(ctx, handoffsDone)
			club.SetSendFailed(func(space string, row store.Outbox) { waits.sendFailed(ctx, space, row) })
			if cfg.browserProvidersEnabled() {
				for _, site := range []browser.Site{browser.SiteMuse, browser.SiteClaudeDuet, browser.SiteGeminiTasks, browser.SiteGeminiAgent, browser.SiteAIStudio} {
					if _, ok := club.Registry().Get(site.Provider); !ok {
						club.Registry().Register(browser.New(site, driver))
					}
				}
				// One ChatGPT login's entries (Dots, Work, chat) share one tab (browser.NewChatGPTGroup).
				if _, ok := club.Registry().Get(browser.SiteDots.Provider); !ok {
					for _, a := range browser.NewChatGPTGroup(driver) {
						club.Registry().Register(a)
					}
				}
				// claude.ai's chat, Cowork and Claude Code entries share one tab (browser.NewClaudeGroup).
				if _, ok := club.Registry().Get(browser.SiteClaudeChat.Provider); !ok {
					for _, a := range browser.NewClaudeGroup(driver) {
						club.Registry().Register(a)
					}
				}
			}
			if a, ok := club.Registry().Get(cursorcloud.Name); ok && cfg.CursorCloudEnvironment != nil {
				if api, ok := a.(*cursorcloud.Adapter); ok {
					api.SetTarget(*cfg.CursorCloudEnvironment, cfg.CursorCloudPlatform)
				}
			}
			if strings.TrimSpace(cfg.Muse2APIURL) != "" {
				// Through the hub's egress proxy, like every provider (storage.go), but waiting as long for an answer's
				// headers as for the answer: muse2api answers in one piece once muse.ai has finished. A bad address
				// leaves muse2api out (listed as unavailable) rather than stopping the whole extension.
				client := HTTPClient()
				client.Transport.(*http.Transport).ResponseHeaderTimeout = muse2api.AnswerTimeout
				m, err := muse2api.New(muse2api.Options{Client: web.UseClient(client), URL: cfg.Muse2APIURL,
					Model: cfg.Muse2APIModel})
				if err != nil {
					slog.Warn("muse2api left out", "err", err)
				} else {
					club.Registry().Register(m)
				}
			}
			if p, why := geminiAppFromSettings(club.Registry(), cfg.GeminiAppHelper, cmp.Or(init.Info().DataDir, ext.Env().Data), geminiapp.Supported()); p != nil {
				club.Registry().Register(p)
			} else if why != "" {
				slog.Warn("gemini_app_helper ignored", "why", why)
			}
			if cfg.DemoEcho {
				if _, ok := club.Registry().Get(echo.Name); !ok {
					club.Registry().Register(echo.New())
				}
			}
			cfg.syncPolicy(club)
			club.SetMCPPaired(newPairedAccounts(handoffs).paired)
			if _, err := club.Space(ctx, core.DefaultSpace); err != nil {
				return nil, err
			}
			var bridgeDone chan struct{}
			if cfg.assistantRuntimeEnabled() {
				if sock := resolveRuntimeSocket(); sock != "" {
					dataDir := cmp.Or(init.Info().DataDir, ext.Env().Data)
					statePath := ""
					if dataDir != "" {
						statePath = filepath.Join(dataDir, "runtime-state.json")
					}
					bridge := runtime.NewFleet(runtime.Options{
						Client:     runtime.NewDirectClient(club, core.DefaultSpace),
						SocketPath: sock,
						StatePath:  statePath,
						Version:    version,
						ToolRelay:  true,
					})
					bridgeDone = make(chan struct{})
					go func() {
						defer close(bridgeDone)
						_ = bridge.Run(ctx)
					}()
				}
			}
			sub := club.Subscribe(core.DefaultSpace)
			note.seed(ctx) // the log of alerts starts now: what waits already is remembered, not alerted
			go note.run(ctx)
			go forward(ctx, sub, hub, club, bridgeDone, note, panel, panelDone, waits, bothDone(waitsDone, handoffsDone))
			// The connector as the manifest has it: the hub wants the program to say it has it.
			var m struct {
				Contributes struct {
					Connectors json.RawMessage `json:"connectors"`
				} `json:"contributes"`
			}
			if err := json.Unmarshal(pac.Manifest, &m); err != nil {
				return nil, err
			}
			return map[string]any{"connectors": m.Contributes.Connectors}, nil
		},
		UI: map[string]ext.Page{
			inboxID: inboxPage(club, &hubPtr),
			HomeUI:  page, HomeCardUI: page, AccountsUI: page, InboxItemUI: in.itemPage()},
		Namespaces: map[string]ext.Handler{
			// The interactive WebShell (terminal_sessions, webshell_pty.go): the hub calls it only for a session the
			// owner confirmed on a full device.
			ext.TerminalNamespace: shells.handler(),
			ext.ConnectorNamespace: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if ext.Contribution(params) == InboxConnector {
					return in.handler()(ctx, method, params)
				}
				return tool(ctx, method, params)
			},
			protocol.AgentSourceNamespace: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				if c := ext.Contribution(params); c != "" && c != Contribution {
					return nil, ext.NoContribution(c)
				}
				// The hub tells "no such method" (unknown_method) from "this source cannot" (unsupported).
				if !slices.Contains(protocol.AgentSourceMethods, method) {
					return nil, ext.UnknownMethod(protocol.AgentSourceNamespace + "." + method)
				}
				if method == protocol.MethodMessages {
					// The hub asks for a session's messages for the screen the owner opened: its newest page refreshes
					// the session in the background (core.RefreshSession, #102). The club's own reads never pass here.
					ctx = core.WithUserFacing(ctx)
				}
				res, err := club.Call(ctx, core.DefaultSpace, protocol.AgentSourceNamespace+"."+method, params)
				if err == nil && method == protocol.MethodStatus {
					if st, ok := res.(protocol.StatusResult); ok {
						for i := range st.Accounts {
							if st.Accounts[i].AvatarURL == "" {
								st.Accounts[i].AvatarURL = names.ProductAvatar(st.Accounts[i].Provider)
							}
						}
						return st, nil
					}
				}
				return res, err
			},
		},
	}
}

// geminiAppFromSettings is gemini_app as the gemini_app_helper setting asks for it, or nil and why not (why is ""
// when nothing was asked). The environment's PERSONAL_AGENT_CLUB_GEMINI_APP wins: with it, the provider is already
// in reg. Off macOS, or with a path that is not absolute, nothing is registered; the helper's own safety checks (its
// file and directory nobody else can write, a link judged by its target) run before every use.
func geminiAppFromSettings(reg *provider.Registry, helper, dataDir string, supported bool) (*geminiapp.Provider, string) {
	helper = strings.TrimSpace(helper)
	if helper == "" {
		return nil, ""
	}
	if _, ok := reg.Get(geminiapp.Name); ok {
		return nil, "PERSONAL_AGENT_CLUB_GEMINI_APP is set and wins"
	}
	if !supported {
		return nil, "not macOS"
	}
	if !filepath.IsAbs(helper) {
		return nil, "not an absolute path"
	}
	state := geminiapp.DefaultStateDir()
	if dataDir != "" {
		state = filepath.Join(dataDir, "gemini-app")
	}
	return geminiapp.New(geminiapp.Options{Helper: geminiapp.ExecHelper{Path: filepath.Clean(helper)}, StateDir: state}), ""
}

// bothDone closes once a and b have both closed.
func bothDone(a, b <-chan struct{}) <-chan struct{} {
	c := make(chan struct{})
	go func() { <-a; <-b; close(c) }()
	return c
}

// forward sends the space's changes to the hub until the program ends, then closes the club. A change also redraws
// the extension's pages where they are on screen (the hub coalesces these).
func forward(ctx context.Context, sub *core.Subscription, hub *ext.Hub, club *core.Club, bridgeDone <-chan struct{}, note *notifier, panel *taskPanel, panelDone <-chan struct{}, waits *waitWatch, waitsDone <-chan struct{}) {
	defer club.Close()
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			if bridgeDone != nil {
				<-bridgeDone
			}
			<-note.done // the alerts stop before the club closes under them
			if panelDone != nil {
				<-panelDone // and the task panel's runs are no longer looked at
			}
			<-waitsDone // nor the sessions waiting for confirmation (nor the gateway's hand-offs)
			return
		case <-sub.Ready():
			for _, e := range sub.Take() {
				_ = hub.Notify(protocol.EventUpdated, protocol.UpdatedEvent{Contribution: Contribution, SessionKeys: e.SessionKeys})
			}
			for _, ui := range []string{HomeUI, HomeCardUI, AccountsUI} {
				_ = hub.Invalidate(ui)
			}
			note.poke(ctx)
			panel.poke()
			waits.poke()
		}
	}
}
