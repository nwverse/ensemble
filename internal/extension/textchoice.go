package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// Choices an agent offers as the last lines of its reply (parseOptions: "A：…／B：…", or Muse's bare quick-reply
// lines, which its web page draws as plain text, not buttons) are a pending action too: kind choice, source
// reply_text. They are read like a page card (club_agent_read, club_agent_action_inspect) and resolved with
// club_agent_action_resolve decision option:N, which sends that option's text back into the chat as the owner's next
// message (the same outbox as every send; phone confirmation as for any resolve). Its fingerprint binds the session,
// the reply and its options, so a choice is never sent against a newer reply.

// textChoicePrefix marks a reply-text choice's fingerprint (page cards use gcf1_).
const textChoicePrefix = "tcf1_"

// sourceReplyText is a pending action read from the reply's text rather than the page.
const sourceReplyText = "reply_text"

// textChoiceScan is how many of the session's latest messages are looked at for the reply.
const textChoiceScan = 20

// textChoice is the choice the session's latest message offers, with each option's reply text; nil when the latest
// message is not the agent's or does not end in choices.
func textChoice(ctx context.Context, space *core.Space, sess protocol.Session) (*core.PendingActionSnapshot, []string) {
	msgs, _, err := space.Store().Messages(ctx, sess.SessionKey, textChoiceScan, nil)
	if err != nil {
		return nil, nil
	}
	var last *store.Message
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.TrimSpace(store.BlocksText(msgs[i].Blocks)) != "" {
			last = &msgs[i]
			break
		}
	}
	if last == nil || last.Role != protocol.RoleAssistant {
		return nil, nil
	}
	text := store.BlocksText(last.Blocks)
	opts := parseOptions(text)
	if len(opts) < 2 {
		return nil, nil
	}
	labels := make([]string, 0, len(opts))
	repliesOut := make([]string, 0, len(opts))
	for _, o := range opts {
		labels = append(labels, o.Label)
		repliesOut = append(repliesOut, o.Reply)
	}
	sum := sha256.Sum256([]byte("v1\x00" + sess.SessionKey + "\x00" + last.ExternalID + "\x00" + strings.Join(repliesOut, "\x00")))
	lead := leadLine(text, len(opts))
	summary := "选一个：" + strings.Join(labels, " / ")
	if lead != "" {
		summary = clip(lead, 60) + " — " + summary
	}
	return &core.PendingActionSnapshot{
		SessionKey:   sess.SessionKey,
		SessionTitle: sess.Title,
		Provider:     sess.Provider,
		Kind:         provider.ActionKindChoice,
		Title:        "回复末尾的选项",
		Prompt:       lead,
		Summary:      summary,
		Options:      labels,
		Fingerprint:  textChoicePrefix + hex.EncodeToString(sum[:16]),
		SafeEligible: false,
		SafeReason:   "non_command_action",
		Source:       sourceReplyText,
	}, repliesOut
}

// leadLine is the last non-empty line before the reply's final n non-empty lines (the question the choices answer).
func leadLine(text string, n int) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	seen := 0
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if seen < n {
			seen++
			continue
		}
		return l
	}
	return ""
}

// isTextChoice says fp is a reply-text choice's fingerprint.
func isTextChoice(fp string) bool { return strings.HasPrefix(strings.TrimSpace(fp), textChoicePrefix) }
