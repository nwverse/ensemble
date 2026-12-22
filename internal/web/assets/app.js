(function () {
  'use strict';

  const I18N = {
    zh: {
      brandSub: '个人 Agent 统一对话中枢',
      tabHub: '统一对话',
      tabFleet: '账号、额度与门禁',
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
      brandSub: 'Unified Personal Agent Hub',
      tabHub: 'Conversations',
      tabFleet: 'Fleet, Quota & Gates',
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

  const desktop = createTaskDesktop();
  const state = {
    lang: new URLSearchParams(window.location.search).get('lang') === 'en' ? 'en' : 'zh',
    view: new URLSearchParams(window.location.search).get('view') === 'fleet' ? 'fleet' : 'hub',
    space: 'default',
    demo: false,
    version: '',
    token: sessionStorage.getItem('ensemble_token') || '',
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
    const resp = await fetch(`/v1/spaces/${encodeURIComponent(state.space)}/rpc`, {
      method: 'POST',
      headers: Object.assign(headers(), extraHeaders || {}),
      body: JSON.stringify({ method, params: params || {} })
    });
    const data = await resp.json().catch(() => ({}));
    if (resp.status === 401 || (data.error && data.error.code === 'local_key_required')) {
      state.localKey = state.localKey || resp.status !== 401;
      showAuthModal();
      const err = new Error((data.error && data.error.message) || 'Unauthorized');
      err.code = 'unauthorized';
      throw err;
    }
    if (!resp.ok || data.error) {
      if (resp.status === 403 && !method.startsWith('club.settings.')) desktop.close();
      const err = new Error((data.error && data.error.message) || `HTTP ${resp.status}`);
      err.code = data.error && data.error.code;
      err.reason = data.error && data.error.reason;
      throw err;
    }
    return data.result;
  }

  function tileURL(provider) {
    if ((provider === 'echo' || provider === 'muse2api') && state.lang === 'zh') {
      return `/v1/tiles/${encodeURIComponent(provider)}.zh.png`;
    }
    return `/v1/tiles/${encodeURIComponent(provider)}.png`;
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
    return list.find((l) => l.sessionKey === sessionKey && l.status === 'active') || null;
  }

  async function refreshAll() {
    const [statusRes, sessRes] = await Promise.all([
      rpc('agentsrc.status'),
      rpc('agentsrc.sessions')
    ]);
    state.accounts = statusRes.accounts || [];
    state.providers = statusRes.providers || [];
    state.sessions = sessRes.sessions || [];
    desktop.sync(state);

    // Fetch live states and active follow leases in parallel.
    await Promise.all([
      ...state.sessions.map(async (s) => {
        try {
          const live = await rpc('club.live', { session_key: s.sessionKey });
          state.liveBySession[s.sessionKey] = live;
        } catch (_) {}
      }),
      ...state.accounts.map(async (a) => {
        try {
          const lr = await rpc('club.leases.list', { account_id: a.accountId, active_only: true });
          state.leasesByAccount[a.accountId] = lr.leases || [];
        } catch (_) {}
      })
    ]);

    if (!state.selectedSessionKey && state.sessions.length > 0) {
      state.selectedSessionKey = state.sessions[0].sessionKey;
    } else if (state.selectedSessionKey && !state.sessions.some((s) => s.sessionKey === state.selectedSessionKey)) {
      state.selectedSessionKey = state.sessions[0] ? state.sessions[0].sessionKey : null;
    }

    if (state.selectedSessionKey) {
      await loadMessages(state.selectedSessionKey, false);
    }
    renderAll();
  }

  async function loadMessages(sessionKey, markReadIfUnread) {
    // X-Ensemble-View: open — the owner is looking at this session, so the club refreshes it in the background.
    const page = await rpc('agentsrc.messages', { session_key: sessionKey, limit: 60 }, { 'X-Ensemble-View': 'open' });
    if (state.selectedSessionKey !== sessionKey) return;
    state.messages = page.messages || [];

    const lastMsg = state.messages[state.messages.length - 1];
    if (lastMsg && lastMsg.role === 'assistant') {
      const txt = (lastMsg.blocks || []).filter((b) => b.type === 'text').map((b) => b.text).join('\n');
      state.optionsBySession[sessionKey] = parseTrailingOptions(txt);
    } else {
      state.optionsBySession[sessionKey] = [];
    }

    const sess = state.sessions.find((s) => s.sessionKey === sessionKey);
    if (sess && markReadIfUnread && sess.unreadCount > 0) {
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
    document.getElementById('sse-label').textContent = state.demo ? t('sseDemo') : t('sseConnected');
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
    container.innerHTML = state.accounts.map((a) => {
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
        <div class="acct-card ${activeCls}" data-account-id="${escapeHTML(a.accountId)}">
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

    container.querySelectorAll('.acct-card').forEach((card) => {
      card.addEventListener('click', () => {
        const id = card.getAttribute('data-account-id');
        state.selectedAccount = state.selectedAccount === id ? null : id;
        const visible = filteredSessions();
        if (visible.length > 0 && !visible.some((s) => s.sessionKey === state.selectedSessionKey)) {
          selectSession(visible[0].sessionKey, false);
        } else {
          renderAll();
        }
      });
    });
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

    container.innerHTML = list.map((s) => {
      const acct = acctMap[s.accountId];
      const needs = sessionNeedsYou(s);
      const running = sessionRunning(s);
      const lease = activeLeaseForSession(s.sessionKey, s.accountId);
      const activeCls = s.sessionKey === state.selectedSessionKey ? 'active' : '';
      const kindCls = s.kind === 'task' ? 'task' : '';

      return `
        <article class="sess-item ${activeCls}" data-session-key="${escapeHTML(s.sessionKey)}">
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

    container.querySelectorAll('.sess-item').forEach((el) => {
      el.addEventListener('click', () => {
        selectSession(el.getAttribute('data-session-key'), true);
      });
    });
  }

  async function selectSession(sessionKey, markRead) {
    state.selectedSessionKey = sessionKey;
    desktop.sync(state);
    state.pendingClientId = null;
    document.getElementById('composer-alert').classList.add('hidden');
    await loadMessages(sessionKey, markRead);
    renderAll();
  }

  function renderStage() {
    const sess = state.sessions.find((s) => s.sessionKey === state.selectedSessionKey);
    const emptyEl = document.getElementById('stage-empty');
    const activeEl = document.getElementById('stage-active');
    if (!sess) {
      desktop.sync(state);
      emptyEl.classList.remove('hidden');
      activeEl.classList.add('hidden');
      return;
    }
    emptyEl.classList.add('hidden');
    activeEl.classList.remove('hidden');

    const acct = state.accounts.find((a) => a.accountId === sess.accountId);
    const live = state.liveBySession[sess.sessionKey] || {};
    const lease = activeLeaseForSession(sess.sessionKey, sess.accountId);
    const q = (acct && acct.quota) || sess.quota;
    const qState = (q && q.state) || 'ok';
    const qLabel = q
      ? (qState === 'exhausted'
        ? `Quota 0% · ${resetIn(q.resetsAt)}`
        : `Quota ${q.percent != null ? q.percent + '%' : q.state}`)
      : '';
    const ctrl = (acct && acct.assistantControl) || 'off';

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

    // Render messages
    const stream = document.getElementById('message-stream');
    const msgHTML = state.messages.map((m) => {
      const isUser = m.role === 'user';
      const author = isUser ? t('youAuthor') : accountName(acct);
      const avatarInner = isUser
        ? 'YOU'
        : `<img src="${escapeHTML(tileURL(sess.provider))}" alt="" />`;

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

      const localStatus = m.local ? ` · Outbox: ${escapeHTML(m.local.status)}` : '';
      return `
        <div class="msg-row ${isUser ? 'user' : 'assistant'}">
          <div class="msg-avatar">${avatarInner}</div>
          <div class="msg-card">
            <div class="msg-meta">
              <span class="msg-author">${escapeHTML(author)}</span>
              <span>${escapeHTML(relTime(m.createTimeMs))}${localStatus}</span>
            </div>
            ${blocksHTML}
          </div>
        </div>
      `;
    }).join('');

    const liveBanner = (live.running || live.composing)
      ? `<div class="live-banner"><span class="pulse-dot"></span>${escapeHTML(accountName(acct))} · ${escapeHTML(live.composing ? t('composingBadge') : t('runningBadge'))}</div>`
      : '';

    stream.innerHTML = msgHTML + liveBanner;
    stream.scrollTop = stream.scrollHeight;

    // Needs You Decision Bar
    const opts = state.optionsBySession[sess.sessionKey] || [];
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
    const models = (acct && acct.availableModels) || [];
    if (models.length > 0) {
      modelWrap.classList.remove('hidden');
      const current = state.selectedModel || sess.model || acct.defaultModel || acct.currentModel || models[0].name;
      modelSelect.innerHTML = models.map((m) => `
        <option value="${escapeHTML(m.name)}" ${m.name === current ? 'selected' : ''} ${m.disabled ? 'disabled' : ''}>
          ${escapeHTML(m.name)}
        </option>
      `).join('');
    } else {
      modelWrap.classList.add('hidden');
    }

    const alertBox = document.getElementById('composer-alert');
    if (qState === 'exhausted') {
      alertBox.textContent = t('quotaExhaustedGuard');
      alertBox.classList.remove('hidden');
    }
  }

  function renderFleetView() {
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
          const pct = typeof b.percent === 'number' ? b.percent : 0;
          const st = b.state || 'ok';
          let leftCount = null;
          if (b.limit != null && b.used != null) {
            leftCount = Math.max(0, Math.round(b.limit - b.used));
          } else if (b.limit != null && b.remaining != null) {
            leftCount = b.remaining <= 1 && b.limit > 1 ? Math.round(b.remaining * b.limit) : Math.round(b.remaining);
          }
          const usedInfo = (b.limit != null && leftCount != null)
            ? `${leftCount}/${b.limit} (${pct}%)`
            : `${pct}%`;
          return `
            <div class="bucket-row">
              <div class="bucket-labels">
                <span><strong>${escapeHTML(b.window || b.kind)}</strong> · ${escapeHTML(resetIn(b.resetsAt))}</span>
                <span>${escapeHTML(usedInfo)}</span>
              </div>
              <div class="bucket-bar">
                <div class="bucket-fill ${escapeHTML(st)}" style="width: ${Math.max(pct, st === 'exhausted' ? 100 : 3)}%"></div>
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
        const first = state.sessions.find((s) => s.accountId === state.selectedAccount);
        if (first) selectSession(first.sessionKey, false);
        else renderAll();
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
    const sess = state.sessions.find((s) => s.sessionKey === state.selectedSessionKey);
    if (!sess) return;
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

    try {
      await rpc('agentsrc.send', {
        session_key: sess.sessionKey,
        client_id: state.pendingClientId,
        text,
        model: model || undefined
      });
      state.pendingClientId = null;
      if (overrideText == null) input.value = '';
      state.liveBySession[sess.sessionKey] = { supported: true, running: false, composing: false, waitingForUser: false };
      await refreshAll();
    } catch (err) {
      alertBox.textContent = err.reason === 'QUOTA_EXHAUSTED' ? t('quotaExhaustedGuard') : err.message;
      alertBox.classList.remove('hidden');
    }
  }

  function openNewTaskModal() {
    const modal = document.getElementById('modal-start');
    const acctSelect = document.getElementById('start-account-select');
    const modelField = document.getElementById('start-model-field');
    const modelSelect = document.getElementById('start-model-select');
    document.getElementById('start-error').classList.add('hidden');

    const startable = state.accounts.filter((a) => a.provider !== 'groq');
    acctSelect.innerHTML = startable.map((a) => `
      <option value="${escapeHTML(a.accountId)}" ${a.accountId === state.selectedAccount ? 'selected' : ''}>
        ${escapeHTML(accountName(a))} (${escapeHTML(providerConnection(a.provider))})
      </option>
    `).join('');

    const syncModels = () => {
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

  function openInspectorModal(acct, sess, live, lease) {
    const modal = document.getElementById('modal-inspector');
    const body = document.getElementById('inspector-body');
    const isBrowser = ['gemini_tasks', 'claude_duet', 'dots', 'muse'].includes(sess.provider);

    body.innerHTML = `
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
        ${lease
          ? `<button id="btn-revoke-lease" class="btn btn-secondary" type="button">${escapeHTML(t('revokeLeaseBtn'))}</button>`
          : `<button id="btn-grant-lease" class="btn btn-primary" type="button">${escapeHTML(t('grantLeaseBtn'))}</button>`}
      </div>
    `;

    const grantBtn = document.getElementById('btn-grant-lease');
    if (grantBtn) {
      grantBtn.addEventListener('click', async () => {
        try {
          await rpc('club.accounts.update', { account_id: acct.accountId, assistant_control: 'follow' });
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
  }

  function showAuthModal() {
    desktop.close();
    document.getElementById('btn-task-desktop')?.remove();
    const modal = document.getElementById('modal-auth');
    modal.querySelector('h3').setAttribute('data-i18n', state.localKey ? 'localKeyTitle' : 'authTitle');
    modal.querySelector('p.muted-note').setAttribute('data-i18n', state.localKey ? 'localKeyDesc' : 'authDesc');
    renderI18nStatic();
    modal.classList.remove('hidden');
  }

  async function connectEventStream() {
    try {
      const resp = await fetch(`/v1/spaces/${encodeURIComponent(state.space)}/events`, {
        headers: headers()
      });
      if (!resp.ok || !resp.body) return;
      document.getElementById('sse-indicator').classList.add('online');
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
            await refreshAll().catch(() => {});
          }
        }
      }
    } catch (_) {
      document.getElementById('sse-indicator').classList.remove('online');
    }
  }

  function bindEvents() {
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
    let searchTimer = null;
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
          state.searchHits = res.hits || [];
          renderSessionPane();
        } catch (_) {}
      }, 180);
    });
    clearBtn.addEventListener('click', () => {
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
      if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
        e.preventDefault();
        sendMessage(null);
      }
    });

    document.getElementById('btn-new-task').addEventListener('click', openNewTaskModal);
    document.getElementById('modal-start-close').addEventListener('click', () => {
      document.getElementById('modal-start').classList.add('hidden');
    });
    document.getElementById('modal-start-cancel').addEventListener('click', () => {
      document.getElementById('modal-start').classList.add('hidden');
    });
    document.getElementById('modal-start-submit').addEventListener('click', async () => {
      const accountId = document.getElementById('start-account-select').value;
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
        const created = await rpc('club.sessions.start', {
          account_id: accountId,
          title: title || undefined,
          text,
          model: model || undefined
        });
        document.getElementById('modal-start').classList.add('hidden');
        document.getElementById('start-title-input').value = '';
        document.getElementById('start-text-input').value = '';
        state.view = 'hub';
        state.selectedAccount = null;
        state.selectedSessionKey = created.sessionKey;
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

    document.getElementById('auth-submit').addEventListener('click', async () => {
      const tok = document.getElementById('auth-token-input').value.trim();
      if (state.localKey) {
        // The server checks the key, keeps it in an HttpOnly cookie and redirects back here without it.
        const qs = new URLSearchParams(window.location.search);
        qs.set('key', tok);
        window.location.assign('/?' + qs.toString());
        return;
      }
      state.token = tok;
      sessionStorage.setItem('ensemble_token', tok);
      try {
        await refreshAll();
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
      const metaResp = await fetch('/v1/web/meta');
      if (metaResp.ok) {
        const meta = await metaResp.json();
        state.space = meta.space || 'default';
        state.demo = Boolean(meta.demo);
        state.version = meta.version || '';
        if (state.version) {
          document.getElementById('version-label').textContent = 'v' + state.version.replace(/^v/, '');
        }
        document.getElementById('demo-badge').classList.toggle('hidden', !state.demo);
        state.localKey = Boolean(meta.localKeyRequired);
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
      if (qs.get('session')) {
        const q = qs.get('session').toLowerCase();
        const found = state.sessions.find((s) => s.sessionKey.toLowerCase().includes(q) || (s.title || '').toLowerCase().includes(q));
        if (found) {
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
    } catch (_) {}
  }

  init();
})();
