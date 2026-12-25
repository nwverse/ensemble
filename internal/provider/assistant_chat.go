package provider

import (
	"context"
	"time"
)

// AssistantChatter is a provider that holds Persona's assistant conversations on a path of their own, apart from
// SessionCreator: what it starts is bound to no repository and no saved environment. A provider whose ordinary start
// is a checked job (StartChecker) can be an assistant only through this, and a chat message never reaches that start.
type AssistantChatter interface {
	// NewChatID names a conversation before it exists, so that one whose start got no answer can be looked for.
	NewChatID() string
	// StartChat opens conversation id with its first message, in one request that is never repeated.
	// CodeStartUnconfirmed: it may exist; only LatestRun may be asked about it.
	StartChat(ctx context.Context, credential, id string, m ChatMessage) (ChatRun, error)
	// SendChat sends a further message, in one request that is never repeated. When no answer came it is looked for as
	// FindRun does. CodeSendUnconfirmed: it may have arrived.
	SendChat(ctx context.Context, credential, id string, sent ChatSent, m ChatMessage) (ChatRun, error)
	// FindRun looks for the run of a request that got no answer. It changes nothing. CodeSendUnconfirmed: there is none
	// that is surely this request's. The conversation's owner can start runs of it elsewhere, and those are not it.
	FindRun(ctx context.Context, credential, id string, sent ChatSent) (ChatRun, error)
	// LatestRun reads the conversation's newest run. It changes nothing.
	LatestRun(ctx context.Context, credential, id string) (ChatRun, error)
	// ReadRun reads one run. It changes nothing.
	ReadRun(ctx context.Context, credential, id, runID string) (ChatRun, error)
	// WatchRun follows a run until it ended, over lost connections too, and changes nothing. text gets everything written
	// so far, each time there is more.
	WatchRun(ctx context.Context, credential, id, runID string, text func(string)) (ChatRun, error)
	// CancelRun stops exactly this run. nil: it is no longer running.
	CancelRun(ctx context.Context, credential, id, runID string) error
}

// ChatMessage is one message of an assistant conversation.
type ChatMessage struct {
	Text   string
	Images []ChatImage
	Model  string // StartChat only; "" is the account's default
	// ReadOnly: Persona's plan mode.
	ReadOnly bool
}

// ChatImage is a picture as base64.
type ChatImage struct{ Mime, Data string }

// ChatRun is one turn at the service.
type ChatRun struct {
	ID     string
	Active bool
	// Failed says why a run that ended gave no proper answer: ChatRunError, ChatRunCancelled or ChatRunExpired.
	Failed string
	Text   string
	// SeenAt is the service's own time when LatestRun read it.
	SeenAt time.Time
}

// ChatSent is what is known of a request's run when the request got no answer. Its run is the first one after After, and
// began by Until, in the service's time. After "" is a request that opened the conversation: its run is the very first.
type ChatSent struct {
	After string
	Until time.Time
}

// Why a ChatRun failed.
const (
	ChatRunError     = "error"
	ChatRunCancelled = "cancelled"
	ChatRunExpired   = "expired"
)

// What an assistant conversation can be refused with, besides the common codes.
const (
	// CodeChatBusy: another run of this conversation is still going. Nothing was sent.
	CodeChatBusy = "CHAT_BUSY"
	// CodeChatGone: the conversation was archived or deleted at the service.
	CodeChatGone = "CHAT_GONE"
	// CodeSendUnconfirmed: a further message may have arrived, but nothing shows it.
	CodeSendUnconfirmed = "SEND_UNCONFIRMED"
	// CodePlanRequired: the account's plan does not include this.
	CodePlanRequired = "PLAN_REQUIRED"
	// CodeUsageLimit: the account's allowance or spend limit is used up.
	CodeUsageLimit = "USAGE_LIMIT"
	// CodeForbidden: the credential is good, but may not do this.
	CodeForbidden = "FORBIDDEN"
)
