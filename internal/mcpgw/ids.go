package mcpgw

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"strings"
)

// randomToken is n random bytes, base64url without padding, after prefix.
func randomToken(prefix string, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("mcpgw: crypto/rand: " + err.Error())
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// codeAlphabet is Crockford-style base32 without the letters people misread (no I, L, O, U).
var codeAlphabet = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// randomCode is n random bytes in codeAlphabet: what a person types.
func randomCode(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("mcpgw: crypto/rand: " + err.Error())
	}
	return codeAlphabet.EncodeToString(b)
}

// newID is a row id: prefix and 16 random bytes in lower-case base32.
func newID(prefix string) string {
	return prefix + strings.ToLower(randomCode(10))
}
