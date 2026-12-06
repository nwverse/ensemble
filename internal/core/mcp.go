package core

import (
	"context"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Remote MCP connectors (provider/mcp.go): what each agent's service offers, what an account's settings page says
// now (read-only), and opening that page for the owner. Club never signs in to a connector and never handles a token.

// RemoteMCPSupport is what providerName's service offers for remote MCP servers.
func (s *Space) RemoteMCPSupport(providerName string) provider.MCPSupport {
	adapter, err := s.adapter(providerName)
	if err != nil {
		return provider.MCPSupportFor(providerName)
	}
	return provider.RemoteMCPOf(adapter)
}

// AccountRemoteMCP is what the account's service offers for remote MCP servers and, when it offers them and the
// agent's settings page can be read, what that page says now. read is false when nothing was read (unsupported, no
// reader, paused, no saved sign-in, a failed or unrecognized read): inv is then without connectors, every state
// unknown, and inv.ProbeReason says why (provider.MCPProbe*), also next to an error. The read clicks nothing and
// changes nothing.
func (s *Space) AccountRemoteMCP(ctx context.Context, id string) (sup provider.MCPSupport, inv provider.MCPInventory, read bool, err error) {
	acct, err := s.requireAccount(ctx, id)
	if err != nil {
		return provider.MCPSupport{}, provider.MCPInventory{}, false, err
	}
	sup = provider.MCPSupportFor(acct.Provider)
	adapter, aerr := s.adapter(acct.Provider)
	if aerr != nil {
		return sup, provider.MCPInventory{ProbeReason: provider.MCPProbeUnsupported}, false, nil
	}
	sup = provider.RemoteMCPOf(adapter)
	if !sup.Usable() {
		return sup, provider.MCPInventory{ProbeReason: provider.MCPProbeUnsupported}, false, nil
	}
	_, reader, ok := s.mcpReader(acct.Provider)
	if !ok {
		return sup, provider.MCPInventory{SettingsURL: sup.SettingsURL, ProbeReason: provider.MCPProbeUnsupported}, false, nil
	}
	if acct.Status == protocol.AccountPaused {
		return sup, provider.MCPInventory{SettingsURL: sup.SettingsURL, ProbeReason: provider.MCPProbePaused}, false, nil
	}
	cred, found, err := s.vault.Get(ctx, acct.AccountID)
	if err != nil {
		return sup, provider.MCPInventory{ProbeReason: provider.MCPProbeNoCredentials}, false, err
	}
	if !found {
		return sup, provider.MCPInventory{SettingsURL: sup.SettingsURL, ProbeReason: provider.MCPProbeNoCredentials}, false,
			protocol.Conflict("no saved sign-in for this account").Because(provider.CodeAuthFailed)
	}
	inv, err = callWithRefresh(ctx, s, acct.AccountID, adapter, cred, func(c string) (provider.MCPInventory, error) {
		var out provider.MCPInventory
		err := s.withBrowserOp(ctx, adapter, c, acct.AccountID, true, func() error {
			var rerr error
			out, rerr = reader.RemoteMCPConnectors(ctx, c)
			return rerr
		})
		return out, err
	})
	if err != nil {
		s.observe(acct.AccountID, err)
		code := provider.CodeOf(err)
		reason := inv.ProbeReason
		if reason == "" {
			reason = provider.MCPProbeReasonOfCode(code)
		}
		if reason == "" {
			reason = provider.MCPProbeBrowserError
		}
		return sup, provider.MCPInventory{SettingsURL: sup.SettingsURL, ProbeReason: reason}, false,
			protocol.Failure(code, "remote MCP check failed: "+code).Because(code)
	}
	if inv.SettingsURL == "" {
		inv.SettingsURL = sup.SettingsURL
	}
	if !inv.Read {
		// The page was not recognized: what was scraped from it is not to be trusted.
		inv.Connectors = nil
		if inv.ProbeReason == "" {
			inv.ProbeReason = provider.MCPProbeUnrecognized
		}
	}
	return sup, inv, inv.Read, nil
}

// OpenMCPSettings opens the account's connector settings page in its own browser and brings it to the front, for
// the owner to add a connector and sign in to it. Nothing on the page is clicked or typed.
func (s *Space) OpenMCPSettings(ctx context.Context, id string) error {
	acct, err := s.requireAccount(ctx, id)
	if err != nil {
		return err
	}
	adapter, err := s.adapter(acct.Provider)
	if err != nil {
		return err
	}
	opener, ok := provider.As[provider.MCPSettingsOpener](adapter, provider.CapMCPSettings)
	if !ok || !s.CanOpenMCPSettings(acct.Provider) {
		return protocol.Unsupported("这个账号的 Agent 不能在电脑浏览器里打开连接器设置页")
	}
	if acct.Status == protocol.AccountPaused {
		return protocol.Conflict("这个账号已暂停，Ensemble 不会操作它的浏览器").Because(protocol.ReasonAccountPaused)
	}
	cred, found, err := s.vault.Get(ctx, acct.AccountID)
	if err != nil {
		return err
	}
	if !found {
		return protocol.Conflict("这个账号没有保存的登录").Because(provider.CodeAuthFailed)
	}
	if err := s.withBrowserOp(ctx, adapter, cred, acct.AccountID, true, func() error {
		return opener.OpenMCPSettings(ctx, cred)
	}); err != nil {
		code := provider.CodeOf(err)
		return protocol.Failure(code, "open connector settings failed: "+code).Because(code)
	}
	return nil
}

// mcpReader is the adapter's connector reader when its agent's service takes remote MCP servers and the adapter can
// read them for this provider (a browser adapter answers for every site it drives, only some of which can).
func (s *Space) mcpReader(providerName string) (provider.Adapter, provider.MCPConnectorReader, bool) {
	adapter, err := s.adapter(providerName)
	if err != nil {
		return nil, nil, false
	}
	r, ok := provider.As[provider.MCPConnectorReader](adapter, provider.CapMCPRead)
	if !ok {
		return adapter, nil, false
	}
	sup := r.RemoteMCP()
	return adapter, r, sup.Level != "" && sup.Usable()
}

// CanProbeRemoteMCP says whether an account of providerName's connector settings can be read.
func (s *Space) CanProbeRemoteMCP(providerName string) bool {
	_, _, ok := s.mcpReader(providerName)
	return ok
}

// CanOpenMCPSettings says whether an account of providerName's connector settings page can be opened in its browser.
func (s *Space) CanOpenMCPSettings(providerName string) bool {
	adapter, _, ok := s.mcpReader(providerName)
	if !ok {
		return false
	}
	_, opener := provider.As[provider.MCPSettingsOpener](adapter, provider.CapMCPSettings)
	return opener
}

// CanAutoPairMCP says whether an account of providerName can be paired with Ensemble's reverse MCP gateway in its
// browser (provider.MCPAutoPairer).
func (s *Space) CanAutoPairMCP(providerName string) bool {
	adapter, err := s.adapter(providerName)
	if err != nil {
		return false
	}
	_, ok := provider.As[provider.MCPAutoPairer](adapter, provider.CapMCPPair)
	return ok
}

// AutoPairRemoteMCP adds Ensemble's reverse MCP gateway as a connector on the account's agent, in the owner's own
// browser, and signs it in with a pairing code from mint (provider.RunMCPAutoPair: mint runs only once the browser is
// on the gateway's own authorization page). It never types a password, a 2FA code or a passkey; a sign-in, a human
// check, a busy browser or an unknown page stops it with the stage it reached.
func (s *Space) AutoPairRemoteMCP(ctx context.Context, id string, req provider.MCPPairRequest, mint provider.MCPPairMint) (provider.MCPPairStage, error) {
	acct, err := s.requireAccount(ctx, id)
	if err != nil {
		return provider.MCPPairStage{State: provider.MCPPairFailed}, err
	}
	adapter, err := s.adapter(acct.Provider)
	if err != nil {
		return provider.MCPPairStage{State: provider.MCPPairUnsupported}, err
	}
	pairer, ok := provider.As[provider.MCPAutoPairer](adapter, provider.CapMCPPair)
	if !ok {
		return provider.MCPPairStage{State: provider.MCPPairUnsupported}, protocol.Unsupported("this account's agent cannot be paired automatically")
	}
	if acct.Status == protocol.AccountPaused {
		return provider.MCPPairStage{State: provider.MCPPairFailed}, protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
	}
	cred, found, err := s.vault.Get(ctx, acct.AccountID)
	if err != nil {
		return provider.MCPPairStage{State: provider.MCPPairFailed}, err
	}
	if !found {
		return provider.MCPPairStage{State: provider.MCPPairSignedOut}, protocol.Conflict("no saved sign-in for this account").Because(provider.CodeAuthFailed)
	}
	var st provider.MCPPairStage
	err = s.withBrowserOp(ctx, adapter, cred, acct.AccountID, true, func() error {
		var rerr error
		st, rerr = provider.RunMCPAutoPair(ctx, pairer, cred, req, mint)
		return rerr
	})
	if err != nil && (st.State == "" || !st.State.Stopped()) {
		st.State = provider.MCPPairFailed
		switch provider.CodeOf(err) {
		case provider.CodeBrowserBusy:
			st.State = provider.MCPPairBrowserBusy
		case provider.CodeAuthFailed:
			st.State = provider.MCPPairSignedOut
		case provider.CodeHumanCheck:
			st.State = provider.MCPPairHumanCheck
		}
	}
	return st, err
}
