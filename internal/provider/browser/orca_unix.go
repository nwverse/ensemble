//go:build !windows

package browser

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// orcaDaemonDirPrefix is where Orca relocates a socket whose path would exceed the platform's sun_path limit:
// /tmp/.orca-daemon-<uid>/<sha256-prefix>/<name>. A shared, world-writable /tmp is exactly where another local user
// could pre-create that directory and plant a socket, so it is trusted only when owned by us with mode 0700.
// A variable so tests can point it at a private temp directory.
var orcaDaemonDirPrefix = "/tmp/.orca-daemon-"

func ownerUID(fi os.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// checkOrcaRuntimeFile refuses a runtime file another user owns or others can read: it carries Orca's auth token,
// and one somebody else could write could point club at their own socket.
func checkOrcaRuntimeFile(path string, fi os.FileInfo) error {
	uid, ok := ownerUID(fi)
	if !ok {
		return fmt.Errorf("%s: cannot read its owner", path)
	}
	if uid != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by this user", path, uid)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; it must be 0600", path, perm)
	}
	return nil
}

func checkPrivateDir(dir string, exact bool) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%s: %v", dir, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	uid, ok := ownerUID(fi)
	if !ok || uid != os.Getuid() {
		return fmt.Errorf("%s is not owned by this user", dir)
	}
	perm := fi.Mode().Perm()
	if exact && perm != 0o700 {
		return fmt.Errorf("%s has mode %04o; it must be 0700", dir, perm)
	}
	if perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; others must have no access", dir, perm)
	}
	return nil
}

// checkOrcaEndpoint accepts only a unix socket with an absolute path; one relocated under /tmp/.orca-daemon-* must
// be under this user's own /tmp/.orca-daemon-<uid>/ (owned by us, 0700, every directory below it private too).
// The socket itself, when present, must be a socket we own.
func checkOrcaEndpoint(t OrcaTransport) error {
	if t.Kind != "unix" {
		return fmt.Errorf("transport %q is not supported on this platform", t.Kind)
	}
	ep := filepath.Clean(t.Endpoint)
	if !filepath.IsAbs(ep) {
		return fmt.Errorf("socket path %q is not absolute", t.Endpoint)
	}
	if strings.HasPrefix(ep, orcaDaemonDirPrefix) {
		root := orcaDaemonDirPrefix + strconv.Itoa(os.Getuid())
		if !strings.HasPrefix(ep, root+string(filepath.Separator)) {
			return fmt.Errorf("socket %s is outside this user's %s", ep, root)
		}
		if err := checkPrivateDir(root, true); err != nil {
			return err
		}
		for dir := filepath.Dir(ep); dir != root && strings.HasPrefix(dir, root); dir = filepath.Dir(dir) {
			if err := checkPrivateDir(dir, false); err != nil {
				return err
			}
		}
	}
	if fi, err := os.Lstat(ep); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("%s is not a socket", ep)
		}
		if uid, ok := ownerUID(fi); !ok || uid != os.Getuid() {
			return fmt.Errorf("socket %s is not owned by this user", ep)
		}
	}
	return nil
}

func dialOrca(ctx context.Context, t OrcaTransport) (io.ReadWriteCloser, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", filepath.Clean(t.Endpoint))
}
