# Cursor Cloud in the shared inbox

This layer depends on the VVT-170 inbox. It leaves the native account page, the default Cursor target, the deployment manifest and existing grants alone. The extension manifest on the reviewed main is 0.7.72. The separately reported live bridge 0.7.73-bridge.2 is outside this build.

## User flow

Open New Task, select Add Cursor Cloud account, enter the key and click Protect key. Confirm the current vault on the second click. Existing accounts can skip pairing. Select an account, list saved environments or enter the exact name, choose an OS and check the active build. A successful check verifies metadata only. It proves neither guest identity nor remaining quota. Enter the prompt, verify included quota independently, confirm the charge warning and start once. If the outcome is unknown, check Cursor before attempting another launch. The provider uses its existing client-assigned ID reconciliation. No paid run is part of the automated tests.

## Integration

Standalone uses the normal Web Hub, a direct loopback connection or TLS, the configured owner space, the Web marker and admin authorization. Demo mode cannot add accounts or launch. A reverse proxy terminating TLS without TLS to the Hub is intentionally blocked.

For Companion, run `node internal/web/companion/build.cjs NEW_STAGING_DIRECTORY`. This creates only a page payload under web/privileged/ensemble-inbox and a web_bundle.json fragment. The extension registers this dedicated page with companion.Page. scripts/package.sh stages the same files and declares the exact actions and queries in both packaged manifests. Keep the host confirmation metadata. Never attach these handlers to the native account page. The host must check the live owner, collection access, account and action, deny unsupported operations, and tear down the page on revocation. Do not share a club, storage location, vault or review cache between owners. The fragment neither installs a page nor grants permissions.

The password field is cleared when protection begins. Web Crypto seals up to 190 UTF-8 bytes to a transient page/server RSA-OAEP public key using SHA-256 and a single-use label. Only ciphertext crosses the action channel. The standard Cursor verifier and owner vault handle pairing. No key is put in a URL, application log or browser storage. Secure contexts are required. A three-minute single-use review binds the account, environment name, OS, environment ID and active build. The provider repeats its normal checks before dispatch, including rejecting ambiguous names, unknown OS, repo overrides and inactive builds. Logs contain operation, space, account ID and outcome only. The saved environment is chosen per task and never replaces shared adapter settings.

## Verification

Use the Go build and Node commands in VVT-170.md. The dual suite builds the same staged JavaScript with the Persona guest and an isolated MessageChannel test host. The Cursor adapter's HTTP transport never forwards traffic. The test verifies sealed pairing, a saved environment list, OS mismatch, a changed active build, renewed consent, one successful request per owner, and isolation. A real Persona installation and a real, independently authorized Cursor run remain separate acceptance steps.

## End-to-end verification

The optional checkbox sends `verify: true` with `club.cursor.start`. Toggling it clears the launch consent. The server appends the fixed request and stores a per-launch tag before the POST, then the run ID after it. See [the guide](../../docs/cursor-e2e.md) for the rules and an attended pilot.

## Lost launch response

The Web flow stores the latest client-assigned agent ID and verification flag in the current account's owner/mode-specific SQLite space before the provider POST. A compare-and-swap against the preview revision prevents concurrent stale previews from overwriting an attempt. A store without this durable operation cannot launch. No prompt or key goes into this record.

If the provider response and immediate GET are lost, reopen New Task, select the same account and choose Recheck last launch. The server obtains the ID from its own record. Only a matching agent and a valid latest run ID can resolve uncertainty through GET. The result verifies launch only. A rejected or missing read never implies that a second POST is safe. An unresolved reservation blocks new Web launches on this account, even after restart. If a process dies before sending or no matching record can ever be verified, manual investigation is required. There is no automatic expiry, retry or override.

The client ID identifies an agent. Cursor accepts the environment name in the creation request. The last metadata check compares the reviewed environment ID, name, platform and active build before dispatch. A change after this check and before provider resolution remains possible. No provider-side build pin or guest identity is implied.

A successful recheck may also settle the run of a launch that asked for end-to-end verification. It reads the run list and records the run only when the complete list holds exactly one.
