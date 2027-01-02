// The companion workspace: the accounts and conversations Persona shares with this server through the companion bridge
// (docs/companion-bridge.md). It replaces the standalone workspace on screen and shares no data with it: switching
// reloads the page, and a lost bridge is shown as lost, never filled in from the standalone side.
function createCompanionWorkspace({headers, uuid, lang, setLang, signIn, app}) {
  const TEXT = {
    zh: {
      settings:'设置', mode:'工作区', solo:'独立', soloHint:'使用在这台服务器上添加的账号。',
      signOut:'退出', linked:'伴生', linkedHint:'使用 Persona 分享给这台服务器的账号。每条消息都要主人在 Persona 里确认后才会发出。',
      scope:'这个选择只保存在当前浏览器里。两边的账号和会话互不相通。', cancel:'取消', save:'保存并打开',
      title:'伴生工作区', checking:'正在连接 Persona…', on:'已连接 Persona', off:'未连接 Persona',
      lost:'Persona 已断开。', lostHint:'连接恢复前，这里不显示任何会话，也不会换成独立工作区的数据。页面会自动再试。',
      none:'这台服务器没有配置 Persona 伴生桥。', noneHint:'可以在设置里改回独立工作区。',
      denied:'Persona 没有给这台服务器分享账号。', deniedHint:'主人可以在 Persona 的 Ensemble 设置里添加。',
      retry:'重试', search:'搜索会话标题', account:'账号', all:'全部账号', fresh:'新会话', list:'会话',
      count:n => n + ' 个会话', noMatch:'没有符合条件的会话', noChats:'Persona 还没有分享会话', untitled:'未命名会话',
      pick:'选择一个会话来阅读。', back:'‹ 会话列表', earlier:'加载更早的消息', loading:'正在加载…', blank:'还没有文字消息',
      noText:'Persona 没有分享这个会话的正文，所以也不能在这里发消息。', you:'你',
      hidden:'［这条消息可能含有密钥，Persona 已隐藏］', cut:'［已截断］',
      readOnly:'这个会话在这里只能读。发消息需要：写入权限的令牌、主人在 Persona 里允许伴生发送，并且该账号的助手控制至少为「逐次确认」。',
      message:'消息', rule:'只能写一行，最多 200 字。主人在 Persona 里确认后才发出，而且只发一次。', ask:'请求发送',
      tooLong:n => '超出 ' + n + ' 字', oneLine:'只能写一行，请去掉换行和制表符', spaces:'文字之间只能用一个普通空格',
      invisible:'含有看不见的字符（部分组合表情也算），请去掉',
      refused:'Persona 没有接受这段文字，它可能像是密钥或密码。没有发出任何内容。',
      notAllowed:'Persona 现在不允许往这个会话发消息。没有发出任何内容。',
      submitting:'正在把请求交给 Persona…', waiting:time => '等主人在 Persona 里确认 · ' + time + ' 前有效',
      waitingHint:'还没有发出。可以先看别的会话，这里会自动更新。', trouble:'暂时联系不上 Persona，正在继续查询状态。不会重发。',
      approved:'主人已同意，正在发送…', sent:'已发送一次', declined:'没有发出',
      declinedHint:'主人拒绝了，或者这个账号的发送权限已收回。不会自动重发。',
      expired:'已过期，没有发出', expiredHint:'主人没有在 10 分钟内确认。不会自动重发；需要的话请重新写一条。',
      notApproved:'没有发出', notApprovedHint:'主人拒绝了，或者超过了 10 分钟。不会自动重发。',
      unknown:'结果不明', unknownHint:'这条消息可能已经发出，也可能没有。不会自动重发。请先看会话或到 Persona 里核对，再决定要不要重写。',
      unasked:'没有收到 Persona 的答复', unaskedHint:'请求可能已经送到，也可能没有。不会自动重发。「再问一次」用的是同一个请求，最多只会发出一次。',
      again:'再问一次', dismiss:'知道了', badge:'等确认', newChat:'新会话', newTo:'发给'
    },
    en: {
      settings:'Settings', mode:'Workspace', solo:'Standalone', soloHint:'Accounts added on this server.',
      signOut:'Sign out', linked:'Companion', linkedHint:'Accounts Persona shares with this server. The owner confirms every message in Persona before it is sent.',
      scope:'Saved in this browser only. The two workspaces share no accounts or conversations.', cancel:'Cancel', save:'Save and open',
      title:'Companion workspace', checking:'Connecting to Persona…', on:'Connected to Persona', off:'Not connected to Persona',
      lost:'Persona is disconnected.', lostHint:'No conversations are shown until it is back, and nothing from the standalone workspace is shown instead. This page keeps trying.',
      none:'This server has no Persona companion bridge.', noneHint:'You can go back to the standalone workspace in Settings.',
      denied:'Persona shares no accounts with this server.', deniedHint:'The owner can add them in Ensemble\'s settings in Persona.',
      retry:'Try again', search:'Search conversation titles', account:'Account', all:'All accounts', fresh:'New conversation', list:'Conversations',
      count:n => n + (n === 1 ? ' conversation' : ' conversations'), noMatch:'No matching conversations', noChats:'Persona shares no conversations yet', untitled:'Untitled conversation',
      pick:'Choose a conversation to read it.', back:'‹ Conversations', earlier:'Load earlier messages', loading:'Loading…', blank:'No text messages yet',
      noText:'Persona does not share the text of this conversation, so you cannot send from here either.', you:'You',
      hidden:'[Hidden by Persona: this message may contain a secret]', cut:'[cut]',
      readOnly:'This conversation is read-only here. Sending needs a write token, companion sending turned on in Persona, and assistant control at Confirm Each or higher for this account.',
      message:'Message', rule:'One line, up to 200 characters. It is sent once, after the owner confirms it in Persona.', ask:'Ask to send',
      tooLong:n => n + ' over the limit', oneLine:'One line only: remove line breaks and tabs', spaces:'Use single, ordinary spaces between words',
      invisible:'Contains an invisible character (some combined emoji do too). Please remove it',
      refused:'Persona did not accept this text. It may look like a key or password. Nothing was sent.',
      notAllowed:'Persona does not allow sending to this conversation now. Nothing was sent.',
      submitting:'Passing your request to Persona…', waiting:time => 'Waiting for the owner to confirm in Persona · valid until ' + time,
      waitingHint:'Not sent yet. You can read other conversations meanwhile; this updates by itself.', trouble:'Persona cannot be reached right now. Still checking the status. Nothing is sent again.',
      approved:'Confirmed by the owner. Sending…', sent:'Sent once', declined:'Not sent',
      declinedHint:'The owner declined, or sending for this account was turned off. It is not sent again automatically.',
      expired:'Expired, not sent', expiredHint:'The owner did not confirm within 10 minutes. It is not sent again automatically. Write a new message if you still need it.',
      notApproved:'Not sent', notApprovedHint:'The owner declined, or 10 minutes passed. It is not sent again automatically.',
      unknown:'Outcome unknown', unknownHint:'This message may or may not have been sent. It is not sent again automatically. Check the conversation or Persona before you write it again.',
      unasked:'No answer from Persona', unaskedHint:'Your request may or may not have arrived. It is not sent again automatically. "Ask again" repeats the same request, so the message is sent at most once.',
      again:'Ask again', dismiss:'OK', badge:'Waiting', newChat:'New conversation', newTo:'To'
    }
  };
  const MODE = 'ensemble.workspace';
  const REQUESTS = 'ensemble.companion.requests';
  const WINDOW = 10 * 60000; // how long Persona lets the owner confirm
  const LIMIT = 200;
  const t = (key, ...args) => {
    const text = TEXT[lang()][key];
    return typeof text === 'function' ? text(...args) : text;
  };

  function chosen() {
    try { return localStorage.getItem(MODE) === 'companion'; } catch { return false; }
  }

  // ---- The endpoint ----

  async function call(op, params) {
    let resp, data;
    try {
      resp = await fetch('/v1/web/companion', {method:'POST', headers:headers(), body:JSON.stringify({op, ...params})});
      data = await resp.json();
    } catch { throw Object.assign(Error('companion'), {code:'no_answer'}); }
    if (!resp.ok) throw Object.assign(Error('companion'), {code:data?.code || 'no_answer'});
    return data;
  }

  // ---- Settings ----

  let styles;
  function loadStyles() {
    return styles ||= new Promise(resolve => {
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = 'assets/companion-workspace.css';
      link.onload = link.onerror = resolve;
      document.head.append(link);
    });
  }

  function element(tag, props = {}, ...children) {
    const el = document.createElement(tag);
    for (const [name, value] of Object.entries(props)) {
      if (name in el) el[name] = value; else el.setAttribute(name, value);
    }
    el.append(...children.filter(child => child != null));
    return el;
  }

  function openSettings() {
    const choice = (value, title, hint) => element('label', {className:'cw-choice'},
      element('input', {type:'radio', name:'cw-mode', value, checked:(value === 'companion') === chosen()}),
      element('span', {}, element('strong', {textContent:title}), element('small', {textContent:hint})));
    const dialog = element('dialog', {className:'cw-dialog', id:'companion-settings', 'aria-labelledby':'cw-settings-title'});
    const form = element('form', {method:'dialog'},
      element('h2', {id:'cw-settings-title', textContent:t('settings')}),
      element('fieldset', {}, element('legend', {textContent:t('mode')}),
        choice('standalone', t('solo'), t('soloHint')), choice('companion', t('linked'), t('linkedHint'))),
      element('p', {textContent:t('scope')}),
      element('div', {className:'cw-row'},
        element('button', {type:'button', className:'cw-btn', textContent:t('cancel'), onclick:() => dialog.close()}),
        element('button', {type:'submit', className:'cw-btn cw-primary', textContent:t('save')})));
    form.onsubmit = event => {
      event.preventDefault();
      const companion = form.elements['cw-mode'].value === 'companion';
      dialog.close();
      if (companion === chosen()) return;
      if (companion) localStorage.setItem(MODE, 'companion'); else localStorage.removeItem(MODE);
      // A new page, so nothing of one workspace is left in the other.
      window.location.assign(window.location.pathname + '?lang=' + lang());
    };
    dialog.append(form);
    dialog.onclose = () => dialog.remove();
    document.body.append(dialog);
    dialog.showModal();
  }

  // offer adds Settings to the standalone workspace, only on a server that has the bridge.
  async function offer() {
    if (document.getElementById('btn-settings')) return;
    try { await call('capabilities'); }
    catch (error) {
      if (!['persona_companion_unavailable','persona_scope_denied'].includes(error.code)) return;
    }
    await loadStyles();
    if (document.getElementById('btn-settings')) return;
    const button = element('button', {id:'btn-settings', type:'button', className:'btn btn-ghost', onclick:openSettings});
    const name = () => {
      button.replaceChildren('⚙', element('span', {textContent:t('settings')}));
      button.setAttribute('aria-label', t('settings'));
    };
    name();
    document.getElementById('btn-lang').before(button);
    document.getElementById('btn-lang').addEventListener('click', name);
  }

  // ---- The workspace ----

  let root;
  let link = 'checking'; // checking, on, lost, none, denied
  let accounts = [];
  let sessions = [];
  let query = '';
  let filter = '';
  let open = null;       // {account, session}, session 'new' for a conversation to start
  let turns = null;      // null while loading, false when the text is not shared
  let older = '';
  let view = 0;
  let problem = '';
  const drafts = new Map();
  const requests = new Map();
  const at = name => root.querySelector('[data-cw=' + name + ']');
  const keyOf = (account, session) => account + '/' + session;
  const active = r => ['submitting','waiting','approved'].includes(r?.state);

  // Only what it takes to ask for the status again after a reload; never the text.
  function keepRequests() {
    const rows = [...requests.values()].map(({account, session, id, task, since, seen, state}) => ({account, session, id, task, since, seen, state}));
    try { sessionStorage.setItem(REQUESTS, JSON.stringify(rows)); } catch {}
  }

  function restoreRequests() {
    let rows = [];
    try { rows = JSON.parse(sessionStorage.getItem(REQUESTS)) || []; } catch {}
    for (const r of rows) {
      if (r.state === 'submitting') r.state = 'unknown'; // its answer went with the old page
      requests.set(keyOf(r.account, r.session), r);
      if (active(r)) follow(r);
    }
  }

  function accountLabel(id) {
    const account = accounts.find(a => a.id === id);
    if (!account) return '';
    return accounts.some(a => a.id !== id && a.label === account.label) ? account.label + ' · ' + id.slice(-4) : account.label;
  }

  const current = () => open && open.session !== 'new' ? sessions.find(s => s.id === open.session && s.account_id === open.account) : null;
  const titleOf = s => s.title || t('untitled');

  function canSend() {
    if (!open || link !== 'on' || turns === false) return false;
    return open.session === 'new' ? Boolean(accounts.find(a => a.id === open.account)?.can_start) : Boolean(current()?.can_send);
  }

  // What the owner's card would not show exactly as typed, Persona refuses. Say so while typing.
  function fault(text) {
    if (/[\n\r\t\v\f\u0085\u2028\u2029]/.test(text)) return t('oneLine');
    if (/[\p{Cc}\p{Cf}]/u.test(text)) return t('invisible');
    if (/[^\S ]| {2}/.test(text)) return t('spaces');
    const over = [...text].length - LIMIT;
    return over > 0 ? t('tooLong', over) : '';
  }

  function build() {
    root = element('div', {id:'companion-app', className:'cw'});
    root.innerHTML = `
      <header class="cw-bar">
        <h1>Ensemble <span data-cw-text="linked"></span></h1>
        <span data-cw="status" class="cw-status" role="status"></span>
        <button type="button" class="cw-btn" data-cw="lang"></button>
        <button type="button" class="cw-btn" data-cw="settings" data-cw-text="settings"></button>
        <button type="button" class="cw-btn" data-cw="sign-out" data-cw-text="signOut"></button>
      </header>
      <section class="cw-down" data-cw="down" role="alert" hidden>
        <strong data-cw="down-title"></strong><p data-cw="down-hint"></p>
        <div class="cw-row"><button type="button" class="cw-btn cw-primary" data-cw="retry" data-cw-text="retry"></button></div>
      </section>
      <main class="cw-main" data-cw="main">
        <section class="cw-list" data-cw-label="list">
          <div class="cw-tools">
            <input type="search" data-cw="search" autocomplete="off" />
            <select data-cw="filter"></select>
            <button type="button" class="cw-btn" data-cw="fresh" data-cw-text="fresh"></button>
          </div>
          <p class="cw-note" data-cw="count" role="status"></p>
          <ul data-cw="rows"></ul>
        </section>
        <section class="cw-stage" data-cw="stage">
          <p class="cw-pick" data-cw="pick" data-cw-text="pick"></p>
          <div class="cw-open" data-cw="open" hidden>
            <div class="cw-head">
              <button type="button" class="cw-btn cw-back" data-cw="back" data-cw-text="back"></button>
              <div><h2 data-cw="title" tabindex="-1"></h2><p class="cw-note" data-cw="sub"></p></div>
            </div>
            <div class="cw-log" data-cw="log" tabindex="0" role="log"></div>
            <div class="cw-request" data-cw="request" role="status" hidden></div>
            <p class="cw-note cw-closed" data-cw="closed" hidden></p>
            <form class="cw-form" data-cw="form" hidden>
              <label data-cw="to" hidden><span data-cw-text="newTo"></span> <select data-cw="to-account"></select></label>
              <label for="cw-text" data-cw-text="message"></label>
              <textarea id="cw-text" data-cw="text" rows="2" aria-describedby="cw-rule cw-fault"></textarea>
              <p class="cw-note" id="cw-rule"><span data-cw-text="rule"></span> <output data-cw="counter" for="cw-text"></output></p>
              <p class="cw-fault" id="cw-fault" data-cw="fault" role="alert"></p>
              <button type="submit" class="cw-btn cw-primary" data-cw="ask" data-cw-text="ask"></button>
            </form>
          </div>
        </section>
      </main>`;
    document.documentElement.classList.add('cw-on');
    app.hidden = true;
    app.classList.add('hidden');
    document.body.prepend(root);

    at('settings').onclick = openSettings;
    // The Hub's own sign-out, when it has one. It loads the page anew, and the texts asked from this tab go with it.
    const out = document.getElementById('btn-sign-out');
    at('sign-out').hidden = !out;
    at('sign-out').onclick = () => {
      window.addEventListener('pagehide', () => { try { sessionStorage.removeItem(REQUESTS); } catch {} }, {once:true});
      out.click();
    };
    at('lang').onclick = () => { setLang(); render(); };
    at('retry').onclick = () => refresh();
    at('search').oninput = event => { query = event.target.value; renderList(); };
    at('filter').onchange = event => { filter = event.target.value; renderList(); };
    at('fresh').onclick = () => {
      const starters = accounts.filter(a => a.can_start);
      show((starters.find(a => a.id === filter) || starters[0]).id, 'new');
    };
    at('back').onclick = () => {
      const key = open && keyOf(open.account, open.session);
      open = null;
      view++;
      render();
      (root.querySelector('[data-key="' + CSS.escape(key || '') + '"]') || at('search')).focus();
    };
    at('to-account').onchange = event => show(event.target.value, 'new');
    at('text').oninput = event => {
      drafts.set(keyOf(open.account, open.session), event.target.value);
      problem = '';
      renderForm();
    };
    at('text').onkeydown = event => {
      if (event.key !== 'Enter' || event.isComposing) return;
      event.preventDefault(); // one line: Enter asks
      at('form').requestSubmit();
    };
    at('form').onsubmit = event => {
      event.preventDefault();
      const text = at('text').value.trim();
      if (!text || fault(text) || !canSend() || active(requests.get(keyOf(open.account, open.session)))) return;
      const r = {account:open.account, session:open.session, id:uuid(), text, since:Date.now(), seen:0};
      requests.set(keyOf(r.account, r.session), r);
      submit(r);
    };
  }

  // ---- Reading ----

  function goDown(state) {
    link = state;
    accounts = [];
    sessions = [];
    turns = null;
    older = '';
    view++;
    render();
  }

  function failed(error) {
    switch (error.code) {
      case 'workspace_token_required': goDown('checking'); signIn(); break;
      case 'persona_companion_not_configured': goDown('none'); break;
      case 'persona_scope_denied': goDown('denied'); break;
      default: goDown('lost');
    }
  }

  let refreshing;
  function refresh() {
    return refreshing ||= (async () => {
      try {
        const caps = await call('capabilities');
        const found = new Map();
        for (let cursor = '', page = 0; page < 6; page++) {
          const reply = await call('sessions', {limit:100, ...(cursor && {cursor})});
          for (const s of reply.sessions || []) found.set(keyOf(s.account_id, s.id), s);
          cursor = reply.next_cursor;
          if (!cursor) break;
        }
        const back = link !== 'on';
        accounts = caps.accounts || [];
        sessions = [...found.values()];
        link = 'on';
        if (!accounts.some(a => a.id === filter)) filter = '';
        if (open && open.session !== 'new' && !current()) { open = null; view++; }
        render();
        if (open && open.session !== 'new') await (back ? show(open.account, open.session) : readThread());
        return true;
      } catch (error) {
        failed(error);
        return error.code !== 'workspace_token_required';
      } finally { refreshing = null; }
    })();
  }

  const same = (a, b) => a.role === b.role && a.time === b.time && a.text === b.text;

  async function readThread(cursor = '') {
    const mine = view;
    const {account, session} = open;
    let reply;
    try { reply = await call('thread', {account_id:account, session_id:session, ...(cursor && {cursor})}); }
    catch (error) {
      if (mine !== view) return;
      if (error.code !== 'persona_scope_denied') return failed(error);
      turns = false;
      return render();
    }
    if (mine !== view) return;
    const page = reply.turns || [];
    const log = at('log');
    const fromEnd = log.scrollHeight - log.scrollTop;
    const follow = !turns || fromEnd - log.clientHeight < 40;
    if (cursor) {
      turns = [...page, ...turns];
      older = reply.next_cursor || '';
    } else {
      // The newest page replaces the end of what is loaded. Without an overlap there would be a gap, so start over.
      const overlap = turns && page.length ? turns.findIndex(turn => same(turn, page[0])) : -1;
      if (overlap < 0) { turns = page; older = reply.next_cursor || ''; }
      else turns = [...turns.slice(0, overlap), ...page];
    }
    render();
    if (cursor) log.scrollTop = log.scrollHeight - fromEnd; else if (follow) log.scrollTop = log.scrollHeight;
  }

  function show(account, session) {
    open = {account, session};
    view++;
    turns = session === 'new' ? [] : null;
    older = '';
    problem = '';
    at('text').value = drafts.get(keyOf(account, session)) || '';
    render();
    return session === 'new' ? null : readThread();
  }

  // ---- Sending: one request, followed by reading its state. Nothing here repeats a request by itself. ----

  function settle(r, state) {
    r.state = state;
    keepRequests();
    render();
  }

  async function submit(r, again = false) {
    problem = '';
    settle(r, 'submitting');
    let reply;
    try {
      reply = await call('submit', {account_id:r.account, session_id:r.session, idempotency_key:r.id, text:r.text});
    } catch (error) {
      if (error.code === 'workspace_token_required') signIn();
      const refused = ['invalid_request','persona_scope_denied','persona_target_not_found','workspace_write_required','workspace_token_required'];
      // A refusal is final only for the first try: a lost one before it may have gone through.
      if (again || !refused.includes(error.code)) return settle(r, 'unknown');
      requests.delete(keyOf(r.account, r.session));
      keepRequests();
      problem = t(error.code === 'invalid_request' ? 'refused' : 'notAllowed');
      return render();
    }
    drafts.delete(keyOf(r.account, r.session));
    if (open && keyOf(open.account, open.session) === keyOf(r.account, r.session)) at('text').value = '';
    r.task = reply.task.id;
    apply(r, reply.task);
    if (active(r)) follow(r);
  }

  function apply(r, task) {
    r.trouble = false;
    const now = Date.now();
    switch (task.state) {
      case 'pending_approval':
        r.seen = now;
        return settle(r, 'waiting');
      case 'queued':
        return settle(r, 'approved');
      case 'delivered':
        settle(r, 'sent');
        return void readReply(r, task.session_id);
      case 'denied':
        // Persona answers "denied" both when the owner declines and when the time is up.
        if (now - r.since < WINDOW) return settle(r, 'declined');
        return settle(r, r.seen - r.since > WINDOW - 20000 ? 'expired' : 'notApproved');
      default:
        return settle(r, 'unknown');
    }
  }

  async function follow(r) {
    while (active(r)) {
      await new Promise(resolve => setTimeout(resolve, 3000));
      if (requests.get(keyOf(r.account, r.session)) !== r) return;
      try { apply(r, (await call('task', {task_id:r.task})).task); }
      catch (error) {
        if (error.code === 'persona_target_not_found' || Date.now() - r.since > WINDOW + 60000) settle(r, 'unknown');
        else if (!r.trouble) { r.trouble = true; render(); }
      }
    }
  }

  async function readReply(r, session) {
    if (r.session === 'new' && session) {
      const here = open?.session === 'new' && open.account === r.account;
      requests.delete(keyOf(r.account, 'new'));
      r.session = session;
      requests.set(keyOf(r.account, session), r);
      keepRequests();
      await refresh();
      if (here && sessions.some(s => s.id === session)) await show(r.account, session);
    }
    for (const wait of [0, 2, 4, 8, 15, 30, 60]) {
      await new Promise(resolve => setTimeout(resolve, wait * 1000));
      if (link !== 'on') return;
      if (open?.session === r.session && open.account === r.account) await readThread();
    }
  }

  // ---- Drawing ----

  function render() {
    for (const el of root.querySelectorAll('[data-cw-text]')) el.textContent = t(el.dataset.cwText);
    for (const el of root.querySelectorAll('[data-cw-label]')) el.setAttribute('aria-label', t(el.dataset.cwLabel));
    document.documentElement.lang = lang() === 'zh' ? 'zh-CN' : 'en';
    document.title = 'Ensemble · ' + t('title');
    at('lang').textContent = lang() === 'zh' ? 'EN' : '中文';
    at('status').textContent = t(link === 'on' || link === 'checking' ? link : 'off');
    at('status').dataset.state = link;
    const down = !['on','checking'].includes(link);
    at('down').hidden = !down;
    at('main').hidden = down;
    if (down) {
      at('down-title').textContent = t(link);
      at('down-hint').textContent = t(link + 'Hint');
    }
    root.classList.toggle('cw-reading', Boolean(open));
    renderList();
    renderStage();
  }

  function options(select, rows, value) {
    const sign = JSON.stringify(rows);
    if (select.dataset.sign !== sign) {
      select.dataset.sign = sign;
      select.replaceChildren(...rows.map(([id, label]) => new Option(label, id)));
    }
    select.value = value;
  }

  function renderList() {
    at('search').placeholder = t('search');
    at('search').setAttribute('aria-label', t('search'));
    at('filter').setAttribute('aria-label', t('account'));
    options(at('filter'), [['', t('all')], ...accounts.map(a => [a.id, accountLabel(a.id)])], filter);
    at('fresh').hidden = !accounts.some(a => a.can_start);
    const want = query.trim().toLowerCase();
    const list = sessions.filter(s => (!filter || s.account_id === filter) && titleOf(s).toLowerCase().includes(want));
    at('count').textContent = link === 'checking' ? t('loading') : list.length ? t('count', list.length) : t(sessions.length ? 'noMatch' : 'noChats');
    const rows = list.map(s => {
      const key = keyOf(s.account_id, s.id);
      return [key, titleOf(s), accountLabel(s.account_id), active(requests.get(key)), open?.session === s.id];
    });
    const ul = at('rows');
    const sign = JSON.stringify([lang(), rows]);
    if (ul.dataset.sign === sign) return;
    ul.dataset.sign = sign;
    const focused = ul.contains(document.activeElement) ? document.activeElement.dataset.key : null;
    ul.replaceChildren(...rows.map(([key, title, label, waiting, here], i) => element('li', {},
      element('button', {type:'button', 'data-key':key, 'aria-current':String(here),
        onclick:() => { show(list[i].account_id, list[i].id); at('title').focus({preventScroll:true}); }},
        element('strong', {textContent:title}), element('span', {textContent:label}),
        waiting ? element('em', {textContent:t('badge')}) : null))));
    if (focused) ul.querySelector('[data-key="' + CSS.escape(focused) + '"]')?.focus();
  }

  function turnText(text) {
    if (text === '[敏感内容已隐藏]') return t('hidden');
    return text.endsWith(' … [已截断]') ? text.slice(0, -' … [已截断]'.length) + ' … ' + t('cut') : text;
  }

  function renderStage() {
    at('pick').hidden = Boolean(open);
    at('open').hidden = !open;
    if (!open) return;
    const fresh = open.session === 'new';
    at('title').textContent = fresh ? t('newChat') : current() ? titleOf(current()) : '';
    at('sub').textContent = accountLabel(open.account);
    const log = at('log');
    const sign = JSON.stringify([lang(), turns, older, fresh]);
    if (log.dataset.sign !== sign) {
      log.dataset.sign = sign;
      const notes = fresh ? null : turns === null ? t('loading') : turns === false ? t('noText') : !turns.length ? t('blank') : null;
      log.replaceChildren(...[
        older ? element('button', {type:'button', className:'cw-btn cw-earlier', textContent:t('earlier'),
          onclick:event => { event.target.disabled = true; readThread(older); }}) : null,
        notes ? element('p', {className:'cw-note', textContent:notes}) : null,
        ...(turns || []).map(turn => element('article', {className:'cw-turn', 'data-role':turn.role},
          element('header', {textContent:(turn.role === 'user' ? t('you') : accountLabel(open.account)) + ' · ' +
            new Date(turn.time).toLocaleString(document.documentElement.lang, {month:'short', day:'numeric', hour:'2-digit', minute:'2-digit'})}),
          element('p', {textContent:turnText(turn.text)})))
      ].filter(Boolean));
    }
    renderForm();
  }

  function renderForm() {
    const key = keyOf(open.account, open.session);
    const r = requests.get(key);
    renderRequest(r, key);
    const sendable = canSend();
    at('form').hidden = !sendable;
    at('closed').hidden = sendable || !turns || link !== 'on';
    at('closed').textContent = t('readOnly');
    if (!sendable) return;
    at('to').hidden = open.session !== 'new';
    options(at('to-account'), accounts.filter(a => a.can_start).map(a => [a.id, accountLabel(a.id)]), open.account);
    const text = at('text').value.trim();
    const wrong = fault(text);
    at('text').disabled = at('to-account').disabled = active(r);
    at('text').setAttribute('aria-invalid', String(Boolean(wrong)));
    at('counter').textContent = [...text].length + ' / ' + LIMIT;
    at('fault').textContent = wrong || problem;
    at('ask').disabled = !text || Boolean(wrong) || active(r);
  }

  function renderRequest(r, key) {
    const box = at('request');
    box.hidden = !r;
    if (!r) return box.replaceChildren();
    const until = new Date(r.since + WINDOW).toLocaleTimeString(document.documentElement.lang, {hour:'2-digit', minute:'2-digit'});
    const lost = r.state === 'unknown' && !r.task;
    const name = lost ? 'unasked' : r.state;
    const hint = r.trouble && active(r) ? t('trouble') : TEXT[lang()][name + 'Hint'];
    const sign = JSON.stringify([lang(), name, hint, until, Boolean(r.text)]);
    if (box.dataset.sign === sign && box.childElementCount) return;
    box.dataset.sign = sign;
    box.dataset.state = r.state;
    box.replaceChildren(element('div', {}, element('strong', {textContent:t(name, until)}), r.text ? element('q', {textContent:r.text}) : null, hint ? element('p', {textContent:hint}) : null),
      active(r) ? '' : element('div', {className:'cw-row'},
        lost && r.text ? element('button', {type:'button', className:'cw-btn', 'data-cw':'again', textContent:t('again'), onclick:() => submit(r, true)}) : null,
        element('button', {type:'button', className:'cw-btn', 'data-cw':'dismiss', textContent:t('dismiss'), onclick:() => {
          requests.delete(key);
          keepRequests();
          render();
          (at('form').hidden ? at('title') : at('text')).focus();
        }})));
  }

  // start opens the workspace. false: the server wants a token first.
  async function start() {
    await loadStyles();
    if (!root) {
      build();
      restoreRequests();
      setInterval(() => { if (!document.hidden && link !== 'checking') refresh(); }, 15000);
    }
    link = 'checking';
    render();
    document.getElementById('boot')?.remove(); // the Hub's start screen, when it has one, has done its work
    return refresh();
  }

  return {chosen, offer, start};
}
