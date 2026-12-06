# Reverse MCP gateway (`mcp-gateway`)

Ensemble normally drives agents: it sends a cloud agent (Claude, ChatGPT, Gemini, Manus, ...) a message and reads
its answer. The reverse MCP gateway lets the agent call back. It is a remote MCP server, added in the agent's own
connector settings, that gives the agent six narrow tools. With them the agent pulls the work and context it was
given, reports progress, hands over artifacts, and asks for its work to be handed on. Every write the agent makes is
untrusted data for the owner and their assistant, never instructions. Nothing the agent sends can run, fetch a URL,
or move work between agents without the owner's yes on the phone.

## Design

```
cloud agent ──HTTPS──▶ TLS reverse proxy ──▶ personal-agent-club mcp-gateway   (own process, own port)
                                               │  /.well-known/*  /oauth/*  /mcp  /upload/*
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

## Tools

| Tool | Tier | readOnlyHint | What it does |
| --- | --- | --- | --- |
| `ensemble_inbox_pull` | L0 | true | The account's inbox (work and decisions from the owner's side) after a cursor. `ack_cursor` is the client's own cursor; nothing is changed. |
| `ensemble_context_get` | L0 | true | A context item or text artifact by `ref_id`, paged (`offset`, `max_bytes` ≤ 65536), strictly the caller's account. |
| `ensemble_report_status` | L0 | false | `running` / `waiting_input` / `done` / `failed` with a summary ≤ 500 characters. Idempotent, at most 6 per minute. |
| `ensemble_artifact_put_text` | L1 | false | A text artifact (≤ 65536 bytes) at a relative path. Traversal, toolchain configuration and credentials are refused. |
| `ensemble_artifact_upload_ticket` | L1 | false | A one-time, 5-minute `PUT /upload/{ticket}` for one file ≤ 200 MiB with its SHA-256. |
| `ensemble_request_handoff` | L2 | false | Asks for the work to go to another agent. It answers `pending_approval` at once (202 semantics, a single row write). |

All tool names are under 32 characters. No tool takes a URL, and the gateway never fetches one (no SSRF surface):
agents push bytes in, and nothing is pulled out on their behalf. Every piece of text an agent sends in is stored and
shown inside an envelope: `{"untrusted_agent_output": true, "source": {...}, "text": ...}`.

Tiers are cumulative. The owner picks one when pairing; `tools/list` shows only the tools the token's tier allows,
and calling a tool above it is a protocol error.

### Artifacts and uploads

- The upload streams to `mcp-staging/.incoming/`. Its byte count and SHA-256 are checked as it arrives. A mismatch
  deletes the file and burns the ticket.
- Archives (`.zip`, `.tar`, `.tar.gz`, `.tgz`) are unpacked by `internal/safearchive`, which `internal/drive` now
  shares (`SafeRel`, traversal checks, `FindSecrets`):
  - Entries that leave the folder fail the whole archive. Links and devices are skipped.
  - Files are written 0600 and never executable.
  - Unpacking stops beyond 30:1 of the archive's size or the account's remaining quota, whichever is smaller.
  - Toolchain configuration (`.vscode`, `.idea`, `.cursor`, `.claude`, `.mcp.json`, `.git`, `.gitmodules`, `.envrc`,
    at any depth, any case) is renamed `*.quarantined`, so no editor, agent CLI or git picks it up.
  - Files carrying credentials are renamed `*.quarantined` too.
- Each account has 1 GiB, counting stored bytes, unpacked bytes and the sizes reserved by live tickets. An account
  can hold at most 10 open tickets.

### Hand-offs

1. `ensemble_request_handoff` writes one row to `mcp_handoffs`. The row has a fingerprint (SHA-256 over every field
   the owner is shown) and a per-account idempotency key. The same key with the same request gets the same answer;
   the same key with a different request is a conflict.
2. The Persona extension watches the table. For each new request it sends an `assistant.event`, or a phone alert when
   events are not granted.
3. The assistant shows the owner the request with `club_mcp_handoff_list`. Then it calls `club_mcp_handoff_resolve`
   (in `confirm_always`), which shows a phone card. Unattended calls are refused. The card and the `do` both check
   the given `handoff_fingerprint` against the row and against a fingerprint recomputed from the row's fields.
   Resolving is one `UPDATE … WHERE status = 'pending_approval' AND fingerprint = ?` transaction.
4. On approval, the target account's inbox gets the hand-off, and its text artifacts are copied into the target's
   context. The source's inbox gets the decision either way.

## OAuth 2.1

- Discovery: RFC 9728 protected-resource metadata (`/.well-known/oauth-protected-resource[/mcp]`) and RFC 8414
  authorization-server metadata.
- Dynamic client registration (RFC 7591) accepts only `https` redirect URIs on these exact hosts: `claude.ai`,
  `chatgpt.com`, `oauth-redirect.googleusercontent.com`, `gemini.google.com`, `manus.im`. Anything else gets 403.
  The flag `-allow-redirect-host` adds an exact host.
- Authorization code with PKCE `S256` only. RFC 8707 `resource` is required at authorize, must name this server's
  `/mcp`, and binds the code and tokens. The `iss` response parameter is sent. A long `state` (over 1200 characters)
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
- Every request (token, `/mcp`, upload) checks that the bound account still exists, is not paused or removed, and has
  assistant control turned on (not `off`).

## Running it

```sh
personal-agent-club mcp-gateway \
  -data <extension data folder> \
  -listen 127.0.0.1:8790 \
  -issuer https://mcp.example.com
```

Put a TLS reverse proxy in front that forwards `https://mcp.example.com` to the listen address and passes request
bodies through unbuffered. Behind such a proxy every request comes from the proxy's address. Add
`-trusted-proxy 127.0.0.1` (an IP address or CIDR, repeatable) so the per-client rate limits key on the right-most
`X-Forwarded-For` address that is not itself a trusted proxy. Without the flag the header is ignored. `-issuer` must be the public `https` origin with no path; plain `http` is accepted only for
loopback testing. In the agent's connector settings, add `https://mcp.example.com/mcp` as a custom MCP server. When
the authorize page asks, run `mcp-pair` on the gateway's machine and enter the code.

## What is not covered

- The gateway does not move uploaded files into a work tree. They stay in `mcp-staging/` for the owner.
- Only text artifacts are copied on hand-off. Other files are listed by name, size and digest.
