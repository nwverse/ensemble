// Local mode against a stub club server: globalThis.fetch answers /health and POST /v1/spaces/{space}/rpc like
// `personal-agent-club serve -web`. Every stub answers /health with "ok", so no test ever starts a real server.
import { afterEach, assert, mockHost, mountWorker, test } from 'orca/testing'
import { defaultOrcaUserDataPath, ensureLocalServer, normalizeLocalUrl, type LocalDeps } from './local'
import * as main from './worker'

type Rpc = { url: string; method: string; params: any; web: string | null; contentType: string | null }
let rpcs: Rpc[] = []
const realFetch = globalThis.fetch

type Answer = { status?: number; json: unknown }
function stubClub(methods: Record<string, (params: any) => Answer>): void {
  rpcs = []
  globalThis.fetch = (async (input: any, init: any = {}) => {
    const url = String(input)
    const path = new URL(url).pathname
    if (path === '/health') return new Response('ok\n', { status: 200 })
    const headers = new Headers(init.headers)
    const body = init.body ? JSON.parse(init.body) : {}
    rpcs.push({ url, method: body.method, params: body.params, web: headers.get('x-ensemble-web'), contentType: headers.get('content-type') })
    const route = methods[body.method]
    if (init.method !== 'POST' || !path.endsWith('/rpc') || !route) {
      return new Response(JSON.stringify({ error: { code: 'not_found', message: `no ${body.method}` } }), { status: 404 })
    }
    const { status = 200, json } = route(body.params)
    return new Response(JSON.stringify(json), { status, headers: { 'content-type': 'application/json' } })
  }) as typeof fetch
}

afterEach(() => {
  globalThis.fetch = realFetch
})

const CAPS = ['storage:own', 'secrets:own', 'settings:own', 'notifications:show', 'workspace:read', 'agent:launch']
const localHost = (extra: { settings?: Record<string, any>; results?: Record<string, unknown> } = {}) =>
  mockHost({
    capabilities: CAPS,
    settings: { mode: 'local', localUrl: 'http://127.0.0.1:7655', localSpace: 'default', notify: true, pollSeconds: 600, ...extra.settings },
    results: extra.results
  })

const KEY = 'agent:gemini_tasks:acc-g:42'
const status = {
  enabled: true,
  providers: [],
  accounts: [
    { accountId: 'acc-g', provider: 'gemini_tasks', displayName: 'Gemini · Orca', status: 'active' },
    { accountId: 'acc-d', provider: 'claude_duet', displayName: 'Claude Duet', status: 'error', lastError: 'NEEDS_2FA' },
    { accountId: 'acc-x', provider: 'muse', displayName: 'Muse', status: 'removed' }
  ]
}
const sessions = (waiting: boolean, unread = 0) => ({
  sessions: [
    {
      sessionKey: KEY,
      accountId: 'acc-g',
      provider: 'gemini_tasks',
      title: '重构轮询',
      kind: 'task',
      canSend: true,
      unreadCount: unread,
      rankTimeMs: 20,
      ...(waiting ? { status: 'waiting', pendingActionSummary: '运行 npm test', pendingActionFingerprint: 'fp-1' } : { status: 'idle' })
    },
    { sessionKey: 'agent:gemini_tasks:acc-g:41', accountId: 'acc-g', provider: 'gemini_tasks', title: '', kind: 'task', canSend: false, unreadCount: 0, rankTimeMs: 10 }
  ]
})
const messages = {
  messages: [
    { externalId: 'm2', role: 'assistant', blocks: [{ type: 'text', text: '我先跑测试' }], createTimeMs: 2, position: 2 },
    { externalId: 'm1', role: 'user', blocks: [{ type: 'text', text: '把轮询改成指数退避' }], createTimeMs: 1, position: 1, local: { clientId: 'c1', status: 'sent' } }
  ],
  hasMore: false
}

test('only loopback http is a local server URL', () => {
  assert.equal(normalizeLocalUrl('http://127.0.0.1:7655/'), 'http://127.0.0.1:7655')
  assert.equal(normalizeLocalUrl(' http://localhost:7655/x '), 'http://localhost:7655')
  assert.equal(normalizeLocalUrl('http://[::1]:7655'), 'http://[::1]:7655')
  assert.equal(normalizeLocalUrl('https://127.0.0.1:7655'), null)
  assert.equal(normalizeLocalUrl('http://192.168.1.2:7655'), null)
  assert.equal(normalizeLocalUrl('http://127.0.0.1.evil.test:7655'), null)
  assert.equal(normalizeLocalUrl('http://user:pw@127.0.0.1:7655'), null)
  assert.equal(normalizeLocalUrl(''), null)
})

test('finds Orca’s user data folder per platform', () => {
  assert.equal(defaultOrcaUserDataPath('linux', { ORCA_USER_DATA_PATH: '/data/orca' }, '/home/a'), '/data/orca')
  assert.equal(defaultOrcaUserDataPath('darwin', {}, '/Users/a'), '/Users/a/Library/Application Support/orca')
  assert.equal(defaultOrcaUserDataPath('win32', { APPDATA: 'C:\\Users\\a\\AppData\\Roaming' }, 'C:\\Users\\a'), 'C:\\Users\\a\\AppData\\Roaming\\orca')
  assert.equal(defaultOrcaUserDataPath('linux', { XDG_CONFIG_HOME: '/x/cfg' }, '/home/a'), '/x/cfg/orca')
  assert.equal(defaultOrcaUserDataPath('linux', {}, '/home/a'), '/home/a/.config/orca')
})

function fakeDeps(upAfterSpawn: boolean, upAtFirst = false) {
  const spawned: { command: string; args: string[]; options: any }[] = []
  let up = upAtFirst
  const deps: LocalDeps = {
    spawn: (command, args, options) => {
      spawned.push({ command, args, options })
      if (upAfterSpawn) up = true
      return { unref() {}, on() {} }
    },
    fetch: (async () => (up ? new Response('ok\n') : Promise.reject(new TypeError('fetch failed')))) as unknown as typeof fetch,
    sleep: async () => {},
    env: { PATH: '/usr/bin', HOME: '/home/a' },
    platform: 'linux',
    home: '/home/a'
  }
  return { deps, spawned }
}

test('starts the club server detached with Orca’s browser enabled when it is not up', async () => {
  const { deps, spawned } = fakeDeps(true)
  const res = await ensureLocalServer({ url: 'http://127.0.0.1:7655', clubBinary: '/opt/pac/personal-agent-club', orcaUserDataPath: '' }, deps)
  assert.deepEqual(res, { url: 'http://127.0.0.1:7655', started: true })
  assert.equal(spawned.length, 1)
  assert.equal(spawned[0].command, '/opt/pac/personal-agent-club')
  assert.deepEqual(spawned[0].args, ['serve', '-listen', '127.0.0.1:7655', '-web'])
  assert.equal(spawned[0].options.detached, true)
  assert.equal(spawned[0].options.stdio, 'ignore')
  assert.equal(spawned[0].options.env.PATH, '/usr/bin')
  assert.equal(spawned[0].options.env.ORCA_USER_DATA_PATH, '/home/a/.config/orca')
  assert.equal(spawned[0].options.env.PERSONAL_AGENT_CLUB_ORCA_BROWSER, '1')

  const custom = fakeDeps(true)
  await ensureLocalServer({ url: 'http://localhost:9000', clubBinary: 'pac', orcaUserDataPath: '/srv/orca' }, custom.deps)
  assert.deepEqual(custom.spawned[0].args, ['serve', '-listen', 'localhost:9000', '-web'])
  assert.equal(custom.spawned[0].options.env.ORCA_USER_DATA_PATH, '/srv/orca')
})

test('does not start a server that is already up, nor one off loopback', async () => {
  const up = fakeDeps(true, true)
  assert.deepEqual(await ensureLocalServer({ url: 'http://127.0.0.1:7655', clubBinary: 'pac', orcaUserDataPath: '' }, up.deps), {
    url: 'http://127.0.0.1:7655',
    started: false
  })
  assert.equal(up.spawned.length, 0)

  const remote = fakeDeps(true)
  await assert.rejects(ensureLocalServer({ url: 'http://10.0.0.2:7655', clubBinary: 'pac', orcaUserDataPath: '' }, remote.deps), /只能是/)
  assert.equal(remote.spawned.length, 0)

  const never = fakeDeps(false)
  await assert.rejects(ensureLocalServer({ url: 'http://127.0.0.1:7655', clubBinary: 'pac', orcaUserDataPath: '' }, never.deps), /没有应答/)
  assert.equal(never.spawned.length, 1)
})

test('local mode lists accounts and sessions over club RPC and announces a new confirmation card', async () => {
  let waiting = false
  stubClub({
    'agentsrc.status': () => ({ json: { result: status } }),
    'agentsrc.sessions': () => ({ json: { result: sessions(waiting) } })
  })
  const host = localHost()
  const worker = await mountWorker(main, { host })
  const first = await worker.request('overview.get', {})
  assert.ok(first.ok)
  if (!first.ok) return
  assert.deepEqual(first.value.accounts.map((a) => [a.accountId, a.lastError]), [['acc-g', undefined], ['acc-d', 'NEEDS_2FA']])
  assert.deepEqual(first.value.sessions.map((s) => [s.id, s.title, s.status]), [[KEY, '重构轮询', 'idle'], ['agent:gemini_tasks:acc-g:41', '未命名会话', undefined]])
  for (const r of rpcs) {
    assert.equal(new URL(r.url).pathname, '/v1/spaces/default/rpc')
    assert.equal(r.web, '1')
    assert.equal(r.contentType, 'application/json')
  }
  assert.ok(rpcs.some((r) => r.method === 'agentsrc.status'))
  assert.ok(rpcs.some((r) => r.method === 'agentsrc.sessions'))
  assert.equal(host.callsOf('notifications.show').length, 0)

  waiting = true
  const second = await worker.request('overview.get', {})
  assert.ok(second.ok)
  if (!second.ok) return
  assert.equal(second.value.sessions[0].pendingActionSummary, '运行 npm test')
  const shown = host.callsOf('notifications.show') as any[]
  assert.equal(shown.length, 1)
  assert.deepEqual(shown[0], { title: 'Gemini · Orca · 重构轮询', body: '需要你确认：运行 npm test' })
  // The same card is not announced twice.
  await worker.request('overview.get', {})
  assert.equal(host.callsOf('notifications.show').length, 1)
  assert.equal((host.callsOf('statusBar.update').at(-1) as any).tone, 'warning')
  assert.deepEqual(worker.refusals, [])
  await worker.deactivate()
})

test('local mode reads, sends and marks read by session key', async () => {
  stubClub({
    'agentsrc.status': () => ({ json: { result: status } }),
    'agentsrc.sessions': () => ({ json: { result: sessions(false) } }),
    'agentsrc.messages': () => ({ json: { result: messages } }),
    'agentsrc.send': (p) => ({ json: { result: { role: 'user', local: { clientId: p.client_id, status: 'claimed' } } } }),
    'agentsrc.mark_read': () => ({ json: { result: {} } })
  })
  const worker = await mountWorker(main, { host: localHost() })
  const page = await worker.request('messages.get', { id: KEY })
  assert.ok(page.ok)
  if (!page.ok) return
  assert.deepEqual(page.value.messages.map((m) => [m.id, m.text, m.status]), [['m1', '把轮询改成指数退避', 'sent'], ['m2', '我先跑测试', undefined]])
  assert.deepEqual(rpcs.find((r) => r.method === 'agentsrc.messages')?.params, { session_key: KEY, limit: 40 })
  assert.deepEqual(await worker.request('message.send', { id: KEY, text: '好', clientId: 'cid-1' }), { ok: true, value: { status: 'claimed', duplicate: false } })
  assert.deepEqual(rpcs.find((r) => r.method === 'agentsrc.send')?.params, { session_key: KEY, client_id: 'cid-1', text: '好' })
  assert.deepEqual(await worker.request('session.read', { id: KEY }), { ok: true, value: { ok: true } })
  assert.deepEqual(rpcs.find((r) => r.method === 'agentsrc.mark_read')?.params, { session_key: KEY })
  await worker.deactivate()
})

test('local status lists the browser machines', async () => {
  stubClub({
    'agentsrc.status': () => ({ json: { result: status } }),
    'agentsrc.sessions': () => ({ json: { result: sessions(false) } }),
    'club.browser.machines': () => ({ json: { result: { machines: [{ machine_id: 'orca-local', name: 'Orca', backend: 'orca-browser', online: true, ready: true }] } } })
  })
  const worker = await mountWorker(main, { host: localHost() })
  const res = await worker.request('local.status', { ensure: true })
  assert.deepEqual(res, {
    ok: true,
    value: {
      url: 'http://127.0.0.1:7655',
      space: 'default',
      up: true,
      started: false,
      machines: [{ machineId: 'orca-local', name: 'Orca', backend: 'orca-browser', online: true, ready: true }]
    }
  })
  await worker.deactivate()
})

test('pairing opens the sign-in page in Orca’s browser when the site is not signed in, then pairs', async () => {
  let signedIn = false
  stubClub({
    'agentsrc.status': () => ({ json: { result: status } }),
    'agentsrc.sessions': () => ({ json: { result: sessions(false) } }),
    'club.accounts.add': (p) =>
      signedIn
        ? { json: { result: { accountId: 'acc-new', provider: p.provider, displayName: 'Muse · Orca', status: 'syncing' } } }
        : { status: 502, json: { error: { code: 'provider_error', message: 'not signed in', reason: 'AUTH_FAILED' } } },
    'club.accounts.open_browser': () => ({ json: { result: { opened: true } } })
  })
  const worker = await mountWorker(main, { host: localHost() })
  const first = await worker.request('account.pair', { provider: 'muse', profileId: 'work' })
  assert.deepEqual(first, { ok: true, value: { status: 'sign_in', message: '已在 Orca 浏览器打开登录页，登录后再点一次配对' } })
  const credential = JSON.stringify({ machine_id: 'orca-local', backend: 'orca-browser', profile_id: 'work' })
  assert.deepEqual(rpcs.find((r) => r.method === 'club.accounts.add')?.params, { provider: 'muse', credential, async_sync: true })
  assert.deepEqual(rpcs.find((r) => r.method === 'club.accounts.open_browser')?.params, { provider: 'muse', credential })

  signedIn = true
  const second = await worker.request('account.pair', { provider: 'muse', displayName: 'Muse · Orca' })
  assert.ok(second.ok && second.value.status === 'added')
  assert.deepEqual(rpcs.filter((r) => r.method === 'club.accounts.add').at(-1)?.params, {
    provider: 'muse',
    credential: JSON.stringify({ machine_id: 'orca-local', backend: 'orca-browser' }),
    display_name: 'Muse · Orca',
    async_sync: true
  })

  assert.deepEqual(await worker.request('account.focus', { accountId: 'acc-d' }), { ok: true, value: { opened: true } })
  assert.deepEqual(rpcs.filter((r) => r.method === 'club.accounts.open_browser').at(-1)?.params, { account_id: 'acc-d' })

  const other = await worker.request('account.pair', { provider: 'grok_bot' })
  assert.equal(other.ok, false)
  await worker.deactivate()
})

test('pairing and confirmation cards need local mode', async () => {
  stubClub({})
  const worker = await mountWorker(main, { host: mockHost({ capabilities: CAPS, settings: { hubUrl: 'https://hub.test' }, secrets: { token: 't' } }) })
  for (const res of [
    await worker.request('account.pair', { provider: 'muse' }),
    await worker.request('account.focus', { accountId: 'a' }),
    await worker.request('action.read', { id: 'x' }),
    await worker.request('action.resolve', { id: 'x', decision: 'allow', fingerprint: 'fp' })
  ]) {
    assert.equal(res.ok, false)
    assert.equal(!res.ok && res.code, 'hub_error')
    assert.match(!res.ok ? res.message : '', /仅本机 Orca 浏览器模式支持/)
  }
  assert.equal(rpcs.length, 0)
  await worker.deactivate()
})

test('reads a confirmation card and resolves it with its fingerprint, re-reading on a mismatch', async () => {
  let current = 'fp-1'
  stubClub({
    'agentsrc.status': () => ({ json: { result: status } }),
    'agentsrc.sessions': () => ({ json: { result: sessions(true) } }),
    'club.actions.read': () => ({
      json: {
        result: {
          action: {
            session_key: KEY,
            session_title: '重构轮询',
            provider: 'gemini_tasks',
            kind: 'command',
            title: 'Run command?',
            command: 'npm test',
            summary: '运行 npm test',
            allow_label: 'Run',
            deny_label: 'Cancel',
            card_fingerprint: current,
            safe_eligible: true,
            safe_reason: 'read-only test command'
          }
        }
      }
    }),
    'club.actions.resolve': (p) =>
      p.card_fingerprint === current
        ? { json: { result: { resolved: true, decision: p.decision, cardFingerprint: current, settled: true } } }
        : { status: 409, json: { error: { code: 'conflict', message: 'card changed', reason: 'FINGERPRINT_MISMATCH' } } }
  })
  const worker = await mountWorker(main, { host: localHost() })
  const read = await worker.request('action.read', { id: KEY })
  assert.ok(read.ok && read.value.action)
  if (!read.ok || !read.value.action) return
  assert.equal(read.value.action.fingerprint, 'fp-1')
  assert.equal(read.value.action.command, 'npm test')
  assert.equal(read.value.action.allowLabel, 'Run')
  assert.equal(read.value.action.safeEligible, true)
  assert.deepEqual(rpcs.find((r) => r.method === 'club.actions.read')?.params, { session_key: KEY })

  current = 'fp-2'
  const stale = await worker.request('action.resolve', { id: KEY, decision: 'allow', fingerprint: 'fp-1' })
  assert.deepEqual(stale, { ok: true, value: { resolved: false, decision: 'allow', fingerprint: 'fp-1', settled: false, mismatch: true } })
  const again = await worker.request('action.read', { id: KEY })
  assert.ok(again.ok && again.value.action?.fingerprint === 'fp-2')
  const done = await worker.request('action.resolve', { id: KEY, decision: 'deny', fingerprint: 'fp-2' })
  assert.deepEqual(done, { ok: true, value: { resolved: true, decision: 'deny', fingerprint: 'fp-2', settled: true } })
  assert.deepEqual(rpcs.filter((r) => r.method === 'club.actions.resolve').at(-1)?.params, { session_key: KEY, decision: 'deny', card_fingerprint: 'fp-2' })
  await worker.deactivate()
})

test('hands a conversation to a coding agent in the focused workspace', async () => {
  stubClub({
    'agentsrc.status': () => ({ json: { result: status } }),
    'agentsrc.sessions': () => ({ json: { result: sessions(true) } }),
    'agentsrc.messages': () => ({ json: { result: messages } })
  })
  const host = localHost({
    settings: { handoffAgent: 'codex' },
    results: {
      'workspace.readContext': { branch: 'feat/retry', displayName: 'retry', terminals: [] },
      'workspace.list': {
        workspaces: [
          { id: 'ws-main', kind: 'worktree', name: 'main', path: '/r', branch: 'main', hostId: null },
          { id: 'ws-retry', kind: 'worktree', name: 'retry', path: '/r-retry', branch: 'feat/retry', hostId: null }
        ],
        truncated: false
      },
      'agent.launch': { terminalId: 'term-7' }
    }
  })
  const worker = await mountWorker(main, { host })
  await worker.request('overview.get', {})
  const res = await worker.request('handoff.agent', { id: KEY })
  assert.deepEqual(res, { ok: true, value: { terminalId: 'term-7', workspaceId: 'ws-retry', agent: 'codex' } })
  const launch = host.callsOf('agent.launch')[0] as any
  assert.equal(launch.workspaceId, 'ws-retry')
  assert.equal(launch.agent, 'codex')
  assert.match(launch.prompt, /重构轮询/)
  assert.match(launch.prompt, /等待确认：运行 npm test/)
  assert.match(launch.prompt, /\[我\] 把轮询改成指数退避/)
  assert.match(launch.prompt, /\[Gemini · Orca\] 我先跑测试/)
  assert.deepEqual(worker.refusals, [])
  await worker.deactivate()
})

test('switching mode starts the baselines over and checks the local server', async () => {
  stubClub({
    'agentsrc.status': () => ({ json: { result: status } }),
    'agentsrc.sessions': () => ({ json: { result: sessions(false, 2) } }),
    'club.browser.machines': () => ({ json: { result: { machines: [] } } })
  })
  const host = mockHost({ capabilities: CAPS, settings: { pollSeconds: 600 } })
  const worker = await mountWorker(main, { host })
  assert.deepEqual(await worker.request('mode.get'), { mode: 'hub' })
  const res = await worker.request('mode.set', { mode: 'local' })
  assert.ok(res.ok && res.value.mode === 'local' && res.value.local?.up === true)
  assert.equal(host.data().settings.mode, 'local')
  assert.deepEqual(await worker.request('mode.get'), { mode: 'local' })
  // Unread already waiting in the new mode is recorded, not announced.
  assert.equal(host.callsOf('notifications.show').length, 0)
  assert.ok(worker.posts.some((p) => p.event === 'overview.changed'))
  await worker.deactivate()
})
