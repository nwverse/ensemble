# Cursor Cloud in Ensemble

See the [cloud computer guide](cloud-computers.md) for existing tasks, browser evidence and desktop checks.
See [end-to-end verification](cursor-e2e.md) for asking a new task to record its own evidence.

Ensemble's Cursor Cloud provider is a small integration with the [official
Cloud Agents API](https://cursor.com/docs/cloud-agent/api/endpoints). It lists
active agents and recent final run replies, reads latest run status, and can
start, follow up, or cancel. It does not scrape a private Cursor endpoint,
recover a full Cursor transcript, or use a browser session as an API credential.

Using an account as Persona's main assistant is a separate path without a repository or a saved environment; see
[cursor-cloud-assistant.md](cursor-cloud-assistant.md) (Chinese). Everything below is about jobs.

## Selecting a saved environment

Set `cursor_cloud_platform` and `cursor_cloud_environment` together. The standalone configuration uses `PERSONAL_AGENT_CLUB_CURSOR_CLOUD_PLATFORM` and `PERSONAL_AGENT_CLUB_CURSOR_CLOUD_ENVIRONMENT`. The expected platform must be `macos`, `ubuntu` or `windows`. Omitted platform settings keep the macOS default. Only one target is active at a time. The check requires an explicit matching platform even for Ubuntu. The official API creates by name and cannot bind the request to the observed build or a hosted VM. Verify the running guest before pairing. Clear both settings before reverting to an earlier version.

## Before starting a macOS canary

This patch adds **Check OS and build (read only)** to the Cursor Cloud
account page. The check uses the paired account and issues GET requests only.
Opening the page does not start a check. No API key belongs in extension
configuration. In standalone mode the existing environment setting is
`PERSONAL_AGENT_CLUB_CURSOR_CLOUD_ENVIRONMENT`.

For a disposable environment, use the dashboard with **environment.json
location** set to **None** and **Platform** set to **macOS**. The
[macOS guide](https://docs.grok.com/build/agents-window/cloud-agent/macos)
covers plan and network limitations. Stop if the existing policy disallows
this environment. Keep all Persona credentials and pairing material out of
Builds, repository files, setup scripts, environment variables and prompts.

The provider rechecks on every new agent, even after a successful UI check.
It requires an exact unique saved name across all returned pages, a saved
`environmentJson` string with `platform: macos`, and the newest build to be
successful, non-draft and active. It rejects a default image, an explicitly
inactive snapshot, a newer failed or skipped build, an unfinished page walk
or a repository file that could override the configuration. This conservative
policy applies to new agents. Existing conversations and follow-ups have
their own targets. Never use a follow-up for a fresh canary.

Compare the returned environment and build IDs in Cursor. The
[v1 schema](https://docs.grok.com/build/agents-window/cloud-agents-openapi.yaml)
selects a managed target by name. It cannot atomically pin the verified
build or attest the guest. A name, configuration or image may change between
the check and launch. Use a unique, stable test environment and verify the
guest separately. No fallback or retry is requested by Ensemble.

## Canary and bootstrap acceptance

1. On a nonproduction Hub, install the candidate Ensemble release through the
   normal extension upgrade path with its sandbox on. Save the previous version
   and an extension-data backup before the switch. Check that it starts and
   previous account pages stay usable. Do not disable the sandbox or enable new
   machine permissions to make a smoke test pass.
2. In Cursor, verify that the intended disposable saved environment builds and
   opens on macOS, and has only the required repositories/permissions. A failed
   build is a blocker, not a reason to silently use Linux or relax the tenant's
   network policy. Avoid shared user repositories and production secrets.
3. In Ensemble’s Accounts page add Cursor Cloud with a user-scoped API key
   (enter it in the secret field, not a prompt). Existing agents and final
   replies must appear without starting anything. Set the exact preverified
   saved name in **Cursor Cloud 已保存的环境名称** and run the read-only check.
   Starting stays disabled when the setting is blank.
4. With a separate attended approval of the potentially billable operation,
   run one test prompt that reports only OS, architecture and expected workspace
   identity. Prohibit file writes, pushes and PRs. Check the resulting IDs
   against Cursor itself. In the attended guest terminal, run the checks in
   `scripts/cursor-macos-check.sh` from the approved checkout. Require Darwin,
   arm64 and the expected HEAD. An agent reply alone is insufficient. If a
   launch is unconfirmed, look for the existing agent before doing anything else.
5. For the pairing acceptance, use the official
   [Persona Link Mac installation](https://github.com/nwverse/persona/blob/main/docs/operations/persona-link-install.md)
   and [active Link protocol](https://github.com/nwverse/persona/blob/main/docs/operations/link.md).
   A signed-in owner adds a new Mac in Machines and confirms its identity only
   after it connects. Link redeems the code in an HTTPS authorization header.
   The current local pairing URI also contains the code in its query. If
   query-based secrets are prohibited, stop before issuance until Persona
   provides an approved separate secret input. Only pair manually if the
   verified VM already has authorized access to the Hub and the credential
   can be isolated from the agent. No keys, pairing codes, browser
   cookies or shell enrollment lines in any model prompt or report. Start with
   the least-privileged node allowed by the Hub. Verify that the intended node
   alone appears connected, then run one harmless diagnostic and confirm
   revocation/disconnection. If the guest cannot reach the Hub under the
   existing policy, stop here. A later automatic broker would need an official,
   verifiable workload identity, per-agent audience and binding, single-use
   and short expiry, replay denial, and owner consent before issuing a pairing.
6. Use Cursor's official desktop UI for viewing the test VM when available.
   Persona desktop is a separate acceptance, only over an owner-configured,
   supported desktop service on the paired node; do not access reserved ports
   or extract provider desktop tokens. This build does not add WebRTC, automatic
   machine enrollment, or a Persona Core desktop transport.

## Rollback

Stop the one smoke run if still active and revoke the test node pairing; do not
archive or delete unrelated Cursor agents or remove any existing integration.
Blank the saved environment to disable new starts; unpair the new Ensemble
account and revoke its test API key if no longer needed. Reinstall the previous
known-good Ensemble version through the supported release channel if needed.
Verify the previous accounts and screens still work.
