// `orca plugin check` renders the panel once per scenario. The hub is stubbed: no scenario reaches the network.
import { defineCheck } from 'orca/testing'

const ov = {
  fetchedAt: 1,
  accounts: [
    { accountId: 'a1', provider: 'gemini_tasks', displayName: 'Gemini Tasks · Ada', status: 'active' },
    { accountId: 'a2', provider: 'muse', displayName: 'Muse · Glint', status: 'active' },
    { accountId: 'a3', provider: 'grok_bot', displayName: 'Grok Bot', status: 'active', lastError: 'NETWORK_ERROR' }
  ],
  sessions: [
    { id: 'pac:s1', accountId: 'a1', provider: 'gemini_tasks', title: '旧金山实时天气查询', kind: 'task', canSend: true, unreadCount: 2, rankTimeMs: 1795681477385 },
    { id: 'pac:s2', accountId: 'a2', provider: 'muse', title: '主聊天', kind: 'main', canSend: true, unreadCount: 0, rankTimeMs: 1795681400000 },
    { id: 'pac:s3', accountId: 'a2', provider: 'muse', title: '解读推特链接内容', kind: 'side', canSend: true, unreadCount: 1, rankTimeMs: 1795681300000 }
  ]
}

const connected = {
  'config.get': () => ({ hubUrl: 'https://persona.example.ts.net', hasToken: true }),
  'overview.get': () => ({ ok: true as const, value: ov })
}

// Local mode: the worker stays in hub mode with nothing configured (no settings.mode), so it never starts a club
// server; the panel's requests are all answered here.
const localOv = {
  fetchedAt: 1,
  accounts: [
    { accountId: 'acc-g', provider: 'gemini_tasks', displayName: 'Gemini · Orca', status: 'active' },
    { accountId: 'acc-d', provider: 'claude_duet', displayName: 'Claude Duet', status: 'error', lastError: 'NEEDS_2FA: 请在浏览器中完成两步验证' }
  ],
  sessions: [
    {
      id: 'agent:gemini_tasks:acc-g:42',
      accountId: 'acc-g',
      provider: 'gemini_tasks',
      title: '重构 worker 的轮询',
      kind: 'task',
      canSend: true,
      unreadCount: 0,
      rankTimeMs: 1795681477385,
      status: 'waiting',
      pendingActionSummary: '运行 npm test',
      pendingActionFingerprint: 'fp-1'
    },
    { id: 'agent:gemini_tasks:acc-g:41', accountId: 'acc-g', provider: 'gemini_tasks', title: '周报', kind: 'task', canSend: true, unreadCount: 1, rankTimeMs: 1795681400000 }
  ]
}
const localStatus = {
  url: 'http://127.0.0.1:7655',
  space: 'default',
  up: true,
  started: false,
  machines: [{ machineId: 'orca-local', name: 'Orca', backend: 'orca-browser', online: true, ready: true }]
}
const local = {
  'config.get': () => ({ hubUrl: '', hasToken: false, mode: 'local' as const }),
  'local.status': () => ({ ok: true as const, value: localStatus }),
  'overview.get': () => ({ ok: true as const, value: localOv })
}

export default defineCheck({
  setup: {},
  agents: { requests: connected },
  thread: {
    persisted: { plugin: { selected: 'pac:s1' } },
    requests: {
      ...connected,
      'session.read': () => ({ ok: true, value: { ok: true } }),
      'messages.get': () => ({
        ok: true,
        value: {
          hasMore: false,
          messages: [
            { id: 'u1', role: 'user', text: '查一下今天旧金山的天气', at: 1795681464152, status: 'sent' },
            { id: 'a1', role: 'assistant', text: '今天**多云**，最高 18°C，傍晚有雾。', at: 1795681464153 },
            { id: 'u2', role: 'user', text: '明天呢？', at: 1795681477000, status: 'pending' }
          ]
        }
      })
    }
  },
  // The club server is down: local mode opens on its setup (server status, pairing).
  localSetup: {
    requests: {
      ...local,
      'local.status': () => ({
        ok: true as const,
        value: { url: 'http://127.0.0.1:7655', space: 'default', up: false, started: false, machines: [], problem: '启动 personal-agent-club 失败：spawn personal-agent-club ENOENT' }
      }),
      'overview.get': () => ({ ok: false as const, code: 'unreachable' as const, message: '连不上本机 club 服务 http://127.0.0.1:7655：fetch failed' })
    }
  },
  localAgents: { requests: local },
  pendingAction: {
    persisted: { plugin: { selected: 'agent:gemini_tasks:acc-g:42' } },
    requests: {
      ...local,
      'session.read': () => ({ ok: true as const, value: { ok: true as const } }),
      'messages.get': () => ({
        ok: true as const,
        value: {
          hasMore: false,
          messages: [
            { id: 'u1', role: 'user', text: '把 worker 的轮询改成指数退避', at: 1795681464152, status: 'sent' },
            { id: 'a1', role: 'assistant', text: '我先跑一下测试，确认现在是绿的。', at: 1795681464153 }
          ]
        }
      }),
      'action.read': () => ({
        ok: true as const,
        value: {
          action: {
            sessionKey: 'agent:gemini_tasks:acc-g:42',
            sessionTitle: '重构 worker 的轮询',
            provider: 'gemini_tasks',
            kind: 'command',
            title: 'Run command?',
            command: 'npm test',
            summary: '运行 npm test',
            allowLabel: 'Run',
            denyLabel: 'Cancel',
            fingerprint: 'fp-1',
            safeEligible: true,
            safeReason: '只读的测试命令'
          }
        }
      })
    }
  },
  unreachable: {
    requests: {
      'config.get': () => ({ hubUrl: 'https://persona.example.ts.net', hasToken: true }),
      'overview.get': () => ({ ok: false, code: 'unreachable', message: '连不上 https://persona.example.ts.net：fetch failed' })
    }
  }
})
