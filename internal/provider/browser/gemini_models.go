package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
)

// geminiModelButtonSel is the composer's model / mode picker button on gemini.google.com
// (recorded across new-chat.html and conversation-*.html in testdata/gemini/).
const geminiModelButtonSel = `button[data-test-id="bard-mode-menu-button"]`

// siteModelLister is an optional capability of a siteImpl that reads selectable models for an account.
type siteModelLister interface {
	listModels(ctx context.Context, a *Adapter, credential string) (provider.ModelCatalog, error)
}

var (
	_ provider.ModelLister               = (*Adapter)(nil)
	_ provider.ModelSupporter            = (*Adapter)(nil)
	_ provider.SessionCreatorWithOptions = (*Adapter)(nil)
)

// SupportsModels reports whether this browser site supports model discovery and selection (Gemini Tasks does).
func (a *Adapter) SupportsModels() bool {
	_, ok := a.site.impl.(siteModelLister)
	return ok
}

// ListModels reads the models currently available for the account from the site's model picker.
func (a *Adapter) ListModels(ctx context.Context, credential string) (provider.ModelCatalog, error) {
	ml, ok := a.site.impl.(siteModelLister)
	if !ok {
		return provider.ModelCatalog{}, &provider.Error{Code: provider.CodeUnavailable}
	}
	return ml.listModels(ctx, a, credential)
}

// geminiModelDOMHelpersJS defines in-page helpers for reading Gemini's model picker button, active model name,
// opened menu options, and strict case-insensitive model matching.
const geminiModelDOMHelpersJS = `
const __findModelButton = () =>
  document.querySelector('button[data-test-id="bard-mode-menu-button"]') ||
  document.querySelector('bard-mode-switcher button[aria-haspopup], bard-mode-switcher button.input-area-switch, bard-mode-switcher button');

const __cleanModelText = (raw) => String(raw || "")
  .replace(/\b(keyboard_arrow_down|keyboard_arrow_up|expand_more|expand_less|arrow_drop_down|check_circle|auto_awesome|workspace_premium)\b/gi, " ")
  .replace(/[\x00-\x1f\x7f]+/g, " ")
  .replace(/\s+/g, " ")
  .trim();

const __visibleText = (el) => {
  if (!el) return "";
  if (typeof el.cloneNode === "function" && typeof el.querySelectorAll === "function") {
    try {
      const copy = el.cloneNode(true);
      if (copy && typeof copy.querySelectorAll === "function") {
        for (const ic of copy.querySelectorAll('mat-icon, gem-icon, [aria-hidden="true"]')) {
          if (ic && typeof ic.remove === "function") ic.remove();
        }
        const t = String(copy.innerText || copy.textContent || "");
        if (t.trim()) return t;
      }
    } catch (e) {}
  }
  return String(el.innerText || el.textContent || "");
};

const __isVisibleEl = (el) => {
  if (!el) return false;
  if (el.hidden) return false;
  if (typeof el.getAttribute === "function" && el.getAttribute("aria-hidden") === "true") return false;
  if (typeof window !== "undefined" && typeof window.getComputedStyle === "function" && el.nodeType === 1) {
    try {
      const cs = window.getComputedStyle(el);
      if (cs && (cs.display === "none" || cs.visibility === "hidden")) return false;
    } catch (e) {}
  }
  return true;
};

const __normModel = (s) => String(s || "").trim().toLowerCase().replace(/\s+/g, " ");
const __stripGeminiPrefix = (s) => __normModel(s).replace(/^gemini\s+/, "");
const __modelMatches = (candidate, want) => {
  const a = __normModel(candidate), b = __normModel(want);
  if (!a || !b) return false;
  if (a === b) return true;
  const sa = __stripGeminiPrefix(a), sb = __stripGeminiPrefix(b);
  return !!sa && sa === sb;
};

const __currentModel = () => {
  const btn = __findModelButton();
  if (!btn) return "";
  const primary = typeof btn.querySelector === "function"
    ? btn.querySelector('.picker-primary-text, [data-test-id="logo-pill-label-container"] > span, .logo-pill-label-container > span')
    : null;
  if (primary) {
    const t = __cleanModelText(__visibleText(primary));
    if (t) return t.slice(0, 128);
  }
  const pill = typeof btn.querySelector === "function"
    ? btn.querySelector('[data-test-id="logo-pill-label-container"], .logo-pill-label-container')
    : null;
  if (pill) {
    const t = __cleanModelText(__visibleText(pill));
    if (t) return t.slice(0, 128);
  }
  const aria = (typeof btn.getAttribute === "function" ? btn.getAttribute("aria-label") : "") || "";
  const m = aria.match(/[“"「]([^”"」]+)[”"」]/);
  if (m && m[1]) return __cleanModelText(m[1]).slice(0, 128);
  return __cleanModelText(__visibleText(btn)).slice(0, 128);
};

const __modelOptionElements = () => {
  const btn = __findModelButton();
  const explicitItemSel = [
    'button[data-test-id*="bard-mode-option"]',
    '[data-test-id*="mode-option"]',
    '[role="menuitemradio"]',
    '[role="menuitem"]',
    '[role="option"]',
    'button.bard-mode-list-button',
    'button.mat-mdc-menu-item',
  ].join(', ');

  const collectFrom = (roots, allowGenericButtons) => {
    const raw = [];
    const seenEl = new Set();
    for (const root of roots) {
      if (!root || !__isVisibleEl(root) || typeof root.querySelectorAll !== "function") continue;
      let candidates = [...root.querySelectorAll(explicitItemSel)];
      if (!candidates.length && allowGenericButtons) {
        candidates = [...root.querySelectorAll('button')];
      }
      for (const el of candidates) {
        if (!el || el === btn || seenEl.has(el) || !__isVisibleEl(el)) continue;
        const role = String((typeof el.getAttribute === "function" ? el.getAttribute("role") : "") || "").toLowerCase();
        const dtid = String((typeof el.getAttribute === "function" ? el.getAttribute("data-test-id") : "") || "");
        if (/upgrade/i.test(dtid)) continue;
        if (!role && !/mode-option|bard-mode/i.test(dtid) && el.tagName === "A") continue;
        seenEl.add(el);
        raw.push(el);
      }
    }
    // Skip outer wrapper elements that contain another matched interactive candidate (e.g. div wrapping button).
    return raw.filter(el => !raw.some(other => other !== el && typeof el.contains === "function" && el.contains(other)));
  };

  // 1. Prefer the exact container referenced by the model picker button's aria-controls exclusively.
  if (btn && typeof btn.getAttribute === "function") {
    const ctrl = String(btn.getAttribute("aria-controls") || "").trim();
    if (ctrl && typeof document.getElementById === "function") {
      const target = document.getElementById(ctrl);
      if (target) {
        const hits = collectFrom([target], true);
        if (hits.length) return hits;
      }
    }
  }
  // 2. Model-menu-specific containers (allow button fallback inside these dedicated components).
  const specificRoots = [...document.querySelectorAll('bard-mode-menu, .bard-mode-list-container')];
  if (specificRoots.length) {
    const hits = collectFrom(specificRoots, true);
    if (hits.length) return hits;
  }
  // 3. Generic overlay/menu containers: ONLY match explicit menuitem/option/mode-option elements, never bare buttons.
  const genericRoots = [];
  for (const sel of ['.cdk-overlay-container .cdk-overlay-pane', 'gem-popover', '.mat-mdc-menu-panel', '[role="menu"]', '[role="listbox"]']) {
    for (const el of document.querySelectorAll(sel)) {
      if (el && !genericRoots.includes(el)) genericRoots.push(el);
    }
  }
  return collectFrom(genericRoots, false);
};

const __extractModelOption = (el, curName) => {
  const getAttr = (k) => (typeof el.getAttribute === "function" ? String(el.getAttribute(k) || "") : "");
  const titleEl = typeof el.querySelector === "function"
    ? el.querySelector('.mode-title, .picker-primary-text, [data-test-id="mode-title"], .gds-title-m, .gds-label-l, .title-and-description > :first-child, .mat-mdc-menu-item-text > span:first-child')
    : null;
  const descEl = typeof el.querySelector === "function"
    ? el.querySelector('.mode-desc, [data-test-id="mode-desc"], .gds-body-s, .title-and-description > :nth-child(2)')
    : null;
  let name = titleEl ? __cleanModelText(__visibleText(titleEl)) : "";
  let description = descEl ? __cleanModelText(__visibleText(descEl)) : "";
  if (!name) {
    const rawLines = __visibleText(el).split("\n").map(__cleanModelText).filter(Boolean);
    if (rawLines.length > 0) name = rawLines[0];
    if (!description && rawLines.length > 1) description = rawLines.slice(1).join(" · ");
  }
  name = name.slice(0, 128).trim();
  if (!name) return null;
  const rawDtid = getAttr("data-test-id");
  let id = getAttr("data-mode-id") || getAttr("data-value") || "";
  if (!id && /^bard-mode-option-/i.test(rawDtid)) id = rawDtid.replace(/^bard-mode-option-/i, "");
  if (!id && /^mode-option-/i.test(rawDtid)) id = rawDtid.replace(/^mode-option-/i, "");
  const cls = el.classList;
  const disabled = !!el.disabled || getAttr("aria-disabled") === "true" ||
    !!(cls && (cls.contains("mat-mdc-menu-item-disabled") || cls.contains("disabled")));
  const hasCheckIcon = typeof el.querySelector === "function" && !!el.querySelector(
    'mat-icon[fonticon="check"], mat-icon[data-mat-icon-name="check"], gem-icon[fonticonname="check"], [data-test-id="selected-icon"]'
  );
  const current = getAttr("aria-checked") === "true" || getAttr("aria-selected") === "true" ||
    getAttr("aria-current") === "true" || hasCheckIcon ||
    !!(cls && (cls.contains("is-selected") || cls.contains("selected") || cls.contains("active"))) ||
    (!!curName && __modelMatches(name, curName));
  return { id: String(id || "").trim().slice(0, 128), name, description: description.slice(0, 200), current, disabled };
};

const __readModelMenuOptions = () => {
  const curName = __currentModel();
  const els = __modelOptionElements();
  const out = [];
  const seen = new Set();
  for (let i = 0; i < els.length; i++) {
    const opt = __extractModelOption(els[i], curName);
    if (!opt) continue;
    const key = __normModel(opt.name);
    if (!key || seen.has(key)) continue;
    seen.add(key);
    out.push({ ...opt, idx: i });
  }
  return out;
};
`

// geminiModelPickerHelpersJS defines node-side Playwright helpers for reading, switching, and verifying Gemini's
// selected model before sending.
func geminiModelPickerHelpersJS() string {
	return fmt.Sprintf(`
const __MODEL_BTN = %q;
const __readCurrentGeminiModel = (p) => p.evaluate(() => {
%s
  const btn = __findModelButton();
  return { hasButton: !!btn, current: __currentModel(), expanded: !!(btn && typeof btn.getAttribute === "function" && btn.getAttribute("aria-expanded") === "true") };
}).catch(() => ({ hasButton: false, current: "", expanded: false }));

const __verifyGeminiModel = (p, targetModel) => p.evaluate((want) => {
%s
  const cur = __currentModel();
  return { ok: __modelMatches(cur, want), current: cur };
}, targetModel).catch(() => ({ ok: false, current: "" }));

const __closeGeminiModelMenu = async (p) => {
  const st = await __readCurrentGeminiModel(p);
  if (st.hasButton && st.expanded) {
    let pressed = false;
    if (p.keyboard && typeof p.keyboard.press === "function") {
      pressed = await p.keyboard.press("Escape").then(() => true).catch(() => false);
    }
    if (!pressed && typeof p.press === "function") {
      await p.press("loc=css:" + __MODEL_BTN, "Escape", { timeout: 1500 }).catch(() => {});
    }
    const st2 = await __readCurrentGeminiModel(p);
    if (st2.expanded) {
      await p.evaluate(() => {
%s
        const bd = document.querySelector('.cdk-overlay-backdrop');
        if (bd && typeof bd.click === "function") { bd.click(); return; }
        const b = __findModelButton();
        if (b && typeof b.click === "function") b.click();
      }).catch(() => {});
    }
  }
  await p.evaluate(() => {
    for (const el of document.querySelectorAll('[data-pac-model-target="1"]')) {
      if (typeof el.removeAttribute === "function") el.removeAttribute("data-pac-model-target");
    }
  }).catch(() => {});
};

const __openAndReadGeminiModels = async (p, leftFn) => {
  const timeLeft = typeof leftFn === "function" ? leftFn : () => 15000;
  let st = await __readCurrentGeminiModel(p);
  for (let i = 0; i < 30 && !st.hasButton && timeLeft() > 0; i++) {
    await new Promise(r => setTimeout(r, 300));
    st = await __readCurrentGeminiModel(p);
  }
  if (!st.hasButton) return { error: "model unavailable", detail: "picker missing", current: "", models: [] };

  const readOpts = () => p.evaluate(() => {
%s
    return { current: __currentModel(), models: __readModelMenuOptions() };
  }).catch(() => ({ current: "", models: [] }));

  let menu = st.expanded ? await readOpts() : { current: st.current, models: [] };
  if (!menu.models.length) {
    const opened = await p.click("loc=css:" + __MODEL_BTN, { timeout: 3000 }).then(() => true).catch(() => false);
    if (!opened) {
      await p.evaluate(() => {
%s
        const b = __findModelButton();
        if (b && typeof b.click === "function") b.click();
      }).catch(() => {});
    }
    for (let i = 0; i < 15 && !menu.models.length && timeLeft() > 0; i++) {
      await new Promise(r => setTimeout(r, 200));
      menu = await readOpts();
    }
  }
  return { current: menu.current || st.current, models: menu.models || [] };
};

const __selectGeminiModel = async (p, targetModel, leftFn) => {
  const want = String(targetModel || "").trim();
  const timeLeft = typeof leftFn === "function" ? leftFn : () => 15000;
  if (!want) {
    const st = await __readCurrentGeminiModel(p);
    return { ok: true, model: st.current || "" };
  }
  let st = await __readCurrentGeminiModel(p);
  for (let i = 0; i < 20 && !st.hasButton && timeLeft() > 0; i++) {
    await new Promise(r => setTimeout(r, 300));
    st = await __readCurrentGeminiModel(p);
  }
  if (!st.hasButton) return { error: "model unavailable", detail: "picker missing" };
  const already = await __verifyGeminiModel(p, want);
  if (already.ok) return { ok: true, model: already.current };

  const opened = await __openAndReadGeminiModels(p, timeLeft);
  if (opened.error) return opened;
  if (!opened.models.length) {
    await __closeGeminiModelMenu(p);
    return { error: "model unavailable", detail: "menu empty", current: opened.current };
  }
  const marked = await p.evaluate((wantModel) => {
%s
    for (const el of document.querySelectorAll('[data-pac-model-target="1"]')) {
      if (typeof el.removeAttribute === "function") el.removeAttribute("data-pac-model-target");
    }
    const curName = __currentModel();
    const els = __modelOptionElements();
    const parsed = [];
    const seen = new Set();
    for (const el of els) {
      const opt = __extractModelOption(el, curName);
      if (!opt) continue;
      const key = __normModel(opt.name);
      if (!key || seen.has(key)) continue;
      seen.add(key);
      parsed.push({ opt, el });
    }
    const avail = parsed.map(x => x.opt.name);
    const normWant = __normModel(wantModel);
    let matches = parsed.filter(x => __normModel(x.opt.name) === normWant || (x.opt.id && __normModel(x.opt.id) === normWant));
    if (!matches.length) {
      matches = parsed.filter(x => __modelMatches(x.opt.name, wantModel) || (x.opt.id && __modelMatches(x.opt.id, wantModel)));
    }
    if (!matches.length) return { error: "model unavailable", detail: "not found", current: curName, available: avail };
    if (matches.length > 1) return { error: "model unavailable", detail: "ambiguous", current: curName, available: avail };
    const hit = matches[0];
    if (hit.opt.disabled) return { error: "model unavailable", detail: "disabled", current: curName, available: avail };
    if (hit.opt.current) return { ok: true, alreadyCurrent: true, name: hit.opt.name, id: hit.opt.id, available: avail };
    if (typeof hit.el.setAttribute === "function") hit.el.setAttribute("data-pac-model-target", "1");
    return { ok: true, name: hit.opt.name, id: hit.opt.id, available: avail };
  }, want).catch(() => ({ error: "model unavailable", detail: "eval failed" }));

  if (!marked || marked.error) {
    await __closeGeminiModelMenu(p);
    return marked || { error: "model unavailable" };
  }
  if (marked.alreadyCurrent) {
    await __closeGeminiModelMenu(p);
    return { ok: true, model: marked.name || want };
  }

  const clicked = await p.click('loc=css:[data-pac-model-target="1"]', { timeout: 3000 }).then(() => true).catch(() => false);
  if (!clicked) {
    await p.evaluate(() => {
      const el = document.querySelector('[data-pac-model-target="1"]');
      if (el && typeof el.click === "function") el.click();
    }).catch(() => {});
  }
  let verified = { ok: false, current: "" };
  for (let i = 0; i < 16 && timeLeft() > 0; i++) {
    verified = await __verifyGeminiModel(p, marked.name || want);
    if (verified.ok) break;
    await new Promise(r => setTimeout(r, 250));
  }
  await __closeGeminiModelMenu(p);
  if (!verified.ok) {
    return { error: "model unavailable", detail: "not selected", current: verified.current, available: marked.available };
  }
  return { ok: true, model: verified.current || marked.name || want };
};
`, geminiModelButtonSel, geminiModelDOMHelpersJS, geminiModelDOMHelpersJS, geminiModelDOMHelpersJS, geminiModelDOMHelpersJS, geminiModelDOMHelpersJS, geminiModelDOMHelpersJS)
}

// geminiListModelsScriptFor inspects the signed-in Gemini account's model picker and returns its current model and
// available model options. When task.newPage is available it runs in an isolated temporary page so an active
// streaming conversation tab is never disturbed; otherwise it checks that the main page is idle before reading.
func geminiListModelsScriptFor(target geminiAccountTarget) string {
	args, _ := json.Marshal(map[string]any{
		"targetEmail": target.email,
		"authUser":    target.authUser,
		"scoped":      target.hasExplicitAccount(),
	})
	return fmt.Sprintf(`
const MARGS = %s;
const __mT0 = Date.now();
const __mLeft = () => Math.max(0, 20000 - (Date.now() - __mT0));
const __mainBusy = async () => page.evaluate((stop) => location.hostname === "gemini.google.com" && !!document.querySelector(stop), %q).catch(() => false);
%s
%s
const hasNewPage = typeof task !== "undefined" && task && typeof task.newPage === "function";
let mp = page;
let tempPage = false;
if (hasNewPage) {
  mp = await task.newPage();
  tempPage = true;
} else if (await __mainBusy()) {
  return { error: "busy" };
}
let out = { error: "model unavailable" };
try {
  let resolvedAuthUser = null;
  const curURL = String(await Promise.resolve().then(() => mp.url()).catch(() => ""));
  const onApp = /^https:\/\/gemini\.google\.com(?:\/u\/\d+)?\/app(?:\/|$|\?)/.test(curURL);
  const forceReload = typeof __pacReload !== "undefined" && __pacReload;
  if (MARGS.scoped) {
    const acct = await __ensureGeminiAccount(mp, MARGS.targetEmail, MARGS.authUser, "/app", !tempPage && onApp);
    if (!acct || acct.error) {
      out = { error: (acct && acct.error) || "auth" };
    } else {
      resolvedAuthUser = acct.authUser;
      const read = await __openAndReadGeminiModels(mp, __mLeft);
      if (!read.error) await __closeGeminiModelMenu(mp);
      if (read.error) {
        out = { error: read.error };
      } else {
        out = { current: read.current || "", models: read.models || [], authUser: resolvedAuthUser };
      }
    }
  } else {
    if (tempPage || !onApp || forceReload) {
      await mp.goto("https://gemini.google.com/app");
      await mp.waitForLoadState("domcontentloaded").catch(() => {});
      await __waitGeminiReady(mp, 5000);
    }
    const st = await __inspectGeminiPage(mp);
    if (st && st.humanCheck) {
      out = { error: "human check" };
    } else if (!st || !st.signedIn) {
      out = { error: "auth" };
    } else {
      const read = await __openAndReadGeminiModels(mp, __mLeft);
      if (!read.error) await __closeGeminiModelMenu(mp);
      if (read.error) {
        out = { error: read.error };
      } else {
        out = { current: read.current || "", models: read.models || [] };
      }
    }
  }
} finally {
  if (tempPage) {
    await mp.close().catch(() => {});
  }
}
if (out && typeof out === "object") out.busy = await __mainBusy();
return out;
`, args, geminiStopSel, geminiEnsureAccountHelpersJS(), geminiModelPickerHelpersJS())
}

func clipModelLabel(raw string) string {
	s := strings.TrimSpace(raw)
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	s = strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(s)
	if len(runes) > 128 {
		s = strings.TrimSpace(string(runes[:128]))
	}
	return s
}

func (geminiSite) listModels(ctx context.Context, a *Adapter, credential string) (provider.ModelCatalog, error) {
	target := a.geminiTarget(credential)
	var r struct {
		Error    string `json:"error"`
		Current  string `json:"current"`
		AuthUser *int   `json:"authUser"`
		Models   []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Current     bool   `json:"current"`
			Disabled    bool   `json:"disabled"`
		} `json:"models"`
	}
	if err := a.run(ctx, credential, geminiListModelsScriptFor(target), &r); err != nil {
		return provider.ModelCatalog{}, err
	}
	if err := geminiError(r.Error); err != nil {
		return provider.ModelCatalog{}, err
	}
	a.noteAuthUser(target.cred, r.AuthUser)
	cat := provider.ModelCatalog{Current: clipModelLabel(r.Current)}
	seen := map[string]bool{}
	for _, m := range r.Models {
		name := clipModelLabel(m.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		opt := provider.ModelOption{
			ID:          clipModelLabel(m.ID),
			Name:        name,
			Description: strings.TrimSpace(m.Description),
			Current:     m.Current,
			Disabled:    m.Disabled,
		}
		if opt.Current && cat.Current == "" {
			cat.Current = opt.Name
		}
		cat.Models = append(cat.Models, opt)
	}
	if cat.Current != "" && len(cat.Models) == 0 {
		cat.Models = []provider.ModelOption{{Name: cat.Current, Current: true}}
	}
	return cat, nil
}
