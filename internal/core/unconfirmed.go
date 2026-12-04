package core

import (
	"context"
	"strings"
	"unicode"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// UnconfirmedSettleAfterMs is how old an unconfirmed send must be before a write to its session settles it without
// proof: past every follow-up check (DefaultFollowUps end at 45 s), so the provider had its chance to show it.
const UnconfirmedSettleAfterMs = 2 * 60_000

// CodeUnconfirmedSettled is the error code an old unconfirmed send is closed with when a fresh read of its session
// does not show it: it is never sent again, and it no longer holds back new messages.
const CodeUnconfirmedSettled = "UNCONFIRMED_SETTLED"

// settleScan is how many of the session's latest stored messages are searched for a send's echo.
const settleScan = 200

// SettleResult is what SettleUnconfirmed did with a session's unconfirmed sends.
type SettleResult struct {
	Confirmed int // shown in the session (or confirmed by the provider): now sent
	Settled   int // old and not shown: closed as CodeUnconfirmedSettled
	// Blocking is the unconfirmed send still holding back a new message (young, or the same text as the new one),
	// when Remaining is true.
	Blocking  store.Outbox
	Remaining bool
}

// SettleUnconfirmed reconciles sessionKey's unconfirmed sends before a new write to it, so an old unconfirmed send
// no longer blocks the session for good: it syncs the session now (high priority), asks a SendConfirmer, then looks
// for each send in the session's user messages (text compared with whitespace folded, any time after the send).
// A send found is marked sent; one still not found that is older than UnconfirmedSettleAfterMs is closed as failed
// with CodeUnconfirmedSettled (never sent again). A send with the same text as next (the message about to go) is
// never settled unseen: that would be the duplicate the guard is for. A failed sync is not fatal: the stored
// messages are still searched, and only old sends are settled.
func (s *Space) SettleUnconfirmed(ctx context.Context, sessionKey, next string) (SettleResult, error) {
	var res SettleResult
	rows, err := s.unconfirmedRows(ctx, sessionKey)
	if err != nil || len(rows) == 0 {
		return res, err
	}
	sess, ok, err := s.store.Session(ctx, sessionKey)
	if err != nil {
		return res, err
	}
	if !ok {
		return SettleResult{Blocking: rows[0], Remaining: true}, nil
	}
	_, _ = s.syncAccount(ctx, sess.AccountID, sessionKey, false, true)
	adapter, _ := s.club.opts.Registry.Get(sess.Provider)
	if _, isConfirmer := provider.As[provider.SendConfirmer](adapter, provider.CapConfirmSend); isConfirmer {
		for _, r := range rows {
			s.confirm(ctx, r.ClientID, sess)
		}
	}
	shown, err := s.userTexts(ctx, sessionKey)
	if err != nil {
		return res, err
	}
	now := s.now()
	changed := false
	rows, err = s.unconfirmedRows(ctx, sessionKey)
	if err != nil {
		return res, err
	}
	for _, r := range rows {
		text := foldSpace(r.Text)
		switch {
		case text != "" && shownAfter(shown, text, r.CreatedAt-60_000):
			if ok, _ := s.store.ConfirmOutbox(ctx, r.ClientID, protocol.LocalSent, "", now); ok {
				res.Confirmed++
				changed = true
			}
		case now-r.CreatedAt >= UnconfirmedSettleAfterMs && (next == "" || foldSpace(next) != text):
			if ok, _ := s.store.ConfirmOutbox(ctx, r.ClientID, protocol.LocalFailed, CodeUnconfirmedSettled, now); ok {
				res.Settled++
				changed = true
				r.Status, r.LastError, r.UpdatedAt = protocol.LocalFailed, CodeUnconfirmedSettled, now
				s.sendFailed(r)
			}
		default:
			if !res.Remaining {
				res.Blocking, res.Remaining = r, true
			}
		}
	}
	if changed {
		s.notify([]string{sessionKey})
	}
	if res.Settled > 0 || res.Confirmed > 0 {
		s.log().Warn("unconfirmed sends settled", "space", s.name, "session", sessionKey,
			"confirmed", res.Confirmed, "settled", res.Settled, "remaining", res.Remaining)
	}
	return res, nil
}

func (s *Space) unconfirmedRows(ctx context.Context, sessionKey string) ([]store.Outbox, error) {
	all, err := s.store.LocalMessages(ctx, sessionKey, s.now()-localEchoWindowMs)
	if err != nil {
		return nil, err
	}
	var out []store.Outbox
	for _, r := range all {
		if r.Status == protocol.LocalUnconfirmed {
			out = append(out, r)
		}
	}
	return out, nil
}

type shownText struct {
	at   int64
	text string
}

func (s *Space) userTexts(ctx context.Context, sessionKey string) ([]shownText, error) {
	msgs, _, err := s.store.Messages(ctx, sessionKey, settleScan, nil)
	if err != nil {
		return nil, err
	}
	out := make([]shownText, 0, len(msgs))
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		if t := foldSpace(store.BlocksText(m.Blocks)); t != "" {
			out = append(out, shownText{at: m.CreateTimeMs, text: t})
		}
	}
	return out, nil
}

// shownAfter reports whether text is among the user messages recorded at or after since. A page that drops a
// trailing part of a long message (or adds a prefix such as an attachment name) still counts when one contains the
// other and the shorter is at least 16 characters.
func shownAfter(shown []shownText, text string, since int64) bool {
	for _, m := range shown {
		if m.at < since {
			continue
		}
		if m.text == text {
			return true
		}
		a, b := m.text, text
		if len([]rune(a)) > len([]rune(b)) {
			a, b = b, a
		}
		if len([]rune(a)) >= 16 && strings.Contains(b, a) {
			return true
		}
	}
	return false
}

// foldSpace trims s and folds every run of white space (newlines included) into one space.
func foldSpace(s string) string {
	return strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
}

// Now is the space's clock in Unix milliseconds.
func (s *Space) Now() int64 { return s.now() }
