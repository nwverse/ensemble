package serve

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/conformance"
)

const (
	devRead  = "device-test-read-token-0123456789abcdef"
	devAdmin = "device-test-admin-token-0123456789abcdef"
)

type deviceHub struct {
	t       *testing.T
	s       *Server
	h       http.Handler
	cookies map[string]string
	last    *http.Cookie
}

func newDeviceHub(t *testing.T, path string, f TokensFile) *deviceHub {
	t.Helper()
	club, _ := conformance.NewClub(t)
	tokens, err := NewTokens(f)
	if err != nil {
		t.Fatal(err)
	}
	s := NewWithOptions(club, Options{Tokens: tokens, Web: true, DevicesFile: path})
	return &deviceHub{t: t, s: s, h: s.Handler(), cookies: map[string]string{}}
}

// do sends one request as the browser would: same origin, with the cookies kept so far.
func (d *deviceHub) do(method, path, token, body string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	d.t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1:7655"+path, strings.NewReader(body))
	r.Header.Set(webCSRFHeader, "1")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Origin", "http://127.0.0.1:7655")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range d.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	for _, f := range change {
		f(r)
	}
	w := httptest.NewRecorder()
	d.h.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		d.last = c
		if c.MaxAge < 0 {
			delete(d.cookies, c.Name)
		} else {
			d.cookies[c.Name] = c.Value
		}
	}
	return w
}

func (d *deviceHub) want(what string, w *httptest.ResponseRecorder, status int) {
	d.t.Helper()
	if w.Code != status {
		d.t.Fatalf("%s: HTTP %d %s, want %d", what, w.Code, w.Body, status)
	}
}

func (d *deviceHub) rpc(method string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	d.t.Helper()
	return d.do(http.MethodPost, "/v1/spaces/default/rpc", "", `{"method":"`+method+`"}`, change...)
}

func (d *deviceHub) remember(token string) {
	d.t.Helper()
	d.want("remember", d.do(http.MethodPost, "/v1/web/device", token, ""), http.StatusOK)
}

func TestDeviceStaysSignedInAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "web-devices.json")
	d := newDeviceHub(t, path, TokensFile{Read: []string{devRead}, Admin: []string{devAdmin}})
	d.want("before", d.rpc("agentsrc.status"), http.StatusUnauthorized)
	d.remember(devRead)
	c := d.last
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Secure || c.MaxAge != 30*24*3600 || c.Path != "/" {
		t.Errorf("cookie %+v", c)
	}
	d.want("read", d.rpc("agentsrc.status"), http.StatusOK)
	d.want("admin method with a read device", d.rpc("club.info"), http.StatusForbidden)

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), devRead) || strings.Contains(string(b), c.Value) {
		t.Error("the file holds the token or the cookie's secret")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v", st.Mode())
	}

	// The same file under another serve: still signed in, at the level the token has now.
	e := newDeviceHub(t, path, TokensFile{Admin: []string{devRead}})
	e.cookies = d.cookies
	e.want("after a restart, now admin", e.rpc("club.info"), http.StatusOK)
}

func TestDeviceEnds(t *testing.T) {
	tokens := TokensFile{Read: []string{devRead}}
	copied := func(d *deviceHub) map[string]string {
		m := map[string]string{}
		for k, v := range d.cookies {
			m[k] = v
		}
		return m
	}
	t.Run("sign out", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "web-devices.json")
		d := newDeviceHub(t, path, tokens)
		d.remember(devRead)
		stolen := copied(d)
		d.want("sign out", d.do(http.MethodDelete, "/v1/web/device", "", ""), http.StatusNoContent)
		if len(d.cookies) != 0 {
			t.Error("the browser keeps its cookie")
		}
		d.cookies = stolen
		d.want("a copied cookie", d.rpc("agentsrc.status"), http.StatusUnauthorized)
		e := newDeviceHub(t, path, tokens)
		e.cookies = stolen
		e.want("a copied cookie after a restart", e.rpc("agentsrc.status"), http.StatusUnauthorized)
	})
	t.Run("30 days", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "web-devices.json")
		d := newDeviceHub(t, path, tokens)
		start := time.Now()
		d.s.devices.now = func() time.Time { return start }
		d.remember(devRead)
		d.s.devices.now = func() time.Time { return start.Add(DeviceTTL - time.Second) }
		d.want("just before", d.rpc("agentsrc.status"), http.StatusOK)
		d.s.devices.now = func() time.Time { return start.Add(DeviceTTL) }
		d.want("extending itself", d.do(http.MethodPost, "/v1/web/device", "", ""), http.StatusUnauthorized)
		d.want("over", d.rpc("agentsrc.status"), http.StatusUnauthorized)
		if len(d.cookies) != 0 || len(d.s.devices.byID) != 0 {
			t.Error("an ended device is kept")
		}
	})
	t.Run("token revoked", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "web-devices.json")
		d := newDeviceHub(t, path, tokens)
		d.remember(devRead)
		e := newDeviceHub(t, path, TokensFile{Read: []string{"another-read-token-0123456789abcdef"}})
		e.cookies = copied(d)
		e.want("revoked", e.rpc("agentsrc.status"), http.StatusUnauthorized)
		if len(e.cookies) != 0 {
			t.Error("the browser keeps its cookie")
		}
		if b, _ := os.ReadFile(path); strings.Contains(string(b), "token_mark") {
			t.Errorf("the file keeps the device: %s", b)
		}
	})
	t.Run("the event stream too", func(t *testing.T) {
		d := newDeviceHub(t, "", tokens)
		d.s.heartbeat = 5 * time.Millisecond
		d.remember(devRead)
		stolen := copied(d)
		done := make(chan struct{})
		go func() {
			defer close(done)
			r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7655/v1/spaces/default/events", nil)
			r.Header.Set(webCSRFHeader, "1")
			for k, v := range stolen {
				r.AddCookie(&http.Cookie{Name: k, Value: v})
			}
			d.h.ServeHTTP(httptest.NewRecorder(), r)
		}()
		select {
		case <-done:
			t.Fatal("the stream ended while signed in")
		case <-time.After(50 * time.Millisecond):
		}
		d.want("sign out", d.do(http.MethodDelete, "/v1/web/device", "", ""), http.StatusNoContent)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the stream goes on after signing out")
		}
	})
}

func TestDeviceCookieOnlyFromTheHub(t *testing.T) {
	d := newDeviceHub(t, "", TokensFile{Admin: []string{devAdmin}})
	d.remember(devAdmin)
	for name, change := range map[string]func(*http.Request){
		"no header":          func(r *http.Request) { r.Header.Del(webCSRFHeader) },
		"another site":       func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"another port":       func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		"another host":       func(r *http.Request) { r.Host = "127.0.0.1:7656" },
		"a wrong token wins": func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") },
	} {
		kept := len(d.cookies)
		if w := d.rpc("club.info", change); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: HTTP %d", name, w.Code)
		}
		if len(d.cookies) != kept {
			t.Errorf("%s signed the device out", name)
		}
	}
	d.want("sign out from another site", d.do(http.MethodDelete, "/v1/web/device", "", "",
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }), http.StatusForbidden)
	d.want("still signed in", d.rpc("club.info"), http.StatusOK)
	d.want("a wrong token", d.do(http.MethodPost, "/v1/web/device", "wrong", ""), http.StatusUnauthorized)

	d.do(http.MethodPost, "/v1/web/device", devAdmin, "", func(r *http.Request) { r.Header.Set("Origin", "https://127.0.0.1:7655") })
	if !d.last.Secure {
		t.Error("a page on HTTPS gets a cookie that plain HTTP may carry")
	}
	d.do(http.MethodPost, "/v1/web/device", devAdmin, "", func(r *http.Request) { r.Host = "hub.example" })
	if !d.last.Secure {
		t.Error("a hub beyond loopback gets a cookie that plain HTTP may carry")
	}
}

func TestDeviceOnlyWithTokens(t *testing.T) {
	club, _ := conformance.NewClub(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7655/v1/web/device", nil)
	NewWithOptions(club, Options{Web: true}).Handler().ServeHTTP(w, r)
	if w.Code == http.StatusOK {
		t.Error("a tokenless hub remembers a device")
	}
}

func TestDevicesAreCapped(t *testing.T) {
	d := openDevices("", nil)
	first, _, _ := d.add("m")
	for range maxDevices {
		if _, _, err := d.add("m"); err != nil {
			t.Fatal(err)
		}
	}
	if len(d.byID) != maxDevices || d.mark(first) != "" {
		t.Errorf("%d devices, the oldest kept: %v", len(d.byID), d.mark(first) != "")
	}
}
