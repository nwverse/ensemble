package mcpgw

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// SessionTTL is how long an Mcp-Session-Id (protocol versions up to 2025-11-25) stays valid. Past it the client is
// answered 404 and initializes again, as the transport says.
const SessionTTL = 24 * time.Hour

// sessionClaims are what a session id carries. The gateway keeps no session table: the id is self-verifying (HMAC
// under a key kept in mcp-gateway.db), so any gateway process (or a restarted one) checks it alone.
type sessionClaims struct {
	Version  string `json:"v"`
	FamilyID string `json:"f"`
	ClientID string `json:"c"`
	Account  string `json:"a"`
	Issued   int64  `json:"i"`
	Expires  int64  `json:"e"`
}

var errBadSession = errors.New("unknown or expired session")

func (g *Gateway) mintSession(t Token, version string, now time.Time) string {
	c := sessionClaims{Version: version, FamilyID: t.FamilyID, ClientID: t.ClientID, Account: t.AccountID,
		Issued: now.Unix(), Expires: now.Add(SessionTTL).Unix()}
	payload, _ := json.Marshal(c)
	p := base64.RawURLEncoding.EncodeToString(payload)
	return p + "." + base64.RawURLEncoding.EncodeToString(g.sessionMAC(p))
}

func (g *Gateway) sessionMAC(payload string) []byte {
	m := hmac.New(sha256.New, g.sessionKey)
	m.Write([]byte("mcp-session-v1\x00" + payload))
	return m.Sum(nil)
}

// verifySession checks a session id's MAC, expiry, and that it belongs to the token presented with it.
func (g *Gateway) verifySession(id string, t Token, now time.Time) (sessionClaims, error) {
	p, sig, ok := strings.Cut(id, ".")
	if !ok || len(id) > 1024 {
		return sessionClaims{}, errBadSession
	}
	mac, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(mac, g.sessionMAC(p)) {
		return sessionClaims{}, errBadSession
	}
	raw, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return sessionClaims{}, errBadSession
	}
	var c sessionClaims
	if err := json.Unmarshal(raw, &c); err != nil {
		return sessionClaims{}, errBadSession
	}
	if now.Unix() >= c.Expires || c.FamilyID != t.FamilyID || c.ClientID != t.ClientID || c.Account != t.AccountID {
		return sessionClaims{}, errBadSession
	}
	return c, nil
}
