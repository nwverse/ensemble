package core

import (
	"context"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// CloudMachineAccounts are providerName's accounts whose cloud machines can be asked for, oldest first. A login paired
// twice is one of them: its machines are the same. An account that is not paused stands for a paused one.
func (s *Space) CloudMachineAccounts(ctx context.Context, providerName string) ([]store.Account, error) {
	all, err := s.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	var out []store.Account
	at := map[string]int{}
	for _, a := range all {
		if a.Provider != providerName {
			continue
		}
		if i, twice := at[a.ExternalAccountID]; twice && a.ExternalAccountID != "" {
			if out[i].Status == protocol.AccountPaused && a.Status != protocol.AccountPaused {
				out[i] = a
			}
			continue
		}
		at[a.ExternalAccountID] = len(out)
		out = append(out, a)
	}
	return out, nil
}

// CloudMachines lists the cloud machines of one account, read-only (provider.MachineReader).
func (s *Space) CloudMachines(ctx context.Context, accountID string, limit int) (provider.Machines, error) {
	return readCloudMachines(ctx, s, accountID, func(r provider.MachineReader, cred string) (provider.Machines, error) {
		return r.ListMachines(ctx, cred, limit)
	})
}

// CloudMachine is one of the account's cloud machines now, read-only.
func (s *Space) CloudMachine(ctx context.Context, accountID, id string) (provider.Machine, error) {
	return readCloudMachines(ctx, s, accountID, func(r provider.MachineReader, cred string) (provider.Machine, error) {
		return r.ReadMachine(ctx, cred, id)
	})
}

// readCloudMachines calls f with the account's credential, which stays in here. A paused account is not asked.
func readCloudMachines[T any](ctx context.Context, s *Space, accountID string, f func(provider.MachineReader, string) (T, error)) (T, error) {
	var none T
	acct, err := s.requireAccount(ctx, accountID)
	if err != nil {
		return none, err
	}
	adapter, err := s.adapter(acct.Provider)
	if err != nil {
		return none, err
	}
	reader, ok := provider.As[provider.MachineReader](adapter, provider.CapMachines)
	if !ok {
		return none, &provider.Error{Code: provider.CodeUnavailable}
	}
	if acct.Status == protocol.AccountPaused {
		return none, protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
	}
	cred, found, err := s.vault.Get(ctx, acct.AccountID)
	if err != nil {
		return none, err
	}
	if !found {
		return none, &provider.Error{Code: provider.CodeAuthFailed}
	}
	return callWithRefresh(ctx, s, acct.AccountID, adapter, cred, func(c string) (T, error) { return f(reader, c) })
}
