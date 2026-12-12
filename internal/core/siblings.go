package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/ensemble/internal/names"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// settingSiblingEntries are the sibling entries the club added (provider.EntrySiblings), by "<provider>:<rest of the
// external id>", so an entry the owner removed is never added again.
const settingSiblingEntries = "siblingEntries"

// siblingID is the external id of sibling's entry of the login acct is: acct's external id with its provider prefix
// ("dots:<user>:<workspace>") swapped for the sibling's, as the sibling's own Verify answers it.
func siblingID(acct store.Account, sibling string) string {
	rest, ok := strings.CutPrefix(acct.ExternalAccountID, acct.Provider+":")
	if !ok || strings.TrimSpace(rest) == "" {
		return ""
	}
	return sibling + ":" + rest
}

// ensureAllSiblings runs ensureSiblings for every account that has synced before, as a space opens: an upgrade that
// gives a login new sibling entries (Claude Duet's claude.ai chat, Cowork and Claude Code; Dots' ChatGPT Codex) adds
// them at once, from what the account's last good sync proved, without opening a page. An account that never synced,
// or whose last sync failed, waits for its next good one.
func (s *Space) ensureAllSiblings(ctx context.Context) {
	if s.club == nil || s.club.opts.Registry == nil {
		return
	}
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return
	}
	for _, a := range accounts {
		if ctx.Err() != nil {
			return
		}
		if a.LastSyncedAt > 0 {
			s.ensureSiblings(ctx, a.AccountID)
		}
	}
}

// ensureSiblings adds, once, the sibling entries of account id's login after it synced: each bound to the same
// credential, named for the same person and under the same assistant control, synced in the background. An entry
// already paired (by the owner, or added before) is left as it is, and one the owner removed is not added again.
func (s *Space) ensureSiblings(ctx context.Context, id string) {
	if s.club == nil || s.club.opts.Registry == nil || ctx.Err() != nil {
		return
	}
	acct, ok, err := s.store.Account(ctx, id)
	if err != nil || !ok || acct.Status != protocol.AccountActive || acct.LastError != "" {
		return
	}
	ad, ok := s.club.opts.Registry.Get(acct.Provider)
	if !ok {
		return
	}
	sib, ok := provider.As[provider.EntrySiblings](ad, provider.CapSiblings)
	if !ok || len(sib.Siblings()) == 0 {
		return
	}
	s.addMu.Lock()
	defer s.addMu.Unlock()
	added := map[string]bool{}
	if raw, ok, err := s.store.Setting(ctx, settingSiblingEntries); err == nil && ok && raw != "" {
		var list []string
		if json.Unmarshal([]byte(raw), &list) == nil {
			for _, k := range list {
				added[k] = true
			}
		}
	}
	existing, err := s.store.ListAccounts(ctx)
	if err != nil {
		return
	}
	var cred string
	var newIDs []string
	changed := false
	for _, p := range sib.Siblings() {
		ext := siblingID(acct, p)
		if ext == "" {
			continue
		}
		if _, ok := s.club.opts.Registry.Get(p); !ok {
			continue
		}
		if slices.ContainsFunc(existing, func(a store.Account) bool { return a.Provider == p && a.ExternalAccountID == ext }) {
			if !added[ext] {
				added[ext], changed = true, true
			}
			continue
		}
		if added[ext] {
			continue // added once, removed by the owner since
		}
		if cred == "" {
			c, ok, err := s.vault.Get(ctx, id)
			if err != nil || !ok || strings.TrimSpace(c) == "" {
				return
			}
			cred = c
		}
		newID := NewAccountID()
		if err := s.vault.Put(ctx, newID, cred); err != nil {
			continue
		}
		alias, owner := names.Split(acct.Provider, acct.DisplayName, acct.NameSource)
		if owner {
			alias = ""
		}
		now := s.now()
		if err := s.store.InsertAccount(ctx, store.Account{AccountID: newID, Provider: p, DisplayName: names.Stored(p, alias),
			NameSource: names.SourceAuto, ExternalAccountID: ext, Status: protocol.AccountActive,
			AssistantControl: acct.AssistantControl, CreatedAt: now, UpdatedAt: now}); err != nil {
			_ = s.vault.Delete(ctx, newID)
			continue
		}
		added[ext], changed = true, true
		newIDs = append(newIDs, newID)
	}
	if changed {
		list := make([]string, 0, len(added))
		for k := range added {
			list = append(list, k)
		}
		slices.Sort(list)
		b, _ := json.Marshal(list)
		_ = s.store.PutSetting(ctx, settingSiblingEntries, string(b))
	}
	for _, nid := range newIDs {
		s.enqueueAsyncSync(nid)
	}
	if len(newIDs) > 0 {
		s.notify(nil)
	}
}
