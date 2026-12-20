// One user-selected browser tab, displayed locally. No provider session or
// desktop transport is exposed to Ensemble, and no account receives a stream.
function createTaskDesktop() {
  'use strict';
  const routes = new Map([
    ['chatgpt_codex', ['Codex', 'local']],
    ['chatgpt_work', ['ChatGPT Work', 'c']],
    ['dots', ['ChatGPT Dots', 'dots']]
  ]);
  const hub = document.getElementById('view-hub');
  const panel = document.createElement('aside');
  panel.id = 'task-desktop';
  panel.hidden = true;
  panel.setAttribute('aria-labelledby', 'desktop-title');
  const monitor = '<svg aria-hidden="true" viewBox="0 0 24 24"><rect x="2.5" y="4" width="19" height="13" rx="2"/><path d="M12 17v4M8 21h8"/></svg>';
  panel.innerHTML = `
    <header>${monitor}<strong id="desktop-title"></strong>
      <nav>
        <button type="button" id="desktop-view"></button>
        <button type="button" id="desktop-shell">WebShell</button>
      </nav>
      <button type="button" id="desktop-expand"><svg aria-hidden="true" viewBox="0 0 24 24"><path d="M4 9V4h5m6 0h5v5m0 6v5h-5m-6 0H4v-5"/></svg></button>
      <button type="button" id="desktop-close"><svg aria-hidden="true" viewBox="0 0 24 24"><path d="m6 6 12 12M6 18 18 6"/></svg></button>
    </header>
    <div class="desktop-body">
      <div class="desktop-context"><span id="desktop-owner"></span><span id="desktop-task"></span></div>
      <div class="desktop-screen">
        <video muted autoplay playsinline disablepictureinpicture disableremoteplayback hidden></video>
        <div id="desktop-start">${monitor}<svg aria-hidden="true" viewBox="0 0 24 24"><rect x="2" y="4" width="20" height="16" rx="3"/><path d="m6 9 3 3-3 3m6 0h5"/></svg><h3></h3><p id="desktop-guide"></p>
          <a id="desktop-open" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer"></a>
        </div>
      </div>
      <footer>
        <div id="desktop-status" role="status"></div>
        <button type="button" id="desktop-share"></button>
        <p id="desktop-note"></p>
      </footer>
    </div>`;
  hub.append(panel);
  const el = id => panel.querySelector('#desktop-' + id);
  const video = panel.querySelector('video');
  const canShare = window.isSecureContext && typeof navigator.mediaDevices?.getDisplayMedia === 'function';
  let task, stream, pending, notice, trigger;
  let zh = true, shell = false;
  const tr = (cn, en) => zh ? cn : en;

  // Mirror core.SessionKey and the extension's cloudURL. Ignore ref URLs,
  // message text, display names and search hits when choosing a destination.
  function target(session, account, demo) {
    if (!session || typeof session.sessionKey !== 'string' || !account || account.status !== 'active' ||
        account.provider !== session.provider || account.accountId !== session.accountId) return;
    const route = routes.get(session.provider);
    const parts = session.sessionKey.split(':');
    if (!route || parts.length !== 4 || parts[0] !== 'agent' || parts[1] !== session.provider ||
        !parts[2] || parts[2] !== account.accountId || !/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,159}$/.test(parts[3])) return;
    return {
      key: session.sessionKey, product: route[0], title: session.title || parts[3],
      url: demo ? '' : 'https://chatgpt.com/' + route[1] + '/' + parts[3]
    };
  }

  function stop(reason) {
    pending = null;
    const old = stream;
    stream = null;
    video.srcObject = null;
    old?.getTracks().forEach(track => track.stop());
    notice = reason;
  }

  function close(restoreFocus = false) {
    stop();
    task = null;
    shell = false;
    notice = null;
    hub.classList.remove('desktop-open', 'desktop-expanded');
    panel.hidden = true;
    el('open').removeAttribute('href');
    el('owner').textContent = el('task').textContent = el('task').title = '';
    trigger?.setAttribute('aria-expanded', 'false');
    if (restoreFocus) trigger?.focus();
  }

  function draw() {
    const expanded = hub.classList.contains('desktop-expanded');
    el('title').textContent = task.product;
    el('title').title = task.product;
    el('view').textContent = tr('桌面', 'Desktop');
    panel.querySelector('nav').setAttribute('aria-label', tr('预览类型', 'Preview type'));
    el('view').setAttribute('aria-pressed', String(!shell));
    el('shell').setAttribute('aria-pressed', String(shell));
    el('owner').textContent = task.owner;
    el('task').textContent = task.title;
    el('task').title = task.title;
    el('expand').title = expanded ? tr('恢复分栏', 'Restore split view') : tr('展开桌面', 'Expand desktop');
    el('expand').setAttribute('aria-pressed', String(expanded));
    el('close').title = tr('关闭并停止预览', 'Close and stop preview');
    for (const id of ['expand', 'close']) el(id).setAttribute('aria-label', el(id).title);
    el('start').hidden = !!stream;
    video.hidden = !stream;
    video.setAttribute('aria-label', tr('本地只读标签页预览', 'Local read-only tab preview'));
    panel.querySelector('h3').textContent = tr('在原任务打开桌面', 'Open the desktop in the task');
    el('guide').textContent = task.url
      ? tr('确认登录账号和执行环境。若「环境」下有「桌面」，展开后可在原页获取控制权。', 'Check the account and environment. If Desktop is available, open it and take control on the original page.')
      : tr('演示任务没有真实桌面。可以选择一个无敏感内容的测试标签页试用预览。', 'This demo has no remote desktop. Try previewing a non-sensitive test tab.');
    if (shell) {
      panel.querySelector('h3').textContent = tr('使用已授权的终端', 'Use an authorized terminal');
      el('guide').textContent = tr(
        '任务链接不提供 SSH 地址。可在原桌面打开终端，或在 Persona 的 Ensemble 账号页配置独立 SSH 目标，核对地址后打开 WebShell。两者可能是不同机器。',
        'A task link has no SSH address. Use Terminal on the original desktop or configure a separate SSH target in Persona → Ensemble → Account. Verify the host before opening WebShell. It may be a different machine.');
    }
    el('open').hidden = !task.url;
    if (task.url) el('open').href = task.url;
    el('open').textContent = tr('打开 ChatGPT 原任务 ↗', 'Open task in ChatGPT ↗');
    el('start').classList.toggle('shell-mode', shell);
    const messages = {
      cancelled: tr('没有开始共享，可重新选择', 'No tab shared. Try again.'),
      unsupported: tr('只接受浏览器标签页，已停止共享', 'Only browser tabs are supported. Sharing stopped.'),
      ended: tr('预览已停止', 'Preview stopped'),
      failed: tr('无法预览，请检查浏览器权限', 'Preview unavailable. Check browser permissions.')
    };
    el('status').textContent = stream ? tr('正在预览所选标签页 · 只读', 'Viewing selected tab · Read only')
      : pending ? tr('等待你选择标签页', 'Waiting for tab selection')
      : !canShare ? tr('当前浏览器或连接不支持标签页预览', 'Tab preview unavailable in this browser or connection')
      : messages[notice] || (shell ? tr('已打开终端？', 'Terminal already open?') : tr('已打开桌面？', 'Desktop already open?'));
    el('share').hidden = !canShare;
    el('share').disabled = !!pending;
    el('share').textContent = stream ? tr('停止预览', 'Stop preview') : tr('选择标签页预览', 'Choose tab to preview');
    el('note').textContent = stream
      ? tr('请自行核对画面。操作请切回共享的标签页，登录或配对前先停止预览。', 'Verify the view yourself. Switch to the shared tab for control. Stop before sign-in or pairing.')
      : canShare ? tr('仅在本机显示整个标签页，不录制、不上传。请核对任务，输入敏感信息前停止共享。', 'The whole tab stays local. No recording or upload. Check the selected task and avoid sensitive content.')
      : tr('请在原任务中查看和操作。', 'View and control the desktop in the original task.');
  }

  async function share() {
    if (!task || pending || !canShare) return;
    if (stream) {
      stop('ended');
      draw();
      return;
    }
    const request = {};
    pending = request;
    draw();
    let chosen;
    try {
      chosen = await navigator.mediaDevices.getDisplayMedia({
        video: { displaySurface: 'browser', frameRate: { ideal: 15 } }, audio: false,
        selfBrowserSurface: 'exclude', monitorTypeSurfaces: 'exclude', surfaceSwitching: 'exclude'
      });
      // Picker hints are optional. Reject windows, displays, unknown surfaces
      // and late permissions from an earlier task before rendering any frame.
      if (pending !== request) return;
      const [track] = chosen.getVideoTracks();
      if (chosen.getTracks().length !== 1 || track?.readyState !== 'live' ||
          track.getSettings().displaySurface !== 'browser') {
        stop('unsupported');
        return;
      }
      stream = chosen;
      const end = () => {
        if (stream !== chosen) return;
        stop('ended');
        draw();
      };
      track.addEventListener('ended', end, { once: true });
      track.addEventListener('mute', end, { once: true });
      video.srcObject = chosen;
      video.play().catch(end);
    } catch (error) {
      if (pending === request) stop(['NotAllowedError', 'AbortError'].includes(error.name) ? 'cancelled' : 'failed');
    } finally {
      if (chosen && stream !== chosen) chosen.getTracks().forEach(track => track.stop());
      if (pending === request) pending = null;
      if (task) draw();
    }
  }

  for (const id of ['view', 'shell']) {
    el(id).addEventListener('click', () => {
      if (shell === (id === 'shell')) return;
      stop();
      shell = id === 'shell';
      draw();
    });
  }
  el('share').addEventListener('click', share);
  el('close').addEventListener('click', () => close(true));
  el('expand').addEventListener('click', () => {
    hub.classList.toggle('desktop-expanded');
    draw();
  });
  document.addEventListener('keydown', event => {
    if (task && event.key === 'Escape' && !document.querySelector('.modal-backdrop:not(.hidden)')) close(true);
  });
  window.addEventListener('pagehide', () => close());

  // The conversation header is re-rendered on every SSE update. Keep the
  // video node stable only while the same visible, active task is selected.
  function sync(state, owner, mount) {
    const session = state.sessions.find(s => s.sessionKey === state.selectedSessionKey);
    const account = session && state.accounts.find(a => a.accountId === session.accountId);
    const next = state.view === 'hub' && target(session, account, state.demo);
    if (task && (!next || next.key !== task.key || next.url !== task.url)) close();
    if (!next || next.key !== trigger?.dataset.sessionKey) trigger?.remove();
    if (!mount || !next) return;
    zh = state.lang === 'zh';
    next.owner = owner;
    trigger = document.createElement('button');
    trigger.id = 'btn-task-desktop';
    trigger.type = 'button';
    trigger.dataset.sessionKey = next.key;
    trigger.className = 'btn btn-secondary';
    trigger.innerHTML = monitor + tr('桌面与 WebShell', 'Desktop & WebShell');
    trigger.setAttribute('aria-controls', panel.id);
    trigger.setAttribute('aria-expanded', String(!!task));
    trigger.addEventListener('click', () => {
      if (task) return close(true);
      task = next;
      panel.hidden = false;
      hub.classList.add('desktop-open');
      trigger.setAttribute('aria-expanded', 'true');
      draw();
      el('close').focus();
    });
    mount.prepend(trigger);
    if (task) {
      task = next;
      draw();
    }
  }
  return { sync, close };
}
