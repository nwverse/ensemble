(function () {
  'use strict';

  const I18N = {
    zh: {
      cursorReceipt:'只读复查上次启动', cursorList:'列出已保存环境', savedEnv:'已有 Cursor 环境的完整名称', targetOS:'目标系统', checkBuild:'只读检查系统和构建',
      cursorVerify:'做端到端验证：运行改动、录屏或截图，推送分支并备好 PR 描述。还没有 PR 时，可能要到 Cursor 任务页点 Create PR。会增加用量。Cursor 可能把截图和录屏放进 PR，嵌入的图片和视频无需登录就能查看。可在 Cursor 的 Post artifacts to GitHub 设置里核对。',
      cursorConsent:'启动可能计费。我已核对所选账号、环境和可用套餐额度，确认启动一次。',
      group: '新建群聊', create: '创建', groupName: '群聊名称', back: '‹ 会话列表', all: '全部账号',
      explain: '选 2–32 个可写会话。仅显示群内提案和回执，确认后仍需手动发送给单个成员。',
      propose: '提案', approve: '确认', revoke: '撤销', send: '发送', groupTitle: '群聊', reload: '刷新', denied: '无法访问会话，请重新打开或检查授权。',
      target: '选择一个回复对象', empty: '没有会话', blank: '暂无消息', unknown: '未知', synced: '已同步',
      offline: '加载失败，请重试', retry: '重新连接', reset: '额度重置', elapsed: '已过', stale: '读数过期',
      history: '近 30 天趋势暂无数据', preview: '拖入账号或会话预览授权', scope: '此会话 · 6 小时 · 最多 10 轮 · 允许后台执行',
      follow: '需要先在账号页启用跟随模式',
      brandSub: '个人 Agent 统一对话中枢',
      tabHub: '统一对话',
      tabFleet: '账号与额度',
      btnSyncAll: '同步全部',
      memoryTitle:'浏览器标签页空闲策略', memoryAuto:'默认（极致省内存）', memoryMax:'极致省内存', memoryHelp:'全局管理 Ensemble 自建网页。可恢复任务在回执保存后关页，轮询读完即关。保留手开、登录、审批、生成中和不能安全恢复的页面。实时画面、语音、终端和远程桌面不受影响。', memoryLock:'由主机配置管理', memoryError:'无法确认设置，请刷新', memorySaved:'已保存',
      btnNewTask: '新建任务',
      agentsHeader: '已接入个人 Agent',
      showAll: '查看全部',
      filterAll: '全部',
      filterNeedsYou: '等你决定',
      filterUnread: '未读',
      filterRunning: '运行中',
      emptyStage: '从左侧选择一个个人 Agent 会话即可查看上下文并直接对话。',
      modelLabel: '模型',
      composerHint: 'Enter 换行 · Ctrl/⌘ + Enter 发送',
      btnSend: '发送',
      modalNewTitle: '新建个人 Agent 任务 / 会话',
      fieldTargetAgent: '目标个人 Agent 账号',
      fieldTargetModel: '执行模型（Task 模式支持先切模型再发首条指令）',
      fieldTaskTitle: '会话标题（可选）',
      fieldFirstPrompt: '首条任务指令',
      btnCancel: '取消',
      btnLaunchTask: '立即发起',
      authTitle: '输入访问令牌（Bearer Token）',
      authDesc: '当前 Standalone 服务启用了令牌鉴权（-tokens）。请输入 read / write / admin 令牌以连接本地工作台。',
      btnConnect: '连接工作台',
      tokenPlaceholder: '至少 32 位访问令牌…',
      rememberDevice: '在此设备上保持登录 30 天', rememberHint: '只在你自己的设备上勾选。点「退出」即可随时结束。',
      rememberFailed: '没能记住此设备，本次登录只在当前标签页有效。',
      rememberUnsure: '不能确定有没有记住此设备：它可能已经保持登录。如果不想这样，请点「退出」。',
      signOut: '退出', signOutFailed: '没有退出：服务器没有确认，此设备仍保持登录。请稍后再试。',
      signOutUnsure: '这个标签页已经退出，但服务器没有确认。如果这个浏览器保持过登录，它可能仍然有效。连上服务器后请重新打开工作台，仍是登录状态就再点一次「退出」。',
      localKeyTitle: '需要本次启动的本地密钥',
      localKeyDesc: '未配置 -tokens 的 Web 工作台只接受本次启动的一次性本地密钥。请打开 serve 启动日志里 url= 后带 ?key= 的地址，或把其中的密钥粘贴到这里。',
      kpiAgents: '账号',
      kpiUnread: '未读',
      kpiNeeds: '等你决定',
      kpiRunning: '运行中',
      needsYouBadge: '等你决定',
      runningBadge: '运行中',
      composingBadge: '生成中…',
      decisionPrompt: '该个人 Agent 正在等待你的决策（点击选项即可经由 Outbox 一键回复）：',
      youAuthor: '你（主人）',
      btnInspectGate: '门禁与沙箱状态',
      btnSyncOne: '同步额度',
      fleetTitle: '多个人 Agent 账号矩阵、实时额度与 5 级安全门禁',
      fleetSub: '同一套 core.Club 协议同时驱动 Persona 插件与本地 Standalone 服务：额度预检、按会话 FollowLease 租约与浏览器串行防风控全部实时生效。',
      metricPaired: '已配对账号',
      metricSessions: '聚合会话总数',
      metricLeases: '活跃跟进租约',
      metricAlerts: '低额度 / 耗尽预警',
      controlLabel: '助手指挥门禁',
      openSessionsBtn: '进入对话流',
      grantLeaseBtn: '签发 6h/10轮 FollowLease',
      revokeLeaseBtn: '撤销租约',
      quotaExhaustedGuard: '发送前额度门禁已拦截：该账号配额已耗尽（QUOTA_EXHAUSTED），请等待重置或切换其他个人 Agent。',
      searchPlaceholder: '跨所有个人 Agent 搜索消息与任务…',
      composerPlaceholder: '直接向当前个人 Agent 发消息或下达下一步指令…',
      connBrowser: '浏览器驱动',
      connServer: '原生接口',
      sseConnected: '实时事件流已连接',
      sseDemo: '本地零凭据演示模式 · 实时事件流已连接',
      controlNames: {
        off: '关闭 (Off)',
        read: '只读 (Read)',
        confirm: '逐次确认 (Confirm)',
        follow: '持续跟进 (Follow)',
        auto: '直接放行 (Auto)'
      }
    },
    en: {
      cursorReceipt:'Recheck last launch (read only)', cursorList:'List saved environments', savedEnv:'Exact saved Cursor environment name', targetOS:'Target OS', checkBuild:'Check OS and build (read only)',
      cursorVerify:'Verify end to end: run the change, record it, push the branch and prepare the PR description. If there is no PR yet, you may need to select Create PR on the Cursor task page. Uses more tokens. Cursor may put screenshots and recordings in the PR, where embedded media can be viewed without signing in. Check Post artifacts to GitHub in Cursor.',
      cursorConsent:'Starting may incur charges. I verified this account, environment and included quota. Start once.',
      group: 'New group', create: 'Create', groupName: 'Group name', back: '‹ Conversations', all: 'All accounts',
      explain: 'Choose 2–32 writable chats. Only proposals and receipts appear here. Approve, then send to one recipient.',
      propose: 'Propose', approve: 'Approve', revoke: 'Revoke', send: 'Send', groupTitle: 'Group', reload: 'Refresh', denied: 'Access unavailable. Reopen the page or check authorization.',
      target: 'Choose one recipient', empty: 'No conversations', blank: 'No messages yet', unknown: 'Unknown', synced: 'Synced',
      offline: 'Unable to load', retry: 'Reconnect', reset: 'Quota resets', elapsed: 'Past', stale: 'Stale reading',
      history: '30-day trends unavailable', preview: 'Drop an account or chat to review access', scope: 'This chat · 6 hours · up to 10 turns · background allowed',
      follow: 'Enable Follow on the account first',
      brandSub: 'Unified Personal Agent Hub',
      tabHub: 'Chats',
      tabFleet: 'Accounts & quota',
      btnSyncAll: 'Sync All',
      memoryTitle:'Browser tab policy', memoryAuto:'Default (Extreme Memory Saver)', memoryMax:'Extreme Memory Saver', memoryHelp:'Applies to all Ensemble-owned tabs. Resumable tasks close after the receipt is saved. Polls close after reading. Manual tabs, sign-in, approvals, active generation and non-resumable work stay open. Live screen, voice, terminals and remote desktops are excluded.', memoryLock:'Managed by host', memoryError:'Cannot verify settings. Refresh to retry.', memorySaved:'Saved',
      btnNewTask: 'New Task',
      agentsHeader: 'Paired Personal Agents',
      showAll: 'Show all',
      filterAll: 'All',
      filterNeedsYou: 'Needs You',
      filterUnread: 'Unread',
      filterRunning: 'Running',
      emptyStage: 'Select a personal agent thread on the left to inspect context and reply.',
      modelLabel: 'Model',
      composerHint: 'Enter for newline · Ctrl/⌘ + Enter to send',
      btnSend: 'Send',
      modalNewTitle: 'Start Personal Agent Task / Session',
      fieldTargetAgent: 'Target Personal Agent Account',
      fieldTargetModel: 'Model (verified before first message)',
      fieldTaskTitle: 'Session Title (optional)',
      fieldFirstPrompt: 'Initial Prompt',
      btnCancel: 'Cancel',
      btnLaunchTask: 'Launch Task',
      authTitle: 'Enter Bearer Token',
      authDesc: 'This standalone server requires a Bearer token (-tokens). Enter a read, write, or admin token.',
      btnConnect: 'Connect Hub',
      tokenPlaceholder: 'At least 32 characters…',
      rememberDevice: 'Keep me signed in on this device for 30 days', rememberHint: 'Only on a device of your own. Sign out ends it at any time.',
      rememberFailed: 'This device could not be remembered. You are signed in for this tab only.',
      rememberUnsure: 'It is not certain whether this device was remembered: it may already stay signed in. Press Sign out if you do not want that.',
      signOut: 'Sign out', signOutFailed: 'Not signed out: the server did not confirm it, so this device is still signed in. Try again later.',
      signOutUnsure: 'This tab is signed out, but the server did not confirm it. If this browser was kept signed in, it may still be. Open the Hub again once the server answers. If you are still signed in, press Sign out again.',
      localKeyTitle: 'Local key required',
      localKeyDesc: 'Without -tokens, this Web Hub only accepts the one-time local key of the current start. Open the url=…?key=… address from serve\'s startup log, or paste its key here.',
      kpiAgents: 'Agents',
      kpiUnread: 'Unread',
      kpiNeeds: 'Needs You',
      kpiRunning: 'Running',
      needsYouBadge: 'Needs You',
      runningBadge: 'Running',
      composingBadge: 'Composing…',
      decisionPrompt: 'This agent is waiting on your choice (click an option to reply via deduplicated Outbox):',
      youAuthor: 'You (Owner)',
      btnInspectGate: 'Live Screen & Gate',
      btnSyncOne: 'Sync Quota',
      fleetTitle: 'Personal Agent Fleet, Multi-Window Quotas & 5-Level Safety Gates',
      fleetSub: 'Powered by the same core.Club engine as the Persona extension: quota pre-checks, session-scoped FollowLeases, and per-machine browser serialization.',
      metricPaired: 'Paired Accounts',
      metricSessions: 'Unified Sessions',
      metricLeases: 'Active FollowLeases',
      metricAlerts: 'Low / Exhausted Quotas',
      controlLabel: 'Assistant Gate',
      openSessionsBtn: 'Open Threads',
      grantLeaseBtn: 'Grant 6h/10-Turn Lease',
      revokeLeaseBtn: 'Revoke Lease',
      quotaExhaustedGuard: 'Blocked by Quota Pre-check (QUOTA_EXHAUSTED): allowance is 0%. Wait for reset or switch agents.',
      searchPlaceholder: 'Search messages & tasks across all agents…',
      composerPlaceholder: 'Reply or dispatch a follow-up instruction to this personal agent…',
      connBrowser: 'Browser Tab',
      connServer: 'Direct API',
      sseConnected: 'Real-time SSE Connected',
      sseDemo: 'Zero-Credential Demo · Real-time SSE',
      controlNames: {
        off: 'Off',
        read: 'Read-only',
        confirm: 'Confirm Each',
        follow: 'FollowLease',
        auto: 'Auto (Guarded)'
      }
    }
  };

  // Persona installs the guest before any bundle script. Never probe a standalone endpoint from a frame.
  const companion = window.self !== window.top || 'persona' in window || location.protocol === 'about:';
  const guest = companion ? window.persona : null;
  const desktop = companion ? {sync() {}, close() {}} : createTaskDesktop();
  const state = {
    lang: new URLSearchParams(window.location.search).get('lang') === 'en' ? 'en' : 'zh',
    view: new URLSearchParams(window.location.search).get('view') === 'fleet' ? 'fleet' : 'hub',
    space: 'default',
    demo: false,
    version: '',
    token: companion ? '' : sessionStorage.getItem('ensemble_token') || '',
    // localKey: the tokenless Hub needs the local key of serve's startup URL (#128); it lives in an HttpOnly cookie.
    localKey: false,
    accounts: [],
    providers: [],
    sessions: [],
    liveBySession: {},
    leasesByAccount: {},
    optionsBySession: {},
    selectedAccount: null,
    sessionFilter: 'all',
    selectedSessionKey: null,
    messages: [],
    selectedModel: '',
    searchQuery: '',
    searchHits: null,
    pendingClientId: null
  };

  const byId = id => document.getElementById(id);
  const adapter = createTimelineAdapter(rpc);
  const groups = createRoomAdapter(rpc);
  let rooms = [];
  let generation = 0;
  let unsubscribe;
  let locked = false;
  let candidates = [];
  let searchTimer = null;

  const cursorTask = createCursorTask({byId,state,rpc,refreshAll,companion});

  function clearOwner() {
    cursorTask.reset();
    generation++;
    clearTimeout(searchTimer);
    candidates = [];
    refreshId++;
    rooms = [];
    resetSelection(null);
    Object.assign(state, {sessions: [], accounts: [], providers: [], selectedAccount: null,
      searchHits: null, searchQuery: '', optionsBySession: {}, liveBySession: {}, leasesByAccount: {}});
    byId('group-picker').close();
    for (const el of document.querySelectorAll('input,textarea')) el.value = '';
    byId('modal-inspector').classList.add('hidden');
    byId('modal-start').classList.add('hidden');
    for (const id of ['members','inspector-body','recipient','decision-bar','composer-target-pill','composer-alert',
      'composer-model-select','start-account-select','start-model-select']) byId(id).replaceChildren();
    renderAll();
  }

  function lockGuest() {
    if (locked) return;
    locked = true;
    unsubscribe?.();
    clearOwner();
    byId('view-hub').classList.add('hidden');
    byId('view-fleet').classList.add('hidden');
    byId('app').hidden = true;
    byId('app').classList.add('hidden');
    const notice = document.createElement('p');
    notice.id = 'access-denied';
    notice.textContent = t('denied');
    document.body.append(notice);
  }
  let room = null;
  let recipient = '';
  let revision = 0;
  let refreshId = 0;
  let selection = 0;
  let sending = false;

  function members(group) {
    return group.threads.map(ref => state.sessions.find(s =>
      s.sessionKey === ref.sessionKey && s.accountId === ref.accountId && s.provider === ref.provider
    )).filter(Boolean);
  }

  function label(thread) {
    return accountName(state.accounts.find(a => a.accountId === thread.accountId)) + ' · ' + thread.title;
  }

  function targetThread() {
    return room ? members(room).find(s => s.sessionKey === recipient)
      : state.sessions.find(s => s.sessionKey === state.selectedSessionKey);
  }

  function resetSelection(key, group = null) {
    selection++;
    revision++;
    state.selectedSessionKey = key;
    state.messages = [];
    state.pendingClientId = null;
    state.selectedModel = '';
    room = group;
    recipient = '';
    sending = false;
    byId('composer-input').value = '';
    byId('composer-alert').classList.add('hidden');
    byId('message-stream').replaceChildren();
    desktop.sync(state);
  }

  function t(key) {
    return I18N[state.lang][key] || key;
  }

  function uuid() {
    if (window.crypto && window.crypto.randomUUID) return window.crypto.randomUUID();
    const b = Array.from({ length: 16 }, () => Math.floor(Math.random() * 256));
    b[6] = (b[6] & 0x0f) | 0x40;
    b[8] = (b[8] & 0x3f) | 0x80;
    const h = b.map((x) => x.toString(16).padStart(2, '0')).join('');
    return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
  }

  function headers() {
    const h = {
      'Content-Type': 'application/json',
      'X-Ensemble-Web': '1'
    };
    if (state.token) {
      h['Authorization'] = 'Bearer ' + state.token;
    }
    return h;
  }

  async function rpc(method, params, extraHeaders) {
    if (companion) {
      if (!guest || locked) throw Error(t('denied'));
      const epoch = generation;
      try {
        const result = await personaRPC(guest, method, params || {});
        if (epoch !== generation) throw Error(t('denied'));
        return result;
      } catch (error) {
        if (epoch === generation) lockGuest();
        throw error;
      }
    }
    const epoch = generation;
    const sent = state.token;
    const resp = await standalone.rpc(state.space, Object.assign(headers(), extraHeaders || {}), method, params);
    const data = await resp.json().catch(() => ({}));
    if (epoch !== generation) throw Error(t('denied'));
    if (resp.status === 401 || (data.error && data.error.code === 'local_key_required')) {
      state.localKey = state.localKey || resp.status !== 401;
      if (sent === state.token) keepTabToken('');
      clearOwner();
      showAuthModal();
      const err = new Error((data.error && data.error.message) || 'Unauthorized');
      err.code = 'unauthorized';
      throw err;
    }
    if (!resp.ok || data.error) {
      if (resp.status === 403) desktop.close();
      const err = new Error((data.error && data.error.message) || `HTTP ${resp.status}`);
      err.httpStatus = resp.status;
      err.code = data.error && data.error.code;
      err.reason = data.error && data.error.reason;
      throw err;
    }
    return data.result;
  }

  // The tab's own copy of the token. A remembered device holds none: the server knows it by its cookie.
  function keepTabToken(token) {
    state.token = token;
    if (token) sessionStorage.setItem('ensemble_token', token);
    else sessionStorage.removeItem('ensemble_token');
    if (!token) byId('btn-sign-out').classList.add('hidden');
  }

  const forgetDevice = () => standalone.device('DELETE', headers()).then(resp => resp.ok, () => false);

  // Trades the token for the device cookie. The tab lets go of its token only once the cookie alone opens the Hub.
  // Otherwise the server forgets the device again. The answer is what to tell the owner, '' when all went well.
  async function rememberDevice() {
    try {
      const {Authorization, ...bare} = headers();
      if ((await standalone.device('POST', headers())).ok && (await standalone.rpc(state.space, bare, 'agentsrc.status')).ok) {
        keepTabToken('');
        return '';
      }
    } catch { /* the cookie may be set all the same */ }
    return await forgetDevice() ? 'rememberFailed' : 'rememberUnsure';
  }

  const signOuts = !companion && 'BroadcastChannel' in window ? new BroadcastChannel('ensemble-sign-out') : null;

  async function signOut() {
    const ok = await forgetDevice();
    // Without the server a cookie stays, and no script can see whether there is one. This tab's own token goes anyway.
    if (!ok && !state.token) return alert(t('signOutFailed'));
    keepTabToken('');
    if (!ok) alert(t('signOutUnsure'));
    signOuts?.postMessage('');
    window.location.reload();
  }

  function tileURL(provider) {
    if (companion) {
      const initial = String(provider || '?').replace(/[^a-z0-9]/gi, '').slice(0, 2).toUpperCase();
      const tile = document.createElement('canvas');
      tile.width = tile.height = 40;
      const ctx = tile.getContext('2d');
      ctx.fillStyle = '#2454ba';
      ctx.fillRect(0, 0, 40, 40);
      ctx.fillStyle = 'white';
      ctx.font = '16px sans-serif';
      ctx.textAlign = 'center';
      ctx.fillText(initial, 20, 26);
      return tile.toDataURL();
    }
    return standalone.tile(provider, state.lang);
  }

  function accountName(acct) {
    if (!acct) return '';
    if (state.lang === 'en' && acct.displayNameEn) return acct.displayNameEn;
    return acct.displayName || acct.provider;
  }

  function providerConnection(providerName) {
    const p = state.providers.find((x) => x.provider === providerName);
    if (p && p.connection === 'browser') return t('connBrowser');
    if (['gemini_tasks', 'claude_duet', 'dots', 'muse'].includes(providerName)) return t('connBrowser');
    return t('connServer');
  }

  function relTime(ms) {
    if (!ms) return '';
    const diffSec = Math.max(0, Math.floor((Date.now() - ms) / 1000));
    if (diffSec < 45) return state.lang === 'zh' ? '刚刚' : 'now';
    const min = Math.floor(diffSec / 60);
    if (min < 60) return state.lang === 'zh' ? `${min} 分钟前` : `${min}m ago`;
    const hr = Math.floor(min / 60);
    if (hr < 24) return state.lang === 'zh' ? `${hr} 小时前` : `${hr}h ago`;
    const d = Math.floor(hr / 24);
    return state.lang === 'zh' ? `${d} 天前` : `${d}d ago`;
  }

  function resetIn(ms) {
    if (!ms) return '';
    const diffMin = Math.max(1, Math.round((ms - Date.now()) / 60000));
    if (diffMin < 60) return state.lang === 'zh' ? `${diffMin} 分钟后重置` : `resets in ${diffMin}m`;
    const hr = Math.round(diffMin / 60);
    if (hr < 48) return state.lang === 'zh' ? `${hr} 小时后重置` : `resets in ${hr}h`;
    const days = Math.round(hr / 24);
    return state.lang === 'zh' ? `${days} 天后重置` : `resets in ${days}d`;
  }

  function stripMarkdown(s) {
    return String(s || '')
      .replace(/\*\*([^*]+)\*\*/g, '$1')
      .replace(/`([^`]+)`/g, '$1')
      .replace(/\s+/g, ' ')
      .trim();
  }

  // Mirror internal/extension/options.go: detect trailing A/B/C or 1/2/3 choices after a question/choosing cue.
  function parseTrailingOptions(text) {
    if (!text) return [];
    const lines = text.replace(/\r\n/g, '\n').split('\n').map((l) => l.replace(/^[-*•·]\s+/, '').trim());
    const markerRe = /^(?:(?:选项|方案|Option|option)\s*)?[（(\[【]?([A-Fa-f]|[1-9])[）)\]】]?\s*(?:[：:、]\s*|[.．](?:\s+|$))(\S.*)$/;
    let end = -1;
    const run = [];
    for (let i = lines.length - 1; i >= 0; i--) {
      const m = lines[i].match(markerRe);
      if (m) {
        if (end < 0) end = i;
        run.unshift({ idx: i, marker: m[1].toUpperCase(), body: m[2].trim() });
      } else if (end >= 0) {
        break;
      }
    }
    if (run.length < 2 || run.length > 6) return [];
    const trailingNonEmpty = lines.slice(end + 1).filter(Boolean);
    if (trailingNonEmpty.length > 2) return [];
    let lead = '';
    for (let i = run[0].idx - 1; i >= 0; i--) {
      if (lines[i]) {
        lead = lines[i].toLowerCase();
        break;
      }
    }
    const cues = ['?', '？', '哪个', '哪一', '哪种', '怎么处理', '怎么办', '怎么做', '更倾向', '请选择', '你选', 'choose', 'which option', 'which one', 'prefer', 'how should', 'what should', 'how would you like'];
    if (!cues.some((w) => lead.includes(w))) return [];
    if (run.some((item) => /[；;。]$/.test(item.body))) return [];
    return run.map((item) => {
      const full = `${item.marker}：${item.body}`;
      return {
        marker: item.marker,
        label: full.length > 34 ? full.slice(0, 33) + '…' : full,
        reply: full
      };
    });
  }

  function sessionNeedsYou(sess) {
    const live = state.liveBySession[sess.sessionKey];
    if (live && live.waitingForUser) return true;
    const opts = state.optionsBySession[sess.sessionKey];
    if (Array.isArray(opts) && opts.length >= 2) return true;
    return parseTrailingOptions(sess.previewText || '').length >= 2;
  }

  function sessionRunning(sess) {
    const live = state.liveBySession[sess.sessionKey];
    return Boolean(live && (live.running || live.composing));
  }

  function activeLeaseForSession(sessionKey, accountId) {
    const list = state.leasesByAccount[accountId] || [];
    return list.find((l) => l.sessionKey === sessionKey && l.status === 'active' && l.expiresAt > Date.now()) || null;
  }

  async function refreshAll() {
    const id = ++refreshId;
    const [statusRes, sessRes] = await Promise.all([
      rpc('agentsrc.status'),
      rpc('agentsrc.sessions')
    ]);
    if (id !== refreshId) return;
    byId('recovery').classList.add('hidden');
    const accounts = new Set((statusRes.accounts || []).map(a => a.accountId));
    const sessions = (sessRes.sessions || []).filter(s => accounts.has(s.accountId));
    let nextRooms;
    try {
      nextRooms = await groups.list(sessions);
      if (id !== refreshId) return;
      byId('new-group').disabled = false;
    } catch (err) {
      if (companion || err.code === 'unauthorized' || id !== refreshId) throw err;
      // Group RPCs require admin scope. Preserve direct chats for read/write tokens.
      byId('new-group').disabled = true;
      nextRooms = [];
      if (err.httpStatus !== 403) showRecovery();
    }
    if (id !== refreshId) return;
    const previous = targetThread();
    const priorKey = state.selectedSessionKey;
    state.accounts = statusRes.accounts || [];
    state.providers = statusRes.providers || [];
    state.sessions = sessions;
    rooms = nextRooms;
    for (const group of rooms) group.title = group.name || (t('groupTitle') + ' · ' + group.group_id.slice(0,8));
    if (room) {
      const current = rooms.find(g => g.group_id === room.group_id);
      if (current) room = current;
    }
    if ((room && !rooms.includes(room)) || (priorKey && (!targetThread() || (previous && previous.accountId !== targetThread().accountId)))) {
      resetSelection(null);
    }
    if (!room && !state.selectedSessionKey) {
      resetSelection(state.sessions.find(s => !state.selectedAccount || state.selectedAccount === s.accountId)?.sessionKey || null);
    }
    desktop.sync(state);
    renderAll();
    const liveMap = Object.create(null);
    const leases = Object.create(null);

    // Fetch live states and active follow leases in parallel.
    if (!companion) await Promise.all([
      ...state.sessions.map(async (s) => {
        try {
          const live = await rpc('club.live', { session_key: s.sessionKey });
          liveMap[s.sessionKey] = live;
        } catch (_) {}
      }),
      ...state.accounts.map(async (a) => {
        try {
          const lr = await rpc('club.leases.list', { account_id: a.accountId, active_only: true });
          leases[a.accountId] = (lr.leases || []).filter(l => l.status === 'active' && l.expiresAt > Date.now());
        } catch (_) {}
      })
    ]);

    if (id !== refreshId) return;
    state.liveBySession = liveMap;
    state.leasesByAccount = leases;
    if (room || state.selectedSessionKey) await loadMessages(state.selectedSessionKey, false);
    renderAll();
  }

  async function loadMessages(sessionKey, markReadIfUnread) {
    const id = ++revision;
    const threads = [targetThread()].filter(Boolean);
    try {
      const entries = room ? await groups.entries(room) : await readTimeline(adapter, threads);
      if (id !== revision) return;
      state.messages = entries;
      if (byId('sse-indicator').classList.contains('online')) byId('recovery').classList.add('hidden');
    } catch (error) {
      if (id === revision) showRecovery();
      return;
    }
    if (room) return;
    const lastMsg = state.messages[state.messages.length - 1];
    if (lastMsg && lastMsg.role === 'assistant') {
      const txt = (lastMsg.blocks || []).filter((b) => b.type === 'text').map((b) => b.text).join('\n');
      state.optionsBySession[sessionKey] = parseTrailingOptions(txt);
    } else {
      state.optionsBySession[sessionKey] = [];
    }

    const sess = state.sessions.find((s) => s.sessionKey === sessionKey);
    if (!companion && sess && markReadIfUnread && sess.unreadCount > 0) {
      try {
        await rpc('agentsrc.mark_read', { session_key: sessionKey });
        sess.unreadCount = 0;
      } catch (_) {}
    }
  }

  function escapeHTML(str) {
    return String(str || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function formatInlineCode(text) {
    const safe = escapeHTML(text);
    return safe
      .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
      .replace(/`([^`\n]+)`/g, '<code>$1</code>');
  }

  function renderI18nStatic() {
    document.documentElement.lang = state.lang === 'zh' ? 'zh-CN' : 'en';
    document.querySelectorAll('[data-i18n]').forEach((el) => {
      const key = el.getAttribute('data-i18n');
      if (I18N[state.lang][key]) {
        el.textContent = I18N[state.lang][key];
      }
    });
    document.getElementById('btn-lang').textContent = state.lang === 'zh' ? 'EN' : '中文';
    document.getElementById('search-input').placeholder = t('searchPlaceholder');
    document.getElementById('composer-input').placeholder = t('composerPlaceholder');
    byId('auth-token-input').placeholder = t('tokenPlaceholder');
    byId('sse-label').textContent = companion ? 'Persona' : state.demo ? t('sseDemo') :
      byId('sse-indicator').classList.contains('online') ? t('sseConnected') : '…';
  }

  function renderViewTabs() {
    document.getElementById('tab-hub').classList.toggle('active', state.view === 'hub');
    document.getElementById('tab-fleet').classList.toggle('active', state.view === 'fleet');
    document.getElementById('view-hub').classList.toggle('hidden', state.view !== 'hub');
    document.getElementById('view-fleet').classList.toggle('hidden', state.view !== 'fleet');

    const totalUnread = state.sessions.reduce((sum, s) => sum + (s.unreadCount || 0), 0);
    const badge = document.getElementById('tab-unread-count');
    badge.textContent = String(totalUnread);
    badge.classList.toggle('hidden', totalUnread === 0);
  }

  function renderLeftRail() {
    const totalUnread = state.sessions.reduce((sum, s) => sum + (s.unreadCount || 0), 0);
    const needsCount = state.sessions.filter(sessionNeedsYou).length;
    const runningCount = state.sessions.filter(sessionRunning).length;

    document.getElementById('kpi-strip').innerHTML = `
      <div class="kpi-mini"><strong>${state.accounts.length}</strong><span>${escapeHTML(t('kpiAgents'))}</span></div>
      <div class="kpi-mini tone-accent"><strong>${totalUnread}</strong><span>${escapeHTML(t('kpiUnread'))}</span></div>
      <div class="kpi-mini tone-warn"><strong>${needsCount}</strong><span>${escapeHTML(t('kpiNeeds'))}</span></div>
      <div class="kpi-mini tone-ok"><strong>${runningCount}</strong><span>${escapeHTML(t('kpiRunning'))}</span></div>
    `;

    const resetBtn = document.getElementById('btn-reset-account-filter');
    resetBtn.classList.toggle('hidden', !state.selectedAccount);

    const container = document.getElementById('account-list');
    const markup = state.accounts.map((a) => {
      const unread = state.sessions
        .filter((s) => s.accountId === a.accountId)
        .reduce((sum, s) => sum + (s.unreadCount || 0), 0);
      const q = a.quota;
      const pct = q && typeof q.percent === 'number' ? Math.max(0, Math.min(100, q.percent)) : null;
      const qState = (q && q.state) || 'ok';
      const ctrl = a.assistantControl || 'off';
      const leases = state.leasesByAccount[a.accountId] || [];
      const ctrlText = ctrl === 'follow' && leases.length > 0
        ? `Follow · ${leases[0].remainingTurns}/${leases[0].maxTurns}`
        : (t('controlNames')[ctrl] || ctrl);
      const activeCls = state.selectedAccount === a.accountId ? 'active' : '';
      const statusCls = a.status === 'paused' ? 'paused' : (a.status === 'error' ? 'error' : '');

      let quotaHTML = '';
      if (pct !== null) {
        const rightNote = qState === 'exhausted'
          ? (state.lang === 'zh' ? '已耗尽' : '0% Exhausted')
          : `${pct}%`;
        quotaHTML = `
          <div class="quota-mini">
            <div class="quota-mini-labels">
              <span>${escapeHTML(providerConnection(a.provider))}</span>
              <strong class="${escapeHTML(qState)}">${escapeHTML(rightNote)}</strong>
            </div>
            <div class="quota-track">
              <div class="quota-fill ${escapeHTML(qState)}" style="width: ${Math.max(pct, qState === 'exhausted' ? 100 : 4)}%"></div>
            </div>
          </div>
        `;
      }

      return `
        <div draggable="true" tabindex="0" role="button" class="acct-card ${activeCls}" data-account-id="${escapeHTML(a.accountId)}">
          <div class="acct-top">
            <div class="avatar-wrap">
              <img class="avatar-img" src="${escapeHTML(tileURL(a.provider))}" alt="${escapeHTML(a.provider)}" />
              <span class="status-dot ${statusCls}"></span>
            </div>
            <div class="acct-info">
              <div class="acct-name-row">
                <span class="acct-name">${escapeHTML(accountName(a))}</span>
                ${unread > 0 ? `<span class="acct-unread-pill">${unread}</span>` : ''}
              </div>
              <div class="acct-sub-row">
                <span class="gate-chip ${escapeHTML(ctrl)}">${escapeHTML(ctrlText)}</span>
                <span>· ${a.sessionCount || 0} ${state.lang === 'zh' ? '会话' : 'chats'}</span>
              </div>
            </div>
          </div>
          ${quotaHTML}
        </div>
      `;
    }).join('');

    // A live refresh must not detach the drag source or steal keyboard focus.
    if (container.lastMarkup === markup) return;
    container.lastMarkup = markup;
    container.innerHTML = markup;
    container.querySelectorAll('.acct-card').forEach((card) => {
      card.ondragstart = event => event.dataTransfer.setData('application/x-ensemble-account', card.dataset.accountId);
      card.onkeydown = activate;
      card.addEventListener('click', () => {
        const id = card.getAttribute('data-account-id');
        pickAccount(state.selectedAccount === id ? null : id);
      });
    });
  }
  function pickAccount(id) {
    state.selectedAccount = id;
    byId('view-hub').classList.remove('reading');
    selectSession(filteredSessions()[0]?.sessionKey || null, false);
  }

  function filteredSessions() {
    let list = state.sessions;
    if (state.selectedAccount) {
      list = list.filter((s) => s.accountId === state.selectedAccount);
    }
    if (state.searchHits) {
      const hitKeys = new Set(state.searchHits.map((h) => h.sessionKey));
      list = list.filter((s) => hitKeys.has(s.sessionKey));
    }
    switch (state.sessionFilter) {
      case 'needs_you':
        return list.filter(sessionNeedsYou);
      case 'unread':
        return list.filter((s) => (s.unreadCount || 0) > 0);
      case 'running':
        return list.filter(sessionRunning);
      default:
        return list;
    }
  }

  function renderSessionPane() {
    const picker = byId('account-picker');
    picker.setAttribute('aria-label', t('agentsHeader'));
    picker.innerHTML = '<option value="">' + t('all') + '</option>' + state.accounts.map(a =>
      '<option value="' + escapeHTML(a.accountId) + '">' + escapeHTML(accountName(a)) + '</option>').join('');
    picker.value = state.selectedAccount || '';
    byId('rooms').replaceChildren();
    if (!state.selectedAccount && !state.searchHits && state.sessionFilter === 'all') {
      for (const group of rooms) {
        const button = document.createElement('button');
        button.className = 'sess-item' + (room === group ? ' active' : '');
        button.textContent = '◫  ' + group.title + ' · ' + group.threads.length;
        button.onclick = () => selectSession(null, true, group);
        byId('rooms').append(button);
      }
    }
    const base = state.selectedAccount
      ? state.sessions.filter((s) => s.accountId === state.selectedAccount)
      : state.sessions;

    document.getElementById('cnt-all').textContent = String(base.length);
    document.getElementById('cnt-needs').textContent = String(base.filter(sessionNeedsYou).length);
    document.getElementById('cnt-unread').textContent = String(base.filter((s) => (s.unreadCount || 0) > 0).length);
    document.getElementById('cnt-running').textContent = String(base.filter(sessionRunning).length);

    document.querySelectorAll('#session-filters .filter-pill').forEach((btn) => {
      btn.classList.toggle('active', btn.getAttribute('data-filter') === state.sessionFilter);
    });

    const banner = document.getElementById('search-results-banner');
    if (state.searchHits) {
      banner.classList.remove('hidden');
      banner.textContent = state.lang === 'zh'
        ? `全文检索「${state.searchQuery}」命中 ${state.searchHits.length} 条记录`
        : `Search "${state.searchQuery}": ${state.searchHits.length} hit(s)`;
    } else {
      banner.classList.add('hidden');
    }

    const list = filteredSessions();
    const acctMap = Object.fromEntries(state.accounts.map((a) => [a.accountId, a]));
    const container = document.getElementById('session-list');

    const markup = list.map((s) => {
      const acct = acctMap[s.accountId];
      const needs = sessionNeedsYou(s);
      const running = sessionRunning(s);
      const lease = activeLeaseForSession(s.sessionKey, s.accountId);
      const activeCls = s.sessionKey === state.selectedSessionKey ? 'active' : '';
      const kindCls = s.kind === 'task' ? 'task' : '';

      return `
        <article draggable="true" tabindex="0" role="button" class="sess-item ${activeCls}" data-session-key="${escapeHTML(s.sessionKey)}">
          <div class="sess-meta-top">
            <span class="sess-agent-badge">
              <img src="${escapeHTML(tileURL(s.provider))}" alt="" />
              <span>${escapeHTML(accountName(acct))}</span>
              <span class="kind-tag ${kindCls}">${escapeHTML(s.kind || 'main')}</span>
            </span>
            <span class="sess-time">${escapeHTML(relTime(s.rankTimeMs))}</span>
          </div>
          <div class="sess-title-row">
            <span class="sess-title">${escapeHTML(s.title)}</span>
            ${s.unreadCount > 0 ? `<span class="badge badge-unread">${s.unreadCount}</span>` : ''}
          </div>
          <div class="sess-preview">${escapeHTML(stripMarkdown(s.previewText || ''))}</div>
          <div class="sess-badges">
            ${needs ? `<span class="badge badge-needs"><span class="pulse-dot"></span>${escapeHTML(t('needsYouBadge'))}</span>` : ''}
            ${running ? `<span class="badge badge-running"><span class="pulse-dot"></span>${escapeHTML(t('runningBadge'))}</span>` : ''}
            ${lease ? `<span class="badge badge-lease">FollowLease · ${lease.remainingTurns}/${lease.maxTurns}</span>` : ''}
          </div>
        </article>
      `;
    }).join('');
    if (list.length && container.lastMarkup === markup) return;
    container.lastMarkup = markup;
    container.innerHTML = markup;
    if (!list.length) container.textContent = t('empty');
    container.querySelectorAll('.sess-item').forEach((el) => {
      el.ondragstart = event => event.dataTransfer.setData('application/x-ensemble-chat', el.dataset.sessionKey);
      el.onclick = () => selectSession(el.dataset.sessionKey, true);
      el.onkeydown = activate;
    });
  }

  function activate(event) {
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      event.currentTarget.click();
    }
  }

  async function selectSession(sessionKey, markRead, group = null) {
    resetSelection(sessionKey, group);
    if (markRead) byId('view-hub').classList.add('reading');
    renderAll();
    if (sessionKey || group) await loadMessages(sessionKey, markRead && !group);
    renderAll();
  }

  function renderStage() {
    const sess = room || targetThread();
    const emptyEl = document.getElementById('stage-empty');
    const activeEl = document.getElementById('stage-active');
    if (!sess) {
      byId("stage-header").replaceChildren();
      desktop.sync(state);
      emptyEl.classList.remove('hidden');
      activeEl.classList.add('hidden');
      return;
    }
    emptyEl.classList.add('hidden');
    activeEl.classList.remove('hidden');

    const target = targetThread();
    const acct = state.accounts.find(a => a.accountId === target?.accountId);
    const live = room ? {} : state.liveBySession[sess.sessionKey] || {};
    const lease = room ? null : activeLeaseForSession(sess.sessionKey, sess.accountId);
    const q = (acct && acct.quota) || target?.quota;
    const qState = (q && q.state) || 'ok';
    const qLabel = q
      ? (qState === 'exhausted'
        ? `Quota · ${resetIn(q.resetsAt)}`
        : `Quota ${q.percent != null ? q.percent + '%' : q.state || t('unknown')}`)
      : '';
    const ctrl = (acct && acct.assistantControl) || 'off';
    const picker = byId('recipient');
    picker.classList.toggle('hidden', !room);
    byId('composer-target-pill').classList.toggle('hidden', !!room);
    if (room) {
      const threads = members(room);
      byId('stage-header').innerHTML = `
        <div class="stage-head-left"><div class="stage-title-line"><span class="kind-tag">◫ ${threads.length}</span>
        <h2>${escapeHTML(room.title)}</h2></div>
        <div class="participants">${threads.map((s,i) => (i+1) + '. ' + escapeHTML(label(s))).join(' · ')}</div></div>`;
      picker.setAttribute('aria-label', t('target'));
      picker.innerHTML = '<option value="">' + t('target') + '</option>' + threads.map((s,i) =>
        `<option value="${escapeHTML(s.sessionKey)}" ${s.canSend ? '' : 'disabled'}>${i+1}. ${escapeHTML(label(s))}</option>`).join('');
      picker.value = recipient;
    } else {
      document.getElementById('stage-header').innerHTML = `
        <div class="stage-head-left">
          <div class="stage-title-line">
            <span class="kind-tag ${sess.kind === 'task' ? 'task' : ''}">${escapeHTML(sess.kind || 'main')}</span>
            <h2>${escapeHTML(sess.title)}</h2>
          </div>
          <div class="stage-sub-pills">
            <span class="stage-chip">
              <img src="${escapeHTML(tileURL(sess.provider))}" alt="" />
              ${escapeHTML(accountName(acct))}
            </span>
            ${qLabel ? `<span class="stage-chip ${escapeHTML(qState)}">${escapeHTML(qLabel)}</span>` : ''}
            <span class="stage-chip">${escapeHTML(t('controlLabel'))}: ${escapeHTML(t('controlNames')[ctrl] || ctrl)}</span>
            ${lease ? `<span class="stage-chip lease">FollowLease · ${lease.remainingTurns}/${lease.maxTurns} (${escapeHTML(resetIn(lease.expiresAt))})</span>` : ''}
          </div>
        </div>
        <div class="stage-head-actions">
          <button id="btn-stage-sync" class="btn btn-secondary" type="button">${escapeHTML(t('btnSyncOne'))}</button>
          <button id="btn-stage-inspect" class="btn btn-secondary" type="button">${escapeHTML(t('btnInspectGate'))}</button>
        </div>
      `;

      desktop.sync(state, accountName(acct), document.querySelector('#stage-header .stage-head-actions'));
      document.getElementById('btn-stage-sync').addEventListener('click', async () => {
        if (!acct) return;
        try {
          await rpc('club.accounts.sync', { account_id: acct.accountId });
          await refreshAll();
        } catch (_) {}
      });
      document.getElementById('btn-stage-inspect').addEventListener('click', () => {
        openInspectorModal(acct, sess, live, lease);
      });
    }
    byId('btn-send').disabled = sending || !target?.canSend || !acct;
    byId('composer-input').disabled = sending || !target?.canSend || !acct;
    picker.disabled = sending;

    // Render messages
    const stream = document.getElementById('message-stream');
    byId('btn-send').querySelector('span').textContent = room ? t('propose') : t('btnSend');
    const msgHTML = state.messages.map((m, index) => {
      const isUser = m.role === 'user';
      const sender = isUser ? t('youAuthor') : m.role === 'assistant'
        ? accountName(state.accounts.find(a => a.accountId === m.thread.accountId)) : m.role;
      const member = room ? room.threads.findIndex(s => s.sessionKey === m.thread.sessionKey) + 1 : 0;
      const author = room ? sender + (isUser ? ' → ' : ' · ') + member + '. ' + (isUser ? label(m.thread) : m.thread.title) : sender;
      const avatarInner = isUser
        ? 'YOU'
        : `<img src="${escapeHTML(tileURL(m.thread.provider))}" alt="" />`;

      const blocksHTML = (m.blocks || []).map((b) => {
        if (b.type === 'tool-call') {
          const runningCls = b.status === 'running' ? 'running' : '';
          return `
            <div class="tool-block ${runningCls}">
              <div><span class="tool-name">${escapeHTML(b.name || 'tool')}</span> · ${escapeHTML(b.summary || '')}</div>
              <span class="tool-status">${escapeHTML(b.status || 'done')}</span>
            </div>
          `;
        }
        if (b.type === 'tool-result') {
          return `<div class="tool-block"><div><span class="tool-name">${escapeHTML(b.name || 'result')}</span> · ${escapeHTML(b.text || '')}</div></div>`;
        }
        return `<div class="msg-text">${formatInlineCode(b.text || '')}</div>`;
      }).join('');

      const task = m.task;
      const actionable = task && isUser && ['approved','pending_approval'].includes(task.status);
      const actions = actionable ? [task.status === 'approved' ? 'send' : 'approve', 'revoke'] : [];
      const controls = actionable ? `<div class="task-actions"><span>${stamp(task.expires_at)}</span>
        ${actions.map(action => `<button type="button" class="btn btn-secondary" data-task="${index}" data-action="${action}">${t(action)}</button>`).join('')}</div>` : '';
      const localStatus = ' · ' + escapeHTML(m.local?.status || t('synced'));
      return `
        <div class="msg-row ${isUser ? 'user' : 'assistant'}">
          <div class="msg-avatar">${avatarInner}</div>
          <div class="msg-card">
            <div class="msg-meta">
              <span class="msg-author">${escapeHTML(author)}</span>
              <span>${task ? escapeHTML(task.status) : escapeHTML(relTime(m.createTimeMs)) + localStatus}</span>
            </div>
            ${task ? `<div class="msg-text">${escapeHTML(m.blocks[0].text)}</div>` : blocksHTML}
            ${controls}
          </div>
        </div>
      `;
    }).join('');

    const liveBanner = (live.running || live.composing)
      ? `<div class="live-banner"><span class="pulse-dot"></span>${escapeHTML(accountName(acct))} · ${escapeHTML(live.composing ? t('composingBadge') : t('runningBadge'))}</div>`
      : '';

    const follow = !stream.childElementCount || stream.scrollHeight - stream.clientHeight - stream.scrollTop < 40;
    stream.innerHTML = msgHTML + liveBanner || '<p class="muted-note">' + t('blank') + '</p>';
    for (const button of stream.querySelectorAll('[data-task]')) {
      const {task} = state.messages[Number(button.dataset.task)];
      const current = selection;
      button.disabled = sending;
      button.onclick = async () => {
        if (sending || current !== selection || !button.isConnected) return;
        for (const control of stream.querySelectorAll('[data-task]')) control.disabled = true;
        sending = true;
        try {
          await groups.act(task, button.dataset.action);
        } catch (_) {
          if (!locked && current === selection) showRecovery();
        } finally {
          if (!locked && current === selection) {
            sending = false;
            await refreshAll().catch(showRecovery);
          }
        }
      };
    }
    if (follow) stream.scrollTop = stream.scrollHeight;

    // Needs You Decision Bar
    const opts = room ? [] : state.optionsBySession[sess.sessionKey] || [];
    const decisionBar = document.getElementById('decision-bar');
    if (opts.length >= 2 && sess.canSend) {
      decisionBar.classList.remove('hidden');
      decisionBar.innerHTML = `
        <div class="decision-head">
          <span>${escapeHTML(t('decisionPrompt'))}</span>
        </div>
        <div class="decision-options">
          ${opts.map((o, idx) => `<button class="choice-btn" data-opt-idx="${idx}" type="button">${escapeHTML(o.label)}</button>`).join('')}
        </div>
      `;
      decisionBar.querySelectorAll('.choice-btn').forEach((btn) => {
        btn.addEventListener('click', () => {
          const opt = opts[Number(btn.getAttribute('data-opt-idx'))];
          if (opt) sendMessage(opt.reply);
        });
      });
    } else {
      decisionBar.classList.add('hidden');
    }

    // Composer toolbar & model selector
    document.getElementById('composer-target-pill').textContent = `${accountName(acct)} · ${sess.title}`;
    const modelWrap = document.getElementById('model-picker-wrap');
    const modelSelect = document.getElementById('composer-model-select');
    const models = (!room && acct && acct.availableModels) || [];
    if (models.length > 0) {
      modelWrap.classList.remove('hidden');
      const current = state.selectedModel || target?.model || acct.defaultModel || acct.currentModel || models[0].name;
      modelSelect.innerHTML = models.map((m) => `
        <option value="${escapeHTML(m.name)}" ${m.name === current ? 'selected' : ''} ${m.disabled ? 'disabled' : ''}>
          ${escapeHTML(m.name)}
        </option>
      `).join('');
    } else {
      modelWrap.classList.add('hidden');
    }

    const alertBox = document.getElementById('composer-alert');
    if (alertBox.textContent === t('quotaExhaustedGuard')) alertBox.classList.add('hidden');
    if (qState === 'exhausted') {
      alertBox.textContent = t('quotaExhaustedGuard');
      alertBox.classList.remove('hidden');
    }
  }

  function stamp(ms) {
    return ms > 0 ? new Date(ms).toLocaleString(document.documentElement.lang, {
      month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', timeZoneName: 'short'
    }) : t('unknown');
  }

  function renderFleetView() {
    const now = Date.now();
    const week = 7 * 86400000;
    const rows = state.accounts.flatMap(a => {
      const q = a.quota;
      return (q?.buckets?.length ? q.buckets : [q || {}]).map(b => {
        const time = b.resetsAt;
        const offset = 100 * (time - now) / week;
        const marker = offset >= 0 && offset <= 100 ? '<i style="left:' + offset + '%"></i>' : '';
        return `<div class="window">
          <span>${escapeHTML(a.provider)} · ${escapeHTML(accountName(a))}</span>
          <span>${escapeHTML(b.window || b.label || b.kind || t('unknown'))} · ${escapeHTML(b.state || t('unknown'))}</span>
          <div class="axis">${marker}</div>
          <span>${time > 0 && time < now ? t('elapsed') + ' · ' : ''}${stamp(time)}
            ${q?.stale ? t('stale') : ''}</span></div>`;
      });
    });
    byId('health').innerHTML = '<strong>' + t('reset') + ' · ' + stamp(now) + ' → ' + stamp(now + week) +
      '</strong>' + rows.join('') + '<small>' + t('history') + '</small>';
    const activeLeases = Object.values(state.leasesByAccount).reduce((sum, arr) => sum + arr.length, 0);
    const lowOrExhausted = state.accounts.filter((a) => a.quota && (a.quota.state === 'low' || a.quota.state === 'exhausted')).length;

    document.getElementById('fleet-summary-banner').innerHTML = `
      <div class="fleet-hero-left">
        <h2>${escapeHTML(t('fleetTitle'))}</h2>
        <p>${escapeHTML(t('fleetSub'))}</p>
      </div>
      <div class="fleet-hero-metrics">
        <div class="hero-metric"><strong>${state.accounts.length}</strong><span>${escapeHTML(t('metricPaired'))}</span></div>
        <div class="hero-metric"><strong>${state.sessions.length}</strong><span>${escapeHTML(t('metricSessions'))}</span></div>
        <div class="hero-metric"><strong>${activeLeases}</strong><span>${escapeHTML(t('metricLeases'))}</span></div>
        <div class="hero-metric"><strong>${lowOrExhausted}</strong><span>${escapeHTML(t('metricAlerts'))}</span></div>
      </div>
    `;

    const grid = document.getElementById('fleet-cards-grid');
    grid.innerHTML = state.accounts.map((a) => {
      const buckets = (a.quota && a.quota.buckets) || [];
      const leases = state.leasesByAccount[a.accountId] || [];
      const ctrl = a.assistantControl || 'off';
      const models = (a.availableModels || []).map((m) => m.name).join(' / ');

      const bucketsHTML = buckets.length > 0
        ? `<div class="bucket-list">${buckets.map((b) => {
          const pct = Number.isFinite(b.percent) ? b.percent : null;
          const st = b.state || 'unknown';
          let leftCount = null;
          if (b.limit != null && b.used != null) {
            leftCount = Math.max(0, Math.round(b.limit - b.used));
          } else if (b.limit != null && b.remaining != null) {
            leftCount = b.remaining <= 1 && b.limit > 1 ? Math.round(b.remaining * b.limit) : Math.round(b.remaining);
          }
          const usedInfo = [
            leftCount !== null ? leftCount + '/' + b.limit : b.remaining,
            pct !== null ? pct + '%' : null
          ].filter(v => v != null).join(' · ') || t('unknown');
          return `
            <div class="bucket-row">
              <div class="bucket-labels">
                <span><strong>${escapeHTML(b.window || b.kind)}</strong> · ${escapeHTML(resetIn(b.resetsAt))}</span>
                <span>${escapeHTML(usedInfo)}</span>
              </div>
              <div class="bucket-bar" ${pct === null ? "hidden" : ""}>
                <div class="bucket-fill ${escapeHTML(st)}" style="width: ${Math.min(100, Math.max(0, pct))}%"></div>
              </div>
            </div>
          `;
        }).join('')}</div>`
        : '';

      const leaseHTML = leases.map((l) => `
        <div class="lease-callout">
          <div><strong>FollowLease</strong> · ${escapeHTML(l.sessionTitle || l.sessionKey)}</div>
          <div>${state.lang === 'zh' ? `剩余 ${l.remainingTurns}/${l.maxTurns} 轮` : `${l.remainingTurns}/${l.maxTurns} turns left`} · ${escapeHTML(resetIn(l.expiresAt))}</div>
          ${l.note ? `<div>${escapeHTML(l.note)}</div>` : ''}
        </div>
      `).join('');

      return `
        <article class="fleet-card">
          <div class="fleet-card-head">
            <div class="fleet-card-id">
              <img src="${escapeHTML(tileURL(a.provider))}" alt="" />
              <div>
                <div class="fleet-card-title">${escapeHTML(accountName(a))}</div>
                <div class="fleet-card-sub">${escapeHTML(providerConnection(a.provider))}${a.email ? ' · ' + escapeHTML(a.email) : ''}</div>
              </div>
            </div>
            <button class="btn btn-secondary btn-open-acct" data-acct="${escapeHTML(a.accountId)}" type="button">${escapeHTML(t('openSessionsBtn'))}</button>
          </div>
          <div class="fleet-card-sub">${escapeHTML(a.status || t('unknown'))} · ${stamp(a.lastSyncedAt)} · ${t('reset')} / ${stamp(a.quota?.checkedAt)}</div>
          ${models ? `<div class="fleet-card-sub">Models: <strong>${escapeHTML(models)}</strong></div>` : ''}
          ${bucketsHTML}
          ${leaseHTML}
          <div class="control-row">
            <label>${escapeHTML(t('controlLabel'))}</label>
            <select class="control-select" data-control-acct="${escapeHTML(a.accountId)}">
              ${['off', 'read', 'confirm', 'follow', 'auto'].map((lv) => `
                <option value="${lv}" ${ctrl === lv ? 'selected' : ''}>${escapeHTML(t('controlNames')[lv])}</option>
              `).join('')}
            </select>
          </div>
        </article>
      `;
    }).join('');

    grid.querySelectorAll('.btn-open-acct').forEach((btn) => {
      btn.addEventListener('click', () => {
        state.selectedAccount = btn.getAttribute('data-acct');
        state.view = 'hub';
        pickAccount(state.selectedAccount);
      });
    });

    grid.querySelectorAll('[data-control-acct]').forEach((sel) => {
      sel.addEventListener('change', async () => {
        const accountId = sel.getAttribute('data-control-acct');
        const next = sel.value;
        if (next === 'auto') {
          const ok = window.confirm(
            state.lang === 'zh'
              ? '确认开启「直接放行 (Auto)」？\n开启后将生效四道运行时护栏：额度预检、未确认发送拦截、60s/5次突发限流与结构化审计日志。'
              : 'Enable Auto (Guarded) mode?\nRuntime guardrails remain enforced: quota pre-check, unconfirmed-send guard, 5/60s burst limit, and structured audit log.'
          );
          if (!ok) {
            renderFleetView();
            return;
          }
        }
        try {
          await rpc('club.accounts.update', { account_id: accountId, assistant_control: next });
          await refreshAll();
        } catch (err) {
          alert(err.message);
          await refreshAll();
        }
      });
    });
  }

  function renderAll() {
    renderI18nStatic();
    renderViewTabs();
    renderLeftRail();
    renderSessionPane();
    renderStage();
    renderFleetView();
  }

  async function sendMessage(overrideText) {
    const sess = targetThread();
    if (!sess?.canSend || sending || byId('btn-send').disabled) return;
    const id = selection;
    const input = document.getElementById('composer-input');
    const text = (overrideText != null ? overrideText : input.value).trim();
    if (!text) return;

    const acct = state.accounts.find((a) => a.accountId === sess.accountId);
    const modelSelect = document.getElementById('composer-model-select');
    const model = acct && acct.availableModels && acct.availableModels.length > 0 ? modelSelect.value : '';

    if (!state.pendingClientId) {
      state.pendingClientId = uuid();
    }
    const alertBox = document.getElementById('composer-alert');
    alertBox.classList.add('hidden');

    sending = true;
    renderStage();
    try {
      if (room) await groups.propose(room, sess, text, state.pendingClientId);
      else await adapter.send(sess, text, state.pendingClientId, model);
      if (selection !== id) return;
      if (room) recipient = '';
      state.pendingClientId = null;
      if (overrideText == null) input.value = '';
      state.liveBySession[sess.sessionKey] = { supported: true, running: false, composing: false, waitingForUser: false };
      await refreshAll().catch(showRecovery);
    } catch (err) {
      if (selection !== id) return;
      alertBox.textContent = err.reason === 'QUOTA_EXHAUSTED' ? t('quotaExhaustedGuard') : err.message;
      alertBox.classList.remove('hidden');
    } finally {
      if (selection === id) {
        sending = false;
        renderStage();
      }
    }
  }

  function openNewTaskModal() {
    const modal = document.getElementById('modal-start');
    const acctSelect = document.getElementById('start-account-select');
    const modelField = document.getElementById('start-model-field');
    const modelSelect = document.getElementById('start-model-select');
    document.getElementById('start-error').classList.add('hidden');

    const startable = state.accounts.filter((a) => companion ? a.provider === 'cursor_cloud' : a.provider !== 'groq');
    acctSelect.innerHTML = startable.map((a) => `
      <option value="${escapeHTML(a.accountId)}" ${a.accountId === state.selectedAccount ? 'selected' : ''}>
        ${escapeHTML(accountName(a))} (${escapeHTML(providerConnection(a.provider))})
      </option>
    `).join('');

    cursorTask.options();
    const syncModels = () => {
      cursorTask.reset();
      const acct = state.accounts.find((a) => a.accountId === acctSelect.value);
      const models = (acct && acct.availableModels) || [];
      if (models.length > 0) {
        modelField.classList.remove('hidden');
        modelSelect.innerHTML = models.map((m) => `<option value="${escapeHTML(m.name)}" ${m.current ? 'selected' : ''}>${escapeHTML(m.name)}</option>`).join('');
      } else {
        modelField.classList.add('hidden');
      }
    };
    acctSelect.onchange = syncModels;
    syncModels();
    modal.classList.remove('hidden');
  }

  function reviewAccess(accountId) {
    const list = state.sessions.filter(s => !accountId || s.accountId === accountId);
    const body = byId('inspector-body');
    body.replaceChildren();
    if (!list.length) body.textContent = t('empty');
    for (const thread of list) {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'btn btn-secondary';
      button.textContent = label(thread);
      button.onclick = () => {
        const s = state.sessions.find(item => item.sessionKey === thread.sessionKey && item.accountId === thread.accountId);
        if (s) openInspectorModal(state.accounts.find(a => a.accountId === s.accountId), s,
          state.liveBySession[s.sessionKey] || {}, activeLeaseForSession(s.sessionKey, s.accountId));
      };
      body.append(button);
    }
    byId('modal-inspector').classList.remove('hidden');
    (body.firstElementChild || byId('modal-inspector-close')).focus();
  }

  function openInspectorModal(acct, sess, live, lease) {
    const modal = document.getElementById('modal-inspector');
    const body = document.getElementById('inspector-body');
    const canGrant = acct?.assistantControl === 'follow';
    const isBrowser = ['gemini_tasks', 'claude_duet', 'dots', 'muse'].includes(sess.provider);

    body.innerHTML = `
      <strong>${escapeHTML(label(sess))}</strong>
      <p>${lease ? escapeHTML(stamp(lease.expiresAt)) : escapeHTML(t('scope'))}</p>
      ${!canGrant && !lease ? escapeHTML(t('follow')) : ''}
      <div class="inspector-grid">
        <div class="inspector-box">
          <h4>${state.lang === 'zh' ? '连接与防风控通道' : 'Channel & Browser Gate'}</h4>
          <p>${isBrowser
            ? (state.lang === 'zh' ? 'Browser Tab 串行门禁（跨账号 10s 错峰 + 交互抢占优先）' : 'Per-machine Browser Gate (10s stagger + interactive preemption)')
            : (state.lang === 'zh' ? '原生 HTTPS / 桌面协议直连（禁止重定向防凭据外泄）' : 'Direct Server Protocol (no-redirect credential isolation)')}</p>
        </div>
        <div class="inspector-box">
          <h4>${state.lang === 'zh' ? '实时会话与沙箱态' : 'Live Turn & Sandbox'}</h4>
          <p>${live.running ? 'Running' : (live.waitingForUser ? 'Waiting for Owner Decision' : 'Idle & Ready')}</p>
        </div>
        <div class="inspector-box">
          <h4>${state.lang === 'zh' ? '助手指挥等级' : 'Assistant Control'}</h4>
          <p>${escapeHTML(t('controlNames')[(acct && acct.assistantControl) || 'off'])}</p>
        </div>
        <div class="inspector-box">
          <h4>FollowLease</h4>
          <p>${lease ? `${lease.remainingTurns}/${lease.maxTurns} turns · ${resetIn(lease.expiresAt)}` : (state.lang === 'zh' ? '当前会话未签发活跃租约' : 'No active lease on this session')}</p>
        </div>
      </div>
      <div style="display:flex; gap:8px; justify-content:flex-end; margin-top:6px;">
        <button id="cancel-access" type="button" class="btn btn-secondary">${escapeHTML(t('btnCancel'))}</button>
        ${lease
          ? `<button id="btn-revoke-lease" class="btn btn-secondary" type="button">${escapeHTML(t('revokeLeaseBtn'))}</button>`
          : `<button id="btn-grant-lease" ${canGrant ? "" : "disabled"} class="btn btn-primary" type="button">${escapeHTML(t('grantLeaseBtn'))}</button>`}
      </div>
    `;

    byId('cancel-access').onclick = () => modal.classList.add('hidden');
    const grantBtn = document.getElementById('btn-grant-lease');
    if (grantBtn) {
      grantBtn.addEventListener('click', async () => {
        try {
          const current = state.accounts.find(a => a.accountId === acct.accountId);
          if (current?.assistantControl !== 'follow' ||
              !state.sessions.some(s => s.sessionKey === sess.sessionKey && s.accountId === acct.accountId)) {
            throw new Error(t('follow'));
          }
          await rpc('club.leases.grant', {
            account_id: acct.accountId,
            session_key: sess.sessionKey,
            ttl: '6h',
            max_turns: 10,
            allow_background: true
          });
          modal.classList.add('hidden');
          await refreshAll();
        } catch (err) {
          alert(err.message);
        }
      });
    }
    const revokeBtn = document.getElementById('btn-revoke-lease');
    if (revokeBtn && lease) {
      revokeBtn.addEventListener('click', async () => {
        try {
          await rpc('club.leases.revoke', { lease_id: lease.leaseId, reason: 'manual_web_hub' });
          modal.classList.add('hidden');
          await refreshAll();
        } catch (err) {
          alert(err.message);
        }
      });
    }
    modal.classList.remove('hidden');
    byId('modal-inspector-close').focus();
  }

  function showAuthModal() {
    desktop.close();
    document.getElementById('btn-task-desktop')?.remove();
    const modal = document.getElementById('modal-auth');
    // Over plain HTTP from another machine the browser refuses the cookie.
    byId('remember-row').classList.toggle('hidden', state.localKey || !window.isSecureContext);
    modal.querySelector('h3').setAttribute('data-i18n', state.localKey ? 'localKeyTitle' : 'authTitle');
    modal.querySelector('p.muted-note').setAttribute('data-i18n', state.localKey ? 'localKeyDesc' : 'authDesc');
    renderI18nStatic();
    modal.classList.remove('hidden');
  }

  async function connectEventStream() {
    try {
      const resp = await standalone.events(state.space, headers());
      if (!resp.ok || !resp.body) throw new Error(t('offline'));
      document.getElementById('sse-indicator').classList.add('online');
      renderI18nStatic();
      const reader = resp.body.getReader();
      const dec = new TextDecoder();
      let buf = '';
      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        let idx;
        while ((idx = buf.indexOf('\n\n')) >= 0) {
          const chunk = buf.slice(0, idx);
          buf = buf.slice(idx + 2);
          if (chunk.includes('event: agentsrc.updated')) {
            await refreshAll().catch(showRecovery);
          }
        }
      }
    } catch (_) {
      // A dropped connection and EOF share the same retry path.
    } finally {
      byId('sse-indicator').classList.remove('online');
      byId('sse-label').textContent = t('offline');
      showRecovery();
    }
  }

  function showRecovery() {
    if (!locked) byId('recovery').classList.remove('hidden');
  }

  function bindEvents() {
    byId('reload-groups').onclick = () => refreshAll().catch(showRecovery);
    byId('retry').onclick = async () => {
      if (!byId('sse-indicator').classList.contains('online')) {
        window.location.reload();
        return;
      }
      await refreshAll().catch(showRecovery);
    };
    byId('back-list').onclick = () => byId('view-hub').classList.remove('reading');
    byId('account-picker').onchange = event => pickAccount(event.target.value || null);
    byId('composer-model-select').onchange = event => {
      state.selectedModel = event.target.value;
      state.pendingClientId = null;
    };
    byId('composer-input').oninput = () => { state.pendingClientId = null; };
    byId('recipient').onchange = event => {
      recipient = event.target.value;
      state.pendingClientId = null;
      state.selectedModel = '';
      byId('composer-input').value = '';
      byId('composer-alert').classList.add('hidden');
      renderStage();
    };
    const dialog = byId('group-picker');

    const checked = () => Array.from(dialog.querySelectorAll('input:checked'), el => candidates[Number(el.value)]);
    dialog.oninput = () => {
      const n = checked().length;
      byId('create-room').disabled = n < 2 || n > 32;
    };
    byId('new-group').onclick = () => {
      byId('group-name').value = '';
      candidates = state.sessions.filter(s => s.canSend && (!state.selectedAccount || state.selectedAccount === s.accountId));
      byId('members').innerHTML = candidates.map((s,i) =>
        `<label><input type="checkbox" value="${i}"> ${escapeHTML(label(s))}</label>`).join('') || t('empty');
      dialog.oninput();
      dialog.showModal();
    };
    dialog.querySelector('[value=cancel]').onclick = () => dialog.close();
    dialog.onsubmit = event => event.preventDefault();
    byId('create-room').onclick = async event => {
      event.preventDefault();
      const threads = checked();
      if (threads.length < 2 || threads.length > 32) return;
      const epoch = generation;
      dialog.close();
      try {
        const created = await groups.create(uuid(), threads, byId('group-name').value.trim());
        if (epoch !== generation) return;
        state.selectedAccount = null;
        state.sessionFilter = 'all';
        byId('search-clear').click();
        await refreshAll();
        const group = rooms.find(g => g.group_id === created.group_id);
        if (epoch === generation && group) await selectSession(null, true, group);
      } catch (_) { showRecovery(); }
    };
    const drop = byId('preview');
    drop.onclick = () => reviewAccess(state.selectedAccount);
    drop.ondragover = event => event.preventDefault();
    drop.ondrop = event => {
      event.preventDefault();
      const account = event.dataTransfer.getData('application/x-ensemble-account');
      if (account && state.accounts.some(a => a.accountId === account)) return reviewAccess(account);
      const key = event.dataTransfer.getData('application/x-ensemble-chat');
      const s = filteredSessions().find(s => s.sessionKey === key);
      if (s) openInspectorModal(state.accounts.find(a => a.accountId === s.accountId), s,
        state.liveBySession[key] || {}, activeLeaseForSession(key, s.accountId));
    };
    document.addEventListener('error', event => {
      const img = event.target;
      if (img instanceof HTMLImageElement && !companion && standalone.isTile(img)) {
        const fallback = document.createElement('span');
        fallback.className = 'fallback';
        fallback.textContent = decodeURIComponent(img.src.split('/').pop()).slice(0,1).toUpperCase();
        img.replaceWith(fallback);
      }
    }, true);
    document.getElementById('tab-hub').addEventListener('click', () => {
      state.view = 'hub';
      renderAll();
    });
    document.getElementById('tab-fleet').addEventListener('click', () => {
      state.view = 'fleet';
      renderAll();
    });
    document.getElementById('btn-lang').addEventListener('click', () => {
      state.lang = state.lang === 'zh' ? 'en' : 'zh';
      renderAll();
    });
    document.getElementById('btn-reset-account-filter').addEventListener('click', () => {
      state.selectedAccount = null;
      renderAll();
    });
    document.querySelectorAll('#session-filters .filter-pill').forEach((btn) => {
      btn.addEventListener('click', () => {
        state.sessionFilter = btn.getAttribute('data-filter');
        renderSessionPane();
      });
    });

    const searchInput = document.getElementById('search-input');
    const clearBtn = document.getElementById('search-clear');

    searchInput.addEventListener('input', () => {
      clearTimeout(searchTimer);
      const q = searchInput.value.trim();
      clearBtn.classList.toggle('hidden', !q);
      searchTimer = setTimeout(async () => {
        state.searchQuery = q;
        if (!q) {
          state.searchHits = null;
          renderSessionPane();
          return;
        }
        try {
          const res = await rpc('agentsrc.search', { q });
          if (searchInput.value.trim() !== q) return;
          state.searchHits = res.hits || [];
          renderSessionPane();
        } catch (_) {}
      }, 180);
    });
    clearBtn.addEventListener('click', () => {
      clearTimeout(searchTimer);
      searchInput.value = '';
      clearBtn.classList.add('hidden');
      state.searchQuery = '';
      state.searchHits = null;
      renderSessionPane();
    });

    document.getElementById('btn-sync-all').addEventListener('click', async () => {
      await Promise.all(state.accounts.map((a) => rpc('club.accounts.sync', { account_id: a.accountId }).catch(() => {})));
      await refreshAll();
    });

    document.getElementById('btn-send').addEventListener('click', () => sendMessage(null));
    document.getElementById('composer-input').addEventListener('keydown', (e) => {
      if (!companion && (e.metaKey || e.ctrlKey) && e.key === 'Enter') {
        e.preventDefault();
        sendMessage(null);
      }
    });

    document.getElementById('btn-new-task').addEventListener('click', openNewTaskModal);
    document.getElementById('modal-start-close').addEventListener('click', () => {
      cursorTask.reset();
      document.getElementById('modal-start').classList.add('hidden');
    });
    document.getElementById('modal-start-cancel').addEventListener('click', () => {
      cursorTask.reset();
      document.getElementById('modal-start').classList.add('hidden');
    });
    document.getElementById('modal-start-submit').addEventListener('click', async () => {
      if (byId('modal-start-submit').disabled) return;
      const accountId = document.getElementById('start-account-select').value;
      if (!state.accounts.some(a => a.accountId === accountId)) return;
      const title = document.getElementById('start-title-input').value.trim();
      const text = document.getElementById('start-text-input').value.trim();
      const modelField = document.getElementById('start-model-field');
      const model = !modelField.classList.contains('hidden')
        ? document.getElementById('start-model-select').value
        : '';
      const errEl = document.getElementById('start-error');
      if (!text) {
        errEl.textContent = state.lang === 'zh' ? '请输入首条任务指令' : 'Enter an initial prompt';
        errEl.classList.remove('hidden');
        return;
      }
      try {
        const params = {
          account_id: accountId,
          title: title || undefined,
          text,
          model: model || undefined
        };
        const created = cursorTask.active() ? await cursorTask.start(params) :
          companion ? null : await rpc('club.sessions.start', params);
        if (!created) return;
        cursorTask.reset();
        document.getElementById('modal-start').classList.add('hidden');
        document.getElementById('start-title-input').value = '';
        document.getElementById('start-text-input').value = '';
        state.view = 'hub';
        state.selectedAccount = null;
        resetSelection(created.sessionKey);
        byId('view-hub').classList.add('reading');
        desktop.sync(state);
        await refreshAll();
      } catch (err) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    });

    document.getElementById('modal-inspector-close').addEventListener('click', () => {
      document.getElementById('modal-inspector').classList.add('hidden');
    });

    byId('auth-token-input').onkeydown = event => {
      if (event.key === 'Enter' && !event.isComposing) byId('auth-submit').click();
    };
    byId('btn-sign-out').onclick = signOut;
    if (signOuts) signOuts.onmessage = () => {
      keepTabToken('');
      window.location.reload();
    };
    document.getElementById('auth-submit').addEventListener('click', async () => {
      const tok = document.getElementById('auth-token-input').value.trim();
      if (state.localKey) {
        // The server checks the key, keeps it in an HttpOnly cookie and redirects back here without it.
        const qs = new URLSearchParams(window.location.search);
        qs.set('key', tok);
        window.location.assign('/?' + qs.toString());
        return;
      }
      const remember = byId('remember-device').checked && !byId('remember-row').classList.contains('hidden');
      clearOwner();
      state.token = tok;
      try {
        await refreshAll();
        keepTabToken(tok);
        const problem = remember ? await rememberDevice() : '';
        byId('btn-sign-out').classList.remove('hidden');
        if (problem) alert(t(problem));
        byId('remember-device').checked = false;
        byId('auth-error').classList.add('hidden');
        document.getElementById('modal-auth').classList.add('hidden');
        connectEventStream();
      } catch (err) {
        const authErr = document.getElementById('auth-error');
        authErr.textContent = err.message;
        authErr.classList.remove('hidden');
      }
    });
  }

  async function loadBrowserPolicy() {
    const select = document.getElementById('browser-idle');
    const status = document.getElementById('memory-status');
    function show(settings) {
      const value = settings.browser_tab_idle;
      if (!value) throw new Error('unsupported');
      if (!Array.from(select.options).some(o => o.value === value)) select.add(new Option(value, value));
      select.value = value;
      select.disabled = Boolean(settings.lifecycle_locked);
      status.textContent = select.disabled ? t('memoryLock') : '';
    }
    try { show(await rpc('club.settings.get', {})); }
    catch { select.selectedIndex = -1; status.textContent = t('memoryError'); return; }
    select.onchange = async () => {
      select.disabled = true;
      status.textContent = '';
      try {
        show(await rpc('club.settings.set', {browser_tab_idle: select.value}));
        status.textContent = t('memorySaved');
      } catch { select.selectedIndex = -1; status.textContent = t('memoryError'); }
    };
  }

  async function init() {
    bindEvents();
    renderI18nStatic();
    try {
      if (companion) {
        if (!guest?.data?.query || !guest?.actions?.invoke) return lockGuest();
        document.body.classList.add('companion');
        byId('version-label').textContent = 'Persona';
        unsubscribe = guest.events?.subscribe('ui.invalidate', () => {
          clearOwner();
          refreshAll().catch(lockGuest);
        });
        await refreshAll();
        return;
      }
      let tokens = false;
      const metaResp = await standalone.meta();
      if (!metaResp.ok) throw new Error(t("offline"));
      if (metaResp.ok) {
        const meta = await metaResp.json();
        state.space = meta.space || 'default';
        state.demo = Boolean(meta.demo);
        state.version = meta.version || '';
        if (state.version) {
          document.getElementById('version-label').textContent = 'v' + state.version.replace(/^v/, '');
        }
        document.getElementById('demo-badge').classList.toggle('hidden', !state.demo);
        byId("mobile-demo").classList.toggle("hidden", !state.demo);
        state.localKey = Boolean(meta.localKeyRequired);
        tokens = Boolean(meta.authRequired);
        if (state.localKey && !meta.localKeyOK) {
          showAuthModal();
          return;
        }
      }
      void loadBrowserPolicy();
      const qs = new URLSearchParams(window.location.search);
      if (qs.get('filter')) {
        state.sessionFilter = qs.get('filter');
      }
      await refreshAll();
      byId('btn-sign-out').classList.toggle('hidden', !tokens);
      if (qs.get('session')) {
        const q = qs.get('session').toLowerCase();
        const found = state.sessions.find((s) => s.sessionKey.toLowerCase().includes(q) || (s.title || '').toLowerCase().includes(q));
        if (found) {
          byId('view-hub').classList.add('reading');
          await selectSession(found.sessionKey, false);
        }
      }
      if (qs.get('modal') === 'new') {
        openNewTaskModal();
      } else if (qs.get('inspector') === '1') {
        const sess = state.sessions.find((s) => s.sessionKey === state.selectedSessionKey);
        if (sess) {
          const acct = state.accounts.find((a) => a.accountId === sess.accountId);
          const live = state.liveBySession[sess.sessionKey] || {};
          const lease = activeLeaseForSession(sess.sessionKey, sess.accountId);
          openInspectorModal(acct, sess, live, lease);
        }
      }
      connectEventStream();
    } catch (_) { showRecovery(); }
  }

  init();
})();
