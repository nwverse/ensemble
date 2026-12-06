package provider

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

// Automated pairing of an agent with Ensemble's own reverse MCP gateway (internal/mcpgw), in the owner's signed-in
// browser. It runs in two steps, so a pairing code exists only once the browser is on the gateway's own page:
//
//  1. BeginMCPPair adds the gateway as a custom connector on the agent's connector settings page (name "Ensemble",
//     server URL <issuer>/mcp) and follows the connector's OAuth sign-in until the browser shows the gateway's
//     authorization page. It types nothing but the connector's name and URL, and never a password, a 2FA code or a
//     passkey; a sign-in page, a human check, a busy tab or a layout it does not recognize stops it.
//  2. RunMCPAutoPair checks where the browser stopped: the authorization page's origin must equal the gateway
//     issuer's origin, byte for byte, and its path be /oauth/authorize. Only then is mint called for a fresh one-time
//     pairing code, and FinishMCPPair types it into that page's own form, after checking the origin once more in
//     the page itself. A code is never minted for, nor typed on, any other host.

// MCPPairRequest is what an automated pairing connects to.
type MCPPairRequest struct {
	// ServerURL is the connector's server URL: the gateway's <issuer>/mcp.
	ServerURL string
	// IssuerOrigin is the gateway issuer's origin (scheme://host[:port]), the only origin a code may be typed on.
	IssuerOrigin string
	// Name is the connector's name on the agent's page ("Ensemble").
	Name string
}

// MCPPairState is where an automated pairing stopped.
type MCPPairState string

// Pairing states. MCPPairAuthorize is BeginMCPPair's success (the browser waits on the gateway's authorization page);
// MCPPairSubmitted is FinishMCPPair's (the code was accepted and the browser went back to the agent). Every other
// state stops the pairing for that account, with the manual steps as the fallback.
const (
	MCPPairAuthorize      MCPPairState = "authorize"
	MCPPairSubmitted      MCPPairState = "submitted"
	MCPPairAlready        MCPPairState = "already_connected"
	MCPPairSignedOut      MCPPairState = "signed_out"
	MCPPairHumanCheck     MCPPairState = "human_check"
	MCPPairBrowserBusy    MCPPairState = "browser_busy"
	MCPPairUnrecognized   MCPPairState = "unrecognized_layout"
	MCPPairPlanBlocked    MCPPairState = "plan_blocked"
	MCPPairOriginMismatch MCPPairState = "origin_mismatch"
	MCPPairCodeRejected   MCPPairState = "code_rejected"
	MCPPairWrongAccount   MCPPairState = "wrong_account"
	MCPPairUnsupported    MCPPairState = "unsupported"
	MCPPairFailed         MCPPairState = "failed"
)

// Stopped says whether s ends the pairing short of success.
func (s MCPPairState) Stopped() bool { return s != MCPPairAuthorize && s != MCPPairSubmitted }

// MCPPairStage is one step's answer. Origin and Path are where the browser was (no query, no fragment).
type MCPPairStage struct {
	State       MCPPairState `json:"state"`
	Origin      string       `json:"origin,omitempty"`
	Path        string       `json:"path,omitempty"`
	SettingsURL string       `json:"settings_url,omitempty"`
	// Detail is a short machine-readable note (which button was missing, the plan gate's words), never page content
	// beyond a few words.
	Detail string `json:"detail,omitempty"`
}

// MCPAutoPairer is a provider that can add the gateway as a connector and drive its sign-in in the owner's browser.
type MCPAutoPairer interface {
	BeginMCPPair(ctx context.Context, credential string, req MCPPairRequest) (MCPPairStage, error)
	FinishMCPPair(ctx context.Context, credential string, req MCPPairRequest, code string) (MCPPairStage, error)
}

// MCPPairSupporter says whether an MCPAutoPairer can pair this provider's accounts (a browser adapter has the
// interface for every site it drives; only some sites' pages are known).
type MCPPairSupporter interface {
	SupportsMCPPair() bool
}

// MCPPairMint issues a fresh pairing code; cancel spends it again when it was not used (nil: nothing to spend).
type MCPPairMint func(ctx context.Context) (code string, cancel func(), err error)

// ErrMCPPairRequest is a request that does not name an https (or loopback http) gateway.
var ErrMCPPairRequest = errors.New("the pairing request does not name the gateway")

// OriginOf is u's origin (scheme://host[:port], lower case), "" when u is not an absolute http(s) URL.
func OriginOf(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil || p.Host == "" || p.User != nil || (p.Scheme != "https" && p.Scheme != "http") {
		return ""
	}
	return strings.ToLower(p.Scheme + "://" + p.Host)
}

// CheckMCPPairRequest validates req: an origin, and a server URL on that origin at /mcp.
func CheckMCPPairRequest(req MCPPairRequest) error {
	o := OriginOf(req.IssuerOrigin)
	if o == "" || o != strings.TrimRight(req.IssuerOrigin, "/") || OriginOf(req.ServerURL) != o {
		return ErrMCPPairRequest
	}
	if u, _ := url.Parse(req.ServerURL); u == nil || u.Path != "/mcp" || u.RawQuery != "" || u.Fragment != "" {
		return ErrMCPPairRequest
	}
	return nil
}

// AtGatewayAuthorize says whether a stage is the gateway's own authorization page: the state, the exact origin and
// the path.
func AtGatewayAuthorize(st MCPPairStage, issuerOrigin string) bool {
	return st.State == MCPPairAuthorize && issuerOrigin != "" && st.Origin == issuerOrigin && st.Path == "/oauth/authorize"
}

// RunMCPAutoPair runs both steps on p. mint is called at most once, and only after the browser is verified to be on
// the gateway's authorization page; a code minted and then not accepted is spent again (cancel). The answer is the
// last stage reached.
func RunMCPAutoPair(ctx context.Context, p MCPAutoPairer, credential string, req MCPPairRequest, mint MCPPairMint) (MCPPairStage, error) {
	if p == nil {
		return MCPPairStage{State: MCPPairUnsupported}, nil
	}
	if err := CheckMCPPairRequest(req); err != nil {
		return MCPPairStage{State: MCPPairFailed}, err
	}
	req.IssuerOrigin = strings.TrimRight(req.IssuerOrigin, "/")
	st, err := p.BeginMCPPair(ctx, credential, req)
	if err != nil {
		if st.State == "" || !st.State.Stopped() {
			st.State = mcpPairStateOfError(err)
		}
		return st, err
	}
	if st.State != MCPPairAuthorize {
		return st, nil
	}
	if !AtGatewayAuthorize(st, req.IssuerOrigin) {
		// The browser ended on another host (or another page of the gateway): no code is minted.
		return MCPPairStage{State: MCPPairOriginMismatch, Origin: st.Origin, Path: st.Path, SettingsURL: st.SettingsURL}, nil
	}
	code, cancel, err := mint(ctx)
	if err != nil {
		return MCPPairStage{State: MCPPairFailed, SettingsURL: st.SettingsURL}, err
	}
	fin, err := p.FinishMCPPair(ctx, credential, req, code)
	if err != nil || fin.State != MCPPairSubmitted {
		if cancel != nil {
			cancel()
		}
		if err != nil && (fin.State == "" || !fin.State.Stopped()) {
			fin.State = mcpPairStateOfError(err)
		}
	}
	if fin.SettingsURL == "" {
		fin.SettingsURL = st.SettingsURL
	}
	return fin, err
}

func mcpPairStateOfError(err error) MCPPairState {
	switch CodeOf(err) {
	case CodeAuthFailed:
		return MCPPairSignedOut
	case CodeHumanCheck:
		return MCPPairHumanCheck
	case CodeBrowserBusy:
		return MCPPairBrowserBusy
	case CodeUnavailable:
		return MCPPairUnsupported
	}
	return MCPPairFailed
}
