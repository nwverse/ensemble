package browser

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Orca (github.com/stablyai/orca) ships a Chromium browser inside its desktop app and answers JSON-lines RPC on a
// local socket whose address and per-launch auth token it writes to <userData>/orca-runtime.json. OrcaClient speaks
// that RPC directly (no orca CLI process), OrcaBackend drives Orca's browser.* methods as a BrowserBackend.

// OrcaBackendName is the Credential.Backend value of accounts on Orca's built-in browser.
const OrcaBackendName = "orca-browser"

// OrcaMachineID is the machine id local Orca browser accounts bind to.
const OrcaMachineID = "orca-local"

// OrcaRuntimeFile is the runtime metadata file Orca writes into its user data directory.
const OrcaRuntimeFile = "orca-runtime.json"

// EnvOrcaUserDataPath overrides where Orca's user data (and orca-runtime.json) lives, as Orca's own CLI reads it.
const EnvOrcaUserDataPath = "ORCA_USER_DATA_PATH"

// maxOrcaFrameBytes bounds one response line from Orca (a full-page eval result can be large, never unbounded).
const maxOrcaFrameBytes = 32 << 20

// OrcaUserDataPath is Orca's user data directory: $ORCA_USER_DATA_PATH when set, otherwise the packaged app's
// default (~/Library/Application Support/orca, %APPDATA%\orca, $XDG_CONFIG_HOME/orca or ~/.config/orca).
func OrcaUserDataPath() string {
	if p := strings.TrimSpace(os.Getenv(EnvOrcaUserDataPath)); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "orca")
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "orca")
		}
		return filepath.Join(home, "AppData", "Roaming", "orca")
	}
	if x := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); x != "" {
		return filepath.Join(x, "orca")
	}
	return filepath.Join(home, ".config", "orca")
}

// OrcaRuntime is what orca-runtime.json says (the auth token is never logged or returned to a caller of club).
type OrcaRuntime struct {
	RuntimeID  string          `json:"runtimeId"`
	PID        int             `json:"pid"`
	Transports []OrcaTransport `json:"transports"`
	Transport  *OrcaTransport  `json:"transport,omitempty"` // pre-transports-array metadata
	AuthToken  string          `json:"authToken"`
	StartedAt  int64           `json:"startedAt"`

	transport OrcaTransport // the checked local transport
}

// OrcaTransport is one way to reach the runtime: "unix" (a socket path) or "named-pipe" (Windows).
type OrcaTransport struct {
	Kind     string `json:"kind"`
	Endpoint string `json:"endpoint"`
}

// ErrOrcaUnavailable is returned when Orca is not running (or its runtime metadata is missing or refused).
var ErrOrcaUnavailable = errors.New("orca browser offline (runtime unavailable)")

// ReadOrcaRuntime reads and checks <userDataPath>/orca-runtime.json: a regular file owned by this user and readable
// by nobody else (0600), with a local transport whose endpoint passes the platform's anti-poisoning checks (a socket
// relocated into /tmp/.orca-daemon-<uid>/ must sit in a directory owned by this user with mode 0700).
func ReadOrcaRuntime(userDataPath string) (*OrcaRuntime, error) {
	path := filepath.Join(userDataPath, OrcaRuntimeFile)
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrOrcaUnavailable, path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrOrcaUnavailable, path)
	}
	if err := checkOrcaRuntimeFile(path, fi); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOrcaUnavailable, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOrcaUnavailable, err)
	}
	var md OrcaRuntime
	if err := json.Unmarshal(raw, &md); err != nil {
		return nil, fmt.Errorf("%w: %s is not valid JSON", ErrOrcaUnavailable, path)
	}
	if strings.TrimSpace(md.AuthToken) == "" {
		return nil, fmt.Errorf("%w: %s has no auth token", ErrOrcaUnavailable, path)
	}
	t, ok := md.localTransport()
	if !ok {
		return nil, fmt.Errorf("%w: %s names no local transport", ErrOrcaUnavailable, path)
	}
	if err := checkOrcaEndpoint(t); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOrcaUnavailable, err)
	}
	md.transport = t
	return &md, nil
}

func (md *OrcaRuntime) localTransport() (OrcaTransport, bool) {
	kinds := []string{"unix", "named-pipe"}
	for _, t := range md.Transports {
		for _, k := range kinds {
			if t.Kind == k && strings.TrimSpace(t.Endpoint) != "" {
				return t, true
			}
		}
	}
	if md.Transport != nil {
		for _, k := range kinds {
			if md.Transport.Kind == k && strings.TrimSpace(md.Transport.Endpoint) != "" {
				return *md.Transport, true
			}
		}
	}
	return OrcaTransport{}, false
}

// OrcaError is an error frame from Orca: a code (browser_tab_not_found, browser_error, invalid_argument, …) and a
// message.
type OrcaError struct {
	Method  string
	Code    string
	Message string
}

func (e *OrcaError) Error() string {
	return fmt.Sprintf("orca %s: %s: %s", e.Method, e.Code, e.Message)
}

// IsOrcaCode reports whether err is an OrcaError with code.
func IsOrcaCode(err error, code string) bool {
	var oe *OrcaError
	return errors.As(err, &oe) && oe.Code == code
}

// OrcaClient calls Orca's runtime RPC: one connection per call, `{"id","authToken","method","params"}\n` out,
// keepalive frames skipped, `{"id","ok","result"|"error","_meta":{"runtimeId"}}\n` back.
type OrcaClient struct {
	// UserDataPath is where orca-runtime.json is read from ("" for OrcaUserDataPath()).
	UserDataPath string
	// Timeout bounds one call when ctx has no earlier deadline (default 60s, as Orca's CLI uses for navigation).
	Timeout time.Duration
}

// NewOrcaClient is a client for the Orca whose user data is at userDataPath ("" for the default).
func NewOrcaClient(userDataPath string) *OrcaClient {
	return &OrcaClient{UserDataPath: strings.TrimSpace(userDataPath)}
}

func (c *OrcaClient) userData() string {
	if c.UserDataPath != "" {
		return c.UserDataPath
	}
	return OrcaUserDataPath()
}

// Runtime reads the current runtime metadata (Orca rewrites it on every launch, so it is read per call).
func (c *OrcaClient) Runtime() (*OrcaRuntime, error) { return ReadOrcaRuntime(c.userData()) }

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Call invokes method with params and decodes the result into out (out may be nil).
func (c *OrcaClient) Call(ctx context.Context, method string, params, out any) error {
	md, err := c.Runtime()
	if err != nil {
		return err
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := dialOrca(cctx, md.transport)
	if err != nil {
		return fmt.Errorf("%w: connection refused: %v", ErrOrcaUnavailable, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(cctx, func() { _ = conn.Close() })
	defer stop()

	id := randomID()
	if params == nil {
		params = map[string]any{}
	}
	frame, err := json.Marshal(map[string]any{"id": id, "authToken": md.AuthToken, "method": method, "params": params})
	if err != nil {
		return err
	}
	if _, err := conn.Write(append(frame, '\n')); err != nil {
		return c.ctxErr(cctx, method, err)
	}
	r := bufio.NewReaderSize(conn, 64<<10)
	for {
		line, err := readBoundedLine(r, maxOrcaFrameBytes)
		if err != nil {
			return c.ctxErr(cctx, method, err)
		}
		if strings.TrimSpace(string(line)) == "" {
			continue
		}
		var resp struct {
			ID        string          `json:"id"`
			OK        *bool           `json:"ok"`
			Result    json.RawMessage `json:"result"`
			Keepalive bool            `json:"_keepalive"`
			Error     *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Meta *struct {
				RuntimeID *string `json:"runtimeId"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return fmt.Errorf("orca %s: invalid response frame", method)
		}
		if resp.Keepalive {
			continue
		}
		if resp.ID != id {
			return fmt.Errorf("orca %s: mismatched response id", method)
		}
		if resp.Meta != nil && resp.Meta.RuntimeID != nil && *resp.Meta.RuntimeID != "" && md.RuntimeID != "" &&
			*resp.Meta.RuntimeID != md.RuntimeID {
			return fmt.Errorf("%w: the Orca runtime changed while the request was in flight", ErrOrcaUnavailable)
		}
		if resp.OK == nil || !*resp.OK {
			oe := &OrcaError{Method: method, Code: "runtime_error", Message: "request failed"}
			if resp.Error != nil {
				oe.Code, oe.Message = resp.Error.Code, resp.Error.Message
			}
			return oe
		}
		if out == nil || len(resp.Result) == 0 {
			return nil
		}
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("orca %s: unreadable result: %v", method, err)
		}
		return nil
	}
}

func (c *OrcaClient) ctxErr(ctx context.Context, method string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("orca %s timed out: %w", method, ctx.Err())
	}
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: Orca closed the connection before responding", ErrOrcaUnavailable)
	}
	return fmt.Errorf("orca %s: %w", method, err)
}

func readBoundedLine(r *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
		if len(out) > max {
			return nil, errors.New("response frame too large")
		}
		if !isPrefix {
			return out, nil
		}
	}
}

// OrcaBackend drives Orca's built-in browser: one Orca tab per (profile, slot), created on first use and reused
// while it lives, so the user sees and can take over every agent's tab in Orca's own browser pane (2FA, human
// checks). Profiles isolate cookies: a Credential's ProfileID names an Orca browser profile by id or label (an
// isolated profile with that label is created when none exists).
type OrcaBackend struct {
	Client *OrcaClient

	mu       sync.Mutex
	slots    map[string]*orcaSlot
	profiles map[string]string // ProfileID as given -> Orca profile id
}

type orcaSlot struct {
	pageID  string
	extra   map[string]bool
	profile string // resolved Orca profile id ("" default)
}

var _ BrowserBackend = (*OrcaBackend)(nil)

// NewOrcaBackend drives the Orca client reaches.
func NewOrcaBackend(client *OrcaClient) *OrcaBackend {
	if client == nil {
		client = NewOrcaClient("")
	}
	return &OrcaBackend{Client: client, slots: map[string]*orcaSlot{}, profiles: map[string]string{}}
}

// NewOrcaDriver is a Driver for the local Orca's browser (machine OrcaMachineID, backend OrcaBackendName).
func NewOrcaDriver(userDataPath string) *BackendDriver {
	return &BackendDriver{Backend: NewOrcaBackend(NewOrcaClient(userDataPath)), MachineID: OrcaMachineID,
		MachineName: "Orca 浏览器（本机）"}
}

// Name is OrcaBackendName.
func (b *OrcaBackend) Name() string { return OrcaBackendName }

// Health checks the runtime answers browser calls.
func (b *OrcaBackend) Health(ctx context.Context) error {
	return b.Client.Call(ctx, "browser.profileList", map[string]any{}, nil)
}

func slotKey(slot, profile string) string { return profile + "\x00" + slot }

// resolveProfile maps a Credential's ProfileID to an Orca profile id: "" and "default" are the default profile; an
// existing profile's id or label is used as is; any other name gets a new isolated profile with it as label.
func (b *OrcaBackend) resolveProfile(ctx context.Context, want string) (string, error) {
	want = strings.TrimSpace(want)
	if want == "" || strings.EqualFold(want, "default") {
		return "", nil
	}
	b.mu.Lock()
	id, ok := b.profiles[want]
	b.mu.Unlock()
	if ok {
		return id, nil
	}
	var list struct {
		Profiles []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		} `json:"profiles"`
	}
	if err := b.Client.Call(ctx, "browser.profileList", map[string]any{}, &list); err != nil {
		return "", err
	}
	for _, p := range list.Profiles {
		if p.ID == want {
			id = p.ID
			break
		}
	}
	if id == "" {
		for _, p := range list.Profiles {
			if p.Label == want {
				id = p.ID
				break
			}
		}
	}
	if id == "" {
		var created struct {
			Profile *struct {
				ID string `json:"id"`
			} `json:"profile"`
		}
		if err := b.Client.Call(ctx, "browser.profileCreate", map[string]any{"label": want, "scope": "isolated"}, &created); err != nil {
			return "", err
		}
		if created.Profile == nil || created.Profile.ID == "" {
			return "", fmt.Errorf("orca browser.profileCreate: no profile created for %q", want)
		}
		id = created.Profile.ID
	}
	if id == "default" {
		id = ""
	}
	b.mu.Lock()
	b.profiles[want] = id
	b.mu.Unlock()
	return id, nil
}

func (b *OrcaBackend) createTab(ctx context.Context, profile string) (string, error) {
	params := map[string]any{"url": "about:blank"}
	if profile != "" {
		params["profileId"] = profile
	}
	var res struct {
		BrowserPageID string `json:"browserPageId"`
	}
	if err := b.Client.Call(ctx, "browser.tabCreate", params, &res); err != nil {
		return "", err
	}
	if res.BrowserPageID == "" {
		return "", errors.New("orca browser.tabCreate: no page id")
	}
	return res.BrowserPageID, nil
}

func (b *OrcaBackend) tabAlive(ctx context.Context, pageID string) (bool, error) {
	err := b.Client.Call(ctx, "browser.tabShow", map[string]any{"page": pageID}, nil)
	if err == nil {
		return true, nil
	}
	if IsOrcaCode(err, "browser_tab_not_found") {
		return false, nil
	}
	return false, err
}

// OpenSlot reuses slot's live tab or opens a new one in the profile.
func (b *OrcaBackend) OpenSlot(ctx context.Context, slot, profileID string) (SlotSession, error) {
	profile, err := b.resolveProfile(ctx, profileID)
	if err != nil {
		return nil, err
	}
	key := slotKey(slot, profile)
	b.mu.Lock()
	st := b.slots[key]
	b.mu.Unlock()
	if st != nil && st.pageID != "" {
		alive, err := b.tabAlive(ctx, st.pageID)
		if err != nil {
			return nil, err
		}
		if !alive {
			st = nil
		}
	}
	if st == nil {
		id, err := b.createTab(ctx, profile)
		if err != nil {
			return nil, err
		}
		st = &orcaSlot{pageID: id, extra: map[string]bool{}, profile: profile}
		b.mu.Lock()
		b.slots[key] = st
		b.mu.Unlock()
	}
	return &orcaSession{b: b, key: key, slot: st}, nil
}

// CloseSlot closes the slot's tabs (main and extra) in pure Go: the idle reaper's path (#81).
func (b *OrcaBackend) CloseSlot(ctx context.Context, slot, profileID string) error {
	profile, err := b.resolveProfile(ctx, profileID)
	if err != nil {
		return err
	}
	return b.closeKey(ctx, slotKey(slot, profile))
}

func (b *OrcaBackend) closeKey(ctx context.Context, key string) error {
	b.mu.Lock()
	st := b.slots[key]
	delete(b.slots, key)
	b.mu.Unlock()
	if st == nil {
		return nil
	}
	var errs []error
	var remaining []string
	pages := []string{st.pageID}
	for id := range st.extra {
		pages = append(pages, id)
	}
	for _, id := range pages {
		if id == "" {
			continue
		}
		if err := b.Client.Call(ctx, "browser.tabClose", map[string]any{"page": id}, nil); err != nil &&
			!IsOrcaCode(err, "browser_tab_not_found") {
			errs = append(errs, err)
			remaining = append(remaining, id)
		}
	}
	if len(remaining) != 0 {
		// Keep the remote IDs that did not close, so a retry cannot mistake a leaked tab for an absent slot.
		b.mu.Lock()
		defer b.mu.Unlock()
		cur := b.slots[key]
		if cur == nil {
			st.pageID = remaining[0]
			clear(st.extra)
			cur = st
			b.slots[key] = cur
		}
		if cur.extra == nil {
			cur.extra = map[string]bool{}
		}
		for _, id := range remaining {
			if id != cur.pageID {
				cur.extra[id] = true
			}
		}
	}
	return errors.Join(errs...)
}

// TabCount is how many slots hold a tab (tests and diagnostics).
func (b *OrcaBackend) TabCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.slots)
}

type orcaSession struct {
	b      *OrcaBackend
	key    string
	slot   *orcaSlot
	mu     sync.Mutex
	closed bool
}

func (s *orcaSession) Page(context.Context) (PageSession, error) {
	return &OrcaPage{c: s.b.Client, id: s.slot.pageID}, nil
}

func (s *orcaSession) NewPage(ctx context.Context) (PageSession, error) {
	id, err := s.b.createTab(ctx, s.slot.profile)
	if err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	s.slot.extra[id] = true
	s.b.mu.Unlock()
	return &OrcaPage{c: s.b.Client, id: id, onClose: func() {
		s.b.mu.Lock()
		delete(s.slot.extra, id)
		s.b.mu.Unlock()
	}}, nil
}

func (s *orcaSession) Finish(ctx context.Context, keep bool) error {
	if keep {
		return nil
	}
	if err := s.b.closeKey(ctx, s.key); err != nil {
		return err
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *orcaSession) IsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// OrcaPage is one Orca browser tab (its browserPageId).
type OrcaPage struct {
	c       *OrcaClient
	id      string
	onClose func()
}

var _ PageSession = (*OrcaPage)(nil)

// ID is the tab's browserPageId.
func (p *OrcaPage) ID() string { return p.id }

func (p *OrcaPage) call(ctx context.Context, method string, params map[string]any, out any) error {
	params["page"] = p.id
	return p.c.Call(ctx, method, params, out)
}

// Goto navigates and waits for Orca's own load settle.
func (p *OrcaPage) Goto(ctx context.Context, url string) error {
	return p.call(ctx, "browser.goto", map[string]any{"url": url}, nil)
}

// WaitForLoadState polls document.readyState (Orca's browser.wait {load} has no "load" vs "networkidle" contract).
func (p *OrcaPage) WaitForLoadState(ctx context.Context, state string, timeout time.Duration) error {
	_, err := pollEvaluate(ctx, p, loadStateJS(state), timeout, defaultPagePolling, "load state "+state)
	return err
}

func (p *OrcaPage) tab(ctx context.Context) (url, title string, err error) {
	var res struct {
		Tab struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"tab"`
	}
	if err := p.call(ctx, "browser.tabShow", map[string]any{}, &res); err != nil {
		return "", "", err
	}
	return res.Tab.URL, res.Tab.Title, nil
}

// URL is the tab's address.
func (p *OrcaPage) URL(ctx context.Context) (string, error) {
	u, _, err := p.tab(ctx)
	return u, err
}

// Title is the tab's title.
func (p *OrcaPage) Title(ctx context.Context) (string, error) {
	_, t, err := p.tab(ctx)
	return t, err
}

// OrcaEvalExpression wraps expr so browser.eval always answers a JSON object: Orca serializes a primitive result
// without JSON quotes ("str" comes back as str, undefined as ""), which makes a string indistinguishable from a
// number or an object. Wrapped, every value — primitives, undefined (as null) and awaited Promises — comes back as
// {"__pac_ok":true,"v":<value>}.
func OrcaEvalExpression(expr string) string {
	e := strings.TrimRight(strings.TrimSpace(expr), "; \t\r\n")
	return "(async () => { const __v = await (\n" + e + "\n); return { __pac_ok: true, v: __v === undefined ? null : __v }; })()"
}

// Evaluate runs expr in the tab and answers the JSON of its (awaited) value.
func (p *OrcaPage) Evaluate(ctx context.Context, expr string) (json.RawMessage, error) {
	var res struct {
		Result string `json:"result"`
	}
	if err := p.call(ctx, "browser.eval", map[string]any{"expression": OrcaEvalExpression(expr)}, &res); err != nil {
		return nil, err
	}
	var wrapped struct {
		OK bool            `json:"__pac_ok"`
		V  json.RawMessage `json:"v"`
	}
	if err := json.Unmarshal([]byte(res.Result), &wrapped); err != nil || !wrapped.OK {
		return nil, fmt.Errorf("orca browser.eval: unexpected result %.120q", res.Result)
	}
	if len(wrapped.V) == 0 {
		return json.RawMessage("null"), nil
	}
	return wrapped.V, nil
}

// WaitForFunction polls expr until it is truthy and answers that value.
func (p *OrcaPage) WaitForFunction(ctx context.Context, expr string, timeout, polling time.Duration) (json.RawMessage, error) {
	return pollEvaluate(ctx, p, expr, timeout, polling, "function")
}

// WaitForSelector polls until selector reaches state (visible by default).
func (p *OrcaPage) WaitForSelector(ctx context.Context, selector, state string, timeout time.Duration) error {
	_, err := pollEvaluate(ctx, p, selectorStateJS(selector, state), timeout, defaultPagePolling,
		fmt.Sprintf("selector %q to be %s", StripLocatorPrefix(selector), normalizeSelectorState(state)))
	return err
}

// Click waits for selector to be visible, then clicks it with Orca's real input events.
func (p *OrcaPage) Click(ctx context.Context, selector string, timeout time.Duration) error {
	if err := p.WaitForSelector(ctx, selector, "visible", timeout); err != nil {
		return err
	}
	return p.call(ctx, "browser.click", map[string]any{"element": StripLocatorPrefix(selector)}, nil)
}

// Fill replaces the field's value; a rich editor Orca's fill refuses (contenteditable composers) is focused,
// selected and typed into instead.
func (p *OrcaPage) Fill(ctx context.Context, selector, value string, timeout time.Duration) error {
	if err := p.WaitForSelector(ctx, selector, "attached", timeout); err != nil {
		return err
	}
	sel := StripLocatorPrefix(selector)
	err := p.call(ctx, "browser.fill", map[string]any{"element": sel, "value": value}, nil)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if ferr := p.call(ctx, "browser.focus", map[string]any{"element": sel}, nil); ferr != nil {
		return err
	}
	s, _ := json.Marshal(sel)
	if _, serr := p.Evaluate(ctx, fmt.Sprintf(`(() => { const el = document.querySelector(%s); if (!el) return false;
  el.focus(); if ("select" in el && typeof el.select === "function") { el.select(); return true; }
  const r = document.createRange(); r.selectNodeContents(el); const s = getSelection(); s.removeAllRanges(); s.addRange(r); return true; })()`, s)); serr != nil {
		return err
	}
	if value == "" {
		return p.KeyboardPress(ctx, "Backspace")
	}
	return p.KeyboardInsertText(ctx, value)
}

// Press focuses selector and presses key.
func (p *OrcaPage) Press(ctx context.Context, selector, key string, timeout time.Duration) error {
	if err := p.WaitForSelector(ctx, selector, "attached", timeout); err != nil {
		return err
	}
	if err := p.call(ctx, "browser.focus", map[string]any{"element": StripLocatorPrefix(selector)}, nil); err != nil {
		return err
	}
	return p.KeyboardPress(ctx, key)
}

// KeyboardPress presses key in the focused element.
func (p *OrcaPage) KeyboardPress(ctx context.Context, key string) error {
	return p.call(ctx, "browser.keypress", map[string]any{"key": key}, nil)
}

// KeyboardInsertText inserts text as if typed (one input event).
func (p *OrcaPage) KeyboardInsertText(ctx context.Context, text string) error {
	return p.call(ctx, "browser.keyboardInsertText", map[string]any{"text": text}, nil)
}

// BringToFront switches Orca's browser pane to this tab and focuses it (2FA / human check recovery).
func (p *OrcaPage) BringToFront(ctx context.Context) error {
	return p.call(ctx, "browser.tabSwitch", map[string]any{"focus": true}, nil)
}

// Close closes the tab.
func (p *OrcaPage) Close(ctx context.Context) error {
	err := p.call(ctx, "browser.tabClose", map[string]any{}, nil)
	if (err == nil || IsOrcaCode(err, "browser_tab_not_found")) && p.onClose != nil {
		p.onClose()
	}
	if IsOrcaCode(err, "browser_tab_not_found") {
		return nil
	}
	return err
}
