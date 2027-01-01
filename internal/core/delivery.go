package core

import (
	"context"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// withDelivery runs do with a session's agent as a provider.DeliveryReader and its credential, which stays here.
func (s *Space) withDelivery(ctx context.Context, sessionKey string, do func(r provider.DeliveryReader, cred string, ref provider.SessionRef) error) error {
	sess, err := s.requireSession(ctx, sessionKey)
	if err != nil {
		return err
	}
	a, err := s.requireAccount(ctx, sess.AccountID)
	if err != nil {
		return err
	}
	adapter, err := s.adapter(a.Provider)
	if err != nil {
		return err
	}
	r, ok := provider.As[provider.DeliveryReader](adapter, provider.CapDelivery)
	if !ok || !r.ReadsDeliveries() {
		return protocol.Unsupported("这个账号的 Agent 不支持取回后台任务的交付件，目前只支持 Claude Duet")
	}
	cred, found, err := s.vault.Get(ctx, a.AccountID)
	if err != nil {
		return err
	}
	if !found {
		return protocol.Conflict("这个账号没有保存的登录").Because(provider.CodeAuthFailed)
	}
	if err := do(r, cred, provider.SessionRef{ExternalID: sess.ExternalID, Ref: sess.Ref}); err != nil {
		s.observe(a.AccountID, err)
		return repoError(err)
	}
	return nil
}

// ReadDelivery reads what a background task of a session delivered (provider.DeliveryReader). It only reads: the
// session, its messages and its unread state stay as they are.
func (s *Space) ReadDelivery(ctx context.Context, sessionKey string, q provider.DeliveryQuery) (out provider.DeliveryRead, err error) {
	err = s.withDelivery(ctx, sessionKey, func(r provider.DeliveryReader, cred string, ref provider.SessionRef) (err error) {
		out, err = r.ReadDelivery(ctx, cred, ref, q)
		return err
	})
	return out, err
}

// RecheckDelivery is nil when the person who read a delivery is still signed in and may still read where it came from.
func (s *Space) RecheckDelivery(ctx context.Context, sessionKey string, from provider.DeliveryOrigin) error {
	return s.withDelivery(ctx, sessionKey, func(r provider.DeliveryReader, cred string, ref provider.SessionRef) error {
		return r.RecheckDelivery(ctx, cred, ref, from)
	})
}
