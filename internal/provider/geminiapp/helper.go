package geminiapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// HelperResult is what one helper command prints: a single JSON object (GeminiDock's ax_helper JSONResult). Only the
// fields Ensemble reads are named; the helper may print more.
type HelperResult struct {
	OK      bool   `json:"ok"`
	Code    int    `json:"code"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`

	// check
	Trusted          *bool    `json:"trusted,omitempty"`
	GeminiRunning    *bool    `json:"gemini_running,omitempty"`
	GeminiInstalled  *bool    `json:"gemini_installed,omitempty"`
	ConnectedFolders []string `json:"connected_folders,omitempty"`
	ActiveUserAlias  string   `json:"active_user_alias,omitempty"`

	// dispatch / continue-conv / conv-status / stop-conv
	MountDir       string `json:"mount_dir,omitempty"`
	ConvID         string `json:"conv_id,omitempty"`
	DispatchMode   string `json:"dispatch_mode,omitempty"`
	PoolAllBusy    bool   `json:"pool_all_busy,omitempty"`
	ConvFound      *bool  `json:"conv_found,omitempty"`
	InProgress     bool   `json:"in_progress,omitempty"`
	NeedsAttention bool   `json:"needs_attention,omitempty"`
	Continued      bool   `json:"continued,omitempty"`
	Stopped        bool   `json:"stopped,omitempty"`
}

// The helper's exit codes (GeminiDock ax_helper.swift): each is also the JSON result's code.
const (
	exitOK            = 0
	exitBadArgs       = 2
	exitNoAXTrust     = 10
	exitNoGemini      = 11
	exitTaskMode      = 12
	exitFolderOrSlot  = 13
	exitSendFailed    = 14
	helperOutputLimit = 1 << 20
)

// Helper runs one command of the native Gemini.app accessibility helper. Every command answers one HelperResult;
// a command the helper refused (ok false) is still a result, not an error: err is only for a helper that could not
// be run or answered nothing readable.
type Helper interface {
	Run(ctx context.Context, args ...string) (HelperResult, error)
}

// ExecHelper runs the helper program at Path (GeminiDock's compiled gemini-ax-helper, or one speaking its JSON
// protocol). It is started directly, never through a shell, with a small environment.
type ExecHelper struct {
	Path string
	// Env are extra "KEY=value" pairs (GEMINI_APP_RUN_ACCOUNT_CONFIG, GEMINI_APP_RUN_USER_ALIAS); nil adds none.
	Env []string
}

// ErrHelperUnusable says the helper program is missing or unsafe to run (checkHelperFile).
var ErrHelperUnusable = errors.New("geminiapp: helper unusable")

// Run runs the helper with args, bounded by ctx.
func (h ExecHelper) Run(ctx context.Context, args ...string) (HelperResult, error) {
	if err := checkHelperFile(h.Path); err != nil {
		return HelperResult{}, fmt.Errorf("%w: %v", ErrHelperUnusable, err)
	}
	cmd := exec.CommandContext(ctx, h.Path, args...)
	cmd.Env = append(helperBaseEnv(), h.Env...)
	var stdout, stderr limitedBuffer
	stdout.max, stderr.max = helperOutputLimit, 16<<10
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return HelperResult{}, ctx.Err()
	}
	res, perr := parseHelperOutput(stdout.Bytes())
	if perr != nil {
		if runErr != nil {
			return HelperResult{}, fmt.Errorf("geminiapp: helper %s: %v", firstArg(args), runErr)
		}
		return HelperResult{}, fmt.Errorf("geminiapp: helper %s: %v", firstArg(args), perr)
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) && res.Code == 0 {
		res.Code = ee.ExitCode()
	}
	return res, nil
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// parseHelperOutput reads the helper's JSON object: the last line that is one, so a stray log line before it (or a
// self-test's text) does not hide it.
func parseHelperOutput(out []byte) (HelperResult, error) {
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		l := bytes.TrimSpace(lines[i])
		if len(l) == 0 || l[0] != '{' {
			continue
		}
		var r HelperResult
		if err := json.Unmarshal(l, &r); err == nil {
			return r, nil
		}
	}
	// A pretty-printed object over several lines.
	var r HelperResult
	if t := bytes.TrimSpace(out); len(t) > 0 && t[0] == '{' {
		if err := json.Unmarshal(t, &r); err == nil {
			return r, nil
		}
	}
	return HelperResult{}, errors.New("no JSON result")
}

// helperBaseEnv is the few variables the helper needs from Ensemble's environment: never the credential key, the
// hub's token or a proxy.
func helperBaseEnv() []string {
	var env []string
	for _, k := range []string{"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "PATH"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// checkHelperFile refuses a helper that is not an absolute path to a regular, executable file, or that another user
// could have written or replaced (the file or its directory not this user's or root's, or writable by others): the
// helper drives the owner's desktop with their accessibility grant.
func checkHelperFile(path string) error {
	if path == "" || !filepath.IsAbs(path) {
		return errors.New("helper path must be absolute")
	}
	// The file that runs is the link's target: it and its directory are what is checked.
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by others (mode %04o)", path, fi.Mode().Perm())
	}
	if err := checkHelperOwner(path, fi); err != nil {
		return err
	}
	// Its directory too: one others could write in lets them put another program in its place between the check
	// and the run.
	dir := filepath.Dir(path)
	di, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if di.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by others (mode %04o)", dir, di.Mode().Perm())
	}
	return checkHelperOwner(dir, di)
}

// CheckHelper says whether the helper at path may be run (checkHelperFile): nil when it may.
func CheckHelper(path string) error { return checkHelperFile(path) }

// limitedBuffer keeps at most max bytes and drops the rest.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.max - b.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		b.Buffer.Write(p)
	}
	return n, nil
}

// helperText is the reason a refused helper result gives, trimmed for a log line.
func helperText(r HelperResult) string {
	s := strings.TrimSpace(r.Error)
	if s == "" {
		s = strings.TrimSpace(r.Message)
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
