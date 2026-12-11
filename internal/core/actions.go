package core

import (
	"context"
	"maps"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// PendingActionSnapshot is a read-only snapshot of an active in-page confirmation card together with its
// deterministic Go-side whitelist evaluation.
type PendingActionSnapshot struct {
	SessionKey   string `json:"session_key"`
	SessionTitle string `json:"session_title"`
	Provider     string `json:"provider"`
	Kind         string `json:"kind"`
	Title        string `json:"title,omitempty"`
	Command      string `json:"command,omitempty"`
	Prompt       string `json:"prompt,omitempty"`
	Summary      string `json:"summary"`
	AllowLabel   string `json:"allow_label,omitempty"`
	DenyLabel    string `json:"deny_label,omitempty"`
	// Options are a choice card's buttons in order: pick one with decision "option:N" (1-based).
	Options      []string `json:"options,omitempty"`
	Fingerprint  string   `json:"card_fingerprint"`
	SafeEligible bool     `json:"safe_eligible"`
	SafeReason   string   `json:"safe_reason"`
	// Source is where it was read: "" (or page) on the page, reply_text from the last lines of the agent's reply.
	Source string `json:"source,omitempty"`
	// AutoConfirmRedline is the red-line filter's verdict (EvaluateActionAutoConfirmRedline), only while the owner
	// switched on guarded auto-confirm for cards (ActionPolicy.AutoConfirm).
	AutoConfirmRedline *RedlineVerdict `json:"auto_confirm_redline,omitempty"`
	// AlwaysAllow is the always-allow state of the card, only while the owner switched on action_always_allow and an
	// always-allow lease covers the session.
	AlwaysAllow *AlwaysAllowState `json:"always_allow,omitempty"`
}

// AlwaysAllowState is a card's standing under the session's always-allow lease.
type AlwaysAllowState struct {
	LeaseID string `json:"lease_id"`
	Scope   string `json:"scope"`
	AlwaysAllowVerdict
}

// AlwaysAllowCardDigest is a short, single-line digest of a card for the audit: kind and command(s), truncated.
func AlwaysAllowCardDigest(kind, command, prompt string) string {
	body := strings.TrimSpace(command)
	if body == "" {
		body = strings.Join(ConfirmActionCommands(prompt), " ; ")
	}
	body = strings.Join(strings.Fields(body), " ")
	if r := []rune(body); len(r) > 160 {
		body = string(r[:160]) + "…"
	}
	return kind + ": " + body
}

// SupportsPendingActions reports whether providerName supports inspecting and resolving in-page confirmation cards.
func (s *Space) SupportsPendingActions(providerName string) bool {
	adapter, err := s.adapter(providerName)
	return err == nil && provider.SupportsPendingActions(adapter)
}

func (s *Space) pendingActionHandler(ctx context.Context, sessionKey string) (store.Session, store.Account, provider.Adapter, provider.PendingActionHandler, string, error) {
	sess, err := s.requireSession(ctx, strings.TrimSpace(sessionKey))
	if err != nil {
		return store.Session{}, store.Account{}, nil, nil, "", err
	}
	acct, err := s.requireAccount(ctx, sess.AccountID)
	if err != nil {
		return store.Session{}, store.Account{}, nil, nil, "", err
	}
	if acct.Status == protocol.AccountPaused {
		return store.Session{}, store.Account{}, nil, nil, "", protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
	}
	adapter, err := s.adapter(sess.Provider)
	if err != nil {
		return store.Session{}, store.Account{}, nil, nil, "", err
	}
	h, ok := provider.As[provider.PendingActionHandler](adapter, provider.CapPendingActions)
	if !ok || !h.SupportsPendingActions() {
		return store.Session{}, store.Account{}, nil, nil, "", protocol.Unsupported("this provider does not support in-page confirmation cards").
			Because(protocol.ReasonProviderUnavailable)
	}
	cred, found, err := s.vault.Get(ctx, acct.AccountID)
	if err != nil {
		return store.Session{}, store.Account{}, nil, nil, "", err
	}
	if !found {
		return store.Session{}, store.Account{}, nil, nil, "", protocol.Failure("NOT_PAIRED", "account has no credential")
	}
	return sess, acct, adapter, h, cred, nil
}

// ReadPendingAction inspects the live session page read-only for an active confirmation card (such as Gemini Tasks
// "Run Command" Allow / Don't allow), computes its deterministic Go-side whitelist verdict, and refreshes the session's
// cached pending action summary/fingerprint in the store. Returns nil, nil when no active confirmation card exists.
func (s *Space) ReadPendingAction(ctx context.Context, sessionKey string) (*PendingActionSnapshot, error) {
	sess, acct, adapter, h, cred, err := s.pendingActionHandler(ctx, sessionKey)
	if err != nil {
		return nil, err
	}
	ref := provider.SessionRef{ExternalID: sess.ExternalID, Ref: sess.Ref}
	card, err := callWithRefresh(ctx, s, acct.AccountID, adapter, cred, func(c string) (*provider.PendingAction, error) {
		var out *provider.PendingAction
		err := s.withBrowserOp(ctx, adapter, c, acct.AccountID, true, func() error {
			var rerr error
			out, rerr = h.ReadPendingAction(ctx, c, ref)
			return rerr
		})
		return out, err
	})
	if err != nil {
		code := provider.CodeOf(err)
		return nil, protocol.Failure(code, "read pending action failed: "+code).Because(code)
	}
	s.cachePendingAction(ctx, sess.SessionKey, card, "")
	if card == nil {
		return nil, nil
	}
	policy := s.club.ActionPolicy()
	verdict := EvaluateSafePendingActionWith(card, policy.SafeOptions())
	var redline *RedlineVerdict
	if policy.AutoConfirm {
		r := EvaluateActionAutoConfirmRedline(card.Kind, card.Command)
		redline = &r
	}
	var always *AlwaysAllowState
	if policy.AlwaysAllow {
		if l, ok, _ := s.ActiveAlwaysAllow(ctx, sess.AccountID, sess.SessionKey); ok {
			always = &AlwaysAllowState{LeaseID: l.LeaseID, Scope: l.Scope,
				AlwaysAllowVerdict: EvaluateAlwaysAllowCard(card.Kind, card.Title, card.Command, card.Prompt, card.Summary)}
		}
	}
	return &PendingActionSnapshot{
		SessionKey:         sess.SessionKey,
		SessionTitle:       sess.Title,
		Provider:           sess.Provider,
		Kind:               card.Kind,
		Title:              card.Title,
		Command:            card.Command,
		Prompt:             card.Prompt,
		Summary:            card.Summary,
		AllowLabel:         card.AllowLabel,
		DenyLabel:          card.DenyLabel,
		Options:            card.Options,
		Fingerprint:        card.Fingerprint,
		SafeEligible:       verdict.Eligible,
		SafeReason:         verdict.Reason,
		AutoConfirmRedline: redline,
		AlwaysAllow:        always,
	}, nil
}

// ResolvePendingAction clicks Allow or Don't allow on sessionKey's live confirmation card ONLY if its real-time
// fingerprint matches expectedFingerprint identically (anti-TOCTOU). On success it clears cached pending action
// metadata, updates the session's cached status, notifies subscribers, and schedules follow-up syncs.
func (s *Space) ResolvePendingAction(ctx context.Context, sessionKey, decision, expectedFingerprint string) (provider.ResolveActionResult, error) {
	decision, _, ok := provider.ParseActionDecision(decision)
	if !ok {
		return provider.ResolveActionResult{}, badInput("decision must be allow, deny or option:N")
	}
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	if expectedFingerprint == "" {
		return provider.ResolveActionResult{}, badInput("card_fingerprint is required")
	}
	sess, acct, adapter, h, cred, err := s.pendingActionHandler(ctx, sessionKey)
	if err != nil {
		return provider.ResolveActionResult{}, err
	}
	ref := provider.SessionRef{ExternalID: sess.ExternalID, Ref: sess.Ref}
	res, err := callWithRefresh(ctx, s, acct.AccountID, adapter, cred, func(c string) (provider.ResolveActionResult, error) {
		var out provider.ResolveActionResult
		err := s.withBrowserOp(ctx, adapter, c, acct.AccountID, true, func() error {
			var rerr error
			out, rerr = h.ResolvePendingAction(ctx, c, ref, decision, expectedFingerprint)
			return rerr
		})
		return out, err
	})
	if err != nil {
		code := provider.CodeOf(err)
		switch code {
		case provider.CodeNoPendingAction:
			s.cachePendingAction(ctx, sess.SessionKey, nil, "")
			return res, protocol.Conflict("no active pending action card on this session").Because(protocol.ReasonNoPendingAction)
		case provider.CodeFingerprintMismatch:
			if res.Card != nil {
				s.cachePendingAction(ctx, sess.SessionKey, res.Card, protocol.SessionStatusWaiting)
			}
			return res, protocol.Conflict("pending action card changed before execution (fingerprint mismatch)").Because(protocol.ReasonFingerprintMismatch)
		default:
			return res, protocol.Failure(code, "resolve pending action failed: "+code).Because(code)
		}
	}
	nextStatus := protocol.SessionStatusRunning
	if decision == provider.ActionDecisionDeny {
		nextStatus = protocol.SessionStatusIdle
	}
	s.cachePendingAction(ctx, sess.SessionKey, nil, nextStatus)
	if !wantsHistory(adapter) {
		s.followUp(sess)
	}
	return res, nil
}

// cachePendingAction updates a session's cached pending_action_* and optional status in Ref without losing other Ref keys.
func (s *Space) cachePendingAction(ctx context.Context, sessionKey string, card *provider.PendingAction, nextStatus string) {
	cur, ok, err := s.store.Session(ctx, sessionKey)
	if err != nil || !ok {
		return
	}
	ref := maps.Clone(cur.Ref)
	if ref == nil {
		ref = map[string]string{}
	}
	if card != nil {
		ref["status"] = protocol.SessionStatusWaiting
		if card.Summary != "" {
			ref["pending_action_summary"] = card.Summary
		}
		if card.Fingerprint != "" {
			ref["pending_action_fingerprint"] = card.Fingerprint
		}
	} else {
		delete(ref, "pending_action_summary")
		delete(ref, "pending_action_fingerprint")
		if nextStatus != "" {
			ref["status"] = nextStatus
		}
	}
	if maps.Equal(cur.Ref, ref) {
		return
	}
	cur.Ref = ref
	if n, err := s.store.UpsertSessions(ctx, []store.Session{cur}, s.now()); err == nil && n > 0 {
		s.notify([]string{sessionKey})
	}
}

// actionProber is an adapter that remembers what a card read saw when it recognized no card.
type actionProber interface {
	LastActionProbe(externalID string) any
}

// PendingActionProbe is what the last card read of sessionKey saw as buttons when it recognized no card (nil when
// the provider keeps none): diagnostics only, never a card.
func (s *Space) PendingActionProbe(ctx context.Context, sessionKey string) any {
	sess, ok, err := s.store.Session(ctx, sessionKey)
	if err != nil || !ok {
		return nil
	}
	adapter, err := s.adapter(sess.Provider)
	if err != nil {
		return nil
	}
	if p, ok := adapter.(actionProber); ok {
		return p.LastActionProbe(sess.ExternalID)
	}
	return nil
}
