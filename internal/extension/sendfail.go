package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/store"
)

// A failed send, told at once: a send can fail after whoever sent it had its answer (a send recovered after a
// restart, an unconfirmed send the provider or a later check found not delivered), and then nobody sees it fail but
// the chat. The conversation that handed the session work (waitWatch's origins) is woken with an assistant.event;
// without one (or when it is gone, or events are not granted) the phone gets an alert. A send that failed in the
// call that made it is not told here: that call's answer says so.

// sendFailedEventKeyPrefix starts the assistant.event key of a failed send (one per send).
const sendFailedEventKeyPrefix = "ensemble.send_failed:"

// sendFailed tells of row, a send of space that failed with nobody waiting for its answer, in the background until
// ctx ends. It does not block.
func (w *waitWatch) sendFailed(ctx context.Context, space string, row store.Outbox) {
	if w == nil {
		return
	}
	go func() {
		for try := 0; try < waitTries; try++ {
			if ok, giveUp := w.tellSendFailed(ctx, space, row); ok || giveUp {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(waitRetry):
			}
		}
	}()
}

// tellSendFailed tells of a failed send once.
func (w *waitWatch) tellSendFailed(ctx context.Context, spaceName string, row store.Outbox) (ok, giveUp bool) {
	card := sentFailedCard{ClientID: row.ClientID, SessionKey: row.SessionKey, AccountID: row.AccountID, Code: row.LastError,
		AtMs: row.CreatedAt}
	if space, err := w.club.Space(ctx, spaceName); err == nil {
		if s, found, err := space.Session(ctx, row.SessionKey); err == nil && found {
			card.Title, card.Provider = s.Title, s.Provider
		}
	}
	var org waitOrigin
	w.mu.Lock()
	if o := w.st.Origins[row.SessionKey]; o != nil {
		org = *o
	}
	w.mu.Unlock()
	label := providerName("zh", card.Provider)
	sum := sha256.Sum256([]byte(row.ClientID))
	alert := notification{ID: "ensemble-send-failed-" + hex.EncodeToString(sum[:8]), Title: label + " 有条消息没发出去",
		Body: "发给 " + label + " 的一条消息没有送达，不会自动重发。打开 Persona 看看要不要重发。", Level: "time-sensitive"}
	return w.deliver(ctx, org, sendFailedEvent(org, card, row.Text), alert, "failed send", row.SessionKey)
}

// sentFailedCard is what is told about a failed send, besides the beginning of its text.
type sentFailedCard struct {
	ClientID   string `json:"client_id"`
	SessionKey string `json:"session_key"`
	Title      string `json:"title,omitempty"`
	Provider   string `json:"provider,omitempty"`
	AccountID  string `json:"account_id"`
	Code       string `json:"local_error,omitempty"`
	AtMs       int64  `json:"sent_at_ms"`
}

// sendFailedEvent is the assistant.event of a failed send, to the conversation in org.
func sendFailedEvent(org waitOrigin, card sentFailedCard, text string) wire.AssistantEventParams {
	label := providerName("zh", card.Provider)
	title := clipRunes(label+" 会话「"+orText(strings.TrimSpace(card.Title), card.SessionKey)+"」有条消息没发出去", 200)
	at := time.UnixMilli(card.AtMs).UTC().Format(time.RFC3339)
	body := "派给它的一条消息（" + at + " 发出）没有送达。" + core.SendFailedNotice(card.Code) +
		"\n消息开头：「" + clipRunes(strings.TrimSpace(text), 120) + "」\nlocal_status=failed，session_key=" + card.SessionKey + "，client_id=" + card.ClientID
	hint := "告诉用户这条消息没有发出去，由用户决定是否重发；不要自己重发。用户要重发时再用 club_agent_send 发一次。"
	key := sendFailedEventKeyPrefix + card.ClientID
	if len([]rune(key)) > 128 {
		sum := sha256.Sum256([]byte(card.ClientID))
		key = sendFailedEventKeyPrefix + hex.EncodeToString(sum[:16])
	}
	return wire.AssistantEventParams{Key: key, Severity: wire.AssistantEventSeverityWarning, Title: title,
		Body: clipRunes(body, 4000), ActionHint: clipRunes(hint, 500), State: "failed",
		ConversationID: wire.AssistantConversationID(org.ConversationID)}
}
