package mcpgw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// Staging layout, all 0700/0600 and never executable:
//
//	<staging>/<account>/<artifact>/files/<rel_path or filename>   what the agent put
//	<staging>/<account>/<artifact>/extracted/...                   an uploaded archive, unpacked under safearchive's rules
//	<staging>/.incoming/<ticket>.part                              an upload in flight
//
// Nothing here is ever executed, opened in a work tree, or fetched from a URL: the agent pushes bytes, the gateway
// checks them, and the owner decides what to do with them.

var accountDirRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func accountDir(account string) string {
	if accountDirRe.MatchString(account) {
		return account
	}
	h := sha256.Sum256([]byte(account))
	return "h_" + hex.EncodeToString(h[:16])
}

// ArtifactDir is where an artifact's files are.
func ArtifactDir(staging, account, artifact string) string {
	return filepath.Join(staging, accountDir(account), artifact)
}

func (g *Gateway) staging() (string, error) {
	if g.cfg.StagingDir == "" {
		return "", errors.New("no staging directory")
	}
	return g.cfg.StagingDir, os.MkdirAll(g.cfg.StagingDir, 0o700)
}

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

func artifactTools() []toolDef {
	return []toolDef{
		{Name: ToolPutText, Title: "Put text artifact", Tier: TierL1, ReadOnly: false, Idempotent: false,
			Description: "Store a text artifact (content <= 65536 bytes of UTF-8) under a relative path for the owner to " +
				"review. Paths that leave the folder, editor/agent/git configuration (.vscode, .idea, .cursor, .claude, " +
				".mcp.json, .git, .gitmodules, .envrc) and content carrying credentials are refused.",
			Schema: `{"type":"object","properties":{"task_id":{"type":"string","maxLength":128},"rel_path":{"type":"string","maxLength":512},"content":{"type":"string","maxLength":65536}},"required":["rel_path","content"],"additionalProperties":false}`,
			Run:    (*Gateway).putText},
		{Name: ToolUploadTicket, Title: "Get upload ticket", Tier: TierL1, ReadOnly: false, Idempotent: false,
			Description: "Get a one-time, 5-minute PUT target for one file (size_bytes <= 209715200, with its sha256). PUT " +
				"exactly those bytes to the returned path on this server; size and SHA-256 are checked as it streams. " +
				"Archives (.zip, .tar, .tar.gz, .tgz) are unpacked into quarantine (at most 30:1, 1 GiB per account). " +
				"The gateway never downloads anything itself.",
			Schema: `{"type":"object","properties":{"task_id":{"type":"string","maxLength":128},"filename":{"type":"string","maxLength":200},"size_bytes":{"type":"integer","minimum":1,"maximum":209715200},"sha256":{"type":"string","pattern":"^[0-9a-fA-F]{64}$"}},"required":["filename","size_bytes","sha256"],"additionalProperties":false}`,
			Run:    (*Gateway).uploadTicket},
	}
}

// checkRelPath validates an artifact path: relative, inside, not toolchain configuration.
func checkRelPath(p string, max int) (string, error) {
	if p == "" || len(p) > max || !utf8.ValidString(p) {
		return "", invalid("path must be 1-%d bytes of UTF-8", max)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", invalid("path has control characters")
		}
	}
	rel, err := safearchive.SafeRel(p)
	if err != nil {
		return "", &toolError{Code: toolErrBlocked, Message: "path must be relative and stay inside the artifact folder"}
	}
	if safearchive.IsToolchainConfig(rel) {
		return "", &toolError{Code: toolErrBlocked, Message: "editor, agent and git configuration (.vscode, .idea, .cursor, .zed, .claude, .codex, .gemini, .mcp.json, .git, .gitmodules, .gitattributes, .gitconfig, .envrc) cannot be put"}
	}
	if safearchive.HasQuarantineName(rel) {
		return "", invalid("no path element may end in %s", safearchive.QuarantineSuffix)
	}
	return rel, nil
}

func (g *Gateway) putText(ctx context.Context, c caller, raw json.RawMessage) (any, error) {
	var a struct {
		TaskID  string `json:"task_id"`
		RelPath string `json:"rel_path"`
		Content string `json:"content"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if err := checkTaskID(a.TaskID); err != nil {
		return nil, err
	}
	rel, err := checkRelPath(a.RelPath, maxRelPathLen)
	if err != nil {
		return nil, err
	}
	if len(a.Content) > MaxTextBytes {
		return nil, invalid("content must be at most %d bytes", MaxTextBytes)
	}
	if kinds := safearchive.FindSecrets([]byte(a.Content)); len(kinds) > 0 {
		return nil, &toolError{Code: toolErrBlocked, Message: "content carries credentials (" + strings.Join(kinds, ", ") + "); remove them first"}
	}
	staging, err := g.staging()
	if err != nil {
		return nil, err
	}
	now := g.now()
	sum := sha256.Sum256([]byte(a.Content))
	art := Artifact{ArtifactID: newID("art_"), AccountID: c.AccountID, ClientID: c.ClientID, TaskID: a.TaskID, Kind: KindText,
		Name: rel, SizeBytes: int64(len(a.Content)), StoredBytes: int64(len(a.Content)), SHA256: hex.EncodeToString(sum[:])}
	dir := ArtifactDir(staging, c.AccountID, art.ArtifactID)
	p, err := safearchive.JoinUnder(filepath.Join(dir, "files"), rel)
	if err != nil {
		return nil, &toolError{Code: toolErrBlocked, Message: "bad path"}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(p, []byte(a.Content), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if err := g.cfg.Store.putArtifactWithin(ctx, art, AccountQuotaBytes, now); err != nil {
		_ = os.RemoveAll(dir)
		if errors.Is(err, errQuota) {
			return nil, &toolError{Code: toolErrQuota, Message: "this account's 1 GiB of artifacts is used up"}
		}
		return nil, err
	}
	return map[string]any{"artifact_id": art.ArtifactID, "kind": KindText, "rel_path": rel, "size_bytes": art.SizeBytes,
		"sha256": art.SHA256}, nil
}

func (g *Gateway) uploadTicket(ctx context.Context, c caller, raw json.RawMessage) (any, error) {
	var a struct {
		TaskID    string `json:"task_id"`
		Filename  string `json:"filename"`
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if err := checkTaskID(a.TaskID); err != nil {
		return nil, err
	}
	if strings.Contains(a.Filename, "/") {
		return nil, invalid("filename must be a bare file name (no directories, no URL)")
	}
	name, err := checkRelPath(a.Filename, maxArtifactNameLen)
	if err != nil {
		return nil, err
	}
	if a.SizeBytes < 1 || a.SizeBytes > MaxUploadBytes {
		return nil, invalid("size_bytes must be 1..%d", MaxUploadBytes)
	}
	sum := strings.ToLower(a.SHA256)
	if !sha256Re.MatchString(sum) {
		return nil, invalid("sha256 must be 64 hex digits")
	}
	now := g.now()
	secret := randomToken("egw_up_", 32)
	t := uploadTicket{TicketID: newID("upt_"), AccountID: c.AccountID, ClientID: c.ClientID, TaskID: a.TaskID, Filename: name,
		SizeBytes: a.SizeBytes, SHA256: sum, ExpiresAt: now.Add(UploadTicketTTL).UnixMilli()}
	if err := g.cfg.Store.issueTicket(ctx, t, secret, AccountQuotaBytes, now); err != nil {
		if errors.Is(err, errQuota) {
			return nil, &toolError{Code: toolErrQuota, Message: fmt.Sprintf("no room: 1 GiB per account (stored and reserved) and at most %d open tickets", maxPendingTickets)}
		}
		return nil, err
	}
	return map[string]any{
		"ticket_id":  t.TicketID,
		"method":     "PUT",
		"upload_url": c.uploadBase(g.issuer) + "/upload/" + secret,
		"expires_at": now.Add(UploadTicketTTL).UTC().Format("2006-01-02T15:04:05Z"),
		"headers":    map[string]string{"Content-Type": "application/octet-stream", "Content-Length": fmt.Sprint(a.SizeBytes)},
		"size_bytes": a.SizeBytes,
		"sha256":     sum,
		"note":       "One PUT, within 5 minutes, of exactly size_bytes bytes whose SHA-256 is sha256. The URL is a secret: do not share or log it.",
	}, nil
}

// readTextArtifact is a text artifact's content, for context_get.
func (g *Gateway) readTextArtifact(ctx context.Context, account, id string) (ContextRef, error) {
	a, err := g.cfg.Store.Artifact(ctx, account, id)
	if err != nil {
		return ContextRef{}, err
	}
	if a.Kind != KindText || g.cfg.StagingDir == "" {
		return ContextRef{}, ErrNotFound
	}
	p, err := safearchive.JoinUnder(filepath.Join(ArtifactDir(g.cfg.StagingDir, account, id), "files"), a.Name)
	if err != nil {
		return ContextRef{}, ErrNotFound
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ContextRef{}, ErrNotFound
	}
	return ContextRef{RefID: id, AccountID: account, Title: a.Name, Untrusted: true, Content: b}, nil
}
