package mcpgw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// funnelRequest shapes the traffic a Tailscale Funnel publishes: tailscaled connects from the loopback peer and
// overwrites X-Forwarded-For with the real public source (its addProxyForwardedHeaders uses Header.Set).
func funnelRequest(src string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	r.RemoteAddr = "127.0.0.1:41000"
	r.Header.Set("X-Forwarded-For", src)
	return r
}

// With the one-click Funnel live, the gateway's own loopback peer is trusted for the Funnel's XFF: distinct public
// sources get distinct per-address budgets, and a scanner exhausting its own budget can neither steal another
// source's budget nor push the window into too_many_failures (#115).
func TestFunnelClientsHaveSeparateBudgetsAndCannotCloseWindow(t *testing.T) {
	e := closedEnv(t) // real windowPerAddress=40 and MaxWindowFailures=10
	e.openWindow(10*time.Minute, false)

	ts := newFakeTS()
	if err := e.store.RequestFunnel(context.Background(), true, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	f := e.funnelTick(ts)
	if !f.On() {
		t.Fatalf("Funnel did not come on: %+v", f)
	}
	if got := e.gw.funnelIssuerNow(); got == "" {
		t.Fatal("live Funnel issuer not published to the gateway")
	}
	// The loopback peer carrying tailscaled's XFF is trusted for clientIP keys once the Funnel is live.
	if got := e.gw.clientIP(funnelRequest("203.0.113.9")); got != "203.0.113.9" {
		t.Fatalf("funnel clientIP = %q, want the real XFF source", got)
	}

	scanner := "198.51.100.7"
	legit := "203.0.113.9"

	// The scanner spends its own 40-request budget.
	for i := 0; i < windowPerAddress; i++ {
		if w := e.do(funnelRequest(scanner)); w.Code != http.StatusOK {
			t.Fatalf("scanner request %d: %d", i+1, w.Code)
		}
	}
	// Further scanner requests are answered 429 by the scanner's own bucket; these overflow events must not
	// count toward the global failed-pairing guard.
	for i := 0; i < MaxWindowFailures; i++ {
		if w := e.do(funnelRequest(scanner)); w.Code != http.StatusTooManyRequests {
			t.Fatalf("scanner overflow %d: code %d, want 429", i+1, w.Code)
		}
	}

	// The owner's client, a different public source that sent zero requests, still gets through: its bucket is separate.
	if w := e.do(funnelRequest(legit)); w.Code != http.StatusOK {
		t.Fatalf("legit client after scanner burst: code %d, want 200", w.Code)
	}

	// Budget overflow must not accumulate the global failed-pairing count that closes the window.
	w := e.windowNow()
	if !w.Open {
		t.Fatalf("window closed by per-address budget overflow: %+v", w)
	}
	if w.Failures != 0 {
		t.Fatalf("rate overflow counted %d global failures, want 0", w.Failures)
	}
	if w.CloseReason != "" {
		t.Fatalf("window close reason %q, want empty", w.CloseReason)
	}

	// Ten genuine wrong pairing codes from ten distinct addresses still close the window (the real guard stays).
	id, _, reg := e.register(testRedirect, "none")
	if reg.Code != http.StatusCreated {
		t.Fatalf("register: %d", reg.Code)
	}
	for i := 0; i < MaxWindowFailures; i++ {
		v := e.defaultAuth(id).values()
		v.Set("pair_code", "WRONG-CODE")
		r := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr = "203.0.113." + strconv.Itoa(10+i) + ":1"
		if rec := e.do(r); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d: %d", i+1, rec.Code)
		}
	}
	if w := e.windowNow(); w.Open || w.CloseReason != WindowClosedFailures {
		t.Fatalf("ten genuine failures should close the window: %+v", w)
	}
}

// When the Funnel is switched off the loopback XFF trust is withdrawn: a loopback peer's header is ignored again and
// the peer address is the key, matching the default no-proxy posture (#115).
func TestFunnelLoopbackTrustLifecycle(t *testing.T) {
	e := newEnv(t)
	ts := newFakeTS()
	if err := e.store.RequestFunnel(context.Background(), true, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if f := e.funnelTick(ts); !f.On() {
		t.Fatalf("funnel on: %+v", f)
	}
	if got := e.gw.clientIP(funnelRequest("203.0.113.9")); got != "203.0.113.9" {
		t.Fatalf("while on: clientIP=%q", got)
	}
	if err := e.store.RequestFunnel(context.Background(), false, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if f := e.funnelTick(ts); f.State != FunnelOff {
		t.Fatalf("funnel off: %+v", f)
	}
	if got := e.gw.clientIP(funnelRequest("203.0.113.9")); got != "127.0.0.1" {
		t.Fatalf("after off: clientIP=%q, want the loopback peer", got)
	}
}
