//go:build windows

package browser

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
)

// checkOrcaRuntimeFile relies on the per-user ACL of %APPDATA% (Windows has no owner/mode bits to check here).
func checkOrcaRuntimeFile(string, os.FileInfo) error { return nil }

// checkOrcaEndpoint accepts only a local named pipe (\\.\pipe\...).
func checkOrcaEndpoint(t OrcaTransport) error {
	if t.Kind != "named-pipe" {
		return fmt.Errorf("transport %q is not supported on this platform", t.Kind)
	}
	if !strings.HasPrefix(strings.ToLower(t.Endpoint), `\\.\pipe\`) {
		return fmt.Errorf("pipe %q is not a local named pipe", t.Endpoint)
	}
	return nil
}

// dialOrca opens the runtime's named pipe as a file (a client end of a byte-mode pipe).
func dialOrca(ctx context.Context, t OrcaTransport) (io.ReadWriteCloser, error) {
	type res struct {
		f   *os.File
		err error
	}
	ch := make(chan res, 1)
	go func() {
		f, err := os.OpenFile(t.Endpoint, os.O_RDWR, 0)
		ch <- res{f, err}
	}()
	select {
	case r := <-ch:
		return r.f, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.f != nil {
				_ = r.f.Close()
			}
		}()
		return nil, ctx.Err()
	}
}
