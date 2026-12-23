package mcpgw

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // the database/sql driver, as internal/store uses it
)

// DBName is the gateway's own database in the data directory. It is the only file the gateway and the extension
// share: the gateway runs outside Persona's sandbox and the extension inside it, and the sandbox binds the extension's
// data directory at the same path, so both open this one file (SQLite WAL, file locks; no socket, no shared memory
// segment, which --unshare-net and --unshare-ipc would cut).
const DBName = "mcp-gateway.db"

// StagingDirName is the gateway's quarantine area for artifacts, under the data directory.
const StagingDirName = "mcp-staging"

// ErrNotFound is a row that is not there (or not the caller's).
var ErrNotFound = errors.New("not found")

// Store is mcp-gateway.db.
type Store struct {
	db *sql.DB
}

// migrations are the schema, one step per version (user_version counts the steps done). Steps are only ever
// appended.
var migrations = []string{
	// 1: OAuth state, pairing tickets, and the L0 bus (inbox, context, status reports).
	`CREATE TABLE mcp_meta (k TEXT PRIMARY KEY, v BLOB NOT NULL);
	CREATE TABLE mcp_clients (
		client_id TEXT PRIMARY KEY,
		secret_hash TEXT NOT NULL DEFAULT '',
		auth_method TEXT NOT NULL,
		client_name TEXT NOT NULL DEFAULT '',
		redirect_uris TEXT NOT NULL,
		created_at INTEGER NOT NULL);
	CREATE TABLE mcp_pair_tickets (
		ticket_id TEXT PRIMARY KEY,
		code_hash TEXT NOT NULL,
		account_id TEXT NOT NULL,
		tier TEXT NOT NULL,
		expires_at INTEGER NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		used_at INTEGER,
		created_at INTEGER NOT NULL);
	CREATE TABLE mcp_auth_codes (
		code_hash TEXT PRIMARY KEY,
		client_id TEXT NOT NULL,
		redirect_uri TEXT NOT NULL,
		code_challenge TEXT NOT NULL,
		resource TEXT NOT NULL,
		account_id TEXT NOT NULL,
		tier TEXT NOT NULL,
		expires_at INTEGER NOT NULL,
		used_at INTEGER,
		family_id TEXT NOT NULL DEFAULT '');
	CREATE TABLE mcp_token_families (
		family_id TEXT PRIMARY KEY,
		client_id TEXT NOT NULL,
		account_id TEXT NOT NULL,
		tier TEXT NOT NULL,
		resource TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		revoked_at INTEGER);
	CREATE TABLE mcp_tokens (
		token_hash TEXT PRIMARY KEY,
		kind TEXT NOT NULL,
		family_id TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		rotated_at INTEGER,
		revoked_at INTEGER);
	CREATE INDEX mcp_tokens_family ON mcp_tokens (family_id);
	CREATE TABLE mcp_inbox (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id TEXT NOT NULL,
		task_id TEXT NOT NULL DEFAULT '',
		kind TEXT NOT NULL,
		body TEXT NOT NULL,
		created_at INTEGER NOT NULL);
	CREATE INDEX mcp_inbox_account ON mcp_inbox (account_id, seq);
	CREATE TABLE mcp_context (
		ref_id TEXT PRIMARY KEY,
		account_id TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		untrusted INTEGER NOT NULL DEFAULT 1,
		content BLOB NOT NULL,
		created_at INTEGER NOT NULL);
	CREATE TABLE mcp_status (
		status_id TEXT PRIMARY KEY,
		account_id TEXT NOT NULL,
		client_id TEXT NOT NULL,
		task_id TEXT NOT NULL DEFAULT '',
		state TEXT NOT NULL,
		summary TEXT NOT NULL,
		dedupe TEXT NOT NULL,
		created_at INTEGER NOT NULL);
	CREATE INDEX mcp_status_account ON mcp_status (account_id, created_at);
	CREATE INDEX mcp_status_dedupe ON mcp_status (account_id, dedupe);`,
	// 2: artifacts and one-time upload tickets.
	`CREATE TABLE mcp_artifacts (
		artifact_id TEXT PRIMARY KEY,
		account_id TEXT NOT NULL,
		client_id TEXT NOT NULL,
		task_id TEXT NOT NULL DEFAULT '',
		kind TEXT NOT NULL,
		name TEXT NOT NULL,
		size_bytes INTEGER NOT NULL,
		stored_bytes INTEGER NOT NULL,
		sha256 TEXT NOT NULL,
		report TEXT NOT NULL DEFAULT '{}',
		created_at INTEGER NOT NULL);
	CREATE INDEX mcp_artifacts_account ON mcp_artifacts (account_id);
	CREATE TABLE mcp_upload_tickets (
		ticket_hash TEXT PRIMARY KEY,
		ticket_id TEXT NOT NULL UNIQUE,
		account_id TEXT NOT NULL,
		client_id TEXT NOT NULL,
		task_id TEXT NOT NULL DEFAULT '',
		filename TEXT NOT NULL,
		size_bytes INTEGER NOT NULL,
		sha256 TEXT NOT NULL,
		status TEXT NOT NULL,
		artifact_id TEXT NOT NULL DEFAULT '',
		expires_at INTEGER NOT NULL,
		created_at INTEGER NOT NULL);
	CREATE INDEX mcp_upload_tickets_account ON mcp_upload_tickets (account_id, status);`,
	// 3: hand-off requests waiting for the owner (Persona's extension resolves them).
	`CREATE TABLE mcp_handoffs (
		handoff_id TEXT PRIMARY KEY,
		account_id TEXT NOT NULL,
		client_id TEXT NOT NULL,
		target_role TEXT NOT NULL DEFAULT '',
		intent TEXT NOT NULL,
		summary TEXT NOT NULL,
		artifact_ids TEXT NOT NULL DEFAULT '[]',
		idempotency_key TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		status TEXT NOT NULL,
		notified_at INTEGER NOT NULL DEFAULT 0,
		resolved_at INTEGER NOT NULL DEFAULT 0,
		target_account_id TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		UNIQUE (account_id, idempotency_key));
	CREATE INDEX mcp_handoffs_status ON mcp_handoffs (status, created_at);`,
	// 4: the per-account GitHub repository allowlist (empty, so nothing is reachable, until the owner grants a
	// repository) and GitHub write proposals waiting for the owner.
	`CREATE TABLE mcp_account_repos (
		account_id TEXT NOT NULL,
		repo TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		PRIMARY KEY (account_id, repo));
	CREATE TABLE mcp_gh_proposals (
		proposal_id TEXT PRIMARY KEY,
		account_id TEXT NOT NULL,
		client_id TEXT NOT NULL,
		kind TEXT NOT NULL,
		repo TEXT NOT NULL,
		number INTEGER NOT NULL DEFAULT 0,
		base TEXT NOT NULL DEFAULT '',
		head TEXT NOT NULL DEFAULT '',
		title TEXT NOT NULL,
		body TEXT NOT NULL,
		artifact_id TEXT NOT NULL DEFAULT '',
		artifact_sha256 TEXT NOT NULL DEFAULT '',
		idempotency_key TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		status TEXT NOT NULL,
		notified_at INTEGER NOT NULL DEFAULT 0,
		resolved_at INTEGER NOT NULL DEFAULT 0,
		note TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		UNIQUE (account_id, idempotency_key));
	CREATE INDEX mcp_gh_proposals_status ON mcp_gh_proposals (status, created_at);`,
	// 5: the running gateway's live metadata (one row): its public issuer and resource, version, whether it reads
	// GitHub with a read-only token, and a heartbeat. Persona's extension, sandboxed without network, tells from it
	// whether the gateway is up and what URL clients connect to.
	`CREATE TABLE mcp_gateway_meta (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		issuer TEXT NOT NULL,
		resource TEXT NOT NULL,
		version TEXT NOT NULL DEFAULT '',
		has_github_ro_token INTEGER NOT NULL DEFAULT 0,
		started_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		stopped_at INTEGER NOT NULL DEFAULT 0);`,
	// 6: the pairing window (one row: closed until the owner opens it for a few minutes, see window.go), its audit
	// trail, and the Tailscale Funnel the owner can switch on (one row: what the owner asked for and what the gateway
	// did, see funnel.go).
	`CREATE TABLE mcp_pairing_window (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		gen INTEGER NOT NULL DEFAULT 0,
		opened_at INTEGER NOT NULL DEFAULT 0,
		open_until INTEGER NOT NULL DEFAULT 0,
		opened_by TEXT NOT NULL DEFAULT '',
		close_on_pair INTEGER NOT NULL DEFAULT 0,
		failures INTEGER NOT NULL DEFAULT 0,
		closed_at INTEGER NOT NULL DEFAULT 0,
		close_reason TEXT NOT NULL DEFAULT '');
	INSERT INTO mcp_pairing_window (id) VALUES (1);
	CREATE TABLE mcp_pairing_audit (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		at INTEGER NOT NULL,
		event TEXT NOT NULL,
		detail TEXT NOT NULL DEFAULT '',
		ip TEXT NOT NULL DEFAULT '',
		count INTEGER NOT NULL DEFAULT 1);
	CREATE INDEX mcp_pairing_audit_at ON mcp_pairing_audit (at);
	CREATE TABLE mcp_funnel (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		desired INTEGER NOT NULL DEFAULT 0,
		desired_at INTEGER NOT NULL DEFAULT 0,
		state TEXT NOT NULL DEFAULT 'off',
		url TEXT NOT NULL DEFAULT '',
		port INTEGER NOT NULL DEFAULT 0,
		target TEXT NOT NULL DEFAULT '',
		detail TEXT NOT NULL DEFAULT '',
		checks TEXT NOT NULL DEFAULT '{}',
		default_issuer TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL DEFAULT 0);
	INSERT INTO mcp_funnel (id) VALUES (1);`,
	// 7: the owner's emergency write freeze (one row: every tool that is not read-only, and PUT /upload/, is refused
	// while it is on, see freeze.go) and the low-cardinality call audit (one row per minute, account, tool, result code
	// and, for the GitHub reads only, owner/repo, with a count: never an argument, a path, a body or a credential).
	`CREATE TABLE mcp_gateway_freeze (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		frozen INTEGER NOT NULL DEFAULT 0,
		frozen_at INTEGER NOT NULL DEFAULT 0,
		frozen_by TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		unfrozen_at INTEGER NOT NULL DEFAULT 0,
		enforcer_at INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT 0);
	INSERT INTO mcp_gateway_freeze (id) VALUES (1);
	CREATE TABLE mcp_call_audit (
		minute_bucket INTEGER NOT NULL,
		account_id TEXT NOT NULL,
		tool TEXT NOT NULL,
		code TEXT NOT NULL,
		repo TEXT NOT NULL DEFAULT '',
		count INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (minute_bucket, account_id, tool, code, repo));`,
	// 8: the reporter's own order for status reports (0: a report sent without a sequence).
	`ALTER TABLE mcp_status ADD COLUMN sequence INTEGER NOT NULL DEFAULT 0;`,
}

// OpenExistingStore opens the gateway database at path only if it is there (ErrNotFound if not): Persona's extension
// reads and resolves hand-offs in it but does not create it for a gateway that was never run.
func OpenExistingStore(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return OpenStore(path)
}

// OpenStore opens (creating it, 0600) the gateway database at path and brings its schema up to date. A database
// written by a newer program is refused.
func OpenStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	q := url.Values{}
	for _, p := range []string{"busy_timeout(10000)", "journal_mode(WAL)", "wal_autocheckpoint(256)", "synchronous(NORMAL)", "foreign_keys(1)",
		"cache_size(-512)", "temp_store(FILE)", "mmap_size(0)"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("schema version %d, this program knows %d", v, len(migrations))
	}
	for ; v < len(migrations); v++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[v]); err != nil {
			_ = tx.Rollback()
			return err
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v+1)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// DB is the database (tests and the extension's queue reader).
func (s *Store) DB() *sql.DB { return s.db }

// secret is the value of a meta key, created with n random bytes the first time.
func (s *Store) secret(ctx context.Context, key string, n int) ([]byte, error) {
	fresh := make([]byte, n)
	if _, err := rand.Read(fresh); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO mcp_meta (k, v) VALUES (?, ?)`, key, fresh); err != nil {
		return nil, err
	}
	var v []byte
	err := s.db.QueryRowContext(ctx, `SELECT v FROM mcp_meta WHERE k = ?`, key).Scan(&v)
	return v, err
}

// hashHex is the SHA-256 of a secret, hex: the only form a token, a code or a ticket is kept in.
func hashHex(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

func nullInt(v sql.NullInt64) int64 {
	if v.Valid {
		return v.Int64
	}
	return 0
}
