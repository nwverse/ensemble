package store

import (
	"path/filepath"
	"sync"
	"testing"
)

func aal(id, account, session, scope string, created, expires int64, maxTurns int) AlwaysAllowLease {
	return AlwaysAllowLease{LeaseID: id, AccountID: account, SessionKey: session, Scope: scope, CreatedAt: created,
		ExpiresAt: expires, MaxTurns: maxTurns, GrantedVia: "test", UpdatedAt: created}
}

func TestAlwaysAllowLeasesLifecycle(t *testing.T) {
	each(t, func(t *testing.T, s Store) {
		seed(t, s)
		// An account-wide lease covers every session; the session's own lease wins over it.
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_wide", acct, "", AlwaysAllowScopeUntilRevoked, now, 0, 0)))
		l, ok, err := s.ActiveAlwaysAllowLease(ctx, acct, sub, now+1)
		if err != nil || !ok || l.LeaseID != "aal_wide" || !l.AccountWide() || l.RemainingTurns() != -1 {
			t.Fatalf("account-wide: %+v %v %v", l, ok, err)
		}
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_s1", acct, key, AlwaysAllowScopeTurns, now+10, 0, 2)))
		if l, ok, _ := s.ActiveAlwaysAllowLease(ctx, acct, key, now+20); !ok || l.LeaseID != "aal_s1" {
			t.Fatalf("session lease must win: %+v", l)
		}
		if _, ok, _ := s.ActiveAlwaysAllowLease(ctx, "other", key, now+20); ok {
			t.Fatal("another account's lease matched")
		}
		// A new lease of the same session replaces the old one; the account-wide lease stays.
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_s2", acct, key, AlwaysAllowScopeTurns, now+30, 0, 2)))
		old, _, _ := s.AlwaysAllowLease(ctx, "aal_s1")
		if old.RevokedAt != now+30 || old.RevokeReason != "replaced" || old.Status(now+40) != LeaseRevoked {
			t.Fatalf("not replaced: %+v", old)
		}
		if w, _, _ := s.AlwaysAllowLease(ctx, "aal_wide"); w.RevokedAt != 0 {
			t.Fatalf("account-wide lease replaced by a session lease: %+v", w)
		}
		// Turns: consumed atomically up to the cap, then exhausted.
		for i := 1; i <= 2; i++ {
			l, ok, err := s.ConsumeAlwaysAllowLease(ctx, "aal_s2", now+40)
			if err != nil || !ok || l.UsedTurns != i {
				t.Fatalf("consume %d: %+v %v %v", i, l, ok, err)
			}
		}
		if _, ok, _ := s.ConsumeAlwaysAllowLease(ctx, "aal_s2", now+50); ok {
			t.Fatal("consumed past max_turns")
		}
		if l, _, _ := s.ActiveAlwaysAllowLease(ctx, acct, key, now+50); l.LeaseID != "aal_wide" {
			t.Fatalf("exhausted session lease must fall back to the account-wide one: %+v", l)
		}
		// Expiry.
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_ttl", acct, sub, AlwaysAllowScopeTTL, now+60, now+1000, 0)))
		if _, ok, _ := s.ConsumeAlwaysAllowLease(ctx, "aal_ttl", now+999); !ok {
			t.Fatal("active ttl lease not consumed")
		}
		if _, ok, _ := s.ConsumeAlwaysAllowLease(ctx, "aal_ttl", now+1000); ok {
			t.Fatal("expired lease consumed")
		}
		if l, _, _ := s.AlwaysAllowLease(ctx, "aal_ttl"); l.Status(now+1000) != LeaseExpired {
			t.Fatalf("status: %s", l.Status(now+1000))
		}
		// Revocation: one, then by session, then all of the account.
		if l, ok, _ := s.RevokeAlwaysAllowLease(ctx, "aal_wide", "", now+70); !ok || l.RevokeReason != "manual" {
			t.Fatalf("revoke: %+v %v", l, ok)
		}
		if _, ok, _ := s.RevokeAlwaysAllowLease(ctx, "aal_wide", "", now+71); ok {
			t.Fatal("revoked twice")
		}
		if _, ok, _ := s.ConsumeAlwaysAllowLease(ctx, "aal_wide", now+72); ok {
			t.Fatal("revoked lease consumed")
		}
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_s3", acct, key, AlwaysAllowScopeSession, now+80, now+10_000, 0)))
		if n, err := s.RevokeAlwaysAllowLeases(ctx, "", key, "cli", now+90); err != nil || n != 1 {
			t.Fatalf("revoke by session: %d %v", n, err)
		}
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_s4", acct, sub, AlwaysAllowScopeUntilRevoked, now+100, 0, 0)))
		if n, err := s.RevokeAlwaysAllowLeases(ctx, acct, "", "control_off", now+110); err != nil || n != 1 { // aal_s4 replaced aal_ttl
			t.Fatalf("revoke account: %d %v", n, err)
		}
		rows, err := s.AlwaysAllowLeases(ctx, acct)
		if err != nil || len(rows) != 6 || rows[0].LeaseID != "aal_s4" {
			t.Fatalf("list: %+v %v", rows, err)
		}
		for _, r := range rows {
			if r.IsActive(now + 120) {
				t.Fatalf("still active: %+v", r)
			}
		}
		// Removing the account: revoked (kept) or deleted with its data.
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_s5", acct, key, AlwaysAllowScopeUntilRevoked, now+130, 0, 0)))
		must(t, s.RemoveAccount(ctx, acct, false, now+140))
		if l, _, _ := s.AlwaysAllowLease(ctx, "aal_s5"); l.RevokeReason != "account_removed" {
			t.Fatalf("account removal kept the lease: %+v", l)
		}
		must(t, s.RemoveAccount(ctx, acct, true, now+150))
		if rows, _ := s.AlwaysAllowLeases(ctx, ""); len(rows) != 0 {
			t.Fatalf("deleted account kept leases: %+v", rows)
		}
	})
}

func TestAlwaysAllowConcurrentConsumeNeverExceedsTheCap(t *testing.T) {
	each(t, func(t *testing.T, s Store) {
		seed(t, s)
		must(t, s.PutAlwaysAllowLease(ctx, aal("aal_race", acct, key, AlwaysAllowScopeTurns, now, 0, 5)))
		var wg sync.WaitGroup
		var mu sync.Mutex
		got := 0
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, ok, err := s.ConsumeAlwaysAllowLease(ctx, "aal_race", now+1); err == nil && ok {
					mu.Lock()
					got++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if got != 5 {
			t.Fatalf("consumed %d turns of 5", got)
		}
	})
}

// The CLI revokes in the file while the owner (the extension) keeps the store open, and the owner sees it at once.
func TestRevokeAlwaysAllowInFileWhileTheOwnerRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "club.db")
	s, err := OpenSQLite(path)
	must(t, err)
	t.Cleanup(func() { _ = s.Close() })
	seed(t, s)
	must(t, s.PutAlwaysAllowLease(ctx, aal("aal_a", acct, key, AlwaysAllowScopeUntilRevoked, now, 0, 0)))
	must(t, s.PutAlwaysAllowLease(ctx, aal("aal_b", acct, sub, AlwaysAllowScopeUntilRevoked, now, 0, 0)))
	got, err := RevokeAlwaysAllowInFile(ctx, path, "aal_a", "", "", "cli", now+1)
	if err != nil || len(got) != 1 || got[0].LeaseID != "aal_a" || got[0].RevokeReason != "cli" {
		t.Fatalf("revoke one: %+v %v", got, err)
	}
	if _, ok, _ := s.ActiveAlwaysAllowLease(ctx, acct, key, now+2); ok {
		t.Fatal("the owner still sees the revoked lease")
	}
	got, err = RevokeAlwaysAllowInFile(ctx, path, "", acct, "", "", now+3)
	if err != nil || len(got) != 1 || got[0].LeaseID != "aal_b" || got[0].RevokeReason != "manual" {
		t.Fatalf("revoke account: %+v %v", got, err)
	}
	if got, err := RevokeAlwaysAllowInFile(ctx, path, "aal_missing", "", "", "", now+4); err != nil || len(got) != 0 {
		t.Fatalf("missing lease: %+v %v", got, err)
	}
	if _, err := RevokeAlwaysAllowInFile(ctx, filepath.Join(t.TempDir(), "none.db"), "", "", "", "", now); err == nil {
		t.Fatal("a missing file was opened (or created)")
	}
}
