package core

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

// Reads the site throttles (or the adapter paces) for the whole login are said once per round, with how many
// sessions wait, not once per session: a round over many old ChatGPT conversations otherwise logged a 429 line for
// each, every minute. Other per-session errors are still logged one by one.
func TestThrottledSessionReadsAreLoggedOncePerRound(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "chatgpt_chat")
	var buf bytes.Buffer
	e.space.club.opts.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.p.sessions = []provider.RemoteSession{{ExternalID: "c-1", CanSend: true, LastActivityMs: 1}, {ExternalID: "c-2", CanSend: true, LastActivityMs: 2}, {ExternalID: "c-3", CanSend: true, LastActivityMs: 3}}
	e.p.msgErr = func(string) error {
		return &provider.Error{Code: provider.CodeRateLimited, Retryable: true, ReadLimit: true, Cause: "paced"}
	}
	a := e.pair(t, "fixture-credential-1")
	buf.Reset()
	if err := e.space.SyncAccount(ctx, a.AccountID); err != nil {
		t.Fatal(err)
	}
	logs := buf.String()
	if n := strings.Count(logs, "session sync deferred"); n != 1 || !strings.Contains(logs, "deferred=3") {
		t.Fatalf("deferred lines %d:\n%s", n, logs)
	}
	if strings.Contains(logs, "session sync skipped") {
		t.Fatalf("throttled reads logged one by one:\n%s", logs)
	}
	if got, _ := e.space.Account(ctx, a.AccountID); got.LastError != "" {
		t.Fatalf("paced reads failed the account: %q", got.LastError)
	}
}
