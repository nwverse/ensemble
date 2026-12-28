package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
)

// PairCursor only trusts the standard provider verifier and the current owner's vault.
func (s *Space) PairCursor(ctx context.Context, key string, allowed func() bool) (protocol.Account, error) {
	if allowed == nil || !allowed() {
		return protocol.Account{}, protocol.Unsupported("owner grant required")
	}
	return s.addAccount(ctx, protocol.AddAccountParams{Provider: cursorcloud.Name, Credential: key, AsyncSync: true}, allowed)
}

func (s *Space) cursorAccount(ctx context.Context, id string) (*cursorcloud.Adapter, error) {
	return s.cursorAdapter(ctx, id, true)
}
func (s *Space) cursorAdapter(ctx context.Context, id string, checkQuota bool) (*cursorcloud.Adapter, error) {
	acct, err := s.requireAccount(ctx, id)
	if err != nil || acct.Provider != cursorcloud.Name || acct.Status != protocol.AccountActive {
		return nil, noAccount()
	}
	a, _ := s.adapter(acct.Provider)
	cursor, ok := a.(*cursorcloud.Adapter)
	if !ok {
		return nil, protocol.Unsupported("Cursor unavailable")
	}
	now := s.now()
	if checkQuota && quotaBlocksSend(s.quotaView(acct, now), now) {
		return nil, protocol.Conflict("quota exhausted").Because(protocol.ReasonQuotaExhausted)
	}
	return cursor, nil
}

func (s *Space) CursorNames(ctx context.Context, id string) ([]string, error) {
	a, err := s.cursorAccount(ctx, id)
	if err != nil {
		return nil, err
	}
	key, found, err := s.vault.Get(ctx, id)
	if err != nil || !found {
		return nil, noAccount()
	}
	return a.NamedEnvironments(ctx, key)
}

// CheckCursor validates a per-task selection without modifying registry settings.
func (s *Space) CheckCursor(ctx context.Context, id, name, platform string) (provider.StartTarget, error) {
	var empty provider.StartTarget
	a, err := s.cursorAccount(ctx, id)
	if err != nil {
		return empty, err
	}
	if cursorcloud.PlatformLabel(platform) == "" || name == "" {
		return empty, badInput("missing Cursor target")
	}
	key, found, err := s.vault.Get(ctx, id)
	if err != nil || !found {
		return empty, noAccount()
	}
	return a.ForTask(name, platform, nil).CheckStart(ctx, key)
}

// StartCursor uses the standard quota, model, credential and persistence path.
// Recheck the reviewed build, active account and live grant immediately before POST.
func (s *Space) StartCursor(ctx context.Context, p protocol.StartSessionParams, target provider.StartTarget, previous string, allowed func() bool) (protocol.Session, error) {
	return s.launchCursor(ctx, p, target.Name, target.Platform, &target, previous, allowed)
}

// startConfiguredCursor launches on the owner's configured target for the assistant and other
// callers of club.sessions.start. It shares the durable receipt with the web flow: while the
// outcome of the last launch is unknown it only reads, and never sends another POST.
func (s *Space) startConfiguredCursor(ctx context.Context, p protocol.StartSessionParams, acct store.Account) (protocol.Session, error) {
	if acct.Status == protocol.AccountPaused {
		return protocol.Session{}, protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
	}
	unconfirmed := protocol.Failure(provider.CodeStartUnconfirmed, "start session failed: "+provider.CodeStartUnconfirmed).Because(provider.CodeStartUnconfirmed)
	last, revision, err := s.CursorReceipt(ctx, p.AccountID, true, func() bool { return true })
	if err != nil {
		return protocol.Session{}, err
	}
	if last.ID != "" && !last.Verified {
		s.listAfterUnconfirmedStart(p.AccountID)
		return protocol.Session{}, unconfirmed
	}
	if p.ClientID != "" && p.ClientID == last.Client {
		// This request already launched. Answer with its task instead of a second one.
		sess, ok, err := s.store.Session(ctx, SessionKey(cursorcloud.Name, p.AccountID, last.ID))
		if err != nil {
			return protocol.Session{}, err
		}
		if !ok {
			s.listAfterUnconfirmedStart(p.AccountID)
			return protocol.Session{}, unconfirmed
		}
		return sessionView(sess), nil
	}
	a, err := s.cursorAdapter(ctx, p.AccountID, false)
	if err != nil {
		return protocol.Session{}, err
	}
	name, platform := a.Target()
	sess, err := s.launchCursor(ctx, p, name, platform, nil, revision, func() bool { return true })
	if pe := (*provider.Error)(nil); errors.As(err, &pe) {
		return sess, protocol.Failure(pe.Code, "start session failed: "+pe.Code).Because(pe.Code)
	}
	return sess, err
}

// launchCursor writes the receipt before the POST. reviewed is the target the owner saw, or nil
// when the adapter's own check right before the POST is the only one.
func (s *Space) launchCursor(ctx context.Context, p protocol.StartSessionParams, name, platform string, reviewed *provider.StartTarget, previous string, allowed func() bool) (protocol.Session, error) {
	a, err := s.cursorAccount(ctx, p.AccountID)
	if err != nil {
		return protocol.Session{}, err
	}
	// Do not accept an unresolved revision even from another internal caller.
	if previous != "" {
		var prior CursorAttempt
		if json.Unmarshal([]byte(previous), &prior) != nil || !prior.Verified {
			return protocol.Session{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
		}
	}
	var pending, agentID string
	scoped := a.ForTask(name, platform, func(current provider.StartTarget, id string) error {
		if reviewed != nil && current != *reviewed {
			return &provider.Error{Code: cursorcloud.CodeBuild}
		}
		if _, err := s.cursorAccount(ctx, p.AccountID); err != nil || allowed == nil || !allowed() {
			return &provider.Error{Code: provider.CodeUnavailable}
		}
		if pending != "" {
			return &provider.Error{Code: provider.CodeStartUnconfirmed}
		}
		next := encodeAttempt(CursorAttempt{ID: id, Client: p.ClientID})
		if !s.swapAttempt(ctx, p.AccountID, previous, next) {
			return &provider.Error{Code: provider.CodeStartUnconfirmed}
		}
		pending, agentID = next, id
		if _, err := s.cursorAccount(ctx, p.AccountID); err != nil || !allowed() || ctx.Err() != nil {
			return &provider.Error{Code: provider.CodeUnavailable}
		}
		return nil
	})
	// A definite refusal launched nothing, so it must not block the next launch.
	scoped.OnRefused(func() {
		restored := previous
		if restored == "" {
			restored = encodeAttempt(CursorAttempt{Verified: true})
		}
		s.swapAttempt(context.WithoutCancel(ctx), p.AccountID, pending, restored)
	})
	var session protocol.Session
	if p.Verify {
		session, err = s.startWithProof(ctx, p, scoped)
	} else {
		session, err = s.startSession(ctx, p, scoped)
	}
	if err == nil && pending != "" {
		// A failed local commit leaves the durable state unknown, never retry a write.
		if !s.swapAttempt(ctx, p.AccountID, pending, encodeAttempt(CursorAttempt{ID: agentID, Verified: true, Client: p.ClientID})) {
			return protocol.Session{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
		}
	}
	return session, err
}

// AuditCursorWeb deliberately excludes the credential, ticket, environment name and task body.
func (s *Space) AuditCursorWeb(method, account, outcome string) {
	if outcome == "" {
		outcome = "accepted"
	}
	s.club.opts.Log.Info("Cursor Web action", "space", s.name, "account", account, "method", method, "outcome", outcome)
}

// Each owner and mode has its own Space store. Only the latest attempt is
// retained per account. Unknown attempts cannot be replaced by a new preview.
type CursorAttempt struct {
	ID       string `json:"agentId"`
	Verified bool   `json:"verified"`
	Client   string `json:"client,omitempty"` // the confirmed request that launched it
}

func encodeAttempt(a CursorAttempt) string {
	b, _ := json.Marshal(a)
	return string(b)
}
func attemptKey(account string) string { return "cursor.web.attempt.v1." + account }
func (s *Space) swapAttempt(ctx context.Context, account, old, next string) bool {
	db, ok := s.store.(interface {
		CompareSetting(context.Context, string, string, string) (bool, error)
	})
	if !ok {
		return false
	}
	swapped, err := db.CompareSetting(ctx, attemptKey(account), old, next)
	return err == nil && swapped
}

// CursorReceipt never takes an agent ID from the caller. Recheck only sends
// GET to Cursor. Its local verification update cannot replace a newer attempt.
func (s *Space) CursorReceipt(ctx context.Context, account string, recheck bool, allowed func() bool) (CursorAttempt, string, error) {
	var empty CursorAttempt
	if allowed == nil || !allowed() {
		return empty, "", noAccount()
	}
	a, err := s.cursorAdapter(ctx, account, false)
	if err != nil {
		return empty, "", err
	}
	raw, found, err := s.store.Setting(ctx, attemptKey(account))
	if err != nil || !found {
		return empty, "", err
	}
	var r CursorAttempt
	if json.Unmarshal([]byte(raw), &r) != nil || (r.ID == "" && !r.Verified) {
		return empty, "", protocol.Conflict("receipt unavailable")
	}
	if !recheck || r.Verified {
		return r, raw, nil
	}
	key, ok, err := s.vault.Get(ctx, account)
	if err != nil || !ok || !allowed() {
		return empty, "", noAccount()
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	verified := a.ConfirmAgent(ctx, key, r.ID)
	if _, err = s.cursorAdapter(ctx, account, false); err != nil || !allowed() {
		return empty, "", noAccount()
	}
	if verified {
		next := encodeAttempt(CursorAttempt{ID: r.ID, Verified: true, Client: r.Client})
		if s.swapAttempt(ctx, account, raw, next) {
			r.Verified = true
			raw = next
			s.AuditCursorWeb("club.cursor.receipt", account, "verified")
			// Best effort before a follow-up makes the first run unprovable. Inspection tries again.
			_, _, _ = s.settleProof(ctx, a, key, account, r.ID)
		}
	}
	return r, raw, nil
}
