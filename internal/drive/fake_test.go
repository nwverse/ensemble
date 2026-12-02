package drive

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/vault"
)

// memSettings is Settings in memory.
type memSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSettings) Setting(_ context.Context, k string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok, nil
}

func (s *memSettings) PutSetting(_ context.Context, k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

// fakeRclone is rclone over a local directory standing for the Drive root folder. Every run checks its config file
// (0600, in a 0700 directory, the remote it expects) and refreshes the token as rclone would, counting refreshes in
// the access token so a lost update shows.
type fakeRclone struct {
	t        *testing.T
	root     string
	email    string
	mu       sync.Mutex
	configs  []string
	calls    [][]string
	inflight atomic.Int32
	maxIn    atomic.Int32
	delay    time.Duration
	fail     map[string]error
}

func newFake(t *testing.T, email string) *fakeRclone {
	return &fakeRclone{t: t, root: t.TempDir(), email: email, fail: map[string]error{}}
}

func (f *fakeRclone) Run(_ context.Context, cfg string, args ...string) ([]byte, error) {
	n := f.inflight.Add(1)
	defer f.inflight.Add(-1)
	for {
		m := f.maxIn.Load()
		if n <= m || f.maxIn.CompareAndSwap(m, n) {
			break
		}
	}
	fi, err := os.Stat(cfg)
	if err != nil {
		return nil, fmt.Errorf("fake: no config: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		f.t.Errorf("config mode %v, want 0600", fi.Mode().Perm())
	}
	if di, _ := os.Stat(filepath.Dir(cfg)); di.Mode().Perm() != 0o700 {
		f.t.Errorf("config dir mode %v, want 0700", di.Mode().Perm())
	}
	text, _ := os.ReadFile(cfg)
	sec, ok := ParseConfigSection(string(text), remoteName)
	if !ok || sec["type"] != "drive" || sec["client_id"] == "" || sec["client_id"] == RcloneDefaultClientID {
		return nil, fmt.Errorf("fake: bad config")
	}
	f.mu.Lock()
	f.configs = append(f.configs, cfg)
	f.calls = append(f.calls, args)
	f.mu.Unlock()
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	// refresh: access token "a<N>" becomes "a<N+1>"
	var tok map[string]any
	_ = json.Unmarshal([]byte(sec["token"]), &tok)
	at, _ := tok["access_token"].(string)
	n2, _ := strconv.Atoi(strings.TrimPrefix(at, "a"))
	tok["access_token"] = "a" + strconv.Itoa(n2+1)
	nt, _ := json.Marshal(tok)
	newText := strings.Replace(string(text), "token = "+sec["token"], "token = "+string(nt), 1)
	if err := os.WriteFile(cfg, []byte(newText), 0o600); err != nil {
		return nil, err
	}
	if err := f.fail[args[0]]; err != nil {
		return nil, err
	}
	switch args[0] {
	case "config":
		return json.Marshal(map[string]string{"email": f.email})
	case "lsjson":
		return f.lsjson(args[1], contains(args, "-R"))
	case "copy":
		return nil, f.copy(args[1], args[2])
	}
	return nil, fmt.Errorf("fake: unknown command %v", args)
}

func contains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

func (f *fakeRclone) local(remote string) string {
	return filepath.Join(f.root, filepath.FromSlash(strings.TrimPrefix(remote, remoteName+":")))
}

func (f *fakeRclone) lsjson(target string, recursive bool) ([]byte, error) {
	dir := f.local(target)
	out := []RemoteEntry{}
	if _, err := os.Stat(dir); err != nil {
		return json.Marshal(out)
	}
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if !recursive && strings.Contains(rel, string(filepath.Separator)) {
			return nil
		}
		if recursive && fi.IsDir() {
			return nil
		}
		out = append(out, RemoteEntry{Path: filepath.ToSlash(rel), Name: fi.Name(), Size: fi.Size(), IsDir: fi.IsDir(), ModTime: fi.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (f *fakeRclone) copy(src, dst string) error {
	if strings.HasPrefix(src, remoteName+":") {
		src = f.local(src)
	}
	if strings.HasPrefix(dst, remoteName+":") {
		dst = f.local(dst)
	}
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(t, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(t, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm())
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

// testBridge is a bridge on a fake Drive with one binding of email.
func testBridge(t *testing.T, email string) (*Bridge, *fakeRclone, Binding, *vault.Memory, *memSettings) {
	t.Helper()
	f := newFake(t, email)
	v := vault.NewMemory()
	s := &memSettings{m: map[string]string{}}
	b := New(s, v, f, filepath.Join(t.TempDir(), "pulled"))
	bd, err := b.Bind(context.Background(), goodInput(email))
	if err != nil {
		t.Fatal(err)
	}
	return b, f, bd, v, s
}

func goodInput(email string) BindInput {
	return BindInput{Name: "work", Email: email, RootFolderID: "1AbCdEfGhIjKlMnOp", ClientID: "123-own.apps.googleusercontent.com",
		ClientSecret: "GOCSPX-ownsecretownsecretown", Token: `{"access_token":"a0","refresh_token":"r","token_type":"Bearer"}`}
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
