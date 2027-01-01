package provider

import (
	"context"
	"slices"
)

// Sources of a background task's delivery.
const (
	DeliveryChannel     = "channel"      // the conversation the task was started from
	DeliveryTasks       = "tasks"        // the service's list of the conversation's tasks
	DeliveryTaskSession = "task_session" // the task's own session at the service
)

// States of a DeliveryScan.
const (
	ScanComplete    = "complete"    // read to its end, or back to the dispatch
	ScanIncomplete  = "incomplete"  // a part was not read or not understood: what is not found may still be there
	ScanUnavailable = "unavailable" // refused, failed or gone
	ScanNotLinked   = "not_linked"  // no such source is known; that is not to say there is none
)

// DeliveryQuery names one background task and the owner's message that dispatched it.
type DeliveryQuery struct {
	TaskID     string
	DispatchID string
	// Allowed is asked before every script that runs in the service's page, which may take several requests; its error ends
	// the read. nil: always.
	Allowed func() error
}

// DeliveryText is a message's body exactly as the service holds it, whitespace and line endings included.
type DeliveryText struct {
	Source    string
	MessageID string
	SHA256    string
	Body      []byte
	// Shared says the message came when another task was, or may have been, at work too, and does not say whose it is.
	Shared bool
}

// DeliveryFile is a file the service lists on the task without a known way to download it.
type DeliveryFile struct {
	Source string `json:"source"`
	Name   string `json:"name"`
}

// DeliveryScan is how far one source was read. The reasons are words of ours, never the service's own text.
type DeliveryScan struct {
	Source  string   `json:"source"`
	State   string   `json:"state"`
	Reasons []string `json:"reasons,omitempty"` // why it was not read whole
}

// Lacks notes a reason why the source was not read whole, when there is one.
func (s *DeliveryScan) Lacks(is bool, reason string) {
	if !is || slices.Contains(s.Reasons, reason) {
		return
	}
	if s.State == ScanComplete {
		s.State = ScanIncomplete
	}
	s.Reasons = append(s.Reasons, reason)
}

// DeliveryRead is what a background task left behind since its dispatch. There is one only when the dispatch is proven to
// be the signed-in person's own message and the task what it started: anything else is an error.
type DeliveryRead struct {
	TaskStatus string // the service's own word; it says nothing about files
	From       DeliveryOrigin
	Texts      []DeliveryText
	Files      []DeliveryFile
	Scans      []DeliveryScan

	Pending    int    // messages listed but not downloaded
	PendingWhy string // "time", "rate_limited", "upstream" (the service failed) or "browser" (the browser did not answer)
}

// DeliveryOrigin is who read a delivery, and where: what RecheckDelivery asks about.
type DeliveryOrigin struct {
	Login   string // who the page was signed in as, as a digest
	Channel string // the conversation, by the service's own id
	Session string // the task's session, "" when none was read
	Empty   bool   // that session was read to its end and had no event at all
}

// DeliveryReader reads what a background task delivered, without loss and read-only: it sends nothing, asks for no
// permission and follows no address the service hands out.
type DeliveryReader interface {
	ReadsDeliveries() bool
	// ReadDelivery ends by ctx's deadline with what was read until then, the rest as Pending; before the task is proven to
	// be the dispatch's that is a refusal. A ctx that is cancelled is an error.
	ReadDelivery(ctx context.Context, credential string, session SessionRef, q DeliveryQuery) (DeliveryRead, error)
	// RecheckDelivery is nil when the same person is still signed in and may still read all the places a delivery came from.
	// It looks at one page of each. When ctx's deadline comes first it is DeliveryNoRecheck: nothing may be answered then.
	RecheckDelivery(ctx context.Context, credential string, session SessionRef, from DeliveryOrigin) error
}

// Why a delivery was refused (DeliveryRefused.Reason).
const (
	DeliveryNoDispatch    = "no_dispatch"         // the dispatch message is not in the conversation
	DeliveryNotDispatch   = "not_dispatch"        // that message is not a person's
	DeliveryNoAuthor      = "no_author"           // it does not say who sent it
	DeliveryOtherSender   = "other_sender"        // its sender's id is not the signed-in person's
	DeliveryNotLinked     = "not_linked"          // no receipt of the task since the dispatch
	DeliveryEarlierRound  = "earlier_round"       // the task's first receipt is older than the dispatch
	DeliveryOtherDispatch = "other_dispatch"      // the task's first receipt follows another message
	DeliveryUnconfirmed   = "unconfirmed"         // the conversation was not read to its beginning, or not twice
	DeliveryUnclearRow    = "unclear_row"         // a row that may be an earlier receipt has no author, or cannot be read
	DeliveryBadCursor     = "bad_cursor"          // the conversation's pages do not lead to its beginning
	DeliveryOrderUnclear  = "order_unclear"       // the rows' order and their times contradict each other
	DeliveryScanLimit     = "scan_limit"          // the dispatch is further back than a read goes
	DeliveryLoginChanged  = "login_changed"       // someone else is signed in than before
	DeliverySessionClosed = "session_closed"      // the task's session, read before, cannot be read any more
	DeliverySessionUnsure = "session_unconfirmed" // whether it can be was not to be found out
	DeliveryNoRecheck     = "recheck_time"        // the time was up before the last check was done
	DeliveryForbidden     = "forbidden"
	DeliveryGone          = "gone"
	DeliveryNotFound      = "not_found"
)

// DeliveryRefused is a delivery read refused for this task alone: the account itself is fine.
type DeliveryRefused struct{ Reason string }

func (e DeliveryRefused) Error() string { return "delivery refused: " + e.Reason }
