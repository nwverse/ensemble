package provider

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Remote MCP connectors: a personal agent that lets its owner add a remote MCP server in its own settings (Claude's
// custom connectors, ChatGPT's developer-mode apps, …) can then read and write what that server serves directly from
// the agent's cloud, without club carrying files to it. GitHub's official remote MCP server
// (https://api.githubcopilot.com/mcp/) is the preset: with it connected the agent reads and writes the owner's
// repositories live, instead of the owner packing a snapshot through Drive.
//
// Club never adds a token to anything here. The connector is set up and signed in to (GitHub's OAuth) by the owner, in
// the agent's own settings page, in the owner's own browser: club only reads, read-only, what the settings page says
// (which connectors there are, whether they are connected), opens that page for the owner, and names the steps.
// Nothing here reads, stores or prints a token, a password or an OAuth code.

// MCPServer is a remote MCP server the owner wants an agent to reach.
type MCPServer struct {
	// ID is the preset's id ("github"), or "custom" for one the owner named.
	ID string `json:"id"`
	// Name is what the connector is called in the agent's settings (GitHub).
	Name string `json:"name"`
	// URL is the server's canonical https address (CanonicalMCPURL).
	URL string `json:"url"`
	// Repos says the server serves GitHub repositories (the GitHub preset), so mcp_repos may name repositories.
	Repos bool `json:"repos,omitempty"`
}

// GitHubMCPURL is GitHub's official remote MCP server.
const GitHubMCPURL = "https://api.githubcopilot.com/mcp/"

// GitHubMCPReadOnlyURL is the same server restricted to its read-only tools.
const GitHubMCPReadOnlyURL = "https://api.githubcopilot.com/mcp/readonly"

// MCPPresetGitHub is the first-class preset id.
const MCPPresetGitHub = "github"

// MCPCustom is the id of a server the owner named rather than a preset.
const MCPCustom = "custom"

// GitHubMCP is the GitHub preset.
func GitHubMCP() MCPServer {
	return MCPServer{ID: MCPPresetGitHub, Name: "GitHub", URL: GitHubMCPURL, Repos: true}
}

// MCPPresets are the presets, the first the default.
func MCPPresets() []MCPServer { return []MCPServer{GitHubMCP()} }

var mcpNameOK = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._()-]{0,63}$`)

// secretQueryKeys are query parameters that carry a credential: a server URL with one is refused, so a token never
// lands in a settings page, a confirmation card, a log or a prompt.
var secretQueryKeys = []string{"token", "access_token", "api_key", "apikey", "key", "secret", "client_secret",
	"password", "pat", "auth", "authorization", "code", "sig", "signature"}

// secretKeyParts are parts of a query parameter's name that say it carries a credential.
var secretKeyParts = []string{"token", "secret", "key", "auth", "bearer", "jwt", "credential", "session", "passw", "sig"}

// secretPrefixes start well-known token formats (GitHub, OpenAI/Anthropic-style keys, Slack, Google, AWS, JWTs).
var secretPrefixes = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "sk-", "sk_", "xox", "ya29.", "akia", "eyj"}

var longOpaque = regexp.MustCompile(`^[A-Za-z0-9_\-+/=.]{32,}$`)

// LooksLikeSecret says whether s looks like a token or key: a known token prefix, or a long opaque run of letters and
// digits mixed (32 or more characters with both).
func LooksLikeSecret(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	ls := strings.ToLower(s)
	for _, p := range secretPrefixes {
		if strings.HasPrefix(ls, p) && len(s) >= len(p)+8 {
			return true
		}
	}
	if longOpaque.MatchString(s) {
		hasDigit := strings.ContainsAny(s, "0123456789")
		hasLetter := strings.IndexFunc(s, func(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }) >= 0
		return hasDigit && hasLetter
	}
	return false
}

// CleanConnectorName is a connector name read off a settings page made safe to show and to hand to an agent: page
// text is not trusted, so anything but letters, digits, spaces and ._()-·&+ is dropped, URLs and token-like words are
// removed, and it is cut to 64 characters ("" when nothing is left).
func CleanConnectorName(s string) string {
	var words []string
	for _, w := range strings.Fields(s) {
		lw := strings.ToLower(w)
		if strings.Contains(lw, "://") || strings.HasPrefix(lw, "www.") || LooksLikeSecret(w) {
			continue
		}
		var b strings.Builder
		for _, r := range w {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._()-·&+", r) {
				b.WriteRune(r)
			}
		}
		if b.Len() > 0 {
			words = append(words, b.String())
		}
	}
	out := strings.Join(words, " ")
	if r := []rune(out); len(r) > 64 {
		out = string(r[:64])
	}
	return strings.TrimSpace(out)
}

// CanonicalMCPURL is a remote MCP server's address as club keeps and shows it: https only, a public host name, no
// user name or password, no fragment, no credential in the query. ok is false for anything else, with why in words.
func CanonicalMCPURL(s string) (canonical string, why string, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "地址是空的", false
	}
	if len(s) > 512 {
		return "", "地址太长", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", "不是一个网址", false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", "远端 MCP 只接受 https:// 地址", false
	}
	if u.User != nil {
		return "", "地址里不能带用户名或密码", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") || strings.Trim(host, "0123456789.:[]") == "" {
		return "", "云端 Agent 连不到本机或内网地址，远端 MCP 必须是公网 https 地址", false
	}
	if strings.Contains(u.RawQuery, ";") || strings.Contains(u.RawPath, ";") {
		return "", "地址里不能有分号", false
	}
	q, qerr := url.ParseQuery(u.RawQuery)
	if qerr != nil {
		return "", "地址的查询参数写得不对", false
	}
	const noSecret = "：授权在 Agent 的设置页里走 OAuth 完成，令牌不要写进地址"
	for k, vs := range q {
		lk := strings.ToLower(k)
		if slices.Contains(secretQueryKeys, lk) || slices.ContainsFunc(secretKeyParts, func(p string) bool { return strings.Contains(lk, p) }) {
			return "", "地址里不能带令牌或密钥（" + k + "）" + noSecret, false
		}
		for _, v := range vs {
			if LooksLikeSecret(v) {
				return "", "地址的参数 " + k + " 像是令牌" + noSecret, false
			}
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if LooksLikeSecret(seg) {
			return "", "地址的路径里像是带了令牌" + noSecret, false
		}
	}
	u.Scheme = "https"
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	u.RawFragment = ""
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), "", true
}

// SameMCPURL says whether a and b address the same server (a trailing slash and the read-only path of GitHub's do
// not matter).
func SameMCPURL(a, b string) bool {
	norm := func(s string) string {
		c, _, ok := CanonicalMCPURL(s)
		if !ok {
			return ""
		}
		c = strings.TrimSuffix(strings.SplitN(c, "?", 2)[0], "/")
		c = strings.TrimSuffix(c, "/readonly")
		return strings.ToLower(c)
	}
	na, nb := norm(a), norm(b)
	return na != "" && na == nb
}

// IsGitHubMCPURL says whether u (canonical) is GitHub's remote MCP server or one of its variants.
func IsGitHubMCPURL(u string) bool {
	return strings.HasPrefix(strings.ToLower(u), "https://api.githubcopilot.com/mcp")
}

// ResolveMCPServer is the server a tool's arguments name: a preset id ("github", the default when both are empty),
// or a custom name and URL. ok is false with why in words.
func ResolveMCPServer(preset, name, rawURL string) (MCPServer, string, bool) {
	preset = strings.ToLower(strings.TrimSpace(preset))
	name = strings.TrimSpace(name)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" && (preset == "" || preset == MCPPresetGitHub) {
		s := GitHubMCP()
		return s, "", true
	}
	if preset != "" && preset != MCPCustom && preset != MCPPresetGitHub {
		return MCPServer{}, "不认识的预设 " + preset + "（内置预设只有 github；自定义的写 url 和 name）", false
	}
	u, why, ok := CanonicalMCPURL(rawURL)
	if !ok {
		return MCPServer{}, why, false
	}
	if IsGitHubMCPURL(u) {
		// A GitHub variant (/readonly, /x/<toolset>…) keeps the address asked for: never widened to read-write.
		s := GitHubMCP()
		s.URL = u
		if name != "" && mcpNameOK.MatchString(name) {
			s.Name = name
		}
		return s, "", true
	}
	if preset == MCPPresetGitHub {
		return MCPServer{}, "github 预设只接受 " + GitHubMCPURL + " 及其变体（/readonly、/x/<toolset>），自定义服务请写 preset=custom", false
	}
	if name == "" {
		return MCPServer{}, "自定义远端 MCP 要给一个名字（name），就是它在 Agent 设置里显示的名字", false
	}
	if !mcpNameOK.MatchString(name) {
		return MCPServer{}, "名字只能是 1 到 64 个字母、数字、空格或 ._()-", false
	}
	return MCPServer{ID: MCPCustom, Name: name, URL: u}, "", true
}

// MCPSupportLevel is how far an agent lets its owner add a remote MCP server.
type MCPSupportLevel string

const (
	// MCPSupported: the agent's settings take a remote MCP server by URL, signed in with OAuth, and its chats/tasks use it.
	MCPSupported MCPSupportLevel = "supported"
	// MCPPartial: it can, with a limit worth saying (a plan, a mode to turn on per chat, a workspace admin).
	MCPPartial MCPSupportLevel = "partial"
	// MCPUnsupported: it cannot (or not in a way club can hand it work through).
	MCPUnsupported MCPSupportLevel = "unsupported"
)

// MCPSupport is what an agent's service offers for remote MCP servers, as researched (docs/remote-mcp.md has the
// sources). It is static: what the service can do, not what one account set up (MCPInventory).
type MCPSupport struct {
	Provider string          `json:"provider"`
	Level    MCPSupportLevel `json:"level"`
	// Reason is why it is unsupported or partial, in words.
	Reason string `json:"reason,omitempty"`
	// SettingsURL is where the owner adds and connects one.
	SettingsURL string `json:"settings_url,omitempty"`
	// Steps add a connector there, for a server's name and URL ({name}, {url} are filled in by Steps()).
	AddSteps []string `json:"add_steps,omitempty"`
	// OAuth says how the sign-in goes.
	OAuth string `json:"oauth,omitempty"`
	// Plans names the plans or roles it needs.
	Plans string `json:"plans,omitempty"`
	// UseInChat says what has to be on in a chat or task for the agent to use it.
	UseInChat string `json:"use_in_chat,omitempty"`
	// Idle is what to know about a connector left unused for a long time.
	Idle string `json:"idle,omitempty"`
}

// Usable says whether club may hand the agent work that relies on a remote MCP server.
func (s MCPSupport) Usable() bool { return s.Level == MCPSupported || s.Level == MCPPartial }

// Steps is AddSteps with server filled in.
func (s MCPSupport) Steps(server MCPServer) []string {
	out := make([]string, 0, len(s.AddSteps))
	for _, st := range s.AddSteps {
		st = strings.ReplaceAll(st, "{name}", server.Name)
		st = strings.ReplaceAll(st, "{url}", server.URL)
		out = append(out, st)
	}
	return out
}

// MCPConnectorState is how one connector stands on an account, as its settings page says.
type MCPConnectorState string

const (
	// MCPConnected: added and signed in (the page offers to disconnect it).
	MCPConnected MCPConnectorState = "connected"
	// MCPNeedsOAuth: added but not signed in, or the sign-in lapsed: the owner connects it (GitHub's OAuth).
	MCPNeedsOAuth MCPConnectorState = "needs_oauth"
	// MCPNotConfigured: the settings page shows no connector for this server.
	MCPNotConfigured MCPConnectorState = "not_configured"
	// MCPDisabled: added and signed in but turned off.
	MCPDisabled MCPConnectorState = "disabled"
	// MCPUnknown: the page could not be read well enough to tell. Never taken for connected.
	MCPUnknown MCPConnectorState = "unknown"
	// MCPStateUnsupported: the agent has no remote MCP connectors.
	MCPStateUnsupported MCPConnectorState = "unsupported"
)

// MCPConnector is one connector an account's settings page lists.
type MCPConnector struct {
	Name string `json:"name"`
	// URL is the server's address when the page shows it ("" otherwise).
	URL   string            `json:"url,omitempty"`
	State MCPConnectorState `json:"state"`
	// Custom says the owner added it by URL (rather than one of the service's own apps).
	Custom bool `json:"custom,omitempty"`
}

// MCPInventory is what an account's settings page says about its remote MCP connectors.
type MCPInventory struct {
	Connectors []MCPConnector `json:"connectors"`
	// Read says the page was read and recognized: false leaves every connector's state unknown.
	Read bool `json:"read"`
	// SettingsURL is the page read.
	SettingsURL string `json:"settings_url,omitempty"`
	// SignedIn is false when the page asked to sign in to the service itself.
	SignedIn bool `json:"signed_in"`
	// DeveloperMode is ChatGPT's developer mode switch, when the page says (nil otherwise).
	DeveloperMode *bool `json:"developer_mode,omitempty"`
	// ProbeReason says why the page was not read (one of the MCPProbe* reasons; "" when it was). It never carries
	// page text, a query string or a credential.
	ProbeReason string `json:"probe_reason,omitempty"`
	// ProbePath is the pathname the probe ended on (SanitizeProbePath), when it reached a page.
	ProbePath string `json:"probe_path,omitempty"`
}

// Why a connector settings page was not read: secret-free, for operators and assistants to tell a browser without
// temporary pages from a signed-out account, a redirect or a layout the markers do not cover.
const (
	MCPProbeNotRequested    = "not_requested"     // no live read was asked for and none is cached
	MCPProbeNoTempPage      = "no_temp_page"      // the browser has no temporary pages and the main tab was not used
	MCPProbeBrowserBusy     = "browser_busy"      // the account's tab is answering or open for the owner: left alone
	MCPProbeRedirected      = "redirected"        // the page ended somewhere other than the settings page
	MCPProbeUnrecognized    = "unrecognized_page" // on the settings path, but none of the page's markers showed
	MCPProbeSignedOut       = "signed_out"        // the service asked to sign in (or another account answered)
	MCPProbeHumanCheck      = "human_check"       // a human verification page stood in the way
	MCPProbeTimeout         = "timeout"           // the page did not finish loading in time
	MCPProbeBrowserError    = "browser_error"     // the browser or its driver failed
	MCPProbePaused          = "paused"            // the account is paused: its browser is not touched
	MCPProbeNoCredentials   = "no_credentials"    // the account has no saved sign-in
	MCPProbeUnsupported     = "unsupported"       // the service has no connectors, or this adapter cannot read them
	maxProbePathLen         = 96
	probePathOpaqueSegment  = ":id"
	probePathOpaqueMinChars = 16
)

// MCPProbeReasonOfCode is the probe reason for a read that failed with a provider error code.
func MCPProbeReasonOfCode(code string) string {
	switch code {
	case "":
		return ""
	case CodeAuthFailed:
		return MCPProbeSignedOut
	case CodeHumanCheck:
		return MCPProbeHumanCheck
	case CodeBrowserBusy:
		return MCPProbeBrowserBusy
	case CodeUnavailable:
		return MCPProbeUnsupported
	}
	return MCPProbeBrowserError
}

// SanitizeProbePath is a URL or pathname reduced to its pathname: no scheme, host, query string or fragment, long
// opaque segments (ids, tokens) replaced by ":id", and bounded in length. "" when nothing path-like is left.
func SanitizeProbePath(raw string) string {
	s := strings.TrimSpace(raw)
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
		if j := strings.IndexByte(s, '/'); j >= 0 {
			s = s[j:]
		} else {
			s = "/"
		}
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if !strings.HasPrefix(s, "/") {
		return ""
	}
	segs := strings.Split(s, "/")
	for i, seg := range segs {
		if opaqueSegment(seg) {
			segs[i] = probePathOpaqueSegment
			continue
		}
		ok := true
		for _, r := range seg {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
				ok = false
				break
			}
		}
		if !ok {
			segs[i] = probePathOpaqueSegment
		}
	}
	s = strings.Join(segs, "/")
	if len(s) > maxProbePathLen {
		s = s[:maxProbePathLen]
	}
	return s
}

// opaqueSegment says whether a path segment looks like an id or a token rather than a page name: long and carrying
// a digit, or very long.
func opaqueSegment(seg string) bool {
	if len(seg) >= 32 {
		return true
	}
	if len(seg) < probePathOpaqueMinChars {
		return false
	}
	return strings.ContainsAny(seg, "0123456789")
}

// Find is the connector for server: the same URL when the page shows one, else the same name (case-insensitive),
// else, for the GitHub preset, a connector whose name says GitHub.
//
// A connector whose page shows another URL is never taken for server. For the GitHub preset only custom (MCP)
// connectors count: the services' own built-in GitHub apps (Claude's GitHub integration, ChatGPT's and Gemini's GitHub
// apps) do not give the agent GitHub MCP's tools, so they are not the preset being connected.
func (inv MCPInventory) Find(server MCPServer) (MCPConnector, bool) {
	for _, c := range inv.Connectors {
		if c.URL != "" && SameMCPURL(c.URL, server.URL) {
			return c, true
		}
	}
	eligible := func(c MCPConnector) bool {
		if c.URL != "" {
			return false // shows a different server
		}
		return server.ID != MCPPresetGitHub || c.Custom
	}
	for _, c := range inv.Connectors {
		if eligible(c) && strings.EqualFold(strings.TrimSpace(c.Name), strings.TrimSpace(server.Name)) {
			return c, true
		}
	}
	if server.ID == MCPPresetGitHub {
		for _, c := range inv.Connectors {
			if eligible(c) && strings.Contains(strings.ToLower(c.Name), "github") {
				return c, true
			}
		}
	}
	return MCPConnector{}, false
}

// StateOf is server's state on the account: unknown when the page was not read, not_configured when it was and
// lists no connector for it.
func (inv MCPInventory) StateOf(server MCPServer) MCPConnectorState {
	if !inv.Read {
		return MCPUnknown
	}
	if c, ok := inv.Find(server); ok {
		return c.State
	}
	return MCPNotConfigured
}

// MCPConnectorReader is a provider whose agent takes remote MCP servers: what its service offers, and what an
// account's settings page says now (read-only: nothing is clicked, nothing changes).
type MCPConnectorReader interface {
	RemoteMCP() MCPSupport
	RemoteMCPConnectors(ctx context.Context, credential string) (MCPInventory, error)
}

// MCPSettingsOpener opens the agent's connector settings page in the account's own browser and brings it to the
// front, so the owner adds the connector and signs in to it there (Live Screen when the computer is elsewhere).
type MCPSettingsOpener interface {
	OpenMCPSettings(ctx context.Context, credential string) error
}

// RemoteMCPOf is what a's service offers for remote MCP servers: the adapter's own answer when it has one, else the
// researched matrix's, else unsupported.
func RemoteMCPOf(a Adapter) MCPSupport {
	if r, ok := As[MCPConnectorReader](a, CapMCPRead); ok {
		if s := r.RemoteMCP(); s.Level != "" {
			if s.Provider == "" {
				s.Provider = a.Name()
			}
			return s
		}
	}
	return MCPSupportFor(a.Name())
}

// MCPWakeHint is what a prompt that relies on a remote MCP server asks the agent first: call one of its tools
// explicitly, so a connector left idle for a long time reconnects before the work starts, and stop rather than guess
// when it cannot.
func MCPWakeHint(server MCPServer) string {
	probe := "调用这个连接器里任意一个只读工具"
	if server.ID == MCPPresetGitHub {
		probe = "调用 GitHub MCP 的只读工具（例如 get_me，或用 get_file_contents 读目标仓库的 README）"
	}
	return "开始前请先显式" + probe + "，确认「" + server.Name + "」连接器在线（连接器长时间没用时这一步会把它唤醒）。" +
		"如果工具不可用、报未授权或要求重新登录，请立刻停下并回复「" + server.Name + " MCP 需要重新连接」，不要凭记忆或其他途径猜测仓库内容，也不要向我索要令牌或密码。"
}
