package mcpgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The gateway's GitHub access is read-only by construction:
//
//   - The API origin is the constant GitHubAPIBase. No flag, no tool argument and no response can change it; only a
//     test in this package can point a client at a local server.
//   - The only request the client can make is GET. Its transport refuses any other method and any other host, so
//     neither a bug nor a redirect can send a write or carry the token elsewhere.
//   - The optional token (-github-ro-token-file) is attached only to those GETs, only for repositories on the
//     calling account's allowlist. Without it, public allowlisted repositories work and private ones are not found.
//   - Every path segment is checked (no "..", no escapes, no control characters) and escaped by the gateway itself.

// GitHubAPIBase is the only origin the gateway talks to.
const GitHubAPIBase = "https://api.github.com"

// GitHub client limits.
const (
	ghTimeout       = 20 * time.Second
	ghMaxBody       = 8 << 20 // bytes read from any one response
	ghMaxRedirects  = 3
	ghReadsPerMin   = 60 // per account
	maxRepoPathLen  = 1024
	maxRefLen       = 200
	ghUserAgent     = "ensemble-mcp-gateway"
	ghAPIVersion    = "2022-11-28"
	maxGHTokenBytes = 512
)

// ghClient is the read-only GitHub client.
type ghClient struct {
	base  *url.URL
	token string // empty: anonymous
	hc    *http.Client
}

// newGHClient builds a client for base (GitHubAPIBase outside tests) with an optional read-only token.
func newGHClient(base, token string, rt http.RoundTripper) *ghClient {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		panic("mcpgw: bad GitHub API base")
	}
	if rt == nil {
		rt = http.DefaultTransport
	}
	c := &ghClient{base: u, token: token}
	c.hc = &http.Client{
		Timeout:   ghTimeout,
		Transport: &getOnlyTransport{base: u, token: token, next: rt},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= ghMaxRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != u.Scheme || !strings.EqualFold(req.URL.Host, u.Host) || req.Method != http.MethodGet {
				return errors.New("redirect away from the GitHub API refused")
			}
			return nil
		},
	}
	return c
}

// getOnlyTransport enforces the invariants on every request the client sends, redirects included: GET, to the API
// origin, and the token only then.
type getOnlyTransport struct {
	base  *url.URL
	token string
	next  http.RoundTripper
}

var errNotAllowedRequest = errors.New("mcpgw: only GET requests to the GitHub API are allowed")

func (t *getOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || req.URL.Scheme != t.base.Scheme || !strings.EqualFold(req.URL.Host, t.base.Host) ||
		req.URL.User != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errNotAllowedRequest
	}
	r := req.Clone(req.Context())
	r.Header.Del("Authorization")
	if t.token != "" {
		r.Header.Set("Authorization", "Bearer "+t.token)
	}
	return t.next.RoundTrip(r)
}

// ghError is how a GitHub call failed, as a tool error.
func ghError(status int, h http.Header) error {
	switch {
	case status == http.StatusNotFound:
		return &toolError{Code: toolErrNotFound, Message: "not found on GitHub (or the repository is private and the gateway has no read-only token for it)"}
	case (status == http.StatusForbidden || status == http.StatusTooManyRequests) && (h.Get("X-RateLimit-Remaining") == "0" || h.Get("Retry-After") != ""):
		return &toolError{Code: toolErrRateLimit, Message: "GitHub's API rate limit was reached; try again later", RetryAfter: 60}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &toolError{Code: toolErrBlocked, Message: "GitHub refused the read (the gateway's read-only token may lack access)"}
	case status == http.StatusUnprocessableEntity || status == http.StatusBadRequest:
		return invalid("GitHub refused the request (bad ref, path or number?)")
	}
	return &toolError{Code: toolErrUnavailabe, Message: fmt.Sprintf("GitHub answered %d; try again later", status)}
}

// get reads one JSON document: GET base + path (segments already escaped by the caller's helpers) with query.
func (c *ghClient) get(ctx context.Context, path string, q url.Values, out any) error {
	_, err := c.getIfNoneMatch(ctx, path, q, "", out)
	return err
}

// getIfNoneMatch is get with an optional If-None-Match entity tag (already quoted, checked by the caller): a 304 from
// GitHub answers notModified with out untouched. Without a tag a 304 is an error like any other non-200 answer.
func (c *ghClient) getIfNoneMatch(ctx context.Context, path string, q url.Values, ifNoneMatch string, out any) (notModified bool, err error) {
	raw := strings.TrimSuffix(c.base.String(), "/") + path
	if len(q) > 0 {
		raw += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return false, invalid("bad request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", ghAPIVersion)
	req.Header.Set("User-Agent", ghUserAgent)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if errors.Is(err, errNotAllowedRequest) {
			return false, err
		}
		return false, &toolError{Code: toolErrUnavailabe, Message: "GitHub could not be reached; try again later"}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && ifNoneMatch != "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return true, nil
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return false, ghError(resp.StatusCode, resp.Header)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, ghMaxBody+1))
	if err != nil {
		return false, &toolError{Code: toolErrUnavailabe, Message: "GitHub's answer was cut off; try again later"}
	}
	if len(b) > ghMaxBody {
		return false, &toolError{Code: toolErrQuota, Message: "GitHub's answer is too large for this tool; narrow the path"}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return false, &toolError{Code: toolErrUnavailabe, Message: "GitHub's answer was not the expected JSON"}
	}
	return false, nil
}

// repoPath is /repos/{owner}/{name}, escaped, for a canonical repository.
func repoPath(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// checkRepoFilePath validates a path inside a repository and returns it escaped segment by segment. Empty is the
// root. Absolute paths, "." and ".." segments, empty segments, backslashes, percent escapes, query or fragment
// characters and control characters are refused.
func checkRepoFilePath(p string) (clean, escaped string, err error) {
	if p == "" || p == "/" {
		return "", "", nil
	}
	if len(p) > maxRepoPathLen || !utf8.ValidString(p) {
		return "", "", invalid("path must be at most %d bytes of UTF-8", maxRepoPathLen)
	}
	if strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\%?#") {
		return "", "", &toolError{Code: toolErrBlocked, Message: "path must be relative to the repository root, without \\ % ? or #"}
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 {
			return "", "", &toolError{Code: toolErrBlocked, Message: "path has control characters"}
		}
	}
	p = strings.TrimSuffix(p, "/")
	segs := strings.Split(p, "/")
	esc := make([]string, len(segs))
	for i, s := range segs {
		if s == "" || s == "." || s == ".." {
			return "", "", &toolError{Code: toolErrBlocked, Message: "path must not have empty, . or .. segments"}
		}
		esc[i] = url.PathEscape(s)
	}
	return p, strings.Join(esc, "/"), nil
}

var refRe = regexp.MustCompile(`^[A-Za-z0-9._/+-]{1,200}$`)

// checkRef validates a branch, tag or commit name (git's own rules, narrowed).
func checkRef(ref string) error {
	if ref == "" {
		return nil
	}
	if !refRe.MatchString(ref) || strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, ".lock") || strings.Contains(ref, "..") || strings.Contains(ref, "//") ||
		strings.Contains(ref, "/.") || strings.HasPrefix(ref, ".") {
		return invalid("ref must be a branch, tag or commit name (at most %d of letters, digits, . _ / + -, no ..)", maxRefLen)
	}
	return nil
}

// ReadGitHubTokenValue checks a read-only token read from -github-ro-token-file and returns it trimmed. Only
// fine-grained personal access tokens (github_pat_) are accepted: they can be limited to read-only repository
// permissions, while classic (ghp_) and OAuth (gho_) tokens that can read private repositories carry the "repo"
// scope, which also writes.
func ReadGitHubTokenValue(b []byte) (string, error) {
	if len(b) > maxGHTokenBytes {
		return "", errors.New("the token file is too large to be one token")
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", errors.New("the token file is empty")
	}
	for _, r := range tok {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return "", errors.New("the token file must hold exactly one token (letters, digits and _ only)")
		}
	}
	if !strings.HasPrefix(tok, "github_pat_") {
		return "", errors.New("only a fine-grained personal access token (github_pat_...) with read-only repository permissions is accepted; classic and OAuth tokens with private repository access can also write")
	}
	return tok, nil
}
