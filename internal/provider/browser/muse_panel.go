package browser

// Muse's approvals do not wait in the chat: Sentinel (Muse's permission authority) shows each pending approval in the
// client's right-hand status panel ("hatch status panel"), whose tabs are 动态 / 批准 / 电脑 / 身份 / 邮箱 (Activity /
// Approvals / Computer / Identity / Mail). Collapsed, the panel is only a drag handle at the page's right edge
// ([data-testid="hatch-status-panel-open-drag-handle"]); expanded, its parts carry data-testid="hatch-status-panel-…".
// A pending approval shows an allow / deny pair ("允许" or "允许一次", "始终允许", "拒绝"; the buttons' aria labels
// may be "允许待审核内容" / "拒绝待批准项", "Allow pending approval" / "Deny pending approval"), sometimes with its
// details collapsed behind "显示批准详情", several approvals sometimes paged one at a time ("第1项批准（共2项）" with
// "上一个审核请求" / "下一条审核请求").
//
// musePanelJS (in page, with geminiActionCardHelperJS) defines:
//   - __musePanelStep(force): one step toward showing the pending approvals — open the collapsed panel, switch to its
//     approvals tab, expand collapsed approval details — returning {did} ("" once there is nothing left to do). It
//     only opens and switches views: it never clicks an allow, deny or other decision button. Without force it acts
//     only when the page signals an approval waiting (__museNeedsApproval).
//   - __musePanelCards(sid): every pending approval the panel shows, as {card, allowBtn, denyBtn}, in page order.
//   - __musePanelNext(): pages a deck of approvals to the next one (true when it did).
//   - __musePanelSnapshot(): the panel's subtree for diagnostics (testids, roles, aria-*, data-state, button labels).
const musePanelJS = `
const __musePanelSel = '[data-testid^="hatch-status-panel"]';
const __musePanelHandleSel = '[data-testid="hatch-status-panel-open-drag-handle"]';
const __museTabRe = /^(批准|审核|待批准|待审核|approvals?|permissions?|权限)(\s*[\(（]?\d+[\)）]?)?$/i;
const __museSiblingTabRe = /^(动态|活动|电脑|身份|邮箱|邮件|智能体|activity|computer|identity|mail|agents?)(\s*\d+)?$/i;
const __museNeedsRe = /需要.{0,16}(批准|审核)|需要获批|needs?\s+(your\s+)?approvals?|needs?\s+\d+\s+approvals|tasks?\s+needs?\s+(your\s+)?(approval|review)|pending\s+approval|待审核|待批准/i;
const __museOnceAllowRe = /^(允许|允许一次|仅允许一次|仅此一次|批准|allow|allow\s+once|approve|允许待审核内容|allow\s+pending\s+approval)$/i;
const __museAlwaysAllowRe = /^(始终允许|总是允许|一律允许|always\s+allow|allow\s+always)$/i;
const __museDenyRe = /^(拒绝|不允许|deny|decline|reject|don['’]?t\s+allow|拒绝待批准项|deny\s+pending\s+approval)$/i;
const __museExpandRe = /(显示|展开|show).{0,8}(批准|审核|approval).{0,6}(详情|details)/i;
const __museNextRe = /^(下一条审核请求|下一项|下一个审核请求|next\s+approval\s+request)$/i;
const __musePagerRe = /^(第\s*\d+\s*项批准|approval\s+\d+\s+of\s+\d+)/i;
const __museTimeRe = /^(刚刚|just now|\d+\s*(秒|分钟|小时|天|周)前|\d+\s*(s|m|h|d|w|sec|secs|min|mins|minutes?|hours?|days?)\s*ago|\d+\s*[smhd])$/i;
const __museHistRe = /批准记录|approvals history|暂无批准记录|no approvals yet/i;
const __museText = (el) => String((el && (el.innerText || el.textContent)) || "").replace(/\s+/g, " ").trim();
const __museAria = (el) => String((el && typeof el.getAttribute === "function" && el.getAttribute("aria-label")) || "").replace(/\s+/g, " ").trim();
// A button's names: what it reads, and its aria label (an icon button reads nothing).
const __museNames = (b) => [__museText(b), __museAria(b)].filter(Boolean);
const __museHits = (b, re) => __museNames(b).some(n => n.length <= 48 && re.test(n));
// __museVis is __elVisibleEnabled without its nav/aside exclusion: the status panel is page chrome, not the chat.
const __museVis = (el) => {
  if (!el || el.disabled) return false;
  for (let c = el; c; c = c.parentElement) {
    if (c.hidden || (typeof c.getAttribute === "function" && (c.getAttribute("aria-hidden") === "true" || c.getAttribute("inert") !== null))) return false;
  }
  if (typeof el.getAttribute === "function" && (el.getAttribute("disabled") !== null || el.getAttribute("aria-disabled") === "true")) return false;
  try {
    const cs = window.getComputedStyle(el);
    if (cs && (cs.display === "none" || cs.visibility === "hidden")) return false;
  } catch (e) {}
  return true;
};
const __museBtns = (root) => root ? [...root.querySelectorAll("button, [role='button'], [role='tab'], [role='menuitem']")] : [];
const __musePanelHandle = () => document.querySelector(__musePanelHandleSel);
// The approvals tab: a tab (role=tab, in a tablist, or beside the panel's other tabs) named 批准 / Approvals.
const __museTabs = () => {
  const out = [];
  for (const b of document.querySelectorAll("[role='tab'], button, [role='button']")) {
    if (!__museVis(b)) continue;
    const name = __museNames(b).find(n => __museTabRe.test(n));
    if (!name) continue;
    const isTab = b.getAttribute("role") === "tab" || !!b.closest("[role='tablist']") || /tab/i.test(b.getAttribute("data-testid") || "");
    let beside = false;
    if (!isTab) {
      const box = b.parentElement && b.parentElement.parentElement;
      beside = !!box && __museBtns(box).some(o => o !== b && __museNames(o).some(n => __museSiblingTabRe.test(n)));
    }
    if (isTab || beside) out.push(b);
  }
  return out;
};
const __museTabActive = (t) => t.getAttribute("aria-selected") === "true" || t.getAttribute("data-state") === "active" ||
  t.getAttribute("aria-current") === "page" || t.getAttribute("aria-pressed") === "true" || t.getAttribute("data-selected") === "true";
// The panel's root: the outermost visible hatch-status-panel element other than the collapsed handle, else the box the
// approvals tab sits in.
const __musePanelRoot = () => {
  const parts = [...document.querySelectorAll(__musePanelSel)].filter(e => !/open-drag-handle/.test(e.getAttribute("data-testid") || "") && __museVis(e));
  const top = parts.filter(e => !parts.some(o => o !== e && o.contains(e)));
  if (top.length) return top.length === 1 ? top[0] : (top.reduce((a, b) => (__museText(a).length >= __museText(b).length ? a : b)));
  const tab = __museTabs()[0];
  if (!tab) return null;
  let box = tab.closest("[role='tablist']") || tab.parentElement;
  const base = __museText(box).length;
  for (let n = box && box.parentElement, d = 0; n && d < 8; n = n.parentElement, d++) {
    const tag = String(n.tagName || "").toLowerCase();
    if (tag === "body" || tag === "html" || tag === "main") break;
    if (n.querySelector('[role="log"][data-hatch-chat-column]')) break;
    box = n;
    if (__museText(n).length > base + 20) break;
  }
  return box;
};
const __museNeedsApproval = () => {
  const els = [...document.querySelectorAll(__musePanelSel + ", [role='status'], [aria-live], [role='alert'], [data-testid='hatch-thread-row'] span")];
  for (const e of els) {
    for (const n of [__museText(e), __museAria(e), String(e.getAttribute("title") || "")]) if (n && n.length <= 200 && __museNeedsRe.test(n)) return true;
  }
  // A count on the collapsed handle (its badge).
  const h = __musePanelHandle();
  if (h && /\d/.test(__museText(h) + __museAria(h))) return true;
  for (const t of __museTabs()) if (/\d/.test(__museNames(t).join(" "))) return true;
  return false;
};
const __museClick = (el) => {
  try { if (typeof el.scrollIntoView === "function") el.scrollIntoView({ block: "center" }); } catch (e) {}
  if (typeof PointerEvent === "function" && typeof el.dispatchEvent === "function") {
    try {
      const o = { bubbles: true, cancelable: true, view: window, button: 0, pointerType: "mouse", isPrimary: true };
      el.dispatchEvent(new PointerEvent("pointerdown", o));
      el.dispatchEvent(new MouseEvent("mousedown", o));
      el.dispatchEvent(new PointerEvent("pointerup", o));
      el.dispatchEvent(new MouseEvent("mouseup", o));
    } catch (e) {}
  }
  el.click();
};
// One step toward the pending approvals; never a decision button.
const __musePanelStep = (force) => {
  if (!force && !__museNeedsApproval()) return { did: "" };
  const root = __musePanelRoot();
  if (!root) {
    const h = __musePanelHandle();
    if (h) { __museClick(h); return { did: "open" }; }
    return { did: "" };
  }
  const tab = __museTabs().find(t => root.contains(t)) || __museTabs()[0];
  if (tab && !__museTabActive(tab)) { __museClick(tab); return { did: "tab" }; }
  let n = 0;
  for (const b of __museBtns(root)) {
    if (!__museVis(b) || b.getAttribute("aria-expanded") === "true") continue;
    if (__museHits(b, __museOnceAllowRe) || __museHits(b, __museAlwaysAllowRe) || __museHits(b, __museDenyRe)) continue;
    if (__museNames(b).some(x => __museExpandRe.test(x)) && !b.__museExpanded) { b.__museExpanded = true; __museClick(b); n++; }
  }
  return { did: n ? "expand" : "" };
};
// The item an approval's deny button heads: the outermost box under the panel holding this deny and no other, and
// none of the panel's tabs or history.
const __musePanelItem = (root, deny, denies) => {
  let item = deny.parentElement;
  for (let n = item; n && n !== root && root.contains(n); n = n.parentElement) {
    if (denies.some(d => d !== deny && n.contains(d))) break;
    if (n.querySelector("[role='tablist'], [role='tab']")) break;
    // the approvals history (actioned approvals) stays out of the item
    if (__museHistRe.test(__museText(n)) && !__museHistRe.test(__museText(item))) break;
    if (__museText(n).length > 4000) break;
    item = n;
  }
  return item;
};
const __musePanelCards = (sid) => {
  const root = __musePanelRoot();
  if (!root) return [];
  const btns = __museBtns(root).filter(__museVis).filter(b => !b.getAttribute("aria-haspopup") || __museHits(b, __museDenyRe));
  const denies = btns.filter(b => __museHits(b, __museDenyRe));
  const out = [];
  for (const deny of denies) {
    const item = __musePanelItem(root, deny, denies);
    if (!item) continue;
    const mine = btns.filter(b => item.contains(b));
    const allow = mine.find(b => __museHits(b, __museOnceAllowRe) && !__museHits(b, __museAlwaysAllowRe));
    if (!allow) continue;
    const labels = new Set();
    for (const b of __museBtns(item)) for (const n of __museNames(b)) labels.add(n.toLowerCase());
    for (const b of __museBtns(item)) for (const l of String(b.innerText || b.textContent || "").split("\n")) if (l.trim()) labels.add(l.trim().toLowerCase());
    const inBtn = (el) => !!(el.closest && el.closest("button, [role='button']"));
    // Command: code blocks, else the line after a 命令 / Command label.
    const cmdParts = [];
    const seen = [];
    for (const n of item.querySelectorAll("pre code, pre, code, [data-testid*='command']")) {
      if (inBtn(n) || seen.some(p => p.contains(n)) || (String(n.tagName).toLowerCase() === "pre" && n.querySelector("code"))) continue;
      const c = __normCardText(n.innerText || n.textContent || "");
      if (c) { seen.push(n); cmdParts.push(c); }
    }
    const lines = __normCardText(item.innerText || item.textContent || "").split("\n").map(l => l.trim()).filter(Boolean)
      .filter(l => !labels.has(l.toLowerCase()) && !__musePagerRe.test(l) && !__museTimeRe.test(l) && !__museExpandRe.test(l) && !/^(隐藏|收起|hide).{0,8}(批准|审核|approval).{0,6}(详情|details)/i.test(l));
    let command = __normCardText(cmdParts.join("\n"));
    if (!command) {
      const i = lines.findIndex(l => /^(命令|command)\s*[:：]?$/i.test(l));
      if (i >= 0 && lines[i + 1]) command = lines[i + 1];
      else { const m = lines.map(l => l.match(/^(命令|command)\s*[:：]\s*(.+)$/i)).find(Boolean); if (m) command = m[2].trim(); }
    }
    const cmdLines = new Set(command ? command.split("\n").map(l => l.trim()) : []);
    let title = "";
    for (const h of item.querySelectorAll("h1, h2, h3, h4, h5, h6, [role='heading']")) {
      const t = __museText(h);
      if (t && t.length <= 160 && !inBtn(h)) { title = t; break; }
    }
    const body = lines.filter(l => !cmdLines.has(l) && !/^(命令|command)\s*[:：]?$/i.test(l));
    if (!title && body.length) title = body[0].slice(0, 160);
    const prompt = __normCardText(body.filter(l => l !== title).join("\n")).slice(0, 1000);
    const kind = command ? "run_command" : "confirm_action";
    const fingerprint = __cardFingerprint(sid, kind, command, title, prompt);
    out.push({ card: { sessionId: sid, kind, title, command, prompt, allowLabel: __museNames(allow)[0] || "", denyLabel: __museNames(deny)[0] || "", fingerprint }, allowBtn: allow, denyBtn: deny, source: "status_panel" });
  }
  return out;
};
const __musePanelNext = () => {
  const root = __musePanelRoot();
  if (!root) return false;
  const next = __museBtns(root).find(b => __museVis(b) && __museNames(b).some(n => __museNextRe.test(n)));
  if (!next) return false;
  __museClick(next);
  return true;
};
const __musePanelSnapshot = () => {
  const roots = [...document.querySelectorAll(__musePanelSel)];
  const r = __musePanelRoot();
  if (r && !roots.includes(r)) roots.push(r);
  const tops = roots.filter(e => !roots.some(o => o !== e && o.contains(e)));
  const nodes = [];
  const walk = (el, depth) => {
    if (nodes.length >= 300 || depth > 30) return;
    const attrs = {};
    for (const a of (el.attributes ? [...el.attributes] : Object.entries(el.attrs || {}).map(([name, value]) => ({ name, value })))) {
      if (a.name === "data-testid" || a.name === "role" || a.name === "data-state" || a.name === "title" || a.name === "id" || a.name.startsWith("aria-")) attrs[a.name] = String(a.value).slice(0, 120);
    }
    const tag = String(el.tagName || "").toLowerCase();
    const isBtn = tag === "button" || attrs.role === "button" || attrs.role === "tab";
    const own = [...(el.childNodes || [])].filter(c => c.nodeType === 3).map(c => c.textContent).join(" ").replace(/\s+/g, " ").trim();
    if (isBtn || Object.keys(attrs).length || own) {
      nodes.push({ depth, tag, ...attrs, text: (isBtn ? __museText(el) : own).slice(0, 160), visible: __museVis(el) });
    }
    if (tag === "svg") return;
    for (const c of el.children || []) walk(c, depth + 1);
  };
  for (const t of tops) walk(t, 0);
  return { roots: tops.length, needsApproval: __museNeedsApproval(), nodes };
};
`
