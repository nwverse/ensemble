// Package browser provides a pluggable browser-backed provider.Adapter for web personal agents (Muse, Claude Duet,
// Gemini Tasks, etc.) without bundling a headless browser or exporting cookies (#16).
//
// Any browser automation transport implements Driver:
//   - PersonaHubDriver: calls Persona's cross-machine browser.machines / browser.run host RPCs (ego lite, future CDP)
//   - LocalEgoDriver: drives a local ego-browser CLI directly (standalone mode & E2E tests)
//   - Future CDPDriver / PlaywrightDriver: implement Driver and register the same sites unchanged.
package browser

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Machine describes a computer exposing a browser backend to this Driver.
type Machine struct {
	MachineID string `json:"machine_id"`
	Name      string `json:"name"`
	Backend   string `json:"backend"`
	Online    bool   `json:"online"`
	Ready     bool   `json:"ready"`
}

// RunRequest is one isolated script execution on a Driver.
type RunRequest struct {
	MachineID string `json:"machine_id"`
	Backend   string `json:"backend,omitempty"`
	Slot      string `json:"slot"`
	Script    string `json:"script"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
	// ProfileID names an isolated browser profile on backends that have them (Orca's browser profiles); "" is the
	// browser's default profile. Omitted on the wire when empty, so older hubs see the request they know.
	ProfileID string `json:"profile_id,omitempty"`
}

// RunResult is the Driver's answer to a RunRequest.
type RunResult struct {
	Backend string `json:"backend"`
	Output  string `json:"output"`
	Error   string `json:"error,omitempty"`
}

// Driver is the Go extension point for browser automation transports (ego lite over Persona Hub, local ego-browser,
// future CDP, etc.).
type Driver interface {
	Name() string
	Machines(ctx context.Context) ([]Machine, error)
	Run(ctx context.Context, req RunRequest) (RunResult, error)
}

// Credential is the non-secret target binding stored for a browser-backed account. Raw cookies never leave the
// browser. AccountEmail and AuthUser bind a specific Google account (/u/<n>) when multiple accounts are signed in to
// the same browser (Gemini); older credentials leave them empty and stay on the default account.
type Credential struct {
	MachineID    string `json:"machine_id"`
	Backend      string `json:"backend,omitempty"`
	AccountEmail string `json:"account_email,omitempty"`
	AuthUser     *int   `json:"auth_user,omitempty"`
	// ProfileID binds the account to an isolated browser profile (an Orca browser profile id or label) so two
	// accounts of one service keep separate cookies on one computer; "" is the browser's default profile.
	ProfileID string `json:"profile_id,omitempty"`
	// PinnedEmail is the Google account a legacy (unscoped) credential was paired as. It changes neither the slot
	// nor the storage keys; the scripts look that account up by e-mail among the browser's signed-in accounts
	// (/u/<n>) and refuse a page signed in as anyone else.
	PinnedEmail string `json:"pinned_email,omitempty"`
}

// EncodeCredential formats a Credential for the vault.
func EncodeCredential(c Credential) string {
	c.MachineID = strings.TrimSpace(c.MachineID)
	c.Backend = strings.TrimSpace(c.Backend)
	c.AccountEmail = normalizeEmail(c.AccountEmail)
	c.ProfileID = strings.TrimSpace(c.ProfileID)
	c.PinnedEmail = normalizeEmail(c.PinnedEmail)
	b, _ := json.Marshal(c)
	return string(b)
}

func normalizeEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// ParseCredential parses either JSON {"machine_id":"...","backend":"...","account_email":"...","auth_user":1}
// or a plain "machine_id" string.
func ParseCredential(raw string) (Credential, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Credential{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	if strings.HasPrefix(s, "{") {
		var c Credential
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return Credential{}, &provider.Error{Code: provider.CodeAuthFailed}
		}
		c.MachineID = strings.TrimSpace(c.MachineID)
		c.Backend = strings.TrimSpace(c.Backend)
		c.AccountEmail = normalizeEmail(c.AccountEmail)
		c.ProfileID = strings.TrimSpace(c.ProfileID)
		c.PinnedEmail = normalizeEmail(c.PinnedEmail)
		if c.MachineID == "" {
			return Credential{}, &provider.Error{Code: provider.CodeAuthFailed}
		}
		if c.AuthUser != nil && *c.AuthUser < 0 {
			return Credential{}, &provider.Error{Code: provider.CodeAuthFailed}
		}
		return c, nil
	}
	return Credential{MachineID: s}, nil
}

// Site describes one web personal-agent service driven through a browser.Driver.
type Site struct {
	Provider       string // "muse", "claude_duet", "gemini_tasks"
	Label          string // human-readable name
	AppURL         string // landing URL
	Slot           string // isolated task space slot name (e.g. "pac-muse")
	SingleSession  bool   // true when the app has one main chat at AppURL
	ComposerSel    string // CSS selector for the message composer
	SendButtonSel  string // CSS selector for send button (Enter fallback when empty)
	MessageLogSel  string // CSS selector for message container / rows
	SignedOutHosts []string
	// SendTimeout bounds a send's run when it needs longer than a read's (Gemini's waits for the answer, which the
	// page loses when it is left before the answer is written); 0 for the Adapter's own timeout.
	SendTimeout time.Duration
	// impl replaces the generic DOM scripts for a site that needs its own (dots.go, sites.go); nil for the generic
	// ones.
	impl siteImpl
}

// siteImpl is a site's own Verify, ListSessions, ListMessages and Send, run through the Adapter's driver.
type siteImpl interface {
	verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error)
	listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error)
	listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error)
	send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error)
}

// siteSessionCreator is an optional capability of a siteImpl that opens a new session with its first message
// (club.sessions.start): Gemini's, in its task mode.
type siteSessionCreator interface {
	createSession(ctx context.Context, a *Adapter, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error)
}

// siteQuotaReader is an optional capability of a siteImpl that reads real usage/quota windows inside the signed-in tab.
type siteQuotaReader interface {
	readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error)
}

// sitePendingActionHandler is an optional capability of a siteImpl that inspects and resolves in-page confirmation
// cards (e.g. Gemini Tasks "Run Command" Allow / Don't allow cards) with TOCTOU fingerprint verification.
type sitePendingActionHandler interface {
	readPendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) (*provider.PendingAction, error)
	resolvePendingAction(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, decision, expectedFingerprint string) (provider.ResolveActionResult, error)
}

// siteUnreadClearer is an optional capability of a siteImpl whose lists report the service's own unread state
// (RemoteSession.UnreadKnown) and that clears it the way the service's app does when the owner opens the session
// (provider.UnreadClearer): one request from the signed-in page, never a message sent or a session changed.
type siteUnreadClearer interface {
	clearUnread(ctx context.Context, a *Adapter, credential string, session provider.SessionRef) error
}

// siteReadClearsUnread is a siteImpl whose message reads open the session in the service's app, which clears the
// service's own unread mark (provider.ReadClearsUnread): Muse's.
type siteReadClearsUnread interface {
	readingClearsUnread() bool
}

// Built-in site presets.
var (
	SiteMuse = Site{
		Provider:       "muse",
		Label:          "Muse",
		AppURL:         "https://muse.ai/",
		Slot:           "pac-muse",
		SingleSession:  false,
		ComposerSel:    museComposerSel,
		SendButtonSel:  museSendSel,
		MessageLogSel:  `[data-message-item][data-message-id]`,
		SignedOutHosts: []string{"login", "auth"},
		impl:           museSite{},
	}
	SiteClaudeDuet = Site{
		Provider:       "claude_duet",
		Label:          "Claude Duet",
		AppURL:         "https://claude.ai/duet",
		Slot:           "pac-duet",
		SingleSession:  false,
		ComposerSel:    duetComposerSel,
		SendButtonSel:  duetSendSel,
		MessageLogSel:  `[role="feed"] [role="article"]`,
		SignedOutHosts: []string{"login"},
		impl:           duetSite{},
	}
	// SiteGeminiTasks is Gemini (gemini.google.com): its main chat (one conversation Ensemble started), the account's
	// other conversations as side chats and its tasks (the composer's 任务 / Tasks mode), read through the page's own
	// RPCs and sent through the conversation's composer (gemini.go).
	SiteGeminiTasks = Site{
		Provider:       "gemini_tasks",
		Label:          "Gemini Tasks",
		AppURL:         "https://gemini.google.com/app",
		Slot:           "pac-gemini",
		SingleSession:  false,
		ComposerSel:    geminiComposerSel,
		SendButtonSel:  geminiSendSel,
		MessageLogSel:  `user-query, model-response, message-content`,
		SignedOutHosts: []string{"accounts.google.com"},
		SendTimeout:    geminiSendTimeout,
		impl:           geminiSite{},
	}
	// SiteDots is ChatGPT's Dot (chatgpt.com/dots/<id>): one session per Dot, read through the page's own
	// backend-api and sent through its composer (dots.go).
	SiteDots = Site{
		Provider:       "dots",
		Label:          "Dots",
		AppURL:         "https://chatgpt.com/",
		Slot:           "pac-dots",
		SingleSession:  false,
		ComposerSel:    dotsComposerSel,
		SendButtonSel:  dotsSendSel,
		MessageLogSel:  `article[data-message-id]`,
		SignedOutHosts: []string{"auth/login"},
		impl:           dotsSite{},
	}
	// SiteChatGPTWork is ChatGPT Work: the conversations of the composer's 工作 / Work mode on chatgpt.com
	// (conversation_origin "tpp"), each a task, started in that mode on the model asked for (chatgpt.go). It is the
	// same login and tab as SiteDots (NewChatGPTGroup).
	SiteChatGPTWork = Site{
		Provider:       "chatgpt_work",
		Label:          "ChatGPT Work",
		AppURL:         "https://chatgpt.com/",
		Slot:           "pac-dots",
		ComposerSel:    `div.ProseMirror[contenteditable="true"]`,
		MessageLogSel:  `[data-message-author-role]`,
		SignedOutHosts: []string{"auth/login"},
		SendTimeout:    chatgptSendTimeout,
		impl:           chatgptSite{work: true},
	}
	// SiteChatGPTChat is ChatGPT's plain chats (the composer's 聊天 / Chat mode, no conversation_origin), started on
	// the chat model asked for, such as 6 Pro (chatgpt.go). The same login and tab as SiteDots (NewChatGPTGroup).
	SiteChatGPTChat = Site{
		Provider:       "chatgpt_chat",
		Label:          "ChatGPT Chat",
		AppURL:         "https://chatgpt.com/",
		Slot:           "pac-dots",
		ComposerSel:    `div.ProseMirror[contenteditable="true"]`,
		MessageLogSel:  `[data-message-author-role]`,
		SignedOutHosts: []string{"auth/login"},
		SendTimeout:    chatgptSendTimeout,
		impl:           chatgptSite{},
	}
)

// SiteChatGPTCodex is ChatGPT's Codex mode (the header's ChatGPT / Codex switch on chatgpt.com): its cloud Codex
// tasks, read through the Codex app-server protocol the page itself speaks over wss://codex-cloud-backend.chatgpt.com/
// and started or continued through the Codex composer on the model asked for (chatgpt_codex.go). The same login and
// tab as SiteDots (NewChatGPTGroup).
var SiteChatGPTCodex = Site{
	Provider:       "chatgpt_codex",
	Label:          "ChatGPT Codex",
	AppURL:         "https://chatgpt.com/",
	Slot:           "pac-dots",
	ComposerSel:    `div.ProseMirror[contenteditable="true"]`,
	MessageLogSel:  `[data-message-author-role]`,
	SignedOutHosts: []string{"auth/login"},
	SendTimeout:    codexSendTimeout,
	impl:           codexSite{},
}

// The entries of one claude.ai login besides Claude Duet: its plain chats, its work-mode (Cowork) tasks and its Claude
// Code on the web sessions. They share one tab (NewClaudeGroup), apart from Duet's, which reloads claude.ai/duet for
// its own reads; Claude Duet adds them as its siblings.
var (
	// SiteClaudeChat is claude.ai's plain conversations, read through the page's own /api/organizations/<org>/
	// chat_conversations and sent through the composer, new ones started on the model asked for (claude_chat.go).
	SiteClaudeChat = Site{
		Provider:       "claude_chat",
		Label:          "Claude Chat",
		AppURL:         "https://claude.ai/new",
		Slot:           "pac-claude",
		ComposerSel:    claudeComposerSel,
		SendButtonSel:  claudeSendSel,
		MessageLogSel:  `[data-testid="user-message"], .font-claude-response`,
		SignedOutHosts: []string{"login"},
		SendTimeout:    claudeSendTimeout,
		impl:           claudeChatSite{},
	}
	// SiteClaudeWork is claude.ai's work mode (Cowork): its tasks, which claude.ai runs as cloud sessions tagged
	// cowork-remote, read through /v1/code/sessions and their events and started from claude.ai's New task composer
	// (claude_sessions.go).
	SiteClaudeWork = Site{
		Provider:       "claude_work",
		Label:          "Claude Cowork",
		AppURL:         "https://claude.ai/task/new",
		Slot:           "pac-claude",
		ComposerSel:    claudeComposerSel,
		SendButtonSel:  claudeSendSel,
		MessageLogSel:  `[data-testid="user-message"], .font-claude-response`,
		SignedOutHosts: []string{"login"},
		SendTimeout:    claudeSendTimeout,
		impl:           claudeSessionsSite{work: true},
	}
	// SiteClaudeCode is Claude Code on the web (claude.ai/code): its cloud sessions (environment anthropic_cloud),
	// read through /v1/code/sessions and their events, started in the repository and branch asked for and continued
	// through the session's composer (claude_sessions.go).
	SiteClaudeCode = Site{
		Provider:       "claude_code",
		Label:          "Claude Code",
		AppURL:         "https://claude.ai/code",
		Slot:           "pac-claude",
		ComposerSel:    claudeCodeComposerSel,
		SendButtonSel:  claudeSendSel,
		MessageLogSel:  `[data-testid="user-message"]`,
		SignedOutHosts: []string{"login"},
		SendTimeout:    claudeSendTimeout,
		impl:           claudeSessionsSite{},
	}
)

// ClaudeSites are the claude.ai entries NewClaudeGroup builds sharing one tab: chat, Cowork and Claude Code.
var ClaudeSites = []Site{SiteClaudeChat, SiteClaudeWork, SiteClaudeCode}

// NewClaudeGroup builds the Adapters of sites (ClaudeSites) sharing one tab per computer, as NewChatGPTGroup does for
// ChatGPT's entries.
func NewClaudeGroup(driver Driver, sites ...Site) []*Adapter {
	if len(sites) == 0 {
		sites = ClaudeSites
	}
	return newSiteGroup(driver, sites)
}

// SiteAIStudio is Google AI Studio (aistudio.google.com): the account's chat prompts, which AI Studio keeps in its
// Google Drive, read through the page's own MakerSuiteService RPCs and sent through the prompt's composer; new chats
// start on the model asked for (aistudio.go). Each Google account (/u/<n>) keeps a tab of its own, apart from Gemini's.
var SiteAIStudio = Site{
	Provider:       "aistudio",
	Label:          "Google AI Studio",
	AppURL:         aistudioOrigin + "/prompts/new_chat",
	Slot:           "pac-aistudio",
	ComposerSel:    aistudioComposerSel,
	SendButtonSel:  aistudioRunSel,
	MessageLogSel:  `ms-chat-turn`,
	SignedOutHosts: []string{"accounts.google.com"},
	SendTimeout:    aistudioSendTimeout,
	impl:           aistudioSite{},
}

// ChatGPTSites are the entries of one ChatGPT login: Dots, Work and chat. NewChatGPTGroup builds them sharing one tab.
var ChatGPTSites = []Site{SiteDots, SiteChatGPTWork, SiteChatGPTChat, SiteChatGPTCodex}

// NewChatGPTGroup builds the Adapters of sites (ChatGPTSites) so they share one tab per computer: one slot, one tab
// lease (a send of one waits for a send of another, a read never recycles the tab under another's send) and one
// recovery generation. Only the first reports the tab as resident (IdleTabs), so the tab is counted once against a
// computer's tab budget. Every read stays on whatever chatgpt.com page the tab shows, so the entries never reload
// each other's page (#46).
func NewChatGPTGroup(driver Driver, sites ...Site) []*Adapter {
	if len(sites) == 0 {
		sites = ChatGPTSites
	}
	return newSiteGroup(driver, sites)
}

// newSiteGroup builds the Adapters of sites, entries of one login, sharing one tab per computer (NewChatGPTGroup).
func newSiteGroup(driver Driver, sites []Site) []*Adapter {
	var out []*Adapter
	for i, s := range sites {
		a := New(s, driver)
		a.grouped = len(sites) > 1
		if i > 0 {
			a.tabs = out[0].tabs
			a.slots = out[0].slots
			a.health = out[0].health
			a.pictures = out[0].pictures
			a.lists = out[0].lists
			a.tabsShared = true
		}
		out = append(out, a)
	}
	return out
}

// Adapter implements provider.Adapter for a Site using any browser.Driver.
type Adapter struct {
	site    Site
	driver  Driver
	timeout time.Duration
	tabs    *tabs
	// pictures keeps the pictures a site made in the page (a Dot's own avatar, scaled down to a data URL) by the
	// picture's key, so a sync that finds the same picture again does not fetch and scale it again (dots.go).
	pictures *pictureCache
	// authUserMu guards authUsers: the latest resolved Google /u/<n> index per (machine, backend, email) so index
	// drift discovered once does not need probing again on the next call.
	authUserMu sync.Mutex
	authUsers  map[string]int
	// slots are the per-(machine, backend, baseSlot) recovery generations (slotTable), shared by the Adapters of one
	// tab (NewChatGPTGroup).
	slots *slotTable
	// health tracks per-slot latency sliding windows, timeout streaks, and safe idle self-heal cooldowns (health.go).
	health *slotHealthTracker
	// lists keeps ChatGPT's entries' last conversation lists and their backoff (chatgpt.go).
	lists *chatgptListGate
	// tabsShared says another Adapter of the group owns the tab and reports it (IdleTabs); grouped says the tab is a
	// group's (NewChatGPTGroup), so unpairing one entry does not forget the tab the others still use.
	tabsShared, grouped bool
}

// slotTable is a per-(machine, backend, baseSlot) recovery generation counter. When ego-browser exits without
// producing a result on a wedged/stale persisted task space ("ego-browser 没有给出结果"), rotating to
// "<baseSlot>-r<gen>" abandons the broken task space while keeping origin-wide localStorage and profile cookies.
type slotTable struct {
	mu   sync.Mutex
	gens map[string]int
}

// New creates a browser-backed provider.Adapter for site using driver.
func New(site Site, driver Driver) *Adapter {
	return &Adapter{site: site, driver: driver, timeout: 45 * time.Second, tabs: newTabs(initialTabRecycle()),
		pictures: newPictureCache(pictureCacheMax), authUsers: map[string]int{}, slots: &slotTable{gens: map[string]int{}},
		health: newSlotHealthTracker(DefaultHealthPolicy, time.Now), lists: newChatGPTListGate()}
}

func resumesAfterSend(site Site) bool {
	switch site.Provider {
	case SiteGeminiTasks.Provider, SiteGeminiAgent.Provider, SiteDots.Provider, SiteChatGPTWork.Provider, SiteChatGPTCodex.Provider, SiteClaudeCode.Provider:
		return true
	}
	return false
}

func initialTabRecycle() TabRecycle {
	p := tabRecycleFromEnv()
	if _, set := TabIdleFromEnv(); !set {
		p = p.WithIdle(0)
	}
	return p
}

// MaxMemorySavings applies the same-account background budget to every automated slot.
func (a *Adapter) MaxMemorySavings() bool {
	return a.TabRecycle().CloseAfterRead
}

func (a *Adapter) ResetTabIdle() { a.tabs.setPolicy(initialTabRecycle()) }

// slotFor is the ego-lite task space slot for cred. Legacy single-account credentials stay on a.site.Slot; a
// multi-account Gemini or AI Studio binding gets its own stable slot (pac-gemini-<8hex>, pac-aistudio-<8hex>, <= 32
// chars matching Persona's slot rules) so each Google account keeps its own tab and never navigates another account's
// tab away.
//
// A credential bound to an isolated browser profile (ProfileID) gets its own slot as well, "<slot>-p<8hex>", so the
// same service signed in under two profiles keeps two tabs ("<slot>-p<8hex>" hashing the account part and the
// profile together, so it stays <= 32 chars with a -r<n> recovery suffix).
func (a *Adapter) slotFor(cred Credential) string {
	slot := a.site.Slot
	if a.site.Provider == SiteGeminiTasks.Provider {
		if email := normalizeEmail(cred.AccountEmail); email != "" {
			sum := sha256.Sum256([]byte(email))
			slot = a.site.Slot + "-" + hex.EncodeToString(sum[:4])
		} else if cred.AuthUser != nil && *cred.AuthUser > 0 {
			slot = fmt.Sprintf("%s-u%d", a.site.Slot, *cred.AuthUser)
		}
	}
	if a.site.Provider == SiteAIStudio.Provider {
		slot = aistudioSlot(a.site.Slot, cred)
	}
	if p := strings.TrimSpace(cred.ProfileID); p != "" {
		// One hash over the account part and the profile keeps every combination distinct and short.
		sum := sha256.Sum256([]byte(slot + "\x00" + p))
		slot = a.site.Slot + "-p" + hex.EncodeToString(sum[:4])
	}
	return slot
}

func (a *Adapter) authUserKey(cred Credential) string {
	email := normalizeEmail(cmp.Or(cred.AccountEmail, cred.PinnedEmail))
	if email == "" {
		return ""
	}
	return cred.MachineID + "\x00" + cred.Backend + "\x00" + cred.ProfileID + "\x00" + email
}

func (a *Adapter) cachedAuthUser(cred Credential) (int, bool) {
	key := a.authUserKey(cred)
	if key == "" {
		return 0, false
	}
	a.authUserMu.Lock()
	defer a.authUserMu.Unlock()
	idx, ok := a.authUsers[key]
	return idx, ok
}

func (a *Adapter) noteAuthUser(cred Credential, idx *int) {
	if idx == nil || *idx < 0 {
		return
	}
	key := a.authUserKey(cred)
	if key == "" {
		return
	}
	a.authUserMu.Lock()
	if a.authUsers == nil {
		a.authUsers = map[string]int{}
	}
	a.authUsers[key] = *idx
	a.authUserMu.Unlock()
}

// SetTabRecycle changes when the space's tab is closed and reopened (DefaultTabRecycle unless set).
func (a *Adapter) SetTabRecycle(p TabRecycle) { a.tabs.setPolicy(p) }

// TabRecycle is the tab policy in force (SetTabRecycle).
func (a *Adapter) TabRecycle() TabRecycle { return a.tabs.currentPolicy() }

// SetTabIdle changes only the idle limit of the policy in force (TabRecycle.WithIdle): live, for the next read and
// the next idle-tab pass; tabs already open keep their state.
func (a *Adapter) SetTabIdle(d time.Duration) {
	a.tabs.mu.Lock()
	a.tabs.policy = a.tabs.policy.WithIdle(d)
	a.tabs.mu.Unlock()
}

// clock is the Adapter's clock (time.Now unless SetClock).
func (a *Adapter) clock() time.Time {
	a.tabs.mu.Lock()
	now := a.tabs.now
	a.tabs.mu.Unlock()
	return now()
}

// SetHealthPolicy overrides the slot degradation / self-heal policy (DefaultHealthPolicy unless set).
func (a *Adapter) SetHealthPolicy(p HealthPolicy) {
	if a.health != nil {
		a.health.setPolicy(p)
	}
}

// HealthPolicy returns the active slot degradation / self-heal policy.
func (a *Adapter) HealthPolicy() HealthPolicy {
	if a.health == nil {
		return DefaultHealthPolicy
	}
	return a.health.currentPolicy()
}

// HealthSnapshot returns the current sliding-window health evaluation for credential's browser slot.
func (a *Adapter) HealthSnapshot(credential string) HealthStatus {
	if a.health == nil {
		return HealthStatus{}
	}
	cred, err := ParseCredential(credential)
	if err != nil {
		return HealthStatus{}
	}
	_, leaseKey := a.slotLeaseKey(cred)
	return a.health.evaluate(leaseKey, a.clock())
}

// SetClock overrides the Adapter's tab lifecycle clock (used in deterministic tests).
func (a *Adapter) SetClock(now func() time.Time) {
	if now != nil {
		a.tabs.mu.Lock()
		a.tabs.now = now
		a.tabs.mu.Unlock()
		if a.health != nil {
			a.health.setClock(now)
		}
	}
}

var (
	_ provider.Adapter              = (*Adapter)(nil)
	_ provider.SessionCreator       = (*Adapter)(nil)
	_ provider.StartSupporter       = (*Adapter)(nil)
	_ provider.PendingActionHandler = (*Adapter)(nil)
	_ provider.StoredTextsWanter    = (*Adapter)(nil)
	_ provider.Provider             = (*Adapter)(nil)
	_ provider.CapabilityDeclarer   = (*Adapter)(nil)
	_ provider.Describer            = (*Adapter)(nil)
)

// Capabilities declares what a browser-backed provider offers: exactly the capability interfaces Adapter has (its
// tests check the two agree), written out so that a capability is offered because it was decided. It is one list for
// every site, since they share the type; what a site cannot do it turns off with its Supports* answers (SupportsStart,
// SupportsModels, SupportsBoxState, SupportsComputer, MountsRepos, …), which the core keeps asking.
func (a *Adapter) Capabilities() []provider.Capability {
	return []provider.Capability{
		provider.CapQuota,
		provider.CapBoxState,
		provider.CapComputer,
		provider.CapStart,
		provider.CapStartOptions,
		provider.CapModels,
		provider.CapPendingActions,
		provider.CapStoredTexts,
		provider.CapCredentialPin,
		provider.CapCredentialForget,
		provider.CapMachine,
		provider.CapBrowserOpen,
		provider.CapBrowserMachines,
		provider.CapIdleTabs,
		provider.CapRepos,
		provider.CapDelivery,
		provider.CapMCPRead,
		provider.CapMCPSettings,
		provider.CapMCPPair,
		provider.CapUnread,
		provider.CapSiblings,
	}
}

// Describe is how a browser-backed provider introduces itself, by its site's label; provider.Describe fills in its
// name, connection and capabilities.
func (a *Adapter) Describe() provider.Descriptor {
	return provider.Descriptor{Label: a.site.Label, Origin: provider.OriginBuiltin}
}

// WantsStoredTexts reports whether the site reads long messages in parts and so wants to know what is stored of them
// (provider.ListOptions.Known and Partial): Gemini Tasks only.
func (a *Adapter) WantsStoredTexts() bool { return a.site.Provider == SiteGeminiTasks.Provider }

// SupportsPendingActions reports whether this site supports reading and resolving in-page confirmation cards.
func (a *Adapter) SupportsPendingActions() bool {
	_, ok := a.site.impl.(sitePendingActionHandler)
	return ok
}

// ReadPendingAction reads the currently active in-page confirmation card for session, or nil when none is present.
func (a *Adapter) ReadPendingAction(ctx context.Context, credential string, session provider.SessionRef) (*provider.PendingAction, error) {
	h, ok := a.site.impl.(sitePendingActionHandler)
	if !ok {
		return nil, &provider.Error{Code: provider.CodeUnavailable}
	}
	return h.readPendingAction(ctx, a, credential, session)
}

// ResolvePendingAction clicks Allow or Don't allow on session's active confirmation card after verifying its live
// fingerprint matches expectedFingerprint.
func (a *Adapter) ResolvePendingAction(ctx context.Context, credential string, session provider.SessionRef, decision, expectedFingerprint string) (provider.ResolveActionResult, error) {
	h, ok := a.site.impl.(sitePendingActionHandler)
	if !ok {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	return h.resolvePendingAction(ctx, a, credential, session, decision, expectedFingerprint)
}

// SupportsStart reports whether this site can open a new session with its first message (Gemini Tasks can, in its
// task mode).
func (a *Adapter) SupportsStart() bool {
	_, ok := a.site.impl.(siteSessionCreator)
	return ok
}

// CreateSession opens a new session on the site with its first message; a site that cannot answers UNAVAILABLE.
func (a *Adapter) CreateSession(ctx context.Context, credential, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	return a.CreateSessionWithOptions(ctx, credential, text, provider.StartOptions{Title: title})
}

// CreateSessionWithOptions opens a new session on the site with its first message and optional parameters (such as
// target Model); a site that cannot answers UNAVAILABLE.
func (a *Adapter) CreateSessionWithOptions(ctx context.Context, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	sc, ok := a.site.impl.(siteSessionCreator)
	if !ok {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	return sc.createSession(ctx, a, credential, text, opts)
}

// siteRepoStarter is a siteImpl whose new sessions start in the repository and branch asked for
// (provider.StartOptions.Repo / Branch): Claude Code on the web's.
type siteRepoStarter interface {
	startsWithRepo() bool
}

var _ provider.StartRepoSupporter = (*Adapter)(nil)

// StartsWithRepo says whether this site starts sessions in a chosen repository and branch (provider.StartRepoSupporter).
func (a *Adapter) StartsWithRepo() bool {
	r, ok := a.site.impl.(siteRepoStarter)
	return ok && r.startsWithRepo()
}

func (a *Adapter) Name() string       { return a.site.Provider }
func (a *Adapter) Connection() string { return protocol.ConnectionBrowser }
func (a *Adapter) Site() Site         { return a.site }
func (a *Adapter) Driver() Driver     { return a.driver }

// run runs a read script: one that may stay on the page it finds (openJS) and may close the tab once it has its
// answer (TabRecycle).
func (a *Adapter) run(ctx context.Context, rawCred, script string, out any) error {
	return a.exec(ctx, rawCred, script, out, true)
}

// runUntil is run for a caller with no use for an answer after until: the script, and the one more try after no result,
// have until then at most, each told so. A run that ends for that alone says nothing about the tab's health.
func (a *Adapter) runUntil(ctx context.Context, rawCred, script string, out any, until time.Time) error {
	return a.execMode(ctx, rawCred, script, out, true, false, until)
}

// runSend runs a send script: it never closes the tab, and no read closes the tab while it runs.
func (a *Adapter) runSend(ctx context.Context, rawCred, script string, out any) error {
	return a.exec(ctx, rawCred, script, out, false)
}

// notRun is an exec failure before the script reached the browser (no driver, the tab never free): nothing in the
// script ran. It wraps the provider's error, so provider.CodeOf still answers its code.
type notRun struct{ err error }

func (e notRun) Error() string { return e.err.Error() }
func (e notRun) Unwrap() error { return e.err }

// didNotRun says whether err is an exec failure before the script reached the browser.
func didNotRun(err error) bool {
	var nr notRun
	return errors.As(err, &nr)
}

// errMainTabInUse is runMainProbe's answer when the space's tab is in use (a send, an answer being written, open for
// the owner): nothing ran and the tab was not touched.
var errMainTabInUse = notRun{&provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}}

// runMainProbe runs a read script that navigates the space's own tab and closes it afterwards, for a browser without
// temporary pages. It runs only when the tab is idle (tabs.beginMainProbe) and answers errMainTabInUse otherwise.
func (a *Adapter) runMainProbe(ctx context.Context, rawCred, script string, out any) error {
	return a.execMode(ctx, rawCred, script, out, true, true, time.Time{})
}

func (a *Adapter) exec(ctx context.Context, rawCred, script string, out any, read bool) error {
	return a.execMode(ctx, rawCred, script, out, read, false, time.Time{})
}

// execMode runs a script; until, when not zero, is when it has to have ended (runUntil).
func (a *Adapter) execMode(ctx context.Context, rawCred, script string, out any, read, mainProbe bool, until time.Time) error {
	if a.driver == nil {
		return notRun{&provider.Error{Code: provider.CodeUpstreamError}}
	}
	cred, err := ParseCredential(rawCred)
	if err != nil {
		return err
	}
	baseSlot, leaseKey := a.slotLeaseKey(cred)
	if a.MaxMemorySavings() && a.tabs.closePending(leaseKey) && !a.CloseIdleTab(ctx, leaseKey) {
		return notRun{&provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}}
	}
	a.tabs.bind(leaseKey, cred, baseSlot)
	slot := a.activeSlot(cred, baseSlot)
	var lease tabLease
	if mainProbe {
		var ok bool
		if lease, ok = a.tabs.beginMainProbe(leaseKey); !ok {
			return errMainTabInUse
		}
	} else {
		wantHeal := false
		if read && a.health != nil && !a.MaxMemorySavings() {
			wantHeal, _ = a.health.needsSelfHeal(leaseKey, a.clock())
		}
		if lease, err = a.tabs.beginWithHeal(ctx, leaseKey, read, wantHeal); err != nil {
			return notRun{&provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}}
		}
	}
	if !read {
		if token := provider.BrowserCheckpointFrom(ctx); token != nil {
			a.tabs.holdCheckpoint(leaseKey, token)
		}
	}
	if lease.safeToHeal && a.health != nil {
		now := a.clock()
		if degraded, reason := a.health.needsSelfHeal(leaseKey, now); degraded {
			prevSlot := slot
			nextSlot := a.rotateSlot(cred, baseSlot, prevSlot)
			if nextSlot != prevSlot {
				if lease.wasOpen && ctx.Err() == nil {
					closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					_, _ = a.driver.Run(closeCtx, RunRequest{
						MachineID: cred.MachineID,
						Backend:   cred.Backend,
						ProfileID: cred.ProfileID,
						Slot:      prevSlot,
						Script:    closeIdleTabScript,
						TimeoutMS: 5_000,
					})
					cancel()
				}
				slot = nextSlot
				a.health.markHealed(leaseKey, a.clock(), reason)
			}
		}
	}
	if lease.reload {
		script = reloadScript(script)
	}
	if lease.recycle {
		script = recycleScript(script)
	}
	var answer struct {
		Error        string `json:"error"`
		TabRecycled  bool   `json:"tabRecycled"`
		Busy         bool   `json:"busy"`
		TabUntouched bool   `json:"tabUntouched"`
		CloseFailed  bool   `json:"tabCloseFailed"`
	}
	failed := true
	defer func() {
		if !failed && answer.TabUntouched && !answer.TabRecycled {
			// The script never used the space's tab (a temporary page): its busy / userOpen state still holds.
			a.tabs.endUntouched(lease)
			return
		}
		if answer.CloseFailed && a.MaxMemorySavings() {
			a.tabs.markClosePending(leaseKey)
		}
		a.tabs.endWithState(lease, failed || answer.Error != "", answer.TabRecycled, answer.Busy, false)
	}()
	timeout := a.timeout
	if !read && a.site.SendTimeout > timeout {
		timeout = a.site.SendTimeout
	}
	limit := func() time.Duration { // looked at anew for each run
		if until.IsZero() {
			return timeout
		}
		return min(timeout, time.Until(until))
	}
	cut := false // the last run had less than the usual time
	runWithSlot := func(s string) (RunResult, error) {
		left := limit()
		if left < time.Millisecond { // a timeout of 0 is none at all
			return RunResult{}, context.DeadlineExceeded
		}
		cut = left < timeout
		return a.driver.Run(ctx, RunRequest{
			MachineID: cred.MachineID,
			Backend:   cred.Backend,
			ProfileID: cred.ProfileID,
			Slot:      s,
			Script:    script,
			TimeoutMS: int(left / time.Millisecond),
		})
	}
	runStart := a.clock()
	res, err := runWithSlot(slot)
	runEnd := a.clock()
	if err != nil && isBrowserNoResultError(err.Error()) && !a.MaxMemorySavings() {
		nextSlot := a.rotateSlot(cred, baseSlot, slot)
		if nextSlot != slot && a.health != nil {
			a.health.markHealed(leaseKey, runEnd, HealthReasonNoResult)
		}
		// For read operations, immediately retry once on the fresh task space so a wedged ego-browser space
		// self-heals transparently without losing cookies or origin-wide localStorage. For sends/writes we rotate
		// the slot for subsequent calls without risking an automatic double-send.
		if read && ctx.Err() == nil && nextSlot != slot && limit() >= time.Millisecond {
			runStart = a.clock()
			res, err = runWithSlot(nextSlot)
			runEnd = a.clock()
		}
	}
	if a.health != nil {
		timedOut := isRunTimedOut(ctx, err, res.Error)
		if !cut || !timedOut {
			a.health.record(leaseKey, read, runEnd.Sub(runStart), timedOut, runEnd)
		}
	}
	if err != nil {
		return classifyDriverError(ctx, err)
	}
	if strings.TrimSpace(res.Error) != "" {
		if isBrowserTimeoutOrBusy(res.Error) {
			return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
		}
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	payload := scriptValue(res.Output)
	if payload == "" {
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	if err := json.Unmarshal([]byte(payload), out); err != nil {
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	_ = json.Unmarshal([]byte(payload), &answer)
	answer.Busy = answer.Busy || pageProtected(payload)
	failed = false
	return nil
}

// pageProtected says whether a script's answer shows a page that must stay open: an approval card, a sign-in or a
// turn still running. recycleScript checks the same fields in the page, but only a read that would close the tab
// carries it; without this a send, or the next read of the kept page, would clear busy and hand the page to the reaper.
func pageProtected(payload string) bool {
	var v map[string]any
	if json.Unmarshal([]byte(payload), &v) != nil {
		return false
	}
	for _, k := range []string{"card", "pendingAction", "needsApproval", "signedOut", "live"} {
		switch x := v[k].(type) {
		case nil:
		case bool:
			if x {
				return true
			}
		case string:
			if x != "" {
				return true
			}
		case float64:
			if x != 0 {
				return true
			}
		default: // an object or a list, as in JavaScript
			return true
		}
	}
	return v["signedIn"] == false || v["status"] == "waiting"
}

// scriptValue is what a site script returned. Persona's browser.run (and LocalEgoDriver, which wraps scripts the
// same way) answers {"value": <the script's return value>, "error", "url", "title", "console"}; a driver that only
// relays what the script printed answers it as the last JSON line.
func scriptValue(output string) string {
	var hub struct {
		Value   json.RawMessage `json:"value"`
		Console string          `json:"console"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(output)), &hub) == nil {
		if v := strings.TrimSpace(string(hub.Value)); strings.HasPrefix(v, "{") {
			return v
		}
		if line := extractJSONLine(hub.Console); line != "" {
			return line
		}
	}
	return extractJSONLine(output)
}

// exactURL is the openJS stay of a page read from its DOM: that very address, nothing else.
func exactURL(u string) string {
	return "^" + regexp.QuoteMeta(u) + "$"
}

func jsonArray(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// extractJSONLine finds the last JSON object line in driver stdout (ignoring notice/log lines).
func extractJSONLine(raw string) string {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			return line
		}
	}
	return ""
}

func (a *Adapter) Verify(ctx context.Context, credential string) (provider.RemoteAccount, error) {
	if a.site.impl != nil {
		return a.site.impl.verify(ctx, a, credential)
	}
	script := openJS(a.site.AppURL, exactURL(a.site.AppURL)) + fmt.Sprintf(`
await new Promise(r => setTimeout(r, 1500));
const composer = await page.waitForSelector("loc=css:" + %q, { state: "visible", timeout: 10000 }).then(() => true).catch(() => false);
const url = await page.url();
const title = await page.title();
const signedOut = /\/login\b|accounts\.google\.com/i.test(url) || %s.some(h => url.includes(h));
return { url, title, signedOut, composer };
`, a.site.ComposerSel, jsonArray(a.site.SignedOutHosts))
	var r struct {
		URL       string `json:"url"`
		Title     string `json:"title"`
		SignedOut bool   `json:"signedOut"`
		Composer  *bool  `json:"composer"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemoteAccount{}, err
	}
	// A site that does not redirect a signed-out visitor (muse.ai, gemini.google.com show a landing page) is told
	// apart by its composer: only a signed-in page has one. An answer without the field is a signed-out one too.
	if r.SignedOut || r.Composer == nil || !*r.Composer {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	cred, _ := ParseCredential(credential)
	return provider.RemoteAccount{
		ExternalAccountID: a.site.Provider + ":" + cred.MachineID,
		Alias:             strings.TrimSpace(r.Title),
	}, nil
}

func (a *Adapter) ListSessions(ctx context.Context, credential string) ([]provider.RemoteSession, error) {
	if a.site.impl != nil {
		return a.site.impl.listSessions(ctx, a, credential)
	}
	if a.site.SingleSession {
		// No list, so no time: LastActivityMs stays 0 and only the chat's messages move its rank.
		return []provider.RemoteSession{{
			ExternalID: "main",
			Title:      a.site.Label,
			Kind:       protocol.KindMain,
			CanSend:    true,
			Ref:        map[string]string{"url": a.site.AppURL},
		}}, nil
	}
	script := openJS(a.site.AppURL, exactURL(a.site.AppURL)) + `
await new Promise(r => setTimeout(r, 1500));
const items = await page.evaluate(() => {
  const seen = new Set();
  const out = [];
  for (const el of document.querySelectorAll('a[href]')) {
    const href = el.getAttribute('href') || '';
    const m = href.match(/\/(?:duet|messages|app|chat|thread|c)\/([A-Za-z0-9_-]{4,})/);
    if (!m || seen.has(m[1])) continue;
    seen.add(m[1]);
    out.push({ id: m[1], title: (el.innerText || '').trim().split('\n')[0] || m[1], url: el.href });
    if (out.length >= 20) break;
  }
  return out;
});
return { sessions: items };
`
	var r struct {
		Sessions []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"sessions"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	// The links carry no time: every row's LastActivityMs stays 0 (never the time of the read, which ranked every
	// chat on top at every sync), and only the chats' messages move their rank.
	out := make([]provider.RemoteSession, 0, len(r.Sessions)+1)
	if len(r.Sessions) == 0 {
		out = append(out, provider.RemoteSession{
			ExternalID: "main",
			Title:      a.site.Label,
			Kind:       protocol.KindMain,
			CanSend:    true,
			Ref:        map[string]string{"url": a.site.AppURL},
		})
		return out, nil
	}
	for i, s := range r.Sessions {
		kind := protocol.KindSide
		if i == 0 {
			kind = protocol.KindMain
		}
		out = append(out, provider.RemoteSession{
			ExternalID: s.ID,
			Title:      s.Title,
			Kind:       kind,
			CanSend:    true,
			Ref:        map[string]string{"url": s.URL},
		})
	}
	return out, nil
}

func (a *Adapter) ListMessages(ctx context.Context, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	if a.site.impl != nil {
		return a.site.impl.listMessages(ctx, a, credential, session, opts)
	}
	targetURL := a.site.AppURL
	if u := strings.TrimSpace(session.Ref["url"]); u != "" {
		targetURL = u
	}
	limit := opts.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	script := openJS(targetURL, exactURL(targetURL)) + fmt.Sprintf(`
await new Promise(r => setTimeout(r, 1500));
const msgs = await page.evaluate(({ sel, limit }) => {
  const nodes = Array.from(document.querySelectorAll(sel));
  const out = [];
  for (const n of nodes.slice(-limit)) {
    const text = (n.innerText || '').trim();
    if (!text) continue;
    const aria = (n.getAttribute('aria-label') || '').toLowerCase();
    const roleAttr = (n.getAttribute('data-message-author-role') || n.getAttribute('data-message-role') || '').toLowerCase();
    const isUser = aria === 'you' || roleAttr === 'user' || n.matches('[data-testid="user-message"], user-query');
    out.push({ id: n.getAttribute('data-message-id') || '', role: isUser ? 'user' : 'assistant', text: text.slice(0, 8000) });
  }
  return out;
}, { sel: %q, limit: %d });
return { messages: msgs };
`, a.site.MessageLogSel, limit)
	var r struct {
		Messages []struct {
			ID   string `json:"id"`
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemotePage{}, err
	}
	out := make([]provider.RemoteMessage, 0, len(r.Messages))
	for i, m := range r.Messages {
		id := m.ID
		if id == "" {
			id = fmt.Sprintf("b%d", i+1)
		}
		role := protocol.RoleAssistant
		if m.Role == "user" {
			role = protocol.RoleUser
		}
		out = append(out, provider.RemoteMessage{
			ExternalID: id,
			Role:       role,
			Blocks:     []protocol.Block{{Type: "text", Text: m.Text}},
			Position:   int64(i + 1),
		})
	}
	return provider.RemotePage{Messages: out}, nil
}

func (a *Adapter) Send(ctx context.Context, credential string, session provider.SessionRef, msg provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	if a.site.impl != nil {
		return a.site.impl.send(ctx, a, credential, session, msg)
	}
	if strings.TrimSpace(msg.Text) == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	targetURL := a.site.AppURL
	if u := strings.TrimSpace(session.Ref["url"]); u != "" {
		targetURL = u
	}
	script := fmt.Sprintf(`
await page.goto(%q);
await page.waitForLoadState("domcontentloaded").catch(() => {});
await new Promise(r => setTimeout(r, 1500));
const sel = %q;
await page.waitForSelector("loc=css:" + sel, { state: "visible", timeout: 15000 });
await page.fill("loc=css:" + sel, %q);
const sendSel = %q;
const clicked = await page.click("loc=css:" + sendSel, { timeout: 2000 }).then(() => true).catch(() => false);
if (!clicked) {
  await page.press("loc=css:" + sel, "Enter");
}
return { sent: true };
`, targetURL, a.site.ComposerSel, msg.Text, a.site.SendButtonSel)
	var r struct {
		Sent bool `json:"sent"`
	}
	if err := a.runSend(ctx, credential, script, &r); err != nil {
		return provider.SendResult{Status: provider.Unconfirmed}, err
	}
	if !r.Sent {
		return provider.SendResult{Status: provider.Unconfirmed}, nil
	}
	return provider.SendResult{Status: provider.Sent}, nil
}

var (
	_ provider.MachineBound        = (*Adapter)(nil)
	_ provider.BrowserOpener       = (*Adapter)(nil)
	_ provider.QuotaReader         = (*Adapter)(nil)
	_ provider.IdleTabCloser       = (*Adapter)(nil)
	_ provider.CredentialForgetter = (*Adapter)(nil)
)

func (a *Adapter) slotLeaseKey(cred Credential) (slot, leaseKey string) {
	slot = a.slotFor(cred)
	leaseKey = cred.MachineID + "\x00" + cred.Backend
	if slot != a.site.Slot {
		leaseKey += "\x00" + slot
	}
	return slot, leaseKey
}

func slotWithGen(baseSlot string, gen int) string {
	if gen <= 0 {
		return baseSlot
	}
	return fmt.Sprintf("%s-r%d", baseSlot, gen)
}

func (a *Adapter) activeSlot(cred Credential, baseSlot string) string {
	key := cred.MachineID + "\x00" + cred.Backend + "\x00" + baseSlot
	a.slots.mu.Lock()
	gen := a.slots.gens[key]
	a.slots.mu.Unlock()
	return slotWithGen(baseSlot, gen)
}

// rotateSlot advances the recovery generation for (cred, baseSlot) if failedSlot is still the current active slot,
// returning the new clean slot name (capped to -r1..-r99 so length stays well within Persona's 32-char slot limit).
func (a *Adapter) rotateSlot(cred Credential, baseSlot, failedSlot string) string {
	key := cred.MachineID + "\x00" + cred.Backend + "\x00" + baseSlot
	a.slots.mu.Lock()
	defer a.slots.mu.Unlock()
	if a.slots.gens == nil {
		a.slots.gens = map[string]int{}
	}
	cur := a.slots.gens[key]
	if slotWithGen(baseSlot, cur) != failedSlot {
		return slotWithGen(baseSlot, cur)
	}
	next := (cur % 99) + 1
	a.slots.gens[key] = next
	return slotWithGen(baseSlot, next)
}

// ReadQuota reads real usage/quota readings from the signed-in web app when the site exposes one (Claude Duet,
// ChatGPT Dots, Muse, Gemini); returns nil without error when unavailable.
func (a *Adapter) ReadQuota(ctx context.Context, credential string) ([]provider.QuotaReading, error) {
	if qr, ok := a.site.impl.(siteQuotaReader); ok {
		return qr.readQuota(ctx, a, credential)
	}
	return nil, nil
}

// ClearUnread clears the service's own unread mark of a session the way its app does (provider.UnreadClearer); a
// site that keeps none does nothing.
func (a *Adapter) ClearUnread(ctx context.Context, credential string, session provider.SessionRef) error {
	if c, ok := a.site.impl.(siteUnreadClearer); ok {
		return c.clearUnread(ctx, a, credential, session)
	}
	return nil
}

// ReportsUnread says the site's lists report the service's own unread state (provider.UnreadSupporter).
func (a *Adapter) ReportsUnread() bool {
	_, ok := a.site.impl.(siteUnreadClearer)
	return ok
}

// SupportsUnreadClear says ClearUnread does something on this site (provider.UnreadSupporter).
func (a *Adapter) SupportsUnreadClear() bool {
	_, ok := a.site.impl.(siteUnreadClearer)
	return ok
}

// ReadingClearsUnread says reading a session's messages opens it in the service's app (provider.ReadClearsUnread).
func (a *Adapter) ReadingClearsUnread() bool {
	r, ok := a.site.impl.(siteReadClearsUnread)
	return ok && r.readingClearsUnread()
}

// IdleTabs lists currently open, healthy, idle tab slots managed by this Adapter (provider.IdleTabCloser).
func (a *Adapter) IdleTabs(now time.Time) []provider.ResidentTab {
	if a.driver == nil || a.tabsShared {
		return nil
	}
	snaps := a.tabs.idleSnapshots(now)
	out := make([]provider.ResidentTab, 0, len(snaps))
	for _, s := range snaps {
		expiry := s.idleExpiry
		if a.health != nil {
			if degraded, _ := a.health.needsSelfHeal(s.key, now); degraded && (expiry.IsZero() || now.Before(expiry)) {
				expiry = now
			}
		}
		out = append(out, provider.ResidentTab{
			Closer:     queuedTabCloser{a, s.token},
			MachineID:  s.cred.MachineID,
			Backend:    s.cred.Backend,
			Key:        s.key,
			LastUsed:   s.lastUsed,
			IdleExpiry: expiry,
			MaxKeep:    s.maxKeep,
		})
	}
	return out
}

// The machine gate may delay work after IdleTabs returns. Validate its
// snapshot under the same lock that grants exclusive access for the close.
type queuedTabCloser struct {
	*Adapter
	token *byte
}

func (q queuedTabCloser) CloseIdleTab(ctx context.Context, key string) bool {
	return q.closeIdleTab(ctx, key, q.token)
}

// CloseIdleTab closes key's browser task space if it is still idle and healthy, freeing its renderer process while
// keeping cookies and localStorage intact in the browser profile (provider.IdleTabCloser).
func (a *Adapter) CloseIdleTab(ctx context.Context, key string) bool {
	return a.closeIdleTab(ctx, key, nil)
}

func (a *Adapter) closeIdleTab(ctx context.Context, key string, expected *byte) bool {
	if a.driver == nil {
		return false
	}
	cred, baseSlot, ok := a.tabs.beginIdleClose(key, expected)
	if !ok {
		return false
	}
	slot := a.activeSlot(cred, baseSlot)
	closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	res, err := a.driver.Run(closeCtx, RunRequest{
		MachineID: cred.MachineID,
		Backend:   cred.Backend,
		ProfileID: cred.ProfileID,
		Slot:      slot,
		Script:    closeIdleTabScript,
		TimeoutMS: 10_000,
	})
	cancel()
	var receipt struct {
		Closed bool `json:"tabClosed"`
	}
	closed := err == nil && strings.TrimSpace(res.Error) == "" && json.Unmarshal([]byte(scriptValue(res.Output)), &receipt) == nil && receipt.Closed
	if closed && a.health != nil {
		now := a.clock()
		if degraded, reason := a.health.needsSelfHeal(key, now); degraded {
			a.rotateSlot(cred, baseSlot, slot)
			a.health.markHealed(key, now, reason)
		}
	}
	a.tabs.endIdleClose(key, closed)
	return closed
}

// CloseAfterCheckpoint may reclaim only the automation slot of this exact committed operation.
func (a *Adapter) CloseAfterCheckpoint(ctx context.Context, credential string) {
	if !resumesAfterSend(a.site) {
		return
	}
	cred, err := ParseCredential(credential)
	if err != nil {
		return
	}
	_, key := a.slotLeaseKey(cred)
	if a.tabs.releaseCheckpoint(key, provider.BrowserCheckpointFrom(ctx)) && a.MaxMemorySavings() {
		a.CloseIdleTab(ctx, key)
	}
}

// ForgetCredential drops per-account cached slot generations, auth-user index mappings, and idle tab metadata when an
// account is unpaired (provider.CredentialForgetter).
func (a *Adapter) ForgetCredential(credential string) {
	cred, err := ParseCredential(credential)
	if err != nil {
		return
	}
	baseSlot, leaseKey := a.slotLeaseKey(cred)
	if !a.grouped {
		a.tabs.forget(leaseKey)
		if a.health != nil {
			a.health.forget(leaseKey)
		}
	}
	if ak := a.authUserKey(cred); ak != "" {
		a.authUserMu.Lock()
		delete(a.authUsers, ak)
		a.authUserMu.Unlock()
	}
	if baseSlot != a.site.Slot && !a.grouped {
		gk := cred.MachineID + "\x00" + cred.Backend + "\x00" + baseSlot
		a.slots.mu.Lock()
		delete(a.slots.gens, gk)
		a.slots.mu.Unlock()
	}
}

var _ provider.BrowserMachineLister = (*Adapter)(nil)

// BrowserMachines lists the computers the Adapter's driver reaches (provider.BrowserMachineLister).
func (a *Adapter) BrowserMachines(ctx context.Context) ([]protocol.BrowserMachine, error) {
	if a.driver == nil {
		return nil, nil
	}
	ms, err := a.driver.Machines(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.BrowserMachine, 0, len(ms))
	for _, m := range ms {
		out = append(out, protocol.BrowserMachine{MachineID: m.MachineID, Name: m.Name, Backend: m.Backend,
			Online: m.Online, Ready: m.Ready})
	}
	return out, nil
}

// Machine is the computer and backend a credential names (provider.MachineBound).
func (a *Adapter) Machine(credential string) (string, string) {
	c, err := ParseCredential(credential)
	if err != nil {
		return "", ""
	}
	return c.MachineID, c.Backend
}

// OpenForUser opens this site's page in the account's browser tab space on its bound computer and brings the tab to
// front without closing or recycling it, so the user can finish a human check or sign-in via Live Screen. It acquires
// a non-read tab lease on the account's slot so it never clobbers an active send or gets closed by a concurrent
// tab recycle.
func (a *Adapter) OpenForUser(ctx context.Context, credential string) error {
	targetURL := a.site.AppURL
	if a.site.Provider == SiteGeminiTasks.Provider {
		target := a.geminiTarget(credential)
		if target.hasExplicitAccount() {
			targetURL = geminiAppURL(target.effectivePrefix(nil), "")
		}
	}
	if a.site.Provider == SiteAIStudio.Provider {
		// Its library under the account's own /u/<n>: where AI Studio signs in and asks for Drive access.
		targetURL = a.aistudioOpenURL(credential)
	}
	return a.openURLForUser(ctx, credential, targetURL)
}

// openURLForUser opens targetURL (a page of this site) in the account's tab and brings it to the front, as
// OpenForUser does: nothing on the page is clicked or typed.
func (a *Adapter) openURLForUser(ctx context.Context, credential, targetURL string) error {
	uJSON, _ := json.Marshal(targetURL)
	_, err := a.openScriptForUser(ctx, credential, fmt.Sprintf(`
await page.goto(%s);
await page.waitForLoadState("domcontentloaded").catch(() => {});
if (typeof page.bringToFront === "function") {
  await page.bringToFront().catch(() => {});
}
return { opened: true };
`, uJSON))
	return err
}

// openScriptForUser runs script (one that only navigates the account's tab and brings it to the front) under a
// non-read lease, so it waits for a send on that tab and is never recycled, and answers what the script returned
// ("" when it returned nothing readable).
func (a *Adapter) openScriptForUser(ctx context.Context, credential, script string) (string, error) {
	if a.driver == nil {
		return "", &provider.Error{Code: provider.CodeUpstreamError}
	}
	cred, err := ParseCredential(credential)
	if err != nil {
		return "", err
	}
	baseSlot, leaseKey := a.slotLeaseKey(cred)
	a.tabs.bind(leaseKey, cred, baseSlot)
	slot := a.activeSlot(cred, baseSlot)
	lease, err := a.tabs.begin(ctx, leaseKey, false)
	if err != nil {
		return "", &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	failed := true
	defer func() { a.tabs.endWithState(lease, failed, false, false, true) }()
	runOpen := func(s string) (RunResult, error) {
		return a.driver.Run(ctx, RunRequest{
			MachineID: cred.MachineID,
			Backend:   cred.Backend,
			ProfileID: cred.ProfileID,
			Slot:      s,
			Script:    script,
			TimeoutMS: int((15 * time.Second) / time.Millisecond),
		})
	}
	res, err := runOpen(slot)
	if err != nil && isBrowserNoResultError(err.Error()) {
		nextSlot := a.rotateSlot(cred, baseSlot, slot)
		if ctx.Err() == nil && nextSlot != slot {
			res, err = runOpen(nextSlot)
		}
	}
	if err != nil {
		return "", classifyDriverError(ctx, err)
	}
	if strings.TrimSpace(res.Error) != "" {
		if isBrowserTimeoutOrBusy(res.Error) {
			return "", &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
		}
		return "", &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	failed = false
	return scriptValue(res.Output), nil
}

// classifyDriverError separates browser script/channel timeouts and busy waits (CodeBrowserBusy) and ego-browser
// script/task-space runtime failures on a reachable computer (CodeUpstreamError) from unreachable or offline computer
// transport failures (CodeNetworkError) so the UI does not falsely report an online computer as disconnected.
func classifyDriverError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	msg := err.Error()
	if isBrowserOfflineOrNetworkError(msg) {
		return &provider.Error{Code: provider.CodeNetworkError, Retryable: true}
	}
	if isBrowserTimeoutOrBusy(msg) {
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
	}
	if isBrowserExecError(msg) {
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	return &provider.Error{Code: provider.CodeNetworkError, Retryable: true}
}

func isBrowserOfflineOrNetworkError(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	if s == "" {
		return false
	}
	for _, off := range []string{
		"offline", "not connected", "disconnected", "no such machine", "machine not found",
		"browser_unavailable", "connection refused", "dial tcp", "i/o timeout",
		"no route to host", "host is down", "unreachable", "connection reset", "broken pipe",
	} {
		if strings.Contains(s, off) {
			return true
		}
	}
	return false
}

func isRunTimedOut(ctx context.Context, err error, resErr string) bool {
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return true
		}
		if isBrowserTimeoutOrBusy(err.Error()) {
			return true
		}
	}
	if strings.TrimSpace(resErr) != "" && isBrowserTimeoutOrBusy(resErr) {
		return true
	}
	return false
}

func isBrowserTimeoutOrBusy(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	if s == "" || isBrowserOfflineOrNetworkError(s) {
		return false
	}
	for _, busy := range []string{"deadline exceeded", "timed out", "timeout", "超时", "browser is busy", "tab is busy", "channel busy", "slot busy", "too many"} {
		if strings.Contains(s, busy) {
			return true
		}
	}
	return false
}

// isBrowserNoResultError reports errors where ego-browser exited on a reachable computer without executing our script
// to its result marker (e.g. a wedged, closed, or stale persisted taskSpace), which can be recovered by rotating to a
// fresh slot.
func isBrowserNoResultError(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	if s == "" || isBrowserOfflineOrNetworkError(s) {
		return false
	}
	for _, m := range []string{"没有给出结果", "gave no result", "no result", "taskspace", "task space", "space not found", "taken over"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// isBrowserExecError reports browser-runner/script errors returned by a reachable node (never a disconnected machine).
func isBrowserExecError(msg string) bool {
	s := strings.ToLower(strings.TrimSpace(msg))
	if s == "" || isBrowserOfflineOrNetworkError(s) {
		return false
	}
	if isBrowserNoResultError(s) {
		return true
	}
	for _, m := range []string{"ego-browser", "browser_failed", "browser_site_", "playwright", "syntaxerror", "referenceerror", "typeerror"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}
