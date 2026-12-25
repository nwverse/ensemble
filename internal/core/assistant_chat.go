package core

import (
	"context"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Persona's assistant conversations on a provider.AssistantChatter. They never go through StartSession: that one runs
// jobs bound to a repository and an environment on such a provider.

func (s *Space) hasAssistantChat(providerName string) bool {
	adapter, err := s.adapter(providerName)
	if err != nil {
		return false
	}
	_, ok := provider.As[provider.AssistantChatter](adapter, provider.CapAssistantChat)
	return ok
}

// chatAccess is what one request of a conversation needs. A request that sends something needs the account to be an
// assistant its owner agreed to, now; reading an answer and stopping a run do not.
func (s *Space) chatAccess(ctx context.Context, accountID string, sends bool) (provider.Adapter, provider.AssistantChatter, string, error) {
	acct, err := s.requireAccount(ctx, accountID)
	if err != nil {
		return nil, nil, "", err
	}
	adapter, err := s.adapter(acct.Provider)
	if err != nil {
		return nil, nil, "", err
	}
	chat, ok := provider.As[provider.AssistantChatter](adapter, provider.CapAssistantChat)
	if !ok {
		return nil, nil, "", protocol.Unsupported("the provider has no assistant conversations").Because(protocol.ReasonAssistantUnfit)
	}
	if sends {
		if acct.Status == protocol.AccountPaused {
			return nil, nil, "", protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
		}
		if !s.assistantBackends(ctx)[accountID] {
			return nil, nil, "", protocol.Conflict("the owner has not made this account an assistant").Because(protocol.ReasonAssistantConsent)
		}
		if now := s.now(); quotaBlocksSend(s.quotaView(acct, now), now) {
			return nil, nil, "", &provider.Error{Code: provider.CodeRateLimited}
		}
	}
	cred, found, err := s.vault.Get(ctx, accountID)
	if err != nil {
		return nil, nil, "", err
	}
	if !found {
		return nil, nil, "", &provider.Error{Code: provider.CodeAuthFailed}
	}
	return adapter, chat, cred, nil
}

// NewAssistantChatID names a conversation that does not exist yet, and gives the key its session has in this space.
func (s *Space) NewAssistantChatID(ctx context.Context, accountID string) (id, sessionKey string, err error) {
	acct, err := s.requireAccount(ctx, accountID)
	if err != nil {
		return "", "", err
	}
	_, chat, _, err := s.chatAccess(ctx, accountID, true)
	if err != nil {
		return "", "", err
	}
	id = chat.NewChatID()
	return id, SessionKey(acct.Provider, accountID, id), nil
}

// StartAssistantChat opens conversation id with its first message, on the model the account is set to.
func (s *Space) StartAssistantChat(ctx context.Context, accountID, id string, m provider.ChatMessage) (provider.ChatRun, error) {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, true)
	if err != nil {
		return provider.ChatRun{}, err
	}
	m.Model = s.AccountDefaultModel(ctx, accountID)
	return callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (provider.ChatRun, error) {
		return chat.StartChat(ctx, c, id, m)
	})
}

// SendAssistantChat sends a further message to conversation id. after is the last run known.
func (s *Space) SendAssistantChat(ctx context.Context, accountID, id, after string, m provider.ChatMessage) (provider.ChatRun, error) {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, true)
	if err != nil {
		return provider.ChatRun{}, err
	}
	return callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (provider.ChatRun, error) {
		return chat.SendChat(ctx, c, id, after, m)
	})
}

// LatestAssistantRun reads the newest run of conversation id.
func (s *Space) LatestAssistantRun(ctx context.Context, accountID, id string) (provider.ChatRun, error) {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, false)
	if err != nil {
		return provider.ChatRun{}, err
	}
	return callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (provider.ChatRun, error) {
		return chat.LatestRun(ctx, c, id)
	})
}

// ReadAssistantRun reads one run of conversation id.
func (s *Space) ReadAssistantRun(ctx context.Context, accountID, id, runID string) (provider.ChatRun, error) {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, false)
	if err != nil {
		return provider.ChatRun{}, err
	}
	return callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (provider.ChatRun, error) {
		return chat.ReadRun(ctx, c, id, runID)
	})
}

// WatchAssistantRun follows a run until it ended.
func (s *Space) WatchAssistantRun(ctx context.Context, accountID, id, runID string, text func(string)) (provider.ChatRun, error) {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, false)
	if err != nil {
		return provider.ChatRun{}, err
	}
	return callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (provider.ChatRun, error) {
		return chat.WatchRun(ctx, c, id, runID, text)
	})
}

// CancelAssistantRun stops one run at the service.
func (s *Space) CancelAssistantRun(ctx context.Context, accountID, id, runID string) error {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, false)
	if err != nil {
		return err
	}
	_, err = callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (struct{}, error) {
		return struct{}{}, chat.CancelRun(ctx, c, id, runID)
	})
	return err
}
