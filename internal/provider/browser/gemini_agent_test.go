package browser

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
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

// The thread's own address is where a read stays; any other Gemini page is left for /agent.
func TestGeminiAgentStay(t *testing.T) {
	re := regexp.MustCompile(geminiAgentStay)
	for raw, want := range map[string]bool{
		"https://gemini.google.com/agent":                      true,
		"https://gemini.google.com/agent/":                     true,
		"https://gemini.google.com/agent?hl=en":                true,
		"https://gemini.google.com/u/2/agent":                  true,
		"https://gemini.google.com/u/2/agent#bottom":           true,
		"https://gemini.google.com/agents":                     false,
		"https://gemini.google.com/agent/abc":                  false,
		"https://gemini.google.com/app":                        false,
		"https://gemini.google.com/app/agent":                  false,
		"https://gemini.google.com/gemini-spark":               false,
		"https://evil.example/https://gemini.google.com/agent": false,
	} {
		if got := re.MatchString(raw); got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
}

// What was observed on 2026-12-20 is written down; what needs a message sent is not, and holds sending back.
func TestGeminiAgentObservedFacts(t *testing.T) {
	f := geminiAgentObserved
	if f.ObservedAt != "2026-12-20" || f.Landing != "/agent" || f.ConversationPath != "/agent" {
		t.Fatalf("observed facts: %+v", f)
	}
	want := []string{"listed in MaZiqc", "send button", "stop button", "run status", "approval prompt"}
	if got := f.missing(); !slices.Equal(got, want) {
		t.Fatalf("missing = %v, want %v", got, want)
	}
	if !f.canRead() || f.canSend() {
		t.Fatalf("canRead=%v canSend=%v, want true false", f.canRead(), f.canSend())
	}
}

func TestGeminiAgentFactsMissing(t *testing.T) {
	yes := true
	full := geminiAgentFacts{
		Landing: "/x", ConversationPath: "/x/<id>", ListedInMaZiqc: &yes, ComposerSel: "a", SendSel: "b",
		StopSel: "c", StatusSel: "d", ApprovalSel: "e", OutputSel: "f", ObservedAt: "2026-12-20",
	}
	if m := full.missing(); len(m) != 0 || !full.canRead() || !full.canSend() {
		t.Fatalf("full: missing %v", m)
	}
	part := full
	part.StopSel, part.ListedInMaZiqc = "", nil
	if m := part.missing(); !slices.Equal(m, []string{"listed in MaZiqc", "stop button"}) {
		t.Fatalf("partial: missing %v", m)
	}
	if !part.canRead() || part.canSend() {
		t.Fatalf("partial: canRead=%v canSend=%v", part.canRead(), part.canSend())
	}
	noComposer := full
	noComposer.ComposerSel = ""
	if noComposer.canRead() || noComposer.canSend() {
		t.Fatal("no composer: still reads")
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

// Each selector the agent scripts use finds what it is taken for on the agent page, and none of them takes
// anything on /app's recorded pages (nor /app's composer anything on the agent page).
func TestGeminiAgentSelectorsHold(t *testing.T) {
	agent := loadGeminiPage(t, "agent-thread.html")
	for _, tc := range []struct {
		sel  string
		name string
		want int
	}{
		{geminiAgentContainerSel, "thread", 1},
		{geminiAgentUserTurnSel, "owner turns", 1},
		{geminiAgentModelTurnSel, "agent turns", 3},
		{geminiAgentUserTurnSel + ", " + geminiAgentModelTurnSel, "all turns", 4},
		{geminiAgentComposerSel, "composer", 1},
		{geminiAgentActivitySel, "activity button", 1},
		{geminiAgentBubbleControlSel, "bubble buttons", 8},
		{geminiComposerSel, "/app composer", 0},
		{geminiQuerySel, "/app user turns", 0},
	} {
		if got := len(querySelectorAll(agent, tc.sel)); got != tc.want {
			t.Errorf("%s (%s): %d matches, want %d", tc.name, tc.sel, got, tc.want)
		}
	}
	if c := querySelectorAll(agent, geminiAgentComposerSel); len(c) == 1 && attr(c[0], "aria-label") != "Ask Gemini" {
		t.Errorf("composer label = %q", attr(c[0], "aria-label"))
	}
	for _, p := range []string{"new-chat.html", "conversation-idle.html", "conversation-answered.html", "gemini-spark.html"} {
		doc := loadGeminiPage(t, p)
		for _, sel := range []string{geminiAgentContainerSel, geminiAgentUserTurnSel, geminiAgentModelTurnSel, geminiAgentComposerSel, geminiAgentActivitySel} {
			if got := len(querySelectorAll(doc, sel)); got != 0 {
				t.Errorf("%s on %s: %d matches, want 0", sel, p, got)
			}
		}
	}
}

// geminiAgentTurnsFromPage reads the fixture's turns with the scripts' selectors, as the page script does.
func geminiAgentTurnsFromPage(doc *html.Node) []geminiAgentTurn {
	models := map[*html.Node]bool{}
	for _, n := range querySelectorAll(doc, geminiAgentModelTurnSel) {
		models[n] = true
	}
	var out []geminiAgentTurn
	for _, n := range querySelectorAll(doc, geminiAgentUserTurnSel+", "+geminiAgentModelTurnSel) {
		t := geminiAgentTurn{Role: "user", ID: attr(n, "data-turn-id"), Text: strings.Join(strings.Fields(nodeText(n)), " ")}
		if models[n] {
			t.Role, t.Origin, t.Status = "model", attr(n, "data-turn-origin"), attr(n, "data-turn-status")
		}
		out = append(out, t)
	}
	return out
}

func TestGeminiAgentMessagesFromRecordedThread(t *testing.T) {
	turns := geminiAgentTurnsFromPage(loadGeminiPage(t, "agent-thread.html"))
	msgs := geminiAgentMessages(turns)
	type row struct{ id, role, kind, text string }
	var got []row
	for _, m := range msgs {
		got = append(got, row{m.ExternalID, m.Role, m.Blocks[0].Kind, m.Blocks[0].Text})
	}
	want := []row{
		{"a:r_0a1b2c3d", protocol.RoleAssistant, "proactive", "Good morning. Your design review is at 10:00 and the report is due Friday. See your calendar."},
		{"u:r_4e5f6a7b", protocol.RoleUser, "", "Move the review to 11:00."},
		{"a:r_4e5f6a7b", protocol.RoleAssistant, "", "Done: the design review is now at 11:00."},
		{"a:r_8c9d0e1f", protocol.RoleAssistant, "proactive", "The report is due tomorrow. Add a reminder to your calendar?"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("messages:\n got %+v\nwant %+v", got, want)
	}
	for i, m := range msgs {
		if m.Position != int64(i+1) || m.CreateTimeMs != 0 {
			t.Errorf("%s: position %d, time %d", m.ExternalID, m.Position, m.CreateTimeMs)
		}
	}
}

func TestGeminiAgentMessagesSkipsMalformed(t *testing.T) {
	msgs := geminiAgentMessages([]geminiAgentTurn{
		{Role: "user", ID: "", Text: "no id"},
		{Role: "user", ID: "c_123", Text: "not a turn id"},
		{Role: "model", ID: "r_aa", Text: "   "},
		{Role: "tool", ID: "r_bb", Text: "unknown role"},
		{Role: "model", ID: "r_cc", Origin: "proactive", Text: "kept"},
		{Role: "model", ID: "r_cc", Origin: "proactive", Text: "duplicate"},
		{Role: "model", ID: "r_dd", Text: "long", Truncated: true, FullChars: 20000},
	})
	if len(msgs) != 2 || msgs[0].ExternalID != "a:r_cc" || msgs[0].Blocks[0].Text != "kept" {
		t.Fatalf("messages: %+v", msgs)
	}
	if b := msgs[1].Blocks[0]; !b.Truncated || b.FullChars != 20000 || b.Kind != "" {
		t.Fatalf("truncated block: %+v", b)
	}
}

// The page script itself, run in node on a stub of the page: owner and agent turns in order, origins and statuses as
// the page says them, the bubble buttons' labels out of the text, the newest n turns only, long turns cut short.
func TestGeminiAgentThreadJSOnStubPage(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	sel, _ := json.Marshal(map[string]string{
		"container": geminiAgentContainerSel, "user": geminiAgentUserTurnSel, "model": geminiAgentModelTurnSel,
		"composer": geminiAgentComposerSel, "activity": geminiAgentActivitySel, "controls": geminiAgentBubbleControlSel,
	})
	stub := `
const S = ` + string(sel) + `;
const btn = label => ({ innerText: label });
const turn = (model, attrs, text, buttons) => ({
  innerText: text,
  getAttribute: n => (n in attrs ? attrs[n] : null),
  matches: s => model && s === S.model,
  querySelectorAll: s => (s === S.controls ? buttons : []),
});
const turns = [
  turn(true, { "data-turn-id": "r_01", "data-turn-origin": "proactive", "data-turn-status": "settled" }, "Morning brief\nreply\nmore_vert", [btn("reply"), btn("more_vert")]),
  turn(false, { "data-turn-id": "r_02" }, "Move it to 11", [btn("")]),
  turn(true, { "data-turn-id": "r_02", "data-turn-origin": "user", "data-turn-status": "settled" }, "Done\nreply", [btn("reply")]),
  turn(true, { "data-turn-id": "r_03", "data-turn-origin": "proactive" }, "x".repeat(15), []),
];
const container = { querySelectorAll: s => (s === S.user + ", " + S.model ? turns : []) };
globalThis.location = { pathname: "/u/1/agent" };
globalThis.document = {
  querySelector: s => (s === S.container ? container : s === S.composer ? {} : null),
  querySelectorAll: () => [],
};
const run = async (ARGS) => {` + geminiAgentThreadJS + `};
console.log(JSON.stringify(await run({ sel: S, max: 3, turnChars: 14 })));
`
	path := filepath.Join(t.TempDir(), "agent.mjs")
	if err := os.WriteFile(path, []byte(stub), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var r geminiAgentPage
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if r.Path != "/u/1/agent" || !r.Composer || r.Activity || r.Omitted != 1 || len(r.Turns) != 3 {
		t.Fatalf("page: %+v", r)
	}
	want := []geminiAgentTurn{
		{Role: "user", ID: "r_02", Text: "Move it to 11"},
		{Role: "model", ID: "r_02", Origin: "user", Status: "settled", Text: "Done"},
		{Role: "model", ID: "r_03", Origin: "proactive", Text: strings.Repeat("x", 14), Truncated: true, FullChars: 15},
	}
	if !slices.Equal(r.Turns, want) {
		t.Fatalf("turns:\n got %+v\nwant %+v", r.Turns, want)
	}
}

func TestGeminiAgentScriptsPassNodeCheck(t *testing.T) {
	auth1 := 1
	legacy := (&Adapter{}).geminiTarget(EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"}))
	multi := (&Adapter{}).geminiTarget(EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "rowan@example.com", AuthUser: &auth1}))
	checkNodeSyntax(t, "gemini_agent_thread_legacy", SiteGeminiAgent.Slot, geminiAgentThreadScriptFor(legacy, 20))
	checkNodeSyntax(t, "gemini_agent_thread_multi", SiteGeminiAgent.Slot, geminiAgentThreadScriptFor(multi, 0))
	s := geminiAgentThreadScriptFor(multi, 5)
	for _, want := range []string{`"/agent"`, `"rowan@example.com"`, geminiAgentComposerSel} {
		if !strings.Contains(s, want) && !strings.Contains(s, strings.ReplaceAll(want, `"`, `\"`)) {
			t.Errorf("script does not carry %s", want)
		}
	}
}

func TestGeminiAgentSiteThroughAdapter(t *testing.T) {
	ctx := context.Background()
	auth1 := 1
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "rowan@example.com", AuthUser: &auth1})
	var answer map[string]any
	drv := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { return hubOutput(t, answer), nil }}
	a := New(SiteGeminiAgent, drv)

	answer = map[string]any{"path": "/u/1/agent", "email": "rowan@example.com", "name": "Rowan", "composer": true, "authUser": 1,
		"turns": []map[string]any{
			{"role": "model", "id": "r_01", "origin": "proactive", "status": "settled", "text": "Morning brief"},
			{"role": "user", "id": "r_02", "text": "Move it to 11"},
			{"role": "model", "id": "r_02", "origin": "user", "status": "settled", "text": "Done"},
		}}
	acct, err := a.Verify(ctx, cred)
	if err != nil || acct.ExternalAccountID != "gemini_agent:rowan@example.com" {
		t.Fatalf("verify: %+v, %v", acct, err)
	}
	if got := drv.gotReqs[len(drv.gotReqs)-1].Slot; got != "pac-gemini-agent" {
		t.Errorf("slot %q", got)
	}
	sessions, err := a.ListSessions(ctx, cred)
	if err != nil || len(sessions) != 1 || sessions[0].ExternalID != "main" || sessions[0].Kind != protocol.KindMain ||
		sessions[0].CanSend || sessions[0].Ref["url"] != "https://gemini.google.com/u/1/agent" {
		t.Fatalf("sessions: %+v, %v", sessions, err)
	}
	page, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{Limit: 20})
	if err != nil || len(page.Messages) != 3 || page.Messages[0].Blocks[0].Kind != "proactive" || page.Messages[1].Role != protocol.RoleUser {
		t.Fatalf("messages: %+v, %v", page, err)
	}
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "abc"}, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Errorf("other session: %v", err)
	}

	// Signed in as someone else, or without the composer: not this account.
	answer = map[string]any{"path": "/u/1/agent", "email": "other@example.com", "composer": true}
	if _, err := a.Verify(ctx, cred); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("other account: %v", err)
	}
	answer = map[string]any{"path": "/u/1/agent", "email": "rowan@example.com", "composer": false}
	if _, err := a.Verify(ctx, cred); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("no composer: %v", err)
	}
	answer = map[string]any{"error": "account mismatch"}
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Errorf("account mismatch: %v", err)
	}
	answer = map[string]any{"error": "not agent"}
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Errorf("not agent: %v", err)
	}

	// Sending waits for the send button, stop button, run status and approval prompt to be observed.
	n := len(drv.gotReqs)
	if _, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Errorf("send: %v", err)
	}
	if len(drv.gotReqs) != n {
		t.Errorf("send reached the browser")
	}
}

// Gemini Agent is not a provider yet: nothing outside tests reaches it until sending is observed and it is
// registered.
func TestGeminiAgentNotRegisteredYet(t *testing.T) {
	if slices.Contains(provider.Builtin, "gemini_agent") {
		t.Fatal("gemini_agent registered before sending was observed on the real page")
	}
}
