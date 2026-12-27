# Extreme Memory Saver

Standalone exposes browser_tab_idle under Accounts in the local Web Hub. The default space saves it in the standalone database. Other spaces show the shared policy read-only. The Persona extension takes its own browser_tab_idle from host configuration. Each service uses its own registry. PERSONAL_AGENT_CLUB_TAB_IDLE takes precedence within the process. Auto and 0s enable immediate recycling. Explicit 30s and 90s keep warm reuse.

## Resource inventory

| Shared slot or view | Lifecycle |
| --- | --- |
| Gemini Tasks and Gemini Agent, separate slots | Eligible for post-commit close when idle. Agent uses its persistent thread. |
| ChatGPT group | Dots, Work and Codex are eligible for post-commit close. Plain Chat retains the slot after a send. |
| Claude group | Claude Code is eligible. Chat and Work retain their shared slot after sends. |
| Muse, Claude Duet, AI Studio | Short automated reads. Retain the slot after sends because page-independent continuation is unverified. |
| Gemini account discovery, usage and model picker, MCP settings | Isolated discovery slot or temporary page when supported. Propagate failed close calls. Fallback MCP reads require an idle main tab. |
| API, push, reverse MCP, native app and plugins without managed slots | Existing delivery paths remain separate. Browser background polling defaults to off. |
| User tabs, login, pending approvals, busy pages and Live Screen | Retain protected slots. No automatic browser or app exit. |
| Live voice, terminal, remote desktop, VNC and screen sharing | Outside the tab reaper. Keep interactive resources under user control. |

The capability list is conservative and based on provider session addressability in source. It still needs external validation. An unresolved send or non-resumable sibling may pin a shared slot for the remaining adapter lifetime. Never resubmit to test recovery. The browser bridge must report a successful finish. A rejected finish, negative receipt or missing close capability cannot count as successful. Individual temporary page failures surface to the caller. Only Orca retains explicit extra page IDs for retry.

Background sync deduplicates by account and session and serializes browser operations by machine. Interactive operations take priority between calls. After transient provider errors the per-account background delay doubles from 10 seconds to 640 seconds and resets after success. Authentication failures retain the existing longer account error policy.

## Adaptive background checks

Browser accounts are checked in the background at a fixed interval (`browser_poll_interval`, off by default). The owner may choose adaptive checks instead: the standalone page has them under Fleet, beside the tab policy, and saves them in the default space's database (`browser_refresh` in `club.settings.set`); the extension has them in its settings (`browser_refresh_mode`, `_min`, `_max`, `_concurrency`). Nothing changes until then: with the fixed mode no memory is read and the rounds, first syncs and unread clears run as before.

Adaptive checks follow the memory pressure of the computer whose browser the account uses.

| Pressure | Each account every | Checks at once on that computer |
| --- | --- | --- |
| normal | the shortest interval | one more a minute, up to the owner's limit |
| elevated | 4 times that, the longest interval at most | one less a minute, down to one |
| critical | none | none; checks running open no further page and go back to the queue |
| unknown | the fixed interval, or 30 minutes when that is off, within the shortest and longest | one |

**Reading it.** macOS: `kern.memorystatus_vm_pressure_level` (1 normal, 2 elevated, 4 critical). Linux: `/proc/pressure/memory` over 60 seconds, elevated from `some` 10%, critical from `full` 10%; each needs half as much when little memory is left (under 15% and 2 GiB, or under 7% and 1 GiB, of the computer or a cgroup v2 limit), and little memory never raises the level by itself. A level ends at half the stall it began at. A critical reading counts at once, an elevated one after 30 seconds, a lower level after 2 minutes, one level at a time.

**Unknown is not normal.** No reading (another platform, a refused file, no pressure stall information), one older than 30 seconds by the wall clock (the computer slept), one from the future (the clock was set back) and a start of Ensemble all give unknown. It takes a minute of nothing but normal readings to leave it for normal. The pressure is not saved. The last refresh is (`LastSyncedAt`), so a restart does not check everything again, and what is due after a long sleep is checked one by one.

**By computer.** All of a computer's browser backends and all spaces share one budget. In standalone, `local` and `orca-local` are the computer Ensemble runs on. Only that one can be read. Another computer's pressure is unknown: the extension reaches browsers through `browser.run`, whose grant is to run scripts in an isolated tab, and no call it may make answers a computer's memory pressure. So the extension's adaptive checks run at the neutral interval, one at a time. Ensemble standalone and the extension do not know of each other's checks; run background checks of one Mac from one of them only.

**One account at a time per backend.** The browser gate is unchanged, so a limit of 3 checks three accounts at once only when they are in three backends. Accounts due wait in a queue per backend, each backend has at most one slot, and backends take turns.

**What is held back.** Scheduled checks, accounts found stale when the assistant lists sessions, the first sync of accounts paired in a batch or added beside a login, and, during critical pressure only, clearing a service's unread mark. After critical pressure, accounts and sessions whose agent was at work are read first. A check also keeps away from a page with an approval card or a live conversation, one a message is being sent in, and one the owner opened in the last half hour. An approval given on the site itself is noticed when the owner next opens or refreshes the conversation.

**What is not.** Sends, their follow-ups and confirmations, manual syncs and refreshes, opened conversations, an account just resumed or signed in again, approvals, live screen, voice and API accounts. They count towards the slots, which can only hold back background checks.

`club.settings.get` answers `browser_refresh` with the settings and, in adaptive mode, each computer's pressure, reason, interval, slots and queue and each account's last and next refresh or what it waits for. Changes of level are logged as `memory pressure`.

## Same-machine comparison

Use the same Mac, browser profile and approved workload for warm and extreme trials. Keep existing user windows open. Record cold and active samples with scripts/mac_memory_probe.py cold and active, then start idle at completion. The idle command prints one JSON line per minute through minute 1440. Compare actual timestamps at minutes 0, 30 and 1440. Do not fill gaps after sleep. Use --owners only with verified PID and process-start mappings and --cache-dir only for a known disk cache. Keep renderer-unknown and shared processes separate. Compare swapout deltas, compressed bytes, physical footprint and cache disk allocation independently. No task text or account data belongs in the sample.
