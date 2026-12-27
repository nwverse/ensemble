// Test-only standalone server for refresh.test.cjs: the real club and web page, synthetic browser accounts that open no
// browser, a memory pressure read from stdin (macOS's levels 1, 2, 4; anything else is unreadable) and a clock running
// five times as fast. Every page a check, a send or its answer would open is printed on stderr.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/mempressure"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/serve"
)

const speed = 5

var (
	started = time.Now()
	level   atomic.Uint32
	out     sync.Mutex
)

func now() time.Time { return started.Add(speed * time.Since(started)).Round(0) }

func say(format string, args ...any) {
	out.Lock()
	defer out.Unlock()
	fmt.Fprintf(os.Stderr, "t+%07.1fs  %s\n", now().Sub(started).Seconds(), fmt.Sprintf(format, args...))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// fake is one site; a credential is "machine/backend/name".
type fake struct {
	name string
	mu   sync.Mutex
	sent map[string]bool
}

func (f *fake) Name() string       { return f.name }
func (f *fake) Connection() string { return protocol.ConnectionBrowser }
func (f *fake) Machine(cred string) (string, string) {
	p := strings.Split(cred, "/")
	return p[0], p[1]
}
func (f *fake) Verify(_ context.Context, cred string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: f.name + ":" + cred, Alias: strings.Split(cred, "/")[2]}, nil
}
func (f *fake) ListSessions(ctx context.Context, cred string) ([]provider.RemoteSession, error) {
	say("PAGE   opened to check %s (%s)", cred, f.name)
	select { // as long as a page takes
	case <-time.After(1500 * time.Millisecond):
	case <-ctx.Done():
	}
	return []provider.RemoteSession{{ExternalID: "main", Title: "Synthetic", Kind: protocol.KindMain, CanSend: true}}, nil
}
func (f *fake) ListMessages(_ context.Context, cred string, _ provider.SessionRef, _ provider.ListOptions) (provider.RemotePage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.sent[cred] {
		return provider.RemotePage{}, nil
	}
	say("ANSWER read for %s (%s)", cred, f.name)
	return provider.RemotePage{Messages: []provider.RemoteMessage{{ExternalID: "answer", Role: protocol.RoleAssistant,
		Blocks: []protocol.Block{protocol.TextBlock("Done.")}, CreateTimeMs: now().UnixMilli()}}}, nil
}
func (f *fake) Send(_ context.Context, cred string, _ provider.SessionRef, _ provider.Outgoing, _ provider.SendContext) (provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent[cred] = true
	say("SEND   to %s (%s)", cred, f.name)
	return provider.SendResult{Status: provider.Sent}, nil
}

func main() {
	data := flag.String("data", "", "data directory")
	flag.Parse()
	level.Store(1)
	go func() {
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			n, _ := strconv.Atoi(strings.TrimSpace(in.Text()))
			level.Store(uint32(n))
			say("INPUT  memory pressure level %q", in.Text())
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	dir, err := datadir.Open(*data, "")
	must(err)
	defer dir.Close()
	sites := []provider.Adapter{}
	for _, n := range []string{"gemini_tasks", "claude_duet", "chatgpt_work"} {
		sites = append(sites, &fake{name: n, sent: map[string]bool{}})
	}
	club := core.New(core.Options{StandaloneLifecycle: true, Version: "0.0.0-test", Registry: provider.NewRegistry(sites...),
		OpenSpace: dir.OpenSpace, Now: now, BrowserSyncStagger: -1, FollowUps: []time.Duration{2 * time.Second},
		LocalMachines: browser.LocalMachineIDs, Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		MemoryPressure: func() (mempressure.Reading, error) {
			if l := level.Load(); l != 0 {
				return mempressure.Reading{Native: l}, nil
			}
			return mempressure.Reading{}, errors.New("memory pressure refused")
		}})
	defer club.Close()
	space, err := club.Space(ctx, core.DefaultSpace)
	must(err)
	st, err := space.Status(ctx)
	must(err)
	if len(st.Accounts) == 0 {
		for _, a := range [][2]string{{"gemini_tasks", "local/ego/ada@example.invalid"}, {"claude_duet", "local/ego/team"},
			{"chatgpt_work", "orca-local/orca-browser/work"}, {"gemini_tasks", "office-pc/ego/office@example.invalid"}} {
			_, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: a[0], Credential: a[1]})
			must(err)
		}
	}
	key := serve.NewLocalKey()
	addrs, done, err := serve.Run(ctx, club, serve.Config{Addr: "127.0.0.1:0", Web: true, LocalKey: key})
	must(err)
	fmt.Fprintf(os.Stderr, "url=http://%s/?key=%s\n", addrs[0], key)
	<-done
}
