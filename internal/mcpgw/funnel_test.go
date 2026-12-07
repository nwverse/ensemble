package mcpgw

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fakeTS is a Tailscale whose state the test sets; FunnelOn and FunnelOff change its serve config like the real one.
type fakeTS struct {
	mu       sync.Mutex
	missing  bool // not installed
	state    string
	dns      string
	caps     []string
	certs    []string
	cfg      TSServeConfig
	on, off  []int
	failOn   error
	statusFn func() error
}

const testFunnelDNS = "gw.tailnet-test.ts.net"
const testTarget = "http://127.0.0.1:8790"

func newFakeTS() *fakeTS {
	f := &fakeTS{state: "Running", dns: testFunnelDNS + ".", certs: []string{testFunnelDNS},
		caps: []string{"funnel", "https", "https://tailscale.com/cap/funnel-ports?ports=443,8443,10000"}}
	f.cfg.TCP = map[string]struct {
		HTTPS      bool   `json:"HTTPS"`
		TCPForward string `json:"TCPForward"`
	}{}
	f.cfg.Web = map[string]struct {
		Handlers map[string]struct {
			Proxy string `json:"Proxy"`
		} `json:"Handlers"`
	}{}
	f.cfg.AllowFunnel = map[string]bool{}
	return f
}

func (f *fakeTS) serve(host string, port int, path, proxy string, funnel bool) {
	hp := host + ":" + strconv.Itoa(port)
	w := f.cfg.Web[hp]
	if w.Handlers == nil {
		w.Handlers = map[string]struct {
			Proxy string `json:"Proxy"`
		}{}
	}
	w.Handlers[path] = struct {
		Proxy string `json:"Proxy"`
	}{Proxy: proxy}
	f.cfg.Web[hp] = w
	f.cfg.TCP[strconv.Itoa(port)] = struct {
		HTTPS      bool   `json:"HTTPS"`
		TCPForward string `json:"TCPForward"`
	}{HTTPS: true}
	if funnel {
		f.cfg.AllowFunnel[hp] = true
	}
}

func (f *fakeTS) Status(context.Context) (TSStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return TSStatus{}, ErrNoTailscale
	}
	var s TSStatus
	s.BackendState, s.CertDomains = f.state, f.certs
	s.Self.DNSName = f.dns
	s.Self.CapMap = map[string]json.RawMessage{}
	for _, c := range f.caps {
		s.Self.CapMap[c] = json.RawMessage("null")
	}
	return s, nil
}

func (f *fakeTS) ServeConfig(context.Context) (TSServeConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(f.cfg)
	var c TSServeConfig
	_ = json.Unmarshal(b, &c)
	return c, nil
}

func (f *fakeTS) FunnelOn(_ context.Context, port int, target string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOn != nil {
		return f.failOn
	}
	f.on = append(f.on, port)
	f.serve(testFunnelDNS, port, "/", target, true)
	return nil
}

func (f *fakeTS) FunnelOff(_ context.Context, port int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.off = append(f.off, port)
	hp := testFunnelDNS + ":" + strconv.Itoa(port)
	delete(f.cfg.Web, hp)
	delete(f.cfg.AllowFunnel, hp)
	return nil
}

func (e *env) funnelTick(ts *fakeTS) FunnelState {
	e.t.Helper()
	e.gw.SetFunnel(ts, testTarget)
	e.gw.funnelChecked = e.gw.funnelChecked.Add(-2 * funnelCheckEvery) // due now
	e.gw.FunnelTick(context.Background())
	f, err := e.store.Funnel(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

// The checks report what the owner has to fix, and never change anything.
func TestFunnelChecks(t *testing.T) {
	cases := []struct {
		name string
		set  func(*fakeTS)
		want []string
		port int
	}{
		{"ready", func(*fakeTS) {}, nil, 443},
		{"not installed", func(f *fakeTS) { f.missing = true }, []string{FunnelMissingTailscale}, 0},
		{"signed out", func(f *fakeTS) { f.state = "NeedsLogin" }, []string{FunnelMissingLogin}, 0},
		{"no https", func(f *fakeTS) { f.caps = []string{"funnel"}; f.certs = nil }, []string{FunnelMissingHTTPS}, 0},
		{"no funnel attr", func(f *fakeTS) { f.caps = []string{"https"} }, []string{FunnelMissingAttr}, 0},
		{"443 serves something of ours by name", func(f *fakeTS) { f.serve(testFunnelDNS, 443, "/app", "http://127.0.0.1:3000", false) }, nil, 8443},
		{"another host name on 443 is not in the way", func(f *fakeTS) { f.serve("old-name.tailnet-test.ts.net", 443, "/", "http://127.0.0.1:1", true) }, nil, 443},
		{"only 10000 allowed", func(f *fakeTS) {
			f.caps = []string{"funnel", "https", "https://tailscale.com/cap/funnel-ports?ports=10000"}
		}, nil, 10000},
		{"every port taken", func(f *fakeTS) {
			for _, p := range FunnelPorts {
				f.serve(testFunnelDNS, p, "/", "http://127.0.0.1:1", true)
			}
		}, []string{FunnelMissingPort}, 0},
		{"already ours", func(f *fakeTS) {
			f.serve(testFunnelDNS, 443, "/", "http://127.0.0.1:2", true)
			f.serve(testFunnelDNS, 8443, "/", testTarget, true)
		}, nil, 8443},
	}
	for _, c := range cases {
		ts := newFakeTS()
		c.set(ts)
		got, _ := CheckFunnel(context.Background(), ts, testTarget, testClockTime())
		if !slices.Equal(got.Missing, c.want) || got.Port != c.port {
			t.Errorf("%s: missing %v port %d, want %v %d", c.name, got.Missing, got.Port, c.want, c.port)
		}
		if len(ts.on)+len(ts.off) != 0 {
			t.Errorf("%s: the check changed something", c.name)
		}
	}
	if got, _ := CheckFunnel(context.Background(), newFakeTS(), "", testClockTime()); !slices.Contains(got.Missing, FunnelMissingTarget) {
		t.Errorf("no target: %v", got.Missing)
	}
}

// On request the gateway publishes itself, answers on the Funnel address beside the old one (old tokens keep
// working, new pairings get the address they came in on), keeps the protections, and off removes only its own Funnel.
func TestFunnelOnOff(t *testing.T) {
	e := newEnv(t)
	ts := newFakeTS()
	ts.serve("old-name.tailnet-test.ts.net", 443, "/", "http://127.0.0.1:1", true)
	_, tok := e.connect("acct_a", TierL0)

	// Nothing asked: only the checks are recorded.
	f := e.funnelTick(ts)
	if f.State != FunnelOff || !f.Checks.Ready() || len(ts.on) != 0 {
		t.Fatalf("idle: %+v %v", f, ts.on)
	}
	if err := e.store.SetDefaultIssuer(context.Background(), "https://"+testFunnelDNS); err == nil {
		t.Fatal("a Funnel that is not on became the default")
	}
	if err := e.store.RequestFunnel(context.Background(), true, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if f, _ := e.store.Funnel(context.Background()); f.State != FunnelPending {
		t.Fatalf("requested: %+v", f)
	}
	f = e.funnelTick(ts)
	url443 := "https://" + testFunnelDNS
	if !f.On() || f.URL != url443 || f.Port != 443 || !slices.Equal(ts.on, []int{443}) {
		t.Fatalf("on: %+v %v", f, ts.on)
	}
	// A second tick leaves a working Funnel alone.
	if f = e.funnelTick(ts); !f.On() || len(ts.on) != 1 {
		t.Fatalf("again: %+v %v", f, ts.on)
	}

	// The Funnel host gets its own issuer in the metadata; the old host keeps its own.
	meta := func(host string) map[string]any {
		r := httptest.NewRequest("GET", "/.well-known/oauth-authorization-server", nil)
		r.Host = host
		return decode(t, e.do(r))
	}
	if m := meta(testFunnelDNS); m["issuer"] != url443 || m["token_endpoint"] != url443+"/oauth/token" {
		t.Fatalf("funnel metadata: %v", m)
	}
	if m := meta("gw.example.test"); m["issuer"] != testIssuer {
		t.Fatalf("old metadata: %v", m)
	}
	// The old pairing's token works on both addresses.
	for _, host := range []string{"gw.example.test", testFunnelDNS} {
		r := httptest.NewRequest("POST", "/mcp", nil)
		r.Host = host
		r.Header.Set("Authorization", "Bearer "+tok["access_token"].(string))
		r.Method = http.MethodHead
		if w := e.do(r); w.Code != http.StatusOK {
			t.Fatalf("old token at %s: %d", host, w.Code)
		}
	}
	// Closed window: the Funnel address hides the gateway just the same.
	e.keepOpen = false
	e.closeWindow()
	r := httptest.NewRequest("GET", "/.well-known/oauth-protected-resource", nil)
	r.Host = testFunnelDNS
	if w := e.do(r); w.Code != http.StatusNotFound {
		t.Fatalf("funnel address with the window closed: %d", w.Code)
	}
	e.keepOpen = true

	// Made the default, then switched off: the default falls back and only our entry goes.
	if err := e.store.SetDefaultIssuer(context.Background(), url443); err != nil {
		t.Fatal(err)
	}
	if err := e.store.RequestFunnel(context.Background(), false, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	f = e.funnelTick(ts)
	if f.State != FunnelOff || f.URL != "" || f.DefaultIssuer != "" || !slices.Equal(ts.off, []int{443}) {
		t.Fatalf("off: %+v %v", f, ts.off)
	}
	if _, ok := ts.cfg.Web["old-name.tailnet-test.ts.net:443"]; !ok {
		t.Fatal("another host's entry was removed")
	}
	if m := meta(testFunnelDNS); m["issuer"] != testIssuer {
		t.Fatalf("after off the Funnel host is not an issuer: %v", m)
	}
}

// What is missing leaves the Funnel off with the reason; a failing command is reported; nothing of the owner's is
// switched off when the port serves someone else.
func TestFunnelErrors(t *testing.T) {
	e := newEnv(t)
	ts := newFakeTS()
	ts.caps = []string{"https"}
	_ = e.store.RequestFunnel(context.Background(), true, e.clock.Now())
	f := e.funnelTick(ts)
	if f.State != FunnelError || !slices.Contains(f.Checks.Missing, FunnelMissingAttr) || len(ts.on) != 0 {
		t.Fatalf("no attr: %+v", f)
	}
	ts.caps = newFakeTS().caps
	ts.failOn = errors.New("boom")
	_ = e.store.RequestFunnel(context.Background(), true, e.clock.Now())
	if f = e.funnelTick(ts); f.State != FunnelError || f.Detail != "boom" {
		t.Fatalf("command failed: %+v", f)
	}
	// Someone else took over the port the gateway recorded: switching off leaves it.
	_, _ = e.store.DB().Exec(`UPDATE mcp_funnel SET state = 'on', url = ?, port = 443, target = ? WHERE id = 1`, "https://"+testFunnelDNS, testTarget)
	ts.serve(testFunnelDNS, 443, "/", "http://127.0.0.1:9", true)
	_ = e.store.RequestFunnel(context.Background(), false, e.clock.Now())
	if f = e.funnelTick(ts); f.State != FunnelOff || len(ts.off) != 0 {
		t.Fatalf("off over someone else's: %+v %v", f, ts.off)
	}
	// No Tailscale configured: the loop does nothing.
	e2 := newEnv(t)
	e2.gw.FunnelTick(context.Background())
	if f, _ := e2.store.Funnel(context.Background()); f.Checks.CheckedAt != 0 {
		t.Fatalf("ticked without tailscale: %+v", f)
	}
}

func testClockTime() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
