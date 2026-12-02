// Local mode: this computer's club server (`personal-agent-club serve -listen 127.0.0.1:7655 -web`) driving web
// agents in Orca's own browser. It answers club's protocol on POST /v1/spaces/{space}/rpc, tokenless on loopback
// when a request carries `X-Ensemble-Web: 1`. Only the worker imports this: panels have no network.
import { spawn as nodeSpawn } from 'node:child_process'
import { homedir } from 'node:os'
import { posix, win32 } from 'node:path'
import { clip, HubError, messageText, sessionExtras } from './hub'
import type { Account, ActionResolution, HubErrorCode, Machine, Message, Overview, PendingAction, Session } from './protocol'

export const DEFAULT_LOCAL_URL = 'http://127.0.0.1:7655'
export const DEFAULT_SPACE = 'default'
/** The machine id club gives the Orca browser it drives in this computer. */
export const ORCA_MACHINE_ID = 'orca-local'

/** Providers that pair as an Orca browser account, with the name the panel shows. */
export const PAIRABLE_PROVIDERS: readonly { id: string; name: string }[] = [
  { id: 'gemini_tasks', name: 'Gemini' },
  { id: 'muse', name: 'Muse' },
  { id: 'claude_duet', name: 'Claude Duet' },
  { id: 'dots', name: 'Dots' }
]

export type LocalConfig = { url: string; space: string }

const RPC_TIMEOUT_MS = 30_000
const PROBE_TIMEOUT_MS = 2_000
const START_WAIT_MS = 8_000
const START_POLL_MS = 250

/** A failed club RPC; `reason` is club's machine-readable reason (FINGERPRINT_MISMATCH, AUTH_FAILED…). */
export class LocalRpcError extends HubError {
  constructor(
    code: HubErrorCode,
    message: string,
    readonly status: number,
    readonly rpcCode?: string,
    readonly reason?: string
  ) {
    super(code, message)
  }
}

const LOOPBACK = new Set(['127.0.0.1', 'localhost', '[::1]'])

/** The club server's base URL when it is plain http on a loopback address, else null. */
export function normalizeLocalUrl(raw: string): string | null {
  const s = String(raw ?? '').trim()
  if (!s) return null
  try {
    const u = new URL(s)
    if (u.protocol !== 'http:' || !LOOPBACK.has(u.hostname) || u.username || u.password) return null
    return u.origin
  } catch {
    return null
  }
}

/** `host:port` for `serve -listen`, from a normalized local URL. */
export function listenAddress(url: string): string {
  const u = new URL(url)
  return `${u.hostname}:${u.port || '80'}`
}

/** Where Orca keeps its user data, which club reads to drive Orca's browser. */
export function defaultOrcaUserDataPath(platform: string, env: Record<string, string | undefined>, home: string): string {
  if (env.ORCA_USER_DATA_PATH) return env.ORCA_USER_DATA_PATH
  if (platform === 'darwin') return posix.join(home, 'Library', 'Application Support', 'orca')
  if (platform === 'win32') return win32.join(env.APPDATA || win32.join(home, 'AppData', 'Roaming'), 'orca')
  return posix.join(env.XDG_CONFIG_HOME || posix.join(home, '.config'), 'orca')
}

type FetchFn = typeof fetch
type SpawnFn = (command: string, args: string[], options: any) => { unref(): void; on(event: string, cb: (...args: any[]) => void): unknown }

export type LocalDeps = {
  spawn: SpawnFn
  fetch: FetchFn
  sleep: (ms: number) => Promise<void>
  env: Record<string, string | undefined>
  platform: string
  home: string
}

/** Node's own, read when called so tests that swap `globalThis.fetch` are heard. */
export function defaultDeps(): LocalDeps {
  const proc = (globalThis as any).process
  return {
    spawn: nodeSpawn as unknown as SpawnFn,
    fetch: (...args: Parameters<FetchFn>) => globalThis.fetch(...args),
    sleep: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
    env: proc?.env ?? {},
    platform: proc?.platform ?? 'linux',
    home: homedir()
  }
}

/** True when a club server answers `ok` on /health. */
export async function probe(url: string, deps: Pick<LocalDeps, 'fetch'> = defaultDeps()): Promise<boolean> {
  try {
    const res = await deps.fetch(`${url}/health`, { signal: AbortSignal.timeout(PROBE_TIMEOUT_MS) })
    if (!res.ok) return false
    return (await res.text()).startsWith('ok')
  } catch {
    return false
  }
}

export type EnsureOptions = {
  url: string
  clubBinary: string
  /** Empty: the platform default (or the environment's ORCA_USER_DATA_PATH). */
  orcaUserDataPath: string
}

/**
 * Starts `<clubBinary> serve -listen <host:port> -web` in the background when no club server answers at `url`, and
 * waits for it. Never starts anything for a URL that is not loopback.
 */
export async function ensureLocalServer(opts: EnsureOptions, deps: LocalDeps = defaultDeps()): Promise<{ url: string; started: boolean }> {
  const url = normalizeLocalUrl(opts.url)
  if (!url) throw new HubError('not_configured', `本机服务地址只能是 http://127.0.0.1、localhost 或 [::1]：${opts.url}`)
  if (await probe(url, deps)) return { url, started: false }
  const binary = opts.clubBinary.trim() || 'personal-agent-club'
  const env = {
    ...deps.env,
    ORCA_USER_DATA_PATH: opts.orcaUserDataPath.trim() || defaultOrcaUserDataPath(deps.platform, deps.env, deps.home),
    PERSONAL_AGENT_CLUB_ORCA_BROWSER: '1'
  }
  let spawnError: string | undefined
  try {
    const child = deps.spawn(binary, ['serve', '-listen', listenAddress(url), '-web'], { detached: true, stdio: 'ignore', env })
    // Without a listener a missing binary (ENOENT) would take the worker down.
    child.on('error', (err: Error) => {
      spawnError = err?.message ?? String(err)
    })
    child.unref()
  } catch (err) {
    spawnError = (err as Error)?.message ?? String(err)
  }
  for (let waited = 0; waited < START_WAIT_MS && !spawnError; waited += START_POLL_MS) {
    await deps.sleep(START_POLL_MS)
    if (await probe(url, deps)) return { url, started: true }
  }
  throw new HubError(
    'unreachable',
    spawnError ? `启动 ${binary} 失败：${spawnError}` : `已启动 ${binary}，但 ${url} 在 ${START_WAIT_MS / 1000} 秒内没有应答`
  )
}

/** One club call. Throws LocalRpcError (a HubError, so `fail()` reads it). */
export async function clubRpc(url: string, space: string, method: string, params: unknown = {}): Promise<any> {
  let res: Response
  try {
    res = await fetch(`${url}/v1/spaces/${encodeURIComponent(space)}/rpc`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json', 'X-Ensemble-Web': '1' },
      body: JSON.stringify({ method, params: params ?? {} }),
      signal: AbortSignal.timeout(RPC_TIMEOUT_MS)
    })
  } catch (err) {
    throw new LocalRpcError('unreachable', `连不上本机 club 服务 ${url}：${(err as Error)?.message ?? err}`, 0)
  }
  const text = await res.text()
  let data: any = null
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    // not JSON
  }
  const e = data?.error
  if (res.ok && !e) return data?.result ?? null
  const message = String((e && (e.message || e.code)) || `HTTP ${res.status}`)
  const rpcCode = e?.code ? String(e.code) : undefined
  const reason = e?.reason ? String(e.reason) : undefined
  const code: HubErrorCode =
    res.status === 401 ? 'unauthorized' : res.status === 403 ? 'forbidden' : res.status === 404 ? 'not_found' : 'hub_error'
  const shown =
    code === 'forbidden' ? `本机 club 服务拒绝了请求（需要 -web 并监听在 loopback 上）：${message}` : code === 'unauthorized' ? `本机 club 服务要求凭据：${message}` : message
  throw new LocalRpcError(code, shown, res.status, rpcCode, reason)
}

const call = (lc: LocalConfig, method: string, params: unknown = {}) => clubRpc(lc.url, lc.space, method, params)

export async function fetchLocalOverview(lc: LocalConfig, now: number): Promise<Overview> {
  const [status, list] = await Promise.all([call(lc, 'agentsrc.status'), call(lc, 'agentsrc.sessions')])
  const accounts: Account[] = []
  for (const a of status?.accounts ?? []) {
    if (!a?.accountId || a.status === 'removed') continue
    accounts.push({
      accountId: String(a.accountId),
      provider: String(a.provider ?? ''),
      displayName: String(a.displayName || a.provider || a.accountId),
      status: String(a.status ?? ''),
      ...(a.lastError ? { lastError: String(a.lastError) } : {})
    })
  }
  const sessions: Session[] = (list?.sessions ?? [])
    .filter((s: any) => s?.sessionKey)
    .map((s: any) => ({
      id: String(s.sessionKey),
      accountId: String(s.accountId ?? ''),
      provider: String(s.provider ?? ''),
      title: String(s.title || '未命名会话'),
      kind: String(s.kind ?? ''),
      canSend: !!s.canSend,
      unreadCount: Number(s.unreadCount) || 0,
      rankTimeMs: Number(s.rankTimeMs) || 0,
      ...sessionExtras(s)
    }))
    .sort((a: Session, b: Session) => b.rankTimeMs - a.rankTimeMs)
  return { accounts, sessions, fetchedAt: now }
}

export async function fetchLocalMessages(lc: LocalConfig, id: string, limit = 40): Promise<{ messages: Message[]; hasMore: boolean }> {
  const page = await call(lc, 'agentsrc.messages', { session_key: id, limit })
  const messages: Message[] = (page?.messages ?? [])
    .map((m: any) => ({
      id: String(m.externalId || m.local?.clientId || `${m.position}`),
      role: String(m.role ?? ''),
      text: messageText(m.blocks),
      at: Number(m.createTimeMs) || 0,
      pos: Number(m.position) || 0,
      ...(m.local?.status ? { status: String(m.local.status) } : {})
    }))
    .sort((a: any, b: any) => a.pos - b.pos || a.at - b.at)
    .map(({ pos: _pos, ...m }: any) => m)
  return { messages, hasMore: !!page?.hasMore }
}

export async function sendLocalMessage(lc: LocalConfig, id: string, text: string, clientId: string): Promise<{ status: string; duplicate: boolean }> {
  const res = await call(lc, 'agentsrc.send', { session_key: id, client_id: clientId, text })
  return { status: String(res?.local?.status ?? 'pending'), duplicate: false }
}

export async function markLocalRead(lc: LocalConfig, id: string): Promise<void> {
  await call(lc, 'agentsrc.mark_read', { session_key: id })
}

export async function fetchMachines(lc: LocalConfig): Promise<Machine[]> {
  const res = await call(lc, 'club.browser.machines')
  return (res?.machines ?? [])
    .filter((m: any) => m?.machine_id)
    .map((m: any) => ({
      machineId: String(m.machine_id),
      name: String(m.name || m.machine_id),
      backend: String(m.backend ?? ''),
      online: !!m.online,
      ready: !!m.ready
    }))
}

/** The credential of an account driven in this computer's Orca browser; `profileId` picks an isolated profile. */
export function orcaCredential(profileId?: string): string {
  const p = profileId?.trim()
  return JSON.stringify({ machine_id: ORCA_MACHINE_ID, backend: 'orca-browser', ...(p ? { profile_id: p } : {}) })
}

/** True when club refused to add an account because nobody is signed in to the site yet. */
export function isSignInError(err: unknown): boolean {
  if (!(err instanceof HubError)) return false
  const e = err as LocalRpcError
  return e.reason === 'AUTH_FAILED' || e.rpcCode === 'AUTH_FAILED' || /AUTH_FAILED/.test(e.message)
}

export async function addOrcaAccount(lc: LocalConfig, provider: string, profileId?: string, displayName?: string): Promise<Account> {
  const a = await call(lc, 'club.accounts.add', {
    provider,
    credential: orcaCredential(profileId),
    ...(displayName?.trim() ? { display_name: displayName.trim() } : {}),
    async_sync: true
  })
  return {
    accountId: String(a?.accountId ?? a?.account_id ?? ''),
    provider: String(a?.provider ?? provider),
    displayName: String(a?.displayName || a?.display_name || displayName || provider),
    status: String(a?.status ?? ''),
    ...(a?.lastError ? { lastError: String(a.lastError) } : {})
  }
}

/** Opens the provider's sign-in page in a new Orca browser tab, before pairing. */
export async function openSignIn(lc: LocalConfig, provider: string, profileId?: string): Promise<boolean> {
  const res = await call(lc, 'club.accounts.open_browser', { provider, credential: orcaCredential(profileId) })
  return res?.opened !== false
}

/** Brings a paired account's Orca browser tab forward, for 2FA or a human check. */
export async function focusAccount(lc: LocalConfig, accountId: string): Promise<boolean> {
  const res = await call(lc, 'club.accounts.open_browser', { account_id: accountId })
  return res?.opened !== false
}

export async function readAction(lc: LocalConfig, id: string): Promise<PendingAction | null> {
  const res = await call(lc, 'club.actions.read', { session_key: id })
  const a = res?.action
  if (!a) return null
  const opt = (k: string, v: unknown) => (v ? { [k]: clip(String(v), 4_000) } : {})
  return {
    sessionKey: String(a.session_key ?? id),
    sessionTitle: String(a.session_title ?? ''),
    provider: String(a.provider ?? ''),
    kind: String(a.kind ?? ''),
    ...opt('title', a.title),
    ...opt('command', a.command),
    ...opt('prompt', a.prompt),
    summary: clip(String(a.summary ?? ''), 4_000),
    ...opt('allowLabel', a.allow_label),
    ...opt('denyLabel', a.deny_label),
    fingerprint: String(a.card_fingerprint ?? ''),
    safeEligible: !!a.safe_eligible,
    safeReason: String(a.safe_reason ?? '')
  } as PendingAction
}

/** Clicks Allow or Deny on the card read with `fingerprint`; a card that changed since answers `mismatch`. */
export async function resolveAction(lc: LocalConfig, id: string, decision: 'allow' | 'deny', fingerprint: string): Promise<ActionResolution> {
  try {
    const r = await call(lc, 'club.actions.resolve', { session_key: id, decision, card_fingerprint: fingerprint })
    return {
      resolved: !!r?.resolved,
      decision: String(r?.decision ?? decision),
      fingerprint: String(r?.cardFingerprint ?? fingerprint),
      ...(r?.currentFingerprint ? { currentFingerprint: String(r.currentFingerprint) } : {}),
      settled: !!r?.settled
    }
  } catch (err) {
    const e = err as LocalRpcError
    if (err instanceof LocalRpcError && (e.reason === 'FINGERPRINT_MISMATCH' || e.rpcCode === 'FINGERPRINT_MISMATCH')) {
      return { resolved: false, decision, fingerprint, settled: false, mismatch: true }
    }
    throw err
  }
}
