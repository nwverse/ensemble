package serve

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/companion"
)

func TestCompanionBFFPrivateTransportAndAuthorization(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ensemble-cp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "cp.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err = os.Chmod(sock, 0600); err != nil {
		t.Fatal(err)
	}
	calls := make(chan companion.Request, 8)
	bridge := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != companion.PrivatePath || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			t.Error("credential/route forwarded")
		}
		var in companion.Request
		if json.NewDecoder(r.Body).Decode(&in) != nil || !in.Valid() {
			t.Error("unvalidated input")
			w.WriteHeader(400)
			return
		}
		calls <- in
		out := companion.Reply{Mode: "persona-companion", Available: true}
		switch in.Op {
		case "capabilities":
			out.Accounts = []companion.Account{{ID: "accountA", Label: "A", Provider: "fixture"}}
		case "submit":
			out.Task = &companion.Task{ID: "taskA", State: "pending_approval"}
		case "task", "dispatch":
			out.Task = &companion.Task{ID: "taskA", State: "done", Result: "fixture result"}
		}
		_ = json.NewEncoder(w).Encode(out)
	})}
	defer bridge.Close()
	go bridge.Serve(l)
	cp, err := companion.NewUnixClient(sock)
	if err != nil {
		t.Fatal(err)
	}
	read, write := strings.Repeat("r", 48), strings.Repeat("w", 48)
	tokens, err := NewTokens(TokensFile{Read: []string{read}, Write: []string{write}})
	if err != nil {
		t.Fatal(err)
	}
	h := NewWithOptions(nil, Options{Web: true, Tokens: tokens, Companion: cp}).Handler()
	hit := func(tok, site, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/v1/web/companion", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Cookie", "must-not-leave=fixture")
		r.Header.Set("Origin", "https://ensemble.example.test")
		r.Header.Set("Sec-Fetch-Site", site)
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got %d %s, wanted %d", w.Code, w.Body.String(), want)
		}
		return w.Body.String()
	}
	hit("", "same-origin", `{"op":"capabilities"}`, 401)
	hit(read, "cross-site", `{"op":"capabilities"}`, 403)
	hit(read, "same-origin", `{"op":"capabilities","token":"not accepted"}`, 400)
	hit(read, "same-origin", `{"op":"audio"}`, 400)
	req := `{"op":"submit","account_id":"accountA","session_id":"sessionA","idempotency_key":"draft-1","text":"fixture"}`
	hit(read, "same-origin", req, 403)
	dispatch := `{"op":"dispatch","task_id":"taskA"}`
	hit(read, "same-origin", dispatch, 403)
	if len(calls) != 0 {
		t.Fatal("unauthorized request reached bridge")
	}
	hit(read, "same-origin", `{"op":"capabilities"}`, 200)
	out := hit(write, "same-origin", req, 200)
	if !strings.Contains(out, "pending_approval") {
		t.Fatal("submission was treated as approved")
	}
	out = hit(read, "same-origin", `{"op":"task","task_id":"taskA"}`, 200)
	if !strings.Contains(out, "fixture result") {
		t.Fatal("task receipt missing")
	}
	hit(write, "same-origin", dispatch, 200)
	if len(calls) != 4 {
		t.Fatal("wrong transport call count/replay")
	}
	if err = os.Chmod(sock, 0666); err != nil {
		t.Fatal(err)
	}
	hit(read, "same-origin", `{"op":"capabilities"}`, 503)
	if len(calls) != 4 {
		t.Fatal("BFF used wider socket")
	}
	if _, err := cp.Call(context.Background(), companion.Request{Op: "commit"}); err != companion.ErrInvalid {
		t.Fatal(err)
	}
}
