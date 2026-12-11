package serve

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/conformance"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/web"
)

func TestNewLocalKey(t *testing.T) {
	a, b := NewLocalKey(), NewLocalKey()
	if a == b || len(a) < 40 || strings.ContainsAny(a, "+/=?&# ") {
		t.Fatalf("local keys %q, %q: want distinct, long, URL-safe", a, b)
	}
	if got := LocalURL("127.0.0.1:7655", a); got != "http://127.0.0.1:7655/?key="+a {
		t.Errorf("LocalURL: %s", got)
	}
	if newLocalKey(a).cookie == newLocalKey(b).cookie {
		t.Error("two keys share a cookie name: hubs on two loopback ports would overwrite each other's cookie")
	}
	// Without a key given, every server makes its own random one: no fixed or empty key opens a tokenless Hub.
	club, _ := conformance.NewClub(t)
	s := NewWithOptions(club, Options{Web: true})
	for _, k := range []string{"", " ", testLocalKey} {
		r := webRequest(http.MethodPost, "/v1/spaces/default/rpc", "{}", "127.0.0.1:52000")
		r.Header.Set(LocalKeyHeader, k)
		if got := s.level(r); got != LevelNone {
			t.Errorf("server with a random key, request with key %q: level %s, want none", k, got)
		}
	}
	if NewWithOptions(club, Options{Web: true, Tokens: &Tokens{}}).localKey != nil || New(club, nil).localKey != nil {
		t.Error("a local key is made only for the tokenless Web Hub")
	}
}

func TestWebLocalKeyLevel(t *testing.T) {
	club, _ := conformance.NewClub(t)
	s := NewWithOptions(club, Options{Web: true, LocalKey: testLocalKey})
	cookie := newLocalKey(testLocalKey).cookie
	bare := func() *http.Request {
		r := webRequest(http.MethodPost, "/v1/spaces/default/rpc", "{}", "127.0.0.1:52000")
		r.Header.Del("Cookie")
		return r
	}
	for _, c := range []struct {
		name string
		set  func(*http.Request)
		want Level
	}{
		{"no key", func(*http.Request) {}, LevelNone},
		{"wrong header", func(r *http.Request) { r.Header.Set(LocalKeyHeader, "wrong") }, LevelNone},
		{"key prefix", func(r *http.Request) { r.Header.Set(LocalKeyHeader, testLocalKey[:20]) }, LevelNone},
		{"right header", func(r *http.Request) { r.Header.Set(LocalKeyHeader, testLocalKey) }, LevelAdmin},
		{"right cookie", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookie, Value: testLocalKey}) }, LevelAdmin},
		{"wrong cookie", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookie, Value: "wrong"}) }, LevelNone},
		{"key in another cookie", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: localKeyCookiePrefix + "00000000", Value: testLocalKey})
		}, LevelNone},
		{"wrong header beats right cookie", func(r *http.Request) {
			r.Header.Set(LocalKeyHeader, "wrong")
			r.AddCookie(&http.Cookie{Name: cookie, Value: testLocalKey})
		}, LevelNone},
		{"key in the query", func(r *http.Request) { r.URL.RawQuery = LocalKeyParam + "=" + testLocalKey }, LevelNone},
		// The key adds to the earlier checks; it replaces none of them.
		{"key but no X-Ensemble-Web", func(r *http.Request) {
			r.Header.Set(LocalKeyHeader, testLocalKey)
			r.Header.Del(webCSRFHeader)
		}, LevelNone},
		{"key but cross-site Origin", func(r *http.Request) {
			r.Header.Set(LocalKeyHeader, testLocalKey)
			r.Header.Set("Origin", "https://attacker.example")
		}, LevelNone},
		{"key but rebound Host", func(r *http.Request) {
			r.Header.Set(LocalKeyHeader, testLocalKey)
			r.Host = "evil.rebind.example:7655"
		}, LevelNone},
		{"key but proxy header", func(r *http.Request) {
			r.Header.Set(LocalKeyHeader, testLocalKey)
			r.Header.Set("X-Forwarded-For", "203.0.113.7")
		}, LevelNone},
		{"key but remote peer", func(r *http.Request) {
			r.Header.Set(LocalKeyHeader, testLocalKey)
			r.RemoteAddr = "10.0.0.2:1234"
		}, LevelNone},
	} {
		r := bare()
		c.set(r)
		if got := s.level(r); got != c.want {
			t.Errorf("%s: level %s, want %s", c.name, got, c.want)
		}
	}

	// The unix socket keeps trusting its owner without any key.
	r := bare()
	r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
	if got := s.level(r); got != LevelAdmin {
		t.Errorf("unix socket without key: level %s, want admin", got)
	}

	// The refusal says what is missing.
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, bare())
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "local_key_required") {
		t.Errorf("RPC without key: HTTP %d %s", w.Code, w.Body)
	}
}

func TestWebLocalKeyURLSetsCookie(t *testing.T) {
	club, _ := conformance.NewClub(t)
	_, _ = club.Space(context.Background(), core.DefaultSpace)
	h := NewWithOptions(club, Options{Web: true, Space: core.DefaultSpace, LocalKey: testLocalKey}).Handler()
	get := func(target string) *httptest.ResponseRecorder {
		r := webRequest(http.MethodGet, target, "", "127.0.0.1:52000")
		r.Header.Del("Cookie")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// The startup URL sets an HttpOnly, SameSite=Strict cookie and redirects the key away, keeping other parameters.
	w := get("/?lang=en&" + LocalKeyParam + "=" + testLocalKey)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/?lang=en" {
		t.Fatalf("GET startup URL: HTTP %d Location %q", w.Code, w.Header().Get("Location"))
	}
	if w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("startup URL redirect may leak the key in Referer: %q", w.Header().Get("Referrer-Policy"))
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies: %v", cookies)
	}
	c := cookies[0]
	if c.Name != newLocalKey(testLocalKey).cookie || c.Value != testLocalKey || !c.HttpOnly ||
		c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != 0 || !c.Expires.IsZero() {
		t.Errorf("cookie: %+v", c)
	}

	// A wrong key is dropped too, without a cookie; the page then asks for the right one.
	w = get("/?" + LocalKeyParam + "=wrong")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" || len(w.Result().Cookies()) != 0 {
		t.Errorf("GET wrong key: HTTP %d Location %q cookies %v", w.Code, w.Header().Get("Location"), w.Result().Cookies())
	}

	// The page and its static assets load without the key; meta tells nothing about the club until the key is shown.
	if w := get("/"); w.Code != http.StatusOK {
		t.Errorf("GET / without key: HTTP %d", w.Code)
	}
	var meta web.Meta
	if err := json.Unmarshal(get("/v1/web/meta").Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if meta != (web.Meta{LocalKeyRequired: true}) {
		t.Errorf("meta without key: %+v", meta)
	}
	r := webRequest(http.MethodGet, "/v1/web/meta", "", "127.0.0.1:52000")
	r.Header.Del("Cookie")
	r.AddCookie(c)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	meta = web.Meta{}
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if !meta.LocalKeyRequired || !meta.LocalKeyOK || meta.Space != core.DefaultSpace || meta.Version == "" {
		t.Errorf("meta with key cookie: %+v", meta)
	}
}

// TestWebHeaderlessReverseProxyGetsNoAdmin is the regression test of #128: a reverse proxy or port forwarder on the
// hub's host that adds no forwarding header — nginx's bare `proxy_pass http://127.0.0.1:PORT;` (which also sets Host
// to the upstream), httputil.ReverseProxy with Rewrite/SetURL, socat or ssh -R — hands the Hub a request that looks
// exactly like a local browser's. Before the local key, a remote caller sending only X-Ensemble-Web: 1 got admin.
func TestWebHeaderlessReverseProxyGetsNoAdmin(t *testing.T) {
	club, _ := conformance.NewClub(t)
	_, _ = club.Space(context.Background(), core.DefaultSpace)
	hub := httptest.NewServer(NewWithOptions(club, Options{Web: true, Space: core.DefaultSpace, LocalKey: testLocalKey}).Handler())
	defer hub.Close()
	hubURL, _ := url.Parse(hub.URL)

	// An HTTP reverse proxy adding no header, as nginx's bare proxy_pass does.
	httpProxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(hubURL)
		pr.Out.Host = hubURL.Host
	}})
	defer httpProxy.Close()
	// A TCP forwarder (socat, nginx stream, ssh -R): it does not touch HTTP at all.
	tcpProxy := tcpForwarder(t, hubURL.Host)

	for _, via := range []struct{ name, base string }{
		{"httputil.ReverseProxy", httpProxy.URL},
		{"tcp forwarder", "http://" + tcpProxy},
	} {
		call := func(method, path, body string, hdr map[string]string) (int, string) {
			t.Helper()
			var rd io.Reader
			if body != "" {
				rd = strings.NewReader(body)
			}
			req, _ := http.NewRequest(method, via.base+path, rd)
			req.Host = hubURL.Host // a loopback Host, as the proxy sets it
			req.Header.Set(webCSRFHeader, "1")
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				return resp.StatusCode, "" // an open event stream: reading it would not end
			}
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return resp.StatusCode, string(b)
		}

		// The forwarded request really looks direct: the Hub's own checks before the key would have passed.
		for _, m := range []string{"club.info", "agentsrc.status", "agentsrc.sessions"} {
			for _, hdr := range []map[string]string{nil, {LocalKeyHeader: "guess"}, {"Cookie": localKeyCookiePrefix + "x=" + testLocalKey}} {
				if code, body := call(http.MethodPost, "/v1/spaces/default/rpc", `{"method":"`+m+`"}`, hdr); code != http.StatusForbidden ||
					!strings.Contains(body, "local_key_required") {
					t.Errorf("%s: %s %v: HTTP %d %s, want 403 local_key_required", via.name, m, hdr, code, body)
				}
			}
		}
		if code, _ := call(http.MethodGet, "/v1/spaces/default/events", "", nil); code != http.StatusForbidden {
			t.Errorf("%s: events: HTTP %d, want 403", via.name, code)
		}
		if _, body := call(http.MethodGet, "/v1/web/meta", "", nil); strings.Contains(body, `"space"`) || strings.Contains(body, `"version":"`) {
			t.Errorf("%s: meta without key tells about the club: %s", via.name, body)
		}
		if code, _ := call(http.MethodGet, "/?"+LocalKeyParam+"=guess", "", nil); code != http.StatusOK {
			// The client follows the redirect to the page, without a cookie.
			t.Errorf("%s: GET wrong key: HTTP %d", via.name, code)
		}

		// The key is the secret: whoever has it (the owner, who sees the startup log) may use the Hub, proxied or not.
		jar, _ := cookiejar.New(nil)
		browser := &http.Client{Jar: jar}
		resp, err := browser.Get(via.base + "/?" + LocalKeyParam + "=" + testLocalKey)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		req, _ := http.NewRequest(http.MethodPost, via.base+"/v1/spaces/default/rpc", strings.NewReader(`{"method":"club.info"}`))
		req.Header.Set(webCSRFHeader, "1")
		resp, err = browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: owner's browser with the key cookie: HTTP %d, want 200", via.name, resp.StatusCode)
		}
	}
}

// tcpForwarder listens on loopback and copies every connection to target, as socat or ssh -R does.
func tcpForwarder(t *testing.T, target string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				u, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer u.Close()
				go func() { _, _ = io.Copy(u, c) }()
				_, _ = io.Copy(c, u)
			}()
		}
	}()
	return l.Addr().String()
}
