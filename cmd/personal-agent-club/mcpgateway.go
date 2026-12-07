package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/mcpgw"
)

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// runMCPGateway serves the reverse MCP gateway: its own port, its own database (<data>/mcp-gateway.db) and staging
// directory. It reads the space's accounts read-only and never takes the data directory's lock or opens its key or
// credentials, so it runs beside the Persona extension (or a serve) that owns the directory.
func runMCPGateway(args []string, d deps) int {
	fs := flag.NewFlagSet("mcp-gateway", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	data := fs.String("data", defaultData(), "data directory (under Persona: the extension's data directory)")
	space := fs.String("space", core.DefaultSpace, "space whose accounts may pair")
	listen := fs.String("listen", "127.0.0.1:8790", "TCP address to listen on (put a TLS reverse proxy or tunnel in front for the public issuer)")
	issuer := fs.String("issuer", "", "public https base URL clients reach this gateway at, e.g. https://mcp.example.com (required)")
	var extra stringList
	fs.Var(&extra, "allow-redirect-host", "an extra exact OAuth redirect host to accept in client registration (repeatable)")
	var proxies stringList
	fs.Var(&proxies, "trusted-proxy", "a reverse proxy address or CIDR whose X-Forwarded-For is believed for rate limits (repeatable; default none: the header is ignored)")
	funnel := fs.Bool("tailscale-funnel", true, "let the owner switch on a Tailscale Funnel for the gateway from Ensemble's page (the gateway runs the tailscale command; it never changes the tailnet's settings)")
	tokenFile := fs.String("github-ro-token-file", "", "optional file holding a read-only fine-grained GitHub token (github_pat_...) for private allowlisted repositories: a regular file, mode 0600 or stricter, owned by the data directory's owner (default none: public repositories only)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(d.stderr, "mcp-gateway: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if !core.ValidSpace(*space) {
		fmt.Fprintf(d.stderr, "mcp-gateway: invalid space name %q\n", *space)
		return 2
	}
	if _, err := mcpgw.CheckIssuer(*issuer); err != nil {
		fmt.Fprintln(d.stderr, "mcp-gateway: -issuer:", err)
		return 2
	}
	var trusted []netip.Prefix
	for _, v := range proxies {
		pfx, err := mcpgw.ParseTrustedProxy(v)
		if err != nil {
			fmt.Fprintf(d.stderr, "mcp-gateway: -trusted-proxy %q: not an IP address or CIDR\n", v)
			return 2
		}
		trusted = append(trusted, pfx)
	}
	if err := checkDataOwner(*data); err != nil {
		fmt.Fprintln(d.stderr, "mcp-gateway:", err)
		return 1
	}
	var ghToken string
	if *tokenFile != "" {
		// Fails closed: a token file that is not exactly right stops the gateway. The token is never printed.
		tok, err := mcpgw.LoadGitHubTokenFile(*tokenFile, *data)
		if err != nil {
			fmt.Fprintln(d.stderr, "mcp-gateway:", err)
			return 1
		}
		ghToken = tok
	}
	log := logger(d.stderr)
	st, err := mcpgw.OpenStore(filepath.Join(*data, mcpgw.DBName))
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-gateway:", err)
		return 1
	}
	defer st.Close()
	accts := mcpgw.NewSpaceAccounts(*data, *space)
	defer accts.Close()
	gw, err := mcpgw.New(mcpgw.Config{Issuer: *issuer, Store: st, Accounts: accts,
		StagingDir: filepath.Join(*data, mcpgw.StagingDirName), ExtraRedirectHosts: extra, Version: version, Log: log,
		TrustedProxies: trusted, GitHubToken: ghToken})
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-gateway:", err)
		return 2
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-gateway:", err)
		return 1
	}
	// The Funnel publishes this very listener, at a loopback address (a wildcard listen is reached at 127.0.0.1).
	if *funnel {
		if tcp, ok := ln.Addr().(*net.TCPAddr); ok {
			host := "127.0.0.1"
			if tcp.IP.IsLoopback() && tcp.IP.To4() == nil {
				host = "[::1]"
			}
			gw.SetFunnel(mcpgw.TailscaleCLI{}, fmt.Sprintf("http://%s:%d", host, tcp.Port))
		}
	}
	// No server-wide ReadTimeout: the handlers set their own body deadlines (60 s for /mcp and /oauth, 10 minutes for
	// an upload), so a slow client cannot hold a connection or a claimed upload ticket open indefinitely.
	srv := &http.Server{Handler: gw.Handler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute,
		MaxHeaderBytes: 64 << 10}
	ctx, stop := signal.NotifyContext(d.ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	// The live metadata (issuer, version, read-only token mode, heartbeat) Persona's sandboxed extension reads from
	// mcp-gateway.db, since it cannot reach the gateway over the network. It stops (recording a clean stop) before the
	// database is closed.
	hbCtx, hbStop := context.WithCancel(ctx)
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		gw.RunHeartbeat(hbCtx, mcpgw.HeartbeatEvery)
	}()
	defer func() { hbStop(); <-hbDone }()
	// The pairing window's audit (a window that ran out, the requests turned away while closed) and the Funnel.
	bgDone := make(chan struct{}, 2)
	go func() { gw.RunAudit(hbCtx, time.Minute); bgDone <- struct{}{} }()
	go func() { gw.RunFunnel(hbCtx, 5*time.Second); bgDone <- struct{}{} }()
	defer func() { hbStop(); <-bgDone; <-bgDone }()
	log.Info("mcp gateway listening", "addr", ln.Addr().String(), "issuer", gw.Issuer(), "resource", gw.Resource(),
		"github_read_token", ghToken != "")
	if d.listening != nil {
		d.listening([]net.Addr{ln.Addr()})
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(d.stderr, "mcp-gateway:", err)
		return 1
	}
	return 0
}

// runMCPPair issues a one-time pairing code for one account and tier: 10 minutes, one sign-in.
func runMCPPair(args []string, d deps) int {
	fs := flag.NewFlagSet("mcp-pair", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	data := fs.String("data", defaultData(), "data directory (under Persona: the extension's data directory)")
	space := fs.String("space", core.DefaultSpace, "space the account is in")
	account := fs.String("account", "", "the account the connecting agent acts as (see `accounts`)")
	tierName := fs.String("tier", string(mcpgw.TierL0), "L0 (inbox, context, status), L1 (+ artifacts) or L2 (+ hand-off requests)")
	asJSON := fs.Bool("json", false, "print the ticket as JSON")
	window := fs.Duration("open-window", 0, "also open the gateway's pairing window for this long (5m to 30m; default 0: leave it as it is; the gateway answers 404 to new clients while it is closed)")
	var repos stringList
	fs.Var(&repos, "repo", "a GitHub repository owner/name to put on the account's allowlist (repeatable; default none: no repository is reachable)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(d.stderr, "mcp-pair: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	for _, r := range repos {
		if _, err := mcpgw.CanonicalRepo(r); err != nil {
			fmt.Fprintln(d.stderr, "mcp-pair: -repo:", err)
			return 2
		}
	}
	tier, err := mcpgw.ParseTier(*tierName)
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-pair:", err)
		return 2
	}
	if strings.TrimSpace(*account) == "" {
		fmt.Fprintln(d.stderr, "mcp-pair: -account is required")
		return 2
	}
	if err := checkDataOwner(*data); err != nil {
		fmt.Fprintln(d.stderr, "mcp-pair:", err)
		return 1
	}
	if !datadir.HasSpace(*data, *space) {
		fmt.Fprintf(d.stderr, "mcp-pair: no space %q in %s\n", *space, *data)
		return 1
	}
	accts := mcpgw.NewSpaceAccounts(*data, *space)
	err = mcpgw.CheckReadable(context.Background(), accts, *account)
	_ = accts.Close()
	if err != nil {
		fmt.Fprintf(d.stderr, "mcp-pair: account %s cannot pair: it is not there, paused, or its assistant control is off (turn it on in the account page first)\n", *account)
		return 1
	}
	st, err := mcpgw.OpenStore(filepath.Join(*data, mcpgw.DBName))
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-pair:", err)
		return 1
	}
	defer st.Close()
	for _, r := range repos {
		if err := st.GrantRepo(context.Background(), *account, r, time.Now()); err != nil {
			fmt.Fprintln(d.stderr, "mcp-pair: -repo:", err)
			return 1
		}
	}
	t, err := st.IssuePair(context.Background(), *account, tier, time.Now())
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-pair:", err)
		return 1
	}
	if *window > 0 {
		if _, err := st.OpenPairingWindow(context.Background(), *window, mcpgw.WindowByCLI, true, time.Now()); err != nil {
			fmt.Fprintln(d.stderr, "mcp-pair: -open-window:", err)
			return 1
		}
	}
	if w, err := st.PairingWindow(context.Background(), time.Now()); err == nil && !w.Open {
		fmt.Fprintln(d.stderr, "mcp-pair: note: the pairing window is closed, so the agent cannot reach the gateway's sign-in yet: open it on Ensemble's reverse MCP gateway page, or run again with -open-window 10m")
	}
	if *asJSON {
		enc := json.NewEncoder(d.stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(t)
		return 0
	}
	fmt.Fprintf(d.stdout, "pairing code: %s\naccount: %s  tier: %s  expires: %s (one use)\n", t.Code, t.AccountID, t.Tier,
		t.ExpiresAt.Local().Format(time.DateTime))
	return 0
}

const mcpReposUsage = `Usage: personal-agent-club mcp-repos <command> [flags]

The per-account GitHub repository allowlist of the reverse MCP gateway. Every account starts with none: the
gateway's GitHub tools refuse any repository not granted here (exact owner/name, no wildcards).

  list    [-account <id>]                     list the allowlist (of one account, or of all)
  grant   -account <id> -repo <owner/name>    allow the account's agents to read the repository and propose changes
  revoke  -account <id> -repo <owner/name>    take the repository off the account's allowlist

Flags: -data <dir> (the extension's data directory), -space <name>, -json.
`

// runMCPRepos manages the per-account GitHub repository allowlist in mcp-gateway.db.
func runMCPRepos(args []string, d deps) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(d.stdout, mcpReposUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	sub := args[0]
	if sub != "list" && sub != "grant" && sub != "revoke" {
		fmt.Fprintf(d.stderr, "mcp-repos: unknown command %q\n\n%s", sub, mcpReposUsage)
		return 2
	}
	fs := flag.NewFlagSet("mcp-repos "+sub, flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	data := fs.String("data", defaultData(), "data directory (under Persona: the extension's data directory)")
	space := fs.String("space", core.DefaultSpace, "space the account is in")
	account := fs.String("account", "", "the account (see `accounts`)")
	repo := fs.String("repo", "", "the GitHub repository, exactly owner/name")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args[1:]); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(d.stderr, "mcp-repos %s: unexpected argument %q\n", sub, fs.Arg(0))
		return 2
	}
	if sub != "list" {
		if strings.TrimSpace(*account) == "" {
			fmt.Fprintf(d.stderr, "mcp-repos %s: -account is required\n", sub)
			return 2
		}
		if _, err := mcpgw.CanonicalRepo(*repo); err != nil {
			fmt.Fprintf(d.stderr, "mcp-repos %s: -repo: %v\n", sub, err)
			return 2
		}
	}
	if err := checkDataOwner(*data); err != nil {
		fmt.Fprintf(d.stderr, "mcp-repos %s: %v\n", sub, err)
		return 1
	}
	ctx := context.Background()
	if sub == "grant" {
		if !core.ValidSpace(*space) || !datadir.HasSpace(*data, *space) {
			fmt.Fprintf(d.stderr, "mcp-repos grant: no space %q in %s\n", *space, *data)
			return 1
		}
		accts := mcpgw.NewSpaceAccounts(*data, *space)
		err := mcpgw.CheckReadable(ctx, accts, *account)
		_ = accts.Close()
		if err != nil {
			fmt.Fprintf(d.stderr, "mcp-repos grant: account %s is not there, paused, or its assistant control is off\n", *account)
			return 1
		}
	}
	path := filepath.Join(*data, mcpgw.DBName)
	var st *mcpgw.Store
	var err error
	if sub == "grant" {
		st, err = mcpgw.OpenStore(path)
	} else {
		st, err = mcpgw.OpenExistingStore(path)
		if errors.Is(err, mcpgw.ErrNotFound) {
			if sub == "list" {
				if *asJSON {
					fmt.Fprintln(d.stdout, "[]")
				} else {
					fmt.Fprintln(d.stdout, "no repositories granted (the gateway has not been set up)")
				}
				return 0
			}
			fmt.Fprintf(d.stderr, "mcp-repos revoke: %s/%s was not granted\n", *account, *repo)
			return 1
		}
	}
	if err != nil {
		fmt.Fprintf(d.stderr, "mcp-repos %s: %v\n", sub, err)
		return 1
	}
	defer st.Close()
	switch sub {
	case "grant":
		if err := st.GrantRepo(ctx, *account, *repo, time.Now()); err != nil {
			fmt.Fprintln(d.stderr, "mcp-repos grant:", err)
			return 1
		}
		canon, _ := mcpgw.CanonicalRepo(*repo)
		fmt.Fprintf(d.stdout, "granted %s to account %s\n", canon, *account)
	case "revoke":
		ok, err := st.RevokeRepo(ctx, *account, *repo)
		if err != nil {
			fmt.Fprintln(d.stderr, "mcp-repos revoke:", err)
			return 1
		}
		if !ok {
			fmt.Fprintf(d.stderr, "mcp-repos revoke: %s was not granted to account %s\n", *repo, *account)
			return 1
		}
		fmt.Fprintf(d.stdout, "revoked %s from account %s\n", strings.ToLower(*repo), *account)
	case "list":
		list, err := st.AccountRepos(ctx, *account)
		if err != nil {
			fmt.Fprintln(d.stderr, "mcp-repos list:", err)
			return 1
		}
		if *asJSON {
			enc := json.NewEncoder(d.stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(list)
			return 0
		}
		if len(list) == 0 {
			fmt.Fprintln(d.stdout, "no repositories granted")
		}
		for _, r := range list {
			fmt.Fprintf(d.stdout, "%s\t%s\n", r.AccountID, r.Repo)
		}
	}
	return 0
}
