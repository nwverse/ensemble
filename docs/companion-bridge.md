# Companion bridge

Lets a standalone Ensemble web server (`serve -web`) on the hub's computer list accounts paired in the Persona
extension, read their conversations and ask to send a message, without holding a Persona or account credential.
Everything is off by default.

```
client ─ bearer token ─▶ serve -web ─ unix socket ─▶ ensemble-companion-bridge ─ Persona hub ─▶ personal-agent-club
```

- `serve` answers `POST /v1/web/companion`. The Web Hub's companion workspace uses it (see below).
- `ensemble-companion-bridge` (`cmd/ensemble-companion-bridge`) is an extension of its own. It accepts exactly one hub
  permission, `extensions.call:personal-agent-club`, and refuses to start with any other set.
- `personal-agent-club` decides what may be read or sent. It answers only the bridge's verified extension identity.

## Setting it up

1. Build `cmd/ensemble-companion-bridge` for the hub's platform into `bin/` beside its `persona-extension.json` and
   install that directory. `make dist` and `make package` do not build it.
2. In Ensemble's settings, list the accounts in `companion_account_ids` (at most 16). This alone allows listing them and
   their conversation titles. `companion_content` adds the text of user and assistant messages, and `companion_send`
   (with `companion_content`) adds requests to send.
3. Start the server with the bridge's socket, `<bridge data directory>/standalone-bridge/companion.sock`:

   ```sh
   personal-agent-club serve -web -listen 127.0.0.1:7655 -tokens tokens.json -companion-socket /path/to/companion.sock
   ```

   `-companion-socket` needs `-web` and `-tokens`, and is refused with `-demo`.

Sending uses the extension's new `decisions.raise` permission; the extension also declares `runtime.http`.

## Operations

| `op` | Token | Answer |
| --- | --- | --- |
| `capabilities` | read | the enrolled accounts that are active and whose assistant control is not `off` |
| `sessions` | read | their conversations |
| `thread` | read | text of one conversation; messages that look like they contain a secret are hidden |
| `submit` | write | asks the owner to approve one message (`session_id` `new` starts a conversation) |
| `task` | read | the state of a request: `pending_approval`, `queued`, `delivered`, `denied` or `delivery_unknown` |

`dispatch` is reserved and refused.

## How a send is approved

- The text is one line of at most 200 characters. Text the card would change or cut, or that looks like a secret, is
  refused with `400` (`invalid_request`) and no card is shown, so the owner sees exactly what will be sent.
- Persona shows the owner a card with the target and the exact text. Only the owner's own choice of the approve button
  counts: no default, no free text.
- The approval is tied to the account, conversation, text and current permission. It works for ten minutes from the
  request. After that, sending the same request again asks the owner again.
- Turning the account's assistant control to `off` or `read` ends its open requests, also when it is turned on again.
  Restarting the extension ends them too. A new request needs a new `idempotency_key`.
- An approved request is sent at most once. An unclear outcome is reported as `delivery_unknown` and not retried.

## The companion workspace

A Web Hub whose server has the bridge shows **Settings**, where each browser chooses its workspace:

- **Standalone** is the Web Hub as before. Without a bridge it is the only one and there is no Settings button. The page
  finds out with one `capabilities` request after sign-in.
- **Companion** shows only what the bridge returns. It loads nothing from the standalone side, and when the bridge is
  gone it says so and shows no conversations.

Search covers the titles of the listed conversations; the bridge has no text search. Models, quota, groups, follow
leases and decision buttons are not offered, as the bridge has no operation for them.

After asking to send, the page follows the request with `task` and never repeats a request by itself. `denied` within ten
minutes shows as declined, `denied` after them as expired. A refused text stays in the box with the note that nothing was
sent. When the answer to `submit` is lost, **Ask again** repeats the
same `idempotency_key`, so the message is still sent at most once. Open requests survive a reload of the tab, without
their text. The chosen workspace is kept in `localStorage`, nothing else.

Test with `internal/web/companion-workspace.test.cjs`; how to build what it needs is at its top.

## The socket

The socket has mode 0600 in a directory with mode 0700; both sides check. A lock allows one bridge at a time. When it
starts, the bridge removes a leftover socket only if it belongs to the same user, refuses connections and is still the
same file; anything else is left alone and the bridge does not start.
