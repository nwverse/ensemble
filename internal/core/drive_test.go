package core

import (
	"context"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

// The Drive bridge's views reach only its own keys: never an account's credential or another setting.
func TestDriveViewsAreScoped(t *testing.T) {
	ctx := context.Background()
	club := New(Options{Registry: provider.NewRegistry()})
	s, err := club.Space(ctx, DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.vault.Put(ctx, "acct_1", "account-credential"); err != nil {
		t.Fatal(err)
	}
	v := s.DriveVault()
	if _, _, err := v.Get(ctx, "acct_1"); err == nil {
		t.Fatal("the Drive vault read an account's credential")
	}
	if err := v.Put(ctx, "acct_1", "x"); err == nil {
		t.Fatal("the Drive vault overwrote an account's credential")
	}
	if err := v.Delete(ctx, "acct_1"); err == nil {
		t.Fatal("the Drive vault deleted an account's credential")
	}
	if err := v.Put(ctx, "drive/drv_abcdefgh", "sealed"); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := v.Get(ctx, "drive/drv_abcdefgh"); !ok || got != "sealed" {
		t.Fatalf("own key: %q %v", got, ok)
	}
	st := s.DriveSettings()
	if err := st.PutSetting(ctx, "terminal_ssh_targets", "{}"); err == nil {
		t.Fatal("the Drive settings wrote another setting")
	}
	if _, _, err := st.Setting(ctx, "terminal_ssh_targets"); err == nil {
		t.Fatal("the Drive settings read another setting")
	}
	if err := st.PutSetting(ctx, "drive_bindings", "[]"); err != nil {
		t.Fatal(err)
	}
}
