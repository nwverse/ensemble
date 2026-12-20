package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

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

// What was observed on 2026-12-20 (reading, then sending one test message) is written down; the stop button, the
// approval prompt and the MaZiqc listing were not seen, so stopping and approving stay unsupported.
func TestGeminiAgentObservedFacts(t *testing.T) {
	f := geminiAgentObserved
	if f.ObservedAt != "2026-12-20" || f.Landing != "/agent" || f.ConversationPath != "/agent" || f.SendSel != geminiAgentSendSel ||
		!strings.Contains(f.StatusSel, "pending") || !strings.Contains(f.StatusSel, "streaming") || !strings.Contains(f.StatusSel, "settled") {
		t.Fatalf("observed facts: %+v", f)
	}
	want := []string{"listed in MaZiqc", "stop button", "approval prompt"}
	if got := f.missing(); !slices.Equal(got, want) {
		t.Fatalf("missing = %v, want %v", got, want)
	}
	if !f.canRead() || !f.canSend() || f.canStop() || f.canApprove() {
		t.Fatalf("canRead=%v canSend=%v canStop=%v canApprove=%v, want true true false false", f.canRead(), f.canSend(), f.canStop(), f.canApprove())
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
	if !part.canRead() || !part.canSend() || part.canStop() {
		t.Fatalf("partial: canRead=%v canSend=%v canStop=%v", part.canRead(), part.canSend(), part.canStop())
	}
	noSend := full
	noSend.SendSel = ""
	if !noSend.canRead() || noSend.canSend() {
		t.Fatal("no send button: still sends")
	}
	noStatus := full
	noStatus.StatusSel = ""
	if noStatus.canSend() {
		t.Fatal("no run status: still sends")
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
	for _, p := range []string{"new-chat.html", "conversation-idle.html", "conversation-typed.html", "conversation-answered.html", "gemini-spark.html"} {
		doc := loadGeminiPage(t, p)
		for _, sel := range []string{geminiAgentContainerSel, geminiAgentUserTurnSel, geminiAgentModelTurnSel, geminiAgentComposerSel, geminiAgentActivitySel, geminiAgentSendSel} {
			if got := len(querySelectorAll(doc, sel)); got != 0 {
				t.Errorf("%s on %s: %d matches, want 0", sel, p, got)
			}
		}
	}
}

// While sending: the send button shows only with text in the composer, never while the agent turn runs; the new agent
// turn is pending, then streaming; the thread reads as running until it settles.
func TestGeminiAgentSendingPages(t *testing.T) {
	for _, tc := range []struct {
		page                 string
		send, users, models  int
		lastStatus, lastText string
		running              bool
	}{
		{"agent-thread.html", 0, 1, 3, "settled", "The report is due tomorrow. Add a reminder to your calendar?", false},
		{"agent-typed.html", 1, 1, 3, "settled", "The report is due tomorrow. Add a reminder to your calendar?", false},
		{"agent-pending.html", 0, 2, 4, "pending", "", true},
		{"agent-streaming.html", 0, 2, 4, "streaming", "O", true},
	} {
		doc := loadGeminiPage(t, tc.page)
		if got := len(querySelectorAll(doc, geminiAgentSendSel)); got != tc.send {
			t.Errorf("%s: send button %d, want %d", tc.page, got, tc.send)
		}
		if got := len(querySelectorAll(doc, geminiAgentUserTurnSel)); got != tc.users {
			t.Errorf("%s: owner turns %d, want %d", tc.page, got, tc.users)
		}
		models := querySelectorAll(doc, geminiAgentModelTurnSel)
		if len(models) != tc.models {
			t.Fatalf("%s: agent turns %d, want %d", tc.page, len(models), tc.models)
		}
		last := models[len(models)-1]
		if got := attr(last, "data-turn-status"); got != tc.lastStatus {
			t.Errorf("%s: newest status %q, want %q", tc.page, got, tc.lastStatus)
		}
		if got := strings.Join(strings.Fields(nodeText(last)), " "); got != tc.lastText {
			t.Errorf("%s: newest text %q, want %q", tc.page, got, tc.lastText)
		}
		running := false
		for _, m := range models {
			running = running || attr(m, "data-turn-status") == geminiAgentPending || attr(m, "data-turn-status") == geminiAgentStreaming
		}
		if running != tc.running {
			t.Errorf("%s: running %v, want %v", tc.page, running, tc.running)
		}
		if c := querySelectorAll(doc, geminiAgentComposerSel); len(c) != 1 || (tc.send == 1) != (strings.TrimSpace(nodeText(c[0])) != "") {
			t.Errorf("%s: composer text and send button disagree", tc.page)
		}
	}
	if b := querySelectorAll(loadGeminiPage(t, "agent-typed.html"), geminiAgentSendSel); len(b) == 1 && attr(b[0], "aria-label") != "Send message" {
		t.Errorf("send button label %q", attr(b[0], "aria-label"))
	}
	// A pending turn has no text yet and is not a message; a streaming one is, with what is written so far.
	msgs := geminiAgentMessages(geminiAgentTurnsFromPage(loadGeminiPage(t, "agent-pending.html")))
	if last := msgs[len(msgs)-1]; last.ExternalID != "u:r_9a0b1c2d" {
		t.Errorf("pending: newest message %+v", last)
	}
	msgs = geminiAgentMessages(geminiAgentTurnsFromPage(loadGeminiPage(t, "agent-streaming.html")))
	if last := msgs[len(msgs)-1]; last.ExternalID != "a:r_9a0b1c2d" || last.Blocks[0].Text != "O" || last.Blocks[0].Kind != "" {
		t.Errorf("streaming: newest message %+v", last)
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
	var selAll map[string]any
	_ = json.Unmarshal(sel, &selAll)
	selAll["running"] = []string{geminiAgentPending, geminiAgentStreaming}
	sel, _ = json.Marshal(selAll)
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
  turn(true, { "data-turn-id": "r_03", "data-turn-origin": "proactive", "data-turn-status": "streaming" }, "x".repeat(15), []),
];
const container = { querySelectorAll: s => (s === S.user + ", " + S.model ? turns : s === S.model ? turns.filter(t => t.matches(S.model)) : []) };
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
	if r.Path != "/u/1/agent" || !r.Composer || r.Activity || r.Omitted != 1 || len(r.Turns) != 3 || !r.Running {
		t.Fatalf("page: %+v", r)
	}
	want := []geminiAgentTurn{
		{Role: "user", ID: "r_02", Text: "Move it to 11"},
		{Role: "model", ID: "r_02", Origin: "user", Status: "settled", Text: "Done"},
		{Role: "model", ID: "r_03", Origin: "proactive", Status: "streaming", Text: strings.Repeat("x", 14), Truncated: true, FullChars: 15},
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
	checkNodeSyntax(t, "gemini_agent_send_legacy", SiteGeminiAgent.Slot, geminiAgentSendScriptFor(legacy, "hello \"there\"\n`${x}`"))
	checkNodeSyntax(t, "gemini_agent_send_multi", SiteGeminiAgent.Slot, geminiAgentSendScriptFor(multi, "Reply with OK only"))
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
		!sessions[0].CanSend || sessions[0].Ref["url"] != "https://gemini.google.com/u/1/agent" {
		t.Fatalf("sessions: %+v, %v", sessions, err)
	}
	page, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{Limit: 20})
	if err != nil || len(page.Messages) != 3 || page.Messages[0].Blocks[0].Kind != "proactive" || page.Messages[1].Role != protocol.RoleUser || page.Status != "ready" {
		t.Fatalf("messages: %+v, %v", page, err)
	}
	answer["running"] = true
	if page, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{}); err != nil || page.Status != "running" {
		t.Errorf("running thread: %+v, %v", page, err)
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

	// Neither starting a new session, nor approving, nor choosing a model: none of them is observed for /agent.
	if a.SupportsStart() || a.SupportsPendingActions() || a.SupportsModels() {
		t.Errorf("start=%v pending=%v models=%v", a.SupportsStart(), a.SupportsPendingActions(), a.SupportsModels())
	}
}

func TestGeminiAgentSendThroughAdapter(t *testing.T) {
	ctx := context.Background()
	auth1 := 1
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "rowan@example.com", AuthUser: &auth1})
	var answer map[string]any
	drv := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { return hubOutput(t, answer), nil }}
	a := New(SiteGeminiAgent, drv)
	main := provider.SessionRef{ExternalID: "main"}

	answer = map[string]any{"sent": true, "clicked": true, "id": "r_0abc", "answerId": "r_0abc", "answerOrigin": "user", "answerStatus": "settled", "answer": "OK", "authUser": 1}
	res, err := a.Send(ctx, cred, main, provider.Outgoing{Text: "Reply with OK only"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.ExternalID != "u:r_0abc" || len(res.Messages) != 1 ||
		res.Messages[0].ExternalID != "a:r_0abc" || res.Messages[0].Role != protocol.RoleAssistant || res.Messages[0].Blocks[0].Text != "OK" {
		t.Fatalf("send: %+v, %v", res, err)
	}
	req := drv.gotReqs[len(drv.gotReqs)-1]
	if req.Slot != "pac-gemini-agent" || req.TimeoutMS != int(geminiSendTimeout/time.Millisecond) ||
		!strings.Contains(req.Script, `Reply with OK only`) || !strings.Contains(req.Script, `send-button`) {
		t.Errorf("send request: slot %q timeout %d", req.Slot, req.TimeoutMS)
	}

	// Sent, the answer still streaming when the wait ended: sent, with no answer yet (a later read brings it).
	answer = map[string]any{"sent": true, "clicked": true, "id": "r_0abc", "answerId": "r_0abc", "answerStatus": "streaming"}
	if res, err := a.Send(ctx, cred, main, provider.Outgoing{Text: "hi"}, provider.SendContext{}); err != nil || res.Status != provider.Sent || len(res.Messages) != 0 {
		t.Errorf("streaming: %+v, %v", res, err)
	}
	// Clicked but neither in the thread nor in the composer: unknown whether it went.
	answer = map[string]any{"sent": false, "clicked": true}
	if res, err := a.Send(ctx, cred, main, provider.Outgoing{Text: "hi"}, provider.SendContext{}); err != nil || res.Status != provider.Unconfirmed {
		t.Errorf("unconfirmed: %+v, %v", res, err)
	}
	// Refused before anything went, or taken back out of the composer: retryable, never unconfirmed.
	for _, e := range []string{"busy", "draft", "not sent"} {
		answer = map[string]any{"error": e}
		_, err := a.Send(ctx, cred, main, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		var pe *provider.Error
		if !errors.As(err, &pe) || pe.Code != provider.CodeUpstreamError || !pe.Retryable {
			t.Errorf("%s: %v", e, err)
		}
	}
	for e, code := range map[string]string{"account mismatch": provider.CodeAuthFailed, "not agent": provider.CodeUnavailable, "no composer": provider.CodeUnavailable} {
		answer = map[string]any{"error": e}
		if _, err := a.Send(ctx, cred, main, provider.Outgoing{Text: "hi"}, provider.SendContext{}); provider.CodeOf(err) != code {
			t.Errorf("%s: %v, want %s", e, err, code)
		}
	}
	// Nothing reaches the browser for an empty message or another session.
	n := len(drv.gotReqs)
	if _, err := a.Send(ctx, cred, main, provider.Outgoing{Text: "  "}, provider.SendContext{}); err == nil {
		t.Error("empty message sent")
	}
	if _, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: "abc"}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Errorf("other session: %v", err)
	}
	if len(drv.gotReqs) != n {
		t.Error("a refused send reached the browser")
	}
}

type geminiAgentSimResult struct {
	Out      geminiAgentSent `json:"out"`
	Composer string          `json:"composer"`
	Log      []string        `json:"log"`
}

func runGeminiAgentSim(t *testing.T, scenario string, args map[string]any) geminiAgentSimResult {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	sim, err := filepath.Abs(filepath.Join("testdata", "gemini", "agent-sim.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(args)
	// The page's own prelude reads WIZ_global_data; the simulation's account stands in for it.
	script := fmt.Sprintf(geminiAgentSendJS, a, `const __accountInfo = () => globalThis.__acct;`)
	path := filepath.Join(t.TempDir(), "send.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", sim, path, scenario).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	var r geminiAgentSimResult
	if err := json.Unmarshal(out[strings.LastIndex(strings.TrimSpace(string(out)), "\n")+1:], &r); err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	return r
}

// The send script on a simulated /agent page (testdata/gemini/agent-sim.mjs).
func TestGeminiAgentSendScriptOnSimulatedPage(t *testing.T) {
	args := func(answerWaitMs int) map[string]any {
		return map[string]any{"text": "Reply with OK only", "sel": geminiAgentSels(), "stay": geminiAgentStay, "targetEmail": "rowan@example.com",
			"sentWaitMs": 1500, "answerWaitMs": answerWaitMs, "budgetMs": 20000, "turnChars": geminiAgentTurnChars}
	}
	// Typed, the send button clicked, the owner's new turn seen, and the agent's turn waited for until settled.
	r := runGeminiAgentSim(t, "ok", args(10000))
	if !r.Out.Sent || r.Out.ID != "r_0abc" || r.Out.AnswerStatus != "settled" || r.Out.Answer != "OK" || r.Out.AnswerOrigin != "user" || r.Composer != "" {
		t.Fatalf("ok: %+v", r)
	}
	if !slices.Equal(r.Log, []string{"click composer", "type", "click send", `sent "Reply with OK only"`}) {
		t.Errorf("ok: log %v", r.Log)
	}
	// The answer still streaming when the wait ends: sent, no answer.
	r = runGeminiAgentSim(t, "slow", args(1000))
	if !r.Out.Sent || r.Out.AnswerStatus != "streaming" || r.Out.Answer != "" {
		t.Errorf("slow: %+v", r)
	}
	// An agent turn already running: nothing typed.
	r = runGeminiAgentSim(t, "running", args(1000))
	if r.Out.Error != "busy" || slices.Contains(r.Log, "type") {
		t.Errorf("running: %+v", r)
	}
	// The owner's own draft in the composer: left as it is, nothing typed.
	r = runGeminiAgentSim(t, "draft", args(1000))
	if r.Out.Error != "draft" || r.Composer != "owner's half-written note" || len(r.Log) != 0 {
		t.Errorf("draft: %+v", r)
	}
	// No send button after typing: the text taken back out, nothing clicked.
	r = runGeminiAgentSim(t, "nosend", args(1000))
	if r.Out.Error != "not sent" || r.Out.Cause != "no send button" || r.Composer != "" || slices.Contains(r.Log, "click send") {
		t.Errorf("nosend: %+v", r)
	}
	// The click did nothing: the text still in the composer after the wait, taken back out.
	r = runGeminiAgentSim(t, "ignored", args(1000))
	if r.Out.Error != "not sent" || r.Out.Cause != "still in composer" || r.Composer != "" {
		t.Errorf("ignored: %+v", r)
	}
}

// Gemini Agent is a built-in provider now that reading and sending were observed on the real page; the facts it
// was registered on must stay observed.
func TestGeminiAgentRegistered(t *testing.T) {
	if !slices.Contains(provider.Builtin, SiteGeminiAgent.Provider) {
		t.Fatal("gemini_agent is not a built-in provider")
	}
	if !geminiAgentObserved.canRead() || !geminiAgentObserved.canSend() {
		t.Fatal("gemini_agent registered without its read and send facts observed")
	}
}
