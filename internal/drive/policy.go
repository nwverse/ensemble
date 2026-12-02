package drive

import (
	"path"
	"regexp"
	"strings"
)

// Exclusion reasons, as the plan and the confirmation card count them.
const (
	ReasonBlacklist     = "blacklist"      // the bridge's own list; nothing can re-include it
	ReasonGitignore     = "gitignore"      // the project's .gitignore files
	ReasonSymlink       = "symlink"        // a symbolic link inside the tree: never followed, never packed
	ReasonSymlinkEscape = "symlink_escape" // one that points outside the source directory
	ReasonSpecial       = "special"        // a device, socket or pipe
	ReasonTooLarge      = "too_large"      // a file over MaxFileBytes
)

// blacklistDirs are directory names never sent, wherever they are.
var blacklistDirs = []string{
	".git", ".hg", ".svn", "node_modules", "vendor", ".ssh", ".gnupg", ".aws", ".azure", ".gcloud", ".kube",
	".docker", ".persona", ".personal-agent-club", ".terraform", ".venv", "venv", "__pycache__",
}

// blacklistFiles are base-name patterns (case-insensitive) never sent.
var blacklistFiles = []string{
	".env", ".env.*", "*.env", ".envrc", "*.key", "*.pem", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx",
	"*.ovpn", "credentials*", "club.key", "hub.json", "id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*",
	".netrc", ".npmrc", ".pypirc", ".git-credentials", "rclone.conf", "credentials.enc", "*.tfstate",
	"*.tfstate.*", "service-account*.json", "secrets.*", ".htpasswd",
}

// Blacklisted says whether a name (a directory's when dir) is on the bridge's non-overridable list.
func Blacklisted(name string, dir bool) bool {
	n := strings.ToLower(name)
	if dir {
		for _, d := range blacklistDirs {
			if n == d {
				return true
			}
		}
		return false
	}
	for _, p := range blacklistFiles {
		if ok, _ := path.Match(p, n); ok {
			return true
		}
	}
	return false
}

// ignoreRule is one line of a .gitignore.
type ignoreRule struct {
	base    string // the directory the .gitignore is in, slash separated, "" at the root
	re      *regexp.Regexp
	negate  bool
	dirOnly bool
}

// ignoreSet is the .gitignore rules met so far in a walk.
type ignoreSet struct{ rules []ignoreRule }

// add parses a .gitignore found in dir (slash separated, relative to the root).
func (s *ignoreSet) add(dir, content string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimRight(line, "\r")
		if !strings.HasSuffix(line, `\ `) {
			line = strings.TrimRight(line, " \t")
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := ignoreRule{base: dir}
		if strings.HasPrefix(line, "!") {
			r.negate, line = true, line[1:]
		} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly, line = true, strings.TrimRight(line, "/")
		}
		if line == "" {
			continue
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		expr := "(?:^|/)" + globRegexp(line) + "$"
		if anchored {
			expr = "^" + globRegexp(line) + "$"
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			continue // a pattern git would not understand either
		}
		r.re = re
		s.rules = append(s.rules, r)
	}
}

// ignored is whether rel (slash separated, relative to the root) is ignored; the last matching rule wins.
func (s *ignoreSet) ignored(rel string, dir bool) bool {
	out := false
	for _, r := range s.rules {
		if r.dirOnly && !dir {
			continue
		}
		sub := rel
		if r.base != "" {
			if !strings.HasPrefix(rel, r.base+"/") {
				continue
			}
			sub = strings.TrimPrefix(rel, r.base+"/")
		}
		if r.re.MatchString(sub) {
			out = !r.negate
		}
	}
	return out
}

// globRegexp is a gitignore glob as a regular expression body: * and ? stay within a path segment, ** crosses them.
func globRegexp(g string) string {
	var b strings.Builder
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case c == '*' && i+1 < len(g) && g[i+1] == '*':
			i++
			if i+1 < len(g) && g[i+1] == '/' {
				i++
				b.WriteString(`(?:.*/)?`)
			} else {
				b.WriteString(`.*`)
			}
		case c == '*':
			b.WriteString(`[^/]*`)
		case c == '?':
			b.WriteString(`[^/]`)
		case c == '[':
			j := strings.IndexByte(g[i+1:], ']')
			if j < 0 {
				b.WriteString(`\[`)
				continue
			}
			class := g[i+1 : i+1+j]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += j + 1
		case c == '\\' && i+1 < len(g):
			i++
			b.WriteString(regexp.QuoteMeta(string(g[i])))
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

// secretPattern is a kind of credential recognised in a file's content.
type secretPattern struct {
	Kind string
	re   *regexp.Regexp
}

// secretPatterns are the credentials that stop a sync: private key blocks and the common API key formats.
var secretPatterns = []secretPattern{
	{"private_key", regexp.MustCompile(`-----BEGIN (?:RSA |DSA |EC |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY(?: BLOCK)?-----`)},
	{"aws_access_key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"google_api_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`)},
	{"google_oauth_secret", regexp.MustCompile(`\bGOCSPX-[0-9A-Za-z_\-]{20,}`)},
	{"anthropic_api_key", regexp.MustCompile(`\bsk-ant-[0-9A-Za-z_\-]{20,}`)},
	{"openai_api_key", regexp.MustCompile(`\bsk-(?:proj-|svcacct-)?[0-9A-Za-z_\-]{32,}`)},
	{"github_token", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[0-9A-Za-z]{36,}\b|\bgithub_pat_[0-9A-Za-z_]{40,}`)},
	{"gitlab_token", regexp.MustCompile(`\bglpat-[0-9A-Za-z_\-]{20,}`)},
	{"slack_token", regexp.MustCompile(`\bxox[abposr]-[0-9A-Za-z\-]{10,}`)},
	{"stripe_key", regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{20,}`)},
	{"groq_api_key", regexp.MustCompile(`\bgsk_[0-9A-Za-z]{40,}`)},
	{"oauth_refresh_token", regexp.MustCompile(`"refresh_token"\s*:\s*"1//[0-9A-Za-z_\-]{20,}`)},
}

// FindSecrets is the kinds of credential found in b, each once.
func FindSecrets(b []byte) []string {
	var kinds []string
	for _, p := range secretPatterns {
		if p.re.Match(b) {
			kinds = append(kinds, p.Kind)
		}
	}
	return kinds
}
