// Package mcpgw is Ensemble's reverse MCP gateway: a sidecar (`personal-agent-club mcp-gateway`) that lets a cloud
// agent (Claude, ChatGPT, Gemini, Manus, ...) connect to Ensemble as a remote MCP server and use a small, tiered tool
// set: pull its inbox and context (L0), report status (L0), put artifacts (L1), and ask for a hand-off to another
// agent (L2, queued for the owner's approval in Persona).
//
// It is a separate process with its own port, its own database (mcp-gateway.db) and its own staging directory
// (mcp-staging/). It never takes club.lock, never opens club.key or credentials.enc, and serves only four route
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
	"strings"
	"sync"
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
	return &Gateway{cfg: cfg, issuer: issuer, resource: issuer + "/mcp", redirects: redirects, sessionKey: key,
		limits: newLimiter(), now: now, log: log}, nil
}

// Resource is the protected resource's canonical URL (RFC 8707).
func (g *Gateway) Resource() string { return g.resource }

// Issuer is the authorization server's issuer.
func (g *Gateway) Issuer() string { return g.issuer }

// Handler is the gateway's HTTP handler: the four prefixes and nothing else.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/", g.wellKnown)
	mux.HandleFunc("/oauth/", g.oauth)
	mux.HandleFunc("/mcp", g.mcp)
	mux.HandleFunc("/upload/", g.upload)
	mux.HandleFunc("/upload", http.NotFound) // no redirect to /upload/
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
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
	for _, p := range g.cfg.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientIP is the rate-limit key for a request: the peer address, unless the peer is a trusted proxy, in which case
// it is the right-most X-Forwarded-For address that is not itself a trusted proxy (entries further left are the
// client's own say and are not believed). Without trusted proxies the header is never read.
func (g *Gateway) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || len(g.cfg.TrustedProxies) == 0 || !g.trusted(peer) {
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
