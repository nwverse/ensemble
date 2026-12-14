//go:build !windows

package geminiapp

import (
	"fmt"
	"os"
	"syscall"
)

// checkHelperOwner refuses a helper owned by another user than this one or root.
func checkHelperOwner(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: cannot read its owner", path)
	}
	if uid := int(st.Uid); uid != os.Getuid() && uid != 0 {
		return fmt.Errorf("%s is owned by uid %d, not by this user or root", path, uid)
	}
	return nil
}

// tryLockFile takes an exclusive advisory lock on f (flock) if no other holder has it, got false when one does.
func tryLockFile(f *os.File) (got bool, err error) {
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch err {
		case nil:
			return true, nil
		case syscall.EWOULDBLOCK:
			return false, nil
		case syscall.EINTR:
			continue
		}
		return false, err
	}
}

func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// processAlive says whether pid names a running process (signal 0).
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
