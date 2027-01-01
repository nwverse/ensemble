// Staying signed in on a device. Run with Node, Playwright and a freshly built personal-agent-club binary
// (CLUB, CHROMIUM as in inbox.test.cjs).
const browserType = require('playwright')[process.env.TEST_BROWSER || 'chromium']; // or firefox, webkit
const { spawn } = require('node:child_process');
const { mkdtempSync, readFileSync, rmSync, writeFileSync } = require('node:fs');
const { tmpdir } = require('node:os');
const assert = require('node:assert/strict');
const test = require('node:test');

const TOKEN = 'remember-test-admin-token-0123456789abcdef';
const OTHER = 'remember-test-other-token-0123456789abcdef';

test('remember this device', {timeout:90000}, async t => {
  const dir = mkdtempSync(tmpdir() + '/remember-');
  const file = dir + '/data/web-devices.json';
  let child, log = '', port = 0;
  async function start(token) {
    writeFileSync(dir + '/tokens.json', JSON.stringify({admin:[token]}), {mode:0o600});
    child = spawn(process.env.CLUB || 'bin/personal-agent-club', ['serve','--web','--listen','127.0.0.1:' + port,
      '--tokens',dir + '/tokens.json','--data',dir + '/data','--poll','0']);
    const url = await new Promise((resolve,reject) => {
      child.on('error', reject);
      child.on('exit', () => reject(Error('serve stopped: ' + log)));
      for (const stream of [child.stdout,child.stderr]) stream.on('data', data => {
        log += data;
        const match = String(data).match(/url="?(http:\/\/[^"\s]+)/);
        if (match) resolve(match[1]);
      });
    });
    port = new URL(url).port;
    return url;
  }
  const stop = () => new Promise(resolve => { child.removeAllListeners('exit'); child.on('exit', resolve); child.kill(); });
  t.after(async () => { await stop(); rmSync(dir, {recursive:true, force:true}); });
  const url = await start(TOKEN) + '/?lang=en';
  const browser = await browserType.launch({executablePath:process.env.TEST_BROWSER ? undefined : process.env.CHROMIUM});
  t.after(() => browser.close());
  const context = await browser.newContext({viewport:{width:390,height:844}});
  const urls = [];
  const open = async () => {
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    page.on('request', r => urls.push(r.url()));
    await page.goto(url);
    return page;
  };
  const signedIn = page => page.locator('#btn-sign-out').waitFor();
  const signedOut = page => page.locator('#auth-token-input').waitFor();
  const stored = page => page.evaluate(() => JSON.stringify([{...sessionStorage}, {...localStorage}, document.cookie]));
  const signIn = async (page, token, remember) => {
    await page.locator('#auth-token-input').fill(token);
    if (remember) await page.locator('#remember-device').check();
    await page.locator('#auth-token-input').press('Enter');
  };

  let page = await open();
  await signedOut(page);
  assert.equal(await page.locator('#remember-device').isChecked(), false);
  assert(await page.evaluate(() => document.querySelector('#modal-auth').scrollWidth <= innerWidth));

  // A wrong token is not kept anywhere, whatever the box says.
  await signIn(page, 'wrong-token-0123456789abcdef0123456789', true);
  await page.locator('#auth-error').waitFor();
  assert.equal(await stored(page), '[{},{},""]');
  assert.deepEqual(await context.cookies(), []);

  // Off: this tab only, as before.
  await page.locator('#remember-device').uncheck();
  await signIn(page, TOKEN, false);
  await signedIn(page);
  assert.deepEqual(await context.cookies(), []);
  let second = await open();
  await signedOut(second);
  await second.close();
  await page.locator('#btn-sign-out').click();
  await signedOut(page);
  assert.equal(await stored(page), '[{},{},""]');

  // On: the page holds neither the token nor the cookie.
  await signIn(page, TOKEN, true);
  await signedIn(page);
  assert.equal(await stored(page), '[{},{},""]');
  const [cookie] = await context.cookies();
  assert(cookie.httpOnly && cookie.sameSite === 'Strict');
  assert(Math.abs(cookie.expires - Date.now() / 1000 - 30 * 86400) < 60);
  assert(!cookie.value.includes(TOKEN));

  // A new tab and a restarted server still know it. Signing out in one tab signs out the others.
  second = await open();
  await signedIn(second);
  await stop();
  await start(TOKEN);
  await page.reload();
  await signedIn(page);

  // Without an answer from the server the cookie stays, so the page must not claim to be signed out.
  let said = '';
  page.on('dialog', d => { said = d.message(); d.dismiss(); });
  await page.route('**/v1/web/device', r => r.abort());
  await page.locator('#btn-sign-out').click();
  await page.waitForTimeout(300);
  assert.match(said, /^Not signed out/);
  await signedIn(page);
  await page.unroute('**/v1/web/device');

  await second.reload();
  await signedIn(second);
  await page.locator('#btn-sign-out').click();
  await Promise.all([signedOut(page), signedOut(second)]);
  assert.deepEqual(await context.cookies(), []);
  assert.equal(readFileSync(file,'utf8'), '{}');
  await second.close();

  // A cookie the browser refuses must not lock the owner out: this tab stays signed in.
  await page.route('**/v1/web/device', async r => r.request().method() === 'POST' ? r.fulfill({json:{}}) : r.continue());
  await signIn(page, TOKEN, true);
  await signedIn(page);
  assert.match(said, /this tab only/);
  await page.unroute('**/v1/web/device');
  await page.locator('#btn-sign-out').click();
  await signedOut(page);

  // cutCheck drops the request that checks the new cookie: the one without the token.
  const cutCheck = r => r.request().headers().authorization ? r.continue() : r.abort();
  const told = async pattern => {
    for (let i = 0; i < 100 && !pattern.test(said); i++) await page.waitForTimeout(50);
    assert.match(said, pattern);
  };

  // The server remembers the device, then the check is cut off: the server forgets it again, so "this tab only" is true.
  said = '';
  let posted = 0;
  page.on('response', r => { if (r.request().method() === 'POST' && r.url().endsWith('/device') && r.ok()) posted++; });
  await page.route('**/rpc', cutCheck);
  await signIn(page, TOKEN, true);
  await told(/this tab only/);
  await signedIn(page);
  assert.equal(posted, 1);
  assert.equal(readFileSync(file,'utf8'), '{}');
  assert.deepEqual(await context.cookies(), []);
  second = await open();
  await signedOut(second);
  await second.close();
  await page.unroute('**/rpc');
  await page.locator('#btn-sign-out').click();
  await signedOut(page);

  // The server cannot be told to forget it either: the page says that the device may be remembered. It is.
  said = '';
  await page.route('**/rpc', cutCheck);
  await page.route('**/v1/web/device', r => r.request().method() === 'DELETE' ? r.abort() : r.continue());
  await signIn(page, TOKEN, true);
  await told(/may already stay signed in/);
  await signedIn(page);
  await page.unroute('**/rpc');
  second = await open();
  await signedIn(second);
  await second.close();

  // Signing out without an answer: the tab lets go of its token and says that this was not confirmed.
  said = '';
  assert.match(await stored(page), /ensemble_token/);
  await page.locator('#btn-sign-out').click();
  await told(/server did not confirm/);
  // The page reloads. The cookie is still good, as it said. With the server back, signing out ends it.
  await signedIn(page);
  assert.equal(await stored(page), '[{},{},""]');
  await page.unroute('**/v1/web/device');
  await page.locator('#btn-sign-out').click();
  await signedOut(page);
  assert.equal(readFileSync(file,'utf8'), '{}');

  // Past its end date, on the server's clock.
  await signIn(page, TOKEN, true);
  await signedIn(page);
  await stop();
  const devices = JSON.parse(readFileSync(file,'utf8'));
  for (const device of Object.values(devices)) device.expires = new Date(Date.now() - 1000).toISOString();
  writeFileSync(file, JSON.stringify(devices));
  await start(TOKEN);
  await page.reload();
  await signedOut(page);
  assert.deepEqual(await context.cookies(), []);

  // A token taken out of the tokens file ends its devices.
  await signIn(page, TOKEN, true);
  await signedIn(page);
  await stop();
  await start(OTHER);
  await page.reload();
  await signedOut(page);
  assert.deepEqual(await context.cookies(), []);
  assert.equal(readFileSync(file,'utf8'), '{}');

  assert(!log.includes(TOKEN) && !log.includes(cookie.value), 'a secret is in the log');
  assert(!urls.some(u => u.includes(TOKEN) || u.includes(cookie.value)), 'a secret is in a URL');
});
