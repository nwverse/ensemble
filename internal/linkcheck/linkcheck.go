// Package linkcheck answers one question on a computer that has not been paired yet: would Persona Link reach the
// intended hub from here? It sends no credential and changes nothing. Its results carry codes only, never an address,
// a redirect target or a response body, so they can be shared.
package linkcheck

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Status string

const (
	OK         Status = "ok"
	Failed     Status = "failed"
	Unverified Status = "unverified" // answered, but this check cannot prove the step
)

// Step is one finding. Code is stable; Text says what it means and what to do.
type Step struct {
	Name   string `json:"step"`
	Status Status `json:"status"`
	Code   string `json:"code"`
	Text   string `json:"text"`
}

type Config struct {
	Hub    *url.URL // https, with the reverse proxy's path prefix if there is one
	HubID  string   // from the hub itself, over a channel the owner trusts
	Pin    string   // the hub's public-key fingerprint, "" to trust the system's CAs
	Proxy  *url.URL // http(s) CONNECT proxy, nil to connect directly
	Closed []string // host:port targets that must not be reachable from here, through the proxy or directly
	// Timeout bounds each connection with its request. A closed target takes up to two connections, three with a proxy.
	Timeout time.Duration

	roots *x509.CertPool // tests
}

var (
	hubIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	pinPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// ParseHub accepts the hub's own HTTPS address and nothing that could carry a secret.
func ParseHub(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Opaque != "" {
		return nil, errors.New("the hub must be an https:// address")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("give the hub's address only, without a user, query or fragment (never a pairing link)")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// ParseProxy accepts what Persona Link accepts. A user name or password is refused: it would stay on the command line.
func ParseProxy(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("the proxy is not a usable address")
	}
	if strings.HasPrefix(u.Scheme, "socks") {
		return nil, errors.New("Persona Link does not support SOCKS proxies; use an HTTP proxy (tailscaled --outbound-http-proxy-listen)")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("the proxy must be http:// or https://")
	}
	if u.User != nil {
		return nil, errors.New("do not put proxy credentials on the command line")
	}
	return u, nil
}

func (c Config) Validate() error {
	if c.Hub == nil {
		return errors.New("the hub address is missing")
	}
	if !hubIDPattern.MatchString(c.HubID) {
		return errors.New("the hub ID must be the UUID the hub shows")
	}
	if c.Pin != "" && !pinPattern.MatchString(c.Pin) {
		return errors.New("the fingerprint must be 43 base64url characters")
	}
	if len(c.Closed) > 5 {
		return errors.New("at most 5 targets that must stay closed")
	}
	for _, t := range c.Closed {
		host, p, err := net.SplitHostPort(t)
		if n, perr := strconv.Atoi(p); err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
			return errors.New("a target that must stay closed is written host:port")
		}
	}
	return nil
}

// Run stops at the first step that fails: what follows would only repeat the same cause.
func Run(ctx context.Context, c Config) []Step {
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Second
	}
	steps, ok := c.health(ctx)
	if !ok {
		return steps
	}
	link := c.link(ctx)
	steps = append(steps, link)
	if link.Status == Failed {
		return steps
	}
	for _, t := range c.Closed {
		steps = append(steps, c.closed(ctx, t))
	}
	return steps
}

// Passed says whether no step failed.
func Passed(steps []Step) bool {
	for _, s := range steps {
		if s.Status == Failed {
			return false
		}
	}
	return len(steps) > 0
}

func fail(name, code, text string) *Step { return &Step{name, Failed, code, text} }

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "http" {
		return "80"
	}
	return "443"
}

// route opens a raw connection to target the way Link would: directly, or through the proxy's CONNECT.
func (c Config) route(ctx context.Context, host, targetPort string) (net.Conn, *Step) {
	var d net.Dialer
	if c.Proxy == nil {
		if net.ParseIP(host) == nil {
			if _, err := net.DefaultResolver.LookupHost(ctx, host); err != nil {
				return nil, fail("dns", "dns_failed", "The name does not resolve here. Check the address, or whether this network needs a proxy.")
			}
		}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, targetPort))
		if err != nil {
			return nil, fail("connect", "connect_failed", "No connection. The outbound policy, the access rules or the hub's port may block it.")
		}
		return conn, nil
	}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(c.Proxy.Hostname(), port(c.Proxy)))
	if err != nil {
		return nil, fail("proxy", "proxy_unreachable", "The proxy does not answer. Check that it runs and listens on that port.")
	}
	stop := closeOnDone(ctx, conn)
	defer stop()
	if c.Proxy.Scheme == "https" {
		t := tls.Client(conn, &tls.Config{ServerName: c.Proxy.Hostname(), MinVersion: tls.VersionTLS12, RootCAs: c.roots})
		if err := t.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, fail("proxy", "proxy_tls_failed", "The proxy's own certificate is not trusted here.")
		}
		conn = t
	}
	authority := net.JoinHostPort(host, targetPort)
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: authority}, Host: authority, Header: http.Header{}}
	br := bufio.NewReader(conn)
	if err := req.Write(conn); err == nil {
		var res *http.Response
		if res, err = http.ReadResponse(br, req); err == nil {
			if res.StatusCode/100 == 2 {
				return &bufferedConn{conn, br}, nil // the target may have spoken already
			}
			conn.Close()
			if res.StatusCode == http.StatusProxyAuthRequired {
				return nil, fail("proxy", "proxy_auth_required", "The proxy wants credentials. This check never sends any.")
			}
			return nil, fail("proxy", "proxy_refused", "The proxy would not open the connection. The name may not resolve there, or its rules or the network's block the target.")
		}
	}
	conn.Close()
	return nil, fail("proxy", "proxy_failed", "The proxy did not answer the CONNECT request in time.")
}

// bufferedConn gives back what was read past the proxy's answer.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// closeOnDone ends blocked reads and writes when ctx does.
func closeOnDone(ctx context.Context, conn net.Conn) (stop func() bool) {
	return context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
}

// Pin is the fingerprint Persona uses: base64url of the SHA-256 of the certificate's public key.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

var errPin = errors.New("another public key")

func (c Config) secure(ctx context.Context, conn net.Conn) (net.Conn, *Step) {
	cfg := &tls.Config{ServerName: c.Hub.Hostname(), MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}, RootCAs: c.roots}
	if c.Pin != "" {
		// The pin replaces the CA and name checks, as in Persona Link: the hub's certificate is self-signed.
		cfg.InsecureSkipVerify = true
		cfg.VerifyConnection = func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || subtle.ConstantTimeCompare([]byte(Pin(s.PeerCertificates[0])), []byte(c.Pin)) != 1 {
				return errPin
			}
			return nil
		}
	}
	t := tls.Client(conn, cfg)
	err := t.HandshakeContext(ctx)
	if err == nil {
		return t, nil
	}
	conn.Close()
	var name x509.HostnameError
	var ca x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.Is(err, errPin):
		return nil, fail("tls", "pin_mismatch", "The server holds another key than the hub's. Stop: this is not the hub you named, or something intercepts the connection.")
	case errors.As(err, &name):
		return nil, fail("tls", "certificate_name", "The certificate is for another name.")
	case errors.As(err, &ca), errors.As(err, &invalid):
		return nil, fail("tls", "certificate_untrusted", "The certificate is not trusted by this system. For a hub with its own certificate, pass its fingerprint.")
	}
	return nil, fail("tls", "tls_failed", "The TLS handshake did not complete.")
}

// get sends one request on a connection of its own and returns the answer with at most 64 KiB of its body.
func (c Config) get(ctx context.Context, path string, header http.Header) (*http.Response, []byte, *Step) {
	conn, bad := c.route(ctx, c.Hub.Hostname(), port(c.Hub))
	if bad != nil {
		return nil, nil, bad
	}
	conn, bad = c.secure(ctx, conn)
	if bad != nil {
		return nil, nil, bad
	}
	defer conn.Close()
	stop := closeOnDone(ctx, conn)
	defer stop()
	u := *c.Hub
	u.Path += path
	header.Set("User-Agent", "ensemble-link-check")
	req := &http.Request{Method: http.MethodGet, URL: &u, Host: u.Host, Header: header, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
	if err := req.Write(conn); err != nil {
		return nil, nil, fail("http", "no_answer", "The connection opened, but nothing answered the request.")
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return nil, nil, fail("http", "no_answer", "The connection opened, but nothing answered the request.")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusSwitchingProtocols {
		return res, nil, nil
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return res, body, nil
}

func isJSON(res *http.Response) bool {
	t, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	return err == nil && t == "application/json"
}

// signIn recognises a gateway in front of the hub that wants a person to sign in.
func signIn(res *http.Response) bool {
	if res.StatusCode/100 == 3 {
		return true
	}
	return (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusOK) && !isJSON(res)
}

const signInText = "A web page, redirect or sign-in gateway answered instead of the hub. Check the address and its path first. If they are right, do not turn its protection off: ask the hub's owner for a route meant for Link."

func (c Config) health(ctx context.Context) ([]Step, bool) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	res, body, bad := c.get(ctx, "/api/v1/health", http.Header{"Accept": {"application/json"}})
	if bad != nil {
		return []Step{*bad}, false
	}
	steps := []Step{{"tls", OK, "tls_ok", "Connected, and the certificate check passed."}}
	add := func(s *Step) ([]Step, bool) { return append(steps, *s), false }
	if signIn(res) {
		return add(fail("hub", "sign_in_page", signInText))
	}
	var h struct {
		OK    bool   `json:"ok"`
		HubID string `json:"hub_id"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &h) != nil || !h.OK || h.HubID == "" {
		return add(fail("hub", "not_a_hub", "Something answered, but not as a running Persona hub. Check the address and its path."))
	}
	if !strings.EqualFold(h.HubID, c.HubID) {
		return add(fail("hub", "hub_mismatch", "This is another Persona hub than the one you named. Stop and check the address."))
	}
	return append(steps, Step{"hub", OK, "hub_ok", "The intended hub answered."}), true
}

// link asks for Link's own WebSocket without a credential. The hub refuses that before it looks at the upgrade, so its
// refusal shows only that the request gets through: a proxy that drops the upgrade can look the same.
func (c Config) link(ctx context.Context) Step {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	res, _, bad := c.get(ctx, "/api/v1/link", http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"},
		"Sec-Websocket-Version": {"13"}, "Sec-Websocket-Key": {base64.StdEncoding.EncodeToString(key)}})
	if bad != nil {
		bad.Name = "link"
		return *bad
	}
	switch {
	// Hubs mark a refusal of their own; an older one still answers in JSON, which a sign-in page does not.
	case res.StatusCode == http.StatusUnauthorized && (res.Header.Get("X-Persona-Auth") == "rejected" || isJSON(res)):
		return Step{"link", Unverified, "link_refused_without_credential", "Link's address answers and asks for a credential, as it should. Whether the WebSocket upgrade gets through and the connection holds shows only after pairing."}
	case res.StatusCode == http.StatusSwitchingProtocols:
		return *fail("link", "link_open_without_credential", "The connection opened without a credential. A hub never does that: stop and check what answers here.")
	case res.StatusCode == http.StatusTooManyRequests:
		return *fail("link", "rate_limited", "The hub limits attempts from this network. Wait before you try again.")
	case signIn(res) && res.StatusCode != http.StatusOK:
		return *fail("link", "sign_in_page", signInText)
	case res.StatusCode == http.StatusForbidden:
		return *fail("link", "link_forbidden", "The hub refuses Link on this route, for example because a reverse proxy does not say it received HTTPS.")
	}
	return *fail("link", "upgrade_blocked", "The hub answers, but Link's WebSocket address does not. A proxy on the way may not forward that path or its upgrade.")
}

// closed checks the other half of a narrow access rule: a target that must not be reachable from here. With a proxy it
// also tries without it, since the proxy's rules do not bind other programs here: one open way is enough to fail. It
// says the target was not reached only when nothing else explains the failure, that is for an address (a proxy does not
// tell a name it cannot resolve from a refusal) and while Link's own route still reaches the hub.
func (c Config) closed(ctx context.Context, target string) Step {
	host, targetPort, _ := net.SplitHostPort(target)
	try := func(c Config, host, port string) *Step {
		ctx, cancel := context.WithTimeout(ctx, c.Timeout)
		defer cancel()
		conn, bad := c.route(ctx, host, port)
		if bad == nil {
			conn.Close()
		}
		return bad
	}
	untested := Step{"closed", Unverified, "target_not_tested", "The target could not be tested, so this proves nothing. Use its address instead of a name, and check that the route still works."}
	bad := try(c, host, targetPort)
	if bad == nil {
		return *fail("closed", "target_reachable", "A target that must stay closed is reachable. Narrow the access rule before pairing.")
	}
	notReached := "The target was not reached. This means something only if a service listens there."
	if c.Proxy != nil {
		direct := c
		direct.Proxy = nil
		if try(direct, host, targetPort) == nil {
			return *fail("closed", "target_reachable", "A target that must stay closed is reachable directly, without the proxy. The access rule for the proxy's network does not cover that way: close it in this computer's own network before pairing.")
		}
		notReached = "The target was not reached, neither through the proxy nor directly. This means something only if a service listens there."
	}
	switch bad.Code {
	case "connect_failed":
	case "proxy_refused", "proxy_failed":
		if net.ParseIP(host) == nil {
			return untested
		}
	default:
		return untested
	}
	if try(c, c.Hub.Hostname(), port(c.Hub)) != nil {
		return untested
	}
	return Step{"closed", OK, "target_not_reached", notReached}
}
