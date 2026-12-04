//go:build linux

package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The launcher. When the host confines a plugin it does not start the plugin's program: it starts Ensemble's own
// program again, with envSandbox in its environment. This init function sees it before anything else of the package
// runs, confines the process with Landlock and executes the plugin's program in its place, which inherits the
// confinement (and cannot shed it). Without envSandbox it does nothing.
func init() {
	v, ok := os.LookupEnv(envSandbox)
	if !ok {
		return
	}
	err := runLauncher(v)
	// runLauncher returns only when something failed: the program is never run unconfined instead.
	fmt.Fprintf(os.Stderr, "ensemble plugin sandbox: %v\n", err)
	os.Exit(launcherExitCode)
}

// File system rights by the Landlock ABI version that introduced them.
const (
	llFileRights = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	llABI1 = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM

	llExec      = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	llRead      = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	llReadWrite = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
)

// landlockABI is the Landlock ABI version of the running kernel, 0 when Landlock cannot be used (not built in,
// disabled at boot, or the system call refused, e.g. by a seccomp filter).
func landlockABI() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 || int(v) < 1 {
		return 0
	}
	return int(v)
}

func landlockAvailable() bool { return landlockABI() >= 1 }

// handledRights are the file system rights the ABI knows, every one of which the ruleset restricts.
func handledRights(abi int) uint64 {
	r := uint64(llABI1)
	if abi >= 2 {
		r |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		r |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		r |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return r
}

// runLauncher confines this process as config (a sandboxLaunch) says and executes the program; it returns only an
// error. Everything from the ruleset to exec happens on one thread: Landlock confines the thread that asks, and exec
// replaces the process from that thread, every other thread ending.
func runLauncher(config string) error {
	runtime.LockOSThread()
	var l sandboxLaunch
	if err := json.Unmarshal([]byte(config), &l); err != nil {
		return fmt.Errorf("reading the instructions: %w", err)
	}
	if l.Command == "" || len(l.Args) == 0 {
		return errors.New("no program to run")
	}
	abi := landlockABI()
	if abi < 1 {
		return errors.New("Landlock is not available")
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	handled := handledRights(abi)
	attr := unix.LandlockRulesetAttr{Access_fs: handled}
	// The attribute's size tells the kernel which fields there are: only access_fs before ABI 4, access_net from 4,
	// scoped from 6. The network is not restricted (access_net stays 0): a plugin reaches its service through it.
	size := unsafe.Sizeof(attr.Access_fs)
	switch {
	case abi >= 6:
		attr.Scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL
		size = unsafe.Sizeof(attr)
	case abi >= 4:
		size = unsafe.Offsetof(attr.Scoped)
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if errno != 0 {
		return fmt.Errorf("creating the ruleset: %w", errno)
	}
	ruleset := int(fd)

	r := l.Rules
	if r.OwnProc {
		r.Read = append(r.Read, "/proc/"+strconv.Itoa(os.Getpid()))
	}
	for _, g := range []struct {
		paths  []string
		rights uint64
	}{{r.Exec, llExec}, {r.Read, llRead}, {r.ReadWrite, llReadWrite}, {r.Full, handled}} {
		for _, p := range g.paths {
			if err := addPathRule(ruleset, p, g.rights&handled); err != nil {
				return err
			}
		}
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset), 0, 0); errno != 0 {
		return fmt.Errorf("restricting itself: %w", errno)
	}
	_ = unix.Close(ruleset)

	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, envSandbox+"=") {
			env = append(env, kv)
		}
	}
	err := unix.Exec(l.Command, l.Args, env)
	return fmt.Errorf("executing %s: %w", l.Command, err)
}

// addPathRule lets the ruleset's process reach path (and, for a directory, what is beneath it) with rights; a path
// that is not a directory keeps only the rights that apply to a file.
func addPathRule(ruleset int, path string, rights uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		rights &= llFileRights
	}
	if rights == 0 {
		return nil
	}
	attr := unix.LandlockPathBeneathAttr{Allowed_access: rights, Parent_fd: int32(fd)}
	_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&attr)), 0, 0, 0)
	if errno != 0 {
		return fmt.Errorf("allowing %s: %w", path, errno)
	}
	return nil
}
