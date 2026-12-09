package mcpgw

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// upload is PUT /upload/{ticket}: one upload per ticket, claimed within its five minutes and streamed within
// uploadReadTimeout, of exactly the announced size and
// SHA-256, streamed to disk and checked as it arrives. The ticket is the only credential (an agent's sandbox may
// hold a URL but not the OAuth token); the bound account is checked again here.
func (g *Gateway) upload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		if !g.window(r).Open {
			g.hide(w, r) // only a ticket the gateway handed out shows there is anything here
			return
		}
		w.Header().Set("Allow", "PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	setReadDeadline(w, uploadReadTimeout)
	secret := strings.TrimPrefix(r.URL.Path, "/upload/")
	if secret == "" || strings.Contains(secret, "/") || !strings.HasPrefix(secret, "egw_up_") {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	now := g.now()
	t, err := g.cfg.Store.claimTicket(ctx, secret, now)
	if errors.Is(err, ErrNotFound) {
		if !g.window(r).Open {
			g.hide(w, r)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "ticket_invalid", "message": "unknown, used or expired ticket"})
		return
	}
	if err != nil {
		http.Error(w, "server error", http.StatusInternalServerError)
		return
	}
	fail := func(status int, code, msg string) {
		// Not the request's context: a client that stalled past the read deadline or hung up has cancelled it, and
		// the ticket must still be marked failed (not left holding its reservation as "uploading").
		_ = g.cfg.Store.finishTicket(context.WithoutCancel(ctx), t.TicketID, nil, g.now())
		g.recordCall(ctx, t.AccountID, AuditToolUpload, code, "")
		writeJSON(w, status, map[string]string{"error": code, "message": msg})
	}
	// The owner's emergency freeze (freeze.go) stops uploads on tickets handed out before it, too.
	if te := g.writeFrozen(ctx); te != nil {
		status, code := http.StatusForbidden, te.Code
		if te == freezeUnreadableErr {
			status = http.StatusServiceUnavailable
		}
		_ = g.cfg.Store.finishTicket(context.WithoutCancel(ctx), t.TicketID, nil, g.now())
		auditCode := code
		if te == frozenErr {
			auditCode = CallFrozen
		}
		g.recordCall(ctx, t.AccountID, AuditToolUpload, auditCode, "")
		writeJSON(w, status, map[string]string{"error": code, "message": te.Message})
		return
	}
	if err := g.cfg.Accounts.CheckAccount(ctx, t.AccountID); err != nil {
		// A "read" account (ErrAccountReadOnly) may not write either.
		fail(http.StatusForbidden, "account_unavailable", "the account is removed, paused, or its assistant control is off or read-only")
		return
	}
	if cl := r.Header.Get("Content-Length"); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err != nil || n != t.SizeBytes {
			fail(http.StatusBadRequest, "size_mismatch", fmt.Sprintf("Content-Length must be %d", t.SizeBytes))
			return
		}
	}
	staging, err := g.staging()
	if err != nil {
		fail(http.StatusInternalServerError, "server_error", "no staging area")
		return
	}
	incoming := filepath.Join(staging, ".incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		fail(http.StatusInternalServerError, "server_error", "no staging area")
		return
	}
	part := filepath.Join(incoming, t.TicketID+".part")
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fail(http.StatusInternalServerError, "server_error", "cannot write")
		return
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r.Body, t.SizeBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || n != t.SizeBytes {
		_ = os.Remove(part)
		fail(http.StatusBadRequest, "size_mismatch", fmt.Sprintf("expected exactly %d bytes", t.SizeBytes))
		return
	}
	if hex.EncodeToString(h.Sum(nil)) != t.SHA256 {
		_ = os.Remove(part)
		fail(http.StatusBadRequest, "sha256_mismatch", "the bytes do not match the announced sha256")
		return
	}
	art, status, code, msg := g.place(r, t, part)
	if art == nil {
		_ = os.Remove(part)
		fail(status, code, msg)
		return
	}
	if err := g.cfg.Store.finishTicket(ctx, t.TicketID, art, g.now()); err != nil {
		_ = os.RemoveAll(ArtifactDir(staging, t.AccountID, art.ArtifactID))
		fail(http.StatusInternalServerError, "server_error", "could not record the artifact")
		return
	}
	g.recordCall(ctx, t.AccountID, AuditToolUpload, CallOK, "")
	g.log.Info("mcp gateway: artifact uploaded", "account", t.AccountID, "artifact", art.ArtifactID, "bytes", art.SizeBytes)
	writeJSON(w, http.StatusCreated, map[string]any{"artifact_id": art.ArtifactID, "kind": art.Kind, "name": art.Name,
		"size_bytes": art.SizeBytes, "stored_bytes": art.StoredBytes, "sha256": art.SHA256, "report": art.Report})
}

// place moves a checked upload into its artifact folder; an archive is unpacked under the ratio and the account's
// remaining quota, and a plain file carrying credentials is renamed .quarantined.
func (g *Gateway) place(r *http.Request, t uploadTicket, part string) (*Artifact, int, string, string) {
	g.extractMu.Lock()
	defer g.extractMu.Unlock()
	now := g.now()
	art := &Artifact{ArtifactID: newID("art_"), AccountID: t.AccountID, ClientID: t.ClientID, TaskID: t.TaskID, Kind: KindFile,
		Name: t.Filename, SizeBytes: t.SizeBytes, StoredBytes: t.SizeBytes, SHA256: t.SHA256}
	dir := ArtifactDir(g.cfg.StagingDir, t.AccountID, art.ArtifactID)
	files := filepath.Join(dir, "files")
	if err := os.MkdirAll(files, 0o700); err != nil {
		return nil, http.StatusInternalServerError, "server_error", "cannot write"
	}
	dest, err := safearchive.JoinUnder(files, t.Filename)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, http.StatusBadRequest, "blocked", "bad file name"
	}
	if err := os.Rename(part, dest); err != nil {
		_ = os.RemoveAll(dir)
		return nil, http.StatusInternalServerError, "server_error", "cannot write"
	}
	var report safearchive.Report
	if safearchive.IsArchive(t.Filename) {
		art.Kind = KindArchive
		used, err := g.cfg.Store.quotaUsed(r.Context(), g.cfg.Store.db, t.AccountID, now)
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, http.StatusInternalServerError, "server_error", "try again"
		}
		lim := safearchive.DefaultLimits
		lim.MaxBytes = AccountQuotaBytes - used // this upload's own size is already counted (reserved)
		if lim.MaxBytes <= 0 {
			_ = os.RemoveAll(dir)
			return nil, http.StatusRequestEntityTooLarge, "quota_exceeded", "no quota left to unpack into"
		}
		out := filepath.Join(dir, "extracted")
		if err := os.MkdirAll(out, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return nil, http.StatusInternalServerError, "server_error", "cannot write"
		}
		report, err = safearchive.Extract(dest, out, lim)
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, http.StatusUnprocessableEntity, "archive_refused", archiveReason(err)
		}
		art.StoredBytes += report.Bytes
	} else if kinds := scanFile(dest); len(kinds) > 0 {
		if err := os.Rename(dest, dest+safearchive.QuarantineSuffix); err != nil {
			_ = os.RemoveAll(dir)
			return nil, http.StatusInternalServerError, "server_error", "cannot write"
		}
		report.Quarantined = []string{t.Filename + safearchive.QuarantineSuffix}
		report.Secrets = kinds
	}
	b, _ := json.Marshal(report)
	art.Report = b
	return art, 0, "", ""
}

func archiveReason(err error) string {
	switch {
	case errors.Is(err, safearchive.ErrUnsafePath):
		return "an entry's path leaves the folder"
	case errors.Is(err, safearchive.ErrBlocked):
		return strings.TrimPrefix(err.Error(), safearchive.ErrBlocked.Error()+": ")
	}
	return "not a readable archive"
}

func scanFile(p string) []string {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, int64(safearchive.DefaultLimits.ScanBytes)))
	return safearchive.FindSecrets(b)
}
