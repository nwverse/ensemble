package core

import (
	"context"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// AccountMachine is the computer a browser-driven account runs on, and the browser backend there, so a page can
// tell the user which computer to go to. The credential of such an account names only the computer (never a
// cookie or a key); "" for any other account.
func (s *Space) AccountMachine(ctx context.Context, id string) (machineID, backend string) {
	a, ok, err := s.store.Account(ctx, id)
	if err != nil || !ok {
		return "", ""
	}
	adapter, ok := s.club.opts.Registry.Get(a.Provider)
	if !ok {
		return "", ""
	}
	m, ok := provider.As[provider.MachineBound](adapter, provider.CapMachine)
	if !ok {
		return "", ""
	}
	cred, found, err := s.vault.Get(ctx, id)
	if err != nil || !found {
		return "", ""
	}
	return m.Machine(cred)
}

// OpenAccountBrowser opens the service's page in the account's browser tab space on its bound computer so the user
// can finish a human check or sign-in via Live Screen. Credentials never leave core.
func (s *Space) OpenAccountBrowser(ctx context.Context, id string) error {
	a, err := s.requireAccount(ctx, id)
	if err != nil {
		return err
	}
	adapter, err := s.adapter(a.Provider)
	if err != nil {
		return err
	}
	opener, ok := provider.As[provider.BrowserOpener](adapter, provider.CapBrowserOpen)
	if !ok {
		return protocol.Unsupported("this account does not run in a computer browser")
	}
	cred, found, err := s.vault.Get(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return protocol.NotFound("credential not found")
	}
	if err := s.withBrowserOp(ctx, adapter, cred, id, true, func() error {
		return opener.OpenForUser(ctx, cred)
	}); err != nil {
		if code := provider.CodeOf(err); provider.IsRefusal(err) {
			return protocol.Failure(code, err.Error()).Because(code)
		}
		return err
	}
	return nil
}
