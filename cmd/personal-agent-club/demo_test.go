package main

import (
	"bufio"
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
	"slices"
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
	if len(status.Accounts) != 7 {
		t.Fatalf("expected 7 demo accounts, got %d", len(status.Accounts))
	}

	var sessions protocol.SessionsResult
	callRPC("agentsrc.sessions", nil, &sessions)
	if len(sessions.Sessions) < 7 {
		t.Fatalf("expected >=7 demo sessions, got %d", len(sessions.Sessions))
	}

	// The demo's confirmation cards over HTTP: read, a stale fingerprint, allow, a second allow; the SSE stream says
	// the session changed.
	var benchKey string
	for _, s := range sessions.Sessions {
		if strings.HasSuffix(s.SessionKey, ":task-cjk-bench") {
			benchKey = s.SessionKey
			if s.Status != protocol.SessionStatusWaiting || s.PendingActionFingerprint == "" {
				t.Fatalf("bench session is not waiting on a card: %+v", s)
			}
		}
	}
	if benchKey == "" {
		t.Fatal("no task-cjk-bench session")
	}
	evReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/spaces/default/events", nil)
	evReq.Header.Set("X-Ensemble-Web", "1")
	evResp, err := browser.Do(evReq)
	if err != nil {
		t.Fatal(err)
	}
	defer evResp.Body.Close()
	if evResp.StatusCode != http.StatusOK || !strings.HasPrefix(evResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("events: HTTP %d %s", evResp.StatusCode, evResp.Header.Get("Content-Type"))
	}
	updated := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(evResp.Body)
		event := ""
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				event = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok && event == protocol.EventUpdated {
				updated <- v
			}
		}
	}()

	var read struct {
		Action *struct {
			Command            string `json:"command"`
			Fingerprint        string `json:"card_fingerprint"`
			SafeEligible       bool   `json:"safe_eligible"`
			SafeReason         string `json:"safe_reason"`
			AutoConfirmRedline *struct {
				Pass bool `json:"pass"`
			} `json:"auto_confirm_redline"`
		} `json:"action"`
	}
	callRPC(protocol.MethodClubActionsRead, map[string]any{"session_key": benchKey}, &read)
	if read.Action == nil || read.Action.Command != "go test ./..." || !read.Action.SafeEligible || read.Action.SafeReason == "" ||
		read.Action.AutoConfirmRedline == nil || !read.Action.AutoConfirmRedline.Pass || read.Action.Fingerprint == "" {
		t.Fatalf("club.actions.read: %+v", read.Action)
	}
	resolveRPC := func(fp string) (int, string, protocol.ResolveActionResult) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"method": protocol.MethodClubActionsResolve,
			"params": map[string]any{"session_key": benchKey, "decision": "allow", "card_fingerprint": fp}})
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/spaces/default/rpc", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Ensemble-Web", "1")
		r, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var env struct {
			Result protocol.ResolveActionResult `json:"result"`
			Error  *protocol.Error              `json:"error"`
		}
		if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		reason := ""
		if env.Error != nil {
			reason = env.Error.Reason
		}
		return r.StatusCode, reason, env.Result
	}
	if code, reason, _ := resolveRPC("demo-stale"); code != http.StatusConflict || reason != protocol.ReasonFingerprintMismatch {
		t.Fatalf("stale fingerprint: HTTP %d %s", code, reason)
	}
	if code, reason, res := resolveRPC(read.Action.Fingerprint); code != http.StatusOK || !res.Resolved || res.CardFingerprint != read.Action.Fingerprint {
		t.Fatalf("allow: HTTP %d %s %+v", code, reason, res)
	}
	for seen := false; !seen; {
		select {
		case data := <-updated:
			var ev protocol.UpdatedEvent
			seen = json.Unmarshal([]byte(data), &ev) == nil && slices.Contains(ev.SessionKeys, benchKey)
		case <-time.After(5 * time.Second):
			t.Fatal("no agentsrc.updated event for the resolved session")
		}
	}
	if code, reason, _ := resolveRPC(read.Action.Fingerprint); code != http.StatusConflict || reason != protocol.ReasonNoPendingAction {
		t.Fatalf("second resolve: HTTP %d %s", code, reason)
	}
	callRPC(protocol.MethodClubActionsRead, map[string]any{"session_key": benchKey}, &read)
	if read.Action != nil {
		t.Fatalf("card still pending after allow: %+v", read.Action)
	}

	cancel()
	if code := <-codeCh; code != 0 {
		mu.Lock()
		logs := errOut.String()
		mu.Unlock()
		t.Fatalf("serve --demo exited with %d: %s", code, logs)
	}
}
