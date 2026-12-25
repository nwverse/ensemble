package core

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// bindingStore fails to save the bindings, or to look up one account.
type bindingStore struct {
	store.Store
	noSave    bool
	noAccount string
}

func (s *bindingStore) PutSetting(ctx context.Context, key, value string) error {
	if s.noSave && key == settingTaskMachines {
		return errors.New("disk full")
	}
	return s.Store.PutSetting(ctx, key, value)
}

func (s *bindingStore) Account(ctx context.Context, id string) (store.Account, bool, error) {
	if id == s.noAccount {
		return store.Account{}, false, errors.New("unreadable")
	}
	return s.Store.Account(ctx, id)
}

// Removing an account comes before clearing its bindings. When clearing fails, the account is gone all the same, the
// failure is logged, and what is left keeps its computer from nobody.
func TestRemoveAccountThatCannotClearItsMachines(t *testing.T) {
	for name, purge := range map[string]bool{"data kept": false, "data deleted": true} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := &bindingStore{Store: store.NewMemory()}
			var logged bytes.Buffer
			club := New(Options{Registry: provider.NewRegistry(echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1,
				Log:       slog.New(slog.NewTextHandler(&logged, nil)),
				OpenSpace: func(string) (store.Store, vault.Vault, error) { return st, vault.NewMemory(), nil }})
			t.Cleanup(club.Close)
			sp, err := club.Space(ctx, DefaultSpace)
			if err != nil {
				t.Fatal(err)
			}
			add := func(key string) string {
				t.Helper()
				a, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: key})
				if err != nil {
					t.Fatal(err)
				}
				return a.AccountID
			}
			gone, two, three := add("echo-fixture-one"), add("echo-fixture-two"), add("echo-fixture-three")
			set := func(account, scope, machine string) {
				t.Helper()
				if err := sp.SetTaskMachine(ctx, account, scope, machine); err != nil {
					t.Fatalf("%s: %v", scope, err)
				}
			}
			set(gone, "scope-1", "my-mac")
			set(gone, "scope-2", "my-mac")
			set(three, "scope-3", "their-mac")

			st.noSave = true
			if err := sp.RemoveAccount(ctx, protocol.RemoveAccountParams{AccountID: gone, DeleteData: purge}); err != nil {
				t.Fatal("the account cannot be removed:", err)
			}
			if _, err := sp.Account(ctx, gone); err == nil {
				t.Fatal("the account is still there")
			}
			if n, err := sp.TaskMachineCount(ctx, gone); err != nil || n != 2 {
				t.Fatalf("clearing was to fail: %d left, %v", n, err)
			}
			if !strings.Contains(logged.String(), "disk full") {
				t.Errorf("the failure is not logged: %q", logged.String())
			}
			if err := sp.SetTaskMachine(ctx, two, "scope-4", "my-mac"); err == nil || errors.Is(err, ErrMachineBoundElsewhere) {
				t.Errorf("while nothing can be saved: %v", err)
			}
			st.noSave = false

			// Not knowing whether the holder is still paired is no reason to take its computer.
			st.noAccount = gone
			if err := sp.SetTaskMachine(ctx, two, "scope-4", "my-mac"); err == nil {
				t.Error("took the computer without knowing its holder is gone")
			}
			st.noAccount = ""

			set(two, "scope-4", "my-mac")
			if n, err := sp.TaskMachineCount(ctx, gone); err != nil || n != 0 {
				t.Errorf("the removed account still has %d bindings, %v", n, err)
			}

			// A paired account keeps its computer, a paused one too.
			paused := protocol.AccountPaused
			if err := st.UpdateAccount(ctx, three, store.AccountPatch{Status: &paused}, 5); err != nil {
				t.Fatal(err)
			}
			for account, machine := range map[string]string{three: "my-mac", two: "their-mac"} {
				if err := sp.SetTaskMachine(ctx, account, "scope-5", machine); !errors.Is(err, ErrMachineBoundElsewhere) {
					t.Errorf("%s shared across accounts: %v", machine, err)
				}
			}
		})
	}
}

// Bindings that cannot be read fail to clear every time. That must not keep an account from being removed, nor lose the
// choices of the others.
func TestRemoveAccountWithUnreadableBindings(t *testing.T) {
	ctx := t.Context()
	club := New(Options{Registry: provider.NewRegistry(echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
	t.Cleanup(club.Close)
	sp, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: "echo-fixture-one"})
	if err != nil {
		t.Fatal(err)
	}
	const damaged = `{"scope-1":`
	if err := sp.Store().PutSetting(ctx, settingTaskMachines, damaged); err != nil {
		t.Fatal(err)
	}
	if err := sp.RemoveAccount(ctx, protocol.RemoveAccountParams{AccountID: a.AccountID}); err != nil {
		t.Fatal("the account cannot be removed:", err)
	}
	if _, err := sp.Account(ctx, a.AccountID); err == nil {
		t.Fatal("the account is still there")
	}
	if raw, _, err := sp.Store().Setting(ctx, settingTaskMachines); err != nil || raw != damaged {
		t.Fatalf("the record was overwritten: %q, %v", raw, err)
	}
}

func TestTaskMachineBinding(t *testing.T) {
	ctx := t.Context()
	club := New(Options{Registry: provider.NewRegistry(echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
	t.Cleanup(club.Close)
	sp, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	add := func(key string) string {
		t.Helper()
		a, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: key})
		if err != nil {
			t.Fatal(err)
		}
		return a.AccountID
	}
	one, two := add("echo-fixture-one"), add("echo-fixture-two")
	if one == two {
		t.Fatal("fixture accounts coincide")
	}
	get := func(account, scope, want string) {
		t.Helper()
		if got, err := sp.TaskMachine(ctx, account, scope); err != nil || got != want {
			t.Fatalf("%s: %q, %v, want %q", scope, got, err, want)
		}
	}
	for _, bad := range []string{"persona://link?code=x", "a b", "-x", "a/b", "a\nb", "机器", strings.Repeat("a", 129)} {
		if sp.SetTaskMachine(ctx, one, "scope-1", bad) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	get(one, "scope-1", "")
	if err := sp.SetTaskMachine(ctx, one, "scope-1", " my-mac "); err != nil {
		t.Fatal(err)
	}
	get(one, "scope-1", "my-mac")
	get(one, "scope-2", "")
	get(two, "scope-1", "") // the scope of one account means nothing for another
	if err := sp.SetTaskMachine(ctx, one, "scope-2", "my-mac"); err != nil {
		t.Fatal("sessions of one account may share a computer:", err)
	}
	if err := sp.SetTaskMachine(ctx, two, "scope-3", "my-mac"); !errors.Is(err, ErrMachineBoundElsewhere) {
		t.Fatalf("shared across accounts: %v", err)
	}
	if err := sp.SetTaskMachine(ctx, two, "scope-1", ""); err != nil {
		t.Fatal(err)
	}
	get(one, "scope-1", "my-mac") // another account cannot clear it
	if err := sp.SetTaskMachine(ctx, one, "scope-1", ""); err != nil {
		t.Fatal(err)
	}
	get(one, "scope-1", "")
	if err := sp.RemoveAccount(ctx, protocol.RemoveAccountParams{AccountID: one}); err != nil {
		t.Fatal(err)
	}
	if err := sp.SetTaskMachine(ctx, two, "scope-3", "my-mac"); err != nil {
		t.Fatal("a removed account still holds the computer:", err)
	}
	if err := sp.SetTaskMachine(ctx, one, "scope-1", "my-mac"); err == nil {
		t.Fatal("bound for a removed account")
	}
}
