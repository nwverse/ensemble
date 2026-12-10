package mcpgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

// The emergency write freeze and the call audit (P1-2, P1-4).
//
// The freeze is one row in mcp-gateway.db (mcp_gateway_freeze), switched by the owner on the 反向 MCP 网关 page. While
// it is on, every tool that is not read-only (toolDef.ReadOnly false: status reports, artifacts, upload tickets,
// hand-offs, GitHub proposals) and PUT /upload/ are refused with account_read_only, whatever the account's own
// assistant control says; the read-only tools (the inbox, context and the GitHub reads) keep working. The gateway
// reads the row on every write, so a freeze takes effect on the next call and survives a restart of either side. A
// database written before the table existed (an older extension opening it read-only, or a table an owner dropped)
// reads "not frozen" and says it cannot freeze (Available false), so the page tells the owner instead of pretending.
//
// The call audit (mcp_call_audit) counts tools/call and uploads per minute, account, tool and result code, and for the
// GitHub reads only, the canonical owner/repo. It never holds an argument, a path, a patch, a body, a token or any
// other credential: everything in a row is one of the gateway's own names or codes, an account id, or a repository
// the account's allowlist already names. Rows are kept for callAuditKeep (30 days) and pruned by AuditTick.

const (
	// callAuditKeep is how long the call audit is kept.
	callAuditKeep = 30 * 24 * time.Hour
	// Codes the call audit records besides the tool errors' own.
	CallOK          = "ok"
	CallFrozen      = "frozen"
	CallUnknownTool = "unknown_tool"
	CallTierDenied  = "tier_denied"
	// AuditToolUpload is the call audit's name for PUT /upload/.
	AuditToolUpload = "upload"
	// auditToolUnknown stands for any name that is not one of the gateway's tools (a client's typo or a probe), so a
	// client cannot add rows of its own choosing.
	auditToolUnknown = "unknown"
	// FreezeByOwner is who freezes from the page.
	FreezeByOwner = "owner"
)

// ErrFreezeUnsupported is a database without the freeze table.
var ErrFreezeUnsupported = errors.New("this gateway database has no write-freeze table (an older gateway); upgrade and restart the gateway")

// frozenErr is the one answer a frozen write gets (a single value, so the audit can tell it from an account that is
// read-only by its own control).
var frozenErr = &toolError{Code: toolErrReadOnly, Message: "the owner has frozen every write through this gateway: only the read-only tools (" +
	ToolInboxPull + ", " + ToolContextGet + " and the GitHub reads) may be used until the owner resumes writes"}

// readOnlyEndpointErr is the one answer a write gets on /mcp/ro (profile.go).
var readOnlyEndpointErr = &toolError{Code: CallReadOnlyEndpoint, Message: "this is the read-only endpoint (/mcp/ro): only the read-only tools (" +
	ToolInboxPull + ", " + ToolContextGet + " and the GitHub reads) may be called here, whatever the connection's tier"}

// freezeUnreadableErr is a write refused because the freeze could not be read (fail closed).
var freezeUnreadableErr = &toolError{Code: toolErrUnavailabe, Message: "the gateway could not check whether writes are allowed; try again later"}

// GatewayFreeze is the write freeze's state.
type GatewayFreeze struct {
	// Available is false for a database without the freeze table: it reads not frozen and cannot be switched.
	Available  bool   `json:"available"`
	Frozen     bool   `json:"frozen"`
	FrozenAt   int64  `json:"frozen_at,omitempty"`
	FrozenBy   string `json:"frozen_by,omitempty"`
	Reason     string `json:"reason,omitempty"`
	UnfrozenAt int64  `json:"unfrozen_at,omitempty"`
	// EnforcerAt is when a gateway that enforces the freeze last started; an older gateway never writes it.
	EnforcerAt int64 `json:"enforcer_started_at,omitempty"`
}

func isMissingTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

// GatewayFreeze reads the write freeze. A database without the table reads not frozen, Available false.
func (s *Store) GatewayFreeze(ctx context.Context) (GatewayFreeze, error) {
	var f GatewayFreeze
	var frozen int
	err := s.db.QueryRowContext(ctx, `SELECT frozen, frozen_at, frozen_by, reason, unfrozen_at, enforcer_at
		FROM mcp_gateway_freeze WHERE id = 1`).Scan(&frozen, &f.FrozenAt, &f.FrozenBy, &f.Reason, &f.UnfrozenAt, &f.EnforcerAt)
	switch {
	case isMissingTable(err):
		return GatewayFreeze{}, nil
	case errors.Is(err, sql.ErrNoRows):
		return GatewayFreeze{Available: true}, nil
	case err != nil:
		return GatewayFreeze{}, err
	}
	f.Available, f.Frozen = true, frozen != 0
	return f, nil
}

// SetGatewayFreeze freezes (or resumes) every write; changed says whether the state moved. reason is kept clipped to
// 200 bytes and shown to the owner only.
func (s *Store) SetGatewayFreeze(ctx context.Context, frozen bool, by, reason string, now time.Time) (GatewayFreeze, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GatewayFreeze{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO mcp_gateway_freeze (id) VALUES (1)`); err != nil {
		if isMissingTable(err) {
			return GatewayFreeze{}, false, ErrFreezeUnsupported
		}
		return GatewayFreeze{}, false, err
	}
	var res sql.Result
	if frozen {
		res, err = tx.ExecContext(ctx, `UPDATE mcp_gateway_freeze SET frozen = 1, frozen_at = ?, frozen_by = ?, reason = ?,
			updated_at = ? WHERE id = 1 AND frozen = 0`, now.UnixMilli(), clip(by, 32), clip(strings.TrimSpace(reason), 200), now.UnixMilli())
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE mcp_gateway_freeze SET frozen = 0, unfrozen_at = ?, updated_at = ?
			WHERE id = 1 AND frozen = 1`, now.UnixMilli(), now.UnixMilli())
	}
	if err != nil {
		return GatewayFreeze{}, false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		event, detail := "writes_resumed", "by="+clip(by, 32)
		if frozen {
			event = "writes_frozen"
		}
		if err := audit(ctx, tx, event, detail, "", 1, now); err != nil {
			return GatewayFreeze{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return GatewayFreeze{}, false, err
	}
	f, err := s.GatewayFreeze(ctx)
	return f, n > 0, err
}

// markFreezeEnforcer records that a gateway which enforces the freeze started at now.
func (s *Store) markFreezeEnforcer(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO mcp_gateway_freeze (id) VALUES (1)`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE mcp_gateway_freeze SET enforcer_at = ? WHERE id = 1`, now.UnixMilli())
	return err
}

// writeFrozen is the refusal for a write while the freeze is on (nil when writes are allowed). A freeze that cannot be
// read refuses the write (fail closed); a database without the table allows it (nothing to enforce).
func (g *Gateway) writeFrozen(ctx context.Context) *toolError {
	f, err := g.cfg.Store.GatewayFreeze(ctx)
	if err != nil {
		g.log.Warn("mcp gateway: write freeze unreadable; write refused", "err", err)
		return freezeUnreadableErr
	}
	if f.Frozen {
		return frozenErr
	}
	return nil
}

// toolErrorResult is a tool result carrying te (isError).
func toolErrorResult(te *toolError) map[string]any {
	b, _ := json.Marshal(map[string]any{"error": te})
	return map[string]any{"content": []map[string]any{{"type": "text", "text": string(b)}},
		"structuredContent": map[string]any{"error": te}, "isError": true}
}

// --- the call audit ---

// minuteBucket is the start of now's minute, in Unix milliseconds.
func minuteBucket(now time.Time) int64 {
	return now.Truncate(time.Minute).UnixMilli()
}

// recordCall counts one call. Every field is the gateway's own: an account id from a token or a ticket, a tool name
// from the gateway's list (anything else is auditToolUnknown), a result code, and for a GitHub read the canonical
// owner/repo. A failed write is logged, never the call's failure.
func (g *Gateway) recordCall(ctx context.Context, account, tool, code, repo string) {
	ctx = context.WithoutCancel(ctx)
	if _, err := g.cfg.Store.db.ExecContext(ctx, `INSERT INTO mcp_call_audit (minute_bucket, account_id, tool, code, repo, count)
		VALUES (?, ?, ?, ?, ?, 1) ON CONFLICT (minute_bucket, account_id, tool, code, repo) DO UPDATE SET count = count + 1`,
		minuteBucket(g.now()), clip(account, 128), clip(tool, 64), clip(code, 40), clip(repo, 201)); err != nil && !isMissingTable(err) {
		g.log.Warn("mcp gateway: call audit not written", "err", err)
	}
}

// auditToolCall records a tools/call: what the tool answered, read from callTool's result.
func (g *Gateway) auditToolCall(ctx context.Context, c caller, name string, args json.RawMessage, res any, rerr *rpcError) {
	t, ok := g.toolByName(name)
	if !ok {
		g.recordCall(ctx, c.AccountID, auditToolUnknown, CallUnknownTool, "")
		return
	}
	code := CallOK
	switch {
	case rerr != nil:
		code = CallTierDenied
	default:
		if m, _ := res.(map[string]any); m != nil {
			if isErr, _ := m["isError"].(bool); isErr {
				code = toolErrUnavailabe
				if sc, _ := m["structuredContent"].(map[string]any); sc != nil {
					if te, _ := sc["error"].(*toolError); te != nil {
						code = te.Code
						if te == frozenErr {
							code = CallFrozen
						}
					}
				}
			}
		}
	}
	g.recordCall(ctx, c.AccountID, t.Name, code, auditRepo(t, code, args))
}

// auditRepo is the repository a GitHub read named, canonical, once the gateway has checked it against the account's
// allowlist (the codes before that check get none): the only argument the audit keeps.
func auditRepo(t toolDef, code string, args json.RawMessage) string {
	if !t.ReadOnly || !t.OpenWorld {
		return ""
	}
	switch code {
	case toolErrInvalid, toolErrInactive, toolErrRepo, CallTierDenied:
		return ""
	}
	var a struct {
		Repo string `json:"repo"`
	}
	if json.Unmarshal(args, &a) != nil {
		return ""
	}
	r, err := CanonicalRepo(a.Repo)
	if err != nil {
		return ""
	}
	return r
}

// pruneCallAudit drops call audit rows older than callAuditKeep.
func (s *Store) pruneCallAudit(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM mcp_call_audit WHERE minute_bucket < ?`, now.Add(-callAuditKeep).UnixMilli())
	if isMissingTable(err) {
		return nil
	}
	return err
}

// CallCount is a number of calls of one tool with one result code.
type CallCount struct {
	Tool  string `json:"tool"`
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// CallAuditSummary sums the call audit since a moment.
type CallAuditSummary struct {
	// Available is false for a database without the call audit table.
	Available bool        `json:"available"`
	Since     int64       `json:"since"`
	Total     int         `json:"total"`
	OK        int         `json:"ok"`
	Frozen    int         `json:"frozen"`
	Failed    int         `json:"failed"`
	ByTool    []CallCount `json:"by_tool_and_code,omitempty"`
}

// CallAudit sums the call audit since `since` by tool and result code (busiest first), for the accounts named (every
// account when accounts is nil).
func (s *Store) CallAudit(ctx context.Context, since time.Time, accounts []string) (CallAuditSummary, error) {
	out := CallAuditSummary{Since: since.UnixMilli()}
	if accounts != nil && len(accounts) == 0 {
		out.Available = true
		return out, nil
	}
	q := `SELECT tool, code, SUM(count) FROM mcp_call_audit WHERE minute_bucket >= ?`
	argv := []any{minuteBucket(since)}
	if accounts != nil {
		q += ` AND account_id IN (?` + strings.Repeat(`, ?`, len(accounts)-1) + `)`
		for _, a := range accounts {
			argv = append(argv, a)
		}
	}
	rows, err := s.db.QueryContext(ctx, q+` GROUP BY tool, code`, argv...)
	if isMissingTable(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer rows.Close()
	out.Available = true
	for rows.Next() {
		var c CallCount
		if err := rows.Scan(&c.Tool, &c.Code, &c.Count); err != nil {
			return out, err
		}
		out.Total += c.Count
		switch c.Code {
		case CallOK:
			out.OK += c.Count
		case CallFrozen:
			out.Frozen += c.Count
		default:
			out.Failed += c.Count
		}
		out.ByTool = append(out.ByTool, c)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	sort.Slice(out.ByTool, func(i, j int) bool {
		a, b := out.ByTool[i], out.ByTool[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Tool != b.Tool {
			return a.Tool < b.Tool
		}
		return a.Code < b.Code
	})
	return out, nil
}
