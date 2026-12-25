package companion

import (
	"bufio"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

type stubTransport struct{}

func (stubTransport) Call(context.Context, Request) (Reply, error) {
	return Reply{Mode: "persona-companion", Available: true}, nil
}

const bridgeHelperEnv = "ENSEMBLE_TEST_BRIDGE_DIR"

// TestBridgeHelper is the bridge process TestBridgeStartsAfterKill kills.
func TestBridgeHelper(t *testing.T) {
	dir := os.Getenv(bridgeHelperEnv)
	if dir == "" {
		t.Skip("run by TestBridgeStartsAfterKill")
	}
	if _, err := StartBridge(t.Context(), dir, stubTransport{}); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("ready\n")
	time.Sleep(time.Minute)
}

// bridgeDir is a data directory with a path short enough for a socket, and the socket's path in it.
func bridgeDir(t *testing.T) (dir, sock string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ens-br-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err = os.Mkdir(filepath.Join(dir, "standalone-bridge"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, filepath.Join(dir, "standalone-bridge", "companion.sock")
}

// leaveSocket leaves a socket nobody listens on, as a killed bridge does.
func leaveSocket(t *testing.T, path string) {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	_ = l.Close()
}

func checkBridge(t *testing.T, sock string) {
	t.Helper()
	fi, err := os.Lstat(sock)
	if err != nil || fi.Mode() != os.ModeSocket|0600 {
		t.Fatalf("socket: %v %v", fi, err)
	}
	c, err := NewUnixClient(sock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Call(t.Context(), Request{Op: "capabilities"}); err != nil {
		t.Fatal(err)
	}
}

func TestBridgeStartsAfterKill(t *testing.T) {
	dir, sock := bridgeDir(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestBridgeHelper$")
	cmd.Env = append(os.Environ(), bridgeHelperEnv+"="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if line == "ready\n" {
		if _, err := StartBridge(t.Context(), dir, stubTransport{}); err == nil {
			t.Error("a second bridge started beside a running one")
		}
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if line != "ready\n" {
		t.Fatalf("helper: %q %v", line, err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatal("the killed bridge left no socket:", err)
	}
	if _, err := StartBridge(t.Context(), dir, stubTransport{}); err != nil {
		t.Fatal(err)
	}
	checkBridge(t, sock)
}

func TestBridgeStartsAfterStop(t *testing.T) {
	dir, sock := bridgeDir(t)
	for range 3 {
		ctx, stop := context.WithCancel(t.Context())
		var err error
		for range 200 { // the stopped one lets go in the background
			if _, err = StartBridge(ctx, dir, stubTransport{}); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		checkBridge(t, sock)
		stop()
	}
}

func TestBridgeStartsOnceAtATime(t *testing.T) {
	for range 20 {
		dir, sock := bridgeDir(t)
		leaveSocket(t, sock)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { _, errs[i] = StartBridge(t.Context(), dir, stubTransport{}) })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("want exactly one bridge: %v", errs)
		}
		checkBridge(t, sock)
	}
}

func keepsFile(t *testing.T, path string, start func() error) {
	t.Helper()
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if start() == nil {
		t.Error("no error")
	}
	if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("not kept: %v %v", after, err)
	}
}

// What is not a socket left behind stays as it is, and the bridge does not start.
func TestBridgeKeepsWhatIsNotItsStaleSocket(t *testing.T) {
	for name, put := range map[string]func(t *testing.T, path string){
		"listener": func(t *testing.T, path string) {
			l, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = l.Close() })
		},
		"file": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		},
		"symlink to a stale socket": func(t *testing.T, path string) {
			leaveSocket(t, path+".real")
			if err := os.Symlink(path+".real", path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, sock := bridgeDir(t)
			put(t, sock)
			keepsFile(t, sock, func() error {
				_, err := StartBridge(t.Context(), dir, stubTransport{})
				return err
			})
		})
	}
}

func TestRemoveStaleSocketRefuses(t *testing.T) {
	refused := func(string) error { return syscall.ECONNREFUSED }
	t.Run("other owner", func(t *testing.T) {
		_, sock := bridgeDir(t)
		leaveSocket(t, sock)
		keepsFile(t, sock, func() error { return removeStaleSocket(sock, os.Geteuid()+1, refused) })
	})
	t.Run("timeout", func(t *testing.T) {
		_, sock := bridgeDir(t)
		leaveSocket(t, sock)
		keepsFile(t, sock, func() error {
			return removeStaleSocket(sock, os.Geteuid(), func(string) error { return os.ErrDeadlineExceeded })
		})
	})
	t.Run("replaced meanwhile", func(t *testing.T) {
		_, sock := bridgeDir(t)
		leaveSocket(t, sock)
		leaveSocket(t, sock+".new")
		if err := removeStaleSocket(sock, os.Geteuid(), func(string) error {
			if err := os.Rename(sock+".new", sock); err != nil {
				t.Fatal(err)
			}
			return syscall.ECONNREFUSED
		}); err == nil {
			t.Error("no error")
		}
		if _, err := os.Lstat(sock); err != nil {
			t.Error("the new socket is gone:", err)
		}
	})
}
