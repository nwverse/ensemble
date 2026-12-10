package mcpgw

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func (f *fakeGitHub) lastIfNoneMatch() string {
	rs := f.requests()
	if len(rs) == 0 {
		return ""
	}
	return rs[len(rs)-1].Header.Get("If-None-Match")
}

func ghRead(t *testing.T, e *env, at string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	args["repo"] = "fake/repo"
	return structured(t, e.call(at, ToolGHFileRead, args))
}

func TestGitHubFileReadETagConditional(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["a.txt"] = []byte("hello world")
	f.files["n.txt"] = []byte("no blob sha")
	f.shas["n.txt"] = "not-a-hex-sha"
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")

	// Every read carries a stable etag and keeps sha.
	sc, isErr := ghRead(t, e, at, map[string]any{"path": "a.txt"})
	if isErr || sc["etag"] != "sha:"+fakeSHA || sc["sha"] != fakeSHA || sc["text"] != "hello world" {
		t.Fatalf("plain: %v", sc)
	}
	if f.lastIfNoneMatch() != "" {
		t.Fatal("an unconditional read sent If-None-Match")
	}

	// Unchanged: not_modified, no content, still the untrusted envelope; the tag went upstream quoted.
	before := f.contentsReads()
	sc, isErr = ghRead(t, e, at, map[string]any{"path": "a.txt", "if_none_match": "sha:" + fakeSHA})
	if isErr || sc["not_modified"] != true || sc["etag"] != "sha:"+fakeSHA || sc["sha"] != fakeSHA || sc["untrusted_agent_output"] != true ||
		sc["text"] != nil || sc["data"] != nil || sc["source"].(map[string]any)["path"] != "a.txt" {
		t.Fatalf("not modified: %v", sc)
	}
	if f.contentsReads()-before != 1 || f.lastIfNoneMatch() != `"`+fakeSHA+`"` {
		t.Fatalf("upstream: %d %q", f.contentsReads()-before, f.lastIfNoneMatch())
	}

	// GitHub's own 304 answers the same way.
	f.honor304 = true
	sc, isErr = ghRead(t, e, at, map[string]any{"path": "a.txt", "if_none_match": "sha:" + fakeSHA, "start_line": 1})
	if isErr || sc["not_modified"] != true || sc["etag"] != "sha:"+fakeSHA || sc["text"] != nil {
		t.Fatalf("304: %v", sc)
	}
	// Changed (another etag): the content, with the new etag.
	sc, isErr = ghRead(t, e, at, map[string]any{"path": "a.txt", "if_none_match": "sha:" + sha40("0123")})
	if isErr || sc["not_modified"] != nil || sc["text"] != "hello world" || sc["etag"] != "sha:"+fakeSHA {
		t.Fatalf("changed: %v", sc)
	}

	// No usable blob sha: the etag is the content's SHA-256, compared by the gateway (never sent upstream).
	sum := sha256.Sum256([]byte("no blob sha"))
	want := "sha256:" + hex.EncodeToString(sum[:])
	sc, _ = ghRead(t, e, at, map[string]any{"path": "n.txt"})
	if sc["etag"] != want {
		t.Fatalf("fallback etag: %v", sc)
	}
	sc, _ = ghRead(t, e, at, map[string]any{"path": "n.txt", "if_none_match": want})
	if sc["not_modified"] != true || sc["text"] != nil || f.lastIfNoneMatch() != "" {
		t.Fatalf("fallback conditional: %v %q", sc, f.lastIfNoneMatch())
	}

	// Bad tags and misplaced fields are refused before anything is sent.
	before = len(f.requests())
	for _, args := range []map[string]any{
		{"path": "a.txt", "if_none_match": `W/"abc"`},
		{"path": "a.txt", "if_none_match": "sha:XYZ"},
		{"paths": []string{"a.txt"}, "if_none_match": "sha:" + fakeSHA},
		{"path": "a.txt", "if_none_match_by_path": map[string]any{"a.txt": "sha:" + fakeSHA}},
		{"paths": []string{"a.txt"}, "if_none_match_by_path": map[string]any{"b.txt": "sha:" + fakeSHA}},
		{"paths": []string{"a.txt"}, "if_none_match_by_path": map[string]any{"a.txt": "nope"}},
	} {
		if c := errCode(t, e.call(at, ToolGHFileRead, mergeRepo(args))); c != toolErrInvalid {
			t.Fatalf("%v: %s", args, c)
		}
	}
	if len(f.requests()) != before {
		t.Fatal("a refused call reached GitHub")
	}
	// The allowlist still comes first.
	if c := errCode(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "other/repo", "path": "a.txt", "if_none_match": "sha:" + fakeSHA})); c != toolErrRepo {
		t.Fatalf("allowlist: %s", c)
	}
}

// sha40 pads a short hex to a 40-character blob sha.
func sha40(h string) string { return h + strings.Repeat("0", 40-len(h)) }

func mergeRepo(m map[string]any) map[string]any {
	m["repo"] = "fake/repo"
	return m
}

func TestGitHubFileReadBatchConditional(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["same.txt"] = []byte(strings.Repeat("s", 100))
	f.shas["same.txt"] = sha40("5a5e")
	f.files["new1.txt"] = []byte("0123456789")
	f.shas["new1.txt"] = sha40("0001")
	f.files["new2.txt"] = []byte("abcdefghij")
	f.shas["new2.txt"] = sha40("0002")
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")

	// 20 bytes of budget: exactly the two changed files; the unchanged one costs none of it.
	sc, isErr := ghRead(t, e, at, map[string]any{"paths": []string{"same.txt", "new1.txt", "new2.txt"},
		"max_total_bytes": 20, "if_none_match_by_path": map[string]any{"same.txt": "sha:" + sha40("5a5e"), "new1.txt": "sha:" + sha40("ffff")}})
	if isErr || sc["truncated"] != false || sc["returned_bytes"].(float64) != 20 || sc["not_modified"].(float64) != 1 ||
		sc["github_reads"].(float64) != 3 {
		t.Fatalf("batch: %v", sc)
	}
	files := batchFiles(t, sc)
	if files[0]["not_modified"] != true || files[0]["text"] != nil || files[0]["etag"] != "sha:"+sha40("5a5e") || files[0]["untrusted_agent_output"] != true {
		t.Fatalf("unchanged: %v", files[0])
	}
	if files[1]["text"] != "0123456789" || files[1]["etag"] != "sha:"+sha40("0001") || files[2]["text"] != "abcdefghij" {
		t.Fatalf("changed: %v", files)
	}

	// Budget used up: an unconditional file is skipped unread; a conditional one is still checked, and an unchanged
	// one still answers not_modified.
	sc, _ = ghRead(t, e, at, map[string]any{"paths": []string{"new1.txt", "new2.txt", "same.txt"}, "max_total_bytes": 10,
		"if_none_match_by_path": map[string]any{"same.txt": "sha:" + sha40("5a5e")}})
	files = batchFiles(t, sc)
	if files[1]["skipped"] != true || files[2]["not_modified"] != true || sc["github_reads"].(float64) != 2 {
		t.Fatalf("over budget: %v", sc)
	}
	// ... and a changed one says so with its etag, without content.
	sc, _ = ghRead(t, e, at, map[string]any{"paths": []string{"new1.txt", "same.txt"}, "max_total_bytes": 10,
		"if_none_match_by_path": map[string]any{"same.txt": "sha:" + sha40("0bad")}})
	files = batchFiles(t, sc)
	if files[1]["skipped"] != true || files[1]["etag"] != "sha:"+sha40("5a5e") || files[1]["text"] != nil || sc["truncated"] != true {
		t.Fatalf("changed over budget: %v", files[1])
	}
}

func TestGitHubFileReadLines(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["five.txt"] = []byte("l1\nl2\nl3\nl4\nl5\n")
	f.files["long.txt"] = []byte(strings.Repeat("é", 20) + "\nshort\n")
	f.files["secret.txt"] = []byte("a\nkey = ghp_0123456789abcdefghij0123456789abcdef\nb\n")
	f.files["bin"] = []byte{0, 1, 2, '\n'}
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")

	sc, isErr := ghRead(t, e, at, map[string]any{"path": "five.txt", "start_line": 2, "end_line": 3})
	if isErr || sc["text"] != "l2\nl3\n" || sc["start_line"].(float64) != 2 || sc["end_line"].(float64) != 3 ||
		sc["total_lines"].(float64) != 5 || sc["next_start_line"].(float64) != 4 || sc["eof"] != false || sc["etag"] != "sha:"+fakeSHA ||
		sc["offset"].(float64) != 3 || sc["next_offset"].(float64) != 9 {
		t.Fatalf("2-3: %v", sc)
	}
	sc, _ = ghRead(t, e, at, map[string]any{"path": "five.txt", "start_line": 4})
	if sc["text"] != "l4\nl5\n" || sc["eof"] != true || sc["next_start_line"] != nil {
		t.Fatalf("4-: %v", sc)
	}
	// max_bytes keeps whole lines and says where to go on.
	sc, _ = ghRead(t, e, at, map[string]any{"path": "five.txt", "start_line": 1, "max_bytes": 7})
	if sc["text"] != "l1\nl2\n" || sc["end_line"].(float64) != 2 || sc["next_start_line"].(float64) != 3 || sc["hint"] == nil {
		t.Fatalf("budget: %v", sc)
	}
	// A line longer than max_bytes is cut on a rune boundary, with the offset to continue it.
	sc, _ = ghRead(t, e, at, map[string]any{"path": "long.txt", "start_line": 1, "max_bytes": 5})
	if sc["text"] != "éé" || sc["line_truncated"] != true || sc["next_offset"].(float64) != 4 || sc["next_start_line"].(float64) != 2 {
		t.Fatalf("long line: %v", sc)
	}
	// Past the end: empty and eof.
	sc, _ = ghRead(t, e, at, map[string]any{"path": "five.txt", "start_line": 9})
	if sc["text"] != "" || sc["eof"] != true || sc["total_lines"].(float64) != 5 {
		t.Fatalf("past end: %v", sc)
	}
	// Redacted like any text.
	sc, _ = ghRead(t, e, at, map[string]any{"path": "secret.txt", "start_line": 2, "end_line": 2})
	if strings.Contains(sc["text"].(string), "ghp_") || sc["redacted_secret_kinds"] == nil || sc["untrusted_agent_output"] != true {
		t.Fatalf("redaction: %v", sc)
	}
	// Refused: binary, mixed selectors, bad ranges, lines in a batch.
	if c := errCode(t, e.call(at, ToolGHFileRead, mergeRepo(map[string]any{"path": "bin", "start_line": 1}))); c != toolErrInvalid {
		t.Fatalf("binary: %s", c)
	}
	before := len(f.requests())
	for _, args := range []map[string]any{
		{"path": "five.txt", "start_line": 1, "offset": 0},
		{"path": "five.txt", "end_line": 2},
		{"path": "five.txt", "start_line": 3, "end_line": 2},
		{"path": "five.txt", "start_line": 0},
		{"path": "five.txt", "start_line": 1, "outline": true},
		{"path": "five.txt", "symbol": "x", "outline": true},
		{"paths": []string{"five.txt"}, "start_line": 1},
		{"paths": []string{"five.txt"}, "symbol": "x"},
		{"path": "five.txt", "outline": true},
		{"path": "a.go", "symbol": "has space"},
	} {
		if c := errCode(t, e.call(at, ToolGHFileRead, mergeRepo(args))); c != toolErrInvalid {
			t.Fatalf("%v: %s", args, c)
		}
	}
	if len(f.requests()) != before {
		t.Fatal("a refused call reached GitHub")
	}
}

const outlineGoSrc = `package demo

// Token is ghp_0123456789abcdefghij0123456789abcdef
func Token() string { return "x" } // ghp_0123456789abcdefghij0123456789abcdef

type Store struct{}

func (s *Store) Get(id int) string {
	return "get"
}

func Get() {}
`

func TestGitHubFileReadOutlineAndSymbol(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["pkg/a.go"] = []byte(outlineGoSrc)
	f.files["web/b.ts"] = []byte("export function hello(name: string) {\n  return name;\n}\nexport const k = 1;\n")
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")

	sc, isErr := ghRead(t, e, at, map[string]any{"path": "pkg/a.go", "outline": true})
	if isErr || sc["language"] != "go" || sc["symbol_count"].(float64) != 4 || sc["total_lines"].(float64) != 12 ||
		sc["etag"] != "sha:"+fakeSHA || sc["untrusted_agent_output"] != true || sc["text"] != nil {
		t.Fatalf("outline: %v", sc)
	}
	syms := sc["symbols"].([]any)
	first := syms[0].(map[string]any)
	if first["name"] != "Token" || first["kind"] != "function" || first["start_line"].(float64) != 4 ||
		strings.Contains(first["signature"].(string), "ghp_") {
		t.Fatalf("outline symbol (signatures redacted): %v", first)
	}
	// A small max_bytes cuts the outline and says so.
	sc, _ = ghRead(t, e, at, map[string]any{"path": "pkg/a.go", "outline": true, "max_bytes": 150})
	if sc["outline_truncated"] != true || len(sc["symbols"].([]any)) >= 4 {
		t.Fatalf("outline cut: %v", sc)
	}

	// symbol: just that declaration's lines.
	sc, isErr = ghRead(t, e, at, map[string]any{"path": "pkg/a.go", "symbol": "Store.Get"})
	if isErr || sc["text"] != "func (s *Store) Get(id int) string {\n\treturn \"get\"\n}\n" || sc["start_line"].(float64) != 8 ||
		sc["end_line"].(float64) != 10 || sc["ambiguous"] != nil {
		t.Fatalf("symbol: %v", sc)
	}
	// Two of that name: the first, and every candidate.
	sc, _ = ghRead(t, e, at, map[string]any{"path": "pkg/a.go", "symbol": "Get"})
	if sc["ambiguous"] != true || len(sc["matches"].([]any)) != 2 || sc["start_line"].(float64) != 8 {
		t.Fatalf("ambiguous: %v", sc)
	}
	if c := errCode(t, e.call(at, ToolGHFileRead, mergeRepo(map[string]any{"path": "pkg/a.go", "symbol": "Nope"}))); c != toolErrNotFound {
		t.Fatalf("missing symbol: %s", c)
	}

	// A batch of outlines.
	sc, isErr = ghRead(t, e, at, map[string]any{"paths": []string{"pkg/a.go", "web/b.ts", "README.md"}, "outline": true})
	files := batchFiles(t, sc)
	if isErr || files[0]["language"] != "go" || files[1]["language"] != "typescript" || itemErrCode(files[2]) != toolErrInvalid ||
		sc["github_reads"].(float64) != 2 {
		t.Fatalf("batch outline: %v", sc)
	}
	b := files[1]["symbols"].([]any)
	if len(b) != 2 || b[0].(map[string]any)["name"] != "hello" || b[0].(map[string]any)["end_line"].(float64) != 3 {
		t.Fatalf("ts outline: %v", b)
	}
}
