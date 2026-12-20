package browser

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGeminiAgentURLFor(t *testing.T) {
	if got := geminiAgentURLFor(""); got != "https://gemini.google.com/agent" {
		t.Fatalf("legacy: %q", got)
	}
	if got := geminiAgentURLFor("/u/2"); got != "https://gemini.google.com/u/2/agent" {
		t.Fatalf("multi-account: %q", got)
	}
}

func TestGeminiAgentRoute(t *testing.T) {
	cases := []struct {
		raw      string
		ok       bool
		authUser int
		rest     string
	}{
		{"https://gemini.google.com/agent", true, -1, ""},
		{"https://gemini.google.com/agent/", true, -1, ""},
		{"  https://gemini.google.com/agent?hl=zh-CN  ", true, -1, ""},
		{"https://GEMINI.google.com/agent#x", true, -1, ""},
		{"https://gemini.google.com/u/0/agent", true, 0, ""},
		{"https://gemini.google.com/u/3/agent/abc123", true, 3, "abc123"},
		{"https://gemini.google.com/agents", false, -1, ""},
		{"https://gemini.google.com/app", false, -1, ""},
		{"https://gemini.google.com/gemini-spark", false, -1, ""},
		{"https://gemini.google.com/u/x/agent", false, -1, ""},
		{"https://gemini.google.com/u/01/agent", false, -1, ""},
		{"https://gemini.google.com/u/-1/agent", false, -1, ""},
		{"http://gemini.google.com/agent", false, -1, ""},
		{"https://gemini.google.com.evil.example/agent", false, -1, ""},
		{"https://aistudio.google.com/agent", false, -1, ""},
		{"", false, -1, ""},
	}
	for _, c := range cases {
		au, rest, ok := geminiAgentRoute(c.raw)
		if ok != c.ok || au != c.authUser || rest != c.rest {
			t.Errorf("geminiAgentRoute(%q) = (%d, %q, %v), want (%d, %q, %v)", c.raw, au, rest, ok, c.authUser, c.rest, c.ok)
		}
	}
	for _, prefix := range []string{"", "/u/0", "/u/5"} {
		if _, rest, ok := geminiAgentRoute(geminiAgentURLFor(prefix)); !ok || rest != "" {
			t.Errorf("round trip %q: rest=%q ok=%v", prefix, rest, ok)
		}
	}
}

// Nothing about the real /agent page may be written down before it is observed: until then the facts stay empty
// and nothing routes to /agent.
func TestGeminiAgentNotObservedYet(t *testing.T) {
	if geminiAgentReady() {
		t.Fatal("geminiAgentReady before any real-page observation")
	}
	if got := geminiAgentObserved.missing(); !slices.Equal(got, geminiAgentFactNames) {
		t.Fatalf("observed facts present without a recorded observation: missing=%v", got)
	}
}

func TestGeminiAgentFactsMissing(t *testing.T) {
	yes := true
	full := geminiAgentFacts{
		Landing: "/x", ConversationPath: "/x/<id>", ListedInMaZiqc: &yes, ComposerSel: "a", SendSel: "b",
		StopSel: "c", StatusSel: "d", ApprovalSel: "e", OutputSel: "f", ObservedAt: "2026-12-20",
	}
	if m := full.missing(); len(m) != 0 {
		t.Fatalf("full: missing %v", m)
	}
	part := full
	part.StopSel, part.ListedInMaZiqc = "", nil
	if m := part.missing(); !slices.Equal(m, []string{"listed in MaZiqc", "stop button"}) {
		t.Fatalf("partial: missing %v", m)
	}
	if len(geminiAgentFactNames) != 10 {
		t.Fatalf("fact names out of step with geminiAgentFacts: %d", len(geminiAgentFactNames))
	}
}

// The checklist in docs/gemini-agent.md names every fact the scripts wait for.
func TestGeminiAgentChecklistDocumented(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "gemini-agent.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ToLower(string(b))
	for _, name := range geminiAgentFactNames {
		if !strings.Contains(doc, "`"+strings.ToLower(name)+"`") {
			t.Errorf("docs/gemini-agent.md does not list fact %q", name)
		}
	}
}
