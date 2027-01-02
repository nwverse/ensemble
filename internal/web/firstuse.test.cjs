// What a first-time user meets: sign-in, sending, a dropped connection, accounts in trouble, a long conversation.
// Run with Node, Playwright and a freshly built personal-agent-club binary, as inbox.test.cjs.
const browserType = require('playwright')[process.env.TEST_BROWSER || 'chromium']; // or firefox, webkit
const { spawn } = require('node:child_process');
const { mkdtempSync, rmSync, writeFileSync } = require('node:fs');
const { connect, createServer } = require('node:net');
const { tmpdir } = require('node:os');
const assert = require('node:assert/strict');
const test = require('node:test');

const TOKEN = 'first-use-test-admin-token-0123456789abcdef';

async function hub(t) {
  const dir = mkdtempSync(tmpdir() + '/firstuse-');
  const tokens = dir + '/tokens.json';
  writeFileSync(tokens, JSON.stringify({admin:[TOKEN]}), {mode:0o600});
  let child;
  const start = () => new Promise((resolve, reject) => {
    child = spawn(process.env.CLUB || 'bin/personal-agent-club',
      ['serve','--demo','--listen','127.0.0.1:0','--data',dir,'--poll','0','--tokens',tokens]);
    child.on('error', reject);
    child.on('exit', () => reject(Error('Demo stopped')));
    for (const stream of [child.stdout, child.stderr]) stream.on('data', data => {
      const match = String(data).match(/url="?(http:\/\/[^"\s]+)/);
      if (match) resolve(new URL(match[1]));
    });
  });
  // The browser comes through a small relay, so that the network can go away while the Hub keeps its data.
  const hubURL = await start();
  const wires = new Set();
  const relay = createServer(from => {
    const to = connect(hubURL.port, '127.0.0.1');
    for (const [a, b] of [[from, to], [to, from]]) {
      wires.add(a);
      a.on('error', () => b.destroy()).on('close', () => { wires.delete(a); b.destroy(); }).pipe(b);
    }
  });
  const listen = port => new Promise(done => relay.listen(port, '127.0.0.1', done));
  await listen(0);
  const {port} = relay.address();
  const url = new URL('http://127.0.0.1:' + port);
  const stop = () => { relay.close(); for (const wire of wires) wire.destroy(); };
  const browser = await browserType.launch({executablePath:process.env.TEST_BROWSER ? undefined : process.env.CHROMIUM});
  t.after(async () => { await browser.close(); stop(); child.kill(); rmSync(dir, {recursive:true, force:true}); });
  return {url:url.origin, stop, restart:() => listen(port), async open({width = 1280, lang = 'en', signedIn = true} = {}) {
    const page = await browser.newPage({viewport:{width, height:800}});
    page.setDefaultTimeout(10000);
    page.errors = [];
    page.on('pageerror', e => page.errors.push(e.message));
    // answer: a method's name to what takes the place of the server's answer, or to a function that changes it.
    page.answer = {};
    await page.route('**/rpc', async route => {
      const {method, params} = route.request().postDataJSON();
      const answer = page.answer[method];
      if (!answer) return route.continue();
      if (typeof answer !== 'function') return route.fulfill(answer);
      const changed = await answer(params, async () => (await route.fetch()).json());
      return changed ? route.fulfill(changed) : route.continue();
    });
    if (signedIn) await page.addInitScript(token => sessionStorage.setItem('ensemble_token', token), TOKEN);
    await page.goto(url.origin + '/?lang=' + lang);
    if (signedIn) await page.locator('#session-list .sess-item').first().waitFor();
    return page;
  }};
}

const gate = () => { let open; const shut = new Promise(done => { open = done; }); return {shut, open}; };
const item = (page, n) => page.locator('#session-list .sess-item').nth(n);

test('sign-in says what is needed, in the page\'s language', {timeout:60000}, async t => {
  const page = await (await hub(t)).open({lang:'zh', signedIn:false});
  await page.getByText('登录 Ensemble').waitFor();
  await page.waitForTimeout(300);
  assert(!await page.locator('#recovery').isVisible(), 'nothing failed before signing in');
  await page.fill('#auth-token-input', 'x'.repeat(40));
  await page.click('#auth-submit');
  await page.getByText('令牌不对，请核对后再试。').waitFor();
  page.answer['club.settings.get'] = {json:{result:{browser_tab_idle:'auto'}}}; // the demo keeps no such setting
  await page.fill('#auth-token-input', TOKEN);
  await page.click('#auth-submit');
  await item(page, 0).waitFor();
  await page.waitForFunction(() => document.querySelector('#browser-idle').value);
  assert.equal(await page.locator('#memory-status').textContent(), '');
  assert.deepEqual(page.errors, []);
});

test('a message shows at once, and a refused one comes back to the box', {timeout:60000}, async t => {
  const page = await (await hub(t)).open();
  const box = page.locator('#composer-input');
  const hold = gate();
  page.answer['agentsrc.send'] = async () => { await hold.shut; };
  await box.fill('three points please');
  await page.click('#btn-send');
  await page.locator('.outgoing').getByText('three points please').waitFor();
  assert.equal(await box.inputValue(), '');
  await box.fill('typed meanwhile');
  hold.open();
  await page.locator('.outgoing').waitFor({state:'detached'});
  assert.equal(await page.locator('.msg-row.user .msg-text').getByText('three points please', {exact:true}).count(), 1);
  assert.equal(await box.inputValue(), 'typed meanwhile');

  page.answer['agentsrc.send'] = {status:502, json:{error:{code:'AUTH_FAILED', message:'AUTH_FAILED'}}};
  await box.fill('refused');
  await page.click('#btn-send');
  await page.locator('#composer-alert').getByText('Not sent. Your text is back in the box. Signed out').waitFor();
  assert.equal(await box.inputValue(), 'refused');
  assert.equal(await page.locator('.outgoing').count(), 0);

  // The same when another conversation is open by then.
  const late = gate();
  page.answer['agentsrc.send'] = async () => { await late.shut; return {status:502, json:{error:{code:'UPSTREAM_ERROR', message:'x'}}}; };
  const key = await page.locator('.sess-item.active').getAttribute('data-session-key');
  await page.click('#btn-send');
  await page.locator(`#session-list .sess-item:not([data-session-key="${key}"])`).first().click();
  late.open();
  await page.waitForTimeout(300);
  assert.equal(await box.inputValue(), '');
  await page.click(`#session-list [data-session-key="${key}"]`);
  assert.equal(await box.inputValue(), 'refused');
  assert.deepEqual(page.errors, []);
});

test('what is typed stays with its conversation, and ends with the sign-in', {timeout:60000}, async t => {
  const page = await (await hub(t)).open({width:390});
  await item(page, 0).click();
  await page.fill('#composer-input', 'half a thought');
  await page.click('#back-list');
  await item(page, 1).click();
  assert.equal(await page.inputValue('#composer-input'), '');
  await page.click('#back-list');
  await item(page, 0).click();
  assert.equal(await page.inputValue('#composer-input'), 'half a thought');

  page.answer['agentsrc.status'] = {status:401, json:{error:{code:'unauthorized', message:'bad token'}}};
  await page.evaluate(() => document.querySelector('#reload-groups').click());
  await page.locator('#modal-auth').waitFor();
  delete page.answer['agentsrc.status'];
  await page.fill('#auth-token-input', TOKEN);
  await page.click('#auth-submit');
  await item(page, 0).click();
  assert.equal(await page.inputValue('#composer-input'), '');
});

test('reading is not called empty, and does not wait for the live state', {timeout:60000}, async t => {
  const page = await (await hub(t)).open();
  const hold = gate();
  page.answer['agentsrc.messages'] = async () => { await hold.shut; };
  await item(page, 1).click();
  await page.locator('#message-stream').getByText('Loading…').waitFor();
  hold.open();
  await page.locator('.msg-row').first().waitFor();

  const live = gate();
  page.answer['agentsrc.messages'] = undefined;
  page.answer['club.live'] = async () => { await live.shut; };
  await page.reload();
  await page.locator('.msg-row').first().waitFor();
  live.open();
});

test('a dropped connection comes back by itself with the draft', {timeout:90000}, async t => {
  const server = await hub(t);
  const page = await server.open();
  await page.locator('#sse-indicator.online').waitFor();
  await page.evaluate(() => { window.samePage = true; });
  await page.fill('#composer-input', 'not sent yet');
  await server.stop();
  await page.locator('#recovery').getByText('Connection lost. Reconnecting…').waitFor();
  await server.restart();
  await page.locator('#recovery').waitFor({state:'hidden', timeout:20000});
  await page.locator('#sse-indicator.online').waitFor();
  assert(await page.evaluate(() => window.samePage), 'the page was not reloaded');
  assert.equal(await page.inputValue('#composer-input'), 'not sent yet');
  assert.deepEqual(page.errors, []);
});

test('an account in trouble says so wherever it shows', {timeout:90000}, async t => {
  const server = await hub(t);
  for (const width of [1280, 390]) {
    const page = await server.open({width});
    const key = await item(page, 0).getAttribute('data-session-key');
    const cases = [
      [{status:'error', lastError:'AUTH_FAILED'}, 'Signed out'], [{status:'error', lastError:'HUMAN_CHECK'}, 'Needs a human check'],
      [{status:'error', lastError:'X'}, 'Connection error'], [{status:'paused'}, 'Paused'], [{quota:{state:'exhausted'}}, 'Out of quota']
    ];
    for (const [change, words] of cases) {
      page.answer['agentsrc.status'] = async (_, real) => {
        const json = await real();
        const {result:{sessions}} = await page.evaluate(async token => (await fetch('/v1/spaces/default/rpc', {method:'POST',
          headers:{'Content-Type':'application/json', Authorization:'Bearer ' + token}, body:'{"method":"agentsrc.sessions","params":{}}'})).json(), TOKEN);
        const owner = sessions.find(s => s.sessionKey === key).accountId;
        Object.assign(json.result.accounts.find(a => a.accountId === owner), change);
        return {json};
      };
      await page.evaluate(() => document.querySelector('#reload-groups').click());
      await page.locator(`#session-list [data-session-key="${key}"] .trouble`).getByText(words).waitFor();
      if (width === 1280) await page.locator('#account-list .trouble').getByText(words).first().waitFor();
      await page.click(`#session-list [data-session-key="${key}"]`);
      await page.locator('#account-notice').getByText(words).waitFor();
      if (width === 390) await page.click('#back-list');
    }
    await page.close();
  }
});

test('a long conversation goes back to its start', {timeout:90000}, async t => {
  const page = await (await hub(t)).open();
  const entry = (sessionKey, n) => ({sessionKey, externalId:'m' + n, role:n % 2 ? 'assistant' : 'user', createTimeMs:n * 1000, blocks:[{type:'text', text:'message ' + n}]});
  let count = 130;
  page.answer['agentsrc.messages'] = async ({session_key, cursor, limit}) => {
    const end = cursor ? Number(cursor) : count;
    const from = Math.max(0, end - limit);
    return {json:{result:{messages:Array.from({length:end - from}, (_, i) => entry(session_key, from + i)), nextCursor:from ? String(from) : ''}}};
  };
  await item(page, 1).click();
  const rows = page.locator('.msg-row');
  await page.getByText('message 129', {exact:true}).waitFor();
  assert.equal(await rows.count(), 60);
  const top = () => page.getByText('message 70', {exact:true}).evaluate(el => Math.round(el.getBoundingClientRect().top));
  await page.evaluate(() => { document.querySelector('#message-stream').scrollTop = 0; });
  const before = await top();
  await page.click('#load-earlier');
  await page.getByText('message 10', {exact:true}).waitFor({state:'attached'});
  assert(Math.abs(await top() - before) < 60, 'what was being read stays in place');
  await page.click('#load-earlier');
  await page.getByText('message 0', {exact:true}).waitFor({state:'attached'});
  assert.equal(await page.locator('#load-earlier').count(), 0);
  // New messages join the earlier ones, none twice and none missing.
  count = 133;
  await page.evaluate(() => document.querySelector('#reload-groups').click());
  await page.getByText('message 132', {exact:true}).waitFor({state:'attached'});
  assert.deepEqual(await page.locator('.msg-row .msg-text').allInnerTexts(), Array.from({length:133}, (_, n) => 'message ' + n));
});

test('no accounts and no conversations are told apart', {timeout:60000}, async t => {
  const page = await (await hub(t)).open();
  page.answer['agentsrc.sessions'] = {json:{result:{sessions:[]}}};
  await page.click('#reload-groups');
  await page.locator('#session-list').getByText('No conversations').waitFor();
  page.answer['agentsrc.status'] = {json:{result:{accounts:[], providers:[]}}};
  await page.click('#reload-groups');
  await page.locator('#session-list').getByText('No accounts yet').waitFor();
});

test('the phone header leaves the way back free', {timeout:60000}, async t => {
  const server = await hub(t);
  for (const lang of ['en', 'zh']) for (const width of [390, 320]) {
    const page = await server.open({width, lang});
    await item(page, 0).click();
    await page.locator('.msg-row').first().waitFor();
    // Measured in one go: a refresh draws the header anew.
    const [back, actions, title] = await page.evaluate(() => ['#back-list','.stage-head-actions','.stage-title-line'].map(s =>
      document.querySelector(s).getBoundingClientRect().toJSON()));
    assert(back.right <= actions.left, `${lang} ${width}: back is free`);
    assert(actions.bottom <= title.top + 1, `${lang} ${width}: the title is free`);
    await page.click('#back-list');
    await page.close();
  }
});

test('the last message stays in view above the options', {timeout:60000}, async t => {
  const page = await (await hub(t)).open({width:390});
  page.answer['agentsrc.messages'] = ({session_key}) => ({json:{result:{messages:Array.from({length:12}, (_, n) => ({sessionKey:session_key,
    externalId:'m' + n, role:n % 2 ? 'assistant' : 'user', createTimeMs:n * 1000,
    blocks:[{type:'text', text:n === 11 ? 'Which one?\n\nA: the first way\nB: the second way\nC: neither' : 'message ' + n}]}))}}});
  await item(page, 2).click(); // the first one is open from the start, with its options known
  await page.locator('#decision-bar .choice-btn').first().waitFor();
  const left = () => page.evaluate(() => { const s = document.querySelector('#message-stream'); return s.scrollHeight - s.clientHeight - s.scrollTop; });
  assert(await left() < 2, 'scrolled to the end');
});
