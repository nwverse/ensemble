package extension

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
)

func TestInboxCacheEvictsStaleSessions(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	club := core.New(core.Options{
		Version:  "test",
		Registry: provider.NewRegistry(echo.New()),
		Now:      func() time.Time { return now },
	})
	t.Cleanup(club.Close)

	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "echo", Credential: "echo-mock-token-1234"})
	if err != nil {
		t.Fatal(err)
	}

	st := space.Store()
	sessions := make([]store.Session, 130)
	for i := range sessions {
		sk := fmt.Sprintf("%s:s_%03d", acct.AccountID, i)
		sessions[i] = store.Session{
			SessionKey: sk,
			AccountID:  acct.AccountID,
			Provider:   "echo",
			ExternalID: fmt.Sprintf("s_%03d", i),
			Title:      fmt.Sprintf("Session %d", i),
			Kind:       protocol.KindSide,
			CanSend:    true,
			RankTimeMs: now.Add(-time.Duration(i) * time.Minute).UnixMilli(),
			UpdatedAt:  now.UnixMilli(),
		}
	}
	if _, err := st.UpsertSessions(ctx, sessions, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	on := true
	ib := newInbox(club, nil, func() inboxConfig {
		return inboxConfig{On: on, Reply: true}
	})
	if _, err := ib.rows(ctx, true); err != nil {
		t.Fatal(err)
	}
	ib.mu.Lock()
	gotCap := len(ib.cache)
	ib.mu.Unlock()
	if gotCap != inboxMaxRows {
		t.Fatalf("inbox.cache size = %d, want %d", gotCap, inboxMaxRows)
	}

	// Turning inbox off evicts all cached rows so idle extension memory drops to zero.
	on = false
	if _, err := ib.rows(ctx, true); err != nil {
		t.Fatal(err)
	}
	ib.mu.Lock()
	afterOff := len(ib.cache)
	ib.mu.Unlock()
	if afterOff != 0 {
		t.Fatalf("inbox.cache size with On=false = %d, want 0", afterOff)
	}
}
