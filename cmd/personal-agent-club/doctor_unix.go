//go:build unix

package main

import (
	"os"
	"syscall"
)

// lstatOwner is os.Lstat with the POSIX owner (hasOwner false where the platform has none).
func lstatOwner(path string) (fi os.FileInfo, uid uint32, hasOwner bool, err error) {
	fi, err = os.Lstat(path)
	if err != nil {
		return nil, 0, false, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return fi, st.Uid, true, nil
	}
	return fi, 0, false, nil
}

func currentEUID() (uint32, bool) { return uint32(os.Geteuid()), true }
