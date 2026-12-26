// Build testdata/host.go and point PERSONA_GUEST at Persona web/src/lib/html-runtime/web-bundle-guest.js.
const {chromium} = require('playwright');
const {spawn} = require('node:child_process');
const {createInterface} = require('node:readline');
const {once} = require('node:events');
const {mkdtempSync,readFileSync,rmSync} = require('node:fs');
const {tmpdir} = require('node:os');
const assert = require('node:assert/strict');
const test = require('node:test');

function bundle() {
  const guest = readFileSync(process.env.PERSONA_GUEST,'utf8');
  const {files}=require('./companion/build.cjs')();
  return files.get('index.html')
    .replace('<head>', () => '<head><script>' + guest + '({nonce:"test",desktop:true,dark:false,vars:{},modules:[]})</script>')
    .replace('<script type="module" src="assets/inbox.js"></script>',()=>'<script type="module">'+files.get('assets/inbox.js')+'</script>')
    .replace(/<link rel="stylesheet" href="(assets\/[\w.]+)" \/>/g, (_,file) => '<style>' + files.get(file) + '</style>');
}

test('privileged page ships only guest assets and confirmed writes', () => {
  const {files,manifest} = require('./companion/build.cjs')();
  assert.doesNotMatch(files.get('index.html'), /assets\/(standalone|desktop)\.js/);
  assert.doesNotMatch(files.get('assets/inbox.js'), /https?:\/\/|\/v1\/|\bfetch\s*\(/);
  for (const name of manifest.allowed_actions) assert.equal(manifest.action_metadata[name].confirm,true);
  for (const file of manifest.files) {
    const bytes = Buffer.from(files.get(file.path));
    assert.equal(bytes.length,file.bytes);
    assert.equal(require('node:crypto').createHash('sha256').update(bytes).digest('hex'),file.sha256);
  }
});

async function harness(t) {
  const dir = mkdtempSync(tmpdir() + '/dual-');
  const browser = await chromium.launch({executablePath:process.env.CHROMIUM});
  let host;
  async function start() {
    const child = spawn(process.env.HOST170, [dir], {stdio:['pipe','pipe','inherit']});
    const lines = createInterface({input:child.stdout})[Symbol.asyncIterator]();
    const read = async () => JSON.parse((await lines.next()).value);
    const {url} = await read();
    return {url, call: async msg => {
      child.stdin.write(JSON.stringify(msg)+'\n');
      return read();
    }, stop:async () => {
      const done = once(child,'exit');
      child.stdin.end();
      await done;
    }};
  }
  t.after(async () => {
    await browser.close();
    await host?.stop();
    rmSync(dir,{recursive:true,force:true});
  });
  const errors = [];
  const calls = [];
  const contract = require('./companion/build.cjs')().manifest;
  async function mount(owner,width,secret) {
    const page = await browser.newPage({viewport:{width,height:840}});
    page.setDefaultTimeout(12000);
    if (secret) {
      page.on('request',r=>{ if ((r.url()+(r.postData()||'')).includes(secret)) errors.push('plaintext in request'); });
      page.on('console',m=>{ if (m.text().includes(secret)) errors.push('plaintext in console'); });
    }
    page.on('pageerror',e => errors.push(e.message));
    let root = page;
    if (owner) {
      await page.route('http://127.0.0.1/fixture',r=>r.fulfill({contentType:'text/html',body:'<body></body>'}),{times:1});
      await page.goto('http://127.0.0.1/fixture');
      await page.route('**/*',route => {errors.push('unexpected guest network');return route.abort();});
      await page.exposeFunction('bridge',async msg => {
        assert((msg.kind==='query'?contract.allowed_queries:contract.allowed_actions).includes(msg.name));
        if (msg.kind==='action') assert(contract.action_metadata[msg.name].confirm);
        if (secret && JSON.stringify(msg).includes(secret)) errors.push('plaintext in guest');
        calls.push(msg.name);
        return host.call({...msg,owner});
      });
      await page.evaluate(html => {
        window.addEventListener('message',event => {
          if (event.data?.nonce !== 'test') return;
          const port = event.ports[0];
          port.onmessage = async ({data}) => {
            if (!['query','action'].includes(data.kind)) return;
            const {id,nonce,name,kind,input,gesture} = data;
            if (kind === 'action' && !gesture) throw Error('missing user gesture');
            const r = await window.bridge({kind,name,params:JSON.parse(input)});
            port.postMessage({id,nonce,ok:r.ok,value:kind==='query'?r.data:{data:r.data}});
          };
        });
        const frame = document.createElement('iframe');
        frame.setAttribute('sandbox','allow-scripts');
        frame.style='position:fixed;inset:0;width:100%;height:100%;border:none';
        frame.srcdoc=html;
        document.body.append(frame);
      },bundle());
      root=page.frameLocator('iframe');
    } else {
      await page.goto(host.url);
    }
    const el = s => root.locator(s).first();
    await el('.sess-item[data-session-key]').waitFor();
    return {page,el,root};
  }

  host=await start();
  return {mount,calls,errors,host,restart:async()=>{await host.stop();host=await start();return host;}};
}

for (const size of [320,390,1440]) test('same inbox with isolated SQLite stores and a live SDK bundle at '+size, {timeout:150000}, async t => {
  const h=await harness(t);
  const {mount,calls,errors}=h;
  let host=h.host;
  async function exercise(owner,width,content) {
    const {page,el,root} = await mount(owner,width);
    assert.equal(await root.locator('#rooms button').count(),0);
    const main = root.locator('.sess-item[data-session-key]').filter({hasText:'main'}).first();
    await main.click();
    await el('#composer-input').fill('Private direct chat '+content);
    await el('#btn-send').click();
    await el('.msg-row.assistant').waitFor();
    if (await el('#back-list').isVisible()) await el('#back-list').click();
    await el('#new-group').click();
    assert(await el('#group-picker').evaluate(d=>d.scrollWidth<=d.clientWidth && d.getBoundingClientRect().right<=innerWidth));
    await el('#group-name').fill('Team <'+content+'>');
    const boxes=root.locator('#members input');
    assert.equal(await boxes.count(),2);
    await boxes.nth(0).check();
    await boxes.nth(1).check();
    await el('#create-room').click();
    await el('#recipient').waitFor();
    assert.equal(await root.locator('.msg-row').count(),0);
    assert(await el('#btn-send').isDisabled());
    const compose=async text=>{
      await el('#recipient').selectOption({index:1});
      await el('#composer-input').fill(text);
      await el('#btn-send').click();
      await el('[data-action=approve]').waitFor();
    };
    await compose(content);
    await el('[data-action=approve]').click();
    await el('[data-action=send]').waitFor();
    assert.equal(await root.locator('.msg-row.assistant').count(),0);
    await el('[data-action=send]').click();
    await el('.msg-row.assistant').waitFor();
    const transcript = await el('#message-stream').innerText();
    assert(transcript.includes(content));
    assert(!transcript.includes('Private direct chat'));
    await compose('cancel fixture');
    await el('[data-action=revoke]').click();
    await root.getByText('revoked',{exact:true}).first().waitFor();
    await page.close();
    t.diagnostic('create, approve, send, revoke passed at ' + width + (owner?' SDK':' HTTP'));
  }
  async function check(owner,width,content,excluded) {
    const {page,el,root}=await mount(owner,width);
    assert((await el('#rooms button').innerText()).includes('Team <'+content+'>'));
    await root.locator('.sess-item[data-session-key]').filter({hasText:'main'}).first().click();
    await root.getByText('Private direct chat '+content,{exact:true}).first().waitFor();
    assert(!(await el('#message-stream').innerText()).includes(excluded));
    if (await el('#back-list').isVisible()) await el('#back-list').click();
    await el('#rooms button').click();
    assert(await el('body').evaluate(b=>b.scrollWidth<=window.innerWidth));
    await el('.msg-row.assistant').waitFor();
    const history=await el('#message-stream').innerText();
    assert(history.includes(content) && !history.includes(excluded));
    assert.equal(await root.locator('.msg-row.assistant').count(),1);
    assert(history.includes('revoked'));
    return {page,el};
  }
  await exercise(null,size,'Local only');
  await exercise('one',size,'Host only');
  const {data:owned}=await host.call({owner:'one',kind:'query',name:'club.groups.list',params:{}});
  assert.equal(owned.length,1);
  const foreign = await host.call({owner:'two',kind:'query',name:'club.groups.status',params:{
    group_id:owned[0].group_id,task_id:owned[0].task_ids[0]
  }});
  assert.equal(foreign.ok,false);
  const other=await mount('two',390);
  assert.equal(await other.root.locator('#rooms button').count(),0);
  await other.page.close();
  const local=await check(null,390,'Local only','Host only');
  const denied = await local.page.evaluate(async group => {
    const r = await fetch('/v1/spaces/default/rpc',{method:'POST',
      headers:{'Content-Type':'application/json','X-Ensemble-Web':'1'},
      body:JSON.stringify({method:'club.groups.get',params:{group_id:group.group_id}})});
    return Boolean((await r.json()).error);
  },owned[0]);
  assert(denied);
  await local.page.reload();
  await local.el('#rooms button').waitFor();
  await local.page.close();
  await (await check('one',390,'Host only','Local only')).page.close();
  host=await h.restart();
  await (await check(null,320,'Local only','Host only')).page.close();
  const active=await check('one',320,'Host only','Local only');
  await host.call({kind:'revoke'});
  await active.el('#back-list').click();
  await active.el('#reload-groups').click();
  await active.el('#access-denied').waitFor();
  assert.equal(await active.el('#message-stream').textContent(),'');
  assert.equal(calls.filter(s=>s==='club.groups.send').length,1);
  assert.deepEqual(errors,[]);
  t.diagnostic('reload, process restart, separate owner, revocation and no replay passed');
});

test('Cursor Web uses scoped vaults, verified builds and one confirmed launch per owner', {timeout:90000},async t=>{
  const {host,mount,errors}=await harness(t);
  const count=async()=> (await host.call({kind:'count'})).data;
  const testKey=require('node:crypto').randomUUID();
  for(const [owner,width,prior] of [[null,320,0],['one',390,1]]){
    const {page,el,root}=await mount(owner,width,testKey);
    const click=s=>el(s).click();
    const state=async pattern=>root.locator('#cursor-state').filter({hasText:pattern}).waitFor({timeout:4000});
    const start='#modal-start-submit';
    await click('#btn-new-task');
    await el('#start-account-select').selectOption('@cursor');
    assert.equal(await root.locator('#start-account-select option').count(),owner?1:3);
    await el('#cursor-key').fill(testKey);
    await click('#cursor-pair');
    await state(/已保护|protected/);
    assert.equal(await el('#cursor-key').inputValue(),'');
    await click('#cursor-pair');
    await el('#cursor-environment').waitFor({timeout:5000});
    assert(await el(start).isDisabled());
    await click('#cursor-list');
    await el('#cursor-saved').selectOption('mac-smoke');
    assert.equal(await el('#cursor-environment').inputValue(),'mac-smoke');
    await el('#cursor-os').selectOption('windows');
    await click('#cursor-check');
    await state(/不匹配|mismatch/);
    assert(await el(start).isDisabled());
    await el('#cursor-os').selectOption('macos');
    await click('#cursor-check');
    await state(/bld-/);
    assert(await el(start).isDisabled());
    await el('#cursor-confirm').check();
    await el('#start-text-input').fill('fixture task');
    assert(await el(start).isDisabled());
    await el('#cursor-confirm').check();
    await host.call({kind:'rename',name:'on'});
    await click(start);
    await state(/唯一匹配|No unique/);
    assert.equal(await count(),prior);
    assert(await el(start).isDisabled());
    await host.call({kind:'rename',name:'off'});
    await click('#cursor-check');
    await state(/bld-/);
    await el('#cursor-confirm').check();
    await host.call({kind:'change',name:'on'});
    await click(start);
    await state(/构建已变化|Build changed/);
    assert.equal(await count(),prior);
    await host.call({kind:'change',name:'off'});
    await click('#cursor-check');
    await state(/bld-/);
    assert(await el('#modal-start .modal-card').evaluate(e=>e.scrollWidth<=e.clientWidth+1));
    assert(!await el('#cursor-verify').isChecked());
    assert.match(await el('#cursor-verify-field').textContent(),/无需登录|without signing in/);
    await el('#cursor-confirm').check();
    if(owner){
      await el('#cursor-verify').check();
      assert(!await el('#cursor-confirm').isChecked());
      assert(await el(start).isDisabled());
      await el('#cursor-confirm').check();
    }
    await click(start);
    await el('#modal-start').waitFor({state:'hidden',timeout:5000});
    assert.equal(await count(),prior+1);
    assert.equal((await host.call({kind:'verified'})).data,!!owner);
    assert(!await page.evaluate(k=>JSON.stringify([sessionStorage,localStorage,location.href]).includes(k),testKey));
    await page.close();
    t.diagnostic('checked mismatch, rename, build drift, consent and one synthetic POST at '+width+' '+(owner?'SDK':'HTTP'));
  }
  const other=await mount('two',1440);
  await other.el('#btn-new-task').click();
  assert.equal(await other.root.locator('#start-account-select option').count(),1);
  await host.call({kind:'revoke'});
  const denied=await host.call({kind:'query',owner:'two',name:'club.cursor.prepare',params:{}});
  assert.equal(denied.ok,false);
  assert.equal(await count(),2);
  assert.deepEqual(errors,[]);
});

for (const owner of [null,'one']) test('Cursor lost response and immediate GET, reload and reconcile '+(owner?'SDK':'HTTP'),{timeout:60000},async t=>{
  const {host,mount,errors}=await harness(t);
  const fault=async name=>(await host.call({kind:'fault',name})).data;
  const key=require('node:crypto').randomUUID();
  let view=await mount(owner,390,key);
  const click=s=>view.el(s).click();
  const state=async pattern=>view.root.locator('#cursor-state').filter({hasText:pattern}).waitFor({timeout:5000});
  const account='#start-account-select';
  const launch='#modal-start-submit';
  const unknown=/结果未知|outcome unknown/;
  await click('#btn-new-task');
  await view.el(account).selectOption('@cursor');
  await view.el('#cursor-key').fill(key);
  await click('#cursor-pair');
  await state(/已保护|protected/);
  await click('#cursor-pair');
  await view.el('#cursor-environment').waitFor();
  const id=await view.el(account).inputValue();
  async function preview(){
    await view.el('#cursor-environment').fill('mac-smoke');
    await view.el('#cursor-os').selectOption('macos');
    await click('#cursor-check');
  }
  await preview();
  await state(/bld-/);
  await view.el('#start-text-input').fill('fixture task');
  await view.el('#cursor-confirm').check();
  await fault('on');
  await click(launch);
  await state(unknown);
  const lost=await fault('on');
  assert.equal(lost.posts,1);
  assert.match(lost.id,/^bc-/);
  assert(lost.reads>=1);
  if(owner){
    await view.page.close();
    view=await mount(owner,390,key);
  }else{
    await view.page.reload();
    await view.el('.sess-item[data-session-key]').waitFor();
  }
  await click('#btn-new-task');
  await view.el(account).selectOption(id);
  await preview();
  await state(unknown);
  assert(await view.el(launch).isDisabled());
  await click('#cursor-receipt');
  await state(new RegExp(lost.id));
  await state(unknown);
  const pending=await fault('off');
  assert(pending.reads>lost.reads);
  await click('#cursor-receipt');
  await state(/已核实启动|Launch verified/);
  await state(new RegExp(lost.id));
  const verified=await fault('off');
  assert.equal(verified.reads,pending.reads+1);
  assert.equal(verified.posts,1);
  assert.equal(verified.id,lost.id);
  assert(await view.el(launch).isDisabled());
  assert.deepEqual(errors,[]);
  t.diagnostic('exact same agent ID, one POST, blocked pending preview, GET-only verification after reload');
});
