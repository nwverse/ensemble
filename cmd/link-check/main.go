// Command link-check tells whether Persona Link would reach a hub from this computer, before anything is paired. It
// is a program of its own so that a cloud computer needs nothing else of Ensemble, on Linux, macOS or Windows.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/nwverse/ensemble/internal/linkcheck"
)

func main() { os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr)) }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("link-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	hub := fs.String("hub", "", "the hub's https:// address (never a pairing link)")
	id := fs.String("hub-id", "", "the hub's ID, as the hub itself shows it")
	pin := fs.String("fp", "", "the hub's public-key fingerprint, from the hub itself; empty: trust the system's CAs")
	proxy := fs.String("proxy", "", "HTTP(S) proxy to go through; proxy environment variables are not read")
	timeout := fs.Duration("timeout", 10*time.Second, "limit for each connection")
	asJSON := fs.Bool("json", false, "print the findings as JSON")
	var closed []string
	fs.Func("closed", "host:port that must not be reachable from here, through the proxy or directly (repeatable)", func(v string) error {
		closed = append(closed, v)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	bad := func(err error) int { fmt.Fprintln(stderr, "link-check:", err); return 2 }
	if fs.NArg() != 0 {
		return bad(errors.New("unexpected argument"))
	}
	c := linkcheck.Config{HubID: *id, Pin: *pin, Closed: closed, Timeout: *timeout}
	var err error
	if c.Hub, err = linkcheck.ParseHub(*hub); err != nil {
		return bad(err)
	}
	if c.Proxy, err = linkcheck.ParseProxy(*proxy); err != nil {
		return bad(err)
	}
	if err = c.Validate(); err != nil {
		return bad(err)
	}
	steps := linkcheck.Run(ctx, c)
	if *asJSON {
		_ = json.NewEncoder(stdout).Encode(steps)
	} else {
		for _, s := range steps {
			fmt.Fprintf(stdout, "%-10s %-8s %s\n           %s\n", s.Status, s.Name, s.Code, s.Text)
		}
	}
	if !linkcheck.Passed(steps) {
		return 1
	}
	return 0
}
