package demo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// demoFollowUp is the demo club's default follow-up: one quick re-read after a send or a resolved card.
const demoFollowUp = 200 * time.Millisecond

// demoCard is a synthetic in-page confirmation card: a run_command card (Allow / Don't allow) or a choice card
// (option:N). Nothing it names ever runs; resolving it only appends a synthetic receipt to the session.
type demoCard struct {
	Kind       string
	Title      string
	Command    string
	Prompt     string
	Summary    string
	AllowLabel string
	DenyLabel  string
	Options    []string
}

// fingerprint is the card's deterministic fingerprint: the same card on the same session always has the same one,
// and any change to what the card says changes it.
func (c *demoCard) fingerprint(providerName, externalID string) string {
	h := sha256.New()
	for _, part := range append([]string{providerName, externalID, c.Kind, c.Title, c.Command, c.Prompt, c.Summary},
		c.Options...) {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "demo-" + hex.EncodeToString(h.Sum(nil))[:16]
}

func (c *demoCard) pendingAction(providerName, externalID string) *provider.PendingAction {
	return &provider.PendingAction{
		SessionID:   externalID,
		Kind:        c.Kind,
		Title:       c.Title,
		Command:     c.Command,
		Prompt:      c.Prompt,
		Summary:     c.Summary,
		AllowLabel:  c.AllowLabel,
		DenyLabel:   c.DenyLabel,
		Options:     append([]string(nil), c.Options...),
		Fingerprint: c.fingerprint(providerName, externalID),
	}
}

// status is the session's run status as its listing reports it (Ref "status"): waiting while a card is pending or
// the agent waits for the owner, running while it works, idle otherwise.
func (s *demoSession) status() string {
	switch {
	case s.card != nil || s.turn.WaitingForUser:
		return protocol.SessionStatusWaiting
	case s.turn.Running || s.turn.Composing:
		return protocol.SessionStatusRunning
	default:
		return protocol.SessionStatusIdle
	}
}

// listed is the session as ListSessions reports it: its own Ref plus its status and, while a card is pending, the
// card's summary and fingerprint (the keys core caches after a card read), on a copy so callers never share the map.
func (s *demoSession) listed(providerName string) provider.RemoteSession {
	out := s.remote
	ref := maps.Clone(s.remote.Ref)
	if ref == nil {
		ref = map[string]string{}
	}
	ref["status"] = s.status()
	if s.card != nil {
		ref["pending_action_summary"] = s.card.Summary
		ref["pending_action_fingerprint"] = s.card.fingerprint(providerName, s.remote.ExternalID)
	}
	out.Ref = ref
	return out
}

// SupportsPendingActions reports whether this demo agent has in-page confirmation cards.
func (a *Adapter) SupportsPendingActions() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spec.cards
}

// ReadPendingAction returns the session's pending synthetic card, nil when none.
func (a *Adapter) ReadPendingAction(_ context.Context, cred string, ref provider.SessionRef) (*provider.PendingAction, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return nil, err
	}
	s := a.findLocked(ref.ExternalID)
	if s == nil {
		return nil, &provider.Error{Code: provider.CodeNotFound, HTTPStatus: 404}
	}
	if s.card == nil {
		return nil, nil
	}
	return s.card.pendingAction(a.spec.name, s.remote.ExternalID), nil
}

// ResolvePendingAction answers the session's pending card with decision, only while its fingerprint still equals
// expectedFingerprint: NO_PENDING_ACTION when there is none (also once answered), FINGERPRINT_MISMATCH (with the live
// card) when it differs. A run_command card takes allow or deny, a choice card option:N or deny. The card goes away,
// a synthetic receipt is appended and the session turns idle.
func (a *Adapter) ResolvePendingAction(_ context.Context, cred string, ref provider.SessionRef, decision, expectedFingerprint string) (provider.ResolveActionResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkCred(cred); err != nil {
		return provider.ResolveActionResult{}, err
	}
	s := a.findLocked(ref.ExternalID)
	if s == nil {
		return provider.ResolveActionResult{}, &provider.Error{Code: provider.CodeNotFound, HTTPStatus: 404}
	}
	norm, option, ok := provider.ParseActionDecision(decision)
	expectedFingerprint = strings.TrimSpace(expectedFingerprint)
	res := provider.ResolveActionResult{Decision: norm, Fingerprint: expectedFingerprint}
	if s.card == nil {
		return res, &provider.Error{Code: provider.CodeNoPendingAction, HTTPStatus: 409}
	}
	card := s.card.pendingAction(a.spec.name, s.remote.ExternalID)
	if expectedFingerprint == "" || expectedFingerprint != card.Fingerprint {
		res.CurrentFingerprint, res.Card = card.Fingerprint, card
		return res, &provider.Error{Code: provider.CodeFingerprintMismatch, HTTPStatus: 409}
	}
	if !ok || !decisionFits(s.card, norm, option) {
		return res, &provider.Error{Code: provider.CodeRequestFailed, HTTPStatus: 400,
			Cause: fmt.Sprintf("decision %q does not fit a %s card", decision, s.card.Kind)}
	}

	// The receipt is the session's newest activity even when a seeded message is stamped slightly ahead of now.
	nowMs := max(a.now().UnixMilli(), s.remote.LastActivityMs+1)
	if n := len(s.messages); n > 0 {
		nowMs = max(nowMs, s.messages[n-1].CreateTimeMs+1)
	}
	a.seq++
	s.messages = append(s.messages, provider.RemoteMessage{
		ExternalID:   fmt.Sprintf("%s-r-%d", a.spec.name, a.seq),
		Role:         protocol.RoleAssistant,
		Blocks:       receiptBlocks(s.card, norm, option),
		CreateTimeMs: nowMs,
		Position:     int64(len(s.messages) + 1),
	})
	s.remote.LastActivityMs = nowMs
	s.card = nil
	s.turn = provider.TurnState{}
	res.Resolved, res.Settled, res.Fingerprint, res.Card = true, true, card.Fingerprint, card
	return res, nil
}

// decisionFits says whether a normalized decision answers card: allow or deny for a command card, option:N within its
// options or deny for a choice card.
func decisionFits(card *demoCard, decision string, option int) bool {
	if card.Kind == provider.ActionKindChoice {
		return decision == provider.ActionDecisionDeny || (option >= 1 && option <= len(card.Options))
	}
	return decision == provider.ActionDecisionAllow || decision == provider.ActionDecisionDeny
}

// receiptBlocks is the synthetic message the agent posts once its card was answered.
func receiptBlocks(card *demoCard, decision string, option int) []protocol.Block {
	if card.Kind == provider.ActionKindChoice {
		if option >= 1 {
			pick := card.Options[option-1]
			return []protocol.Block{protocol.TextBlock(fmt.Sprintf("已按你的选择采用方案 %d：%s。我会据此更新视觉规范稿并同步到统一收件箱。", option, pick))}
		}
		return []protocol.Block{protocol.TextBlock("好的，这次先不定配色基调，等你看完两版样稿再决定。")}
	}
	if decision == provider.ActionDecisionDeny {
		return []protocol.Block{
			{Type: "tool-call", Name: "computer.bash", Status: "cancelled", Summary: card.Command + " (not allowed)"},
			protocol.TextBlock(fmt.Sprintf("已按你的决定跳过 `%s`，没有执行任何操作。需要换一种做法时告诉我。", card.Command)),
		}
	}
	return []protocol.Block{
		{Type: "tool-call", Name: "computer.bash", Status: "completed", Summary: card.Command + " (exit 0, synthetic demo receipt)"},
		protocol.TextBlock(fmt.Sprintf("已获准并执行 `%s`（演示模式合成回执：未运行任何真实命令，也未连接任何远端）。", card.Command)),
	}
}
