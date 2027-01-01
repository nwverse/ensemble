// Package provider is the seam between club's core and each agent service: an Adapter reads an account's sessions
// and messages and sends into them; optional capabilities are small interfaces an adapter may also implement.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
)

// RemoteAccount is what Verify learns about the account a credential belongs to.
type RemoteAccount struct {
	ExternalAccountID string
	// Alias is who the account is at the provider, without the provider's brand: a person's name or email, a bot's
	// or agent's name; "" when the provider says nothing better than its brand. Club adds the brand (names.Stored).
	Alias string
	// DisplayName is the older, whole name ("Muse · Wren"), for an adapter outside this repository that still
	// reports one; club reads its alias out of it (names.Split) when Alias is empty. Adapters here set Alias.
	DisplayName string
	// Quota is what the answer said about the account's allowance, when it says (as SendResult.Quota).
	Quota []QuotaReading
}

// SessionRef addresses a session at the provider: its id and the provider-specific ids kept with it (never secrets).
type SessionRef struct {
	ExternalID string
	Ref        map[string]string
}

// RemoteSession is a session as the provider lists it.
type RemoteSession struct {
	ExternalID       string
	Title            string
	Kind             string // protocol.KindMain, KindSide, KindTask
	ParentExternalID string
	// LastActivityMs is the session's last activity as the service itself records it, 0 when the list gives no
	// time. It must never be the time of the read: a list that has no time passes 0, and only the session's messages
	// (their own times, or the time a new one was first seen) and the owner's sends move its rank.
	LastActivityMs int64
	// ActivityApprox says LastActivityMs is only a coarse reading of a relative label ("2h", "今天", a day), which
	// moves with the clock while nothing happens. It then places a session the club sees for the first time and
	// tells a sync which sessions to read, but never raises the rank of a session the club already has.
	ActivityApprox bool
	CanSend        bool
	AvatarURL      string
	// AvatarPending says the session has a picture of its own that this read could not make (AvatarURL is then ""):
	// a ChatGPT Dot's, which only the signed-in page can fetch and scale, left for a later sync by the read's byte
	// budget or a failed fetch. The club keeps the picture it already has rather than dropping it to the product's icon.
	AvatarPending bool
	Ref           map[string]string
	// Unread is the service's own unread count for the session, as its app shows it (a Dot room's unread mark, a
	// Gemini task's unread badge, a Duet channel's unread count, a Grok Bot's unread count); UnreadKnown says the list
	// reported it at all. A service that marks a session unread without a count reports 1. A session whose unread
	// state the service does not keep, or that this read could not tell, leaves UnreadKnown false: never 0 for "don't
	// know", which would read as "read on the service".
	Unread      int
	UnreadKnown bool
}

// SessionRef is the session's address.
func (s RemoteSession) SessionRef() SessionRef {
	return SessionRef{ExternalID: s.ExternalID, Ref: s.Ref}
}

// RemoteMessage is a message as the provider gives it.
type RemoteMessage struct {
	// ReplyTo is the exact user turn answered by a complete provider response, if known.
	ReplyTo    string `json:"-"`
	ExternalID string
	Role       string
	Blocks     []protocol.Block
	// CreateTimeMs is 0 when the provider gives no time; the store keeps its first-seen time.
	CreateTimeMs int64
	// Position is the provider's own order within the session, when it has one.
	Position int64
}

// ListOptions bound ListMessages.
type ListOptions struct {
	Limit int
	// Known is what the caller already keeps in full, by ExternalID: the stored text's length in UTF-16 code units
	// (as protocol.Block.FullChars counts it) for messages none of whose blocks is flagged truncated. A provider that
	// reads long messages in extra requests may skip one already kept this long; others ignore it. nil knows nothing.
	// Only a StoredTextsWanter is told.
	Known map[string]int
	// Partial is the stored text of the messages the caller keeps only the beginning of (a block flagged truncated),
	// by ExternalID, so a provider can resume reading one from where the stored text ends; others ignore it.
	Partial map[string]string
	// Priority says the owner waits on this read (a session synced on demand, or one just sent to): a provider that
	// paces or cools its background reads lets it go first. Others ignore it.
	Priority bool
}

// RemoteTask is a background task a session started (a Claude Duet channel's task): its id, title, raw status and
// link, as far as the service says them.
type RemoteTask struct {
	ID     string `json:"id,omitempty"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
	URL    string `json:"url,omitempty"`
}

// TaskActive says whether a background task's raw status is one of a task still at work (queued or running).
func TaskActive(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "in_progress", "working", "busy", "active", "started", "starting", "queued", "pending", "executing", "processing":
		return true
	}
	return false
}

// RemotePage is one read of a session's messages.
type RemotePage struct {
	Messages []RemoteMessage
	// Status is the session's run status as this read of it found it (the provider's raw status, as a listed
	// session's Ref["status"] carries it, such as Gemini's "running", "waiting", "ready"); "" when the read does not
	// say. It lets a sync of one session settle a task's status without listing the whole account.
	Status string
	// Tasks are the background tasks the session started that this read found (Claude Duet's channel tasks), newest
	// first, each with its own raw status; nil when the read does not say. Status is "running" while one of them is.
	Tasks []RemoteTask
	// Raw are the provider's own responses, for replay and debugging; never shown to callers.
	Raw []any
}

// Outgoing is one message to send. ClientID is the caller's dedupe id; providers that take one pass it on.
// Model is the model to select before sending when explicitly asked or configured as the account's default; "" keeps
// the provider's/page's current model.
type Outgoing struct {
	ClientID string
	Text     string
	Model    string
}

// Turn is one stored turn handed to a provider that keeps no transcript (WantsHistory).
type Turn struct {
	Role string // user | assistant
	Text string
}

// SendContext is what the core adds to a send.
type SendContext struct {
	History []Turn
}

// SendStatus is how a send ended.
type SendStatus string

const (
	// Sent: the provider accepted it.
	Sent SendStatus = "sent"
	// Unconfirmed: whether the provider accepted it is unknown. The core never sends it again on its own.
	Unconfirmed SendStatus = "unconfirmed"
)

// SendResult is a send that did not fail outright.
type SendResult struct {
	Status SendStatus
	// ExternalID is the message's id at the provider, when it says.
	ExternalID string
	// Messages the provider answered with in the same call (a provider that answers synchronously).
	Messages []RemoteMessage
	// Error is why a send is unconfirmed (a code safe to show).
	Error string
	// Quota is what the provider's answer said about the account's allowance, when it says.
	Quota []QuotaReading
	// Model is the model actually selected for this send, when the provider reports it.
	Model string
}

// QuotaReading is one dimension of an account's allowance as a provider's answer reported it (Groq's rate limit
// headers, Grok Bot's usage status, Claude's /usage, ChatGPT's /wham/usage, etc.).
type QuotaReading struct {
	Kind      string // protocol.QuotaKindTokens, QuotaKindRequests, QuotaKindCredits, QuotaKindWindow
	Limit     float64
	Remaining float64
	// ResetsAt is when the window resets (Unix ms), 0 when not said.
	ResetsAt int64
	// Window names the window ("minute", "5h", "day", "week", "month"), when known.
	Window string
	// Exhausted marks a reading whose provider explicitly refuses further sends even when Remaining > 0.
	Exhausted bool
	// SourceNote identifies where the reading came from (e.g. endpoint or header group), optional.
	SourceNote string
}

// QuotaReader reads an account's current allowance from the provider, read-only (best-effort during sync).
type QuotaReader interface {
	ReadQuota(ctx context.Context, credential string) ([]QuotaReading, error)
}

// BoxState is the read-only run state of an agent's cloud sandbox or computer, when its service reports one
// without waking a sleeping environment.
type BoxState struct {
	State                string // running | starting | paused | stopped | unknown
	Image                string
	ImageUpdateAvailable bool
	SourceNote           string
	// TaskMode is whether the service's task / agent mode is enabled on the account (Gemini Spark), nil when not said.
	TaskMode *bool
	// InternetAccess is whether the remote computer is allowed outbound network access (Gemini W8adn), nil when not said.
	InternetAccess *bool
	// Running, Waiting, Ready count the remote computer's tasks by status when reported (Gemini MaZiqc).
	Running int
	Waiting int
	Ready   int
	// SettingsURL is the direct settings page for the remote computer (https://gemini.google.com/gemini-spark).
	SettingsURL string
	// SessionID, SessionTitle, SessionURL identify the kept or active remote computer session when known.
	SessionID    string
	SessionTitle string
	SessionURL   string
}

// BoxStater reads the current cloud sandbox state read-only without starting or waking it.
type BoxStater interface {
	BoxState(ctx context.Context, credential string) (BoxState, error)
}

// BoxStateSupporter lets an adapter that statically implements BoxStater (such as browser.Adapter) report whether its
// site actually supports BoxState.
type BoxStateSupporter interface {
	SupportsBoxState() bool
}

// ComputerRunResult is the outcome of running an owner-confirmed command in a provider's dedicated remote computer session.
type ComputerRunResult struct {
	Status     SendStatus
	SessionID  string
	SessionURL string
	TurnID     string
	Output     string
	ExitCode   int
	DurationMs int64
	Answered   bool
	Error      string
}

// ComputerRunner executes an owner-confirmed shell command in the provider's dedicated remote computer session without
// disturbing its main chat.
type ComputerRunner interface {
	SupportsComputer() bool
	RunComputer(ctx context.Context, credential, command string) (ComputerRunResult, error)
}

// Adapter is one provider. A call that returns an *Error was refused by the provider (nothing was accepted); any
// other error from Send leaves the send unconfirmed.
type Adapter interface {
	Name() string
	Connection() string // protocol.ConnectionServer or ConnectionBrowser
	Verify(ctx context.Context, credential string) (RemoteAccount, error)
	ListSessions(ctx context.Context, credential string) ([]RemoteSession, error)
	ListMessages(ctx context.Context, credential string, session SessionRef, opts ListOptions) (RemotePage, error)
	Send(ctx context.Context, credential string, session SessionRef, msg Outgoing, sc SendContext) (SendResult, error)
}

// ConfirmStatus is ConfirmSend's answer.
type ConfirmStatus string

const (
	ConfirmSent    ConfirmStatus = "sent"
	ConfirmFailed  ConfirmStatus = "failed"
	ConfirmUnknown ConfirmStatus = "unknown"
)

// Confirmation is what ConfirmSend learned.
type Confirmation struct {
	Status ConfirmStatus
	Error  string
}

// SendConfirmer asks, read-only, whether an unconfirmed send arrived. Unknown leaves it unconfirmed; nothing is ever
// sent again.
type SendConfirmer interface {
	ConfirmSend(ctx context.Context, credential string, session SessionRef, clientID string) (Confirmation, error)
}

// LiveState is whether the agent is working on a session right now.
type LiveState struct {
	Running   bool
	Composing bool
}

// LiveStater reports a session's live state.
type LiveStater interface {
	LiveState(ctx context.Context, credential string, session SessionRef) (LiveState, error)
}

// TurnState extends LiveState with turn settlement and error metadata for providers that report it.
type TurnState struct {
	Running        bool
	Composing      bool
	WaitingForUser bool
	LastTurnError  string
}

// TurnStater reports extended turn state for a session.
type TurnStater interface {
	TurnState(ctx context.Context, credential string, session SessionRef) (TurnState, error)
}

// ToolDef describes one native function-calling tool offered to a ToolCaller.
type ToolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// ToolCall is one tool invocation returned by a ToolCaller.
type ToolCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// ToolTurn is one message in a ToolCaller multi-step conversation.
type ToolTurn struct {
	Role       string // system | user | assistant | tool
	Content    string
	ToolCallID string
	ToolName   string
	ToolCalls  []ToolCall
}

// ToolStepResult is one inference step returned by a ToolCaller.
type ToolStepResult struct {
	Content   string
	ToolCalls []ToolCall
	Quota     []QuotaReading
}

// ToolCaller runs one inference step with native function-calling tool definitions.
type ToolCaller interface {
	CallTools(ctx context.Context, credential string, turns []ToolTurn, tools []ToolDef) (ToolStepResult, error)
}

// Interrupter stops the turn the agent is working on, keeping the session.
type Interrupter interface {
	Interrupt(ctx context.Context, credential string, session SessionRef) error
}

// SessionCreator opens a new session and sends its first message.
type SessionCreator interface {
	CreateSession(ctx context.Context, credential string, title, text string) (RemoteSession, SendResult, error)
}

// StartOptions are optional parameters for opening a new session.
type StartOptions struct {
	Title string
	// Model is the model to select before sending the first message; "" keeps the page's/provider's current model.
	Model string
	// Repo is the repository a cloud coding agent works in (owner/name or its GitHub URL) and Branch the branch it
	// starts from; "" keeps the page's default. Only a provider that StartsWithRepo takes them: the core refuses
	// them for any other, never starting the task somewhere else than asked.
	Repo   string
	Branch string
}

// StartRepoSupporter is a provider whose new sessions can be started in a chosen repository and branch
// (StartOptions.Repo / Branch): a cloud coding agent such as Claude Code on the web.
type StartRepoSupporter interface {
	StartsWithRepo() bool
}

// SupportsStartRepo says whether a starts sessions in the repository and branch asked for.
func SupportsStartRepo(a Adapter) bool {
	if _, ok := As[SessionCreatorWithOptions](a, CapStartOptions); !ok {
		return false
	}
	s, ok := a.(StartRepoSupporter)
	return ok && s.StartsWithRepo()
}

// SessionCreatorWithOptions is an optional extension of SessionCreator that honors StartOptions (such as Model).
type SessionCreatorWithOptions interface {
	SessionCreator
	CreateSessionWithOptions(ctx context.Context, credential string, text string, opts StartOptions) (RemoteSession, SendResult, error)
}

// ModelOption is one selectable model reported by a provider for an account.
type ModelOption struct {
	ID          string
	Name        string
	Description string
	Current     bool
	Disabled    bool
}

// ModelCatalog is the models a provider currently offers for an account, and which one is selected now.
type ModelCatalog struct {
	Current string
	Models  []ModelOption
}

// ModelLister reads the models currently available for an account (read-only).
type ModelLister interface {
	ListModels(ctx context.Context, credential string) (ModelCatalog, error)
}

// ModelSupporter lets an adapter that statically implements ModelLister (such as browser.Adapter) report whether its
// site actually supports model discovery and selection.
type ModelSupporter interface {
	SupportsModels() bool
}

// SupportsModels reports whether a can discover and select models.
func SupportsModels(a Adapter) bool {
	if _, ok := As[ModelLister](a, CapModels); !ok {
		return false
	}
	if ms, ok := a.(ModelSupporter); ok {
		return ms.SupportsModels()
	}
	return true
}

// Pending action kinds and decisions for in-page confirmation/permission cards (e.g. Gemini Tasks Run Command).
const (
	ActionKindRunCommand    = "run_command"
	ActionKindConfirmAction = "confirm_action"
	// ActionKindChoice: a card (or a reply) that offers choices as buttons; resolved with ActionDecisionOption.
	ActionKindChoice = "choice"

	ActionDecisionAllow = "allow"
	ActionDecisionDeny  = "deny"
	// ActionDecisionOption prefixes a choice's 1-based number: "option:2" picks a choice card's second option.
	ActionDecisionOption = "option:"
)

// ParseActionDecision normalizes decision: "allow", "deny", or "option:N" (N from 1 to max(options, 1)); ok is false
// for anything else. option is N for an option decision, else 0.
func ParseActionDecision(decision string) (norm string, option int, ok bool) {
	d := strings.ToLower(strings.TrimSpace(decision))
	switch d {
	case ActionDecisionAllow, ActionDecisionDeny:
		return d, 0, true
	}
	rest, found := strings.CutPrefix(d, ActionDecisionOption)
	if !found {
		return "", 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil || n < 1 || n > 20 {
		return "", 0, false
	}
	return ActionDecisionOption + strconv.Itoa(n), n, true
}

// PendingAction describes one in-page confirmation/permission card currently waiting for user action.
type PendingAction struct {
	SessionID  string
	Kind       string // ActionKindRunCommand | ActionKindConfirmAction
	Title      string
	Command    string
	Prompt     string
	Summary    string
	AllowLabel string
	DenyLabel  string
	// Options are a choice card's buttons, in order (ActionKindChoice only).
	Options     []string
	Fingerprint string
}

// ResolveActionResult is the outcome of clicking Allow or Don't allow on a pending in-page confirmation card.
type ResolveActionResult struct {
	Resolved           bool
	Decision           string // ActionDecisionAllow | ActionDecisionDeny
	Fingerprint        string
	CurrentFingerprint string
	Settled            bool
	Card               *PendingAction
}

// PendingActionHandler is an optional capability of a provider that can inspect and resolve in-page confirmation
// cards (such as Gemini Tasks Run Command Allow / Don't allow cards) with TOCTOU fingerprint verification.
type PendingActionHandler interface {
	SupportsPendingActions() bool
	ReadPendingAction(ctx context.Context, credential string, session SessionRef) (*PendingAction, error)
	ResolvePendingAction(ctx context.Context, credential string, session SessionRef, decision, expectedFingerprint string) (ResolveActionResult, error)
}

// SupportsPendingActions reports whether a can inspect and resolve in-page pending confirmation cards.
func SupportsPendingActions(a Adapter) bool {
	h, ok := As[PendingActionHandler](a, CapPendingActions)
	return ok && h.SupportsPendingActions()
}

// StartSupporter lets an adapter that statically implements SessionCreator (such as browser.Adapter, for every site
// it drives) report whether it can actually start a session; an adapter without it that implements SessionCreator
// can.
type StartSupporter interface {
	SupportsStart() bool
}

// StartTarget contains public identifiers for an owner to compare in the provider UI.
type StartTarget struct {
	Name, EnvironmentID, BuildID, Platform string
}

// StartChecker optionally checks a SessionCreator's configured target without starting it.
type StartChecker interface {
	CheckStart(ctx context.Context, credential string) (StartTarget, error)
}

// CanStart reports whether a can open a new session with its first message (SessionCreator, and SupportsStart when
// it tells).
func CanStart(a Adapter) bool {
	if _, ok := As[SessionCreator](a, CapStart); !ok {
		return false
	}
	if ss, ok := a.(StartSupporter); ok {
		return ss.SupportsStart()
	}
	return true
}

// HistoryWanter is a provider that keeps no transcript: the core passes the stored turns with each send and keeps
// what it answers.
type HistoryWanter interface {
	WantsHistory() bool
}

// HistoryNote tells the owner that a HistoryWanter's send carries the session's earlier messages.
const HistoryNote = "会连同这个会话最近的对话一起发给对方（直连接口不保存对话，每次都要带上）"

// OutgoingShower is a provider that hands its service something else than, or more than, the text of a send: the owner
// is shown what it really sends before allowing it.
type OutgoingShower interface {
	// ShowOutgoing is the text that goes out for text with model ("" when none is chosen), and what goes with it in
	// words ("" when nothing does). start says the text opens a new session.
	ShowOutgoing(text, model string, start bool) (sent, note string)
}

// StoredTextsWanter is a provider that reads long messages in extra requests and wants ListOptions.Known and
// ListOptions.Partial filled in; for the others the caller does not read the store for them.
type StoredTextsWanter interface {
	WantsStoredTexts() bool
}

// CredentialRefresher swaps a refused credential for a fresh one ("" when it cannot be refreshed). An error means
// the provider refused the refresh.
type CredentialRefresher interface {
	RefreshCredential(ctx context.Context, credential string) (string, error)
}

// CredentialPinner binds a credential to the account it was paired as when it does not yet say so; changed is
// false when nothing had to be done.
type CredentialPinner interface {
	PinCredential(credential, externalAccountID string) (pinned string, changed bool)
}

// WatchEvent is what a watch reports about a session.
type WatchEvent string

const (
	// WatchChanged: the session changed; read it now.
	WatchChanged WatchEvent = "changed"
	// WatchIdle: the agent stopped working on the session.
	WatchIdle WatchEvent = "idle"
)

// Watcher pushes, while a reply is awaited, that a session changed or went idle. Watch calls event for each until
// ctx ends, the provider closes the stream, or event returns false.
type Watcher interface {
	Watch(ctx context.Context, credential string, session SessionRef, event func(WatchEvent) bool) error
}

// LoginFlow is one sign-in in progress: the URL the user approves at, and the provider's own state (never shown).
type LoginFlow struct {
	URL   string
	State any
}

// DeviceLogin is a sign-in the user approves in their own browser while club polls for the credential.
type DeviceLogin interface {
	StartLogin() (LoginFlow, error)
	// PollLogin answers the credential once the user approved, "" while it is still pending.
	PollLogin(ctx context.Context, flow LoginFlow) (credential string, err error)
}

// Common error codes.
const (
	CodeAuthFailed  = "AUTH_FAILED"
	CodeRateLimited = "RATE_LIMITED"
	CodeNotFound    = "NOT_FOUND"
	CodeUnavailable = "UNAVAILABLE"
	CodeBadResponse = "BAD_RESPONSE"
)

// More codes the adapters use.
const (
	CodeNetworkError = "NETWORK_ERROR"
	// CodeBrowserBusy: the bound computer is reachable, but its browser channel or script execution was busy or timed
	// out before answering (distinct from the computer being offline or unreachable).
	CodeBrowserBusy   = "BROWSER_BUSY"
	CodeUpstreamError = "UPSTREAM_ERROR"
	CodeRequestFailed = "REQUEST_FAILED"
	// CodeHumanCheck: the site put a human verification (Google's "unusual traffic" page, a reCAPTCHA, Cloudflare's
	// "Verify you are human") in front of a browser-driven agent. Unlike a rate limit it does not pass by waiting: a
	// person has to solve it in that browser.
	CodeHumanCheck = "HUMAN_CHECK_REQUIRED"
	// CodeTaskMode: a new session was to be opened in the agent's task mode (Gemini's 任务 / Tasks, which runs on its
	// remote computer) and the page would not switch to it. Nothing was typed or sent, and it never falls back to a
	// plain chat in its place.
	CodeTaskMode = "TASK_MODE_UNAVAILABLE"
	// CodeModelUnavailable: a requested model (explicitly passed or configured as the account's default) is not
	// offered by this account or could not be selected in the page's model picker. Nothing was typed or sent, and it
	// never silently falls back to another model.
	CodeModelUnavailable = "MODEL_UNAVAILABLE"
	// CodeStartUnconfirmed: a new session's first message may have gone, but the new session could not be named.
	// Starting again could start it twice: the next sync shows it if it went.
	CodeStartUnconfirmed = "START_UNCONFIRMED"
	// CodeNoPendingAction: the session currently has no active pending confirmation card on the page.
	CodeNoPendingAction = "NO_PENDING_ACTION"
	// CodeFingerprintMismatch: the pending confirmation card on the page changed between read and resolve (TOCTOU guard).
	CodeFingerprintMismatch = "FINGERPRINT_MISMATCH"
	// CodeDriveAccess: the account is signed in, but its agent keeps its sessions in the account's Google Drive and the
	// owner has not allowed it Drive (Google AI Studio's "Allow Drive access"): nothing can be listed, read or sent until
	// the owner allows it in that browser. Like a sign-in, only the owner can do it; waiting does not.
	CodeDriveAccess = "DRIVE_ACCESS_REQUIRED"
)

// UnreadClearer clears the service's own unread mark of a session, as opening it in the service's app does (Gemini's
// unread_metadata update, a Dot room's read mark, a Duet channel's mark_read, a Grok Bot's client state): it never
// sends a message, never changes what the session holds and never reloads a page over and over. A session the service
// keeps no unread mark for answers nil.
type UnreadClearer interface {
	ClearUnread(ctx context.Context, credential string, session SessionRef) error
}

// UnreadSupporter lets an adapter that statically implements UnreadClearer (such as browser.Adapter, for every site
// it drives) say what its site actually does: whether its lists report the service's unread state
// (RemoteSession.UnreadKnown) and whether ClearUnread does anything there.
type UnreadSupporter interface {
	ReportsUnread() bool
	SupportsUnreadClear() bool
}

// ReadClearsUnread is an adapter whose ListMessages opens the session in the service's app (Muse's thread page), so
// reading a session in a sync already clears the service's own unread mark. A read mark that appears on the service
// after such a read may be the sync's own, not the owner's, so it is never taken as the owner reading it there.
type ReadClearsUnread interface {
	ReadingClearsUnread() bool
}

// CanClearUnread reports whether a can clear the service's own unread mark (UnreadClearer, and SupportsUnreadClear
// when it tells).
func CanClearUnread(a Adapter) bool {
	if _, ok := As[UnreadClearer](a, CapUnread); !ok {
		return false
	}
	if us, ok := a.(UnreadSupporter); ok {
		return us.SupportsUnreadClear()
	}
	return true
}

// ReportsUnread reports whether a's lists say the service's own unread state (UnreadSupporter.ReportsUnread; an
// adapter that does not tell is taken to report it when it can clear it).
func ReportsUnread(a Adapter) bool {
	if !Offers(a, CapUnread) {
		return false
	}
	if us, ok := a.(UnreadSupporter); ok {
		return us.ReportsUnread()
	}
	_, ok := a.(UnreadClearer)
	return ok
}

// ReadingClearsUnread reports whether a's ListMessages clears the service's own unread mark (ReadClearsUnread).
func ReadingClearsUnread(a Adapter) bool {
	r, ok := a.(ReadClearsUnread)
	return ok && r.ReadingClearsUnread()
}

// MachineBound is a provider that runs on one of the owner's computers (a browser-driven one): the computer a
// credential names, and the browser backend on it. Neither is a secret; "" when the credential names none.
type MachineBound interface {
	Machine(credential string) (machineID, backend string)
}

// BrowserOpener is an optional capability of a browser-backed provider that opens the service's page in the account's
// browser tab space on its bound computer and brings it to front so the user can complete a human check or sign-in via
// Live Screen.
type BrowserOpener interface {
	OpenForUser(ctx context.Context, credential string) error
}

// BrowserMachineLister is an optional capability of a browser-driven adapter: the computers its driver reaches
// (club.browser.machines).
type BrowserMachineLister interface {
	BrowserMachines(ctx context.Context) ([]protocol.BrowserMachine, error)
}

// ResidentTab describes an open browser tab slot held by a browser-backed Adapter that is currently idle and eligible
// for reclamation without losing profile cookies, origin localStorage, or in-flight work.
type ResidentTab struct {
	Closer     IdleTabCloser
	MachineID  string
	Backend    string
	Key        string
	LastUsed   time.Time
	IdleExpiry time.Time // non-zero when Idle policy is set: when this tab becomes idle-expired
	MaxKeep    int       // >0 when MaxResident caps concurrent warm tabs on (MachineID, Backend)
}

// IdleTabCloser is implemented by browser-backed Adapters that track open tab slots and can close idle or excess slots
// on demand under the computer's browser gate.
type IdleTabCloser interface {
	IdleTabs(now time.Time) []ResidentTab
	CloseIdleTab(ctx context.Context, key string) bool
}

// CredentialForgetter is an optional capability allowing an Adapter to drop cached in-memory metadata when an account
// is unpaired.
type CredentialForgetter interface {
	ForgetCredential(credential string)
}

// Error is a provider's refusal or failure. Code is safe to show and log; it never carries a credential or a
// message body.
type Error struct {
	Code       string
	HTTPStatus int
	Retryable  bool
	// RetryAfter is how long a rate-limited provider asked to wait (Retry-After), 0 when not said.
	RetryAfter time.Duration
	// ReadLimit says a rate limit only throttled a read (a list of conversations, a page), not the account: it says
	// nothing of the account's quota, so the club neither shows the account as exhausted nor holds its sends back.
	ReadLimit bool
	// Cause is a short, credential-free reason the adapter saw (a page's own words such as "no switch" or "picker
	// shows gpt-6"), for logs only: it never reaches an end user's copy and is never needed to act on Code.
	Cause string
}

// CauseOf is err's provider cause ("" when it has none).
func CauseOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Cause
	}
	return ""
}

func (e *Error) Error() string {
	if e.HTTPStatus != 0 {
		return fmt.Sprintf("provider: %s (HTTP %d)", e.Code, e.HTTPStatus)
	}
	return "provider: " + e.Code
}

// CodeOf is err's provider code, or "SYNC_FAILED" for an error that is not a provider's.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "SYNC_FAILED"
}

// IsRefusal says whether err is a provider's own refusal (an *Error).
func IsRefusal(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// EntrySiblings is an optional capability of an Adapter whose login is also other providers' entries with the same
// credential (one ChatGPT login is Dots, ChatGPT Work and ChatGPT chat). Siblings are those providers: once an account
// of this provider syncs, the club adds each sibling's account once, bound to the same credential, and never again
// after the owner removes one.
type EntrySiblings interface {
	Siblings() []string
}

// CloudInspector optionally extends LiveStater with a user-requested, read-only
// report. It conveys neither a desktop handle nor a machine credential.
type CloudInspector interface {
	InspectCloud(ctx context.Context, credential, agentID string) (CloudReport, error)
}

// CloudReport contains only public IDs, allow-listed states and summary data.
// Artifacts belong to the agent, even when their timestamps overlap this run.
type CloudReport struct {
	AgentID, AgentStatus, RunID, RunStatus string
	RunStartMs, RunUpdateMs                int64
	Artifacts                              *CloudArtifacts // nil when the list could not be verified
	PullRequest                            bool            // the agent has a pull request, possibly from an earlier run
	Proof                                  string          // one of Proof*, "" when the launch asked for no verification
}

// Outcomes of the end-to-end verification a launch asked for.
const (
	ProofReported    = "reported"    // finished launch run, fresh tagged media and the agent's own PASS, contents unchecked
	ProofRunning     = "running"     // not finished yet
	ProofFailed      = "failed"      // the agent reported FAIL
	ProofBlocked     = "blocked"     // the agent reported BLOCKED
	ProofMissing     = "missing"     // no tagged screenshot or video
	ProofStale       = "stale"       // only media from before the run
	ProofNoReport    = "no_report"   // media, but no closing verdict
	ProofOtherRun    = "other_run"   // the latest run is not the launched one
	ProofUnfinished  = "unfinished"  // error, cancelled or expired
	ProofUnavailable = "unavailable" // artifacts or run time could not be read
	ProofUntracked   = "untracked"   // the launched run is not known yet
)

type CloudArtifacts struct {
	Images, Videos, OlderMedia int
	LatestMediaMs              int64
}
