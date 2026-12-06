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
		TrustedProxies: trusted})
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-gateway:", err)
		return 2
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-gateway:", err)
		return 1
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
	log.Info("mcp gateway listening", "addr", ln.Addr().String(), "issuer", gw.Issuer(), "resource", gw.Resource())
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
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(d.stderr, "mcp-pair: unexpected argument %q\n", fs.Arg(0))
		return 2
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
	t, err := st.IssuePair(context.Background(), *account, tier, time.Now())
	if err != nil {
		fmt.Fprintln(d.stderr, "mcp-pair:", err)
		return 1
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
