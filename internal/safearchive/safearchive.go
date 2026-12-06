// Package safearchive is the path, secret and archive policy shared by everything that lets outside bytes land on
// this computer: the Drive bridge's pull-out (internal/drive) and the MCP gateway's artifacts (internal/mcpgw).
//
//   - SafeRel / JoinUnder: a name is a relative path that stays under its destination (no absolute path, drive or
//     UNC prefix, backslash, NUL or ".." element).
//   - FindSecrets: the credential formats that must not be passed along.
//   - Toolchain configuration (.vscode, .idea, .cursor, .zed, .claude, .codex, .gemini, .mcp.json, .git, .gitmodules,
//     .gitattributes, .gitconfig, .envrc) never lands
//     under its own name: it would configure an editor, an agent or git the moment someone opens the folder. Single
//     files carrying such a path are refused; archive entries are renamed with a ".quarantined" suffix.
//   - Extract unpacks .zip, .tar, .tar.gz/.tgz into a destination under a byte budget and an expansion-ratio limit
//     (zip bombs), keeping only regular files and directories, none executable.
package safearchive

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Errors.
var (
	ErrUnsafePath = errors.New("unsafe path")
	ErrBlocked    = errors.New("blocked by policy")
)

// SafeRel is name as a path relative to a destination, or an error when it would leave it: absolute, a drive or
// UNC prefix, a backslash, a NUL, or any ".." element.
func SafeRel(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\x00\\") || strings.HasPrefix(name, "/") || filepath.IsAbs(name) ||
		filepath.VolumeName(name) != "" || (len(name) > 1 && name[1] == ':') {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	for _, el := range strings.Split(name, "/") {
		if el == ".." {
			return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
		}
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	return clean, nil
}

// Within is whether p is root or under it (both cleaned, absolute).
func Within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// JoinUnder is dest/name after SafeRel, checked to stay strictly under dest.
func JoinUnder(dest, name string) (string, error) {
	rel, err := SafeRel(name)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dest, filepath.FromSlash(rel))
	if !Within(dest, p) || p == dest {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	return p, nil
}

// toolchainNames are path elements (case-insensitive) that configure an editor, an agent or git when a folder holding
// them is opened.
var toolchainNames = map[string]bool{
	".vscode": true, ".idea": true, ".cursor": true, ".zed": true, ".claude": true, ".codex": true, ".gemini": true,
	".mcp.json": true, ".git": true, ".gitmodules": true, ".gitattributes": true, ".gitconfig": true, ".envrc": true,
}

// QuarantineSuffix is what a quarantined name ends with.
const QuarantineSuffix = ".quarantined"

// HasQuarantineName is whether any element of the slash-separated rel already ends in QuarantineSuffix (any case).
func HasQuarantineName(rel string) bool {
	for _, el := range strings.Split(rel, "/") {
		if strings.HasSuffix(strings.ToLower(el), QuarantineSuffix) {
			return true
		}
	}
	return false
}

// IsToolchainConfig is whether any element of the slash-separated rel is toolchain configuration.
func IsToolchainConfig(rel string) bool {
	for _, el := range strings.Split(rel, "/") {
		if toolchainNames[strings.ToLower(el)] {
			return true
		}
	}
	return false
}

// Quarantined is rel with every toolchain element renamed <element>.quarantined, and whether anything changed.
func Quarantined(rel string) (string, bool) {
	els := strings.Split(rel, "/")
	changed := false
	for i, el := range els {
		if toolchainNames[strings.ToLower(el)] {
			els[i] = el + QuarantineSuffix
			changed = true
		}
	}
	return strings.Join(els, "/"), changed
}

// secretPattern is a kind of credential recognised in content.
type secretPattern struct {
	Kind string
	re   *regexp.Regexp
}

// secretPatterns are the credentials that stop a transfer: private key blocks and the common API key formats.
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
	// The MCP gateway's own access, refresh, client-secret, authorization-code and upload-ticket values.
	{"ensemble_gateway_token", regexp.MustCompile(`\begw_(?:at|rt|cs|ac|up)_[A-Za-z0-9_-]{20,}`)},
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

// RedactSecrets replaces every credential FindSecrets recognises in s with [redacted].
func RedactSecrets(s string) string {
	for _, p := range secretPatterns {
		s = p.re.ReplaceAllString(s, "[redacted]")
	}
	return s
}
