// Run with Node, Playwright and a freshly built personal-agent-club binary.
const { chromium } = require('playwright');
const { spawn } = require('node:child_process');
const { mkdtempSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const assert = require('node:assert/strict');
const test = require('node:test');

test('embedded inbox', {timeout:150000}, async t => {
  const dir = mkdtempSync(tmpdir() + '/inbox-');
  const child = spawn(process.env.CLUB || 'bin/personal-agent-club',
    ['serve','--demo','--listen','127.0.0.1:0','--data',dir,'--poll','0']);
  t.after(() => { child.kill(); rmSync(dir, {recursive:true, force:true}); });
  const url = await new Promise((resolve,reject) => {
    child.on('error', reject);
    child.on('exit', () => reject(Error('Demo stopped')));
    for (const stream of [child.stdout,child.stderr]) stream.on('data', data => {
      const match = String(data).match(/url="?(http:\/\/[^"\s]+)/);
      if (match) resolve(match[1]);
    });
  });
  const browser = await chromium.launch({executablePath:process.env.CHROMIUM});
  t.after(() => browser.close());
  const page = await browser.newPage();
  const errors = [];
  const sends = [];
  page.setDefaultTimeout(10000);
  page.on('pageerror', e => errors.push(e.message));
  const grants = [];
  let fail = false;
  let empty = false;
  await page.route('**/rpc', async route => {
    const { method, params } = route.request().postDataJSON();
    if (['club.leases.grant','club.leases.revoke','club.accounts.update'].includes(method)) {
      grants.push(method);
      return route.fulfill({status:403});
    }
    if (method === 'agentsrc.send') {
      sends.push(params.session_key);
      return route.fulfill({json:{result:{}}});
    }
    if (fail && method === 'agentsrc.status') return route.fulfill({status:503});
    if (empty && method === 'agentsrc.sessions') return route.fulfill({json:{result:{sessions:[]}}});
    await route.continue();
  });
  await page.goto(url);
  const find = selector => page.locator(selector).first();
  for (const width of [1440,390,320]) {
    await page.setViewportSize({width,height:800});
    await page.goto(new URL('/?lang=en', url).href);
    await find('#session-list .sess-item').waitFor();
    assert(await page.evaluate(() => document.querySelector('.topbar').scrollWidth <= innerWidth));
    await find('#session-list .sess-item').click();
    await find('.msg-row').waitFor();
    await find('#composer-input').fill('private draft');
    if (width < 760) await find('#back-list').click();
    if (width === 1440) {
      await find('.acct-card').dragTo(find('#preview'));
      await find('#inspector-body button').click();
      await find('#cancel-access').click();
      await find('#session-list .sess-item').dragTo(find('#preview'));
      await find('#modal-inspector').waitFor();
      await find('#modal-inspector-close').click();
      assert.equal(sends.length,0);
    }
    await find('#new-group').click();
    const boxes = page.locator('#members input');
    await boxes.nth(0).check();
    assert(await find('#create-room').isDisabled());
    await boxes.nth(1).check();
    await find('#create-room').click();
    await find('#recipient').waitFor();
    assert.equal(await page.locator('.msg-row').count(),0);
    assert.equal(await find('#composer-input').inputValue(),'');
    assert(await find('#btn-send').isDisabled());
    assert.equal(await page.locator('#recipient option').count(),3);
    const key = await find('#recipient option:not([disabled]):not([value=""])').getAttribute('value');
    await find('#recipient').selectOption(key);
    await find('#composer-input').fill('intercept only');
    const before = sends.length;
    await find('#btn-send').click();
    await page.waitForFunction(() => !document.querySelector('#recipient').value);
    await find('[data-action=approve]').waitFor();
    assert.deepEqual(sends.slice(before),[]);
    await find('[data-action=revoke]').click();
    await page.getByText('revoked',{exact:true}).first().waitFor();
    assert.equal(new URL(page.url()).search,'?lang=en');
    assert(await page.evaluate(() => ['.pane-stage','#message-stream','.composer-box'].every(s => {
      const el = document.querySelector(s);
      return el.scrollWidth <= el.clientWidth + 1 && el.clientHeight > 0;
    })));
    if (process.env.SHOTS) await page.screenshot({path:dir + '/../web-' + width + '.png'});
    if (width < 760) await find('#back-list').click();
    await find('#account-picker').selectOption({index:1});
    assert.equal(await page.locator('#rooms button').count(),0);
    await find('#tab-fleet').click();
    await find('.window').waitFor();
    assert(await page.evaluate(() => document.querySelector('#view-fleet').scrollWidth <= innerWidth));
    await find('#tab-hub').click();
    t.diagnostic('Passed at ' + width);
  }
  fail = true;
  await page.reload();
  await find('#recovery').waitFor();
  fail = false;
  empty = true;
  await find('#retry').click();
  await find('#session-list').getByText('No conversations').waitFor();
  assert.deepEqual(grants,[]);
  assert.deepEqual(errors,[]);
});

test('shared adapter isolates mixed pages, orders messages and refuses read-only writes', async () => {
  const vm = require('node:vm');
  const source = require('node:fs').readFileSync(__dirname + '/assets/timeline.js', 'utf8');
  const api = vm.runInNewContext(source + '\n({createTimelineAdapter,readTimeline})');
  const a = {sessionKey:'a',accountId:'1',canSend:false};
  const b = {sessionKey:'b',accountId:'2',canSend:true};
  const mixed = [{sessionKey:'outside',createTimeMs:1},{sessionKey:'a',createTimeMs:9},{sessionKey:'b',createTimeMs:2}];
  const adapter = api.createTimelineAdapter(async method => {
    assert.equal(method,'agentsrc.messages');
    return {messages:mixed};
  });
  const entries = await api.readTimeline(adapter,[a,b]);
  assert.deepEqual(Array.from(entries, m => m.thread.accountId),['2','1']);
  await assert.rejects(adapter.send(a,'x','id'),/Read only/);
  const wrong = api.createTimelineAdapter(async () => ({session:b,messages:mixed}));
  await assert.rejects(wrong.messages(a),/Unexpected conversation/);
});
