// Shared by the standalone owner page and the sandboxed Persona bundle.
// No key, task, review or environment selection is put in browser storage.
function createCursorTask({byId, state, rpc, refreshAll, companion}) {
  const select = byId('start-account-select');
  const submit = byId('modal-start-submit');
  const key = byId('cursor-key');
  const name = byId('cursor-environment');
  const os = byId('cursor-os');
  const confirm = byId('cursor-confirm');
  const verify = byId('cursor-verify');
  const message = byId('cursor-state');
  const pair = byId('cursor-pair');
  const list = byId('cursor-list');
  const saved = byId('cursor-saved');
  const check = byId('cursor-check');
  const tr = (zh,en) => state.lang === 'zh' ? zh : en;
  const active = () => state.accounts.some(a => a.accountId === select.value && a.provider === 'cursor_cloud');
  const adding = () => select.value === '@cursor';
  let epoch = 0, sealed, review, busy = false;
  function reason(code) {
    const reasons = {
      secure: tr('需要安全页面和有效的密钥（最多 190 字节）。','Use a secure page and a valid key of up to 190 bytes.'),
      pair: tr('无法验证账号。请检查密钥、权限和网络，并刷新账号列表。','Could not verify the account. Check the key, permissions and connectivity, then refresh accounts.'),
      paired: tr('账号已存在，请从列表选择。','Already connected. Select the existing account.'),
      account: tr('账号不可用，请检查连接和暂停状态。','Account unavailable. Check its connection and pause status.'),
      quota: tr('额度已用尽，无法启动。','Quota exhausted. Launch blocked.'),
      platform: tr('系统不匹配或无法验证。请检查仓库覆盖配置。','OS mismatch or unverified. Check for a repository override.'),
      build: tr('构建已变化或未生效。请重新检查。','Build changed or not active. Check again.'),
      environment: tr('无法唯一匹配环境。请核对完整名称和访问权。','No unique environment. Check its exact name and access.'),
      expired: tr('确认已失效，请重新检查。','Review expired or already used. Check again.'),
      input: tr('请填写准确的环境名并选择系统。','Enter the exact saved name and select an OS.'),
      busy: tr('检查过多，三分钟后再试。','Too many checks. Try again in three minutes.'),
      unknown: tr('启动结果未知。请只读复查，切勿直接重试。','Launch outcome unknown. Use Recheck last launch. Do not resubmit.'),
      check: tr('未能核实环境，未启动。检查账号权限和网络。','Environment unverified. Nothing launched. Check access and connectivity.')
    };
    return reasons[code] || reasons.check;
  }
  function draw() {
    const add = adding(), cursor = active();
    byId('cursor-add').hidden = !add;
    byId('cursor-target').hidden = !cursor;
    byId('cursor-verify-field').hidden = !cursor;
    byId('cursor-panel').hidden = !(add || cursor);
    byId('cursor-consent').hidden = !review;
    byId('modal-start').classList.toggle('pairing', add);
    pair.textContent = sealed ? tr('确认保存到当前账号库','Confirm and save here') : tr('保护密钥','Protect key');
    key.disabled = !!sealed || busy;
    pair.disabled = busy || (!sealed && !key.value.trim()) || !window.isSecureContext || state.demo;
    check.disabled = busy || !name.value.trim() || !os.value || state.demo || !window.isSecureContext;
    list.disabled = busy || state.demo || !window.isSecureContext;
    byId('cursor-receipt').disabled = list.disabled;
    saved.disabled = busy;
    for (const id of ['start-title-input','start-text-input','start-model-select','modal-start-close','modal-start-cancel']) byId(id).disabled = busy;
    submit.disabled = busy || add || (cursor ? !review || !confirm.checked : companion || !select.value);
    submit.classList.toggle('hidden',add);
    select.disabled = busy;
    for (const el of [name, os, confirm, verify]) el.disabled = busy;
  }
  function invalidate() {
    ++epoch;
    busy = false;
    sealed = review = null;
    key.value = '';
    confirm.checked = false;
    message.textContent = '';
    byId('start-error').classList.add('hidden');
    draw();
  }
  function reset() {
    saved.replaceChildren();
    saved.hidden = true;
    name.value = os.value = '';
    verify.checked = false;
    invalidate();
    if (state.demo || !window.isSecureContext) message.textContent = tr('需要安全连接的正式工作台。演示模式不支持此操作。','Use a secure, non-demo workspace.');
  }
  function options() {
    select.add(new Option(tr('＋ 添加 Cursor Cloud 账号','＋ Add Cursor Cloud account'),'@cursor'));
    byId('cursor-owner').textContent = (companion ? 'Persona' : 'Standalone · '+state.space) +
      tr(' · 仅存入当前保管库，验证时连接 api.cursor.com。',' · Saved only in this vault. Verification contacts api.cursor.com.');
  }
  const target = () => ({account_id:select.value,environment:name.value.trim(),platform:os.value});
  key.oninput = draw;
  os.onchange = invalidate;
  confirm.onchange = draw;
  verify.onchange = () => { confirm.checked = false; draw(); };
  for (const id of ['start-title-input','start-text-input','start-model-select']) {
    byId(id).addEventListener('input', () => { confirm.checked = false; draw(); });
  }
  pair.onclick = async () => {
    if (!adding() || pair.disabled) return;
    const id = epoch;
    busy = true;
    const bytes = new TextEncoder().encode(key.value.trim());
    key.value = '';
    draw();
    const saving = !!sealed;
    message.textContent = tr('处理中…','Working…');
    try {
      if (!saving) {
        if (!bytes.length || bytes.length > 190) throw Error();
        const prep = await rpc('club.cursor.prepare',{});
        if (id !== epoch) return;
        if (prep.blocked) { message.textContent = reason(prep.blocked); return; }
        const publicKey = await crypto.subtle.importKey('spki',Uint8Array.from(atob(prep.public),c=>c.charCodeAt(0)),
          {name:'RSA-OAEP',hash:'SHA-256'},false,['encrypt']);
        const cipher = await crypto.subtle.encrypt({name:'RSA-OAEP',label:new TextEncoder().encode(prep.ticket)},publicKey,bytes);
        if (id !== epoch) return;
        sealed = {sealed:btoa(String.fromCharCode(...new Uint8Array(cipher))), ticket:prep.ticket, confirm:true};
        message.textContent = tr('密钥已保护，尚未保存。请确认目标保管库。','Key protected. Confirm the destination vault to save.');
      } else {
        // Invoke synchronously inside the trusted click. Never pass plaintext to the bridge.
        const request = sealed;
        sealed = null;
        const r = await rpc('club.cursor.add',request);
        if (id !== epoch) return;
        if (r.blocked) { message.textContent = reason(r.blocked); return; }
        await refreshAll();
        if (id !== epoch) return;
        const a = state.accounts.find(a=>a.accountId===r.accountId && a.provider==='cursor_cloud');
        if (!a) throw Error();
        select.add(new Option((a.displayName || a.accountId)+' · Cursor Cloud',a.accountId));
        select.value = a.accountId;
        select.onchange();
      }
    } catch { if (id===epoch) message.textContent = reason(saving?'pair':'secure'); }
    finally { bytes.fill(0); if (id===epoch) { busy=false; draw(); } }
  };
  list.onclick = async () => {
    if (!active() || list.disabled) return;
    invalidate();
    const id = epoch;
    busy = true;
    draw();
    try {
      const r = await rpc('club.cursor.names',{account_id:select.value});
      if (id !== epoch) return;
      saved.hidden = true;
      if (!r.names?.length) { message.textContent = reason(r.blocked || 'environment'); return; }
      saved.replaceChildren(new Option(tr('请选择环境','Select a saved environment'),''));
      for (const n of r.names) saved.add(new Option(n,n));
      saved.hidden = false;
    } catch { if (id===epoch) message.textContent = reason('check'); }
    finally { if (id===epoch) { busy=false; draw(); } }
  };
  saved.onchange = () => { name.value = saved.value; invalidate(); };
  name.oninput = () => { saved.value = ''; invalidate(); };
  byId('cursor-receipt').onclick = async () => {
    if (!active() || busy) return;
    invalidate();
    const id = epoch;
    busy = true;
    draw();
    message.textContent = tr('正在只读复查…','Rechecking receipt…');
    try {
      const r = await rpc('club.cursor.receipt',{account_id:select.value});
      if (id!==epoch) return;
      if (r.blocked) message.textContent = reason(r.blocked);
      else if (!r.agentId) message.textContent = tr('当前账号没有启动记录。','No recorded launch for this account.');
      else message.textContent = (r.verified ?
        tr('已核实启动，尚未核实任务完成。','Launch verified. Completion unverified.') :
        reason('unknown'))+' · '+r.agentId;
    } catch { if (id===epoch) message.textContent = reason('unknown'); }
    finally { if (id===epoch) { busy=false; draw(); } }
  };
  check.onclick = async () => {
    if (!active() || check.disabled) return;
    invalidate();
    const id = epoch;
    busy = true;
    draw();
    message.textContent = tr('正在只读核对…','Checking metadata…');
    try {
      const r = await rpc('club.cursor.check',target());
      if (id !== epoch) return;
      if (!r.ticket || !r.buildId || !r.environmentId) { message.textContent = reason(r.blocked); return; }
      review = r.ticket;
      message.textContent = os.selectedOptions[0].text+' · '+r.environmentId+' · '+r.buildId+
        tr(' · 构建已生效，未验证客机或额度。',' · Active build. Guest and quota unverified.');
    } catch { if (id===epoch) message.textContent = reason('check'); }
    finally { if (id===epoch) { busy=false; draw(); } }
  };
  async function start(params) {
    if (!active() || !review || !confirm.checked || busy) return;
    const id = epoch, ticket = review;
    review = null;
    confirm.checked = false;
    busy = true;
    draw();
    message.textContent = tr('正在重新核对并启动…','Rechecking and launching…');
    try {
      const request = {...params,...target(),ticket,verify:verify.checked,confirm:true};
      if (companion && new TextEncoder().encode(JSON.stringify(request)).length > 15000) {
        message.textContent = tr('任务超过 Persona 消息限制，请缩短后重新检查。','Shorten the task to fit the Persona message limit, then check again.');
        return;
      }
      const r = await rpc('club.cursor.start',request);
      if (id !== epoch) return;
      if (r.sessionKey) return r;
      message.textContent = reason(r.blocked || 'unknown');
    } catch { if (id===epoch) message.textContent = reason('unknown'); }
    finally { if (id===epoch) { busy=false; draw(); } }
  }
  window.addEventListener('pagehide',reset);
  return {options,reset,start,active};
}
