package serve

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
)

// The tokenless Web Hub's local key (#128). A reverse proxy or port forwarder on the hub's own host that adds no
// forwarding header (nginx's bare `proxy_pass`, Go's httputil.ReverseProxy with Rewrite/SetURL, socat, ssh -R, ...)
// makes a remote caller's request look exactly like a local browser's: loopback peer, loopback Host, no proxy header.
// So, without -tokens, serve also requires a secret only the hub's owner sees: a random key made at every start,
// printed in the startup log's URL (`http://127.0.0.1:7655/?key=...`), never written to disk. Opening that URL sets an
// HttpOnly, SameSite=Strict cookie and redirects the key out of the address bar; scripts may send the key in
// LocalKeyHeader instead.
const (
	// LocalKeyParam is the query parameter of the startup URL that carries the local key.
	LocalKeyParam = "key"
	// LocalKeyHeader carries the local key on a scripted request (the Web UI uses the cookie).
	LocalKeyHeader = "X-Ensemble-Local-Key"
	// localKeyCookiePrefix starts the cookie's name; the rest is derived from the key, so hubs on other loopback
	// ports (cookies are not scoped by port) neither overwrite nor read each other's cookie.
	localKeyCookiePrefix = "ensemble_local_"
	// localKeyBytes is the local key's entropy.
	localKeyBytes = 32
)

// NewLocalKey is a fresh random local key (256 bits, base64url without padding).
func NewLocalKey() string {
	b := make([]byte, localKeyBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (it panics if the system has no randomness).
	return base64.RawURLEncoding.EncodeToString(b)
}

// localKey is a local key as the server keeps it: its hash and the name of its cookie.
type localKey struct {
	hash   [32]byte
	cookie string
}

func newLocalKey(key string) *localKey {
	h := sha256.Sum256([]byte(key))
	return &localKey{hash: h, cookie: localKeyCookiePrefix + hex.EncodeToString(h[:4])}
}

// match reports, in constant time, whether key is this local key.
func (k *localKey) match(key string) bool {
	if k == nil || key == "" {
		return false
	}
	h := sha256.Sum256([]byte(key))
	return subtle.ConstantTimeCompare(h[:], k.hash[:]) == 1
}

// carried reports whether r carries the local key, in LocalKeyHeader or in its cookie.
func (k *localKey) carried(r *http.Request) bool {
	if k == nil {
		return false
	}
	if v := strings.TrimSpace(r.Header.Get(LocalKeyHeader)); v != "" {
		return k.match(v)
	}
	c, err := r.Cookie(k.cookie)
	return err == nil && k.match(c.Value)
}

// setCookie sets the local key's cookie: for this hub's whole path, out of scripts' reach, never sent cross-site, and
// gone with the browser session (a restarted serve has another key anyway).
func (k *localKey) setCookie(w http.ResponseWriter, key string) {
	http.SetCookie(w, &http.Cookie{
		Name:     k.cookie,
		Value:    key,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// LocalURL is the Web Hub's URL at addr (host:port) carrying key, as the startup log prints it.
func LocalURL(addr, key string) string {
	u := "http://" + addr + "/"
	if key != "" {
		u += "?" + LocalKeyParam + "=" + key
	}
	return u
}
