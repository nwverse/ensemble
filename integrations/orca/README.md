# Ensemble for Orca

An [Orca](https://github.com/stablyai/orca) plugin that puts Ensemble's personal agents (Muse, Gemini
Tasks, Grok Bot, Claude Duet, Dots…) in Orca's right sidebar. It works in one of two modes, switched in
the panel's setup (or **Settings › Plugins › Ensemble › Mode**):

- **Persona Hub** (`hub`, the default): it talks to your Persona hub, not to the agents: whatever the
  Ensemble extension has paired shows up here. Needs a hub URL and a device credential.
- **Local Orca browser** (`local`): it talks to this computer's club server
  (`personal-agent-club serve -web`), which drives the agents' web pages in **Orca's own browser**. No hub,
  no credential; the plugin starts the server when it is not running.

In both modes:

- **Panel:** accounts with their conversations, unread counts, a conversation view and a reply box.
  Opening a conversation marks it read.
- **Notifications:** when an agent replies, Orca shows a desktop notification; when a conversation newly
  waits on an in-page confirmation card, it says **需要你确认** with the card's summary. The status bar
  item shows the unread count (amber while a card waits), and pressing it refreshes.
- **Coding Agent handoff:** **转交 Orca Coding Agent** in a conversation starts a coding agent (setting
  `handoffAgent`: `claude`, `codex`, `gemini`…) in a new terminal of the focused Orca workspace, with a
  prompt made of the conversation's title, any waiting card and its last 10 messages (each clipped).

Local mode adds:

- **Pairing** web accounts in Orca's browser (Gemini, Muse, Claude Duet, Dots), optionally in an
  isolated Orca browser profile.
- **2FA / human-check recovery:** an account with an error has **在 Orca 浏览器中处理**, which brings its
  Orca browser tab forward so you can finish the check there.
- **Confirmation cards:** a conversation whose agent waits on an in-page card (run a command, use a
  tool…) shows the card (summary, command, whether it is safe to auto-approve and why) with **允许** /
  **拒绝**.

## Settings

| Key | Default | Use |
|---|---|---|
| `mode` | `hub` | `hub` or `local` |
| `hubUrl` | | Hub mode: the Persona hub URL |
| `pollSeconds` | `30` | How often to check (10–600) |
| `notify` | `true` | Notify on replies and confirmation cards |
| `localUrl` | `http://127.0.0.1:7655` | Local mode: the club server; loopback `http` only (`127.0.0.1`, `localhost`, `[::1]`) |
| `clubBinary` | `personal-agent-club` | Local mode: the executable started when the server is down (name on `PATH` or absolute path) |
| `orcaUserDataPath` | empty | Local mode: Orca's user data folder handed to club; empty is the platform default |
| `localSpace` | `default` | Local mode: the club space |
| `handoffAgent` | `claude` | The Orca agent a conversation is handed to |

## Persona Hub mode

1. In Persona, open **Settings › Devices** and create a device credential with the scopes
   `agents.read` and `agents.control`, and nothing else. It can read personal agents, reply to them and
   mark them read. It cannot reach Persona's settings or other data, and you can revoke it there.
2. In Orca, open the Ensemble panel, enter the hub URL (for example `https://persona.example.ts.net`)
   and paste the credential. The plugin checks it against the hub before saving it. The credential is
   kept in Orca's encrypted plugin secrets (the OS keyring), never in settings.

## How it works (hub mode)

The panel has no network access in Orca. Every call goes through the plugin's worker
(`src/worker.ts`), which uses these routes with `Authorization: Bearer <credential>`:

| Route | Use |
|---|---|
| `GET /api/v1/agents` | accounts (display name, provider, last error) |
| `GET /api/v1/agents/sessions` | conversations, unread counts |
| `GET /api/v1/agents/sessions/{id}/messages` | a conversation |
| `POST /api/v1/agents/sessions/{id}/messages` | a reply, `{clientId, text, origin: "orca"}` |
| `POST /api/v1/agents/sessions/{id}/read` | mark read |

The panel makes one UUID `clientId` per message and reuses it on retry, so a send that times out and is
sent again is never delivered twice. The worker's first check after it starts only records the unread
counts, so you are not notified about replies that were already waiting.

## Local Orca browser mode

Pick **本机 Orca 浏览器** in the panel's setup. The worker then makes sure a club server answers
`GET {localUrl}/health` with `ok`; if not, it starts one in the background (detached, output discarded):

```sh
personal-agent-club serve -listen 127.0.0.1:7655 -web
```

with the worker's environment plus:

| Variable | Value |
|---|---|
| `ORCA_USER_DATA_PATH` | the `orcaUserDataPath` setting, else `$ORCA_USER_DATA_PATH`, else `~/Library/Application Support/orca` (macOS), `%APPDATA%\orca` (Windows) or `${XDG_CONFIG_HOME:-~/.config}/orca` |
| `PERSONAL_AGENT_CLUB_ORCA_BROWSER` | `1`: club drives Orca's browser (club also takes `true`, or `auto` to use it only when Orca is found) |

It waits up to 8 s for `/health`. It never starts anything for a URL that is not loopback, and the timer
only checks: a server that stopped is started again on the next refresh in the panel or by the status bar
item. You can also run the server yourself with the same flags and variables.

The setup shows the server (running or not, and why) and the browser machines club can drive
(`club.browser.machines`; Orca's browser is `orca-local`).

### Pairing

Choose a site, optionally an Orca browser **profile id** (an isolated profile, for a second account of the
same site) and a display name, then **配对**. The plugin calls `club.accounts.add` with the credential

```json
{"machine_id":"orca-local","backend":"orca-browser","profile_id":"<optional>"}
```

If nobody is signed in to the site in that profile yet (club answers `AUTH_FAILED`), it calls
`club.accounts.open_browser` with the same provider and credential, which opens the site's sign-in page in
an Orca browser tab, and tells you: **已在 Orca 浏览器打开登录页，登录后再点一次配对**. Sign in there and press
**配对** again.

### 2FA and human checks

When an account reports an error (a two-step verification, a CAPTCHA, a signed-out session), press
**在 Orca 浏览器中处理** under it: `club.accounts.open_browser {account_id}` focuses that account's tab in Orca's
browser. Finish the check there, then refresh.

### Confirmation cards

A session with `status: "waiting"` and a `pendingActionSummary` has an open in-page card. Opening it reads
the card with `club.actions.read`; **允许** / **拒绝** call `club.actions.resolve` with the card's
fingerprint. When the page changed the card in between, club answers `409` with reason
`FINGERPRINT_MISMATCH`: the panel reads the new card and asks again, so a decision never lands on a card
you did not see.

### Local RPC routes

Every call is `POST {localUrl}/v1/spaces/{localSpace}/rpc` with `Content-Type: application/json`,
`X-Ensemble-Web: 1` (club's tokenless loopback Web access) and body `{"method": …, "params": …}`; the answer
is `{"result": …}` or `{"error": {"code", "message", "reason"?}}`.

| Method | Params | Use |
|---|---|---|
| `agentsrc.status` | `{}` | accounts (display name, provider, last error) |
| `agentsrc.sessions` | `{}` | conversations, unread counts, `status`, `pendingActionSummary` |
| `agentsrc.messages` | `{session_key, limit}` | a conversation |
| `agentsrc.send` | `{session_key, client_id, text}` | a reply |
| `agentsrc.mark_read` | `{session_key}` | mark read |
| `club.browser.machines` | `{}` | browser machines and whether they are ready |
| `club.accounts.add` | `{provider, credential, display_name?, async_sync: true}` | pair an account |
| `club.accounts.open_browser` | `{provider, credential}` or `{account_id}` | open a sign-in page, or focus an account's tab |
| `club.actions.read` | `{session_key}` | the open confirmation card |
| `club.actions.resolve` | `{session_key, decision, card_fingerprint}` | allow or deny it |

`GET {localUrl}/health` answering `ok` is how the plugin knows the server is up.

### Coding Agent handoff

`handoff.agent` reads the conversation's last messages, picks the focused workspace (the
`workspace.list` entry whose branch and name match `workspace.readContext`, else the first one) and calls
`agent.launch {workspaceId, agent, prompt}`. It needs the `workspace:read` and `agent:launch` capabilities,
and works in both modes.

## Develop

No build step: Orca loads the `.ts`/`.tsx` files as written.

```sh
ORCA=/Applications/Orca.app/Contents/Resources/bin/orca
$ORCA plugin test . --json      # src/*.test.ts(x): worker against a stub hub / club server, panel against a stub worker
$ORCA plugin check . --json     # renders the scenarios in src/panel.check.ts
$ORCA plugin validate . --json
$ORCA plugin dev watch . --check --shot .orca/shots --json   # needs Orca running; asks for approval first
```
