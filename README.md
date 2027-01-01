# Ensemble (`personal-agent-club`)

**English** | [简体中文](README.zh-CN.md)

**One conversational hub for all your personal AI agents — running natively inside Persona or standalone on `localhost`.**

Ensemble (extension ID `personal-agent-club`, namespace `club` in protocol and code) brings your scattered personal AI accounts — **Gemini Tasks**, **Claude Duet**, **Grok Bot**, **ChatGPT Dots**, **Muse**, **Cue (Manus)**, **Groq**, and **muse2api** — into a single, stateful conversational interface. Instead of juggling browser tabs, desktop clients, and rate-limit surprises, you get one unified conversation stream, multi-window quota visibility, deduplicated outbox delivery, CJK-aware search, Live Screen recovery, and 5-level safety gates.

![Ensemble Standalone Conversational Hub](docs/assets/standalone-hub-en.png)

---

## Why Ensemble?

Personal AI agents increasingly run long-horizon tasks, hold repository context, and pause mid-run to ask you to pick `Option A / B` or re-authenticate. When those agents live across five websites and two desktop apps, context fragments quickly.

Ensemble solves this with **one Go binary and one shared `core.Club` engine** designed for two modes of use:

1. **As a Persona Extension (`personal-agent-club`)** — Plugs directly into a Persona hub over stdin/stdout, unlocking the full browser + API fleet:
   - Agent source `pac` on Persona's **Agents** page (`pac:<sessionKey>`);
   - Optional **Persona Inbox** rows (`ensemble` connector) with one-tap `A / B / C` choice buttons, sign-in alerts, and P0 mobile push notifications when an agent waits on you;
   - Browser-plane adapters (`gemini_tasks`, `gemini_agent`, `aistudio`, `claude_duet`, `claude_chat`, `claude_work`, `claude_code`, `dots`, `chatgpt_work`, `chatgpt_chat`, `chatgpt_codex`, `muse`) driven through a paired computer's `ego lite` browser via Persona's `browser.run` capability;
   - Assistant `club_agent_*` tools gated by a **5-level permission model** and session-scoped **`FollowLease`**, plus the `runtime.sock` assistant runtime bridge and the [Ensemble for Orca](integrations/orca/README.md) sidebar plugin.
2. **As a Standalone Local Service (`personal-agent-club serve`)** — Runs independently on your machine with zero Persona Hub or Node/frontend build dependencies:
   - **`serve --demo`**: Zero-config, in-memory Standalone Conversational Web Hub on `http://127.0.0.1:7655` with synthetic multi-agent fixtures, interactive `A / B / C` replies, `EN / 中文` live toggle, and quota/gate inspection (never touches `~/.personal-agent-club` or real credentials);
   - **`serve --web --listen 127.0.0.1:7655`**: Persistent local Conversational Web Hub + HTTP JSON-RPC + SSE backed by pure-Go SQLite (WAL) and an AES-256-GCM credential vault for live API/server providers (`cue`, `grok_bot`, `groq`, `muse2api`);
   - **`serve` (Unix socket / Bearer-authenticated TCP)**: Headless protocol server for the Lark gateway's agent bridge or custom automation clients.

---

## Visual Tour (Standalone Demo Hub)

| Multi-Agent Fleet, Quota Buckets & 5-Level Gates | Dispatching a New Task with Model Selection |
| --- | --- |
| ![Fleet, Quota & Gates](docs/assets/standalone-fleet-gates.png) | ![Start New Task Modal](docs/assets/standalone-new-task.png) |

*All screenshots above (plus the Chinese hub view in [README.zh-CN.md](README.zh-CN.md)) are captured directly from `personal-agent-club serve --demo` using synthetic fixtures with zero real accounts or credentials. Use the top-right `EN / 中文` button to switch UI languages live.*

---

## Architecture

```mermaid
flowchart TB
    subgraph Clients["Unified Conversational Surfaces"]
        P["Persona Hub & Orca Sidebar\n(Agents Page · Inbox · Mobile Push · Orca via Hub)"]
        W["Standalone Local Web Hub\n(127.0.0.1:7655 · Zero External Deps)"]
        L["Lark Gateway / Custom Clients\n(Unix Socket · Bearer HTTP RPC + SSE)"]
    end

    subgraph Shells["Thin Transport Shells"]
        SE["internal/extension\n(stdio wire protocol)"]
        SR["internal/runtime\n(runtime.sock assistant bridge)"]
        SS["internal/serve + internal/web\n(HTTP RPC · SSE · Loopback CSRF Guard)"]
    end

    subgraph Core["Shared Engine (internal/core.Club)"]
        C1["Unified Sessions, Rank & Unread"]
        C2["Idempotent Outbox (client_id)"]
        C3["Multi-Window Quota & Pre-check"]
        C4["5-Level Control + FollowLease"]
        C5["Per-Machine Browser Gate (10s Stagger)"]
    end

    subgraph Storage["Local Persistence"]
        DB[("SQLite WAL\n(CJK N-Gram Search)")]
        VT[("AES-256-GCM Vault\n(Write-Only Credentials)")]
    end

    subgraph Providers["Personal Agent Adapters (internal/provider)"]
        B["Browser Plane (via Persona): Gemini Tasks · Claude Duet · ChatGPT Dots · Muse"]
        A["API / Desktop Plane: Grok Bot · Cue (Manus) · Groq · muse2api · Echo"]
    end

    P --> SE
    P --> SR
    W --> SS
    L --> SS
    SE --> Core
    SR --> Core
    SS --> Core
    Core --> DB
    Core --> VT
    Core --> B
    Core --> A
```

---

## Quick Start

### 1. Build from Source

```sh
make build                     # builds bin/personal-agent-club
bin/personal-agent-club version
# personal-agent-club 0.7.19 (protocol 1)
```

### 2. Run Standalone Conversational Hub (No Persona Hub Required)

**Instant zero-credential preview (`--demo`):**

```sh
# Starts an in-memory demo hub on http://127.0.0.1:7655 (touches no files or credentials)
bin/personal-agent-club serve --demo

# Or pick a custom loopback port:
bin/personal-agent-club serve --demo --listen 127.0.0.1:7680
```

Open the `url=http://127.0.0.1:7655/?key=…` address that `serve` prints at startup (it carries this start's one-time local key, see below) in your browser to explore unified threads across Gemini Tasks, Claude Duet, Grok Bot, ChatGPT Dots, Muse, and Groq, test `A / B / C` decision chips, launch new tasks with model selection, and inspect quota buckets and `FollowLease` controls.

**Persistent local Standalone Web Hub (`--web`):**

```sh
# Uses ~/.personal-agent-club (SQLite + AES-256-GCM encrypted vault) and serves Web UI on loopback
bin/personal-agent-club serve --web --listen 127.0.0.1:7655

# Expose beyond loopback (requires a read/write/admin Bearer tokens file):
bin/personal-agent-club serve --web --listen 0.0.0.0:7655 --tokens tokens.json

# Behind Tailscale Serve, cloudflared, nginx or any other reverse proxy, -tokens is required too, even on loopback:
bin/personal-agent-club serve --web --listen 127.0.0.1:7655 --tokens tokens.json
```

With `-tokens`, the sign-in page can keep a browser signed in for 30 days ("Keep me signed in on this device", off by
default). The browser then holds a random secret in an `HttpOnly`, `SameSite=Strict` cookie, not the token, and the tab
forgets the token. The server keeps only the secret's hash, in `<data>/web-devices.json`. **Sign out** ends it on the
server. Taking the token out of the tokens file and restarting `serve` ends every device that signed in with it.

Without `-tokens`, `serve` makes a random **local key** at every start and logs the Web Hub's URL with it, e.g.
`url="http://127.0.0.1:7655/?key=3q2-…"`. Open that URL: the Hub keeps the key in an `HttpOnly`, `SameSite=Strict`
session cookie and redirects the key out of the address bar. The key is never written to disk and changes on every
restart (open the new URL then); a script can send it as `X-Ensemble-Local-Key: <key>`. Anyone who can read the
startup log can open the Hub, so keep that log private.

### 3. Install as a Persona Extension

```sh
make package                   # builds dist/personal-agent-club-<version>.tar.gz (+ .sha256)
scripts/persona-test.sh        # runs Persona hub conformance checks (requires personad)
```

Follow [docs/persona-install.md](docs/persona-install.md) to install the extension package onto your Persona hub. Once enabled, open **My AI Assistants (`我的 AI 助手`)** from the navigation bar or Overview card to pair your first account. For Orca desktop integration, see [integrations/orca/README.md](integrations/orca/README.md).

---

## Core Capabilities

- **Unified Conversational Stream & CJK Search** — Interleaves `main`, `task`, and `side` sessions across every paired account sorted strictly by real conversation activity (`rankTimeMs`, never sync timestamps). Includes full-text word + CJK bi-gram search (`agentsrc.search`) and idempotent outbox deduplication by `client_id` (`unconfirmed` sends are never blindly resent after crashes).
- **Actionable "Needs You" Triage** — Automatically detects trailing choice lists (`A：…` / `B：…` or `1.` / `2.`) and sign-in/OAuth requests (`internal/extension/options.go`, `auth.go`), rendering one-click reply buttons in both Persona Inbox and the Standalone Web Hub.
- **Multi-Window Quota & Pre-Send Guard** — Aggregates live provider readings (`Gemini /usage`, `Claude Duet /usage` + `maple_sundial`, `ChatGPT /backend-api/wham/usage`, `Grok Bot GetSandUsageStatus`, `Muse Usage`, `Groq x-ratelimit-*`, and HTTP `429 Retry-After`) alongside local 5h/24h send counts. Accounts known to be exhausted fail fast before hitting the provider (`conflict`, `QUOTA_EXHAUSTED`) with reset timestamps.
- **Multi-Account Naming & Model Selection** — Composes clean, collision-free account titles (`names.Distinct`, e.g., `Gemini · ada`, `ChatGPT Dots · ada (1)` / `(2)`) while preserving custom owner names verbatim. Supports model discovery (`club.accounts.models`), account default models, and per-task/per-send model switching on Gemini Tasks (fails closed with `MODEL_UNAVAILABLE` rather than silently downgrading).
- **Per-Machine Browser Gate & Live Screen** — Serializes browser operations per physical machine (`internal/core/browser_gate.go`) with a `10 s` cross-account background stagger and immediate interactive preemption so multi-account syncs never trigger tab storms or anti-bot challenges. Supports Live Screen takeover recovery (`HUMAN_CHECK_REQUIRED`) and two-step confirmed remote terminal / Gemini Task-mode WebShell execution. On a Persona hub with extension terminals, the Remote terminal page also opens an owner-confirmed interactive web terminal over SSH / Tailscale SSH (a real PTY to a separately authorized destination), jumps to the computer's own Persona terminal, and runs one phone-approved command through `machines.exec`.
- **Remote MCP Connectors (GitHub remote MCP first)** — Tells which agents can take a custom remote MCP server (Claude Duet supported; Gemini, ChatGPT Dots, Grok Bot, Cue partial; Groq, Muse unsupported, with why), probes read-only whether GitHub's official remote MCP (`https://api.githubcopilot.com/mcp/`) is connected on an account, opens the agent's connector settings page for the owner's own GitHub OAuth (`state=needs_oauth`, never a token in Ensemble's hands), and hands work over with `mcp_repos` plus an explicit wake-the-connector instruction. Matrix and sources: [docs/remote-mcp.md](docs/remote-mcp.md) · 中文说明见同一文档后半部分。
- **5-Level Assistant Safety Gate & `FollowLease`** — Every account maintains an independent `assistant_control` level (`off` → `read` → `confirm` → `follow` → `auto`; default `off`). `club_agent_send`, `club_agent_start`, `club_agent_interrupt`, repository, action-resolve, Drive, and MCP writes are all pinned in the manifest's `confirm_always`, so a broad `connector_gate` allow rule cannot bypass a phone card. `follow` binds session-scoped `FollowLease` grants (`max_turns` + `expires_at`, atomic turn deduction only on accepted guarded auto-confirm, instant revocation upon control downgrade). `auto` and leased `follow` can skip the card only when the hub also enables the explicit `connector_auto_confirm` policy and accepts a short-lived one-use token bound to the action and raw arguments; unattended writes (without a verified `origin_device_id`) require that guarded auto-confirm authorization and are otherwise refused. `auto` requires two-step owner confirmation and enforces four runtime guardrails (quota pre-check, `LocalUnconfirmed` guard, `5 writes / 60 s` per-session burst cap, and structured audit logs). Account/credential/repo management (`OpManage`) is permanently owner-only. Full details: [docs/permission-model.md](docs/permission-model.md). In-page command cards (Gemini "Run Command"): two owner opt-ins, both off by default — `action_dev_build_whitelist` (a deterministic local offline build/test whitelist for `club_agent_action_approve_safe`) and `action_auto_confirm` (`club_agent_action_resolve` joins `guarded-auto-confirm-v1` behind a Go red-line filter) — plus `action_always_allow`, the session "always allow": on a phone card the owner grants an `aal_` lease for one session or account (scope: this session / a TTL / a number of cards / until revoked); while it is active, development cards (`adb`, build/test commands, pipelines into read-only filters, ordinary env prefixes, `confirm_action` cards quoting their commands in backticks) can be allowed without the phone, the hard red lines (sign-in/OAuth, `sudo`, deletion, `git push --force`, upload/exfiltration, credential paths) never lift, every auto-allow re-checks the live card fingerprint and is audited with the lease ID, mode and a card digest, and `club_agent_always_allow_revoke` or `personal-agent-club always-allow revoke` takes it back at once; see section 5 of the permission model.
- **Pluggable Agent Sources** — One core `Provider` interface plus named optional capabilities (`provider.As`), and out-of-process plugins: any program speaking JSON-RPC 2.0 over stdio (`pluginsdk`, protocol v1 with version negotiation and capability declaration) joins as a provider without changing Ensemble. Plugins stay behind the same gates (they cannot call Ensemble, never see another account's credential, are confined with Landlock on Linux). Design and guide: [docs/plugins.md](docs/plugins.md); minimal example: [examples/plugins/echo-agent](examples/plugins/echo-agent).

---

## Provider Matrix

| Provider | ID | Plane | Pairing / Auth | Quota Source | Start Session / Models | Live / Sandbox |
| --- | --- | --- | --- | --- | --- | --- |
| **Gemini Tasks** | `gemini_tasks` | Browser | Paired desktop browser (`/u/<n>` multi-account) | `/usage?hl=en` isolated tab | Yes (`kind: "task"`, model picker) | Turn state + Task-mode WebShell |
| **Gemini Agent** | `gemini_agent` | Browser | Paired desktop browser (`/u/<n>` multi-account, paired on its own) | Local estimate + 429 | No (one ongoing thread per account at `/agent`; agent-pushed turns marked `proactive`) | Turn state (pending / streaming / settled); no stop or approvals |
| **Google AI Studio** | `aistudio` | Browser | Paired desktop browser (`/u/<n>` multi-account; the account must have allowed AI Studio its Google Drive, else `DRIVE_ACCESS_REQUIRED`) | Local estimate + 429 | Yes (new Chat prompt, `ListModels` + model picker) | Run state (Run / generating) |
| **Claude Duet** | `claude_duet` | Browser | Paired desktop browser | `/api/organizations/<id>/usage` (`5h`, `7d`, `maple_sundial`) | Browser chat + repo bindings | Browser gate + Live Screen |
| **Claude Chat** | `claude_chat` | Browser | Paired desktop browser (added with Claude Duet as a sibling, or on its own) | `/api/organizations/<id>/usage` (`5h`, `7d`) | Yes (new claude.ai chat, `model_selector` catalog + model picker; refuses a model it cannot select) | Browser gate + Live Screen |
| **Claude Cowork** | `claude_work` | Browser | Paired desktop browser (sibling of Claude Duet) | `/api/organizations/<id>/usage` | Yes (claude.ai New task, work mode; `/v1/code/sessions` tagged `cowork-remote`) | Session status, platform unread (`mark_read`), tool permission prompts as pending actions |
| **Claude Code (web)** | `claude_code` | Browser | Paired desktop browser (sibling of Claude Duet) | `/api/organizations/<id>/usage` | Yes (claude.ai/code cloud session in a chosen `repo` + `branch` and model; `/v1/code/sessions` events) | Session status, platform unread, tool permission prompts as pending actions |
| **ChatGPT Codex** | `chatgpt_codex` | Browser | Paired desktop browser (sibling of ChatGPT Dots, same tab) | `/backend-api/wham/usage` | Yes (Codex mode cloud task, Codex `model/list` + model picker; read over the page's Codex app-server WebSocket) | Turn state, approval cards as pending actions |
| **[Cursor Cloud](docs/cursor-cloud.md)** | `cursor_cloud` | Server | User API key | Verify billing in Cursor | Agent list, latest run and media counts | Confirmed launch, follow-up and cancel · [Persona Link](https://github.com/nwverse/ensemble/issues/156) |
| **Grok Bot** | `grok_bot` | Server | Device login (`club.logins.grok_bot.*`) or access token + refresh | `GetSandUsageStatus` & `GetCurrentPeriodUsage` + 429 | Transcript watch (`90 s`) | `club.live` + cloud sandbox probe |
| **ChatGPT Dots** | `dots` | Browser | Paired desktop browser | `/backend-api/wham/usage` | Specialist Dots sessions | Browser gate + Live Screen |
| **Muse (Web)** | `muse` | Browser | Paired desktop browser | Settings › General › Usage | Main & side conversations | Owner-configured SSH and manual Link matching |
| **Cue (Manus)** | `cue` | Server | `x-manus-api-key` (`api.manus.ai`) | Rate-limit headers + 429 + 5h/24h local usage | Main tasks (rw) & subtasks (ro) | Polling |
| **Groq** | `groq` | Server | `Authorization: Bearer` (`api.groq.com`) | `x-ratelimit-*` headers (RPD / TPM) + 429 | Local 20-turn rolling context | Synchronous reply |
| **Gemini (native)** | `gemini_native` | Server | Pasted Google OAuth sign-in (client + 1–8 refresh tokens, or gemini-app2api's `state.json`), refreshed in memory; native gRPC over HTTP/2 to `robinfrontend-pa.googleapis.com` | Per-account, per-model rest on 429 / `RESOURCE_EXHAUSTED` / quota downgrade; round robin across the pooled accounts | Temporary chats, local transcript; `gemini-neon` / `gemini-carbon` / `gemini-hydrogen` / `gemini-neon-search` / `nano-banana` | Synchronous reply; downgraded answers refused |
| **Muse Relay** | `muse2api` | Server | Self-hosted [muse2api](https://github.com/czg86389-hub/muse2api) Bearer key | 429 (`Retry-After`) + local usage | Local rolling context | Synchronous reply (`110 s` cap) |
| **Echo / Demo** | `echo` | Memory | `echo-*` synthetic token (`-demo-echo` / `-demo`) | Synthetic / test | Yes (`CreateSession`) | In-memory |

*Note: Browser-plane providers (`gemini_tasks`, `gemini_agent`, `aistudio`, `claude_duet`, `claude_chat`, `claude_work`, `claude_code`, `dots`, `chatgpt_work`, `chatgpt_chat`, `chatgpt_codex`, `muse`) require a Persona Hub with its paired `ego lite` browser driver (`browser.run`). In standalone `serve` without Persona, API/server providers (`cue`, `grok_bot`, `groq`, `gemini_native`, and optional `muse2api`) connect live over HTTPS (never following redirects so credential headers never leak across hosts), while `--demo` registers synthetic in-memory adapters for all six showcased providers.*

---

## CLI, Data Directory & Security

### `serve` Flags

Go's standard `flag` parser accepts both single-dash (`-demo`) and double-dash (`--demo`) forms:

```sh
bin/personal-agent-club serve                                      # Unix socket ~/.personal-agent-club/club.sock (0600)
bin/personal-agent-club serve --demo                               # In-memory Conversational Web Hub on http://127.0.0.1:7655
bin/personal-agent-club serve --web --listen 127.0.0.1:7655        # Persistent local Web Hub + Unix socket
bin/personal-agent-club serve --listen 127.0.0.1:7655 --tokens tokens.json
```

| Flag | Description |
| --- | --- |
| `-data DIR` | Data directory (default `~/.personal-agent-club`, mode `0700`; untouched in `-demo` mode) |
| `-key-file F` | Master key file for credential vault (default `<data>/key`, 64 hex chars, mode `0600`) |
| `-socket PATH` | Unix socket path (default `<data>/club.sock`; `none` for TCP only; omitted by default in `-demo`) |
| `-listen ADDR` | TCP listen address (requires `-tokens` unless `-web`/`-demo` is bound strictly to loopback) |
| `-tokens F` | JSON file `{"read": [...], "write": [...], "admin": [...]}` (each token `>= 32` chars, SHA-256 hashed in memory) |
| `-web` | Serve the embedded Standalone Conversational Web Hub on `/` (with strict CSP + loopback `Host`/`Origin`/`X-Ensemble-Web` CSRF protection; without `-tokens` only direct loopback connections carrying this start's one-time local key, from the `?key=` URL in the startup log, are trusted — use `-tokens` behind Tailscale Serve or any reverse proxy) |
| `-demo` | Start zero-config in-memory demo mode with synthetic personal agent fixtures (implies `-web`) |
| `-space NAME` | Default space opened by the standalone Web UI (default `default`) |
| `-poll D` | Background sync interval (default `60s`; `0` disables polling; minimum `15s`) |
| `-demo-echo` | Register the minimal in-memory `echo` provider |

### Other Subcommands

- **`runtime`**: Bridges paired accounts into Persona's `runtime.sock` as selectable main-assistant backends, one connection each, once their owner has agreed to what leaves the computer; what each kind of account can and cannot do is in [docs/assistant-members.md](docs/assistant-members.md) (`personal-agent-club runtime -h`).
- **`import`**: Imports an exported Lark gateway agent-bridge bundle ([docs/import-bundle.md](docs/import-bundle.md)) preserving all IDs and verifying accounts read-only (`personal-agent-club import [-dry-run] BUNDLE.json`).
- **`accounts`**: Reads account metadata, counts, control levels, and quota settings straight from SQLite read-only without locking the directory or opening the credential vault (`personal-agent-club accounts [-json]`).
- **`always-allow`**: Lists (read-only) and revokes the session "always allow" leases of in-page command cards (`personal-agent-club always-allow list [-all] [-json]`, `always-allow revoke -lease aal_… | -session KEY | -account ID | -everything`). Revocation works while the extension or `serve` runs and takes effect from the next card; granting is only ever done on the owner's phone card.
- **`mcp-gateway`** / **`mcp-pair`**: The reverse MCP gateway, a separate sidecar process that lets cloud agents call back into Ensemble (pull work, report status, upload artifacts, request hand-offs) over OAuth 2.1 with one-time pairing codes, and the command that makes a pairing code ([docs/mcp-gateway.md](docs/mcp-gateway.md)).
- **`doctor`**: A read-only self-check of the gateway's deployment: owners and modes of the data directory and `mcp-gateway.db` (+ `-wal`/`-shm`), `PRAGMA quick_check` and schema version, NFS/SMB/synced-folder file systems, the heartbeat, `-issuer` (and a live probe with `-probe`), Tailscale Funnel and the read-only GitHub token file; exit code 0/1/2, `-json` ([docs/mcp-gateway.md](docs/mcp-gateway.md#self-check-doctor)).
- **`version`** / **`manifest`**: Prints the binary & protocol version (`personal-agent-club version`) or the embedded `persona-extension.json` manifest (`personal-agent-club manifest`).

### Data Directory Layout

| Path | Purpose |
| --- | --- |
| `key` | 256-bit hex key sealing `credentials.enc` (`0600`; keep separate from directory backups) |
| `club.lock` | Exclusive owner lock preventing concurrent writers across `serve`, `import`, and extension mode |
| `club.sock` | Default `0600` Unix domain socket |
| `spaces/<space>/club.db` | SQLite WAL store (`agent_accounts`, `agent_sessions`, `agent_messages`, `agent_outbox`, `agent_follow_leases`, settings) |
| `spaces/<space>/credentials.enc` | AES-256-GCM encrypted credentials bound via AEAD AAD to `<space>` (write-only: never returned or logged) |

### Environment Variables

| Variable | Effect |
| --- | --- |
| `PERSONAL_AGENT_CLUB_PROXY` | Explicit proxy (`socks5://`, `socks5h://`, `http://`, `https://`); fails closed if unreachable rather than bypassing direct |
| `PERSONAL_AGENT_CLUB_GROQ_MODEL` | Model used for Groq accounts (default `openai/gpt-oss-120b`) |
| `PERSONAL_AGENT_CLUB_MUSE2API_URL` | Base URL of your self-hosted `muse2api` server (`http://<host>:18610`) |
| `PERSONAL_AGENT_CLUB_MUSE2API_MODEL` | Model alias requested from `muse2api` (default `muse-spark`) |
| `PERSONAL_AGENT_CLUB_ORCA_BROWSER` | `1`/`true`: run the browser providers (Muse, Claude Duet, Gemini Tasks, Dots) on [Orca](https://github.com/stablyai/orca)'s built-in browser, no ego lite needed; `auto`: only when `orca-runtime.json` exists at startup. Accounts use the credential `{"machine_id":"orca-local","backend":"orca-browser","profile_id"?:"<Orca profile id or label>"}` |
| `ORCA_USER_DATA_PATH` | Orca's user data directory holding `orca-runtime.json` (default: Orca's platform default, e.g. `~/.config/orca`) |
| `PERSONAL_AGENT_CLUB_LOCAL_EGO` | `1` (or an `ego-browser` path): run the browser providers on a local ego lite; with the Orca browser too, each account is routed by its credential's `backend` |
| `PERSONAL_AGENT_CLUB_GEMINI_APP` | macOS only: absolute path of [GeminiDock](https://github.com/hejingzhouai/geminidock)'s compiled `gemini-ax-helper`; registers `gemini_app` (under Persona also settable as `gemini_app_helper`; the variable wins, and the extension must run unsandboxed), the Gemini desktop app run in the background (zero focus stealing) as a task agent in a connected project folder. Credential: the folder, or `<account alias>@<folder>`. See [docs/gemini-app.md](docs/gemini-app.md) |
| `PERSONAL_AGENT_CLUB_GEMINI_NATIVE_CLIENT_ID` / `_CLIENT_SECRET` | Google OAuth client used for a `gemini_native` credential that names none (Ensemble ships none of its own). See [docs/gemini-native.md](docs/gemini-native.md) |
| `PERSONAL_AGENT_CLUB_GEMINI_NATIVE_MEDIA` | Where `gemini_native` keeps Nano Banana pictures (default `<user cache dir>/ensemble/gemini-native`; under Persona the extension data directory's `gemini-native/`) |
| `PERSONAL_AGENT_CLUB_GEMINI_APP_STATE` | Directory of `gemini_app`'s conversation pool (`conv_pool.json`; default `~/Library/Application Support/ensemble/gemini-app`) |

#### Orca built-in browser (`orca-browser`)

`serve` reads `<ORCA_USER_DATA_PATH>/orca-runtime.json` (refused unless it is a `0600` file owned by you; a socket Orca relocated into `/tmp/.orca-daemon-<uid>/` is trusted only when that directory is yours with mode `0700`) and calls Orca's `browser.*` RPC over its Unix socket with the runtime's auth token. Each account gets its own Orca tab (per isolated profile when `profile_id` is set), so you can watch it and take over for sign-in, 2FA or human checks (`club.accounts.open_browser`). Site scripts run unchanged in an unprivileged `node` (Node permission model, empty environment) whose `page`/`task` calls cross a loopback pipe guarded by a one-time token; Orca's token never reaches it. Idle tabs are closed in pure Go. The [Orca plugin](integrations/orca) starts `serve` this way for you.

---

## HTTP & Wire Protocol Summary

Over HTTP (`serve`):
- `POST /v1/spaces/{space}/rpc` with `{"method", "params"}` → `{"result"}` or `{"error": {"code", "message", "reason"?}}`
- `GET /v1/spaces/{space}/events` → Server-Sent Events (`event: agentsrc.updated`, `data: {"session_keys"?: [...]}`)
- `GET /health` → `200 ok` liveness probe
- When `-web` or `-demo` is enabled: `GET /`, `GET /assets/*`, `GET /v1/web/meta`, and `GET /v1/tiles/{name}` serve the embedded Web Hub and bundled brand PNGs; tokenless loopback RPC/SSE requests must carry a loopback `Host`/`Origin`, `X-Ensemble-Web: 1` and the local key (its cookie, or `X-Ensemble-Local-Key`); without the key they answer `403` (`local_key_required`) and `/v1/web/meta` says nothing about the club.
- Without `-tokens`, the Web Hub trusts only **direct** loopback connections: the TCP peer must be a loopback IP and the request must carry no reverse-proxy header (`X-Forwarded-*`, `Forwarded`, `X-Real-IP`, `Via`, `CF-*`, `Tailscale-*`, `True-Client-IP`, …). Otherwise its pages, assets, meta and tiles answer `404` and RPC/SSE answer `403`. To reach the Web Hub through Tailscale Serve, cloudflared, nginx or any other proxy, start `serve` with `-tokens`.
- **Security warning:** the proxy-header check only catches proxies that add such a header. A same-host proxy or port forwarder that adds none — nginx's bare `proxy_pass http://127.0.0.1:PORT;`, Go's `httputil.ReverseProxy` with `Rewrite`/`SetURL`, `socat`, nginx `stream`, `ssh -R` — makes a remote caller look exactly like a local browser. What keeps such a caller out is the local key (#128): without it, nothing behind such a proxy gets past `403`. Whoever has the key is the owner, proxied or not, so never paste the startup URL anywhere others can read it; for shared or remote access use `-tokens`. The unix socket (trusted as its owner) and `-tokens` mode do not use the local key.

| Namespace / Methods | Token Level | Highlights |
| --- | --- | --- |
| `agentsrc.status`, `sessions`, `messages`, `search` | `read` | Full Persona `agent_sources` contract + backward-compatible `quota`, `previewText`, `availableModels` |
| `agentsrc.send`, `delete_message`, `mark_read` | `write` | UUID `client_id` deduplication, optional `model` pre-switch, unread settlement |
| All `club.*` methods (`club.info`, `club.live`, `club.accounts.*`, `club.sessions.start` / `interrupt`, `club.leases.*`, `club.settings.*`, `club.outbox.dismiss`, `club.logins.*`, `club.import` / `export`, `club.assistant_sessions.set`, `club.browser.machines`, `club.actions.read` / `resolve`) | `admin` | Account lifecycle, model catalog refresh, live turn state, `FollowLease` grant/revoke, outbox recovery, import/export, browser computers, opening an account's tab (`club.accounts.open_browser`), reading/approving in-page confirmation cards with a fingerprint check |

---

## Repository Layout & Development

| Path | Description |
| --- | --- |
| `cmd/personal-agent-club` | Unified CLI entrypoint: Persona extension (no args), `serve` (`-web` / `-demo`), `runtime`, `import`, `accounts`, `version` |
| `internal/core` | Shared engine: spaces, sync scheduler, outbox, search, quotas, models, browser gate, 5-level control & `FollowLease` |
| `internal/serve` | Standalone HTTP RPC + SSE server, token levels, and loopback Web UI security guards |
| `internal/web` | Embedded zero-dependency Standalone Conversational Hub Web UI (`//go:embed assets/*`) + bundled PNG tile server |
| `internal/demo` | Zero-credential synthetic multi-agent adapters & seeded conversations for `serve --demo` |
| `internal/extension` | Persona extension shell: `pac` source, `ensemble` Inbox connector, declarative UI pages, `club_agent_*` tools, Live Screen |
| `internal/provider` | Adapter interfaces, `browser/` drivers (Gemini, Claude Duet, Dots, Muse), and API providers (`cue`, `grokbot`, `groq`, `muse2api`, `echo`) |
| `internal/store` & `internal/vault` | Pure-Go SQLite WAL + in-memory stores; AES-256-GCM file vault + in-memory vault |
| `integrations/orca` | Ensemble right-sidebar plugin for [Orca](https://github.com/stablyai/orca) |

```sh
make check    # gofmt, go vet ./..., go test -race -count=1 ./...
make dist     # cross-compile linux-amd64, linux-arm64, darwin-arm64, darwin-amd64
make package  # build Persona extension archive under dist/
```

---

## License & Third-Party Attributions

License: not decided yet. Until a license is added, no rights beyond viewing the source are granted.

Third-party attributions:
- Grok Bot round icon (`internal/names/tiles/grok_bot.png`, rendered by `scripts/avatar-tiles.py`): derived from [`grokbot.svg`](https://github.com/lobehub/lobe-icons/blob/master/packages/static-svg/icons/grokbot.svg) in [lobehub/lobe-icons](https://github.com/lobehub/lobe-icons) (MIT License, Copyright (c) 2023 LobeHub).
- ChatGPT favicon tiles (`internal/names/tiles/dots.png`, `chatgpt_work.png`, `chatgpt_chat.png`, rendered by `scripts/avatar-tiles.py`): derived from `chatgpt.com`'s official `favicon.svg` blossom mark.
- Grok Bot generated avatar shape algorithm (`internal/provider/grokbot/avatar.go`): ported from `grok-bot-sdk` (MIT License, RongleCat).
