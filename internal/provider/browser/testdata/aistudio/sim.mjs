// A small simulation of Google AI Studio (aistudio.google.com, 2026-12-08, as read on a real page): enough of the page
// for aistudio.go's scripts, run as they are. Run: node sim.mjs <script file> <scenario>.
//   - Accounts: /u/0, /u/1 and /u/2 are signed in; /u/3 and up redirect to /u/0. A page's HTML carries its account in
//     WIZ_global_data "oPEP7c" and the page's API key in "WIu0Nc".
//   - RPCs (MakerSuiteService/<Method>) answer only with the page's key, an Authorization of SAPISIDHASH parts and an
//     X-Goog-AuthUser; an account whose Drive is not allowed answers ListPrompts / GetPrompt 401 unauthorized_client.
//   - A prompt is [name, …, runSettings (3), metadata (4), …, chunkedPrompt (13)]; a chunk [text, …, role (8), …,
//     isThought (19), …, [sec, nanos] (32)].
//   - The composer textarea[aria-label="Enter a prompt"]; ms-run-button button reads "Run" when idle and
//     "progress_activity" while an answer is generated (two virtual seconds), after which the page saves the turn
//     (a new chat moves to /u/<n>/prompts/<id>) and empties the composer.
//   - The model card ms-model-selector button.model-selector-card ([data-test-id="model-name"]) opens
//     ms-model-carousel with its search field and rows button#model-carousel-row-models/<id>.
// The time is virtual: setTimeout moves it on at once, so a two-minute wait takes no time.
import fs from "node:fs";

const [, , scriptPath, scenario] = process.argv;
const script = fs.readFileSync(scriptPath, "utf8");
const log = [];

let vnow = Date.UTC(2026, 11, 8, 12, 0, 0);
const realSetImmediate = setImmediate;
Date.now = () => vnow;
globalThis.setTimeout = (fn, ms) => { vnow += Math.max(0, Number(ms) || 0); realSetImmediate(fn); return 0; };

const KEY = "sim-page-api-key-not-a-real-one";
const EMAILS = ["ada@example.com", "bo@example.com", "cy@example.com"];
const sec = (ms) => [String(Math.floor(ms / 1000)), (ms % 1000) * 1e6];
const chunk = (text, role, at, extra = {}) => {
  const c = new Array(33).fill(null);
  c[0] = text; c[8] = role; c[32] = sec(at);
  if (role === "model") c[16] = 1;
  if (extra.thought) c[19] = true;
  return c;
};
const promptOf = (p) => {
  const v = new Array(14).fill(null);
  v[0] = "prompts/" + p.id;
  v[3] = [1, null, "models/" + p.model];
  v[4] = [p.title, null, ["Ada", 1, "img"], null, [sec(p.at), ["Ada", 1, "img"]]];
  v[13] = [p.chunks, [["", null, null, null, null, null, null, null, "user"]]];
  return v;
};

const S = {
  drive: { 0: true, 1: true, 2: true },
  prompts: {
    0: [
      { id: "1lypA3GCnO3xIq2NFsuQKV7bedNl65DuI", title: "Release notes", model: "gemini-4-hydrogen", at: vnow - 3600e3,
        chunks: [chunk("Summarize the release", "user", vnow - 3600e3), chunk("thinking…", "model", vnow - 3600e3, { thought: true }),
          chunk("Here is the summary.", "model", vnow - 3600e3)] },
      { id: "2mzqB4HDoP4yJr3OGtvrLW8cfeOm76EvJ", title: "", model: "gemini-4-neon", at: vnow - 7200e3,
        chunks: [chunk("hello", "user", vnow - 7200e3), chunk("hi!", "model", vnow - 7200e3)] },
    ],
    1: [], 2: [],
  },
  models: ["gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon", "veo-4-video"],
  draft: "",
  saves: true,
  autosave: true,
  listStatus: 200,
};
if (scenario === "drive") S.drive[0] = false;
if (scenario === "draft") S.draft = "my own unfinished thought";
if (scenario === "nosave") S.saves = false;
// The page does not save on its own (observed live now and then): its menu's "Save prompt" does.
if (scenario === "manualsave") S.autosave = false;
if (scenario === "throttled") S.listStatus = 429;

// The page.
const page_ = { menu: false, unsaved: false, authUser: 0, path: "/u/0/library", promptId: "", model: "gemini-4-hydrogen", composer: "", carousel: false, filter: "", genUntil: 0, pending: null };
const loc = () => ({ hostname: "aistudio.google.com", origin: "https://aistudio.google.com", pathname: page_.path, href: "https://aistudio.google.com" + page_.path });
const htmlOf = (n) => `<html><script>window.WIZ_global_data = {"oPEP7c":"${EMAILS[n]}","WIu0Nc":"${KEY}","qwAQke":"MakerSuite"};</script></html>`;
const generating = () => vnow < page_.genUntil;
const finishRun = (manual) => {
  if (!page_.pending || generating()) return;
  if (!S.autosave && !manual) { page_.unsaved = true; return; }
  const { text, at } = page_.pending;
  page_.pending = null;
  page_.unsaved = false;
  if (!S.saves) return; // the run failed: nothing saved, the text still in the composer
  const n = page_.authUser;
  let p = S.prompts[n].find(x => x.id === page_.promptId);
  if (!p) {
    p = { id: "9newPromptIdABCDEFGHIJKLMNOP", title: "New chat", model: page_.model, at, chunks: [] };
    S.prompts[n].unshift(p);
    page_.promptId = p.id;
    page_.path = `/u/${n}/prompts/${p.id}`;
    log.push("CreatePrompt");
  } else {
    log.push("UpdatePrompt");
  }
  p.model = page_.model;
  p.chunks.push(chunk(text, "user", at), chunk("OK", "model", at));
  p.at = at;
};
const tick = () => finishRun();

const el = (props) => ({ getAttribute: (k) => (props.attrs || {})[k] ?? null, ...props });
const document_ = {
  get cookie() { return "SAPISID=sap; __Secure-1PAPISID=one; __Secure-3PAPISID=three; NID=x"; },
  get documentElement() { return { innerHTML: htmlOf(page_.authUser), lang: "en" }; },
  get scripts() { return [{ textContent: `window.WIZ_global_data = {"oPEP7c":"${EMAILS[page_.authUser]}","WIu0Nc":"${KEY}"};` }]; },
  get body() { return { innerText: "Google AI Studio" }; },
  querySelector(sel) {
    tick();
    const onPrompt = /\/prompts\//.test(page_.path);
    switch (sel) {
      case "ms-run-button button":
        return onPrompt ? el({ innerText: generating() ? "progress_activity\nStop" : "Run\nkeyboard_command_key\nkeyboard_return", attrs: {} }) : null;
      case 'ms-model-selector [data-test-id="model-name"]':
        return onPrompt ? el({ textContent: page_.model }) : null;
      case "ms-model-carousel":
        return page_.carousel ? el({}) : null;
      case "ms-account-switcher button[aria-label]":
        return el({ attrs: { "aria-label": `Google Account: Name${page_.authUser} (${EMAILS[page_.authUser]})` } });
      case 'textarea[aria-label="Enter a prompt"]':
        return onPrompt ? el({ value: page_.composer }) : null;
      case 'ms-model-carousel input[aria-label="Search"]':
        return page_.carousel ? el({ value: page_.filter }) : null;
      case "ms-model-selector button.model-selector-card":
        return onPrompt ? el({}) : null;
      case 'button[aria-label="View more actions"]':
        return onPrompt ? el({}) : null;
    }
    if (sel.startsWith('button[id="model-carousel-row-models/')) {
      const id = sel.slice('button[id="model-carousel-row-models/'.length, -2);
      return page_.carousel && S.models.includes(id) && id.includes(page_.filter) ? el({ id }) : null;
    }
    if (/captcha|recaptcha/.test(sel)) return null;
    return null;
  },
  querySelectorAll(sel) {
    if (sel === '.cdk-overlay-container [role="menuitem"]') {
      if (!page_.menu) return [];
      const save = page_.unsaved ? "save\nSave prompt" : "save\nNo changes to save";
      return [el({ innerText: save, disabled: !page_.unsaved, attrs: { "aria-disabled": String(!page_.unsaved) },
        click: () => { page_.menu = false; log.push("menu save"); if (page_.unsaved) finishRun(true); } }),
        el({ innerText: "delete\nDelete", disabled: false, attrs: {}, click: () => { throw new Error("never delete"); } })];
    }
    const e = this.querySelector(sel); return e ? [e] : [];
  },
};

const rpc = async (method, opts) => {
  const h = opts.headers || {};
  const n = Number(h["x-goog-authuser"]);
  if (h["x-goog-api-key"] !== KEY || !/^SAPISIDHASH \d+_[0-9a-f]{40} SAPISID1PHASH \d+_[0-9a-f]{40} SAPISID3PHASH \d+_[0-9a-f]{40}$/.test(h.authorization || "")) {
    return { status: 403, body: '[7,"Requests to this API are blocked."]' };
  }
  if (!(n in S.drive)) return { status: 401, body: '[16,"Request had invalid authentication credentials."]' };
  const body = JSON.parse(opts.body || "[]");
  log.push("rpc " + method + " u" + n);
  if ((method === "ListPrompts" || method === "GetPrompt") && !S.drive[n]) {
    return { status: 401, body: '[16,"OAuth error: unauthorized_client.",[["type.googleapis.com/google.internal.alkali.applications.makersuite.v1.AiStudioErrorDetails",[null,[]]]]]' };
  }
  switch (method) {
    case "ListPrompts":
      if (S.listStatus !== 200) return { status: S.listStatus, body: "[8,\"Quota exceeded\"]" };
      return { status: 200, body: JSON.stringify([S.prompts[n].slice(0, body[0]).map(p => { const v = promptOf(p); v[3] = null; v[13] = null; return v; })]) };
    case "GetPrompt": {
      const p = S.prompts[n].find(x => "prompts/" + x.id === body[0]);
      return p ? { status: 200, body: JSON.stringify(promptOf(p)) } : { status: 404, body: '[5,"not found"]' };
    }
    case "ListModels": {
      const m = (id, name) => { const v = new Array(8).fill(null); v[0] = "models/" + id; v[3] = name; v[4] = name + " model"; v[7] = ["generateContent", "countTokens"]; return v; };
      return { status: 200, body: JSON.stringify([[...S.models.map(id => m(id, id.replace(/-/g, " "))), (() => { const v = m("text-embedding-5", "Embedding"); v[7] = ["embedContent"]; return v; })()]]) };
    }
  }
  return { status: 404, body: "[5]" };
};

globalThis.document = document_;
globalThis.window = globalThis;
Object.defineProperty(globalThis, "location", { get: loc, configurable: true });
globalThis.fetch = async (url, opts = {}) => {
  const u = String(url);
  const lower = Object.fromEntries(Object.entries(opts.headers || {}).map(([k, v]) => [k.toLowerCase(), v]));
  let status = 200, text = "", finalURL = u.startsWith("/") ? "https://aistudio.google.com" + u : u;
  const m = u.match(/MakerSuiteService\/(\w+)$/);
  if (m) {
    const r = await rpc(m[1], { ...opts, headers: lower });
    status = r.status; text = r.body;
  } else {
    const a = u.match(/^\/u\/(\d+)\/library$/);
    if (!a) throw new Error("unexpected fetch " + u);
    let n = Number(a[1]);
    if (n >= EMAILS.length) { n = 0; finalURL = "https://aistudio.google.com/u/0/library"; }
    text = htmlOf(n);
  }
  return { status, ok: status >= 200 && status < 300, url: finalURL, text: async () => text, json: async () => JSON.parse(text) };
};

const sel = (s) => String(s).replace(/^loc=css:/, "");
const page = {
  url: async () => loc().href,
  title: async () => "Google AI Studio",
  goto: async (u) => {
    const url = new URL(u);
    const m = url.pathname.match(/^\/u\/(\d+)\/(.*)$/);
    let n = m ? Number(m[1]) : 0;
    let rest = m ? m[2] : url.pathname.slice(1);
    if (n >= EMAILS.length) { n = 0; rest = "library"; }
    page_.authUser = n; page_.path = `/u/${n}/${rest}`; page_.carousel = false; page_.pending = null; page_.genUntil = 0;
    const pm = rest.match(/^prompts\/(.+)$/);
    page_.promptId = pm && pm[1] !== "new_chat" ? pm[1] : "";
    const p = S.prompts[n].find(x => x.id === page_.promptId);
    page_.model = p ? p.model : "gemini-4-hydrogen";
    page_.composer = pm ? S.draft : "";
    log.push("goto " + page_.path);
  },
  waitForLoadState: async () => {},
  waitForSelector: async (s) => { if (!document_.querySelector(sel(s))) throw new Error("timeout " + s); },
  waitForFunction: async () => true,
  evaluate: async (fn, arg) => fn(arg),
  fill: async (s, v) => {
    const q = sel(s);
    if (q === 'textarea[aria-label="Enter a prompt"]') { page_.composer = v; log.push("fill composer " + JSON.stringify(v)); return; }
    if (q === 'ms-model-carousel input[aria-label="Search"]') { page_.filter = v; log.push("search " + v); return; }
    throw new Error("fill " + q);
  },
  click: async (s) => {
    const q = sel(s);
    if (!document_.querySelector(q)) throw new Error("no " + q);
    if (q === "ms-model-selector button.model-selector-card") { page_.carousel = true; page_.filter = ""; log.push("open picker"); return; }
    if (q.startsWith('button[id="model-carousel-row-models/')) { page_.model = q.slice('button[id="model-carousel-row-models/'.length, -2); page_.carousel = false; log.push("pick " + page_.model); return; }
    if (q === 'button[aria-label="View more actions"]') { page_.menu = true; log.push("open menu"); return; }
    if (q === "ms-run-button button") {
      log.push("run");
      if (!page_.composer.trim() || generating()) return;
      page_.pending = { text: page_.composer, at: vnow };
      page_.genUntil = vnow + 2000;
      if (S.saves) page_.composer = "";
      return;
    }
    throw new Error("click " + q);
  },
  press: async (s, key) => { log.push("press " + key); if (key === "Escape") { page_.carousel = false; page_.menu = false; } },
};

const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const task = { finish: async () => {} };
let out;
try {
  out = await new AsyncFunction("page", "task", "\"use strict\";\n" + script)(page, task);
} catch (e) {
  out = { thrown: String((e && e.message) || e) };
}
tick();
const p0 = S.prompts[page_.authUser].find(x => x.id === page_.promptId);
console.log(JSON.stringify({ out, log, composer: page_.composer, model: page_.model, path: page_.path,
  chunks: p0 ? p0.chunks.map(c => c[8] + ":" + c[0]) : [] }));
