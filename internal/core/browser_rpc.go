package core

import (
	"context"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// BrowserMachines answers club.browser.machines: every computer the registered browser-driven providers' drivers
// reach, once per (machine, backend). Adapters usually share one driver, so the first that answers is enough; a
// driver failure is a refusal only when no adapter could list any machine.
func (c *Club) BrowserMachines(ctx context.Context) (protocol.BrowserMachinesResult, error) {
	out := protocol.BrowserMachinesResult{Machines: []protocol.BrowserMachine{}}
	seen := map[string]bool{}
	var firstErr error
	listed := false
	for _, a := range c.opts.Registry.Adapters() {
		if a.Connection() != protocol.ConnectionBrowser {
			continue
		}
		l, ok := provider.As[provider.BrowserMachineLister](a, provider.CapBrowserMachines)
		if !ok {
			continue
		}
		ms, err := l.BrowserMachines(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		listed = true
		for _, m := range ms {
			k := m.MachineID + "\x00" + m.Backend
			if seen[k] {
				continue
			}
			seen[k] = true
			out.Machines = append(out.Machines, m)
		}
	}
	if !listed && firstErr != nil {
		return out, protocol.Failure(protocol.ReasonBrowserUnavailable, "no browser answered: "+firstErr.Error()).
			Because(protocol.ReasonBrowserUnavailable)
	}
	return out, nil
}

// OpenBrowser answers club.accounts.open_browser: with an account id it brings that account's tab to front on its
// computer (OpenAccountBrowser: 2FA, human checks); with a provider and a credential it opens the provider's page in
// the browser the credential names, so the user can sign in before pairing. The credential is used for this one
// call and never stored.
func (s *Space) OpenBrowser(ctx context.Context, p protocol.OpenBrowserParams) (protocol.OpenBrowserResult, error) {
	if id := strings.TrimSpace(p.AccountID); id != "" {
		if err := s.OpenAccountBrowser(ctx, id); err != nil {
			return protocol.OpenBrowserResult{}, err
		}
		return protocol.OpenBrowserResult{Opened: true}, nil
	}
	name := strings.TrimSpace(p.Provider)
	if name == "" {
		return protocol.OpenBrowserResult{}, badInput("account_id or provider is required")
	}
	cred := strings.TrimSpace(p.Credential)
	if cred == "" {
		return protocol.OpenBrowserResult{}, badInput("credential is required with provider")
	}
	adapter, err := s.adapter(name)
	if err != nil {
		return protocol.OpenBrowserResult{}, err
	}
	opener, ok := provider.As[provider.BrowserOpener](adapter, provider.CapBrowserOpen)
	if !ok || adapter.Connection() != protocol.ConnectionBrowser {
		return protocol.OpenBrowserResult{}, protocol.Unsupported("this provider does not run in a computer browser")
	}
	if err := s.withBrowserOp(ctx, adapter, cred, "open:"+name, true, func() error {
		return opener.OpenForUser(ctx, cred)
	}); err != nil {
		code := provider.CodeOf(err)
		if provider.IsRefusal(err) || code != "" {
			return protocol.OpenBrowserResult{}, protocol.Failure(code, "open browser failed: "+code).Because(code)
		}
		return protocol.OpenBrowserResult{}, err
	}
	return protocol.OpenBrowserResult{Opened: true}, nil
}

// ActionReadResult is club.actions.read's answer: the session's live confirmation card, null when none.
type ActionReadResult struct {
	Action *PendingActionSnapshot `json:"action"`
}

// ReadAction answers club.actions.read (ReadPendingAction).
func (s *Space) ReadAction(ctx context.Context, p protocol.SessionParams) (ActionReadResult, error) {
	if strings.TrimSpace(p.SessionKey) == "" {
		return ActionReadResult{}, badInput("session_key is required")
	}
	snap, err := s.ReadPendingAction(ctx, p.SessionKey)
	if err != nil {
		return ActionReadResult{}, err
	}
	return ActionReadResult{Action: snap}, nil
}

// ResolveAction answers club.actions.resolve (ResolvePendingAction): the click happens only when the live card's
// fingerprint still equals card_fingerprint.
func (s *Space) ResolveAction(ctx context.Context, p protocol.ResolveActionParams) (protocol.ResolveActionResult, error) {
	if strings.TrimSpace(p.SessionKey) == "" {
		return protocol.ResolveActionResult{}, badInput("session_key is required")
	}
	res, err := s.ResolvePendingAction(ctx, p.SessionKey, p.Decision, p.CardFingerprint)
	if err != nil {
		return protocol.ResolveActionResult{}, err
	}
	return protocol.ResolveActionResult{Resolved: res.Resolved, Decision: res.Decision, CardFingerprint: res.Fingerprint,
		CurrentFingerprint: res.CurrentFingerprint, Settled: res.Settled}, nil
}
