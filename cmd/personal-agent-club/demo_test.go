package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
)

func TestServeDemoModeEndToEnd(t *testing.T) {
	u := newUpstream(t)
	d, _, errOut := testDeps(u)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.ctx = ctx

	dataDir := filepath.Join(t.TempDir(), "untouched-data")
	var boundAddr string
	ready := make(chan struct{})
	d.listening = func(addrs []net.Addr) {
		if len(addrs) > 0 {
			boundAddr = addrs[0].String()
		}
		close(ready)
	}

	var mu sync.Mutex
	d.stderr = lockedWriter{&mu, errOut}
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- runWith([]string{"serve", "--demo", "--listen", "127.0.0.1:0", "--data", dataDir, "--poll", "0"}, d)
	}()

	select {
	case <-ready:
	case c := <-codeCh:
		t.Fatalf("serve --demo exited early (%d): %s", c, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("serve --demo did not start listening")
	}

	// Demo mode must never create or lock the on-disk data directory.
	if _, err := os.Stat(dataDir); err == nil {
		t.Fatalf("demo mode touched disk data directory %s", dataDir)
	}

	baseURL := "http://" + boundAddr
	// The startup log prints the URL with this start's local key (#128); a browser opening it keeps the key in a cookie.
	mu.Lock()
	logs := errOut.String()
	mu.Unlock()
	m := regexp.MustCompile(`url="?(http://[^"\s]+)`).FindStringSubmatch(logs)
	if m == nil || !strings.HasPrefix(m[1], baseURL+"/?key=") || strings.Count(logs, m[1][len(baseURL+"/?key="):]) != 1 {
		t.Fatalf("startup log has no URL with a local key: %s", logs)
	}
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	resp, err := browser.Get(m[1])
	if err != nil {
		t.Fatal(err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(htmlBytes), "Ensemble") || resp.Request.URL.RawQuery != "" {
		t.Fatalf("GET %s: HTTP %d, landed on %s", m[1], resp.StatusCode, resp.Request.URL)
	}

	// Without the key, even a direct loopback request with the Web header gets nothing.
	noKey, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/spaces/default/rpc", strings.NewReader(`{"method":"agentsrc.status"}`))
	noKey.Header.Set("X-Ensemble-Web", "1")
	if r, err := http.DefaultClient.Do(noKey); err != nil {
		t.Fatal(err)
	} else if r.Body.Close(); r.StatusCode != http.StatusForbidden {
		t.Fatalf("RPC without the local key: HTTP %d, want 403", r.StatusCode)
	}

	callRPC := func(method string, params any, out any) {
		t.Helper()
		rawBody, _ := json.Marshal(map[string]any{"method": method, "params": params})
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/spaces/default/rpc", bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Ensemble-Web", "1")
		r, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(r.Body)
			t.Fatalf("%s: HTTP %d %s", method, r.StatusCode, b)
		}
		var env struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(env.Result), "synth-cred-") {
			t.Fatalf("%s leaked synthetic credential: %s", method, env.Result)
		}
		if out != nil {
			if err := json.Unmarshal(env.Result, out); err != nil {
				t.Fatal(err)
			}
		}
	}

	var status protocol.StatusResult
	callRPC("agentsrc.status", nil, &status)
	if len(status.Accounts) != 6 {
		t.Fatalf("expected 6 demo accounts, got %d", len(status.Accounts))
	}

	var sessions protocol.SessionsResult
	callRPC("agentsrc.sessions", nil, &sessions)
	if len(sessions.Sessions) < 7 {
		t.Fatalf("expected >=7 demo sessions, got %d", len(sessions.Sessions))
	}

	cancel()
	if code := <-codeCh; code != 0 {
		mu.Lock()
		logs := errOut.String()
		mu.Unlock()
		t.Fatalf("serve --demo exited with %d: %s", code, logs)
	}
}
