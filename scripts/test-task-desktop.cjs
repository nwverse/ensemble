// Optional offline UI regression suite. Run with Playwright and Chromium, e.g.
// CHROMIUM=/usr/bin/chromium node scripts/test-task-desktop.cjs
// The fixture never opens a provider page or requests OS capture permission.
const { chromium } = require('playwright');
const assert = require('node:assert/strict');
const path = require('node:path');

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM });
  try {
    const page = await browser.newPage();
    const errors = [];
    page.on('pageerror', e => errors.push(e.message));
    const assets = path.resolve(__dirname, '../internal/web/assets');
    await page.route('**/*', route => route.fulfill({
      contentType: 'text/html', body: '<main id="view-hub" class="hub-grid"><div id="mount"></div></main>'
    }));
    await page.goto('https://fixture.invalid/');
    await page.addStyleTag({ path: path.join(assets, 'styles.css') });
    await page.addStyleTag({ path: path.join(assets, 'desktop.css') });
    await page.addScriptTag({ path: path.join(assets, 'desktop.js') });
    await page.evaluate(() => {
      const controller = createTaskDesktop();
      const mount = document.getElementById('mount');
      window.render = (provider, status = 'active', id = 'task-1', owner = 'example', demo = false) => {
        const key = 'agent:' + provider + ':' + owner + ':' + id;
        const account = { accountId: 'example', provider, status };
        const session = { provider, accountId: 'example', sessionKey: key, title: 'Task'.repeat(80) };
        mount.replaceChildren();
        controller.sync({ view: 'hub', accounts: [account], sessions: [session],
          selectedSessionKey: key, lang: 'en', demo }, 'Example', mount);
      };
      window.nextSurface = 'browser';
      window.requests = 0;
      navigator.mediaDevices.getDisplayMedia = async options => {
        window.requests++;
        if (options.audio !== false) throw Error('Unexpected audio request');
        if (nextSurface === 'cancel') throw new DOMException('Cancelled', 'NotAllowedError');
        const canvas = document.createElement('canvas');
        const stream = canvas.captureStream(1);
        canvas.getContext('2d').fillRect(0, 0, 10, 10);
        window.track = stream.getVideoTracks()[0];
        track.getSettings = () => ({ displaySurface: nextSurface });
        if (window.delayPicker) await new Promise(resolve => { window.finishPicker = resolve; });
        return stream;
      };
    });
    const trigger = page.locator('#btn-task-desktop');
    const panel = page.locator('#task-desktop');
    const video = page.locator('video');
    const choose = () => page.click('#desktop-share');
    const stopped = async () => {
      assert.equal(await page.evaluate(() => track.readyState), 'ended');
      assert.equal(await video.evaluate(v => v.srcObject), null);
    };
    for (const args of [['chatgpt_chat'], ['chatgpt_codex', 'paused'], ['chatgpt_work', 'error'],
      ['dots', 'active', '../c/other'], ['dots', 'active', 'id?x'], ['dots', 'active', 'id', 'other']]) {
      await page.evaluate(args => render(...args), args);
      assert.equal(await trigger.count(), 0);
    }
    for (const [provider, prefix] of [['chatgpt_work', 'c'], ['dots', 'dots'], ['chatgpt_codex', 'local']]) {
      await page.evaluate(p => render(p), provider);
      await trigger.click();
      assert.equal(await page.getAttribute('#desktop-open', 'href'), 'https://chatgpt.com/' + prefix + '/task-1');
      assert.equal(await page.evaluate(() => requests), 0);
      await page.keyboard.press('Escape');
      assert.ok(await panel.isHidden());
    }
    await page.evaluate(() => render('chatgpt_codex', 'active', 'test', 'example', true));
    await trigger.click();
    assert.equal(await page.getAttribute('#desktop-open', 'href'), null);
    for (const width of [320, 390, 1440]) {
      await page.setViewportSize({ width, height: 844 });
      assert.ok(await panel.evaluate(p => p.scrollWidth === p.clientWidth));
    }
    await page.evaluate(() => { nextSurface = 'cancel'; });
    await choose();
    assert.match(await page.innerText('#desktop-status'), /No tab/);
    for (const type of ['window', 'monitor', 'unknown']) {
      await page.evaluate(type => { nextSurface = type; }, type);
      await choose();
      await stopped();
    }
    await page.evaluate(() => { nextSurface = 'browser'; delayPicker = true; });
    await choose();
    await page.click('#desktop-shell');
    await page.evaluate(() => { finishPicker(); delayPicker = false; });
    await stopped();
    await choose();
    assert.ok(await video.isVisible());
    await page.click('#desktop-view');
    await stopped();
    await choose();
    await page.evaluate(() => render('dots'));
    await stopped();
    assert.ok(await panel.isHidden());
    await trigger.click();
    await choose();
    await page.evaluate(() => render('dots'));
    assert.ok(await video.isVisible());
    await page.evaluate(() => render('dots', 'paused'));
    await stopped();
    assert.equal(await trigger.count(), 0);
    assert.deepEqual(errors, []);
    console.log('Task desktop checks passed');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
