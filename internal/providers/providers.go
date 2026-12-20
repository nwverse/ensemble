// Package providers builds the registry of the API providers club ships: cue, grok_bot, groq and gemini_native (the
// Gemini App over its native HTTP/2 protocol), and muse2api when
// its server's address is configured, all through one HTTP client and its proxy. In standalone serve the browser
// providers (muse, claude_duet, gemini_tasks, gemini_agent, aistudio, dots, chatgpt_work, chatgpt_chat, chatgpt_codex,
// claude_chat, claude_work, claude_code) are registered when a local browser
// is configured: Orca's built-in browser (PERSONAL_AGENT_CLUB_ORCA_BROWSER) and/or ego-browser
// (PERSONAL_AGENT_CLUB_LOCAL_EGO). On macOS, gemini_app (the Gemini desktop app driven in the background) is
// registered when its accessibility helper is configured (PERSONAL_AGENT_CLUB_GEMINI_APP). After every built-in
// provider come the out-of-process plugins found in Config.PluginPaths (PERSONAL_AGENT_CLUB_PLUGINS, and the Persona shell's own plugins directory): each is started and
// registered through internal/plugin, never in the place of a built-in provider, and one that cannot be is logged and
// left out. Both shells build their registry here.
package providers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/plugin"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/cue"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/provider/geminiapp"
	"github.com/nwverse/ensemble/internal/provider/gemininative"
	"github.com/nwverse/ensemble/internal/provider/grokbot"
	"github.com/nwverse/ensemble/internal/provider/groq"
	"github.com/nwverse/ensemble/internal/provider/muse2api"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// Environment variables Config reads.
const (
	EnvCursorCloudPlatform    = "PERSONAL_AGENT_CLUB_CURSOR_CLOUD_PLATFORM"
	EnvCursorCloudEnvironment = "PERSONAL_AGENT_CLUB_CURSOR_CLOUD_ENVIRONMENT"
	EnvProxy                  = "PERSONAL_AGENT_CLUB_PROXY"
	EnvGroqModel              = "PERSONAL_AGENT_CLUB_GROQ_MODEL"
	EnvMuse2APIURL            = "PERSONAL_AGENT_CLUB_MUSE2API_URL"
	EnvMuse2APIModel          = "PERSONAL_AGENT_CLUB_MUSE2API_MODEL"
	EnvLocalEgo               = "PERSONAL_AGENT_CLUB_LOCAL_EGO"
	EnvOrcaBrowser            = "PERSONAL_AGENT_CLUB_ORCA_BROWSER"
	// EnvGeminiApp is the absolute path of GeminiDock's compiled accessibility helper (gemini-ax-helper); set on
	// macOS, it registers gemini_app (Config.GeminiAppHelper).
	EnvGeminiApp = "PERSONAL_AGENT_CLUB_GEMINI_APP"
	// EnvGeminiAppState is the directory gemini_app keeps its conversation pool in ("" for
	// geminiapp.DefaultStateDir).
	EnvGeminiAppState = "PERSONAL_AGENT_CLUB_GEMINI_APP_STATE"
	// EnvGeminiNativeClientID and EnvGeminiNativeClientSecret are the Google OAuth client a gemini_native credential
	// that names none is refreshed with (Config.GeminiNativeClientID); Ensemble ships no client of its own.
	EnvGeminiNativeClientID     = "PERSONAL_AGENT_CLUB_GEMINI_NATIVE_CLIENT_ID"
	EnvGeminiNativeClientSecret = "PERSONAL_AGENT_CLUB_GEMINI_NATIVE_CLIENT_SECRET"
	// EnvGeminiNativeMedia is where gemini_native keeps the pictures Nano Banana generated ("" for
	// <user cache dir>/ensemble/gemini-native).
	EnvGeminiNativeMedia = "PERSONAL_AGENT_CLUB_GEMINI_NATIVE_MEDIA"
	// EnvPlugins is a list of plugin paths, separated as PATH is (filepath.SplitList): each a plugin.json, a
	// directory holding one, or a directory of plugin directories (plugin.Discover).
	EnvPlugins = "PERSONAL_AGENT_CLUB_PLUGINS"
	// EnvPluginSandbox set to "required" refuses to start a plugin this system cannot confine (Config.RequirePluginSandbox,
	// plugin.Options.RequireSandbox); otherwise such a plugin runs unconfined, with a warning.
	EnvPluginSandbox = "PERSONAL_AGENT_CLUB_PLUGIN_SANDBOX"
)

// pluginStartBudget bounds starting every plugin at once (each handshake is bounded by plugin.Options.StartTimeout
// too): a plugin that hangs delays the club's start by this much at most, then is left out.
const pluginStartBudget = 30 * time.Second

// Config configures the providers.
type Config struct {
	// CursorCloudEnvironment is an existing owner-selected environment, not an OS guess.
	CursorCloudEnvironment string
	CursorCloudPlatform    string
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
	// providers (muse, claude_duet, gemini_tasks, gemini_agent, aistudio, dots, chatgpt_work, chatgpt_chat) via LocalEgoDriver in standalone serve mode.
	LocalEgo string
	// OrcaBrowser, when "1"/"true", registers the browser-backed providers on Orca's built-in browser (backend
	// "orca-browser", machine "orca-local") reached through <ORCA_USER_DATA_PATH>/orca-runtime.json: no ego lite
	// needed. "auto" does so only when that runtime file exists at startup. With LocalEgo too, accounts are routed
	// by their credential's backend (MultiDriver), Orca being the default for credentials that name none.
	OrcaBrowser string
	// GeminiAppHelper is the absolute path of the Gemini.app accessibility helper; "" leaves gemini_app out. It is
	// registered only on macOS (geminiapp.Supported), and every call fails closed if the helper is missing or unsafe.
	GeminiAppHelper string
	// GeminiAppStateDir is where gemini_app keeps its conversation pool ("" for geminiapp.DefaultStateDir).
	GeminiAppStateDir string
	// GeminiNativeClientID and GeminiNativeClientSecret are the OAuth client of a gemini_native credential that names
	// none ("" refuses such a credential).
	GeminiNativeClientID     string
	GeminiNativeClientSecret string
	// GeminiNativeMediaDir is where gemini_native keeps generated pictures ("" for the user cache directory's
	// ensemble/gemini-native).
	GeminiNativeMediaDir string
	// OrcaUserDataPath is Orca's user data directory ("" for $ORCA_USER_DATA_PATH or the platform default).
	OrcaUserDataPath string
	// PluginPaths are where out-of-process plugins are looked for (plugin.Discover); none, no plugins.
	PluginPaths []string
	// HostVersion is Ensemble's version, told to every plugin in its handshake.
	HostVersion string
	// Log receives what goes wrong with a plugin (it is then left out) and the plugins' own messages; nil:
	// slog.Default().
	Log *slog.Logger
	// PluginEnv are extra "KEY=value" pairs every plugin is started with, on top of the few variables a plugin
	// inherits from Ensemble's environment (internal/plugin). With Proxy, Registry adds the proxy itself.
	PluginEnv []string
	// PluginProtect are paths no plugin may reach (plugin.Options.Protect): the data directory and the credential
	// key's directory when known. The Persona directory (~/.persona) is always added.
	PluginProtect []string
	// RequirePluginSandbox refuses to start a plugin this system cannot confine (plugin.Options.RequireSandbox).
	RequirePluginSandbox bool
}

// FromEnv is the configuration in the environment.
func FromEnv() Config {
	return Config{
		CursorCloudPlatform:    os.Getenv(EnvCursorCloudPlatform),
		CursorCloudEnvironment: strings.TrimSpace(os.Getenv(EnvCursorCloudEnvironment)),
		Proxy:                  strings.TrimSpace(os.Getenv(EnvProxy)),
		GroqModel:              strings.TrimSpace(os.Getenv(EnvGroqModel)),
		Muse2APIURL:            strings.TrimSpace(os.Getenv(EnvMuse2APIURL)),
		Muse2APIModel:          strings.TrimSpace(os.Getenv(EnvMuse2APIModel)),
		LocalEgo:               strings.TrimSpace(os.Getenv(EnvLocalEgo)),
		OrcaBrowser:            strings.TrimSpace(os.Getenv(EnvOrcaBrowser)),

		GeminiAppHelper:   strings.TrimSpace(os.Getenv(EnvGeminiApp)),
		GeminiAppStateDir: strings.TrimSpace(os.Getenv(EnvGeminiAppState)),

		GeminiNativeClientID:     strings.TrimSpace(os.Getenv(EnvGeminiNativeClientID)),
		GeminiNativeClientSecret: strings.TrimSpace(os.Getenv(EnvGeminiNativeClientSecret)),
		GeminiNativeMediaDir:     strings.TrimSpace(os.Getenv(EnvGeminiNativeMedia)),
		PluginPaths:              splitPaths(os.Getenv(EnvPlugins)),

		RequirePluginSandbox: strings.EqualFold(strings.TrimSpace(os.Getenv(EnvPluginSandbox)), "required"),
	}
}

// splitPaths is a PATH-style list, each entry trimmed, empty ones dropped.
func splitPaths(v string) []string {
	var out []string
	for _, p := range filepath.SplitList(v) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Registry is a registry with the API providers, then the plugins. A muse2api address that is not an http(s) URL is
// an error; a plugin that cannot be started or registered never is (it is logged and left out).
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
	cursor := cursorcloud.New(client, "")
	cursor.SetTarget(c.CursorCloudEnvironment, c.CursorCloudPlatform)
	r := provider.NewRegistry(
		cue.New(cue.Options{Client: client}),
		grokbot.New(grokbot.Options{Client: client}),
		cursor,
		groq.New(groq.Options{Client: client, Model: c.GroqModel}),
		geminiNative(c, client),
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
		for _, site := range []browser.Site{browser.SiteMuse, browser.SiteClaudeDuet, browser.SiteGeminiTasks, browser.SiteGeminiAgent, browser.SiteAIStudio} {
			r.Register(browser.New(site, drv))
		}
		for _, a := range browser.NewChatGPTGroup(drv) {
			r.Register(a)
		}
		for _, a := range browser.NewClaudeGroup(drv) {
			r.Register(a)
		}
	}
	if p := geminiApp(c); p != nil {
		r.Register(p)
	}
	registerPlugins(r, c)
	if c.DemoEcho {
		r.Register(echo.New())
	}
	return r, nil
}

// registerPlugins starts the plugins in c.PluginPaths and adds them to r (plugin.Register, which refuses a
// built-in provider's name). Every error is logged and the plugin it concerns left out: a broken plugin must not
// keep the club, and the owner's built-in providers, from starting.
func registerPlugins(r *provider.Registry, c Config) {
	if len(c.PluginPaths) == 0 {
		return
	}
	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	specs, errs := plugin.Discover(c.PluginPaths...)
	for _, err := range errs {
		log.Warn("plugin left out", "err", err)
	}
	if len(specs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pluginStartBudget)
	defer cancel()
	opts := plugin.Options{HostVersion: c.HostVersion, Log: log, Env: pluginEnv(c), Protect: pluginProtect(c),
		RequireSandbox: c.RequirePluginSandbox}
	for _, err := range plugin.Register(ctx, r, specs, opts) {
		log.Warn("plugin left out", "err", err)
	}
}

// pluginEnv is the extra environment of every plugin: c.PluginEnv, then, when the club goes out through its own
// Proxy, that proxy, so that a plugin's requests leave the way the built-in providers' do. Both spellings are set,
// since programs differ in which one they read; NO_PROXY is emptied because Proxy, unlike the environment's
// proxy, has no exceptions. A plugin that speaks only HTTP(S) proxies cannot use a socks5:// one: that is the
// plugin's to say. With a handed Client (the Persona shell) the host passes what it needs through PluginEnv.
func pluginEnv(c Config) []string {
	env := slices.Clone(c.PluginEnv)
	if c.Client == nil && c.Proxy != "" {
		p := strings.TrimSpace(c.Proxy)
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
			env = append(env, k+"="+p)
		}
		env = append(env, "NO_PROXY=", "no_proxy=")
	}
	return env
}

// pluginProtect are the paths no plugin may reach: c.PluginProtect and the Persona directory (~/.persona), where the
// hub keeps its own state and sockets.
func pluginProtect(c Config) []string {
	out := slices.Clone(c.PluginProtect)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = append(out, filepath.Join(home, ".persona"))
	}
	return out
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

// geminiApp is the gemini_app provider when c configures its helper and this is macOS, nil otherwise: elsewhere
// Gemini.app does not exist, and the provider is left out rather than listed as broken.
func geminiApp(c Config) *geminiapp.Provider {
	if c.GeminiAppHelper == "" || !geminiapp.Supported() {
		return nil
	}
	state := c.GeminiAppStateDir
	if state == "" {
		state = geminiapp.DefaultStateDir()
	}
	return geminiapp.New(geminiapp.Options{Helper: geminiapp.ExecHelper{Path: c.GeminiAppHelper}, StateDir: state})
}

// geminiNative is gemini_native on client (which must speak HTTP/2: the shared provider client does), keeping
// generated pictures in c.GeminiNativeMediaDir or the user cache directory.
func geminiNative(c Config, client *http.Client) *gemininative.Adapter {
	media := c.GeminiNativeMediaDir
	if media == "" {
		if dir, err := os.UserCacheDir(); err == nil && dir != "" {
			media = filepath.Join(dir, "ensemble", "gemini-native")
		}
	}
	return gemininative.New(gemininative.Options{Client: client, ClientID: c.GeminiNativeClientID,
		ClientSecret: c.GeminiNativeClientSecret, MediaDir: media})
}
