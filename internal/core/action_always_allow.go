package core

import (
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/provider"
)

// The session always-allow card filter (EvaluateAlwaysAllowCard). It is reached only while the owner switched on
// action_always_allow AND granted an active always-allow lease (store.AlwaysAllowLease) for the session on their
// phone. It is wider than the B-tier red lines (EvaluateActionAutoConfirmRedline) in exactly the ways a development
// session needs, and no wider:
//
//   - a command may be a short "&&" chain (one leading "cd <dir>" included) of pipelines, a pipeline's later stages
//     limited to read-only text filters (grep, rg, head, tail, wc, sort, uniq, cut, tr, column, jq, nl, tac);
//   - the only redirections are "2>&1"-style fd merges and writes to /dev/null;
//   - ordinary environment assignments (ADB=…, ANDROID_SERIAL=…, JAVA_HOME=…) may prefix a command, but never a
//     loader / interpreter / shell / git / proxy hook (LD_*, DYLD_*, PATH, GIT_SSH_COMMAND, NODE_OPTIONS…) nor a
//     credential-looking name (*TOKEN*, *SECRET*, *PASSWORD*, *_KEY…);
//   - adb is allowed, device-side shell commands judged by the same rules (no su, rm, reboot, setprop, pm uninstall /
//     clear, settings put, run-as…); adb uninstall / root / remount / push / connect / tcpip / forward… are refused;
//   - a confirm_action card qualifies only when every command it quotes in backticks qualifies and its text speaks of
//     no sign-in, OAuth, account, authorization, credential or payment.
//
// Every program-level hard red line of the B tier still holds (redlineArgv: privilege escalation, destruction,
// network and remote publishing, credential probing, inline code, git push / reset / clean…, docker run, kubectl
// apply…, package installs and publishes), as do URLs and sensitive paths. Nothing here is reached without the
// owner's lease, and passing it only lets the hub's guarded auto-confirm decide instead of the phone.

// AlwaysAllowVerdict is EvaluateAlwaysAllowCard's answer.
type AlwaysAllowVerdict struct {
	Pass   bool   `json:"pass"`
	Reason string `json:"reason"`
	// Mode is which kind of card it judged: run_command, confirm_action_command, or "" when refused before.
	Mode string `json:"mode,omitempty"`
}

const (
	// AlwaysAllowModeRunCommand is a run_command card.
	AlwaysAllowModeRunCommand = "run_command"
	// AlwaysAllowModeConfirmAction is a confirm_action card that quotes its command(s) in backticks.
	AlwaysAllowModeConfirmAction = "confirm_action_command"

	maxAlwaysAllowCommandBytes = 4096
	maxAlwaysAllowChain        = 6
	maxAlwaysAllowPipe         = 6
	maxAlwaysAllowWords        = 120
	maxAlwaysAllowEnv          = 12
	maxAlwaysAllowEnvValue     = 512
	maxAlwaysAllowCardCommands = 3
	maxAlwaysAllowCardText     = 8192
)

// alwaysAllowPipeFilters are the read-only text filters a later pipeline stage may run.
var alwaysAllowPipeFilters = map[string]bool{
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "head": true, "tail": true, "wc": true, "sort": true,
	"uniq": true, "cut": true, "tr": true, "column": true, "jq": true, "nl": true, "tac": true, "cat": true,
}

// alwaysAllowAuthWords are arguments that sign in, authorize or hand out credentials, refused for every program.
var alwaysAllowAuthWords = map[string]bool{
	"login": true, "logout": true, "auth": true, "oauth": true, "signin": true, "sign-in": true, "authorize": true,
	"authenticate": true, "credentials": true, "credential": true, "token": true, "tokens": true,
}

// alwaysAllowSensitive are substrings no word of an always-allowed command may contain (lower-cased). Narrower than
// redlineSensitive on purpose: "key" and "session" would refuse "adb shell input keyevent 3" or a test name.
var alwaysAllowSensitive = []string{".ssh", ".aws", ".kube", ".gnupg", ".netrc", ".npmrc", ".pypirc", ".docker/",
	".git-credentials", ".config/gh", ".config/gcloud", ".azure", ".persona", "manager.json", "hub.json", "id_rsa",
	"id_ed25519", "id_ecdsa", "sudoers", "keychain", "cookie", "password", "passwd", "credential", "secret",
	"token", "private_key", "privkey", "apikey", "api_key", ".pem", ".p12", ".pfx", ".jks", ".keystore",
	"/etc/", "/proc/", "/sys/", "/var/root"}

// alwaysAllowCredentialEnv are name fragments of variables that carry credentials.
var alwaysAllowCredentialEnv = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "APIKEY", "API_KEY",
	"PRIVATE", "AUTH", "COOKIE", "SESSION", "ACCESS_KEY", "SIGNING"}

// alwaysAllowCardWords are what a confirm_action card's own text may not speak of: signing in, OAuth, accounts,
// authorizations, credentials, payments.
var alwaysAllowCardWords = []string{"sign in", "sign-in", "signin", "log in", "login", "log-in", "oauth", "authoriz",
	"authenticat", "grant access", "access to your", "permission to access", "account", "credential", "password",
	"passkey", "token", "api key", "payment", "purchase", "billing", "subscribe",
	"登录", "登入", "授权", "认证", "账号", "帐号", "账户", "帐户", "凭据", "凭证", "密码", "令牌", "密钥", "访问你的", "访问您的",
	"支付", "付款", "购买", "订阅", "扣费"}

var (
	alwaysAllowEnvName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	alwaysAllowEnvValue = regexp.MustCompile(`^[A-Za-z0-9._:/+@,=%-]*$`)
	// backtickCommand finds `…` and ```…``` spans; a fenced block may name its language on the first line.
	fencedCommand = regexp.MustCompile("(?s)```[A-Za-z0-9_+-]*[ \t]*\n?(.*?)```")
	inlineCommand = regexp.MustCompile("`([^`\n]+)`")
)

// EvaluateAlwaysAllowCard is the session always-allow filter (see above) for a live card.
func EvaluateAlwaysAllowCard(kind, title, command, prompt, summary string) AlwaysAllowVerdict {
	deny := func(reason, mode string) AlwaysAllowVerdict { return AlwaysAllowVerdict{Reason: reason, Mode: mode} }
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case provider.ActionKindRunCommand:
		if reason := EvaluateAlwaysAllowCommand(command); reason != "" {
			return deny(reason, AlwaysAllowModeRunCommand)
		}
		return AlwaysAllowVerdict{Pass: true, Reason: "always_allow_dev_command", Mode: AlwaysAllowModeRunCommand}
	case provider.ActionKindConfirmAction:
		const mode = AlwaysAllowModeConfirmAction
		text := strings.Join([]string{title, prompt, summary, command}, "\n")
		if len(text) > maxAlwaysAllowCardText {
			return deny("card_text_too_long", mode)
		}
		cmds := ConfirmActionCommands(text)
		if strings.TrimSpace(command) != "" && !containsTrimmed(cmds, command) {
			cmds = append(cmds, strings.TrimSpace(command))
		}
		// The card's words with its quoted commands taken out: what it says it is for.
		prose := strings.ToLower(inlineCommand.ReplaceAllString(fencedCommand.ReplaceAllString(text, " "), " "))
		for _, w := range alwaysAllowCardWords {
			if strings.Contains(prose, w) {
				return deny("account_or_authorization_card_forbidden", mode)
			}
		}
		if len(cmds) == 0 {
			return deny("confirm_action_without_command", mode)
		}
		if len(cmds) > maxAlwaysAllowCardCommands {
			return deny("too_many_card_commands", mode)
		}
		for _, c := range cmds {
			if reason := EvaluateAlwaysAllowCommand(c); reason != "" {
				return deny(reason, mode)
			}
		}
		return AlwaysAllowVerdict{Pass: true, Reason: "always_allow_dev_command", Mode: mode}
	case provider.ActionKindChoice:
		return deny("choice_card_requires_owner", "")
	}
	return deny("unknown_card_kind", "")
}

// ConfirmActionCommands are the commands a confirm_action card quotes in backticks (fenced blocks first, then inline
// spans outside them), trimmed, in order, without duplicates.
func ConfirmActionCommands(text string) []string {
	var out []string
	add := func(c string) {
		c = strings.TrimSpace(c)
		if c != "" && !containsTrimmed(out, c) {
			out = append(out, c)
		}
	}
	for _, m := range fencedCommand.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, m := range inlineCommand.FindAllStringSubmatch(fencedCommand.ReplaceAllString(text, " "), -1) {
		add(m[1])
	}
	return out
}

func containsTrimmed(list []string, s string) bool {
	s = strings.TrimSpace(s)
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// shWord is one lexed shell word or operator.
type shWord struct {
	text string
	op   string // "", "&&", "|", or a redirection: ">", ">>", ">&", "<"…
	fd   string // a redirection's explicit fd ("2" in 2>&1)
}

// lexAlwaysAllow splits a command into words and operators. It refuses (reason != "") everything a shell would
// expand or run besides plain words: $, backticks, backslashes, subshells, braces, globbing, ~, comments, history
// expansion, ;, ||, & and here-documents.
func lexAlwaysAllow(cmd string) ([]shWord, string) {
	var out []shWord
	var cur strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			out = append(out, shWord{text: cur.String()})
			cur.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		switch ch {
		case '\'':
			j := strings.IndexByte(cmd[i+1:], '\'')
			if j < 0 {
				return nil, "invalid_quoting"
			}
			cur.WriteString(cmd[i+1 : i+1+j])
			inWord = true
			i += j + 1
		case '"':
			j := strings.IndexByte(cmd[i+1:], '"')
			if j < 0 {
				return nil, "invalid_quoting"
			}
			q := cmd[i+1 : i+1+j]
			if strings.ContainsAny(q, "$`\\!") {
				return nil, "shell_expansion_forbidden"
			}
			cur.WriteString(q)
			inWord = true
			i += j + 1
		case ' ', '\t':
			flush()
		case '&':
			if i+1 < len(cmd) && cmd[i+1] == '&' {
				flush()
				out = append(out, shWord{op: "&&"})
				i++
				continue
			}
			if i+1 < len(cmd) && cmd[i+1] == '>' { // &> /dev/null
				flush()
				op, n := ">", 2
				if i+2 < len(cmd) && cmd[i+2] == '>' {
					op, n = ">>", 3
				}
				out = append(out, shWord{op: op, fd: "&"})
				i += n - 1
				continue
			}
			return nil, "background_or_chaining_forbidden"
		case '|':
			if i+1 < len(cmd) && (cmd[i+1] == '|' || cmd[i+1] == '&') {
				return nil, "command_chaining_forbidden"
			}
			flush()
			out = append(out, shWord{op: "|"})
		case '>', '<':
			fd := ""
			if inWord {
				if w := cur.String(); w == "1" || w == "2" {
					fd = w
					cur.Reset()
					inWord = false
				}
			}
			flush()
			op := string(ch)
			if i+1 < len(cmd) && (cmd[i+1] == '>' || cmd[i+1] == '&' || cmd[i+1] == '<') {
				op += string(cmd[i+1])
				i++
			}
			out = append(out, shWord{op: op, fd: fd})
		case ';':
			return nil, "command_chaining_forbidden"
		case '$', '`', '\\', '(', ')', '{', '}', '*', '?', '[', ']', '~', '#', '!':
			return nil, "shell_metacharacter_forbidden"
		default:
			cur.WriteByte(ch)
			inWord = true
		}
	}
	flush()
	return out, ""
}

// alwaysAllowStage is one simple command of a pipeline: its words, redirections taken out.
type alwaysAllowStage []string

// parseAlwaysAllow turns lexed words into an && chain of pipelines of simple commands, checking the redirections.
func parseAlwaysAllow(words []shWord) ([][]alwaysAllowStage, string) {
	var chain [][]alwaysAllowStage
	var pipe []alwaysAllowStage
	var stage alwaysAllowStage
	endStage := func() bool {
		if len(stage) == 0 {
			return false
		}
		pipe = append(pipe, stage)
		stage = nil
		return true
	}
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch w.op {
		case "":
			stage = append(stage, w.text)
		case "|":
			if !endStage() {
				return nil, "empty_pipeline_stage"
			}
		case "&&":
			if !endStage() {
				return nil, "empty_command"
			}
			chain = append(chain, pipe)
			pipe = nil
		case ">&":
			// 2>&1, 1>&2, >&2: merging output streams writes nothing anywhere.
			if i+1 >= len(words) || words[i+1].op != "" || (words[i+1].text != "1" && words[i+1].text != "2") {
				return nil, "redirection_forbidden"
			}
			i++
		case ">", ">>":
			if i+1 >= len(words) || words[i+1].op != "" || words[i+1].text != "/dev/null" {
				return nil, "file_redirection_forbidden"
			}
			i++
		default: // <, <<, <&, <>…
			return nil, "redirection_forbidden"
		}
	}
	if !endStage() {
		return nil, "empty_command"
	}
	chain = append(chain, pipe)
	if len(chain) > maxAlwaysAllowChain {
		return nil, "command_chain_too_long"
	}
	for _, p := range chain {
		if len(p) > maxAlwaysAllowPipe {
			return nil, "pipeline_too_long"
		}
	}
	return chain, ""
}

// EvaluateAlwaysAllowCommand is "" when cmd may be allowed under a session always-allow lease, else why not.
func EvaluateAlwaysAllowCommand(cmd string) string {
	return evaluateAlwaysAllowCommand(cmd, false)
}

func evaluateAlwaysAllowCommand(raw string, device bool) string {
	cmd := strings.TrimSpace(raw)
	if cmd == "" {
		return "empty_command"
	}
	if len(cmd) > maxAlwaysAllowCommandBytes {
		return "command_too_long"
	}
	if !utf8.ValidString(cmd) {
		return "control_char_forbidden"
	}
	for _, r := range cmd {
		if r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029 {
			return "multiline_command_forbidden"
		}
		if r == 0 || (r < 0x20 && r != ' ' && r != '\t') || r == 0x7f {
			return "control_char_forbidden"
		}
	}
	words, reason := lexAlwaysAllow(cmd)
	if reason != "" {
		return reason
	}
	if len(words) > maxAlwaysAllowWords {
		return "too_many_words"
	}
	chain, reason := parseAlwaysAllow(words)
	if reason != "" {
		return reason
	}
	for ci, pipe := range chain {
		for si, stage := range pipe {
			if reason := alwaysAllowStageReason(stage, ci, si, len(pipe), device); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// alwaysAllowStageReason judges one simple command: stage si of a pipeline of n stages, link ci of the && chain.
func alwaysAllowStageReason(argv []string, ci, si, n int, device bool) string {
	if argv[0] == "cd" {
		if device || n != 1 || len(argv) != 2 {
			return "only_plain_cd_allowed"
		}
		return devSafeDir(argv[1])
	}
	envs := 0
	for len(argv) > 0 {
		name, value, isEnv := strings.Cut(argv[0], "=")
		if !isEnv || strings.HasPrefix(argv[0], "-") || strings.ContainsAny(name, "/.") {
			break
		}
		if si > 0 || device {
			return "env_assignment_position_forbidden"
		}
		if envs++; envs > maxAlwaysAllowEnv {
			return "too_many_env_assignments"
		}
		if reason := alwaysAllowEnvAssign(name, value); reason != "" {
			return reason
		}
		argv = argv[1:]
	}
	if len(argv) == 0 {
		return "missing_program"
	}
	for _, t := range argv {
		if reason := alwaysAllowWord(t); reason != "" {
			return reason
		}
	}
	prog := path.Base(argv[0])
	args := argv[1:]
	if si > 0 && !alwaysAllowPipeFilters[prog] {
		return "pipe_target_not_a_read_only_filter"
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && alwaysAllowAuthWords[strings.ToLower(a)] {
			return "login_or_authorization_forbidden"
		}
	}
	if device {
		return alwaysAllowDevice(prog, args)
	}
	if prog == "adb" {
		return alwaysAllowADB(args)
	}
	return redlineArgv(argv)
}

// alwaysAllowWord is "" when one word (argument, program or env value) names no URL and no sensitive path.
func alwaysAllowWord(t string) string {
	low := strings.ToLower(t)
	if strings.Contains(low, "://") || strings.HasPrefix(low, "git@") || strings.Contains(low, "@") && strings.Contains(low, ":") {
		return "url_forbidden"
	}
	if isSensitiveArg(t) {
		return "sensitive_path_forbidden"
	}
	for _, s := range alwaysAllowSensitive {
		if strings.Contains(low, s) {
			return "sensitive_path_forbidden"
		}
	}
	return ""
}

// alwaysAllowEnvAssign is "" when NAME=value may prefix an always-allowed command.
func alwaysAllowEnvAssign(name, value string) string {
	if !alwaysAllowEnvName.MatchString(name) {
		return "invalid_env_name"
	}
	if devEnvAssign(name, value) == "" {
		return ""
	}
	upper := strings.ToUpper(name)
	if devDangerousEnv[upper] {
		return "dangerous_env_forbidden"
	}
	for _, p := range devDangerousEnvPrefixes {
		if strings.HasPrefix(upper, p) {
			return "dangerous_env_forbidden"
		}
	}
	for _, c := range alwaysAllowCredentialEnv {
		if strings.Contains(upper, c) {
			return "credential_env_forbidden"
		}
	}
	if strings.HasSuffix(upper, "_KEY") || upper == "KEY" {
		return "credential_env_forbidden"
	}
	if len(value) > maxAlwaysAllowEnvValue || !alwaysAllowEnvValue.MatchString(value) || strings.Contains(value, "..") {
		return "unsafe_env_value"
	}
	return alwaysAllowWord(value)
}

// alwaysAllowADB judges adb's global flags and subcommand; a device shell command is judged as a command of its own.
func alwaysAllowADB(args []string) string {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		switch args[i] {
		case "-s", "-t":
			i += 2
		case "-d", "-e", "-a":
			i++
		default: // -H, -P, -L (another server), unknown
			return "adb_flag_forbidden"
		}
	}
	if i >= len(args) {
		return "adb_missing_subcommand"
	}
	sub, rest := args[i], args[i+1:]
	switch sub {
	case "devices", "version", "get-state", "get-serialno", "get-devpath", "wait-for-device", "start-server",
		"logcat", "pull", "install", "install-multiple", "bugreport", "features", "host-features":
		return ""
	case "shell", "exec-out":
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
			switch rest[0] {
			case "-n", "-T", "-t", "-x":
				rest = rest[1:]
				continue
			}
			return "adb_flag_forbidden"
		}
		if len(rest) == 0 {
			return "interactive_shell_forbidden"
		}
		// adb joins its arguments with spaces and hands them to the device's shell.
		return evaluateAlwaysAllowCommand(strings.Join(rest, " "), true)
	case "uninstall", "root", "unroot", "remount", "reboot", "reboot-bootloader", "sideload", "disable-verity",
		"enable-verity", "backup", "restore", "sync", "kill-server", "keygen":
		return "adb_destructive_forbidden"
	case "push":
		return "remote_publish_forbidden"
	case "connect", "disconnect", "pair", "tcpip", "usb", "forward", "reverse", "emu", "ppp", "mdns":
		return "network_command_forbidden"
	}
	return "adb_subcommand_not_allowed"
}

// alwaysAllowDevice judges one command run by the device's shell (adb shell …).
func alwaysAllowDevice(prog string, args []string) string {
	if reason, bad := redlinePrograms[prog]; bad {
		return reason
	}
	switch prog {
	case "setprop", "svc", "wipe", "recovery", "reboot", "run-as", "make_f2fs", "vdc", "sm", "bmgr", "locksettings":
		return "device_destructive_forbidden"
	case "pm", "cmd", "settings", "content", "appops", "device_config":
		for _, a := range args {
			switch strings.ToLower(a) {
			case "uninstall", "clear", "disable", "disable-user", "hide", "suspend", "reset-permissions", "revoke",
				"grant", "put", "delete", "reset", "insert", "update", "set", "set-mode", "remove", "trim-caches":
				return "device_destructive_forbidden"
			}
		}
	case "am":
		for _, a := range args {
			if a == "clear-debug-app" || a == "set-debug-app" || a == "kill-all" || a == "crash" {
				return "device_destructive_forbidden"
			}
		}
	}
	return ""
}
