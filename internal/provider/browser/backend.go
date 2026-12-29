package browser

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// BrowserBackend is the smallest surface a browser needs to drive Ensemble's site scripts natively (without a
// browser-specific script runner such as ego-browser): a health check and slot-scoped tab sessions. A slot is the
// same isolated "task space" Adapter already names per account (pac-gemini, pac-gemini-<hash>, …).
//
// Implementations: OrcaBackend (Orca's built-in browser over its local runtime socket); tests use in-memory fakes.
type BrowserBackend interface {
	// Name is the backend's name, the value a Credential's Backend routes on (e.g. "orca-browser").
	Name() string
	// Health answers nil when the browser can take work now.
	Health(ctx context.Context) error
	// OpenSlot opens (or reuses) slot's tab in profileID ("" for the browser's default profile).
	OpenSlot(ctx context.Context, slot, profileID string) (SlotSession, error)
	// CloseSlot closes every tab slot owns without touching the profile's cookies or storage. Closing a slot that
	// has no tab is not an error.
	CloseSlot(ctx context.Context, slot, profileID string) error
}

// SlotSession is one script's view of a slot: its main page, extra pages it opens, and how it ends.
type SlotSession interface {
	// Page is the slot's main tab.
	Page(ctx context.Context) (PageSession, error)
	// NewPage opens an extra tab in the slot's profile (closed with the slot unless closed earlier).
	NewPage(ctx context.Context) (PageSession, error)
	// Finish ends the session; keep=false closes the slot's tabs (task.finish({keep: []})).
	Finish(ctx context.Context, keep bool) error
	// IsClosed reports whether Finish closed the slot's tabs.
	IsClosed() bool
}

// PageSession covers the 13 page primitives Ensemble's site scripts use (goto, waitForLoadState, url, title,
// evaluate, waitForFunction, waitForSelector, click, fill, press, keyboard.press, keyboard.insertText, bringToFront)
// plus Close for pages a script opened itself. Selectors may carry ego's "loc=css:" prefix; implementations strip it
// with StripLocatorPrefix. Evaluate's expr is a JavaScript expression (possibly a Promise) evaluated in the page; it
// answers the JSON of the awaited value (null for undefined).
type PageSession interface {
	Goto(ctx context.Context, url string) error
	WaitForLoadState(ctx context.Context, state string, timeout time.Duration) error
	URL(ctx context.Context) (string, error)
	Title(ctx context.Context) (string, error)
	Evaluate(ctx context.Context, expr string) (json.RawMessage, error)
	WaitForFunction(ctx context.Context, expr string, timeout, polling time.Duration) (json.RawMessage, error)
	WaitForSelector(ctx context.Context, selector, state string, timeout time.Duration) error
	Click(ctx context.Context, selector string, timeout time.Duration) error
	Fill(ctx context.Context, selector, value string, timeout time.Duration) error
	Press(ctx context.Context, selector, key string, timeout time.Duration) error
	KeyboardPress(ctx context.Context, key string) error
	KeyboardInsertText(ctx context.Context, text string) error
	BringToFront(ctx context.Context) error
	Close(ctx context.Context) error
}

// StripLocatorPrefix removes ego lite's locator prefix ("loc=css:" or Playwright's "css=") from a selector so a
// backend that takes plain CSS selectors gets one.
func StripLocatorPrefix(sel string) string {
	s := strings.TrimSpace(sel)
	for _, p := range []string{"loc=css:", "css="} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			return strings.TrimSpace(rest)
		}
	}
	return s
}

// Defaults Playwright uses (and ego lite mirrors) when a script names no timeout.
const (
	defaultPageTimeout = 30 * time.Second
	defaultPagePolling = 100 * time.Millisecond
)

// pollEvaluate evaluates expr until it answers a truthy JSON value (anything but null, false, 0, "" or NaN), the
// timeout passes (an error naming it) or ctx ends.
func pollEvaluate(ctx context.Context, p PageSession, expr string, timeout, polling time.Duration, what string) (json.RawMessage, error) {
	if timeout <= 0 {
		timeout = defaultPageTimeout
	}
	if polling <= 0 {
		polling = defaultPagePolling
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		v, err := p.Evaluate(ctx, expr)
		if err == nil && truthyJSON(v) {
			return v, nil
		}
		if err != nil {
			lastErr = err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !time.Now().Before(deadline) {
			if lastErr != nil {
				return nil, fmt.Errorf("Timeout %dms exceeded waiting for %s: %v", timeout.Milliseconds(), what, lastErr)
			}
			return nil, fmt.Errorf("Timeout %dms exceeded waiting for %s", timeout.Milliseconds(), what)
		}
		t := time.NewTimer(min(polling, time.Until(deadline)+time.Millisecond))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

func truthyJSON(v json.RawMessage) bool {
	switch s := strings.TrimSpace(string(v)); s {
	case "", "null", "false", "0", "-0", `""`:
		return false
	default:
		return true
	}
}

// selectorStateJS is the expression that is truthy when sel is in state (visible, attached, hidden, detached).
func selectorStateJS(sel, state string) string {
	s, _ := json.Marshal(StripLocatorPrefix(sel))
	st, _ := json.Marshal(normalizeSelectorState(state))
	return fmt.Sprintf(`(() => {
  const el = document.querySelector(%s);
  const st = %s;
  const vis = !!el && (() => {
    const cs = getComputedStyle(el);
    if (cs.visibility === "hidden" || cs.display === "none") return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  })();
  if (st === "attached") return !!el;
  if (st === "detached") return !el;
  if (st === "hidden") return !vis;
  return vis;
})()`, s, st)
}

func normalizeSelectorState(state string) string {
	switch s := strings.ToLower(strings.TrimSpace(state)); s {
	case "attached", "detached", "hidden":
		return s
	default:
		return "visible"
	}
}

// loadStateJS is the expression that is truthy once document.readyState reached state.
func loadStateJS(state string) string {
	if strings.EqualFold(strings.TrimSpace(state), "domcontentloaded") {
		return `document.readyState !== "loading"`
	}
	return `document.readyState === "complete"`
}

// BackendDriver adapts a BrowserBackend to Driver, so every existing site script runs unchanged on it:
//
//   - closeIdleTabScript (the idle tab reaper, #81) is answered in pure Go with Backend.CloseSlot: no subprocess.
//   - Any other script runs in an unprivileged `node` interpreter (Node's permission model on when available, an
//     empty environment, no inherited secrets) whose `page` and `task` objects are thin proxies: each call crosses a
//     loopback pipe that only accepts the run's one-time token, and Go performs it on the BrowserBackend. The
//     backend's own credentials (Orca's runtime token) never reach the interpreter.
type BackendDriver struct {
	Backend BrowserBackend
	// MachineID and MachineName are how Machines lists this browser ("orca-local", "Orca 浏览器（本机）").
	MachineID   string
	MachineName string
	// NodeBin is the interpreter (default "node").
	NodeBin string

	permMu    sync.Mutex
	permProbe chan struct{} // closed when the probe now running ends; nil when none runs
	permKnown bool          // permArgs is settled; a probe that was cut short settles nothing
	permArgs  []string
}

var _ Driver = (*BackendDriver)(nil)

// Name is the backend's name.
func (d *BackendDriver) Name() string { return d.Backend.Name() }

func (d *BackendDriver) machineID() string {
	if s := strings.TrimSpace(d.MachineID); s != "" {
		return s
	}
	return "local-" + d.Backend.Name()
}

func (d *BackendDriver) nodeBin() string {
	if s := strings.TrimSpace(d.NodeBin); s != "" {
		return s
	}
	return "node"
}

// Machines lists the one local browser this driver reaches, ready when the backend answers its health check.
func (d *BackendDriver) Machines(ctx context.Context) ([]Machine, error) {
	hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ok := d.Backend.Health(hctx) == nil
	name := d.MachineName
	if strings.TrimSpace(name) == "" {
		name = d.Backend.Name()
	}
	return []Machine{{MachineID: d.machineID(), Name: name, Backend: d.Backend.Name(), Online: ok, Ready: ok}}, nil
}

// Run runs one site script on the backend (see BackendDriver).
func (d *BackendDriver) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	slot := strings.TrimSpace(req.Slot)
	if slot == "" {
		slot = "pac-default"
	}
	profile := strings.TrimSpace(req.ProfileID)
	timeout := 45 * time.Second
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if strings.TrimSpace(req.Script) == strings.TrimSpace(closeIdleTabScript) {
		if err := d.Backend.CloseSlot(rctx, slot, profile); err != nil {
			return RunResult{Backend: d.Name(), Error: err.Error()}, nil
		}
		return RunResult{Backend: d.Name(), Output: `{"value":{"tabClosed":true}}`}, nil
	}
	return d.runNode(rctx, slot, profile, req.Script)
}

func (d *BackendDriver) runNode(ctx context.Context, slot, profile, body string) (RunResult, error) {
	sess, err := d.Backend.OpenSlot(ctx, slot, profile)
	if err != nil {
		return RunResult{}, fmt.Errorf("%s: open slot %s: %w", d.Name(), slot, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return RunResult{}, fmt.Errorf("%s: bridge listen: %w", d.Name(), err)
	}
	defer ln.Close()
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return RunResult{}, err
	}
	token := hex.EncodeToString(tok)
	port := ln.Addr().(*net.TCPAddr).Port
	bridge := &scriptBridge{sess: sess, pages: map[string]PageSession{}}
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		bridge.serve(ctx, ln, token)
	}()

	buf := newHeadTailBuffer(maxDriverOutputBytes)
	perm, runErr := d.permissionArgs(ctx)
	if runErr == nil {
		cmd := exec.CommandContext(ctx, d.nodeBin(), append(perm, "-")...)
		cmd.Stdin = strings.NewReader(nodeBridgeScript(port, token, body))
		cmd.Env = minimalNodeEnv()
		cmd.Dir = os.TempDir()
		cmd.Stdout = buf
		cmd.Stderr = buf
		runErr = cmd.Run()
	}
	_ = ln.Close()
	bridge.close()
	<-bridgeDone
	text := buf.String()
	res := parseMarkedResult(d.Name(), text, runErr, "node gave no result")
	if ctx.Err() != nil && res.Error != "" && !strings.Contains(strings.ToLower(res.Error), "timeout") {
		res.Error = "timed out: " + res.Error
	}
	return res, nil
}

// permissionCandidates are the ways to turn Node's permission model on, the first one the interpreter accepts wins:
// --permission is Node 22.13/23.5 and later, --experimental-permission Node 20. From Node 25 the model blocks the
// network too, the loopback bridge included, unless --allow-net is given; earlier versions refuse that option.
// The model does not check the files node:sqlite opens, so --no-experimental-sqlite takes that module away. A Node that
// refuses the option (one without the module) keeps the rest.
var permissionCandidates = [][]string{
	{"--permission", "--allow-net", "--no-experimental-sqlite"},
	{"--permission", "--allow-net"},
	{"--permission", "--no-experimental-sqlite"},
	{"--permission"},
	{"--experimental-permission", "--no-experimental-sqlite"},
	{"--experimental-permission"},
}

// nodeBadOption is Node's exit code for a command line it refuses ("Invalid Argument": an unknown option).
const nodeBadOption = 9

// permissionArgs are the arguments that start this interpreter with Node's permission model on, nil when it has none
// (it refused every candidate). With it on the script can open no file through Node's own modules (V8's trace
// flags, set at run time, can still write some), spawn no process and start no worker; it may still connect to the
// loopback bridge.
//
// --allow-net cannot be limited to the bridge: it is a plain switch, and Node accepts --allow-net=127.0.0.1 but
// ignores the value. nodeBridgeScript narrows it instead, by dropping the permission once the bridge is connected.
//
// Only an answer from the interpreter is remembered. A probe that ended any other way (the request was cancelled,
// a timeout, node missing or killed) says nothing about the options, so it is an error: the script does not run
// without the sandbox because of it, and the next request asks again.
func (d *BackendDriver) permissionArgs(ctx context.Context) ([]string, error) {
	for {
		d.permMu.Lock()
		if d.permKnown {
			defer d.permMu.Unlock()
			return append([]string(nil), d.permArgs...), nil
		}
		running := d.permProbe
		if running == nil {
			break
		}
		d.permMu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return nil, fmt.Errorf("node permission check: %w", ctx.Err())
		}
	}
	done := make(chan struct{})
	d.permProbe = done
	d.permMu.Unlock()

	args, err := d.probePermissionArgs(ctx)

	d.permMu.Lock()
	defer d.permMu.Unlock()
	d.permProbe = nil
	close(done)
	if err != nil {
		return nil, err
	}
	d.permArgs, d.permKnown = args, true
	return append([]string(nil), args...), nil
}

func (d *BackendDriver) probePermissionArgs(ctx context.Context) ([]string, error) {
	for _, args := range permissionCandidates {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c := exec.CommandContext(pctx, d.nodeBin(), append(append([]string(nil), args...), "-e", "0")...)
		c.Env = minimalNodeEnv()
		c.Dir = os.TempDir() // as the script runs: a version manager's node may differ by directory
		stderr := newHeadTailBuffer(1 << 10)
		c.Stderr = stderr
		c.WaitDelay = time.Second
		err := c.Run()
		perr := pctx.Err()
		cancel()
		if err == nil || errors.Is(err, exec.ErrWaitDelay) { // ErrWaitDelay: node exited 0, something else holds stderr
			return args, nil
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == nodeBadOption {
			continue
		}
		if perr != nil {
			return nil, fmt.Errorf("node permission check: %w", perr)
		}
		if said := strings.TrimSpace(stderr.String()); said != "" {
			return nil, fmt.Errorf("node permission check: %w: %s", err, said)
		}
		return nil, fmt.Errorf("node permission check: %w", err)
	}
	return nil, nil
}

// minimalNodeEnv is the interpreter's whole environment: where to find its own libraries, nothing else (no
// tokens, no proxies, no NODE_OPTIONS preloading code).
func minimalNodeEnv() []string {
	env := []string{"NODE_OPTIONS=", "NODE_NO_WARNINGS=1"}
	for _, k := range []string{"PATH", "SYSTEMROOT", "TMPDIR", "TEMP", "TMP"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// parseMarkedResult reads a wrapped script's result line (egoResultMark + JSON) from its output, as LocalEgoDriver
// does, into the {"value","error","url","title","console"} answer Adapter reads.
func parseMarkedResult(backend, text string, runErr error, noResult string) RunResult {
	i := strings.LastIndex(text, egoResultMark)
	if i < 0 {
		msg := strings.TrimSpace(text)
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		if msg == "" {
			msg = noResult
		}
		return RunResult{Backend: backend, Output: text, Error: msg}
	}
	line, _, _ := strings.Cut(text[i+len(egoResultMark):], "\n")
	var result map[string]any
	if err := json.Unmarshal([]byte(line), &result); err != nil {
		return RunResult{Backend: backend, Output: text, Error: backend + " result unreadable"}
	}
	if console := strings.TrimSpace(text[:i]); console != "" {
		result["console"] = console
	}
	raw, _ := json.Marshal(result)
	res := RunResult{Backend: backend, Output: string(raw)}
	if e, _ := result["error"].(string); strings.TrimSpace(e) != "" {
		res.Error = strings.TrimSpace(e)
	}
	return res
}

// scriptBridge serves the node interpreter's page/task calls on one SlotSession.
type scriptBridge struct {
	sess SlotSession

	mu     sync.Mutex
	pages  map[string]PageSession
	next   int
	conn   net.Conn
	closed bool
}

type bridgeRequest struct {
	ID   int64           `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args"`
}

type bridgeResponse struct {
	ID     int64           `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

type bridgeArgs struct {
	Page     string  `json:"page"`
	URL      string  `json:"url"`
	State    string  `json:"state"`
	Expr     string  `json:"expr"`
	Selector string  `json:"selector"`
	Value    string  `json:"value"`
	Key      string  `json:"key"`
	Text     string  `json:"text"`
	Keep     bool    `json:"keep"`
	Timeout  float64 `json:"timeout"`
	Polling  float64 `json:"polling"`
}

func ms(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }

func (b *scriptBridge) close() {
	b.mu.Lock()
	b.closed = true
	c := b.conn
	b.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

// serve accepts connections on ln until one presents token as its first line, then answers that one connection's
// requests (concurrently: a script may wait on two things at once) until it closes. The listener closes as soon as
// the token is accepted, so no other process can join the run.
func (b *scriptBridge) serve(ctx context.Context, ln net.Listener, token string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		r := bufio.NewReaderSize(c, 64<<10)
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := r.ReadBytes('\n')
		var hello struct {
			Token string `json:"token"`
		}
		if err != nil || json.Unmarshal(line, &hello) != nil ||
			subtle.ConstantTimeCompare([]byte(hello.Token), []byte(token)) != 1 {
			_ = c.Close()
			continue
		}
		_ = ln.Close()
		_ = c.SetReadDeadline(time.Time{})
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			_ = c.Close()
			return
		}
		b.conn = c
		b.mu.Unlock()
		b.handle(ctx, c, r)
		return
	}
}

func (b *scriptBridge) handle(ctx context.Context, c net.Conn, r *bufio.Reader) {
	var wmu sync.Mutex
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		_ = c.Close()
	}()
	for {
		line, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var req bridgeRequest
			if jerr := json.Unmarshal(line, &req); jerr == nil {
				wg.Add(1)
				go func() {
					defer wg.Done()
					resp := b.do(ctx, req)
					out, _ := json.Marshal(resp)
					wmu.Lock()
					_, _ = c.Write(append(out, '\n'))
					wmu.Unlock()
				}()
			}
		}
		if err != nil {
			return
		}
	}
}

func (b *scriptBridge) page(ctx context.Context, id string) (PageSession, error) {
	if id == "" || id == "main" {
		b.mu.Lock()
		p := b.pages["main"]
		b.mu.Unlock()
		if p != nil {
			return p, nil
		}
		p, err := b.sess.Page(ctx)
		if err != nil {
			return nil, err
		}
		b.mu.Lock()
		b.pages["main"] = p
		b.mu.Unlock()
		return p, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.pages[id]
	if p == nil {
		return nil, fmt.Errorf("page %s is closed", id)
	}
	return p, nil
}

func (b *scriptBridge) do(ctx context.Context, req bridgeRequest) bridgeResponse {
	var a bridgeArgs
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return bridgeResponse{ID: req.ID, Error: "bad arguments: " + err.Error()}
		}
	}
	res, err := b.dispatch(ctx, req.Op, a)
	if err != nil {
		return bridgeResponse{ID: req.ID, Error: err.Error()}
	}
	if res == nil {
		res = json.RawMessage("null")
	}
	return bridgeResponse{ID: req.ID, OK: true, Result: res}
}

func jsonString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func (b *scriptBridge) dispatch(ctx context.Context, op string, a bridgeArgs) (json.RawMessage, error) {
	switch op {
	case "newPage":
		p, err := b.sess.NewPage(ctx)
		if err != nil {
			return nil, err
		}
		b.mu.Lock()
		b.next++
		id := fmt.Sprintf("p%d", b.next)
		b.pages[id] = p
		b.mu.Unlock()
		return jsonString(id), nil
	case "finish":
		return nil, b.sess.Finish(ctx, a.Keep)
	}
	p, err := b.page(ctx, a.Page)
	if err != nil {
		return nil, err
	}
	switch op {
	case "goto":
		return nil, p.Goto(ctx, a.URL)
	case "waitForLoadState":
		return nil, p.WaitForLoadState(ctx, a.State, ms(a.Timeout))
	case "url":
		u, err := p.URL(ctx)
		return jsonString(u), err
	case "title":
		t, err := p.Title(ctx)
		return jsonString(t), err
	case "evaluate":
		return p.Evaluate(ctx, a.Expr)
	case "waitForFunction":
		return p.WaitForFunction(ctx, a.Expr, ms(a.Timeout), ms(a.Polling))
	case "waitForSelector":
		return nil, p.WaitForSelector(ctx, a.Selector, a.State, ms(a.Timeout))
	case "click":
		return nil, p.Click(ctx, a.Selector, ms(a.Timeout))
	case "fill":
		return nil, p.Fill(ctx, a.Selector, a.Value, ms(a.Timeout))
	case "press":
		return nil, p.Press(ctx, a.Selector, a.Key, ms(a.Timeout))
	case "keyboardPress":
		return nil, p.KeyboardPress(ctx, a.Key)
	case "keyboardInsertText":
		return nil, p.KeyboardInsertText(ctx, a.Text)
	case "bringToFront":
		return nil, p.BringToFront(ctx)
	case "close":
		if a.Page == "" || a.Page == "main" {
			return nil, errors.New("the slot's main page closes with task.finish")
		}
		if err := p.Close(ctx); err != nil {
			return nil, err
		}
		b.mu.Lock()
		delete(b.pages, a.Page)
		b.mu.Unlock()
		return nil, nil
	}
	return nil, fmt.Errorf("unknown page operation %q", op)
}

// nodeBridgeScript is the program the interpreter runs: a client for the loopback bridge, Playwright-shaped `page`
// and `task` proxies over it, the site script as the body of an async function, and the result line LocalEgoDriver
// prints (egoResultMark + {"value","error","url","title"}).
func nodeBridgeScript(port int, token, body string) string {
	tok, _ := json.Marshal(token)
	return fmt.Sprintf(`"use strict";
(async () => {
const __net = require("node:net");
const __sock = __net.createConnection({ host: "127.0.0.1", port: %d });
__sock.setEncoding("utf8");
let __buf = "", __seq = 0, __dead = null;
const __pending = new Map();
const __fail = (e) => {
  if (!__dead) __dead = e || new Error("browser bridge closed");
  for (const p of __pending.values()) p.reject(__dead);
  __pending.clear();
};
__sock.on("data", (c) => {
  __buf += c;
  let i;
  while ((i = __buf.indexOf("\n")) >= 0) {
    const l = __buf.slice(0, i);
    __buf = __buf.slice(i + 1);
    if (!l.trim()) continue;
    let m;
    try { m = JSON.parse(l); } catch (e) { continue; }
    const p = __pending.get(m.id);
    if (!p) continue;
    __pending.delete(m.id);
    if (m.ok) p.resolve(m.result); else p.reject(new Error(m.error || "browser error"));
  }
});
__sock.on("error", (e) => __fail(e));
__sock.on("close", () => __fail(null));
await new Promise((res, rej) => { __sock.once("connect", res); __sock.once("error", rej); });
// The bridge is the only connection a site script needs. Where the permission model covers the network (Node 25+) and
// a permission can be dropped (26.3+), give it up now: the open socket stays, new connections and listeners do not.
if (process.permission && typeof process.permission.drop === "function") process.permission.drop("net");
__sock.write(JSON.stringify({ token: %s }) + "\n");
const __call = (op, args) => new Promise((resolve, reject) => {
  if (__dead) return reject(__dead);
  const id = ++__seq;
  __pending.set(id, { resolve, reject });
  __sock.write(JSON.stringify({ id, op, args: args || {} }) + "\n");
});
const __expr = (fn, arg) => typeof fn === "function"
  ? "(" + fn.toString() + ")(" + (arg === undefined ? "" : JSON.stringify(arg)) + ")"
  : String(fn);
const __t = (o) => (o && typeof o.timeout === "number") ? o.timeout : undefined;
const __mkPage = (pid) => ({
  goto: (url, o) => __call("goto", { page: pid, url: String(url), timeout: __t(o) }),
  waitForLoadState: (state, o) => __call("waitForLoadState", { page: pid, state: state || "load", timeout: __t(o) }),
  url: () => __call("url", { page: pid }),
  title: () => __call("title", { page: pid }),
  evaluate: (fn, arg) => __call("evaluate", { page: pid, expr: __expr(fn, arg) }),
  waitForFunction: (fn, arg, o) => __call("waitForFunction", { page: pid, expr: __expr(fn, arg), timeout: __t(o),
    polling: (o && typeof o.polling === "number") ? o.polling : undefined }),
  waitForSelector: (sel, o) => __call("waitForSelector", { page: pid, selector: String(sel), state: o && o.state, timeout: __t(o) }),
  click: (sel, o) => __call("click", { page: pid, selector: String(sel), timeout: __t(o) }),
  fill: (sel, value, o) => __call("fill", { page: pid, selector: String(sel), value: String(value), timeout: __t(o) }),
  press: (sel, key, o) => __call("press", { page: pid, selector: String(sel), key: String(key), timeout: __t(o) }),
  keyboard: {
    press: (key) => __call("keyboardPress", { page: pid, key: String(key) }),
    insertText: (text) => __call("keyboardInsertText", { page: pid, text: String(text) }),
  },
  bringToFront: () => __call("bringToFront", { page: pid }),
  close: () => __call("close", { page: pid }),
});
const page = __mkPage("main");
let __closed = false;
const task = {
  page: () => page,
  newPage: async () => __mkPage(await __call("newPage", {})),
  finish: async (opts) => {
    const keep = opts && Array.isArray(opts.keep) ? opts.keep.length > 0 : Boolean(opts && opts.keep);
    await __call("finish", { keep });
    __closed = !keep;
  },
  __isClosed: () => __closed,
};
const __r = {};
try {
  __r.value = await (async (page, task) => {
%s
  })(page, task) ?? null;
} catch (e) { __r.error = String(e && e.message || e); }
if (!__closed && !__dead) {
  try { __r.url = await page.url(); __r.title = await page.title(); } catch (e) {}
}
process.stdout.write(%q + JSON.stringify(__r) + "\n");
__sock.end();
})().catch((e) => { process.stdout.write(%q + JSON.stringify({ error: String(e && e.message || e) }) + "\n"); process.exit(0); });
`, port, tok, body, egoResultMark, egoResultMark)
}

// MultiDriver routes each run to the Driver of its credential's backend (Credential.Backend: "orca-browser",
// "ego", …), so accounts on Orca's built-in browser and on ego lite live side by side. A run naming no backend goes
// to Default.
type MultiDriver struct {
	drivers map[string]Driver
	order   []string
	// Default is the backend a run without one goes to.
	Default string
}

var _ Driver = (*MultiDriver)(nil)

// NewMultiDriver routes to drivers by their Name(); the first is the default.
func NewMultiDriver(drivers ...Driver) *MultiDriver {
	m := &MultiDriver{drivers: map[string]Driver{}}
	for _, d := range drivers {
		if d == nil {
			continue
		}
		name := d.Name()
		if _, dup := m.drivers[name]; dup {
			continue
		}
		m.drivers[name] = d
		m.order = append(m.order, name)
		if m.Default == "" {
			m.Default = name
		}
	}
	return m
}

// Name is "multi".
func (m *MultiDriver) Name() string { return "multi" }

// Backends are the routed backends' names, the default first.
func (m *MultiDriver) Backends() []string {
	out := append([]string(nil), m.order...)
	sort.SliceStable(out, func(i, j int) bool { return out[i] == m.Default && out[j] != m.Default })
	return out
}

// Driver is the driver backend routes to (nil when none).
func (m *MultiDriver) Driver(backend string) Driver {
	b := strings.TrimSpace(backend)
	if b == "" {
		b = m.Default
	}
	return m.drivers[b]
}

// Machines lists every routed driver's machines; it fails only when every driver does.
func (m *MultiDriver) Machines(ctx context.Context) ([]Machine, error) {
	var out []Machine
	var errs []error
	for _, name := range m.order {
		ms, err := m.drivers[name].Machines(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		out = append(out, ms...)
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// Run runs req on its backend's driver.
func (m *MultiDriver) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	d := m.Driver(req.Backend)
	if d == nil {
		return RunResult{}, fmt.Errorf("browser_unavailable: no %q browser backend on this computer", req.Backend)
	}
	return d.Run(ctx, req)
}
