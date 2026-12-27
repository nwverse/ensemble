// The background check settings and status of the standalone page, over a real club with synthetic accounts.
// Run with Node, Playwright and Chromium:
//   go build -o /tmp/refresh-host ./internal/web/testdata/refresh_host.go
//   REFRESH_HOST=/tmp/refresh-host CHROMIUM=/usr/bin/chromium node --test internal/web/refresh.test.cjs
// SHOTS=<directory> also keeps screenshots at a phone's and a desktop's width.
const { chromium } = require('playwright');
const { spawn } = require('node:child_process');
const { mkdtempSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const assert = require('node:assert/strict');
const test = require('node:test');

async function host(dir, log) {
  const child = spawn(process.env.REFRESH_HOST, ['-data', dir]);
  const url = await new Promise((resolve, reject) => {
    child.on('error', reject);
    child.on('exit', (code) => reject(Error('host stopped: ' + code + log.join(''))));
    child.stderr.on('data', (data) => {
      log.push(String(data));
      const match = log.join('').match(/url=(http:\/\/\S+)/);
      if (match) resolve(match[1]);
    });
  });
  const stop = () => new Promise((done) => { child.removeAllListeners('exit'); child.on('exit', done); child.kill(); });
  return { url, stop, pressure: (n) => child.stdin.write(n + '\n') };
}

test('background check settings and status', { timeout: 280000 }, async (t) => {
  const dir = mkdtempSync(tmpdir() + '/refresh-');
  const log = [];
  let h = await host(dir, log);
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM });
  t.after(async () => { await browser.close(); await h.stop(); rmSync(dir, { recursive: true, force: true }); });
  const page = await browser.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.setDefaultTimeout(10000);
  const at = (s) => page.locator(s).first();
  const local = () => at('.refresh-computer:has(h4:has-text("本机"))');
  const shot = async (name) => {
    for (const [kind, width, height] of [['desktop', 1280, 900], ['phone', 390, 1200]]) {
      await page.setViewportSize({ width, height });
      assert(await page.evaluate(() => {
        const s = document.getElementById('refresh-policy');
        return s.scrollWidth <= s.clientWidth + 1 && s.getBoundingClientRect().right <= innerWidth;
      }), `${name}: too wide at ${width}`);
      if (process.env.SHOTS) {
        await at('#refresh-policy').scrollIntoViewIfNeeded();
        await at('#refresh-policy').screenshot({ path: `${process.env.SHOTS}/${name}-${kind}.png` });
      }
    }
    await page.setViewportSize({ width: 1280, height: 900 });
  };
  const open = async () => {
    await page.goto(h.url);
    if (await at('#btn-lang').textContent() === '中文') await at('#btn-lang').click();
    await at('#tab-fleet').click();
    await page.waitForFunction(() => !document.getElementById('refresh-mode').disabled);
  };
  const value = (id) => at(id).inputValue();
  const level = async (word, ms = 60000) => local().locator('.refresh-level', { hasText: word }).waitFor({ timeout: ms });

  await open();
  // The default is as before: fixed, off, nothing shown of the adaptive mode, nothing opened by itself.
  assert.equal(await value('#refresh-mode'), 'fixed');
  assert.equal(await value('#refresh-interval'), 'off');
  assert.equal(await at('#refresh-adaptive-fields').isHidden(), true);
  assert.equal(await page.locator('.refresh-computer').count(), 0);
  await shot('1-fixed-default');

  await at('#refresh-mode').selectOption('adaptive');
  await local().waitFor();
  assert.match(await local().textContent(), /内存压力: 未知/);
  assert.match(await local().textContent(), /先按固定间隔、一次一个/);
  const office = at('.refresh-computer:has(h4:has-text("office-pc"))');
  assert.match(await office.textContent(), /读不到那台电脑的内存压力，按固定间隔、一次一个/);
  assert.match(await office.textContent(), /30 min/);
  assert.match(await at('.refresh-fields:not([hidden]) .refresh-note').textContent(), /一次只查一个账号/);
  for (const [id, v] of [['#refresh-min', '1m'], ['#refresh-max', '60m'], ['#refresh-concurrency', '3']]) {
    await at(id).selectOption(v);
    await page.waitForFunction(() => document.getElementById('refresh-saved').textContent === '已保存');
  }
  // One end moved past the other takes it along.
  await at('#refresh-min').selectOption('120m');
  await page.waitForFunction(() => document.getElementById('refresh-max').value === '120m');
  await at('#refresh-max').selectOption('60m');
  await page.waitForFunction(() => document.getElementById('refresh-min').value === '60m');
  await at('#refresh-min').selectOption('1m');
  await level('正常');
  await local().locator('.refresh-row', { hasText: '实际间隔' }).filter({ hasText: '1 min' }).waitFor();
  // Three allowed, two browsers: two at once, and the page says why.
  await local().locator('.refresh-row', { hasText: '现在能同时查' }).filter({ hasText: '2 (最大并发 3，压力允许 3，在用的浏览器 2 个)' }).waitFor({ timeout: 60000 });
  await local().locator('summary').click();
  await local().locator('details .refresh-row').first().waitFor();
  await page.waitForTimeout(6000); // it stays open when the status is read again
  assert.equal(await local().locator('details[open]').count(), 1);
  await shot('2-adaptive-normal');

  h.pressure(2);
  await level('偏紧');
  await local().locator('.refresh-row', { hasText: '实际间隔' }).filter({ hasText: '4 min' }).waitFor();
  await shot('3-adaptive-elevated');

  h.pressure(4);
  await level('很紧张');
  await page.waitForTimeout(4000); // what was running ends
  assert.match(await local().textContent(), /已暂停/);
  const from = log.join('').length;
  await page.waitForTimeout(20000); // over a minute and a half on the club's clock
  await shot('4-adaptive-critical');
  const during = log.join('').slice(from);
  assert.doesNotMatch(during, /PAGE   opened to check (local|orca-local)/);
  // What the owner asks for still goes at once.
  await page.evaluate(async () => {
    const rpc = async (method, params) => {
      const r = await fetch('/v1/spaces/default/rpc', { method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Ensemble-Web': '1' }, body: JSON.stringify({ method, params }) });
      const body = await r.json();
      if (!r.ok || body.error) throw Error(method + ' refused: ' + JSON.stringify(body));
      return body.result;
    };
    const { accounts } = await rpc('agentsrc.status', {});
    await rpc('club.accounts.sync', { account_id: accounts.find((x) => x.provider === 'claude_duet').accountId });
  });
  assert.match(log.join('').slice(from), /PAGE   opened to check local\/ego\/team/);

  h.pressure('refused');
  await level('未知');
  assert.doesNotMatch(await local().textContent(), /内存压力: 正常/);
  h.pressure(1);
  await level('正常');

  // The settings survive a restart; the pressure starts again from unknown.
  await h.stop();
  h = await host(dir, log.splice(0) && log);
  await open();
  assert.deepEqual([await value('#refresh-mode'), await value('#refresh-min'), await value('#refresh-max'), await value('#refresh-concurrency')],
    ['adaptive', '1m', '60m', '3']);
  assert.match(await local().textContent(), /内存压力: 未知/);

  await at('#btn-lang').click();
  await at('.refresh-computer:has(h4:has-text("This computer"))').waitFor();
  await at('#refresh-mode').selectOption('fixed');
  await page.waitForFunction(() => document.querySelectorAll('.refresh-computer').length === 0);
  assert.deepEqual(errors, []);
});
