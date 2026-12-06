package mcpgw

import "fmt"

// Tier is what a pairing (and every token issued from it) may do. Each tier includes the ones below it.
type Tier string

const (
	// TierL0 reads the account's inbox and context and reports status.
	TierL0 Tier = "L0"
	// TierL1 also puts artifacts (text, and files through one-time upload tickets).
	TierL1 Tier = "L1"
	// TierL2 also asks for a hand-off to another agent (queued for the owner's approval).
	TierL2 Tier = "L2"
)

// ParseTier reads a tier name.
func ParseTier(s string) (Tier, error) {
	switch Tier(s) {
	case TierL0, TierL1, TierL2:
		return Tier(s), nil
	}
	return "", fmt.Errorf("tier must be L0, L1 or L2, not %q", s)
}

func (t Tier) rank() int {
	switch t {
	case TierL0:
		return 0
	case TierL1:
		return 1
	case TierL2:
		return 2
	}
	return -1
}

// Allows says whether a holder of t may use something that needs need.
func (t Tier) Allows(need Tier) bool { return t.rank() >= 0 && t.rank() >= need.rank() }

// Scope is the OAuth scope string of the tier.
func (t Tier) Scope() string { return "ensemble:" + string(t) }

// scopesSupported are the scopes the metadata lists.
var scopesSupported = []string{TierL0.Scope(), TierL1.Scope(), TierL2.Scope()}
