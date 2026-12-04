package browser

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// musePanelFixture is Muse's status panel as the page draws it: collapsed to its drag handle until clicked, then the
// tabs 动态 / 批准 / 电脑, and on the 批准 tab two pending approvals (each 允许 / 始终允许 / 拒绝, details collapsed
// behind 显示批准详情) above the approvals history.
const musePanelFixture = `
row("user", "u1", "看看家目录");
row("assistant", "a1", "我需要运行一条命令。");
const page = root.append(new El("div", "", { "data-testid": "hatch-page" }));
const handle = page.append(new El("div", "", { "data-testid": "hatch-status-panel-open-drag-handle" }));
handle.append(new El("div", "", { "data-testid": "hatch-status-panel-open-drag-handle-divider-line" }));
if (typeof BADGE !== "undefined") handle.append(new El("span", BADGE));
let panel = null, approvalsTab = null, activityTab = null;
const items = [];
const approval = (box, head, cmd) => {
  const it = box.append(new El("div", "", { "data-testid": "hatch-status-panel-approval" }));
  it.append(new El("p", head));
  it.append(new El("span", "2分钟前"));
  const details = it.append(new El("div", ""));
  details.hidden = true;
  details.append(new El("span", "命令"));
  details.append(new El("pre", cmd));
  const more = button(it, "显示批准详情", { "aria-expanded": "false" });
  more.onClick = () => { details.hidden = false; more.setAttribute("aria-expanded", "true"); };
  const acts = it.append(new El("div", ""));
  const deny = button(acts, "拒绝", { "aria-label": "拒绝待批准项" });
  const always = button(acts, "始终允许");
  const allow = button(acts, "允许", { "aria-label": "允许待审核内容" });
  items.push({ deny, always, allow });
};
handle.onClick = () => {
  panel = page.append(new El("div", "", { "data-testid": "hatch-status-panel" }));
  const tabs = panel.append(new El("div", "", { role: "tablist" }));
  activityTab = tabs.append(new El("button", "动态", { role: "tab", "aria-selected": "true" }));
  approvalsTab = tabs.append(new El("button", "批准 2", { role: "tab", "aria-selected": "false" }));
  tabs.append(new El("button", "电脑", { role: "tab", "aria-selected": "false" }));
  const body = panel.append(new El("div", "", { role: "tabpanel" }));
  body.append(new El("p", "正在整理文件…"));
  approvalsTab.onClick = () => {
    approvalsTab.setAttribute("aria-selected", "true"); activityTab.setAttribute("aria-selected", "false");
    body.children = [];
    body.append(new El("h3", "Glint需要获得2项批准"));
    const list = body.append(new El("div", ""));
    approval(list, "Glint想在电脑上运行命令", "ls ~");
    approval(list, "Glint想在电脑上运行命令", "cat ~/notes.txt");
    const hist = body.append(new El("div", ""));
    hist.append(new El("h4", "批准记录"));
    hist.append(new El("p", "已允许 · pwd"));
  };
};
const openAll = () => { const steps = []; for (let i = 0; i < 6; i++) { const s = __musePanelStep(true); steps.push(s.did); if (!s.did) break; } return steps; };
`

func panelCards(t *testing.T, v map[string]any) []museRawCard {
	t.Helper()
	raw, _ := json.Marshal(v["cards"])
	var cs []museRawCard
	if err := json.Unmarshal(raw, &cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestMusePanelOpensAndReadsApprovals(t *testing.T) {
	v := runMuseCardJS(t, musePanelFixture, `
const steps = openAll();
const cards = __museCards("main").map(f => f.card);
const clicks = items.map(i => i.deny.clicks + i.always.clicks + i.allow.clicks);
return { steps, cards, clicks, first: __museCard("main").card.fingerprint };`)
	if got, _ := json.Marshal(v["steps"]); string(got) != `["open","tab","expand",""]` {
		t.Fatalf("steps %s", got)
	}
	if got, _ := json.Marshal(v["clicks"]); string(got) != `[0,0]` {
		t.Fatalf("opening the panel clicked a decision: %s", got)
	}
	cs := panelCards(t, v)
	if len(cs) != 2 {
		t.Fatalf("cards %+v", cs)
	}
	for i, want := range []string{"ls ~", "cat ~/notes.txt"} {
		c := cs[i]
		if c.Kind != provider.ActionKindRunCommand || c.Command != want || c.AllowLabel != "允许" || c.DenyLabel != "拒绝" {
			t.Fatalf("card %d %+v", i, c)
		}
		if strings.Contains(c.Prompt, "2分钟前") || strings.Contains(c.Prompt, "批准记录") || strings.Contains(c.Prompt, "始终允许") {
			t.Fatalf("card %d prompt carries noise: %q", i, c.Prompt)
		}
		got := museCardOf(&cs[i], "main")
		if got.Fingerprint != c.Fingerprint || got.Command != want || !strings.Contains(got.Summary, want) {
			t.Fatalf("Go card %+v, page fingerprint %s", got, c.Fingerprint)
		}
	}
	if cs[0].Fingerprint == cs[1].Fingerprint || v["first"] != cs[0].Fingerprint {
		t.Fatalf("fingerprints %s %s first %v", cs[0].Fingerprint, cs[1].Fingerprint, v["first"])
	}
}

// Resolving picks the approval whose fingerprint the owner saw, and its once-allow button, never 始终允许.
func TestMusePanelResolveClicksOnlyTheMatchingApproval(t *testing.T) {
	v := runMuseCardJS(t, musePanelFixture, `
openAll();
const all = __museCards("main");
const want = all[1].card.fingerprint;
const hit = all.find(f => f.card.fingerprint === want);
hit.allowBtn.click();
const again = __museCards("main").find(f => f.card.fingerprint === all[0].card.fingerprint);
again.denyBtn.click();
return { clicks: items.map(i => [i.allow.clicks, i.always.clicks, i.deny.clicks]) };`)
	if got, _ := json.Marshal(v["clicks"]); string(got) != `[[0,0,1],[1,0,0]]` {
		t.Fatalf("clicks %s", got)
	}
}

func TestMusePanelStaysShutWithoutASignal(t *testing.T) {
	v := runMuseCardJS(t, musePanelFixture, `return { step: __musePanelStep(false).did, panel: !!panel, cards: __museCards("main").length };`)
	if v["step"] != "" || v["panel"] != false || v["cards"].(float64) != 0 {
		t.Fatalf("%v", v)
	}
	// A count on the collapsed handle is the signal: the sync opens the panel then.
	v = runMuseCardJS(t, `const BADGE = "2";`+musePanelFixture, `const s = []; for (let i = 0; i < 6; i++) { const d = __musePanelStep(false).did; s.push(d); if (!d) break; } return { s, n: __museCards("main").length };`)
	if got, _ := json.Marshal(v["s"]); string(got) != `["open","tab","expand",""]` || v["n"].(float64) != 2 {
		t.Fatalf("with badge: %v", v)
	}
}

func TestMusePanelDeckNextAndProbe(t *testing.T) {
	build := musePanelFixture + `
handle.onClick();
const pager = panel.append(new El("div", ""));
pager.append(new El("span", "第1项批准（共2项）"));
const prev = button(pager, "", { "aria-label": "上一个审核请求" });
const next = button(pager, "", { "aria-label": "下一条审核请求" });
`
	v := runMuseCardJS(t, build, `const moved = __musePanelNext(); const p = __museProbe(); return { moved, next: next.clicks, prev: prev.clicks, probe: p };`)
	if v["moved"] != true || v["next"].(float64) != 1 || v["prev"].(float64) != 0 {
		t.Fatalf("%v", v)
	}
	b, _ := json.Marshal(v["probe"])
	for _, want := range []string{`"status_panel"`, `hatch-status-panel-open-drag-handle-divider-line`, `"aria-selected":"false"`, `批准 2`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("probe lacks %s: %s", want, b)
		}
	}
}

func TestMuseThreadRefWaiting(t *testing.T) {
	if r := museThreadRef("x", true); r["status"] != "waiting" || r["url"] != "https://muse.ai/thread/x" {
		t.Fatalf("%v", r)
	}
	if r := museThreadRef("x", false); r["status"] != "" {
		t.Fatalf("%v", r)
	}
}

// runMuseScript runs a generated node-side Muse script against the fixture DOM with a minimal page object whose
// evaluate runs the page function in the same process.
func runMuseScript(t *testing.T, build, script, after string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	src := museDOMSrc + `
globalThis.location = { pathname: "/", href: "https://muse.ai/" };
globalThis.document.readyState = "complete";
const page = {
  goto: async () => {}, waitForLoadState: async () => {}, url: async () => location.href,
  waitForFunction: async (fn, a) => fn(a),
  evaluate: async (fn, a) => fn(a),
  click: async (sel) => { const el = document.querySelector(sel.replace(/^loc=css:/, "")); if (!el) throw new Error("no " + sel); el.click(); },
};
` + strings.Replace(build, "const page = ", "const pageBox = ", 1) + `
(async () => { const r = await (async () => {` + script + `})(); ` + after + ` console.log(JSON.stringify(r)); })().catch(e => { console.log(JSON.stringify({ thrown: String(e && e.stack || e) })); });`
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var v map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &v); err != nil {
		t.Fatalf("output: %v\n%s", err, out)
	}
	if v["thrown"] != nil {
		t.Fatalf("script threw: %v", v["thrown"])
	}
	return v
}

// The generated read and resolve scripts, end to end: the read opens the collapsed panel on its approvals tab and
// returns the first approval; the resolve, given the second approval's fingerprint, clicks that one's 允许 only.
func TestMuseActionScriptsOnStatusPanel(t *testing.T) {
	build := strings.ReplaceAll(musePanelFixture, "const page = root.append", "const pageBox = root.append")
	build = strings.ReplaceAll(build, "page.append(", "pageBox.append(")
	read := museActionScript("https://muse.ai/", "", map[string]any{"probe": true}, museReadActionBody)
	v := runMuseScript(t, build, read, "r.clicks = items.map(i => i.allow.clicks + i.always.clicks + i.deny.clicks);")
	card := cardFrom(t, v)
	if card.Command != "ls ~" || card.Kind != provider.ActionKindRunCommand {
		t.Fatalf("read %v", v)
	}
	if got, _ := json.Marshal(v["clicks"]); string(got) != `[0,0]` {
		t.Fatalf("read clicked a decision: %s", got)
	}
	second := ComputeGeminiCardFingerprint("main", provider.ActionKindRunCommand, "cat ~/notes.txt", "", "")
	resolve := museActionScript("https://muse.ai/", "", map[string]any{"decision": "allow", "option": 0, "expected": second, "settleMs": 3000}, museResolveActionBody)
	// A decided approval leaves the panel.
	gone := build + `
const __orig = handle.onClick;
handle.onClick = () => { __orig(); const t = approvalsTab.onClick; approvalsTab.onClick = () => { t(); for (const i of items) { const box = i.allow.parentElement.parentElement; for (const b of [i.allow, i.deny, i.always]) { const c = b.onClick; b.onClick = () => { if (c) c(); box.parentElement.children = box.parentElement.children.filter(x => x !== box); }; } } }; };
`
	v = runMuseScript(t, gone, resolve, "r.clicks = items.map(i => [i.allow.clicks, i.always.clicks, i.deny.clicks]);")
	if v["resolved"] != true || v["settled"] != true || v["fingerprint"] != second {
		t.Fatalf("resolve %v", v)
	}
	if got, _ := json.Marshal(v["clicks"]); string(got) != `[[0,0,0],[1,0,0]]` {
		t.Fatalf("clicks %s", got)
	}
	// A fingerprint no approval has: nothing is clicked.
	resolve = museActionScript("https://muse.ai/", "", map[string]any{"decision": "deny", "option": 0, "expected": "pac1:stale", "settleMs": 3000}, museResolveActionBody)
	v = runMuseScript(t, gone, resolve, "r.clicks = items.map(i => [i.allow.clicks, i.always.clicks, i.deny.clicks]);")
	if v["error"] != "fingerprint mismatch" {
		t.Fatalf("stale %v", v)
	}
	if got, _ := json.Marshal(v["clicks"]); string(got) != `[[0,0,0],[0,0,0]]` {
		t.Fatalf("stale clicks %s", got)
	}
}
