# Reverse MCP gateway (`mcp-gateway`)

Ensemble normally drives agents: it sends a cloud agent (Claude, ChatGPT, Gemini, Manus, ...) a message and reads
its answer. The reverse MCP gateway lets the agent call back. It is a remote MCP server, added in the agent's own
connector settings, that gives the agent ten narrow tools. With them the agent pulls the work and context it was
given, reports progress, hands over artifacts, asks for its work to be handed on, reads GitHub repositories the owner
allowlisted for its account, and proposes GitHub changes for the owner to approve. Every write the agent makes is
untrusted data for the owner and their assistant, never instructions. Nothing the agent sends can run, fetch a URL of
its choosing, write to GitHub, or move work between agents without the owner's yes on the phone.

## Design

```
cloud agent ──HTTPS──▶ TLS reverse proxy ──▶ personal-agent-club mcp-gateway   (own process, own port)
                                               │  /.well-known/*  /oauth/*  /mcp (+ /mcp/ro)  /upload/*
                                               ▼
                         <extension data>/mcp-gateway.db      (WAL SQLite, gateway's own file)
                         <extension data>/mcp-staging/        (uploaded artifacts, 0700/0600)
                                               ▲
          Persona extension (sandboxed, no network) ── reads/resolves hand-offs in the same file
```

- **A sidecar, not part of `serve`.** The gateway is its own process with its own mux. It registers only
  `/.well-known/*`, `/oauth/*`, `/mcp` and `/upload/*`; never `/v1/spaces/*` or the Web UI. It never reads `club.key`
  or `credentials.enc` and never takes `club.lock`. It reads account rows (status, assistant control) through a
  read-only SQLite connection that takes no lock, so it runs beside the owning process.
- **Shared by file, not by socket.** Persona runs the extension in a sandbox without network (bubblewrap
  `--unshare-net` on Linux, which binds the data folder at the same path; sandbox-exec on macOS). The gateway is
  started with `-data` set to the extension's data folder, so both see the same `mcp-gateway.db`. SQLite's WAL
  locking works across those namespaces.
- **Stateless MCP.** Streamable HTTP over `POST /mcp`:
  - MCP 2025-11-25 (and 2025-06-18 / 2025-03-26): `initialize` answers an `Mcp-Session-Id` that is an HMAC-signed,
    self-verifying claim (client, token family, account, expiry). No session table; any instance can check it.
  - MCP 2026-07-28: no handshake and no session. Each request carries `_meta` protocol version and client
    capabilities, checked against the `MCP-Protocol-Version`, `Mcp-Method` and `Mcp-Name` headers. `server/discover`
    is supported.
  - `HEAD /mcp` is a probe (401 with `WWW-Authenticate` until authorized). `GET` and `DELETE` answer 405. Chunked
    request bodies are accepted. JSON-RPC batches are refused.
- **A forced read-only endpoint, `/mcp/ro`.** The same server, with the same security headers, Origin check, OAuth
  bearer check, pairing-window hiding and account check as `/mcp`, but read-only whatever the token's tier: on
  `/mcp/ro` even an L1 or L2 token is listed only the `readOnlyHint: true` tools (`ensemble_inbox_pull`,
  `ensemble_context_get` and the three GitHub reads, plus `ensemble_task_status` for L2), and `tools/call` of any other tool is refused with a tool error
  of code `read_only_endpoint`, recorded in the call audit under that code (no argument kept). Its RFC 9728 metadata
  is `/.well-known/oauth-protected-resource/mcp/ro` (`resource: <issuer>/mcp/ro`), and its `401` challenge points
  there. It takes the same tokens: a client may name `<issuer>/mcp/ro` as its RFC 8707 `resource`, and the code and
  tokens stay bound to `<issuer>/mcp` (the endpoint narrows a request; it is not a separate audience). To keep a client
  from ever writing, give it `<issuer>/mcp/ro` as its server URL and pair it at L0. `/mcp/ro/...` and any other path
  under `/mcp` do not exist.
- **Tool profiles: `?profile=compact`.** `/mcp` and `/mcp/ro` take `?profile=full` (the default) or
  `?profile=compact`; any other value (empty, repeated, another case) is `400`. The compact profile lists the same
  tools with the byte-for-byte same `inputSchema` (every `pattern`, bound, `enum` and `additionalProperties: false`
  kept), a one-line description, and the annotations without the repeated title or default-valued hints
  (`destructiveHint: false` and `openWorldHint` are always sent). The `tools/list` JSON is about 39% smaller (tested
  to be at least 35% smaller on both endpoints). It changes nothing a tool accepts or does: arguments are still
  decoded strictly and checked by each tool.

## Tools

| Tool | Tier | readOnlyHint | What it does |
| --- | --- | --- | --- |
| `ensemble_inbox_pull` | L0 | true | The account's inbox (work and decisions from the owner's side) after a cursor. `ack_cursor` is the client's own cursor; nothing is changed. Optional `wait_sec` (0–25, default 0) long-polls; see below. |
| `ensemble_context_get` | L0 | true | A context item or text artifact by `ref_id`, paged (`offset`, `max_bytes` ≤ 65536), strictly the caller's account. |
| `ensemble_report_status` | L0 | false | `delivered` / `running` / `waiting_input` / `done` / `failed` with a summary ≤ 500 characters and an optional `sequence`. Idempotent, at most 6 per minute. |
| `ensemble_artifact_put_text` | L1 | false | A text artifact (≤ 65536 bytes) at a relative path. Traversal, toolchain configuration and credentials are refused. |
| `ensemble_artifact_upload_ticket` | L1 | false | A one-time, 5-minute `PUT /upload/{ticket}` for one file ≤ 200 MiB with its SHA-256. |
| `ensemble_task_status` | L2 | true | Read a hand-off receipt by `task_id` from the initiating account and OAuth client. |
| `ensemble_request_handoff` | L2 | false | Asks for the work to go to another agent. It answers `pending_approval` at once (202 semantics, a single row write). |
| `ensemble_gh_repo_tree` | L0 | true | Lists a directory (or, with `recursive`, the tree under it) of an allowlisted repository at an optional ref; at most `max_entries` ≤ 1000 entries. |
| `ensemble_gh_file_read` | L0 | true | Reads a file (≤ 1 MiB) of an allowlisted repository, paged (`offset`, `max_bytes` ≤ 65536): UTF-8 as text with credentials redacted, anything else as base64. With `paths` (1–8, instead of `path`) it reads several files of the same repository and ref at once, sharing `max_total_bytes` (default 65536, ≤ 131072); see below. Every answer has an `etag` for conditional reads (`if_none_match`, `if_none_match_by_path`); text can be read by lines (`start_line`/`end_line`), as a symbol outline (`outline`) or one declaration (`symbol`); see below. |
| `ensemble_gh_issue_pr_read` | L0 | true | Lists issues or pull requests (30 a page, 10 pages), or inspects one: `summary`, `comments`, `files` (clipped patches) or `checks` (commit status and check runs). |
| `ensemble_gh_propose` | L2 | false | Proposes `create_issue`, `comment` or `create_pr` on an allowlisted repository, optionally with an uploaded `.patch`/`.diff` artifact. It answers `pending_approval` at once (202 semantics); the gateway never writes to GitHub. |

**Redaction.** Credentials are looked for in the whole file, not in the part a call returns. Every part of one that falls
in the answer is replaced with `[redacted]`, so paging, line ranges and small `max_bytes` do not give it back in pieces.
`offset`, `next_offset` and `total_bytes` count the file's own bytes, so the text can be longer or shorter than
`next_offset - offset`. A private key is hidden from its `BEGIN` line through the matching `END` line, or to the end of the
text when there is none; that includes source code that only names a `BEGIN` line. Issue and pull request text, patches,
file names and branch names are redacted before they are clipped. A patch that shows only lines from the middle of a
key, with neither its `BEGIN` nor its `END` line, cannot be recognised. When only the `END` line shows, the lines above it are
hidden as far as they look like the key, which can hide a little more than the key and, in unusual layouts, miss a line.

**Batch file reads.** `ensemble_gh_file_read` takes exactly one of `path` (one file, as before) or `paths` (up to 8
files of one repository at one ref). In a batch:

- Every path is checked on its own (relative, no `.`/`..`/empty segments, no `\ % ? #`, no control characters, no
  duplicates). A bad path fails alone with its own `error`, sends nothing and costs nothing; the others are read.
- Every GET is counted against the account's 60 reads a minute *before* it is sent: a batch of 8 files costs 8 reads,
  never 1. When the limit is reached mid-batch the remaining files come back `rate_limited` and are not sent.
- Each file comes back in its own envelope (`untrusted_agent_output: true`, `source` with its path) with credentials
  redacted (a binary chunk carrying any part of a credential is refused for that file only).
- Each file is read from its start, at most `max_bytes` of it, and all files share `max_total_bytes` of content, in
  order. A file the budget cuts short is `truncated: true` with its `next_offset` and a `hint` (continue with `path`
  and `offset`); a file the budget never reaches is `truncated: true, skipped: true` and is not fetched. `offset` is
  for a single `path` only.
- The answer carries `files`, `count`, `errors`, `github_reads` (the GETs actually sent), `returned_bytes` and
  `truncated`. There is no cross-repository or code search: only named paths of an allowlisted repository are read.

**Conditional reads (`etag`).** Every file answer (single or in a batch) carries `etag` beside `sha`: `sha:<blob sha>`
from GitHub's contents API (a 40- or 64-hex git object id), or, when GitHub gives none, `sha256:<hex>` of the content.
Send it back to skip content you already have:

- `if_none_match` (single `path`) or `if_none_match_by_path` (with `paths`: an object of path → etag, at most 8, each
  key one of `paths`). Anything that is not an etag this tool hands out is `invalid_argument`, before anything is sent.
- The checks keep their order: arguments, the account, the repository allowlist, the read rate, then the GET. A
  conditional read is still one counted GitHub read. A `sha:` tag is sent upstream as `If-None-Match: "<sha>"`, so
  GitHub may answer `304` itself; either way the gateway compares the tag with the file it got.
- Unchanged: `{untrusted_agent_output: true, source, not_modified: true, etag, sha}` and no `text`/`data`. In a batch
  such a file uses none of `max_total_bytes`, the answer counts them in `not_modified`, and a file with a tag is still
  checked after the budget is used up (unchanged: `not_modified`; changed: `skipped` with its new `etag`).

**Line ranges, outlines and symbols.** For UTF-8 text, instead of `offset` (the four are exclusive):

- `start_line` (1-based) and optional `end_line`: whole lines while they fit in `max_bytes`, with `start_line`,
  `end_line` (the last line returned), `total_lines`, `offset`/`next_offset` (bytes), `eof`, and `next_start_line` when
  there is more. A first line longer than `max_bytes` is cut on a character boundary (`line_truncated: true`, continue
  it with `offset=next_offset`). Past the end: empty `text` and `eof: true`.
- `outline: true` (also with `paths`, sharing `max_total_bytes`): the file's declarations as `symbols: [{name, kind,
  parent?, start_line, end_line, signature}]`, with `language`, `symbol_count` and `total_lines`; cut at `max_bytes` of
  JSON (`outline_truncated: true`), at most 2000 symbols.
- `symbol: "<name>"` (or `Parent.name`): that declaration's lines, as a line range, with `symbol`; when several
  declarations match, the first is returned with `ambiguous: true` and every candidate in `matches`. No match is
  `not_found`.
- Languages, by extension: Go (`go/parser`, with a scanner fallback), TypeScript, JavaScript, Kotlin and Swift (a
  brace scanner that blanks comments and string literals first), Python (by indentation, decorators included). Standard
  library only; the scanners never run or resolve anything. Names and signatures are clipped and redacted like any text;
  the slices are redacted like every other read.
- Binary files and other languages are `invalid_argument` (unsupported extensions before anything is sent);
  `start_line`/`end_line` and `symbol` are for a single `path`.

**One result's size.** Whatever the tool, a result whose JSON is over 1 MiB (`maxToolOutputBytes`) is not returned:
it is replaced, whole, by a valid JSON result with `isError: true`, `truncated: true`, `max_bytes`, `actual_bytes`,
`tool`, a `hint` on how to ask for less (smaller `max_bytes`/`max_entries`/`max_total_bytes`, fewer paths, a narrower
path, the next page) and an `error` of code `quota_exceeded`. JSON is never cut. The bound sits above every tool's own
limits, so a legitimate maximal answer (a 64 KiB read, a 128 KiB batch, even with worst-case JSON escaping or base64)
is never caught by it.

### Long polling the inbox (`wait_sec`)

An agent waiting for the owner (an approved or declined hand-off, a GitHub proposal's decision) should not call
`ensemble_inbox_pull` again and again with nothing new: each empty call costs a tool call and context. With
`wait_sec` it waits on the gateway instead:

- `wait_sec` is an integer 0–25 (default 0: answer at once, exactly as before). Anything else (negative, over 25, not
  an integer) is refused with `invalid_argument`.
- If items after `ack_cursor` (and for `task_id`, when given) are already there, they are answered at once. Otherwise
  the gateway looks again about every second and answers as soon as one arrives, with the same paging (`items`,
  `next_cursor`, `more`) as an immediate pull.
- When `wait_sec` runs out, or the request ends first (the client disconnects, the gateway shuts down), the answer is
  no items and `next_cursor` = the `ack_cursor` sent. Pull again with the same cursor.
- At most **2 waiting calls per account** at once (calls that wait; an immediate answer needs no slot). A third is
  refused at once with `rate_limited` (`retry_after_seconds` 5): let one of the others return, or pull with
  `wait_sec=0`. The slot is given back however the call ends.
- The gateway's own HTTP server has no `WriteTimeout` (only `ReadHeaderTimeout` 15 s, a 60 s body read deadline set
  when the request starts, and `IdleTimeout` 2 min), so it never cuts a 25 s wait short. **A reverse proxy in front
  must allow at least 30 seconds** without response bytes (nginx `proxy_read_timeout`, Caddy/Traefik response or
  idle timeouts, a load balancer's idle timeout), or a waiting call is cut off before the gateway answers. Most
  defaults (nginx 60 s, Caddy none) already do.

All tool names are under 32 characters. No tool takes a URL, and the gateway never fetches one an agent names (no SSRF
surface): agents push bytes in, and the only outbound requests are the GitHub tools' GETs to the fixed origin
`https://api.github.com` (see below). Every piece of text an agent sends in is stored and
shown inside an envelope: `{"untrusted_agent_output": true, "source": {...}, "text": ...}`.

Tiers are cumulative. The owner picks one when pairing; `tools/list` shows only the tools the token's tier allows,
and calling a tool above it is a protocol error.

### Artifacts and uploads

- The upload streams to `mcp-staging/.incoming/`. Its byte count and SHA-256 are checked as it arrives. A mismatch
  deletes the file and burns the ticket.
- An upload must arrive within 10 minutes of the request (a read deadline on the body; `/mcp` and `/oauth/*` bodies
  get 60 seconds). A claimed ticket keeps its reservation for 15 minutes; a `.part` file a crash leaves behind is
  removed the next time the gateway starts.
- Archives (`.zip`, `.tar`, `.tar.gz`, `.tgz`) are unpacked by `internal/safearchive.Extract`. `internal/drive` shares
  only the path and secret checks (`SafeRel`, `Within`, `FindSecrets`), not this extractor or its limits:
  - Entries that leave the folder fail the whole archive. Links and devices are skipped.
  - Files are written 0600 and never executable.
  - Unpacking stops beyond 30:1 of the archive's size or the account's remaining quota, whichever is smaller.
  - Toolchain configuration (`.vscode`, `.idea`, `.cursor`, `.zed`, `.claude`, `.codex`, `.gemini`, `.mcp.json`,
    `.git`, `.gitmodules`, `.gitattributes`, `.gitconfig`, `.envrc`, at any depth, any case) is renamed
    `*.quarantined`, so no editor, agent CLI or git picks it up.
  - Files carrying credentials (the first 2 MiB of each is scanned, including the gateway's own `egw_` tokens) are
    renamed `*.quarantined` too; a name already quarantined is not renamed twice.
  - An entry that is itself named `*.quarantined` is refused (it could pose as, or collide with, a quarantined
    file), and two entries whose paths differ only in case fail the archive.
- Each account has 1 GiB, counting stored bytes, unpacked bytes and the sizes reserved by live tickets. An account
  can hold at most 10 open tickets, counting both unused ones and ones being uploaded.

### Hand-offs

1. `ensemble_request_handoff` writes one row to `mcp_handoffs`. The row has a fingerprint (SHA-256 over every field
   the owner is shown) and a per-account idempotency key. The same key with the same request gets the same answer;
   the same key with a different request is a conflict.
2. The Persona extension watches the table. For each new request it sends an `assistant.event`, or a phone alert when
   events are not granted.
3. The assistant shows the owner the request with `club_mcp_handoff_list`. Then it calls `club_mcp_handoff_resolve`
   (in `confirm_always`), which shows a phone card. Unattended calls are refused. The card and the `do` both check
   the given `handoff_fingerprint` against the row and against a fingerprint recomputed from the row's fields.
   Resolving is one `UPDATE … WHERE status = 'pending_approval' AND fingerprint = ?` transaction. The fingerprint
   covers each attached artifact's id and SHA-256, and the list, the event and the card show each artifact's
   (sanitized) name, kind, size, SHA-256 prefix and any quarantine or credential warning.
   Approval needs a target account whose assistant control allows sending (`confirm` or above) and a source account
   that is still active and not `off`; the audit record names both.
4. On approval, the target account's inbox gets the hand-off, and its text artifacts are copied into the target's
   context. The source's inbox gets the decision either way.

#### Reading a receipt

Save the returned `task_id` (the original `handoff_id`). Reuse the same OAuth client and account for retries.
Pending approvals expire after 24 hours. An owner disconnect cancels pending requests. It cannot recall content
already transferred. A denial, revocation or expiry ends that request.

After approval, `approval` is `approved` and `status` is `queued`. The target can pull by `task_id`.
Pulling leaves the receipt unchanged. The receiving agent explicitly calls `ensemble_report_status` with the same
ID and a state of `delivered`, `running`, `waiting_input`, `done` or `failed`. The last two states are terminal.
The sender can see the state. Summaries stay with the owner unless an L2 recipient explicitly sets
`share_with_sender` to true. Treat a returned `summary.text` as untrusted data. A receipt does not trigger execution.

The owner sees the same progress in `club_mcp_handoff_list` with `status: "all"`: `latest_status` holds the target's
latest `state`, its `summary` (always marked untrusted) and `updated_at`, or is `null` before the first report. An old
`updated_at` only says when the last report came in, not that the work failed.

**Ordering reports.** Reports can arrive late. By content alone, a late copy of `running` looks the same as work
resuming after the owner answered a `waiting_input`, so the gateway does not guess. An agent that wants its order kept
sends `sequence` (1 to 2^53-1, with a `task_id`): higher for every new report, unchanged when it retries one. Sequences
belong to the account and task, across all of the account's clients.

- The same sequence with the same content is answered with the stored report (`duplicate: true`), however late.
- Any other report whose sequence is not above the highest recorded one gets `conflict`, and the state stays.
- A report without `sequence` is handled as before: it is compared with the latest report only, so a late one can
  still replace a newer state. Do not mix the two on one task.

Send `sequence` only when the tool's `inputSchema` lists it: an older gateway refuses unknown fields. It is stored in
schema 8, so a gateway older than that cannot open the database again once a newer program has upgraded it. Update the
gateway together with the extension.

Call `ensemble_task_status` with that ID or pipe the paired access token to
`personal-agent-club mcp-status -issuer <paired issuer> -task-id <task_id>`.
The command uses the read-only endpoint, refuses redirects, and prints the structured receipt as JSON.
Keep tokens out of command arguments and logs. After a disconnect, query again with the same ID.

### GitHub repositories

The GitHub tools exist so that a paired cloud agent can read the owner's code and discuss changes through the one
pairing flow, without a GitHub OAuth App per platform. They are built so that the gateway, a public-facing sidecar,
can never change anything on GitHub.

**Per-account allowlist, closed by default.** Each account has its own list of repositories in `mcp_account_repos`
(in `mcp-gateway.db`). A newly paired account has none (`[]`), so every GitHub tool answers `repo_not_allowed` until
the owner grants one:

```sh
personal-agent-club mcp-repos grant  -data <extension data> -account <account id> -repo owner/name
personal-agent-club mcp-repos revoke -data <extension data> -account <account id> -repo owner/name
personal-agent-club mcp-repos list   -data <extension data> [-account <account id>] [-json]
personal-agent-club mcp-pair -data <extension data> -account <account id> -tier L2 -repo owner/name -repo owner/other
```

Entries are exact `owner/name` pairs matching `^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$` (compared case-insensitively, as
GitHub does). Wildcards, URLs, `.`/`..` names, extra path parts and anything carrying a credential are refused. Every
GitHub tool call checks the account (it must exist, not be paused and not be `off`; proposing also needs more than
`read`) and then the allowlist, before anything is sent. Reads are limited to 60 GitHub GETs a minute per account (a batch read counts each file it
fetches).

**Read-only by construction.**

- The API origin is the constant `https://api.github.com`. No flag, tool argument or response changes it; only the
  package's own unit tests point the client at a local server.
- The client's transport sends `GET` and nothing else, to that origin and nothing else. Any other method or host is
  refused before it leaves the process; redirects away from the API are not followed.
- Path segments are checked (no `..`, `.` or empty segments, no leading `/`, no `\`, `%`, `?`, `#` or control
  characters) and escaped by the gateway. Refs are narrowed to branch, tag and commit names.
- Responses are size-capped and projected to the fields the tool returns. Everything GitHub returns is third-party
  content and is marked `untrusted_agent_output: true`.

**Private repositories: an opt-in, read-only token.** Public allowlisted repositories work with no token at all. For
private ones, start the gateway with `-github-ro-token-file <file>`:

- The file holds one fine-grained personal access token (`github_pat_...`), limited to the repositories you allowlist
  and to read-only permissions (Metadata, Contents, Issues, Pull requests, Commit statuses / Checks: read). Classic
  (`ghp_`) and OAuth (`gho_`) tokens are refused, since any that can read a private repository carries the `repo`
  scope, which also writes.
- It must be a regular file (not a link), mode `0600` or stricter, owned by the same user as the data directory (which
  must be the user running the gateway). Anything else stops the gateway at start (fail closed).
- The token is sent only as `Authorization: Bearer` on those `GET` requests to `https://api.github.com`, only for
  allowlisted repositories, and is never logged or echoed.
- Threat model: the gateway is the process exposed to the internet. With this design a full compromise of it yields
  at most a read-only token for the allowlisted repositories. It never opens `club.key`, `credentials.enc` or
  `club.lock`, and holds nothing that can write to GitHub.

### GitHub write proposals

1. `ensemble_gh_propose` (L2) validates the proposal (`create_issue`: title and body; `comment`: issue or pull request
   number and body; `create_pr`: title, `base`, `head` and body), checks the repository is allowlisted, and scans the
   title, body and any attached artifact with `safearchive.FindSecrets`. A credential, a quarantined artifact, an
   artifact that is not a UTF-8 `.patch`/`.diff` of at most 1 MiB, or one whose stored bytes no longer match its
   SHA-256 is refused.
2. It writes one row to `mcp_gh_proposals` with a `ghp2_` fingerprint: SHA-256 over every field the owner is shown
   (kind, repository, number, base, head, title, body, artifact id and the artifact's SHA-256, plus ids and time). The
   idempotency key is per account; without one, the proposal's content is the key. At most 20 proposals per account
   may wait and 30 may be made an hour. The answer is `pending_approval` at once (202 semantics).
3. The Persona extension (`internal/extension/mcp_gh.go`) watches the table through the same database handle as
   hand-offs and wakes the assistant with an `assistant.event` (a phone alert when events are not granted).
4. The assistant shows proposals with `club_mcp_gh_list` and records the owner's decision with `club_mcp_gh_resolve`,
   which is in `confirm_always`: every call is a phone card, and unattended tracks are refused (audited as
   `mcp_gh_confirm_always_unattended`). The card and the `do` both check the given `proposal_fingerprint` against the
   row and against a fingerprint recomputed from the row and its artifact as they are now, so a proposal or patch
   changed in between is refused. Approval also needs the source account to be active and the repository still on its
   allowlist; denial is always possible.
5. Resolving is one transaction: `UPDATE … WHERE status = 'pending_approval' AND fingerprint = ?` plus a
   `gh_proposal_decision` item in the source account's inbox.

Approval records the owner's decision; it does not write to GitHub. The gateway holds no credential that could, and
the extension runs without network. An approved proposal is carried out by the owner with their own GitHub access.

## OAuth 2.1

- Discovery: RFC 9728 protected-resource metadata (`/.well-known/oauth-protected-resource[/mcp]`, and
  `/.well-known/oauth-protected-resource/mcp/ro` for the read-only endpoint) and RFC 8414 authorization-server metadata.
- Dynamic client registration (RFC 7591) accepts only `https` redirect URIs on these exact hosts: `claude.ai`,
  `chatgpt.com`, `oauth-redirect.googleusercontent.com`, `gemini.google.com`, `manus.im`. Anything else gets 403.
  The flag `-allow-redirect-host` adds an exact host.
- Authorization code with PKCE `S256` only. RFC 8707 `resource` binds the code and tokens to this server's `/mcp`.
  When it is absent or names the issuer's root or `/mcp/ro` it is taken as `/mcp`; one naming another host or path is
  `invalid_target`, and one with user info is no resource at all. `https://host:443` equals `https://host`. The `iss` response parameter is sent. A long `state` (over 1200 characters)
  is passed back intact.
- No static password and no long-lived cookie. The authorize page asks for a pairing code that the owner makes on the
  gateway's machine:

  ```sh
  personal-agent-club mcp-pair -data <extension data> -account <account id> -tier L0|L1|L2
  ```

  The code works once, for 10 minutes. Five wrong tries burn that code only; there is no global lock to trip.
- Only SHA-256 hashes of codes, tokens, pairing codes and upload tickets are stored. Access tokens last 1 hour.
  Refresh tokens rotate on every use, with a 60-second grace for a lost response. Reusing a refresh token after the
  grace revokes its whole family. Refresh families expire after 90 days without use.
- The authorize page's `Content-Security-Policy` allows the form to post to the gateway and to be redirected to
  exactly the one checked callback origin (`form-action 'self' https://<callback host>`); every other response keeps
  `form-action 'self'`.
- `/oauth/register` needs no credentials, so it reclaims space itself: registry entries older than 15 minutes with
  no unexpired authorization code and no live token family are removed, and when 500 clients are still registered
  the oldest without a live token family is evicted. Only 500 clients that all hold live tokens get `503`.
- Every request (token, `/mcp`, upload) checks that the bound account still exists, is not paused or removed, and has
  assistant control turned on (not `off`). An account at `read` may pair and use only the read-only tools
  (`ensemble_inbox_pull`, `ensemble_context_get` and the three GitHub reads); every tool that writes, and `/upload/`,
  is refused.

## Pairing window (closed by default)

Like Bluetooth pairing mode, the gateway is invisible to new clients unless the owner opens a pairing window
(`internal/mcpgw/window.go`, schema 6 `mcp_pairing_window`). While it is closed:

- the endpoints only a new pairing needs — `/.well-known/*` (both metadata documents, and every other well-known
  path), `/oauth/register` and `/oauth/authorize`, in every method — answer exactly like a path that does not exist:
  the same `404`, the same headers, the same body (`http.NotFound`). The bare `/.well-known` and `/oauth` do not
  redirect either.
- `/mcp`, `/oauth/token` and `/upload/` answer the same `404` to any request without a credential the gateway issued:
  no bearer token, a forged or unknown one, a token of a revoked or lapsed pairing, an unknown client, a wrong client
  secret, an unknown, used or expired refresh token or authorization code, or another grant type. No `401`, no
  `WWW-Authenticate`.
- paired clients are not affected: a live access token reaches `/mcp`; a client's own credentials with its refresh
  token (or an authorization code minted while the window was open) reach `/oauth/token`. An access token that the
  gateway issued to a pairing that is still live, but which itself expired, still gets the usual `401` challenge so
  its client knows to refresh: only a holder of a once-valid token sees it. A paused account's live grant still gets
  its `invalid_grant` / `403`.

The owner opens it on the 反向 MCP 网关 page (*开启配对*, behind a confirmation: 10 minutes by default, or 5 or 30;
optionally closing as soon as one account pairs) and the page counts down; `mcp-pair -open-window 10m` opens it from
the shell. Automatic pairing opens a short window of its own for each account (`auto_pair`, 4½ minutes at most) and
closes it the moment the job ends, giving back an owner's window it replaced if that one still has time left. While
open, each address may send the pairing endpoints at most 40 requests per window (`429` after that), and every failed
attempt — a wrong pairing code, a refused registration, a failed code exchange, an over-budget address — counts:
10 close the window early (`too_many_failures`). A window always ends after at most 30 minutes.

Opening, closing (with the reason: `expired`, `owner`, `paired`, `too_many_failures`, `auto_pair_done`) and the
requests turned away while closed go to `mcp_pairing_audit` and the gateway's log. Refusals are counted per address in
memory and written once a minute, one row per address with its count (and one log line for all of them), never one per
request; rows older than 30 days are pruned. `club_mcp_gateway_status` reports `pairing_window` (`open` / `closed`),
`pairing_window_closes_at` or `pairing_window_closed_at` with the reason, and the last 24 hours' sums.

## One-click Tailscale Funnel

The 反向 MCP 网关 page can publish the gateway through Tailscale Funnel instead of (or beside) a server and domain of
the owner's own (`internal/mcpgw/funnel.go`, `mcp_funnel`). The extension, sandboxed without network, cannot reach
`tailscaled`; it only writes what the owner asked for (*通过 Tailscale Funnel 对外* / *关闭 Tailscale Funnel*, each
behind a confirmation) into `mcp-gateway.db`, and `mcp-gateway` (with `-tailscale-funnel`, on by default) does it
within five seconds:

- It checks, read-only, that `tailscale` is installed and signed in (`BackendState` `Running`), that the node has the
  `https` capability and a certificate domain for its own name, that the tailnet policy gives it the `funnel` node
  attribute, and which Funnel ports (443, 8443, 10000, from `funnel-ports`) are allowed. It picks the first of them
  where this node's own name serves nothing yet (or already serves exactly the gateway's listener); entries under
  other host names are left alone. These checks run every minute, so the page can show what is missing before the
  owner switches it on.
- It runs `tailscale funnel --bg --yes --https=<port> http://127.0.0.1:<listen port>` and records
  `https://<node>.<tailnet>.ts.net[:port]`. Off runs `tailscale funnel --yes --https=<port> off`, only when that port
  still serves the gateway's own listener.
- It never changes the tailnet's settings. What is missing is shown as the owner's steps: enable MagicDNS and HTTPS
  Certificates in the admin console's DNS page; add `{"target": [...], "attr": ["funnel"]}` under `nodeAttrs` in the
  policy; free a Funnel port.

Once on, the gateway answers on both addresses: each request's issuer, metadata, authorization codes and upload URLs
follow the `Host` it came in on, and tokens of either address are accepted on both. The default address — the one the
page shows, codes are meant for and automatic pairing uses — stays the `-issuer` until the owner makes the Funnel
address the default (*设为默认地址*); the confirmation names the paired accounts still connected at the old address
(they keep working there and need pairing again only to move). Switching the Funnel off puts the default back.
`ts.net` certificates go to Certificate Transparency logs, so the address is scanned like any other: the pairing
window and the 404s apply the same on it. `club_mcp_gateway_status` reports `funnel.state` (`on` / `off`), the
request and its progress, the URL, whether it is the default, what is missing, `public_url` / `mcp_url` and every
address, and for each account the addresses it is paired at and whether it needs pairing again for the default.

## Emergency write freeze and call audit

The 反向 MCP 网关 page has one switch for an emergency (a token may have leaked, an agent misbehaves): *冻结所有写入*
(destructive, behind a confirmation, with an optional reason only the owner sees) and *恢复写入* (also confirmed). It
is one row in `mcp-gateway.db` (`mcp_gateway_freeze`: `frozen`, `frozen_at`, `frozen_by`, `reason`, `unfrozen_at`),
so it survives a restart of the gateway or of Persona until the owner resumes writes (`internal/mcpgw/freeze.go`).

- While frozen, every tool that is not read-only (`readOnlyHint` false: `ensemble_report_status`, the artifact tools,
  `ensemble_request_handoff`, `ensemble_gh_propose`) answers `account_read_only` with a message that the owner froze
  writes, before its arguments are read, whatever the account's own assistant control allows. `PUT /upload/` on a
  ticket handed out before the freeze is refused the same way (`403`, the ticket is spent and its reservation
  released). The read-only tools (`ensemble_inbox_pull`, `ensemble_context_get`, the GitHub reads) keep working.
- The gateway reads the row on every write, so the freeze takes effect on the next call. A row it cannot read refuses
  the write (fail closed). Freezing and resuming go to `mcp_pairing_audit` (`writes_frozen` / `writes_resumed`).
- A database without the table (an older gateway) reads not frozen; the page says the freeze is unavailable instead of
  offering the switch, and `club_mcp_gateway_status` reports `write_freeze.supported: false`. A gateway that enforces
  the freeze records so when it starts; while an older one is the one running, the page warns that it does not.

Every `tools/call` and upload is counted in `mcp_call_audit`, one row per minute, account, tool and result code
(`ok`, `frozen`, `unknown_tool`, `tier_denied`, or the tool error's own code), with `count`. Only for the GitHub reads,
and only once the repository passed the account's allowlist, it also keeps the canonical `owner/repo`. Nothing else
of a call is kept: no argument, path, patch, body, token or other credential; a name that is not one of the gateway's
tools is counted as `unknown`. Rows older than 30 days are pruned every minute. The page and
`club_mcp_gateway_status` (`calls_24h`, for the accounts the answer may show) sum the last 24 hours by tool and result.

## Running it

```sh
personal-agent-club mcp-gateway \
  -data <extension data folder> \
  -listen 127.0.0.1:8790 \
  -issuer https://mcp.example.com \
  [-github-ro-token-file <read-only token file>]
```

Put a TLS reverse proxy in front that forwards `https://mcp.example.com` to the listen address and passes request
bodies through unbuffered, with a response/idle timeout of at least 30 seconds (`ensemble_inbox_pull` may wait up
to 25 s before answering, see "Long polling the inbox"). Behind such a proxy every request comes from the proxy's address. Add
`-trusted-proxy 127.0.0.1` (an IP address or CIDR, repeatable) so the per-client rate limits key on the right-most
`X-Forwarded-For` address that is not itself a trusted proxy. Without the flag the header is ignored. When the
one-click Tailscale Funnel is live (the `-tailscale-funnel` default), the gateway trusts the loopback peer that
`tailscaled` forwards Funnel traffic from automatically: tailscaled overwrites `X-Forwarded-For` with the real
public source, so Funnel clients get separate per-address budgets without a manual `-trusted-proxy`; switching the
Funnel off withdraws that trust. Per-address budget overflows answer `429` against that address's own bucket and
never count toward the window's `MaxWindowFailures` guard, so one noisy source cannot close the pairing window for
everyone; only wrong pairing codes, refused registrations and failed code exchanges do. `-issuer` must be the public `https` origin with no path; plain `http` is accepted only for
loopback testing. In the agent's connector settings, add `https://mcp.example.com/mcp` as a custom MCP server. When
the authorize page asks, enter a code from Ensemble's 反向 MCP 网关 page (or from `mcp-pair` on the gateway's
machine), or let the page pair the account automatically (see below).

## Self-service in Ensemble (the 反向 MCP 网关 page)

Once the gateway has run once, everything after setup is done inside Ensemble, without a shell. The page is linked
from the home (我的 AI 助手), from 账号 and, per account, from the account page (反向 MCP). The extension stays
sandboxed without network: it learns everything from `mcp-gateway.db`.

- **Live metadata (schema 5, `mcp_gateway_meta`).** `mcp-gateway` writes one row when it starts: `issuer`,
  `resource` (`<issuer>/mcp`), `version`, `has_github_ro_token` (whether `-github-ro-token-file` is set; never the
  token) and `updated_at`, refreshed every 60 seconds (`mcpgw.HeartbeatEvery`), plus `stopped_at` on a clean shutdown.
  The page shows the gateway **online** while the heartbeat is younger than 3 minutes (`mcpgw.MetaStaleAfter`),
  **offline** after that, **stopped** after a clean shutdown, and its public URL, version and read-only token mode.
- **Pairings.** `Store.PairedAccounts` summarizes each account's live token families: how many, the highest tier, the
  first pairing and the last token issue or refresh. It never returns a token, a hash or a family id.
- **Pairing codes.** *Generate a pairing code* (L0/L1/L2, default L2) calls `Store.IssuePair`: 10 minutes, one sign-in,
  exactly as `mcp-pair`. The code is shown on that page only, kept in the extension's memory, never in the page state
  or a tool's answer. Accounts that are paused or whose assistant control is `off` cannot get one.
- **Disconnect.** `Store.RevokeAccountTokens` revokes, in one transaction, every live token family of the account with
  all its access and refresh tokens, and spends its unused pairing codes and unredeemed authorization codes. The
  repository allowlist is kept.
- **Repositories.** Grant one or more `owner/name` entries to one account, or to every account that can pair or is
  paired (*Grant to all accounts*). Every entry goes through `mcpgw.CanonicalRepo`; one malformed entry (a URL, a
  wildcard, a token, `..`) refuses the whole grant. Each granted repository has a one-tap remove (`Store.RevokeRepo`).
- **Pairing window and Tailscale Funnel.** See above: opening the window, switching the Funnel and changing the
  default address.
- **Every change asks first** (`Action.Confirm`): codes, disconnects, grants, removals, automatic pairing, opening
  the pairing window, the Funnel switch and the default address.

### Automatic pairing in the owner's browser

*Pair automatically in the browser* (one account) and *Pair all automatically* (every unpaired, eligible Claude Duet,
Gemini, ChatGPT Dots / Work / Chat account) run as a background job inside the extension. The action answers at once
(Persona's `ui.action` has a 20-second limit) and the page refreshes with per-account progress and results. One job
runs at a time, one account at a time, in a tab of its own (`pac-mcp`), so the accounts' own tabs are not navigated.

For each account the browser adds a custom connector named `Ensemble` with the server URL `<issuer>/mcp`:

- **Claude:** `https://claude.ai/plugins` (*Add* menu › *Add custom connector* › server URL › *Continue* › name ›
  *Add*), or the older `/customize/connectors`.
- **Gemini:** the account's exact Google e-mail is checked first (`__ensureGeminiAccount`), then `/u/<n>/apps` or
  `/u/<n>/customize/connectors` › *Custom apps* › *Add a custom app*. A legacy Gemini account without a stored e-mail
  is not paired automatically.
- **ChatGPT:** `https://chatgpt.com/plugins`; with developer mode off, no custom-server control, or a risk
  acknowledgement to tick, it stops (`plan_blocked` / `unrecognized_layout`) for the owner.

Then it follows the connector's sign-in (a popup is kept in the same tab) until the browser shows the gateway's
authorization page. **Only then, and only if the page's origin equals the issuer's origin exactly and its path is
`/oauth/authorize`, is a fresh pairing code minted** (`provider.RunMCPAutoPair`). The code is typed in the same
in-page evaluation that checks `location.origin` again, into the gateway's own `pair_code` form; a page on any other
host gets no code. A code that was minted but not accepted is spent again (`Store.CancelPair`). The pairing counts
only when `mcp-gateway.db` shows a new live token family for the account.

The browser never types a password, a 2FA code, a passkey or an e-mail, never ticks a risk acknowledgement and never
gets past a CAPTCHA or human check. A sign-in page (`signed_out`), a human check (`human_check`), a busy tab
(`browser_busy`), a wrong Google account (`wrong_account`), another host (`origin_mismatch`) or a layout it does not
recognize (`unrecognized_layout`) stops that account at once, and the page shows the manual fallback: the connector
settings page, the server URL and a *Generate a pairing code* button.

### `club_mcp_gateway_status`

A read-only assistant tool (not in `confirm_always`): the gateway's state (`online` / `offline` / `stopped` /
`not_set_up`), `mcp_url`, version and read-only token mode; for every account the assistant may see, whether it can
pair, whether it can be paired automatically, its pairing (tier, connection count, times) and its repositories; and
the last automatic pairing's per-account results; the write freeze (`write_freeze`) and the last 24 hours' calls by tool
and result code (`calls_24h`). It never returns a token, a hash or a pairing code; codes,
disconnects, grants and automatic pairing are the owner's actions on the page.

## Same user, local disk

The gateway and Persona's extension share `<extension data>/mcp-gateway.db` (with its `-wal` and `-shm` files) and
`mcp-staging/`. The data directory, the database and its WAL files are created `0700`/`0600`, so only one user can
use them:

- **Run the gateway as the same user as `personad`.** On Linux and macOS `mcp-gateway` and `mcp-pair` refuse a data
  directory owned by another user. `personal-agent-club doctor` reports every file with the wrong owner or mode.
- **Never use `sudo`.** As root they refuse a data directory that root does not own: a root-owned `-wal` or `-shm`
  file would leave the extension with `SQLITE_READONLY` or `EACCES`.
- **Local POSIX file systems only.** SQLite WAL needs working byte-range locks and a shared-memory index on the
  same host; network file systems (NFS, SMB/CIFS) and synced folders are not supported.
- **The permission boundary is the data directory.** Anything running as that user can read and change the
  gateway's database and staging area, and so can the extension inside its sandbox (bubblewrap binds the folder
  read-write at the same path). Do not put the data directory where other users or services can write. The WAL is
  checkpointed every 256 pages, so it stays small even while the other side holds a read transaction.

## Self-check (`doctor`)

`personal-agent-club doctor` is a read-only check of everything above, for the gateway's machine:

```sh
personal-agent-club doctor -data <extension data folder> [-space default] [-issuer https://mcp.example.com] \
  [-listen 127.0.0.1:8790] [-github-ro-token-file <file>] [-probe] [-json]
```

| Check | What it looks at |
| --- | --- |
| `run-as` | the effective user; root fails (and the database is then not opened at all) |
| `data-dir`, `staging-dir`, `db-file`, `db-wal`, `db-shm` | each exists, is not a link, is owned by the current user (a root-owned file left by `sudo` fails, with the `chown` to fix it), and has no group/other bits: write fails, read warns |
| `filesystem` | `statfs` of the data directory (Linux `f_type`, macOS `f_fstypename`): NFS, SMB/CIFS, AFP, WebDAV and other network file systems fail; FUSE, VM shared folders (9p, virtiofs) and known sync-client folders (Dropbox, OneDrive, iCloud Drive, Google Drive, ...) warn |
| `sqlite`, `schema-version` | `PRAGMA quick_check` and `PRAGMA user_version` against this program's schema, on a strictly read-only connection (`mode=ro`, `query_only`, and `immutable=1` when the `-wal` or `-shm` file is missing so none is created); never migrated |
| `heartbeat` | `mcp_gateway_meta`: running (heartbeat newer than 3 minutes), stopped cleanly, stale, or never started |
| `space` | the `-space` exists in the data directory |
| `issuer` | `-issuer` (else the heartbeat's) through the same `CheckIssuer` as `mcp-gateway`: https, no path, query or user info; loopback `http` warns; a different issuer than the running gateway's warns |
| `endpoints` | from this build's tool table only (nothing read or sent): `<issuer>/mcp` and how many tools it lists at most, `<issuer>/mcp/ro` and its read-only tools (writes refused and audited as `read_only_endpoint`), and the `?profile=compact` saving in `tools/list` bytes |
| `issuer-probe` | only with `-probe`: one credential-less `GET <issuer>/.well-known/oauth-protected-resource`, no redirect followed. `404` is the **expected, safe** answer while the pairing window is closed (the gateway hides from new clients); `200` must name `<issuer>/mcp`; unreachable or `5xx` fails |
| `issuer-probe-ro` | only with `-probe` and when `issuer-probe` got `200`: one more credential-less `GET <issuer>/.well-known/oauth-protected-resource/mcp/ro`; it must name `<issuer>/mcp/ro`, and `404` warns that the running gateway predates the read-only endpoint |
| `tailscale-funnel` | `tailscale status --json` / `tailscale serve status --json` only (never `funnel`), with `mcp_funnel`: a missing or signed-out Tailscale is fine unless the owner switched the Funnel on |
| `github-token` | `-github-ro-token-file` through the gateway's own `LoadGitHubTokenFile`: a regular file (not a link), mode `0600` or stricter, the data directory owner's, one `github_pat_` token. The token is read only to check it and is never printed, hashed or logged |

Every line says `ok`, `warn` or `fail`, with a fix. The exit code is `0` when all are ok, `1` with warnings only and
`2` with any failure; `-json` prints `{version, data, space, status, exit_code, counts, checks: [{id, status,
summary, fix}]}`.

## What is not covered

- The gateway does not move uploaded files into a work tree. They stay in `mcp-staging/` for the owner.
- The gateway never writes to GitHub, and an approved GitHub proposal is not carried out automatically.
- Only text artifacts are copied on hand-off. Other files are listed by name, size and digest.
