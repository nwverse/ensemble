package browser

import (
	"context"

	"github.com/nwverse/ensemble/internal/provider"
)

// claudeChatSite is a placeholder (to be implemented).
type claudeChatSite struct{}

func (claudeChatSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeUnavailable}
}

func (claudeChatSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	return nil, &provider.Error{Code: provider.CodeUnavailable}
}

func (claudeChatSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	return provider.RemotePage{}, &provider.Error{Code: provider.CodeUnavailable}
}

func (claudeChatSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	return provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable}
}
