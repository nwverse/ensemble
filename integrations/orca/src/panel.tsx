// Ensemble in Orca's sidebar: your personal agents, grouped by account, a conversation and a
// reply box. Every hub call goes through the worker (src/worker.ts); this panel has no network.
// Two modes: a Persona hub, or this computer's club server driving web agents in Orca's own browser
// (local), where it also pairs accounts, recovers 2FA / human checks and approves confirmation cards.
import {
  atom,
  Badge,
  Box,
  Button,
  Callout,
  Card,
  Code,
  EmptyState,
  Heading,
  IconButton,
  Input,
  List,
  ListItem,
  Markdown,
  plugin,
  RadioGroup,
  read,
  RelativeTime,
  Row,
  Select,
  set,
  Spinner,
  Stack,
  Text,
  Textarea,
  type PanelContext
} from 'orca'
import type { HubErrorCode, LocalStatus, Message, Mode, Overview, PendingAction, Session } from './protocol'

type Problem = { code: HubErrorCode; message: string }
type Notice = { tone: 'neutral' | 'accent' | 'success' | 'warning' | 'danger'; text: string }

const config = atom<{ hubUrl: string; hasToken: boolean; mode?: Mode } | null>(null)
const editing = atom('editing', false)
const urlDraft = atom('urlDraft', '')
const tokenDraft = atom('tokenDraft', '')
const saving = atom(false)
const configProblem = atom<Problem | null>(null)

const overview = atom<Overview | null>(null)
const overviewProblem = atom<Problem | null>(null)
const refreshing = atom(false)

const selected = atom<string | null>('selected', null, { persist: 'plugin' })
const thread = atom<{ id: string; messages: Message[]; rank: number } | null>(null)
const threadProblem = atom<Problem | null>(null)
const draft = atom('draft', '')
/** The UUID for the text in `draft`, kept so a retry after a timeout is the same message. */
const clientId = atom<string | null>('clientId', null)
/** The conversation `draft` was written in. */
const draftFor = atom<string | null>('draftFor', null)
const sending = atom(false)
const sendProblem = atom<Problem | null>(null)

const switchingMode = atom(false)
const modeProblem = atom<Problem | null>(null)

const localStatus = atom<LocalStatus | null>(null)
const localProblem = atom<Problem | null>(null)
const checkingLocal = atom(false)

const pairProvider = atom('pairProvider', 'gemini_tasks')
const pairProfile = atom('pairProfile', '')
const pairName = atom('pairName', '')
const pairing = atom(false)
const pairNotice = atom<Notice | null>(null)
const focusNotice = atom<{ accountId: string; notice: Notice } | null>(null)

/** The confirmation card of the open conversation, as action.read last answered. */
const action = atom<{ id: string; action: PendingAction | null } | null>(null)
const actionProblem = atom<Problem | null>(null)
const resolving = atom(false)
const actionNotice = atom<Notice | null>(null)
const handingOff = atom(false)
const handoffNotice = atom<Notice | null>(null)

const SHOWN_PER_ACCOUNT = 12

/** Sites club can drive in Orca's browser (src/local.ts PAIRABLE_PROVIDERS). */
const PAIR_PROVIDERS = [
  { value: 'gemini_tasks', label: 'Gemini' },
  { value: 'muse', label: 'Muse' },
  { value: 'claude_duet', label: 'Claude Duet' },
  { value: 'dots', label: 'Dots' }
]
const MODE_OPTIONS = [
  { value: 'hub', label: 'Persona Hub', description: '通过 Persona hub 和设备凭据' },
  { value: 'local', label: '本机 Orca 浏览器', description: '本机 club 服务驱动 Orca 自带浏览器里的网页 Agent' }
]

const modeOf = (): Mode => read(config)?.mode ?? 'hub'
const waits = (s: Session) => s.status === 'waiting' || !!s.pendingActionSummary

function uuid(): string {
  const c = (globalThis as any).crypto
  if (c?.randomUUID) return c.randomUUID()
  const b = Array.from({ length: 16 }, () => Math.floor(Math.random() * 256))
  b[6] = (b[6] & 0x0f) | 0x40
  b[8] = (b[8] & 0x3f) | 0x80
  const h = b.map((x) => x.toString(16).padStart(2, '0')).join('')
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`
}

async function loadConfig(): Promise<void> {
  const c = await plugin.request('config.get')
  set(config, c)
  if (!read(urlDraft)) set(urlDraft, c.hubUrl)
}

async function refresh(): Promise<void> {
  set(refreshing, true)
  try {
    const res = await plugin.request('overview.get', { refresh: true })
    if (res.ok) {
      set(overview, res.value)
      set(overviewProblem, null)
    } else set(overviewProblem, { code: res.code, message: res.message })
  } finally {
    set(refreshing, false)
  }
}

async function save(): Promise<void> {
  set(saving, true)
  set(configProblem, null)
  try {
    const res = await plugin.request('config.save', { hubUrl: read(urlDraft), token: read(tokenDraft) || undefined }, { timeoutMs: 40_000 })
    if (!res.ok) {
      set(configProblem, { code: res.code, message: res.message })
      return
    }
    set(tokenDraft, '')
    set(editing, false)
    await loadConfig()
    await refresh()
  } finally {
    set(saving, false)
  }
}

async function disconnect(): Promise<void> {
  await plugin.request('config.clear')
  set(overview, null)
  set(selected, null)
  set(thread, null)
  await loadConfig()
}

async function loadLocalStatus(ensure: boolean): Promise<void> {
  set(checkingLocal, true)
  try {
    const res = await plugin.request('local.status', { ensure }, { timeoutMs: 40_000 })
    if (res.ok) {
      set(localStatus, res.value)
      set(localProblem, null)
    } else set(localProblem, { code: res.code, message: res.message })
  } finally {
    set(checkingLocal, false)
  }
}

async function switchMode(mode: Mode): Promise<void> {
  if (mode === modeOf() || read(switchingMode)) return
  set(switchingMode, true)
  set(modeProblem, null)
  try {
    const res = await plugin.request('mode.set', { mode }, { timeoutMs: 40_000 })
    if (!res.ok) {
      set(modeProblem, { code: res.code, message: res.message })
      return
    }
    // Session ids differ between modes.
    set(overview, null)
    set(overviewProblem, null)
    set(selected, null)
    set(thread, null)
    set(action, null)
    if (res.value.local) set(localStatus, res.value.local)
    await loadConfig()
    // Local mode opens on its setup (server, pairing); a connected hub goes straight to the agents.
    set(editing, mode === 'local')
    if (mode === 'local' ? res.value.local?.up : read(config)?.hasToken && read(config)?.hubUrl) await refresh()
  } finally {
    set(switchingMode, false)
  }
}

async function pair(): Promise<void> {
  if (read(pairing)) return
  set(pairing, true)
  set(pairNotice, null)
  try {
    const res = await plugin.request(
      'account.pair',
      {
        provider: read(pairProvider),
        // A request input is JSON: leave out what is empty rather than send undefined.
        ...(read(pairProfile).trim() ? { profileId: read(pairProfile).trim() } : {}),
        ...(read(pairName).trim() ? { displayName: read(pairName).trim() } : {})
      },
      { timeoutMs: 60_000 }
    )
    if (!res.ok) set(pairNotice, { tone: 'danger', text: res.message })
    else if (res.value.status === 'sign_in') set(pairNotice, { tone: 'accent', text: res.value.message })
    else {
      set(pairNotice, { tone: 'success', text: `已配对 ${res.value.account.displayName}，正在同步会话` })
      set(pairName, '')
      await refresh()
    }
  } catch (err) {
    set(pairNotice, { tone: 'danger', text: `配对没有完成：${(err as Error)?.message ?? err}` })
  } finally {
    set(pairing, false)
  }
}

async function focusAccount(accountId: string): Promise<void> {
  const res = await plugin.request('account.focus', { accountId })
  set(focusNotice, {
    accountId,
    notice: res.ok ? { tone: 'accent', text: '已在 Orca 浏览器中打开这个账号的页面，完成验证后点刷新' } : { tone: 'danger', text: res.message }
  })
}

async function loadAction(id: string): Promise<void> {
  const res = await plugin.request('action.read', { id })
  if (read(selected) !== id) return
  if (res.ok) {
    set(action, { id, action: res.value.action })
    set(actionProblem, null)
  } else set(actionProblem, { code: res.code, message: res.message })
}

async function resolve(s: Session, decision: 'allow' | 'deny'): Promise<void> {
  const card = read(action)
  if (!card?.action || card.id !== s.id || read(resolving)) return
  set(resolving, true)
  set(actionNotice, null)
  try {
    const res = await plugin.request('action.resolve', { id: s.id, decision, fingerprint: card.action.fingerprint }, { timeoutMs: 60_000 })
    if (!res.ok) {
      set(actionNotice, { tone: 'danger', text: res.message })
      return
    }
    if (res.value.mismatch) {
      // The card changed after it was read: show the new one and let the person decide again.
      set(actionNotice, { tone: 'warning', text: '确认卡片已经变了，已重新读取，请再看一遍再决定' })
      await loadAction(s.id)
      return
    }
    if (!res.value.resolved) {
      set(actionNotice, { tone: 'warning', text: '没能点到卡片上的按钮，已重新读取' })
      await loadAction(s.id)
      return
    }
    set(actionNotice, { tone: 'success', text: decision === 'allow' ? '已允许' : '已拒绝' })
    set(action, { id: s.id, action: null })
    // The card is settled; a failed redraw after it is not a failed decision.
    await refresh().catch(() => {})
    await loadThread(s.id, s.rankTimeMs).catch(() => {})
  } catch (err) {
    set(actionNotice, { tone: 'danger', text: `没有收到结果：${(err as Error)?.message ?? err}。先重新读取卡片再决定。` })
  } finally {
    set(resolving, false)
  }
}

async function handoff(s: Session): Promise<void> {
  if (read(handingOff)) return
  set(handingOff, true)
  set(handoffNotice, null)
  try {
    const res = await plugin.request('handoff.agent', { id: s.id }, { timeoutMs: 60_000 })
    set(
      handoffNotice,
      res.ok ? { tone: 'success', text: `已在工作区的新终端里启动 ${res.value.agent}，并交给它这个会话` } : { tone: 'danger', text: res.message }
    )
  } catch (err) {
    set(handoffNotice, { tone: 'danger', text: `转交没有完成：${(err as Error)?.message ?? err}` })
  } finally {
    set(handingOff, false)
  }
}

async function loadThread(id: string, rank: number): Promise<void> {
  const res = await plugin.request('messages.get', { id })
  if (read(selected) !== id) return
  if (res.ok) {
    set(thread, { id, messages: res.value.messages, rank })
    set(threadProblem, null)
  } else set(threadProblem, { code: res.code, message: res.message })
}

async function open(s: Session): Promise<void> {
  // A draft (and its clientId) belongs to the conversation it was written in.
  if (read(draftFor) !== s.id) {
    set(draft, '')
    set(clientId, null)
    set(draftFor, s.id)
  }
  set(selected, s.id)
  set(thread, null)
  set(threadProblem, null)
  set(sendProblem, null)
  set(action, null)
  set(actionProblem, null)
  set(actionNotice, null)
  set(handoffNotice, null)
  if (modeOf() === 'local' && waits(s)) void loadAction(s.id)
  await loadThread(s.id, s.rankTimeMs)
  if (s.unreadCount > 0) {
    await plugin.request('session.read', { id: s.id })
    const ov = read(overview)
    if (ov) set(overview, { ...ov, sessions: ov.sessions.map((x) => (x.id === s.id ? { ...x, unreadCount: 0 } : x)) })
  }
}

async function send(s: Session): Promise<void> {
  const text = read(draft)
  if (!text.trim() || read(sending)) return
  let id = read(clientId)
  if (!id) {
    id = uuid()
    set(clientId, id)
  }
  set(sending, true)
  set(sendProblem, null)
  try {
    const res = await plugin.request('message.send', { id: s.id, text, clientId: id }, { timeoutMs: 60_000 })
    if (!res.ok) {
      set(sendProblem, { code: res.code, message: res.message })
      return
    }
    set(draft, '')
    set(clientId, null)
    await loadThread(s.id, s.rankTimeMs)
  } catch (err) {
    // A timeout leaves `clientId` as it is: pressing Send again repeats this message, never a new one.
    set(sendProblem, { code: 'unreachable', message: `没有收到 hub 的确认：${(err as Error)?.message ?? err}。再按一次发送会重试同一条消息。` })
  } finally {
    set(sending, false)
  }
}

export function setup(ctx: PanelContext): void {
  ctx.subscriptions.push(
    plugin.on('overview.changed', (ov) => {
      set(overview, ov)
      set(overviewProblem, null)
      const id = read(selected)
      const s = id ? ov.sessions.find((x) => x.id === id) : undefined
      const t = read(thread)
      if (s && t && t.id === s.id && s.rankTimeMs !== t.rank) void loadThread(s.id, s.rankTimeMs)
      // A card that appeared or changed on the open conversation is read again.
      const card = read(action)
      if (s && modeOf() === 'local' && waits(s) && !read(resolving)) {
        const changed = !!s.pendingActionFingerprint && card?.id === s.id && card.action?.fingerprint !== s.pendingActionFingerprint
        if (!card || changed) void loadAction(s.id)
      }
    })
  )
  void loadConfig().then(() => {
    if (modeOf() === 'local') void loadLocalStatus(false)
    if (modeOf() === 'local' || (read(config)?.hasToken && read(config)?.hubUrl)) {
      void refresh().then(() => {
        const id = read(selected)
        const s = id ? read(overview)?.sessions.find((x) => x.id === id) : undefined
        if (s) void open(s)
        else if (id) set(selected, null)
      })
    }
  })
}

function problemCallout(p: Problem | null, title: string) {
  if (!p) return null
  const local = modeOf() === 'local'
  const hint = local
    ? p.code === 'unreachable'
      ? '本机 club 服务没有应答：在连接设置里点「检查并启动」，或手动运行 personal-agent-club serve -listen 127.0.0.1:7655 -web。'
      : p.code === 'forbidden'
        ? '本机 club 服务要用 -web 启动，并且只监听 127.0.0.1、localhost 或 [::1]。'
        : ''
    : p.code === 'unauthorized' || p.code === 'forbidden'
      ? '在 Persona 设置 › 设备 里重新建一个设备凭据（勾选 agents.read 和 agents.control），再在这里保存。'
      : p.code === 'unreachable'
        ? '看看 hub 地址对不对、这台电脑能不能访问它（比如 Tailscale 是否在线）。'
        : ''
  return (
    <Callout tone="danger" title={title} icon="warning">
      <Text size="sm">{p.message}</Text>
      {hint ? <Text size="sm" muted>{hint}</Text> : null}
    </Callout>
  )
}

function ModeSwitch() {
  return (
    <Stack gap="xs">
      <RadioGroup
        label="模式"
        orientation="horizontal"
        options={MODE_OPTIONS}
        value={modeOf()}
        disabled={read(switchingMode)}
        onChange={(v) => void switchMode(v === 'local' ? 'local' : 'hub')}
      />
      {read(switchingMode) ? <Spinner label="正在切换…" /> : null}
      {problemCallout(read(modeProblem), '没能切换模式')}
    </Stack>
  )
}

function noticeCallout(n: Notice | null) {
  if (!n) return null
  return (
    <Callout tone={n.tone} icon={n.tone === 'danger' ? 'warning' : n.tone === 'success' ? 'check' : 'info'}>
      <Text size="sm">{n.text}</Text>
    </Callout>
  )
}

function LocalServer() {
  const st = read(localStatus)
  return (
    <Card title="本机 club 服务" description={st?.url ?? 'http://127.0.0.1:7655'}>
      <Stack gap="sm">
        {st ? (
          <Row gap="xs">
            <Badge tone={st.up ? 'success' : 'danger'}>{st.up ? '运行中' : '未运行'}</Badge>
            {st.started ? <Badge tone="accent">刚刚启动</Badge> : null}
            <Text size="xs" muted>{`空间 ${st.space}`}</Text>
          </Row>
        ) : read(checkingLocal) ? (
          <Spinner label="正在检查本机服务…" />
        ) : null}
        {st?.problem ? <Text size="xs" tone="danger">{st.problem}</Text> : null}
        {problemCallout(read(localProblem), '读不到本机服务')}
        {st?.machines.length ? (
          <List label="浏览器">
            {st.machines.map((m) => (
              <ListItem key={m.machineId} title={m.name} description={`${m.machineId} · ${m.backend}`} icon="globe">
                <Badge tone={m.online && m.ready ? 'success' : m.online ? 'warning' : 'neutral'}>
                  {m.online ? (m.ready ? '就绪' : '未就绪') : '离线'}
                </Badge>
              </ListItem>
            ))}
          </List>
        ) : st?.up ? (
          <Text size="xs" muted>还没有可用的浏览器。确认 Orca 正在运行，服务以 PERSONAL_AGENT_CLUB_ORCA_BROWSER=1 启动。</Text>
        ) : null}
        <Row gap="xs">
          <Button size="sm" icon="refresh" disabled={read(checkingLocal)} onPress={() => loadLocalStatus(true)}>
            {read(checkingLocal) ? '正在检查…' : '检查并启动'}
          </Button>
        </Row>
      </Stack>
    </Card>
  )
}

function PairAccount() {
  return (
    <Card title="配对网页账号" description="账号在 Orca 自带的浏览器里登录和运行，凭据不离开这台电脑。">
      <Stack gap="sm">
        <Select label="网站" options={PAIR_PROVIDERS} value={read(pairProvider)} onChange={(v) => set(pairProvider, v)} />
        <Input
          label="Orca 浏览器 Profile ID（可选）"
          placeholder="留空用默认 profile；填写则使用独立 profile"
          value={read(pairProfile)}
          onChange={(v) => set(pairProfile, v)}
        />
        <Input label="显示名称（可选）" value={read(pairName)} onChange={(v) => set(pairName, v)} onSubmit={() => void pair()} />
        <Text size="xs" muted>
          还没登录这个网站时，会先在 Orca 浏览器里打开登录页；登录后再点一次配对。
        </Text>
        {noticeCallout(read(pairNotice))}
        <Row gap="xs">
          <Button tone="accent" icon="link" disabled={read(pairing) || !read(localStatus)?.up} onPress={pair}>
            {read(pairing) ? '正在配对…' : '配对'}
          </Button>
        </Row>
      </Stack>
    </Card>
  )
}

function LocalSetup() {
  return (
    <Stack gap="md">
      <Heading level={2}>本机 Orca 浏览器</Heading>
      <Text size="sm" muted>
        Ensemble 通过这台电脑上的 club 服务（personal-agent-club serve -web）驱动 Orca 自带浏览器里的网页 Agent，不需要 Persona
        hub 和设备凭据。服务没在运行时会自动启动。
      </Text>
      <ModeSwitch />
      <LocalServer />
      <PairAccount />
      <Row gap="xs">
        <Button
          tone="accent"
          icon="check"
          onPress={() => {
            set(editing, false)
            return refresh()
          }}
        >
          完成
        </Button>
      </Row>
    </Stack>
  )
}

function Setup() {
  const c = read(config)
  if (modeOf() === 'local') return <LocalSetup />
  return (
    <Stack gap="md">
      <Heading level={2}>连接 Persona</Heading>
      <ModeSwitch />
      <Text size="sm" muted>
        Ensemble 通过你的 Persona hub 读取和回复个人 Agent。在 Persona 的 设置 › 设备 新建一个设备凭据，权限勾选 agents.read 和
        agents.control，把它粘贴到下面。凭据存在 Orca 的加密存储里。
      </Text>
      <Input label="Hub 地址" placeholder="https://persona.example.ts.net" value={read(urlDraft)} onChange={(v) => set(urlDraft, v)} />
      <Input
        label="设备凭据"
        type="password"
        placeholder={c?.hasToken ? '已保存；留空则继续用它' : '粘贴设备凭据'}
        value={read(tokenDraft)}
        onChange={(v) => set(tokenDraft, v)}
        onSubmit={() => void save()}
      />
      {problemCallout(read(configProblem), '没能连上')}
      <Row gap="xs">
        <Button tone="accent" icon="link" disabled={read(saving)} onPress={save}>
          {read(saving) ? '正在检查…' : '保存并连接'}
        </Button>
        {c?.hasToken && c.hubUrl ? (
          <Button variant="ghost" onPress={() => set(editing, false)}>
            取消
          </Button>
        ) : null}
        {c?.hasToken ? (
          <Button variant="ghost" tone="danger" onPress={disconnect}>
            断开
          </Button>
        ) : null}
      </Row>
    </Stack>
  )
}

function AgentList() {
  const ov = read(overview)
  const problem = read(overviewProblem)
  if (!ov) return problem ? problemCallout(problem, '读不到 Agent') : <Spinner label="正在读取 Agent…" />
  const byAccount = new Map<string, Session[]>()
  for (const s of ov.sessions) byAccount.set(s.accountId, [...(byAccount.get(s.accountId) ?? []), s])
  const accounts = ov.accounts.filter((a) => byAccount.has(a.accountId) || a.lastError)
  const local = modeOf() === 'local'
  if (accounts.length === 0) {
    return local ? (
      <EmptyState title="还没有 Agent" icon="bot" description="在 Orca 浏览器里配对 Gemini、Muse、Claude Duet 或 Dots 的网页账号。">
        <Button tone="accent" icon="link" onPress={() => set(editing, true)}>
          配对网页账号
        </Button>
      </EmptyState>
    ) : (
      <EmptyState title="还没有 Agent" icon="bot" description="在 Persona 的 设置 › 扩展 › Ensemble › 账号 里配对 Muse、Gemini Tasks 等账号。" />
    )
  }
  return (
    <Stack gap="md">
      {problemCallout(problem, '刷新失败，下面是上次的结果')}
      {accounts.map((a) => {
        const list = byAccount.get(a.accountId) ?? []
        const unread = list.reduce((n, s) => n + s.unreadCount, 0)
        return (
          <Stack gap="xs" key={a.accountId}>
            <Row justify="between">
              <Text weight="semibold" truncate>
                {a.displayName}
              </Text>
              <Row gap="xs">
                {unread ? <Badge tone="accent">{String(unread)}</Badge> : null}
                <Badge>{a.provider}</Badge>
              </Row>
            </Row>
            {a.lastError ? <Text size="xs" tone="danger">{a.lastError}</Text> : null}
            {a.lastError && local ? (
              <Row gap="xs">
                <Button size="sm" icon="open-external" tooltip="两步验证、人机验证或重新登录" onPress={() => focusAccount(a.accountId)}>
                  在 Orca 浏览器中处理
                </Button>
              </Row>
            ) : null}
            {read(focusNotice)?.accountId === a.accountId ? noticeCallout(read(focusNotice)!.notice) : null}
            {list.length ? (
              <List label={a.displayName}>
                {list.slice(0, SHOWN_PER_ACCOUNT).map((s) => (
                  <ListItem key={s.id} title={s.title} icon={waits(s) ? 'warning' : s.unreadCount ? 'bell' : 'agent'} onPress={() => void open(s)}>
                    <Row gap="xs">
                      {waits(s) ? <Badge tone="warning">待确认</Badge> : null}
                      {s.unreadCount ? <Badge tone="accent">{`${s.unreadCount} 未读`}</Badge> : null}
                      {s.rankTimeMs ? <RelativeTime at={s.rankTimeMs} muted /> : null}
                    </Row>
                  </ListItem>
                ))}
              </List>
            ) : null}
            {list.length > SHOWN_PER_ACCOUNT ? (
              <Text size="xs" muted>{`还有 ${list.length - SHOWN_PER_ACCOUNT} 个更早的会话，在 Persona 里查看`}</Text>
            ) : null}
          </Stack>
        )
      })}
    </Stack>
  )
}

const STATUS_LABEL: Record<string, string> = { pending: '排队中', claimed: '发送中', unconfirmed: '未确认', failed: '发送失败' }

function ActionCard({ s }: { s: Session }) {
  const card = read(action)
  const a = card?.id === s.id ? card.action : undefined
  const busy = read(resolving)
  return (
    <Callout tone="warning" title="需要你确认" icon="warning">
      <Stack gap="sm">
        {problemCallout(read(actionProblem), '读不到确认卡片')}
        {a === undefined && !read(actionProblem) ? (
          <Stack gap="xs">
            {s.pendingActionSummary ? <Text size="sm">{s.pendingActionSummary}</Text> : null}
            <Spinner label="正在读取确认卡片…" />
          </Stack>
        ) : null}
        {a === null ? <Text size="sm" muted>页面上已经没有待确认的卡片。</Text> : null}
        {a ? (
          <Stack gap="xs">
            {a.title ? <Text weight="semibold">{a.title}</Text> : null}
            <Text size="sm">{a.summary}</Text>
            {a.command ? <Code block>{a.command}</Code> : null}
            {a.prompt && a.prompt !== a.summary ? <Text size="xs" muted>{a.prompt}</Text> : null}
            <Row gap="xs">
              <Badge tone={a.safeEligible ? 'success' : 'warning'}>{a.safeEligible ? '可安全自动批准' : '需人工判断'}</Badge>
              {a.safeReason ? <Text size="xs" muted>{a.safeReason}</Text> : null}
            </Row>
            {a.allowLabel || a.denyLabel ? (
              <Text size="xs" muted>{`页面按钮：${a.allowLabel ?? '允许'} / ${a.denyLabel ?? '拒绝'}`}</Text>
            ) : null}
          </Stack>
        ) : null}
        {noticeCallout(read(actionNotice))}
        <Row gap="xs">
          {a ? (
            <Button tone="success" icon="check" disabled={busy} onPress={() => resolve(s, 'allow')}>
              允许
            </Button>
          ) : null}
          {a ? (
            <Button tone="danger" variant="outline" icon="close" disabled={busy} onPress={() => resolve(s, 'deny')}>
              拒绝
            </Button>
          ) : null}
          <Button variant="ghost" icon="refresh" disabled={busy} onPress={() => loadAction(s.id)}>
            重新读取
          </Button>
        </Row>
      </Stack>
    </Callout>
  )
}

function Thread({ s }: { s: Session }) {
  const t = read(thread)
  const problem = read(threadProblem)
  const ov = read(overview)
  const who = ov?.accounts.find((a) => a.accountId === s.accountId)?.displayName ?? s.provider
  return (
    <Stack gap="md">
      <Row gap="xs">
        <Button variant="ghost" size="sm" tooltip="返回列表" onPress={() => set(selected, null)}>
          ‹ 返回
        </Button>
        <Stack gap="none">
          <Text weight="semibold" truncate>
            {s.title}
          </Text>
          <Text size="xs" muted truncate>
            {who}
          </Text>
        </Stack>
      </Row>
      {modeOf() === 'local' && (waits(s) || read(action)?.id === s.id) ? <ActionCard s={s} /> : null}
      <Row gap="xs">
        <Button size="sm" variant="outline" icon="terminal" disabled={read(handingOff)} onPress={() => handoff(s)}>
          {read(handingOff) ? '正在转交…' : '转交 Orca Coding Agent'}
        </Button>
      </Row>
      {noticeCallout(read(handoffNotice))}
      {problemCallout(problem, '读不到这个会话')}
      {!t && !problem ? <Spinner label="正在读取消息…" /> : null}
      {t && t.messages.length === 0 ? <EmptyState title="还没有消息" icon="file-text" /> : null}
      {t
        ? t.messages.map((m) => {
            const mine = m.role === 'user'
            return (
              <Box key={m.id} padding="sm" radius="md" border={!mine} background={mine ? 'muted' : 'none'} direction="column" gap="xs">
                <Row justify="between">
                  <Text size="xs" muted>
                    {mine ? '我' : m.role === 'assistant' ? who : m.role}
                  </Text>
                  <Row gap="xs">
                    {m.status && STATUS_LABEL[m.status] ? (
                      <Badge tone={m.status === 'failed' ? 'danger' : 'warning'}>{STATUS_LABEL[m.status]}</Badge>
                    ) : null}
                    {m.at ? <RelativeTime at={m.at} muted /> : null}
                  </Row>
                </Row>
                {mine ? <Text size="sm">{m.text || ' '}</Text> : <Markdown content={m.text || '（空）'} />}
              </Box>
            )
          })
        : null}
      {s.canSend ? (
        <Stack gap="xs">
          <Textarea
            label="回复"
            labelHidden
            rows={3}
            placeholder={`发消息给 ${who}`}
            value={read(draft)}
            onChange={(v) => {
              set(draft, v)
              set(clientId, null)
            }}
          />
          {problemCallout(read(sendProblem), '没发出去')}
          <Row justify="end">
            <Button tone="accent" icon="next" disabled={read(sending) || !read(draft).trim()} onPress={() => send(s)}>
              {read(sending) ? '发送中…' : '发送'}
            </Button>
          </Row>
        </Stack>
      ) : (
        <Text size="xs" muted>
          这个会话只能读，不能在这里回复。
        </Text>
      )}
    </Stack>
  )
}

export default function Panel() {
  const c = read(config)
  if (!c) return <Spinner label="正在加载…" />
  // Local mode without a club server has nothing to list: its setup shows the server and how to start it.
  const localDown = modeOf() === 'local' && read(localStatus)?.up === false
  if ((modeOf() === 'hub' && (!c.hubUrl || !c.hasToken)) || localDown || read(editing)) return <Setup />
  const id = read(selected)
  const s = id ? read(overview)?.sessions.find((x) => x.id === id) : undefined
  return (
    <Stack gap="md">
      <Row justify="between">
        <Heading level={2}>Ensemble</Heading>
        <Row gap="none">
          <IconButton icon="refresh" label="刷新" variant="ghost" disabled={read(refreshing)} onPress={refresh} />
          <IconButton icon="settings" label="连接设置" variant="ghost" onPress={() => set(editing, true)} />
        </Row>
      </Row>
      {s ? <Thread s={s} /> : <AgentList />}
    </Stack>
  )
}
