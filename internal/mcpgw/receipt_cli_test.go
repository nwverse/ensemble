package mcpgw

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Set PAC_TEST_BINARY to the built personal-agent-club binary for a real CLI-to-OAuth round trip.
func TestReceiptCLI(t *testing.T) {
	binary := os.Getenv("PAC_TEST_BINARY")
	if binary == "" {
		t.Skip("PAC_TEST_BINARY unset")
	}
	e := newEnv(t)
	src, dst := e.l2("acct_a"), e.l2("acct_b")
	server := httptest.NewServer(e.h)
	defer server.Close()
	proposal, _ := structured(t, e.call(src, ToolRequestHandoff, map[string]any{"intent": "review", "summary": "synthetic", "idempotency_key": "one"}))
	id := proposal["task_id"].(string)
	check := func(token, want string) {
		t.Helper()
		cmd := exec.Command(binary, "mcp-status", "-issuer", server.URL, "-task-id", id)
		cmd.Stdin = strings.NewReader(token)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if want == "" {
			if err == nil || len(out) != 0 {
				t.Fatal("unauthorized read")
			}
			return
		}
		var r map[string]any
		if err != nil || json.Unmarshal(out, &r) != nil || r["task_id"] != id || r["status"] != want {
			t.Fatal(err, stderr.String(), r)
		}
	}
	check(src, "pending_approval")
	check(dst, "")
	h, _ := e.store.Handoff(context.Background(), id)
	if _, err := e.store.ResolveHandoff(context.Background(), Resolution{HandoffID: id, Fingerprint: h.Fingerprint, Approve: true, TargetAccountID: "acct_b"}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	check(src, "queued")
	for _, state := range []string{"delivered", "running", "done"} {
		e.call(dst, ToolReportStatus, map[string]any{"task_id": id, "state": state, "summary": "synthetic"})
		check(src, state)
	}
	if _, err := e.store.RevokeAccountTokens(context.Background(), "acct_a", e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	check(src, "")
}
