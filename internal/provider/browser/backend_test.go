package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// memBackend is an in-memory BrowserBackend: pages answer Evaluate from a function and record every action.
type memBackend struct {
	mu      sync.Mutex
	open    map[string]int // slot\x00profile -> opens
	closed  []string
	actions []string
	pages   int
	eval    func(expr string) (any, error)
	health  error
}

func newMemBackend() *memBackend { return &memBackend{open: map[string]int{}} }

func (b *memBackend) Name() string                 { return "mem" }
func (b *memBackend) Health(context.Context) error { return b.health }
func (b *memBackend) OpenSlot(_ context.Context, slot, profile string) (SlotSession, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open[slot+"\x00"+profile]++
	return &memSession{b: b, key: slot + "\x00" + profile}, nil
}
func (b *memBackend) CloseSlot(_ context.Context, slot, profile string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = append(b.closed, slot+"\x00"+profile)
	return nil
}
func (b *memBackend) note(s string) {
	b.mu.Lock()
	b.actions = append(b.actions, s)
	b.mu.Unlock()
}

type memSession struct {
	b      *memBackend
	key    string
	closed bool
}

func (s *memSession) Page(context.Context) (PageSession, error) {
	return &memPage{b: s.b, name: "main", url: "about:blank"}, nil
}
func (s *memSession) NewPage(context.Context) (PageSession, error) {
	s.b.mu.Lock()
	s.b.pages++
	n := s.b.pages
	s.b.mu.Unlock()
	return &memPage{b: s.b, name: fmt.Sprintf("new%d", n), url: "about:blank"}, nil
}
func (s *memSession) Finish(_ context.Context, keep bool) error {
	s.b.note(fmt.Sprintf("finish keep=%v", keep))
	s.closed = !keep
	return nil
}
func (s *memSession) IsClosed() bool { return s.closed }

type memPage struct {
	b    *memBackend
	name string
	url  string
}

func (p *memPage) Goto(_ context.Context, u string) error {
	p.url = u
	p.b.note(p.name + " goto " + u)
	return nil
}
func (p *memPage) WaitForLoadState(context.Context, string, time.Duration) error { return nil }
func (p *memPage) URL(context.Context) (string, error)                           { return p.url, nil }
func (p *memPage) Title(context.Context) (string, error)                         { return "T " + p.url, nil }
func (p *memPage) Evaluate(_ context.Context, expr string) (json.RawMessage, error) {
	p.b.note(p.name + " eval " + expr)
	if p.b.eval == nil {
		return json.RawMessage("null"), nil
	}
	v, err := p.b.eval(expr)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(v)
	return raw, nil
}
func (p *memPage) WaitForFunction(ctx context.Context, expr string, timeout, polling time.Duration) (json.RawMessage, error) {
	return pollEvaluate(ctx, p, expr, timeout, polling, "function")
}
func (p *memPage) WaitForSelector(_ context.Context, sel, state string, _ time.Duration) error {
	p.b.note(p.name + " wait " + StripLocatorPrefix(sel) + " " + normalizeSelectorState(state))
	return nil
}
func (p *memPage) Click(_ context.Context, sel string, _ time.Duration) error {
	if StripLocatorPrefix(sel) == "#missing" {
		return errors.New("Element not found: #missing")
	}
	p.b.note(p.name + " click " + StripLocatorPrefix(sel))
	return nil
}
func (p *memPage) Fill(_ context.Context, sel, v string, _ time.Duration) error {
	p.b.note(p.name + " fill " + StripLocatorPrefix(sel) + "=" + v)
	return nil
}
func (p *memPage) Press(_ context.Context, sel, key string, _ time.Duration) error {
	p.b.note(p.name + " press " + StripLocatorPrefix(sel) + " " + key)
	return nil
}
func (p *memPage) KeyboardPress(_ context.Context, key string) error {
	p.b.note(p.name + " key " + key)
	return nil
}
func (p *memPage) KeyboardInsertText(_ context.Context, text string) error {
	p.b.note(p.name + " insert " + text)
	return nil
}
func (p *memPage) BringToFront(context.Context) error { p.b.note(p.name + " front"); return nil }
func (p *memPage) Close(context.Context) error        { p.b.note(p.name + " close"); return nil }

func TestStripLocatorPrefix(t *testing.T) {
	for in, want := range map[string]string{
		`loc=css:button[aria-label="Send"]`: `button[aria-label="Send"]`,
		` css=#a `:                          `#a`,
		`div.x`:                             `div.x`,
	} {
		if got := StripLocatorPrefix(in); got != want {
			t.Errorf("StripLocatorPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBackendDriverRunsScriptsThroughTheBridge(t *testing.T) {
	needNode(t)
	b := newMemBackend()
	b.eval = func(expr string) (any, error) {
		switch {
		case strings.Contains(expr, "a + b"):
			return 5, nil
		case strings.Contains(expr, "process"):
			return nil, errors.New("ReferenceError: process is not defined")
		}
		return map[string]any{"ok": true}, nil
	}
	d := &BackendDriver{Backend: b, MachineID: "m1", MachineName: "Mem"}
	t.Setenv("PAC_TEST_SECRET", "s3cret")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	script := `
await page.goto("https://example.test/");
await page.waitForLoadState("domcontentloaded").catch(() => {});
const sum = await page.evaluate(({ a, b }) => a + b, { a: 2, b: 3 });
const hit = await page.waitForFunction(() => document.querySelector("x"), undefined, { timeout: 500 });
await page.waitForSelector("loc=css:#c", { state: "visible", timeout: 100 });
await page.fill("loc=css:#c", "hi");
await page.click("loc=css:#send", { timeout: 100 });
const missing = await page.click("loc=css:#missing").then(() => "clicked", (e) => String(e.message));
await page.press("loc=css:#c", "Enter");
await page.keyboard.press("Escape");
await page.keyboard.insertText("yo");
await page.bringToFront();
const p2 = await task.newPage();
await p2.goto("https://example.test/usage");
await p2.close();
let fsBlocked = "no";
try { require("node:fs").readFileSync("/etc/hostname"); } catch (e) { fsBlocked = String(e.code || e.message); }
return { sum, hit, missing, url: await page.url(), title: await page.title(), secret: process.env.PAC_TEST_SECRET || null, fsBlocked };
`
	res, err := d.Run(ctx, RunRequest{Slot: "pac-x", ProfileID: "work", Script: script, TimeoutMS: 30000})
	if err != nil || res.Error != "" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	var out struct {
		Value struct {
			Sum       int            `json:"sum"`
			Hit       map[string]any `json:"hit"`
			Missing   string         `json:"missing"`
			URL       string         `json:"url"`
			Title     string         `json:"title"`
			Secret    *string        `json:"secret"`
			FSBlocked string         `json:"fsBlocked"`
		} `json:"value"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("output %q: %v", res.Output, err)
	}
	v := out.Value
	if v.Sum != 5 || v.Hit["ok"] != true || !strings.Contains(v.Missing, "Element not found") ||
		v.URL != "https://example.test/" || v.Title != "T https://example.test/" || out.URL != "https://example.test/" {
		t.Fatalf("value = %+v (output %s)", v, res.Output)
	}
	if v.Secret != nil {
		t.Fatalf("the interpreter saw the parent's environment: %q", *v.Secret)
	}
	if perm, err := d.permissionArgs(ctx); err != nil || (len(perm) > 0 && v.FSBlocked == "no") {
		t.Fatalf("permission model on (%q, %v) but fs was readable", perm, err)
	}
	b.mu.Lock()
	acts := strings.Join(b.actions, "\n")
	opens := b.open["pac-x\x00work"]
	b.mu.Unlock()
	for _, want := range []string{"main goto https://example.test/", "main wait #c visible", "main fill #c=hi", "main click #send",
		"main press #c Enter", "main key Escape", "main insert yo", "main front", "new1 goto https://example.test/usage", "new1 close"} {
		if !strings.Contains(acts, want) {
			t.Errorf("missing action %q in:\n%s", want, acts)
		}
	}
	if opens != 1 {
		t.Fatalf("slot opened %d times under profile work", opens)
	}
}

func TestBackendDriverScriptErrorsAndFinish(t *testing.T) {
	needNode(t)
	b := newMemBackend()
	d := &BackendDriver{Backend: b}
	ctx := context.Background()
	res, err := d.Run(ctx, RunRequest{Slot: "s", Script: `throw new Error("boom")`})
	if err != nil || res.Error != "boom" {
		t.Fatalf("throw = %+v, %v", res, err)
	}
	res, err = d.Run(ctx, RunRequest{Slot: "s", Script: `await task.finish({ keep: [] }); return { done: true };`})
	if err != nil || res.Error != "" || !strings.Contains(res.Output, `"done":true`) || strings.Contains(res.Output, `"url"`) {
		t.Fatalf("finish = %+v, %v", res, err)
	}
	res, err = d.Run(ctx, RunRequest{Slot: "s", Script: `await new Promise(r => setTimeout(r, 5000)); return {};`, TimeoutMS: 300})
	if err != nil || res.Error == "" || !isBrowserTimeoutOrBusy(res.Error) {
		t.Fatalf("timeout = %+v, %v", res, err)
	}
}

// The script reaches the bridge but no file, process or worker, and no other address where Node can block that.
func TestBackendDriverSandboxesScripts(t *testing.T) {
	needNode(t)
	// Ask node itself what it has, so a driver that quietly stopped using the permission model fails here.
	out, err := exec.Command("node", "-p", `JSON.stringify([
  ["--permission", "--experimental-permission"].some((f) => process.allowedNodeEnvironmentFlags.has(f)),
  process.allowedNodeEnvironmentFlags.has("--allow-net"), process.version])`).Output()
	if err != nil {
		t.Fatal(err)
	}
	var has [3]any
	if err := json.Unmarshal(out, &has); err != nil {
		t.Fatalf("node features %q: %v", out, err)
	}
	if has[0] != true {
		t.Skipf("node %v has no permission model", has[2])
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dir := t.TempDir()
	readable, written, db := filepath.Join(dir, "readable"), filepath.Join(dir, "written"), filepath.Join(dir, "db")
	if err := os.WriteFile(readable, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`
const attempt = async (f) => { try { await f(); return "allowed"; } catch (e) { return String(e.code || e.message); } };
const net = require("node:net");
// Node throws a refused listen on a later tick instead of emitting "error".
const opened = (s, ev) => new Promise((res, rej) => {
  process.once("uncaughtException", rej);
  s.once("error", rej);
  s.once(ev, () => { s.destroy ? s.destroy() : s.close(); res(); });
});
return {
  read: await attempt(() => require("node:fs").readFileSync(%[1]q)),
  write: await attempt(() => require("node:fs").writeFileSync(%[2]q, "x")),
  sqlite: await attempt(() => { new (require("node:sqlite").DatabaseSync)(%[4]q).exec("create table t(a)"); }),
  sqliteBuiltin: typeof process.getBuiltinModule?.("node:sqlite"),
  spawn: await attempt(() => { const r = require("node:child_process").spawnSync(process.execPath, ["-v"]); if (r.error) throw r.error; }),
  worker: await attempt(() => { new (require("node:worker_threads").Worker)("0", { eval: true }); }),
  connect: await attempt(() => opened(net.connect(%[3]d, "127.0.0.1"), "connect")),
  listen: await attempt(() => opened(net.createServer().listen(0, "127.0.0.1"), "listening")),
  canDrop: typeof process.permission?.drop === "function",
  bridge: await page.url(),
};`, readable, written, ln.Addr().(*net.TCPAddr).Port, db)
	d := &BackendDriver{Backend: newMemBackend()}
	res, err := d.Run(context.Background(), RunRequest{Slot: "s", Script: script, TimeoutMS: 30000})
	if err != nil || res.Error != "" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	var got struct {
		Value   map[string]any `json:"value"`
		Console string         `json:"console"`
	}
	if err := json.Unmarshal([]byte(res.Output), &got); err != nil {
		t.Fatalf("output %q: %v", res.Output, err)
	}
	t.Logf("node %v: %v", has[2], got.Value)
	const denied = "ERR_ACCESS_DENIED"
	for _, k := range []string{"read", "write", "spawn", "worker"} {
		if got.Value[k] != denied {
			t.Errorf("%s = %v, want %s", k, got.Value[k], denied)
		}
	}
	// The permission model does not cover node:sqlite, so the module itself must be gone.
	if got.Value["sqlite"] != "ERR_UNKNOWN_BUILTIN_MODULE" || got.Value["sqliteBuiltin"] != "undefined" {
		t.Errorf("node:sqlite = %v (builtin %v), want no such module", got.Value["sqlite"], got.Value["sqliteBuiltin"])
	}
	// Node 25+ blocks the network too; from 26.3 the driver can give it up after connecting to the bridge.
	if has[1] == true && got.Value["canDrop"] == true {
		for _, k := range []string{"connect", "listen"} {
			if got.Value[k] != denied {
				t.Errorf("%s beside the bridge = %v, want %s", k, got.Value[k], denied)
			}
		}
	}
	if got.Value["bridge"] != "about:blank" {
		t.Errorf("the bridge stopped answering: %v", got.Value["bridge"])
	}
	if got.Console != "" {
		t.Errorf("node printed %q", got.Console)
	}
	for _, p := range []string{written, db} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("the script wrote %s", filepath.Base(p))
		}
	}
}

// fakeNode is an interpreter that runs first, then refuses (exit 9, as Node does) every option not in knows. It logs
// each command line; a script run ("-") answers {"value":{}}.
func fakeNode(t *testing.T, first string, knows ...string) (bin string, calls func() []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake node is a shell script")
	}
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "node"), filepath.Join(dir, "log")
	src := fmt.Sprintf(`#!/bin/sh
dir='%s'
echo "$*" >> "$dir/log"
%s
for a in "$@"; do
  case "$a" in
    -e) exit 0 ;;
    -) cat > /dev/null; echo '%s{"value":{}}'; exit 0 ;;
    %s) ;;
    *) echo "node: bad option: $a" >&2; exit 9 ;;
  esac
done
`, dir, first, egoResultMark, strings.Join(append(knows, "--known"), "|"))
	if err := os.WriteFile(bin, []byte(src), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, func() []string {
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func TestBackendDriverPicksThePermissionOptionsNodeAccepts(t *testing.T) {
	probes := []string{
		"--permission --allow-net --no-experimental-sqlite -e 0",
		"--permission --allow-net -e 0",
		"--permission --no-experimental-sqlite -e 0",
		"--permission -e 0",
		"--experimental-permission --no-experimental-sqlite -e 0",
		"--experimental-permission -e 0",
	}
	for _, c := range []struct {
		name  string
		knows []string
		want  []string // every command line of two runs: the probes once, then the scripts
	}{
		{"everything", []string{"--permission", "--allow-net", "--no-experimental-sqlite"},
			append(slices.Clone(probes[:1]), "--permission --allow-net --no-experimental-sqlite -", "--permission --allow-net --no-experimental-sqlite -")},
		{"no sqlite option", []string{"--permission", "--allow-net"},
			append(slices.Clone(probes[:2]), "--permission --allow-net -", "--permission --allow-net -")},
		{"no allow-net", []string{"--permission", "--no-experimental-sqlite"},
			append(slices.Clone(probes[:3]), "--permission --no-experimental-sqlite -", "--permission --no-experimental-sqlite -")},
		{"permission only", []string{"--permission"},
			append(slices.Clone(probes[:4]), "--permission -", "--permission -")},
		{"experimental with sqlite option", []string{"--experimental-permission", "--no-experimental-sqlite"},
			append(slices.Clone(probes[:5]), "--experimental-permission --no-experimental-sqlite -", "--experimental-permission --no-experimental-sqlite -")},
		{"experimental only", []string{"--experimental-permission"},
			append(slices.Clone(probes), "--experimental-permission -", "--experimental-permission -")},
		{"no permission model", []string{"--no-experimental-sqlite"},
			append(slices.Clone(probes), "-", "-")},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin, calls := fakeNode(t, "", c.knows...)
			d := &BackendDriver{Backend: newMemBackend(), NodeBin: bin}
			for range 2 {
				if res, err := d.Run(context.Background(), RunRequest{Slot: "s", Script: "return {}"}); err != nil || res.Error != "" {
					t.Fatalf("Run = %+v, %v", res, err)
				}
			}
			if got := calls(); !slices.Equal(got, c.want) {
				t.Fatalf("node ran as\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

// A first request whose probe never got an answer must not settle that node has no permission model: neither it nor
// any later request may run a script without the sandbox.
func TestBackendDriverUnansweredProbeKeepsTheSandbox(t *testing.T) {
	for _, c := range []struct {
		name, broken string // what node does while it is broken
		timeoutMS    int
		cancelled    bool
		wantError    string
	}{
		{"request times out", "exec sleep 20", 300, false, "timed out"},
		{"request already cancelled", "exit 1", 0, true, "timed out"},
		{"probe is killed", "kill -9 $$", 0, false, "killed"},
		{"probe fails otherwise", "echo 'libnode.so: cannot open' >&2; exit 127", 0, false, "libnode.so: cannot open"},
	} {
		t.Run(c.name, func(t *testing.T) {
			broken := filepath.Join(t.TempDir(), "broken")
			if err := os.WriteFile(broken, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			bin, calls := fakeNode(t, fmt.Sprintf("if [ -e '%s' ]; then %s; fi", broken, c.broken), "--permission", "--allow-net", "--no-experimental-sqlite")
			d := &BackendDriver{Backend: newMemBackend(), NodeBin: bin}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancelled {
				cancel()
			}
			res, err := d.Run(ctx, RunRequest{Slot: "s", Script: "return {}", TimeoutMS: c.timeoutMS})
			if err != nil || !strings.Contains(res.Error, c.wantError) {
				t.Fatalf("first run = %+v, %v; want an error with %q", res, err, c.wantError)
			}
			if err := os.Remove(broken); err != nil {
				t.Fatal(err)
			}
			res, err = d.Run(context.Background(), RunRequest{Slot: "s", Script: "return {}"})
			if err != nil || res.Error != "" {
				t.Fatalf("second run = %+v, %v", res, err)
			}
			got := calls()
			if slices.Contains(got, "-") || got[len(got)-1] != "--permission --allow-net --no-experimental-sqlite -" {
				t.Fatalf("a script ran without the sandbox:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

// Requests that arrive together share one probe and all run with its answer.
func TestBackendDriverSharesOneProbe(t *testing.T) {
	bin, calls := fakeNode(t, `case "$*" in *"-e 0") sleep 0.3 ;; esac`, "--permission", "--allow-net", "--no-experimental-sqlite")
	d := &BackendDriver{Backend: newMemBackend(), NodeBin: bin}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if res, err := d.Run(context.Background(), RunRequest{Slot: "s", Script: "return {}"}); err != nil || res.Error != "" {
				t.Errorf("Run = %+v, %v", res, err)
			}
		})
	}
	wg.Wait()
	got := calls()
	slices.Sort(got)
	const run = "--permission --allow-net --no-experimental-sqlite -"
	want := []string{run, run, run, run, "--permission --allow-net --no-experimental-sqlite -e 0"}
	if !slices.Equal(got, want) {
		t.Fatalf("node ran as\n%s", strings.Join(got, "\n"))
	}
}

// A request waiting for another one's probe still ends at its own deadline.
func TestBackendDriverProbeWaitEndsWithTheRequest(t *testing.T) {
	d := &BackendDriver{Backend: newMemBackend(), permProbe: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if args, err := d.permissionArgs(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("permissionArgs = %q, %v", args, err)
	}
}

// A version manager's node picks its version by directory, so the probe must ask from where the script will run.
func TestBackendDriverProbesWhereTheScriptRuns(t *testing.T) {
	dirs := filepath.Join(t.TempDir(), "dirs")
	bin, _ := fakeNode(t, fmt.Sprintf("pwd -P >> '%s'", dirs), "--permission", "--allow-net", "--no-experimental-sqlite")
	t.Chdir(t.TempDir())
	d := &BackendDriver{Backend: newMemBackend(), NodeBin: bin}
	if res, err := d.Run(context.Background(), RunRequest{Slot: "s", Script: "return {}"}); err != nil || res.Error != "" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	b, err := os.ReadFile(dirs)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(b)); len(got) != 2 || got[0] != got[1] {
		t.Fatalf("probe and script ran in %q", got)
	}
}

func TestScriptBridgeRefusesWrongToken(t *testing.T) {
	b := newMemBackend()
	sess, _ := b.OpenSlot(context.Background(), "s", "")
	br := &scriptBridge{sess: sess, pages: map[string]PageSession{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { br.serve(ctx, ln, "good"); close(done) }()

	bad, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = bad.Write([]byte(`{"token":"bad"}` + "\n" + `{"id":1,"op":"goto","args":{"url":"https://evil/"}}` + "\n"))
	buf := make([]byte, 64)
	_ = bad.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _ := bad.Read(buf); n != 0 {
		t.Fatalf("wrong token answered: %q", buf[:n])
	}
	bad.Close()

	good, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = good.Write([]byte(`{"token":"good"}` + "\n" + `{"id":7,"op":"url","args":{}}` + "\n"))
	_ = good.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := good.Read(buf)
	if !strings.Contains(string(buf[:n]), `"id":7,"ok":true,"result":"about:blank"`) {
		t.Fatalf("good token answer = %q", buf[:n])
	}
	// The token is one-time: once accepted, the listener is closed to everyone else.
	if c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		c.Close()
		t.Fatal("bridge still accepts connections after the token was used")
	}
	good.Close()
	<-done
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, a := range b.actions {
		if strings.Contains(a, "evil") {
			t.Fatalf("unauthenticated request ran: %s", a)
		}
	}
}

func TestBackendDriverClosesIdleTabsWithoutNode(t *testing.T) {
	b := newMemBackend()
	d := &BackendDriver{Backend: b, NodeBin: "/definitely/not/node"}
	res, err := d.Run(context.Background(), RunRequest{Slot: "pac-gemini-p1", ProfileID: "work", Script: closeIdleTabScript})
	if err != nil || res.Error != "" || scriptValue(res.Output) != `{"tabClosed":true}` {
		t.Fatalf("close = %+v, %v", res, err)
	}
	if len(b.closed) != 1 || b.closed[0] != "pac-gemini-p1\x00work" {
		t.Fatalf("closed = %q", b.closed)
	}
	if len(b.open) != 0 {
		t.Fatalf("closing opened a slot: %v", b.open)
	}
}

type stubDriver struct {
	name string
	ms   []Machine
	err  error
	runs []RunRequest
}

func (s *stubDriver) Name() string { return s.name }
func (s *stubDriver) Machines(context.Context) ([]Machine, error) {
	return s.ms, s.err
}
func (s *stubDriver) Run(_ context.Context, r RunRequest) (RunResult, error) {
	s.runs = append(s.runs, r)
	return RunResult{Backend: s.name, Output: `{"value":{}}`}, nil
}

func TestMultiDriverRoutesByBackend(t *testing.T) {
	orca := &stubDriver{name: OrcaBackendName, ms: []Machine{{MachineID: OrcaMachineID, Backend: OrcaBackendName, Ready: true}}}
	ego := &stubDriver{name: "ego", err: errors.New("ego-browser missing")}
	m := NewMultiDriver(orca, ego, nil)
	if m.Default != OrcaBackendName || strings.Join(m.Backends(), ",") != "orca-browser,ego" {
		t.Fatalf("default/backends = %q %v", m.Default, m.Backends())
	}
	ctx := context.Background()
	for _, r := range []RunRequest{{Backend: "ego"}, {Backend: OrcaBackendName}, {Backend: ""}} {
		if _, err := m.Run(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(ego.runs) != 1 || len(orca.runs) != 2 {
		t.Fatalf("routes: ego %d orca %d", len(ego.runs), len(orca.runs))
	}
	if _, err := m.Run(ctx, RunRequest{Backend: "cdp"}); err == nil || !isBrowserOfflineOrNetworkError(err.Error()) {
		t.Fatalf("unknown backend = %v", err)
	}
	ms, err := m.Machines(ctx)
	if err != nil || len(ms) != 1 || ms[0].MachineID != OrcaMachineID {
		t.Fatalf("machines = %+v, %v", ms, err)
	}
	orca.err = errors.New("down")
	if _, err := m.Machines(ctx); err == nil {
		t.Fatal("all drivers failing must fail")
	}
}

func TestSlotForIsolatesProfiles(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	base := a.slotFor(Credential{MachineID: "m"})
	work := a.slotFor(Credential{MachineID: "m", ProfileID: "work"})
	home := a.slotFor(Credential{MachineID: "m", ProfileID: "home"})
	email := a.slotFor(Credential{MachineID: "m", ProfileID: "work", AccountEmail: "ada@example.com"})
	if base != "pac-gemini" || work == base || work == home || !strings.HasPrefix(work, "pac-gemini-p") {
		t.Fatalf("slots: base %q work %q home %q", base, work, home)
	}
	if len(slotWithGen(email, 99)) > 32 {
		t.Fatalf("slot %q too long for Persona's 32-char limit", slotWithGen(email, 99))
	}
	c, err := ParseCredential(EncodeCredential(Credential{MachineID: OrcaMachineID, Backend: OrcaBackendName, ProfileID: " work "}))
	if err != nil || c.ProfileID != "work" || c.Backend != OrcaBackendName {
		t.Fatalf("round trip = %+v, %v", c, err)
	}
	// Older credentials (no profile_id) parse unchanged.
	c, err = ParseCredential(`{"machine_id":"m1","backend":"ego"}`)
	if err != nil || c.ProfileID != "" {
		t.Fatalf("legacy = %+v, %v", c, err)
	}
	if strings.Contains(EncodeCredential(Credential{MachineID: "m"}), "profile_id") {
		t.Fatal("empty profile_id must be omitted")
	}
	if b, _ := json.Marshal(RunRequest{MachineID: "m", Slot: "s"}); strings.Contains(string(b), "profile_id") {
		t.Fatal("empty RunRequest.profile_id must be omitted on the hub wire")
	}
}
