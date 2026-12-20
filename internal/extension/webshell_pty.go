package extension

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

// The interactive WebShell (Persona's terminal_sessions extension point, nwverse/persona#16741): the hub opens a
// session only after the owner confirmed it on a full device, then relays the owner's keystrokes here and this
// program's PTY output back to that one connection. A session is a real pseudo-terminal (creack/pty) running ssh or
// tailscale ssh to the account's saved SSH target. Nothing here stores a
// password or key: the login uses the computer's own ssh keys or Tailscale identity, or the owner types it into the PTY.

const (
	// WebShellContribution is the terminal_sessions contribution id in persona-extension.json.
	WebShellContribution = "ssh"
	// webShellTargetPrefix starts a session target: "acct.<account id>.<destination digest>".
	webShellTargetPrefix = "acct."
	// webShellMaxSessions matches the hub's per-extension cap (and the manifest's max_sessions).
	webShellMaxSessions = 4
	// webShellReadChunk stays well under the 64 KiB terminal.frame bound.
	webShellReadChunk = 16 << 10
	// webShellCloseGrace is how long a closed session's process gets after SIGHUP before SIGKILL.
	webShellCloseGrace = 3 * time.Second
)

// webShellTarget is the terminal target of an account's interactive shell.
func webShellTarget(accountID string, t core.SSHTarget) string {
	return webShellTargetPrefix + accountID + "." + commandDigest("webshell", t.Target, core.NormalizeTransport(t.Transport), accountID)
}

// webShellOpenLink is the persona:// link a full extension page puts on a row to open that account's shell; the app
// asks the owner before it opens.
func webShellOpenLink(accountID string, t core.SSHTarget) string {
	return "persona://ext-terminal/" + ID + "/" + webShellTarget(accountID, t)
}

// webShellHub is the part of *ext.Hub a session talks to (tests use a recorder).
type webShellHub interface {
	TerminalFrame(sessionID string, seq int, data []byte) error
	TerminalClosed(sessionID string, exitCode *int, reason string) error
}

// webShellAccount is what a session needs of an account: its saved SSH target and how to name it.
type webShellAccount struct {
	Target   core.SSHTarget
	Title    string
	Provider string
}

type webShells struct {
	hub     func() webShellHub
	resolve func(ctx context.Context, accountID string) (webShellAccount, error)
	argv    func(core.SSHTarget) ([]string, error)
	mu      sync.Mutex
	open    map[string]*webShell
}

type webShell struct {
	id        string
	accountID string
	target    string
	f         *os.File
	cmd       *exec.Cmd
	wmu       sync.Mutex // orders writes to the PTY
	closing   chan struct{}
	closeOnce sync.Once
	done      chan struct{}
}

func newWebShells(club *core.Club, hub func() *ext.Hub) *webShells {
	w := &webShells{
		hub: func() webShellHub {
			if h := hub(); h != nil {
				return h
			}
			return nil
		},
		argv: webShellArgv,
		open: map[string]*webShell{},
	}
	w.resolve = func(ctx context.Context, accountID string) (webShellAccount, error) {
		space, err := club.Space(ctx, core.DefaultSpace)
		if err != nil {
			return webShellAccount{}, err
		}
		a, err := space.Account(ctx, accountID)
		if err != nil {
			return webShellAccount{}, err
		}
		if a.Status != protocol.AccountActive {
			return webShellAccount{}, &ext.Error{Code: "unavailable", Message: "account inactive"}
		}
		target, ok, err := space.AccountSSHTarget(ctx, accountID)
		if err != nil {
			return webShellAccount{}, err
		}
		if !ok {
			return webShellAccount{}, &ext.Error{Code: "no_ssh_target", Message: "this account has no saved SSH target"}
		}
		return webShellAccount{Target: target, Title: accountName(a) + " · " + target.Target, Provider: a.Provider}, nil
	}
	return w
}

// webShellArgv is the interactive login for an SSH target: ssh with a forced TTY and no remote command (the remote
// login shell), or tailscale ssh. Host keys are pinned on first use; nothing is passed that turns a target into an
// option (core.SplitSSHTarget refuses a leading '-', spaces and quotes, and "--" ends the options anyway).
func webShellArgv(t core.SSHTarget) ([]string, error) {
	dest, port, err := core.SplitSSHTarget(t.Target)
	if err != nil {
		return nil, err
	}
	if core.NormalizeTransport(t.Transport) == core.TransportTailscale {
		if port != "" {
			return nil, errors.New("tailscale ssh does not support custom :port")
		}
		return []string{"tailscale", "ssh", "--", dest}, nil
	}
	argv := []string{"ssh", "-tt",
		"-o", "ConnectTimeout=10",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ServerAliveInterval=30",
	}
	if port != "" {
		argv = append(argv, "-p", port)
	}
	return append(argv, "--", dest), nil
}

func (w *webShells) handler() ext.Handler { return ext.HandleTerminal(w) }

// Open starts the account's shell in a new PTY. Its process outlives the call (it is not bound to ctx).
func (w *webShells) Open(ctx context.Context, p wire.TerminalOpenParams) (wire.TerminalOpenResult, error) {
	raw, ok := strings.CutPrefix(p.Target, webShellTargetPrefix)
	accountID, _, _ := strings.Cut(raw, ".")
	if !ok || !core.ValidAccountID(accountID) {
		return wire.TerminalOpenResult{}, &ext.Error{Code: "invalid_target", Message: "unknown terminal target"}
	}
	if p.Cols < 1 || p.Cols > 1000 || p.Rows < 1 || p.Rows > 1000 {
		return wire.TerminalOpenResult{}, &ext.Error{Code: "invalid_params", Message: "cols and rows must be between 1 and 1000"}
	}
	hub := w.hub()
	if hub == nil {
		return wire.TerminalOpenResult{}, &ext.Error{Code: "unavailable", Message: "not connected to the hub"}
	}
	acct, err := w.resolve(ctx, accountID)
	if err != nil {
		return wire.TerminalOpenResult{}, err
	}
	if p.Target != webShellTarget(accountID, acct.Target) {
		return wire.TerminalOpenResult{}, &ext.Error{Code: "invalid_target", Message: "destination changed; reopen terminal page"}
	}
	argv, err := w.argv(acct.Target)
	if err != nil {
		return wire.TerminalOpenResult{}, &ext.Error{Code: "invalid_target", Message: err.Error()}
	}
	id := string(p.SessionID)
	w.mu.Lock()
	if _, dup := w.open[id]; dup {
		w.mu.Unlock()
		return wire.TerminalOpenResult{}, &ext.Error{Code: "invalid_params", Message: "session already open"}
	}
	if len(w.open) >= webShellMaxSessions {
		w.mu.Unlock()
		return wire.TerminalOpenResult{}, &ext.Error{Code: "too_many_sessions", Message: fmt.Sprintf("at most %d terminals at once", webShellMaxSessions)}
	}
	s := &webShell{id: id, accountID: accountID, target: p.Target, closing: make(chan struct{}), done: make(chan struct{})}
	w.open[id] = s // reserved before the process starts, so a concurrent open cannot pass the cap
	w.mu.Unlock()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(p.Cols), Rows: uint16(p.Rows)})
	if err != nil {
		w.drop(id)
		return wire.TerminalOpenResult{}, &ext.Error{Code: "start_failed", Message: "could not start " + argv[0] + ": " + err.Error()}
	}
	w.mu.Lock()
	s.f, s.cmd = f, cmd
	w.mu.Unlock()
	go w.pump(hub, s)
	go w.watchAccess(s)
	return wire.TerminalOpenResult{SessionID: p.SessionID, Title: acct.Title}, nil
}

// Recheck idle sessions too, so removing the account or clearing the
// destination also closes a terminal that receives output but no keystrokes.
func (w *webShells) watchAccess(s *webShell) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-s.closing:
			return
		case <-tick.C:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			account, err := w.resolve(ctx, s.accountID)
			cancel()
			if err != nil || s.target != webShellTarget(s.accountID, account.Target) {
				s.hangUp()
				return
			}
		}
	}
}

// pump sends the PTY's output to the hub in order until the process ends, then says the session closed.
func (w *webShells) pump(hub webShellHub, s *webShell) {
	defer close(s.done)
	buf := make([]byte, webShellReadChunk)
	seq := 0
	for {
		n, err := s.f.Read(buf)
		if n > 0 {
			seq++
			if ferr := hub.TerminalFrame(s.id, seq, buf[:n]); ferr != nil {
				_ = s.cmd.Process.Kill() // the hub is gone: nobody can see or end this shell any more
			}
		}
		if err != nil {
			break // EIO once the process and its children closed the terminal
		}
	}
	werr := s.cmd.Wait()
	_ = s.f.Close()
	w.drop(s.id)
	reason := "exited"
	var code *int
	select {
	case <-s.closing:
		reason = "closed"
	default:
	}
	if st := s.cmd.ProcessState; st != nil {
		c := st.ExitCode()
		if c >= 0 {
			code = &c
		} else if reason == "exited" {
			reason = "killed"
		}
	} else if werr != nil {
		reason = "failed"
	}
	_ = hub.TerminalClosed(s.id, code, reason)
}

func (w *webShells) get(id string) (*webShell, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.open[id]
	return s, ok && s.f != nil
}

func (w *webShells) drop(id string) {
	w.mu.Lock()
	delete(w.open, id)
	w.mu.Unlock()
}

func (w *webShells) Input(ctx context.Context, sessionID string, data []byte) error {
	s, ok := w.get(sessionID)
	if !ok {
		return &ext.Error{Code: "not_found", Message: "terminal session not found"}
	}
	acct, err := w.resolve(ctx, s.accountID)
	if err != nil || s.target != webShellTarget(s.accountID, acct.Target) {
		s.hangUp()
		return &ext.Error{Code: "closed", Message: "account or destination changed"}
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if _, err := s.f.Write(data); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		return &ext.Error{Code: "closed", Message: "terminal session ended"}
	}
	return nil
}

func (w *webShells) Resize(_ context.Context, p wire.TerminalResizeParams) error {
	s, ok := w.get(string(p.SessionID))
	if !ok {
		return &ext.Error{Code: "not_found", Message: "terminal session not found"}
	}
	if p.Cols < 1 || p.Cols > 1000 || p.Rows < 1 || p.Rows > 1000 {
		return &ext.Error{Code: "invalid_params", Message: "cols and rows must be between 1 and 1000"}
	}
	return pty.Setsize(s.f, &pty.Winsize{Cols: uint16(p.Cols), Rows: uint16(p.Rows)})
}

// Close hangs up the session's process (SIGHUP, as a closed terminal does), then kills it if it lingers. The
// terminal.closed event follows from pump.
func (w *webShells) Close(_ context.Context, p wire.TerminalCloseParams) error {
	s, ok := w.get(string(p.SessionID))
	if !ok {
		return nil // already gone: closing twice is fine
	}
	s.hangUp()
	return nil
}

func (s *webShell) hangUp() {
	s.closeOnce.Do(func() {
		close(s.closing)
		_ = s.cmd.Process.Signal(syscall.SIGHUP)
		go func() {
			select {
			case <-s.done:
			case <-time.After(webShellCloseGrace):
				_ = s.cmd.Process.Kill()
			}
		}()
	})
}

// closeAll hangs up every session (the program is stopping) and waits, bounded, for them to end.
func (w *webShells) closeAll(wait time.Duration) {
	w.mu.Lock()
	all := make([]*webShell, 0, len(w.open))
	for _, s := range w.open {
		if s.f != nil {
			all = append(all, s)
		}
	}
	w.mu.Unlock()
	deadline := time.After(wait)
	for _, s := range all {
		s.hangUp()
	}
	for _, s := range all {
		select {
		case <-s.done:
		case <-deadline:
			return
		}
	}
}
