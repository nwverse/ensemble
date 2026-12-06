//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// checkDataOwner refuses to open the gateway's database in a data directory another user owns. The gateway and
// Persona's extension share mcp-gateway.db (SQLite WAL: the -wal and -shm files are created by whoever opens it
// first); run as another user, or with sudo, one side ends up with files the other cannot write
// (SQLITE_READONLY / EACCES). A directory that does not exist yet is fine: it is created as the current user.
func checkDataOwner(dir string) error {
	fi, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return ownerMismatch(dir, st.Uid, uint32(os.Geteuid()))
}

// ownerMismatch is the rule: the directory's owner must be the effective user, and root may only use root's own
// directory (sudo on a user's data directory would leave root-owned database files behind).
func ownerMismatch(dir string, owner, euid uint32) error {
	switch {
	case euid == 0 && owner != 0:
		return fmt.Errorf("refusing to run as root on %s (owned by uid %d): run as the same user as personad, without sudo", dir, owner)
	case owner != euid:
		return fmt.Errorf("%s is owned by uid %d, not the current user (uid %d): run as the same user as personad", dir, owner, euid)
	}
	return nil
}
