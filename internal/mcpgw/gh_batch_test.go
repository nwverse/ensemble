package mcpgw

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// contentsReads counts the GETs the fake GitHub saw for file contents.
func (f *fakeGitHub) contentsReads() int {
	n := 0
	for _, r := range f.requests() {
		if strings.HasPrefix(r.URL.Path, "/repos/fake/repo/contents/") {
			n++
		}
	}
	return n
}

func batchFiles(t *testing.T, sc map[string]any) []map[string]any {
	t.Helper()
	raw, ok := sc["files"].([]any)
	if !ok {
		t.Fatalf("no files: %v", sc)
	}
	out := make([]map[string]any, len(raw))
	for i, v := range raw {
		out[i] = v.(map[string]any)
	}
	return out
}

func itemErrCode(it map[string]any) string {
	e, _ := it["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestGitHubFileReadBatch(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	var paths []string
	for i := 0; i < 8; i++ {
		p := fmt.Sprintf("f%d.txt", i)
		f.files[p] = []byte(fmt.Sprintf("file %d", i))
		paths = append(paths, p)
	}
	f.files["src/a.go"] = []byte("package a // token ghp_0123456789abcdefghij0123456789abcdef")
	f.files["img.png"] = []byte{0x89, 'P', 'N', 'G', 0, 1, 2}
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")

	// The single-file form is unchanged.
	sc, isErr := structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "path": "f0.txt"}))
	if isErr || sc["text"] != "file 0" || sc["untrusted_agent_output"] != true || sc["files"] != nil {
		t.Fatalf("single: %v", sc)
	}

	// Eight paths: eight envelopes, eight GETs.
	before := f.contentsReads()
	sc, isErr = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": paths}))
	if isErr {
		t.Fatalf("batch: %v", sc)
	}
	files := batchFiles(t, sc)
	if len(files) != 8 || sc["github_reads"].(float64) != 8 || sc["errors"].(float64) != 0 || sc["truncated"] != false {
		t.Fatalf("batch: %v", sc)
	}
	for i, it := range files {
		src := it["source"].(map[string]any)
		if it["untrusted_agent_output"] != true || it["text"] != fmt.Sprintf("file %d", i) || src["path"] != paths[i] || it["eof"] != true {
			t.Fatalf("item %d: %v", i, it)
		}
	}
	if got := f.contentsReads() - before; got != 8 {
		t.Fatalf("GETs: %d, want 8", got)
	}

	// Each file is redacted and wrapped on its own; binary stays base64.
	sc, _ = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": []string{"src/a.go", "img.png"}}))
	files = batchFiles(t, sc)
	if strings.Contains(files[0]["text"].(string), "ghp_") || files[0]["redacted_secret_kinds"] == nil {
		t.Fatalf("not redacted: %v", files[0])
	}
	if files[1]["encoding"] != "base64" || files[1]["binary"] != true || files[1]["untrusted_agent_output"] != true {
		t.Fatalf("binary: %v", files[1])
	}

	// One bad path among eight: it fails alone, sends nothing, costs nothing; the other seven are read.
	bad := append([]string(nil), paths[:7]...)
	bad = append(bad[:3], append([]string{"../etc/passwd"}, bad[3:]...)...)
	before = f.contentsReads()
	sc, isErr = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": bad}))
	if isErr {
		t.Fatalf("mixed batch: %v", sc)
	}
	files = batchFiles(t, sc)
	if len(files) != 8 || sc["errors"].(float64) != 1 || sc["github_reads"].(float64) != 7 {
		t.Fatalf("mixed batch: %v", sc)
	}
	if itemErrCode(files[3]) != toolErrBlocked || files[3]["text"] != nil {
		t.Fatalf("bad item: %v", files[3])
	}
	for i, it := range files {
		if i != 3 && (it["error"] != nil || it["text"] == nil) {
			t.Fatalf("item %d: %v", i, it)
		}
	}
	if got := f.contentsReads() - before; got != 7 {
		t.Fatalf("GETs: %d, want 7", got)
	}
	for _, r := range f.requests() {
		if strings.Contains(r.URL.Path, "passwd") || strings.Contains(r.URL.Path, "search") {
			t.Fatalf("sent %s", r.URL)
		}
	}

	// A missing file, a directory and a duplicate fail alone too.
	sc, _ = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": []string{"nope", "f0.txt", "f0.txt", ""}}))
	files = batchFiles(t, sc)
	if itemErrCode(files[0]) != toolErrNotFound || files[1]["text"] != "file 0" || itemErrCode(files[2]) != toolErrInvalid || itemErrCode(files[3]) != toolErrInvalid {
		t.Fatalf("errors: %v", files)
	}

	// Exactly one of path and paths; at most 8; the budget's bounds; offset only for a path.
	for _, args := range []map[string]any{
		{"repo": "fake/repo"},
		{"repo": "fake/repo", "path": "f0.txt", "paths": []string{"f1.txt"}},
		{"repo": "fake/repo", "paths": []string{}},
		{"repo": "fake/repo", "paths": append(paths, "f9.txt")},
		{"repo": "fake/repo", "paths": paths[:2], "max_total_bytes": 131073},
		{"repo": "fake/repo", "paths": paths[:2], "max_total_bytes": 0},
		{"repo": "fake/repo", "paths": paths[:2], "offset": 3},
		{"repo": "fake/repo", "path": "f0.txt", "max_total_bytes": 10},
	} {
		if code := errCode(t, e.call(at, ToolGHFileRead, args)); code != toolErrInvalid {
			t.Errorf("%v: %s", args, code)
		}
	}
	// Not on the allowlist: refused before any GET.
	before = f.contentsReads()
	if code := errCode(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "other/repo", "paths": paths})); code != toolErrRepo {
		t.Fatalf("allowlist: %s", code)
	}
	if f.contentsReads() != before {
		t.Fatal("a refused repository was read")
	}
}

func TestGitHubFileReadBatchBudget(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	f.files["a.txt"] = []byte(strings.Repeat("a", 100))
	f.files["b.txt"] = []byte(strings.Repeat("b", 100))
	f.files["c.txt"] = []byte(strings.Repeat("c", 100))
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")

	before := f.contentsReads()
	sc, isErr := structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo",
		"paths": []string{"a.txt", "b.txt", "c.txt"}, "max_total_bytes": 150}))
	if isErr {
		t.Fatalf("budget: %v", sc)
	}
	files := batchFiles(t, sc)
	if sc["truncated"] != true || sc["returned_bytes"].(float64) != 150 || sc["hint"] == nil || sc["github_reads"].(float64) != 2 {
		t.Fatalf("budget: %v", sc)
	}
	if files[0]["text"] != strings.Repeat("a", 100) || files[0]["truncated"] != nil {
		t.Fatalf("a: %v", files[0])
	}
	if files[1]["text"] != strings.Repeat("b", 50) || files[1]["truncated"] != true || files[1]["next_offset"].(float64) != 50 ||
		!strings.Contains(files[1]["hint"].(string), "offset=50") {
		t.Fatalf("b: %v", files[1])
	}
	if files[2]["truncated"] != true || files[2]["skipped"] != true || files[2]["text"] != nil {
		t.Fatalf("c: %v", files[2])
	}
	// The budget left nothing for c: no GET for it.
	if got := f.contentsReads() - before; got != 2 {
		t.Fatalf("GETs: %d, want 2", got)
	}
	// The hint works: continue b from its next_offset.
	sc, _ = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "path": "b.txt", "offset": 50}))
	if sc["text"] != strings.Repeat("b", 50) || sc["eof"] != true {
		t.Fatalf("continue: %v", sc)
	}
	// max_bytes still bounds each file: not eof, but not truncated by the budget either.
	sc, _ = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": []string{"a.txt"}, "max_bytes": 10}))
	files = batchFiles(t, sc)
	if files[0]["text"] != strings.Repeat("a", 10) || files[0]["eof"] != false || files[0]["truncated"] != nil || sc["truncated"] != false {
		t.Fatalf("max_bytes: %v", sc)
	}
}

func TestGitHubFileReadBatchRateLimit(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	var paths []string
	for i := 0; i < 8; i++ {
		p := fmt.Sprintf("f%d.txt", i)
		f.files[p] = []byte("x")
		paths = append(paths, p)
	}
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")
	// 7 batches of 8 = 56 GETs.
	for i := 0; i < 7; i++ {
		sc, _ := structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": paths}))
		if sc["errors"].(float64) != 0 {
			t.Fatalf("batch %d: %v", i, sc)
		}
	}
	// The 8th batch: GETs 57-60 go out, the 61st is refused, and nothing after it is sent.
	sc, _ := structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": paths}))
	files := batchFiles(t, sc)
	if sc["github_reads"].(float64) != 4 || sc["errors"].(float64) != 4 {
		t.Fatalf("over the rate: %v", sc)
	}
	for i, it := range files {
		if i < 4 && it["text"] != "x" {
			t.Fatalf("item %d: %v", i, it)
		}
		if i >= 4 && itemErrCode(it) != toolErrRateLimit {
			t.Fatalf("item %d: %v", i, it)
		}
	}
	if got := f.contentsReads(); got != ghReadsPerMin {
		t.Fatalf("GETs sent: %d, want %d", got, ghReadsPerMin)
	}
	// The account's budget is spent for every GitHub read, not only batches.
	if code := errCode(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "path": "f0.txt"})); code != toolErrRateLimit {
		t.Fatalf("single after: %s", code)
	}
	// A new minute: reads again.
	e.clock.Add(61e9)
	if _, isErr := structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": paths[:1]})); isErr {
		t.Fatal("refused after the window")
	}
}

func TestCallToolOutputBudget(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")
	// A recursive tree of 1000 entries with 1024-byte paths serializes to over 1 MiB.
	type entry struct {
		Path string `json:"path"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	var tree struct {
		Tree []entry `json:"tree"`
	}
	for i := 0; i < maxTreeEntries; i++ {
		p := fmt.Sprintf("%04d/", i) + strings.Repeat("p", maxRepoPathLen-5)
		tree.Tree = append(tree.Tree, entry{Path: p, Type: "blob", SHA: strings.Repeat("0", 40)})
	}
	f.tree, _ = json.Marshal(tree)
	res := e.call(at, ToolGHRepoTree, map[string]any{"repo": "fake/repo", "recursive": true, "max_entries": maxTreeEntries})
	sc, isErr := structured(t, res)
	if !isErr || sc["truncated"] != true || sc["max_bytes"].(float64) != maxToolOutputBytes ||
		sc["actual_bytes"].(float64) <= maxToolOutputBytes || sc["hint"] == nil || errCode(t, res) != toolErrQuota {
		t.Fatalf("over budget: %v", sc)
	}
	// The text content is the same valid JSON, and small.
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	var back map[string]any
	if err := json.Unmarshal([]byte(text), &back); err != nil || back["truncated"] != true || len(text) > 4096 {
		t.Fatalf("text content (%d bytes): %v %v", len(text), err, back)
	}
	// Asking for less fits.
	sc, isErr = structured(t, e.call(at, ToolGHRepoTree, map[string]any{"repo": "fake/repo", "recursive": true, "max_entries": 100}))
	if isErr || sc["count"].(float64) != 100 {
		t.Fatalf("under budget: %v", sc)
	}
}

// The tools' own largest legitimate answers stay under the outer budget, even with worst-case JSON escaping.
func TestCallToolOutputBudgetKeepsLargeReads(t *testing.T) {
	e := newEnv(t)
	f := e.withGitHub("")
	var paths []string
	for i := 0; i < 8; i++ {
		p := fmt.Sprintf("f%d.txt", i)
		f.files[p] = []byte(strings.Repeat("<\x01", maxFileBytes)) // each byte escapes to < / \u0001
		paths = append(paths, p)
	}
	f.files["bin"] = append([]byte{0}, make([]byte, maxFileBytes)...)
	at := e.l1("acct_a")
	e.grant("acct_a", "fake/repo")
	sc, isErr := structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "paths": paths,
		"max_bytes": maxFileBytes, "max_total_bytes": maxTotalBytes}))
	if isErr || sc["returned_bytes"].(float64) != maxTotalBytes {
		t.Fatalf("largest batch: %v", sc["error"])
	}
	sc, isErr = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "path": "f0.txt", "max_bytes": maxFileBytes}))
	if isErr || sc["next_offset"].(float64) != maxFileBytes {
		t.Fatalf("largest text read: %v", sc["error"])
	}
	sc, isErr = structured(t, e.call(at, ToolGHFileRead, map[string]any{"repo": "fake/repo", "path": "bin", "max_bytes": maxFileBytes}))
	if isErr || sc["binary"] != true {
		t.Fatalf("largest binary read: %v", sc["error"])
	}
}

func TestOversizeOutputIsValidJSON(t *testing.T) {
	for _, tool := range []string{ToolGHFileRead, ToolGHRepoTree, ToolGHIssuePRRead, ToolContextGet, ToolInboxPull, "x"} {
		b := oversizeOutput(tool, 2<<20, maxToolOutputBytes)
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil || m["truncated"] != true || m["hint"] == "" || m["tool"] != tool {
			t.Fatalf("%s: %v %s", tool, err, b)
		}
	}
}
