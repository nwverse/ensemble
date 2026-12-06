package drive

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// Runner runs the rclone CLI with a config file. It is the only way the bridge reaches Drive; tests replace it.
type Runner interface {
	Run(ctx context.Context, configPath string, args ...string) (stdout []byte, err error)
}

// CLI runs the rclone program found at Bin (or on PATH as "rclone"). The child gets only childEnv's variables,
// never RCLONE_* ones that could point it at another config or remote.
type CLI struct{ Bin string }

// ErrNoRclone is the error when the rclone program cannot be found.
var ErrNoRclone = errors.New("rclone is not installed on this computer (https://rclone.org/install/)")

func (c CLI) Run(ctx context.Context, configPath string, args ...string) ([]byte, error) {
	bin := c.Bin
	if bin == "" {
		bin = "rclone"
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil, ErrNoRclone
	}
	full := append([]string{"--config", configPath, "--ask-password=false", "--auto-confirm=false"}, args...)
	cmd := exec.CommandContext(ctx, resolved, full...)
	cmd.Env = childEnv()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		return out.Bytes(), fmt.Errorf("rclone %s: %v: %s", args[0], err, redact(msg))
	}
	return out.Bytes(), nil
}

// childEnv is the environment rclone runs with: the path, home and temporary directory, and the proxy settings
// (inside the hub's sandbox the egress proxy is the only way out). No RCLONE_* variable is passed on.
func childEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir()}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// redact keeps tokens rclone might echo out of an error.
func redact(s string) string {
	s = safearchive.RedactSecrets(s)
	for _, k := range []string{"access_token", "refresh_token", "client_secret"} {
		if i := strings.Index(s, k); i >= 0 {
			s = s[:i] + k + "=[redacted]"
		}
	}
	return s
}

// renderConfig is the rclone config of one run: the binding's remote with its OAuth client, token and root folder.
func renderConfig(b Binding, s Secret) string {
	var w strings.Builder
	fmt.Fprintf(&w, "[%s]\ntype = drive\n", remoteName)
	fmt.Fprintf(&w, "client_id = %s\nclient_secret = %s\n", oneLine(s.ClientID), oneLine(s.ClientSecret))
	fmt.Fprintf(&w, "scope = %s\nroot_folder_id = %s\n", oneLine(b.Scope), oneLine(b.RootFolderID))
	fmt.Fprintf(&w, "token = %s\n", oneLine(s.Token))
	return w.String()
}

func oneLine(s string) string { return strings.NewReplacer("\n", "", "\r", "").Replace(s) }

// ParseConfigSection reads one remote's keys from an rclone config file's text.
func ParseConfigSection(text, remote string) (map[string]string, bool) {
	out := map[string]string{}
	in, found := false, false
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			in = strings.TrimSpace(line[1:len(line)-1]) == remote
			found = found || in
			continue
		}
		if !in {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out, found
}

// tempConfig writes the run's config to a fresh 0600 file in a fresh 0700 directory; cleanup removes both.
func tempConfig(b Binding, s Secret) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "ensemble-rclone-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	if err := os.Chmod(dir, 0o700); err != nil {
		cleanup()
		return "", nil, err
	}
	path = filepath.Join(dir, "rclone.conf")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if _, err := f.WriteString(renderConfig(b, s)); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

// keyedLocks is a lock per key that a context can stop waiting for.
type keyedLocks struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

func newKeyedLocks() *keyedLocks { return &keyedLocks{held: map[string]chan struct{}{}} }

// lock waits until key is free (or ctx ends) and holds it until unlock is called.
func (k *keyedLocks) lock(ctx context.Context, key string) (unlock func(), err error) {
	for {
		k.mu.Lock()
		ch, busy := k.held[key]
		if !busy {
			mine := make(chan struct{})
			k.held[key] = mine
			k.mu.Unlock()
			return func() {
				k.mu.Lock()
				delete(k.held, key)
				k.mu.Unlock()
				close(mine)
			}, nil
		}
		k.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// remote is a path on the binding's remote, after checking each element.
func remote(rel string) (string, error) {
	if rel == "" {
		return remoteName + ":", nil
	}
	clean, err := SafeRel(rel)
	if err != nil {
		return "", err
	}
	return remoteName + ":" + clean, nil
}
