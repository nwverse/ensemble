package gemininative

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
)

// A gemini_native credential is JSON the owner pastes once; the vault keeps it encrypted (AES-256-GCM) and nothing
// here ever logs, formats or answers a token. Three spellings are read:
//
//   - Ensemble's own, which PinCredential rewrites every other spelling into:
//     {"v":1,"client_id":"…","client_secret":"…","scopes":[…],"accounts":[{"label":"…","refresh_token":"…"}]}
//   - one account: {"client_id":"…","client_secret":"…","refresh_token":"…"}
//   - gemini-app2api's state.json, as it is: {"profile":{"clientId","clientSecret","scopes"},"accounts":[{"label",
//     "refreshToken","enabled"}]} (its gateway API keys and everything else are dropped; disabled accounts too).
//
// client_id/client_secret may be left out when the club is configured with them (Options.ClientID): Ensemble ships
// none of its own.

// MaxAccounts bounds the Google accounts one credential pools.
const MaxAccounts = 8

var (
	clientIDRe = regexp.MustCompile(`^[0-9]{1,32}-[a-z0-9]{1,64}\.apps\.googleusercontent\.com$`)
	scopeRe    = regexp.MustCompile(`^(https://www\.googleapis\.com/auth/[A-Za-z0-9._/-]{1,128}|openid|email|profile)$`)
)

// Slot is one Google account of a credential.
type Slot struct {
	Label        string `json:"label,omitempty"`
	RefreshToken string `json:"refresh_token"`
}

// Credential is a parsed gemini_native credential.
type Credential struct {
	V            int      `json:"v"`
	ClientID     string   `json:"client_id,omitempty"`
	ClientSecret string   `json:"client_secret,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	Accounts     []Slot   `json:"accounts"`
	// Account is the remote account it was paired as (PinCredential), "" before.
	Account string `json:"account,omitempty"`
}

// String never shows a token.
func (c Credential) String() string { return "gemininative.Credential(" + c.fingerprint() + ")" }

// GoString keeps %#v from printing the tokens.
func (c Credential) GoString() string { return c.String() }

func (s Slot) String() string   { return "gemininative.Slot(" + s.id() + ")" }
func (s Slot) GoString() string { return s.String() }

// id is the slot's name in memory and logs: a short hash of its refresh token, never the token.
func (s Slot) id() string {
	sum := sha256.Sum256([]byte("gemini_native/slot\x00" + s.RefreshToken))
	return hex.EncodeToString(sum[:6])
}

func (c Credential) fingerprint() string {
	h := sha256.New()
	h.Write([]byte("gemini_native/cred\x00" + c.ClientID))
	for _, s := range c.Accounts {
		h.Write([]byte{0})
		h.Write([]byte(s.RefreshToken))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

func badCredential(cause string) error {
	return &provider.Error{Code: "INVALID_CREDENTIAL", Cause: cause}
}

// ParseCredential reads a pasted or stored credential, with defaultClientID/defaultSecret for one that names no
// OAuth client. The error never quotes what was pasted.
func ParseCredential(raw, defaultClientID, defaultSecret string) (Credential, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 256<<10 || !strings.HasPrefix(raw, "{") {
		return Credential{}, badCredential("not a JSON object")
	}
	var in struct {
		ClientID     string   `json:"client_id"`
		ClientSecret string   `json:"client_secret"`
		Scopes       []string `json:"scopes"`
		RefreshToken string   `json:"refresh_token"`
		Account      string   `json:"account"`
		Accounts     []struct {
			Label        string `json:"label"`
			Email        string `json:"email"`
			RefreshToken string `json:"refresh_token"`
			RefreshCamel string `json:"refreshToken"`
			Enabled      *bool  `json:"enabled"`
		} `json:"accounts"`
		Profile *struct {
			ClientID     string   `json:"clientId"`
			ClientSecret string   `json:"clientSecret"`
			Scopes       []string `json:"scopes"`
		} `json:"profile"`
	}
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return Credential{}, badCredential("not valid JSON")
	}
	c := Credential{V: 1, ClientID: strings.TrimSpace(in.ClientID), ClientSecret: strings.TrimSpace(in.ClientSecret),
		Scopes: in.Scopes, Account: in.Account}
	if in.Profile != nil {
		if c.ClientID == "" {
			c.ClientID, c.ClientSecret = strings.TrimSpace(in.Profile.ClientID), strings.TrimSpace(in.Profile.ClientSecret)
		}
		if len(c.Scopes) == 0 {
			c.Scopes = in.Profile.Scopes
		}
	}
	if c.ClientID == "" {
		c.ClientID, c.ClientSecret = strings.TrimSpace(defaultClientID), strings.TrimSpace(defaultSecret)
	}
	if t := strings.TrimSpace(in.RefreshToken); t != "" {
		c.Accounts = append(c.Accounts, Slot{RefreshToken: t})
	}
	for _, a := range in.Accounts {
		if a.Enabled != nil && !*a.Enabled {
			continue
		}
		t := strings.TrimSpace(a.RefreshToken)
		if t == "" {
			t = strings.TrimSpace(a.RefreshCamel)
		}
		if t == "" {
			continue
		}
		label := strings.TrimSpace(a.Label)
		if label == "" {
			label = strings.TrimSpace(a.Email)
		}
		if len(label) > 120 {
			label = label[:120]
		}
		c.Accounts = append(c.Accounts, Slot{Label: label, RefreshToken: t})
	}
	switch {
	case c.ClientID == "":
		return Credential{}, badCredential("no OAuth client_id")
	case !clientIDRe.MatchString(c.ClientID):
		return Credential{}, badCredential("client_id is not a Google OAuth client id")
	case len(c.ClientSecret) > 256 || !printableOrEmpty(c.ClientSecret):
		return Credential{}, badCredential("client_secret is not printable")
	case len(c.Accounts) == 0:
		return Credential{}, badCredential("no refresh token")
	case len(c.Accounts) > MaxAccounts:
		return Credential{}, badCredential("too many accounts")
	case len(c.Scopes) > 32:
		return Credential{}, badCredential("too many scopes")
	}
	for _, s := range c.Scopes {
		if !scopeRe.MatchString(s) {
			return Credential{}, badCredential("a scope is not a Google OAuth scope")
		}
	}
	seen := map[string]bool{}
	for _, s := range c.Accounts {
		if len(s.RefreshToken) > 4096 || !printable(s.RefreshToken) {
			return Credential{}, badCredential("a refresh token is not printable")
		}
		if seen[s.RefreshToken] {
			return Credential{}, badCredential("the same account is in twice")
		}
		seen[s.RefreshToken] = true
	}
	return c, nil
}

func printableOrEmpty(s string) bool { return s == "" || printable(s) }

// Encode is the credential in Ensemble's own spelling: only what calling Google needs.
func (c Credential) Encode() string {
	c.V = 1
	c.Scopes = slices.Clone(c.Scopes)
	b, _ := json.Marshal(c)
	return string(b)
}
