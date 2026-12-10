package mcpgw

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// DefaultRedirectHosts are the exact hosts a registered client's redirect URIs may point at: the OAuth callbacks of
// the cloud agents that connect remote MCP servers. Anything else is refused with 403 at registration. A host matches
// only exactly (no subdomains, no suffix match) and only over https on the default port.
var DefaultRedirectHosts = []string{
	"claude.ai",
	"chatgpt.com",
	"oauth-redirect.googleusercontent.com",
	"oauth-redirect-sandbox.googleusercontent.com",
	"oauth-redirect-test.googleusercontent.com",
	"gemini.google.com",
	"manus.im",
}

// Limits of the authorization server's inputs.
const (
	maxFormBytes     = 64 << 10
	maxRedirectURIs  = 10
	maxClients       = 500
	maxStateBytes    = 8 << 10
	registerPerHour  = 20
	authorizePer10m  = 30
	tokenPerMinute   = 60
	verifierMinBytes = 43
	verifierMaxBytes = 128
)

var pkceRe = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

// --- metadata (RFC 9728, RFC 8414) ---

func (g *Gateway) wellKnown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	iss := g.issuerFor(r)
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp":
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":                 iss + "/mcp",
			"authorization_servers":    []string{iss},
			"scopes_supported":         scopesSupported,
			"bearer_methods_supported": []string{"header"},
			"resource_name":            "Ensemble",
		})
	case "/.well-known/oauth-protected-resource" + MCPReadOnlyPath:
		// The read-only endpoint (profile.go): the same authorization server and scopes; tokens stay bound to /mcp.
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":                 iss + MCPReadOnlyPath,
			"authorization_servers":    []string{iss},
			"scopes_supported":         scopesSupported,
			"bearer_methods_supported": []string{"header"},
			"resource_name":            "Ensemble (read-only)",
		})
	case "/.well-known/oauth-authorization-server":
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                         iss,
			"authorization_endpoint":                         iss + "/oauth/authorize",
			"token_endpoint":                                 iss + "/oauth/token",
			"registration_endpoint":                          iss + "/oauth/register",
			"response_types_supported":                       []string{"code"},
			"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"none", "client_secret_post", "client_secret_basic"},
			"scopes_supported":                               scopesSupported,
			"authorization_response_iss_parameter_supported": true,
		})
	default:
		http.NotFound(w, r)
	}
}

func (g *Gateway) resourceMetadataURL(r *http.Request) string {
	if r.URL.Path == MCPReadOnlyPath {
		return g.issuerFor(r) + "/.well-known/oauth-protected-resource" + MCPReadOnlyPath
	}
	return g.issuerFor(r) + "/.well-known/oauth-protected-resource/mcp"
}

// pairFail counts a failed pairing attempt against the open pairing window (window.go).
func (g *Gateway) pairFail(r *http.Request, why string) {
	g.windowFail(r.Context(), g.window(r), why)
}

func (g *Gateway) oauth(w http.ResponseWriter, r *http.Request) {
	setReadDeadline(w, smallReadTimeout)
	switch r.URL.Path {
	case "/oauth/register":
		g.pairingOnly(g.register)(w, r)
	case "/oauth/authorize":
		g.pairingOnly(g.authorize)(w, r)
	case "/oauth/token":
		g.token(w, r)
	default:
		http.NotFound(w, r)
	}
}

// --- dynamic client registration (RFC 7591), redirect hosts allow-listed ---

type registerRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

// CheckRedirectURI says whether u may be a registered redirect: https, default port, no user info or fragment, and
// the host exactly one of allowed.
func CheckRedirectURI(raw string, allowed map[string]bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	host := u.Hostname()
	if host != strings.ToLower(host) || strings.HasSuffix(host, ".") {
		return false
	}
	return allowed[host]
}

func redirectHostForLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func (g *Gateway) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST only")
		return
	}
	if !g.limits.allow("register:"+g.clientIP(r), registerPerHour, time.Hour, g.now()) {
		g.log.Warn("mcp gateway: client registration rate limited", "reason", "rate_limited")
		// The per-peer hourly bucket already answers the overflow with 429; a rate overflow is not a rejected
		// registration attempt and must not feed the global MaxWindowFailures guard (#115).
		oauthError(w, http.StatusTooManyRequests, "invalid_request", "too many registrations; try again later")
		return
	}
	var req registerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxFormBytes)).Decode(&req); err != nil {
		g.log.Warn("mcp gateway: client registration rejected", "reason", "invalid_json")
		g.pairFail(r, "register_rejected")
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "the body must be JSON client metadata")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURIs {
		g.log.Warn("mcp gateway: client registration rejected", "reason", "invalid_redirect_uri_count", "count", len(req.RedirectURIs))
		g.pairFail(r, "register_rejected")
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "one to ten redirect_uris are required")
		return
	}
	for _, u := range req.RedirectURIs {
		if !CheckRedirectURI(u, g.redirects) {
			// Not a cloud agent's known callback: refused outright. Log hostname only, never paths or queries.
			g.log.Warn("mcp gateway: client registration rejected", "reason", "redirect_host_not_allowed", "host", redirectHostForLog(u), "count", len(req.RedirectURIs))
			g.pairFail(r, "register_rejected")
			oauthError(w, http.StatusForbidden, "invalid_redirect_uri", "redirect URI host is not on the gateway's allow list")
			return
		}
	}
	method := req.TokenEndpointAuthMethod
	if method == "" {
		method = "client_secret_basic"
	}
	if method != "none" && method != "client_secret_post" && method != "client_secret_basic" {
		g.log.Warn("mcp gateway: client registration rejected", "reason", "unsupported_auth_method", "method", method)
		g.pairFail(r, "register_rejected")
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "token_endpoint_auth_method must be none, client_secret_post or client_secret_basic")
		return
	}
	for _, gt := range req.GrantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			g.log.Warn("mcp gateway: client registration rejected", "reason", "unsupported_grant_type", "grant_type", gt)
			g.pairFail(r, "register_rejected")
			oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "only authorization_code and refresh_token grants")
			return
		}
	}
	for _, rt := range req.ResponseTypes {
		if rt != "code" {
			g.log.Warn("mcp gateway: client registration rejected", "reason", "unsupported_response_type", "response_type", rt)
			g.pairFail(r, "register_rejected")
			oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "only the code response type")
			return
		}
	}
	name := req.ClientName
	if len([]rune(name)) > 100 {
		name = string([]rune(name)[:100])
	}
	now := g.now()
	c := Client{ClientID: newID("cli_"), AuthMethod: method, Name: name, RedirectURIs: req.RedirectURIs, CreatedAt: now.UnixMilli()}
	var secret string
	if method != "none" {
		secret = randomToken("egw_cs_", 32)
		c.SecretHash = hashHex(secret)
	}
	// Registration needs no credentials, so the registry makes room by itself: clients that never paired are
	// reclaimed, and only a registry of maxClients clients that all hold live tokens is full.
	if err := g.cfg.Store.registerClient(r.Context(), c, maxClients, now); err != nil {
		if errors.Is(err, errRegistryFull) {
			oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "client registry is full")
			return
		}
		oauthError(w, http.StatusInternalServerError, "server_error", "could not register")
		return
	}
	g.log.Info("mcp gateway: client registered", "client", c.ClientID, "name", name)
	out := map[string]any{
		"client_id":                  c.ClientID,
		"client_id_issued_at":        now.Unix(),
		"client_name":                name,
		"redirect_uris":              c.RedirectURIs,
		"token_endpoint_auth_method": method,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	}
	if secret != "" {
		out["client_secret"] = secret
		out["client_secret_expires_at"] = 0
	}
	writeJSON(w, http.StatusCreated, out)
}

// --- authorization endpoint: a pairing code instead of any password ---

type authorizeParams struct {
	ClientID, RedirectURI, ResponseType, CodeChallenge, CodeChallengeMethod, State, Resource, Scope string
}

func authorizeParamsOf(v url.Values) authorizeParams {
	return authorizeParams{ClientID: v.Get("client_id"), RedirectURI: v.Get("redirect_uri"), ResponseType: v.Get("response_type"),
		CodeChallenge: v.Get("code_challenge"), CodeChallengeMethod: v.Get("code_challenge_method"), State: v.Get("state"),
		Resource: v.Get("resource"), Scope: v.Get("scope")}
}

// canonicalResource is a resource indicator compared with the gateway's: lower-case scheme and host, the default
// https port dropped, no trailing slash. User info, a query or a fragment make it no resource ("").
func canonicalResource(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return ""
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if scheme == "https" && u.Port() == "443" {
		host = strings.TrimSuffix(host, ":443")
	}
	return scheme + "://" + host + strings.TrimSuffix(u.EscapedPath(), "/")
}

// resourceOK is whether a client's resource parameter names this gateway at the address the request came in on
// (iss): absent, the protected resource itself, or the issuer's root (clients that derive the resource from the
// server's origin), or the read-only endpoint /mcp/ro (a client configured with it). Each is bound to iss+"/mcp":
// /mcp/ro narrows what a token may do per request, it is not a separate audience.
func (g *Gateway) resourceOK(iss, raw string) bool {
	if raw == "" {
		return true
	}
	c := canonicalResource(raw)
	return c != "" && (c == iss+"/mcp" || c == iss+MCPReadOnlyPath || c == iss)
}

// checkAuthorize validates the request. A bad client or redirect is shown on the page (never redirected to); any
// other problem is sent back to the redirect.
func (g *Gateway) checkAuthorize(r *http.Request, p authorizeParams) (redirectOK bool, code, desc string) {
	c, err := g.cfg.Store.client(r.Context(), p.ClientID)
	if err != nil {
		return false, "invalid_client", "unknown client"
	}
	registered := false
	for _, u := range c.RedirectURIs {
		if u == p.RedirectURI {
			registered = true
		}
	}
	if !registered || !CheckRedirectURI(p.RedirectURI, g.redirects) {
		return false, "invalid_request", "redirect_uri is not registered for this client"
	}
	switch {
	case p.ResponseType != "code":
		return true, "unsupported_response_type", "response_type must be code"
	case p.CodeChallengeMethod != "S256":
		return true, "invalid_request", "PKCE with code_challenge_method=S256 is required"
	case !pkceRe.MatchString(p.CodeChallenge) || len(p.CodeChallenge) != 43:
		return true, "invalid_request", "code_challenge must be a base64url SHA-256"
	case !g.resourceOK(g.issuerFor(r), p.Resource):
		return true, "invalid_target", "resource must be " + g.issuerFor(r) + "/mcp"
	case len(p.State) > maxStateBytes:
		return true, "invalid_request", "state is too long"
	}
	return true, "", ""
}

func redirectWith(w http.ResponseWriter, r *http.Request, redirect string, params map[string]string) {
	u, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "bad redirect", http.StatusBadRequest)
		return
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

var authorizePage = template.Must(template.New("authorize").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Ensemble · 连接</title>
<style>body{font:16px system-ui,sans-serif;max-width:32rem;margin:3rem auto;padding:0 1rem;color:#222}
input[type=text]{font:1.2rem ui-monospace,monospace;width:100%;padding:.5rem;box-sizing:border-box;letter-spacing:.05em}
button{margin-top:1rem;font-size:1rem;padding:.5rem 1.2rem}.err{color:#b00}.muted{color:#666;font-size:.9rem}</style></head>
<body><h1>连接到 Ensemble</h1>
<p><b>{{.ClientName}}</b> 想以一个 Ensemble 账号的身份连接（只能用这个账号的收件箱、上下文、状态上报{{if .Hint}}，{{.Hint}}{{end}}）。</p>
<p class="muted">在 Ensemble 的「反向 MCP 网关」页为这个账号生成配对码（或在运行 Ensemble 的电脑上执行 <code>personal-agent-club mcp-pair -account &lt;账号&gt; -tier L0|L1|L2</code>），把配对码（10 分钟内有效，只能用一次）填在下面。</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post" action="/oauth/authorize">
{{range $k, $v := .Hidden}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<label>配对码 / Pairing code<br><input type="text" name="pair_code" autocomplete="off" autocapitalize="characters" spellcheck="false" required></label>
<button type="submit">连接</button></form>
<p class="muted">Redirects to: {{.Redirect}}</p></body></html>`))

func (g *Gateway) renderAuthorize(w http.ResponseWriter, r *http.Request, p authorizeParams, status int, msg string) {
	name := p.ClientID
	if c, err := g.cfg.Store.client(r.Context(), p.ClientID); err == nil && c.Name != "" {
		name = c.Name
	}
	hidden := map[string]string{"client_id": p.ClientID, "redirect_uri": p.RedirectURI, "response_type": p.ResponseType,
		"code_challenge": p.CodeChallenge, "code_challenge_method": p.CodeChallengeMethod, "state": p.State,
		"resource": p.Resource, "scope": p.Scope}
	// Only reached once checkAuthorize accepted the client and its redirect: the form may post, and be redirected, to
	// exactly that redirect's origin.
	w.Header().Set("Content-Security-Policy", authorizeCSP(p.RedirectURI))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = authorizePage.Execute(w, map[string]any{"ClientName": name, "Hidden": hidden, "Error": msg, "Redirect": p.RedirectURI,
		"Hint": "配对码决定它能做的事：L0 只读与上报，L1 还能上传产物，L2 还能申请交接"})
}

func (g *Gateway) authorize(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		p := authorizeParamsOf(r.URL.Query())
		ok, code, desc := g.checkAuthorize(r, p)
		if code != "" {
			if !ok {
				http.Error(w, desc, http.StatusBadRequest)
				return
			}
			redirectWith(w, r, p.RedirectURI, map[string]string{"error": code, "error_description": desc, "state": p.State, "iss": g.issuerFor(r)})
			return
		}
		g.renderAuthorize(w, r, p, http.StatusOK, "")
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		p := authorizeParamsOf(r.PostForm)
		ok, code, desc := g.checkAuthorize(r, p)
		if ok {
			// The redirect is registered and allow-listed: the 302 to it must not be blocked by form-action.
			w.Header().Set("Content-Security-Policy", authorizeCSP(p.RedirectURI))
		}
		if code != "" {
			if !ok {
				http.Error(w, desc, http.StatusBadRequest)
				return
			}
			redirectWith(w, r, p.RedirectURI, map[string]string{"error": code, "error_description": desc, "state": p.State, "iss": g.issuerFor(r)})
			return
		}
		now := g.now()
		if !g.limits.allow("authorize:"+g.clientIP(r), authorizePer10m, 10*time.Minute, now) {
			// Per-peer authorize budget overflow: 429 only, no global window-failure count (#115).
			g.renderAuthorize(w, r, p, http.StatusTooManyRequests, "尝试太多次了，请过几分钟再试。")
			return
		}
		account, tier, err := g.cfg.Store.ConsumePair(r.Context(), r.PostForm.Get("pair_code"), now)
		if err != nil {
			if errors.Is(err, ErrPairInvalid) {
				g.pairFail(r, "wrong_pairing_code")
				g.renderAuthorize(w, r, p, http.StatusUnauthorized, "配对码不对、已用过或已过期。请重新生成一个。")
				return
			}
			http.Error(w, "server error", http.StatusInternalServerError)
			return
		}
		if err := CheckReadable(r.Context(), g.cfg.Accounts, account); err != nil {
			redirectWith(w, r, p.RedirectURI, map[string]string{"error": "access_denied",
				"error_description": "the account is removed, paused or its assistant control is off", "state": p.State, "iss": g.issuerFor(r)})
			return
		}
		authCodeValue := randomToken("egw_ac_", 32)
		if err := g.cfg.Store.putAuthCode(r.Context(), hashHex(authCodeValue), authCode{ClientID: p.ClientID,
			RedirectURI: p.RedirectURI, Challenge: p.CodeChallenge, Resource: g.issuerFor(r) + "/mcp", AccountID: account, Tier: tier,
			ExpiresAt: now.Add(AuthCodeTTL).UnixMilli()}); err != nil {
			http.Error(w, "server error", http.StatusInternalServerError)
			return
		}
		g.log.Info("mcp gateway: paired", "client", p.ClientID, "account", account, "tier", string(tier))
		redirectWith(w, r, p.RedirectURI, map[string]string{"code": authCodeValue, "state": p.State, "iss": g.issuerFor(r)})
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// --- token endpoint ---

// S256 is the PKCE challenge of a verifier.
func S256(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// authenticateClient finds the client and checks its credentials the way it registered.
func (g *Gateway) authenticateClient(r *http.Request) (Client, bool) {
	id, secret, basic := r.BasicAuth()
	if basic {
		if u, err := url.QueryUnescape(id); err == nil {
			id = u
		}
		if u, err := url.QueryUnescape(secret); err == nil {
			secret = u
		}
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	c, err := g.cfg.Store.client(r.Context(), id)
	if err != nil {
		return Client{}, false
	}
	switch c.AuthMethod {
	case "none":
		return c, secret == ""
	case "client_secret_basic", "client_secret_post":
		return c, secret != "" && equalHash(c.SecretHash, hashHex(secret))
	}
	return Client{}, false
}

// token is the token endpoint. Paired clients use it at any time to refresh, and a client that was handed an
// authorization code while the pairing window was open redeems it even if the window closed since: both prove
// themselves with the client's credentials and a live grant. While the window is closed, anything that does not
// (unknown client, wrong secret, unknown, used or expired grant, another grant type, an over-budget address) is
// answered exactly like a path that does not exist. While it is open the usual OAuth errors are given, and failed
// code exchanges count against the window.
func (g *Gateway) token(w http.ResponseWriter, r *http.Request) {
	win := g.window(r)
	grant := ""
	fail := func(status int, code, desc string, basic bool) {
		if !win.Open {
			g.hide(w, r)
			return
		}
		if grant != "refresh_token" {
			g.windowFail(r.Context(), win, "token_"+code)
		}
		if basic {
			w.Header().Set("WWW-Authenticate", `Basic realm="ensemble"`)
		}
		oauthError(w, status, code, desc)
	}
	if r.Method != http.MethodPost {
		if !win.Open {
			g.hide(w, r)
			return
		}
		w.Header().Set("Allow", "POST")
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST only")
		return
	}
	now := g.now()
	if !g.limits.allow("token:"+g.clientIP(r), tokenPerMinute, time.Minute, now) {
		// The per-peer token bucket's own 429 is rate limiting, not a failed code exchange: do not count it against
		// the window's MaxWindowFailures guard (#115). A closed window still hides the endpoint.
		if !win.Open {
			g.hide(w, r)
			return
		}
		oauthError(w, http.StatusTooManyRequests, "invalid_request", "too many requests")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		fail(http.StatusBadRequest, "invalid_request", "bad form", false)
		return
	}
	grant = r.PostForm.Get("grant_type")
	client, ok := g.authenticateClient(r)
	if !ok {
		fail(http.StatusUnauthorized, "invalid_client", "client authentication failed", true)
		return
	}
	iss := g.issuerFor(r)
	if !g.resourceOK(iss, r.PostForm.Get("resource")) {
		fail(http.StatusBadRequest, "invalid_target", "resource must be "+iss+"/mcp", false)
		return
	}
	var out issued
	var err error
	switch grant {
	case "authorization_code":
		verifier := r.PostForm.Get("code_verifier")
		out, _, err = g.cfg.Store.redeemCode(r.Context(), r.PostForm.Get("code"), now, func(c authCode) error {
			switch {
			case c.ClientID != client.ClientID:
				return errInvalidGrant
			case c.RedirectURI != r.PostForm.Get("redirect_uri"):
				return errInvalidGrant
			case !pkceRe.MatchString(verifier) || !equalHash(S256(verifier), c.Challenge):
				return errInvalidGrant
			case !g.ownResource(c.Resource):
				return errInvalidGrant
			}
			return CheckReadable(r.Context(), g.cfg.Accounts, c.AccountID)
		})
	case "refresh_token":
		out, _, err = g.cfg.Store.refresh(r.Context(), r.PostForm.Get("refresh_token"), now, func(t Token) error {
			if t.ClientID != client.ClientID || !g.ownResource(t.Resource) {
				return errInvalidGrant
			}
			return CheckReadable(r.Context(), g.cfg.Accounts, t.AccountID)
		})
	default:
		fail(http.StatusBadRequest, "unsupported_grant_type", "authorization_code or refresh_token", false)
		return
	}
	switch {
	case errors.Is(err, errInvalidGrant):
		fail(http.StatusBadRequest, "invalid_grant", "the grant is invalid, expired, used or revoked", false)
		return
	case errors.Is(err, ErrAccountInactive):
		// A live grant of an account the owner paused: the credential is real, the usual answer.
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the account is removed, paused or its assistant control is off")
		return
	case err != nil:
		g.log.Warn("mcp gateway: token endpoint failed", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "try again")
		return
	}
	if grant == "authorization_code" {
		g.pairedNow(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  out.Access,
		"token_type":    "Bearer",
		"expires_in":    int(AccessTokenTTL.Seconds()),
		"refresh_token": out.Refresh,
		"scope":         out.Tier.Scope(),
	})
}
