// A small simulation of chatgpt.com (2026-12-08, as read on a real page): enough DOM for the send script's own
// selectors, and the page's behaviour the scripts depend on. Run: node sim.mjs <script file> <scenario>.
//   - The bare home page (https://chatgpt.com/) draws no 聊天 / 工作 switch (its default -wm view); the same page
//     opened with a query (?model=auto, ?hints=research, ?model=<slug>) draws div[role=group][aria-label=撰写器模式]
//     with 聊天 / 工作 buttons (aria-pressed).
//   - The composer's "+" (aria-label 添加文件等内容) opens a floating overlay of plain buttons (no role=menu), Deep
//     Research's reading 深度研究 then a subtitle; choosing it puts an inline mention <span data-appearance=
//     inline-mention data-prompt-link-href=app://connector_openai_deep_research>深度研究</span> into the editor's <p>.
//     page.fill rewrites the whole editor (the mention gone); keyboard.insertText adds at the caret (its end).
// The "slider" scenarios are the page as its owner described it on 2027-01-01 (its markup is assumed, not read):
//   - The home page may be in Codex mode ("codex"; "codexstuck": its switch does not take), whose effort slider ends in
//     Ultra; a chat page (/c/<id>) never is.
//   - In chat mode the picker holds the models and an effort slider; its 6th stop is Pro ("nopro": 5 stops) and the
//     button then reads "6.3 Astra Pro". "othermodel": another model is selected at first, "atpro": Pro is.
//   - The first send with Pro opens a dialog ("dialog"; "dialogempty": it empties the composer, too) and sends only
//     after 知道了. The composer's draft outlives a reload.
import fs from "node:fs";

const [, , scriptPath, scenario] = process.argv;
const script = fs.readFileSync(scriptPath, "utf8");
const log = [];

class El {
  constructor(tag, attrs = {}, kids = []) {
    this.tagName = tag.toUpperCase();
    this.attrs = { ...attrs };
    this.children = [];
    this.parentElement = null;
    this.text = "";
    this.onclick = null;
    for (const k of kids) this.append(k);
  }
  append(k) {
    if (typeof k === "string") { if (this.tagName === "P") k = new Txt(k); else { this.text += k; return; } }
    k.parentElement = this;
    this.children.push(k);
  }
  remove() {
    if (!this.parentElement) return;
    this.parentElement.children = this.parentElement.children.filter(c => c !== this);
    this.parentElement = null;
  }
  get id() { return this.attrs.id || ""; }
  get nodeType() { return 1; }
  get attributes() { return Object.entries(this.attrs).map(([name, value]) => ({ name, value })); }
  removeAttribute(n) { delete this.attrs[n]; }
  get innerText() { return this.text || this.children.map(c => c.innerText).filter(Boolean).join(this.tagName === "P" ? "" : "\n"); }
  focus() {}
  get value() { return undefined; }
  get disabled() { return "disabled" in this.attrs; }
  get hiddenHere() { for (let e = this; e; e = e.parentElement) if (e.attrs && "data-sim-hidden" in e.attrs) return true; return false; }
  get offsetWidth() { return this.hiddenHere ? 0 : 10; }
  get offsetHeight() { return this.hiddenHere ? 0 : 10; }
  getClientRects() { return this.hiddenHere ? [] : [1]; }
  getAttribute(n) { return n in this.attrs ? String(this.attrs[n]) : null; }
  setAttribute(n, v) { this.attrs[n] = String(v); }
  hasAttribute(n) { return n in this.attrs; }
  click() { log.push("click " + (this.attrs["aria-label"] || this.innerText.split("\n")[0])); if (this.onclick) this.onclick(); }
  dispatchEvent() { return true; }
  *walk() { for (const c of this.children) { if (c instanceof Txt) continue; yield c; yield* c.walk(); } }
  querySelectorAll(sel) { return [...this.walk()].filter(e => matches(e, sel)); }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  closest(sel) { for (let e = this; e; e = e.parentElement) if (e.tagName !== "#ROOT" && matches(e, sel)) return e; return null; }
}
class Txt { constructor(t) { this.data = t; this.parentElement = null; this.children = []; this.tagName = "#TEXT"; } get innerText() { return this.data; } *walk() {} }
const h = (tag, attrs, ...kids) => new El(tag, attrs, kids);

// Selectors: lists of descendant chains of compound selectors (tag, #id, .class, [a], [a="v"], [a^="v"], [a="v" i]).
const splitTop = (s, ch) => { const out = []; let d = 0, q = false, cur = ""; for (const c of s) { if (c === '"') q = !q; if (!q && c === "[") d++; if (!q && c === "]") d--; if (!q && !d && c === ch) { out.push(cur); cur = ""; } else cur += c; } out.push(cur); return out.map(x => x.trim()).filter(Boolean); };
const chainMatch = (e, parts) => {
  if (!compoundOk(e, parts[parts.length - 1])) return false;
  let i = parts.length - 2;
  for (let p = e.parentElement; p && i >= 0; p = p.parentElement) if (p.tagName !== "#ROOT" && compoundOk(p, parts[i])) i--;
  return i < 0;
};
const compoundOk = (e, s) => {
  if (s === "*") return true;
  // tag first, then the rest
  const tag = /^([a-zA-Z]+)/.exec(s);
  if (tag && e.tagName !== tag[1].toUpperCase()) return false;
  const rest = tag ? s.slice(tag[1].length) : s;
  const re = /#([\w-]+)|\.([\w-]+)|\[([\w-]+)(?:([\^*]?=)"([^"]*)"(\s+i)?)?\]/g;
  let m, pos = 0;
  while ((m = re.exec(rest))) {
    if (m.index !== pos) throw new Error("selector " + s);
    pos = re.lastIndex;
    if (m[1] && e.id !== m[1]) return false;
    if (m[2] && !String(e.attrs.class || "").split(/\s+/).includes(m[2])) return false;
    if (m[3]) {
      const v = e.getAttribute(m[3]);
      if (v === null) return false;
      if (m[4]) {
        const a = m[6] ? v.toLowerCase() : v, b = m[6] ? m[5].toLowerCase() : m[5];
        if (m[4] === "=" ? a !== b : m[4] === "*=" ? !a.includes(b) : !a.startsWith(b)) return false;
      }
    }
  }
  if (pos !== rest.length) throw new Error("selector " + s);
  return true;
};
const matches = (e, sel) => splitTop(sel, ",").some(alt => chainMatch(e, splitTop(alt, " ")));

// The page.
const ORIGIN = "https://chatgpt.com";
const st = { loseMention: scenario.includes("lose"), echoPrefix: scenario.includes("bareecho") ? "" : "$app ", noPill: scenario.includes("nopill"), proByAddress: !scenario.includes("pro-submenu"), mode: "work", label: "gpt-6.2-astra-wm", sent: "", conv: "", pill: false, toolHintSelects: scenario.includes("hintselects"), noPlus: scenario.includes("noplus") };
const slider = scenario.includes("slider");
Object.assign(st, { codex: scenario.includes("codex"), base: scenario.includes("othermodel") ? "6.2 Sol" : "6.3 Astra", effort: scenario.includes("atpro") ? 5 : 2, draft: "" });
const efforts = () => st.codex ? ["轻", "低", "中", "高", "超高", "Ultra"] : ["即时", "低", "中", "高", "超高", "Pro"].slice(0, scenario.includes("nopro") ? 5 : 6);
const pickerText = () => (st.codex ? "GPT-6.2 Sol" : st.base) + " " + efforts()[st.effort];
globalThis.window = globalThis;
globalThis.getSelection = () => ({ removeAllRanges() {}, addRange() {} });
globalThis.PointerEvent = class { constructor(t) { this.type = t; } };
globalThis.MouseEvent = globalThis.PointerEvent;
globalThis.location = { href: "about:blank", pathname: "" };
let root;
const render = (url) => {
  const u = new URL(url);
  location.href = url;
  location.pathname = u.pathname;
  const q = u.search.length > 1;
  if (q) {
    st.mode = "chat";
    const m = u.searchParams.get("model");
    st.label = m && m !== "auto" && (m !== "gpt-6-pro" || st.proByAddress) ? m : "gpt-6-2";
    if (u.searchParams.get("hints") === "research" && st.toolHintSelects) st.pill = true;
  } else if (u.pathname === "/") {
    st.mode = "work";
    st.label = "gpt-6.2-astra-wm";
    st.pill = false;
  }
  root = h("#root", {});
  const body = h("body", {});
  root.append(body);
  body.append(h("nav", {}, h("a", { href: "/c/11111111-2222-3333-4444-555555555555" }, "old chat"),
    // The sidebar's own menus, always mounted and hidden.
    h("div", { role: "menu", "data-sim-hidden": "" },
      h("div", { role: "menuitem", "aria-haspopup": "menu" }, "整理侧边栏"),
      h("div", { role: "menuitem", "aria-haspopup": "menu" }, "排序方式"),
      h("div", { role: "menuitemradio" }, "分项目显示"),
      h("div", { role: "menuitemradio", "data-testid": "model-switcher-gpt-6-pro" }, "最近更新"))));
  const header = h("header", {});
  body.append(header);
  if (slider) {
    const modeB = h("button", { "aria-haspopup": "menu", "aria-label": "当前模式：" + (st.codex ? "Codex" : "ChatGPT") }, st.codex ? "Codex" : "ChatGPT");
    modeB.onclick = () => {
      const rows = ["ChatGPT", "Codex"].map(n => h("div", { role: "menuitem" }, h("span", {}, n), h("span", {}, n === "Codex" ? "构建、调试和发布" : "创建、学习和探索")));
      rows[0].onclick = () => { closeMenus(); if (!scenario.includes("codexstuck")) { st.codex = false; render(ORIGIN + "/"); } };
      body.append(h("div", { role: "menu", "data-sim-menu": "" }, ...rows));
    };
    header.append(modeB);
    const picker = h("button", { "aria-haspopup": "menu", "aria-label": "选择 ChatGPT 模型" }, h("span", {}, pickerText()));
    const shown = () => { picker.children[0].text = pickerText(); };
    picker.onclick = () => {
      const rows = (st.codex ? ["GPT-6.2 Sol"] : ["6.3 Astra", "6.2 Sol"]).map(n => {
        const r = h("div", { role: "menuitemradio" }, n);
        r.onclick = () => { if (!st.codex) st.base = n; shown(); closeMenus(); };
        return r;
      });
      const s = h("span", { role: "slider", "aria-valuemin": "0", "aria-valuemax": String(efforts().length - 1), "aria-valuenow": String(st.effort) });
      s.onkey = (k) => {
        st.effort = Math.max(0, Math.min(efforts().length - 1, st.effort + (k === "ArrowRight" ? 1 : k === "ArrowLeft" ? -1 : 0)));
        s.attrs["aria-valuenow"] = String(st.effort);
        shown();
      };
      body.append(h("div", { role: "menu", "data-sim-menu": "" }, ...rows, s));
    };
    header.append(picker);
  }
  if (slider && (!q || u.pathname !== "/" || st.codex)) {
    // No 聊天 / 工作 switch here.
  } else if (slider) {
    header.append(h("div", { role: "group", "aria-label": "撰写器模式" }, h("button", { "aria-pressed": "true" }, "聊天"), h("button", { "aria-pressed": "false" }, "工作")));
  } else if (q) {
    const chat = h("button", { "aria-pressed": String(st.mode === "chat") }, "聊天");
    const work = h("button", { "aria-pressed": String(st.mode === "work") }, "工作");
    const lab = h("span", { "data-model-selection-label": st.label });
    work.onclick = () => { st.mode = "work"; st.label = "gpt-6.2-sol-wm"; work.attrs["aria-pressed"] = "true"; chat.attrs["aria-pressed"] = "false"; lab.attrs["data-model-selection-label"] = st.label; };
    chat.onclick = () => { st.mode = "chat"; st.label = "gpt-6-2"; chat.attrs["aria-pressed"] = "true"; work.attrs["aria-pressed"] = "false"; lab.attrs["data-model-selection-label"] = st.label; };
    header.append(h("div", { role: "group", "aria-label": "撰写器模式" }, chat, work));
    const picker = h("button", { "aria-haspopup": "menu", "aria-label": "选择 ChatGPT 模型" }, lab);
    const setLabel = (v) => { st.label = v; lab.attrs["data-model-selection-label"] = v; closeMenus(); };
    picker.onclick = () => {
      const more = h("div", { role: "menuitem", "aria-haspopup": "menu" }, "更多模型");
      more.onclick = () => {
        const pro = h("div", { role: "menuitemradio", "data-testid": "model-switcher-gpt-6-pro" }, "Pro");
        pro.onclick = () => setLabel("gpt-6-pro");
        body.append(h("div", { role: "menu", "data-sim-menu": "" }, pro));
      };
      const auto = h("div", { role: "menuitemradio", "data-testid": "model-switcher-gpt-6-2" }, "Auto");
      auto.onclick = () => setLabel("gpt-6-2");
      body.append(h("div", { role: "menu", "data-sim-menu": "" }, auto, more));
    };
    header.append(picker);
  } else {
    header.append(h("button", { "aria-haspopup": "menu", "aria-label": "选择 ChatGPT 模型" }, h("span", { "data-model-selection-label": st.label })));
  }
  const composer = h("div", { id: "prompt-textarea", class: "ProseMirror", contenteditable: "true" });
  const form = h("form", {}, composer);
  const showPill = () => {
    composer.children = [];
    composer.append(h("p", {}, h("span", { "app-mention-name": "app", "app-mention-path": "app://connector_openai_deep_research",
      "data-prompt-link-href": "app://connector_openai_deep_research", "data-prompt-link-label": "$app", "data-appearance": "inline-mention",
      "data-layout": "inline-flow", contenteditable: "false" }, "深度研究"), " "));
  };
  st.composer = composer;
  if (st.pill) showPill();
  if (st.draft) composer.append(h("p", {}, st.draft));
  if (!st.noPlus) {
    const plus = h("button", { "aria-label": "添加文件等内容", "data-state": "closed" });
    plus.onclick = () => {
      plus.attrs["data-state"] = "open";
      const items = h("div", { "data-mention-section-items": "true" },
        h("button", {}, h("span", {}, "添加照片和文件")),
        h("button", {}, h("span", {}, "创建图片"), h("span", {}, "可视化任何内容")),
        h("button", { "data-list-navigation-item": "true", "data-plugin-impression-id": "connector_openai_deep_research" }, h("span", {}, "深度研究"), h("span", {}, "获取详细报告")));
      items.children[2].onclick = () => { st.pill = true; if (!st.noPill) showPill(); overlay.remove(); plus.attrs["data-state"] = "closed"; };
      const overlay = h("div", { "data-composer-overlay-floating-ui": "true" }, h("div", { class: "composer-home-top-menu" },
        h("div", { "data-mention-list-scroll-area": "" }, h("div", { "data-mention-section-id": "chatgpt-primary" }, items))));
      body.append(overlay);
    };
    form.append(plus);
  }
  const send = h("button", { "data-testid": "send-button" });
  send.onclick = () => {
    if (slider && scenario.includes("dialog") && !st.confirmed && pickerText().endsWith("Pro")) {
      const ok = h("button", {}, "知道了");
      ok.onclick = () => { st.confirmed = true; dialog.remove(); send.onclick(); };
      const dialog = h("div", { role: "dialog" }, h("h2", {}, "Pro 的使用额度消耗速度更快"), ok);
      body.append(dialog);
      if (scenario.includes("dialogempty")) { composer.children = []; st.draft = ""; }
      return;
    }
    st.sentOn = slider ? pickerText() : "";
    st.draft = "";
    st.withTool = !!composer.querySelector('[data-prompt-link-href*="deep_research"]');
    st.sent = composer.innerText.replace(/^深度研究\s*/, "").trim();
    st.readBack = (st.withTool ? st.echoPrefix : "") + st.sent;
    st.conv = location.pathname.startsWith("/c/") ? location.pathname.slice(3) : "6b13aaaa-0000-83e8-0000-000000000001";
    st.origin = st.mode === "work" ? "tpp" : "";
    st.at = Date.now();
    location.pathname = "/c/" + st.conv;
    location.href = ORIGIN + location.pathname;
  };
  form.append(send);
  body.append(form);
  globalThis.document = { cookie: "", body, createRange: () => ({ selectNodeContents() {}, collapse() {} }), querySelectorAll: s => root.querySelectorAll(s), querySelector: s => root.querySelector(s) };
};
const insertAtEnd = (t) => {
  const c = st.composer;
  if (st.loseMention) { c.children = []; }
  let p = c.children[c.children.length - 1];
  if (!p) { p = h("p", {}); c.append(p); }
  p.append(t);
};
const closeMenus = () => { for (const m of document.querySelectorAll("[data-sim-menu], [data-composer-overlay-floating-ui]")) m.remove(); };
const resp = (j) => ({ ok: true, status: 200, json: async () => j, body: null, clone() { return this; } });
globalThis.fetch = async (u) => {
  u = String(u);
  if (u.includes("/api/auth/session")) return resp({ user: { id: "u" }, accessToken: "t" });
  if (u.includes("/backend-api/conversation/")) {
    return resp({ conversation_origin: st.origin, default_model_slug: st.label, current_node: "n1",
      mapping: { n1: { parent: null, message: { id: "m1", author: { role: "user" }, content: { content_type: "text", parts: [st.readBack] }, create_time: st.at / 1000 } } } });
  }
  if (slider && u.includes("/backend-api/models")) return resp({ models: [{ slug: "gpt-6-3-astra", title: "6.3 Astra" }, { slug: "gpt-6-2-sol", title: "6.2 Sol" }] });
  return { ok: false, status: 404, json: async () => ({}), body: null, clone() { return this; } };
};
const realSetTimeout = setTimeout;
globalThis.setTimeout = (f) => realSetTimeout(f, 0);
const sel = s => { if (!s.startsWith("loc=css:")) throw new Error("locator " + s); return s.slice(8); };
const page = {
  goto: async (u) => { log.push("goto " + u); render(u); },
  waitForLoadState: async () => {},
  evaluate: async (fn, arg) => fn(arg),
  click: async (s) => { const e = document.querySelector(sel(s)); if (!e) throw new Error("no element " + s); e.click(); },
  fill: async (s, text) => { const e = document.querySelector(sel(s)); e.children = []; e.text = ""; e.append(h("p", {}, text)); log.push("fill"); if (slider) st.draft = text; },
  press: async (s, k) => { const e = document.querySelector(sel(s)); if (e && e.onkey) { log.push("key " + k + " on slider"); e.onkey(k); } },
  keyboard: {
    press: async (k) => { log.push("key " + k); if (k === "Escape") closeMenus(); else if (k === "Shift+Enter") insertAtEnd("\n"); },
    insertText: async (t) => { log.push("insertText " + t); insertAtEnd(t); },
  },
};
render(ORIGIN + "/");
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
let out;
try {
  out = await new AsyncFunction("page", script)(page);
} catch (e) {
  out = { thrown: String(e && e.stack || e) };
}
console.log(JSON.stringify({ out, mode: st.mode, label: st.label, pill: st.pill, sent: st.sent, withTool: !!st.withTool, sentOn: st.sentOn || "", picker: slider ? pickerText() : "", codex: st.codex, composer: st.composer.innerText, log }));
