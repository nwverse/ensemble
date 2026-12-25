package extension

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/ensemble/internal/companion"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCompanionSourceExactPrincipalAndEnrolledAccounts(t *testing.T) {
	const a = "a000000000001"
	const b = "a000000000002"
	allow := []string{a}
	calls := 0
	h := companionSource(func() []string { return allow }, func(_ context.Context, sp, method string, _ json.RawMessage) (any, error) {
		calls++
		if sp != core.DefaultSpace {
			t.Fatal("wrong space")
		}
		switch method {
		case "agentsrc.status":
			return protocol.StatusResult{Enabled: true, Accounts: []protocol.Account{
				{AccountID: a, Status: protocol.AccountActive, AssistantControl: "read", Provider: "gemini_tasks", Email: "account@private.test"},
				{AccountID: b, Status: protocol.AccountActive, AssistantControl: "confirm", Provider: "grok_bot", Email: "other@private.test"},
			}}, nil
		case "agentsrc.sessions":
			return protocol.SessionsResult{Sessions: []protocol.Session{
				{SessionKey: "private-session-key", AccountID: a, Provider: "gemini_tasks", Title: "selected session", PreviewText: "private message"},
				{SessionKey: "outside-id", AccountID: b, Provider: "grok_bot", Title: "other account session"},
			}}, nil
		default:
			t.Fatal("source tried unauthorized call")
			return nil, nil
		}
	})
	hit := func(role, device, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "http://plugin"+companion.PrivatePath, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(wire.HeaderRole, role)
		r.Header.Set("X-Persona-Device", device)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got %d %s; want %d", w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	hit("full", companionBridgeIdentity, `{"op":"capabilities"}`, http.StatusForbidden)
	hit("extension", "extension:other", `{"op":"capabilities"}`, http.StatusForbidden)
	hit("extension", companionBridgeIdentity, `{"op":"sessions","account_id":"`+b+`"}`, http.StatusForbidden)
	hit("extension", companionBridgeIdentity, `{"op":"submit","account_id":"`+a+`","session_id":"s","idempotency_key":"k","text":"fixture"}`, http.StatusForbidden)
	if calls != 0 {
		t.Fatal("unauthorized request reached live source")
	}
	cap := hit("extension", companionBridgeIdentity, `{"op":"capabilities"}`, http.StatusOK)
	sessions := hit("extension", companionBridgeIdentity, `{"op":"sessions"}`, http.StatusOK)
	for _, bad := range []string{b, "@private.test", "private-session-key", "private message", "other account session"} {
		if strings.Contains(cap+sessions, bad) {
			t.Errorf("ungranted or private field: %s", bad)
		}
	}
	if !strings.Contains(cap, `"id":"sessions"`) || strings.Contains(cap, `"id":"submit"`) || !strings.Contains(sessions, "selected session") {
		t.Fatal("source capabilities did not match verified scope")
	}
	allow = nil
	hit("extension", companionBridgeIdentity, `{"op":"sessions"}`, http.StatusForbidden)
}

// The synthetic hub below reproduces the documented credential boundary:
// bridge scoped token verifies first, the hub strips it and emits caller
// metadata. This is not a live Persona installation or an owner grant.
func TestCompanionApprovedBridgeRoundTrip(t *testing.T) {
	const a = "a000000000001"
	const path = "/api/v1/extensions/personal-agent-club" + companion.PrivatePath
	const token = "synthetic-extension-runtime-token"
	source := companionSource(func() []string { return []string{a} }, func(_ context.Context, _ string, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "agentsrc.status":
			return protocol.StatusResult{Enabled: true, Accounts: []protocol.Account{
				{AccountID: a, Status: protocol.AccountActive, AssistantControl: "read", Provider: "gemini_tasks"},
			}}, nil
		case "agentsrc.sessions":
			return protocol.SessionsResult{Sessions: []protocol.Session{
				{AccountID: a, SessionKey: "confidential-session-key", Title: "fixture conversation"},
			}}, nil
		default:
			t.Fatal("unexpected source method")
			return nil, nil
		}
	})
	var revoked atomic.Bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if revoked.Load() || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(403)
			return
		}
		r = r.Clone(r.Context())
		r.Host = "plugin"
		r.URL.Path = companion.PrivatePath
		r.Header.Del("Authorization")
		r.Header.Set(wire.HeaderRole, "extension")
		r.Header.Set("X-Persona-Device", companionBridgeIdentity)
		source.ServeHTTP(w, r)
	}))
	defer hub.Close()
	if _, err := companion.NewPersonaClient(hub.URL, token, []string{"agents.read", companion.PersonaCallScope}); err != companion.ErrDenied {
		t.Fatal("overbroad initial scopes accepted")
	}
	client, err := companion.NewPersonaClient(hub.URL, token, []string{companion.PersonaCallScope})
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.MkdirTemp("/tmp", "ensemble-bridge-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	sock, err := companion.StartBridge(ctx, d, client)
	if err != nil {
		t.Fatal(err)
	}
	bff, err := companion.NewUnixClient(sock)
	if err != nil {
		t.Fatal(err)
	}
	out, err := bff.Call(ctx, companion.Request{Op: "sessions", AccountID: a})
	if err != nil || len(out.Sessions) != 1 || out.Sessions[0].Title != "fixture conversation" || out.Sessions[0].ID == "confidential-session-key" {
		t.Fatalf("scoped bridge read: %+v %v", out, err)
	}
	if _, err = bff.Call(ctx, companion.Request{Op: "submit", AccountID: a, SessionID: out.Sessions[0].ID, IdempotencyKey: "x", Text: "fixture"}); err != companion.ErrDenied {
		t.Fatal("read-only bridge allowed submit", err)
	}
	revoked.Store(true)
	if _, err = bff.Call(ctx, companion.Request{Op: "capabilities"}); err != companion.ErrDenied {
		t.Fatal("revoked bridge fell back to old authorization", err)
	}
}
