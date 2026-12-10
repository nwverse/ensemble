package core

import (
	"path"
	"strings"
	"unicode"

	"github.com/nwverse/ensemble/internal/provider"
)

// SafeCommandVerdict is the deterministic Go-side classification of whether an in-page pending confirmation card
// may be auto-approved via club_agent_action_approve_safe without interrupting the user on their phone.
//
// Fail-closed design: anything not explicitly proven to be a single, strictly read-only, non-destructive,
// non-network, non-credential-reading command returns Eligible=false with a machine-readable Reason and must go
// through club_agent_action_resolve (Persona Hub confirm_always phone card).
type SafeCommandVerdict struct {
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason"`
	Program  string `json:"program,omitempty"`
}

const (
	maxSafeCommandBytes = 512
	maxSafeCommandArgs  = 24
)

// SafeCommandOptions widens the deterministic whitelist only where the owner explicitly opted in (ActionPolicy). The
// zero value is the strict read-only whitelist.
type SafeCommandOptions struct {
	// DevBuild also accepts local, offline build / test commands (EvaluateDevBuildCommand).
	DevBuild bool
}

// EvaluateSafePendingAction classifies a PendingAction card deterministically in Go (strict read-only whitelist).
func EvaluateSafePendingAction(a *provider.PendingAction) SafeCommandVerdict {
	return EvaluateSafePendingActionWith(a, SafeCommandOptions{})
}

// EvaluateSafePendingActionWith is EvaluateSafePendingAction under the owner's opt-ins.
func EvaluateSafePendingActionWith(a *provider.PendingAction, opt SafeCommandOptions) SafeCommandVerdict {
	if a == nil {
		return SafeCommandVerdict{Eligible: false, Reason: "no_pending_action"}
	}
	if strings.ToLower(strings.TrimSpace(a.Kind)) != provider.ActionKindRunCommand {
		return SafeCommandVerdict{Eligible: false, Reason: "non_command_action"}
	}
	return EvaluateSafeCommandWith(a.Command, opt)
}

// EvaluateSafeCommandWith is EvaluateSafeCommand under the owner's opt-ins: the strict verdict stands whenever it
// allows, or when no opt-in is on (then it is EvaluateSafeCommand's, bit for bit). With DevBuild, a command the strict
// whitelist refuses is given to EvaluateDevBuildCommand; when that refuses too, the strict reason is kept unless the
// dev-build parser recognized the command's shape (then its own, more specific reason).
func EvaluateSafeCommandWith(raw string, opt SafeCommandOptions) SafeCommandVerdict {
	strict := EvaluateSafeCommand(raw)
	if strict.Eligible || !opt.DevBuild {
		return strict
	}
	return EvaluateDevBuildCommand(raw)
}

// EvaluateSafeCommand deterministically determines whether a single shell command is strictly read-only,
// non-destructive, non-exfiltrating, and safe for auto-approval without phone confirmation.
func EvaluateSafeCommand(raw string) SafeCommandVerdict {
	cmd := strings.TrimSpace(raw)
	if cmd == "" {
		return SafeCommandVerdict{Eligible: false, Reason: "empty_command"}
	}
	if len(cmd) > maxSafeCommandBytes {
		return SafeCommandVerdict{Eligible: false, Reason: "command_too_long"}
	}
	for _, r := range cmd {
		if r == '\n' || r == '\r' {
			return SafeCommandVerdict{Eligible: false, Reason: "multiline_command_forbidden"}
		}
		if r == 0 || (r < 0x20 && r != ' ' && r != '\t') || r == 0x7f {
			return SafeCommandVerdict{Eligible: false, Reason: "control_char_forbidden"}
		}
	}
	// Fail-closed ban on shell metacharacters, command chaining, pipes, redirections, subshells, substitutions,
	// comments, escape smuggling, and brace/history expansion anywhere in the command string.
	if idx := strings.IndexAny(cmd, ";|&><`$(){}\\#!"); idx >= 0 {
		return SafeCommandVerdict{Eligible: false, Reason: "shell_metacharacter_forbidden"}
	}
	argv, ok := splitSafeArgv(cmd)
	if !ok || len(argv) == 0 {
		return SafeCommandVerdict{Eligible: false, Reason: "invalid_quoting"}
	}
	return evalSafeArgv(argv)
}

// evalSafeArgv is the strict read-only whitelist on an already split, metacharacter-free command.
func evalSafeArgv(argv []string) SafeCommandVerdict {
	if len(argv) == 0 {
		return SafeCommandVerdict{Eligible: false, Reason: "invalid_quoting"}
	}
	if len(argv) > maxSafeCommandArgs {
		return SafeCommandVerdict{Eligible: false, Reason: "too_many_arguments"}
	}
	prog := argv[0]
	// Reject leading KEY=VALUE env assignments (e.g. LD_PRELOAD=..., GIT_SSH_COMMAND=...) and path-qualified binaries.
	if strings.Contains(prog, "=") {
		return SafeCommandVerdict{Eligible: false, Reason: "env_assignment_forbidden"}
	}
	if strings.ContainsAny(prog, "/~") || !isPlainProgramName(prog) {
		return SafeCommandVerdict{Eligible: false, Reason: "path_qualified_program_forbidden"}
	}
	args := argv[1:]
	for _, arg := range args {
		if isSensitiveArg(arg) {
			return SafeCommandVerdict{Eligible: false, Reason: "sensitive_path_forbidden", Program: prog}
		}
	}

	switch prog {
	case "pwd", "whoami", "uname", "hostname", "uptime", "arch", "nproc", "lsb_release":
		return evalSimpleReadOnlyFlags(prog, args)
	case "id":
		return evalIDCommand(args)
	case "date":
		return evalDateCommand(args)
	case "df", "free":
		return evalSimpleReadOnlyFlags(prog, args)
	case "du":
		return evalDuCommand(args)
	case "which":
		if len(args) == 0 {
			return SafeCommandVerdict{Eligible: false, Reason: "missing_argument", Program: prog}
		}
		for _, a := range args {
			if strings.HasPrefix(a, "-") && a != "-a" {
				return SafeCommandVerdict{Eligible: false, Reason: "unsupported_flag", Program: prog}
			}
		}
		return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: prog}
	case "ls":
		return evalLSCommand(args)
	case "tree":
		return evalTreeCommand(args)
	case "stat", "file", "wc":
		return evalFileInspectCommand(prog, args)
	case "cat", "head", "tail":
		return evalFileReadCommand(prog, args)
	case "grep", "rg":
		return evalSearchCommand(prog, args)
	case "diff":
		return evalDiffCommand(args)
	case "find":
		return evalFindCommand(args)
	case "git":
		return evalGitCommand(args)
	case "go":
		return evalGoCommand(args)
	case "python", "python3", "node", "npm", "pnpm", "yarn", "cargo", "rustc", "gcc", "g++", "clang", "java", "javac", "docker", "kubectl", "helm":
		return evalVersionOnlyCommand(prog, args)
	default:
		return SafeCommandVerdict{Eligible: false, Reason: "program_not_whitelisted", Program: prog}
	}
}

func isPlainProgramName(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, ".") {
		return false
	}
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' || r == '+') {
			return false
		}
	}
	return true
}

// splitSafeArgv tokenizes a command respecting single and double quotes (no backslash escaping, already banned above).
func splitSafeArgv(s string) ([]string, bool) {
	var out []string
	var cur strings.Builder
	inToken := false
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
		case ch == '\'' || ch == '"':
			quote = ch
			inToken = true
		case ch == ' ' || ch == '\t':
			if inToken {
				out = append(out, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(ch)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inToken {
		out = append(out, cur.String())
	}
	return out, true
}

// isSensitiveArg blocks path traversal, home-directory shortcuts, system secret paths, and credential/key files.
func isSensitiveArg(arg string) bool {
	val := strings.TrimSpace(arg)
	if val == "" {
		return false
	}
	// If it's a flag with =value (e.g. --file=/etc/shadow or -C=~/.ssh), inspect the value part too.
	if strings.HasPrefix(val, "-") {
		if _, rhs, ok := strings.Cut(val, "="); ok {
			val = strings.TrimSpace(rhs)
		} else {
			return false
		}
	}
	low := strings.ToLower(val)
	if strings.HasPrefix(low, "~") {
		return true
	}
	for _, prefix := range []string{"/etc/shadow", "/etc/gshadow", "/etc/sudoers", "/etc/master.passwd", "/proc/", "/sys/", "/dev/", "/root/", "/root"} {
		if low == prefix || strings.HasPrefix(low, prefix) {
			return true
		}
	}
	// Normalize slashes and inspect every path segment.
	cleaned := strings.ReplaceAll(low, "\\", "/")
	segs := strings.Split(cleaned, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return true
		}
		switch seg {
		case ".ssh", ".aws", ".gnupg", ".kube", ".docker", ".persona", ".netrc", ".npmrc", ".pypirc",
			".git-credentials", ".pgpass", ".my.cnf", ".vault", ".env",
			"id_rsa", "id_rsa.pub", "id_ed25519", "id_ed25519.pub", "id_ecdsa", "id_dsa",
			"authorized_keys", "known_hosts", "hub.json", "hosts.yml",
			"shadow", "gshadow", "sudoers", "keychain", "credentials", "credentials.json",
			"secrets", "secrets.json", "secrets.yaml", "secrets.yml", "vault.enc", "vault.json", "vault.db":
			return true
		}
		if strings.HasPrefix(seg, ".env.") || strings.HasSuffix(seg, ".env") {
			return true
		}
		for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".kdbx", ".keystore", ".ovpn"} {
			if strings.HasSuffix(seg, ext) {
				return true
			}
		}
	}
	base := path.Base(cleaned)
	if strings.Contains(base, "secret") || strings.Contains(base, "credential") || strings.Contains(base, "token") || strings.Contains(base, "apikey") || strings.Contains(base, "api_key") || strings.Contains(base, "private_key") || strings.Contains(base, "privkey") {
		// Allow obvious Go/JS/TS/Py/Md source filenames only if they aren't hidden dotfiles or JSON/YAML/ENV/TOML/INI/TXT configs.
		switch path.Ext(base) {
		case ".go", ".rs", ".ts", ".tsx", ".js", ".jsx", ".py", ".java", ".c", ".h", ".cpp", ".md":
			if strings.HasPrefix(base, ".") {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func evalSimpleReadOnlyFlags(prog string, args []string) SafeCommandVerdict {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && prog != "df" {
			return SafeCommandVerdict{Eligible: false, Reason: "unexpected_positional_argument", Program: prog}
		}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: prog}
}

func evalIDCommand(args []string) SafeCommandVerdict {
	for _, a := range args {
		switch a {
		case "-u", "-g", "-G", "-n", "-un", "-gn", "-Gn", "-a":
		default:
			return SafeCommandVerdict{Eligible: false, Reason: "unsupported_flag", Program: "id"}
		}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "id"}
}

func evalDateCommand(args []string) SafeCommandVerdict {
	for _, a := range args {
		low := strings.ToLower(a)
		if low == "-s" || strings.HasPrefix(low, "--set") || low == "-f" || strings.HasPrefix(low, "--file") {
			return SafeCommandVerdict{Eligible: false, Reason: "mutating_or_file_flag_forbidden", Program: "date"}
		}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "date"}
}

func evalDuCommand(args []string) SafeCommandVerdict {
	for _, a := range args {
		if strings.HasPrefix(a, "--files0-from") {
			return SafeCommandVerdict{Eligible: false, Reason: "unsupported_flag", Program: "du"}
		}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "du"}
}

func evalLSCommand(args []string) SafeCommandVerdict {
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "ls"}
}

func evalTreeCommand(args []string) SafeCommandVerdict {
	for _, a := range args {
		if a == "-o" || strings.HasPrefix(a, "-o") || strings.HasPrefix(a, "--output") {
			return SafeCommandVerdict{Eligible: false, Reason: "output_flag_forbidden", Program: "tree"}
		}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "tree"}
}

func evalFileInspectCommand(prog string, args []string) SafeCommandVerdict {
	hasTarget := false
	for _, a := range args {
		if a == "-" {
			return SafeCommandVerdict{Eligible: false, Reason: "stdin_forbidden", Program: prog}
		}
		if strings.HasPrefix(a, "-") {
			if a == "-f" || strings.HasPrefix(a, "--files0-from") || strings.HasPrefix(a, "--files-from") || a == "-m" || strings.HasPrefix(a, "--magic-file") {
				return SafeCommandVerdict{Eligible: false, Reason: "unsupported_flag", Program: prog}
			}
			continue
		}
		hasTarget = true
	}
	if !hasTarget {
		return SafeCommandVerdict{Eligible: false, Reason: "missing_target_path", Program: prog}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: prog}
}

func evalFileReadCommand(prog string, args []string) SafeCommandVerdict {
	hasPath := false
	expectValue := false
	for _, a := range args {
		if expectValue {
			expectValue = false
			continue
		}
		if a == "-" {
			return SafeCommandVerdict{Eligible: false, Reason: "stdin_forbidden", Program: prog}
		}
		if strings.HasPrefix(a, "-") {
			if prog == "tail" && (a == "-f" || a == "-F" || strings.HasPrefix(a, "--follow") || strings.HasPrefix(a, "--pid") || strings.ContainsAny(strings.TrimLeft(a, "-"), "fF")) {
				return SafeCommandVerdict{Eligible: false, Reason: "follow_flag_forbidden", Program: prog}
			}
			if (prog == "head" || prog == "tail") && (a == "-n" || a == "-c" || a == "--lines" || a == "--bytes") {
				expectValue = true
			}
			continue
		}
		hasPath = true
	}
	if expectValue || !hasPath {
		return SafeCommandVerdict{Eligible: false, Reason: "missing_target_path", Program: prog}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: prog}
}

func evalSearchCommand(prog string, args []string) SafeCommandVerdict {
	if len(args) == 0 {
		return SafeCommandVerdict{Eligible: false, Reason: "missing_argument", Program: prog}
	}
	for _, a := range args {
		if a == "-" {
			return SafeCommandVerdict{Eligible: false, Reason: "stdin_forbidden", Program: prog}
		}
		if a == "-f" || strings.HasPrefix(a, "--file") ||
			a == "--pre" || strings.HasPrefix(a, "--pre=") || strings.HasPrefix(a, "--pre-glob") ||
			a == "-P" || a == "--pcre2" ||
			strings.HasPrefix(a, "--exclude-from") || strings.HasPrefix(a, "--ignore-file") {
			return SafeCommandVerdict{Eligible: false, Reason: "unsupported_flag", Program: prog}
		}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: prog}
}

func evalDiffCommand(args []string) SafeCommandVerdict {
	targets := 0
	for _, a := range args {
		if a == "-" {
			return SafeCommandVerdict{Eligible: false, Reason: "stdin_forbidden", Program: "diff"}
		}
		if strings.HasPrefix(a, "-") {
			if a == "-X" || strings.HasPrefix(a, "--exclude-from") || strings.HasPrefix(a, "--to-file") || strings.HasPrefix(a, "--from-file") {
				return SafeCommandVerdict{Eligible: false, Reason: "unsupported_flag", Program: "diff"}
			}
			continue
		}
		targets++
	}
	if targets < 2 {
		return SafeCommandVerdict{Eligible: false, Reason: "missing_target_path", Program: "diff"}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "diff"}
}

func evalFindCommand(args []string) SafeCommandVerdict {
	for _, a := range args {
		low := strings.ToLower(a)
		switch {
		case low == "-exec" || low == "-execdir" || low == "-ok" || low == "-okdir" ||
			low == "-delete" || low == "-fls" || low == "-fprint" || low == "-fprint0" || low == "-fprintf":
			return SafeCommandVerdict{Eligible: false, Reason: "dangerous_find_action_forbidden", Program: "find"}
		}
	}
	return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "find"}
}

func evalGitCommand(args []string) SafeCommandVerdict {
	if len(args) == 0 {
		return SafeCommandVerdict{Eligible: false, Reason: "missing_subcommand", Program: "git"}
	}
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		flag := args[i]
		switch {
		case flag == "--version" || flag == "-v":
			if len(args) == 1 {
				return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "git"}
			}
			return SafeCommandVerdict{Eligible: false, Reason: "unexpected_argument", Program: "git"}
		case flag == "--no-pager":
			i++
		case flag == "-C":
			if i+1 >= len(args) {
				return SafeCommandVerdict{Eligible: false, Reason: "missing_argument", Program: "git"}
			}
			i += 2
		default:
			// Forbid -c, --config-env, --exec-path, --git-dir, --work-tree, etc.
			return SafeCommandVerdict{Eligible: false, Reason: "unsafe_git_global_flag", Program: "git"}
		}
	}
	if i >= len(args) {
		return SafeCommandVerdict{Eligible: false, Reason: "missing_subcommand", Program: "git"}
	}
	sub := args[i]
	rest := args[i+1:]
	for _, a := range rest {
		if a == "--ext-diff" || a == "--textconv" || a == "--output" || strings.HasPrefix(a, "--output=") || a == "-o" ||
			a == "--exec" || strings.HasPrefix(a, "--exec=") || strings.HasPrefix(a, "--upload-pack") {
			return SafeCommandVerdict{Eligible: false, Reason: "unsafe_git_flag", Program: "git"}
		}
	}
	switch sub {
	case "status", "log", "diff", "show", "rev-parse", "describe", "shortlog", "ls-files", "ls-tree", "blame", "version":
		return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "git"}
	case "grep":
		for _, a := range rest {
			if a == "-f" || strings.HasPrefix(a, "--file") {
				return SafeCommandVerdict{Eligible: false, Reason: "unsafe_git_flag", Program: "git"}
			}
		}
		return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "git"}
	case "branch":
		listMode := false
		for _, a := range rest {
			if strings.HasPrefix(a, "-") {
				switch {
				case a == "-a" || a == "--all" || a == "-r" || a == "--remotes" || a == "-v" || a == "-vv" ||
					a == "--show-current" || a == "--merged" || a == "--no-merged" || a == "--contains" || a == "--no-contains" ||
					strings.HasPrefix(a, "--sort=") || strings.HasPrefix(a, "--format="):
				case a == "--list" || a == "-l":
					listMode = true
				default:
					return SafeCommandVerdict{Eligible: false, Reason: "mutating_git_branch_flag", Program: "git"}
				}
			} else if !listMode {
				// Positional arg without --list creates a new branch!
				return SafeCommandVerdict{Eligible: false, Reason: "mutating_git_branch_arg", Program: "git"}
			}
		}
		return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "git"}
	case "remote":
		if len(rest) == 0 || (len(rest) == 1 && (rest[0] == "-v" || rest[0] == "--verbose")) {
			return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "git"}
		}
		return SafeCommandVerdict{Eligible: false, Reason: "mutating_or_network_git_remote", Program: "git"}
	case "tag":
		if len(rest) == 0 {
			return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "git"}
		}
		if (rest[0] == "-l" || rest[0] == "--list") && len(rest) <= 2 {
			return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "git"}
		}
		return SafeCommandVerdict{Eligible: false, Reason: "mutating_git_tag", Program: "git"}
	default:
		return SafeCommandVerdict{Eligible: false, Reason: "git_subcommand_not_whitelisted", Program: "git"}
	}
}

func evalGoCommand(args []string) SafeCommandVerdict {
	if len(args) == 0 {
		return SafeCommandVerdict{Eligible: false, Reason: "missing_subcommand", Program: "go"}
	}
	switch args[0] {
	case "version":
		if len(args) == 1 {
			return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "go"}
		}
		return SafeCommandVerdict{Eligible: false, Reason: "unexpected_argument", Program: "go"}
	case "env":
		for _, a := range args[1:] {
			if a == "-w" || a == "-u" || strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
				return SafeCommandVerdict{Eligible: false, Reason: "mutating_go_env_forbidden", Program: "go"}
			}
		}
		return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "go"}
	case "list":
		for _, a := range args[1:] {
			if strings.HasPrefix(a, "-toolexec") || strings.HasPrefix(a, "-overlay") || strings.HasPrefix(a, "-modfile") {
				return SafeCommandVerdict{Eligible: false, Reason: "unsafe_go_list_flag", Program: "go"}
			}
		}
		return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: "go"}
	default:
		return SafeCommandVerdict{Eligible: false, Reason: "go_subcommand_not_whitelisted", Program: "go"}
	}
}

func evalVersionOnlyCommand(prog string, args []string) SafeCommandVerdict {
	if len(args) == 1 {
		switch args[0] {
		case "--version", "-V", "-v", "-version", "version":
			return SafeCommandVerdict{Eligible: true, Reason: "read_only_whitelisted_command", Program: prog}
		}
	}
	return SafeCommandVerdict{Eligible: false, Reason: "only_version_check_whitelisted", Program: prog}
}
