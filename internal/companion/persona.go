package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	BridgeID         = "ensemble-companion-bridge"
	PersonaCallScope = "extensions.call:personal-agent-club"
)

type PersonaClient struct {
	endpoint string
	token    string
	client   *http.Client
}

// NewPersonaClient accepts credentials delivered directly to the specifically
// scoped bridge extension at Persona initialization. Never supply a workspace
// owner/device credential or expose this transport to browser-configured URLs.
func NewPersonaClient(base, token string, allowed []string) (*PersonaClient, error) {
	if len(allowed) != 1 || allowed[0] != PersonaCallScope || strings.TrimSpace(token) == "" {
		return nil, ErrDenied
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, ErrInvalid
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && u.Host != "hub.persona.internal" && (ip == nil || !ip.IsLoopback()) {
			return nil, ErrInvalid
		}
	default:
		return nil, ErrInvalid
	}
	u.Path = "/api/v1/extensions/personal-agent-club" + PrivatePath
	// Do not import proxy credentials or allow redirects to leave the authorized host.
	tr := &http.Transport{}
	// Persona supplies its sandbox egress proxy for the reserved Hub host only.
	if u.Host == "hub.persona.internal" {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &PersonaClient{u.String(), token, &http.Client{Transport: tr, Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *PersonaClient) Call(ctx context.Context, in Request) (Reply, error) {
	if !in.Valid() {
		return Reply{}, ErrInvalid
	}

	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return Reply{}, ErrUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return Reply{}, ErrUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200:
	case 401, 403:
		return Reply{}, ErrDenied
	case 404:
		return Reply{}, ErrNotFound
	case 409:
		return Reply{}, ErrConflict
	case 400:
		return Reply{}, ErrInvalid
	default:
		return Reply{}, ErrUnavailable
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(b) > maxReply {
		return Reply{}, ErrUnavailable
	}
	var out Reply
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || d.Decode(new(any)) != io.EOF || !out.ValidFor(in) {
		return Reply{}, ErrUnavailable
	}
	return out, nil
}

// lockBridge takes the bridge directory's lock, which one running bridge holds until its listener is closed or its
// process ends. It does not wait.
func lockBridge(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "companion.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock the companion bridge: %w", err)
	}
	return f, nil
}

func dialSocket(path string) error {
	c, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		_ = c.Close()
	}
	return err
}

// removeStaleSocket removes the socket a killed bridge left at path: only uid's own socket, only when connecting to it
// is refused, and only if it is still the same file afterwards. Anything else stays and is an error. The caller holds
// the bridge lock.
func removeStaleSocket(path string, uid int, dial func(string) error) error {
	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	st, ok := before.Sys().(*syscall.Stat_t)
	if before.Mode().Type() != os.ModeSocket || !ok || int64(st.Uid) != int64(uid) {
		return fmt.Errorf("%s is not this user's socket", path)
	}
	switch err = dial(path); {
	case err == nil:
		return fmt.Errorf("%s is in use", path)
	case !errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("check %s: %w", path, err)
	}
	after, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) {
		return fmt.Errorf("%s changed while it was checked", path)
	}
	return os.Remove(path)
}

// StartBridge serves only the bounded companion protocol on a separate private
// socket in the approved bridge extension's data directory. No raw Persona RPC,
// transport credential, or general-purpose HTTP proxy is exposed here.
func StartBridge(ctx context.Context, dataDir string, upstream Transport) (string, error) {
	if upstream == nil || !filepath.IsAbs(dataDir) || filepath.Clean(dataDir) != dataDir {
		return "", ErrInvalid
	}
	root, e := os.Lstat(dataDir)
	if e != nil || !root.IsDir() {
		return "", ErrInvalid
	}
	d := filepath.Join(dataDir, "standalone-bridge")
	if e = os.Mkdir(d, 0700); e != nil && !os.IsExist(e) {
		return "", e
	}
	st, e := os.Lstat(d)
	if e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return "", ErrDenied
	}
	lock, e := lockBridge(d)
	if e != nil {
		return "", e
	}
	path := filepath.Join(d, "companion.sock")
	if e = removeStaleSocket(path, os.Geteuid(), dialSocket); e != nil {
		_ = lock.Close()
		return "", e
	}
	l, e := net.Listen("unix", path)
	if e != nil {
		_ = lock.Close()
		return "", e
	}
	if e = os.Chmod(path, 0600); e != nil {
		_ = l.Close()
		_ = lock.Close()
		return "", e
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost || r.URL.EscapedPath() != PrivatePath || r.URL.RawQuery != "" {
			w.WriteHeader(404)
			return
		}
		if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/json" {
			w.WriteHeader(400)
			return
		}
		var in Request
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || !in.Valid() {
			w.WriteHeader(400)
			return
		}
		out, err := upstream.Call(r.Context(), in)
		switch err {
		case ErrInvalid:
			w.WriteHeader(400)
		case ErrDenied:
			w.WriteHeader(403)
		case ErrConflict:
			w.WriteHeader(409)
		case ErrNotFound:
			w.WriteHeader(404)
		default:
			if err != nil || !out.ValidFor(in) {
				w.WriteHeader(503)
				return
			}
			// Scope belongs to the exact server-side caller, never the front-end.
			_ = json.NewEncoder(w).Encode(out)
		}
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 4 * time.Second, WriteTimeout: 12 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	go func() { _ = srv.Serve(l); _ = l.Close(); _ = lock.Close() }() // the lock last
	return path, nil
}
