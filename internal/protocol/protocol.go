// Package protocol holds the wire shapes of the Persona agent_sources protocol (agentsrc.*), field for field as the
// Persona hub reads them, plus the backward-compatible additions club makes (preview fields, local.error, quota) and
// the shapes of club's own management namespace (club.*).
//
// JSON field names are part of the contract: results use the hub's camelCase names, call parameters use snake_case.
// Golden tests pin both.
package protocol

import (
	"encoding/json"
	"errors"
)

// Version is the version of the protocol club speaks, reported by club.info. It changes only when a field or method
// changes incompatibly.
const Version = 1

// MaxText is the longest message text a source accepts, in UTF-16 code units (as JavaScript counts characters).
const MaxText = 20000

// Namespaces.
const (
	AgentSourceNamespace = "agentsrc"
	ClubNamespace        = "club"
)

// agentsrc.* methods, without the namespace.
const (
	MethodStatus        = "status"
	MethodSessions      = "sessions"
	MethodMessages      = "messages"
	MethodSend          = "send"
	MethodDeleteMessage = "delete_message"
	MethodMarkRead      = "mark_read"
	MethodSearch        = "search"
)

// AgentSourceMethods are every agentsrc.* method, in the order the protocol lists them.
var AgentSourceMethods = []string{MethodStatus, MethodSessions, MethodMessages, MethodSend, MethodDeleteMessage,
	MethodMarkRead, MethodSearch}

// EventUpdated is the event a source sends when sessions changed (full name, with the namespace).
const EventUpdated = "agentsrc.updated"

// club.* methods, full names.
const (
	MethodClubInfo                 = "club.info"
	MethodClubAccountsAdd          = "club.accounts.add"
	MethodClubAccountsUpdate       = "club.accounts.update"
	MethodClubAccountsRemove       = "club.accounts.remove"
	MethodClubAccountsReplaceCred  = "club.accounts.replace_credential"
	MethodClubAccountsSync         = "club.accounts.sync"
	MethodClubAccountsModels       = "club.accounts.models"
	MethodClubLive                 = "club.live"
	MethodClubSettingsGet          = "club.settings.get"
	MethodClubSettingsSet          = "club.settings.set"
	MethodClubSessionsStart        = "club.sessions.start"
	MethodClubSessionsRefresh      = "club.sessions.refresh"
	MethodClubSessionsInterrupt    = "club.sessions.interrupt"
	MethodClubImport               = "club.import"
	MethodClubExport               = "club.export"
	MethodClubLoginsGrokBotStart   = "club.logins.grok_bot.start"
	MethodClubLoginsGrokBotPoll    = "club.logins.grok_bot.poll"
	MethodClubLoginsGrokBotCancel  = "club.logins.grok_bot.cancel"
	MethodClubLoginsBrowserStart   = "club.logins.browser.start"
	MethodClubLoginsBrowserFrame   = "club.logins.browser.frame"
	MethodClubLoginsBrowserInput   = "club.logins.browser.input"
	MethodClubLoginsBrowserFinish  = "club.logins.browser.finish"
	MethodClubLoginsBrowserCancel  = "club.logins.browser.cancel"
	MethodClubOutboxDismiss        = "club.outbox.dismiss"
	MethodClubAssistantSessionsSet = "club.assistant_sessions.set"
	MethodClubLeasesList           = "club.leases.list"
	MethodClubLeasesGrant          = "club.leases.grant"
	MethodClubLeasesRevoke         = "club.leases.revoke"
	MethodClubBrowserMachines      = "club.browser.machines"
	MethodClubAccountsOpenBrowser  = "club.accounts.open_browser"
	MethodClubActionsRead          = "club.actions.read"
	MethodClubActionsResolve       = "club.actions.resolve"
)

// ClubMethods are the club.* methods this version answers.
var ClubMethods = []string{MethodClubInfo, MethodClubAccountsAdd, MethodClubAccountsUpdate, MethodClubAccountsRemove,
	MethodClubAccountsReplaceCred, MethodClubAccountsSync, MethodClubAccountsModels, MethodClubLive, MethodClubSettingsGet, MethodClubSettingsSet,
	MethodClubImport, MethodClubLoginsGrokBotStart, MethodClubLoginsGrokBotPoll, MethodClubLoginsGrokBotCancel,
	MethodClubOutboxDismiss, MethodClubAssistantSessionsSet, MethodClubLeasesList, MethodClubLeasesGrant, MethodClubLeasesRevoke,
	MethodClubSessionsStart, MethodClubBrowserMachines, MethodClubAccountsOpenBrowser, MethodClubActionsRead,
	MethodClubActionsResolve, MethodClubSessionsRefresh}

// ClubStubMethods are the club.* methods the design names that this version answers with unsupported.
var ClubStubMethods = []string{MethodClubSessionsInterrupt, MethodClubExport,
	MethodClubLoginsBrowserStart, MethodClubLoginsBrowserFrame, MethodClubLoginsBrowserInput,
	MethodClubLoginsBrowserFinish, MethodClubLoginsBrowserCancel}

// Error codes a source answers with. Any other error carries only a message.
const (
	CodeNotFound    = "not_found"
	CodeInvalid     = "invalid"
	CodeConflict    = "conflict"
	CodeUnsupported = "unsupported"
)

// Error is a refusal on the wire: a code the caller acts on, a message for people (never a secret or a message
// body) and, optionally, a reason: a stable upper-case code naming the refusal more precisely (the Lark gateway's
// agent bridge error codes, so the gateway can answer its own HTTP status). Hubs that do not know reason ignore it.
type Error struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
	Reason  string `json:"reason,omitempty"`
	// AccountID is the account an ALREADY_PAIRED refusal is about, for this process only.
	AccountID string `json:"-"`
}

func (e *Error) Error() string { return e.Message }

// WireError lets the Persona SDK put the code on the wire (ext.Coded); the reason goes in the error's data.
func (e *Error) WireError() (string, json.RawMessage) {
	if e.Reason == "" {
		return e.Code, nil
	}
	data, _ := json.Marshal(map[string]string{"reason": e.Reason})
	return e.Code, data
}

// NotFound, Invalid, Conflict and Unsupported build an Error with that code.
func NotFound(msg string) *Error    { return &Error{Code: CodeNotFound, Message: msg} }
func Invalid(msg string) *Error     { return &Error{Code: CodeInvalid, Message: msg} }
func Conflict(msg string) *Error    { return &Error{Code: CodeConflict, Message: msg} }
func Unsupported(msg string) *Error { return &Error{Code: CodeUnsupported, Message: msg} }

// Because returns a copy of e with reason set.
func (e *Error) Because(reason string) *Error {
	c := *e
	c.Reason = reason
	return &c
}

// Failure is an error with a reason and no protocol code (a provider failure: HTTP 502 over serve).
func Failure(reason, msg string) *Error { return &Error{Reason: reason, Message: msg} }

// ReasonOf is err's reason, "" when it has none.
func ReasonOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// Reasons. They are the error codes of the Lark gateway's built-in agent bridge (service and routes), with the
// HTTP status the gateway answers them with; a provider's own code (AUTH_FAILED, RATE_LIMITED, MODEL_UNAVAILABLE…)
// may appear as a reason too, where the gateway passes it on.
const (
	ReasonDisabled            = "AGENT_BRIDGE_DISABLED"      // 404; never sent by club, which is never off
	ReasonInvalidInput        = "INVALID_AGENT_BRIDGE_INPUT" // 400
	ReasonInvalidCursor       = "INVALID_CURSOR"             // 400
	ReasonSessionNotFound     = "AGENT_SESSION_NOT_FOUND"    // 404
	ReasonAccountNotFound     = "AGENT_ACCOUNT_NOT_FOUND"    // 404
	ReasonLoginNotFound       = "LOGIN_NOT_FOUND"            // 404
	ReasonSessionReadOnly     = "SESSION_READ_ONLY"          // 409
	ReasonAssistantConsent    = "ASSISTANT_CONSENT_REQUIRED" // 409
	ReasonAssistantUnfit      = "ASSISTANT_UNFIT"            // 409
	ReasonAccountPaused       = "ACCOUNT_PAUSED"             // 409
	ReasonClientIDInUse       = "CLIENT_ID_IN_USE"           // 409
	ReasonNotPending          = "NOT_PENDING"                // 409
	ReasonAccountMismatch     = "ACCOUNT_MISMATCH"           // 409
	ReasonProviderMismatch    = "PROVIDER_MISMATCH"          // 409
	ReasonLoginLimit          = "LOGIN_LIMIT"                // 429
	ReasonProviderUnavailable = "PROVIDER_UNAVAILABLE"       // 422
	ReasonNotSignedIn         = "NOT_SIGNED_IN"              // 422; browser sign-ins, not in this version
	ReasonBrowserUnavailable  = "BROWSER_UNAVAILABLE"        // 503; browser sign-ins, not in this version
	ReasonBrowserLoginLimit   = "BROWSER_LOGIN_LIMIT"        // 429; browser sign-ins, not in this version
	// ReasonAlreadyPaired is club's own: the same remote account is already paired in this space (409).
	ReasonAlreadyPaired = "ACCOUNT_ALREADY_PAIRED"
	// ReasonSaveUnconfirmed is club's own: a pairing's write ended without an answer and reading it back failed too.
	// The account may be there; look before adding it again.
	ReasonSaveUnconfirmed = "PAIR_SAVE_UNCONFIRMED"
	// ReasonQuotaExhausted is club's own: the account's allowance is known to be used up (409).
	ReasonQuotaExhausted = "QUOTA_EXHAUSTED"
	// ReasonSendUnconfirmed is club's own: a previous send in the session is still unconfirmed (409).
	ReasonSendUnconfirmed = "SEND_UNCONFIRMED"
	// ReasonRateLimited is club's own: a session hit the burst rate limit or upstream rate limit (409).
	ReasonRateLimited = "RATE_LIMITED"
	// ReasonLeaseNotFound is club's own: no such active follow lease (404).
	ReasonLeaseNotFound = "LEASE_NOT_FOUND"
	// ReasonNoPendingAction is club's own: the session currently has no pending in-page confirmation card (409).
	ReasonNoPendingAction = "NO_PENDING_ACTION"
	// ReasonFingerprintMismatch is club's own: the pending action card on the page changed before execution (409).
	ReasonFingerprintMismatch = "FINGERPRINT_MISMATCH"
	// ReasonUnsafeAction is club's own: the pending action does not pass the deterministic safe whitelist (409).
	ReasonUnsafeAction = "UNSAFE_ACTION"
)

// CodeOf is err's protocol code, "" when it has none.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Provider is one provider a source knows, and whether it can be used now.
type Provider struct {
	Provider   string `json:"provider"`
	Connection string `json:"connection,omitempty"` // server | browser
	Available  bool   `json:"available"`
}

// Connections.
const (
	ConnectionServer  = "server"
	ConnectionBrowser = "browser"
)

// Account statuses.
const (
	AccountActive = "active"
	AccountPaused = "paused"
	AccountError  = "error"
)

// ModelOption is one selectable model reported for an account (club's own addition).
type ModelOption struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Current     bool   `json:"current,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

// Account is a paired account. Quota is club's optional addition (§6.5 of the design).
type Account struct {
	AccountID   string `json:"accountId"`
	Provider    string `json:"provider"`
	DisplayName string `json:"displayName,omitempty"`
	// DisplayNameEn is the same name with the service's English label, for English pages (club's own addition;
	// DisplayName uses the Chinese one). Equal to DisplayName for a name the owner chose.
	DisplayNameEn string `json:"displayNameEn,omitempty"`
	// OwnerName is the name the owner gave the account, when they gave one (club's own addition); "" when club
	// composed DisplayName.
	OwnerName string `json:"ownerName,omitempty"`
	// Email is the whole e-mail address a composed DisplayName shows only the part before @ of (club's own addition);
	// "" otherwise.
	Email             string `json:"email,omitempty"`
	Status            string `json:"status,omitempty"`
	ExternalAccountID string `json:"externalAccountId,omitempty"`
	LastSyncedAt      int64  `json:"lastSyncedAt,omitempty"`
	LastError         string `json:"lastError,omitempty"`
	SessionCount      int    `json:"sessionCount"`
	AssistantControl  string `json:"assistantControl,omitempty"`
	AssistantBackend  bool   `json:"assistantBackend,omitempty"`
	// InboxOff is true when the owner kept this account's chats out of Persona's Inbox (club's own addition).
	InboxOff     bool          `json:"inboxOff,omitempty"`
	ShowQuota    bool          `json:"showQuota,omitempty"`
	QuotaDisplay string        `json:"quotaDisplay,omitempty"`
	Quota        *Quota        `json:"quota,omitempty"`
	Usage        *UsageSummary `json:"usage,omitempty"`
	// AvatarURL is the account's own picture, when its service gave one (club's own addition; core.ownAvatar): an
	// https image or a small image data URL, as a session's avatarUrl is.
	AvatarURL string `json:"avatarUrl,omitempty"`
	// DefaultModel is the model configured as default for this account (club's own addition); "" follows the page.
	DefaultModel string `json:"defaultModel,omitempty"`
	// CurrentModel is the model last seen selected on the service for this account (club's own addition).
	CurrentModel string `json:"currentModel,omitempty"`
	// AvailableModels are the models last discovered for this account (club's own addition).
	AvailableModels []ModelOption `json:"availableModels,omitempty"`
	// ModelsCheckedAt is when AvailableModels was last refreshed (Unix ms; club's own addition).
	ModelsCheckedAt int64 `json:"modelsCheckedAt,omitempty"`
}

// Session kinds.
const (
	KindMain = "main"
	KindSide = "side"
	KindTask = "task"
)

// Session run statuses (club's backward-compatible addition on Session, omitted when unknown).
const (
	SessionStatusRunning = "running"
	SessionStatusWaiting = "waiting"
	SessionStatusIdle    = "idle"
)

// Session is one conversation with an agent. AvatarURL is in the protocol; PreviewText, PreviewIsMine,
// OnTopRankTimeMs, Quota, Model, Status and PendingAction* are club's backward-compatible additions, ignored by hubs
// that do not know them.
type Session struct {
	SessionKey       string `json:"sessionKey"`
	AccountID        string `json:"accountId"`
	Provider         string `json:"provider"`
	Title            string `json:"title"`
	Kind             string `json:"kind"`
	ParentSessionKey string `json:"parentSessionKey,omitempty"`
	CanSend          bool   `json:"canSend"`
	UnreadCount      int    `json:"unreadCount"`
	// PlatformUnreadCount is the service's own unread count for the session (what its app shows), nil when the
	// service keeps none or no list reported it yet; PlatformUnreadAtMs is since when it shows that (club's own
	// additions). UnreadCount is Ensemble's own.
	PlatformUnreadCount *int   `json:"platformUnreadCount,omitempty"`
	PlatformUnreadAtMs  int64  `json:"platformUnreadAtMs,omitempty"`
	RankTimeMs          int64  `json:"rankTimeMs"`
	AvatarURL           string `json:"avatarUrl,omitempty"`
	PreviewText         string `json:"previewText,omitempty"`
	PreviewIsMine       bool   `json:"previewIsMine,omitempty"`
	OnTopRankTimeMs     int64  `json:"onTopRankTimeMs,omitempty"`
	Quota               *Quota `json:"quota,omitempty"`
	// Model is the model last selected for this session when known (club's own addition).
	Model string `json:"model,omitempty"`
	// Status is the session's normalized run state when known: running, waiting (waiting for user confirmation/input),
	// or idle (club's own addition).
	Status string `json:"status,omitempty"`
	// PendingActionSummary is a concise summary of a pending in-page confirmation card when known (club's own addition).
	PendingActionSummary string `json:"pendingActionSummary,omitempty"`
	// PendingActionFingerprint is the TOCTOU card fingerprint of the last seen pending card when known.
	PendingActionFingerprint string `json:"pendingActionFingerprint,omitempty"`
	// LastTurnError is why the session's last turn ended without finishing, when its provider says (club's own
	// addition; TurnStoppedEarly: the agent stopped before it was done, and waits for the owner to say whether to
	// go on). The session's Status is then idle.
	LastTurnError string `json:"lastTurnError,omitempty"`
	// BackgroundTasks are the background tasks the session started as its last read found them (a Claude Duet
	// channel's tasks), newest first (club's own addition). Status is running while one of them is at work.
	BackgroundTasks []BackgroundTask `json:"backgroundTasks,omitempty"`
}

// BackgroundTask is a background task a session started: its id, title, raw status, whether it is still at work, and
// its link, as far as the service says them.
type BackgroundTask struct {
	ID     string `json:"id,omitempty"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
	Active bool   `json:"active,omitempty"`
	URL    string `json:"url,omitempty"`
}

// TurnStoppedEarly is Session.LastTurnError (and LiveState.LastTurnError) for an agent that stopped working on its
// turn before finishing it, without failing or asking anything: nothing goes on until somebody says "继续".
const TurnStoppedEarly = "stopped_early"

// Block is one block of a message: text, tool-call {name,status,summary,input}, tool-result {name,text}, status
// {status,text}, attachment {name,kind,url}, error {text}, or anything newer, whose JSON is kept in Raw and written
// back unchanged.
type Block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text,omitempty"`
	Name    string          `json:"name,omitempty"`
	Status  string          `json:"status,omitempty"`
	Summary string          `json:"summary,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	URL     string          `json:"url,omitempty"`
	// Truncated says the text is the beginning of a longer one the source could not read in full; FullChars is the
	// whole text's length in UTF-16 code units when known.
	Truncated bool            `json:"truncated,omitempty"`
	FullChars int             `json:"full_chars,omitempty"`
	Raw       json.RawMessage `json:"-"`
}

func (b *Block) UnmarshalJSON(data []byte) error {
	type plain Block
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*b = Block(p)
	b.Raw = append(json.RawMessage(nil), data...)
	return nil
}

func (b Block) MarshalJSON() ([]byte, error) {
	if len(b.Raw) > 0 {
		return b.Raw, nil
	}
	type plain Block
	return json.Marshal(plain(b))
}

// TextBlock is a text block.
func TextBlock(text string) Block { return Block{Type: "text", Text: text} }

// Outbox statuses, as carried in Local.Status.
const (
	LocalPending     = "pending"
	LocalClaimed     = "claimed"
	LocalSent        = "sent"
	LocalUnconfirmed = "unconfirmed"
	LocalFailed      = "failed"
)

// Local marks a message sent through the source that the agent has not echoed yet. Error is club's addition.
type Local struct {
	ClientID string `json:"clientId"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

// Message roles seen so far; others are possible.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
	RoleSystem    = "system"
)

// Message is one message of a session.
type Message struct {
	ExternalID   string  `json:"externalId"`
	SessionKey   string  `json:"sessionKey"`
	Role         string  `json:"role"`
	Blocks       []Block `json:"blocks"`
	CreateTimeMs int64   `json:"createTimeMs"`
	Position     int64   `json:"position"`
	Local        *Local  `json:"local,omitempty"`
}

// MessagePage is agentsrc.messages' answer.
type MessagePage struct {
	Session    *Session  `json:"session,omitempty"`
	Messages   []Message `json:"messages"`
	HasMore    bool      `json:"hasMore"`
	NextCursor string    `json:"nextCursor,omitempty"`
}

// SearchHit is one hit of agentsrc.search.
type SearchHit struct {
	SessionKey   string `json:"sessionKey"`
	ExternalID   string `json:"externalId"`
	Text         string `json:"text"`
	Role         string `json:"role"`
	CreateTimeMs int64  `json:"createTimeMs"`
	Title        string `json:"title"`
	Provider     string `json:"provider"`
}

// Setup values of Status.
const (
	SetupNoAccounts = "no_accounts"
	SetupDisabled   = "disabled"
)

// StatusResult is agentsrc.status' answer.
type StatusResult struct {
	Enabled   bool       `json:"enabled"`
	Setup     string     `json:"setup,omitempty"`
	Providers []Provider `json:"providers"`
	Accounts  []Account  `json:"accounts"`
}

// SessionsResult is agentsrc.sessions' answer.
type SessionsResult struct {
	Sessions []Session `json:"sessions"`
}

// SearchResult is agentsrc.search's answer.
type SearchResult struct {
	Hits []SearchHit `json:"hits"`
}

// Empty is the {} answer of delete_message and mark_read.
type Empty struct{}

// Call parameters. The hub adds "contribution" to each; it is accepted and ignored here.

type MessagesParams struct {
	Contribution string `json:"contribution,omitempty"`
	SessionKey   string `json:"session_key"`
	Cursor       string `json:"cursor,omitempty"`
	Limit        int    `json:"limit,omitempty"`
}

type SendParams struct {
	Contribution string `json:"contribution,omitempty"`
	SessionKey   string `json:"session_key"`
	ClientID     string `json:"client_id"`
	Text         string `json:"text"`
	// Model requests switching to a specific model before sending (club's own addition; empty uses account default / page current).
	Model string `json:"model,omitempty"`
}

type DeleteMessageParams struct {
	Contribution string `json:"contribution,omitempty"`
	SessionKey   string `json:"session_key"`
	ClientID     string `json:"client_id"`
}

type MarkReadParams struct {
	Contribution string `json:"contribution,omitempty"`
	SessionKey   string `json:"session_key"`
}

type SearchParams struct {
	Contribution string `json:"contribution,omitempty"`
	Q            string `json:"q"`
}

// UpdatedEvent is agentsrc.updated's params: SessionKeys omitted means the list itself changed.
type UpdatedEvent struct {
	Contribution string   `json:"contribution,omitempty"`
	SessionKeys  []string `json:"session_keys,omitempty"`
}

// Quota states, kinds and sources (§6.5 of the design). A source that cannot tell leaves Quota out entirely.
const (
	QuotaOK        = "ok"
	QuotaLow       = "low"
	QuotaExhausted = "exhausted"

	QuotaKindTokens   = "tokens"
	QuotaKindRequests = "requests"
	QuotaKindCredits  = "credits"
	QuotaKindWindow   = "window"

	QuotaSourceProvider  = "provider"
	QuotaSourceGateway   = "gateway"
	QuotaSourceResponse  = "response"
	QuotaSourceEstimated = "estimated"

	QuotaToneOK        = "ok"
	QuotaToneLow       = "low"
	QuotaToneExhausted = "exhausted"
	QuotaToneStale     = "stale"

	QuotaDisplayAuto = "auto"
	QuotaDisplayOff  = "off"
)

// UsageSummary is local send-count activity for an account (rolling 5-hour and 24-hour windows), used when a
// service does not publish real-time remaining quota or alongside real readings.
type UsageSummary struct {
	Sent5h  int    `json:"sent5h"`
	Sent24h int    `json:"sent24h"`
	Source  string `json:"source,omitempty"`
}

// QuotaBucket is one selectable quota reading for avatar battery/ring indicators (e.g. tokens vs requests, or
// 5-hour vs weekly windows).
type QuotaBucket struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Window    string   `json:"window,omitempty"`
	Label     string   `json:"label,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	Percent   *int     `json:"percent,omitempty"`
	Used      *float64 `json:"used,omitempty"`
	Limit     *float64 `json:"limit,omitempty"`
	State     string   `json:"state"`
	Tone      string   `json:"tone,omitempty"`
	ResetsAt  int64    `json:"resetsAt,omitempty"`
}

// Quota is how much of an account's allowance is left. Optional everywhere.
type Quota struct {
	State      string        `json:"state"`
	Remaining  *float64      `json:"remaining,omitempty"`
	Percent    *int          `json:"percent,omitempty"`
	Tone       string        `json:"tone,omitempty"`
	Kind       string        `json:"kind,omitempty"`
	Label      string        `json:"label,omitempty"`
	Selected   string        `json:"selected,omitempty"`
	ResetsAt   int64         `json:"resetsAt,omitempty"`
	CheckedAt  int64         `json:"checkedAt,omitempty"`
	Source     string        `json:"source,omitempty"`
	SourceNote string        `json:"sourceNote,omitempty"`
	Stale      bool          `json:"stale"`
	Show       bool          `json:"show"`
	Details    []Quota       `json:"details,omitempty"`
	Buckets    []QuotaBucket `json:"buckets,omitempty"`
}

// ClubInfo is club.info's answer. Browser says whether a browser-driven provider is registered (and so whether
// club.browser.machines can list computers).
type ClubInfo struct {
	Version         string     `json:"version"`
	ProtocolVersion int        `json:"protocolVersion"`
	Providers       []Provider `json:"providers"`
	Browser         bool       `json:"browser"`
}

// BrowserMachine is a computer whose browser can run browser-driven accounts (club.browser.machines): ego lite
// through Persona, ego-browser on this computer, or Orca's built-in browser ("orca-browser"). A browser account's
// credential names MachineID and Backend.
type BrowserMachine struct {
	MachineID string `json:"machine_id"`
	Name      string `json:"name"`
	Backend   string `json:"backend"`
	Online    bool   `json:"online"`
	Ready     bool   `json:"ready"`
}

// BrowserMachinesResult is club.browser.machines' answer.
type BrowserMachinesResult struct {
	Machines []BrowserMachine `json:"machines"`
}

// OpenBrowserParams are club.accounts.open_browser's: AccountID brings a paired account's tab to front (finishing a
// sign-in, 2FA or a human check); without it, Provider and Credential (never stored) open the provider's sign-in
// page in that browser before pairing.
type OpenBrowserParams struct {
	AccountID  string `json:"account_id,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Credential string `json:"credential,omitempty"`
}

// OpenBrowserResult is club.accounts.open_browser's answer.
type OpenBrowserResult struct {
	Opened bool `json:"opened"`
}

// ResolveActionParams are club.actions.resolve's: Decision is "allow" or "deny"; CardFingerprint is the card
// club.actions.read showed, re-checked against the live page right before the click.
type ResolveActionParams struct {
	SessionKey      string `json:"session_key"`
	Decision        string `json:"decision"`
	CardFingerprint string `json:"card_fingerprint"`
}

// ResolveActionResult is club.actions.resolve's answer.
type ResolveActionResult struct {
	Resolved           bool   `json:"resolved"`
	Decision           string `json:"decision"`
	CardFingerprint    string `json:"cardFingerprint"`
	CurrentFingerprint string `json:"currentFingerprint,omitempty"`
	Settled            bool   `json:"settled"`
}

// AddAccountParams are club.accounts.add's. Credential goes in and never comes back out.
type AddAccountParams struct {
	Provider    string `json:"provider"`
	Credential  string `json:"credential"`
	DisplayName string `json:"display_name,omitempty"`
	// AsyncSync starts the account's initial sync in the background instead of blocking club.accounts.add. Used by
	// multi-account batch pairing so Persona's 20s ui.action timeout is never hit while multiple browser accounts sync.
	AsyncSync bool `json:"async_sync,omitempty"`
}

// RemoveAccountParams are club.accounts.remove's.
type RemoveAccountParams struct {
	AccountID  string `json:"account_id"`
	DeleteData bool   `json:"delete_data,omitempty"`
}

// AccountParams address one account (club.accounts.sync).
type AccountParams struct {
	AccountID string `json:"account_id"`
}

// UpdateAccountParams are club.accounts.update's: the fields given change.
type UpdateAccountParams struct {
	AccountID        string  `json:"account_id"`
	Paused           *bool   `json:"paused,omitempty"`
	DisplayName      *string `json:"display_name,omitempty"`
	AssistantControl *string `json:"assistant_control,omitempty"`
	AssistantBackend *bool   `json:"assistant_backend,omitempty"`
	// AssistantConsent records that the owner was told what leaves the computer once the account is an assistant, and
	// agreed. AssistantBackend cannot be switched on before.
	AssistantConsent *bool `json:"assistant_consent,omitempty"`
	// Inbox says whether the account's chats go to Persona's Inbox (club's own addition; on unless turned off).
	Inbox        *bool   `json:"inbox,omitempty"`
	ShowQuota    *bool   `json:"show_quota,omitempty"`
	QuotaDisplay *string `json:"quota_display,omitempty"`
	// DefaultModel sets the account's default model ("" clears it to follow the service's current model).
	DefaultModel *string `json:"default_model,omitempty"`
}

// StartSessionParams are club.sessions.start's: opens a new session with its first message.
type StartSessionParams struct {
	AccountID string `json:"account_id"`
	Title     string `json:"title,omitempty"`
	Text      string `json:"text"`
	// Model requests switching to a specific model before sending the first message (empty uses account default / page current).
	Model string `json:"model,omitempty"`
	// Repo and Branch are where a cloud coding agent (Claude Code on the web) starts the task: owner/name and the
	// branch to start from. Refused by a provider that cannot start in a chosen repository.
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Verify asks a Cursor Cloud task to run its change end to end and leave evidence. Refused elsewhere.
	Verify bool `json:"verify,omitempty"`
	// ClientID names one confirmed request. Cursor Cloud never launches the same one twice.
	ClientID string `json:"client_id,omitempty"`
}

// AssistantSessionsParams are club.assistant_sessions.set's: active Persona main-assistant backing sessions.
type AssistantSessionsParams struct {
	SessionKeys []string `json:"session_keys"`
}

// FollowLease is a session-scoped follow-up lease authorizing the assistant to continue turns in one session.
type FollowLease struct {
	LeaseID         string `json:"leaseId"`
	AccountID       string `json:"accountId"`
	SessionKey      string `json:"sessionKey"`
	SessionTitle    string `json:"sessionTitle,omitempty"`
	Status          string `json:"status"`
	CreatedAt       int64  `json:"createdAt"`
	ExpiresAt       int64  `json:"expiresAt"`
	MaxTurns        int    `json:"maxTurns"`
	UsedTurns       int    `json:"usedTurns"`
	RemainingTurns  int    `json:"remainingTurns"`
	AllowBackground bool   `json:"allowBackground"`
	RevokedAt       int64  `json:"revokedAt,omitempty"`
	RevokeReason    string `json:"revokeReason,omitempty"`
	Note            string `json:"note,omitempty"`
}

// ListFollowLeasesParams are club.leases.list's.
type ListFollowLeasesParams struct {
	AccountID  string `json:"account_id"`
	ActiveOnly bool   `json:"active_only,omitempty"`
}

// ListFollowLeasesResult is club.leases.list's answer.
type ListFollowLeasesResult struct {
	Leases []FollowLease `json:"leases"`
}

// GrantFollowLeaseParams are club.leases.grant's.
type GrantFollowLeaseParams struct {
	AccountID       string `json:"account_id,omitempty"`
	SessionKey      string `json:"session_key"`
	TTL             string `json:"ttl,omitempty"`
	TTLMs           int64  `json:"ttl_ms,omitempty"`
	MaxTurns        int    `json:"max_turns"`
	AllowBackground bool   `json:"allow_background,omitempty"`
	Note            string `json:"note,omitempty"`
}

// RevokeFollowLeaseParams are club.leases.revoke's. Either LeaseID (single lease) or AccountID (all active leases on
// the account) is given.
type RevokeFollowLeaseParams struct {
	LeaseID   string `json:"lease_id,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// RevokeFollowLeaseResult is club.leases.revoke's answer.
type RevokeFollowLeaseResult struct {
	Revoked int          `json:"revoked"`
	Lease   *FollowLease `json:"lease,omitempty"`
}

// ReplaceCredentialParams are club.accounts.replace_credential's.
type ReplaceCredentialParams struct {
	AccountID  string `json:"account_id"`
	Credential string `json:"credential"`
}

// GrokBotLoginStartParams are club.logins.grok_bot.start's: account_id signs that account in again.
type GrokBotLoginStartParams struct {
	AccountID string `json:"account_id,omitempty"`
}

// GrokBotLoginStart is club.logins.grok_bot.start's answer (the gateway's GrokBotLoginStart).
type GrokBotLoginStart struct {
	LoginID  string `json:"loginId"`
	LoginURL string `json:"loginUrl"`
}

// LoginParams address one sign-in (club.logins.grok_bot.poll and cancel); DisplayName names a newly paired account.
type LoginParams struct {
	LoginID     string `json:"login_id"`
	DisplayName string `json:"display_name,omitempty"`
}

// Login poll statuses.
const (
	LoginPending = "pending"
	LoginDone    = "done"
)

// GrokBotLoginPoll is club.logins.grok_bot.poll's answer (the gateway's GrokBotLoginPoll): pending, or done with
// the account.
type GrokBotLoginPoll struct {
	Status  string   `json:"status"`
	Account *Account `json:"account,omitempty"`
}

// SessionParams address one session (club.live).
type SessionParams struct {
	SessionKey string `json:"session_key"`
}

// RefreshResult is club.sessions.refresh's answer: Started is false when a refresh of the session ran moments ago
// (or the account is paused); what a refresh finds comes as agentsrc.updated.
type RefreshResult struct {
	Started bool `json:"started"`
}

// LiveState is club.live's answer (the gateway's AgentLiveState); Supported is false when the provider cannot say.
type LiveState struct {
	Supported      bool   `json:"supported"`
	Running        bool   `json:"running"`
	Composing      bool   `json:"composing"`
	WaitingForUser bool   `json:"waitingForUser,omitempty"`
	LastTurnError  string `json:"lastTurnError,omitempty"`
}

// BrowserIdentity is how a browser presents itself to sign-in pages (the gateway's AgentBrowserIdentity). Club
// only keeps it in this version.
type BrowserIdentity struct {
	UserAgent string   `json:"userAgent"`
	Locale    string   `json:"locale"`
	Timezone  string   `json:"timezone"`
	ExtraArgs []string `json:"extraArgs"`
}

// Settings is club.settings.get's and set's answer.
type Settings struct {
	BrowserTabIdle  string          `json:"browser_tab_idle,omitempty"`
	LifecycleLocked bool            `json:"lifecycle_locked,omitempty"`
	BrowserIdentity BrowserIdentity `json:"browserIdentity"`
	// Sync is the background sync policy in force (club's own addition, #102).
	Sync *SyncSettings `json:"sync,omitempty"`
	// BrowserRefresh is how browser accounts are checked in the background (VVT-184).
	BrowserRefresh *BrowserRefresh `json:"browser_refresh,omitempty"`
}

// BrowserRefresh is how browser accounts are checked in the background. Mode "fixed" (the default) does it every
// Interval ("off", "1m", "5m", "15m", "30m", "60m"); "adaptive" follows the memory pressure of the computer whose
// browser is used: every MinInterval to MaxInterval ("1m" to "120m"), at most MaxConcurrency accounts at once per
// computer, and not at all while memory is critically short. In club.settings.set an empty field keeps what is in
// force; it is saved. Locked and Status are answers only.
type BrowserRefresh struct {
	Mode           string `json:"mode"`
	Interval       string `json:"interval,omitempty"`
	MinInterval    string `json:"min_interval,omitempty"`
	MaxInterval    string `json:"max_interval,omitempty"`
	MaxConcurrency int    `json:"max_concurrency,omitempty"`
	// Locked says this space cannot change it: the host's settings, or the default space's, decide.
	Locked bool `json:"locked,omitempty"`
	// Status is there in adaptive mode.
	Status *BrowserRefreshStatus `json:"status,omitempty"`
}

// BrowserRefreshStatus is what the adaptive refresh is doing, by the computer whose browser the space's accounts use.
type BrowserRefreshStatus struct {
	Computers []BrowserComputer `json:"computers"`
}

// BrowserComputer is one computer's background checks. Times are Unix milliseconds, 0 for none.
type BrowserComputer struct {
	// ID is the machine id, or "this_computer" for the one Ensemble runs on.
	ID string `json:"id"`
	// Pressure is "normal", "elevated", "critical" or "unknown"; unknown is never treated as normal. Readable says
	// whether this computer's pressure can be read from here at all. Reason is the last reading in words.
	Pressure  string `json:"pressure"`
	Readable  bool   `json:"readable"`
	Reason    string `json:"reason"`
	SampledAt int64  `json:"sampled_at"`
	// Interval is how often each account is checked now; Paused says none is, because memory is critically short.
	Interval string `json:"interval"`
	Paused   bool   `json:"paused"`
	// MaxConcurrency is the owner's setting, Slots what the pressure allows of it now, Backends how many browser
	// backends the accounts use. Each backend checks one account at a time, so AtOnce, the smaller of the two, is how
	// many are really checked at once.
	MaxConcurrency int `json:"max_concurrency"`
	Slots          int `json:"slots"`
	Backends       int `json:"backends"`
	AtOnce         int `json:"at_once"`
	// Running and Queued are background checks, Others the owner's own browser operations running now, which are never
	// held back. They count every space's.
	Running int `json:"running"`
	Queued  int `json:"queued"`
	Others  int `json:"others"`
	// LastAt and NextAt are the latest refresh and the next one planned of the space's accounts here.
	LastAt   int64            `json:"last_at"`
	NextAt   int64            `json:"next_at"`
	Accounts []AccountRefresh `json:"accounts"`
}

// AccountRefresh is one account's background checks. State is "scheduled", "queued" or "running". WaitingFor says what
// holds it back: "memory", "turn" (another check, or the pause between two), "approval" (a card or a live
// conversation is on its page), "open" (the owner has the page open) or "sending". NextAt is 0 while something does.
type AccountRefresh struct {
	AccountID  string `json:"account_id"`
	State      string `json:"state"`
	WaitingFor string `json:"waiting_for,omitempty"`
	LastAt     int64  `json:"last_at"`
	NextAt     int64  `json:"next_at"`
}

// SyncSettings is the background sync policy: BrowserPollInterval is how often browser-backed accounts are synced
// ("off", "1m", "5m", "15m", "30m", "60m"); LazySessionSync whether opening a session refreshes it in the background.
// In club.settings.set either may be left out to keep it; a change applies live, until the shell restarts.
type SyncSettings struct {
	BrowserPollInterval string `json:"browser_poll_interval,omitempty"`
	LazySessionSync     *bool  `json:"lazy_session_sync,omitempty"`
}

// SettingsParams are club.settings.set's: at least one of BrowserIdentity and Sync.
type SettingsParams struct {
	BrowserTabIdle  *string          `json:"browser_tab_idle,omitempty"`
	BrowserRefresh  *BrowserRefresh  `json:"browser_refresh,omitempty"`
	BrowserIdentity *BrowserIdentity `json:"browser_identity"`
	Sync            *SyncSettings    `json:"sync,omitempty"`
}

// OutboxParams address one send (club.outbox.dismiss).
type OutboxParams struct {
	SessionKey string `json:"session_key"`
	ClientID   string `json:"client_id"`
}

// ImportParams are club.import's: the path of an import bundle on club's machine, the providers to take (all when
// empty) and whether to only check the bundle.
type ImportParams struct {
	Path          string   `json:"path"`
	OnlyProviders []string `json:"only_providers,omitempty"`
	DryRun        bool     `json:"dry_run,omitempty"`
}

// ImportedAccount is what club.import checked for one account.
type ImportedAccount struct {
	AccountID       string `json:"accountId"`
	Provider        string `json:"provider"`
	DisplayName     string `json:"displayName,omitempty"`
	Verified        bool   `json:"verified"`
	Sessions        int    `json:"sessions"`
	Messages        int    `json:"messages"`
	LatestMessageMs int64  `json:"latestMessageMs"`
	// Error is why Verified is false: a provider code, NO_CREDENTIAL, ACCOUNT_MISMATCH or REMOVED.
	Error string `json:"error,omitempty"`
	// HasCredential says whether the bundle carries the account's credential.
	HasCredential bool `json:"hasCredential,omitempty"`
}

// SkippedAccount is an account of a bundle that was not imported, with its sessions, messages and credential.
type SkippedAccount struct {
	AccountID   string `json:"accountId"`
	Provider    string `json:"provider"`
	DisplayName string `json:"displayName,omitempty"`
	// Reason is PROVIDER_UNSUPPORTED (this build cannot reach the provider, e.g. a browser one) or NOT_SELECTED.
	Reason string `json:"reason"`
}

// ImportResult is club.import's answer. A dry run's counts are the bundle's and nothing is verified.
type ImportResult struct {
	Accounts []ImportedAccount `json:"accounts"`
	Skipped  []SkippedAccount  `json:"skipped"`
	DryRun   bool              `json:"dryRun,omitempty"`
}
