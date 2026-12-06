package mcpgw

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fakeSecret() string { return "gh" + "p_" + strings.Repeat("A1b2", 9) }

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (e *env) l1(account string) string {
	_, tok := e.connect(account, TierL1)
	return tok["access_token"].(string)
}

func (e *env) ticket(at, filename string, body []byte) map[string]any {
	e.t.Helper()
	sc, isErr := structured(e.t, e.call(at, ToolUploadTicket, map[string]any{"filename": filename, "size_bytes": len(body), "sha256": sum(body)}))
	if isErr {
		e.t.Fatalf("ticket: %v", sc)
	}
	return sc
}

func (e *env) put(url string, body io.Reader, size int64) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPut, strings.TrimPrefix(url, testIssuer), body)
	r.ContentLength = size
	if size < 0 {
		r.Header.Del("Content-Length")
	}
	return e.do(r)
}

func TestL0CannotUseL1Tools(t *testing.T) {
	e := newEnv(t)
	_, tok := e.connect("acct_a", TierL0)
	for _, tool := range []string{ToolPutText, ToolUploadTicket} {
		w := e.rpc(tok["access_token"].(string), map[string]string{"MCP-Protocol-Version": "2025-11-25"},
			map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool,
				"arguments": map[string]any{"rel_path": "a.txt", "content": "x"}}})
		m := decode(t, w)
		if m["error"] == nil || m["error"].(map[string]any)["code"].(float64) != -32602 {
			t.Fatalf("%s at L0: %v", tool, m)
		}
	}
	at := e.l1("acct_b")
	res := decode(t, e.rpc(at, map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}))["result"].(map[string]any)
	if n := len(res["tools"].([]any)); n != 8 { // 3 L0, 3 L0 GitHub reads, 2 L1
		t.Fatalf("L1 sees %d tools", n)
	}
}

func TestPutTextChecks(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	sc, isErr := structured(t, e.call(at, ToolPutText, map[string]any{"task_id": "t1", "rel_path": "docs/plan.md", "content": "# 计划\nhello"}))
	if isErr {
		t.Fatalf("put: %v", sc)
	}
	id := sc["artifact_id"].(string)
	p := filepath.Join(ArtifactDir(e.gw.cfg.StagingDir, "acct_a", id), "files", "docs", "plan.md")
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", err, fi)
	}
	// Readable back through context_get by its artifact id, by its owner only.
	got, _ := structured(t, e.call(at, ToolContextGet, map[string]any{"ref_id": id}))
	if !strings.Contains(got["text"].(string), "计划") {
		t.Fatalf("context_get: %v", got)
	}
	other := e.l1("acct_b")
	if c := errCode(t, e.call(other, ToolContextGet, map[string]any{"ref_id": id})); c != toolErrNotFound {
		t.Fatalf("cross-account read: %s", c)
	}
	for _, c := range []struct {
		path, content, code string
	}{
		{"../escape.md", "x", toolErrBlocked},
		{"a/../../escape.md", "x", toolErrBlocked},
		{"/etc/cron.d/x", "x", toolErrBlocked},
		{`a\b.md`, "x", toolErrBlocked},
		{".vscode/settings.json", "{}", toolErrBlocked},
		{"repo/.git/hooks/pre-commit", "x", toolErrBlocked},
		{".mcp.json", "{}", toolErrBlocked},
		{"proj/.claude/settings.json", "{}", toolErrBlocked},
		{".envrc", "x", toolErrBlocked},
		{"x.quarantined", "x", toolErrInvalid},
		{"ok.md", "token=" + fakeSecret(), toolErrBlocked},
		{"big.md", strings.Repeat("a", MaxTextBytes+1), toolErrInvalid},
		{"", "x", toolErrInvalid},
	} {
		if got := errCode(t, e.call(at, ToolPutText, map[string]any{"rel_path": c.path, "content": c.content})); got != c.code {
			t.Errorf("%q: %s, want %s", c.path, got, c.code)
		}
	}
	if _, err := os.Stat(filepath.Join(e.dir, "escape.md")); err == nil {
		t.Fatal("escaped")
	}
	// Exactly 64 KiB is fine.
	if _, isErr := structured(t, e.call(at, ToolPutText, map[string]any{"rel_path": "max.md", "content": strings.Repeat("a", MaxTextBytes)})); isErr {
		t.Fatal("64 KiB refused")
	}
}

func TestQuotaPerAccount(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	ctx := context.Background()
	if err := e.store.putArtifactWithin(ctx, Artifact{ArtifactID: "art_fill", AccountID: "acct_a", Kind: KindFile, Name: "fill",
		SizeBytes: 1, StoredBytes: AccountQuotaBytes - 10, SHA256: sum(nil)}, AccountQuotaBytes, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if c := errCode(t, e.call(at, ToolPutText, map[string]any{"rel_path": "a.md", "content": strings.Repeat("a", 11)})); c != toolErrQuota {
		t.Fatalf("over quota: %s", c)
	}
	if c := errCode(t, e.call(at, ToolUploadTicket, map[string]any{"filename": "a.bin", "size_bytes": 11, "sha256": sum(nil)})); c != toolErrQuota {
		t.Fatalf("ticket over quota: %s", c)
	}
	if _, isErr := structured(t, e.call(at, ToolPutText, map[string]any{"rel_path": "a.md", "content": strings.Repeat("a", 10)})); isErr {
		t.Fatal("within quota refused")
	}
	// Another account's quota is its own.
	if _, isErr := structured(t, e.call(e.l1("acct_b"), ToolPutText, map[string]any{"rel_path": "a.md", "content": "x"})); isErr {
		t.Fatal("acct_b refused")
	}
}

func TestTicketsReserveQuotaAndAreCapped(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	// Five 200 MiB tickets fit in 1 GiB; the sixth does not.
	for i := 0; i < 5; i++ {
		if _, isErr := structured(t, e.call(at, ToolUploadTicket, map[string]any{"filename": "a.bin", "size_bytes": MaxUploadBytes, "sha256": sum(nil)})); isErr {
			t.Fatalf("ticket %d refused", i)
		}
	}
	if c := errCode(t, e.call(at, ToolUploadTicket, map[string]any{"filename": "a.bin", "size_bytes": MaxUploadBytes, "sha256": sum(nil)})); c != toolErrQuota {
		t.Fatalf("sixth: %s", c)
	}
	// Unused tickets stop reserving when they expire.
	e.clock.Add(UploadTicketTTL + time.Second)
	for i := 0; i < maxPendingTickets; i++ {
		if _, isErr := structured(t, e.call(at, ToolUploadTicket, map[string]any{"filename": "s.bin", "size_bytes": 1, "sha256": sum(nil)})); isErr {
			t.Fatalf("small ticket %d refused", i)
		}
	}
	if c := errCode(t, e.call(at, ToolUploadTicket, map[string]any{"filename": "s.bin", "size_bytes": 1, "sha256": sum(nil)})); c != toolErrQuota {
		t.Fatalf("pending cap: %s", c)
	}
	for _, bad := range []map[string]any{
		{"filename": "dir/a.bin", "size_bytes": 1, "sha256": sum(nil)},
		{"filename": "https://example.com/a.bin", "size_bytes": 1, "sha256": sum(nil)},
		{"filename": ".mcp.json", "size_bytes": 1, "sha256": sum(nil)},
		{"filename": "..", "size_bytes": 1, "sha256": sum(nil)},
		{"filename": "a.bin", "size_bytes": MaxUploadBytes + 1, "sha256": sum(nil)},
		{"filename": "a.bin", "size_bytes": 0, "sha256": sum(nil)},
		{"filename": "a.bin", "size_bytes": 1, "sha256": "abc"},
		{"filename": "a.bin", "size_bytes": 1, "sha256": sum(nil), "url": "https://example.com/x"},
	} {
		if res := e.call(at, ToolUploadTicket, bad); func() bool { _, isErr := structured(t, res); return !isErr }() {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestUploadOneTimeChecked(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	body := []byte("hello, artifact\n")
	tk := e.ticket(at, "hello.txt", body)
	url := tk["upload_url"].(string)
	if !strings.HasPrefix(url, testIssuer+"/upload/egw_up_") || tk["method"] != "PUT" {
		t.Fatalf("ticket: %v", tk)
	}
	// The secret is stored only as a hash.
	if dbContains(t, e.store.db, strings.TrimPrefix(url, testIssuer+"/upload/")) {
		t.Fatal("ticket stored in clear")
	}
	if w := e.do(httptest.NewRequest(http.MethodGet, strings.TrimPrefix(url, testIssuer), nil)); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
	w := e.put(url, bytes.NewReader(body), int64(len(body)))
	if w.Code != http.StatusCreated {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	var res map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	got, err := os.ReadFile(filepath.Join(ArtifactDir(e.gw.cfg.StagingDir, "acct_a", res["artifact_id"].(string)), "files", "hello.txt"))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("stored: %v", err)
	}
	if a, err := e.store.Artifact(context.Background(), "acct_a", res["artifact_id"].(string)); err != nil || a.SHA256 != sum(body) {
		t.Fatalf("row: %v %+v", err, a)
	}
	// One time.
	if w := e.put(url, bytes.NewReader(body), int64(len(body))); w.Code != http.StatusNotFound {
		t.Fatalf("reuse: %d", w.Code)
	}
	// Five minutes.
	tk = e.ticket(at, "late.txt", body)
	e.clock.Add(UploadTicketTTL + time.Second)
	if w := e.put(tk["upload_url"].(string), bytes.NewReader(body), int64(len(body))); w.Code != http.StatusNotFound {
		t.Fatalf("expired: %d", w.Code)
	}
	// Size and digest, each burning the ticket.
	for _, c := range []struct {
		send []byte
		size int64
	}{
		{append(append([]byte{}, body...), 'x'), int64(len(body) + 1)}, // wrong Content-Length
		{append(append([]byte{}, body...), 'x'), -1},                   // chunked, too long
		{body[:5], -1},                          // chunked, too short
		{bytes.ToUpper(body), int64(len(body))}, // right size, wrong bytes
	} {
		tk := e.ticket(at, "x.txt", body)
		if w := e.put(tk["upload_url"].(string), bytes.NewReader(c.send), c.size); w.Code != http.StatusBadRequest {
			t.Fatalf("mismatch %q: %d %s", c.send, w.Code, w.Body.String())
		}
		if w := e.put(tk["upload_url"].(string), bytes.NewReader(body), int64(len(body))); w.Code != http.StatusNotFound {
			t.Fatalf("retry after failure: %d", w.Code)
		}
	}
	// Chunked with the right bytes is fine.
	tk = e.ticket(at, "chunked.txt", body)
	if w := e.put(tk["upload_url"].(string), io.MultiReader(bytes.NewReader(body[:3]), bytes.NewReader(body[3:])), -1); w.Code != http.StatusCreated {
		t.Fatalf("chunked: %d %s", w.Code, w.Body.String())
	}
	// Nothing half-written is left behind.
	if es, _ := os.ReadDir(filepath.Join(e.gw.cfg.StagingDir, ".incoming")); len(es) != 0 {
		t.Fatalf("incoming left: %d", len(es))
	}
	// A paused account cannot upload on a ticket it already holds.
	tk = e.ticket(at, "paused.txt", body)
	e.accts.set("acct_a", false)
	if w := e.put(tk["upload_url"].(string), bytes.NewReader(body), int64(len(body))); w.Code != http.StatusForbidden {
		t.Fatalf("paused: %d", w.Code)
	}
}

func makeZip(t *testing.T, files map[string][]byte) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, b := range files {
		w, _ := zw.Create(name)
		_, _ = w.Write(b)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUploadArchiveQuarantine(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	z := makeZip(t, map[string][]byte{
		"src/main.go":           []byte("package main\n"),
		".vscode/tasks.json":    []byte(`{"tasks":[]}`),
		".claude/settings.json": []byte("{}"),
		".git/config":           []byte("[core]"),
		"keys.txt":              []byte(fakeSecret()),
	})
	tk := e.ticket(at, "work.zip", z)
	w := e.put(tk["upload_url"].(string), bytes.NewReader(z), int64(len(z)))
	if w.Code != http.StatusCreated {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	var res map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res["kind"] != KindArchive {
		t.Fatalf("kind: %v", res)
	}
	out := filepath.Join(ArtifactDir(e.gw.cfg.StagingDir, "acct_a", res["artifact_id"].(string)), "extracted")
	for _, want := range []string{"src/main.go", ".vscode.quarantined/tasks.json", ".claude.quarantined/settings.json", ".git.quarantined/config", "keys.txt.quarantined"} {
		if _, err := os.Stat(filepath.Join(out, want)); err != nil {
			t.Errorf("%s missing", want)
		}
	}
	for _, gone := range []string{".vscode", ".claude", ".git", "keys.txt"} {
		if _, err := os.Lstat(filepath.Join(out, gone)); err == nil {
			t.Errorf("%s landed", gone)
		}
	}
	// A plain file with credentials is kept, renamed.
	b := []byte("cfg " + fakeSecret())
	tk = e.ticket(at, "env.txt", b)
	w = e.put(tk["upload_url"].(string), bytes.NewReader(b), int64(len(b)))
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if _, err := os.Stat(filepath.Join(ArtifactDir(e.gw.cfg.StagingDir, "acct_a", res["artifact_id"].(string)), "files", "env.txt.quarantined")); err != nil {
		t.Fatal("secret file not quarantined")
	}
}

func TestUploadZipBombRefused(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	z := makeZip(t, map[string][]byte{"zeros": make([]byte, 16<<20)})
	tk := e.ticket(at, "bomb.zip", z)
	w := e.put(tk["upload_url"].(string), bytes.NewReader(z), int64(len(z)))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bomb: %d %s", w.Code, w.Body.String())
	}
	es, _ := os.ReadDir(filepath.Join(e.gw.cfg.StagingDir, "acct_a"))
	if len(es) != 0 {
		t.Fatalf("bomb left %d dirs", len(es))
	}
	if used, _ := e.store.quotaUsed(context.Background(), e.store.db, "acct_a", e.clock.Now()); used != 0 {
		t.Fatalf("quota after refused bomb: %d", used)
	}
	// Traversal inside an archive is refused outright.
	z = makeZip(t, map[string][]byte{"../../evil.sh": []byte("x")})
	tk = e.ticket(at, "slip.zip", z)
	if w := e.put(tk["upload_url"].(string), bytes.NewReader(z), int64(len(z))); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("zip-slip: %d", w.Code)
	}
}

func TestConcurrentUploadsRace(t *testing.T) {
	e := newEnv(t)
	at := e.l1("acct_a")
	var wg sync.WaitGroup
	urls := make([]string, 6)
	bodies := make([][]byte, 6)
	for i := range urls {
		bodies[i] = makeZip(t, map[string][]byte{"f.txt": bytes.Repeat([]byte{byte('a' + i)}, 100)})
		urls[i] = e.ticket(at, "p.zip", bodies[i])["upload_url"].(string)
	}
	codes := make([]int, 6)
	for i := range urls {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = e.put(urls[i], bytes.NewReader(bodies[i]), int64(len(bodies[i]))).Code
		}(i)
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusCreated {
			t.Fatalf("upload %d: %d", i, c)
		}
	}
}
