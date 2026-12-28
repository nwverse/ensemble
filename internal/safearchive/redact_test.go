package safearchive

import (
	"bytes"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

// Fake credentials, one of each kind, put together at run time so that no scanner takes this file for a leak.
func fakeSecrets() map[string]string {
	a := strings.Repeat("aB3dE5fG7h", 5)
	return map[string]string{
		"private_key":            "-----BEGIN " + "PRIVATE KEY-----\n" + a + "\n-----END " + "PRIVATE KEY-----",
		"aws_access_key":         "AK" + "IA" + strings.Repeat("Z9Y8", 4),
		"google_api_key":         "AI" + "za" + a[:35],
		"google_oauth_secret":    "GOC" + "SPX-" + a,
		"anthropic_api_key":      "sk-" + "ant-" + a,
		"openai_api_key":         "sk-" + "proj-" + a,
		"github_token":           "gh" + "o_" + a,
		"gitlab_token":           "gl" + "pat-" + a,
		"slack_token":            "xo" + "xb-" + a,
		"stripe_key":             "rk" + "_live_" + a,
		"groq_api_key":           "gs" + "k_" + a,
		"oauth_refresh_token":    "\"refresh_token\" :\r\n \"1/" + "/" + a,
		"ensemble_gateway_token": "eg" + "w_at_" + a,
	}
}

func TestSecretSpansCoverEveryKind(t *testing.T) {
	all := fakeSecrets()
	if len(all) != len(secretPatterns) {
		t.Fatalf("%d fakes for %d patterns", len(all), len(secretPatterns))
	}
	for kind, s := range all {
		b := []byte("a " + s + " z")
		spans := FindSecretSpans(b)
		if len(spans) != 1 || !slices.Contains(spans[0].Kinds, kind) || spans[0].Start != 2 || spans[0].End != 2+len(s) {
			t.Errorf("%s: %+v", kind, spans)
		}
		if !slices.Contains(FindSecrets(b), kind) || RedactSecrets(string(b)) != "a [redacted] z" {
			t.Errorf("%s: %v %q", kind, FindSecrets(b), RedactSecrets(string(b)))
		}
	}
}

func TestRedactPrivateKeys(t *testing.T) {
	const line = "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo"
	begin, end := "-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----"
	for _, c := range []struct{ name, in, want string }{
		{"block", "a\n" + begin + "\n" + line + "\n" + end + "\nb", "a\n[redacted]\nb"},
		{"no END", "a\n" + begin + "\n" + line + "\n", "a\n[redacted]"},
		{"BEGIN twice", "a " + begin + "\n" + begin + "\n" + line + "\n" + end + " b", "a [redacted] b"},
		{"END of another kind", "a " + begin + line + "-----END EC PRIVATE KEY-----" + line + end + " b", "a [redacted] b"},
		{"kinds nested", "a " + begin + "-----BEGIN PRIVATE KEY-----" + end + line + "-----END PRIVATE KEY----- b", "a [redacted] b"},
		{"END only", "x: 1\n" + line + "\n" + line[:9] + "==\n" + end + "\nb", "x: 1\n[redacted]\nb"},
		{"END only, CRLF", "x: 1\r\n  " + line + "\r\n  " + end + "\r\nb", "x: 1\r\n  [redacted]\r\nb"},
		{"END only, diff", "@@ -1 +1 @@\n " + line + "\n-" + line + "\n+" + line + "\n " + end, "@@ -1 +1 @@\n [redacted]"},
		{"END only, literals", "x(\"" + line + "\\n\" +\n\t\"" + line + "\\n\" +\n\t\"" + end + "\")", "[redacted]\")"},
		{"END after a block", begin + "\n" + line + end + "\n+" + line + "\n+" + end + "!", "[redacted]\n[redacted]!"},
		{"END only, words before", "alpha\nbeta gamma\n" + end, "alpha\nbeta gamma\n" + end},
		{"END only, code before", "if x {\n\treturn\n}\nreturn strings.HasSuffix(s, \"" + end + "\")", "if x {\n\treturn\n}\nreturn strings.HasSuffix(s, \"" + end + "\")"},
		{"END named in code", "strings.HasSuffix(s, \"" + end + "\")", "strings.HasSuffix(s, \"" + end + "\")"},
		{"public", "-----BEGIN PUBLIC KEY-----\n" + line + "\n-----END PUBLIC KEY-----", "-----BEGIN PUBLIC KEY-----\n" + line + "\n-----END PUBLIC KEY-----"},
	} {
		if got := RedactSecrets(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// What tells whether there is a private key has not changed: its BEGIN line.
	if k := FindSecrets([]byte(line + "\n" + end)); len(k) != 0 {
		t.Errorf("END only: %v", k)
	}
	if k := FindSecrets([]byte(begin)); !slices.Equal(k, []string{"private_key"}) {
		t.Errorf("BEGIN only: %v", k)
	}
}

// TestRedactPrivateKeyTail: a patch that starts inside a key still shows its END line, however the lines are written.
func TestRedactPrivateKeyTail(t *testing.T) {
	a, b, c := strings.Repeat("aB3dE5fG", 8), strings.Repeat("Zy9Xw7Vu", 8), strings.Repeat("Qr5St6Uv", 2)+"Q=="
	end := "-----END " + "RSA PRIVATE KEY-----"
	for _, f := range []string{"%s\n", " %s\r\n", "+  %s\n", "# %s\n", "+// %s\n", "  * %s\n", "> %s\n", " \"%s\\n\" \\\n", " \"%s\\n\" +\n",
		"'%s\\n' .\n", "%s\\n", "%s\\\\n", "%s\\u000a", "%s<br>\n", "%s&#13;\n", "12: %s\n", "%s\\\n", "sb.append(\"%s\\n\");\n",
		" const x = \"%s\"\n", "echo %s >> k\n", "%s ", "%s\n\n"} {
		for _, body := range [][]string{{a, b, c}, {b, c}, {a, b}, {b}} {
			var in strings.Builder
			in.WriteString("@@ -30,5 +30,5 @@\n")
			for _, l := range append(body, end) {
				in.WriteString(strings.Replace(f, "%s", l, 1))
			}
			in.WriteString("after\n")
			got := RedactSecrets(in.String())
			for _, l := range body {
				if strings.Contains(got, l[:8]) || !strings.HasPrefix(got, "@@ -30,5 +30,5 @@\n") || !strings.HasSuffix(got, "after\n") {
					t.Fatalf("%q: %q", in.String(), got)
				}
			}
		}
	}
	for _, in := range []string{a + "\n# n\n# n\n# n\n" + b + "\n# n\n# n\n# n\n" + c + "\n" + end, // comments between
		a + "\n-Qr5S\n-=AbCd\n+Tu6V\n+=EfGh\n " + end, a + "\n+<<<<<<< HEAD\n " + c + "\n+=======\n+" + c + "\n+>>>>>>> topic\n " + end,
		"-aBdEKisxhpesSYhk\n-aBdEwwhZitsPrYrk\n-jYyV\n-" + end, "-aBdEOJZUYJjTkRlk\n-aBdEJZUYJjTkRlkF\n-aB3dE5fG7hJ9kL2m\n-" + end, "aBdE/uTC\\/IqQedDynm\\/JAgedd\\/IbsZmyq\n" + b + "\n" + end,
		"-\t\"Qr5S5fG7hJ=\\n\" +\n-\t\"" + end, "Qr5S5fG7hJ==%0A" + end,
		"aB3dE5fG\\u002b" + a + "\\n" + b + "\\n" + end, "aBdE/fGaBdE/fGaBdEfG\n" + b + "\n" + end,
		a + "\n" + b + "\n" + c + end, a + b + c + end, "# " + c + "\n# " + end, c + end, c + "\n=AbCd\n" + end} {
		if got := RedactSecrets(in); strings.Contains(got, "Qr5S") || strings.Contains(got, "aB3") || strings.Contains(got, "aBdE") {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// TestRedactOverlappingKeys: a second key that starts inside the first match and ends after it is hidden to its end.
func TestRedactOverlappingKeys(t *testing.T) {
	first := "AI" + "za" + strings.Repeat("x", 24)
	second := "AI" + "za" + strings.Repeat("y", 6) + "-" + strings.Repeat("z", 28)
	if got := RedactSecrets("k=" + first + "-" + second + ";"); got != "k=[redacted];" {
		t.Fatalf("%q", got)
	}
}

// TestFindSecretsAsBefore: looking for a literal first must not change what a pattern finds.
func TestFindSecretsAsBefore(t *testing.T) {
	var parts []string
	for _, s := range fakeSecrets() {
		parts = append(parts, s, s[:len(s)/2], s[len(s)/2:])
	}
	slices.Sort(parts)
	parts = append(parts, " ", "\n", "_", "-", "x", "sk-", "é")
	rnd := rand.New(rand.NewSource(1))
	for range 3000 {
		var b []byte
		for range 1 + rnd.Intn(6) {
			b = append(b, parts[rnd.Intn(len(parts))]...)
		}
		var want []string
		spans := FindSecretSpans(b)
		for _, p := range secretPatterns {
			ms := p.re.FindAllIndex(b, -1)
			if ms != nil {
				want = append(want, p.Kind)
			}
			for _, m := range ms {
				if !slices.ContainsFunc(spans, func(s SecretSpan) bool { return s.Start <= m[0] && s.End >= m[1] && slices.Contains(s.Kinds, p.Kind) }) {
					t.Fatalf("%s %v of %q is not in %+v", p.Kind, m, b, spans)
				}
			}
		}
		if got := FindSecrets(b); !slices.Equal(got, want) {
			t.Fatalf("%q: %v, want %v", b, got, want)
		}
		for i, s := range spans {
			if s.Start >= s.End || s.End > len(b) || i > 0 && s.Start < spans[i-1].End {
				t.Fatalf("%q: spans %+v", b, spans)
			}
		}
	}
}

// TestSecretSpansLargeInput: the time grows with the size of the text, whatever is in it. The limit is far above what a
// linear search needs, race detector included, and far below what a quadratic one does.
func TestSecretSpansLargeInput(t *testing.T) {
	const size = 1 << 20
	fakes := fakeSecrets()
	for name, unit := range map[string]string{
		"plain": "lorem ipsum dolor\n", "base64": strings.Repeat("QUJD", 16) + "\n", "one line": "QUJD",
		"BEGIN": "-----BEGIN PRIVATE KEY-----\n", "END": "-----END PRIVATE KEY-----\n", "tails": "QUJD\n-----END RSA PRIVATE KEY-----\n",
		"BEGIN and other END": "-----BEGIN RSA PRIVATE KEY-----\n-----END PRIVATE KEY-----\n",
		"prefixes":            "sk-ant-", "google": "AIza-", "spaces, END": strings.Repeat(" ", size/2) + strings.Repeat(strings.Repeat("a", 17)+".", size/36-3) + "-----END PRIVATE KEY-----", "one line, END": strings.Repeat("a", size-40) + "-----END PRIVATE KEY-----", "refresh": `"refresh_token" : `, "tokens": fakes["github_token"] + " " + fakes["google_api_key"] + "-",
		"keys": fakes["private_key"] + "\n",
	} {
		b := bytes.Repeat([]byte(unit), size/len(unit))
		start := time.Now()
		spans := FindSecretSpans(b)
		_, _ = RedactSpans(b, spans, 0, len(b))
		d := time.Since(start)
		t.Logf("%-20s %7d spans %v", name, len(spans), d.Round(time.Millisecond))
		if d > 30*time.Second {
			t.Errorf("%s took %v", name, d)
		}
	}
}
