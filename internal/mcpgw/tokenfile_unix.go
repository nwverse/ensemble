//go:build unix

package mcpgw

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// LoadGitHubTokenFile reads the optional read-only GitHub token for private allowlisted repositories. It fails closed
// unless path is a regular file (not a link) with no group or other permission bits (0600 or stricter), owned by the
// same user as the data directory dataDir, which must itself be owned by the user running the gateway. The token
// itself is never logged or echoed: errors name only the file.
func LoadGitHubTokenFile(path, dataDir string) (string, error) {
	euid := uint32(os.Geteuid())
	dfi, err := os.Stat(dataDir)
	if err != nil {
		return "", fmt.Errorf("-github-ro-token-file: data directory: %w", err)
	}
	dst, ok := dfi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("-github-ro-token-file: cannot read the data directory's owner")
	}
	return loadTokenFile(path, dst.Uid, euid)
}

// loadTokenFile is LoadGitHubTokenFile with the owner the file must have and the effective user.
func loadTokenFile(path string, owner, euid uint32) (string, error) {
	if owner != euid {
		return "", fmt.Errorf("-github-ro-token-file: the data directory is owned by uid %d, not the current user (uid %d)", owner, euid)
	}
	lfi, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("-github-ro-token-file %s: %w", path, errors.Unwrap(err))
	}
	if !lfi.Mode().IsRegular() {
		return "", fmt.Errorf("-github-ro-token-file %s: must be a regular file, not a link or anything else", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("-github-ro-token-file %s: cannot open it", path)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !os.SameFile(fi, lfi) || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("-github-ro-token-file %s: changed while it was checked", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("-github-ro-token-file %s: mode %04o is readable by others; chmod 600 it", path, fi.Mode().Perm())
	}
	if st.Uid != owner {
		return "", fmt.Errorf("-github-ro-token-file %s: owned by uid %d, not the data directory's owner (uid %d)", path, st.Uid, owner)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxGHTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("-github-ro-token-file %s: cannot read it", path)
	}
	tok, err := ReadGitHubTokenValue(b)
	if err != nil {
		return "", fmt.Errorf("-github-ro-token-file %s: %v", path, err)
	}
	return tok, nil
}
