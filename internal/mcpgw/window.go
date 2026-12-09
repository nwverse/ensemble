package mcpgw

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// The pairing window works like Bluetooth's pairing mode: closed unless the owner opens it for a few minutes. While it
// is closed the gateway does not let anyone see it is there: every endpoint only a new pairing needs (the OAuth
// metadata under /.well-known/, client registration and the authorization page) answers exactly like a path that does
// not exist (http.NotFound), and so does /mcp, /oauth/token and /upload/ for a request without a credential the gateway
// issued. Paired clients are not affected: a live access token still reaches /mcp, a client's own credentials with its
// refresh token (or an authorization code minted while the window was open) still reach /oauth/token. An access
// token the gateway issued to a live pairing that has since expired still gets the usual 401 challenge, so its client
// knows to refresh: it is a credential the gateway issued, which no scanner has.
//
// The window lives in mcp-gateway.db (one row, mcp_pairing_window), so Persona's sandboxed extension opens and closes
// it (the 反向 MCP 网关 page, the automated pairing) and the gateway reads it on every request. While open, the pairing
// endpoints have a strict per-address budget and every genuine failed pairing attempt counts: MaxWindowFailures close
// it early. A per-address budget overflow is that address's own 429 and does not count toward the global guard, so one
// noisy source cannot close the window for everyone (#115). When the gateway's own Tailscale Funnel is live, the
// loopback peer tailscaled forwards from is trusted for X-Forwarded-For automatically.
// Opening, closing and the requests turned away while closed go to mcp_pairing_audit (refusals aggregated per address,
// written at most once a minute) and the gateway's log.
const (
	// DefaultPairingWindow is how long the window stays open when the owner does not choose.
	DefaultPairingWindow = 10 * time.Minute
	// MaxPairingWindow is the longest the window may be open at once.
	MaxPairingWindow = 30 * time.Minute
	// MinPairingWindow is the shortest.
	MinPairingWindow = time.Minute
	// MaxWindowFailures failed pairing attempts (wrong codes, refused registrations, failed code exchanges) close the
	// window early. Per-address budget overflows are handled by that address's own 429 and do not count here (#115).
	MaxWindowFailures = 10
	// windowPerAddress is how many requests one address may send the pairing endpoints during one window.
	windowPerAddress = 40
	// auditKeep is how long the audit trail is kept, auditRowsMost how many rows at most.
	auditKeep     = 30 * 24 * time.Hour
	auditRowsMost = 5000
	// rejectAddressesMost bounds the in-memory refusal counter between flushes (the rest count as "other").
	rejectAddressesMost = 2000
)

// Who opened the window and why it closed.
const (
	WindowByOwner    = "owner"
	WindowByAutoPair = "auto_pair"
	WindowByCLI      = "cli"

	WindowClosedExpired  = "expired"
	WindowClosedOwner    = "owner"
	WindowClosedPaired   = "paired"
	WindowClosedFailures = "too_many_failures"
	WindowClosedAutoPair = "auto_pair_done"
)

// Audit events.
const (
	AuditWindowOpened = "window_opened"
	AuditWindowClosed = "window_closed"
	AuditRejected     = "rejected_closed"
)

// PairingWindow is the pairing window's state at a moment.
type PairingWindow struct {
	Open        bool   `json:"open"`
	Gen         int64  `json:"gen"`
	OpenedAt    int64  `json:"opened_at,omitempty"`
	OpenUntil   int64  `json:"open_until,omitempty"`
	OpenedBy    string `json:"opened_by,omitempty"`
	CloseOnPair bool   `json:"close_on_pair"`
	Failures    int    `json:"failures"`
	ClosedAt    int64  `json:"closed_at,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
}

// State is "open" or "closed".
func (w PairingWindow) State() string {
	if w.Open {
		return "open"
	}
	return "closed"
}

// PairingWindow reads the window at now. A window whose time ran out reads closed ("expired" at its end) even before
// the gateway recorded it.
func (s *Store) PairingWindow(ctx context.Context, now time.Time) (PairingWindow, error) {
	var w PairingWindow
	var cop int
	err := s.db.QueryRowContext(ctx, `SELECT gen, opened_at, open_until, opened_by, close_on_pair, failures, closed_at,
		close_reason FROM mcp_pairing_window WHERE id = 1`).Scan(&w.Gen, &w.OpenedAt, &w.OpenUntil, &w.OpenedBy, &cop,
		&w.Failures, &w.ClosedAt, &w.CloseReason)
	if errors.Is(err, sql.ErrNoRows) {
		return PairingWindow{}, nil
	}
	if err != nil {
		return PairingWindow{}, err
	}
	w.CloseOnPair = cop != 0
	w.Open = w.Gen > 0 && w.OpenUntil > now.UnixMilli()
	if !w.Open && w.Gen > 0 && w.ClosedAt == 0 {
		w.ClosedAt, w.CloseReason = w.OpenUntil, WindowClosedExpired
	}
	return w, nil
}

// ClampWindow bounds a requested window length: 0 is DefaultPairingWindow, anything else between MinPairingWindow and
// MaxPairingWindow.
func ClampWindow(d time.Duration) time.Duration {
	switch {
	case d <= 0:
		return DefaultPairingWindow
	case d < MinPairingWindow:
		return MinPairingWindow
	case d > MaxPairingWindow:
		return MaxPairingWindow
	}
	return d
}

// OpenPairingWindow opens a new window for d (ClampWindow) from now, replacing any open one (its failure count starts
// over). closeOnPair closes it as soon as one client completes a pairing.
func (s *Store) OpenPairingWindow(ctx context.Context, d time.Duration, by string, closeOnPair bool, now time.Time) (PairingWindow, error) {
	return s.OpenPairingWindowUntil(ctx, now.Add(ClampWindow(d)), by, closeOnPair, now)
}

// OpenPairingWindowUntil opens a new window until `until` (at most MaxPairingWindow from now).
func (s *Store) OpenPairingWindowUntil(ctx context.Context, until time.Time, by string, closeOnPair bool, now time.Time) (PairingWindow, error) {
	if !until.After(now) {
		return PairingWindow{}, errors.New("the window must end in the future")
	}
	if until.Sub(now) > MaxPairingWindow {
		until = now.Add(MaxPairingWindow)
	}
	by = clip(by, 32)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PairingWindow{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO mcp_pairing_window (id) VALUES (1)`); err != nil {
		return PairingWindow{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_pairing_window SET gen = gen + 1, opened_at = ?, open_until = ?,
		opened_by = ?, close_on_pair = ?, failures = 0, closed_at = 0, close_reason = '' WHERE id = 1`,
		now.UnixMilli(), until.UnixMilli(), by, boolInt(closeOnPair)); err != nil {
		return PairingWindow{}, err
	}
	detail := fmt.Sprintf("by=%s minutes=%d close_on_pair=%t", by, int(until.Sub(now).Round(time.Minute)/time.Minute), closeOnPair)
	if err := audit(ctx, tx, AuditWindowOpened, detail, "", 1, now); err != nil {
		return PairingWindow{}, err
	}
	if err := tx.Commit(); err != nil {
		return PairingWindow{}, err
	}
	return s.PairingWindow(ctx, now)
}

// ClosePairingWindow closes the window if it is open; it says whether it was.
func (s *Store) ClosePairingWindow(ctx context.Context, reason string, now time.Time) (bool, error) {
	return s.closeWindow(ctx, 0, reason, now)
}

// ClosePairingWindowGen closes the window only if it is still the one opened as gen (a job closing its own window
// leaves one the owner opened since alone).
func (s *Store) ClosePairingWindowGen(ctx context.Context, gen int64, reason string, now time.Time) (bool, error) {
	if gen <= 0 {
		return false, nil
	}
	return s.closeWindow(ctx, gen, reason, now)
}

func (s *Store) closeWindow(ctx context.Context, gen int64, reason string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	q := `UPDATE mcp_pairing_window SET open_until = ?, closed_at = ?, close_reason = ? WHERE id = 1 AND open_until > ?`
	argv := []any{now.UnixMilli(), now.UnixMilli(), clip(reason, 32), now.UnixMilli()}
	if gen > 0 {
		q += ` AND gen = ?`
		argv = append(argv, gen)
	}
	res, err := tx.ExecContext(ctx, q, argv...)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if err := audit(ctx, tx, AuditWindowClosed, "reason="+clip(reason, 32), "", 1, now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// markWindowExpired records a window whose time ran out as closed ("expired"), once; it says whether it did.
func (s *Store) markWindowExpired(ctx context.Context, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE mcp_pairing_window SET closed_at = open_until, close_reason = ? WHERE id = 1
		AND gen > 0 AND closed_at = 0 AND open_until <= ?`, WindowClosedExpired, now.UnixMilli())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if err := audit(ctx, tx, AuditWindowClosed, "reason="+WindowClosedExpired, "", 1, now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// windowFailure counts one failed pairing attempt against the open window gen and returns the count (0 when that
// window is no longer open).
func (s *Store) windowFailure(ctx context.Context, gen int64, now time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `UPDATE mcp_pairing_window SET failures = failures + 1 WHERE id = 1 AND gen = ? AND
		open_until > ? RETURNING failures`, gen, now.UnixMilli()).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

func audit(ctx context.Context, q execer, event, detail, ip string, count int, now time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO mcp_pairing_audit (at, event, detail, ip, count) VALUES (?, ?, ?, ?, ?)`,
		now.UnixMilli(), event, clip(detail, 200), clip(ip, 64), count)
	return err
}

// pruneAudit drops audit rows older than auditKeep and all but the newest auditRowsMost.
func (s *Store) pruneAudit(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM mcp_pairing_audit WHERE at < ?`, now.Add(-auditKeep).UnixMilli()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM mcp_pairing_audit WHERE seq <= (SELECT seq FROM mcp_pairing_audit
		ORDER BY seq DESC LIMIT 1 OFFSET ?)`, auditRowsMost)
	return err
}

// AuditEntry is one audit row.
type AuditEntry struct {
	At     int64  `json:"at"`
	Event  string `json:"event"`
	Detail string `json:"detail,omitempty"`
	IP     string `json:"ip,omitempty"`
	Count  int    `json:"count"`
}

// AuditSummary sums the audit trail since a moment.
type AuditSummary struct {
	Since              int64        `json:"since"`
	Opened             int          `json:"window_opened"`
	Closed             int          `json:"window_closed"`
	RejectedClosed     int          `json:"rejected_while_closed"`
	RejectedAddresses  int          `json:"rejected_addresses"`
	TopRejectedSources []AuditEntry `json:"top_rejected_sources,omitempty"`
	Recent             []AuditEntry `json:"recent_window_events,omitempty"`
}

// PairingAudit sums the audit trail since `since`: window openings and closings, requests turned away while closed
// (total and distinct addresses, the five busiest), and the last ten window events.
func (s *Store) PairingAudit(ctx context.Context, since time.Time) (AuditSummary, error) {
	out := AuditSummary{Since: since.UnixMilli()}
	rows, err := s.db.QueryContext(ctx, `SELECT at, event, detail, ip, count FROM mcp_pairing_audit WHERE at >= ? ORDER BY seq`,
		since.UnixMilli())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	byIP := map[string]int{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.At, &e.Event, &e.Detail, &e.IP, &e.Count); err != nil {
			return out, err
		}
		switch e.Event {
		case AuditRejected:
			out.RejectedClosed += e.Count
			byIP[e.IP] += e.Count
			continue
		case AuditWindowOpened:
			out.Opened++
		case AuditWindowClosed:
			out.Closed++
		}
		out.Recent = append(out.Recent, e)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Recent) > 10 {
		out.Recent = out.Recent[len(out.Recent)-10:]
	}
	out.RejectedAddresses = len(byIP)
	for ip, n := range byIP {
		out.TopRejectedSources = append(out.TopRejectedSources, AuditEntry{Event: AuditRejected, IP: ip, Count: n})
	}
	sort.Slice(out.TopRejectedSources, func(i, j int) bool {
		a, b := out.TopRejectedSources[i], out.TopRejectedSources[j]
		return a.Count > b.Count || (a.Count == b.Count && a.IP < b.IP)
	})
	if len(out.TopRejectedSources) > 5 {
		out.TopRejectedSources = out.TopRejectedSources[:5]
	}
	return out, nil
}

// --- the gateway's side ---

// rejects counts requests turned away while the window is closed, per address, between flushes.
type rejects struct {
	mu sync.Mutex
	m  map[string]int
}

func (c *rejects) add(ip string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]int{}
	}
	if _, ok := c.m[ip]; !ok && len(c.m) >= rejectAddressesMost {
		ip = "other"
	}
	c.m[ip]++
}

func (c *rejects) take() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.m
	c.m = nil
	return m
}

// window is the pairing window now; a database error reads closed (fail closed).
func (g *Gateway) window(r *http.Request) PairingWindow {
	w, err := g.cfg.Store.PairingWindow(r.Context(), g.now())
	if err != nil {
		g.log.Warn("mcp gateway: pairing window unreadable; treated as closed", "err", err)
		return PairingWindow{}
	}
	return w
}

// hide answers exactly as a path that does not exist, and counts the refusal.
func (g *Gateway) hide(w http.ResponseWriter, r *http.Request) {
	g.rejected.add(g.clientIP(r))
	http.NotFound(w, r)
}

// windowFail counts a failed pairing attempt against the open window and closes it at MaxWindowFailures.
func (g *Gateway) windowFail(ctx context.Context, win PairingWindow, why string) {
	if !win.Open {
		return
	}
	ctx = context.WithoutCancel(ctx)
	n, err := g.cfg.Store.windowFailure(ctx, win.Gen, g.now())
	if err != nil || n < g.windowMaxFail {
		return
	}
	if closed, err := g.cfg.Store.ClosePairingWindowGen(ctx, win.Gen, WindowClosedFailures, g.now()); err == nil && closed {
		g.log.Warn("mcp gateway: pairing window closed early", "reason", WindowClosedFailures, "failures", n, "last", why)
	}
}

// pairingOnly guards an endpoint only a new pairing needs: closed, it does not exist; open, each address has a
// budget of windowPerAddress requests for the window. Going over it answers 429 against that address's own bucket
// only; it never adds a global failed-pairing count (#115).
func (g *Gateway) pairingOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		win := g.window(r)
		if !win.Open {
			g.hide(w, r)
			return
		}
		if !g.limits.allow(fmt.Sprintf("window:%d:%s", win.Gen, g.clientIP(r)), g.windowBudget, MaxPairingWindow, g.now()) {
			// The address's own fixed budget already answers the overflow with 429. Counting it against the global
			// MaxWindowFailures guard would let one noisy address (or one shared proxy bucket) close the whole window
			// for every other client; that guard is for wrong pairing codes, refused registrations and failed code
			// exchanges only (#115).
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		h(w, r)
	}
}

// pairedNow is told that a client completed a pairing: a window opened to close on the first pairing closes.
func (g *Gateway) pairedNow(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	win, err := g.cfg.Store.PairingWindow(ctx, g.now())
	if err != nil || !win.Open || !win.CloseOnPair {
		return
	}
	if closed, err := g.cfg.Store.ClosePairingWindowGen(ctx, win.Gen, WindowClosedPaired, g.now()); err == nil && closed {
		g.log.Info("mcp gateway: pairing window closed", "reason", WindowClosedPaired)
	}
}

// AuditTick records a window that ran out, writes the refusals counted since the last tick (one row per address) and
// one log line for them, and prunes the trail.
func (g *Gateway) AuditTick(ctx context.Context) {
	now := g.now()
	if ok, err := g.cfg.Store.markWindowExpired(ctx, now); err == nil && ok {
		g.log.Info("mcp gateway: pairing window closed", "reason", WindowClosedExpired)
	}
	m := g.rejected.take()
	if len(m) > 0 {
		total := 0
		ips := make([]string, 0, len(m))
		for ip, n := range m {
			total += n
			ips = append(ips, ip)
			if err := audit(ctx, g.cfg.Store.db, AuditRejected, "", ip, n, now); err != nil {
				g.log.Warn("mcp gateway: audit not written", "err", err)
				break
			}
		}
		sort.Strings(ips)
		if len(ips) > 5 {
			ips = append(ips[:5], "...")
		}
		g.log.Info("mcp gateway: requests turned away while the pairing window is closed", "count", total,
			"addresses", len(m), "sample", strings.Join(ips, ","))
	}
	_ = g.cfg.Store.pruneAudit(ctx, now)
	if err := g.cfg.Store.pruneCallAudit(ctx, now); err != nil {
		g.log.Warn("mcp gateway: call audit not pruned", "err", err)
	}
}

// RunAudit runs AuditTick every `every` (a minute when <= 0) until ctx ends, and once more then.
func (g *Gateway) RunAudit(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			g.AuditTick(sctx)
			cancel()
			return
		case <-t.C:
			g.AuditTick(ctx)
		}
	}
}
