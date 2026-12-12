package core

// ActionPolicy is the owner's explicit opt-ins for in-page confirmation cards (persona-extension.json
// configuration). Both are off by default; off, every card behaves exactly as before they existed.
type ActionPolicy struct {
	// DevBuild (action_dev_build_whitelist) widens the deterministic safe whitelist of club_agent_action_approve_safe
	// to local, offline build / test commands (EvaluateDevBuildCommand): whitelisted development env prefixes, one
	// "cd <safe dir> &&", ./gradlew --offline check/test/assemble…, go test/vet/build, npm/pnpm/yarn test, pytest,
	// cargo test/check.
	DevBuild bool
	// AutoConfirm (action_auto_confirm) lets club_agent_action_resolve take part in the hub's
	// guarded-auto-confirm-v1: a card that passes EvaluateActionAutoConfirmRedline on an account at Auto (or a
	// session holding an active follow lease) may be allowed without the phone card, once the hub's own
	// connector_auto_confirm policy also covers the action.
	AutoConfirm bool
	// AlwaysAllow (action_always_allow) is the master switch of session always-allow leases: with it on, the owner
	// may grant (only on a phone card) an always-allow lease for a session or an account, and while one is active
	// club_agent_action_resolve may offer the hub a guarded-auto-confirm-v1 credential bound to it for a development
	// card that clears EvaluateAlwaysAllowCard, at any level that lets the assistant ask to send. Off, existing leases
	// do nothing.
	AlwaysAllow bool
}

// SafeOptions is what the deterministic safe whitelist may accept under the policy.
func (p ActionPolicy) SafeOptions() SafeCommandOptions {
	return SafeCommandOptions{DevBuild: p.DevBuild}
}

// SetActionPolicy sets the owner's opt-ins for in-page confirmation cards.
func (c *Club) SetActionPolicy(p ActionPolicy) {
	c.actionPolicy.Store(&p)
}

// ActionPolicy is the opt-ins in force (all off unless SetActionPolicy said otherwise).
func (c *Club) ActionPolicy() ActionPolicy {
	if p := c.actionPolicy.Load(); p != nil {
		return *p
	}
	return ActionPolicy{}
}
