// Ensemble's worker: the only part with network. It answers the panel and checks on a timer so a reply raises a
// notification and the status bar count even with the panel closed (a worker with status bar items runs for as long
// as the plugin is enabled). Two modes, set by the `mode` setting:
//   hub   — a Persona hub: the hub URL in settings, the device token in secrets. With nothing configured it makes no
//           request and sets no timer.
//   local — this computer's club server (`personal-agent-club serve -web` on loopback) driving web agents in Orca's
//           own browser: no token; the worker starts the server when it is not up.
import type { OrcaWorkerApi } from 'orca/worker'
import { clip, fail, fetchMessages, fetchOverview, HubError, markRead, normalizeHubUrl, sendMessage, type HubConfig } from './hub'
import {
  addOrcaAccount,
  DEFAULT_LOCAL_URL,
  DEFAULT_SPACE,
  ensureLocalServer,
  fetchLocalMessages,
  fetchLocalOverview,
  fetchMachines,
  focusAccount,
  isSignInError,
  markLocalRead,
  normalizeLocalUrl,
  openSignIn,
  PAIRABLE_PROVIDERS,
  probe,
  readAction,
  resolveAction,
  sendLocalMessage,
  type LocalConfig
} from './local'
import type { LocalStatus, Message, Mode, Overview, Result } from './protocol'

const TOKEN = 'token'
/** Last unread count per session id; absent until the first check, which only records. */
const UNREAD = 'unread'
/** The open confirmation card (fingerprint or summary) per waiting session id; absent until the first check. */
const WAITING = 'waiting'

const LOCAL_ONLY = '仅本机 Orca 浏览器模式支持'
const SIGN_IN_HINT = '已在 Orca 浏览器打开登录页，登录后再点一次配对'
/** How many of the newest messages a coding agent handoff carries, and how much of each. */
const HANDOFF_MESSAGES = 10
const HANDOFF_MESSAGE_CHARS = 1_500
const HANDOFF_PROMPT_CHARS = 12_000

let timer: ReturnType<typeof setTimeout> | undefined
let stopped = false
/** The last overview a check read, for session titles. */
let lastOverview: Overview | null = null

type Backend = {
  overview(now: number): Promise<Overview>
  messages(id: string): Promise<{ messages: Message[]; hasMore: boolean }>
  send(id: string, text: string, clientId: string): Promise<{ status: string; duplicate: boolean }>
  markRead(id: string): Promise<void>
}

async function readMode(orca: OrcaWorkerApi): Promise<Mode> {
  return (await orca.settings.get('mode')) === 'local' ? 'local' : 'hub'
}

async function readConfig(orca: OrcaWorkerApi): Promise<HubConfig | null> {
  const hubUrl = normalizeHubUrl(String((await orca.settings.get('hubUrl')) ?? ''))
  const token = await orca.secrets.get(TOKEN)
  return hubUrl && token ? { hubUrl, token } : null
}

async function needConfig(orca: OrcaWorkerApi): Promise<HubConfig> {
  const cfg = await readConfig(orca)
  if (!cfg) throw new HubError('not_configured', '还没连接 Persona hub')
  return cfg
}

async function str(orca: OrcaWorkerApi, key: string, fallback: string): Promise<string> {
  const v = await orca.settings.get(key)
  return typeof v === 'string' && v.trim() ? v.trim() : fallback
}

async function readLocal(orca: OrcaWorkerApi): Promise<LocalConfig | null> {
  const url = normalizeLocalUrl(await str(orca, 'localUrl', DEFAULT_LOCAL_URL))
  return url ? { url, space: await str(orca, 'localSpace', DEFAULT_SPACE) } : null
}

async function needLocal(orca: OrcaWorkerApi): Promise<LocalConfig> {
  const lc = await readLocal(orca)
  if (!lc) throw new HubError('not_configured', '本机服务地址只能是 http://127.0.0.1、localhost 或 [::1]')
  return lc
}

/** Starts the club server when it is not up; the URL is loopback-only (checked again in ensureLocalServer). */
async function ensureServer(orca: OrcaWorkerApi): Promise<{ url: string; started: boolean }> {
  return ensureLocalServer({
    url: await str(orca, 'localUrl', DEFAULT_LOCAL_URL),
    clubBinary: await str(orca, 'clubBinary', 'personal-agent-club'),
    orcaUserDataPath: await str(orca, 'orcaUserDataPath', '')
  })
}

async function configured(orca: OrcaWorkerApi): Promise<boolean> {
  return (await readMode(orca)) === 'local' ? !!(await readLocal(orca)) : !!(await readConfig(orca))
}

async function backend(orca: OrcaWorkerApi): Promise<Backend> {
  if ((await readMode(orca)) === 'local') {
    const lc = await needLocal(orca)
    return {
      overview: (now) => fetchLocalOverview(lc, now),
      messages: (id) => fetchLocalMessages(lc, id),
      send: (id, text, clientId) => sendLocalMessage(lc, id, text, clientId),
      markRead: (id) => markLocalRead(lc, id)
    }
  }
  const cfg = await needConfig(orca)
  return {
    overview: (now) => fetchOverview(cfg, now),
    messages: (id) => fetchMessages(cfg, id),
    send: (id, text, clientId) => sendMessage(cfg, id, text, clientId),
    markRead: (id) => markRead(cfg, id)
  }
}

/** Throws unless the plugin is in local mode: pairing and confirmation cards need club's Orca browser. */
async function needLocalMode(orca: OrcaWorkerApi): Promise<LocalConfig> {
  if ((await readMode(orca)) !== 'local') throw new HubError('hub_error', `Persona Hub 模式不支持这个操作，${LOCAL_ONLY}`)
  return needLocal(orca)
}

function statusBar(orca: OrcaWorkerApi, fields: { text?: string; tone?: 'neutral' | 'accent' | 'warning'; tooltip?: string }): void {
  orca.host.call('statusBar.update', { id: 'unread', ...fields }).catch(() => {})
}

function notify(orca: OrcaWorkerApi, title: string, body: string): void {
  void orca.host.call('notifications.show', { title, body }).catch(() => {})
}

async function noteUnread(orca: OrcaWorkerApi, ov: Overview): Promise<void> {
  const before = (await orca.storage.get(UNREAD)) as Record<string, number> | null
  const waitingBefore = (await orca.storage.get(WAITING)) as Record<string, string> | null
  const now: Record<string, number> = {}
  const waitingNow: Record<string, string> = {}
  for (const s of ov.sessions) {
    now[s.id] = s.unreadCount
    if (s.status === 'waiting' && s.pendingActionSummary) waitingNow[s.id] = s.pendingActionFingerprint || s.pendingActionSummary
  }
  await orca.storage.set(UNREAD, now)
  await orca.storage.set(WAITING, waitingNow)
  const names = new Map(ov.accounts.map((a) => [a.accountId, a.displayName]))
  const doNotify = (await orca.settings.get('notify')) !== false
  if (before && doNotify) {
    for (const s of ov.sessions) {
      const added = s.unreadCount - (before[s.id] ?? 0)
      if (added <= 0) continue
      const who = names.get(s.accountId) ?? s.provider
      notify(orca, `${who} · ${s.title}`, `${added} 条新回复`)
    }
  }
  // A session that newly waits on a confirmation card (or shows a different card) is announced once.
  if (waitingBefore && doNotify) {
    for (const s of ov.sessions) {
      const card = waitingNow[s.id]
      if (!card || waitingBefore[s.id] === card) continue
      const who = names.get(s.accountId) ?? s.provider
      notify(orca, `${who} · ${s.title}`, `需要你确认：${s.pendingActionSummary}`)
    }
  }
  const total = ov.sessions.reduce((n, s) => n + s.unreadCount, 0)
  const waiting = Object.keys(waitingNow).length
  const tips = [total ? `${total} 条未读回复` : '没有未读回复', ...(waiting ? [`${waiting} 个会话需要你确认`] : [])]
  statusBar(orca, {
    text: total ? `Ensemble ${total}` : 'Ensemble',
    tone: waiting ? 'warning' : total ? 'accent' : 'neutral',
    tooltip: `Ensemble：${tips.join('，')}`
  })
}

async function check(orca: OrcaWorkerApi, ensure = false): Promise<Result<Overview>> {
  const mode = await readMode(orca)
  if (!(await configured(orca))) {
    const tooltip = mode === 'local' ? 'Ensemble：本机服务地址无效，在设置里改一下' : 'Ensemble：在面板里连接 Persona hub'
    statusBar(orca, { text: 'Ensemble', tone: 'neutral', tooltip })
    return mode === 'local'
      ? { ok: false as const, code: 'not_configured' as const, message: '本机服务地址只能是 http://127.0.0.1、localhost 或 [::1]' }
      : { ok: false as const, code: 'not_configured' as const, message: '还没连接 Persona hub' }
  }
  try {
    if (mode === 'local' && ensure) await ensureServer(orca)
    const ov = await (await backend(orca)).overview(Date.now())
    lastOverview = ov
    await noteUnread(orca, ov)
    orca.panels.post('overview.changed', ov)
    return { ok: true as const, value: ov }
  } catch (err) {
    const res = fail<Overview>(err)
    if (!res.ok) statusBar(orca, { text: 'Ensemble !', tone: 'warning', tooltip: `Ensemble：${res.message}` })
    return res
  }
}

async function schedule(orca: OrcaWorkerApi): Promise<void> {
  if (timer) clearTimeout(timer)
  timer = undefined
  if (stopped || !(await configured(orca))) return
  const secs = Math.max(10, Number(await orca.settings.get('pollSeconds')) || 30)
  timer = setTimeout(async () => {
    timer = undefined
    await check(orca)
    await schedule(orca)
  }, secs * 1000)
}

async function localStatus(orca: OrcaWorkerApi, ensure: boolean): Promise<LocalStatus> {
  const lc = await needLocal(orca)
  let started = false
  let up: boolean
  let problem: string | undefined
  if (ensure) {
    try {
      started = (await ensureServer(orca)).started
      up = true
    } catch (err) {
      up = false
      problem = String((err as Error)?.message ?? err)
    }
  } else up = await probe(lc.url)
  let machines: LocalStatus['machines'] = []
  if (up) {
    try {
      machines = await fetchMachines(lc)
    } catch (err) {
      problem = String((err as Error)?.message ?? err)
    }
  } else if (!problem) problem = `${lc.url} 没有应答`
  return { url: lc.url, space: lc.space, up, started, machines, ...(problem ? { problem } : {}) }
}

/** A prompt that hands a conversation to a coding agent: its title, any open card and its newest messages. */
export function handoffPrompt(title: string, who: string, messages: Message[], pending?: string): string {
  const lines = [
    `下面是 Ensemble 里「${title}」（${who}）这个会话最近的内容。请接手：理解它在做什么，在当前工作区里继续完成。`,
    ...(pending ? [`它正等待确认：${pending}`] : []),
    ''
  ]
  for (const m of messages.slice(-HANDOFF_MESSAGES)) {
    const role = m.role === 'user' ? '我' : m.role === 'assistant' ? who : m.role
    lines.push(`[${role}] ${clip(m.text || '（空）', HANDOFF_MESSAGE_CHARS)}`, '')
  }
  return clip(lines.join('\n').trim(), HANDOFF_PROMPT_CHARS)
}

/** The focused workspace's id: workspace.list gives ids, readContext names the focused one. */
async function focusedWorkspaceId(orca: OrcaWorkerApi): Promise<string> {
  const ctx = await orca.host.call('workspace.readContext', {}).catch(() => null)
  const { workspaces } = await orca.host.call('workspace.list', {})
  if (!workspaces.length) throw new HubError('hub_error', 'Orca 里还没有工作区，先打开一个')
  const hit =
    (ctx && workspaces.find((w) => !!ctx.branch && w.branch === ctx.branch && w.name === ctx.displayName)) ||
    (ctx && workspaces.find((w) => !!ctx.branch && w.branch === ctx.branch)) ||
    (ctx && workspaces.find((w) => w.name === ctx.displayName))
  return (hit ?? workspaces[0]).id
}

function hostFail<T>(err: unknown): Result<T> {
  if (err instanceof HubError) return fail(err)
  const code = (err as any)?.code
  return { ok: false as const, code: 'hub_error' as const, message: `Orca 拒绝了：${(err as Error)?.message ?? err}${code ? `（${code}）` : ''}` }
}

export default function activate(orca: OrcaWorkerApi): void {
  stopped = false
  lastOverview = null

  orca.panels.handle('config.get', async () => ({
    hubUrl: String((await orca.settings.get('hubUrl')) ?? ''),
    hasToken: !!(await orca.secrets.get(TOKEN)),
    mode: await readMode(orca)
  }))

  orca.panels.handle('config.save', async ({ hubUrl, token }) => {
    const url = normalizeHubUrl(hubUrl)
    if (!url) return { ok: false as const, code: 'not_configured' as const, message: 'hub 地址要以 https:// 或 http:// 开头' }
    const tok = token?.trim() || (await orca.secrets.get(TOKEN))
    if (!tok) return { ok: false as const, code: 'not_configured' as const, message: '请填入设备凭据' }
    try {
      // Checked before anything is stored, so a typo never replaces a working setup.
      const ov = await fetchOverview({ hubUrl: url, token: tok }, Date.now())
      await orca.settings.set('hubUrl', url)
      if (token?.trim()) await orca.secrets.set(TOKEN, tok)
      await orca.storage.delete(UNREAD)
      await orca.storage.delete(WAITING)
      lastOverview = ov
      await noteUnread(orca, ov)
      orca.panels.post('overview.changed', ov)
      await schedule(orca)
      return { ok: true as const, value: { accounts: ov.accounts.length } }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('config.clear', async () => {
    await orca.secrets.delete(TOKEN)
    await orca.storage.delete(UNREAD)
    await orca.storage.delete(WAITING)
    await schedule(orca)
    statusBar(orca, { text: 'Ensemble', tone: 'neutral', tooltip: 'Ensemble：在面板里连接 Persona hub' })
    return { ok: true as const }
  })

  orca.panels.handle('overview.get', async (input) => check(orca, !!input?.refresh))

  orca.panels.handle('messages.get', async ({ id }) => {
    try {
      return { ok: true as const, value: await (await backend(orca)).messages(id) }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('message.send', async ({ id, text, clientId }) => {
    if (!text.trim()) return { ok: false as const, code: 'hub_error' as const, message: '消息是空的' }
    try {
      return { ok: true as const, value: await (await backend(orca)).send(id, text, clientId) }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('session.read', async ({ id }) => {
    try {
      await (await backend(orca)).markRead(id)
      // The count drops at once instead of at the next check.
      const seen = ((await orca.storage.get(UNREAD)) as Record<string, number> | null) ?? null
      if (seen) await orca.storage.set(UNREAD, { ...seen, [id]: 0 })
      return { ok: true as const, value: { ok: true as const } }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('mode.get', async () => ({ mode: await readMode(orca) }))

  orca.panels.handle('mode.set', async ({ mode }) => {
    if (mode !== 'hub' && mode !== 'local') return { ok: false as const, code: 'hub_error' as const, message: `未知模式：${mode}` }
    try {
      if ((await readMode(orca)) !== mode) {
        await orca.settings.set('mode', mode)
        // Session ids differ between modes: start the unread and card baselines over.
        await orca.storage.delete(UNREAD)
        await orca.storage.delete(WAITING)
        lastOverview = null
      }
      const local = mode === 'local' ? await localStatus(orca, true) : undefined
      if (mode === 'hub' || local?.up) await check(orca)
      await schedule(orca)
      return { ok: true as const, value: { mode, ...(local ? { local } : {}) } }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('local.status', async (input) => {
    const ensure = !!input?.ensure
    try {
      return { ok: true as const, value: await localStatus(orca, ensure) }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('account.pair', async ({ provider, profileId, displayName }) => {
    try {
      const lc = await needLocalMode(orca)
      if (!PAIRABLE_PROVIDERS.some((p) => p.id === provider)) {
        return { ok: false as const, code: 'hub_error' as const, message: `不能在 Orca 浏览器里配对 ${provider}` }
      }
      try {
        const account = await addOrcaAccount(lc, provider, profileId, displayName)
        void check(orca)
        return { ok: true as const, value: { status: 'added' as const, account } }
      } catch (err) {
        if (!isSignInError(err)) throw err
        // Nobody is signed in to the site in that profile yet: open its sign-in page in Orca's browser.
        await openSignIn(lc, provider, profileId)
        return { ok: true as const, value: { status: 'sign_in' as const, message: SIGN_IN_HINT } }
      }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('account.focus', async ({ accountId }) => {
    try {
      return { ok: true as const, value: { opened: await focusAccount(await needLocalMode(orca), accountId) } }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('action.read', async ({ id }) => {
    try {
      return { ok: true as const, value: { action: await readAction(await needLocalMode(orca), id) } }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('action.resolve', async ({ id, decision, fingerprint }) => {
    if (decision !== 'allow' && decision !== 'deny') return { ok: false as const, code: 'hub_error' as const, message: `未知决定：${decision}` }
    if (!fingerprint) return { ok: false as const, code: 'hub_error' as const, message: '缺少确认卡片的指纹，请重新读取卡片' }
    try {
      const res = await resolveAction(await needLocalMode(orca), id, decision, fingerprint)
      if (res.resolved) void check(orca)
      return { ok: true as const, value: res }
    } catch (err) {
      return fail(err)
    }
  })

  orca.panels.handle('handoff.agent', async ({ id }) => {
    let prompt: string
    try {
      const page = await (await backend(orca)).messages(id)
      const s = lastOverview?.sessions.find((x) => x.id === id)
      const who = (s && lastOverview?.accounts.find((a) => a.accountId === s.accountId)?.displayName) || s?.provider || 'Agent'
      prompt = handoffPrompt(s?.title ?? id, who, page.messages, s?.status === 'waiting' ? s.pendingActionSummary : undefined)
    } catch (err) {
      return fail(err)
    }
    try {
      const workspaceId = await focusedWorkspaceId(orca)
      const agent = await str(orca, 'handoffAgent', 'claude')
      const { terminalId } = await orca.host.call('agent.launch', { workspaceId, agent, prompt })
      return { ok: true as const, value: { terminalId, workspaceId, agent } }
    } catch (err) {
      return hostFail(err)
    }
  })

  orca.commands.register('ensemble.refresh', async () => {
    const res = await check(orca, true)
    if (!res.ok) return res.message
    const unread = res.value.sessions.reduce((n, s) => n + s.unreadCount, 0)
    return `${res.value.accounts.length} 个账号，${unread} 条未读`
  })

  orca.settings.onDidChange(({ key }) => {
    if (key === 'mode') {
      // Also when the person switches it in Settings: session ids differ between modes.
      void (async () => {
        lastOverview = null
        await orca.storage.delete(UNREAD)
        await orca.storage.delete(WAITING)
        await check(orca, true)
        await schedule(orca)
      })()
    } else if (key === 'hubUrl' || key === 'pollSeconds' || key === 'localUrl' || key === 'localSpace') void schedule(orca)
  })

  // First check now (records the unread baseline), then on the timer. In local mode it starts the club server.
  void configured(orca).then(async (ok) => {
    if (!ok || stopped) return
    await check(orca, (await readMode(orca)) === 'local')
    await schedule(orca)
  })
}

export function deactivate(): void {
  stopped = true
  if (timer) clearTimeout(timer)
  timer = undefined
}
