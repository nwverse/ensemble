package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// How a plugin's program is confined, as provider.Descriptor.Sandbox reports it.
const (
	// SandboxLandlock: the program runs under a Linux Landlock domain. It can read and run the system's software, read
	// a few files of its own process and of the machine (CPU, memory, cgroup), use /dev/null and the random devices,
	// and do anything in its own plugin directory; nothing else on the file system, so never Ensemble's data
	// directory, its credential key or the Persona directory. It cannot signal or reach (through abstract unix
	// sockets) a process outside its domain. Its network is not restricted.
	SandboxLandlock = "landlock"
	// SandboxNone: this system cannot confine the program (not Linux, a kernel without Landlock, or Landlock refused
	// to Ensemble), so it runs with the file access of Ensemble itself.
	SandboxNone = "none"
)

// envSandbox carries the launcher's instructions (a sandboxLaunch, as JSON) from the host to the launcher: Ensemble's
// own program started again, which confines itself and then executes the plugin's program (sandbox_linux.go). It is
// removed from the environment before the plugin's program runs.
const envSandbox = "ENSEMBLE_PLUGIN_SANDBOX"

// launcherExitCode is the launcher's exit status when it could not confine itself or run the program: it never runs
// the program unconfined instead.
const launcherExitCode = 126

// The private directories a plugin gets, in its plugin directory: its HOME and its TMPDIR.
const (
	privateHome = ".home"
	privateTmp  = ".tmp"
)

// sandboxLaunch is what the launcher is told to do.
type sandboxLaunch struct {
	// Command is the absolute path of the program to execute once confined, and Args its whole argv (Args[0] the
	// program's name).
	Command string       `json:"command"`
	Args    []string     `json:"args"`
	Rules   sandboxRules `json:"rules"`
}

// sandboxRules are the paths the confined program may reach, by the rights it has on each. Each is absolute and
// exists when the host writes it; the launcher refuses to run the program if one cannot be opened. A rule covers the
// file, or the directory and everything beneath it; a rule on a file that is not a directory keeps only the rights
// that apply to a file.
type sandboxRules struct {
	// Exec may be read, listed and executed: the system's software.
	Exec []string `json:"exec,omitempty"`
	// Read may be read and listed.
	Read []string `json:"read,omitempty"`
	// ReadWrite may be read and written (devices: /dev/null, the random devices).
	ReadWrite []string `json:"read_write,omitempty"`
	// Full has every right: the plugin's own directory.
	Full []string `json:"full,omitempty"`
	// OwnProc gives read access to /proc/<pid> of the launcher, which is the program's own process (exec keeps the
	// pid): never /proc as a whole, where the host's environment (/proc/<host pid>/environ) could be read.
	OwnProc bool `json:"own_proc,omitempty"`
}

// The paths of sandboxRules.Exec, Read and ReadWrite, those of them that exist being granted.
var (
	sandboxSystemDirs = []string{"/usr", "/lib", "/lib32", "/lib64", "/bin", "/sbin", "/etc", "/opt", "/nix", "/snap"}
	sandboxReadPaths  = []string{"/proc/cpuinfo", "/proc/meminfo", "/proc/stat", "/sys/fs/cgroup",
		"/sys/devices/system/cpu", "/sys/kernel/mm/transparent_hugepage"}
	sandboxDevices = []string{"/dev/null", "/dev/zero", "/dev/random", "/dev/urandom"}
)

// sandboxAvailable says whether this system can confine a plugin's program: Landlock (sandbox_linux.go). It is
// asked once; a variable so that tests can pretend it cannot.
var sandboxAvailable = sync.OnceValue(landlockAvailable)

// sandboxKind is how a started plugin's program is confined on this system (SandboxLandlock or SandboxNone).
func sandboxKind() string {
	if sandboxAvailable() {
		return SandboxLandlock
	}
	return SandboxNone
}

// unconfinedWarned are the plugins (by manifest path) already warned about running unconfined, so that a restarted
// program does not warn again.
var unconfinedWarned sync.Map

// testSandboxRules, when set (tests only), may add to the rules of every program the host starts confined.
var testSandboxRules func(env []string, rules *sandboxRules)

// launchPlan is how the host starts a plugin's program: which program, with which argv and environment.
type launchPlan struct {
	path string
	args []string // the whole argv
	env  []string
}

// planLaunch checks that spec's directory may be given to a plugin, prepares its private HOME and TMPDIR, and
// decides how its program is started: through the launcher, which confines it first, or directly when this system
// cannot confine it (refused with opts.RequireSandbox).
func planLaunch(spec Spec, opts Options, log *slog.Logger) (launchPlan, error) {
	name := spec.Manifest.Name
	dir, err := realPath(spec.Dir)
	if err != nil {
		return launchPlan{}, fmt.Errorf("plugin %s: its directory: %w", name, err)
	}
	protected := protectedPaths(opts.Protect)
	if err := checkPluginDir(dir, protected); err != nil {
		return launchPlan{}, fmt.Errorf("plugin %s: %w", name, err)
	}
	command, err := filepath.Abs(spec.command())
	if err != nil {
		return launchPlan{}, fmt.Errorf("plugin %s: %w", name, err)
	}
	home, tmp := filepath.Join(dir, privateHome), filepath.Join(dir, privateTmp)
	for _, d := range []string{home, tmp} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return launchPlan{}, fmt.Errorf("plugin %s: %w", name, err)
		}
	}
	env := pluginEnv(home, tmp, opts.Env)
	argv := append([]string{command}, spec.Manifest.Args...)

	if !sandboxAvailable() {
		if opts.RequireSandbox {
			return launchPlan{}, fmt.Errorf("plugin %s: this system cannot confine a plugin (no Landlock), and confinement is required", name)
		}
		if _, warned := unconfinedWarned.LoadOrStore(spec.Path, true); !warned {
			log.Warn("plugin runs without OS confinement: it has the extension's own file access")
		}
		return launchPlan{path: command, args: argv, env: env}, nil
	}

	// From here on the program is confined or not run at all.
	exe, err := os.Executable()
	if err != nil {
		return launchPlan{}, fmt.Errorf("plugin %s: finding Ensemble's own program to confine the plugin with: %w", name, err)
	}
	rules, err := sandboxRulesFor(dir, command, env, protected)
	if err != nil {
		return launchPlan{}, fmt.Errorf("plugin %s: %w", name, err)
	}
	if testSandboxRules != nil {
		testSandboxRules(env, &rules)
	}
	b, err := json.Marshal(sandboxLaunch{Command: command, Args: argv, Rules: rules})
	if err != nil {
		return launchPlan{}, fmt.Errorf("plugin %s: %w", name, err)
	}
	return launchPlan{path: exe, args: []string{exe}, env: append(env, envSandbox+"="+string(b))}, nil
}

// realPath is path made absolute with its symbolic links resolved.
func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// protectedPaths are the paths of Options.Protect in every form they may be compared in: absolute, and with their
// symbolic links resolved when they exist.
func protectedPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		out = append(out, abs)
		if r, err := filepath.EvalSymlinks(abs); err == nil && r != abs {
			out = append(out, r)
		}
	}
	return out
}

// within says whether path is base or beneath it (both clean and absolute).
func within(path, base string) bool {
	if path == base || base == "/" {
		return true
	}
	return strings.HasPrefix(path, base+string(filepath.Separator))
}

// checkPluginDir refuses a plugin directory (resolved) from which the program could reach what it must not: the
// root, the user's home directory, or a directory that is or holds a protected path. A plugin has every right in its
// own directory, confined or not.
func checkPluginDir(dir string, protected []string) error {
	if dir == "/" {
		return errors.New("its directory is the root directory; a plugin needs a directory of its own")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, h := range protectedPaths([]string{home}) {
			if dir == h {
				return fmt.Errorf("its directory is the home directory %s; a plugin needs a directory of its own", dir)
			}
		}
	}
	for _, p := range protected {
		if within(p, dir) {
			return fmt.Errorf("its directory %s is or contains %s, which no plugin may reach; move the plugin to a directory of its own", dir, p)
		}
	}
	return nil
}

// sandboxRulesFor are the rules of a plugin confined to dir (resolved) running command, with environment env: the
// system's software, a few files of the machine, the devices, dir itself, the program, and the certificates
// SSL_CERT_FILE and SSL_CERT_DIR name. A system directory that holds a protected path is granted without the branch
// that leads to it (sandboxSplit). A program outside dir within a protected path is refused; such a certificate
// path is left out.
func sandboxRulesFor(dir, command string, env []string, protected []string) (sandboxRules, error) {
	r := sandboxRules{Full: []string{dir}, OwnProc: true}
	r.Exec = sandboxSplit(existing(sandboxSystemDirs), protected)
	r.Read = sandboxSplit(existing(sandboxReadPaths), protected)
	r.ReadWrite = existing(sandboxDevices)

	prog, err := realPath(command)
	if err != nil {
		return sandboxRules{}, fmt.Errorf("its program: %w", err)
	}
	if !within(prog, dir) {
		if overlapsAny(prog, protected) {
			return sandboxRules{}, fmt.Errorf("its program %s is within a path no plugin may reach", prog)
		}
		// A program outside the plugin's directory (an absolute command, or a link to one): that one file may be
		// read and executed, nothing around it.
		r.Exec = append(r.Exec, prog)
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if (k != "SSL_CERT_FILE" && k != "SSL_CERT_DIR") || v == "" {
			continue
		}
		for _, p := range filepath.SplitList(v) {
			if rp, err := realPath(p); err == nil && !overlapsAny(rp, protected) {
				r.Read = append(r.Read, rp)
			}
		}
	}
	return r, nil
}

// existing are the paths that exist, each with its symbolic links resolved (a rule applies to what a path resolves
// to), without duplicates.
func existing(paths []string) []string {
	var out []string
	for _, p := range paths {
		if rp, err := filepath.EvalSymlinks(p); err == nil && !slices.Contains(out, rp) {
			out = append(out, rp)
		}
	}
	return out
}

// overlapsAny says whether path is within a protected path or holds one.
func overlapsAny(path string, protected []string) bool {
	for _, p := range protected {
		if within(path, p) || within(p, path) {
			return true
		}
	}
	return false
}

// sandboxSplit is roots without what is protected: a root within a protected path is left out, and a root that holds
// one is replaced by its entries, recursively, except the one leading to it (Landlock can grant a directory but not
// grant it minus a part). An entry that is a symbolic link is left out: a rule follows the link, and whatever it
// points to is reachable through that target's own rule, if any.
func sandboxSplit(roots, protected []string) []string {
	var out []string
	var add func(path string)
	add = func(path string) {
		holds := false
		for _, p := range protected {
			if within(path, p) {
				return
			}
			if within(p, path) {
				holds = true
			}
		}
		if !holds {
			out = append(out, path)
			return
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.Type()&fs.ModeSymlink != 0 {
				continue
			}
			add(filepath.Join(path, e.Name()))
		}
	}
	for _, r := range roots {
		add(r)
	}
	return out
}
