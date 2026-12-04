// Package providers builds the registry of the API providers club ships: cue, grok_bot and groq, and muse2api when
// its server's address is configured, all through one HTTP client and its proxy. In standalone serve the browser
// providers (muse, claude_duet, gemini_tasks, dots, chatgpt_work, chatgpt_chat) are registered when a local browser is configured: Orca's
// built-in browser (PERSONAL_AGENT_CLUB_ORCA_BROWSER) and/or ego-browser (PERSONAL_AGENT_CLUB_LOCAL_EGO). Both
// shells build their registry here.
package providers

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/cue"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/provider/grokbot"
	"github.com/nwverse/ensemble/internal/provider/groq"
	"github.com/nwverse/ensemble/internal/provider/muse2api"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// Environment variables Config reads.
const (
	EnvProxy         = "PERSONAL_AGENT_CLUB_PROXY"
	EnvGroqModel     = "PERSONAL_AGENT_CLUB_GROQ_MODEL"
	EnvMuse2APIURL   = "PERSONAL_AGENT_CLUB_MUSE2API_URL"
	EnvMuse2APIModel = "PERSONAL_AGENT_CLUB_MUSE2API_MODEL"
	EnvLocalEgo      = "PERSONAL_AGENT_CLUB_LOCAL_EGO"
	EnvOrcaBrowser   = "PERSONAL_AGENT_CLUB_ORCA_BROWSER"
)

// Config configures the providers.
type Config struct {
	// Proxy every provider request goes through (socks5://, socks5h://, http:// or https://); "" uses HTTP_PROXY,
	// HTTPS_PROXY and NO_PROXY from the environment.
	Proxy string
	// GroqModel is the model Groq accounts ask; "" is groq.DefaultModel.
	GroqModel string
	// Muse2APIURL is the address of the owner's muse2api server; "" leaves muse2api out (listed as unavailable).
	Muse2APIURL string
	// Muse2APIModel is the model muse2api accounts ask; "" is muse2api.DefaultModel.
	Muse2APIModel string
	// Client, when set, is the HTTP client every provider request goes through instead of one built for Proxy (the
	// Persona shell hands the hub's, which goes out through the sandbox's egress proxy). Redirects are refused either
	// way. Proxy must then be "".
	Client *http.Client
	// DemoEcho adds the in-memory echo provider (demos and tests only).
	DemoEcho bool
	// LocalEgo, when non-empty ("1" for default ego-browser or an explicit binary path), registers the browser-backed
	// providers (muse, claude_duet, gemini_tasks, dots, chatgpt_work, chatgpt_chat) via LocalEgoDriver in standalone serve mode.
	LocalEgo string
	// OrcaBrowser, when "1"/"true", registers the browser-backed providers on Orca's built-in browser (backend
	// "orca-browser", machine "orca-local") reached through <ORCA_USER_DATA_PATH>/orca-runtime.json: no ego lite
	// needed. "auto" does so only when that runtime file exists at startup. With LocalEgo too, accounts are routed
	// by their credential's backend (MultiDriver), Orca being the default for credentials that name none.
	OrcaBrowser string
	// OrcaUserDataPath is Orca's user data directory ("" for $ORCA_USER_DATA_PATH or the platform default).
	OrcaUserDataPath string
}

// FromEnv is the configuration in the environment.
func FromEnv() Config {
	return Config{
		Proxy:         strings.TrimSpace(os.Getenv(EnvProxy)),
		GroqModel:     strings.TrimSpace(os.Getenv(EnvGroqModel)),
		Muse2APIURL:   strings.TrimSpace(os.Getenv(EnvMuse2APIURL)),
		Muse2APIModel: strings.TrimSpace(os.Getenv(EnvMuse2APIModel)),
		LocalEgo:      strings.TrimSpace(os.Getenv(EnvLocalEgo)),
		OrcaBrowser:   strings.TrimSpace(os.Getenv(EnvOrcaBrowser)),
	}
}

// Registry is a registry with the API providers. A muse2api address that is not an http(s) URL is an error.
func Registry(c Config) (*provider.Registry, error) {
	var client *http.Client
	switch {
	case c.Client != nil && c.Proxy != "":
		return nil, errors.New("providers: a client and a proxy were both given")
	case c.Client != nil:
		client = web.UseClient(c.Client)
	default:
		var err error
		if client, err = web.NewClient(c.Proxy); err != nil {
			return nil, err
		}
	}
	r := provider.NewRegistry(
		cue.New(cue.Options{Client: client}),
		grokbot.New(grokbot.Options{Client: client}),
		groq.New(groq.Options{Client: client, Model: c.GroqModel}),
	)
	if c.Muse2APIURL != "" {
		m, err := muse2api.New(muse2api.Options{Client: client, URL: c.Muse2APIURL, Model: c.Muse2APIModel})
		if err != nil {
			return nil, err
		}
		r.Register(m)
	}
	var drivers []browser.Driver
	if orcaEnabled(c) {
		drivers = append(drivers, browser.NewOrcaDriver(c.OrcaUserDataPath))
	}
	if v := strings.TrimSpace(c.LocalEgo); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		bin := ""
		if v != "1" && !strings.EqualFold(v, "true") {
			bin = v
		}
		drivers = append(drivers, &browser.LocalEgoDriver{Bin: bin})
	}
	if len(drivers) > 0 {
		var drv browser.Driver = drivers[0]
		if len(drivers) > 1 {
			drv = browser.NewMultiDriver(drivers...)
		}
		for _, site := range []browser.Site{browser.SiteMuse, browser.SiteClaudeDuet, browser.SiteGeminiTasks} {
			r.Register(browser.New(site, drv))
		}
		for _, a := range browser.NewChatGPTGroup(drv) {
			r.Register(a)
		}
	}
	if c.DemoEcho {
		r.Register(echo.New())
	}
	return r, nil
}

// orcaEnabled reads Config.OrcaBrowser: "1"/"true" on, "auto" on when Orca's runtime file is there now, anything
// else off.
func orcaEnabled(c Config) bool {
	switch v := strings.ToLower(strings.TrimSpace(c.OrcaBrowser)); v {
	case "1", "true", "on", "yes":
		return true
	case "auto":
		dir := c.OrcaUserDataPath
		if dir == "" {
			dir = browser.OrcaUserDataPath()
		}
		_, err := os.Stat(filepath.Join(dir, browser.OrcaRuntimeFile))
		return err == nil
	}
	return false
}
