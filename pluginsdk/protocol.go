// Package pluginsdk is the Ensemble agent plugin protocol and a small server for writing a plugin in Go.
//
// An out-of-process plugin is a separate program that connects one more agent source (a service, a bot, a local
// agent) to Ensemble without changing Ensemble's code. Ensemble starts the program, and the two speak JSON-RPC 2.0
// over the program's stdin and stdout, one JSON object per line (newline-delimited, UTF-8, at most MaxFrameBytes a
// line). The program's stderr is its log.
//
// The first call is always "initialize", where the two agree on a protocol version and the plugin says who it is and
// which optional capabilities it has. Every later call carries the one credential of the account it is about; a
// plugin never sees another account's credential, never gets a credential of an account paired with another
// provider, and has no way to call Ensemble: whether a write (send, start, interrupt) may happen at all, and whether
// the owner must confirm it first, is decided by Ensemble before the plugin is called.
//
// docs/plugins.md is the full description; examples/plugins/echo-agent is a complete plugin.
package pluginsdk

import (
	"encoding/json"
	"fmt"
	"time"
)

// Protocol versions. A host and a plugin each say the versions they speak; they use the highest one both speak.
const (
	// ProtocolVersion is the newest protocol version this package speaks.
	ProtocolVersion = 1
	// MinProtocolVersion is the oldest.
	MinProtocolVersion = 1
)

// ProtocolName is the manifest's "protocol" value.
const ProtocolName = "ensemble-plugin"

// MaxFrameBytes is the most one line (one JSON-RPC message) may hold, either way.
const MaxFrameBytes = 4 << 20

// Methods the host calls. A plugin answers the ones it has; any other gets the JSON-RPC "method not found" error.
const (
	MethodInitialize        = "initialize"         // InitializeParams → InitializeResult
	MethodShutdown          = "shutdown"           // no params → {} (the host then closes stdin)
	MethodVerify            = "verify"             // CredentialParams → Account
	MethodListSessions      = "list_sessions"      // CredentialParams → SessionsResult
	MethodListMessages      = "list_messages"      // ListMessagesParams → MessagesResult
	MethodSend              = "send"               // SendParams → SendResult
	MethodReadQuota         = "read_quota"         // CredentialParams → QuotaResult                     (quota)
	MethodConfirmSend       = "confirm_send"       // ConfirmSendParams → Confirmation                   (confirm_send)
	MethodLiveState         = "live_state"         // SessionParams → LiveState                          (live_state)
	MethodTurnState         = "turn_state"         // SessionParams → TurnState                          (turn_state)
	MethodInterrupt         = "interrupt"          // SessionParams → {}                                 (interrupt)
	MethodStartSession      = "start_session"      // StartParams → StartResult                          (start)
	MethodListModels        = "list_models"        // CredentialParams → ModelCatalog                    (models)
	MethodRefreshCredential = "refresh_credential" // CredentialParams → RefreshResult                   (credential_refresh)
)

// Notifications. The host may send "$/cancel" ({"id": <request id>}) when it stops waiting for a request; the plugin
// should stop working on it. The plugin may send "log" (LogParams), which the host writes to its own log. The host
// sends nothing else unasked, and answers any request from the plugin with "method not found".
const (
	NotifyCancel = "$/cancel"
	NotifyLog    = "log"
)

// Capabilities a plugin may declare, by their stable names (the same as Ensemble's internal/provider names). Each one
// says the plugin answers the method(s) next to it. Ensemble ignores a capability name it does not know, and refuses a
// plugin the capabilities only a provider built into Ensemble may have (browser driving, machine binding, the
// credential store, repository grants, in-page confirmation cards, …): see docs/plugins.md.
const (
	CapQuota             = "quota"              // read_quota
	CapConfirmSend       = "confirm_send"       // confirm_send
	CapLiveState         = "live_state"         // live_state
	CapTurnState         = "turn_state"         // turn_state
	CapInterrupt         = "interrupt"          // interrupt
	CapStart             = "start"              // start_session (with StartParams.Model when it also has models)
	CapModels            = "models"             // list_models
	CapHistory           = "history"            // send carries SendParams.History: the plugin keeps no transcript
	CapCredentialRefresh = "credential_refresh" // refresh_credential
)

// PluginCapabilities are every capability a plugin may have, in a stable order.
var PluginCapabilities = []string{CapQuota, CapConfirmSend, CapLiveState, CapTurnState, CapInterrupt, CapStart,
	CapModels, CapHistory, CapCredentialRefresh}

// Manifest is a plugin's plugin.json, in its own directory.
type Manifest struct {
	// Protocol is ProtocolName.
	Protocol string `json:"protocol"`
	// Name is the provider name the plugin answers as: lower-case letters, digits and underscores, 2 to 32, starting
	// with a letter, and not the name of a provider built into Ensemble. It must match InitializeResult.Name.
	Name string `json:"name"`
	// Command is the program, relative to the manifest's directory (or absolute); Args are its arguments.
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	// Disabled leaves the plugin out without removing it.
	Disabled bool `json:"disabled,omitempty"`
}

// InitializeParams is what the host says first.
type InitializeParams struct {
	// ProtocolVersions are the versions the host speaks, oldest first.
	ProtocolVersions []int  `json:"protocol_versions"`
	Host             string `json:"host"`         // "ensemble"
	HostVersion      string `json:"host_version"` // Ensemble's version
}

// InitializeResult is the plugin's answer.
type InitializeResult struct {
	// ProtocolVersion is the version chosen: one of InitializeParams.ProtocolVersions.
	ProtocolVersion int `json:"protocol_version"`
	// Name is the provider's name (Manifest.Name); Label is how the owner sees it ("Echo Agent").
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	// Version is the plugin's own version.
	Version string `json:"version,omitempty"`
	// Capabilities are the optional capabilities it has (Cap*).
	Capabilities []string `json:"capabilities"`
	// CredentialHint tells the owner what to paste when pairing an account ("an API key from …"); optional.
	CredentialHint string `json:"credential_hint,omitempty"`
}

// CredentialParams is a call about one account.
type CredentialParams struct {
	Credential string `json:"credential"`
}

// SessionRef addresses a session: its id and the plugin's own ids kept with it (never secrets).
type SessionRef struct {
	ExternalID string            `json:"external_id"`
	Ref        map[string]string `json:"ref,omitempty"`
}

// SessionParams is a call about one session of one account.
type SessionParams struct {
	Credential string     `json:"credential"`
	Session    SessionRef `json:"session"`
}

// Quota is one dimension of an account's allowance.
type Quota struct {
	Kind      string  `json:"kind"` // tokens | requests | credits | window
	Limit     float64 `json:"limit,omitempty"`
	Remaining float64 `json:"remaining,omitempty"`
	ResetsAt  int64   `json:"resets_at,omitempty"` // Unix ms
	Window    string  `json:"window,omitempty"`    // minute | 5h | day | week | month
	Exhausted bool    `json:"exhausted,omitempty"`
}

// Account is who a credential belongs to.
type Account struct {
	// ExternalAccountID is the account's stable id at the service (required).
	ExternalAccountID string `json:"external_account_id"`
	// Alias is who the account is, without the service's name (a person's name or e-mail, a bot's name).
	Alias string  `json:"alias,omitempty"`
	Quota []Quota `json:"quota,omitempty"`
}

// Session kinds.
const (
	KindMain = "main"
	KindSide = "side"
	KindTask = "task"
)

// Session is a session as the plugin lists it.
type Session struct {
	ExternalID       string `json:"external_id"`
	Title            string `json:"title"`
	Kind             string `json:"kind,omitempty"` // main (default) | side | task
	ParentExternalID string `json:"parent_external_id,omitempty"`
	// LastActivityMs is the session's last activity as the service records it (Unix ms), 0 when it does not say;
	// never the time of the read.
	LastActivityMs int64 `json:"last_activity_ms,omitempty"`
	CanSend        bool  `json:"can_send"`
	// AvatarURL is an https URL, or a data:image/… URL of at most 256 KiB; anything else is dropped.
	AvatarURL string            `json:"avatar_url,omitempty"`
	Ref       map[string]string `json:"ref,omitempty"`
}

// SessionsResult is list_sessions's answer.
type SessionsResult struct {
	Sessions []Session `json:"sessions"`
}

// ListMessagesParams is list_messages's request; Limit is the most recent messages wanted (0: the plugin's own
// default).
type ListMessagesParams struct {
	Credential string     `json:"credential"`
	Session    SessionRef `json:"session"`
	Limit      int        `json:"limit,omitempty"`
}

// Roles.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
	RoleSystem    = "system"
)

// Block is one part of a message. Type is one of text, tool-call, tool-result, status, attachment, error; any other
// becomes a text block of its Text.
type Block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text,omitempty"`
	Name    string          `json:"name,omitempty"`
	Status  string          `json:"status,omitempty"`
	Summary string          `json:"summary,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	URL     string          `json:"url,omitempty"` // https only
}

// TextBlock is a text block.
func TextBlock(text string) Block { return Block{Type: "text", Text: text} }

// Message is a message as the plugin gives it.
type Message struct {
	ExternalID   string  `json:"external_id"`
	Role         string  `json:"role"`
	Blocks       []Block `json:"blocks"`
	CreateTimeMs int64   `json:"create_time_ms,omitempty"` // 0: the host keeps its first-seen time
	Position     int64   `json:"position,omitempty"`       // the service's own order, when it has one
}

// MessagesResult is list_messages's answer, oldest first.
type MessagesResult struct {
	Messages []Message `json:"messages"`
}

// Turn is one stored turn, carried in SendParams.History for a plugin with the history capability.
type Turn struct {
	Role string `json:"role"` // user | assistant
	Text string `json:"text"`
}

// SendParams is one message to send. ClientID is the host's idempotency key: the same ClientID is the same message,
// and a plugin that can pass it on to its service should. Model is the model to select first ("" keeps the current
// one); a plugin that cannot select it refuses with MODEL_UNAVAILABLE rather than sending with another.
type SendParams struct {
	Credential string     `json:"credential"`
	Session    SessionRef `json:"session"`
	ClientID   string     `json:"client_id"`
	Text       string     `json:"text"`
	Model      string     `json:"model,omitempty"`
	History    []Turn     `json:"history,omitempty"`
}

// Send statuses.
const (
	// StatusSent: the service accepted it.
	StatusSent = "sent"
	// StatusUnconfirmed: whether the service accepted it is not known. The host never sends it again on its own.
	StatusUnconfirmed = "unconfirmed"
)

// SendResult is a send that did not fail outright.
type SendResult struct {
	Status     string    `json:"status"`                // sent | unconfirmed
	ExternalID string    `json:"external_id,omitempty"` // the message's id at the service
	Messages   []Message `json:"messages,omitempty"`    // messages answered in the same call
	Error      string    `json:"error,omitempty"`       // why it is unconfirmed (a code safe to show)
	Quota      []Quota   `json:"quota,omitempty"`
	Model      string    `json:"model,omitempty"`
}

// QuotaResult is read_quota's answer.
type QuotaResult struct {
	Quota []Quota `json:"quota"`
}

// ConfirmSendParams asks, read-only, whether an unconfirmed send arrived.
type ConfirmSendParams struct {
	Credential string     `json:"credential"`
	Session    SessionRef `json:"session"`
	ClientID   string     `json:"client_id"`
}

// Confirmation statuses.
const (
	ConfirmSent    = "sent"
	ConfirmFailed  = "failed"
	ConfirmUnknown = "unknown"
)

// Confirmation is confirm_send's answer.
type Confirmation struct {
	Status string `json:"status"` // sent | failed | unknown
	Error  string `json:"error,omitempty"`
}

// LiveState is live_state's answer.
type LiveState struct {
	Running   bool `json:"running"`
	Composing bool `json:"composing,omitempty"`
}

// TurnState is turn_state's answer.
type TurnState struct {
	Running        bool   `json:"running"`
	Composing      bool   `json:"composing,omitempty"`
	WaitingForUser bool   `json:"waiting_for_user,omitempty"`
	LastTurnError  string `json:"last_turn_error,omitempty"`
}

// StartParams opens a new session with its first message.
type StartParams struct {
	Credential string `json:"credential"`
	Title      string `json:"title,omitempty"`
	Text       string `json:"text"`
	Model      string `json:"model,omitempty"`
}

// StartResult is start_session's answer: the new session and its first send.
type StartResult struct {
	Session Session    `json:"session"`
	Result  SendResult `json:"result"`
}

// ModelOption is one model the account may use.
type ModelOption struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Current     bool   `json:"current,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

// ModelCatalog is list_models's answer.
type ModelCatalog struct {
	Current string        `json:"current,omitempty"`
	Models  []ModelOption `json:"models"`
}

// RefreshResult is refresh_credential's answer: the new credential, or "" when it cannot be refreshed.
type RefreshResult struct {
	Credential string `json:"credential"`
}

// LogParams is a "log" notification.
type LogParams struct {
	Level   string `json:"level"` // debug | info | warn | error
	Message string `json:"message"`
}

// JSON-RPC error codes.
const (
	// CodeRefused is the error a plugin answers when the service refused the call (nothing was accepted): its data
	// is an ErrorData with the reason's code. For send it means the message was not sent; any other error (a crash,
	// a timeout, a broken answer) leaves a send unconfirmed, and Ensemble never sends it again on its own.
	CodeRefused = -32001
	// The standard JSON-RPC codes.
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// Reason codes a plugin's refusal carries (ErrorData.Code). A plugin may use its own, upper-case
// (^[A-Z][A-Z0-9_]{1,63}$); these are the ones Ensemble acts on.
const (
	ReasonAuthFailed       = "AUTH_FAILED"       // the credential is wrong or expired: the account must be paired again
	ReasonRateLimited      = "RATE_LIMITED"      // try again later (RetryAfterMs)
	ReasonNotFound         = "NOT_FOUND"         // no such session
	ReasonUnavailable      = "UNAVAILABLE"       // the service or this operation is not available now
	ReasonBadResponse      = "BAD_RESPONSE"      // the service answered something the plugin could not read
	ReasonUpstreamError    = "UPSTREAM_ERROR"    // the service failed
	ReasonModelUnavailable = "MODEL_UNAVAILABLE" // the model asked for cannot be selected: nothing was sent
	ReasonReadOnly         = "READ_ONLY"         // the session takes no messages
)

// ErrorData is the data of a CodeRefused error.
type ErrorData struct {
	Code         string `json:"code"`
	HTTPStatus   int    `json:"http_status,omitempty"`
	Retryable    bool   `json:"retryable,omitempty"`
	RetryAfterMs int64  `json:"retry_after_ms,omitempty"`
}

// Error is a refusal: return it from a handler and the server answers CodeRefused with its ErrorData.
type Error struct {
	Code       string
	HTTPStatus int
	Retryable  bool
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.HTTPStatus != 0 {
		return fmt.Sprintf("refused: %s (HTTP %d)", e.Code, e.HTTPStatus)
	}
	return "refused: " + e.Code
}

// Refuse is a refusal with code.
func Refuse(code string) *Error { return &Error{Code: code} }
