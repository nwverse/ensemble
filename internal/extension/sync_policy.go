package extension

import (
	"context"
	"sync"
	"time"
)

// pairedTTL is how long the list of accounts paired with the reverse MCP gateway is reused before it is read again.
const pairedTTL = 30 * time.Second

// pairedAccounts says whether an account is paired with Ensemble's reverse MCP gateway (a live token family in
// mcp-gateway.db): its agent reports through the gateway's callbacks (status, artifacts, hand-offs), so the club
// leaves it out of the background browser poll and refreshes its sessions on open more rarely (core.SetMCPPaired).
// The list is cached (pairedTTL); without a gateway no account is paired.
type pairedAccounts struct {
	w    *handoffWatch
	now  func() time.Time
	mu   sync.Mutex
	at   time.Time
	read map[string]bool
}

func newPairedAccounts(w *handoffWatch) *pairedAccounts {
	return &pairedAccounts{w: w, now: time.Now}
}

func (p *pairedAccounts) paired(ctx context.Context, accountID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if p.read == nil || now.Sub(p.at) >= pairedTTL {
		p.read, p.at = p.load(ctx, now), now
	}
	return p.read[accountID]
}

func (p *pairedAccounts) load(ctx context.Context, now time.Time) map[string]bool {
	out := map[string]bool{}
	st, _, err := p.w.store()
	if err != nil {
		return out
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	list, err := st.PairedAccounts(rctx, now)
	if err != nil {
		return out
	}
	for _, a := range list {
		out[a.AccountID] = true
	}
	return out
}
