package linkcheck

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const hubID = "11111111-1111-4111-8111-111111111111"

func jsonAnswer(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func healthy(w http.ResponseWriter, _ *http.Request) {
	jsonAnswer(w, 200, `{"ok":true,"hub_id":"`+hubID+`","hub_name":"private-name","tls_port":1,"fp":""}`)
}

func refusing(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("X-Persona-Auth", "rejected")
	jsonAnswer(w, 401, `{"error":{"code":"invalid_token"}}`)
}

// fakeHub serves the two addresses the check asks for, under prefix, and fails the test if a credential arrives.
func fakeHub(t *testing.T, prefix string, health, link http.HandlerFunc) (*httptest.Server, Config) {
	t.Helper()
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.URL.RawQuery != "" {
				t.Error("the check sent more than an anonymous request")
			}
			next(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(prefix+"/api/v1/health", guard(health))
	mux.HandleFunc(prefix+"/api/v1/link", guard(link))
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	u, err := ParseHub(srv.URL + prefix + "/")
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return srv, Config{Hub: u, HubID: hubID, Timeout: 3 * time.Second, roots: roots}
}

func codes(steps []Step) string {
	var out []string
	for _, s := range steps {
		out = append(out, s.Code)
	}
	return strings.Join(out, " ")
}

const good = "tls_ok hub_ok link_refused_without_credential"

func TestAnswers(t *testing.T) {
	login := func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{Method: "GET", URL: &url.URL{Path: "/"}}, "https://login.invalid/secret-path", http.StatusFound)
	}
	page := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<html>secret-path</html>")
		}
	}
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { jsonAnswer(w, status, body) }
	}
	for _, tc := range []struct {
		name         string
		prefix       string
		health, link http.HandlerFunc
		want         string
		pass         bool
	}{
		{"hub", "", healthy, refusing, good, true},
		{"hub under a prefix", "/persona", healthy, refusing, good, true},
		{"hub without the auth mark", "", healthy, answer(401, `{}`), good, true},
		{"redirect to sign in", "", login, refusing, "tls_ok sign_in_page", false},
		{"sign-in page as 200", "", page(200), refusing, "tls_ok sign_in_page", false},
		{"sign-in page as 403", "", page(403), refusing, "tls_ok sign_in_page", false},
		{"another hub", "", answer(200, `{"ok":true,"hub_id":"22222222-2222-4222-8222-222222222222"}`), refusing, "tls_ok hub_mismatch", false},
		{"other JSON service", "", answer(200, `{"status":"up"}`), refusing, "tls_ok not_a_hub", false},
		{"hub not ready", "", answer(503, `{"ok":false}`), refusing, "tls_ok not_a_hub", false},
		{"only link behind sign-in", "", healthy, login, "tls_ok hub_ok sign_in_page", false},
		{"gateway 401 on link", "", healthy, page(401), "tls_ok hub_ok sign_in_page", false},
		{"no TLS header from the proxy", "", healthy, answer(403, `{"error":{"code":"tls_required"}}`), "tls_ok hub_ok link_forbidden", false},
		{"limited", "", healthy, answer(429, `{}`), "tls_ok hub_ok rate_limited", false},
		{"upgrade dropped", "", healthy, http.NotFound, "tls_ok hub_ok upgrade_blocked", false},
		{"web app answers link", "", healthy, page(200), "tls_ok hub_ok upgrade_blocked", false},
		{"link opens to anyone", "", healthy, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "websocket")
			w.WriteHeader(http.StatusSwitchingProtocols)
		}, "tls_ok hub_ok link_open_without_credential", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, c := fakeHub(t, tc.prefix, tc.health, tc.link)
			steps := Run(t.Context(), c)
			if got := codes(steps); got != tc.want || Passed(steps) != tc.pass {
				t.Fatalf("got %q passed %v", got, Passed(steps))
			}
			raw, _ := json.Marshal(steps)
			for _, private := range []string{"secret-path", "login.invalid", "private-name", "127.0.0.1", hubID} {
				if strings.Contains(string(raw), private) {
					t.Errorf("the findings name %q", private)
				}
			}
		})
	}
}

func TestLinkRequestIsAWebSocketUpgrade(t *testing.T) {
	_, c := fakeHub(t, "", healthy, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Connection") != "Upgrade" || len(r.Header.Get("Sec-WebSocket-Key")) != 24 || r.Header.Get("Sec-WebSocket-Version") != "13" {
			t.Errorf("not an upgrade: %v", r.Header)
		}
		refusing(w, r)
	})
	if got := codes(Run(t.Context(), c)); got != good {
		t.Fatal(got)
	}
}

func TestIdentity(t *testing.T) {
	srv, c := fakeHub(t, "", healthy, refusing)
	untrusted := c
	untrusted.roots = x509.NewCertPool()
	if got := codes(Run(t.Context(), untrusted)); got != "certificate_untrusted" {
		t.Error(got)
	}
	pinned := untrusted // a pin needs no CA
	pinned.Pin = Pin(srv.Certificate())
	if err := pinned.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := codes(Run(t.Context(), pinned)); got != good {
		t.Error(got)
	}
	wrong := c // a trusted certificate does not help against a wrong pin
	wrong.Pin = strings.Repeat("A", 43)
	if got := codes(Run(t.Context(), wrong)); got != "pin_mismatch" {
		t.Error(got)
	}
	named := c
	named.Hub, _ = ParseHub(strings.Replace(srv.URL, "127.0.0.1", "localhost", 1))
	if got := codes(Run(t.Context(), named)); got != "certificate_name" {
		t.Error(got)
	}
}

func TestClosedTargetsDirectly(t *testing.T) {
	_, c := fakeHub(t, "", healthy, refusing)
	open, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	c.Closed = []string{open.Addr().String()}
	if steps := Run(t.Context(), c); codes(steps) != good+" target_reachable" || Passed(steps) {
		t.Error(codes(steps))
	}
	c.Closed = []string{"127.0.0.1:9", "no-such-host.invalid:22"}
	steps := Run(t.Context(), c)
	if codes(steps) != good+" target_not_reached target_not_tested" || steps[4].Status != Unverified {
		t.Error(codes(steps))
	}
	for _, bad := range []string{"127.0.0.1:99999", "127.0.0.1:0", "127.0.0.1:ssh", "127.0.0.1:", ":22"} {
		c.Closed = []string{bad}
		if c.Validate() == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// Every code the program can print has its row in the guide.
func TestGuideExplainsEveryCode(t *testing.T) {
	src, err := os.ReadFile("linkcheck.go")
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile("../../docs/private-hub.md")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?:fail\("[a-z]+"|Step\{"[a-z]+", [A-Z][A-Za-z]+|\{"[a-z]+", OK), "([a-z_]+)"`).FindAllSubmatch(src, -1)
	if len(found) < 20 {
		t.Fatalf("only %d codes found", len(found))
	}
	for _, m := range found {
		if !strings.Contains(string(guide), "`"+string(m[1])+"`") {
			t.Errorf("the guide does not explain %s", m[1])
		}
	}
}

// earlyProxy answers every CONNECT with 200 and the target's first bytes in one write, as for an SSH server.
func earlyProxy(t *testing.T, hub string) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if r.Host != hub {
			fmt.Fprint(conn, "HTTP/1.1 200 OK\r\n\r\nSSH-2.0-fixture\r\n")
			return
		}
		up, err := net.Dial("tcp", hub)
		if err != nil {
			t.Error(err)
			return
		}
		fmt.Fprint(conn, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, conn); up.Close() }()
		_, _ = io.Copy(conn, up)
	}))
	t.Cleanup(srv.Close)
	u, _ := ParseProxy(srv.Listener.Addr().String())
	return u
}

func TestTargetThatSpeaksFirstIsReachable(t *testing.T) {
	srv, c := fakeHub(t, "", healthy, refusing)
	c.Proxy, c.Closed = earlyProxy(t, srv.Listener.Addr().String()), []string{"192.0.2.1:22"}
	if steps := Run(t.Context(), c); codes(steps) != good+" target_reachable" {
		t.Error(codes(steps))
	}
}

// fakeProxy opens only the targets in allow, as a proxy inside a network with a narrow access rule does.
func fakeProxy(t *testing.T, allow ...string) (*url.URL, *atomic.Int32) {
	t.Helper()
	var opened atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || !slices.Contains(allow, r.Host) {
			http.Error(w, "refused", http.StatusBadGateway)
			return
		}
		up, err := net.Dial("tcp", strings.Replace(r.Host, "hub.invalid", "127.0.0.1", 1))
		if err != nil {
			http.Error(w, "refused", http.StatusBadGateway)
			return
		}
		opened.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		fmt.Fprint(conn, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, conn); up.Close() }()
		_, _ = io.Copy(conn, up)
		conn.Close()
	}))
	t.Cleanup(srv.Close)
	u, err := ParseProxy(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return u, &opened
}

func TestThroughAProxy(t *testing.T) {
	srv, c := fakeHub(t, "", healthy, refusing)
	_, hubPort, _ := net.SplitHostPort(srv.Listener.Addr().String())
	// Only the proxy can resolve this name, as with a private network's own DNS.
	c.Hub, _ = ParseHub("https://hub.invalid:" + hubPort)
	c.Pin = Pin(srv.Certificate())
	if got := codes(Run(t.Context(), c)); got != "dns_failed" {
		t.Errorf("without the proxy: %s", got)
	}
	open, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()

	proxy, opened := fakeProxy(t, "hub.invalid:"+hubPort)
	c.Proxy, c.Closed = proxy, []string{"127.0.0.1:9"} // nothing listens there
	steps := Run(t.Context(), c)
	if got := codes(steps); got != good+" target_not_reached" || !Passed(steps) || opened.Load() != 3 || !strings.Contains(steps[3].Text, "nor directly") {
		t.Errorf("narrow rule: %s, %d connections", got, opened.Load())
	}
	c.Closed = []string{"other.invalid:22"} // the proxy does not say whether the name or the rule is at fault
	if steps = Run(t.Context(), c); codes(steps) != good+" target_not_tested" || steps[3].Status != Unverified {
		t.Errorf("a name behind the proxy: %s", codes(steps))
	}
	c.Closed = []string{open.Addr().String()}
	c.Proxy, _ = fakeProxy(t, "hub.invalid:"+hubPort, open.Addr().String())
	if steps = Run(t.Context(), c); codes(steps) != good+" target_reachable" || Passed(steps) || strings.Contains(steps[3].Text, "directly") {
		t.Errorf("wide rule: %s", codes(steps))
	}
	c.Proxy, _ = fakeProxy(t)
	if got := codes(Run(t.Context(), c)); got != "proxy_refused" {
		t.Error(got)
	}
	c.Proxy, _ = ParseProxy("127.0.0.1:9")
	if got := codes(Run(t.Context(), c)); got != "proxy_unreachable" {
		t.Error(got)
	}
}

// A proxy's refusal says nothing about the computer's own network, which other programs here use.
func TestClosedTargetReachableAroundTheProxy(t *testing.T) {
	srv, c := fakeHub(t, "", healthy, refusing)
	hub := srv.Listener.Addr().String()
	open, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	_, openPort, _ := net.SplitHostPort(open.Addr().String())
	refuses, _ := fakeProxy(t, hub)
	for _, tc := range []struct {
		name, target string
		proxy        *url.URL
	}{
		{"refused by the proxy", open.Addr().String(), refuses},
		{"a name the proxy refuses", "localhost:" + openPort, refuses},
		{"no answer from the proxy in time", open.Addr().String(), stallingProxy(t, hub)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := c
			c.Proxy, c.Closed, c.Timeout = tc.proxy, []string{tc.target}, time.Second
			steps := Run(t.Context(), c)
			if codes(steps) != good+" target_reachable" || Passed(steps) {
				t.Fatal(codes(steps))
			}
			if text := steps[3].Text; !strings.Contains(text, "directly, without the proxy") || strings.Contains(text, "127.0.0.1") {
				t.Error(text)
			}
		})
	}
}

// The direct attempt is for closed targets only: a hub that only a direct connection reaches still fails.
func TestHubIsNeverTriedAroundTheProxy(t *testing.T) {
	_, c := fakeHub(t, "", healthy, refusing)
	c.Proxy, _ = fakeProxy(t)
	c.Closed = []string{"127.0.0.1:9"}
	if got := codes(Run(t.Context(), c)); got != "proxy_refused" {
		t.Error(got)
	}
}

// stallingProxy opens the hub and leaves every other CONNECT unanswered.
func stallingProxy(t *testing.T, hub string) *url.URL {
	t.Helper()
	opens, _ := fakeProxy(t, hub)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != hub {
			<-release
			return
		}
		up, err := net.Dial("tcp", opens.Host)
		if err != nil {
			t.Error(err)
			return
		}
		_ = r.Write(up)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		go func() { _, _ = io.Copy(up, conn); up.Close() }()
		_, _ = io.Copy(conn, up)
		conn.Close()
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // before Close, which waits for the handlers
	u, _ := ParseProxy(srv.Listener.Addr().String())
	return u
}

func TestSilentServerEndsInTime(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	addr := silent.Addr().String()
	hub, _ := ParseHub("https://" + addr)
	c := Config{Hub: hub, HubID: hubID, Timeout: 200 * time.Millisecond}
	start := time.Now()
	if got := codes(Run(t.Context(), c)); got != "tls_failed" {
		t.Error(got)
	}
	c.Proxy, _ = ParseProxy(addr)
	if got := codes(Run(t.Context(), c)); got != "proxy_failed" {
		t.Error(got)
	}
	slow, release := func(http.ResponseWriter, *http.Request) {}, make(chan struct{})
	slow = func(w http.ResponseWriter, r *http.Request) { <-release }
	_, h := fakeHub(t, "", slow, refusing)
	defer close(release)
	h.Timeout = 200 * time.Millisecond
	if got := codes(Run(t.Context(), h)); got != "no_answer" {
		t.Error(got)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}
