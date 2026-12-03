package browser

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFitMarksTruncatedInsteadOfSlicing(t *testing.T) {
	got := runPageJS(t, sitePrelude, map[string]any{"url": "https://duet.example/"}, `(async () => {
  const out = __fit([
    { id: "a", role: "user", text: "写报告", created_at: "2026-11-26T04:01:54Z" },
    { id: "b", role: "assistant", text: "长".repeat(20000), created_at: "2026-11-26T04:01:58Z" },
  ], 40000);
  return { messages: out, bytes: out.reduce((n, m) => n + new TextEncoder().encode(JSON.stringify(m)).length, 0) };
})()`)
	var r struct {
		Messages []siteMessage `json:"messages"`
		Bytes    int           `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(got), &r); err != nil {
		t.Fatalf("parse: %v\n%.300s", err, got)
	}
	if len(r.Messages) != 1 {
		t.Fatalf("%d messages", len(r.Messages))
	}
	m := r.Messages[0]
	if m.ID != "b" || !m.Truncated || m.FullChars != 20000 || r.Bytes > 40000 || !strings.HasPrefix(strings.Repeat("长", 20000), m.Text) ||
		len([]rune(m.Text)) <= 10000 {
		t.Fatalf("id=%s truncated=%v full_chars=%d bytes=%d len=%d", m.ID, m.Truncated, m.FullChars, r.Bytes, len([]rune(m.Text)))
	}
	if b := siteMessagesPage(r.Messages).Messages[0].Blocks[0]; !b.Truncated || b.FullChars != 20000 {
		t.Fatalf("block = %+v", b)
	}

	// Messages within the budget are kept as they are, unmarked.
	got = runPageJS(t, sitePrelude, map[string]any{"url": "https://duet.example/"},
		`__fit([{ id: "a", role: "user", text: "hi" }, { id: "b", role: "assistant", text: "yo" }], 40000)`)
	if got != `[{"id":"a","role":"user","text":"hi"},{"id":"b","role":"assistant","text":"yo"}]` {
		t.Fatalf("%s", got)
	}
}
