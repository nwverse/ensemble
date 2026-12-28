// Package safearchive is the path, secret and archive policy shared by everything that lets outside bytes land on
// this computer: the Drive bridge's pull-out (internal/drive) and the MCP gateway's artifacts (internal/mcpgw).
//
//   - SafeRel / JoinUnder: a name is a relative path that stays under its destination (no absolute path, drive or
//     UNC prefix, backslash, NUL or ".." element).
//   - FindSecrets: the credential formats that must not be passed along; FindSecretSpans: where they are, to redact them.
//   - Toolchain configuration (.vscode, .idea, .cursor, .zed, .claude, .codex, .gemini, .mcp.json, .git, .gitmodules,
//     .gitattributes, .gitconfig, .envrc) never lands
//     under its own name: it would configure an editor, an agent or git the moment someone opens the folder. Single
//     files carrying such a path are refused; archive entries are renamed with a ".quarantined" suffix.
//   - Extract unpacks .zip, .tar, .tar.gz/.tgz into a destination under a byte budget and an expansion-ratio limit
//     (zip bombs), keeping only regular files and directories, none executable.
package safearchive

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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
	// lits are texts one of which every match holds. Looking for them first is much faster than running re over a
	// large file that has none.
	lits []string
	// size is set when every match has that length and may start inside another one and end after it.
	size int
}

// kindPrivateKey is the Kind of private key blocks. Its pattern is the BEGIN line only, which is enough to tell that a
// key is there; what has to be hidden is found by privateKeySpans.
const kindPrivateKey = "private_key"

const privateKeyLabel = `(?:RSA |DSA |EC |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY(?: BLOCK)?-----`

// secretPatterns are the credentials that stop a transfer: private key blocks and the common API key formats.
var secretPatterns = []secretPattern{
	{Kind: kindPrivateKey, re: regexp.MustCompile(pemBegin + privateKeyLabel), lits: []string{pemBegin}},
	{Kind: "aws_access_key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), lits: []string{"AKIA", "ASIA"}},
	{Kind: "google_api_key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`), lits: []string{"AIza"}, size: 39},
	{Kind: "google_oauth_secret", re: regexp.MustCompile(`\bGOCSPX-[0-9A-Za-z_\-]{20,}`), lits: []string{"GOCSPX-"}},
	{Kind: "anthropic_api_key", re: regexp.MustCompile(`\bsk-ant-[0-9A-Za-z_\-]{20,}`), lits: []string{"sk-ant-"}},
	{Kind: "openai_api_key", re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-)?[0-9A-Za-z_\-]{32,}`), lits: []string{"sk-"}},
	{Kind: "github_token", re: regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[0-9A-Za-z]{36,}\b|\bgithub_pat_[0-9A-Za-z_]{40,}`),
		lits: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}},
	{Kind: "gitlab_token", re: regexp.MustCompile(`\bglpat-[0-9A-Za-z_\-]{20,}`), lits: []string{"glpat-"}},
	{Kind: "slack_token", re: regexp.MustCompile(`\bxox[abposr]-[0-9A-Za-z\-]{10,}`), lits: []string{"xox"}},
	{Kind: "stripe_key", re: regexp.MustCompile(`\b(?:sk|rk)_live_[0-9A-Za-z]{20,}`), lits: []string{"k_live_"}},
	{Kind: "groq_api_key", re: regexp.MustCompile(`\bgsk_[0-9A-Za-z]{40,}`), lits: []string{"gsk_"}},
	{Kind: "oauth_refresh_token", re: regexp.MustCompile(`"refresh_token"\s*:\s*"1//[0-9A-Za-z_\-]{20,}`), lits: []string{`"refresh_token"`}},
	// The MCP gateway's own access, refresh, client-secret, authorization-code and upload-ticket values.
	{Kind: "ensemble_gateway_token", re: regexp.MustCompile(`\begw_(?:at|rt|cs|ac|up)_[A-Za-z0-9_-]{20,}`), lits: []string{"egw_"}},
}

// mayMatch is whether b holds one of p's literals.
func (p secretPattern) mayMatch(b []byte) bool {
	return slices.ContainsFunc(p.lits, func(l string) bool { return bytes.Contains(b, []byte(l)) })
}

// FindSecrets is the kinds of credential found in b, each once.
func FindSecrets(b []byte) []string {
	var kinds []string
	for _, p := range secretPatterns {
		if p.mayMatch(b) && p.re.Match(b) {
			kinds = append(kinds, p.Kind)
		}
	}
	return kinds
}

// SecretSpan is a stretch b[Start:End] of content that holds credentials of Kinds.
type SecretSpan struct {
	Kinds      []string
	Start, End int
}

// FindSecretSpans is where the credentials of b are, in order and without overlaps (credentials that overlap share a
// span). It covers everything FindSecrets recognises. A private key is covered from its BEGIN line through the matching
// END line, or to the end of b when there is none; the end of a key whose BEGIN line is not in b (a diff that starts
// inside it) is covered too.
//
// Whoever returns only a part of b must look for spans in all of b and redact the part with RedactSpans: a credential
// cut in two is not recognisable in either half.
func FindSecretSpans(b []byte) []SecretSpan {
	spans := privateKeySpans(b)
	for _, p := range secretPatterns {
		if p.Kind == kindPrivateKey || !p.mayMatch(b) {
			continue
		}
		if p.size == 0 {
			for _, m := range p.re.FindAllIndex(b, -1) {
				spans = append(spans, SecretSpan{Kinds: []string{p.Kind}, Start: m[0], End: m[1]})
			}
			continue
		}
		for _, l := range p.lits {
			for at := 0; ; at++ {
				i := bytes.Index(b[at:], []byte(l))
				if i < 0 {
					break
				}
				at += i
				// One byte more on each side, for \b.
				if p.re.Match(b[max(at-1, 0):min(at+p.size+1, len(b))]) {
					spans = append(spans, SecretSpan{Kinds: []string{p.Kind}, Start: at, End: at + p.size})
				}
			}
		}
	}
	slices.SortStableFunc(spans, func(x, y SecretSpan) int { return cmp.Compare(x.Start, y.Start) })
	out := spans[:0]
	for _, s := range spans {
		if n := len(out); n > 0 && s.Start < out[n-1].End {
			last := &out[n-1]
			last.End = max(last.End, s.End)
			last.Kinds = addKinds(last.Kinds, s.Kinds)
			continue
		}
		out = append(out, s)
	}
	return out
}

func addKinds(kinds, more []string) []string {
	for _, k := range more {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	return kinds
}

const (
	pemBegin = "-----BEGIN "
	pemEnd   = "-----END "
)

var (
	privateKeyBegin = regexp.MustCompile(pemBegin + privateKeyLabel)
	privateKeyEnd   = regexp.MustCompile(pemEnd + privateKeyLabel)
)

// privateKeyTail is where the key that ends at the end of b starts, when b is what comes before an END line without a
// BEGIN line; -1 when nothing there looks like a key. It walks back over the lines while they hold base64, whatever is
// around it: indentation, diff, quote and comment markers, string literals, calls.
func privateKeyTail(b []byte) int {
	start := -1
	short := 0   // lines without a long run since the last one with one: a key's short last line, comments, markers
	bare := true // nothing but punctuation so far
	for end := len(b); end >= 0 && short <= 16; {
		nl := bytes.LastIndexAny(b[:end], "\r\n")
		line := b[nl+1 : end]
		first, long, runs := base64Runs(line)
		switch {
		case long, start >= 0 && short <= 1 && mostlyBase64(line): // a narrow line above one that is a key's
			start, short = nl+1+first, 0 // first, not long: an escape in the line cuts its base64 into pieces
		case runs == 0:
		default:
			// Without a long line above, a short one is a key's only when it is all there is on the line nearest to END.
			// On END's own line it has to touch END.
			if start < 0 && bare && runs == 1 && (end < len(b) || isBase64(b[end-1])) {
				start = nl + 1 + first
			}
			short++
		}
		bare = bare && runs == 0
		end = nl
	}
	return start
}

// base64Runs is where the first run of base64 characters in line starts (-1: none), whether one is too long to be a word,
// and how many there are (up to the long one). Runs of punctuation alone (//, ++, ==) are no runs, and those of one or two
// characters (the n of \n, a line number) are not counted.
func base64Runs(line []byte) (first int, long bool, runs int) {
	first = -1
	trimmed := len(bytes.TrimSpace(line))
	for i := 0; i < len(line); i++ {
		if !isBase64(line[i]) {
			continue
		}
		from := i
		var upper, lower, digit bool
		for ; i < len(line) && isBase64(line[i]); i++ {
			c := line[i]
			upper = upper || c >= 'A' && c <= 'Z'
			lower = lower || c >= 'a' && c <= 'z'
			digit = digit || c >= '0' && c <= '9'
		}
		if !upper && !lower && !digit {
			continue
		}
		if first < 0 {
			first = from
		}
		n := i - from
		if n > 2 {
			runs++
		}
		if n >= 32 || n >= 16 && (upper && lower && digit || n == trimmed) {
			return first, true, runs
		}
	}
	return first, false, runs
}

// mostlyBase64 is whether line is one stretch without spaces, nearly all of it base64, with at most a marker beside it.
func mostlyBase64(line []byte) bool {
	all, longest, in := 0, 0, 0
	for _, f := range bytes.Fields(line) {
		all += len(f)
		if len(f) <= longest {
			continue
		}
		longest, in = len(f), 0
		for _, c := range f {
			if isBase64(c) {
				in++
			}
		}
	}
	return longest >= 12 && all-longest <= 4 && in*5 >= longest*4
}

func isBase64(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '='
}

// privateKeySpans is where the private keys of b are, in order of their start. They may overlap.
func privateKeySpans(b []byte) []SecretSpan {
	var spans []SecretSpan
	add := func(start, end int) {
		spans = append(spans, SecretSpan{Kinds: []string{kindPrivateKey}, Start: start, End: end})
	}
	ends := map[string][]int{} // label -> where its END line starts, for those not passed yet
	allEnds := privateKeyEnd.FindAllIndex(b, -1)
	for _, e := range allEnds {
		label := string(b[e[0]+len(pemEnd) : e[1]])
		ends[label] = append(ends[label], e[0])
	}
	for _, m := range privateKeyBegin.FindAllIndex(b, -1) {
		label := string(b[m[0]+len(pemBegin) : m[1]])
		for len(ends[label]) > 0 && ends[label][0] < m[1] {
			ends[label] = ends[label][1:]
		}
		if len(ends[label]) == 0 {
			add(m[0], len(b))
			break
		}
		add(m[0], ends[label][0]+len(pemEnd)+len(label))
	}
	// END lines no BEGIN line above accounts for.
	covered, i := 0, 0 // b[:covered] is dealt with; spans[i:] start after it
	for _, e := range allEnds {
		for ; i < len(spans) && spans[i].Start < e[0]; i++ {
			covered = max(covered, spans[i].End)
		}
		if e[0] < covered {
			continue
		}
		if t := privateKeyTail(b[covered:e[0]]); t >= 0 {
			add(covered+t, e[1])
		}
		covered = e[1]
	}
	slices.SortStableFunc(spans, func(x, y SecretSpan) int { return cmp.Compare(x.Start, y.Start) })
	return spans
}

// RedactSpans is b[from:to] with every span of b that reaches into it replaced by [redacted], even one that is only
// partly inside, and the kinds replaced. spans are FindSecretSpans(b).
func RedactSpans(b []byte, spans []SecretSpan, from, to int) (string, []string) {
	if from >= to {
		return "", nil
	}
	var w strings.Builder
	var kinds []string
	first := sort.Search(len(spans), func(i int) bool { return spans[i].End > from })
	for _, s := range spans[first:] {
		if s.Start >= to {
			break
		}
		if s.Start > from {
			w.Write(b[from:s.Start])
		}
		w.WriteString("[redacted]")
		kinds = addKinds(kinds, s.Kinds)
		from = min(s.End, to)
	}
	w.Write(b[from:to])
	return w.String(), kinds
}

// RedactSecrets replaces every credential in s (as FindSecretSpans finds them) with [redacted]. s must be the whole
// text: clip it after, never before.
func RedactSecrets(s string) string {
	b := []byte(s)
	out, _ := RedactSpans(b, FindSecretSpans(b), 0, len(b))
	return out
}
