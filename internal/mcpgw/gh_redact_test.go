package mcpgw

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// Fake credentials, put together at run time so that no scanner takes this file for a leak.
var (
	fakeGHToken   = "gh" + "p_" + strings.Repeat("A1b2C3d4E5", 4)
	fakeAWSKey    = "AK" + "IA" + strings.Repeat("Z9Y8", 4)
	fakeGoogleKey = "AI" + "za" + strings.Repeat("Qw3-r", 7)
	fakeKeyLine   = strings.Repeat("QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo", 2)
)

// fakePEM is a private key block of n body lines, each line starting with indent and ending with eol.
func fakePEM(label, indent, eol string, n int) string {
	return indent + "-----BEGIN " + label + "PRIVATE KEY-----" + eol + strings.Repeat(indent+fakeKeyLine+eol, n) +
		indent + "-----END " + label + "PRIVATE KEY-----"
}

func mustNotLeak(t *testing.T, what, got string) {
	t.Helper()
	for _, s := range []string{fakeGHToken, fakeAWSKey, fakeGoogleKey, fakeKeyLine} {
		for i := 0; i+12 <= len(s); i++ {
			if strings.Contains(got, s[i:i+12]) {
				t.Fatalf("%s returned a credential (or a part of one): %.300q", what, got)
			}
		}
	}
}

// TestFileReadRedactsAcrossPages is issue 143: a token that a page boundary cuts in two came back in halves.
func TestFileReadRedactsAcrossPages(t *testing.T) {
	t.Run("small pages", func(t *testing.T) {
		content := []byte("config:\n  token: " + fakeGHToken + "\n")
		f := ghFile{sha: "x", etag: "e", content: content}
		var got strings.Builder
		for off := int64(0); off < int64(len(content)); {
			out, _, err := renderFile("o/r", "main", "c.yml", f, readMode{kind: "bytes", off: off}, 16)
			if err != nil {
				t.Fatal(err)
			}
			got.WriteString(out["text"].(string))
			off = out["next_offset"].(int64)
		}
		mustNotLeak(t, "paging", got.String())
	})
	t.Run("default page", func(t *testing.T) {
		content := []byte(strings.Repeat("x", defaultFileBytes-20) + "\ntoken=" + fakeGHToken + "\n")
		f := ghFile{sha: "x", etag: "e", content: content}
		a, _, _ := renderFile("o/r", "main", "c.txt", f, readMode{kind: "bytes"}, defaultFileBytes)
		b, _, _ := renderFile("o/r", "main", "c.txt", f, readMode{kind: "bytes", off: a["next_offset"].(int64)}, defaultFileBytes)
		mustNotLeak(t, "page 1", a["text"].(string))
		mustNotLeak(t, "page 2", b["text"].(string))
		for i, p := range []map[string]any{a, b} {
			if fmt.Sprint(p["redacted_secret_kinds"]) != "[github_token]" {
				t.Fatalf("page %d kinds: %v", i+1, p["redacted_secret_kinds"])
			}
		}
	})
	t.Run("cut line", func(t *testing.T) {
		f := ghFile{sha: "x", etag: "e", content: []byte("config:\n  token: " + fakeGHToken + "\n")}
		out, _, _ := renderFile("o/r", "main", "c.yml", f, readMode{kind: "lines", start: 2}, 20)
		if out["text"] != "  token: [redacted]" || out["line_truncated"] != true || out["next_offset"] != 28 {
			t.Fatalf("%v", out)
		}
	})
}

// TestReadsRedactPrivateKeyBody is issue 164: only the BEGIN line of a private key was replaced.
func TestReadsRedactPrivateKeyBody(t *testing.T) {
	key := fakePEM("RSA ", "", "\n", 1) + "\n"
	f := ghFile{sha: "x", etag: "e", content: []byte(key)}
	out, _, _ := renderFile("o/r", "main", "id_rsa", f, readMode{kind: "bytes"}, 1<<20)
	if out["text"] != "[redacted]\n" || fmt.Sprint(out["redacted_secret_kinds"]) != "[private_key]" {
		t.Errorf("file: %v", out)
	}
	if got := clipText("see the key:\n"+key, 10000); got != "see the key:\n[redacted]\n" {
		t.Errorf("clipText: %q", got)
	}
}

// redactCase is a file as alternating plain text and credentials (plain[0], secret[0], plain[1], ...).
type redactCase struct {
	name          string
	plain, secret []string
}

func (c redactCase) content() string {
	var b strings.Builder
	for i, p := range c.plain {
		b.WriteString(p)
		if i < len(c.secret) {
			b.WriteString(c.secret[i])
		}
	}
	return b.String()
}

func redactCases() []redactCase {
	return []redactCase{
		{"token", []string{"a: ", "\nb: 中文é\n"}, []string{fakeGHToken}},
		{"neighbours", []string{"x ", ",", " ", "\n", "\nend\n"}, []string{fakeGHToken, fakeAWSKey, fakeGoogleKey, fakePEM("", "", "\n", 3)}},
		{"key then token", []string{"", "", ""}, []string{fakePEM("OPENSSH ", "", "\n", 2), fakeGHToken}},
		{"token in a key", []string{"k\n", "\nend"}, []string{"-----BEGIN PRIVATE KEY-----\n" + fakeGHToken + "\n" + fakeKeyLine + "\n-----END PRIVATE KEY-----"}},
		{"CRLF", []string{"one\r\n", "\r\nt=", "\r\ntwo\r\n"}, []string{fakePEM("EC ", "", "\r\n", 3), fakeGHToken}},
		{"indented", []string{"key: |\n  ", "\nafter: 1\n"}, []string{strings.TrimLeft(fakePEM("RSA ", "  ", "\n", 3), " ")}},
		{"escaped", []string{`{"k":"`, `\n","v":1}`}, []string{strings.ReplaceAll(fakePEM("", "", "\n", 3), "\n", `\n`)}},
		{"no END", []string{"before\n"}, []string{"-----BEGIN PGP PRIVATE KEY BLOCK-----\n\n" + strings.Repeat(fakeKeyLine+"\n", 4)}},
		{"two keys", []string{"", "\nmiddle\n", "\n"}, []string{fakePEM("", "", "\n", 1), fakePEM("RSA ", "", "\n", 2)}},
		{"other END first", []string{"", "\nrest\n"}, []string{"-----BEGIN RSA PRIVATE KEY-----\n-----END PRIVATE KEY-----\n" + fakeKeyLine + "\n-----END RSA PRIVATE KEY-----"}},
	}
}

// TestFileReadReassembled reads files in pieces in every way and checks that the pieces, put together again, are the file
// without its credentials, with every offset counted in the file's own bytes.
func TestFileReadReassembled(t *testing.T) {
	rnd := rand.New(rand.NewSource(143164))
	for _, c := range redactCases() {
		t.Run(c.name, func(t *testing.T) {
			src := c.content()
			f := ghFile{sha: "x", etag: "e", content: []byte(src)}
			want := strings.Join(c.plain, "")
			total := int64(len(src))
			check := func(how, got string) {
				t.Helper()
				mustNotLeak(t, how, got)
				if got = strings.ReplaceAll(got, "[redacted]", ""); got != want {
					t.Fatalf("%s: got %q, want %q", how, got, want)
				}
			}
			bytesRead := func(how string, size func() int) {
				t.Helper()
				var got strings.Builder
				for off := int64(0); off < total; {
					n := size()
					out, used, err := renderFile("o/r", "", "f.txt", f, readMode{kind: "bytes", off: off}, n)
					if err != nil {
						t.Fatal(err)
					}
					next := out["next_offset"].(int64)
					if next == off { // a character longer than max_bytes
						continue
					}
					if out["offset"] != off || out["total_bytes"] != total || next > min(off+int64(n), total) ||
						next < min(off+int64(n), total)-3 || used != int(next-off) || out["eof"] != (next == total) {
						t.Fatalf("%s at %d: %v", how, off, out)
					}
					got.WriteString(out["text"].(string))
					off = next
				}
				check(how, got.String())
			}
			bytesRead("whole", func() int { return maxFileBytes })
			if !strings.Contains(src, "中") {
				bytesRead("byte by byte", func() int { return 1 })
			}
			for range 200 {
				bytesRead("random pages", func() int { return 1 + rnd.Intn(60) })
			}
			for _, max := range []int{4, 30, maxFileBytes} { // line by line, a long line continued by offset
				var got strings.Builder
				at := int64(0)
				for k := 1; k <= len(sourceLines([]byte(src))); k++ {
					out, _, err := renderFile("o/r", "", "f.txt", f, readMode{kind: "lines", start: k, end: k}, max)
					if err != nil {
						t.Fatal(err)
					}
					if out["offset"] != int(at) || out["total_bytes"] != total {
						t.Fatalf("line %d: %v", k, out)
					}
					got.WriteString(out["text"].(string))
					at = int64(out["next_offset"].(int))
					for lineEnd := at + int64(strings.IndexByte(src[at:]+"\n", '\n')) + 1; out["line_truncated"] == true && at < min(lineEnd, total); {
						more, _, _ := renderFile("o/r", "", "f.txt", f, readMode{kind: "bytes", off: at}, min(max, int(min(lineEnd, total)-at)))
						got.WriteString(more["text"].(string))
						at = more["next_offset"].(int64)
					}
				}
				check(fmt.Sprintf("lines, max_bytes %d", max), got.String())
			}
		})
	}
}

// TestBinaryReadRefusesPartOfCredential: base64 of a chunk that holds any part of a credential is not returned.
func TestBinaryReadRefusesPartOfCredential(t *testing.T) {
	for _, secret := range []string{fakeGHToken, fakePEM("", "", "\n", 3)} {
		head, tail := "\x00\x01head ", " tail\xff"
		content := []byte(head + secret + tail)
		f := ghFile{sha: "x", etag: "e", content: content}
		for off := range content {
			for _, n := range []int{1, 10} {
				out, _, err := renderFile("o/r", "", "f.bin", f, readMode{kind: "bytes", off: int64(off)}, n)
				inside := off < len(head)+len(secret) && off+n > len(head)
				if (err != nil) != inside {
					t.Fatalf("offset %d, %d bytes: %v %v", off, n, out, err)
				}
			}
		}
	}
}

// TestOutlineAndSymbolRedactSplitKey: a signature is one line, and a line in the middle of a key does not show that it is.
func TestOutlineAndSymbolRedactSplitKey(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	for name, decl := range map[string]string{"a.ts": "const %s = %q;\n", "a.go": "var %s = %q\n", "a.kt": "val %s = %q\n", "a.swift": "let %s = %q\n"} {
		src := ""
		if name == "a.go" {
			src = "package a\n"
		}
		src += fmt.Sprintf(decl, "first", "x") + fmt.Sprintf(decl, "head", "-----BEGIN PRIVATE KEY-----") + fmt.Sprintf(decl, "body", fakeKeyLine) +
			fmt.Sprintf(decl, "tail", "-----END PRIVATE KEY-----") + fmt.Sprintf(decl, "last", fakeGHToken)
		f.files[name] = []byte(src)
	}
	f.files["a.py"] = []byte("PEM = '''\n" + fakePEM("", "", "\n", 1) + "'''\ndef last(a='" + fakeGHToken + "'):\n  return '" + fakeAWSKey + "'\n")
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")
	for name := range f.files {
		one, isErr := ghRead(t, e, at, map[string]any{"path": name, "outline": true})
		many, isErr2 := ghRead(t, e, at, map[string]any{"paths": []string{name}, "outline": true})
		if isErr || isErr2 {
			t.Fatalf("%s: %v %v", name, one, many)
		}
		b, _ := json.Marshal([]any{one, many})
		mustNotLeak(t, name+" outline", string(b))
		if !strings.Contains(string(b), `"name":"last"`) {
			t.Fatalf("%s: %s", name, b)
		}
		for _, s := range []string{"body", "last"} {
			if name == "a.py" && s == "body" {
				continue
			}
			sc, isErr := ghRead(t, e, at, map[string]any{"path": name, "symbol": s})
			b, _ := json.Marshal(sc)
			if isErr || !strings.Contains(sc["text"].(string), "[redacted]") {
				t.Fatalf("%s %s: %s", name, s, b)
			}
			mustNotLeak(t, name+" symbol "+s, string(b))
		}
	}
}

// TestBatchReadRedacts: a batch cuts its files at max_bytes and max_total_bytes.
func TestBatchReadRedacts(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["a"] = []byte("0123456789" + "\n" + fakeGHToken + "\n")
	f.files["b"] = []byte(fakePEM("", "", "\n", 3) + "\n")
	f.files["c"] = []byte("\x00 " + fakeGHToken)
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")
	for _, n := range []int{20, 40, 60, 200} {
		sc, _ := ghRead(t, e, at, map[string]any{"paths": []string{"a", "b", "c"}, "max_bytes": n, "max_total_bytes": 2*n + 25})
		b, _ := json.Marshal(sc)
		mustNotLeak(t, fmt.Sprintf("batch %d", n), string(b))
		files := batchFiles(t, sc)
		if files[0]["next_offset"].(float64) != float64(min(n, len(f.files["a"]))) || files[1]["text"] == "" || itemErrCode(files[2]) != toolErrBlocked {
			t.Fatalf("batch %d: %s", n, b)
		}
	}
}

// TestIssuePRTreeReadsRedact covers every text of issues, pull requests and trees, whole and where it is clipped.
func TestIssuePRTreeReadsRedact(t *testing.T) {
	key := fakePEM("RSA ", "", "\n", 3)
	sha := strings.Repeat("0123456789", 4)
	// around puts each credential across the clip limit, and before it.
	around := func(limit int) []string {
		var out []string
		for _, s := range []string{fakeGHToken, key, fakeAWSKey} {
			out = append(out, s+" after", strings.Repeat("é", limit-10)+" "+s+" after", strings.Repeat("é", limit-5)+" "+s)
		}
		return out
	}
	patches := append(around(maxGHPatchRunes),
		"@@ -0,0 +1,5 @@\n+"+strings.ReplaceAll(key, "\n", "\n+"),
		"@@ -9,3 +9,3 @@ x\n "+fakeKeyLine+"\n-"+fakeKeyLine+"\n+"+fakeKeyLine+"\n -----END RSA PRIVATE KEY-----\n end",
		" -----BEGIN RSA PRIVATE KEY-----\n-"+fakeKeyLine+"\n------END RSA PRIVATE KEY-----\n+"+fakeKeyLine+"\n+-----END RSA PRIVATE KEY-----\n\\ No newline at end of file",
		"@@ -1,2 +1,3 @@\n -----BEGIN RSA PRIVATE KEY-----\n+"+fakeKeyLine+"\n "+fakeKeyLine)
	var issues, comments, files, statuses, runs, tree []map[string]any
	for _, s := range around(maxGHTitleRunes) {
		issues = append(issues, map[string]any{"number": 1, "title": s, "body": s, "state": "open",
			"base": map[string]any{"ref": "b/" + s}, "head": map[string]any{"ref": "h/" + s, "sha": sha}})
	}
	for _, s := range around(50) {
		issues = append(issues, map[string]any{"number": 1, "labels": []map[string]any{{"name": s}}})
	}
	for _, s := range around(maxGHCommentRunes) {
		comments = append(comments, map[string]any{"body": s})
	}
	for _, s := range patches {
		files = append(files, map[string]any{"filename": "src/a", "patch": s})
	}
	for _, s := range []string{fakeGHToken, strings.Repeat("d/", maxRepoPathLen/2-10) + fakeGHToken} {
		files = append(files, map[string]any{"filename": s})
		tree = append(tree, map[string]any{"name": s, "path": s, "type": "blob"})
	}
	for _, s := range append(around(100), around(200)...) {
		statuses = append(statuses, map[string]any{"context": s, "description": s})
		runs = append(runs, map[string]any{"name": s})
	}

	read := func(t *testing.T, tool string, answers map[string]any, args map[string]any) {
		t.Helper()
		e := newEnv(t)
		e.withGitHub("").answers = answers
		at := e.l1("acct_a")
		e.grant("acct_a", "fake/repo")
		args["repo"] = "fake/repo"
		sc, isErr := structured(t, e.call(at, tool, args))
		b, _ := json.Marshal(sc)
		if isErr || !strings.Contains(string(b), "[red") { // the marker itself may be clipped
			t.Fatalf("%.300s", b)
		}
		mustNotLeak(t, tool, string(b))
	}
	for _, kind := range []string{"issue", "pull_request"} {
		list, item := "/issues", "/issues/1"
		if kind == "pull_request" {
			list, item = "/pulls", "/pulls/1"
		}
		t.Run(kind+" list", func(t *testing.T) {
			read(t, ToolGHIssuePRRead, map[string]any{list: issues}, map[string]any{"kind": kind})
		})
		t.Run(kind+" body", func(t *testing.T) {
			for _, s := range around(maxGHBodyRunes) {
				read(t, ToolGHIssuePRRead, map[string]any{item: map[string]any{"number": 1, "body": s}}, map[string]any{"kind": kind, "number": 1})
			}
		})
	}
	t.Run("comments", func(t *testing.T) {
		read(t, ToolGHIssuePRRead, map[string]any{"/issues/1/comments": comments}, map[string]any{"kind": "issue", "number": 1, "section": "comments"})
	})
	t.Run("files", func(t *testing.T) {
		read(t, ToolGHIssuePRRead, map[string]any{"/pulls/1/files": files}, map[string]any{"kind": "pull_request", "number": 1, "section": "files"})
	})
	t.Run("checks", func(t *testing.T) {
		read(t, ToolGHIssuePRRead, map[string]any{"/pulls/1": map[string]any{"number": 1, "head": map[string]any{"sha": sha}},
			"/commits/" + sha + "/status": map[string]any{"statuses": statuses}, "/commits/" + sha + "/check-runs": map[string]any{"check_runs": runs}},
			map[string]any{"kind": "pull_request", "number": 1, "section": "checks"})
	})
	t.Run("tree", func(t *testing.T) {
		read(t, ToolGHRepoTree, map[string]any{"/contents": tree}, map[string]any{})
		read(t, ToolGHRepoTree, map[string]any{"/git/trees/HEAD": map[string]any{"tree": tree}}, map[string]any{"recursive": true})
	})
}

// TestOutlineNamesRedactCutToken: identifiers end at a "-", so a name could be the first part of a token.
func TestOutlineNamesRedactCutToken(t *testing.T) {
	part := "AI" + "za" + strings.Repeat("Qw3rT", 6)
	for name, src := range map[string]string{"a.ts": "class " + part + "-abcd {\n  run() {\n  }\n}\n", "b.ts": "namespace app." + part + "-abcd {\n  function f() {\n  }\n}\n",
		"c.ts": "function $" + part + "-abcd() {}\n", "b.swift": "extension Foo." + part + "-abcd {\n  func run() {\n  }\n}\n", "a.py": "def " + part + "-abcd():\n  pass\n",
		"a.kt": "val " + part + "-abcd = 1\n", "a.swift": "let " + part + "-abcd = 1\n", "a.go": "package a\nfunc " + part + "-abcd() {}\n"} {
		out, _, err := renderFile("o/r", "", name, ghFile{content: []byte(src)}, readMode{kind: "outline"}, maxFileBytes)
		b, _ := json.Marshal(out)
		if err != nil || !strings.Contains(string(b), `"name":"[redacted]"`) || strings.Contains(string(b), part[:12]) {
			t.Errorf("%s: %s %v", name, b, err)
		}
	}
}

// TestOutlineKeepsNamesLikeTokenPrefix: a name that only shares a token's fixed prefix is a name.
func TestOutlineKeepsNamesLikeTokenPrefix(t *testing.T) {
	src := "const k = '" + "github" + "_pat_" + strings.Repeat("aB3dE5fG7h", 4) + "';\nfunction github_path(a) {\n}\n"
	out, _, err := renderFile("o/r", "", "a.js", ghFile{content: []byte(src)}, readMode{kind: "symbol", symbol: "github_path"}, maxFileBytes)
	if err != nil || out["text"] != "function github_path(a) {\n}\n" {
		t.Fatalf("%v %v", out, err)
	}
}
