// The start screen: a file or answer that never comes must not leave a blank or unexplained page.
// Run with Node, Playwright and a freshly built personal-agent-club binary (CLUB, CHROMIUM as in inbox.test.cjs).
const browserType = require('playwright')[process.env.TEST_BROWSER || 'chromium']; // or firefox, webkit
const { spawn } = require('node:child_process');
const { mkdtempSync, rmSync, writeFileSync } = require('node:fs');
const { tmpdir } = require('node:os');
const assert = require('node:assert/strict');
const test = require('node:test');

const TOKEN = 'boot-test-read-token-0123456789abcdef';

async function serve(t, ...args) {
  const dir = mkdtempSync(tmpdir() + '/boot-');
  writeFileSync(dir + '/tokens.json', JSON.stringify({read:[TOKEN]}));
  const child = spawn(process.env.CLUB || 'bin/personal-agent-club',
    ['serve','--listen','127.0.0.1:0','--data',dir + '/data','--poll','0',...args.map(a => a.replace('DIR',dir))]);
  t.after(() => { child.kill(); rmSync(dir, {recursive:true, force:true}); });
  return new Promise((resolve,reject) => {
    child.on('error', reject);
    child.on('exit', () => reject(Error('serve stopped')));
    for (const stream of [child.stdout,child.stderr]) stream.on('data', data => {
      const match = String(data).match(/url="?(http:\/\/[^"\s]+)/);
      if (match) resolve(match[1]);
    });
  });
}

const visible = (page, selector) => page.locator(selector).isVisible();

test('start screen', {timeout:90000, concurrency:true}, async t => {
  const [demo, tokens] = await Promise.all([serve(t,'--demo'), serve(t,'--web','--tokens','DIR/tokens.json')]);
  const browser = await browserType.launch({executablePath:process.env.TEST_BROWSER ? undefined : process.env.CHROMIUM});
  t.after(() => browser.close());

  // open loads the demo with one kind of request held, dropped or refused. mend() lets new ones through, release()
  // also answers the held ones.
  async function open(part, how, lang = 'en') {
    const context = await browser.newContext({viewport:{width:390,height:844}});
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    let broken = true;
    const held = [];
    if (part) await page.route(url => url.pathname.endsWith(part), route => {
      if (!broken) return route.continue();
      if (how === 'hang') return void held.push(route);
      return how === 'drop' ? route.abort() : route.fulfill({status:502, body:'bad gateway'});
    });
    const url = new URL(demo);
    url.searchParams.set('lang', lang);
    await page.goto(url.href, {waitUntil:'commit'});
    const mend = () => { broken = false; };
    return {page, context, mend, release: () => { mend(); for (const route of held.splice(0)) route.continue().catch(() => {}); }};
  }

  const cases = [['/styles.css','hang'],['/styles.css','drop'],['/app.js','hang'],['/app.js','drop'],
    ['/timeline.js','drop'],['/v1/web/meta','hang'],['/rpc','hang']];
  await Promise.all([
    ...cases.map(([part,how]) => t.test(`${part} ${how}`, async () => {
      const {page, context, mend} = await open(part, how);
      await page.locator('#boot-wait, #boot-stuck').first().waitFor({state:'attached'});
      // Painted although the file never came: a stalled style sheet used to keep the page white for good.
      await page.waitForFunction(() => performance.getEntriesByName('first-contentful-paint').length);
      if (how === 'hang') await page.locator('#boot-wait').waitFor({timeout:5000});
      const reload = page.locator('#boot a');
      // A style sheet that failed is known at once; anything else shows after ten seconds.
      await reload.waitFor({timeout:part === '/styles.css' && how === 'drop' ? 5000 : 15000});
      assert.match(await page.locator('#boot-stuck').innerText(), /did not load.*reload/i);
      assert(await page.evaluate(() => document.querySelector('#boot').scrollWidth <= innerWidth));
      mend();
      await reload.focus();
      await page.keyboard.press('Enter');
      await page.locator('#session-list .sess-item').first().waitFor();
      assert.equal(await page.locator('#boot').count(), 0);
      assert.equal(new URL(page.url()).search, '?lang=en');
      await context.close();
    })),
    t.test('opens without a trace of it', async () => {
      const {page, context} = await open();
      await page.locator('#session-list .sess-item').first().waitFor();
      assert.equal(await page.locator('#boot').count(), 0);
      await context.close();
    }),
    ...['/styles.css','/inbox.css'].map(part => t.test(`a late ${part} opens the workspace, styled`, async () => {
      const {page, context, release} = await open(part, 'hang');
      const sheets = [];
      page.on('request', r => { if (r.resourceType() === 'stylesheet') sheets.push(r.url()); });
      await page.locator('#boot-wait').waitFor();
      await page.waitForTimeout(1000);
      assert(await visible(page,'#boot') && !await visible(page,'#app') && !await visible(page,'#recovery'), 'an unstyled workspace is not shown');
      release();
      await page.locator('#session-list .sess-item').first().waitFor();
      assert.equal(await page.locator('#boot').count(), 0);
      assert.equal(await page.evaluate(() => [...document.styleSheets].filter(s => s.href && matchMedia(s.media.mediaText || 'all').matches).length), 3);
      assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('.topbar')).display), 'grid');
      assert.equal(new Set(sheets).size, sheets.length, 'a style sheet is fetched twice');
      await context.close();
    })),
    t.test('a late answer still opens the workspace', async () => {
      const {page, context, release} = await open('/rpc','hang','zh');
      await page.locator('#boot a').waitFor({timeout:15000});
      assert.equal(await page.locator('#boot a').innerText(), '重新加载');
      release();
      await page.locator('#session-list .sess-item').first().waitFor();
      assert.equal(await page.locator('#boot').count(), 0);
      await context.close();
    }),
    t.test('an error shows the reconnect bar, not the start screen', async () => {
      const {page, context} = await open('/v1/web/meta','refuse');
      await page.locator('#recovery:not(.hidden)').waitFor();
      assert.equal(await visible(page,'#boot'), false);
      await context.close();
    }),
    t.test('sign-in is not covered', async () => {
      const page = await browser.newPage();
      await page.goto(tokens);
      await page.locator('#auth-token-input').fill(TOKEN);
      await page.locator('#auth-submit').click();
      await page.locator('#modal-auth').waitFor({state:'hidden'});
      assert.equal(await page.locator('#boot').count(), 0);
      await page.close();
    }),
    t.test('the local key prompt is not covered', async () => {
      const page = await browser.newPage();
      await page.goto(new URL('/', demo).href);
      await page.locator('#auth-submit').click({trial:true, timeout:5000});
      assert.equal(await page.locator('#boot').count(), 0);
      await page.close();
    })
  ]);
});

test('the Persona page has no start screen', () => {
  const html = require('./companion/build.cjs')().files.get('index.html');
  assert(!/boot/.test(html));
  assert(!/media=/.test(html));
  const head = html.slice(0, html.indexOf('</head>'));
  assert.equal(head.match(/rel="stylesheet"/g).length, 3);
  assert.equal(html.match(/rel="stylesheet"/g).length, 3);
});
