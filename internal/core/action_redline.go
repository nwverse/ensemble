package core

import (
	"path"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
)

// RedlineVerdict is EvaluateActionAutoConfirmRedline's answer: Pass only when nothing on the card crosses a red line.
type RedlineVerdict struct {
	Pass   bool   `json:"pass"`
	Reason string `json:"reason"`
}

const maxRedlineCommandBytes = 2048

// The auto-confirm red lines: an extension-side filter no control level, follow lease, owner opt-in or hub policy can
// lift. A card that hits any of them never gets a guarded-auto-confirm-v1 credential from club_agent_action_resolve
// and always goes to the owner's phone card:
//
//  1. any card but run_command (confirm_action sign-ins / OAuth / permission grants, choice cards, reply-text choices);
//  2. an empty, overlong, multi-line or control-character command, or any shell construct beyond one leading
//     "cd <dir> &&" (pipes, ;, ||, a second &&, redirections, substitutions, subshells, globbing, ~);
//  3. privilege, destruction, exfiltration, remote publishing or credential probing: sudo/su/doas, rm/dd/mkfs/chmod/
//     kill/launchctl/systemctl/iptables…, curl/wget/ssh/scp/rsync/nc/telnet/ftp…, git push/reset/clean/checkout --…,
//     gh, docker run, kubectl apply/delete, env/printenv/security/keychain…, interpreters running inline code,
//     publish/upload/deploy steps, URLs, sensitive paths (.ssh, .aws, .kube, .gnupg, .env, token, secret, key,
//     persona/manager.json…), and any env assignment outside the dev-build whitelist (LD_*, DYLD_*, PATH,
//     GIT_SSH_COMMAND…).
//
// Passing the red lines is not a verdict that the command is safe: it only allows the hub's guarded auto-confirm
// (which the owner set up for this action) to decide instead of the phone.

// redlinePrograms are refused wherever they appear as the program.
var redlinePrograms = map[string]string{}

func init() {
	for reason, progs := range map[string][]string{
		"privilege_escalation_forbidden": {"sudo", "su", "doas", "pkexec", "runas", "visudo", "passwd", "chpasswd", "useradd",
			"userdel", "usermod", "groupadd", "dscl", "sysadminctl"},
		"destructive_command_forbidden": {"rm", "rmdir", "dd", "mkfs", "diskutil", "fdisk", "parted", "shred", "srm", "wipe",
			"truncate", "chmod", "chown", "chgrp", "chflags", "chattr", "kill", "killall", "pkill", "launchctl", "systemctl",
			"service", "iptables", "ip6tables", "nft", "pfctl", "ufw", "reboot", "shutdown", "halt", "poweroff", "mount",
			"umount", "crontab", "at", "defaults", "csrutil", "spctl", "tccutil", "nvram", "format", "del", "erase"},
		"network_command_forbidden": {"curl", "wget", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "netcat", "socat",
			"telnet", "ftp", "tftp", "lftp", "aria2c", "httpie", "http", "https", "xh", "nmap", "dig", "nslookup", "ping",
			"open", "xdg-open", "osascript", "mail", "sendmail", "gh", "hub", "glab", "aws", "gcloud", "az", "gsutil", "s3cmd"},
		"credential_probe_forbidden": {"env", "printenv", "export", "set", "declare", "security", "keychain", "pass",
			"gpg", "gpg2", "op", "bw", "vault", "ssh-add", "ssh-keygen", "secret-tool", "keyctl", "history"},
		"inline_code_forbidden": {"sh", "bash", "zsh", "fish", "dash", "ksh", "csh", "tcsh", "eval", "exec", "source", ".",
			"xargs", "nohup", "nice", "timeout", "time", "watch", "script", "expect", "busybox", "command", "builtin",
			"alias", "trap", "sudoedit", "perl", "ruby", "php", "lua", "awk", "gawk", "sed", "tee", "install", "ln", "mv",
			"pwsh", "powershell", "Rscript", "julia", "sqlite3", "psql", "mysql", "mongo", "mongosh", "redis-cli"},
		"package_manager_command_forbidden": {"uvx", "pipx", "bunx", "pnpx", "brew", "apt", "apt-get", "dpkg", "yum", "dnf",
			"rpm", "pacman", "apk", "port", "snap", "flatpak", "choco", "winget", "scoop", "sdkmanager", "conda", "mamba",
			"micromamba"},
	} {
		for _, p := range progs {
			redlinePrograms[p] = reason
		}
	}
}

// redlineInlineFlags are interpreter options that run code given on the command line.
var redlineInlineFlags = map[string]map[string]bool{
	"python": {"-c": true}, "python3": {"-c": true}, "node": {"-e": true, "--eval": true, "-p": true, "--print": true, "-r": true, "--require": true},
	"deno": {"eval": true}, "bun": {"-e": true, "--eval": true},
}

// redlineSensitive are substrings no token of an auto-confirmed command may contain (lower-cased).
var redlineSensitive = []string{".ssh", ".aws", ".kube", ".gnupg", ".gpg", ".env", ".netrc", ".npmrc", ".pypirc", ".docker",
	".git-credentials", ".config/gh", ".config/gcloud", ".azure", ".persona", "manager.json", "hub.json", "token", "secret",
	"key", "credential", "password", "passwd", "shadow", "sudoers", "id_rsa", "id_ed25519", "id_ecdsa", ".pem", ".p12", ".pfx",
	".keystore", ".jks", "keychain", "cookie", "session", "/etc/", "/proc/", "/sys/", "/dev/", "/root"}

// redlinePublishWords are steps that ship something somewhere else.
var redlinePublishWords = []string{"push", "publish", "upload", "deploy", "release", "login", "logout", "adduser", "token", "send"}

// EvaluateActionAutoConfirmRedline is the auto-confirm red-line filter (see above) for a card of kind with command.
func EvaluateActionAutoConfirmRedline(kind, command string) RedlineVerdict {
	deny := func(reason string) RedlineVerdict { return RedlineVerdict{Reason: reason} }
	if strings.ToLower(strings.TrimSpace(kind)) != provider.ActionKindRunCommand {
		return deny("non_command_card_requires_owner")
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return deny("empty_command")
	}
	if len(cmd) > maxRedlineCommandBytes {
		return deny("command_too_long")
	}
	for _, r := range cmd {
		if r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029 {
			return deny("multiline_command_forbidden")
		}
		if r == 0 || (r < 0x20 && r != ' ' && r != '\t') || r == 0x7f {
			return deny("control_char_forbidden")
		}
	}
	parts := strings.Split(cmd, "&&")
	if len(parts) > 2 {
		return deny("command_chaining_forbidden")
	}
	for _, p := range parts {
		if strings.ContainsAny(p, ";|&><`$(){}\\#!*?[]~") {
			return deny("shell_metacharacter_forbidden")
		}
	}
	var tokens []string
	body := parts[0]
	if len(parts) == 2 {
		cd, ok := splitSafeArgv(strings.TrimSpace(parts[0]))
		if !ok || len(cd) != 2 || cd[0] != "cd" {
			return deny("only_single_cd_prefix_allowed")
		}
		if reason := devSafeDir(cd[1]); reason != "" {
			return deny(reason)
		}
		tokens = append(tokens, cd[1])
		body = parts[1]
	}
	argv, ok := splitSafeArgv(strings.TrimSpace(body))
	if !ok || len(argv) == 0 {
		return deny("invalid_quoting")
	}
	for len(argv) > 0 {
		name, value, isEnv := strings.Cut(argv[0], "=")
		if !isEnv || strings.HasPrefix(argv[0], "-") || strings.ContainsAny(name, "/.") {
			break
		}
		if reason := devEnvAssign(name, value); reason != "" {
			return deny(reason)
		}
		tokens = append(tokens, value)
		argv = argv[1:]
	}
	if len(argv) == 0 {
		return deny("missing_program")
	}
	tokens = append(tokens, argv...)
	for _, t := range tokens {
		low := strings.ToLower(t)
		if strings.Contains(low, "://") || strings.HasPrefix(low, "git@") || strings.Contains(low, "@") && strings.Contains(low, ":") {
			return deny("url_forbidden")
		}
		if isSensitiveArg(t) {
			return deny("sensitive_path_forbidden")
		}
		for _, s := range redlineSensitive {
			if strings.Contains(low, s) {
				return deny("sensitive_path_forbidden")
			}
		}
	}
	if reason := redlineArgv(argv); reason != "" {
		return deny(reason)
	}
	return RedlineVerdict{Pass: true, Reason: "redline_clear"}
}

// redlineArgv is "" when the program and arguments of one simple command (env prefix already split off) cross no
// program-level red line, else why they do. It is shared by every guarded path (B tier and always-allow).
func redlineArgv(argv []string) string {
	if len(argv) == 0 {
		return "missing_program"
	}
	prog := path.Base(argv[0])
	args := argv[1:]
	if reason, bad := redlinePrograms[prog]; bad {
		return reason
	}
	if strings.HasPrefix(prog, "mkfs") || strings.HasPrefix(prog, "newfs") {
		return "destructive_command_forbidden"
	}
	if reason := redlineInterpreter(prog, args); reason != "" {
		return reason
	}
	if redlineWrappers[prog] {
		// A runner that starts another program (uv run python -c …, poetry run node -e …): judge what it starts too.
		for j, a := range args {
			if strings.HasPrefix(a, "-") {
				continue
			}
			if b := path.Base(a); redlineWrapped[b] || isInterpreter(b) {
				if reason := redlineArgv(args[j:]); reason != "" {
					return reason
				}
			}
		}
	}
	gradle := prog == "gradlew" || prog == "gradle"
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			low := strings.ToLower(a)
			if i := strings.LastIndex(low, ":"); i >= 0 {
				low = low[i+1:] // a gradle :module:task
			}
			for _, w := range redlinePublishWords {
				if low == w || gradle && strings.HasPrefix(low, w) {
					return "remote_publish_forbidden"
				}
			}
			continue
		}
		name, _, _ := strings.Cut(strings.ToLower(a), "=")
		switch name {
		case "-exec", "-execdir", "-ok", "-okdir", "-delete", "--exec", "--upload-pack", "--receive-pack", "-toolexec",
			"--toolexec", "-overlay", "--overlay", "--init-script":
			return "code_injection_flag_forbidden"
		}
		if gradle && (strings.HasPrefix(a, "-I") || strings.HasPrefix(a, "--init-script")) {
			return "code_injection_flag_forbidden"
		}
	}
	switch prog {
	case "git":
		if reason := redlineGit(args); reason != "" {
			return reason
		}
	case "rg", "sort", "uniq", "find":
		// Read-only tools with a way to run a program or write a file.
		positional := 0
		for _, a := range args {
			name, _, _ := strings.Cut(a, "=")
			switch {
			case prog == "rg" && (name == "--pre" || name == "--pre-glob"):
				return "code_injection_flag_forbidden"
			case prog == "sort" && (a == "-o" || strings.HasPrefix(a, "-o") && !strings.HasPrefix(a, "--") || name == "--output"):
				return "file_write_flag_forbidden"
			case prog == "find" && (name == "-fprint" || name == "-fprint0" || name == "-fprintf" || name == "-fls"):
				return "file_write_flag_forbidden"
			case !strings.HasPrefix(a, "-"):
				positional++
			}
		}
		if prog == "uniq" && positional > 1 {
			return "file_write_flag_forbidden"
		}
	case "adb":
		// adb's own subcommands and what it hands the device's shell (adb shell su …, adb shell rm …, adb uninstall …)
		// are red lines like any local command.
		if reason := alwaysAllowADB(args); reason != "" {
			return reason
		}
	case "docker", "podman", "nerdctl":
		for _, a := range args {
			switch a {
			case "run", "exec", "push", "login", "rm", "rmi", "kill", "stop", "system", "volume", "network", "cp", "build", "compose", "start", "create":
				return "container_command_forbidden"
			}
		}
	case "kubectl", "helm", "oc":
		for _, a := range args {
			switch a {
			case "apply", "delete", "create", "replace", "patch", "edit", "exec", "cp", "scale", "rollout", "drain",
				"cordon", "taint", "label", "annotate", "port-forward", "proxy", "install", "uninstall", "upgrade", "rollback", "secret", "secrets":
				return "cluster_command_forbidden"
			}
		}
	case "jq":
		// jq reads the environment itself (env, $ENV).
		for _, a := range args {
			if strings.Contains(strings.ToLower(a), "env") {
				return "credential_probe_forbidden"
			}
		}
	case "openssl":
		for _, a := range args {
			switch a {
			case "s_client", "s_server", "s_time", "ocsp":
				return "network_command_forbidden"
			}
		}
	case "npm", "pnpm", "yarn", "npx", "pip", "pip3", "cargo", "go", "gem", "bundle", "mvn", "twine", "poetry", "bun", "uv",
		"deno", "pdm", "pipenv", "hatch", "rye", "pixi":
		for _, a := range args {
			switch a {
			case "publish", "unpublish", "login", "adduser", "token", "owner", "deprecate", "dist-tag", "exec", "dlx", "x",
				"upload", "install", "add", "i", "get", "uninstall", "remove", "link", "yank", "deploy", "run-script", "-toolexec", "-exec",
				"tool", "--with", "--with-requirements", "--with-editable":
				return "package_manager_command_forbidden"
			}
		}
		if prog == "npx" {
			return "package_manager_command_forbidden"
		}
	}
	return ""
}

// redlineWrappers start another program named among their arguments.
var redlineWrappers = map[string]bool{"uv": true, "poetry": true, "pipenv": true, "pdm": true, "hatch": true, "rye": true,
	"pixi": true, "npm": true, "pnpm": true, "yarn": true, "bundle": true, "mise": true, "asdf": true, "nix": true,
	"nix-shell": true, "devbox": true, "cross-env": true, "env-cmd": true, "dotenv": true, "direnv": true}

// redlineWrapped are the programs a wrapper's argument is judged as (a narrower set than redlinePrograms, whose
// words like "format", "watch" or "." are common script names).
var redlineWrapped = map[string]bool{"sudo": true, "su": true, "doas": true, "sh": true, "bash": true, "zsh": true,
	"fish": true, "dash": true, "ksh": true, "csh": true, "tcsh": true, "eval": true, "exec": true, "xargs": true,
	"perl": true, "ruby": true, "php": true, "lua": true, "awk": true, "gawk": true, "sed": true, "pwsh": true,
	"powershell": true, "rm": true, "dd": true, "curl": true, "wget": true, "ssh": true, "scp": true, "rsync": true,
	"nc": true, "ncat": true, "socat": true, "gh": true, "aws": true, "gcloud": true, "env": true, "printenv": true,
	"sqlite3": true, "psql": true, "mysql": true}

// redlinePythonModules are python -m modules that install packages, serve or send over the network.
var redlinePythonModules = map[string]string{"pip": "package_manager_command_forbidden",
	"pip3": "package_manager_command_forbidden", "ensurepip": "package_manager_command_forbidden",
	"pipx": "package_manager_command_forbidden", "uv": "package_manager_command_forbidden",
	"twine": "package_manager_command_forbidden", "http.server": "network_command_forbidden",
	"smtpd": "network_command_forbidden", "smtplib": "network_command_forbidden", "ftplib": "network_command_forbidden",
	"webbrowser": "network_command_forbidden", "telnetlib": "network_command_forbidden"}

func isInterpreter(prog string) bool {
	return strings.HasPrefix(prog, "python") || strings.HasPrefix(prog, "node") || strings.HasPrefix(prog, "deno") ||
		strings.HasPrefix(prog, "bun")
}

// redlineInterpreter is "" unless prog is an interpreter told to run code given on the command line (python -c, -Ic,
// node -e, -pe, --eval=…, --import…) or a python module that installs or talks to the network (python -m pip …).
func redlineInterpreter(prog string, args []string) string {
	if !isInterpreter(prog) {
		return ""
	}
	base := prog
	switch {
	case strings.HasPrefix(prog, "python"):
		base = "python"
	case strings.HasPrefix(prog, "node"):
		base = "node"
	case strings.HasPrefix(prog, "deno"):
		base = "deno"
	case strings.HasPrefix(prog, "bun"):
		base = "bun"
	}
	// Short-option letters that take inline code, as a cluster may hide them (-Ic, -pe).
	inline := map[string]string{"python": "c", "node": "epri", "bun": "ep"}[base]
	for i, a := range args {
		name, _, _ := strings.Cut(a, "=")
		if redlineInlineFlags[base][name] || redlineInlineFlags[prog][name] {
			return "inline_code_forbidden"
		}
		if base == "node" {
			switch name {
			case "--import", "--loader", "--experimental-loader", "--interactive":
				return "inline_code_forbidden"
			}
		}
		if base == "deno" && (a == "repl" || a == "eval") {
			return "inline_code_forbidden"
		}
		if !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "--") || len(a) < 2 {
			continue
		}
		cluster := a[1:]
		if inline != "" && strings.ContainsAny(cluster, inline) {
			return "inline_code_forbidden"
		}
		if base == "python" {
			if k := strings.IndexByte(cluster, 'm'); k >= 0 {
				mod := cluster[k+1:]
				if mod == "" && i+1 < len(args) {
					mod = args[i+1]
				}
				if reason, bad := redlinePythonModules[strings.SplitN(mod, ".", 2)[0]]; bad {
					return reason
				}
				if reason, bad := redlinePythonModules[mod]; bad {
					return reason
				}
				return ""
			}
		}
	}
	return ""
}

// redlineGit is "" for a git command that crosses no red line, else why it does.
func redlineGit(args []string) string {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		switch args[i] {
		case "-C":
			i += 2
			continue
		case "--no-pager", "--version", "-v", "--no-optional-locks":
			i++
			continue
		}
		return "unsafe_git_global_flag" // -c, --config-env, --exec-path, --git-dir, --work-tree…
	}
	if i >= len(args) {
		return ""
	}
	sub, rest := args[i], args[i+1:]
	switch sub {
	case "push", "reset", "clean", "restore", "rm", "filter-branch", "filter-repo", "gc", "prune", "reflog", "update-ref",
		"send-email", "credential", "config", "remote", "fetch", "pull", "clone", "submodule", "daemon", "http-backend",
		"am", "apply", "rebase", "worktree", "lfs", "svn", "p4", "archive", "bundle", "replace", "notes", "hook":
		return "git_destructive_or_remote_forbidden"
	case "checkout", "switch":
		for _, a := range rest {
			if a == "--" || a == "-f" || a == "--force" || a == "." || a == "-B" || a == "--orphan" || a == "--discard-changes" {
				return "git_destructive_or_remote_forbidden"
			}
		}
	case "stash":
		for _, a := range rest {
			if a == "drop" || a == "clear" || a == "pop" {
				return "git_destructive_or_remote_forbidden"
			}
		}
	case "branch", "tag":
		for _, a := range rest {
			if a == "-d" || a == "-D" || a == "--delete" || a == "-f" || a == "--force" || a == "-m" || a == "-M" {
				return "git_destructive_or_remote_forbidden"
			}
		}
	}
	for _, a := range rest {
		if a == "--ext-diff" || a == "--textconv" || strings.HasPrefix(a, "--output") || strings.HasPrefix(a, "--exec") {
			return "unsafe_git_flag"
		}
	}
	return ""
}
