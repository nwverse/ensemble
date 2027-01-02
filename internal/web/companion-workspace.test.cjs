// The companion workspace against the real endpoint, bridge and approval journal, over echo accounts and a fake
// decision list. Run with Node, Playwright and two freshly built programs:
//   go build -o /tmp/club ./cmd/personal-agent-club
//   go test -c -o /tmp/companion-fixture ./internal/extension
//   CLUB=/tmp/club COMPANION_FIXTURE=/tmp/companion-fixture node --test internal/web/companion-workspace.test.cjs
const browserType = require('playwright')[process.env.TEST_BROWSER || 'chromium']; // or firefox, webkit
const { spawn } = require('node:child_process');
const { mkdtempSync, rmSync, writeFileSync } = require('node:fs');
const http = require('node:http');
const { createInterface } = require('node:readline');
const assert = require('node:assert/strict');
const test = require('node:test');

const WRITE = 'companion-test-admin-token-0123456789abcdef';
const READ = 'companion-test-read-token-0123456789abcdef';
const PICNIC = 'Plan the harbor picnic';

test('companion workspace', {timeout:120000, concurrency:6}, async t => {
  const browser = await browserType.launch({executablePath:process.env.TEST_BROWSER ? undefined : process.env.CHROMIUM});
  t.after(() => browser.close());
  // hub.test stands for another computer's name: over plain HTTP the browser gives it no secure-page features. This
  // proxy is how every browser finds it, and it leads nowhere but to this computer.
  const names = http.createServer((q, w) => {
    const [, port, path] = q.url.match(/^http:\/\/hub\.test:(\d+)(\/.*)$/) || [];
    if (!port) return void w.writeHead(502).end(); // a browser's own background requests
    const up = http.request({host:'127.0.0.1', port, path, method:q.method, headers:q.headers},
      r => { w.writeHead(r.statusCode, r.headers); r.pipe(w); });
    up.on('error', () => w.destroy());
    w.on('close', () => up.destroy());
    q.pipe(up);
  });
  await new Promise(resolve => names.listen(0, '127.0.0.1', resolve));
  t.after(() => { names.closeAllConnections(); names.close(); });

  // stack is one server with its own standalone echo account and, with bridge, its own Persona side.
  async function stack(t, {bridge = true, mode, token = WRITE, width = 1280, scheme = 'light', query = '?lang=en', host} = {}) {
    const dir = mkdtempSync('/tmp/cw-'); // short: a socket's path is limited
    const children = [];
    t.after(() => { for (const c of children) c.kill('SIGKILL'); rmSync(dir, {recursive:true, force:true}); });
    writeFileSync(dir + '/tokens.json', JSON.stringify({admin:[WRITE], read:[READ]}), {mode:0o600});
    const args = ['serve','--web','--listen','127.0.0.1:0','--tokens',dir + '/tokens.json','--data',dir + '/data','--poll','0','--demo-echo'];
    let persona;
    if (bridge) {
      const fixture = spawn(process.env.COMPANION_FIXTURE, ['-test.run=^TestCompanionWebFixture$','-test.timeout=0'],
        {env:{...process.env, COMPANION_WEB_DIR:dir}, stdio:['pipe','pipe','inherit']});
      children.push(fixture);
      const waiting = [];
      const lines = createInterface({input:fixture.stdout});
      lines.on('line', line => waiting.shift()?.(line));
      const next = () => new Promise(resolve => waiting.push(resolve));
      const ready = await next();
      assert.match(ready, /^ready \//);
      args.push('--companion-socket', ready.slice(6));
      persona = command => { const answer = next(); fixture.stdin.write(command + '\n'); return answer; };
    }
    const child = spawn(process.env.CLUB || 'bin/personal-agent-club', args);
    children.push(child);
    const url = await new Promise((resolve,reject) => {
      child.on('exit', () => reject(Error('serve stopped')));
      for (const stream of [child.stdout,child.stderr]) stream.on('data', data => {
        const match = String(data).match(/url="?(http:\/\/[^"\s]+)/);
        if (match) resolve(match[1]);
      });
    });
    const added = await fetch(url + '/v1/spaces/default/rpc', {method:'POST', headers:{Authorization:'Bearer ' + WRITE},
      body:JSON.stringify({method:'club.accounts.add', params:{provider:'echo', credential:'echo-standalone'}})});
    assert(added.ok, await added.text());
    const context = await browser.newContext({viewport:{width, height:width < 760 ? 844 : 800}, colorScheme:scheme, locale:'en-US',
      ...(host && {proxy:{server:'http://127.0.0.1:' + names.address().port}})});
    t.after(() => context.close());
    await context.addInitScript(({token, mode}) => {
      if (token && !sessionStorage.getItem('ensemble_token')) sessionStorage.setItem('ensemble_token', token);
      if (mode && !localStorage.getItem('test.mode')) { localStorage.setItem('test.mode','1'); localStorage.setItem('ensemble.workspace',mode); }
    }, {token, mode});
    const page = await context.newPage();
    page.setDefaultTimeout(12000);
    const calls = [];
    page.on('request', r => {
      if (r.url().endsWith('/v1/web/companion')) calls.push(r.postDataJSON());
      else if (r.url().includes('/v1/spaces/')) calls.push({op:'standalone'});
    });
    const errors = [];
    page.on('pageerror', e => errors.push(e.message));
    t.after(() => assert.deepEqual(errors, []));
    await page.goto((host ? url.replace('127.0.0.1', host) : url) + '/' + query);
    const cw = name => page.locator('[data-cw=' + name + ']');
    const rows = page.locator('[data-cw=rows] button');
    return {page, persona, url, calls, cw, rows,
      count: op => calls.filter(c => c.op === op).length,
      openChat: title => rows.filter({hasText:title}).first().click(),
      request: text => cw('request').getByText(text).waitFor(),
      write: async text => { await cw('text').fill(text); await cw('ask').click(); }};
  }

  await Promise.all([
    t.test('without a bridge nothing is added', async t => {
      const {page, count} = await stack(t, {bridge:false});
      await page.locator('.sess-item').first().waitFor();
      await page.waitForTimeout(500);
      assert.equal(count('capabilities'), 1);
      assert.equal(await page.locator('#btn-settings, .cw, .cw-dialog, link[href*=companion]').count(), 0);
    }),

    t.test('a browser set to companion never falls back to standalone data', async t => {
      const {page, cw, count} = await stack(t, {bridge:false, mode:'companion'});
      await cw('down').getByText('no Persona companion bridge').waitFor();
      assert.equal(await page.locator('.sess-item').count(), 0);
      assert.equal(await page.locator('#app').isVisible(), false);
      assert.equal(count('standalone'), 0);
      await cw('settings').click();
      await page.getByRole('radio', {name:/Standalone/}).check();
      await page.getByRole('button', {name:'Save and open'}).click();
      await page.locator('.sess-item').first().waitFor();
      assert.equal(await page.locator('.cw').count(), 0);
    }),

    t.test('takes over from a start screen, and offers the Hub\'s sign-out', async t => {
      const {page, cw} = await stack(t, {bridge:false, mode:'companion'});
      await cw('down').getByText('no Persona companion bridge').waitFor();
      assert.equal(await cw('sign-out').isVisible(), false, 'this Hub has no sign-out');
      // A Hub that has both.
      await page.route(url => url.pathname === '/', async route => {
        const response = await route.fetch();
        await route.fulfill({response, body:(await response.text()).replace('<div id="app"', '<section id="boot">Opening</section>' +
          '<button id="btn-sign-out" type="button"></button>$&')});
      });
      await page.reload();
      await cw('down').getByText('no Persona companion bridge').waitFor();
      assert.equal(await page.locator('#boot').count(), 0);
      await page.evaluate(() => {
        document.querySelector('#btn-sign-out').onclick = () => location.reload();
        sessionStorage.setItem('ensemble.companion.requests', '[]');
      });
      await Promise.all([page.waitForEvent('load'), cw('sign-out').click()]);
      assert.equal(await page.evaluate(() => sessionStorage.getItem('ensemble.companion.requests')), null);
    }),

    t.test('switch, search, filter and read', async t => {
      const {page, cw, rows, calls, count, openChat} = await stack(t);
      await page.locator('.sess-item').first().waitFor();
      await page.locator('#btn-settings').click();
      assert(await page.getByRole('radio', {name:/Standalone/}).isChecked());
      await page.getByRole('button', {name:'Cancel'}).click();
      assert.equal(await page.locator('.cw').count(), 0);
      await page.locator('#btn-settings').click();
      await page.getByRole('radio', {name:/Companion/}).check();
      calls.length = 0;
      await page.getByRole('button', {name:'Save and open'}).click();
      await rows.filter({hasText:PICNIC}).waitFor();
      assert.equal(await page.locator('.sess-item').count(), 0);
      assert.equal(count('standalone'), 0);
      const all = await rows.count();
      assert.equal(all, 9); // five named ones and echo's own two for each account
      await cw('search').fill('HARBOR');
      assert.deepEqual((await rows.locator('strong').allInnerTexts()).sort(), ['Harbor ferry timetable', PICNIC]);
      await cw('filter').selectOption({label:'Claude Chat'});
      assert.deepEqual(await rows.locator('strong').allInnerTexts(), [PICNIC]);
      await cw('search').fill('no such title');
      await cw('count').getByText('No matching').waitFor();
      await cw('search').fill('');
      assert(await rows.count() < all);
      await openChat(PICNIC);
      await cw('log').getByText('echo: Add a rain plan').waitFor();
      assert.equal(await cw('log').locator('article').count(), 4);
      await openChat('Garden sensor');
      await cw('log').getByText('Hidden by Persona').first().waitFor();
      assert(!(await page.content()).includes('Fake0'));
      await openChat('Echo notes');
      await cw('closed').getByText('read-only here').waitFor();
      assert.equal(await cw('form').isVisible(), false);
      assert.equal(await page.evaluate(() => JSON.stringify({...localStorage})), '{"ensemble.workspace":"companion"}');
    }),

    ...[[390,'dark'],[1280,'light']].map(([width,scheme]) => t.test(`approved: sent once, keyboard only, ${width} ${scheme}`, async t => {
      const {page, persona, cw, count, request} = await stack(t, {mode:'companion', width, scheme});
      const key = name => page.keyboard.press(name);
      // Safari's own default: Tab stops at fields only, Option+Tab at buttons as well.
      const tab = browserType.name() === 'webkit' ? 'Alt+Tab' : 'Tab';
      const onto = async (what, check, step = tab) => {
        for (let i = 0; i < 40; i++) {
          if (await page.evaluate(check)) return;
          await key(step);
        }
        assert.fail('the keyboard does not reach ' + what);
      };
      await cw('rows').getByText(PICNIC).waitFor();
      await readable(page);
      await onto('the search', () => document.activeElement.dataset.cw === 'search');
      await page.keyboard.type('picnic');
      await onto('the conversation', () => document.activeElement.matches('[data-key]'));
      await key('Enter');
      await cw('log').getByText('echo: Add a rain plan').waitFor();
      await onto('the message', () => document.activeElement.id === 'cw-text');
      await page.keyboard.type('Also pack sunscreen');
      assert.equal(await cw('counter').innerText(), '19 / 200');
      await key('Enter');
      await request('Waiting for the owner to confirm in Persona');
      await request('Also pack sunscreen');
      await readable(page);
      assert.equal(await persona('cards'), '1');
      assert(await cw('text').isDisabled());
      // A reload finds the same request again instead of making one.
      await page.reload();
      await cw('rows').getByText('Waiting').waitFor();
      await cw('rows').getByText(PICNIC).click();
      await request('Waiting for the owner');
      assert.equal(await persona('sent Also pack sunscreen'), '0');
      await persona('approve');
      await request('Sent once');
      await cw('log').getByText('echo: Also pack sunscreen').waitFor();
      await readable(page);
      await page.waitForTimeout(4000);
      assert.equal(await persona('sent Also pack sunscreen'), '1');
      assert.equal(await cw('log').getByText('echo: Also pack sunscreen').count(), 1);
      assert.equal(count('submit'), 1);
      await onto('the notice', () => document.activeElement.dataset.cw === 'dismiss');
      await key('Enter');
      assert.equal(await page.evaluate(() => document.activeElement.id), 'cw-text');
      if (width < 760) {
        await onto('the way back', () => document.activeElement.dataset.cw === 'back', 'Shift+' + tab); // not every browser starts over at the end
        await key('Enter');
        assert(await cw('rows').isVisible());
      }
    })),

    t.test('over plain HTTP from another computer', async t => {
      const {page, persona, cw, rows, openChat, write, request, count} = await stack(t, {mode:'companion', host:'hub.test'});
      assert.equal(new URL(page.url()).hostname, 'hub.test');
      assert.equal(await page.evaluate(() => isSecureContext), false);
      await rows.first().waitFor();
      await cw('search').fill('picnic');
      assert.equal(await rows.count(), 1);
      await openChat(PICNIC);
      await cw('log').getByText('echo: Add a rain plan').waitFor();
      await write('Bring a first aid kit');
      await request('Waiting for the owner');
      assert.equal(await persona('sent Bring a first aid kit'), '0');
      await persona('approve');
      await request('Sent once');
      await cw('log').getByText('echo: Bring a first aid kit').waitFor();
      await page.waitForTimeout(3500);
      assert.equal(await persona('sent Bring a first aid kit'), '1');
      assert.equal(count('submit'), 1);
    }),

    t.test('declined: says so and sends nothing', async t => {
      const {page, persona, openChat, write, request, count} = await stack(t, {mode:'companion'});
      await openChat(PICNIC);
      await write('Invite the whole street');
      await request('Waiting for the owner');
      await persona('decline');
      await request('The owner declined');
      await page.waitForTimeout(3500);
      assert.equal(await persona('sent Invite the whole street'), '0');
      assert.equal(count('submit'), 1);
    }),

    t.test('over ten minutes: says so and does not ask again', async t => {
      const {page, openChat, write, request, count, persona, cw} = await stack(t, {mode:'companion'});
      await page.clock.install();
      await page.reload();
      await openChat(PICNIC);
      await write('Too late');
      await request('Waiting for the owner');
      await page.clock.fastForward('09:55');
      const seen = count('task');
      await page.clock.fastForward(3100);
      while (count('task') === seen) await new Promise(r => setTimeout(r, 50));
      await page.waitForTimeout(300).catch(() => {});
      await page.route('**/v1/web/companion', async route => route.request().postDataJSON().op === 'task'
        ? route.fulfill({json:{mode:'persona-companion', available:true, task:{id:route.request().postDataJSON().task_id, state:'denied'}}})
        : route.continue());
      await page.clock.fastForward(6000);
      await request('Expired, not sent');
      await request('did not confirm within 10 minutes');
      // Away for longer: nobody saw which of the two it was, so the page does not claim to know.
      await openChat('Translate the museum');
      await page.unroute('**/v1/web/companion');
      await write('Too late again');
      await request('Waiting for the owner');
      await page.route('**/v1/web/companion', async route => route.request().postDataJSON().op === 'task'
        ? route.fulfill({json:{mode:'persona-companion', available:true, task:{id:route.request().postDataJSON().task_id, state:'denied'}}})
        : route.continue());
      await page.clock.fastForward('20:00');
      await request('declined, or 10 minutes passed');
      assert.equal(count('submit'), 2);
      assert.equal(await persona('sent Too late'), '0');
      assert.equal(await cw('again').count(), 0);
    }),

    t.test('unknown outcome: says so and does not ask again', async t => {
      const {page, persona, openChat, write, request, count, cw} = await stack(t, {mode:'companion'});
      await openChat(PICNIC);
      await write('Ring the bell #unconfirmed');
      await request('Waiting for the owner');
      await persona('approve');
      await request('Outcome unknown');
      assert.equal(await cw('again').count(), 0);
      // The extension restarted: it no longer knows the request.
      await openChat('Translate the museum');
      await write('Second page too');
      await request('Waiting for the owner');
      await persona('restart');
      await request('Outcome unknown');
      await page.waitForTimeout(3500);
      assert.equal(count('submit'), 2);
      assert.equal(await persona('sent Second page too'), '0');
    }),

    t.test('a lost answer: asking again is the owner\'s step and still sends once', async t => {
      const {page, persona, openChat, write, request, count, cw} = await stack(t, {mode:'companion'});
      await openChat(PICNIC);
      let lose = true;
      await page.route('**/v1/web/companion', async route => {
        if (!lose || route.request().postDataJSON().op !== 'submit') return route.continue();
        lose = false;
        await route.fetch();
        await route.abort();
      });
      await write('Bring the kite');
      await request('No answer from Persona');
      await page.waitForTimeout(3500);
      assert.equal(count('submit'), 1);
      await cw('again').click();
      await request('Waiting for the owner');
      assert.equal(await persona('cards'), '1');
      await persona('approve');
      await request('Sent once');
      assert.equal(await persona('sent Bring the kite'), '1');
    }),

    t.test('disconnected: says so, shows nothing else, comes back', async t => {
      const {page, persona, openChat, cw, rows, count} = await stack(t, {mode:'companion', width:390});
      await openChat(PICNIC);
      await cw('log').getByText('echo: Add a rain plan').waitFor();
      await cw('text').fill('A draft');
      await persona('down');
      await cw('down').getByText('Persona is disconnected').waitFor({timeout:20000});
      assert.equal(await rows.count(), 0);
      assert.equal(await cw('log').isVisible(), false);
      assert.equal(await page.locator('.sess-item').count(), 0);
      assert.equal(count('standalone'), 0);
      await readable(page);
      await persona('up');
      await cw('retry').click();
      await cw('log').getByText('echo: Add a rain plan').waitFor();
      assert.equal(await cw('text').inputValue(), 'A draft');
    }),

    t.test('only what Persona takes can be asked', async t => {
      const {page, openChat, cw, count, persona, write} = await stack(t, {mode:'companion'});
      await openChat(PICNIC);
      for (const [text, says] of [['x'.repeat(201),'1 over the limit'], ['two\nlines','One line only'], ['two  spaces','single, ordinary spaces'],
        ['wide\u3000space','single, ordinary spaces'], ['zero\u200bwidth','invisible character']]) {
        await cw('text').fill(text);
        await cw('fault').getByText(says).waitFor();
        assert(await cw('ask').isDisabled(), text);
        await cw('text').press('Enter');
      }
      await cw('text').fill('  ');
      assert(await cw('ask').isDisabled());
      assert.equal(count('submit'), 0);
      await cw('text').fill('😀'.repeat(200)); // 200 characters, as Persona counts them
      assert(await cw('ask').isEnabled());
      // Refused by Persona itself: said as such, not as a lost answer, and the text stays to be changed.
      const secret = 'key sk-ant-api03-' + 'Fake0'.repeat(19) + '-FakeAA';
      await write(secret);
      await cw('fault').getByText('Persona did not accept this text').waitFor();
      await cw('fault').getByText('Nothing was sent').waitFor();
      assert.equal(await persona('cards'), '0');
      assert.equal(await cw('request').isVisible(), false);
      assert.equal(await cw('text').inputValue(), secret);
      // Sending ends while the page is open.
      await persona('control read');
      await write('Now too late');
      await cw('fault').getByText('does not allow sending').waitFor();
      await page.reload();
      await openChat(PICNIC);
      await cw('closed').getByText('read-only here').waitFor();
    }),

    t.test('a read token reads only, and text can stay private', async t => {
      const {openChat, cw, persona, page} = await stack(t, {mode:'companion', token:READ});
      await openChat(PICNIC);
      await cw('closed').getByText('read-only here').waitFor();
      assert.equal(await cw('fresh').isVisible(), false);
      await persona('content off');
      await page.reload();
      await openChat(PICNIC);
      await cw('log').getByText('does not share the text').waitFor();
      assert.equal(await cw('form').isVisible(), false);
    }),

    t.test('a new conversation opens once it is sent', async t => {
      const {openChat, cw, persona, write, request, page, rows} = await stack(t, {mode:'companion'});
      await rows.first().waitFor();
      await cw('fresh').click();
      await cw('to-account').selectOption({label:'Grok Bot'});
      await write('Name three quiet beaches');
      await request('Waiting for the owner');
      await persona('approve');
      await cw('log').getByText('echo: Name three quiet beaches').waitFor();
      await request('Sent once');
      assert.equal(await persona('sent Name three quiet beaches'), '1');
      assert.equal(await page.locator('[aria-current=true]').count(), 1);
    }),

    t.test('a refused token asks for another, in Chinese too', async t => {
      const {page, cw, rows} = await stack(t, {mode:'companion', token:'not-a-token-0123456789abcdef0123456789', query:''});
      await page.locator('#auth-token-input').waitFor();
      assert.equal(await rows.count(), 0);
      await page.locator('#auth-token-input').fill(WRITE);
      await page.locator('#auth-submit').click();
      await cw('rows').getByText(PICNIC).waitFor();
      assert.equal(await cw('status').innerText(), '已连接 Persona');
      await cw('lang').click();
      assert.equal(await cw('status').innerText(), 'Connected to Persona');
    })
  ]);

  // readable: nothing is wider than the window and every text stands out from what is behind it.
  async function readable(page) {
    const bad = await page.evaluate(() => {
      const rgb = s => { const [r,g,b,a = 1] = s.match(/[\d.]+/g).map(Number); return {c:[r,g,b], a}; };
      const light = c => { const [r,g,b] = c.map(v => (v /= 255) <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4); return .2126 * r + .7152 * g + .0722 * b; };
      const out = [];
      if (document.documentElement.scrollWidth > innerWidth) out.push('wider than the window');
      for (const el of document.querySelectorAll('.cw *')) {
        if (!el.checkVisibility() || el.matches(':disabled') || ![...el.childNodes].some(n => n.nodeType === 3 && n.data.trim())) continue;
        const box = el.getBoundingClientRect();
        if (box.right > innerWidth + 1 || box.left < -1) out.push('cut off: ' + el.textContent.slice(0, 40));
        let behind = el;
        while (behind && rgb(getComputedStyle(behind).backgroundColor).a < 1) behind = behind.parentElement;
        const [a, b] = [light(rgb(getComputedStyle(el).color).c), light(rgb(getComputedStyle(behind).backgroundColor).c)].sort((x, y) => y - x);
        if ((a + .05) / (b + .05) < 4.5) out.push('low contrast: ' + el.textContent.slice(0, 40));
      }
      return out;
    });
    assert.deepEqual(bad, []);
  }
});

test('the Persona page carries none of it', () => {
  const {files} = require('./companion/build.cjs')();
  assert(!/companion-workspace/.test(files.get('index.html')));
  assert(![...files.keys()].some(name => name.includes('companion-workspace')));
});
