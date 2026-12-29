# Installing the Persona extension from a local package

This guide installs Ensemble on a Persona hub from a package you build yourself, before it is published
in a market. Everything below runs on the hub's machine, as the user the hub runs as.

## What the package is

`make package` writes `dist/personal-agent-club-<version>.tar.gz` and its `.sha256`. The archive holds one directory,
`personal-agent-club/`, with:

- `persona-extension.json`, and the same manifest as `persona-plugin.json` for hubs from before extensions were
  renamed from plugins;
- `bin/personal-agent-club-<platform>` for `linux-amd64`, `linux-arm64`, `darwin-arm64` and `darwin-amd64`.

There is no source in it. The programs are built with `-trimpath` and without cgo; the packaging script refuses to
pack when a program contains a path of the machine that built it, and the archive's entries carry no owner name or
macOS metadata. The hub needs no Go toolchain or other runtime.

Before installing, check the archive against its hash:

```sh
shasum -a 256 -c personal-agent-club-<version>.tar.gz.sha256   # or: sha256sum -c …
```

To hold the program to the hub's own checks without a hub (manifest and package as at install, handshake, error
codes, every page drawable), run `scripts/persona-test.sh` with a `personad` on `PATH` (or `PERSONAD=/path/to/personad`).

## Persona terminals on the Remote terminal page (unreleased, nwverse/persona#16741)

A Persona hub that offers the `terminal_sessions` extension point gives the Remote terminal page three entries in
place of the old list of blockers. Each one only appears as far as the hub supports it; an older hub keeps the page as
it was and says Persona needs an update.
- **Interactive web terminal.** For an account with a saved SSH target (independent of the cloud task), a row opens
  `persona://ext-terminal/personal-agent-club/acct.<account>.<destination-digest>`. The app asks the owner first, then the program runs
  `ssh -tt` (or `tailscale ssh`) to that target in a real pseudo-terminal (`creack/pty`, `internal/extension/webshell_pty.go`)
  and the hub relays keystrokes and output to that one full device. Full-screen programs work; resizing reaches the
  remote side; closing hangs up the shell. At most four at once. No password or key is stored: the login uses this
  computer's own keys or Tailscale identity, or the owner types it into the terminal.
- **The computer's own terminal.** For the Persona computer an account works on (the browser host on the account page, or a confirmed Link machine on the cloud session page), a row opens `persona://terminal/<machine>`; after the owner confirms, Persona opens its
  own Terminal page for that computer. Nothing passes through Ensemble.
- **One command on the computer without SSH (`machines.exec`).** A command field sends one bounded command (at most
  30 seconds, 16 KB of output) to Persona, which shows the owner an approval card on the phone and runs it on that
  computer only after approval, recording each run or refusal in the extension audit. The page answers at once and
  shows the outcome under Recent runs when it arrives.

New permission: `machines.exec` (granted by name only; every command still needs the owner's approval). New
contribution: `terminal_sessions` (`ssh`). The extension's sandbox must be off for SSH targets, as for the existing
SSH runner. The Go SDK under `sdk/go` is the copy `scripts/gen/sync-sdk.sh` made from Persona (`sdk/VERSION`), which
`go.mod` replaces `github.com/nwverse/persona/sdk/go` with until Persona publishes it.

## What 0.7.69 adds

0.7.65 to 0.7.68 were numbers taken by builds installed on a hub before they were merged; the hub only upgrades to
a newer version, so the first release with these changes is 0.7.69.


- **Gemini Agent (`gemini_agent`).** The one ongoing thread of a Google account's Gemini Agent
  (`https://gemini.google.com/agent`), driven through the paired computer's browser on a tab of its own
  (`pac-gemini-agent`). It reads the thread, including the turns the agent pushes on its own (marked `proactive`), and
  sends into it; stopping a run and answering the agent's approval prompts stay on the web page. The same Google
  account is paired for it on its own (account ids `gemini_agent:<email>`). See `docs/gemini-agent.md`.

## What 0.7.63 and 0.7.64 add

- **Persona terminals on the Remote terminal page.** The interactive web terminal, the computer's own terminal and
  `machines.exec` described above; they need a Persona hub that offers `terminal_sessions` and the `machines.exec` scope
  (nwverse/persona#16741), and an older hub keeps the page as it was.

## What 0.7.62 adds

- **Gemini (native) (`gemini_native`).** The Gemini App reached directly over its own native protocol (gRPC over
  HTTP/2 to `robinfrontend-pa.googleapis.com`), in pure Go: no browser, no Gemini.app, no extra process. Distilled
  from [gemini-app2api](https://github.com/ShawTim/gemini-app2api) (MIT, v1.15.0). Pair it under 我的 AI 助手 › 添加账号
  › 粘贴密钥 with a Google sign-in credential (JSON: an OAuth client and one or up to 8 refresh tokens, or
  gemini-app2api's `state.json` as is; the first sync rewrites it into the minimal form, dropping that file's API
  keys). Models per send: `gemini-neon` (default), `gemini-carbon`, `gemini-hydrogen`, `gemini-neon-search`
  (Google Search / YouTube) and `nano-banana` (picture generation, saved under the extension data directory's
  `gemini-native/` and listed as attachments). Every turn is a temporary chat; the accounts of one credential are
  used in turn and one out of quota or signed out rests while the others answer. A downgraded answer is refused as
  `MODEL_UNAVAILABLE`. The manifest's network list adds `robinfrontend-pa.googleapis.com` and
  `lh3.googleusercontent.com`. **This is not a public Google API: use secondary or family-group accounts.** See
  [gemini-native.md](gemini-native.md).

## What 0.7.61 adds

- **Gemini for Mac (`gemini_app`, macOS only).** With `PERSONAL_AGENT_CLUB_GEMINI_APP` set to GeminiDock's compiled
  `gemini-ax-helper`, the Gemini desktop app becomes a background task agent. Its window is never brought forward. An
  account is a project folder connected in Gemini.app, optionally pinned to one of its Google accounts
  (`user2@/Users/you/work/proj`). Tasks reuse pooled conversations behind four anti-cross-talk guards, and answers are
  read from each turn's own `result-N.md`. When Gemini stops early, `stopped_early` is reported; nothing is continued
  on its own. Elsewhere it is not registered at all. Under Persona the helper's path can also be set in Settings ›
  Extensions › Ensemble (`gemini_app_helper`); the environment variable wins when both are set. Persona sandboxes a
  locally installed extension on macOS, which keeps it out of the home folder (the helper, the project folder,
  Gemini.app's `account_config`). So turn Ensemble's sandbox off first:
  `personad extension sandbox personal-agent-club off`. The pairing page says so when the helper cannot be reached.
  A task that stopped before writing `DONE` is shown idle with `lastTurnError: stopped_early`, never as running. The
  assistant's tools add `last_turn_error` and `turn_hint`, `club_agent_read` reports `state: waiting`, the task
  panel waits on the owner instead of calling it done, and the owner is told once (the dispatching conversation,
  or a phone alert). See [gemini-app.md](gemini-app.md).
- **Gemini's generated images.** A Gemini answer's generated pictures are now kept as attachments with their
  original-resolution address (`lh3.googleusercontent.com/…=s0`), and `club_agent_read` lists them under
  `attachments`. An answer that is only pictures is no longer dropped as empty, and Inbox rows show `[图片] <name>`.
  Persona's own clients do not draw attachment blocks yet (the web shows them as JSON); see PR #144 for what
  `nwverse/persona` would need.
- **Quota refusals in an answer.** When Gemini answers a send with its own usage-limit refusal ("You've reached your
  limit…", "已达到…上限") instead of an answer, the account is shown exhausted (until the time the refusal names, if it
  names one). Sends are then held back instead of going into the same refusal again.

## What 0.7.60 adds

- **New sibling entries appear right after an upgrade (#142).** When a space opens (the extension starting, or a hot
  upgrade), every account that synced successfully before gets the sibling entries its provider now offers at once.
  For example, Claude Duet gets claude.ai chat, Cowork and Claude Code, and ChatGPT Dots gets Codex. Before, they
  waited for the login's next sync, and a browser account is not polled by default (`browser_poll_interval` off), so
  they could stay missing until the owner opened a conversation or tapped Sync now. No page is opened to add them; each
  new entry then syncs once in the background, as a sibling added after a sync does.

## What 0.7.59 adds

- **Four new browser entries.** One claude.ai login now gives, besides Claude Duet:
  - `claude_chat`, its plain chats: listed and read through claude.ai's own conversation API, continued through the
    composer, and new chats started on the model asked for from claude.ai's model selector. A model the picker
    cannot select is refused before anything is typed.
  - `claude_work`, its work-mode (Cowork) tasks: the cloud sessions claude.ai tags `cowork-remote`, read through
    their event stream and started from claude.ai's New task composer.
  - `claude_code`, Claude Code on the web: cloud sessions (`anthropic_cloud`) read through `/v1/code/sessions` events,
    started in the repository (`repo`) and branch (`branch`) asked for, and continued in the session's composer.
  - Claude Duet adds all three as sibling entries, like Dots does for ChatGPT's. Cowork and Claude Code report the
    service's own unread (cleared with `mark_read`) and show tool permission prompts as pending actions.
  - One ChatGPT login also gains `chatgpt_codex`: the cloud Codex tasks of ChatGPT's Codex mode, read through the
    Codex app-server protocol the page itself speaks, and started or continued in Codex mode on a chosen Codex model.
- **`club_agent_start` takes `repo` and `branch`** for providers that can start in a chosen repository (Claude Code on
  the web). Any other provider refuses them instead of starting somewhere else.

## What 0.7.58 adds

- **Short-lock Gemini Task dispatch (#139).** Once a newly started Gemini Task's conversation ID is confirmed in
  `location.pathname` and recorded in `STARTED_KEY`, the post-send wait is bounded to 5s (down from 60s) so
  long-running remote tasks release `browserMachineGate` and the tab sending lease quickly while keeping the full
  wait path when the conversation address has not appeared yet.
- **Busy / needs-attention double-check and route-drift guard (#139).** Before typing or sending into an existing
  Gemini conversation, the browser script checks both the live DOM stop button and Gemini's sidebar task status RPC
  (`MaZiqc`). Conversations paused on a confirmation card (`[3, 5]`) are refused immediately with retryable
  `CodeBrowserBusy` (never typed over or auto-clicked, strictly preserving `AlwaysAllowLease` approval boundaries);
  still-running tasks (`[2]`) wait/refuse cleanly; and `location.pathname` is re-verified right before clicking Send,
  clearing the draft on conversation drift.
- **Slow-response sliding window and safe idle self-heal (#139).** Browser slots track a 5-sample read/probe latency
  median (>15s slow median), consecutive timeout streaks (>=2), and proactive max slot uptime (6h) with a 10m
  cooldown. Degraded slots are closed and rotated only in safe idle windows (never during an in-flight call, a
  `busy` streaming reply, or a `userOpen` Live Screen tab), both via `IdleTabs`/`CloseIdleTab` and under an
  exclusive tab lease before an idle read.

## What 0.7.57 adds

- **Session always-allow leases for in-page command cards (#137).** A new setting, `action_always_allow`
  (**页内命令卡：会话一直允许**), is off by default; while it is off, existing leases do nothing. With it on, the owner
  can grant an always-allow lease on a phone card, through `club_agent_always_allow_grant` or the `always_allow`
  argument of `club_agent_action_resolve`. A lease covers one session or a whole account, for the current
  session (24h at most), a ttl, a number of turns or until revoked. While it holds, development command cards that clear
  the always-allow filter (adb, build/test commands, read-only pipes, ordinary env prefixes, backtick-quoted commands
  on confirm_action cards) can be passed by the hub's guarded auto-confirm instead of the phone. Login/OAuth,
  sudo, deletion, `git push` (incl. `--force`), network and upload commands, credential paths and dangerous env
  never pass. Before each click the lease, the live card fingerprint and the filter are checked again, and the
  lease, mode and card digest go to the audit log. To revoke, use `club_agent_always_allow_revoke` (no card) or
  `personal-agent-club always-allow revoke`.
- **Tighter shared red lines (#137).** Both guarded paths now also refuse inline code hidden in option clusters or
  runners (`node -pe`, `python3 -Ic`, `uv run python -c`), `python -m pip` / `http.server`, more installers
  (`uvx`, `pipx`, `bun x`, `brew`, `apt-get`…), `jq` reading the environment, `pwsh -c`, database shells and
  `openssl s_client`.
- **Tokenless Web Hub needs a per-start local key (#136, closes #128).** Without `-tokens`, `serve` makes a random
  local key at each start and logs the Web Hub URL carrying it; a loopback request without that key is no longer
  treated as the owner's browser.

## What 0.7.56 adds

- **Zero-resident browser tabs (#134, closes #102).** Default tab idle recycle tightens from 90s to 30s with
  `MaxResident` lowered to 1 (configurable via `browser_tab_idle` — `0s`, `30s`, `90s` — or
  `PERSONAL_AGENT_CLUB_TAB_IDLE`). Tabs are closed with `task.finish({ keep: [] })` so cookies and login state
  stay intact, while `busy` streaming replies and `userOpen` Live Screen tabs remain protected (including
  fixing Live Screen tabs previously being reclaimed after 15 minutes).
- **Browser polling off by default (#134).** `browser_poll_interval` defaults to `off` (configurable across
  `off`, `1m`, `5m`, `15m`, `30m`, `60m` with hot reload) while keeping pure API accounts on their 60s poll
  and running a lightweight 10s reaper loop so on-demand tabs are still reclaimed when polling is off.
- **On-demand SWR session refresh (#134).** `lazy_session_sync` defaults to `on`: opening a conversation
  serves SQLite cache immediately and triggers a single-session refresh in the background (45s cooldown,
  extended to 5m for reverse-MCP-paired accounts) only on explicit user-facing opens (`cursor == ""`,
  Web Hub `X-Ensemble-View: open`, inbox details, or manual `club.sessions.refresh`) — internal scans never
  open browser tabs.

## What 0.7.55 adds

- **Cheaper code reads through the reverse MCP gateway (#132).** `ensemble_gh_file_read` answers carry an `etag`;
  sent back as `if_none_match` (or `if_none_match_by_path` in a batch), an unchanged file comes back
  `not_modified: true` without its content and without using the batch's byte budget. Text can also be read by line
  range (`start_line`/`end_line`, with `total_lines` and `next_start_line`), as a symbol outline (`outline: true`:
  names, kinds, line ranges and signatures) or one declaration (`symbol`), for Go, TypeScript, JavaScript, Python,
  Kotlin and Swift. Allowlist, read rate, `untrusted_agent_output` and credential redaction are unchanged.
- **A forced read-only MCP endpoint (#132).** `<issuer>/mcp/ro` takes the same tokens as `/mcp` but lists and runs only
  the read-only tools (inbox, context, GitHub reads), whatever the pairing's tier; every write is refused and recorded
  in the call audit as `read_only_endpoint`. Point a client you never want writing at `/mcp/ro`.
- **A compact tool list (#132).** `?profile=compact` on `/mcp` or `/mcp/ro` lists the same tools with the same input
  schemas and one-line descriptions, about 39% fewer bytes in the client's context.
- `doctor` reports the endpoints, and with `-probe` also checks `/mcp/ro`'s metadata. Details in
  `docs/mcp-gateway.md`. No new permissions or configuration fields; restart `mcp-gateway` with the new binary to
  offer `/mcp/ro`.

## What 0.7.54 adds

- **A card is told again in a new waiting round (#130).** The `ensemble.waiting` wake-up no longer remembers a told
  card fingerprint for a week across rounds: when a session leaves waiting and later asks for the very same command
  again (another repository, another turn), the conversation that handed it the work is woken again. A new round is
  work handed over (send, start, a resolved card), the session's activity moving on, or two minutes out of waiting; a
  pure sync flicker with the same card is still told once. The card's prompt changing under the same `gcf1_`
  fingerprint counts as a new card. The `gcf1_` fingerprint and its pre-click check are unchanged.
- **Event-woken turns can ask the owner (#130).** An assistant conversation woken by an event (no paired device in the
  loop) may now raise the `club_agent_action_resolve` phone card and click once the owner says yes. Tracks that say they
  run in the background (cron, scheduled, job, subtask) are still refused without a guarded credential.
- **Two new settings for in-page command cards, both off by default (#130).**
  - `action_dev_build_whitelist`: `club_agent_action_approve_safe` also accepts local offline builds and tests
    (`./gradlew --offline` build/test/check tasks, `go test/vet/build`, `npm/pnpm/yarn test`, `pytest`,
    `cargo test/check`), with whitelisted development env prefixes and one `cd <dir> &&`. Off, the whitelist is
    exactly the strict read-only one.
  - `action_auto_confirm`: `club_agent_action_resolve` joins `guarded-auto-confirm-v1`. A `run_command` card that clears
    the Go red-line filter, on an account at Auto or a session with a follow lease, may be allowed without the phone,
    once `manager.json`'s `connector_auto_confirm` also lists `club_agent_action_resolve`. See
    `docs/permission-model.md` section 5 for the red lines, the checks in `actions.do` and the policy sample.

## What 0.7.53 adds

- **Google AI Studio (`aistudio`) (#129).** A new browser account: each Google account signed in to the paired
  computer's browser (`/u/<n>`) is added on its own from the Google accounts found there, like Gemini's, and its chat
  prompts on aistudio.google.com (kept in that account's Google Drive) become its conversations. They are read through
  the signed-in page's own requests; a send types into the prompt's composer, checks the model asked for on the page's
  model picker first, waits for the answer and reads the message back from the saved prompt (saving it through the
  page's own menu when the page does not save it by itself). `club_agent_start` opens a new chat on the model asked for
  (`gemini-4-neon` or `Gemini 4 Neon`), never another one. Each Google account has a tab of its own, apart from Gemini's.
  Nothing is typed over a draft of the owner's, and nothing a send typed is left behind as one.
- **New error `DRIVE_ACCESS_REQUIRED`.** AI Studio keeps its chats in Google Drive: an account that has not allowed AI
  Studio its Drive is refused at add and put in error (synced every 15 minutes) until the owner opens
  aistudio.google.com's History page in that browser and taps Allow access; the pages and the assistant's start words
  say so.

## What 0.7.52 adds

- **ChatGPT reads no longer lock up after a 429 (#127).** The conversation list's 429 keeps its own backoff and no
  longer cools every session's read; a sidebar lookup's 429 holds only the lookups back. Lookups always leave two reads
  of the budget to the sessions and wait two minutes after a read cooldown. A session just sent to, or synced on
  demand, is read first and as a priority read (past a spent budget, and through a cooldown once every 20 s). Logs
  say `chatgpt read throttled read=list_429|lookup_429|conversation_429` and the deferred round's cause
  (`cooling strikes=N left=…` or `paced`).

## What 0.7.51 adds

- **Safer tokenless Web Hub (#120).** Without `-tokens`, `serve -web` / `-demo` trusts a request as the local Web Hub
  only over a direct loopback connection with no reverse-proxy or tunnel header (`Forwarded`, `Via`, `X-Forwarded-*`,
  `CF-*`, `Tailscale-*`, …), so a proxy in front of the loopback listener no longer hands out admin.
- **`personal-agent-club doctor` (#121).** A read-only self-check of a reverse MCP gateway deployment: run-as user,
  data directory and database ownership and permissions, file system, SQLite integrity and schema version, heartbeat,
  space, issuer and (with `-probe`) the issuer's `.well-known/oauth-protected-resource`. Exit code 0 / 1 (warnings) / 2 (failures); `-json` for scripts.
- **Owner write freeze and call audit for the gateway (#123).** The 「反向 MCP 网关」 page can freeze every write tool
  and upload (`account_read_only`, kept across restarts, fail-closed) and shows a 24-hour call summary from a
  low-cardinality audit (tool, account, result code, repository; no arguments or contents).
  `club_mcp_gateway_status` reports `write_freeze` and `calls_24h`.
- **Batch GitHub file reads and a result-size bound (#124).** `ensemble_gh_file_read` takes `paths` (1–8 files of one
  repository and ref) sharing `max_total_bytes`; a tool result over 1 MiB is replaced by a valid `quota_exceeded` result.
- **Long-polling `ensemble_inbox_pull` (#119).** Optional `wait_sec` (0–25) waits on the gateway for new inbox items,
  at most 2 waiting calls per account.

## What 0.7.50 adds

- **Deep Research starts really go to Deep Research (#125).** Choosing 深度研究 puts an inline mention into ChatGPT's
  editor; the first message is now typed after it (`keyboard.insertText`) instead of filled over it, and a start
  whose mention is missing or lost is refused (`MODEL_UNAVAILABLE`, cause `tool mention missing` / `lost`) rather than
  sent to the plain model. A read back prefixed with the mention (`$app …`) confirms the start. Syncs keep a start's
  `tool` and `tool_verified` in the session's ref.

## What 0.7.49 adds

- **Funnel clients on their own rate buckets (#118).** Clients reaching the reverse MCP gateway through Tailscale
  Funnel are rate-limited per client, not as one address, and no longer count toward the pairing window's failure
  guard.

## What 0.7.48 adds

- **ChatGPT Work and Deep Research starts on today's chatgpt.com (#117).** The bare home page draws no 聊天 / 工作
  switch, so a new conversation reopens `/?model=auto` (Deep Research `?hints=research`) when none shows within 3 s.
  Deep Research is chosen from the composer's new "+" overlay (plain buttons, matched by
  `data-plugin-impression-id` or the start of their text, clicked with a real pointer); a row clicked without a
  visible mark is sent and noted `tool_verified=false`. The sidebar's hidden menus, always mounted, are no longer
  taken for the model picker's or the "+" menu's.

## What 0.7.47 adds

- **ChatGPT chat / work: no more 429 storms, 6 Pro, Deep Research and Work-mode starts fixed (#116).** One login's
  background conversation reads are paced across its entries (4 at once, then one every 15 s) and each throttle in a
  row doubles their cooldown (2 up to 30 minutes); a sync round logs one `session sync deferred` line instead of one
  429 line per session. A start resolves its model from the last model list (no throttled model-list read), and a
  throttled one is `RATE_LIMITED`, not `UPSTREAM_ERROR`. Chat models the address does not select (6 Pro) are picked
  from the model picker; Deep Research is selected as the composer's 深度研究 tool. The 聊天 / 工作 switch is waited
  for and clicked with a real pointer. `TASK_MODE_UNAVAILABLE` and `MODEL_UNAVAILABLE` are explained for the account's
  own provider (ChatGPT Work is no longer told about Gemini), and failed starts log their cause.

## What 0.7.46 adds

- **The reverse MCP gateway's pairing window, closed by default, and one-click Tailscale Funnel.** Like Bluetooth
  pairing mode, new clients see nothing: while the window is closed the OAuth metadata, registration and
  authorization page, and any `/mcp`, token or upload request without a credential the gateway issued, answer the
  same `404` as a path that does not exist. Paired agents keep calling and refreshing. The 反向 MCP 网关 page opens
  it for 10 (or 5, 30) minutes with a countdown, optionally closing after the first pairing; automatic pairing opens
  and closes its own short window; failed attempts and per-address budgets close it early; openings, closings and
  refusals (per address, once a minute) are audited. The page can also publish the gateway through Tailscale Funnel
  (checks, `tailscale funnel --bg` on 443, 8443 or 10000, the `ts.net` address served beside the old one, made the
  default only when the owner says so). `club_mcp_gateway_status` reports `pairing_window` and `funnel`.

## What 0.7.45 adds

- **Gemini Account Linking iframe, two-hop CSP relay, client retention, and ChatGPT resume fixes (#113).**
  Fixes `page.evaluate` serialization of `__boxChecked` inside `mcpPairPrelude` (enforced with
  `new Function` isolation in the Node harness), completes Google Account Linking'''s cross-origin
  `myaccount.google.com/u/.../accountlinking/usage/notice` iframe via subtree snapshot scrolling and
  strict consent matching, allows `https://gemini.google.com` in `authorizeCSP` `form-action` for
  Google OAuth redirector hosts whose `302` callback relays a second hop to Gemini in Chromium,
  extends DCR `orphanAfter` reclamation to 7 days while retaining 500-client capacity eviction, and
  matches aria-only `Continue connecting` / `继续连接应用` buttons while surfacing `unknown client`
  responses as `stale_client`.

## What 0.7.44 adds

- **Live Gemini DCR & real-page Gemini / ChatGPT reverse MCP auto-pairing (#112 / #111).**
  Adds exact Google redirect hosts `oauth-redirect-sandbox.googleusercontent.com` and
  `oauth-redirect-test.googleusercontent.com` to `DefaultRedirectHosts`, raises `maxRedirectURIs`
  from 5 to 10 so Google Gemini'''s 6-URI DCR payload is accepted, and logs structured
  secret-free rejection warnings in `internal/mcpgw`. Updates connector probing and
  automated pairing for Chinese Gemini `/customize/connectors` (`关联应用` / `创建自定义应用`,
  Consent modal checkbox + `Connect`/`关联`, zero-sized hidden button skip) and ChatGPT
  `/plugins` (`Add`/`添加` menu → `添加自定义 MCP 服务器`, inert element skip, Radix trust
  checkbox, `创建为插件`, delayed `继续连接到 <Name>` modal, and existing sidebar plugin reuse),
  and maps `chatgpt_work` / `chatgpt_chat` siblings to `Ensemble Work` / `Ensemble Chat`.

## What 0.7.43 adds

- **One-click reverse MCP pairing inside every account page and at the top of the gateway page (#110 / #109).**
  Replaces the bare gateway push link in `accountView` with a live `accountGatewaySection` showing real-time
  connection state, inline automatic pairing job progress (`RefreshAfter = 5` while queued or running, with
  manual connector settings links and steps when stopped), a confirmed non-submitting **一键自动配对 /
  One-click auto pair** (**重新一键自动配对 / Auto pair again** once paired) button for browser-pairable
  accounts (Claude, Gemini, ChatGPT) that starts in the background and redraws the account page in place,
  a confirmed non-submitting **生成配对码（手动配对） / Generate pairing code (manual)** button for manual-only
  services (`grok_bot`, `cue`), an honest explanation for unsupported services (`muse`, `groq`, `muse2api`,
  `echo`), and graceful degradation when the gateway is not started or offline. Reorders `gwAccountSections`
  to put **一键自动配对** right below the tier selector and above **生成配对码**, moves `gwAutoPairSection`
  right below gateway status and above the accounts list on `mcpGatewayView`, and adds live online/paired/one-tap
  summary rows to the `HomeUI` and `AccountsUI` gateway entries without duplicating section titles or content.

## What 0.7.42 adds

- **Self-service reverse MCP gateway management, browser auto-pairing, and Claude `/plugins` support (#108 / #107).**
  Adds schema 5 `mcp_gateway_meta` live heartbeat/URL/read-only token metadata, `PairedAccounts`, and atomic
  `RevokeAccountTokens` / `CancelPair` in `internal/mcpgw` (started by `mcp-gateway`), the in-Ensemble
  「反向 MCP 网关」 page (linked from home, 账号, and each account page) for pairing status, one-time pairing
  codes, disconnect, and per-account or global GitHub repository allowlist grants/revokes (each behind
  confirmations), background single-account and global browser auto-pairing with strict issuer-origin checks
  (Claude `/plugins` & `/customize/connectors`, Gemini e-mail pinned, ChatGPT `/plugins`), Claude `/plugins`
  and `/plugins/yours` connector probe recognition, and the read-only `club_mcp_gateway_status` tool.

## What 0.7.41 adds

- **Remote MCP probe diagnostics and repo-tool guidance (#105 / #103).** Adds structured `probe_reason` and
  `probed_url` diagnostics when browser probing cannot verify remote MCP connectors, an idle-tab `newPage`
  fallback for `ego-lite` and backends without `newPage`, Gemini `/apps` alongside `/customize/connectors`
  probing, and `club_agent_repos_list` guidance directing non-Claude providers to remote MCP tools.
- **Reverse MCP gateway GitHub repository proxy (#106 / #104).** Adds fail-closed per-account repository
  allowlists (`mcp_account_repos`, `personal-agent-club mcp-repos list|grant|revoke`, `mcp-pair -repo`), three
  read-only GET-only GitHub tools (`ensemble_gh_repo_tree`, `ensemble_gh_file_read`, `ensemble_gh_issue_pr_read`)
  pinned to `https://api.github.com` with opt-in `-github-ro-token-file`, and the L2 owner-approved write
  proposal queue (`ensemble_gh_propose`, `club_mcp_gh_list`, and `club_mcp_gh_resolve` in `confirm_always`).

## What 0.7.40 adds

- **Reverse MCP gateway (`personal-agent-club mcp-gateway`, `mcp-pair`).** A separate sidecar process, run beside
  Persona with `-data` set to this extension's data folder, that lets a cloud agent call back into Ensemble as a
  remote MCP server: pull the work and context it was given, report status, store text artifacts, upload files on
  one-time tickets, and ask for its work to be handed on. OAuth 2.1 with one-time pairing codes (no static password),
  PKCE S256, an exact redirect-host allow list, hash-only token storage and per-request account checks. It never
  opens the credential vault or takes the club's lock. Design, deployment and security notes:
  [mcp-gateway.md](mcp-gateway.md).
- **`club_mcp_handoff_list` (read) and `club_mcp_handoff_resolve` (write, in `confirm_always`).** The extension
  watches the gateway's hand-off queue. It wakes the assistant with an `assistant.event`, or a phone alert when events
  are not granted. A hand-off moves only on the owner's phone yes, and only if its `handoff_fingerprint` still matches
  the stored request. Unattended calls are refused.
- **`internal/safearchive`.** The path, traversal and secret checks (`SafeRel`, `Within`, `FindSecrets`) are shared
  by the Drive bridge and the gateway. Only the gateway's artifact uploads use its archive extractor
  (`safearchive.Extract`): capped at 30:1 and the account's quota, toolchain configuration and files carrying
  credentials quarantined. The Drive bridge keeps its own extraction and limits (see
  [drive-bridge.md](drive-bridge.md)).
- No new permissions or configuration fields. Without a running gateway, nothing changes: the watcher only reads
  `mcp-gateway.db` once the gateway has created it.

## What 0.7.39 adds

- **ChatGPT favicon icons and Work / Chat / Dots badges.** ChatGPT Work (`chatgpt_work`), ChatGPT Chat (`chatgpt_chat`),
  and ChatGPT Dots (`dots`, when no custom Dot picture is set) now ship bundled offline ChatGPT favicon PNG tiles
  (`internal/names/tiles/dots.png`, `chatgpt_work.png`, `chatgpt_chat.png`, rendered from `chatgpt.com`'s official
  blossom `favicon.svg` in white on `#0D0D0D`, with circular-safe corner badges — an amber briefcase for Work and a blue
  chat bubble for Chat) instead of brown 「工」 / navy 「聊」 letter tiles or a remote Contentful cloud URL. A Dot's own
  custom avatar (e.g. a scaled WebP or public URL) still takes precedence.
- **Clear Work / Chat / Dots distinction across Persona UI without changing Persona App.** On account list rows
  (`我的 AI 助手` and `账号`), where each `row` has a single `Badge` occupied by account status (`正常` / `要处理` / …),
  ChatGPT rows display their mode in `row.Value` (`工作` / `聊天` / `Dots`, English `Work` / `Chat` / `Dots`) right
  beside the status badge in addition to the favicon corner badge. On surfaces with an open badge slot — the Home
  account detail `header.Badges`, the `账号` detail `服务` row, and the `添加账号` rows — they carry native colored
  `wire.Badge` pills (`amber` / `blue` / `teal` on UI v6+, `neutral` tone on older apps).
- No new permissions or configuration fields.

## What 0.7.38 adds

- **Agent sources as plugins.** Providers are now one core interface (`provider.Provider`) plus named optional
  capabilities the core discovers with `provider.As` (a type assertion and the provider's own declaration); every
  built-in provider declares exactly the capabilities it had, so they all behave as before. A separate program that
  speaks the plugin protocol (JSON-RPC 2.0 over its stdin and stdout, `pluginsdk`, protocol version 1) is a provider
  too: put it with its `plugin.json` in `<extension data directory>/plugins/<name>/` and restart the extension, and
  its accounts are paired from the add-account page's new "插件 / Plugins" group. A plugin can declare only quota,
  confirm_send, live_state, turn_state, interrupt, start, models, history and credential_refresh; it cannot take a
  built-in provider's name, has no way to call Ensemble or the hub, gets only the credential of the account a call is
  about, and every write still passes the assistant-control levels, follow leases, guards and the hub's
  confirmations. On Linux with Landlock its program is confined to the system's own directories and its plugin
  directory (it cannot read the extension's data, keys or `~/.persona`); elsewhere it runs unconfined with a
  warning and an "未隔离 / Not isolated" badge, or not at all with `PERSONAL_AGENT_CLUB_PLUGIN_SANDBOX=required`.
  See `docs/plugins.md`; `examples/plugins/echo-agent` is a complete plugin.
- With no plugin installed nothing changes. No new permissions or configuration fields.

## What 0.7.37 adds

- **A send that never went out shows where it was sent, and says it failed.** `agentsrc.messages` and
  `club_agent_read` put the sends not echoed yet (`local:<client id>`) among the session's messages by time, on the
  page whose time they fall in, instead of after the newest message: a failed send of last week no longer sits at the
  bottom of the chat looking as if it had just gone out. A failed one (`local.status: "failed"`, `local.error` its
  code) also carries a second text block (`kind: "send_failed"`) that says 「⚠️ 发送失败：这条消息没有发出去…」, so an
  app that does not read `local.status` yet still shows it as not sent; `club_agent_read` gives `local_status`,
  `local_error` and `local_note` instead of that block. A send the owner cancelled is no longer listed.
- `agentsrc.delete_message` also removes a failed send (what `club.outbox.dismiss` does), so the app's Delete takes a
  failed message out of the chat; a send already cancelled, sent or still unconfirmed is refused as before.
- **A send that fails with nobody waiting is told.** A send that fails after its sender had its answer (a send that
  goes out after a restart, an unconfirmed send the service or a later check finds not delivered) wakes the Persona
  conversation that handed the session work (`assistant.event`, key `ensemble.send_failed:<client id>`), or alerts
  the phone without the message's words when there is none. It is never sent again by itself.
- No new permissions.

## What 0.7.36 adds

- **ChatGPT Work and ChatGPT chat, next to Dots.** One ChatGPT login is now three entries: **ChatGPT Dots** (as
  before), **ChatGPT 工作 / Work** (`chatgpt_work`, the conversations of chatgpt.com's 工作 / Work mode, listed as
  tasks) and **ChatGPT 聊天 / Chat** (`chatgpt_chat`, the plain chats). Once a Dots account syncs, the two new entries
  are added once with its credential and its assistant control; one the owner removes is not added again (they can
  also be paired by hand like any browser account). `club_agent_start` opens a new conversation in the entry's own
  mode and `club_agent_send` continues one; both take `model` (Work: `GPT-6.2 Sol`, `GPT-6.2 Astra`…; chat: `6 Pro`,
  `6.2 Thinking`… or a slug such as `gpt-6-pro`). A model the mode does not offer, or that the page's picker does not
  then show, refuses the start before anything is typed; it never falls back to the other mode or another model.
- The three entries never list the same session (Work is `conversation_origin=tpp`, chat has no origin, Dots are not
  conversations at all) and a read of another entry's conversation answers not found. They share one tab on the
  computer (one slot, one lease, counted once against the resident tab budget), and every read stays on the
  chatgpt.com page the tab shows, so they do not reload each other's page (#46).
- ChatGPT throttles its conversation list on its own, far below what the account may send (live: the list answered
  429 for hours while `/wham/usage` showed the account allowed at 0% and a conversation still read fine). So the
  entries no longer depend on it: each reads it at most every 10 minutes (backing off 10→20→…→60 minutes after a 429),
  and in between learns new conversations from the links the page's own sidebar already shows, looking each new one
  up once by its id (not throttled) to tell Work from chat. The page no longer retries a 429 by itself, and reads
  send the page's device id (without it the list answers 429 at once).
- A start knows its new conversation without any list: from the page's address (`/c/<id>`), the `conversation_id`
  the send's own answer streams back, or the new link in the sidebar (Work mode may keep its address for a while).
  Once the page shows it, the start is sent even if the message does not read back yet, and the entry lists it at
  once. Only a real conversation id (a UUID) counts: chat mode first routes a new conversation to a placeholder
  `/c/local-…`, and a start that saw nothing else answers `START_UNCONFIRMED` rather than a made-up session.
- A 429 on a read (ChatGPT's lists, a conversation, the models; Dots' list and rooms) is a read's own limit
  (`provider.Error.ReadLimit`): it no longer shows the account as exhausted nor refuses `club_agent_start` /
  `club_agent_send` with 「额度已用尽」. A 429 on a send still does. A sync skips only the session whose read was
  throttled (the others are read) and records no account error for it; after one, the login's background reads ask
  nothing for 2 minutes, so a burst does not keep ChatGPT's throttle tripped. A start asked for by the owner retries
  its model lookup once instead.
- Unread (0.7.35): ChatGPT's own conversations expose no unread mark, so the Work and Chat entries keep
  `platform_unread` unknown and never clear anything in ChatGPT; only Ensemble's own `unread` moves for them. Dots, on
  the same login and tab, keeps its rooms' marks as before.
- No new permissions or configuration fields.

## What 0.7.35 adds

- **Two unread states per conversation, and a setting for how they follow each other.** Each conversation now keeps
  Ensemble's own unread count (as before) next to the unread state the service's own app shows, read in the same list
  request a sync already makes — Open Lark keeps a chat's local read position next to Feishu's the same way:
  - Gemini: each conversation's and task's unread badge (`MaZiqc` row index 6, `[null, 1]` while unread).
  - ChatGPT Dots: the room preview's `last_read_at` against its newest item (`include_room_preview=true`).
  - Claude Duet: a sidebar channel's `new-dot`, with its `unread_count` (the main chat is not read).
  - Grok Bot: each bot's `unreadCount` (`ListGrokBotAgentStatuses`), on its main session.
  - Muse: a side chat row's `hasUnread`.
  - ChatGPT chats, Cue (Manus), Groq and muse2api keep no unread state of their own; theirs stays unknown.
- `club_agents_list` shows both: `unread` (Ensemble's), `platform_unread` and `platform_unread_since` (the service's,
  left out while unknown), each account's `platform_unread` support (`read_and_clear`, `read`, `none`) and the
  mode in force (`unread_sync`); `agentsrc.sessions` carries `platformUnreadCount` / `platformUnreadAtMs`.
- **New setting 「未读状态怎么和各 AI 网页/App 同步」 (`unread_sync`)**: `two_way` (default), `platform_to_ensemble`,
  `ensemble_to_platform`, `independent`. Two-way is the default because the owner asked for one unread state across
  Ensemble and the apps, and the clearing it adds is light: only for a conversation the service shows unread when it
  was read in Ensemble (`mark_read` or a send), one request from the signed-in page (Gemini `MUAZcd` on
  `unread_metadata`, Dots `POST …/rooms/<room>/read`, Duet `POST …/channels/<chan>/mark_read`, Grok Bot
  `SetGrokBotAgentClientState {markRead}`; Muse, which has no read call, opens the thread page once), at most one
  every 10 seconds and 60 an hour per account, never a message sent, a conversation changed or a page reloaded over
  and over. A read on the service clears Ensemble's unread only for what had come by the time the list read it; a
  newer reply stays unread. Muse is read from the thread's own page, so a sync's read clears Muse's mark itself and
  Muse's "read" is never taken as the owner's.
- The store adds `agent_sessions.platform_unread` / `platform_unread_at` without a schema version bump: 0.7.34 and older still
  open it (its rows read "unknown" again until the next list).
- No new permissions.

## What 0.7.33 adds

- **Muse approvals in its status panel reach Persona's approval card.** Muse's permission requests (a command for its
  computer, a site, a message to send) wait in the right-hand status panel's 批准 / Approvals tab, not in the chat, and
  were never seen. The panel (collapsed to its drag handle, `hatch-status-panel-*`) is now opened on its approvals tab,
  collapsed details expanded, and each pending approval read as a structured card: command, kind, summary,
  `card_fingerprint` and the safe-command verdict, like Gemini tasks. The session shows as waiting (「等确认」), a side
  chat whose row says it needs approval too, so `club_agent_read` / `club_agent_action_inspect` return
  `pending_action` and Persona asks on the phone.
- `club_agent_action_resolve` clicks that approval's own 允许 (allow once, never 始终允许 / always allow) or 拒绝
  after checking its fingerprint again; with several approvals it clicks only the one whose fingerprint matches,
  paging a deck of them when the panel shows one at a time. Opening the panel and switching its tab never click a
  decision, and a sync opens it only when a count or "needs approval" says one waits.
- When no card is recognized, `club_agent_action_inspect`'s `page_buttons` now also carries `status_panel`: the
  panel's subtree (data-testid, role, aria-*, data-state, button labels) for diagnosis.
- No new permissions or configuration fields.

## What 0.7.28 adds

- **A Gemini account paired before multi-account support is found on its own `/u/<n>`.** A legacy Gemini account
  pinned to the Google e-mail it was paired as used to be read on the browser's default account (`/u/0`) only, so once
  another Google account signed in first in the same browser (the pinned one moving to `/u/1`, `/u/2`, …) it was
  reported as signed out. It is now looked up by e-mail across `/u/0`…`/u/7` like accounts added since, the index it
  was found on is kept for its next runs, and reads, sends, new tasks, the remote computer, models, quota and
  connector settings all go to that index; a page of any other account is still refused. Its tab space and stored
  conversation ids are unchanged.
- An empty slot between signed-in accounts (`/u/1` signed out of, `/u/2` signed in) no longer stops discovery or the
  lookup early, and the account e-mail and name are read from localized account buttons (Chinese
  `Google 账号：…`, full-width brackets, name and e-mail on separate lines) as well as the English one.
- No new permissions or configuration fields.

## What 0.7.27 adds

- **The conversation that handles a card hears of the next one.** `club_agent_action_resolve` and
  `club_agent_action_approve_safe` on a page card now record the calling conversation as the session's origin (0.7.26
  recorded it only for `club_agent_start`, `club_agent_send` and a reply-text choice), so the session's next waiting
  card is told to that conversation with `assistant.event` rather than as a phone alert.
- No new permissions or configuration fields.

## What 0.7.26 adds

- **A session waiting for confirmation is told at once.** When a session turns to waiting (a confirmation card on
  its page, a permission or choice card), the Persona conversation that handed it the work (`club_agent_start`,
  `club_agent_send`, or a choice sent back with `club_agent_action_resolve`: the calling conversation's id the hub puts
  on `tools.call`) is woken with the hub's `assistant.event` (severity `warning`, key
  `ensemble.waiting:<session_key>`). The event carries `session_key`, the session's title, the card's summary (and
  command or options when the page could be read), `card_fingerprint`, `safe_eligible` and the `todo_id` the work was
  handed with. A session no conversation handed work to (active within the last 6 hours), or whose conversation is gone
  (`not_found`), or when `assistant.events` is not granted, gets a phone alert through the hub's notify route instead
  (the service's name only, nothing of the chat). Each `card_fingerprint` is told once; a waiting state whose card
  could not be read is told once until the session leaves waiting; a card handled and followed by a new one is told
  again. Origins and what was told are kept in `wait-notify.json` in the extension's data directory.
  - **New permission `assistant.events`**: an upgrade asks for consent again.
  - `engines.persona` is now `>=202612010000`: hubs built from 2026-12-01 know `assistant.events` and route
    `assistant.event` to a `conversation_id` (nwverse/persona#18969, merged 2026-11-30). An older hub refuses the
    install, since it does not know the permission.

## What 0.7.25 adds

- **Choices at the end of a reply are a pending action.** Muse's web page draws its quick replies as plain lines at
  the end of its answer (no buttons: checked live on 2026-12-03, `club_agent_action_inspect` saw only its toolbar
  icons). Such a list — `A：…／B：…`, or now also 2–6 bare short lines right after a line that asks for a choice
  ("你点一下想怎么弄就行") — is returned by `club_agent_read` and `club_agent_action_inspect` as
  `pending_action` `{kind: "choice", source: "reply_text", options, card_fingerprint: "tcf1_…"}` for any account.
  `club_agent_action_resolve` with `decision: "option:N"` sends that option back into the chat as the owner's reply
  (phone confirmation, the session's send guards, and the fingerprint re-checked against the latest reply). The Inbox
  buttons and the task panel's 等你确认 read the same lists.
- The task panel keeps nothing when the hub gave it nowhere to report (no `todos.write`).
- No new permissions or configuration fields.

## What 0.7.24 adds

- **Ensemble work on Persona's to-do panel.** Work the Persona assistant hands an account (`club_agent_start`,
  `club_agent_send`) is one run on a to-do, reported through the hub's generic external-run binding
  (`PUT /api/v1/todos/{id}/external-run`, nwverse/persona#16160): 启动中 / 工作中（its latest line）/ 等你确认 / 启动失败 /
  已停止（额度用尽、登录过期、电脑离线、账号已暂停…）/ 完成. Both tools take an optional `todo_id` to put the run on
  the assistant's own task; otherwise one to-do per session is made and reused while it is open. A terminal run is
  final; the next dispatch to the session links a new run. Needs the hub's `todos_v2`; without it (or without the
  scope) the panel turns itself off. New setting `task_panel` (default on); runs are kept in `task-panel.json` in the
  extension's data directory.
  - **New permission `todos.write`**: an upgrade asks for consent again.
- **An old unconfirmed send no longer blocks its chat.** Before a write to a session with an unconfirmed send,
  Ensemble syncs that session at once, asks the provider when it can confirm, and looks for the message (whitespace
  folded) among the chat's own messages: found, it is sent; still not found after 2 minutes, it is closed as failed
  (`UNCONFIRMED_SETTLED`, never sent again) and the new message goes out. Only a new message with the same text as an
  unconfirmed one stays blocked (the duplicate the guard is for). No more "Sync now" on the account page.
- **Muse's cards, like Gemini's.** Permission cards (approve a Google sign-in, …: an allow / deny pair) and choice
  cards (text buttons after the owner's last message) are read with `club_agent_action_inspect`, returned by
  `club_agent_read` whenever Muse spoke last, and resolved with `club_agent_action_resolve` (`allow`, `deny`, or
  `option:N` for a choice card; fingerprint re-checked right before the click; phone confirmation as before). A card
  in Muse's main chat marks the session `waiting` at every sync, so the to-do panel shows 等你确认. When no card is
  recognized, `club_agent_action_inspect` lists the buttons it saw (`page_buttons`) for diagnosis.

## What 0.7.23 adds

Fixes three defects a polling loop over Gemini Tasks hit.

- **`club_agent_read` no longer loses a long answer silently.** The Gemini page used to cut the newest oversized answer
  to 10000 UTF-16 units with no flag (and drop older answers that did not fit) while `has_more` stayed `false`.
  - The page now reads oversized answers in byte-bounded parts (at most 8 extra runs per sync, resuming on the next
    sync from what is already stored; a stored partial is checked against the live text before it is continued).
    Dots and the other sites mark a cut message `truncated` instead of slicing it silently.
  - Each message carries `id`, `chars` and, when not whole, `truncated`, `total_chars`, `next_offset`; a message
    still incomplete at the source says `incomplete_at_source`. New optional params `max_chars`, `message_id`,
    `offset`; the result says `has_more_text` when some message can be continued with `message_id` +
    `offset=next_offset`. `has_more` keeps its meaning (older turns).
  - The store never replaces a full message with a later truncated capture. The runtime relay marks a cut tool result
    with `[truncated]`.
- **Two Gemini accounts no longer cross.** Legacy (unscoped) Gemini credentials are pinned on first sync to the Google
  account they were paired as (`pinned_email`, written with an atomic vault compare-and-put); every Gemini script path
  (list, read, send, start, pending actions, computer, quota, models, MCP settings) fails closed with an account
  mismatch instead of reading another signed-in account, and a legacy tab no longer stays on `/u/1+`. Pairing a Gemini
  account without discovering it first is refused. Note: each account has its own `main` session titled «Gemini»;
  compare sessions by `session_key`.
- **`club_agents_list` is lighter and precise.** `title` and the follow lease's `session_title` are capped at 120 字
  (`title_truncated: true`); Gemini sidebar titles longer than 80 字 (a first message, not a name) show the started
  task's title or the first line cut to 40 字. New optional `session_keys` (up to 200, exact, combined with `provider`
  and `query`) answers only those sessions and lists keys not in your view under `missing_session_keys`.
- No new permissions or configuration fields.

## What 0.7.22 adds

- **Remote MCP connectors, GitHub's official remote MCP first** (`https://api.githubcopilot.com/mcp/`): let a cloud
  agent read and write the owner's repositories live instead of carrying a snapshot through Drive. See
  [remote-mcp.md](remote-mcp.md) for the Provider × Remote MCP matrix and its sources.
  - New tools: `club_agent_mcp_list` (read: matrix, per-account level and state; with `account_id` a read-only probe of
    the agent's connector settings page) and `club_agent_mcp_connect` (write, in `confirm_always`, denied unattended:
    opens the settings page in the account's browser and answers `state=needs_oauth` with the steps; never signs in,
    never fills or asks for a token, password or client secret).
  - `club_agent_start` / `club_agent_send` take `mcp_repos` and `mcp_server`: the message ends with the connector,
    the repositories and an explicit "call a GitHub MCP tool first, stop if it is not connected" line for connectors
    left idle. Refused (`state=unsupported`) for agents without remote MCP.
  - Probes: Claude Duet (`claude.ai/customize/connectors`), Gemini (`/u/<n>/apps`), ChatGPT Dots (`chatgpt.com/plugins`)
    in the paired browser; Cue through Manus's `GET /v2/connector.list` with its existing key. Grok Bot is guided only.
- No new permissions or configuration fields (the probes use hosts already allowed).

## What 0.7.21 adds

- **Workspace / Drive Bridge (Phase 1 MVP)**: hand a local project to a Gemini Task through Google Drive, and bring
  its results back, without either side reading the other's disk. See [drive-bridge.md](drive-bridge.md).
  - New tools: `club_drive_list` (read), `club_drive_bind`, `club_drive_sync_in`, `club_drive_pull_out` (writes, all
    in `confirm_always`; the card shows the dry run: file count, total size, exclusions by reason).
  - `club_agent_start` / `club_agent_send` take `drive_refs` (`[{binding_id, snapshot}]`), refused unless the
    binding's Google account is the target account's.
  - Standalone: `personal-agent-club drive bind|list|sync-in|pull-out|unbind` (writes need `-yes`).
  - rclone is an external CLI (`rclone` on `PATH`, or `$PERSONAL_AGENT_CLUB_RCLONE`); nothing new is linked in.
- New network permissions: `www.googleapis.com`, `oauth2.googleapis.com` (rclone's Drive API and token refresh).
  No new configuration fields.

## What 0.7.20 adds

- **Gemini Tasks in-page confirmation cards (`Run Command`: Allow / Don't allow), session run-status propagation, and remote approval.**
  - **Session run-status propagation (`running` / `waiting` / `idle`)**: Gemini `MaZiqc` task states (`[2]=running`, `[3,5]=waiting`, `[4]=ready` → `idle`) are now normalized and propagated end-to-end across `provider → store → core → protocol.Session (agentsrc.sessions / agentsrc.messages) → club_agents_list / club_agent_read` instead of being dropped in `sessionView`. Sessions waiting for user confirmation surface `status: "waiting"`, `waiting_for_confirmation: true`, and any cached `pending_action_summary` / `pending_action_fingerprint`. `hNvQHb` candidate parsing also replaces raw `googleusercontent.com/action_card_content/*` placeholder URLs with an explicit pending-action marker.
  - **Structured card inspection & anti-TOCTOU fingerprint**: `internal/provider/browser/gemini_task.go` adds read-only DOM extraction for active in-page confirmation cards (heading, command body, prompt, Allow / Don't allow buttons across English and Chinese locales) and computes a deterministic `card_fingerprint` (`gcf1_<32hex>`, bit-for-bit identical in Go and in-page JS) from session ID, action kind, and normalized command text. `ResolvePendingAction` re-verifies the live page's `card_fingerprint` right before clicking and aborts with `FINGERPRINT_MISMATCH` / `NO_PENDING_ACTION` if the card changed or disappeared.
  - **Two-tier approval tools in Personal Agent Club**:
    - `club_agent_action_inspect` (read tool) and `club_agent_read` (auto-probing when `status=waiting` or an action-card marker is present) expose structured `pending_action` metadata including `card_fingerprint`, `safe_eligible`, and `safe_reason`.
    - `club_agent_action_resolve` (write action, pinned in `confirm_always` in `persona-extension.json`) lets the owner approve (`allow`) or reject (`deny`) any pending card via a Persona phone confirmation card displaying the live verified command and session. Never bypassed by `follow` or `auto`, and denied in unattended tracks.
    - `club_agent_action_approve_safe` (write action, Go-whitelist-gated) allows auto-approving only strictly read-only, single-command, non-destructive, non-network, non-credential-reading commands vetted deterministically by Go (`core.EvaluateSafePendingAction`) with live fingerprint verification before clicking; all other commands are refused with `UNSAFE_ACTION` and directed to `club_agent_action_resolve`.

No new permissions or configuration fields are added.

## What 0.7.19 adds

- **Fix consecutive Gemini task starts failing with `UPSTREAM_ERROR` while an earlier task is still running.**
  Previously, `club.sessions.start` waited 30 seconds in `waitIdle(30000)` and aborted with `{ error: "busy" }`
  whenever a previously started long-running Gemini Task was still active in the account's browser tab (with
  Gemini's stop button mounted), mapping `"busy"` to a misleading `UPSTREAM_ERROR`.
  - Because Gemini Tasks run asynchronously on Google's backend, `club.sessions.start` now records the prior
    conversation IDs (`prevConvID` from the current URL/pathname plus previously started task IDs) and switches
    directly to `/u/<n>/app` (or `/app`) in the same tab—without opening extra Chromium tabs or clicking stop—so
    consecutive tasks start cleanly with minimal memory overhead.
  - Hardens new-task preparation and discovery: verifies the tab left the previous conversation (retrying `/app`
    navigation once and failing closed before typing if still stuck), strictly excludes `prevConvID` and `__mainID()`
    when detecting the new task ID, checks sidebar plain-chat listings (`[1]`) as a fallback when Gemini delays
    updating `location.pathname`, closes any lingering expanded model menu when already on the target model, and
    broadens Gemini's stop-button selector (`gem-icon-button.stop button`) across locales.
  - Maps `"busy"` and pre-send page/selector timeouts to retryable `BROWSER_BUSY` instead of generic `UPSTREAM_ERROR`.

No new permissions or configuration fields are added.

## What 0.7.18 adds

- **Fix Gemini model picker mismatch and filter Thinking level items.** Gemini's redesigned model menu combines model
  descriptions and versioned labels in a single menu item (such as `Code & complex work 4 Carbon` /
  `代码和复杂工作 4 Carbon`, `Deeper analysis 4 Neon`, `Everyday help 4 Hydrogen`, `Auto Adapts to your needs` /
  `自动 根据你的需求调整`) and appends a **Thinking level** / **思考等级** section (`Low` / `Medium` / `High`,
  `低` / `中` / `高`) inside the same popover, while the composer pill button displays the short model name
  (`Carbon`, `Neon`, `Hydrogen`, `Auto` / `自动`). Previously, `available_models` swept in the concatenated menu labels
  and Thinking level tiers, and post-click verification compared the pill's short name against the full label, falsely
  failing with `MODEL_UNAVAILABLE`.
  - Model extraction now resolves selectors in priority order (avoiding Angular Material's outer menu-item text wrapper),
    extracts clean short model names and descriptions for `available_models`, and filters out **Thinking level** /
    **思考等级** headers and tier controls without affecting legacy model names such as `Thinking`.
  - Model matching and post-click verification accept both clean short names (`Carbon`, `Neon`, `Hydrogen`, `Auto` /
    `自动`) and previously saved full menu labels (English and Chinese, including cross-language saved defaults) while
    continuing to fail closed with `MODEL_UNAVAILABLE` for missing, mismatched, disabled, or Thinking-level targets.
  - Splits in-page DOM helpers into focused button/match/menu bundles to keep generated browser scripts compact.

No new permissions or configuration fields are added.

## What 0.7.17 adds

- **Live Screen guidance and one-tap verification page launch for browser blocks.** When a browser-backed account
  (Gemini, ChatGPT Dots, Claude Duet, Muse) is blocked by a human verification (`HUMAN_CHECK_REQUIRED` / CAPTCHA) or
  signed-out state (`AUTH_FAILED`) on a bound remote computer, the account detail page, the Home page's "Needs you"
  next-step row, and failed browser pairing views now display the bound computer's Live Screen status (`Online` /
  `Offline`, naming the computer by display name only) and exact Persona navigation path (**Machines › `<computer>` ›
  View Screen**). When that computer is online, the account detail page also provides a one-tap **Open check page on
  `<computer>`** / **Open sign-in page on `<computer>`** button that navigates and focuses the service's page (including
  the account's exact `/u/<n>/app` tab for multi-account Gemini) in that computer's browser without recycling the tab,
  so the verification page is ready as soon as you enter Live Screen.
  - *Persona extension UI protocol note:* Persona's current extension UI validator (`wire.CheckView`,
    `extmgr.checkOpenURL`, iOS `ExtensionViewModel.opens`, Web `extension-ui.ts`) restricts `LinkComponent` and
    `ActionResult.open_url` to `https://`, `persona://settings/extensions/<own-id>`, and `inbox_item` source URLs, and
    rejects `/screen/<machine_id>` and `persona://screen/<machine_id>` with HTTP 502. Ensemble never emits unsupported
    screen URLs so every view stays valid across iOS and Web.
- **Fix Gemini multi-account pairing failing with "The extension returned a view this app cannot display" (`HTTP 502`).**
  Previously, selecting multiple discovered Google accounts (e.g. 2–5 accounts) and tapping **Add selected** ran
  `Verify` and a full synchronous initial sync (`ListSessions` + `ListMessages` + `ListModels`) sequentially for every
  account, easily exceeding Persona Hub's 20-second `ui.action` timeout (`502 plugin_failed` → localized as
  `扩展返回的界面无法显示`) while the uncancelled goroutine continued inserting accounts into SQLite. Multi-account
  batch pairing now verifies selected accounts strictly serially (with a 15s UI deadline budget and a single
  lightweight `MaZiqc` check per account), runs initial syncs asynchronously (`async_sync: true`) in the background,
  deduplicates selections, guards concurrent account inserts, and enforces `wire.StateMost` (16 KiB) and
  `wire.StringMost` (2000-rune) bounds on page state and notice rows.
- **Per-machine browser serialization, cross-account staggering, and interactive-first priority.** Browser-backed
  accounts sharing the same computer's browser (especially multiple Gemini accounts on one Mac) now pass through a
  per-machine priority scheduler (`browserGates`): background polling syncs, quota reads, and model refreshes run
  strictly one account at a time with a 10-second cross-account stagger gap to prevent concurrent tab bursts against
  `ego lite` and Google `/sorry` anti-bot challenges. User-initiated interactive actions (**Check again**, **Sync
  now**, **Refresh models**, sending messages, starting tasks, opening verification pages) preempt queued background
  syncs without waiting on background stagger, avoid redundant double-syncs on idle accounts, and enforce a 15-second
  UI budget so taps always return an explicit View and Toast.
- **Accurate browser error classification & self-healing task-space recovery (`BROWSER_BUSY` / slot rotation).**
  Browser script timeouts and busy tab/channel waits now classify as `BROWSER_BUSY`, while `ego-browser` execution
  failures on a reachable computer (such as `"ego-browser 没有给出结果"`) classify as `UPSTREAM_ERROR` rather than
  `NETWORK_ERROR`, and when `browser.machines` confirms the bound computer is online the UI never falsely reports that
  the computer is unreachable. When a persisted `ego-browser` task space becomes wedged or orphaned and returns no
  result, Ensemble automatically rotates the slot (`<slot>-r<n>`, within Persona's 32-character slot rule) and retries
  safe read/open operations once on the fresh task space while preserving cookies and origin-wide `localStorage` (and
  rotates without auto-retrying on writes to preserve no-double-send safety). All generated browser scripts are
  syntax-checked against Persona's strict `AsyncFunction` wrapper via `node` in unit tests.
- **Unified clean account list titles with full emails in subtitles.** Gemini accounts now display concise titles
  (`Gemini · <Name>`, numbered `(1)` / `(2)` when names collide, without appending `(<email>)` into the title) and show
  the full Google email cleanly in list subtitles and the detail page's **Email** row—including existing accounts
  stored with `Name (email)` from `0.7.15`/`0.7.16`.

No new permissions or configuration fields are added.

## What 0.7.16 adds

- **Grok Bot's official round icon.** Grok Bot's default avatar (`internal/names/tiles/grok_bot.png`, regenerated by
  `scripts/avatar-tiles.py`) now uses the official circular `grokbot.svg` from `lobehub/lobe-icons` (MIT License,
  Copyright (c) 2023 LobeHub), rendered in white on `#191919` with uniform margin so circular and rounded-square
  avatars stay crisp and unclipped across both light and dark themes on Persona Web and iOS, without relying on an
  App Store artwork URL.

## What 0.7.15 adds

Multiple Google accounts signed in to the same browser can now be paired and driven independently for Gemini:
- **Multi-account discovery & independent binding.** On Gemini's pairing page, choosing a computer discovers every
  signed-in Google account on `gemini.google.com` (`/u/0/`, `/u/1/`, `/u/2/`, …) inside an isolated probe slot
  (`pac-gemini-probe`) without disturbing active account tabs. You can see each account's name, Google email, and
  whether it is already connected, then select one or more accounts to pair independently (deduplicated by
  `gemini:<email>`).
- **Strict `/u/<n>` routing, drift healing and anti-cross-account guard.** Every Gemini operation (chat sync, message
  reads, sending, `club_agent_start` Task mode, `/u/<n>/usage?hl=en` allowance checks, remote computer status and
  WebShell) runs in a dedicated per-account browser tab slot (`pac-gemini-<hash>`), prefixes `batchexecute` RPCs with
  `/u/<n>/_/BardChatUi/data/batchexecute`, verifies the active page's signed-in email before reading or typing, and
  automatically relocates the account if Google's `/u/<n>` index shifts. If the target Google account is no longer
  signed in, the call fails closed (`AUTH_FAILED`) instead of operating on another account.
- **Per-account `localStorage` isolation with smooth upgrade.** `ensemble.gemini.main`, `ensemble.gemini.tasks` and
  `ensemble.gemini.computer` are scoped per account email hash (`ensemble.gemini.<kind>.<hash>`), while existing
  single-account bindings continue working and `/u/0` migrates existing keys once without ever leaking them to `/u/1+`
  accounts.
- **Clear Google email display everywhere.** Gemini accounts show their Google email alongside their display name
  (`Gemini · Name (email)`) across pairing candidates, Home, Overview card, Accounts list, account details, and
  `club_agents_list` (which also exposes `email` and filters by email via `query`), including existing upgraded
  accounts.
- **Gemini model discovery, account default model, and per-task / per-message model selection.** Each Gemini account
  can read its available models and current selection from the page's model picker (`bard-mode-menu-button`, e.g.
  `Hydrogen`, `Carbon`, `Pro`) via `club.accounts.models` or the account page's **Refresh models** button, configure a
  per-account **Default model** (`default_model`), and pass `model` explicitly in `club_agent_start` (Task mode) or
  `club_agent_send` / `agentsrc.send`. When a target model applies, Ensemble switches the model picker after entering
  Task mode and verifies the selection before sending; if the model is missing, disabled, or fails to stick, it refuses
  with `MODEL_UNAVAILABLE` instead of silently sending with the wrong model. `club_agents_list` surfaces
  `default_model`, `current_model`, and selectable `available_models`.

No new permissions or extension configuration fields are added by the multi-account/model work.

The same release restores the confirmation floor and adds guarded conditional auto-confirm for the 5-level control
model:
- **A hard confirmation floor.** `club_agent_send`, `club_agent_start`, and `club_agent_interrupt` are pinned in the
  `club` connector's `confirm_always` alongside the always-confirmed repository, action-resolve, Drive, and MCP
  actions, so a broad `connector_gate` allow rule cannot let `confirm`-level sends, starts, interrupts or repository
  writes skip the phone (`club_agent_action_approve_safe` stays outside `confirm_always`, guarded deterministically by
  the Go read-only command whitelist).
- **A minimum hub build that supplies the attended-client signal.** The manifest now requires
  `engines.persona >=202611281436`. Persona build numbers are UTC `YYYYMMDDHHMM`; `origin_device_id` reached connector
  call context in `ea12d32f6ffdf755781c98eb326fb876d93fa06a` at `2026-11-28 14:35:15 UTC`. The first whole build minute
  that cannot predate that commit is `202611281436`, so hubs in the older version window refuse the install instead of
  installing and then denying every write for lack of a live-client signal.
- **Guarded conditional auto-confirm.** For `auto`, or `follow` with an active lease on the exact session, Ensemble can
  now answer the hub's `guarded-auto-confirm-v1` negotiation with a short-lived, one-use token bound to the action and
  raw arguments. It is honored only when `manager.json` also has a matching `connector_auto_confirm` policy. Without
  that policy an attended call with a verified live device still asks on the phone. A write with no positive live-client
  signal (scheduled/background work, an older hub without `origin_device_id`, or an otherwise unattributed caller) is
  classified unattended and refused, not completed by a card.
- **Lease accounting matches the real bypass.** A follow lease turn is consumed only when an auto-confirm token is
  accepted. A card-confirmed send does not consume the lease. Background follow writes require a valid auto-confirm
  credential instead of incrementing a lease just because a card could not have appeared.

The opt-in policy names the exact extension, connector and actions (it is off by default):

```json
{
  "connector_auto_confirm": [
    {
      "name": "Ensemble guarded writes",
      "extension": "personal-agent-club",
      "connector": "club",
      "actions": ["club_agent_send", "club_agent_start", "club_agent_interrupt"],
      "min_version": "0.7.15",
      "max_ttl_seconds": 120
    }
  ]
}
```

Repository authorization/binding remains phone-confirmed and owner-only management stays unavailable to the assistant.
See `docs/permission-model.md` for the full order of checks and fallback behavior.

## What 0.7.14 adds

The assistant can hand Gemini work that needs its remote computer:
- **`club_agent_start` starts a Gemini task in Task mode.** `club_agents_list` now says `can_start` per account (and on
  each of its sessions): `true` for Gemini Tasks (and the demo agent), `false` for agents that cannot open a session,
  where `club_agent_start` is refused in words before anything is asked. A Gemini start opens a new conversation, selects
  the composer's 任务 / Tasks switch (`chat-spark-toggle` `data-value="40"`, checked to be pressed), sends the first
  message there and answers the new task's `session_key` (`kind: "task"`); `club_agent_send` continues it and
  `club_agent_read` reads Gemini's answers, which run on its remote computer (Debian 12, 2 vCPU, 8 GB, with a terminal).
- **Never a plain chat in its place.** When the 任务 switch is missing or does not take, the start is refused before
  anything is typed (`TASK_MODE_UNAVAILABLE`), with words telling the user to check Gemini's task mode
  (`https://gemini.google.com/gemini-spark`). A first message that may have gone without its task being named is
  reported as such (`START_UNCONFIRMED`), so the assistant does not start it twice.
- **Tasks stay tasks.** The tasks Ensemble started are kept in the page's `localStorage["ensemble.gemini.tasks"]`, so a
  sync lists them (and the WebShell's `ensemble.gemini.computer` conversation) as tasks even while Gemini's sidebar shows
  one as a plain chat, and lists a just-started task for 30 minutes before the sidebar does. The main chat
  (`ensemble.gemini.main`, 对话 mode) and the WebShell's conversation are never touched by a start.

## What 0.7.12 adds

Gemini accounts have a remote computer status card and confirmed WebShell on the Remote terminal page:
- **Read-only remote computer status.** Gemini's Remote terminal page queries `/BardFrontendService.GetVmSettings`
  (`W8adn`) and `MaZiqc` task counts read-only inside the signed-in browser tab without navigating an active
  conversation or flipping any user setting. It shows whether task mode and remote computer internet access are enabled,
  notes the 2 vCPU / 8 GB RAM / Debian 12 environment and persistent working directory, and links directly to
  `https://gemini.google.com/gemini-spark` and the current cloud computer session. When internet access is off, it shows
  a clear hint and link so the owner can enable it themselves.
- **Dedicated Task-mode WebShell isolated from the main chat.** Confirmed commands run in a dedicated Task-mode
  (`chat-spark-toggle` `data-value="40"`) conversation kept under `localStorage["ensemble.gemini.computer"]`, leaving
  `main` (`data-value="0"`, `ensemble.gemini.main`) untouched. Terminal stdout/stderr is extracted from the task's
  code blocks, stripped of ANSI control characters, capped at 16 KB, and retained in the last 5 runs on the page.
- **Two-step confirmation and allowance guards.** Commands and read-only preset probes (`uname -srm && nproc && free -h
  && df -h`, `ls -la`, `python3 --version && node -v`) go through `validateTerminalCommand`, staging with a one-shot
  SHA-256 digest, the native `Confirm` dialog, quota-exhaustion blocking before consuming the staged command, and
  `Unconfirmed` protection against blind retries.

No new permissions or configuration fields are added.

## What 0.7.11 adds

Mounting repositories on Claude Duet works again:
- **`club_agent_repo_bind` writes where Claude keeps a channel's repositories.** It sent the new list to the channel
  itself (`PATCH /v1/code/channels/<chan>`, which answers 200 and drops `default_source_urls`), so every bind ended
  `unconfirmed` with `mounted: []` and nothing changed. It now writes the channel's config
  (`PATCH /v1/code/channels/<chan>/config` with `default_source_urls` and the added ones as `chosen_source_urls`), as
  Claude's own channel settings do, keeping every repository the channel had, and reads it back.
- **A refusal is a refusal.** Claude refuses a repository the GitHub App was not granted with 403 and the reason in
  `error.resource` (`github_repo_access_denied`); that is `mount_refused` with its reason now, not "signed out".
- **One write per channel at a time.** Two binds on one channel wait for each other even when they run in two
  computers' browsers; each merges from what the channel has when it runs, so neither drops the other's repositories.
- **`club_agent_repos_list` without `channel`** says a repository is mounted when any channel (main chat included)
  has it, and names those channels in `mounted_in`; with `channel` it still checks only that channel.

No new permissions or configuration fields are added.

## What 0.7.10 adds

The account page no longer fails with HTTP 502 「扩展返回的界面无法显示」:
- **The avatar ring selector fits what the hub draws.** Persona's hub holds every page to `wire.CheckView`: a
  `segmented` control has 2–5 choices of at most 12 characters each. The selector titled its choices with the long
  wording (「每 5 小时的时段额度 91%」 on ChatGPT Dots, 「Auto (the lowest)」 in English, Claude Duet's and Gemini's 5-hour
  windows, Groq's tokens), so the page was refused once real readings came in. Its choices are short now (「自动」
  「5小时 91%」「每周点数 40%」 / "Auto" "5h 91%" "Credit 40%" "Req/day 80%"), cut to 12 characters if a service ever
  reports something longer; the bars above keep the full wording. With more than three buckets the selector keeps
  Auto, Off, the one chosen and the ones with the least left, so it never has more than five choices.
- **English Inbox choice.** "Not in the Inbox" (16 characters) is "Not in Inbox", which the hub refused the same way
  once 「把 AI 对话放进收件箱」 was on.
- **Other pages that some data would have refused.** An assistant level this version does not know (written by a
  newer one) showed as a selector value with no choice; it shows as off now. A link is drawn only when it is what the
  hub accepts (lowercase `https://`, a host, no user name). The list of repositories granted to the Claude GitHub App
  is cut to a view's 2000 characters, counting the rest, for an installation with many repositories.
- Every page (home, 账号, add, card, account, terminal, repositories, pairing, Grok Bot sign-in) is now tested against
  `wire.CheckView` in both languages, with every service's real readings, seven buckets, and stale readings.

No new permissions or configuration fields are added.

## What 0.7.9 adds

- **A ChatGPT Dot's own picture.** A Dot whose owner gave it a picture (ChatGPT's `/backend-api/tbo` lists it as
  `avatar_url`, with the file in `avatar_manifest`) now shows that picture instead of the dots cloud, on the account's
  row and page and on Persona's Agents page. Its address is a signed `oaiusercontent.com` link that expires within
  minutes, which the hub could not load later, so the signed-in ChatGPT page itself fetches it once, fits it into
  128×128 and hands it over as a WebP data URL (about 9 KB, at most 16 KB, never past the 64 KB an own picture may
  weigh); the next syncs reuse it while the Dot keeps the same file. A picture at a public https address would be
  passed as it is. A Dot without its own picture, or one that cannot be made, keeps the dots icon.

No new permissions or configuration fields are added.

## What 0.7.8 adds

Persona's Messages page can list the agents' conversations among the others, newest message first:
- **A sync with nothing new moves nothing.** Muse's main chat was ranked at the time of every sync (its row has no
  date) and so rose to the top each time, and its messages, which carry no time, were re-dated with it; a site
  without scripts of its own did the same to every chat. A conversation is now ranked by its newest message (its own
  time, or the time it was first seen) or by the time its service's list really gives; a coarse relative date (Muse's
  side chats: "2h", "今天") only places a conversation seen for the first time. A message already stored keeps its
  time, so no reply is counted unread again. A rank an earlier version raised this way is not lowered (Muse gives no
  message times to correct it from): it stops rising, and the conversation sinks as others get new messages.
- **Muse's picture is a PNG.** It was muse.ai's `favicon.ico` (an ICO, which iOS and some browsers draw unevenly); it
  is now the 180×180 icon Muse's own web app manifest lists (`muse.ai/images/pwa_icons/maskable/180.png`), drawn
  within the manifest's safe zone so the round avatar shows all of it. Every official icon is now a PNG.

No new permissions or configuration fields are added.

## What 0.7.7 adds

Live real-time quota readings for **Muse**, **Gemini**, and **Claude Duet credit**:
- **Muse (`muse.ai`)**: reads real weekly usage (`percentUsed`, exact `resetsAt`, `quotaStatus`) and non-expiring extra credits (`topupBalance` / `topupTotal`) from Settings › General › Usage (intercepting the Next.js server action payload with a DOM fallback, then cleanly closing the settings dialog).
- **Gemini (`gemini.google.com/usage?hl=en`)**: reads live **Current usage** and **Weekly limit** percentages and exact reset times inside an isolated temporary page (`task.newPage()`), leaving the active Gemini chat tab untouched.
- **Claude Duet (`claude.ai/api/organizations/<org>/usage`)**: also reads Claude Duet's dedicated weekly credit (`maple_sundial`, e.g., `$190.87 / $500`) alongside 5-hour and 7-day plan limits, falling back cleanly to plan limits when promotional credit reaches `$0`.

No new permissions or configuration fields are added.

## What 0.7.6 adds

Repositories for Claude Duet, from Persona:
- A Claude Duet account's page has **仓库**: every channel's mounted repositories (the main chat's too; a channel can
  have several), the repositories the Claude GitHub App was granted, and a form to mount repositories on a channel.
  **检查** only reads; **挂载（只挂已授权的）** adds the granted ones to the channel, keeping what it has, and reads it back.
- **去 GitHub 授权并挂载** adds repositories the app was not granted on github.com, in the computer's own browser: only
  the ones named (the others stay selected, a grant is never switched to "All repositories"), then reads the page
  again and mounts them. When GitHub asks you to sign in, confirm access (password, 2FA, passkey), get an organization
  owner's approval or pass a captcha, it stops, changes nothing, and shows the page's direct link, the repositories to
  tick and **重新检测并挂载** to go on afterwards. It never answers those prompts or asks for a password.
- The Persona assistant gets `club_agent_repos_list` (read) and `club_agent_repo_bind` / `club_agent_repo_authorize`
  (writes, each confirmed on the phone with the account, channel, repositories and what changes).

The GitHub step drives github.com through `browser.run`, which Persona does not yet limit by site:
[nwverse/persona#16943](https://github.com/nwverse/persona/issues/16943) asks for declared sites and phone-confirmed
access to settings pages. No new permission, network entry or setting.

## What 0.7.5 adds

Remote terminal & shell entry for each account:
- Every account detail page adds a **远端终端与命令行** entry opening its environment and terminal view.
- Independently authorized SSH environments support saving a non-secret SSH / Tailscale SSH target (no passwords or private keys ever stored), running a fixed read-only status probe (`uname -srm && uptime`), and running commands only after explicit two-step staging + confirmation (`20 s` timeout, `16 KB` output cap, ANSI/control stripping).
- **Grok Bot** reads cloud sandbox run state read-only via `SandBoxService/GetSandBoxRunState` without waking a sleeping sandbox. The current candidate disables both providers’ legacy chat command paths.
- Hosted web/API services without a shell (**Claude Duet**, **ChatGPT Dots**, **Gemini**, **Manus**, **Groq**, **muse2api**) clearly report that no direct terminal is available and document the Persona core interfaces needed for native/embedded webshell support (`nwverse/persona#16741`).

No new permissions or configuration fields are added.

## What 0.7.4 adds

Claude Duet and ChatGPT dots show their own pictures, no longer Claude's and ChatGPT's icons: Claude Duet the icon of
its own app (Claude Duet by Anthropic in the App Store), whole on a transparent margin so the round avatar shows all of
it; ChatGPT dots the dot chatgpt.com's dots page shows, on a gray ground so it reads on light and dark pages alike. Both
are https addresses the apps load without credentials; nothing is added to this repository, and no new permission,
network entry or setting.

## What 0.7.3 adds

Quota & usage across every account:
- Real usage readings are fetched read-only on sync (throttled to every 5 minutes, immediate on manual Sync) for Grok Bot (`DashboardService/GetSandUsageStatus` / `GetCurrentPeriodUsage`), Claude Duet (`claude.ai/api/organizations/<id>/usage`), ChatGPT Dots (`chatgpt.com/backend-api/wham/usage`), alongside Groq's live `x-ratelimit-*` headers and 429 cooldowns.
- Services that do not expose real-time quota numbers (Muse, Gemini, Cue, muse2api) show local 5-hour and 24-hour send-count estimates with their exact data source and estimation method.
- The home page, Overview card, Accounts list and each account's detail page show remaining quota, reset times, per-window progress bars, and low/exhausted badges.
- Sending to an account known to be exhausted stops before hitting the provider (`QUOTA_EXHAUSTED`) with a clear prompt and reset time across Agents, Inbox, Takeover, and assistant tools, instead of failing silently.

No new permissions or configuration fields are added.

## What 0.7.2 adds

Gemini and Claude Duet each have one main chat again, and sending to it works.
Gemini: the main chat is a conversation Ensemble starts in Gemini's 对话 (chat) mode on its first message and continues after;
your other Gemini conversations are its side chats (tasks stay tasks). A send now waits for Gemini's answer before leaving the
page (the new Gemini drops a message whose page is left before the answer is written), and is refused, not lost, while Gemini is
still answering in that conversation.
Claude Duet: the main chat is Duet's own (claude.ai/duet, "Everything"), no longer the most recently active channel; every
channel is a side chat of it. No new permission or setting.

## What 0.7.1 adds

Alerts: a reply that waits for you (choices, or a request to sign in or approve a link) is also pushed to the phone, once.
Replies already waiting at the upgrade are not alerted, only later ones.
This needs the hub scope `notify`, so the hub asks again at upgrade; without it everything else works and no alert is sent.
The setting `inbox_push` (on) turns the alerts off. Version 0.7.0 first needed hub build `202611160608` for the connector
`catalog` capability, `fallback`, `inbox_item` pages and `push_level`. Version 0.7.15 raises the manifest floor to
`>=202611281436`: the first UTC build minute after Persona commit `ea12d32f6` began carrying `origin_device_id` through
connector calls. An older hub refuses the install, and a development build (number 0) is not checked.

## What 0.7.0 adds

A second connector, `ensemble` (chats as Inbox rows), a page for those rows, and four settings: `inbox_conversations` (off),
`inbox_reply` (on), `inbox_via_subscription` (off) and `triage_rules`. Nothing changes until `inbox_conversations` is turned on.
The hub may ask again about the new connector at upgrade. The connector declares `fallback` (every row carries a tier), so the
hub's "Message triage" model is not required: without one the rows come in as "worth knowing". The chats' text goes to that model
when there is one. See the README, "Chats in Persona's Inbox".

## Back up first

An install or upgrade touches two directories under the hub's state directory (`~/.persona` unless `PERSONA_HOME`
says otherwise):

| Directory | What it holds |
| --- | --- |
| `extensions/installed/personal-agent-club/<version>/` | The unpacked package; an upgrade keeps the current and the previous version |
| `extensions/data/personal-agent-club/` | The extension's own data (below): `club.key`, `club.lock` and `spaces/default/` with `club.db` and `credentials.enc` |

Copy both before an upgrade, keeping modes, for example from the state directory:

```sh
tar -C ~/.persona/extensions -cpzf personal-agent-club-backup.tgz \
  installed/personal-agent-club data/personal-agent-club
```

Treat the copy of the data directory like a
password store, since it holds the key next to what it protects. The hub also keeps the extension's settings and its
record in its database; back that up as you usually back up the hub.

Accounts, sessions, messages, read state and the outbox are kept on disk in the data directory and survive restarts,
upgrades and settings changes; the credentials are kept there encrypted. Quota readings are kept in memory only: after
a restart nothing is shown until a provider's next answer.

## Install

```sh
personad extension install file:/path/to/personal-agent-club-<version>.tar.gz
```

The command first shows what the extension contributes and asks for, then asks to continue (`--yes` skips the
question). It contributes:

- the agent source `pac`, shown as **Ensemble 的账号和对话** ("Ensemble's accounts and chats") among the extension's
  switches (its sessions appear on the Agents page as `pac:<sessionKey>`);
- the home page **我的 AI 助手** ("My AI assistants"): an entry in the navigation (icon `robot`) and a card on
  Overview, **我的 AI 助手 · 概况** (on the phones, above the list in Settings › Extensions) that opens it. The web's sidebar lists only the
  first few extension pages (three) and puts the rest under **更多** ("More"), so with other extensions installed the
  entry may be there; the card always opens it;
- the link **账号** ("Accounts") in **Settings › Extensions › Ensemble**: the same accounts and ways to add one,
  without the home's introduction and state; one line on top says so and that the overview, with what needs you, is
  **我的 AI 助手** in the navigation;
- the connector `club`, shown as **让 Persona 助手使用 Ensemble** ("Let the Persona assistant use Ensemble"), which
  carries the assistant's `club_agent_*` tools;

and asks for network access to `api.manus.ai` (Cue, the agents of a Manus account), `api2.cursor.sh` (Grok Bot) and
`api.groq.com` (Groq), and to the address you write in the setting `muse2api_url` (muse2api; nothing until you write
one). The settings page draws these permissions in the hub's own words: the network entries as the bare host names
(the manifest's `permissions.network` holds host names only, with no label) and `agent_runtimes` (the main
assistant bridge) in the hub's description of that permission (which names the node's `runtime.sock`); the manifest has only
`"agent_runtimes": true`, so none of that text comes from it.

**No hub restart is needed.** The hub starts the extension right after the install (it runs from startup on, as
agent sources must) and the source appears on the Agents page within seconds. `personad extension list` should show
it as `running`. Changing a setting restarts only the extension, not the hub.

To try it without any account, switch on the demo provider, which answers every message with its own text and
reaches nothing:

```sh
personad extension config personal-agent-club demo_echo=true
```

Then add a "演示账号" (demo account) on the home page with any text starting with `echo-`.

To use Muse through your own [muse2api](https://github.com/czg86389-hub/muse2api) server, write its address (http or
https; a server on the hub machine itself is `http://host.persona.internal:<port>`) and, if you like, the model:

```sh
personad extension config personal-agent-club muse2api_url=http://<host>:18610
personad extension config personal-agent-club muse2api_model=muse-spark
```

Then add "Muse 自建转接" (Muse, own relay) on the home page with the server's API key (`MUSE2API_KEY`).

The accounts through a computer's browser (Muse on the web, Claude Duet, Gemini, ChatGPT Dots) are on by default
since 0.6.0 (`browser_providers`; nothing is reached until one is added on a computer). To switch them off:

```sh
personad extension config personal-agent-club browser_providers=false
```

## Home page

The extension's pages are written for someone who has never read this guide; their copy is Chinese (English for an
English-language app) and avoids the program's own terms. The manifest itself (name, description, settings) is
written in Chinese, since the hub shows a manifest's own language and the package carries no translations.

The Overview card (**我的 AI 助手 · 概况**, "My AI assistants at a glance", so that the extension's settings page
does not list two contributions named alike) shows where things stand at a glance, without scrolling: how many accounts are
connected, how many need you (naming the first), how many the Persona assistant may use, and the one next step
(connect the first account, fix the broken one, let the assistant use them, or, when nothing needs you, where the
chats are). With no account it says so and offers to connect the first one. Tapping it opens the home.

The home (**我的 AI 助手**) shows, top to bottom:

- what the extension is for, in two sentences;
- **现在的状态** (where things stand): how many accounts are connected, how many need you, how many the Persona
  assistant may use, and the one next step: connect the first account, fix a broken one (it opens that account), or
  let the assistant use them through **助手指挥**;
- **已接入的账号** (your accounts): each with its service, its state in words and what the assistant may do with it;
- the ways to add an account, under one line (**怎么选**) naming every way the page offers, drawn from the same lists
  as the rows (the self-hosted Muse relay last, as a choice only for those who run one), grouped by how one connects:
  - **在浏览器里登录** (sign in in your browser): **Grok Bot**. Start the sign-in, approve on the page that opens in
    your browser, and the page checks the result every 30 seconds (or at once with *check now*).
  - **借用电脑上已登录的网页** (a website signed in on your computer): **Muse 网页版**, **Claude Duet**,
    **Gemini** and **ChatGPT Dots**, through the browser Persona drives on a computer connected to it (ego lite;
    pairing and every read run in a task space of its own inside that browser, with its sign-ins). The page lists
    your computers and says to sign in to the site in that browser first. With the setting `browser_providers` off, the rows and pages say
    so and where to switch it on.
  - **粘贴密钥** (paste a key): **Cue**, **Groq** and **Muse 自建转接** (your own muse2api server, which needs
    `muse2api_url` first; the row says so until it is written). The key field is a secret field: the apps never show
    it, the extension cannot fill it in, and the extension never shows, returns or logs a saved key.
  - **先试试** (try it first): the demo account, with `demo_echo` on.

An account's page starts with its state (and, when it needs you, what to do, *重新检查* / check again and, for a Grok
Bot account, *重新登录* / sign in again), then:

- the name field (**名字**): rename it (shown only in Persona);
- **助手指挥** (assistant control): *关闭* (off, the default), *只读* (read), *可代发（逐次确认）* (confirm:
  always asks on the phone, even with a broad gate allow rule), *持续跟进* (follow: an exact-session lease can skip the
  card only when the hub's `connector_auto_confirm` policy also applies) or *直接放行* (auto: skips the card only under
  that same explicit hub policy). Without the policy, an attended call still asks; an unattended write is refused.
  Both retain allowance, unconfirmed-send, per-chat burst and repository confirmation guards);
- **主助手** (main assistant): the account itself answering as a Persona main assistant. With
  `assistant_runtime` off the page says to switch that on instead of offering a switch that does nothing;
- syncing (sync now, pause, resume; for a Grok Bot account that works, *重新登录* waits here with a line saying it is
  only for when its sign-in stops working), which allowance the avatar shows (only a sentence while the service has
  reported none), and a [cloud computer panel](cloud-computers.md) for manual Persona Link matching from Cursor Cloud, Grok Bot and Muse;
- removing it, keeping or deleting its chats.

Times read the same on every page, in the viewer's time zone: within 7 days relative (*刚刚*, *5 分钟前*, *3 小时前*,
*3 天前*; an allowance that comes back *3 小时后*), older as month, day and time (*11月14日 12:04*), with the year only
when it is not this year's.

Every change says what it changed (*重新检查* reads the account back and says whether it works now), and a refusal says what to do next, in words rather than error codes.

## The assistant's tools

The connector `club` (**让 Persona 助手使用 Ensemble** in Settings › Connectors) gives the assistant `club_agents_list`, `club_agent_read`,
`club_agent_send`, `club_agent_start` and `club_agent_interrupt`, and for an agent with repositories (Claude Duet)
`club_agent_repos_list`, `club_agent_repo_bind` and `club_agent_repo_authorize`:

- An account the assistant may use is chosen on its page under **助手指挥** (assistant control): *关闭* (off, the
  default for every account: the assistant does not see it), *只读* (read: list and read), *可代发（逐次确认）*
  (confirm: writes ask on your phone first, even if a broad `connector_gate` rule says `allow`), *持续跟进* (follow:
  continues in a chat holding an active `FollowLease`; it skips the card only with the explicit hub
  `connector_auto_confirm` policy. Without it, an attended call asks and that confirmation does not consume a lease
  turn; an unattended call is refused), or *直接放行* (auto: skips the per-write question only with that same explicit
  policy. Without it, an attended call asks and an unattended call is refused. Safety guards always apply; see
  `docs/permission-model.md`).
- All `club_agent_*` writes are in the manifest's `confirm_always`, so a broad hub allow rule cannot loosen the phone
  confirmation floor. Guarded auto-confirm is a separate, explicit hub policy and one-use token path; it does not apply
  to repository authorization/binding or owner-only management.
- If the hub does not configure `connector_auto_confirm`, this is expected behavior: *持续跟进* and *直接放行* still
  ask on the phone for an attended call with a verified live device. A call without `origin_device_id` is treated as
  unattended and its write is refused unless guarded auto-confirm is accepted; it is not silently completed by a card.
  The extension never claims a card was skipped unless the hub authorized and accepted the token.
- Starting a new session and interrupting a turn depend on the provider; where they are not available the tool says
  so before anything is asked. `club_agents_list` says `can_start` per account; Gemini Tasks starts a task in its
  Task mode (with its remote computer), never a plain chat.
- `club_agents_list` takes `session_keys` to answer only those sessions (keys you cannot see come back in
  `missing_session_keys`); titles are capped at 120 字 with `title_truncated`.
- `club_agent_read` returns each message whole by default; with `max_chars` it cuts each message and gives
  `next_offset`, and `message_id` + `offset` continue one message. `has_more_text` says something can be continued;
  `incomplete_at_source` says the source has not captured the whole message yet (read again later).
- The repository writes need *可代发* like a message. `club_agent_repo_bind` only mounts repositories the Claude GitHub
  App was granted; `club_agent_repo_authorize` also adds the missing ones on GitHub (only those). Either answers
  `needs_github` with the direct link and the repositories to tick when GitHub needs the user.

## Sandbox and network

A package installed from a file runs **in the hub's sandbox** by default: it reads and writes only its own package and
data directory, and reaches the network only through the hub's egress proxy, which lets through only the hosts in
`permissions.network`. The hub hands the proxy to the program in `HTTPS_PROXY` / `HTTP_PROXY`, and the program's HTTP
client takes its proxy from there. Check the counters after the first sync:

```sh
personad extension show personal-agent-club   # "sandbox": {"active": true, "egress": {"allowed": …, "denied": …}}
```

- `denied` growing with `last_denied` naming a host means a provider reached somewhere the manifest does not list:
  report it rather than widening anything by hand.
- Keep the sandbox on. Turning it off (`personad extension sandbox personal-agent-club off`) lets the program read and
  write whatever the hub's user can, and the network list is then only shown, not enforced.
- On Linux the sandbox needs `bwrap` (bubblewrap) and, for memory and CPU limits, user systemd. Without `bwrap` the
  extension still runs, pointed at the proxy but not held to it, and its details say "No sandbox".
- If the hub itself must go through a proxy to reach the internet, set `HTTPS_PROXY` for the hub; the egress proxy
  goes out through it and the extension needs nothing more.
- Pictures need no network entry: an account's avatar is its own picture when the service gives one (a Grok Bot's
  bot avatar; a ChatGPT Dot's picture, which the signed-in ChatGPT page in your browser fetches and scales itself),
  else its product's official icon, else its letters (internal/names/avatar.go). Grok Bot ships its official circular
  `grokbot.svg` mark from `lobehub/lobe-icons` (MIT) bundled in `internal/names/tiles/grok_bot.png` (served offline by
  `ui.image` on pages and as a PNG data URL on the Agents page). The remaining product icons are https addresses of
  PNGs the products publish (muse.ai's web app manifest icon, manus.im, groq.com, Google's branding path on
  www.gstatic.com for Gemini and Google AI Studio; for Claude Duet the App Store artwork of its own app, whole on a transparent margin; for
  ChatGPT dots the dot chatgpt.com's dots page shows, from its image CDN images.ctfassets.net, padded on a gray ground)
  that the Persona app loads itself on the pages, and the hub fetches as a conversation's `avatarUrl` on the Agents
  page; the program never fetches one, and no address carries anything of your accounts. The self-hosted Muse relay
  is not the Muse app and shows its letters.

## Stopping just this extension

```sh
personad extension disable personal-agent-club   # its program stops; the hub and other extensions keep running
personad extension enable personal-agent-club    # started again with the same settings and data
```

`disable` keeps the settings and the data directory; the `pac` source leaves the Agents page until `enable`. Work
on the data directory while the program is stopped (an offline import, a restore) goes between the two. A hub
restart starts the extension again by itself.

## The data directory

The hub gives the program `PERSONA_EXTENSION_DATA`, which is `<state>/extensions/data/personal-agent-club/`, where
`<state>` is the hub's state directory (`~/.persona` of the user the hub runs as, or `PERSONA_HOME`). The program keeps
there:

| Path | What |
| --- | --- |
| `club.key` | the key the credential files are sealed with (AES-256-GCM), 0600; created at the first start and never rewritten |
| `club.lock` | held while the program runs: one process owns the directory at a time |
| `spaces/default/club.db` | the store of the one space this shell serves: SQLite (with its `-wal` and `-shm` files while it runs) |
| `spaces/default/credentials.enc` | that space's credentials, sealed with `club.key` |

This is the data directory layout `personal-agent-club serve` uses, with the key under the name `club.key`, so the
command's tools work on it while the extension is disabled: `personal-agent-club import -data <dir> -key-file
<dir>/club.key BUNDLE.json` imports a space exported from the Lark gateway ([import-bundle.md](import-bundle.md)), and
`personal-agent-club accounts -data <dir>` lists the accounts read-only (that one also works while the extension
runs). An import while the extension runs is refused (the lock), as is a second copy of the program. A key file that
does not open `credentials.enc` stops the program at start, and nothing is overwritten: keep `club.key` with the rest.

To see the path a running program actually has, on Linux:

```sh
pid=$(pgrep -f 'extensions/installed/personal-agent-club/.*/bin/personal-agent-club-' | head -1)
tr '\0' '\n' </proc/$pid/environ | grep '^PERSONA_EXTENSION_DATA='
```

Print only that line: the same environment holds the program's proxy credential.

Files put there by anything else (a restore, an import tool) must be owned by the user the hub runs as and be
readable and writable by that user; `0600` files in `0700` directories are what the extension writes itself. The
sandbox lets the program read and write everything under its data directory and nothing above it, and it does not
change owners or modes: a file left owned by root, or another user, cannot be opened by the program. Run such tools
as the hub's user while the extension is disabled, then enable it.

## Upgrade

```sh
personad extension upgrade personal-agent-club file:/path/to/personal-agent-club-<newer version>.tar.gz
```

The version must be higher than the installed one. The hub stops the old program and starts the new one, keeping the
settings and the data directory; when the new one does not come up within 30 seconds it goes back to the old one by
itself. An upgrade that asks for more (another host, another contribution place) shows what grew and asks again. No
hub restart.

A package with the **same version** as the installed one cannot be upgraded to. To run its programs, give the package
a higher version and upgrade to that. Do not uninstall to get around it: the hub refuses a different package over the
data it kept (see [Remove, and install again](#remove-and-install-again)).

## Roll back

```sh
personad extension rollback personal-agent-club    # back to the version before the last upgrade (one step)
```

Use `rollback`, not an uninstall, to go back to the previous version. It needs no package file: the hub keeps the
previous version's, checks that it is unchanged and starts it with the current settings. It goes back one step only.

`rollback` does not bring older data back: the data directory stays as the newer version left it. To go back to a
data directory you backed up ("Back up first"), leave the extension installed: roll back first if the copy is from the
previous version, `disable` it, move the current data directory aside, put the copy in its place (same owner and
modes, see "The data directory"), then `enable` it.

## Remove, and install again

```sh
personad extension disable personal-agent-club                  # stop it; package, settings and data stay
personad extension uninstall personal-agent-club --keep-data    # remove it but keep the data directory
```

To stop it for a while, `disable` is enough. After `uninstall --keep-data` the hub takes the extension back only when
the new install matches what was removed:

| Must match | Installed from a file, directory, upload or URL, or from a market that does not sign | Installed from a market with a verified signing key |
| --- | --- | --- |
| Source | The same source as written: the same `file:` path, not just the same file elsewhere | The same market and extension |
| Package | The same contents, every file and mode | The same signing key; the contents may differ |
| Version | The same, as the contents are the same | The same or higher, within the same major version, and for `0.x` the same minor (`0.7.1` to `0.7.2`, not to `0.8.0`) |

Anything else is refused with `Invalid extension identity transition.` (`扩展身份变更无效。`), which does not say what
differs. That covers the previous version, a newer version from a file, a rebuild of the same version and the same
archive under another path. The refusal deletes nothing. The way out is to install the package that was removed,
from the source it was installed from, and then `upgrade` from there. So before uninstalling, keep that package file
at its path. `personad extension show personal-agent-club` gives the source as `origin`; after the uninstall,
`personad extension audit personal-agent-club` still lists the origin and version of each install and upgrade.

An install that matches gets the data directory and the plain settings back. Secrets and the grants you gave are not
kept: it asks for consent again, and other settings may need setting again.

Do not reach for `uninstall --purge` or `install --discard-retained` to get past the refusal: both permanently delete
the kept data directory, key file included, and the hub's snapshots of it. Pass `--keep-data` explicitly: current hubs
keep the data without it, older ones deleted it.
