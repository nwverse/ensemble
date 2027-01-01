package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

const (
	settingAccountDefaultModels = "accountDefaultModels"
	settingAccountModelCatalogs = "accountModelCatalogs"
	maxModelName                = 128
	maxModelDesc                = 200
	maxCachedModels             = 32
	modelRefreshTTLMs           = 30 * 60_000
)

type cachedModelCatalog struct {
	Current   string                 `json:"current,omitempty"`
	Models    []protocol.ModelOption `json:"models,omitempty"`
	CheckedAt int64                  `json:"checkedAt,omitempty"`
}

// ValidateModelName trims raw and checks that it is either empty (meaning "follow page current") or a single-line
// printable model label within maxModelName UTF-16 units.
func ValidateModelName(raw string) (string, error) {
	m := strings.TrimSpace(raw)
	if m == "" {
		return "", nil
	}
	if len16(m) > maxModelName {
		return "", badInput("model must be at most 128 characters")
	}
	for _, r := range m {
		if r < 0x20 || r == 0x7f {
			return "", badInput("model must not contain control characters")
		}
	}
	return m, nil
}

// sanitizeModelText strips control characters and clips s to at most maxUnits UTF-16 code units so untrusted DOM
// text from a provider can never exceed view schema limits.
func sanitizeModelText(raw string, maxUnits int) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if maxUnits > 0 && len16(s) > maxUnits {
		s = strings.TrimSpace(prefix16(s, maxUnits))
	}
	return s
}

// SupportsModels reports whether accounts of providerName support model discovery and selection.
func (s *Space) SupportsModels(providerName string) bool {
	adapter, err := s.adapter(providerName)
	return err == nil && provider.SupportsModels(adapter)
}

// ShowOutgoing is what providerName really sends for text, and what goes with it in words (provider.OutgoingShower).
func (s *Space) ShowOutgoing(providerName, text, model string, start bool) (sent, note string) {
	adapter, err := s.adapter(providerName)
	if err != nil {
		return text, ""
	}
	if o, ok := adapter.(provider.OutgoingShower); ok {
		return o.ShowOutgoing(text, model, start)
	}
	if wantsHistory(adapter) {
		return text, provider.HistoryNote
	}
	return text, ""
}

func (s *Space) readDefaultModelsLocked(ctx context.Context) map[string]string {
	raw, ok, err := s.store.Setting(ctx, settingAccountDefaultModels)
	if err != nil || !ok || raw == "" {
		return map[string]string{}
	}
	var m map[string]string
	if json.Unmarshal([]byte(raw), &m) != nil || m == nil {
		return map[string]string{}
	}
	return m
}

func (s *Space) readModelCatalogsLocked(ctx context.Context) map[string]cachedModelCatalog {
	raw, ok, err := s.store.Setting(ctx, settingAccountModelCatalogs)
	if err != nil || !ok || raw == "" {
		return map[string]cachedModelCatalog{}
	}
	var m map[string]cachedModelCatalog
	if json.Unmarshal([]byte(raw), &m) != nil || m == nil {
		return map[string]cachedModelCatalog{}
	}
	return m
}

// AccountDefaultModel returns the configured default model for accountID, or "" when unset.
func (s *Space) AccountDefaultModel(ctx context.Context, accountID string) string {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	return sanitizeModelText(s.readDefaultModelsLocked(ctx)[accountID], maxModelName)
}

func (s *Space) setAccountDefaultModel(ctx context.Context, accountID, model string) error {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	m := s.readDefaultModelsLocked(ctx)
	if model == "" {
		delete(m, accountID)
	} else {
		m[accountID] = model
	}
	b, _ := json.Marshal(m)
	return s.store.PutSetting(ctx, settingAccountDefaultModels, string(b))
}

// AccountModelCatalog returns the last discovered current model, model options, and check timestamp for accountID.
func (s *Space) AccountModelCatalog(ctx context.Context, accountID string) (string, []protocol.ModelOption, int64) {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	c, ok := s.readModelCatalogsLocked(ctx)[accountID]
	if !ok {
		return "", nil, 0
	}
	var out []protocol.ModelOption
	if len(c.Models) > 0 {
		out = make([]protocol.ModelOption, 0, len(c.Models))
		for _, opt := range c.Models {
			name := sanitizeModelText(opt.Name, maxModelName)
			if name == "" {
				continue
			}
			out = append(out, protocol.ModelOption{
				ID:          sanitizeModelText(opt.ID, maxModelName),
				Name:        name,
				Description: sanitizeModelText(opt.Description, maxModelDesc),
				Current:     opt.Current,
				Disabled:    opt.Disabled,
			})
		}
	}
	return sanitizeModelText(c.Current, maxModelName), out, c.CheckedAt
}

func (s *Space) recordModelCatalog(ctx context.Context, accountID string, cat provider.ModelCatalog) (bool, error) {
	// Guard against writing back stale catalog data after RemoveAccount.
	if _, ok, err := s.store.Account(ctx, accountID); err != nil || !ok {
		return false, err
	}
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	m := s.readModelCatalogsLocked(ctx)
	prev := m[accountID]
	opts := make([]protocol.ModelOption, 0, min(len(cat.Models), maxCachedModels))
	seen := map[string]bool{}
	for _, opt := range cat.Models {
		name := sanitizeModelText(opt.Name, maxModelName)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		opts = append(opts, protocol.ModelOption{
			ID:          sanitizeModelText(opt.ID, maxModelName),
			Name:        name,
			Description: sanitizeModelText(opt.Description, maxModelDesc),
			Current:     opt.Current,
			Disabled:    opt.Disabled,
		})
		if len(opts) >= maxCachedModels {
			break
		}
	}
	cur := sanitizeModelText(cat.Current, maxModelName)
	if cur == "" {
		for _, opt := range opts {
			if opt.Current {
				cur = opt.Name
				break
			}
		}
	}
	changed := prev.Current != cur || !slices.Equal(prev.Models, opts)
	m[accountID] = cachedModelCatalog{
		Current:   cur,
		Models:    opts,
		CheckedAt: s.now(),
	}
	b, _ := json.Marshal(m)
	return changed, s.store.PutSetting(ctx, settingAccountModelCatalogs, string(b))
}

func (s *Space) noteCurrentModel(ctx context.Context, accountID, model string) {
	model = sanitizeModelText(model, maxModelName)
	if model == "" {
		return
	}
	if _, ok, err := s.store.Account(ctx, accountID); err != nil || !ok {
		return
	}
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	m := s.readModelCatalogsLocked(ctx)
	c := m[accountID]
	c.Current = model
	for i := range c.Models {
		c.Models[i].Current = strings.EqualFold(c.Models[i].Name, model)
	}
	m[accountID] = c
	b, _ := json.Marshal(m)
	_ = s.store.PutSetting(ctx, settingAccountModelCatalogs, string(b))
}

func (s *Space) clearAccountModels(ctx context.Context, accountID string) {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	dm := s.readDefaultModelsLocked(ctx)
	if _, ok := dm[accountID]; ok {
		delete(dm, accountID)
		b, _ := json.Marshal(dm)
		_ = s.store.PutSetting(ctx, settingAccountDefaultModels, string(b))
	}
	mc := s.readModelCatalogsLocked(ctx)
	if _, ok := mc[accountID]; ok {
		delete(mc, accountID)
		b, _ := json.Marshal(mc)
		_ = s.store.PutSetting(ctx, settingAccountModelCatalogs, string(b))
	}
}

// RefreshAccountModels is club.accounts.models: reads the account's currently available models from its provider,
// caches them, and returns the updated account view.
func (s *Space) RefreshAccountModels(ctx context.Context, p protocol.AccountParams) (protocol.Account, error) {
	acct, err := s.requireAccount(ctx, p.AccountID)
	if err != nil {
		return protocol.Account{}, err
	}
	if acct.Status == protocol.AccountPaused {
		return protocol.Account{}, protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
	}
	adapter, err := s.adapter(acct.Provider)
	if err != nil {
		return protocol.Account{}, err
	}
	ml, ok := provider.As[provider.ModelLister](adapter, provider.CapModels)
	if !ok || !provider.SupportsModels(adapter) {
		return protocol.Account{}, protocol.Unsupported("this provider does not support listing models").
			Because(provider.CodeModelUnavailable)
	}
	cred, found, err := s.vault.Get(ctx, acct.AccountID)
	if err != nil {
		return protocol.Account{}, err
	}
	if !found {
		return protocol.Account{}, protocol.Failure("NOT_PAIRED", "account has no credential")
	}
	cat, err := callWithRefresh(ctx, s, acct.AccountID, adapter, cred, func(c string) (provider.ModelCatalog, error) {
		var out provider.ModelCatalog
		err := s.withBrowserOp(ctx, adapter, c, acct.AccountID, true, func() error {
			var lerr error
			out, lerr = ml.ListModels(ctx, c)
			return lerr
		})
		return out, err
	})
	if err != nil {
		code := provider.CodeOf(err)
		return protocol.Account{}, protocol.Failure(code, "list models failed: "+code).Because(code)
	}
	if _, err := s.recordModelCatalog(ctx, acct.AccountID, cat); err != nil {
		return protocol.Account{}, err
	}
	s.notify(nil)
	return s.Account(ctx, acct.AccountID)
}

// refreshModels best-effort refreshes an account's cached model catalog during sync, throttled by modelRefreshTTLMs
// unless force is true (manual sync). Returns true when the visible catalog changed.
func (s *Space) refreshModels(ctx context.Context, accountID string, adapter provider.Adapter, cred string, force, high bool) bool {
	ml, ok := provider.As[provider.ModelLister](adapter, provider.CapModels)
	if !ok || !provider.SupportsModels(adapter) {
		return false
	}
	if !force {
		_, _, checkedAt := s.AccountModelCatalog(ctx, accountID)
		if checkedAt > 0 && s.now()-checkedAt < modelRefreshTTLMs {
			return false
		}
	}
	var cat provider.ModelCatalog
	err := s.withBrowserOp(ctx, adapter, cred, accountID, high, func() error {
		var lerr error
		cat, lerr = ml.ListModels(ctx, cred)
		return lerr
	})
	if err != nil {
		s.log().Debug("refresh models skipped", "space", s.name, "account", accountID, "code", provider.CodeOf(err))
		return false
	}
	if len(cat.Models) == 0 && strings.TrimSpace(cat.Current) == "" {
		return false
	}
	changed, err := s.recordModelCatalog(ctx, accountID, cat)
	if err != nil {
		s.log().Warn("record models failed", "space", s.name, "account", accountID, "err", err)
		return false
	}
	return changed
}
