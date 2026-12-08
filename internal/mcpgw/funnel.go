package mcpgw

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// One-click Tailscale Funnel: the owner switches it on in Ensemble's 反向 MCP 网关 page, and the gateway (which runs
// outside Persona's sandbox, so it can reach tailscaled) checks that this computer's Tailscale is signed in, that the
// tailnet gives this node the funnel node attribute and HTTPS certificates, picks one of the Funnel ports (443, 8443,
// 10000) not already serving something else on this node's name, and runs `tailscale funnel --bg` to publish the
// gateway's own listener there. The resulting https://<node>.<tailnet>.ts.net[:port] becomes a second issuer the
// gateway answers on, beside the -issuer one: clients paired on the old address keep working, and the owner decides
// separately (SetDefaultIssuer) whether the page and the automated pairing hand out the new one. Switching it off
// removes only the Funnel entry the gateway made. The gateway never changes the tailnet's settings: what is missing
// there is reported (FunnelChecks.Missing) for the owner to fix in the Tailscale admin console.
//
// The page and the gateway share mcp-gateway.db only: the page writes what the owner asked for (mcp_funnel.desired),
// the gateway does it and writes back the outcome, the checks and the public URL.

// FunnelPorts are the ports Tailscale Funnel can publish, in the order the gateway tries them.
var FunnelPorts = []int{443, 8443, 10000}

// Funnel states.
const (
	FunnelOff     = "off"
	FunnelPending = "pending"
	FunnelOn      = "on"
	FunnelError   = "error"
)

// What can be missing for Funnel (FunnelChecks.Missing).
const (
	FunnelMissingTailscale = "tailscale_not_installed"
	FunnelMissingLogin     = "tailscale_not_logged_in"
	FunnelMissingHTTPS     = "https_certificates_disabled"
	FunnelMissingAttr      = "funnel_node_attr_missing"
	FunnelMissingPort      = "no_free_funnel_port"
	FunnelMissingTarget    = "no_listen_address"
)

// funnelCheckEvery is how often the gateway looks at Tailscale again when nothing was asked of it.
const funnelCheckEvery = time.Minute

// FunnelChecks is what the gateway found on this computer's Tailscale.
type FunnelChecks struct {
	Installed  bool     `json:"installed"`
	LoggedIn   bool     `json:"logged_in"`
	DNSName    string   `json:"dns_name,omitempty"`
	FunnelAttr bool     `json:"funnel_node_attr"`
	HTTPS      bool     `json:"https_certificates"`
	Ports      []int    `json:"allowed_ports,omitempty"`
	Port       int      `json:"port,omitempty"`
	Missing    []string `json:"missing,omitempty"`
	CheckedAt  int64    `json:"checked_at,omitempty"`
}

// Ready says whether Funnel can be switched on.
func (c FunnelChecks) Ready() bool { return c.CheckedAt != 0 && len(c.Missing) == 0 }

// FunnelState is mcp_funnel: what the owner asked for and what the gateway did.
type FunnelState struct {
	Desired   bool         `json:"desired"`
	DesiredAt int64        `json:"desired_at,omitempty"`
	State     string       `json:"state"`
	URL       string       `json:"url,omitempty"`
	Port      int          `json:"port,omitempty"`
	Target    string       `json:"-"`
	Detail    string       `json:"detail,omitempty"`
	Checks    FunnelChecks `json:"checks"`
	// DefaultIssuer is the issuer the owner made the default for new pairings: "" (the gateway's -issuer) or URL.
	DefaultIssuer string `json:"default_issuer,omitempty"`
	UpdatedAt     int64  `json:"updated_at,omitempty"`
}

// On says whether the Funnel address is live.
func (f FunnelState) On() bool { return f.State == FunnelOn && f.URL != "" }

// Funnel reads mcp_funnel.
func (s *Store) Funnel(ctx context.Context) (FunnelState, error) {
	var f FunnelState
	var desired int
	var checks string
	err := s.db.QueryRowContext(ctx, `SELECT desired, desired_at, state, url, port, target, detail, checks, default_issuer,
		updated_at FROM mcp_funnel WHERE id = 1`).Scan(&desired, &f.DesiredAt, &f.State, &f.URL, &f.Port, &f.Target,
		&f.Detail, &checks, &f.DefaultIssuer, &f.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return FunnelState{State: FunnelOff}, nil
	}
	if err != nil {
		return FunnelState{}, err
	}
	f.Desired = desired != 0
	_ = json.Unmarshal([]byte(checks), &f.Checks)
	return f, nil
}

// RequestFunnel records what the owner asked for: Funnel on or off. The gateway does it within a few seconds.
func (s *Store) RequestFunnel(ctx context.Context, on bool, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE mcp_funnel SET desired = ?, desired_at = ?, state = CASE
		WHEN ? = 1 AND state != 'on' THEN 'pending' WHEN ? = 0 AND state != 'off' THEN 'pending' ELSE state END,
		updated_at = ? WHERE id = 1`, boolInt(on), now.UnixMilli(), boolInt(on), boolInt(on), now.UnixMilli())
	return err
}

// SetDefaultIssuer makes issuer the default address for new pairings: "" is the gateway's -issuer, anything else must
// be the live Funnel URL.
func (s *Store) SetDefaultIssuer(ctx context.Context, issuer string) error {
	if issuer != "" {
		f, err := s.Funnel(ctx)
		if err != nil {
			return err
		}
		if !f.On() || f.URL != issuer {
			return errors.New("only the live Tailscale Funnel address can be the default")
		}
	}
	_, err := s.db.ExecContext(ctx, `UPDATE mcp_funnel SET default_issuer = ? WHERE id = 1`, issuer)
	return err
}

func (s *Store) putFunnel(ctx context.Context, f FunnelState, now time.Time) error {
	checks, _ := json.Marshal(f.Checks)
	_, err := s.db.ExecContext(ctx, `UPDATE mcp_funnel SET state = ?, url = ?, port = ?, target = ?, detail = ?,
		checks = ?, default_issuer = CASE WHEN ? = '' OR default_issuer != ? THEN '' ELSE default_issuer END,
		updated_at = ? WHERE id = 1`, f.State, f.URL, f.Port, f.Target, clip(f.Detail, 200), string(checks), f.URL,
		f.URL, now.UnixMilli())
	return err
}

// --- Tailscale ---

// Tailscale is what the gateway asks of this computer's Tailscale (TailscaleCLI; tests replace it).
type Tailscale interface {
	// Status is `tailscale status --json`, the parts that matter.
	Status(ctx context.Context) (TSStatus, error)
	// ServeConfig is `tailscale serve status --json`.
	ServeConfig(ctx context.Context) (TSServeConfig, error)
	// FunnelOn publishes target at https://<node>:<port>/ through Funnel, in the background.
	FunnelOn(ctx context.Context, port int, target string) error
	// FunnelOff removes the Funnel at port.
	FunnelOff(ctx context.Context, port int) error
}

// ErrNoTailscale is a computer without the tailscale command.
var ErrNoTailscale = errors.New("tailscale is not installed")

// TSStatus is the part of `tailscale status --json` the gateway reads.
type TSStatus struct {
	BackendState string   `json:"BackendState"`
	CertDomains  []string `json:"CertDomains"`
	Self         struct {
		DNSName      string                     `json:"DNSName"`
		Capabilities []string                   `json:"Capabilities"`
		CapMap       map[string]json.RawMessage `json:"CapMap"`
	} `json:"Self"`
}

// TSServeConfig is the part of `tailscale serve status --json` the gateway reads.
type TSServeConfig struct {
	TCP map[string]struct {
		HTTPS      bool   `json:"HTTPS"`
		TCPForward string `json:"TCPForward"`
	} `json:"TCP"`
	Web map[string]struct {
		Handlers map[string]struct {
			Proxy string `json:"Proxy"`
		} `json:"Handlers"`
	} `json:"Web"`
	AllowFunnel map[string]bool `json:"AllowFunnel"`
}

// rootProxy is what https://<hostPort>/ proxies to ("" if nothing).
func (c TSServeConfig) rootProxy(hostPort string) (string, bool) {
	w, ok := c.Web[hostPort]
	if !ok {
		return "", false
	}
	h, ok := w.Handlers["/"]
	return h.Proxy, ok || len(w.Handlers) > 0
}

// TailscaleCLI runs the tailscale command.
type TailscaleCLI struct {
	// Bin is the command ("tailscale" when empty).
	Bin string
}

func (t TailscaleCLI) run(ctx context.Context, args ...string) ([]byte, error) {
	bin := t.Bin
	if bin == "" {
		bin = "tailscale"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, ErrNoTailscale
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		return out.Bytes(), fmt.Errorf("tailscale %s: %w: %s", args[0], err, clip(msg, 200))
	}
	return out.Bytes(), nil
}

func (t TailscaleCLI) Status(ctx context.Context) (TSStatus, error) {
	var s TSStatus
	b, err := t.run(ctx, "status", "--json")
	if err != nil && len(b) == 0 {
		return s, err
	}
	if jerr := json.Unmarshal(b, &s); jerr != nil {
		if err != nil {
			return s, err
		}
		return s, jerr
	}
	return s, nil
}

func (t TailscaleCLI) ServeConfig(ctx context.Context) (TSServeConfig, error) {
	var c TSServeConfig
	b, err := t.run(ctx, "serve", "status", "--json")
	if err != nil {
		return c, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return c, nil
	}
	return c, json.Unmarshal(b, &c)
}

func (t TailscaleCLI) FunnelOn(ctx context.Context, port int, target string) error {
	_, err := t.run(ctx, "funnel", "--bg", "--yes", "--https="+strconv.Itoa(port), target)
	return err
}

func (t TailscaleCLI) FunnelOff(ctx context.Context, port int) error {
	_, err := t.run(ctx, "funnel", "--yes", "--https="+strconv.Itoa(port), "off")
	return err
}

// hasCap says whether the node has the capability (bare, as in CapMap, or under https://tailscale.com/cap/).
func (s TSStatus) hasCap(name string) bool {
	for _, k := range []string{name, "https://tailscale.com/cap/" + name} {
		if _, ok := s.Self.CapMap[k]; ok {
			return true
		}
		if slices.Contains(s.Self.Capabilities, k) {
			return true
		}
	}
	return false
}

// funnelPorts reads the funnel-ports capability (https://tailscale.com/cap/funnel-ports?ports=443,8443,10000); all
// of FunnelPorts when the node has none.
func (s TSStatus) funnelPorts() []int {
	keys := slices.Collect(func(yield func(string) bool) {
		for k := range s.Self.CapMap {
			if !yield(k) {
				return
			}
		}
	})
	keys = append(keys, s.Self.Capabilities...)
	for _, k := range keys {
		if !strings.HasPrefix(k, "https://tailscale.com/cap/funnel-ports?") {
			continue
		}
		u, err := url.Parse(k)
		if err != nil {
			continue
		}
		var out []int
		for _, p := range strings.Split(u.Query().Get("ports"), ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && slices.Contains(FunnelPorts, n) {
				out = append(out, n)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Clone(FunnelPorts)
}

// CheckFunnel looks at Tailscale (never changing anything) and says whether target can be published, on which port.
// A port is usable when this node's name serves nothing there yet, or already serves exactly target there (an earlier
// run of the gateway); another host name's entries on the same port are left alone.
func CheckFunnel(ctx context.Context, ts Tailscale, target string, now time.Time) (FunnelChecks, TSServeConfig) {
	c := FunnelChecks{CheckedAt: now.UnixMilli()}
	var cfg TSServeConfig
	st, err := ts.Status(ctx)
	if errors.Is(err, ErrNoTailscale) {
		c.Missing = []string{FunnelMissingTailscale}
		return c, cfg
	}
	c.Installed = true
	if err != nil || st.BackendState != "Running" {
		c.Missing = append(c.Missing, FunnelMissingLogin)
		return c, cfg
	}
	c.LoggedIn = true
	c.DNSName = strings.TrimSuffix(strings.ToLower(st.Self.DNSName), ".")
	c.HTTPS = st.hasCap("https") && slices.ContainsFunc(st.CertDomains, func(d string) bool {
		return strings.EqualFold(strings.TrimSuffix(d, "."), c.DNSName)
	})
	if !c.HTTPS {
		c.Missing = append(c.Missing, FunnelMissingHTTPS)
	}
	c.FunnelAttr = st.hasCap("funnel")
	if !c.FunnelAttr {
		c.Missing = append(c.Missing, FunnelMissingAttr)
	} else {
		c.Ports = st.funnelPorts()
	}
	if target == "" {
		c.Missing = append(c.Missing, FunnelMissingTarget)
	}
	if len(c.Missing) > 0 {
		return c, cfg
	}
	cfg, err = ts.ServeConfig(ctx)
	if err != nil {
		c.Missing = append(c.Missing, FunnelMissingPort)
		return c, cfg
	}
	free := 0
	for _, p := range FunnelPorts {
		if !slices.Contains(c.Ports, p) {
			continue
		}
		proxy, used := cfg.rootProxy(c.DNSName + ":" + strconv.Itoa(p))
		if used && proxy == target {
			c.Port = p // ours already
			return c, cfg
		}
		if tcp, ok := cfg.TCP[strconv.Itoa(p)]; ok && tcp.TCPForward != "" {
			continue // raw TCP forwarding owns the whole port
		}
		if !used && free == 0 {
			free = p
		}
	}
	if free == 0 {
		c.Missing = append(c.Missing, FunnelMissingPort)
		return c, cfg
	}
	c.Port = free
	return c, cfg
}

// FunnelURL is the public base URL of the node's Funnel at port.
func FunnelURL(dnsName string, port int) string {
	if port == 443 {
		return "https://" + dnsName
	}
	return "https://" + dnsName + ":" + strconv.Itoa(port)
}

// SetFunnel gives the gateway this computer's Tailscale and the local URL a Funnel publishes (its own listener, known
// only once it listens). Call it before serving.
func (g *Gateway) SetFunnel(ts Tailscale, target string) {
	g.cfg.Tailscale, g.cfg.FunnelTarget = ts, target
	if f, err := g.cfg.Store.Funnel(context.Background()); err == nil {
		g.setFunnelIssuer(liveURL(f))
	}
}

// funnelIssuerNow is the live Funnel issuer the gateway answers on ("" when off).
func (g *Gateway) funnelIssuerNow() string {
	if v, ok := g.funnelIssuer.Load().(string); ok {
		return v
	}
	return ""
}

func (g *Gateway) setFunnelIssuer(u string) {
	if u != "" {
		if c, err := CheckIssuer(u); err == nil {
			u = c
		} else {
			u = ""
		}
	}
	g.funnelIssuer.Store(u)
	// A live Funnel is published by this gateway itself through tailscaled on loopback, so the loopback peer's
	// X-Forwarded-For is the real client and is trusted for per-address limits (#115).
	g.funnelLoopbackTrust.Store(u != "")
}

// issuerFor is the issuer a request came in on: the Funnel's when its Host is the Funnel's, else the -issuer.
func (g *Gateway) issuerFor(r *http.Request) string {
	if f := g.funnelIssuerNow(); f != "" && r != nil {
		if u, err := url.Parse(f); err == nil && strings.EqualFold(r.Host, u.Host) {
			return f
		}
	}
	return g.issuer
}

// ownResource says whether a token's resource is one of the gateway's live addresses.
func (g *Gateway) ownResource(res string) bool {
	if res == g.resource {
		return true
	}
	f := g.funnelIssuerNow()
	return f != "" && res == f+"/mcp"
}

// FunnelTick does what the owner asked of the Funnel, when it changed, and looks at Tailscale again every
// funnelCheckEvery: re-publishing a Funnel that should be on but went away, and recording the checks so the page
// can tell the owner what is missing before they switch it on.
func (g *Gateway) FunnelTick(ctx context.Context) {
	if g.cfg.Tailscale == nil {
		return
	}
	st := g.cfg.Store
	now := g.now()
	f, err := st.Funnel(ctx)
	if err != nil {
		return
	}
	target := g.cfg.FunnelTarget
	asked := f.DesiredAt != g.funnelSeen
	due := now.Sub(g.funnelChecked) >= funnelCheckEvery
	if !asked && !due {
		g.setFunnelIssuer(liveURL(f))
		return
	}
	g.funnelSeen, g.funnelChecked = f.DesiredAt, now
	checks, cfg := CheckFunnel(ctx, g.cfg.Tailscale, target, now)
	next := f
	next.Checks = checks
	switch {
	case f.Desired:
		ours := false
		if f.State == FunnelOn && f.Port != 0 && checks.DNSName != "" {
			p, used := cfg.rootProxy(checks.DNSName + ":" + strconv.Itoa(f.Port))
			ours = used && p == target && cfg.AllowFunnel[checks.DNSName+":"+strconv.Itoa(f.Port)]
		}
		if ours && liveURL(f) == FunnelURL(checks.DNSName, f.Port) {
			break // on as it should be
		}
		if !checks.Ready() {
			next.State, next.URL, next.Port, next.Target = FunnelError, "", 0, ""
			next.Detail = "missing: " + strings.Join(checks.Missing, ",")
			break
		}
		if err := g.cfg.Tailscale.FunnelOn(ctx, checks.Port, target); err != nil {
			next.State, next.URL, next.Port, next.Target, next.Detail = FunnelError, "", 0, "", clip(err.Error(), 200)
			g.log.Warn("mcp gateway: tailscale funnel not switched on", "port", checks.Port, "err", err)
			break
		}
		next.State, next.Port, next.Target, next.Detail = FunnelOn, checks.Port, target, ""
		next.URL = FunnelURL(checks.DNSName, checks.Port)
		g.log.Info("mcp gateway: tailscale funnel on", "url", next.URL, "target", target)
	default:
		if f.Port != 0 && checks.DNSName != "" {
			if p, used := cfg.rootProxy(checks.DNSName + ":" + strconv.Itoa(f.Port)); used && p == f.Target && f.Target != "" {
				if err := g.cfg.Tailscale.FunnelOff(ctx, f.Port); err != nil {
					next.State, next.Detail = FunnelError, clip(err.Error(), 200)
					g.log.Warn("mcp gateway: tailscale funnel not switched off", "port", f.Port, "err", err)
					break
				}
				g.log.Info("mcp gateway: tailscale funnel off", "port", f.Port)
			}
		}
		next.State, next.URL, next.Port, next.Target, next.Detail = FunnelOff, "", 0, "", ""
	}
	if err := st.putFunnel(ctx, next, now); err != nil {
		g.log.Warn("mcp gateway: funnel state not written", "err", err)
	}
	g.setFunnelIssuer(liveURL(next))
}

func liveURL(f FunnelState) string {
	if f.On() {
		return f.URL
	}
	return ""
}

// RunFunnel runs FunnelTick every `every` (5 seconds when <= 0) until ctx ends.
func (g *Gateway) RunFunnel(ctx context.Context, every time.Duration) {
	if g.cfg.Tailscale == nil {
		return
	}
	if every <= 0 {
		every = 5 * time.Second
	}
	g.FunnelTick(ctx)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.FunnelTick(ctx)
		}
	}
}
