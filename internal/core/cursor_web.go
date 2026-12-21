package core

import (
	"context"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
)

// PairCursor only trusts the standard provider verifier and the current owner's vault.
func (s *Space) PairCursor(ctx context.Context, key string, allowed func() bool) (protocol.Account, error) {
	if allowed == nil || !allowed() {
		return protocol.Account{}, protocol.Unsupported("owner grant required")
	}
	return s.addAccount(ctx, protocol.AddAccountParams{Provider: cursorcloud.Name, Credential: key, AsyncSync: true}, allowed)
}

func (s *Space) cursorAccount(ctx context.Context, id string) (*cursorcloud.Adapter, error) {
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
	if quotaBlocksSend(s.quotaView(acct, now), now) {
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
func (s *Space) StartCursor(ctx context.Context, p protocol.StartSessionParams, target provider.StartTarget, allowed func() bool) (protocol.Session, error) {
	a, err := s.cursorAccount(ctx, p.AccountID)
	if err != nil {
		return protocol.Session{}, err
	}
	scoped := a.ForTask(target.Name, target.Platform, func(current provider.StartTarget) error {
		if current != target {
			return &provider.Error{Code: cursorcloud.CodeBuild}
		}
		if _, err := s.cursorAccount(ctx, p.AccountID); err != nil || allowed == nil || !allowed() {
			return &provider.Error{Code: provider.CodeUnavailable}
		}
		return nil
	})
	return s.startSession(ctx, p, scoped)
}

// AuditCursorWeb deliberately excludes the credential, ticket, environment name and task body.
func (s *Space) AuditCursorWeb(method, account, outcome string) {
	if outcome == "" {
		outcome = "accepted"
	}
	s.club.opts.Log.Info("Cursor Web action", "space", s.name, "account", account, "method", method, "outcome", outcome)
}
