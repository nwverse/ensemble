package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/conformance"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/web"
)

func TestWebLoopbackAndBindChecks(t *testing.T) {
	for _, okAddr := range []string{"127.0.0.1:0", "localhost:7655", "[::1]:7655"} {
		if err := (Config{Addr: okAddr, Web: true}).Check(); err != nil {
			t.Errorf("loopback web config %q rejected: %v", okAddr, err)
		}
	}
	for _, badAddr := range []string{"0.0.0.0:7655", ":7655", "192.168.1.10:7655", "[::]:7655"} {
		if err := (Config{Addr: badAddr, Web: true}).Check(); err == nil {
			t.Errorf("non-loopback web config %q without tokens was accepted", badAddr)
		}
	}
}

func TestWebAssetsTilesAndCSRFGuard(t *testing.T) {
	club, _ := conformance.NewClub(t)
	ctx := context.Background()
	_, _ = club.Space(ctx, core.DefaultSpace)

	srv := httptest.NewServer(NewWithOptions(club, Options{Web: true, Demo: true, Space: core.DefaultSpace, LocalKey: testLocalKey}).Handler())
	defer srv.Close()

	// Root HTML and embedded assets load with strict CSP.
	for _, path := range []string{"/", "/assets/styles.css", "/assets/app.js", "/assets/desktop.js", "/assets/desktop.css"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("GET %s: HTTP %d (%d bytes)", path, resp.StatusCode, len(body))
		}
		if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatalf("GET %s missing CSP: %q", path, resp.Header.Get("Content-Security-Policy"))
		}
	}

	// Meta endpoint reports standalone demo configuration (to a caller with the local key).
	metaReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/web/meta", nil)
	metaReq.Header.Set(LocalKeyHeader, testLocalKey)
	resp, err := http.DefaultClient.Do(metaReq)
	if err != nil {
		t.Fatal(err)
	}
	var meta web.Meta
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !meta.Demo || meta.AuthRequired || meta.Space != "default" || !meta.LocalKeyRequired || !meta.LocalKeyOK {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	// Embedded brand avatar tiles serve clean PNG bytes.
	for _, tile := range []string{"grok_bot.png", "gemini_tasks.png", "claude_duet.png", "echo.zh.png"} {
		r, err := http.Get(srv.URL + "/v1/tiles/" + tile)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "image/png" || len(b) < 64 {
			t.Fatalf("tile %s: HTTP %d %s (%d bytes)", tile, r.StatusCode, r.Header.Get("Content-Type"), len(b))
		}
	}
	r404, err := http.Get(srv.URL + "/v1/tiles/not_a_provider.png")
	if err != nil {
		t.Fatal(err)
	}
	r404.Body.Close()
	if r404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown tile, got %d", r404.StatusCode)
	}

	// RPC without X-Ensemble-Web header is blocked (anti-CSRF).
	noHeaderReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/spaces/default/rpc", strings.NewReader(`{"method":"agentsrc.status"}`))
	noHeaderReq.Header.Set("Content-Type", "application/json")
	noHeaderReq.Header.Set(LocalKeyHeader, testLocalKey)
	noHeaderResp, err := http.DefaultClient.Do(noHeaderReq)
	if err != nil {
		t.Fatal(err)
	}
	noHeaderResp.Body.Close()
	if noHeaderResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF header, got %d", noHeaderResp.StatusCode)
	}

	// RPC with non-loopback Host header is blocked (anti-DNS-rebinding).
	rebindReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/spaces/default/rpc", bytes.NewBufferString(`{"method":"agentsrc.status"}`))
	rebindReq.Host = "evil.rebind.example:7655"
	rebindReq.Header.Set("Content-Type", "application/json")
	rebindReq.Header.Set(webCSRFHeader, "1")
	rebindReq.Header.Set(LocalKeyHeader, testLocalKey)
	rebindResp, err := http.DefaultClient.Do(rebindReq)
	if err != nil {
		t.Fatal(err)
	}
	rebindResp.Body.Close()
	if rebindResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on DNS rebinding Host, got %d", rebindResp.StatusCode)
	}

	// RPC with cross-site Origin header is blocked.
	originReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/spaces/default/rpc", bytes.NewBufferString(`{"method":"agentsrc.status"}`))
	originReq.Header.Set("Content-Type", "application/json")
	originReq.Header.Set(webCSRFHeader, "1")
	originReq.Header.Set(LocalKeyHeader, testLocalKey)
	originReq.Header.Set("Origin", "https://attacker.example")
	originResp, err := http.DefaultClient.Do(originReq)
	if err != nil {
		t.Fatal(err)
	}
	originResp.Body.Close()
	if originResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-site Origin, got %d", originResp.StatusCode)
	}

	// Same-origin loopback Web UI RPC succeeds.
	validReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/spaces/default/rpc", bytes.NewBufferString(`{"method":"agentsrc.status"}`))
	validReq.Header.Set("Content-Type", "application/json")
	validReq.Header.Set(webCSRFHeader, "1")
	validReq.Header.Set(LocalKeyHeader, testLocalKey)
	validResp, err := http.DefaultClient.Do(validReq)
	if err != nil {
		t.Fatal(err)
	}
	validResp.Body.Close()
	if validResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid loopback web RPC, got %d", validResp.StatusCode)
	}
}
