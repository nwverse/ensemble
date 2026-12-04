// Package plugin runs out-of-process agent plugins and offers each one to the core as a provider.Provider.
//
// A plugin is a separate program found through its plugin.json (pluginsdk.Manifest). Ensemble starts it with a
// minimal environment, speaks the pluginsdk protocol with it (JSON-RPC 2.0, one JSON object per line over the
// program's stdin and stdout), and wraps it in an Adapter. The Adapter is the only thing the core sees: it is an
// ordinary provider that offers exactly the capabilities the plugin declared (and Ensemble allows a plugin to have),
// whose every answer is checked and bounded before the core reads it, and whose failures keep the core's send
// semantics: only a refusal the plugin states explicitly is a refusal, anything else leaves a send unconfirmed.
//
// docs/plugins.md describes the protocol, the lifecycle and the security boundary.
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

// manifestFile is the name of a plugin's manifest in its directory.
const manifestFile = "plugin.json"

// maxManifestBytes bounds how much of a manifest is read: a manifest is a few lines, and a huge file in a plugin
// directory is a mistake rather than a plugin.
const maxManifestBytes = 1 << 20

// Defaults for Options.
const (
	defaultStartTimeout = 15 * time.Second
	defaultCallTimeout  = 2 * time.Minute
)

// Options configure starting plugins.
type Options struct {
	// HostVersion is Ensemble's version, sent in initialize.
	HostVersion string
	// Log receives the host's own messages about the plugin, the plugin's "log" notifications and its stderr. nil:
	// slog.Default().
	Log *slog.Logger
	// Env are extra "KEY=value" pairs given to every plugin (e.g. the egress proxy), on top of the allowlist.
	Env []string
	// StartTimeout bounds the handshake. 0: 15s.
	StartTimeout time.Duration
	// CallTimeout bounds a call whose ctx has no deadline. 0: 2m.
	CallTimeout time.Duration
	// Protect are paths no plugin may ever reach: Ensemble's data directory, the directory of its credential key,
	// the Persona directory (~/.persona). A plugin whose directory is one of them or holds one (or is the root or
	// the user's home directory) is refused, confined or not, since a plugin has every right in its own directory;
	// a confined plugin cannot reach them in any other way either (SandboxLandlock).
	Protect []string
	// RequireSandbox refuses to start a plugin this system cannot confine (SandboxNone). By default such a plugin
	// runs unconfined, with a warning.
	RequireSandbox bool
}

func (o Options) normalized() Options {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.StartTimeout <= 0 {
		o.StartTimeout = defaultStartTimeout
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = defaultCallTimeout
	}
	return o
}

// Spec is one plugin found on disk.
type Spec struct {
	// Path is the plugin.json.
	Path string
	// Dir is its directory, which is also the program's working directory.
	Dir      string
	Manifest pluginsdk.Manifest
}

// Discover finds plugins: each path is a plugin.json, a directory holding one, or a directory whose subdirectories
// hold one each. A missing path is not an error; a malformed manifest is (and is skipped). Disabled ones are left
// out. A manifest reached through two paths is returned once.
func Discover(paths ...string) ([]Spec, []error) {
	var (
		specs []Spec
		errs  []error
		seen  = map[string]bool{}
	)
	add := func(path string) {
		abs, err := filepath.Abs(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin: %s: %w", path, err))
			return
		}
		if seen[abs] {
			return
		}
		seen[abs] = true
		spec, err := load(abs)
		if err != nil {
			errs = append(errs, err)
			return
		}
		if !spec.Manifest.Disabled {
			specs = append(specs, spec)
		}
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin: %s: %w", p, err))
			continue
		}
		if !fi.IsDir() {
			add(p)
			continue
		}
		if isFile(filepath.Join(p, manifestFile)) {
			add(filepath.Join(p, manifestFile))
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin: %s: %w", p, err))
			continue
		}
		// os.ReadDir sorts by name, so plugins are found (and registered) in a stable order.
		for _, e := range entries {
			if mf := filepath.Join(p, e.Name(), manifestFile); isFile(mf) {
				add(mf)
			}
		}
	}
	return specs, errs
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// load reads and checks the manifest at path (absolute). A disabled manifest is returned without being checked
// further: it is left out anyway, and a half-written plugin the owner switched off should not be reported as broken.
func load(path string) (Spec, error) {
	f, err := os.Open(path)
	if err != nil {
		return Spec{}, fmt.Errorf("plugin: %s: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		return Spec{}, fmt.Errorf("plugin: %s: %w", path, err)
	}
	if len(data) > maxManifestBytes {
		return Spec{}, fmt.Errorf("plugin: %s: the manifest is larger than %d bytes", path, maxManifestBytes)
	}
	var m pluginsdk.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Spec{}, fmt.Errorf("plugin: %s: malformed manifest: %w", path, err)
	}
	spec := Spec{Path: path, Dir: filepath.Dir(path), Manifest: m}
	if m.Disabled {
		return spec, nil
	}
	if err := validate(spec); err != nil {
		return Spec{}, err
	}
	return spec, nil
}

// validate checks what Start needs from a spec. Whether the name is free (not a built-in provider's, not taken) is
// the registry's decision (provider.Registry.Add), made when the plugin is registered.
func validate(spec Spec) error {
	m := spec.Manifest
	if m.Protocol != pluginsdk.ProtocolName {
		return fmt.Errorf("plugin: %s: protocol is %q, not %q", spec.Path, clipBytes(m.Protocol, 64), pluginsdk.ProtocolName)
	}
	if !provider.ValidName(m.Name) {
		return fmt.Errorf("plugin: %s: %q is not a valid provider name", spec.Path, clipBytes(m.Name, 64))
	}
	if m.Command == "" {
		return fmt.Errorf("plugin: %s: no command", spec.Path)
	}
	if spec.Dir == "" && !filepath.IsAbs(m.Command) {
		return fmt.Errorf("plugin: %s: a relative command needs the plugin's directory", spec.Path)
	}
	return nil
}

// command is the program's path: a relative command is relative to the plugin's directory, never looked up in PATH,
// so that what runs is what the owner put next to the manifest.
func (s Spec) command() string {
	if filepath.IsAbs(s.Manifest.Command) {
		return s.Manifest.Command
	}
	return filepath.Join(s.Dir, s.Manifest.Command)
}

// Register starts every spec (concurrently) and adds each to reg with reg.Add, in the order of specs. A plugin that
// fails to start or whose name is refused (a built-in provider's, or one registered already) is left out, its
// program stopped, and its error returned.
func Register(ctx context.Context, reg *provider.Registry, specs []Spec, opts Options) []error {
	type started struct {
		a   *Adapter
		err error
	}
	results := make([]started, len(specs))
	var wg sync.WaitGroup
	for i, spec := range specs {
		wg.Go(func() {
			a, err := Start(ctx, spec, opts)
			results[i] = started{a, err}
		})
	}
	wg.Wait()
	var errs []error
	for i, r := range results {
		if r.err != nil {
			errs = append(errs, r.err)
			continue
		}
		if err := reg.Add(r.a); err != nil {
			_ = r.a.Close()
			errs = append(errs, fmt.Errorf("plugin: %s: %w", specs[i].Path, err))
		}
	}
	return errs
}
