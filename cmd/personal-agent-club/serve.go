package main

import (
	"errors"
	"flag"
	"fmt"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/ensemble/internal/companion"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/demo"
	"github.com/nwverse/ensemble/internal/serve"
)

func runServe(args []string, d deps) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	data := fs.String("data", defaultData(), "data directory: the spaces' stores and credentials, the lock and the default key and socket")
	keyFile := fs.String("key-file", "", "the credentials' key file (default <data>/key, created on first start)")
	socket := fs.String("socket", "", "unix socket path (default <data>/club.sock; \"none\" to listen on TCP only)")
	listen := fs.String("listen", "", "TCP address to listen on as well, e.g. 127.0.0.1:7655 (needs -tokens unless -web/-demo is on loopback)")
	tokensFile := fs.String("tokens", "", `tokens file: {"read": [...], "write": [...], "admin": [...]}; required on non-loopback TCP`)
	companionSocket := fs.String("companion-socket", "", "dedicated authorized Persona companion Unix transport; disabled unless set with -web and -tokens")
	webUI := fs.Bool("web", false, "serve the standalone Conversational Web Hub on / (loopback TCP allowed without -tokens: direct connections only, opened with the one-time ?key= URL printed at startup; behind a proxy it needs -tokens)")
	demoMode := fs.Bool("demo", false, "run zero-config in-memory standalone Web Hub with synthetic personal agent fixtures (never touches real data)")
	spaceName := fs.String("space", core.DefaultSpace, "default space opened by the standalone Web UI")
	demoEcho := fs.Bool("demo-echo", false, "register the in-memory echo provider (for demos and tests only)")
	poll := fs.Duration("poll", core.DefaultPollInterval, fmt.Sprintf("how often every account is synced; 0 turns polling off (at least %v)", core.MinPollInterval))
	browserPoll := fs.String("browser-poll", "off", "how often browser-backed accounts are synced in the background, apart from -poll: "+strings.Join(core.BrowserPollChoices, ", "))
	lazySync := fs.Bool("lazy-sync", true, "refresh a session in the background when it is opened (stale-while-revalidate, with a cooldown)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(d.stderr, "serve: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	browserEvery, err := core.ParseBrowserPollInterval(*browserPoll)
	if err != nil {
		fmt.Fprintln(d.stderr, "serve: -browser-poll:", err)
		return 2
	}
	lazyCooldown := time.Duration(0)
	if !*lazySync {
		lazyCooldown = -1
	}
	if *poll < 0 || (*poll > 0 && *poll < core.MinPollInterval) {
		fmt.Fprintf(d.stderr, "serve: -poll must be 0 (off) or at least %v\n", core.MinPollInterval)
		return 2
	}
	if !core.ValidSpace(*spaceName) {
		fmt.Fprintf(d.stderr, "serve: invalid space name %q\n", *spaceName)
		return 2
	}

	addr := *listen
	if *demoMode && addr == "" && (*socket == "" || *socket == "none") {
		addr = "127.0.0.1:7655"
	}

	cfg := serve.Config{
		Socket: *socket,
		Addr:   addr,
		Web:    *webUI || *demoMode,
		Demo:   *demoMode,
		Space:  *spaceName,
	}
	switch cfg.Socket {
	case "":
		if !*demoMode {
			cfg.Socket = filepath.Join(*data, "club.sock")
		}
	case "none":
		cfg.Socket = ""
	}
	if *tokensFile != "" {
		t, err := serve.LoadTokens(*tokensFile)
		if err != nil {
			fmt.Fprintln(d.stderr, "serve:", err)
			return 1
		}
		cfg.Tokens = t
	}
	if *companionSocket != "" {
		if !cfg.Web || cfg.Demo || cfg.Tokens == nil {
			fmt.Fprintln(d.stderr, "serve: -companion-socket requires -web and -tokens without -demo")
			return 2
		}
		c, err := companion.NewUnixClient(*companionSocket)
		if err != nil {
			fmt.Fprintln(d.stderr, "serve: -companion-socket must be an absolute clean file path")
			return 2
		}
		cfg.Companion = c
	}
	if cfg.Web && cfg.Tokens == nil {
		// Without tokens the Web Hub over TCP needs this start's local key, which only the startup log shows (#128).
		cfg.LocalKey = serve.NewLocalKey()
	}
	if err := cfg.Check(); err != nil {
		fmt.Fprintln(d.stderr, "serve:", err)
		return 1
	}

	log := logger(d.stderr)
	ctx, stop := signal.NotifyContext(d.ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var club *core.Club
	var spacesCount int
	dataLabel := *data

	if *demoMode {
		dataLabel = "(in-memory demo)"
		var err error
		club, err = demo.NewClub(ctx, version, core.Options{
			PollInterval:        *poll,
			BrowserPollInterval: browserEvery,
			LazySyncCooldown:    lazyCooldown,
			Log:                 log,
		})
		if err != nil {
			fmt.Fprintln(d.stderr, "serve:", err)
			return 1
		}
		defer club.Close()
		spacesCount = 1
	} else {
		reg, err := d.registry(*demoEcho)
		if err != nil {
			fmt.Fprintln(d.stderr, "serve:", err)
			return 1
		}
		// Plugins started by the registry stop on every way out, also before a club takes the registry over (its
		// Close closes it again, which does nothing more).
		defer reg.Close()
		dir, err := datadir.Open(*data, *keyFile)
		if errors.Is(err, datadir.ErrInUse) {
			fmt.Fprintln(d.stderr, inUse("serve", *data))
			return 1
		}
		if err != nil {
			fmt.Fprintln(d.stderr, "serve:", err)
			return 1
		}
		defer dir.Close()
		club = core.New(core.Options{StandaloneLifecycle: true, Version: version, Registry: reg, OpenSpace: dir.OpenSpace, PollInterval: *poll,
			BrowserPollInterval: browserEvery, LazySyncCooldown: lazyCooldown, Log: log})
		// Deferred after dir.Close, so it runs first: the club stops using the stores before they close.
		defer club.Close()
		// Open the spaces there are now: their outboxes recover, their polling starts, and a key that does not open
		// their credentials stops serve here rather than at the first send.
		spaces, err := datadir.Spaces(*data)
		if err != nil {
			fmt.Fprintln(d.stderr, "serve:", err)
			return 1
		}
		for _, name := range append([]string{core.DefaultSpace}, spaces...) {
			if !core.ValidSpace(name) {
				continue
			}
			if _, err := club.Space(ctx, name); err != nil {
				fmt.Fprintln(d.stderr, "serve:", err)
				return 1
			}
		}
		if cfg.Web {
			if _, err := club.Space(ctx, cfg.Space); err != nil {
				fmt.Fprintln(d.stderr, "serve:", err)
				return 1
			}
		}
		spacesCount = len(spaces)
	}

	addrs, done, err := serve.Run(ctx, club, cfg)
	if err != nil {
		fmt.Fprintln(d.stderr, "serve:", err)
		return 1
	}
	for _, a := range addrs {
		attrs := []any{
			"network", a.Network(),
			"address", a.String(),
			"tokens", cfg.Tokens != nil,
			"web", cfg.Web,
			"demo", cfg.Demo,
			"data", dataLabel,
			"spaces", spacesCount,
			"poll", poll.String(),
		}
		if cfg.Web && a.Network() == "tcp" {
			if cfg.Tokens == nil {
				// The tokenless Web Hub answers only direct loopback callers that carry this start's local key: open
				// this URL (it keeps the key in a cookie). Anyone who can read this log line can open the Hub.
				attrs = append(attrs, "url", serve.LocalURL(a.String(), cfg.LocalKey),
					"trust", "direct loopback + this start's local key only (pass -tokens to reach it through tailscale serve, cloudflared or a reverse proxy)")
			} else {
				attrs = append(attrs, "url", "http://"+a.String())
			}
		}
		log.Info("listening", attrs...)
	}
	if d.listening != nil {
		d.listening(addrs)
	}
	if err := <-done; err != nil {
		fmt.Fprintln(d.stderr, "serve:", err)
		return 1
	}
	return 0
}
