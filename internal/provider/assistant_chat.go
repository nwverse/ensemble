package provider

import "context"

// AssistantChatter is a provider that holds Persona's assistant conversations on a path of their own, apart from
// SessionCreator: what it starts is bound to no repository and no saved environment. A provider whose ordinary start
// is a checked job (StartChecker) can be an assistant only through this, and a chat message never reaches that start.
type AssistantChatter interface {
	// NewChatID names a conversation before it exists, so that one whose start got no answer can be looked for.
	NewChatID() string
	// StartChat opens conversation id with its first message, in one request that is never repeated.
	// CodeStartUnconfirmed: it may exist, which ChatExists can tell, but not which run is the request's.
	StartChat(ctx context.Context, credential, id string, m ChatMessage) (ChatRun, error)
	// SendChat sends a further message, in one request that is never repeated. CodeSendUnconfirmed: it may have arrived,
	// and which run is its own cannot be known. The conversation's owner can start runs of it elsewhere, so none is ever
	// taken for it: not by order, not by time, not for being the only one.
	SendChat(ctx context.Context, credential, id string, m ChatMessage) (ChatRun, error)
	// ChatExists reads whether conversation id is there, nil when it is. That proves the conversation, as id was made for
	// one StartChat, and no run of it: it can be there without one, and its owner can have begun those it has.
	ChatExists(ctx context.Context, credential, id string) error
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
	// CodeSendUnconfirmed: a further message may have arrived, but which run is its own cannot be known.
	CodeSendUnconfirmed = "SEND_UNCONFIRMED"
	// CodePlanRequired: the account's plan does not include this.
	CodePlanRequired = "PLAN_REQUIRED"
	// CodeUsageLimit: the account's allowance or spend limit is used up.
	CodeUsageLimit = "USAGE_LIMIT"
	// CodeForbidden: the credential is good, but may not do this.
	CodeForbidden = "FORBIDDEN"
)
