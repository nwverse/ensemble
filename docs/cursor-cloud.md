# Cursor Cloud in Ensemble: macOS first

Ensemble's Cursor Cloud provider is a small integration with the [official
Cloud Agents API](https://cursor.com/docs/cloud-agent/api/endpoints). It lists
active agents and recent final run replies, reads latest run status, and can
start, follow up, or cancel. It does not scrape a private Cursor endpoint,
recover a full Cursor transcript, or use a browser session as an API credential.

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
   saved name in **Cursor Cloud 已保存的环境名称**. Starting stays disabled when
   the setting is blank. This release uses the configured saved name, not an
   assumed macOS selector: verify guest OS separately.
4. With a separate attended approval of the potentially billable operation,
   run one test prompt that reports only OS, architecture and expected workspace
   identity; require no file writes, pushes, or PRs. Check the resulting ID and
   run against Cursor itself and require Darwin on the intended guest. If the
   launch is unconfirmed, look for the existing agent instead of submitting again.
5. For the pairing acceptance, the owner pairs manually from that verified
   guest through Persona's supported pairing procedure and only if that VM
   already has authorized access to the Hub. No keys, pairing codes, browser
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
