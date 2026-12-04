package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
)

// A session keeps two unread states: Ensemble's (UnreadCount) and the service's (PlatformUnread), which only a list
// that reports it changes.
func TestPlatformUnreadKeptBesideEnsembleUnread(t *testing.T) {
	each(t, func(t *testing.T, s Store) {
		seed(t, s)
		if x := session(t, s, key); x.PlatformUnreadKnown || x.PlatformUnread != 0 || x.PlatformUnreadAt != 0 {
			t.Fatalf("unknown until a list says: %+v", x)
		}
		row := func(unread int, known bool) Session {
			return Session{SessionKey: key, AccountID: acct, Provider: "cue", ExternalID: "main", Title: "Cue",
				Kind: protocol.KindMain, CanSend: true, Ref: map[string]string{"taskId": "main"},
				AvatarURL: "https://example.com/a.png", PlatformUnread: unread, PlatformUnreadKnown: known}
		}
		n, err := s.UpsertSessions(ctx, []Session{row(2, true)}, now+1)
		must(t, err)
		x := session(t, s, key)
		if n != 1 || !x.PlatformUnreadKnown || x.PlatformUnread != 2 || x.PlatformUnreadAt != now+1 {
			t.Fatalf("%d %+v", n, x)
		}
		// The same reading again changes nothing (no write, its time stays).
		if n, err := s.UpsertSessions(ctx, []Session{row(2, true)}, now+2); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		// A list that cannot tell keeps it.
		if n, err := s.UpsertSessions(ctx, []Session{row(0, false)}, now+3); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		if x := session(t, s, key); !x.PlatformUnreadKnown || x.PlatformUnread != 2 || x.PlatformUnreadAt != now+1 {
			t.Fatalf("%+v", x)
		}
		// Read on the service: 0, known, since now+4. Ensemble's own unread is untouched.
		before := session(t, s, key).UnreadCount
		if n, err := s.UpsertSessions(ctx, []Session{row(0, true)}, now+4); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if x := session(t, s, key); !x.PlatformUnreadKnown || x.PlatformUnread != 0 || x.PlatformUnreadAt != now+4 || x.UnreadCount != before {
			t.Fatalf("%+v", x)
		}
		must(t, s.SetPlatformUnread(ctx, key, 3, now+5))
		if x := session(t, s, key); x.PlatformUnread != 3 || x.PlatformUnreadAt != now+5 {
			t.Fatalf("%+v", x)
		}
		if err := s.SetPlatformUnread(ctx, "agent:cue:a000000000001:nope", 0, now); err != ErrNotFound {
			t.Fatal(err)
		}
		// A new session listed with the service's state starts with it.
		_, err = s.UpsertSessions(ctx, []Session{{SessionKey: "agent:cue:a000000000001:n", AccountID: acct, Provider: "cue",
			ExternalID: "n", Title: "n", Kind: protocol.KindSide, PlatformUnread: 1, PlatformUnreadKnown: true}}, now+6)
		must(t, err)
		if x := session(t, s, "agent:cue:a000000000001:n"); !x.PlatformUnreadKnown || x.PlatformUnread != 1 || x.PlatformUnreadAt != now+6 || x.UnreadCount != 0 {
			t.Fatalf("%+v", x)
		}
	})
}

// MarkReadThrough reads only what came by then: a reply after it stays unread.
func TestMarkReadThroughKeepsLaterRepliesUnread(t *testing.T) {
	each(t, func(t *testing.T, s Store) {
		seed(t, s)
		_, err := s.UpsertMessages(ctx, key, []Message{text("m3", "assistant", "再给你一个", now+10_000),
			text("m4", "assistant", "还有一个", now+20_000)}, now+30_000)
		must(t, err)
		if x := session(t, s, key); x.UnreadCount != 2 {
			t.Fatalf("%+v", x)
		}
		changed, err := s.MarkReadThrough(ctx, key, now+15_000, now+31_000)
		must(t, err)
		if x := session(t, s, key); !changed || x.UnreadCount != 1 || x.ReadTimeMs != now+15_000 {
			t.Fatalf("%v %+v", changed, x)
		}
		// Never backwards, and nothing to do the second time.
		changed, err = s.MarkReadThrough(ctx, key, now+12_000, now+32_000)
		must(t, err)
		if x := session(t, s, key); changed || x.UnreadCount != 1 || x.ReadTimeMs != now+15_000 {
			t.Fatalf("%v %+v", changed, x)
		}
		changed, err = s.MarkReadThrough(ctx, key, now+25_000, now+33_000)
		must(t, err)
		if x := session(t, s, key); !changed || x.UnreadCount != 0 {
			t.Fatalf("%v %+v", changed, x)
		}
		if _, err := s.MarkReadThrough(ctx, "agent:cue:a000000000001:nope", now, now); err != ErrNotFound {
			t.Fatal(err)
		}
	})
}

// A store an older program made gains the platform unread columns; until then a read-only open reads "unknown".
func TestPlatformUnreadColumnsMigrateAndReadOnlyOpenOfOlderStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "club.db")
	s, err := OpenSQLite(path)
	must(t, err)
	seed(t, s)
	must(t, s.SetPlatformUnread(ctx, key, 2, now))
	// What a 0.7.32 store looks like: the same tables without the two columns.
	_, err = s.db.Exec(`ALTER TABLE agent_sessions DROP COLUMN platform_unread`)
	must(t, err)
	_, err = s.db.Exec(`ALTER TABLE agent_sessions DROP COLUMN platform_unread_at`)
	must(t, err)
	must(t, s.Close())
	for _, immutable := range []bool{false, true} {
		ro, err := OpenSQLiteReadOnly(path, immutable)
		must(t, err)
		x, ok, err := ro.Session(ctx, key)
		must(t, err)
		list, err := ro.AccountSessions(ctx, acct)
		must(t, err)
		if !ok || x.PlatformUnreadKnown || len(list) != 2 {
			t.Fatalf("immutable=%v: %+v %d", immutable, x, len(list))
		}
		must(t, ro.Close())
	}
	s, err = OpenSQLite(path)
	must(t, err)
	defer s.Close()
	if x := session(t, s, key); x.PlatformUnreadKnown || x.Title != "Cue" {
		t.Fatalf("%+v", x)
	}
	must(t, s.SetPlatformUnread(ctx, key, 1, now+1))
	if x := session(t, s, key); !x.PlatformUnreadKnown || x.PlatformUnread != 1 {
		t.Fatalf("%+v", x)
	}
	// An older program's own INSERT OR REPLACE (its columns only) reads "unknown" again.
	db, err := sql.Open("sqlite", "file:"+path)
	must(t, err)
	defer db.Close()
	_, err = db.Exec(`INSERT OR REPLACE INTO agent_sessions (session_key, account_id, provider, external_id, title, kind,
		parent_session_key, can_send, ref_json, rank_time_ms, on_top_rank_time_ms, unread_count, read_time_ms, is_hidden,
		preview_text, preview_is_mine, updated_at) SELECT session_key, account_id, provider, external_id, title, kind,
		parent_session_key, can_send, ref_json, rank_time_ms, on_top_rank_time_ms, unread_count, read_time_ms, is_hidden,
		preview_text, preview_is_mine, updated_at FROM agent_sessions WHERE session_key = ?`, key)
	must(t, err)
	if x := session(t, s, key); x.PlatformUnreadKnown {
		t.Fatalf("%+v", x)
	}
}
