package core

import (
	"context"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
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
	// Before anything can run: without this, nobody would know later that something may.
	if err := s.store.PutSetting(ctx, cloudChatKey(accountID), "1"); err != nil {
		return provider.ChatRun{}, err
	}
	m.Model = s.AccountDefaultModel(ctx, accountID)
	return callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (provider.ChatRun, error) {
		return chat.StartChat(ctx, c, id, m)
	})
}

// SendAssistantChat sends a further message to conversation id.
func (s *Space) SendAssistantChat(ctx context.Context, accountID, id string, m provider.ChatMessage) (provider.ChatRun, error) {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, true)
	if err != nil {
		return provider.ChatRun{}, err
	}
	return callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (provider.ChatRun, error) {
		return chat.SendChat(ctx, c, id, m)
	})
}

// AssistantChatExists reads whether conversation id is there, nil when it is.
func (s *Space) AssistantChatExists(ctx context.Context, accountID, id string) error {
	adapter, chat, cred, err := s.chatAccess(ctx, accountID, false)
	if err != nil {
		return err
	}
	_, err = callWithRefresh(ctx, s, accountID, adapter, cred, func(c string) (struct{}, error) {
		return struct{}{}, chat.ChatExists(ctx, c, id)
	})
	return err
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

// AccountOff is told that an account is about to be paused, switched off as an assistant, or removed, while its credential
// still works. It stops what the account runs in the cloud and says whether nothing is running any more; it does not hold
// the change up for long. done is called after the change, with what became of the account.
type AccountOff func(ctx context.Context, accountID string) (stopped bool, done func(removed, deleteData bool))

// OnAccountOff sets a space's AccountOff, nil for none.
func (c *Club) OnAccountOff(space string, f AccountOff) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accountOff == nil {
		c.accountOff = map[string]AccountOff{}
	}
	c.accountOff[space] = f
}

// OnAccountPurge sets what deletes the saved assistant conversations of an account that was removed with its data while the
// space has no AccountOff, which does it otherwise.
func (c *Club) OnAccountPurge(space string, f func(accountID string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accountPurge == nil {
		c.accountPurge = map[string]func(string){}
	}
	c.accountPurge[space] = f
}

// cloudChatKey is the setting that says whether an account ever began an assistant conversation in the cloud: "1" when it
// did, "0" when it was paired since this is recorded and did not, "agreed" when its owner first agreed since and it did
// not since then. "" is not known.
func cloudChatKey(accountID string) string { return "assistant.cloud.v1." + accountID }

// noteCloudAccount records that a new account began no conversation yet.
func (s *Space) noteCloudAccount(ctx context.Context, accountID, providerName string) {
	if s.hasAssistantChat(providerName) {
		_ = s.store.PutSetting(ctx, cloudChatKey(accountID), "0")
	}
}

// noteCloudConsent is called before accountID's owner agrees. Without it, an account from before the record that is agreed to
// now could not be told from one that was used and whose saved conversations are gone.
func (s *Space) noteCloudConsent(ctx context.Context, a store.Account) {
	if !s.hasAssistantChat(a.Provider) || s.AssistantConsented(ctx, a.AccountID) {
		return
	}
	if v, _, err := s.store.Setting(ctx, cloudChatKey(a.AccountID)); err == nil && v == "" {
		_ = s.store.PutSetting(ctx, cloudChatKey(a.AccountID), "agreed")
	}
}

// MayRunInCloud says whether an account whose saved conversations are not there may have had some.
func (s *Space) MayRunInCloud(ctx context.Context, accountID string) bool {
	a, ok, err := s.store.Account(ctx, accountID)
	if err != nil || !ok || !s.hasAssistantChat(a.Provider) {
		return err != nil
	}
	v, _, err := s.store.Setting(ctx, cloudChatKey(accountID))
	return err != nil || v == "1" || v == "" && s.AssistantConsented(ctx, accountID)
}

// turnOff asks AccountOff, and what it says stands: that nothing is recorded does not make its failure a success. With
// nobody to ask, only an account recorded never to have begun a conversation is known to run nothing. An account that
// cannot run anything in the cloud is not warned about.
func (s *Space) turnOff(ctx context.Context, a store.Account) (stopped bool, done func(removed, deleteData bool)) {
	cloud := s.hasAssistantChat(a.Provider)
	s.club.mu.Lock()
	f, purge := s.club.accountOff[s.name], s.club.accountPurge[s.name]
	s.club.mu.Unlock()
	if f != nil {
		stopped, done = f(ctx, a.AccountID)
		return stopped || !cloud, done
	}
	if cloud {
		v, _, err := s.store.Setting(ctx, cloudChatKey(a.AccountID))
		stopped = err == nil && v == "0"
	}
	return stopped || !cloud, func(removed, deleteData bool) {
		if removed && deleteData && purge != nil {
			purge(a.AccountID)
		}
	}
}
