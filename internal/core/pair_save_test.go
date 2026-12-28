package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonAnswer(r *http.Request, body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// lostWrite is a store whose account insert ends without its answer.
type lostWrite struct {
	*store.Memory
	lands, unreadable bool
	inserts           int
}

func (s *lostWrite) InsertAccount(ctx context.Context, a store.Account) error {
	s.inserts++
	if s.lands {
		if err := s.Memory.InsertAccount(ctx, a); err != nil {
			return err
		}
	}
	return errors.New("no answer")
}
func (s *lostWrite) Account(ctx context.Context, id string) (store.Account, bool, error) {
	if s.unreadable {
		return store.Account{}, false, errors.New("no answer")
	}
	return s.Memory.Account(ctx, id)
}

type countedVault struct {
	vault.Vault
	puts, deletes int
}

func (v *countedVault) Put(ctx context.Context, id, c string) error {
	v.puts++
	return v.Vault.Put(ctx, id, c)
}
func (v *countedVault) Delete(ctx context.Context, id string) error {
	v.deletes++
	return v.Vault.Delete(ctx, id)
}

func TestPairingReadsBackAWriteWithoutAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		lands, unreadable bool
		reason            string
		saved             bool
		deletes           int
	}{
		"it landed":       {lands: true, saved: true},
		"it did not land": {deletes: 1},
		"nobody can tell": {lands: true, unreadable: true, reason: protocol.ReasonSaveUnconfirmed},
	} {
		t.Run(name, func(t *testing.T) {
			db := &lostWrite{Memory: store.NewMemory(), lands: tc.lands, unreadable: tc.unreadable}
			v := &countedVault{Vault: vault.NewMemory()}
			me := roundTrip(func(r *http.Request) (*http.Response, error) {
				return jsonAnswer(r, `{"userId":73,"userEmail":"owner@example.test","items":[]}`), nil
			})
			club := New(Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: me}, "")), NoRecovery: true, FollowUps: []time.Duration{}, WatchLimit: -1,
				AsyncInitialSyncDelay: time.Hour, OpenSpace: func(string) (store.Store, vault.Vault, error) { return db, v, nil }})
			defer club.Close()
			s, err := club.Space(t.Context(), DefaultSpace)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.AddAccount(t.Context(), protocol.AddAccountParams{Provider: cursorcloud.Name, Credential: "synthetic-key", AsyncSync: true})
			if (err == nil) != tc.saved || protocol.ReasonOf(err) != tc.reason || db.inserts != 1 || v.puts != 1 || v.deletes != tc.deletes {
				t.Fatalf("%v, inserts %d, puts %d, deletes %d", err, db.inserts, v.puts, v.deletes)
			}
		})
	}
}
