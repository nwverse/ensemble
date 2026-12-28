package core

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

type receiptReader struct{ reads atomic.Int32 }

const receiptID = "bc-00000000-0000-0000-0000-000000000001"

func (m *receiptReader) RoundTrip(r *http.Request) (*http.Response, error) {
	m.reads.Add(1)
	if r.Method != "GET" || r.URL.Path != "/v1/agents/"+receiptID {
		return nil, io.ErrUnexpectedEOF
	}
	body := `{"id":"` + receiptID + `","latestRunId":"run-00000000-0000-0000-0000-000000000002"}`
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}
func TestCursorAttemptRestartConcurrencyAndRevocation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reader := new(receiptReader)
	open := func(path string) (*Club, *Space) {
		c := New(Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: reader}, "")), NoRecovery: true,
			OpenSpace: func(string) (store.Store, vault.Vault, error) {
				db, e := store.OpenSQLite(filepath.Join(dir, path))
				return db, vault.NewMemory(), e
			}})
		s, e := c.Space(ctx, DefaultSpace)
		if e != nil {
			t.Fatal(e)
		}
		return c, s
	}
	c, s := open("owner.db")
	const account = "local"
	if e := s.store.InsertAccount(ctx, store.Account{AccountID: account, Provider: cursorcloud.Name, Status: protocol.AccountActive}); e != nil {
		t.Fatal(e)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	pending := encodeAttempt(CursorAttempt{ID: receiptID})
	for range 16 {
		wg.Go(func() {
			if s.swapAttempt(ctx, account, "", pending) {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("non-exclusive claim")
	}
	c.Close()
	other, foreign := open("other.db")
	if _, ok, e := foreign.store.Setting(ctx, attemptKey(account)); e != nil || ok {
		t.Fatal("cross-owner attempt")
	}
	other.Close()
	c, s = open("owner.db")
	defer c.Close()
	if e := s.vault.Put(ctx, account, "synthetic"); e != nil {
		t.Fatal(e)
	}
	allow := func() bool { return true }
	if r, _, err := s.CursorReceipt(ctx, account, false, allow); err != nil || r.ID != receiptID || r.Verified {
		t.Fatal("unknown attempt not recovered")
	}
	if _, _, err := s.CursorReceipt(ctx, account, true, func() bool { return false }); err == nil {
		t.Fatal("revoked grant")
	}
	status := protocol.AccountPaused
	if e := s.store.UpdateAccount(ctx, account, store.AccountPatch{Status: &status}, s.now()); e != nil {
		t.Fatal(e)
	}
	if _, _, err := s.CursorReceipt(ctx, account, true, allow); err == nil || reader.reads.Load() != 0 {
		t.Fatal("paused account read")
	}
	status = protocol.AccountActive
	if e := s.store.UpdateAccount(ctx, account, store.AccountPatch{Status: &status}, s.now()); e != nil {
		t.Fatal(e)
	}
	if r, _, err := s.CursorReceipt(ctx, account, true, allow); err != nil || r.ID != receiptID || !r.Verified || reader.reads.Load() != 1 {
		t.Fatal("exact read failed")
	}
	if s.swapAttempt(ctx, account, "", pending) {
		t.Fatal("stale review reused")
	}
}
