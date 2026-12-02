package drive

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/vault"
)

// maxSnapshots is how many snapshots the bridge remembers (for drive_refs and pull-outs).
const maxSnapshots = 100

// Bridge is the Drive bridge of one space.
type Bridge struct {
	settings Settings
	vault    scopedVault
	runner   Runner
	// OutRoot is where pulled files land: <OutRoot>/<binding>/<snapshot>/<time>/. It must not be in a Git work tree.
	OutRoot string
	// Now is the clock (tests set it).
	Now func() time.Time

	locks *keyedLocks
	mu    sync.Mutex // the settings' read-modify-write
}

// New is a bridge over a space's settings and vault, reaching Drive through r.
func New(s Settings, v vault.Vault, r Runner, outRoot string) *Bridge {
	return &Bridge{settings: s, vault: scopedVault{v}, runner: r, OutRoot: outRoot, Now: time.Now, locks: newKeyedLocks()}
}

func (b *Bridge) readJSON(ctx context.Context, key string, v any) error {
	raw, ok, err := b.settings.Setting(ctx, key)
	if err != nil || !ok || raw == "" {
		return err
	}
	return json.Unmarshal([]byte(raw), v)
}

func (b *Bridge) writeJSON(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.settings.PutSetting(ctx, key, string(raw))
}

// Bindings are the space's Drive bindings, oldest first.
func (b *Bridge) Bindings(ctx context.Context) ([]Binding, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Binding
	err := b.readJSON(ctx, settingBindings, &out)
	return out, err
}

// Binding is one binding.
func (b *Bridge) Binding(ctx context.Context, id string) (Binding, error) {
	if !ValidBindingID(id) {
		return Binding{}, invalidf("binding_id %q", id)
	}
	all, err := b.Bindings(ctx)
	if err != nil {
		return Binding{}, err
	}
	for _, x := range all {
		if x.ID == id {
			return x, nil
		}
	}
	return Binding{}, fmt.Errorf("%w: no Drive binding %s", ErrNotFound, id)
}

// BindInput is a new binding: a Google Drive folder, the user's own OAuth client and a token for it.
type BindInput struct {
	Name         string
	Email        string // expected; the account Drive reports must be this one when given
	RootFolderID string
	Scope        string // drive (default) or drive.file
	ClientID     string
	ClientSecret string
	Token        string // rclone's token JSON
}

// CheckBindInput refuses a binding the bridge would not run: no own OAuth client (rclone's shared one answers 403
// under load), no token, a folder id that is not one.
func CheckBindInput(in *BindInput) error {
	in.ClientID, in.ClientSecret = strings.TrimSpace(in.ClientID), strings.TrimSpace(in.ClientSecret)
	in.RootFolderID, in.Scope = strings.TrimSpace(in.RootFolderID), strings.TrimSpace(in.Scope)
	if in.ClientID == "" || in.ClientSecret == "" {
		return invalidf("a Drive binding needs your own OAuth client (client_id and client_secret); rclone's shared client is refused")
	}
	if in.ClientID == RcloneDefaultClientID {
		return invalidf("rclone's shared OAuth client is refused (it answers 403 under load); create your own in Google Cloud Console")
	}
	if !ValidFolderID(in.RootFolderID) {
		return invalidf("root_folder_id must be a Drive folder id (the part after /folders/ in its address)")
	}
	switch in.Scope {
	case "":
		in.Scope = "drive"
	case "drive", "drive.file":
	default:
		return invalidf("scope must be drive or drive.file")
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal([]byte(in.Token), &tok); err != nil || (tok.AccessToken == "" && tok.RefreshToken == "") {
		return invalidf("token must be rclone's token JSON (run rclone config with your own client first)")
	}
	if in.Email != "" && NormalizeEmail(in.Email) == "" {
		return invalidf("email %q is not an e-mail address", in.Email)
	}
	return nil
}

// BindFromRcloneConfig is BindInput from a remote of an existing rclone config file's text: it must be a drive
// remote with its own OAuth client and a token. rootFolderID "" takes the remote's own root_folder_id.
func BindFromRcloneConfig(text, remoteName, rootFolderID, email, name string) (BindInput, error) {
	sec, ok := ParseConfigSection(text, remoteName)
	if !ok {
		return BindInput{}, invalidf("no remote [%s] in the rclone config", remoteName)
	}
	if sec["type"] != "drive" {
		return BindInput{}, invalidf("remote [%s] is not a Google Drive remote", remoteName)
	}
	if rootFolderID == "" {
		rootFolderID = sec["root_folder_id"]
	}
	in := BindInput{Name: name, Email: email, RootFolderID: rootFolderID, Scope: sec["scope"],
		ClientID: sec["client_id"], ClientSecret: sec["client_secret"], Token: sec["token"]}
	if in.Name == "" {
		in.Name = remoteName
	}
	return in, CheckBindInput(&in)
}

// Bind checks a binding against Drive (the account it belongs to, the folder readable) and keeps it: the metadata in
// the settings, the OAuth material sealed in the vault.
func (b *Bridge) Bind(ctx context.Context, in BindInput) (Binding, error) {
	if err := CheckBindInput(&in); err != nil {
		return Binding{}, err
	}
	rnd := make([]byte, 6)
	_, _ = rand.Read(rnd)
	bd := Binding{ID: "drv_" + hex.EncodeToString(rnd), Name: strings.TrimSpace(in.Name), RootFolderID: in.RootFolderID,
		Scope: in.Scope, CreatedAt: b.Now().UTC()}
	sec := Secret{ClientID: in.ClientID, ClientSecret: in.ClientSecret, Token: in.Token}
	key, _ := b.vault.key(bd.ID)
	raw, _ := json.Marshal(sec)
	if err := b.vault.v.Put(ctx, key, string(raw)); err != nil {
		return Binding{}, err
	}
	fail := func(err error) (Binding, error) {
		_ = b.vault.v.Delete(context.WithoutCancel(ctx), key)
		return Binding{}, err
	}
	var email string
	err := b.run(ctx, bd, func(cfg string) error {
		out, err := b.runner.Run(ctx, cfg, "config", "userinfo", "--json", remoteName+":")
		if err != nil {
			return err
		}
		var info struct {
			Email string `json:"email"`
		}
		if err := json.Unmarshal(out, &info); err != nil || NormalizeEmail(info.Email) == "" {
			return errors.New("rclone did not report the Drive account's e-mail address")
		}
		email = NormalizeEmail(info.Email)
		_, err = b.runner.Run(ctx, cfg, "lsjson", "--max-depth", "1", remoteName+":")
		return err
	})
	if err != nil {
		return fail(err)
	}
	if in.Email != "" && !SameEmail(in.Email, email) {
		return fail(fmt.Errorf("%w: the token belongs to %s, not %s", ErrEmailMismatch, email, in.Email))
	}
	bd.Email = email
	b.mu.Lock()
	defer b.mu.Unlock()
	var all []Binding
	if err := b.readJSON(ctx, settingBindings, &all); err != nil {
		return fail(err)
	}
	all = append(all, bd)
	if err := b.writeJSON(ctx, settingBindings, all); err != nil {
		return fail(err)
	}
	return bd, nil
}

// Unbind forgets a binding and its OAuth material. Files on Drive stay.
func (b *Bridge) Unbind(ctx context.Context, id string) error {
	if _, err := b.Binding(ctx, id); err != nil {
		return err
	}
	unlock, err := b.locks.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	var all []Binding
	if err := b.readJSON(ctx, settingBindings, &all); err != nil {
		return err
	}
	all = slices.DeleteFunc(all, func(x Binding) bool { return x.ID == id })
	if err := b.writeJSON(ctx, settingBindings, all); err != nil {
		return err
	}
	key, _ := b.vault.key(id)
	return b.vault.v.Delete(ctx, key)
}

// run runs fn with a temporary rclone config of the binding, one run of a binding at a time: the secret is read,
// written to a 0600 file, and, once fn is done, a token rclone refreshed is sealed back and the file removed.
func (b *Bridge) run(ctx context.Context, bd Binding, fn func(configPath string) error) error {
	unlock, err := b.locks.lock(ctx, bd.ID)
	if err != nil {
		return err
	}
	defer unlock()
	key, err := b.vault.key(bd.ID)
	if err != nil {
		return err
	}
	raw, ok, err := b.vault.v.Get(ctx, key)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: the OAuth material of %s is gone; bind it again", ErrNotFound, bd.ID)
	}
	var sec Secret
	if err := json.Unmarshal([]byte(raw), &sec); err != nil {
		return fmt.Errorf("the OAuth material of %s is damaged; bind it again", bd.ID)
	}
	cfg, cleanup, err := tempConfig(bd, sec)
	if err != nil {
		return err
	}
	defer cleanup()
	runErr := fn(cfg)
	// rclone writes a refreshed token back into the config: keep it, even when the run itself failed.
	if text, err := os.ReadFile(cfg); err == nil {
		if s, ok := ParseConfigSection(string(text), remoteName); ok {
			if tok := s["token"]; tok != "" && tok != sec.Token && json.Valid([]byte(tok)) {
				sec.Token = tok
				fresh, _ := json.Marshal(sec)
				if err := b.vault.v.Put(context.WithoutCancel(ctx), key, string(fresh)); err != nil && runErr == nil {
					runErr = err
				}
			}
		}
	}
	return runErr
}

// RemoteEntry is one file or folder on Drive, as rclone lsjson answers.
type RemoteEntry struct {
	Path     string    `json:"Path"`
	Name     string    `json:"Name"`
	Size     int64     `json:"Size"`
	MimeType string    `json:"MimeType,omitempty"`
	ModTime  time.Time `json:"ModTime"`
	IsDir    bool      `json:"IsDir"`
}

func (b *Bridge) lsjson(ctx context.Context, bd Binding, rel string, recursive bool) ([]RemoteEntry, error) {
	target, err := remote(rel)
	if err != nil {
		return nil, err
	}
	var out []RemoteEntry
	err = b.run(ctx, bd, func(cfg string) error {
		args := []string{"lsjson", target}
		if recursive {
			args = append(args, "-R", "--files-only")
		} else {
			args = append(args, "--max-depth", "1")
		}
		raw, err := b.runner.Run(ctx, cfg, args...)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &out)
	})
	return out, err
}

// List is what is in a folder of the binding (rel "" is the bridge's own folder), one level. Read only.
func (b *Bridge) List(ctx context.Context, id, rel string) (Binding, []RemoteEntry, error) {
	bd, err := b.Binding(ctx, id)
	if err != nil {
		return Binding{}, nil, err
	}
	if rel == "" {
		rel = BridgeDir
	}
	if _, err := SafeRel(rel); err != nil {
		return Binding{}, nil, err
	}
	out, err := b.lsjson(ctx, bd, rel, false)
	return bd, out, err
}

// PlanIn is the dry run of sending sourceDir to a binding for the account targetEmail.
func (b *Bridge) PlanIn(ctx context.Context, id, sourceDir, targetEmail string) (Binding, Plan, error) {
	bd, err := b.Binding(ctx, id)
	if err != nil {
		return Binding{}, Plan{}, err
	}
	if err := CheckEmail(bd, targetEmail); err != nil {
		return Binding{}, Plan{}, err
	}
	p, err := Scan(sourceDir)
	return bd, p, err
}

// SyncIn sends sourceDir as a new immutable snapshot: it scans again (the files may have changed since the card),
// packs the bundle and its manifest in a private temporary directory, and copies both to in/<snapshot>/.
func (b *Bridge) SyncIn(ctx context.Context, id, sourceDir, targetEmail string) (Snapshot, Plan, error) {
	bd, p, err := b.PlanIn(ctx, id, sourceDir, targetEmail)
	if err != nil {
		return Snapshot{}, p, err
	}
	if err := p.Blocked(); err != nil {
		return Snapshot{}, p, err
	}
	now := b.Now()
	snap := Snapshot{ID: NewSnapshotID(now), BindingID: bd.ID, Email: bd.Email, Source: p.Source, Files: p.FileCount,
		Bytes: p.TotalBytes, Excluded: p.Excluded, At: now.UTC()}
	staging, err := os.MkdirTemp("", "ensemble-bundle-")
	if err != nil {
		return Snapshot{}, p, err
	}
	defer os.RemoveAll(staging)
	if err := os.Chmod(staging, 0o700); err != nil {
		return Snapshot{}, p, err
	}
	if err := WriteBundle(p, snap.ID, bd.Email, staging, now); err != nil {
		return Snapshot{}, p, err
	}
	target, err := remote(snap.InPath())
	if err != nil {
		return Snapshot{}, p, err
	}
	err = b.run(ctx, bd, func(cfg string) error {
		_, err := b.runner.Run(ctx, cfg, "copy", staging, target, "--immutable", "--no-update-modtime")
		return err
	})
	if err != nil {
		return Snapshot{}, p, err
	}
	return snap, p, b.remember(ctx, snap)
}

func (b *Bridge) remember(ctx context.Context, s Snapshot) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var all []Snapshot
	if err := b.readJSON(ctx, settingSnapshots, &all); err != nil {
		return err
	}
	all = append(all, s)
	if len(all) > maxSnapshots {
		all = all[len(all)-maxSnapshots:]
	}
	return b.writeJSON(ctx, settingSnapshots, all)
}

// Snapshot is one snapshot this bridge sent.
func (b *Bridge) Snapshot(ctx context.Context, id, snap string) (Snapshot, error) {
	if !ValidBindingID(id) || !ValidSnapshot(snap) {
		return Snapshot{}, invalidf("binding_id or snapshot is malformed")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var all []Snapshot
	if err := b.readJSON(ctx, settingSnapshots, &all); err != nil {
		return Snapshot{}, err
	}
	for _, s := range all {
		if s.ID == snap && s.BindingID == id {
			return s, nil
		}
	}
	return Snapshot{}, fmt.Errorf("%w: no snapshot %s in binding %s", ErrNotFound, snap, id)
}

// PullPlan is the dry run of a pull-out.
type PullPlan struct {
	Files    int            `json:"files"`
	Bytes    int64          `json:"bytes"`
	Excluded map[string]int `json:"excluded"`
	Samples  []string       `json:"files_sample,omitempty"`
}

// Blocked is why the pull may not run, nil when it may.
func (p PullPlan) Blocked() error {
	if p.Files == 0 {
		return fmt.Errorf("%w: the results folder is empty", ErrBlocked)
	}
	if p.Files > MaxPullFiles || p.Bytes > MaxPullBytes {
		return fmt.Errorf("%w: %d files / %d bytes is more than a pull may bring back", ErrBlocked, p.Files, p.Bytes)
	}
	return nil
}

// PlanOut lists a snapshot's results folder.
func (b *Bridge) PlanOut(ctx context.Context, id, snap string) (Binding, Snapshot, PullPlan, error) {
	s, err := b.Snapshot(ctx, id, snap)
	if err != nil {
		return Binding{}, Snapshot{}, PullPlan{}, err
	}
	bd, err := b.Binding(ctx, id)
	if err != nil {
		return Binding{}, Snapshot{}, PullPlan{}, err
	}
	ents, err := b.lsjson(ctx, bd, s.OutPath(), true)
	if err != nil {
		return Binding{}, Snapshot{}, PullPlan{}, err
	}
	pp := PullPlan{Excluded: map[string]int{}}
	for _, e := range ents {
		if e.IsDir {
			continue
		}
		switch {
		case func() bool { _, err := SafeRel(e.Path); return err != nil }():
			pp.Excluded["unsafe_path"]++
		case e.Size > MaxPullFileBytes:
			pp.Excluded[ReasonTooLarge]++
		case e.Size < 0:
			pp.Excluded["google_doc"]++ // native Docs have no size and are not downloaded
		default:
			pp.Files++
			pp.Bytes += e.Size
			if len(pp.Samples) < 10 {
				pp.Samples = append(pp.Samples, e.Path)
			}
		}
	}
	return bd, s, pp, nil
}

// PullResult is where a pull landed and what it found.
type PullResult struct {
	Snapshot string         `json:"snapshot"`
	Dir      string         `json:"dir"`
	Report   SanitizeReport `json:"report"`
}

// CheckOutRoot refuses a pull destination that is relative or in a Git work tree.
func CheckOutRoot(root string) error {
	if root == "" || !filepath.IsAbs(root) {
		return invalidf("the pull-out directory must be an absolute path")
	}
	if InsideGitWorkTree(root) {
		return fmt.Errorf("%w: %s is inside a Git work tree; pulled files never land there", ErrUnsafePath, root)
	}
	return nil
}

// PullOut brings a snapshot's results back into a new quarantine directory <OutRoot>/<binding>/<snapshot>/<time>/:
// downloaded into a .partial directory next to it, sanitized (no links, no exec bits, archives unpacked under the
// Zip Slip rules), and only then renamed into place. Nothing already there is ever overwritten.
func (b *Bridge) PullOut(ctx context.Context, id, snap string) (PullResult, error) {
	if err := CheckOutRoot(b.OutRoot); err != nil {
		return PullResult{}, err
	}
	bd, s, pp, err := b.PlanOut(ctx, id, snap)
	if err != nil {
		return PullResult{}, err
	}
	if err := pp.Blocked(); err != nil {
		return PullResult{}, err
	}
	parent := filepath.Join(b.OutRoot, bd.ID, s.ID)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return PullResult{}, err
	}
	if InsideGitWorkTree(parent) {
		return PullResult{}, fmt.Errorf("%w: %s is inside a Git work tree", ErrUnsafePath, parent)
	}
	final := filepath.Join(parent, b.Now().UTC().Format("20060102-150405.000"))
	partial := final + ".partial"
	if err := os.Mkdir(partial, 0o700); err != nil {
		return PullResult{}, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(partial)
		}
	}()
	src, err := remote(s.OutPath())
	if err != nil {
		return PullResult{}, err
	}
	err = b.run(ctx, bd, func(cfg string) error {
		_, err := b.runner.Run(ctx, cfg, "copy", src, partial, "--max-size", fmt.Sprint(MaxPullFileBytes),
			"--max-transfer", fmt.Sprint(MaxPullBytes), "--drive-skip-gdocs")
		return err
	})
	if err != nil {
		return PullResult{}, err
	}
	rep, err := Sanitize(partial)
	if err != nil {
		return PullResult{}, err
	}
	if err := os.Rename(partial, final); err != nil {
		return PullResult{}, err
	}
	ok = true
	return PullResult{Snapshot: s.ID, Dir: final, Report: rep}, nil
}

// Ref is one drive_refs entry: a snapshot of a binding handed to an agent.
type Ref struct {
	BindingID string `json:"binding_id"`
	Snapshot  string `json:"snapshot"`
}

// RefsText is the block appended to a message that hands snapshots to an agent: where each bundle and manifest is,
// and where it must put its results. Every ref must be a known snapshot of a binding whose Google account is the
// target account's.
func (b *Bridge) RefsText(ctx context.Context, refs []Ref, targetEmail string) (string, error) {
	if len(refs) == 0 {
		return "", nil
	}
	if len(refs) > 5 {
		return "", invalidf("at most 5 drive_refs")
	}
	var w strings.Builder
	w.WriteString("\n\n[Drive 引用 / Drive references — 只读输入，产物请写到指定输出目录]\n")
	for i, r := range refs {
		s, err := b.Snapshot(ctx, r.BindingID, r.Snapshot)
		if err != nil {
			return "", err
		}
		bd, err := b.Binding(ctx, r.BindingID)
		if err != nil {
			return "", err
		}
		if err := CheckEmail(bd, targetEmail); err != nil {
			return "", err
		}
		fmt.Fprintf(&w, "%d. Google Drive (%s) folder %s\n", i+1, bd.Email, bd.FolderURL())
		fmt.Fprintf(&w, "   input:  %s/%s  (manifest: %s/%s; %d files, %d bytes, from %s)\n", s.InPath(), BundleName(s.ID),
			s.InPath(), ManifestName, s.Files, s.Bytes, s.Source)
		fmt.Fprintf(&w, "   output: %s/  (write every result file here; do not modify the input)\n", s.OutPath())
	}
	return w.String(), nil
}
