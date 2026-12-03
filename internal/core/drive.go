package core

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/ensemble/internal/vault"
)

// The Drive bridge (internal/drive) keeps its binding metadata in the space's settings and its OAuth material in
// the space's vault. It gets views of both that reach only its own keys: settings named drive_…, vault entries named
// drive/…, so it can never read an account's credential.
const (
	driveSettingPrefix = "drive_"
	driveVaultPrefix   = "drive/"
)

var errDriveKey = errors.New("the Drive bridge may only use its own keys")

// DriveSettings is the space's settings, limited to the Drive bridge's keys.
func (s *Space) DriveSettings() DriveSettingStore { return driveSettings{s} }

// DriveVault is the space's vault, limited to the Drive bridge's entries.
func (s *Space) DriveVault() vault.Vault { return driveVault{s.vault} }

// DriveSettingStore is what the bridge reads and writes its settings through.
type DriveSettingStore interface {
	Setting(ctx context.Context, key string) (string, bool, error)
	PutSetting(ctx context.Context, key, value string) error
}

type driveSettings struct{ s *Space }

func (d driveSettings) Setting(ctx context.Context, key string) (string, bool, error) {
	if !strings.HasPrefix(key, driveSettingPrefix) {
		return "", false, errDriveKey
	}
	return d.s.store.Setting(ctx, key)
}

func (d driveSettings) PutSetting(ctx context.Context, key, value string) error {
	if !strings.HasPrefix(key, driveSettingPrefix) {
		return errDriveKey
	}
	return d.s.store.PutSetting(ctx, key, value)
}

type driveVault struct{ v vault.Vault }

func (d driveVault) Put(ctx context.Context, key, cred string) error {
	if !strings.HasPrefix(key, driveVaultPrefix) {
		return errDriveKey
	}
	return d.v.Put(ctx, key, cred)
}

func (d driveVault) Get(ctx context.Context, key string) (string, bool, error) {
	if !strings.HasPrefix(key, driveVaultPrefix) {
		return "", false, errDriveKey
	}
	return d.v.Get(ctx, key)
}

func (d driveVault) Delete(ctx context.Context, key string) error {
	if !strings.HasPrefix(key, driveVaultPrefix) {
		return errDriveKey
	}
	return d.v.Delete(ctx, key)
}

func (d driveVault) CompareAndPut(ctx context.Context, key, old, cred string) (bool, error) {
	if !strings.HasPrefix(key, driveVaultPrefix) {
		return false, errDriveKey
	}
	return d.v.CompareAndPut(ctx, key, old, cred)
}
