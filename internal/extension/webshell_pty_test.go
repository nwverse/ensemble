package extension

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
)

// recHub records what a session sends the hub.
type recHub struct {
	mu     sync.Mutex
	out    strings.Builder
	seqs   []int
	closed map[string]string
	codes  map[string]*int
}

func (h *recHub) TerminalFrame(id string, seq int, data []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.out.Write(data)
	h.seqs = append(h.seqs, seq)
	return nil
}

func (h *recHub) TerminalClosed(id string, code *int, reason string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed == nil {
		h.closed, h.codes = map[string]string{}, map[string]*int{}
	}
	h.closed[id], h.codes[id] = reason, code
	return nil
}

func (h *recHub) output() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.out.String()
}

func (h *recHub) closedReason(id string) (string, *int, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.closed[id]
	return r, h.codes[id], ok
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

const testAccount = "a0123456789ab"

// shellsForTest runs a local /bin/sh in the PTY in place of ssh: the same PTY, pump and lifecycle.
func shellsForTest(h *recHub) *webShells {
	return &webShells{
		hub: func() webShellHub { return h },
		resolve: func(_ context.Context, id string) (webShellAccount, error) {
			if id != testAccount {
				return webShellAccount{}, &ext.Error{Code: "not_found", Message: "no such account"}
			}
			return webShellAccount{Target: core.SSHTarget{Target: "dev@100.64.0.1"}, Title: "Grok · sandbox", Provider: grokBot}, nil
		},
		argv: func(core.SSHTarget) ([]string, error) { return []string{"/bin/sh", "-i"}, nil },
		open: map[string]*webShell{},
	}
}

func openShell(t *testing.T, w *webShells, id string) {
	t.Helper()
	res, err := w.Open(context.Background(), wire.TerminalOpenParams{SessionID: wire.TerminalSessionID(id), Target: webShellTarget(testAccount), Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("open %s: %v", id, err)
	}
	if string(res.SessionID) != id || res.Title != "Grok · sandbox" {
		t.Fatalf("open result = %+v", res)
	}
}

func TestWebShellRunsARealPTY(t *testing.T) {
	h := &recHub{}
	w := shellsForTest(h)
	openShell(t, w, "s1")
	ctx := context.Background()
	// The shell sees a terminal: stty answers with the size the hub gave, then the size after a resize.
	if err := w.Input(ctx, "s1", []byte("stty size; echo MARK-$((40+2))\n")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "first output", func() bool { return strings.Contains(h.output(), "24 80") && strings.Contains(h.output(), "MARK-42") })
	if err := w.Resize(ctx, wire.TerminalResizeParams{SessionID: "s1", Cols: 132, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	if err := w.Input(ctx, "s1", []byte("stty size\n")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "resized size", func() bool { return strings.Contains(h.output(), "40 132") })
	if err := w.Input(ctx, "s1", []byte("exit 3\n")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "closed", func() bool { _, _, ok := h.closedReason("s1"); return ok })
	reason, code, _ := h.closedReason("s1")
	if reason != "exited" || code == nil || *code != 3 {
		t.Fatalf("closed = %q %v, want exited 3", reason, code)
	}
	h.mu.Lock()
	seqs := slices.Clone(h.seqs)
	h.mu.Unlock()
	for i, s := range seqs {
		if s != i+1 {
			t.Fatalf("frame seqs %v are not 1, 2, 3…", seqs)
		}
	}
	if _, ok := w.get("s1"); ok {
		t.Fatal("an ended session is still open")
	}
	if err := w.Input(ctx, "s1", []byte("x")); err == nil {
		t.Fatal("input to an ended session was accepted")
	}
}

func TestWebShellCloseHangsUp(t *testing.T) {
	h := &recHub{}
	w := shellsForTest(h)
	openShell(t, w, "s1")
	if err := w.Input(context.Background(), "s1", []byte("sleep 600\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(context.Background(), wire.TerminalCloseParams{SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "closed", func() bool { _, _, ok := h.closedReason("s1"); return ok })
	if reason, _, _ := h.closedReason("s1"); reason != "closed" {
		t.Fatalf("reason = %q, want closed", reason)
	}
	if err := w.Close(context.Background(), wire.TerminalCloseParams{SessionID: "s1"}); err != nil {
		t.Fatalf("closing twice: %v", err)
	}
}

func TestWebShellRefuses(t *testing.T) {
	h := &recHub{}
	w := shellsForTest(h)
	ctx := context.Background()
	code := func(err error) string {
		var e *ext.Error
		if errors.As(err, &e) {
			return e.Code
		}
		return ""
	}
	for _, target := range []string{"", "acct.", "acct.nothex", "a0123456789ab", "ssh.a0123456789ab", "acct.a0123456789ab/x"} {
		_, err := w.Open(ctx, wire.TerminalOpenParams{SessionID: "x", Target: target, Cols: 80, Rows: 24})
		if code(err) != "invalid_target" {
			t.Errorf("target %q: err = %v, want invalid_target", target, err)
		}
	}
	if _, err := w.Open(ctx, wire.TerminalOpenParams{SessionID: "x", Target: webShellTarget("a000000000000"), Cols: 80, Rows: 24}); code(err) != "not_found" {
		t.Errorf("unknown account: %v", err)
	}
	if _, err := w.Open(ctx, wire.TerminalOpenParams{SessionID: "x", Target: webShellTarget(testAccount), Cols: 0, Rows: 24}); code(err) != "invalid_params" {
		t.Errorf("zero cols: %v", err)
	}
	off := shellsForTest(h)
	off.hub = func() webShellHub { return nil }
	if _, err := off.Open(ctx, wire.TerminalOpenParams{SessionID: "x", Target: webShellTarget(testAccount), Cols: 80, Rows: 24}); code(err) != "unavailable" {
		t.Errorf("no hub: %v", err)
	}
	// At most four at once, as the hub allows; a fifth is refused and a closed one frees its place.
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		openShell(t, w, id)
	}
	if _, err := w.Open(ctx, wire.TerminalOpenParams{SessionID: "s5", Target: webShellTarget(testAccount), Cols: 80, Rows: 24}); code(err) != "too_many_sessions" {
		t.Fatalf("fifth session: %v", err)
	}
	if _, err := w.Open(ctx, wire.TerminalOpenParams{SessionID: "s1", Target: webShellTarget(testAccount), Cols: 80, Rows: 24}); code(err) != "invalid_params" {
		t.Fatalf("same session id twice: %v", err)
	}
	w.closeAll(5 * time.Second)
	waitUntil(t, "all closed", func() bool {
		for _, id := range []string{"s1", "s2", "s3", "s4"} {
			if _, _, ok := h.closedReason(id); !ok {
				return false
			}
		}
		return true
	})
	openShell(t, w, "s5")
	w.closeAll(5 * time.Second)
}

func TestWebShellArgv(t *testing.T) {
	for _, tc := range []struct {
		target core.SSHTarget
		want   string
		bad    bool
	}{
		{core.SSHTarget{Target: "dev@100.64.0.1"}, "ssh -tt -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new -o ServerAliveInterval=30 -- dev@100.64.0.1", false},
		{core.SSHTarget{Target: "dev@host:2222"}, "ssh -tt -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new -o ServerAliveInterval=30 -p 2222 -- dev@host", false},
		{core.SSHTarget{Target: "box", Transport: core.TransportTailscale}, "tailscale ssh -- box", false},
		{core.SSHTarget{Target: "box:22", Transport: core.TransportTailscale}, "", true},
		{core.SSHTarget{Target: "-oProxyCommand=x"}, "", true},
		{core.SSHTarget{Target: "dev@host; rm -rf /"}, "", true},
	} {
		got, err := webShellArgv(tc.target)
		if tc.bad {
			if err == nil {
				t.Errorf("%+v: accepted as %q", tc.target, got)
			}
			continue
		}
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("%+v: %q %v, want %q", tc.target, got, err, tc.want)
		}
	}
	if got := webShellOpenLink(testAccount); got != "persona://ext-terminal/personal-agent-club/acct."+testAccount {
		t.Fatalf("open link = %q", got)
	}
	if err := wire.CheckExtensionOpenFor(webShellOpenLink(testAccount), ID); err != nil {
		t.Fatalf("the hub refuses the open link: %v", err)
	}
	if err := wire.CheckExtensionOpen(nativeTerminalLink("pac-grok-bot-a0123456789ab")); err != nil {
		t.Fatalf("the hub refuses the native terminal link: %v", err)
	}
}
