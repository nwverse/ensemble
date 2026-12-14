package gemininative

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestParseCredentialSpellings(t *testing.T) {
	single := `{"client_id":"` + testClient + `","client_secret":"sec","refresh_token":"1//tok-a"}`
	c, err := ParseCredential(single, "", "")
	if err != nil || len(c.Accounts) != 1 || c.Accounts[0].RefreshToken != "1//tok-a" || c.ClientSecret != "sec" {
		t.Fatalf("%v %v", c, err)
	}
	// gemini-app2api's state.json as it is: its API keys are dropped, disabled accounts too.
	state := `{"version":3,"profile":{"clientId":"` + testClient + `","clientSecret":"sec","scopes":["openid","https://www.googleapis.com/auth/gemini"]},
		"accounts":[{"id":"a1","label":"a@example.com","refreshToken":"1//tok-a","enabled":true},
		            {"id":"a2","label":"b@example.com","refreshToken":"1//tok-b","enabled":false},
		            {"id":"a3","email":"c@example.com","refreshToken":"1//tok-c"}],
		"keys":[{"label":"k","key":"sk-gateway-secret"}]}`
	c, err = ParseCredential(state, "", "")
	if err != nil || len(c.Accounts) != 2 || c.Accounts[1].Label != "c@example.com" || len(c.Scopes) != 2 {
		t.Fatalf("%v %v", c, err)
	}
	enc := c.Encode()
	if strings.Contains(enc, "sk-gateway-secret") || strings.Contains(enc, "tok-b") || !strings.Contains(enc, `"v":1`) {
		t.Fatalf("encoded %s", enc)
	}
	back, err := ParseCredential(enc, "", "")
	if err != nil || back.fingerprint() != c.fingerprint() {
		t.Fatalf("round trip %v", err)
	}
	// A credential without a client takes the club's configured one.
	c, err = ParseCredential(`{"refresh_token":"1//x"}`, testClient, "s")
	if err != nil || c.ClientID != testClient {
		t.Fatalf("%v %v", c, err)
	}
}

func TestParseCredentialRefusesWithoutQuotingTheSecret(t *testing.T) {
	cases := map[string]string{
		"not json":     "1//plain-token",
		"no client":    `{"refresh_token":"1//secret-a"}`,
		"bad client":   `{"client_id":"evil.example","refresh_token":"1//secret-a"}`,
		"no token":     `{"client_id":"` + testClient + `"}`,
		"spaces":       `{"client_id":"` + testClient + `","refresh_token":"1// secret-a"}`,
		"twice":        `{"client_id":"` + testClient + `","accounts":[{"refresh_token":"secret-a"},{"refresh_token":"secret-a"}]}`,
		"bad scope":    `{"client_id":"` + testClient + `","refresh_token":"secret-a","scopes":["https://evil.example/x"]}`,
		"too many":     `{"client_id":"` + testClient + `","accounts":[` + strings.Repeat(`{"refresh_token":"secret-x"},`, 0) + manyAccounts(9) + `]}`,
		"bad secret":   `{"client_id":"` + testClient + `","client_secret":"a b","refresh_token":"secret-a"}`,
		"empty object": `{}`,
	}
	for name, raw := range cases {
		_, err := ParseCredential(raw, "", "")
		if provider.CodeOf(err) != "INVALID_CREDENTIAL" {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error()+provider.CauseOf(err), "secret-") {
			t.Errorf("%s: error quotes the credential: %v", name, err)
		}
	}
}

func manyAccounts(n int) string {
	var parts []string
	for i := range n {
		parts = append(parts, fmt.Sprintf(`{"refresh_token":"secret-%d"}`, i))
	}
	return strings.Join(parts, ",")
}

func TestCredentialNeverFormatsATokenAndPins(t *testing.T) {
	c, _ := ParseCredential(cred("alice-token", "bob-token"), "", "")
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%v %+v %#v", c, c, c), fmt.Sprint(c.Accounts), fmt.Sprintf("%#v", c.Accounts[0])} {
		if strings.Contains(s, "alice-token") || strings.Contains(s, "s3cret") {
			t.Fatalf("formatted a secret: %s", s)
		}
	}
	a := New(Options{})
	pinned, changed := a.PinCredential(cred("alice"), "google:sub-alice")
	if !changed || !strings.Contains(pinned, `"account":"google:sub-alice"`) {
		t.Fatalf("%s", pinned)
	}
	if again, changed := a.PinCredential(pinned, "google:sub-alice"); changed || again != pinned {
		t.Fatal("pinning is idempotent")
	}
	if same, changed := a.PinCredential("garbage", "x"); changed || same != "garbage" {
		t.Fatal("an unreadable credential is left alone")
	}
}

func TestPoolRoundRobinAndRests(t *testing.T) {
	p := newPool()
	c, _ := ParseCredential(cred("a", "b", "c"), "", "")
	now := time.Unix(100, 0)
	first, _ := p.order(c, "m", now)
	second, _ := p.order(c, "m", now)
	if first[0].RefreshToken != "a" || second[0].RefreshToken != "b" || len(first) != 3 {
		t.Fatalf("%v %v", first, second)
	}
	p.rest(c.Accounts[0], "m", now, time.Minute)
	p.rest(c.Accounts[1], "", now, time.Hour)
	p.rest(c.Accounts[0], "m", now, time.Second) // never shortens
	slots, wait := p.order(c, "m", now)
	if len(slots) != 1 || slots[0].RefreshToken != "c" || wait != 0 {
		t.Fatalf("%v %v", slots, wait)
	}
	if slots, _ := p.order(c, "other", now); len(slots) != 2 {
		t.Fatalf("quota is per model, sign-in is not: %v", slots)
	}
	p.rest(c.Accounts[2], "m", now, 30*time.Second)
	if slots, wait := p.order(c, "m", now); len(slots) != 0 || wait != 30*time.Second {
		t.Fatalf("%v %v", slots, wait)
	}
	if slots, _ := p.order(c, "m", now.Add(2*time.Minute)); len(slots) != 2 {
		t.Fatalf("rests end: %v", slots)
	}
	p.clear(c.Accounts[2], "m")
}

func TestPromptKeepsTheNewestTurnsThatFit(t *testing.T) {
	if Prompt(nil, "hi") != "hi" {
		t.Fatal("a first message is sent alone")
	}
	big := strings.Repeat("x", historyBytes/2+1)
	got := Prompt([]provider.Turn{{Role: "user", Text: "old " + big}, {Role: "assistant", Text: "new " + big}}, "q")
	if strings.Contains(got, "old ") || !strings.Contains(got, "[Assistant]\nnew ") {
		t.Fatal("the oldest turn that does not fit is dropped")
	}
}
