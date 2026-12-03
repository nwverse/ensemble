package core

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// A sync tells the provider what the store already keeps of the session: messages kept in full by their UTF-16
// length, those kept only in part by their stored text.
func TestSyncTellsProviderWhatIsStored(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	fx.fake.mu.Lock()
	fx.fake.messages = []provider.RemoteMessage{
		{ExternalID: "m1", Role: protocol.RoleUser, Blocks: []protocol.Block{{Type: "text", Text: "hi 😀"}}, CreateTimeMs: 1000, Position: 1000},
		{ExternalID: "m2", Role: protocol.RoleAssistant, Blocks: []protocol.Block{{Type: "text", Text: "长文开头", Truncated: true, FullChars: 9000}},
			CreateTimeMs: 1001, Position: 1001},
	}
	fx.fake.listed = nil
	fx.fake.storedTexts = true
	fx.fake.mu.Unlock()
	fx.space.sync(ctx, fx.acct.AccountID, fx.main)
	fx.space.sync(ctx, fx.acct.AccountID, fx.main)

	fx.fake.mu.Lock()
	defer fx.fake.mu.Unlock()
	if len(fx.fake.listed) != 2 {
		t.Fatalf("%d reads", len(fx.fake.listed))
	}
	last := fx.fake.listed[1]
	if last.Limit != messagePage || len(last.Known) != 1 || last.Known["m1"] != 5 {
		t.Fatalf("Known = %v (limit %d)", last.Known, last.Limit)
	}
	if len(last.Partial) != 1 || last.Partial["m2"] != "长文开头" {
		t.Fatalf("Partial = %v", last.Partial)
	}
}

// storedMessages is what fx's fake reads: one message kept in full, one kept only in part.
func storedMessages(fx *fixture) {
	fx.fake.mu.Lock()
	defer fx.fake.mu.Unlock()
	fx.fake.messages = []provider.RemoteMessage{
		{ExternalID: "m1", Role: protocol.RoleUser, Blocks: []protocol.Block{{Type: "text", Text: "hi"}}, CreateTimeMs: 1000, Position: 1000},
		{ExternalID: "m2", Role: protocol.RoleAssistant, Blocks: []protocol.Block{{Type: "text", Text: "长文开头", Truncated: true, FullChars: 9000}},
			CreateTimeMs: 1001, Position: 1001},
	}
	fx.fake.listed = nil
}

// countingStore counts the reads of storedWindow messages (storedTexts) and fails them with err.
type countingStore struct {
	store.Store
	mu    sync.Mutex
	reads int
	err   error
}

func (c *countingStore) Messages(ctx context.Context, key string, limit int, before *store.Cursor) ([]store.Message, bool, error) {
	if limit == storedWindow {
		c.mu.Lock()
		c.reads++
		err := c.err
		c.mu.Unlock()
		if err != nil {
			return nil, false, err
		}
	}
	return c.Store.Messages(ctx, key, limit, before)
}

// A provider that does not ask what is stored is told nothing, and the store is not read for it.
func TestSyncTellsOnlyAWantingProviderWhatIsStored(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	cs := &countingStore{Store: fx.space.store}
	fx.space.store = cs
	storedMessages(fx)
	fx.space.sync(ctx, fx.acct.AccountID, fx.main)
	fx.space.sync(ctx, fx.acct.AccountID, fx.main)

	fx.fake.mu.Lock()
	listed := fx.fake.listed
	fx.fake.mu.Unlock()
	if len(listed) != 2 || listed[1].Known != nil || listed[1].Partial != nil {
		t.Fatalf("reads = %+v", listed)
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.reads != 0 {
		t.Fatalf("store read %d times for a provider that does not want it", cs.reads)
	}
}

// A store that cannot tell what is kept costs the hints, not the sync.
func TestSyncGoesOnWithoutStoredTextsOnStoreError(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	cs := &countingStore{Store: fx.space.store, err: errors.New("disk on fire")}
	fx.space.store = cs
	storedMessages(fx)
	fx.fake.mu.Lock()
	fx.fake.storedTexts = true
	fx.fake.mu.Unlock()
	fx.space.sync(ctx, fx.acct.AccountID, fx.main)

	fx.fake.mu.Lock()
	listed := fx.fake.listed
	fx.fake.mu.Unlock()
	if len(listed) != 1 || listed[0].Known != nil || listed[0].Partial != nil {
		t.Fatalf("reads = %+v", listed)
	}
	if cs.reads == 0 {
		t.Fatal("storedTexts not asked")
	}
	page, _, err := cs.Store.Messages(ctx, fx.main, 10, nil)
	if err != nil || len(page) != 2 {
		t.Fatalf("sync aborted: %d stored, %v", len(page), err)
	}
}
