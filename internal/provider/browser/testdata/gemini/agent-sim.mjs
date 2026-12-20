// A small simulation of gemini.google.com/agent (2026-12-20, as observed sending "Reply with OK only"): enough of
// the page for the send script's own selectors (ARGS0.sel) and the behaviour it depends on. Run:
// node agent-sim.mjs <script file> <scenario>.
//   - The empty composer has no send button; once text is in it the send button shows. Clicking it sends: the
//     composer empties, then (one page read later each) a new owner turn and agent turn (origin "user") show, the
//     agent turn "pending", then "streaming", then "settled" with its answer.
// Scenarios: ok, running (an agent turn already streaming), draft (the owner's text in the composer), nosend (the send
// button never shows), ignored (the click does nothing), slow (the answer never settles).
import fs from "node:fs";

const [, , scriptPath, scenario] = process.argv;
const script = fs.readFileSync(scriptPath, "utf8");
const log = [];

const el = (attrs = {}, text = "") => ({
  attrs,
  innerText: text,
  getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; },
  querySelectorAll() { return []; },
  focus() {},
});
let S = null; // the script's selectors, read from its first page.evaluate argument
const users = [el({ "data-turn-id": "r_01" }, "Move it to 11")];
const models = [el({ "data-turn-id": "r_01", "data-turn-origin": "user", "data-turn-status": "settled" }, "Done")];
if (scenario === "running") models.push(el({ "data-turn-id": "r_02", "data-turn-origin": "proactive", "data-turn-status": "streaming" }, "Brief"));
const composer = el({}, scenario === "draft" ? "owner's half-written note" : "");
const sendButton = el({ "data-test-id": "send-button" });
const container = { querySelectorAll: s => (s === S.user ? users : s === S.model ? models : []) };
let sentAt = -1; // page reads since the click took
let reads = 0;

globalThis.location = { href: "https://gemini.google.com/u/1/agent", pathname: "/u/1/agent" };
globalThis.document = {
  querySelector(s) {
    if (s === S.container) return container;
    if (s === S.composer) return composer;
    if (s === S.send) return composer.innerText.trim() && scenario !== "nosend" ? sendButton : null;
    return null;
  },
  querySelectorAll: () => [],
  createRange: () => ({ selectNodeContents() {} }),
};
globalThis.getSelection = () => ({ removeAllRanges() {}, addRange() {} });

const advance = () => {
  if (sentAt < 0) return;
  sentAt++;
  const id = "r_0abc";
  if (sentAt === 1) {
    users.push(el({ "data-turn-id": id }, "Reply with OK only"));
    models.push(el({ "data-turn-id": id, "data-turn-origin": "user", "data-turn-status": "pending" }, ""));
  } else if (sentAt === 2) {
    Object.assign(models.at(-1), { innerText: "O" });
    models.at(-1).attrs["data-turn-status"] = "streaming";
  } else if (sentAt >= 3 && scenario !== "slow") {
    Object.assign(models.at(-1), { innerText: "OK" });
    models.at(-1).attrs["data-turn-status"] = "settled";
  }
};

const page = {
  async evaluate(fn, arg) {
    reads++;
    advance();
    return fn(arg);
  },
  async click(loc) {
    const sel = String(loc).replace(/^loc=css:/, "");
    if (sel === S.composer) { log.push("click composer"); return; }
    if (sel === S.send) {
      if (!document.querySelector(S.send)) throw new Error("no element");
      log.push("click send");
      if (scenario === "ignored") return;
      log.push("sent " + JSON.stringify(composer.innerText));
      composer.innerText = "";
      sentAt = 0;
      return;
    }
    throw new Error("unknown " + sel);
  },
  keyboard: {
    async insertText(t) { log.push("type"); composer.innerText += t; },
    async press(k) { log.push("press " + k); if (k === "Backspace") composer.innerText = ""; },
  },
};

// The script's ARGS0 carries the selectors: take them before it runs.
const m = script.match(/const ARGS0 = (\{.*\});/);
S = JSON.parse(m[1]).sel;
globalThis.__acct = { email: "rowan@example.com", authUser: 1 };
const run = new Function("page", "return (async () => {\n" + script + "\n})();");
const out = await run(page);
console.log(JSON.stringify({ out, composer: composer.innerText, log, reads }));
