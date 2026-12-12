package browser

import (
	"context"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// codexSendTimeout bounds a Codex send or start.
const codexSendTimeout = 110 * time.Second

// codexSite is a placeholder (to be implemented).
type codexSite struct{}

func (codexSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeUnavailable}
}

func (codexSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	return nil, &provider.Error{Code: provider.CodeUnavailable}
}

func (codexSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	return provider.RemotePage{}, &provider.Error{Code: provider.CodeUnavailable}
}

func (codexSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	return provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable}
}
