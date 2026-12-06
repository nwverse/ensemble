package mcpgw

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/store"
)

// The gateway reads the space's accounts while the owner (the extension) holds the data directory, without taking
// its lock; a paused, removed or switched-off account is refused.
func TestSpaceAccountsBesideTheOwner(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir, err := datadir.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	st, _, err := dir.OpenSpace("default")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []store.Account{
		{AccountID: "a_on", Provider: "groq", Status: "active", AssistantControl: "read"},
		{AccountID: "a_off", Provider: "groq", Status: "active", AssistantControl: "off"},
		{AccountID: "a_paused", Provider: "groq", Status: "paused", AssistantControl: "auto"},
		{AccountID: "a_removed", Provider: "groq", Status: store.AccountRemoved, AssistantControl: "auto"},
		{AccountID: "a_error", Provider: "groq", Status: "error", AssistantControl: "confirm"},
	} {
		if err := st.InsertAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	accts := NewSpaceAccounts(root, "default")
	defer accts.Close()
	want := map[string]bool{"a_on": true, "a_error": true, "a_off": false, "a_paused": false, "a_removed": false, "a_missing": false}
	for id, ok := range want {
		err := CheckReadable(ctx, accts, id)
		if (err == nil) != ok || (err != nil && !errors.Is(err, ErrAccountInactive)) {
			t.Errorf("%s: %v", id, err)
		}
	}
	// "read" may read but not write; "confirm" may write.
	if err := accts.CheckAccount(ctx, "a_on"); !errors.Is(err, ErrAccountReadOnly) || errors.Is(err, ErrAccountInactive) {
		t.Errorf("read account for writing: %v", err)
	}
	if err := accts.CheckAccount(ctx, "a_error"); err != nil {
		t.Errorf("confirm account for writing: %v", err)
	}
	// The lock is still the owner's alone: an exclusive flock on club.lock from here must fail.
	f, err := os.Open(filepath.Join(root, "club.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		t.Fatal("the owner's lock is not held")
	}
	f.Close()
	// Changes the owner makes are seen on the next request.
	if err := st.UpdateAccount(ctx, "a_on", store.AccountPatch{Status: ptr("paused")}, 1); err != nil {
		t.Fatal(err)
	}
	if CheckReadable(ctx, accts, "a_on") == nil {
		t.Fatal("pause not seen")
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	// With the owner gone the gateway still reads, and neither takes the lock nor creates a key.
	if accts.CheckAccount(ctx, "a_error") != nil {
		t.Fatal("read after the owner closed")
	}
	if dir2, err := datadir.Open(root, ""); err != nil {
		t.Fatalf("the gateway's reader blocks the owner: %v", err)
	} else {
		dir2.Close()
	}
	// No database: fail closed.
	if NewSpaceAccounts(t.TempDir(), "default").CheckAccount(ctx, "a_on") == nil {
		t.Fatal("no database, yet usable")
	}
}

func ptr[T any](v T) *T { return &v }
