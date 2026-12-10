package core

import (
	"path"
	"regexp"
	"strings"
	"unicode"
)

// The opt-in "local offline build / test" tier of the deterministic whitelist (ActionPolicy.DevBuild,
// action_dev_build_whitelist). Off, none of this is reached. On, it accepts — besides every strictly read-only command —
// exactly one shape, and nothing else:
//
//	[cd <safe local dir> && ][SAFE_ENV=value ...] <build/test command>
//
// where the command is ./gradlew with --offline and only build/test/check tasks, go test/vet/build, npm/pnpm/yarn
// test, pytest (or python -m pytest), cargo test/check, or a strictly read-only whitelisted command. Every other
// shell construct (a second &&, ||, ;, |, redirections, substitutions, globbing, newlines), every env name outside a
// short list of development variables (hard-refusing loader, interpreter, proxy and git hooks), every option able to
// load code from elsewhere or reach the network, and every sensitive path is refused. Running a project's own build
// or tests runs that project's code: the tier is for repositories the owner trusts, and it stays off unless the owner
// switches it on.

const (
	maxDevCommandBytes = 1024
	maxDevCommandArgs  = 40
	maxDevEnvAssigns   = 8
	maxDevEnvValue     = 512
	maxDevWordValue    = 64
)

// devEnvValue is what an allowed development variable may hold.
type devEnvValue int

const (
	devEnvPath  devEnvValue = iota // an absolute local path
	devEnvWord                     // a short plain word (en_US.UTF-8, Asia/Shanghai, 1, test)
	devEnvOff                      // exactly "off"
	devEnvLocal                    // exactly "local"
)

// devSafeEnv is every environment variable a dev-build command may set in front of itself.
var devSafeEnv = map[string]devEnvValue{
	"JAVA_HOME": devEnvPath, "ANDROID_HOME": devEnvPath, "ANDROID_SDK_ROOT": devEnvPath, "GRADLE_USER_HOME": devEnvPath,
	"GOPATH": devEnvPath, "GOCACHE": devEnvPath, "GOMODCACHE": devEnvPath, "RUSTUP_HOME": devEnvPath, "CARGO_HOME": devEnvPath,
	"NODE_ENV": devEnvWord, "CI": devEnvWord, "LANG": devEnvWord, "LC_ALL": devEnvWord, "TZ": devEnvWord, "NO_COLOR": devEnvWord,
	"GOPROXY": devEnvOff, "GOTOOLCHAIN": devEnvLocal,
}

// devDangerousEnv names variables that hijack loaders, interpreters, shells, git or the network: refused with their
// own reason (anything else outside devSafeEnv is refused as not whitelisted).
var devDangerousEnv = map[string]bool{
	"PATH": true, "IFS": true, "ENV": true, "BASH_ENV": true, "PS4": true, "PROMPT_COMMAND": true, "SHELLOPTS": true,
	"BASHOPTS": true, "CDPATH": true, "HOME": true, "TMPDIR": true, "SHELL": true, "EDITOR": true, "VISUAL": true, "PAGER": true,
	"GIT_SSH": true, "GIT_SSH_COMMAND": true, "GIT_EXEC_PATH": true, "GIT_ASKPASS": true, "SSH_ASKPASS": true, "GIT_PROXY_COMMAND": true,
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_CONFIG": true, "GIT_CONFIG_GLOBAL": true, "GIT_CONFIG_SYSTEM": true,
	"GIT_CONFIG_PARAMETERS": true, "GIT_TEMPLATE_DIR": true, "GIT_EXTERNAL_DIFF": true,
	"PYTHONPATH": true, "PYTHONSTARTUP": true, "PYTHONHOME": true, "PYTHONINSPECT": true,
	"NODE_OPTIONS": true, "NODE_PATH": true, "NPM_CONFIG_USERCONFIG": true, "NPM_CONFIG_REGISTRY": true,
	"JAVA_TOOL_OPTIONS": true, "_JAVA_OPTIONS": true, "JDK_JAVA_OPTIONS": true, "JAVA_OPTS": true, "GRADLE_OPTS": true,
	"MAVEN_OPTS": true, "ORG_GRADLE_PROJECT_": true,
	"RUBYOPT": true, "RUBYLIB": true, "PERL5OPT": true, "PERL5LIB": true, "PERLLIB": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true, "FTP_PROXY": true,
	"GOFLAGS": true, "GOENV": true, "GONOSUMDB": true, "GONOSUMCHECK": true, "GOINSECURE": true, "GOPRIVATE": true, "GONOPROXY": true,
	"CC": true, "CXX": true, "LD": true, "AR": true, "RUSTC": true, "RUSTC_WRAPPER": true, "RUSTFLAGS": true, "RUSTDOCFLAGS": true,
}

// devDangerousEnvPrefixes are the families of devDangerousEnv.
var devDangerousEnvPrefixes = []string{"LD_", "DYLD_", "GIT_", "BASH_FUNC_", "CGO_", "CARGO_BUILD_", "CARGO_TARGET_",
	"ORG_GRADLE_", "NPM_CONFIG_", "PIP_", "PYTHON", "NODE_", "RUBY", "PERL", "SSH_", "SUDO_"}

var (
	devEnvName      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	devWord         = regexp.MustCompile(`^[A-Za-z0-9._:/+@-]*$`)
	devGradleModule = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	devGradleTask   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)
	devGradleUnit   = regexp.MustCompile(`^test[A-Za-z0-9]*UnitTest$`)
	devGradleComp   = regexp.MustCompile(`^compile[A-Za-z0-9]*$`)
	devDigits       = regexp.MustCompile(`^[0-9]{1,4}$`)
	devGoPackage    = regexp.MustCompile(`^[A-Za-z0-9_./@-]+$`)
	devGoValue      = regexp.MustCompile(`^[A-Za-z0-9_.,:/=^+-]*$`)
	devTestName     = regexp.MustCompile(`^[A-Za-z0-9_:=./-]+$`)
	devPytestExpr   = regexp.MustCompile(`^[A-Za-z0-9_ .-]+$`)
	devCargoValue   = regexp.MustCompile(`^[A-Za-z0-9_,:/.-]+$`)
)

// devGradleTasks are the build / test / check tasks (with an optional :module: path) a dev-build ./gradlew may run.
var devGradleTasks = map[string]bool{
	"check": true, "test": true, "testDebugUnitTest": true, "testReleaseUnitTest": true, "assemble": true,
	"assembleDebug": true, "lint": true, "lintDebug": true, "ktlintCheck": true, "detekt": true, "spotlessCheck": true,
	"build": true, "classes": true, "testClasses": true, "jar": true,
}

// devSystemDirs are directories a dev-build cd never enters (exactly or below).
var devSystemDirs = []string{"/etc", "/bin", "/sbin", "/boot", "/dev", "/proc", "/sys", "/root", "/System",
	"/private/etc", "/private/var/root", "/usr/bin", "/usr/sbin", "/usr/libexec", "/Library/Keychains", "/var/root"}

func devDeny(reason, prog string) SafeCommandVerdict {
	return SafeCommandVerdict{Eligible: false, Reason: reason, Program: prog}
}

func devAllow(prog string) SafeCommandVerdict {
	return SafeCommandVerdict{Eligible: true, Reason: "dev_build_whitelisted_command", Program: prog}
}

// EvaluateDevBuildCommand is the opt-in local offline build / test tier on its own (see the comment at the top). It
// never accepts what the strict whitelist would refuse for a reason this tier does not lift.
func EvaluateDevBuildCommand(raw string) SafeCommandVerdict {
	cmd := strings.TrimSpace(raw)
	if cmd == "" {
		return devDeny("empty_command", "")
	}
	if len(cmd) > maxDevCommandBytes {
		return devDeny("command_too_long", "")
	}
	for _, r := range cmd {
		if r == '\n' || r == '\r' {
			return devDeny("multiline_command_forbidden", "")
		}
		if r == 0 || (r < 0x20 && r != ' ' && r != '\t') || r == 0x7f || r == 0x2028 || r == 0x2029 {
			return devDeny("control_char_forbidden", "")
		}
	}
	parts := strings.Split(cmd, "&&")
	if len(parts) > 2 {
		return devDeny("command_chaining_forbidden", "")
	}
	for _, p := range parts {
		// Everything a shell could act on besides plain words, quotes and the one "&&" split above.
		if strings.ContainsAny(p, ";|&><`$(){}\\#!*?[]~") {
			return devDeny("shell_metacharacter_forbidden", "")
		}
	}
	body := parts[0]
	if len(parts) == 2 {
		cd, ok := splitSafeArgv(strings.TrimSpace(parts[0]))
		if !ok || len(cd) != 2 || cd[0] != "cd" {
			return devDeny("only_single_cd_prefix_allowed", "")
		}
		if reason := devSafeDir(cd[1]); reason != "" {
			return devDeny(reason, "cd")
		}
		body = parts[1]
	}
	argv, ok := splitSafeArgv(strings.TrimSpace(body))
	if !ok || len(argv) == 0 {
		return devDeny("invalid_quoting", "")
	}
	if len(argv) > maxDevCommandArgs {
		return devDeny("too_many_arguments", "")
	}
	envs := 0
	for len(argv) > 0 {
		name, value, isEnv := strings.Cut(argv[0], "=")
		if !isEnv || strings.HasPrefix(argv[0], "-") || strings.ContainsAny(name, "/.") {
			break
		}
		if reason := devEnvAssign(name, value); reason != "" {
			return devDeny(reason, "")
		}
		envs++
		if envs > maxDevEnvAssigns {
			return devDeny("too_many_env_assignments", "")
		}
		argv = argv[1:]
	}
	if len(argv) == 0 {
		return devDeny("missing_program", "")
	}
	prog, args := argv[0], argv[1:]
	for _, a := range args {
		if strings.Contains(a, "://") {
			return devDeny("url_forbidden", prog)
		}
	}
	switch {
	case prog == "./gradlew":
		return devGradle(args)
	case prog == "go" && len(args) > 0 && (args[0] == "test" || args[0] == "vet" || args[0] == "build"):
		return devGo(args[0], args[1:])
	case prog == "npm" || prog == "pnpm" || prog == "yarn":
		if len(args) == 1 && args[0] == "test" || len(args) == 2 && args[0] == "run" && args[1] == "test" {
			return devAllow(prog)
		}
		if len(args) > 0 && (args[0] == "--version" || args[0] == "-v") {
			return evalSafeArgv(argv)
		}
		return devDeny("js_only_test_script_allowed", prog)
	case prog == "pytest":
		return devPytest(args)
	case (prog == "python" || prog == "python3") && len(args) >= 2 && args[0] == "-m" && args[1] == "pytest":
		return devPytest(args[2:])
	case prog == "cargo" && len(args) > 0 && (args[0] == "test" || args[0] == "check"):
		return devCargo(args[1:])
	}
	// Anything else behind the prefix is judged by the strict read-only whitelist (git status, ls, …).
	return evalSafeArgv(argv)
}

// devSafeDir is "" when dir may be cd'ed into, else why not.
func devSafeDir(dir string) string {
	d := strings.TrimSpace(dir)
	if d == "" || strings.HasPrefix(d, "-") {
		return "unsafe_cd_path"
	}
	if !devPathChars(d) {
		return "unsafe_cd_path"
	}
	if isSensitiveArg(d) {
		return "sensitive_path_forbidden"
	}
	if strings.HasPrefix(d, "/") {
		clean := path.Clean(d)
		if clean == "/" {
			return "system_dir_forbidden"
		}
		for _, sys := range devSystemDirs {
			if clean == sys || strings.HasPrefix(clean, sys+"/") {
				return "system_dir_forbidden"
			}
		}
	}
	return ""
}

// devPathChars says whether p is made of plain path characters only (letters, digits and / . _ - + @ ,).
func devPathChars(p string) bool {
	for _, r := range p {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue
		}
		switch r {
		case '/', '.', '_', '-', '+', '@', ',':
			continue
		}
		return false
	}
	return true
}

// devEnvAssign is "" when NAME=value may prefix a dev-build command, else why not.
func devEnvAssign(name, value string) string {
	if !devEnvName.MatchString(name) {
		return "invalid_env_name"
	}
	upper := strings.ToUpper(name)
	kind, safe := devSafeEnv[name]
	if !safe {
		if devDangerousEnv[upper] {
			return "dangerous_env_forbidden"
		}
		for _, p := range devDangerousEnvPrefixes {
			if strings.HasPrefix(upper, p) {
				return "dangerous_env_forbidden"
			}
		}
		return "env_not_whitelisted"
	}
	switch kind {
	case devEnvPath:
		if len(value) > maxDevEnvValue || !strings.HasPrefix(value, "/") || !devPathChars(value) {
			return "unsafe_env_value"
		}
		if isSensitiveArg(value) {
			return "sensitive_path_forbidden"
		}
	case devEnvWord:
		if len(value) > maxDevWordValue || !devWord.MatchString(value) || strings.Contains(value, "..") {
			return "unsafe_env_value"
		}
	case devEnvOff:
		if value != "off" {
			return "unsafe_env_value"
		}
	case devEnvLocal:
		if value != "local" {
			return "unsafe_env_value"
		}
	}
	return ""
}

// devGradle: ./gradlew with --offline, only whitelisted options and build / test / check tasks.
func devGradle(args []string) SafeCommandVerdict {
	const prog = "./gradlew"
	offline, tasks := false, 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if reason := devGradleTaskReason(a); reason != "" {
				return devDeny(reason, prog)
			}
			tasks++
			continue
		}
		name, value, hasValue := strings.Cut(a, "=")
		switch name {
		case "--offline":
			offline = true
		case "--no-daemon", "--stacktrace", "-s", "--full-stacktrace", "-S", "--info", "-i", "--warn", "-w", "--quiet",
			"-q", "--build-cache", "--no-build-cache", "--parallel", "--no-parallel", "--continue", "--dry-run", "-m",
			"--rerun-tasks", "--configuration-cache", "--no-configuration-cache", "--no-watch-fs", "--profile", "--no-scan":
		case "--console":
			switch value {
			case "plain", "rich", "auto", "verbose", "colored":
			default:
				return devDeny("gradle_flag_value_forbidden", prog)
			}
			continue
		case "--warning-mode":
			switch value {
			case "all", "summary", "none", "fail":
			default:
				return devDeny("gradle_flag_value_forbidden", prog)
			}
			continue
		case "--max-workers":
			if !devDigits.MatchString(value) {
				return devDeny("gradle_flag_value_forbidden", prog)
			}
			continue
		case "-x", "--exclude-task":
			v := value
			if !hasValue {
				if i+1 >= len(args) {
					return devDeny("missing_argument", prog)
				}
				i++
				v = args[i]
			}
			if !devGradleTaskPath(v) {
				return devDeny("gradle_task_not_whitelisted", prog)
			}
			continue
		case "--init-script", "-I", "--project-prop", "-P", "--system-prop", "-D", "--settings-file", "-c", "--build-file",
			"-b", "--project-dir", "-p", "--gradle-user-home", "-g", "--include-build", "--scan", "--refresh-dependencies",
			"--write-verification-metadata", "--update-locks", "--write-locks", "--project-cache-dir",
			"--dependency-verification", "-F", "--daemon", "--foreground", "--continuous", "-t", "--status", "--stop":
			return devDeny("gradle_flag_forbidden", prog)
		default:
			if strings.HasPrefix(a, "-I") || strings.HasPrefix(a, "-P") || strings.HasPrefix(a, "-D") || strings.HasPrefix(a, "-c") ||
				strings.HasPrefix(a, "-b") || strings.HasPrefix(a, "-p") || strings.HasPrefix(a, "-g") {
				return devDeny("gradle_flag_forbidden", prog)
			}
			return devDeny("gradle_flag_not_whitelisted", prog)
		}
		if hasValue {
			return devDeny("gradle_flag_value_forbidden", prog)
		}
	}
	if !offline {
		return devDeny("gradle_offline_required", prog)
	}
	if tasks == 0 {
		return devDeny("missing_gradle_task", prog)
	}
	return devAllow(prog)
}

// devGradleTaskPath says whether t is a well formed [:module:...]:task path (any task name).
func devGradleTaskPath(t string) bool {
	segs := strings.Split(strings.TrimPrefix(t, ":"), ":")
	for _, m := range segs[:len(segs)-1] {
		if !devGradleModule.MatchString(m) {
			return false
		}
	}
	return devGradleTask.MatchString(segs[len(segs)-1])
}

// devGradleTaskReason is "" for a whitelisted build / test / check task, else why not.
func devGradleTaskReason(t string) string {
	if !devGradleTaskPath(t) {
		return "gradle_task_not_whitelisted"
	}
	segs := strings.Split(t, ":")
	name := segs[len(segs)-1]
	low := strings.ToLower(name)
	for _, p := range []string{"publish", "upload", "release", "deploy", "install", "uninstall", "sign", "clean", "wrapper", "run"} {
		if strings.HasPrefix(low, p) {
			return "gradle_task_forbidden"
		}
	}
	if devGradleTasks[name] || devGradleUnit.MatchString(name) || devGradleComp.MatchString(name) {
		return ""
	}
	return "gradle_task_not_whitelisted"
}

// devGo: go test / vet / build with whitelisted flags and package patterns only.
func devGo(sub string, args []string) SafeCommandVerdict {
	const prog = "go"
	boolFlags := map[string]bool{"v": true, "race": true, "short": true, "failfast": true, "json": true, "cover": true,
		"trimpath": true, "benchmem": true, "a": true, "x": true, "n": true}
	valueFlags := map[string]bool{"count": true, "run": true, "skip": true, "timeout": true, "tags": true, "p": true,
		"cpu": true, "parallel": true, "bench": true, "benchtime": true, "covermode": true, "coverpkg": true, "mod": true,
		"vet": true, "shuffle": true}
	forbidden := map[string]bool{"toolexec": true, "exec": true, "overlay": true, "o": true, "modfile": true, "ldflags": true,
		"gcflags": true, "asmflags": true, "gccgoflags": true, "compiler": true, "pkgdir": true, "coverprofile": true,
		"cpuprofile": true, "memprofile": true, "blockprofile": true, "mutexprofile": true, "trace": true, "outputdir": true,
		"buildmode": true, "linkshared": true, "pgo": true, "args": true, "C": true, "modcacherw": true, "fuzz": true, "test.fuzzcachedir": true}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if !devGoPackage.MatchString(a) || isSensitiveArg(a) {
				return devDeny("go_package_not_whitelisted", prog)
			}
			continue
		}
		flag := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		name, value, hasValue := strings.Cut(flag, "=")
		switch {
		case forbidden[name]:
			return devDeny("go_flag_forbidden", prog)
		case boolFlags[name]:
			if hasValue && value != "true" && value != "false" {
				return devDeny("go_flag_value_forbidden", prog)
			}
		case valueFlags[name]:
			if !hasValue {
				if i+1 >= len(args) {
					return devDeny("missing_argument", prog)
				}
				i++
				value = args[i]
			}
			if !devGoValue.MatchString(value) {
				return devDeny("go_flag_value_forbidden", prog)
			}
			if name == "mod" && value != "readonly" && value != "vendor" {
				return devDeny("go_flag_value_forbidden", prog)
			}
		default:
			return devDeny("go_flag_not_whitelisted", prog)
		}
	}
	return devAllow(prog)
}

// devPytest: pytest with whitelisted options and local test paths only.
func devPytest(args []string) SafeCommandVerdict {
	const prog = "pytest"
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if !devTestName.MatchString(a) || isSensitiveArg(a) {
				return devDeny("pytest_path_not_whitelisted", prog)
			}
			continue
		}
		name, value, hasValue := strings.Cut(a, "=")
		switch name {
		case "-q", "-qq", "-v", "-vv", "-x", "-s", "-l", "--lf", "--ff", "--last-failed", "--failed-first", "--sw",
			"--stepwise", "--no-header", "--disable-warnings", "-ra", "-rA", "--co", "--collect-only", "--exitfirst",
			"--quiet", "--verbose", "--showlocals", "--strict-markers", "--no-summary":
			if hasValue {
				return devDeny("pytest_flag_value_forbidden", prog)
			}
		case "--maxfail", "--durations":
			if !devDigits.MatchString(value) {
				return devDeny("pytest_flag_value_forbidden", prog)
			}
		case "--tb":
			switch value {
			case "short", "long", "line", "no", "native", "auto":
			default:
				return devDeny("pytest_flag_value_forbidden", prog)
			}
		case "-k", "-m":
			if !hasValue {
				if i+1 >= len(args) {
					return devDeny("missing_argument", prog)
				}
				i++
				value = args[i]
			}
			if !devPytestExpr.MatchString(value) {
				return devDeny("pytest_flag_value_forbidden", prog)
			}
		default:
			return devDeny("pytest_flag_not_whitelisted", prog)
		}
	}
	return devAllow(prog)
}

// devCargo: cargo test / check with whitelisted options; after "--" only test names and plain flags.
func devCargo(args []string) SafeCommandVerdict {
	const prog = "cargo"
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			for _, r := range args[i+1:] {
				if !devTestName.MatchString(r) || isSensitiveArg(r) {
					return devDeny("cargo_test_arg_not_whitelisted", prog)
				}
			}
			break
		}
		if !strings.HasPrefix(a, "-") {
			if !devTestName.MatchString(a) || isSensitiveArg(a) {
				return devDeny("cargo_test_arg_not_whitelisted", prog)
			}
			continue
		}
		name, value, hasValue := strings.Cut(a, "=")
		switch name {
		case "--offline", "--frozen", "--locked", "--workspace", "--all", "--all-targets", "--all-features",
			"--no-default-features", "--release", "-q", "--quiet", "-v", "-vv", "--verbose", "--lib", "--bins", "--tests",
			"--examples", "--benches", "--no-run", "--no-fail-fast", "--doc":
			if hasValue {
				return devDeny("cargo_flag_value_forbidden", prog)
			}
		case "-p", "--package", "--features", "-F", "--bin", "--test", "--example", "-j", "--jobs":
			if !hasValue {
				if i+1 >= len(args) {
					return devDeny("missing_argument", prog)
				}
				i++
				value = args[i]
			}
			if !devCargoValue.MatchString(value) {
				return devDeny("cargo_flag_value_forbidden", prog)
			}
		case "--config", "-Z", "--manifest-path", "--target-dir", "--target", "--config-path":
			return devDeny("cargo_flag_forbidden", prog)
		default:
			return devDeny("cargo_flag_not_whitelisted", prog)
		}
	}
	return devAllow(prog)
}
