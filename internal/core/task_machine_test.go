package core

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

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
