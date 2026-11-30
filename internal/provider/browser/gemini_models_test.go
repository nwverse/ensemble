package browser

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

type geminiModelTestOpt struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

type geminiModelSlot struct {
	Email      string `json:"email"`
	Name       string `json:"name,omitempty"`
	SignedIn   bool   `json:"signedIn"`
	HumanCheck bool   `json:"humanCheck,omitempty"`
	RedirectTo string `json:"redirectTo,omitempty"`
}

type geminiModelEnv struct {
	Slots            map[int]geminiModelSlot `json:"slots"`
	InitialHref      string                  `json:"initialHref"`
	MainBusy         bool                    `json:"mainBusy"`
	WithNewPage      bool                    `json:"withNewPage"`
	CurrentModel     string                  `json:"currentModel"`
	Models           []geminiModelTestOpt    `json:"models"`
	UnrelatedOverlay bool                    `json:"unrelatedOverlay"`
	NoModelPicker    bool                    `json:"noModelPicker"`
	EmptyModelMenu   bool                    `json:"emptyModelMenu"`
	ModelSwitchStuck bool                    `json:"modelSwitchStuck"`
	ModelLostOnType  bool                    `json:"modelLostOnType"`
	DropTaskOnModel  bool                    `json:"dropTaskOnModel"`
	TaskModeOn       bool                    `json:"taskModeOn"`
	Turns            []string                `json:"turns"`
	NewID            string                  `json:"newId"`
	Record           string                  `json:"record"`
	Storage          map[string]string       `json:"storage"`
}

type geminiModelRun struct {
	Value        map[string]any    `json:"v"`
	Calls        []string          `json:"calls"`
	TempClosed   bool              `json:"tempClosed"`
	MenuExpanded bool              `json:"menuExpanded"`
	CurrentModel string            `json:"currentModel"`
	Draft        string            `json:"draft"`
	Turns        []string          `json:"turns"`
	Storage      map[string]string `json:"storage"`
}

func runGeminiModelHarness(t *testing.T, script string, env geminiModelEnv) geminiModelRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	if env.Storage == nil {
		env.Storage = map[string]string{}
	}
	if env.InitialHref == "" {
		env.InitialHref = "https://gemini.google.com/u/0/app"
	}
	if env.CurrentModel == "" {
		env.CurrentModel = "Hydrogen"
	}
	envJSON, _ := json.Marshal(env)
	sels, _ := json.Marshal(map[string]string{
		"composer":  geminiComposerSel,
		"send":      geminiSendSel,
		"stop":      geminiStopSel,
		"query":     geminiQuerySel,
		"queryText": geminiQueryTextSel,
		"chatMode":  geminiChatModeSel,
		"taskMode":  geminiTaskModeSel,
		"modelBtn":  geminiModelButtonSel,
	})
	src := `
const ENV = ` + string(envJSON) + `;
const S = ` + string(sels) + `;
const calls = [];
let now = Date.parse("2026-11-30T00:00:00Z");
Date.now = () => (now += 100);
const __setTimeout = setTimeout;
globalThis.setTimeout = (fn, ms, ...rest) => __setTimeout(fn, 0, ...rest);
globalThis.window = globalThis;
globalThis.localStorage = {
  getItem: k => (k in ENV.storage ? ENV.storage[k] : null),
  setItem: (k, v) => { ENV.storage[k] = String(v); },
};

const makePageState = (href, isTemp) => ({
  href,
  isTemp,
  busy: !isTemp && ENV.mainBusy,
  draft: "",
  turns: (ENV.turns || []).slice(),
  mode: ENV.taskModeOn ? 40 : 0,
  currentModel: ENV.currentModel,
  menuExpanded: false,
  targetIdx: -1,
  closed: false,
});

const mainState = makePageState(ENV.InitialHref || ENV.initialHref, false);
let tempState = null;

const profileFor = (u) => {
  const parsed = new URL(u);
  const m = parsed.pathname.match(/^\/u\/(\d+)(?:\/|$)/);
  const idx = m ? parseInt(m[1], 10) : 0;
  return { idx, prof: ENV.slots[String(idx)] || null, parsed };
};

const bindDOM = (st) => {
  const { prof, parsed } = profileFor(st.href);
  const signedIn = !!(prof && prof.signedIn && !prof.humanCheck);
  window.WIZ_global_data = signedIn ? { SNlM0e: "tok", oPEP7c: prof.email || "" } : {};
  Object.defineProperty(globalThis, "location", {
    configurable: true,
    get: () => ({ href: st.href, origin: parsed.origin, hostname: parsed.hostname, pathname: parsed.pathname }),
  });
  const acctEl = signedIn && prof.email
    ? [{ getAttribute: a => a === "aria-label" ? ("Google 账号：" + (prof.name || "") + " (" + prof.email + ")") : null }]
    : [];
  const composer = { focus() {}, get innerText() { return st.draft || "\n"; } };
  const taskButton = { getAttribute: a => a === "aria-pressed" ? String(st.mode === 40) : null };
  const primarySpan = { get innerText() { return st.currentModel; }, get textContent() { return st.currentModel; } };
  const modelBtn = ENV.noModelPicker ? null : {
    get innerText() { return st.currentModel; },
    get textContent() { return st.currentModel; },
    getAttribute: a => {
      if (a === "aria-controls") return "ng-menu-model-1";
      if (a === "aria-expanded") return String(st.menuExpanded);
      if (a === "aria-label") return '打开模式选择器，当前模式为“' + st.currentModel + '”';
      return null;
    },
    querySelector: s => (s.includes("picker-primary-text") || s.includes("logo-pill-label-container")) ? primarySpan : null,
    click: () => { calls.push((st.isTemp ? "temp:" : "") + "dom-click-model-btn"); st.menuExpanded = !st.menuExpanded; },
  };
  const optionEls = (!st.menuExpanded || ENV.emptyModelMenu) ? [] : (ENV.models || []).map((m, idx) => ({
    tagName: "BUTTON",
    disabled: !!m.disabled,
    classList: { contains: c => (c === "disabled" && !!m.disabled) || (c === "is-selected" && m.name.toLowerCase() === st.currentModel.toLowerCase()) },
    get innerText() { return m.description ? (m.name + "\n" + m.description) : m.name; },
    get textContent() { return m.description ? (m.name + "\n" + m.description) : m.name; },
    getAttribute: a => {
      if (a === "role") return "menuitemradio";
      if (a === "data-test-id") return m.id ? ("bard-mode-option-" + m.id) : "bard-mode-option";
      if (a === "aria-disabled") return String(!!m.disabled);
      if (a === "aria-checked") return String(m.name.toLowerCase() === st.currentModel.toLowerCase());
      if (a === "data-pac-model-target") return st.targetIdx === idx ? "1" : null;
      return null;
    },
    setAttribute: (a, v) => { if (a === "data-pac-model-target" && v === "1") st.targetIdx = idx; },
    removeAttribute: (a) => { if (a === "data-pac-model-target" && st.targetIdx === idx) st.targetIdx = -1; },
    querySelector: s => {
      if (s.includes("mode-title")) return { innerText: m.name, textContent: m.name };
      if (s.includes("mode-desc") && m.description) return { innerText: m.description, textContent: m.description };
      return null;
    },
    click: () => {
      calls.push((st.isTemp ? "temp:" : "") + "dom-click-option:" + m.name);
      if (!m.disabled && !ENV.modelSwitchStuck) {
        st.currentModel = m.name;
        if (ENV.dropTaskOnModel) st.mode = 0;
      }
      st.menuExpanded = false;
    },
  }));
  const menuContainer = st.menuExpanded ? {
    querySelectorAll: s => optionEls,
  } : null;
  const unrelatedOverlay = ENV.unrelatedOverlay ? {
    querySelectorAll: s => s === "button" ? [{
      tagName: "BUTTON",
      innerText: "Got it",
      textContent: "Got it",
      getAttribute: () => null,
      querySelector: () => null,
    }] : [],
  } : null;

  globalThis.getSelection = () => ({ removeAllRanges() {}, addRange() {} });
  globalThis.document = {
    readyState: "complete",
    title: "",
    body: { innerText: "" },
    documentElement: { lang: "zh" },
    createRange: () => ({ selectNodeContents() {} }),
    execCommand: c => { if (c === "delete") st.draft = ""; },
    getElementById: id => id === "ng-menu-model-1" ? menuContainer : null,
    querySelector: s => {
      if (s === S.composer) return composer;
      if (s === S.stop) return st.busy ? {} : null;
      if (s === S.taskMode) return taskButton;
      if (s === S.modelBtn || s.includes("bard-mode-menu-button") || s.includes("bard-mode-switcher")) return modelBtn;
      if (s === '[data-pac-model-target="1"]') return st.targetIdx >= 0 ? optionEls[st.targetIdx] : null;
      return null;
    },
    querySelectorAll: s => {
      if (s.includes("SignOutOptions") || s.includes('aria-label*="@"')) return acctEl;
      if (s === S.query) return st.turns.map(t => ({ innerText: "你说 " + t + "\n\n" + t, querySelectorAll: q => q === S.queryText ? [{ innerText: t }] : [] }));
      if (s === '[data-pac-model-target="1"]') return st.targetIdx >= 0 ? [optionEls[st.targetIdx]] : [];
      if (s.includes("cdk-overlay-pane") || s.includes("gem-popover") || s.includes('role="menu"')) {
        const res = [];
        if (unrelatedOverlay && s.includes("cdk-overlay-pane")) res.push(unrelatedOverlay);
        if (menuContainer) res.push(menuContainer);
        return res;
      }
      return [];
    },
  };
  globalThis.fetch = async (url, opts) => {
    const body = String((opts && opts.body) || "");
    let payload = null;
    if (body.includes("hNvQHb") && ENV.record) {
      payload = [[[["c_x", ENV.record], null, [[st.turns[st.turns.length - 1]]], [], [1, 0]]]];
    }
    if (body.includes("MaZiqc")) payload = [null, null, []];
    const text = ")]}'\n" + JSON.stringify([["wrb.fr", body.includes("hNvQHb") ? "hNvQHb" : "MaZiqc", JSON.stringify(payload)]]);
    return { status: 200, ok: true, url: String(url), text: async () => text };
  };
};

const makePage = (st) => ({
  goto: async u => {
    calls.push((st.isTemp ? "temp:" : "") + "goto " + u);
    const { prof } = profileFor(u);
    if (prof && prof.redirectTo) st.href = prof.redirectTo;
    else st.href = u;
    st.menuExpanded = false;
    if (/\/app\/?$/.test(new URL(st.href).pathname)) {
      st.turns = [];
      st.mode = ENV.taskModeOn ? 40 : 0;
    }
  },
  waitForLoadState: async () => {},
  waitForSelector: async () => {},
  waitForFunction: async () => {},
  evaluate: async (fn, arg) => { bindDOM(st); return fn(arg); },
  url: () => st.href,
  click: async sel => {
    calls.push((st.isTemp ? "temp:" : "") + "click " + sel);
    bindDOM(st);
    if (sel === "loc=css:" + S.taskMode) { st.mode = 40; return; }
    if (sel === "loc=css:" + S.chatMode) { st.mode = 0; return; }
    if (sel === "loc=css:" + S.modelBtn) {
      if (ENV.noModelPicker) throw new Error("no model button");
      st.menuExpanded = !st.menuExpanded;
      return;
    }
    if (sel === 'loc=css:[data-pac-model-target="1"]') {
      if (st.targetIdx < 0 || !ENV.models[st.targetIdx]) throw new Error("no marked option");
      const m = ENV.models[st.targetIdx];
      calls.push((st.isTemp ? "temp:" : "") + "select-model:" + m.name);
      if (!m.disabled && !ENV.modelSwitchStuck) {
        st.currentModel = m.name;
        if (ENV.dropTaskOnModel) st.mode = 0;
      }
      st.menuExpanded = false;
      st.targetIdx = -1;
      return;
    }
    if (sel === "loc=css:" + S.send) {
      calls.push((st.isTemp ? "temp:" : "") + "sent:" + st.currentModel);
      st.turns.push(st.draft);
      st.draft = "";
      const u = new URL(st.href);
      if (/\/app\/?$/.test(u.pathname) && ENV.newId) {
        const m = u.pathname.match(/^(\/u\/\d+)/);
        st.href = "https://gemini.google.com" + (m ? m[1] : "") + "/app/" + ENV.newId;
      }
      return;
    }
    if (sel === "loc=css:" + S.composer) return;
    throw new Error("no element: " + sel);
  },
  press: async (sel, key) => {
    calls.push((st.isTemp ? "temp:" : "") + "press " + key);
    if (key === "Escape") st.menuExpanded = false;
  },
  keyboard: {
    insertText: async t => {
      calls.push((st.isTemp ? "temp:" : "") + "type");
      st.draft += t;
      if (ENV.modelLostOnType) st.currentModel = "Hydrogen";
    },
  },
  close: async () => { st.closed = true; calls.push("temp:close"); },
});

const page = makePage(mainState);
const task = ENV.withNewPage ? {
  newPage: async () => {
    calls.push("task.newPage");
    tempState = makePageState("about:blank", true);
    return makePage(tempState);
  },
} : undefined;

(async () => {
  let v;
  try {
    v = await (async () => {
` + script + `
    })();
  } catch (e) {
    v = { thrown: String((e && e.message) || e) };
  }
  console.log(JSON.stringify({
    v,
    calls,
    tempClosed: !!(tempState && tempState.closed),
    menuExpanded: mainState.menuExpanded,
    currentModel: mainState.currentModel,
    draft: mainState.draft,
    turns: mainState.turns,
    storage: ENV.storage,
  }));
})();
`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	var res geminiModelRun
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &res); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	return res
}

func TestBrowserModelCapabilities(t *testing.T) {
	if !New(SiteGeminiTasks, nil).SupportsModels() || !provider.SupportsModels(New(SiteGeminiTasks, nil)) {
		t.Fatal("Gemini Tasks should support models")
	}
	for _, site := range []Site{SiteMuse, SiteClaudeDuet, SiteDots} {
		a := New(site, nil)
		if a.SupportsModels() || provider.SupportsModels(a) {
			t.Errorf("%s should not support models", site.Provider)
		}
		if _, err := a.ListModels(context.Background(), "mac-1"); provider.CodeOf(err) != provider.CodeUnavailable {
			t.Errorf("%s ListModels = %v, want %s", site.Provider, err, provider.CodeUnavailable)
		}
	}
}

func TestGeminiListModelsMultiAccountIsolatedTempPage(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)
	// Simulate /u/1 drifted to /u/2 AND main tab currently busy streaming: temp page must heal drift, read models,
	// close temp page, and report busy=true from main tab without ever navigating main tab.
	res := runGeminiModelHarness(t, geminiListModelsScriptFor(target), geminiModelEnv{
		Slots: map[int]geminiModelSlot{
			0: {Email: "primary@example.com", Name: "Primary", SignedIn: true},
			1: {Email: "other@example.com", Name: "Other", SignedIn: true},
			2: {Email: "work@example.com", Name: "Work", SignedIn: true},
		},
		InitialHref:  "https://gemini.google.com/u/2/app/conv123",
		MainBusy:     true,
		WithNewPage:  true,
		CurrentModel: "Hydrogen",
		Models: []geminiModelTestOpt{
			{ID: "hydrogen", Name: "Hydrogen", Description: "Fast everyday model"},
			{ID: "carbon", Name: "Carbon", Description: "Advanced reasoning model"},
			{ID: "legacy", Name: "Legacy", Disabled: true},
		},
	})
	if res.Value["error"] != nil {
		t.Fatalf("unexpected error: %+v", res.Value)
	}
	if !res.TempClosed {
		t.Fatalf("expected temp page to close: %v", res.Calls)
	}
	if res.Value["busy"] != true {
		t.Fatalf("expected main busy=true preserved for recycleScript: %+v", res.Value)
	}
	if res.Value["current"] != "Hydrogen" || res.Value["authUser"] != float64(2) {
		t.Fatalf("unexpected current/authUser: %+v", res.Value)
	}
	rawModels, _ := json.Marshal(res.Value["models"])
	var models []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Current  bool   `json:"current"`
		Disabled bool   `json:"disabled"`
	}
	if err := json.Unmarshal(rawModels, &models); err != nil || len(models) != 3 {
		t.Fatalf("models = %s (%v)", rawModels, err)
	}
	if models[0].Name != "Hydrogen" || !models[0].Current || models[1].Name != "Carbon" || models[1].ID != "carbon" || !models[2].Disabled {
		t.Fatalf("unexpected models: %+v", models)
	}
	for _, c := range res.Calls {
		if strings.HasPrefix(c, "goto ") {
			t.Fatalf("main tab must not be navigated when temp page is used: %v", res.Calls)
		}
	}
}

func TestGeminiListModelsWithoutNewPageRefusesBusyAndClosesMenuWhenIdle(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)

	busyRes := runGeminiModelHarness(t, geminiListModelsScriptFor(target), geminiModelEnv{
		Slots:       map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}},
		InitialHref: "https://gemini.google.com/u/1/app",
		MainBusy:    true,
		WithNewPage: false,
	})
	if busyRes.Value["error"] != "busy" {
		t.Fatalf("expected busy refusal when main tab streaming without newPage: %+v", busyRes.Value)
	}

	idleRes := runGeminiModelHarness(t, geminiListModelsScriptFor(target), geminiModelEnv{
		Slots:        map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}},
		InitialHref:  "https://gemini.google.com/u/1/gemini-spark", // non-/app page must navigate to /app
		MainBusy:     false,
		WithNewPage:  false,
		CurrentModel: "Carbon",
		Models: []geminiModelTestOpt{
			{ID: "hydrogen", Name: "Hydrogen"},
			{ID: "carbon", Name: "Carbon"},
		},
	})
	if idleRes.Value["error"] != nil || idleRes.Value["current"] != "Carbon" || idleRes.MenuExpanded {
		t.Fatalf("idle listModels failed or left menu open: %+v", idleRes)
	}
}

func TestGeminiStartTaskWithModelMultiAccountAndDrift(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)
	script := geminiStartTaskScriptWithModelFor(target, "Carbon task", "run tests", "Carbon", 1796000000000)

	res := runGeminiModelHarness(t, script, geminiModelEnv{
		Slots: map[int]geminiModelSlot{
			0: {Email: "primary@example.com", Name: "Primary", SignedIn: true},
			1: {Email: "other@example.com", Name: "Other", SignedIn: true},
			2: {Email: "work@example.com", Name: "Work", SignedIn: true},
		},
		InitialHref:  "https://gemini.google.com/u/0/app",
		CurrentModel: "Hydrogen",
		Models: []geminiModelTestOpt{
			{ID: "hydrogen", Name: "Hydrogen"},
			{ID: "carbon", Name: "Carbon"},
		},
		NewID:  "task_carbon_01",
		Record: "r_c1",
	})
	if res.Value["sent"] != true || res.Value["model"] != "Carbon" || res.Value["authUser"] != float64(2) || res.Value["conversation"] != "task_carbon_01" {
		t.Fatalf("unexpected start result: %+v (calls=%v)", res.Value, res.Calls)
	}
	if res.CurrentModel != "Carbon" || len(res.Turns) != 1 || res.Turns[0] != "run tests" {
		t.Fatalf("unexpected page state: %+v", res)
	}
	// Verify ordering: Task mode switch MUST happen before model selection, and model selection before typing & sending.
	idxTask, idxModel, idxType, idxSent := -1, -1, -1, -1
	for i, c := range res.Calls {
		if c == "click loc=css:"+geminiTaskModeSel && idxTask < 0 {
			idxTask = i
		}
		if c == "select-model:Carbon" && idxModel < 0 {
			idxModel = i
		}
		if c == "type" && idxType < 0 {
			idxType = i
		}
		if c == "sent:Carbon" && idxSent < 0 {
			idxSent = i
		}
	}
	if idxTask < 0 || idxModel < idxTask || idxType < idxModel || idxSent < idxType {
		t.Fatalf("wrong order (task=%d model=%d type=%d sent=%d): %v", idxTask, idxModel, idxType, idxSent, res.Calls)
	}
	// Started task must be saved under work@example.com's scoped localStorage key, never unscoped.
	if res.Storage[target.startedKey] == "" || res.Storage[geminiStartedKey] != "" {
		t.Fatalf("expected scoped startedKey=%q only, got storage=%+v", target.startedKey, res.Storage)
	}
}

func TestGeminiStartTaskModelRefusalsNeverSendWrongModel(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)

	cases := []struct {
		name    string
		want    string
		env     geminiModelEnv
		wantErr string
	}{
		{
			name:    "missing model",
			want:    "Plutonium",
			env:     geminiModelEnv{CurrentModel: "Hydrogen", Models: []geminiModelTestOpt{{Name: "Hydrogen"}, {Name: "Carbon"}}},
			wantErr: "model unavailable",
		},
		{
			name:    "disabled model",
			want:    "Carbon",
			env:     geminiModelEnv{CurrentModel: "Hydrogen", Models: []geminiModelTestOpt{{Name: "Hydrogen"}, {Name: "Carbon", Disabled: true}}},
			wantErr: "model unavailable",
		},
		{
			name:    "switch stuck",
			want:    "Carbon",
			env:     geminiModelEnv{CurrentModel: "Hydrogen", Models: []geminiModelTestOpt{{Name: "Hydrogen"}, {Name: "Carbon"}}, ModelSwitchStuck: true},
			wantErr: "model unavailable",
		},
		{
			name:    "picker missing",
			want:    "Carbon",
			env:     geminiModelEnv{CurrentModel: "Hydrogen", NoModelPicker: true},
			wantErr: "model unavailable",
		},
		{
			name:    "empty menu",
			want:    "Carbon",
			env:     geminiModelEnv{CurrentModel: "Hydrogen", EmptyModelMenu: true},
			wantErr: "model unavailable",
		},
		{
			name:    "model reset after typing",
			want:    "Carbon",
			env:     geminiModelEnv{CurrentModel: "Hydrogen", Models: []geminiModelTestOpt{{Name: "Hydrogen"}, {Name: "Carbon"}}, ModelLostOnType: true},
			wantErr: "model unavailable",
		},
		{
			name:    "task mode lost after selecting model",
			want:    "Carbon",
			env:     geminiModelEnv{CurrentModel: "Hydrogen", Models: []geminiModelTestOpt{{Name: "Hydrogen"}, {Name: "Carbon"}}, DropTaskOnModel: true},
			wantErr: "task mode",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.env.Slots = map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}}
			tc.env.InitialHref = "https://gemini.google.com/u/1/app"
			tc.env.NewID = "should_never_exist"
			res := runGeminiModelHarness(t, geminiStartTaskScriptWithModelFor(target, "t", "do work", tc.want, 1), tc.env)
			if res.Value["error"] != tc.wantErr {
				t.Fatalf("got %+v, want error=%q", res.Value, tc.wantErr)
			}
			if len(res.Turns) != 0 || res.Draft != "" || res.MenuExpanded {
				t.Fatalf("refusal must not send or leave draft/menu dirty: %+v", res)
			}
			for _, c := range res.Calls {
				if strings.HasPrefix(c, "sent:") {
					t.Fatalf("sent with wrong model on refusal: %v", res.Calls)
				}
			}
		})
	}
}

func TestGeminiSendWithModelSwitchesOrRefusesCleanly(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)

	// 1. Switching from Hydrogen to Carbon succeeds and sends with Carbon.
	okRes := runGeminiModelHarness(t, geminiSendScriptWithModelFor(target, "conv123", "hello carbon", "carbon"), geminiModelEnv{
		Slots:        map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}},
		InitialHref:  "https://gemini.google.com/u/1/app/conv123",
		Turns:        []string{"earlier"},
		CurrentModel: "Hydrogen",
		Models:       []geminiModelTestOpt{{ID: "hydrogen", Name: "Hydrogen"}, {ID: "carbon", Name: "Carbon"}},
		Record:       "r_2",
	})
	if okRes.Value["sent"] != true || okRes.Value["model"] != "Carbon" || okRes.CurrentModel != "Carbon" {
		t.Fatalf("send with Carbon failed: %+v", okRes)
	}

	// 2. Already on Carbon: no model menu click needed.
	alreadyRes := runGeminiModelHarness(t, geminiSendScriptWithModelFor(target, "conv123", "still carbon", "Carbon"), geminiModelEnv{
		Slots:        map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}},
		InitialHref:  "https://gemini.google.com/u/1/app/conv123",
		Turns:        []string{"earlier"},
		CurrentModel: "Carbon",
		Models:       []geminiModelTestOpt{{ID: "hydrogen", Name: "Hydrogen"}, {ID: "carbon", Name: "Carbon"}},
		Record:       "r_3",
	})
	if alreadyRes.Value["sent"] != true || alreadyRes.Value["model"] != "Carbon" {
		t.Fatalf("already-on-Carbon send failed: %+v", alreadyRes)
	}
	for _, c := range alreadyRes.Calls {
		if strings.Contains(c, "bard-mode-menu-button") {
			t.Fatalf("should not reopen menu when already on target model: %v", alreadyRes.Calls)
		}
	}

	// 3. Missing model refuses before typing anything.
	badRes := runGeminiModelHarness(t, geminiSendScriptWithModelFor(target, "conv123", "nope", "NonExistent"), geminiModelEnv{
		Slots:        map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}},
		InitialHref:  "https://gemini.google.com/u/1/app/conv123",
		Turns:        []string{"earlier"},
		CurrentModel: "Hydrogen",
		Models:       []geminiModelTestOpt{{Name: "Hydrogen"}, {Name: "Carbon"}},
	})
	if badRes.Value["error"] != "model unavailable" || len(badRes.Turns) != 1 || badRes.Draft != "" {
		t.Fatalf("missing model must refuse without sending: %+v", badRes)
	}
}

func TestGeminiAdapterCreateSessionWithOptionsAndListModels(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "work@example.com", AuthUser: intPtr(1)})

	// CreateSessionWithOptions passes model, maps Ref["model"] and SendResult.Model, and maps "model unavailable" to CodeModelUnavailable.
	fd := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, `"model":"Carbon"`) {
			return hubOutput(t, map[string]any{
				"sent": true, "clicked": true, "answered": true, "id": "r_9",
				"conversation": "c_task_carbon_9", "model": "Carbon", "authUser": 1,
			}), nil
		}
		if strings.Contains(req.Script, `"model":"Missing"`) {
			return hubOutput(t, map[string]any{"error": "model unavailable"}), nil
		}
		return hubOutput(t, map[string]any{
			"current":  "Hydrogen",
			"authUser": 1,
			"models": []map[string]any{
				{"id": "hydrogen", "name": "Hydrogen", "current": true},
				{"id": "carbon", "name": "Carbon"},
				{"id": "carbon", "name": "Carbon"}, // duplicate filtered
			},
		}), nil
	}}
	a := New(SiteGeminiTasks, fd)
	sess, res, err := a.CreateSessionWithOptions(ctx, cred, "build feature", provider.StartOptions{Title: "Build", Model: "Carbon"})
	if err != nil {
		t.Fatalf("CreateSessionWithOptions: %v", err)
	}
	if sess.Kind != protocol.KindTask || sess.Ref["model"] != "Carbon" || sess.Ref["url"] != "https://gemini.google.com/u/1/app/task_carbon_9" || res.Model != "Carbon" {
		t.Fatalf("unexpected session/res: %+v %+v", sess, res)
	}
	if _, _, err := a.CreateSessionWithOptions(ctx, cred, "build feature", provider.StartOptions{Model: "Missing"}); provider.CodeOf(err) != provider.CodeModelUnavailable {
		t.Fatalf("missing model err = %v, want %s", err, provider.CodeModelUnavailable)
	}
	cat, err := a.ListModels(ctx, cred)
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if cat.Current != "Hydrogen" || len(cat.Models) != 2 || cat.Models[1].Name != "Carbon" {
		t.Fatalf("catalog = %+v", cat)
	}
	// Send refusal on model unavailable returns *provider.Error (not Unconfirmed).
	if _, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: "conv1"}, provider.Outgoing{Text: "hi", Model: "Missing"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeModelUnavailable || !provider.IsRefusal(err) {
		t.Fatalf("Send missing model err = %v, want refusal %s", err, provider.CodeModelUnavailable)
	}
}

func TestGeminiModelPickerIgnoresUnrelatedOverlayAndSkipsCloseWhenMissing(t *testing.T) {
	a := New(SiteGeminiTasks, nil)
	cred := EncodeCredential(Credential{MachineID: "mac-1", AccountEmail: "work@example.com", AuthUser: intPtr(1)})
	target := a.geminiTarget(cred)

	// 1. An unrelated CDK overlay banner with a generic <button> must NOT be treated as an open model menu:
	// __openAndReadGeminiModels must still click the picker button and read the real aria-controls options.
	res := runGeminiModelHarness(t, geminiListModelsScriptFor(target), geminiModelEnv{
		Slots:            map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}},
		InitialHref:      "https://gemini.google.com/u/1/app",
		CurrentModel:     "Hydrogen",
		UnrelatedOverlay: true,
		Models:           []geminiModelTestOpt{{ID: "hydrogen", Name: "Hydrogen"}, {ID: "carbon", Name: "Carbon"}},
	})
	if res.Value["error"] != nil {
		t.Fatalf("unexpected error: %+v", res.Value)
	}
	rawModels, _ := json.Marshal(res.Value["models"])
	if !strings.Contains(string(rawModels), `"Carbon"`) || strings.Contains(string(rawModels), `"Got it"`) {
		t.Fatalf("unrelated overlay polluted models: %s", rawModels)
	}

	// 2. When picker button is missing, ListModels must NOT call p.press("Escape") on the missing selector.
	missingRes := runGeminiModelHarness(t, geminiListModelsScriptFor(target), geminiModelEnv{
		Slots:         map[int]geminiModelSlot{1: {Email: "work@example.com", SignedIn: true}},
		InitialHref:   "https://gemini.google.com/u/1/app",
		NoModelPicker: true,
	})
	if missingRes.Value["error"] != "model unavailable" {
		t.Fatalf("expected model unavailable, got %+v", missingRes.Value)
	}
	for _, c := range missingRes.Calls {
		if strings.Contains(c, "press Escape") {
			t.Fatalf("should not press Escape on missing picker button: %v", missingRes.Calls)
		}
	}
}
