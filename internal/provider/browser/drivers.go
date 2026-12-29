package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// PersonaHubDriver implements Driver by calling Persona's cross-machine browser.machines and browser.run host RPCs
// (nwverse/persona#12866). It works with any BrowserBackend registered on the Persona manager (ego lite, future CDP,
// etc.).
type PersonaHubDriver struct {
	hub *atomic.Pointer[ext.Hub]
}

// NewPersonaHubDriver creates a Driver backed by an extension's ext.Hub pointer.
func NewPersonaHubDriver(hub *atomic.Pointer[ext.Hub]) *PersonaHubDriver {
	return &PersonaHubDriver{hub: hub}
}

var _ Driver = (*PersonaHubDriver)(nil)

func (d *PersonaHubDriver) Name() string { return "persona-hub" }

func (d *PersonaHubDriver) Machines(ctx context.Context) ([]Machine, error) {
	h := d.hub.Load()
	if h == nil {
		return nil, fmt.Errorf("persona hub not connected")
	}
	var res struct {
		Machines []Machine `json:"machines"`
	}
	if err := h.Call(ctx, "browser.machines", map[string]any{}, &res); err != nil {
		return nil, err
	}
	return res.Machines, nil
}

func (d *PersonaHubDriver) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	h := d.hub.Load()
	if h == nil {
		return RunResult{}, fmt.Errorf("persona hub not connected")
	}
	var res RunResult
	if err := h.Call(ctx, "browser.run", req, &res); err != nil {
		return RunResult{}, err
	}
	return res, nil
}

// maxDriverOutputBytes bounds captured stdout/stderr per LocalEgoDriver subprocess invocation (head + tail preserved so
// egoResultMark at the end is never lost even if page console output is verbose).
const maxDriverOutputBytes = 1 << 20

// headTailBuffer bounds retained subprocess output to headMax + tailMax bytes without unbounded heap growth.
type headTailBuffer struct {
	mu      sync.Mutex
	head    bytes.Buffer
	tail    []byte
	headMax int
	tailMax int
}

func newHeadTailBuffer(totalMax int) *headTailBuffer {
	headMax := totalMax / 4
	tailMax := totalMax - headMax
	return &headTailBuffer{headMax: headMax, tailMax: tailMax}
}

func (b *headTailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	origLen := len(p)
	if rem := b.headMax - b.head.Len(); rem > 0 {
		take := min(rem, len(p))
		_, _ = b.head.Write(p[:take])
		p = p[take:]
	}
	if len(p) == 0 {
		return origLen, nil
	}
	if len(p) >= b.tailMax {
		b.tail = append(b.tail[:0], p[len(p)-b.tailMax:]...)
		return origLen, nil
	}
	if overflow := len(b.tail) + len(p) - b.tailMax; overflow > 0 {
		copy(b.tail, b.tail[overflow:])
		b.tail = b.tail[:len(b.tail)-overflow]
	}
	b.tail = append(b.tail, p...)
	return origLen, nil
}

func (b *headTailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.tail) == 0 {
		return b.head.String()
	}
	var out strings.Builder
	out.Grow(b.head.Len() + len(b.tail) + 16)
	out.Write(b.head.Bytes())
	if b.head.Len() == b.headMax {
		out.WriteString("\n...[truncated]...\n")
	}
	out.Write(b.tail)
	return out.String()
}

// LocalMachineID is the machine id accounts of a LocalEgoDriver bind to.
const LocalMachineID = "local"

// LocalMachineIDs are the machine ids of the browsers on the computer Ensemble itself runs on.
var LocalMachineIDs = []string{LocalMachineID, OrcaMachineID}

// LocalEgoDriver implements Driver by invoking the local `ego-browser` CLI directly (supporting both ego-lite-linux
// v0.2+ stdin mode with persistent slot taskSpaces and legacy `ego-browser nodejs` CLI mode).
type LocalEgoDriver struct {
	Bin string // default: "ego-browser"
	// Ephemeral closes the slot's taskSpace at the end of every Run when true; by default false so Adapter's TabRecycle
	// and IdleTabCloser manage warm tab reuse and idle reclamation identically to PersonaHubDriver.
	Ephemeral bool
	cliMode   atomic.Int32 // 0: auto, 1: stdin (v0.2+), 2: legacy "nodejs" subcommand
}

var _ Driver = (*LocalEgoDriver)(nil)

func (d *LocalEgoDriver) Name() string { return "ego" }

func (d *LocalEgoDriver) bin() string {
	if strings.TrimSpace(d.Bin) != "" {
		return d.Bin
	}
	return "ego-browser"
}

func (d *LocalEgoDriver) Machines(context.Context) ([]Machine, error) {
	_, err := exec.LookPath(d.bin())
	ready := err == nil
	return []Machine{{MachineID: LocalMachineID, Name: "Local ego lite", Backend: "ego", Online: ready, Ready: ready}}, nil
}

func wrapLocalEgoScript(slot, body string, ephemeral bool) string {
	ephemLit := "false"
	if ephemeral {
		ephemLit = "true"
	}
	return fmt.Sprintf(`const __slot = %q;
let task, __pacPage;
if (typeof taskSpaces !== "undefined" && taskSpaces && typeof taskSpaces.useOrCreate === "function") {
  await taskSpaces.useOrCreate(__slot);
  const __tabs = await browser.listTabs();
  if (!__tabs || __tabs.length === 0) {
    await globalThis.ego.createTab("about:blank");
    await browser.ensureRealTab().catch(() => {});
  }
  const __rawPage = globalThis.page;
  __pacPage = new Proxy(__rawPage, {
    get(target, prop, receiver) {
      if (prop in target) {
        const v = Reflect.get(target, prop, receiver);
        return typeof v === "function" ? v.bind(target) : v;
      }
      if (prop === "fill") return (sel, val, opts) => target.locator(sel).fill(val, opts);
      if (prop === "click") return (sel, opts) => target.locator(sel).click(opts);
      if (prop === "press") return (sel, key, opts) => target.locator(sel).press(key, opts);
      if (prop === "bringToFront") return async () => {
        const cur = await browser.currentTab().catch(() => null);
        if (cur && cur.targetId) await browser.switchTab(cur.targetId).catch(() => {});
      };
      return undefined;
    }
  });
  let __closed = false;
  task = {
    finish: async (opts) => {
      const keep = opts && Array.isArray(opts.keep) ? opts.keep.length > 0 : Boolean(opts && opts.keep);
      const result = await taskSpaces.complete(__slot, { keep });
      if (result === false || result?.tabClosed === false || result?.ok === false) throw new Error("close unconfirmed");
      __closed = !keep;
      return result;
    },
    __isClosed: () => __closed,
  };
} else {
  const __legacy = await taskSpace(__slot);
  __pacPage = __legacy.page("p1");
  let __closed = false;
  task = {
    finish: async (opts) => {
      const result = await __legacy.finish(opts || { keep: [] });
      if (result === false || result?.tabClosed === false || result?.ok === false) throw new Error("close unconfirmed");
      __closed = !(opts && Array.isArray(opts.keep) && opts.keep.length > 0);
      return result;
    },
    __isClosed: () => __closed,
  };
}
const __r = {};
try {
  __r.value = await (async (page, task) => {
%s
  })(__pacPage, task) ?? null;
} catch (e) { __r.error = String(e && e.message || e); }
if (!task.__isClosed()) {
  try { __r.url = await __pacPage.url(); __r.title = await __pacPage.title(); } catch (e) {}
  if (%s) {
    await task.finish({ keep: [] }).catch(() => { __r.error = "close unconfirmed"; });
  }
}
console.log(%q + JSON.stringify(__r));
`, slot, body, ephemLit, egoResultMark)
}

func (d *LocalEgoDriver) execCLI(ctx context.Context, script string, legacyNodeJS bool) (string, error) {
	var args []string
	if legacyNodeJS {
		args = []string{"nodejs"}
	}
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	cmd.Stdin = strings.NewReader(script)
	buf := newHeadTailBuffer(maxDriverOutputBytes)
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()
	return buf.String(), err
}

func (d *LocalEgoDriver) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	timeout := 45 * time.Second
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	slot := strings.TrimSpace(req.Slot)
	if slot == "" {
		slot = "pac-default"
	}
	wrapped := wrapLocalEgoScript(slot, req.Script, d.Ephemeral)
	mode := d.cliMode.Load()
	var text string
	var runErr error
	switch mode {
	case 1:
		text, runErr = d.execCLI(rctx, wrapped, false)
	case 2:
		text, runErr = d.execCLI(rctx, wrapped, true)
	default:
		text, runErr = d.execCLI(rctx, wrapped, false)
		if strings.LastIndex(text, egoResultMark) < 0 && rctx.Err() == nil &&
			(strings.Contains(text, "unknown") || strings.Contains(text, "Usage:")) {
			if legacyText, legacyErr := d.execCLI(rctx, wrapped, true); strings.LastIndex(legacyText, egoResultMark) >= 0 {
				d.cliMode.Store(2)
				text, runErr = legacyText, legacyErr
			}
		} else if strings.LastIndex(text, egoResultMark) >= 0 {
			d.cliMode.Store(1)
		}
	}
	i := strings.LastIndex(text, egoResultMark)
	if i < 0 {
		msg := strings.TrimSpace(text)
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		if msg == "" {
			msg = "ego-browser gave no result"
		}
		return RunResult{Backend: "ego", Output: text, Error: msg}, nil
	}
	line, _, _ := strings.Cut(text[i+len(egoResultMark):], "\n")
	var result map[string]any
	if err := json.Unmarshal([]byte(line), &result); err != nil {
		return RunResult{Backend: "ego", Output: text, Error: "ego-browser result unreadable"}, nil
	}
	if console := strings.TrimSpace(text[:i]); console != "" {
		result["console"] = console
	}
	raw, _ := json.Marshal(result)
	res := RunResult{Backend: "ego", Output: string(raw)}
	if e, _ := result["error"].(string); strings.TrimSpace(e) != "" {
		res.Error = strings.TrimSpace(e)
	}
	return res, nil
}

// egoResultMark starts the line a wrapped script prints its result on (as Persona's node does).
const egoResultMark = "@@pac-browser@@"
