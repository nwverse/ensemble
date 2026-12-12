package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/store"
)

const alwaysAllowUsage = `Usage:
  personal-agent-club always-allow list [-account ID] [-session KEY] [-all] [-json]
  personal-agent-club always-allow revoke (-lease aal_… | -session KEY | -account ID | -everything) [-reason TEXT]

The session "always allow" leases of in-page development command cards (action_always_allow). list reads the
space read-only; revoke takes effect at once, also while the extension or a serve runs, and asks no confirmation.
Granting is only ever done on the owner's phone card.
`

func runAlwaysAllow(args []string, d deps) int {
	if len(args) == 0 || (args[0] != "list" && args[0] != "revoke") {
		fmt.Fprint(d.stderr, alwaysAllowUsage)
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
			return 0
		}
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("always-allow "+sub, flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	data := fs.String("data", defaultData(), "data directory")
	space := fs.String("space", core.DefaultSpace, "space")
	account := fs.String("account", "", "only this account's leases (revoke: all of them, account-wide included)")
	session := fs.String("session", "", "only leases covering this session_key (revoke: the session's own leases)")
	all := fs.Bool("all", false, "list: also expired, exhausted and revoked leases")
	asJSON := fs.Bool("json", false, "list: print JSON")
	lease := fs.String("lease", "", "revoke: this lease (aal_…)")
	everything := fs.Bool("everything", false, "revoke: every lease of the space")
	reason := fs.String("reason", "cli", "revoke: why (recorded with the lease)")
	if code, ok := parse(fs, args[1:]); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(d.stderr, "always-allow %s: unexpected argument %q\n", sub, fs.Arg(0))
		return 2
	}
	if !core.ValidSpace(*space) {
		fmt.Fprintf(d.stderr, "always-allow: invalid space name %q\n", *space)
		return 2
	}
	if !datadir.HasSpace(*data, *space) {
		fmt.Fprintf(d.stderr, "always-allow: no space %q in %s\n", *space, *data)
		return 1
	}
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now().UnixMilli()
	if sub == "list" {
		rows, err := listAlwaysAllow(ctx, *data, *space, *account, *session, !*all, now)
		if err != nil {
			fmt.Fprintln(d.stderr, "always-allow list:", err)
			return 1
		}
		if *asJSON {
			enc := json.NewEncoder(d.stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(map[string]any{"leases": rows}); err != nil {
				return 1
			}
			return 0
		}
		printAlwaysAllow(d.stdout, rows)
		return 0
	}
	if *lease == "" && *session == "" && *account == "" && !*everything {
		fmt.Fprintln(d.stderr, "always-allow revoke: give -lease, -session, -account or -everything")
		return 2
	}
	path := filepath.Join(datadir.SpacePath(*data, *space), "club.db")
	revoked, err := store.RevokeAlwaysAllowInFile(ctx, path, *lease, *account, *session, *reason, now)
	if err != nil {
		fmt.Fprintln(d.stderr, "always-allow revoke:", err)
		return 1
	}
	for _, l := range revoked {
		target := l.SessionKey
		if target == "" {
			target = "account " + l.AccountID
		}
		fmt.Fprintf(d.stdout, "revoked %s (%s, %s)\n", l.LeaseID, l.Scope, target)
	}
	fmt.Fprintf(d.stdout, "%d lease(s) revoked\n", len(revoked))
	return 0
}

// listAlwaysAllow reads the leases through the read-only store (works while the extension runs).
func listAlwaysAllow(ctx context.Context, data, space, account, session string, activeOnly bool, now int64) ([]core.AlwaysAllowLeaseView, error) {
	ro, err := datadir.OpenReadOnly(data, space)
	if err != nil {
		return nil, err
	}
	defer ro.Close()
	rows, err := ro.AlwaysAllowLeases(ctx, account)
	if err != nil {
		return nil, err
	}
	sessionAccount := ""
	if session != "" {
		if s, ok, _ := ro.Session(ctx, session); ok {
			sessionAccount = s.AccountID
		}
	}
	out := make([]core.AlwaysAllowLeaseView, 0, len(rows))
	for _, l := range rows {
		if activeOnly && !l.IsActive(now) {
			continue
		}
		if session != "" && l.SessionKey != session && !(l.AccountWide() && l.AccountID == sessionAccount) {
			continue
		}
		title := ""
		if l.SessionKey != "" {
			if s, ok, _ := ro.Session(ctx, l.SessionKey); ok {
				title = s.Title
			}
		}
		out = append(out, core.AlwaysAllowView(l, title, now))
	}
	return out, nil
}

func printAlwaysAllow(w io.Writer, rows []core.AlwaysAllowLeaseView) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "no always-allow leases")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "LEASE\tSTATUS\tSCOPE\tTARGET\tEXPIRES\tTURNS\tVIA")
	for _, r := range rows {
		target := r.SessionKey
		if r.SessionTitle != "" {
			target += " (" + r.SessionTitle + ")"
		}
		if r.AccountWide {
			target = "account " + r.AccountID
		}
		expires := "never"
		if r.ExpiresAt > 0 {
			expires = when(r.ExpiresAt)
		}
		turns := fmt.Sprintf("%d", r.UsedTurns)
		if r.MaxTurns > 0 {
			turns = fmt.Sprintf("%d/%d", r.UsedTurns, r.MaxTurns)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.LeaseID, r.Status, r.Scope, cell(target), expires, turns, cell(r.GrantedVia))
	}
	_ = tw.Flush()
}
