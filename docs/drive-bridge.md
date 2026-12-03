# Workspace / Drive Bridge (Phase 1)

A one-way, audited way to hand a local project to an AI service that reads Google Drive (Gemini Tasks), and to bring
back what it produced. Code: `internal/drive` (data plane, policy), `internal/extension/drive_tools.go` (assistant
tools), `cmd/personal-agent-club/drive.go` (standalone CLI).

When the agent can have GitHub's official remote MCP connected in its own settings, prefer that: it reads and writes
the repository live, with nothing packed or carried. See [remote-mcp.md](remote-mcp.md).

```
in:  local dir ─ scan ─▶ bundle-<snap>.tar.gz + MANIFEST.md ─ rclone copy ─▶ <root>/ensemble-bridge/in/<snap>/
out: <root>/ensemble-bridge/out/<snap>/ ─ rclone copy ─▶ <out-root>/<binding>/<snap>/<time>/ ─ sanitize
```

## Control plane and data plane

- **Control plane** (the extension): bindings (metadata in the space's settings `drive_*`), Google-account e-mail
  checks, audit entries, and the phone confirmation cards (`confirm_always`).
- **Data plane**: rclone, packing and unpacking run where the files are. In standalone mode that is this computer
  (`personal-agent-club drive …`). Under the Persona hub the extension runs in a `bwrap` sandbox and can only reach
  directories the sandbox exposes; a paired-computer executor is the Phase 2 item — the `drive.Runner` interface is
  the seam for it.
- **rclone is not linked in.** `go.mod` gains nothing; the bridge runs the `rclone` CLI (`PATH`, or
  `$PERSONAL_AGENT_CLUB_RCLONE`) with a scrubbed environment (no `RCLONE_*`, proxy variables kept).

## Credentials

- A binding must bring its **own OAuth client** (client id + secret). rclone's shared client
  (`202264815644.apps.googleusercontent.com`) and an empty client are refused: the shared one answers 403 under load.
- Bind from an existing rclone remote: `club_drive_bind {rclone_config_path, remote, root_folder_id?, email?}` or
  `personal-agent-club drive bind -rclone-config FILE -remote NAME -yes`. The OAuth material is read from the file,
  never passed through the conversation. A password-encrypted rclone config is refused.
- Bind asks Drive which account the token belongs to (`rclone config userinfo`); a declared `email` that differs is
  refused, and nothing is kept.
- OAuth material is sealed in the space's vault (`vault.File`, AES-256-GCM) under `drive/<binding>`; the core gives
  the bridge a view that reaches only `drive/…` entries and `drive_…` settings.
- Each rclone run gets a fresh `rclone.conf` (0600) in a fresh 0700 temporary directory, removed when the run ends
  (`defer`). A token rclone refreshed is read back and sealed again. Runs of one binding are serialized
  (`keyedLocks`, cancellable by context) so two refreshes never overwrite each other.

## Sending in (`club_drive_sync_in`)

1. The target account (`account_id`) must be handed to the assistant (level confirm or above) and its e-mail must be
   the binding's (case-insensitive exact match). No e-mail on the account means no.
2. Scan of `source_dir` (absolute; not `/`, not `$HOME` itself):
   - **non-overridable blacklist** (no `.gitignore` negation brings these back): directories `.git`, `.hg`, `.svn`,
     `node_modules`, `vendor`, `.ssh`, `.gnupg`, `.aws`, `.azure`, `.gcloud`, `.kube`, `.docker`, `.persona`,
     `.personal-agent-club`, `.terraform`, `.venv`, `venv`, `__pycache__`; files `.env`, `.env.*`, `*.env`, `.envrc`,
     `*.key`, `*.pem`, `*.p12`, `*.pfx`, `*.jks`, `*.keystore`, `*.kdbx`, `*.ovpn`, `credentials*`, `club.key`,
     `hub.json`, `id_rsa*`, `id_dsa*`, `id_ecdsa*`, `id_ed25519*`, `.netrc`, `.npmrc`, `.pypirc`, `.git-credentials`,
     `rclone.conf`, `credentials.enc`, `*.tfstate*`, `service-account*.json`, `secrets.*`, `.htpasswd`;
   - the project's `.gitignore` files (nested, `!`, anchored, `**`);
   - every symbolic link is left out (counted as `symlink` or `symlink_escape`), devices/sockets/pipes too;
   - files over 50 MB are left out; more than 5000 files or 200 MB in total blocks the sync.
3. **Secret pre-check** on the first 2 MB of every file: private key blocks, AWS, Google API key / OAuth secret,
   Anthropic, OpenAI, GitHub, GitLab, Slack, Stripe, Groq keys, Google refresh tokens. Any hit blocks the sync; the
   error names the file and the kind, never the value.
4. The card shows the dry run: files, bytes, exclusions by reason with a few examples.
5. On yes: scanned again, packed into `bundle-<snap>.tar.gz` (mode 0644, no owners; each file reopened with
   `O_NOFOLLOW` and checked against the scan, so a file swapped for a link is refused) and `MANIFEST.md` (files,
   sizes, sha256, exclusions, output folder; the source's base name only), and copied with `rclone copy --immutable`.

`drive_refs: [{binding_id, snapshot}]` on `club_agent_start` / `club_agent_send` appends a block naming the bundle,
the manifest and the output folder `ensemble-bridge/out/<snap>/`, after checking every ref is a known snapshot of a
binding whose e-mail is the target account's.

## Bringing out (`club_drive_pull_out`)

- The card shows the results folder's files and size (and what is not brought back: unsafe names, > 200 MB, native
  Google Docs).
- Files land in a **new** directory `<out-root>/<binding>/<snap>/<time>/` (downloaded to `.partial`, renamed when
  clean). `<out-root>` is the extension's data directory `drive-out/` (standalone: `<data>/drive-out` or `-out`). A
  destination inside a Git work tree is refused; nothing existing is overwritten.
- Sanitize: symbolic links and special files deleted, exec bits removed (0644), `.tar.gz`/`.tgz`/`.zip` unpacked to
  `<name>.extracted/` with Zip Slip checks (absolute names, `..`, drive letters, backslashes refused; links, hard
  links and devices in archives skipped; 5000 files / 500 MB / 200 MB per file).
