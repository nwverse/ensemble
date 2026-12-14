package gemininative

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// Default endpoints of Google's OAuth.
const (
	TokenURL    = "https://oauth2.googleapis.com/token"
	UserinfoURL = "https://www.googleapis.com/oauth2/v3/userinfo"
)

// refusedGrant are the token endpoint's answers that say the grant itself is gone: signing in again is the only
// way out, waiting is not.
var refusedGrant = map[string]bool{"invalid_grant": true, "invalid_client": true, "unauthorized_client": true,
	"access_denied": true, "invalid_scope": true}

type accessToken struct {
	token   string
	expires time.Time
}

// tokens caches access tokens in memory only, by slot, and refreshes each one at most once at a time.
type tokens struct {
	mu    sync.Mutex
	cache map[string]accessToken
	locks map[string]*sync.Mutex
}

func newTokens() *tokens {
	return &tokens{cache: map[string]accessToken{}, locks: map[string]*sync.Mutex{}}
}

func (t *tokens) lock(key string) *sync.Mutex {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		t.locks[key] = l
	}
	return l
}

func (t *tokens) forget(key string) {
	t.mu.Lock()
	delete(t.cache, key)
	t.mu.Unlock()
}

func tokenKey(c Credential, s Slot) string { return c.ClientID + "\x00" + s.id() }

// access is a slot's access token: the cached one while it has more than a minute left, else a fresh one.
func (a *Adapter) access(ctx context.Context, c Credential, s Slot, force bool) (string, error) {
	key := tokenKey(c, s)
	l := a.tokens.lock(key)
	l.Lock()
	defer l.Unlock()
	now := a.now()
	a.tokens.mu.Lock()
	cur, ok := a.tokens.cache[key]
	a.tokens.mu.Unlock()
	if ok && !force && cur.expires.After(now.Add(time.Minute)) {
		return cur.token, nil
	}
	tok, ttl, err := a.refresh(ctx, c, s)
	if err != nil {
		a.tokens.forget(key)
		return "", err
	}
	a.tokens.mu.Lock()
	a.tokens.cache[key] = accessToken{token: tok, expires: now.Add(ttl)}
	a.tokens.mu.Unlock()
	return tok, nil
}

// refresh swaps the slot's refresh token for an access token. The endpoint's body is never echoed: it can hold
// credentials. A refused grant is AUTH_FAILED (not retryable); anything else a retryable network or upstream error.
func (a *Adapter) refresh(ctx context.Context, c Credential, s Slot) (string, time.Duration, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {c.ClientID}, "refresh_token": {s.RefreshToken}}
	if c.ClientSecret != "" {
		form.Set("client_secret", c.ClientSecret)
	}
	if len(c.Scopes) > 0 {
		form.Set("scope", strings.Join(c.Scopes, " "))
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, &provider.Error{Code: provider.CodeRequestFailed}
	}
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	req.Header.Set("user-agent", userAgent)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", 0, &provider.Error{Code: provider.CodeNetworkError, Retryable: true, Cause: "token endpoint unreachable"}
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(raw, &body)
	switch {
	case resp.StatusCode == http.StatusOK && body.AccessToken != "" && printable(body.AccessToken) && len(body.AccessToken) <= 65536:
		ttl := time.Duration(body.ExpiresIn) * time.Second
		if ttl < time.Minute || ttl > 24*time.Hour {
			ttl = time.Hour
		}
		return body.AccessToken, ttl, nil
	case refusedGrant[body.Error] || resp.StatusCode == http.StatusUnauthorized:
		return "", 0, &provider.Error{Code: provider.CodeAuthFailed, HTTPStatus: resp.StatusCode, Cause: "refresh refused: " + safeWord(body.Error)}
	case resp.StatusCode == http.StatusTooManyRequests:
		return "", 0, &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: resp.StatusCode, Retryable: true}
	case resp.StatusCode >= 500:
		return "", 0, &provider.Error{Code: provider.CodeUpstreamError, HTTPStatus: resp.StatusCode, Retryable: true}
	}
	return "", 0, &provider.Error{Code: provider.CodeBadResponse, HTTPStatus: resp.StatusCode, Cause: "token endpoint"}
}

// safeWord is an OAuth error code when it is one (letters and underscores), else "".
func safeWord(s string) string {
	if len(s) > 40 {
		return ""
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && r != '_' {
			return ""
		}
	}
	return s
}

// identity is who a slot's Google account is: its stable subject and its email, when the grant may read them ("" and
// nil error when it may not: an identity is not needed to send).
func (a *Adapter) identity(ctx context.Context, token string) (sub, email string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.userinfoURL, nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("user-agent", userAgent)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", ""
	}
	var body struct {
		Sub   string `json:"sub"`
		Email string `json:"email"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) != nil {
		return "", ""
	}
	if len(body.Sub) > 64 || !printableOrEmpty(body.Sub) {
		body.Sub = ""
	}
	if len(body.Email) > 254 || !printableOrEmpty(body.Email) {
		body.Email = ""
	}
	return body.Sub, body.Email
}
