// Package mcpgw is Ensemble's reverse MCP gateway: a sidecar (`personal-agent-club mcp-gateway`) that lets a cloud
// agent (Claude, ChatGPT, Gemini, Manus, ...) connect to Ensemble as a remote MCP server and use a small, tiered tool
// set: pull its inbox and context (L0), report status (L0), put artifacts (L1), and ask for a hand-off to another
// agent (L2, queued for the owner's approval in Persona).
//
// It is a separate process with its own port, its own database (mcp-gateway.db) and its own staging directory
// (mcp-staging/). It never takes club.lock, never opens club.key or credentials.enc, never holds a GitHub token that
// can write and never sends GitHub anything but a GET (see github.go), and serves only four route
// prefixes: /.well-known/, /oauth/, /mcp and /upload/. Nothing of the protocol server (/v1/spaces/...) or the Web Hub
// is mounted. The extension, inside Persona's sandbox, talks to it only through mcp-gateway.db.
package mcpgw

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config is what a gateway needs.
type Config struct {
	// Issuer is the public base URL clients reach the gateway at (https, no path, no query): the OAuth issuer, and
	// Issuer+"/mcp" is the protected resource. Plain http is accepted for loopback hosts only (tests, local use).
	Issuer string
	// Store is mcp-gateway.db.
	Store *Store
	// Accounts says whether a bound account may be used; asked on every request.
	Accounts AccountChecker
	// StagingDir is the quarantine area artifacts land in (<data>/mcp-staging).
	StagingDir string
	// ExtraRedirectHosts are exact redirect hosts allowed in client registration beyond DefaultRedirectHosts.
	ExtraRedirectHosts []string
	// Version is reported in serverInfo.
	Version string
	// Now is the clock (tests); nil is time.Now.
	Now func() time.Time
	// Log gets what happened, never a token, a code or a ticket.
	Log *slog.Logger
	// TrustedProxies are the reverse proxies whose X-Forwarded-For is believed when the peer is one of them, so
	// per-client rate limits see the real client behind a local TLS proxy. Empty (the default): the header is ignored
	// and the peer address is the client.
	TrustedProxies []netip.Prefix
	// GitHubToken is the optional read-only GitHub token (from -github-ro-token-file, checked by
	// LoadGitHubTokenFile). Empty: public allowlisted repositories only. It is attached only to GET requests to
	// GitHubAPIBase for repositories on the calling account's allowlist, and never logged.
	GitHubToken string
	// Tailscale is this computer's Tailscale, for the one-click Funnel (funnel.go); nil switches the Funnel off.
	Tailscale Tailscale
	// FunnelTarget is the local URL a Funnel publishes (the gateway's own listener, http://127.0.0.1:<port>).
	FunnelTarget string
}

// Gateway serves the four route prefixes.
type Gateway struct {
	cfg        Config
	issuer     string
	resource   string
	redirects  map[string]bool
	sessionKey []byte
	limits     *limiter
	now        func() time.Time
	log        *slog.Logger
	extractMu  sync.Mutex // one archive unpacked at a time, so concurrent uploads cannot overrun the quota
	gh         *ghClient  // read-only GitHub access (GET only, GitHubAPIBase only)
	rejected   rejects    // requests turned away while the pairing window is closed, until the next AuditTick
	// windowBudget and windowMaxFail are windowPerAddress and MaxWindowFailures (tests raise them).
	windowBudget, windowMaxFail int
	// funnelIssuer is the live Tailscale Funnel address the gateway also answers on ("" when off).
	funnelIssuer  atomic.Value
	funnelSeen    int64     // the owner's last Funnel request FunnelTick acted on (desired_at)
	funnelChecked time.Time // when FunnelTick last looked at Tailscale
	// inboxWaits counts ensemble_inbox_pull long polls per account. inboxPollEvery is how often a waiting pull looks
	// again and inboxWaitUnit is one wait_sec (real time, not Config.Now: tests shorten both).
	inboxWaits                    waiters
	inboxPollEvery, inboxWaitUnit time.Duration
	// funnelLoopbackTrust is true while the gateway's own Tailscale Funnel is live: tailscaled forwards the public
	// Funnel traffic from a loopback peer and overwrites X-Forwarded-For with the real source, so that loopback
	// peer is trusted for clientIP keys without an explicit -trusted-proxy (#115).
	funnelLoopbackTrust atomic.Bool
}

// CheckIssuer validates an issuer URL and returns it canonical (no trailing slash).
func CheckIssuer(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("issuer must be an absolute URL without user info, query or fragment: %q", raw)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("issuer must not have a path (the gateway serves /.well-known, /oauth, /mcp and /upload at its root)")
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("issuer must be https (plain http only for a loopback address)")
		}
	default:
		return "", fmt.Errorf("issuer must be https")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// New builds a gateway.
func New(cfg Config) (*Gateway, error) {
	issuer, err := CheckIssuer(cfg.Issuer)
	if err != nil {
		return nil, err
	}
	if cfg.Store == nil || cfg.Accounts == nil {
		return nil, errors.New("mcpgw: Store and Accounts are required")
	}
	redirects := map[string]bool{}
	for _, h := range DefaultRedirectHosts {
		redirects[h] = true
	}
	for _, h := range cfg.ExtraRedirectHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || strings.ContainsAny(h, "/:*?#@ ") {
			return nil, fmt.Errorf("redirect host %q must be a bare host name", h)
		}
		redirects[h] = true
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	key, err := cfg.Store.secret(context.Background(), "session_hmac_key", 32)
	if err != nil {
		return nil, err
	}
	g := &Gateway{cfg: cfg, issuer: issuer, resource: issuer + "/mcp", redirects: redirects, sessionKey: key,
		limits: newLimiter(), now: now, log: log, windowBudget: windowPerAddress, windowMaxFail: MaxWindowFailures, gh: newGHClient(GitHubAPIBase, cfg.GitHubToken, nil),
		inboxPollEvery: time.Second, inboxWaitUnit: time.Second}
	g.sweepIncoming()
	g.setFunnelIssuer("")
	if f, err := cfg.Store.Funnel(context.Background()); err == nil && cfg.Tailscale != nil {
		g.setFunnelIssuer(liveURL(f))
	}
	return g, nil
}

// sweepIncoming removes upload parts a crash left in <staging>/.incoming: any .part older than uploadingHold belongs to
// a ticket whose reservation has already lapsed, so nothing will ever finish or count it.
func (g *Gateway) sweepIncoming() {
	if g.cfg.StagingDir == "" {
		return
	}
	dir := filepath.Join(g.cfg.StagingDir, ".incoming")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := g.now().Add(-uploadingHold)
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err == nil {
			g.log.Info("mcp gateway: removed a stale upload part", "file", e.Name())
		}
	}
}

// Resource is the protected resource's canonical URL (RFC 8707).
func (g *Gateway) Resource() string { return g.resource }

// Issuer is the authorization server's issuer.
func (g *Gateway) Issuer() string { return g.issuer }

// Handler is the gateway's HTTP handler: the four prefixes (/mcp with its read-only twin /mcp/ro) and nothing else.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	// Pairing-only endpoints exist only while the pairing window is open (window.go); the bare prefixes never
	// redirect to them, so nothing tells them apart from a path that does not exist.
	mux.HandleFunc("/.well-known/", g.pairingOnly(g.wellKnown))
	mux.HandleFunc("/.well-known", http.NotFound)
	mux.HandleFunc("/oauth/", g.oauth)
	mux.HandleFunc("/oauth", http.NotFound)
	mux.HandleFunc(MCPPath, g.mcp)
	mux.HandleFunc(MCPReadOnlyPath, g.mcp) // the same server, forced read-only (profile.go)
	mux.HandleFunc("/upload/", g.upload)
	mux.HandleFunc("/upload", http.NotFound) // no redirect to /upload/
	return securityHeaders(mux)
}

// baseCSP is every response's Content-Security-Policy. The authorization page widens form-action to exactly the one
// redirect origin it has checked (authorizeCSP), because browsers apply form-action to the 302 the form's POST answers
// with: without it the redirect to the client's callback is blocked after the pairing code was already spent.
const baseCSP = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// authorizeCSP is baseCSP with form-action also allowing the origin of redirect, a URI CheckRedirectURI accepted.
// Google's OAuth redirector responds with a 302 to Gemini, which Chromium checks against the form's form-action.
func authorizeCSP(redirect string) string {
	u, err := url.Parse(redirect)
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.ContainsAny(u.Host, " ;,'\"") {
		return baseCSP
	}
	formAction := "'self' https://" + u.Host
	switch strings.ToLower(u.Hostname()) {
	case "oauth-redirect.googleusercontent.com",
		"oauth-redirect-sandbox.googleusercontent.com",
		"oauth-redirect-test.googleusercontent.com":
		formAction += " https://gemini.google.com"
	}
	return "default-src 'none'; style-src 'unsafe-inline'; form-action " + formAction +
		"; base-uri 'none'; frame-ancestors 'none'"
}

// Request body deadlines: an upload may stream for minutes, everything else is a small form or JSON body. Variables
// only so tests can shorten them.
var (
	uploadReadTimeout = 10 * time.Minute
	smallReadTimeout  = 60 * time.Second
)

// setReadDeadline bounds how long the request body may take to arrive (a slow-loris client holding a claimed ticket
// or a connection). Recorders in tests do not support it; that is ignored.
func setReadDeadline(w http.ResponseWriter, d time.Duration) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(d))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", baseCSP)
		next.ServeHTTP(w, r)
	})
}

// ParseTrustedProxy reads a -trusted-proxy value: an IP address or a CIDR prefix.
func ParseTrustedProxy(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func (g *Gateway) trusted(a netip.Addr) bool {
	a = a.Unmap()
	// A live Funnel is published by this gateway itself: tailscaled connects from loopback and sets
	// X-Forwarded-For to the real public client (Header.Set, so a client cannot forge it).
	if g.funnelLoopbackTrust.Load() && a.IsLoopback() {
		return true
	}
	for _, p := range g.cfg.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// proxyXFFTrusted says whether clientIP may read X-Forwarded-For at all: an explicit trusted-proxy list, or the
// loopback peer of the gateway's own live Funnel.
func (g *Gateway) proxyXFFTrusted() bool {
	return len(g.cfg.TrustedProxies) > 0 || g.funnelLoopbackTrust.Load()
}

// clientIP is the rate-limit key for a request: the peer address, unless the peer is a trusted proxy, in which case
// it is the right-most X-Forwarded-For address that is not itself a trusted proxy (entries further left are the
// client's own say and are not believed). Without a trusted proxy (and no live Funnel) the header is never read.
func (g *Gateway) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !g.proxyXFFTrusted() || !g.trusted(peer) {
		return host
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return host // a garbled chain: fall back to the proxy itself
		}
		if !g.trusted(a) {
			return a.Unmap().String()
		}
	}
	return host
}

// limiter is a fixed-window counter per key, in memory: abuse brakes that never lock anything globally.
type limiter struct {
	mu sync.Mutex
	m  map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func newLimiter() *limiter { return &limiter{m: map[string]*window{}} }

// allow counts one event for key and says whether it is within max per per.
func (l *limiter) allow(key string, max int, per time.Duration, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) > 10000 {
		for k, w := range l.m {
			if now.Sub(w.start) > time.Hour {
				delete(l.m, k)
			}
		}
	}
	w := l.m[key]
	if w == nil || now.Sub(w.start) >= per {
		w = &window{start: now}
		l.m[key] = w
	}
	w.n++
	return w.n <= max
}
