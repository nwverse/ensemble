package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// Automated pairing with Ensemble's reverse MCP gateway (provider/mcp_pair.go has the two steps and the guard
// between them). The pages, as seen on 2026-12-05:
//
//   - Claude (claude_duet): https://claude.ai/plugins (the list also under /plugins/yours): "Add" opens a menu with
//     "Add custom connector"; its dialog asks for the server URL, "Continue", then the connector's name, "Add". The
//     older https://claude.ai/customize/connectors has "Add custom connector" right on the page, name and URL in
//     one dialog. Either way the new connector's "Connect" (or the dialog itself) starts the OAuth sign-in.
//   - Gemini (gemini_tasks): https://gemini.google.com/u/<n>/apps (or /u/<n>/customize/connectors): "Custom apps",
//     "Add a custom app", name and URL, "Add"; then "Connect". The Google account is checked by its e-mail first
//     (__ensureGeminiAccount): the pairing never runs on another Google account signed in to the same browser.
//   - ChatGPT (dots, chatgpt_work, chatgpt_chat): https://chatgpt.com/plugins: custom MCP servers only with
//     Developer mode switched on and on plans that allow it; a page without the custom-server control, or asking
//     to acknowledge a risk, stops (plan_blocked / unrecognized_layout) for the owner.
//
// The run uses a tab of its own (slot pac-mcp, the site's sign-in shared with the browser profile), so the account's
// tab is never navigated and the second step finds the authorization page where the first left it. Clicks and typing
// go only to controls found by their visible words; a password, one-time-code or e-mail field is never typed into,
// and a sign-in page, a captcha or an unknown layout stops the run.

const (
	mcpPairSlot    = "pac-mcp"
	mcpPairTimeout = 100 * time.Second
	mcpFinishWait  = 40 * time.Second
)

// mcpPairPaths are, by provider, the connector pages to try in turn.
var mcpPairPaths = map[string][]string{
	"claude_duet":  {"/plugins", "/customize/connectors", "/settings/connectors"},
	"gemini_tasks": {"/apps", "/customize/connectors"},
	"dots":         {"/plugins"},
	"chatgpt_work": {"/plugins"},
	"chatgpt_chat": {"/plugins"},
}

// mcpPairFamily is the flow a provider's page takes.
func mcpPairFamily(providerName string) string {
	switch providerName {
	case "claude_duet":
		return "claude"
	case "gemini_tasks":
		return "gemini"
	case "dots", "chatgpt_work", "chatgpt_chat":
		return "chatgpt"
	}
	return ""
}

// MCPPairSupported says whether providerName's accounts can be paired with the gateway automatically.
func MCPPairSupported(providerName string) bool { return mcpPairFamily(providerName) != "" }

// mcpPairMarkers are the connector pages' words, by flow.
func mcpPairMarkers(family string) []string {
	switch family {
	case "claude":
		return mcpMarkersFor("claude_duet")
	case "gemini":
		return mcpMarkersFor("gemini_tasks")
	}
	return mcpMarkersFor("dots")
}

var (
	_ provider.MCPAutoPairer    = (*Adapter)(nil)
	_ provider.MCPPairSupporter = (*Adapter)(nil)
)

// SupportsMCPPair says whether this site's accounts can be paired with the gateway automatically.
func (a *Adapter) SupportsMCPPair() bool { return MCPPairSupported(a.site.Provider) }

// mcpPairLocks serializes pairing runs per computer: they share the pac-mcp tab.
var mcpPairLocks sync.Map

// mcpPairPrelude is what each in-page helper starts with (page.evaluate sends a function's own text, so every helper
// carries its own): word normalizing, visibility, the open dialog to look in first, and clearing earlier marks.
const mcpPairPrelude = `
  // Icon glyphs (private use area) and zero-width characters are not words: Claude's menu items read
  // "\ue099 Add custom connector".
  const __norm = t => String(t || "").replace(/[\uE000-\uF8FF\u200B-\u200D\u2060\uFEFF]/g, " ").replace(/\s+/g, " ").trim();
  const __shownBox = el => {
    if (!el || el.getAttribute("aria-hidden") === "true") return false;
    if (typeof el.closest === "function" && el.closest("[inert]")) return false;
    if (typeof getComputedStyle === "function") {
      const cs = getComputedStyle(el);
      if (cs && (cs.visibility === "hidden" || cs.display === "none")) return false;
    }
    if (typeof el.getBoundingClientRect === "function") {
      const r = el.getBoundingClientRect();
      if (r.width === 0 && r.height === 0) return false;
    }
    if (typeof el.getClientRects === "function" && el.getClientRects().length === 0) return false;
    return true;
  };
  const __visible = el => {
    if (!__shownBox(el)) return false;
    if (el.disabled || el.getAttribute("aria-disabled") === "true") return false;
    return true;
  };
  const __dialogs = Array.from(document.querySelectorAll('[role="dialog"], dialog, [aria-modal="true"]')).filter(__visible);
  const __scope = __dialogs.length ? __dialogs[__dialogs.length - 1] : document;
  const __boxChecked = (el) => {
    if (el.checked === true || el.getAttribute("aria-checked") === "true") return true;
    const wrap = typeof el.closest === "function" ? el.closest("label") : null;
    if (!wrap) return false;
    return Array.from(wrap.querySelectorAll('[role="checkbox"], input[type="checkbox"]'))
      .some(x => x.checked === true || x.getAttribute("aria-checked") === "true");
  };
  for (const e of document.querySelectorAll("[data-pac-mcp]")) e.removeAttribute("data-pac-mcp");
`

// mcpPairJS is the in-page helpers: __pairMark finds the first visible control whose words match one of the patterns
// (in the open dialog when there is one; optionally inside a row naming A.row; optionally only a menu button) and
// marks it for page.click; __pairField finds the text field for a connector's URL or name and marks it for page.fill,
// never a password, one-time-code, e-mail or hidden field; __pairUnchecked names an unticked risk acknowledgement,
// which is the owner's to tick.
const mcpPairJS = `
const __pairMark = (A) => {` + mcpPairPrelude + `
  if (A.dialogOnly && !__dialogs.length) return "";
  const pats = (A.pats || []).map(p => new RegExp("^(" + p + ")$", "i"));
  const ctrls = __scope.querySelectorAll('button, a, [role="button"], [role="menuitem"], [role="tab"], [role="option"], [role="link"]');
  for (const el of ctrls) {
    if (!__visible(el)) continue;
    if (A.menu && el.getAttribute("aria-haspopup") === null) continue;
    // ariaOnly: only a control whose own aria-label says it (an icon button), never one named by its text (a card's
    // "Add" or "Add <plugin> to Claude").
    const words = A.ariaOnly ? [__norm(el.getAttribute("aria-label"))].filter(Boolean)
      : [__norm(el.getAttribute("aria-label")), __norm(el.innerText || el.textContent)].filter(Boolean);
    if (!words.some(w => pats.some(p => p.test(w)))) continue;
    if (A.row) {
      let r = el.parentElement, hit = false;
      for (let d = 0; r && d < 6; d++, r = r.parentElement) {
        if (__norm(r.innerText || r.textContent).toLowerCase().includes(String(A.row).toLowerCase())) { hit = true; break; }
      }
      if (!hit) continue;
    }
    el.setAttribute("data-pac-mcp", "click");
    return '[data-pac-mcp="click"]';
  }
  return "";
};
const __pairField = (kind) => {` + mcpPairPrelude + `
  const want = kind === "url" ? /(url|server|endpoint|address|地址|服务器|網址|网址)/i : /(name|名称|名字|名稱)/i;
  const never = /(password|passwd|otp|one-time|2fa|totp|passkey|e-?mail|邮箱|密码|验证码)/i;
  for (const el of __scope.querySelectorAll("input, textarea")) {
    const type = String(el.getAttribute("type") || "text").toLowerCase();
    if (!["text", "url", "search"].includes(type) && String(el.tagName).toLowerCase() !== "textarea") continue;
    if (!__visible(el) || el.readOnly) continue;
    let label = [el.getAttribute("name"), el.getAttribute("id"), el.getAttribute("placeholder"), el.getAttribute("aria-label"),
      el.getAttribute("autocomplete")].map(__norm).join(" ");
    // Its label: a wrapping <label>, el.labels, a <label for> naming its id (compared, not put into a selector), and
    // what aria-labelledby points at.
    const labs = [];
    const wrap = typeof el.closest === "function" ? el.closest("label") : null;
    if (wrap) labs.push(wrap);
    for (const l of Array.from(el.labels || [])) labs.push(l);
    const id = el.getAttribute("id");
    if (id) for (const l of document.querySelectorAll("label[for]")) if (l.getAttribute("for") === id) labs.push(l);
    for (const ref of String(el.getAttribute("aria-labelledby") || "").split(/\s+/).filter(Boolean)) {
      const r = typeof document.getElementById === "function" ? document.getElementById(ref) : null;
      if (r) labs.push(r);
    }
    for (const l of labs) label += " " + __norm(l.innerText || l.textContent);
    if (never.test(label)) continue;
    if (kind === "url" && type === "url") { el.setAttribute("data-pac-mcp", "field"); return '[data-pac-mcp="field"]'; }
    // A server URL field is often known only by its example address ("https://mcp.example.com/mcp").
    const urlHint = kind === "url" && /^\s*https?:\/\//i.test(String(el.getAttribute("placeholder") || ""));
    if (!urlHint && !want.test(label)) continue;
    if (kind === "name" && /(url|server|地址)/i.test(label)) continue;
    el.setAttribute("data-pac-mcp", "field");
    return '[data-pac-mcp="field"]';
  }
  return "";
};
const __pairHas = (A) => {` + mcpPairPrelude + `
  if (A.dialogOnly && !__dialogs.length) return false;
  const pats = (A.pats || []).map(p => new RegExp("^(" + p + ")$", "i"));
  const ctrls = __scope.querySelectorAll('button, a, [role="button"], [role="menuitem"], [role="tab"], [role="option"], [role="link"]');
  for (const el of ctrls) {
    if (A.includeDisabled ? !__shownBox(el) : !__visible(el)) continue;
    const words = [__norm(el.getAttribute("aria-label")), __norm(el.innerText || el.textContent)].filter(Boolean);
    if (words.some(w => pats.some(p => p.test(w)))) return true;
  }
  return false;
};
const __pairPluginLink = (name) => {` + mcpPairPrelude + `
  const want = __norm(name).toLowerCase();
  if (!want) return "";
  for (const a of document.querySelectorAll('a[href^="/plugins/plugin_"]')) {
    if (!__visible(a)) continue;
    if (__norm(a.innerText || a.textContent).toLowerCase() === want) {
      a.setAttribute("data-pac-mcp", "plugin");
      return '[data-pac-mcp="plugin"]';
    }
  }
  return "";
};
const __pairConsentBox = (A) => {` + mcpPairPrelude + `
  if (!A || (A.family !== "gemini" && A.family !== "chatgpt") || !__dialogs.length) return "";
  const dlg = __scope;
  const dlgText = __norm(dlg.innerText || dlg.textContent);
  if (A.family === "gemini" && (!A.serverURL || !dlgText.toLowerCase().includes(String(A.serverURL).toLowerCase()))) return "";
  const pat = A.family === "gemini"
    ? /(understand and accept|security and privacy risks|custom (connected )?app|\u4e86\u89e3\u5e76\u63a5\u53d7|\u5b89\u5168\u548c\u9690\u79c1\u98ce\u9669|\u81ea\u5b9a\u4e49\u5e94\u7528)/i
    : /(understand.*continue|trust|risk|\u6211\u5df2\u4e86\u89e3.*\u7ee7\u7eed|\u4fe1\u4efb|\u98ce\u9669)/i;
  const boxes = Array.from(dlg.querySelectorAll('[role="checkbox"]')).concat(Array.from(dlg.querySelectorAll('input[type="checkbox"]')));
  for (const el of boxes) {
    if (!__visible(el) || __boxChecked(el)) continue;
    let r = el.parentElement, text = __norm(el.getAttribute("aria-label") || "");
    for (const ref of String(el.getAttribute("aria-labelledby") || "").split(/\s+/).filter(Boolean)) {
      const n = typeof document.getElementById === "function" ? document.getElementById(ref) : null;
      if (n) text += " " + __norm(n.innerText || n.textContent);
    }
    for (let d = 0; r && d < 4; d++, r = r.parentElement) {
      const rt = __norm(r.innerText || r.textContent);
      if (rt) { text += " " + rt; break; }
    }
    if (pat.test(text) || pat.test(dlgText)) {
      el.setAttribute("data-pac-mcp", "consent");
      return '[data-pac-mcp="consent"]';
    }
  }
  return "";
};
const __pairHasVisibleDialog = () => {` + mcpPairPrelude + `
  return __dialogs.length > 0;
};
const __pairUnchecked = () => {` + mcpPairPrelude + `
  for (const el of __scope.querySelectorAll('input[type="checkbox"], [role="checkbox"]')) {
    if (!__visible(el) || __boxChecked(el)) continue;
    let r = el.parentElement, text = "";
    for (let d = 0; r && d < 4; d++, r = r.parentElement) { text = __norm(r.innerText || r.textContent); if (text) break; }
    if (/(trust|understand|risk|acknowledge|信任|了解|风险)/i.test(text)) return text.slice(0, 60);
  }
  return "";
};
`

// mcpPairBeginBody is the first step (ARGS: family, origin, paths, markers, serverURL, issuerOrigin, name, gemini
// target). It answers {state, origin, path, detail, settings}.
const mcpPairBeginBody = `
const sleep = (ms) => new Promise(r => setTimeout(r, ms));
const here = async () => await page.evaluate(() => ({ origin: String(location.origin || ""), path: String(location.pathname || "") })).catch(() => ({ origin: "", path: "" }));
const stop = (state, detail) => ({ state, detail: detail || "", settings: settingsURL });
let settingsURL = ARGS.origin + ARGS.paths[0];
let prefix = "";
if (ARGS.family === "gemini") {
  if (!ARGS.targetEmail) return stop("wrong_account", "no_email");
  const acct = await __ensureGeminiAccount(page, ARGS.targetEmail, ARGS.authUser, ARGS.paths[0], false);
  if (!acct || acct.error) {
    const e = (acct && acct.error) || "auth";
    return stop(e === "human check" ? "human_check" : e === "busy" ? "browser_busy" : e === "account mismatch" ? "wrong_account" : "signed_out", e);
  }
  prefix = acct.prefix || "";
  settingsURL = ARGS.origin + prefix + ARGS.paths[0];
}
// The connector page: the first of the paths that is recognized. The site's own sign-in is asked only once the tab is
// on the site (the pac-mcp tab starts blank or on the last account's site, where the check's fetch fails).
let scan = null;
let checked = false;
for (let i = 0; i < ARGS.paths.length; i++) {
  const p = ARGS.paths[i];
  if (i > 0 && ARGS.paths.slice(0, i).some(q => p.startsWith(q + "/"))) continue;
  if (ARGS.family !== "gemini" || i > 0) {
    await page.goto(ARGS.origin + prefix + p);
    await page.waitForLoadState("domcontentloaded").catch(() => {});
  }
  if (!checked) {
    checked = true;
    const at0 = await here();
    if (at0.origin !== ARGS.origin) return stop("signed_out", "left_site");
    const signedIn = await page.evaluate(() => SIGNED_IN).catch(() => true);
    if (!signedIn) return stop("signed_out");
  }
  await page.waitForFunction((m) => {
    const t = String(document.body ? document.body.innerText : "");
    return m.some(x => new RegExp(x, "i").test(t));
  }, ARGS.markers, { timeout: 10000 }).catch(() => {});
  await sleep(600);
  scan = await page.evaluate(__mcpScan, ARGS).catch(() => null);
  if (scan && scan.error) return stop("human_check");
  if (scan && scan.recognized) { settingsURL = ARGS.origin + prefix + p; break; }
}
if (!scan || !scan.recognized) {
  const h = await here();
  if (h.origin !== ARGS.origin) return stop("signed_out", "left_site");
  return stop("unrecognized_layout", "settings");
}
// Already there: connected, or added and waiting for its sign-in.
const mine = (scan.connectors || []).find(c => (c.url && c.url.startsWith(ARGS.serverURL)) || String(c.name || "").toLowerCase() === ARGS.name.toLowerCase());
if (mine && mine.state === "connected") return stop("already_connected");
if (ARGS.family === "chatgpt" && scan.devMode === false) return stop("plan_blocked", "developer_mode_off");
// A popup the page opens for the sign-in is caught, so the sign-in runs in this tab where it can be checked.
const patchOpen = async () => {
  await page.evaluate(() => {
    if (window.__pacOpenPatched) return;
    window.__pacOpenPatched = true;
    window.__pacOpened = "";
    // A blank popup is opened first and pointed at the sign-in afterwards (popup.location.href = ...): the address
    // recorded is the first one that is not blank.
    const rec = (u) => { u = String(u || "").trim(); if (u && u !== "about:blank") window.__pacOpened = u; };
    window.open = function (u) {
      rec(u);
      const loc = {
        get href() { return window.__pacOpened || "about:blank"; },
        set href(v) { rec(v); },
        assign(v) { rec(v); },
        replace(v) { rec(v); },
        toString() { return window.__pacOpened || "about:blank"; },
      };
      return {
        closed: false, opener: window, close() {}, focus() {}, blur() {}, postMessage() {},
        document: { write() {}, writeln() {}, open() {}, close() {}, title: "" },
        get location() { return loc; },
        set location(v) { rec(v); },
      };
    };
  }).catch(() => {});
};
const click = async (pats, row, menu, dialogOnly) => {
  await patchOpen();
  const sel = await page.evaluate(__pairMark, { pats, row: row || "", menu: !!menu, dialogOnly: !!dialogOnly }).catch(() => "");
  if (!sel) return false;
  await page.click(sel);
  await sleep(900);
  return true;
};
const clickAria = async (pats) => {
  await patchOpen();
  const sel = await page.evaluate(__pairMark, { pats, ariaOnly: true }).catch(() => "");
  if (!sel) return false;
  await page.click(sel);
  await sleep(900);
  return true;
};
const fill = async (kind, value) => {
  const sel = await page.evaluate(__pairField, kind).catch(() => "");
  if (!sel) return false;
  await page.fill(sel, value);
  await sleep(250);
  return true;
};
const W = {
  addCustom: "add custom connector|add a custom connector|add custom app|add a custom app|create custom app|create a custom app|add custom mcp server|add custom mcp|create custom connector|添加自定义连接器|添加自定义应用|创建自定义应用|建立自訂應用程式|添加自定义 ?mcp ?服务器|新增自訂 ?mcp ?伺服器|添加自訂連接器",
  add: "add|\\+ ?add|add connector|add plugin|新增|添加",
  addAria: "add|添加",
  customTab: "custom apps|custom connectors|自定义应用|自定义连接器",
  cont: "continue|next|继续|下一步",
  submit: "add|save|create|create as a plugin|create plugin|connect|添加|保存|创建|创建为插件|创建插件|连接|关联",
  connect: "connect|set up|continue connecting(?: app)?|连接|去连接|继续连接(?:应用)?|关联|安装|install",
  continueConnect: "continue to .+|继续连接到.+",
  disconnect: "disconnect|断开连接|断开",
  create: "create|create app|create connector|new connector|创建",
};
let handledExisting = false;
if (!mine && ARGS.family === "chatgpt") {
  const pluginSel = await page.evaluate(__pairPluginLink, ARGS.name).catch(() => "");
  if (pluginSel) {
    await patchOpen();
    await page.click(pluginSel);
    const dEnd = Date.now() + 6000;
    let sawDetail = false;
    while (Date.now() < dEnd) {
      const h = await here();
      const hasConn = await page.evaluate(__pairHas, { pats: [W.connect] }).catch(() => false);
      const hasDisc = await page.evaluate(__pairHas, { pats: [W.disconnect] }).catch(() => false);
      if (h.path.startsWith("/plugins/plugin_") && (hasConn || hasDisc)) {
        sawDetail = true;
        if (hasDisc && !hasConn) return stop("already_connected");
        break;
      }
      await sleep(300);
    }
    if (!sawDetail) return stop("unrecognized_layout", "plugin_detail");
    if (!(await click([W.connect]))) return stop("unrecognized_layout", "no_connect");
    handledExisting = true;
  }
}
if (!mine && !handledExisting) {
  if (ARGS.family === "gemini") await click([W.customTab]);
  let opened = await click([W.addCustom]);
  if (!opened && (ARGS.family === "claude" || ARGS.family === "chatgpt")) {
    // The Add menu: a menu button first; else only an icon button whose aria-label is exactly "Add".
    let menu = await click([W.add], "", true);
    if (!menu) menu = await clickAria([W.addAria]);
    opened = menu && (await click([W.addCustom]));
  }
  if (!opened && ARGS.family === "chatgpt") opened = await click([W.create]);
  if (!opened) return stop(ARGS.family === "chatgpt" ? "plan_blocked" : "unrecognized_layout", "no_add_control");
  if (!(await fill("url", ARGS.serverURL))) return stop("unrecognized_layout", "no_url_field");
  await fill("name", ARGS.name);
  if (ARGS.family === "chatgpt") {
    const cs = await page.evaluate(__pairConsentBox, { family: ARGS.family, serverURL: ARGS.serverURL }).catch(() => "");
    if (cs) { await page.click(cs); await sleep(400); }
  }
  let clickedCont = false;
  const hasCont = await page.evaluate(__pairHas, { pats: [W.cont], dialogOnly: true, includeDisabled: true }).catch(() => false);
  if (hasCont) {
    const endC = Date.now() + 3000;
    while (Date.now() < endC) {
      if (await click([W.cont], "", false, true)) { clickedCont = true; break; }
      await sleep(150);
    }
  }
  if (clickedCont) {
    // The second step renders after the service probes the server (seconds): wait for its name field, consent
    // dialog or submit button, or for the sign-in to start, or a human check.
    const end = Date.now() + 15000;
    while (Date.now() < end) {
      if (await page.evaluate(__pairField, "name").catch(() => "")) break;
      if (await page.evaluate(__pairMark, { pats: [W.submit], dialogOnly: true }).catch(() => "")) break;
      if (await page.evaluate(__pairConsentBox, { family: ARGS.family, serverURL: ARGS.serverURL }).catch(() => "")) break;
      if ((await here()).origin !== ARGS.origin) break;
      if (await page.evaluate(() => String(window.__pacOpened || "")).catch(() => "")) break;
      const hc = await page.evaluate(__mcpScan, ARGS).catch(() => null);
      if (hc && hc.error) return stop("human_check");
      await sleep(400);
    }
  }
  const oauthStarted = (await here()).origin !== ARGS.origin || !!(await page.evaluate(() => String(window.__pacOpened || "")).catch(() => ""));
  if (!oauthStarted) {
    // The service fills in a name of its own in step 2: replace it when present.
    if (clickedCont) await fill("name", ARGS.name);
    if (ARGS.family === "gemini" || ARGS.family === "chatgpt") {
      const cs2 = await page.evaluate(__pairConsentBox, { family: ARGS.family, serverURL: ARGS.serverURL }).catch(() => "");
      if (cs2) { await page.click(cs2); await sleep(400); }
    }
    const ack = await page.evaluate(__pairUnchecked).catch(() => "");
    if (ack) return stop("unrecognized_layout", "needs_acknowledgement");
    const hasSub = await page.evaluate(__pairHas, { pats: [W.submit], dialogOnly: true, includeDisabled: true }).catch(() => false);
    const subEnd = Date.now() + 3000;
    let submitted = false;
    while (true) {
      if (await click([W.submit])) { submitted = true; break; }
      if (!hasSub || Date.now() >= subEnd) break;
      await sleep(200);
    }
    if (!submitted) return stop("unrecognized_layout", "no_submit");
    await sleep(800);
  }
}
// Gemini opens Google's Account Linking usage notice in a cross-origin myaccount.google.com iframe after
// Connect: document.querySelector cannot cross its boundary, so act through ego-browser's subtree snapshot.
let lastGalAgreeAt = 0;
let galScrollClicks = 0;
const hasGoogleLinking = () => page.evaluate(() =>
  Array.from(document.querySelectorAll("iframe[src]")).some(f => {
    try {
      const u = new URL(f.getAttribute("src") || f.src || "", location.href);
      return u.hostname === "myaccount.google.com" && /^\/(?:u\/\d+\/)?accountlinking\/usage\/notice\b/i.test(u.pathname);
    } catch (e) { return false; }
  })
).catch(() => false);
const stepGoogleLinking = async () => {
  if (ARGS.family !== "gemini" || typeof page.snapshot !== "function") return false;
  if (!(await hasGoogleLinking())) return false;
  const snap = await page.snapshot().catch(() => "");
  const fm = snap && snap.match(/iframe \[ref=(\d+),[^\]]*url=https:\/\/myaccount\.google\.com\/(?:u\/\d+\/)?accountlinking\/usage\/notice\b[^\n]*/i);
  if (!fm) return true;
  const sub = await page.snapshot({ scope: "subtree", root: "@" + fm[1] }).catch(() => "");
  if (!sub) return true;
  const btns = [];
  const lines = sub.split(/\r?\n/);
  for (let i = 0; i < lines.length; i++) {
    const m = lines[i].match(/^(\s*)button(?:\s+"([^"]*)")?\s+\[ref=(\d+)([^\]]*)\]/);
    if (!m) continue;
    let label = m[2] || ((m[4].match(/name="([^"]*)"/) || [])[1] || "");
    if (!label) {
      const indent = m[1].length;
      for (let j = i + 1; j < lines.length; j++) {
        const lm = lines[j].match(/^(\s*)(.*)$/);
        if (!lm || lm[1].length <= indent) break;
        const tm = lm[2].match(/^text\s+"([^"]*)"$/);
        if (tm && tm[1]) { label = tm[1]; break; }
      }
    }
    btns.push({ ref: "@" + m[3], label: label.trim() });
  }
  const scrollRe = /^(?:scroll down|scroll to bottom|向下滚动|往下滚动|向下捲動|捲動至底部)$/i;
  const agreeRe = /^(?:agree and continue|agree & continue|同意并继续|同意並繼續|我同意并继续|我同意並繼續|同意并关联|同意並關聯|同意并连接)$/i;
  const sb = btns.find(b => scrollRe.test(b.label));
  if (sb && galScrollClicks < 6) {
    galScrollClicks++;
    await page.click(sb.ref).catch(() => {});
    await sleep(350);
    return true;
  }
  const ab = btns.find(b => agreeRe.test(b.label));
  if (ab && Date.now() - lastGalAgreeAt >= 2500) {
    lastGalAgreeAt = Date.now();
    await page.click(ab.ref).catch(() => {});
    await sleep(700);
    return true;
  }
  return true;
};

// The sign-in: this tab goes to the gateway, or a popup URL was caught; ChatGPT may first probe DCR and ask
// "Continue to <name>" or place the new plugin in the sidebar; else the connector's own Connect starts it.
const waitOAuth = async (ms) => {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    const h = await here();
    if (h.origin === ARGS.issuerOrigin) return { here: h };
    const o = await page.evaluate(() => String(window.__pacOpened || "")).catch(() => "");
    if (o) return { opened: o };
    const hc = await page.evaluate(__mcpScan, ARGS).catch(() => null);
    if (hc && hc.error) return { human: true };
    if (ARGS.family === "gemini") await stepGoogleLinking();
    await sleep(500);
  }
  return {};
};
let w = {};
if (ARGS.family === "chatgpt" && !handledExisting) {
  const postStart = Date.now();
  const postEnd = postStart + 22000;
  let continued = false;
  while (Date.now() < postEnd) {
    const h = await here();
    if (h.origin === ARGS.issuerOrigin) { w = { here: h }; break; }
    const o = await page.evaluate(() => String(window.__pacOpened || "")).catch(() => "");
    if (o) { w = { opened: o }; break; }
    const hc = await page.evaluate(__mcpScan, ARGS).catch(() => null);
    if (hc && hc.error) { w = { human: true }; break; }
    if (!continued) {
      if (await click([W.continueConnect], "", false, true)) {
        continued = true;
        await sleep(600);
        continue;
      }
      const hasDlg = await page.evaluate(__pairHasVisibleDialog).catch(() => true);
      if (!hasDlg && Date.now() - postStart >= 2000) {
        const pluginSel = await page.evaluate(__pairPluginLink, ARGS.name).catch(() => "");
        if (pluginSel) {
          await patchOpen();
          await page.click(pluginSel);
          continued = true;
          const dEnd = Date.now() + 5000;
          while (Date.now() < dEnd) {
            if (await click([W.connect])) break;
            await sleep(300);
          }
          continue;
        }
      }
    }
    await sleep(500);
  }
  if (!w.here && !w.opened && !w.human) w = await waitOAuth(1000);
} else {
  w = await waitOAuth(ARGS.family === "gemini" ? 25000 : 15000);
}
if (!w.here && !w.opened && !w.human) {
  const cur = await here();
  if (cur.origin && cur.origin !== ARGS.origin && cur.origin !== ARGS.issuerOrigin) {
    return { state: "origin_mismatch", origin: cur.origin, path: cur.path, settings: settingsURL };
  }
  if (ARGS.family === "gemini" && await hasGoogleLinking()) {
    w = await waitOAuth(10000);
  } else {
    await click([W.connect], ARGS.name);
    w = await waitOAuth(ARGS.family === "gemini" ? 20000 : 15000);
  }
}
if (!w.here && !w.opened && !w.human) {
  const cur = await here();
  if (cur.origin && cur.origin !== ARGS.origin && cur.origin !== ARGS.issuerOrigin) {
    return { state: "origin_mismatch", origin: cur.origin, path: cur.path, settings: settingsURL };
  }
}
if (w.human) return stop("human_check");
if (w.opened) {
  let u = null;
  const base = await Promise.resolve().then(() => page.url()).catch(() => ARGS.origin);
  try { u = new URL(w.opened, base || ARGS.origin); } catch (e) { u = null; }
  if (!u) return stop("unrecognized_layout", "bad_popup_url");
  // The gateway itself, or the agent's own site relaying to it (an OAuth start URL that redirects): only those are
  // navigated to, and no code exists before the gateway's own page is checked below. Any other host stops here.
  if (u.origin !== ARGS.issuerOrigin && u.origin !== ARGS.origin) return { state: "origin_mismatch", origin: u.origin, path: u.pathname, settings: settingsURL };
  await page.goto(u.href);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
} else if (!w.here) {
  return stop("unrecognized_layout", "no_oauth");
}
await page.waitForLoadState("domcontentloaded").catch(() => {});
const at = await page.evaluate(() => ({
  origin: String(location.origin || ""),
  path: String(location.pathname || ""),
  form: !!document.querySelector('form[action="/oauth/authorize"] input[name="pair_code"]'),
  staleClient: /unknown client/i.test(String(document.body && document.body.innerText || "")),
})).catch(() => ({ origin: "", path: "", form: false, staleClient: false }));
if (at.origin !== ARGS.issuerOrigin) return { state: "origin_mismatch", origin: at.origin, path: at.path, settings: settingsURL };
if (at.path !== "/oauth/authorize" || !at.form) return { state: "unrecognized_layout", detail: at.staleClient ? "stale_client" : "gateway_page", origin: at.origin, path: at.path, settings: settingsURL };
return { state: "authorize", origin: at.origin, path: at.path, settings: settingsURL };
`

// mcpPairFinishBody is the second step (ARGS: issuerOrigin, code). The origin check, the typing and the submit happen
// in one evaluation of the page itself: a code is typed only into the gateway's own form, on the gateway's origin.
const mcpPairFinishBody = `
const sleep = (ms) => new Promise(r => setTimeout(r, ms));
const put = await page.evaluate((A) => {
  const out = { origin: String(location.origin || ""), path: String(location.pathname || "") };
  if (out.origin !== A.issuerOrigin || out.path !== "/oauth/authorize") return { ...out, state: "origin_mismatch" };
  const form = document.querySelector('form[action="/oauth/authorize"]');
  const field = form && form.querySelector('input[name="pair_code"]');
  if (!form || !field) return { ...out, state: "unrecognized_layout", detail: "no_code_field" };
  field.value = A.code;
  if (typeof form.requestSubmit === "function") form.requestSubmit(); else form.submit();
  return { ...out, state: "sent" };
}, { issuerOrigin: ARGS.issuerOrigin, code: ARGS.code }).catch(() => ({ state: "failed", detail: "evaluate" }));
if (put.state !== "sent") return { state: put.state, origin: put.origin || "", path: put.path || "", detail: put.detail || "" };
const end = Date.now() + ARGS.waitMS;
while (Date.now() < end) {
  await sleep(500);
  const h = await page.evaluate(() => ({
    origin: String(location.origin || ""),
    path: String(location.pathname || ""),
    err: !!document.querySelector("p.err"),
  })).catch(() => null);
  if (!h) continue;
  if (h.origin && h.origin !== ARGS.issuerOrigin) return { state: "submitted", origin: h.origin, path: h.path };
  if (h.err) return { state: "code_rejected", origin: h.origin, path: h.path };
}
return { state: "failed", detail: "no_redirect" };
`

type mcpPairAnswer struct {
	State    string `json:"state"`
	Origin   string `json:"origin"`
	Path     string `json:"path"`
	Detail   string `json:"detail"`
	Settings string `json:"settings"`
}

func (ans mcpPairAnswer) stage() provider.MCPPairStage {
	return provider.MCPPairStage{State: provider.MCPPairState(ans.State), Origin: provider.OriginOf(ans.Origin),
		Path: provider.SanitizeProbePath(ans.Path), SettingsURL: ans.Settings, Detail: clipPairDetail(ans.Detail)}
}

func clipPairDetail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// mcpPairBeginScript is the first step's script for this adapter's site and credential.
func (a *Adapter) mcpPairBeginScript(credential string, req provider.MCPPairRequest) (string, bool) {
	family := mcpPairFamily(a.site.Provider)
	if family == "" {
		return "", false
	}
	origin := siteOrigin(a.site.AppURL)
	signedIn := `Promise.resolve(true)`
	if r, ok := a.site.impl.(siteMCPReader); ok {
		signedIn = r.mcpSignedInJS()
	} else if family == "chatgpt" {
		signedIn = dotsSite{}.mcpSignedInJS()
	}
	paths := mcpPairPaths[a.site.Provider]
	args := map[string]any{"family": family, "origin": origin, "paths": paths, "markers": mcpPairMarkers(family),
		"serverURL": req.ServerURL, "issuerOrigin": req.IssuerOrigin, "name": req.Name}
	helpers := ""
	if family == "gemini" {
		target := a.geminiTarget(credential)
		args["origin"] = geminiOrigin
		args["targetEmail"], args["authUser"] = target.wantEmail(), target.authUser
		helpers = geminiEnsureAccountHelpersJS()
	}
	argv, _ := json.Marshal(args)
	body := strings.Replace(mcpPairBeginBody, "SIGNED_IN", signedIn, 1)
	return fmt.Sprintf("const ARGS = %s;\n%s\n%s\n%s\n%s", argv, mcpScanJS, mcpPairJS, helpers, body), true
}

func mcpPairFinishScript(req provider.MCPPairRequest, code string) string {
	argv, _ := json.Marshal(map[string]any{"issuerOrigin": req.IssuerOrigin, "code": code,
		"waitMS": int(mcpFinishWait / time.Millisecond)})
	return fmt.Sprintf("const ARGS = %s;\n%s", argv, mcpPairFinishBody)
}

// BeginMCPPair adds the gateway as a connector and follows its sign-in to the gateway's authorization page
// (provider.MCPAutoPairer). It types the connector's name and URL and nothing else.
func (a *Adapter) BeginMCPPair(ctx context.Context, credential string, req provider.MCPPairRequest) (provider.MCPPairStage, error) {
	if err := provider.CheckMCPPairRequest(req); err != nil {
		return provider.MCPPairStage{State: provider.MCPPairFailed}, err
	}
	script, ok := a.mcpPairBeginScript(credential, req)
	if !ok {
		return provider.MCPPairStage{State: provider.MCPPairUnsupported}, &provider.Error{Code: provider.CodeUnavailable}
	}
	var ans mcpPairAnswer
	if err := a.mcpPairRun(ctx, credential, script, &ans); err != nil {
		return provider.MCPPairStage{}, err // RunMCPAutoPair names the state from the error's code
	}
	return ans.stage(), nil
}

// FinishMCPPair types code into the gateway's authorization form, only on the gateway's own origin, and waits for the
// browser to go back to the agent (provider.MCPAutoPairer).
func (a *Adapter) FinishMCPPair(ctx context.Context, credential string, req provider.MCPPairRequest, code string) (provider.MCPPairStage, error) {
	if err := provider.CheckMCPPairRequest(req); err != nil {
		return provider.MCPPairStage{State: provider.MCPPairFailed}, err
	}
	if mcpPairFamily(a.site.Provider) == "" {
		return provider.MCPPairStage{State: provider.MCPPairUnsupported}, &provider.Error{Code: provider.CodeUnavailable}
	}
	var ans mcpPairAnswer
	if err := a.mcpPairRun(ctx, credential, mcpPairFinishScript(req, code), &ans); err != nil {
		return provider.MCPPairStage{}, err // RunMCPAutoPair names the state from the error's code
	}
	return ans.stage(), nil
}

// mcpPairRun runs a pairing script in the computer's pac-mcp tab.
func (a *Adapter) mcpPairRun(ctx context.Context, credential, script string, out any) error {
	if a.driver == nil {
		return &provider.Error{Code: provider.CodeUpstreamError}
	}
	cred, err := ParseCredential(credential)
	if err != nil {
		return err
	}
	mu, _ := mcpPairLocks.LoadOrStore(cred.MachineID+"\x00"+cred.Backend+"\x00"+cred.ProfileID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	res, err := a.driver.Run(ctx, RunRequest{MachineID: cred.MachineID, Backend: cred.Backend, ProfileID: cred.ProfileID,
		Slot: mcpPairSlot, Script: script, TimeoutMS: int(mcpPairTimeout / time.Millisecond)})
	if err != nil {
		return classifyDriverError(ctx, err)
	}
	if strings.TrimSpace(res.Error) != "" {
		if isBrowserTimeoutOrBusy(res.Error) {
			return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true}
		}
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	payload := scriptValue(res.Output)
	if payload == "" || json.Unmarshal([]byte(payload), out) != nil {
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	return nil
}
