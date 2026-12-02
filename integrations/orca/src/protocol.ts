// The panel <-> worker contract, declared once: src/panel.tsx and src/worker.ts both read it.
export {}

export type Account = {
  accountId: string
  provider: string
  displayName: string
  status: string
  lastError?: string
}

export type Session = {
  /** "<source>:<sessionKey>", the id every per-session route takes (percent-encoded). */
  id: string
  accountId: string
  provider: string
  title: string
  kind: string
  canSend: boolean
  unreadCount: number
  rankTimeMs: number
  /** Local mode (and hubs that pass it through): running | waiting | idle; waiting = a confirmation card is open. */
  status?: string
  /** A short summary of the open in-page confirmation card, when known. */
  pendingActionSummary?: string
  pendingActionFingerprint?: string
}

export type Message = {
  id: string
  role: string
  text: string
  at: number
  /** Only on messages sent through Persona: pending | claimed | sent | unconfirmed | failed. */
  status?: string
}

/** Why a call to the hub failed, in words the panel can act on. */
export type HubErrorCode = 'not_configured' | 'unauthorized' | 'forbidden' | 'unreachable' | 'not_found' | 'hub_error'

export type Overview = {
  accounts: Account[]
  sessions: Session[]
  fetchedAt: number
}

/** hub: a Persona hub with a device token; local: this computer's club server driving Orca's browser. */
export type Mode = 'hub' | 'local'

/** A browser machine club can drive (the Orca browser is `orca-local`). */
export type Machine = {
  machineId: string
  name: string
  backend: string
  online: boolean
  ready: boolean
}

export type LocalStatus = {
  url: string
  space: string
  up: boolean
  /** True when this call started the club server. */
  started: boolean
  machines: Machine[]
  /** Why the server is not up, when it is not. */
  problem?: string
}

/** An open in-page confirmation card (club.actions.read). */
export type PendingAction = {
  sessionKey: string
  sessionTitle: string
  provider: string
  kind: string
  title?: string
  command?: string
  prompt?: string
  summary: string
  allowLabel?: string
  denyLabel?: string
  fingerprint: string
  safeEligible: boolean
  safeReason: string
}

export type ActionResolution = {
  resolved: boolean
  decision: string
  fingerprint: string
  currentFingerprint?: string
  settled: boolean
  /** The card changed since it was read (FINGERPRINT_MISMATCH): read it again before deciding. */
  mismatch?: boolean
}

/** `added`: the account is paired. `sign_in`: the sign-in page was opened in Orca's browser; pair again after. */
export type PairOutcome = { status: 'added'; account: Account } | { status: 'sign_in'; message: string }

export type Result<T> = { ok: true; value: T } | { ok: false; code: HubErrorCode; message: string }

declare module 'orca' {
  interface PluginRequests {
    'config.get': { output: { hubUrl: string; hasToken: boolean; mode?: Mode } }
    /** Saves what is given, then checks the hub answers with that token. */
    'config.save': { input: { hubUrl: string; token?: string }; output: Result<{ accounts: number }> }
    'config.clear': { output: { ok: true } }
    'overview.get': { input: { refresh?: boolean }; output: Result<Overview> }
    'messages.get': { input: { id: string }; output: Result<{ messages: Message[]; hasMore: boolean }> }
    /** `clientId` is a UUID the panel keeps for one message, so a retry is never a second send. */
    'message.send': { input: { id: string; text: string; clientId: string }; output: Result<{ status: string; duplicate: boolean }> }
    'session.read': { input: { id: string }; output: Result<{ ok: true }> }
    'mode.get': { output: { mode: Mode } }
    /** Switches mode; for `local` it also starts the club server when it is not up and answers its status. */
    'mode.set': { input: { mode: Mode }; output: Result<{ mode: Mode; local?: LocalStatus }> }
    /** `ensure` starts the club server when it is not up. */
    'local.status': { input: { ensure?: boolean }; output: Result<LocalStatus> }
    /** Local mode: pairs a web account driven in Orca's browser; may first open its sign-in page. */
    'account.pair': { input: { provider: string; profileId?: string; displayName?: string }; output: Result<PairOutcome> }
    /** Local mode: brings the account's Orca browser tab forward (2FA, human check). */
    'account.focus': { input: { accountId: string }; output: Result<{ opened: boolean }> }
    'action.read': { input: { id: string }; output: Result<{ action: PendingAction | null }> }
    'action.resolve': { input: { id: string; decision: 'allow' | 'deny'; fingerprint: string }; output: Result<ActionResolution> }
    /** Hands the conversation to a coding agent in the focused Orca workspace. */
    'handoff.agent': { input: { id: string }; output: Result<{ terminalId: string; workspaceId: string; agent: string }> }
  }
  interface PluginPanelEvents {
    /** Posted after each check of the hub, so open panels redraw without asking. */
    'overview.changed': Overview
  }
}
