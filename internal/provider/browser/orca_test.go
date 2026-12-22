//go:build !windows

package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// fakeOrca is an Orca runtime: orca-runtime.json (0600) in a private user data dir and a unix socket answering the
// JSON-lines RPC the way Orca does (auth token, keepalive frames, _meta.runtimeId, error frames), with an in-memory
// browser of profiles and tabs. browser.eval answers like Orca: the value's String() for primitives (no JSON
// quotes), JSON for objects.
type fakeOrca struct {
	t        *testing.T
	dir      string
	sock     string
	token    string
	runtime  string
	ln       net.Listener
	mu       sync.Mutex
	tabs     map[string]*fakeTab
	profiles []map[string]string
	calls    []string
	evals    []string
	seq      int
	// eval computes the page value for an unwrapped expression (nil: fakeEval).
	eval func(tab *fakeTab, inner string) any
}

type fakeTab struct {
	ID, URL, Title, Profile string
	Filled                  map[string]string
	Keys                    []string
	Clicked                 []string
	Focused                 bool
}

func newFakeOrca(t *testing.T) *fakeOrca {
	t.Helper()
	dir, err := os.MkdirTemp("", "orca")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fakeOrca{t: t, dir: dir, sock: filepath.Join(dir, "o.sock"), token: "tok-" + randomID(), runtime: "rt-1",
		tabs: map[string]*fakeTab{}, profiles: []map[string]string{{"id": "default", "label": "Default", "scope": "default"}}}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	f.ln = ln
	t.Cleanup(func() { _ = ln.Close() })
	f.writeRuntime(0o600, f.sock)
	go f.serve()
	return f
}

func (f *fakeOrca) writeRuntime(mode os.FileMode, endpoint string) {
	md := map[string]any{"runtimeId": f.runtime, "pid": 1, "authToken": f.token, "startedAt": 1,
		"transports": []map[string]string{{"kind": "unix", "endpoint": endpoint}, {"kind": "websocket", "endpoint": "ws://127.0.0.1:1"}}}
	b, _ := json.Marshal(md)
	p := filepath.Join(f.dir, OrcaRuntimeFile)
	if err := os.WriteFile(p, b, mode); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeOrca) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.conn(c)
	}
}

func (f *fakeOrca) conn(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		ID        string          `json:"id"`
		AuthToken string          `json:"authToken"`
		Method    string          `json:"method"`
		Params    json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	write := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = c.Write(append(b, '\n'))
	}
	write(map[string]any{"_keepalive": true})
	if req.AuthToken != f.token {
		write(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{"code": "unauthorized", "message": "bad token"}, "_meta": map[string]any{"runtimeId": nil}})
		return
	}
	res, code, msg := f.handle(req.Method, req.Params)
	if code != "" {
		write(map[string]any{"id": req.ID, "ok": false, "error": map[string]string{"code": code, "message": msg}, "_meta": map[string]any{"runtimeId": f.runtime}})
		return
	}
	write(map[string]any{"id": req.ID, "ok": true, "result": res, "_meta": map[string]any{"runtimeId": f.runtime}})
}

func (f *fakeOrca) handle(method string, raw json.RawMessage) (any, string, string) {
	var p map[string]any
	_ = json.Unmarshal(raw, &p)
	str := func(k string) string { s, _ := p[k].(string); return s }
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method)
	if method == "status.get" {
		return map[string]any{"runtimeId": f.runtime}, "", ""
	}
	switch method {
	case "browser.profileList":
		return map[string]any{"profiles": f.profiles}, "", ""
	case "browser.profileCreate":
		f.seq++
		pr := map[string]string{"id": fmt.Sprintf("prof-%d", f.seq), "label": str("label"), "scope": str("scope")}
		f.profiles = append(f.profiles, pr)
		return map[string]any{"profile": pr}, "", ""
	case "browser.tabCreate":
		f.seq++
		id := fmt.Sprintf("page-%d", f.seq)
		prof := str("profileId")
		if prof == "" {
			prof = "default"
		}
		f.tabs[id] = &fakeTab{ID: id, URL: str("url"), Profile: prof, Filled: map[string]string{}}
		return map[string]any{"browserPageId": id}, "", ""
	case "browser.tabList":
		var tabs []any
		for _, t := range f.tabs {
			tabs = append(tabs, map[string]any{"browserPageId": t.ID, "url": t.URL, "title": t.Title, "profileId": t.Profile})
		}
		return map[string]any{"tabs": tabs}, "", ""
	}
	tab := f.tabs[str("page")]
	if tab == nil {
		return nil, "browser_tab_not_found", "Browser page " + str("page") + " was not found"
	}
	switch method {
	case "browser.tabShow":
		return map[string]any{"tab": map[string]any{"browserPageId": tab.ID, "url": tab.URL, "title": tab.Title, "profileId": tab.Profile}}, "", ""
	case "browser.tabClose":
		delete(f.tabs, tab.ID)
		return map[string]any{"closed": true}, "", ""
	case "browser.tabSwitch":
		tab.Focused = true
		return map[string]any{"switched": 0, "browserPageId": tab.ID}, "", ""
	case "browser.goto":
		tab.URL, tab.Title = str("url"), "Title of "+str("url")
		return map[string]any{"url": tab.URL, "title": tab.Title}, "", ""
	case "browser.click":
		tab.Clicked = append(tab.Clicked, str("element"))
		return map[string]any{"clicked": str("element")}, "", ""
	case "browser.fill":
		tab.Filled[str("element")] = str("value")
		return map[string]any{"filled": str("element")}, "", ""
	case "browser.focus":
		return map[string]any{"focused": str("element")}, "", ""
	case "browser.keypress":
		tab.Keys = append(tab.Keys, str("key"))
		return map[string]any{"pressed": str("key")}, "", ""
	case "browser.keyboardInsertText":
		tab.Keys = append(tab.Keys, "text:"+str("text"))
		return map[string]any{"inserted": true}, "", ""
	case "browser.eval":
		expr := str("expression")
		f.evals = append(f.evals, expr)
		inner := expr
		const head, tail = "const __v = await (\n", "\n); return { __pac_ok"
		if i := strings.Index(expr, head); i >= 0 {
			if j := strings.Index(expr[i:], tail); j >= 0 {
				inner = expr[i+len(head) : i+j]
			}
		}
		val := fakeEval(tab, inner)
		if f.eval != nil {
			val = f.eval(tab, inner)
		}
		if strings.Contains(expr, "__pac_ok") {
			val = map[string]any{"__pac_ok": true, "v": val}
		}
		return map[string]any{"result": orcaString(val), "origin": tab.URL}, "", ""
	}
	return nil, "method_not_found", method
}

// orcaString is how Orca's browser.eval serializes a value: primitives bare (no quotes), objects as JSON.
func orcaString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// fakeEval stands in for the page's JavaScript for the expressions Ensemble's generic site scripts send.
func fakeEval(tab *fakeTab, inner string) any {
	switch {
	case strings.Contains(inner, "location.href"):
		return map[string]any{"href": tab.URL, "state": "complete"}
	case strings.Contains(inner, "document.readyState"):
		return true
	case strings.Contains(inner, "querySelector"):
		return true
	case strings.TrimSpace(inner) == `"str"`:
		return "str"
	case strings.TrimSpace(inner) == `41+1`:
		return 42
	}
	return nil
}

func (f *fakeOrca) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

func (f *fakeOrca) tabCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tabs)
}

func TestReadOrcaRuntimeChecksPermissions(t *testing.T) {
	f := newFakeOrca(t)
	md, err := ReadOrcaRuntime(f.dir)
	if err != nil {
		t.Fatalf("0600 runtime refused: %v", err)
	}
	if md.transport.Endpoint != f.sock || md.RuntimeID != "rt-1" {
		t.Fatalf("runtime = %+v", md)
	}
	f.writeRuntime(0o644, f.sock)
	if _, err := ReadOrcaRuntime(f.dir); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("0644 runtime accepted: %v", err)
	}
	f.writeRuntime(0o600, "relative.sock")
	if _, err := ReadOrcaRuntime(f.dir); err == nil {
		t.Fatal("relative socket accepted")
	}
	f.writeRuntime(0o600, filepath.Join(f.dir, OrcaRuntimeFile))
	if _, err := ReadOrcaRuntime(f.dir); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("regular file as socket accepted: %v", err)
	}
	if _, err := ReadOrcaRuntime(filepath.Join(f.dir, "missing")); err == nil {
		t.Fatal("missing runtime accepted")
	}
}

func TestReadOrcaRuntimeDaemonDirAntiPoisoning(t *testing.T) {
	f := newFakeOrca(t)
	base, err := os.MkdirTemp("", "od")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	old := orcaDaemonDirPrefix
	orcaDaemonDirPrefix = filepath.Join(base, ".orca-daemon-")
	t.Cleanup(func() { orcaDaemonDirPrefix = old })
	uid := os.Getuid()

	// Another user's directory name: refused before anything is dialed.
	other := filepath.Join(orcaDaemonDirPrefix+strconv.Itoa(uid+1), "abc", "o.sock")
	f.writeRuntime(0o600, other)
	if _, err := ReadOrcaRuntime(f.dir); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("foreign daemon dir accepted: %v", err)
	}

	own := orcaDaemonDirPrefix + strconv.Itoa(uid)
	hashDir := filepath.Join(own, "0123456789ab")
	if err := os.MkdirAll(hashDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(hashDir, "o.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	f.writeRuntime(0o600, sock)

	if err := os.Chmod(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOrcaRuntime(f.dir); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("0755 daemon dir accepted: %v", err)
	}
	if err := os.Chmod(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(hashDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOrcaRuntime(f.dir); err == nil {
		t.Fatal("world-writable hash dir accepted")
	}
	if err := os.Chmod(hashDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOrcaRuntime(f.dir); err != nil {
		t.Fatalf("private daemon dir refused: %v", err)
	}
	// A symlinked daemon root is refused even when it points at a private directory.
	if err := os.Rename(own, own+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(own+"-real", own); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOrcaRuntime(f.dir); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("symlinked daemon dir accepted: %v", err)
	}
}

func TestOrcaClientCallTokenKeepaliveAndErrors(t *testing.T) {
	f := newFakeOrca(t)
	c := NewOrcaClient(f.dir)
	ctx := context.Background()
	var st struct {
		RuntimeID string `json:"runtimeId"`
	}
	if err := c.Call(ctx, "status.get", nil, &st); err != nil || st.RuntimeID != "rt-1" {
		t.Fatalf("status.get = %+v, %v", st, err)
	}
	err := c.Call(ctx, "browser.tabShow", map[string]any{"page": "nope"}, nil)
	if !IsOrcaCode(err, "browser_tab_not_found") {
		t.Fatalf("missing tab error = %v", err)
	}
	// A token Orca no longer accepts (it rotated on relaunch) is refused by Orca.
	good := f.token
	f.token = "other"
	f.writeRuntime(0o600, f.sock)
	f.token = good
	if err := c.Call(ctx, "status.get", nil, nil); !IsOrcaCode(err, "unauthorized") {
		t.Fatalf("bad token = %v", err)
	}
	// Orca not running: unavailable, classified offline (never as a script failure).
	_ = os.Remove(filepath.Join(f.dir, OrcaRuntimeFile))
	err = c.Call(ctx, "status.get", nil, nil)
	if err == nil || !isBrowserOfflineOrNetworkError(err.Error()) && !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("no runtime = %v", err)
	}
}

func TestOrcaEvaluateWrapsEveryValue(t *testing.T) {
	f := newFakeOrca(t)
	b := NewOrcaBackend(NewOrcaClient(f.dir))
	ctx := context.Background()
	sess, err := b.OpenSlot(ctx, "pac-test", "")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := sess.Page(ctx)
	for _, tc := range []struct{ expr, want string }{
		{`"str"`, `"str"`},
		{`41+1;`, `42`},
		{`undefined`, `null`},
		{`({ href: String(location.href) })`, `{"href":"about:blank","state":"complete"}`},
	} {
		got, err := p.Evaluate(ctx, tc.expr)
		if err != nil || string(got) != tc.want {
			t.Errorf("Evaluate(%s) = %s, %v; want %s", tc.expr, got, err, tc.want)
		}
	}
	for _, e := range f.evals {
		if !strings.HasPrefix(e, "(async () => { const __v = await (") || !strings.Contains(e, "return { __pac_ok: true, v: __v === undefined ? null : __v }; })()") {
			t.Fatalf("expression not wrapped: %q", e)
		}
	}
	// Unwrapped, Orca's answer for a string is ambiguous: proof the wrapper is needed.
	if got := orcaString("42"); got != orcaString(42) {
		t.Fatalf("fake does not model Orca's unquoted primitives: %q", got)
	}
}

func TestOrcaBackendSlotsProfilesAndClose(t *testing.T) {
	f := newFakeOrca(t)
	b := NewOrcaBackend(NewOrcaClient(f.dir))
	ctx := context.Background()
	s1, err := b.OpenSlot(ctx, "pac-gemini", "")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := b.OpenSlot(ctx, "pac-gemini", "")
	if err != nil {
		t.Fatal(err)
	}
	p1, _ := s1.Page(ctx)
	p2, _ := s2.Page(ctx)
	if p1.(*OrcaPage).ID() != p2.(*OrcaPage).ID() || f.count("browser.tabCreate") != 1 {
		t.Fatalf("slot tab not reused: %s vs %s", p1.(*OrcaPage).ID(), p2.(*OrcaPage).ID())
	}
	// The user closed the tab in Orca: the next run opens a new one.
	if err := f.closeTab(p1.(*OrcaPage).ID()); err != nil {
		t.Fatal(err)
	}
	s3, err := b.OpenSlot(ctx, "pac-gemini", "")
	if err != nil {
		t.Fatal(err)
	}
	p3, _ := s3.Page(ctx)
	if p3.(*OrcaPage).ID() == p1.(*OrcaPage).ID() {
		t.Fatal("closed tab reused")
	}
	// A profile label gets one isolated profile, reused afterwards; its tab is separate.
	w1, err := b.OpenSlot(ctx, "pac-gemini", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.OpenSlot(ctx, "pac-gemini", "work"); err != nil {
		t.Fatal(err)
	}
	if f.count("browser.profileCreate") != 1 {
		t.Fatalf("profileCreate called %d times", f.count("browser.profileCreate"))
	}
	wp, _ := w1.Page(ctx)
	f.mu.Lock()
	prof := f.tabs[wp.(*OrcaPage).ID()].Profile
	f.mu.Unlock()
	if prof != "prof-"+strings.TrimPrefix(prof, "prof-") || prof == "default" {
		t.Fatalf("work tab profile = %q", prof)
	}
	// An existing profile id is used as is.
	if _, err := b.OpenSlot(ctx, "pac-muse", prof); err != nil || f.count("browser.profileCreate") != 1 {
		t.Fatalf("existing profile id not reused: %v", err)
	}
	// Extra pages close with the slot; CloseSlot is idempotent.
	np, err := w1.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := np.Goto(ctx, "https://example.test/q"); err != nil {
		t.Fatal(err)
	}
	before := f.tabCount()
	if err := b.CloseSlot(ctx, "pac-gemini", "work"); err != nil {
		t.Fatal(err)
	}
	if f.tabCount() != before-2 {
		t.Fatalf("CloseSlot closed %d tabs, want 2", before-f.tabCount())
	}
	if err := b.CloseSlot(ctx, "pac-gemini", "work"); err != nil {
		t.Fatal(err)
	}
	if err := s3.Finish(ctx, false); err != nil || !s3.IsClosed() {
		t.Fatalf("Finish = %v closed=%v", err, s3.IsClosed())
	}
}

func (f *fakeOrca) closeTab(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tabs[id] == nil {
		return fmt.Errorf("no tab %s", id)
	}
	delete(f.tabs, id)
	return nil
}

func TestOrcaPagePrimitives(t *testing.T) {
	f := newFakeOrca(t)
	b := NewOrcaBackend(NewOrcaClient(f.dir))
	ctx := context.Background()
	sess, _ := b.OpenSlot(ctx, "pac-x", "")
	p, _ := sess.Page(ctx)
	id := p.(*OrcaPage).ID()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.Goto(ctx, "https://example.test/app"))
	must(p.WaitForLoadState(ctx, "domcontentloaded", time.Second))
	u, err := p.URL(ctx)
	must(err)
	title, err := p.Title(ctx)
	must(err)
	if u != "https://example.test/app" || title != "Title of https://example.test/app" {
		t.Fatalf("url/title = %q %q", u, title)
	}
	must(p.WaitForSelector(ctx, "loc=css:#composer", "visible", time.Second))
	must(p.Click(ctx, "loc=css:button.send", time.Second))
	must(p.Fill(ctx, "loc=css:#composer", "hello", time.Second))
	must(p.Press(ctx, "loc=css:#composer", "Enter", time.Second))
	must(p.KeyboardPress(ctx, "Escape"))
	must(p.KeyboardInsertText(ctx, "hi"))
	must(p.BringToFront(ctx))
	v, err := p.WaitForFunction(ctx, `41+1`, time.Second, 10*time.Millisecond)
	if err != nil || string(v) != "42" {
		t.Fatalf("WaitForFunction = %s, %v", v, err)
	}
	f.eval = func(*fakeTab, string) any { return false }
	if _, err := p.WaitForFunction(ctx, `false`, 50*time.Millisecond, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "Timeout") {
		t.Fatalf("falsy WaitForFunction = %v", err)
	}
	f.mu.Lock()
	tab := f.tabs[id]
	got := fmt.Sprint(tab.Clicked, tab.Filled, tab.Keys, tab.Focused)
	f.mu.Unlock()
	if got != `[button.send] map[#composer:hello] [Enter Escape text:hi] true` {
		t.Fatalf("page actions = %s", got)
	}
}

func needNode(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
}

// End to end: a generic site's Verify runs unchanged (openJS, waitForSelector with loc=css:, url, title) through the
// node bridge onto Orca's browser over its socket; the idle reaper then closes the tab without any subprocess.
func TestOrcaDriverRunsSiteScriptsAndClosesIdleTabsInGo(t *testing.T) {
	needNode(t)
	f := newFakeOrca(t)
	drv := NewOrcaDriver(f.dir)
	site := Site{Provider: "test_site", Label: "Test", AppURL: "https://example.test/app", Slot: "pac-test",
		ComposerSel: "#composer", SignedOutHosts: []string{"login"}}
	a := New(site, NewMultiDriver(drv))
	cred := EncodeCredential(Credential{MachineID: OrcaMachineID, Backend: OrcaBackendName})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	acct, err := a.Verify(ctx, cred)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if acct.Alias != "Title of https://example.test/app" || acct.ExternalAccountID != "test_site:"+OrcaMachineID {
		t.Fatalf("account = %+v", acct)
	}
	if f.tabCount() != 0 {
		t.Fatal("extreme mode left an Orca tab open")
	}
	a.SetTabIdle(30 * time.Second)
	if _, err = a.Verify(ctx, cred); err != nil {
		t.Fatal(err)
	}
	if f.tabCount() != 1 {
		t.Fatalf("tabs = %d", f.tabCount())
	}

	// The reaper path never starts node: a missing interpreter still closes the tab.
	drv.NodeBin = filepath.Join(t.TempDir(), "no-node")
	res, err := drv.Run(ctx, RunRequest{MachineID: OrcaMachineID, Backend: OrcaBackendName, Slot: "pac-test", Script: closeIdleTabScript})
	if err != nil || res.Error != "" || !strings.Contains(res.Output, `"tabClosed":true`) {
		t.Fatalf("close idle = %+v, %v", res, err)
	}
	if f.tabCount() != 0 {
		t.Fatalf("tab not closed: %d", f.tabCount())
	}
	// Orca not running: the machine is listed offline and a run fails as a network error, not a script error.
	_ = os.Remove(filepath.Join(f.dir, OrcaRuntimeFile))
	ms, _ := drv.Machines(ctx)
	if len(ms) != 1 || ms[0].Ready || ms[0].Backend != OrcaBackendName || ms[0].MachineID != OrcaMachineID {
		t.Fatalf("machines = %+v", ms)
	}
	_, err = a.Verify(ctx, cred)
	if provider.CodeOf(err) != provider.CodeNetworkError {
		t.Fatalf("Verify without Orca = %v (%s)", err, provider.CodeOf(err))
	}
}

func TestOrcaUserDataPathEnv(t *testing.T) {
	t.Setenv(EnvOrcaUserDataPath, "/x/orca-data")
	if got := OrcaUserDataPath(); got != "/x/orca-data" {
		t.Fatalf("OrcaUserDataPath = %q", got)
	}
	t.Setenv(EnvOrcaUserDataPath, "")
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	if got := OrcaUserDataPath(); runtime.GOOS == "linux" && got != filepath.Join("/cfg", "orca") {
		t.Fatalf("OrcaUserDataPath = %q", got)
	}
}
