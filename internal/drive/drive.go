// Package drive is the Workspace / Drive bridge: a one-way, audited way to hand a local project to an AI service
// that reads Google Drive (Gemini Tasks), and to bring what it produced back, without either side ever reaching the
// other's disk directly.
//
//	in:  local dir ──scan (blacklist + .gitignore + symlink + secret checks)──▶ bundle-<snap>.tar.gz + MANIFEST.md
//	     ──rclone copy──▶ <root_folder_id>/ensemble-bridge/in/<snap>/
//	out: <root_folder_id>/ensemble-bridge/out/<snap>/ ──rclone copy──▶ quarantine dir (never a Git work tree)
//	     ──sanitize (no symlinks, no exec bits, archives extracted with Zip Slip checks)
//
// The control plane (bindings, e-mail checks, audit, the phone's confirmation card) lives in the extension; the data
// plane (rclone, packing, unpacking) runs where the files are: the program's own machine in standalone mode, or a
// paired computer through an Executor. rclone is an external CLI behind the Runner interface: it is never linked into
// the program, and tests replace it.
//
// OAuth material (client id/secret, token) is sealed in the space's vault (AES-256-GCM). Each rclone run gets it in a
// fresh 0600 config file in a 0700 temporary directory that is removed when the run ends; a token rclone refreshed is
// read back and sealed again. Runs of one binding are serialized so two refreshes never overwrite each other.
package drive

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/safearchive"
	"github.com/nwverse/ensemble/internal/vault"
)

// Remote folder layout under a binding's root folder.
const (
	BridgeDir = "ensemble-bridge"
	InDir     = BridgeDir + "/in"
	OutDir    = BridgeDir + "/out"
	// remoteName is the rclone remote every temporary config defines.
	remoteName = "ensemble"
)

// RcloneDefaultClientID is rclone's shared Google client id. Bindings must bring their own OAuth client: the shared
// one is rate limited for everyone and answers 403 under load.
const RcloneDefaultClientID = "202264815644.apps.googleusercontent.com"

// Settings is where binding metadata (no secrets) is kept: the space's settings.
type Settings interface {
	Setting(ctx context.Context, key string) (value string, ok bool, err error)
	PutSetting(ctx context.Context, key, value string) error
}

// Setting keys.
const (
	settingBindings  = "drive_bindings"
	settingSnapshots = "drive_snapshots"
	vaultPrefix      = "drive/"
)

// Binding is one Google Drive folder the bridge may write to, and the Google account it belongs to.
type Binding struct {
	ID           string    `json:"binding_id"`
	Name         string    `json:"name,omitempty"`
	Email        string    `json:"email"`
	RootFolderID string    `json:"root_folder_id"`
	Scope        string    `json:"scope"`
	CreatedAt    time.Time `json:"created_at"`
}

// FolderURL is the root folder's page on Drive.
func (b Binding) FolderURL() string {
	return "https://drive.google.com/drive/folders/" + b.RootFolderID
}

// Secret is a binding's OAuth material, kept only in the vault.
type Secret struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	Token        string `json:"token"`
}

// String never prints the secret.
func (Secret) String() string { return "drive.Secret(redacted)" }

// GoString keeps %#v from printing it either.
func (s Secret) GoString() string { return s.String() }

// Snapshot is one bundle sent in.
type Snapshot struct {
	ID        string         `json:"snapshot"`
	BindingID string         `json:"binding_id"`
	Email     string         `json:"email"`
	Source    string         `json:"source"` // the source directory's base name only
	Files     int            `json:"files"`
	Bytes     int64          `json:"bytes"`
	Excluded  map[string]int `json:"excluded,omitempty"`
	At        time.Time      `json:"at"`
}

// InPath and OutPath are the snapshot's folders relative to the binding's root folder.
func (s Snapshot) InPath() string  { return InDir + "/" + s.ID }
func (s Snapshot) OutPath() string { return OutDir + "/" + s.ID }

// Errors the bridge answers; callers map them to their own failure kinds.
var (
	ErrInvalid       = errors.New("invalid")
	ErrNotFound      = errors.New("not found")
	ErrEmailMismatch = errors.New("email mismatch")
	ErrBlocked       = errors.New("blocked by policy")
	ErrUnsafePath    = safearchive.ErrUnsafePath
)

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

var (
	bindingIDRe = regexp.MustCompile(`^drv_[a-z0-9]{8,32}$`)
	snapshotRe  = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{6,16}$`)
	folderIDRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{10,128}$`)
)

// ValidBindingID, ValidSnapshot and ValidFolderID check identifiers before any of them reaches a path or a command
// line.
func ValidBindingID(s string) bool { return bindingIDRe.MatchString(s) }
func ValidSnapshot(s string) bool  { return snapshotRe.MatchString(s) }
func ValidFolderID(s string) bool  { return folderIDRe.MatchString(s) }

// NormalizeEmail is an address in the form two addresses are compared in: trimmed, lower case. "" when it is not
// one plain address.
func NormalizeEmail(s string) string {
	s = strings.TrimSpace(s)
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s || !strings.Contains(s, "@") {
		return ""
	}
	return strings.ToLower(a.Address)
}

// SameEmail is whether two addresses are the same mailbox. Two empty addresses are not.
func SameEmail(a, b string) bool {
	na, nb := NormalizeEmail(a), NormalizeEmail(b)
	return na != "" && na == nb
}

// CheckEmail refuses a binding whose Google account is not the target account's.
func CheckEmail(b Binding, targetEmail string) error {
	if NormalizeEmail(targetEmail) == "" {
		return fmt.Errorf("%w: the target account has no known e-mail address; Drive references need the same Google account on both sides", ErrEmailMismatch)
	}
	if !SameEmail(b.Email, targetEmail) {
		return fmt.Errorf("%w: Drive binding %s belongs to %s, the target account is %s", ErrEmailMismatch, b.ID, b.Email, targetEmail)
	}
	return nil
}

// scopedVault keeps the bridge to its own vault keys.
type scopedVault struct{ v vault.Vault }

func (s scopedVault) key(id string) (string, error) {
	if !ValidBindingID(id) {
		return "", invalidf("binding id %q", id)
	}
	return vaultPrefix + id, nil
}
