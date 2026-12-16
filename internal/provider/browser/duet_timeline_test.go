package browser

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runDuetPrelude runs duetPrelude in node against a fake claude.ai API (routes: path prefix to JSON answer; a path
// with no route answers 404) and returns what expr evaluates to, as JSON, with the paths it fetched.
func runDuetPrelude(t *testing.T, routes map[string]any, expr string, out any) []string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	rj, _ := json.Marshal(routes)
	script := `
const __routes = ` + string(rj) + `;
const __fetched = [];
globalThis.performance = { getEntriesByType: () => [], clearResourceTimings: () => {} };
globalThis.fetch = async (path) => {
  __fetched.push(path);
  const keys = Object.keys(__routes).filter(k => path === k || path.startsWith(k + "?") || path.startsWith(k + "&")).sort((a, b) => b.length - a.length);
  if (keys.length === 0) return { status: 404, ok: false, json: async () => ({}) };
  return { status: 200, ok: true, json: async () => __routes[keys[0]] };
};
` + duetPrelude + `
(async () => {
  const v = await (` + expr + `);
  console.log(JSON.stringify({ v, fetched: __fetched }));
})().catch(e => { console.log(JSON.stringify({ error: String(e && e.message || e) })); });
`
	path := filepath.Join(t.TempDir(), "duet.mjs")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := exec.Command("node", path).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, b)
	}
	var r struct {
		V       json.RawMessage `json:"v"`
		Fetched []string        `json:"fetched"`
		Error   string          `json:"error"`
	}
	if err := json.Unmarshal(b, &r); err != nil || r.Error != "" {
		t.Fatalf("node answered %s (%v)", b, err)
	}
	if err := json.Unmarshal(r.V, out); err != nil {
		t.Fatalf("value %s: %v", r.V, err)
	}
	return r.Fetched
}

func duetRow(id, body, at string, user bool) map[string]any {
	r := map[string]any{"id": id, "body": body, "created_at": at}
	if user {
		r["author_account_id"] = "acct_1"
	} else {
		r["author_agent_id"] = "cagt_1"
	}
	return r
}

// The field report: the background task's result (a card with the document and the task's links) was posted at
// 23:12Z behind a run of tool activity, and the read's newest message stayed the 19:59:11Z acknowledgement. The
// timeline read now goes on past a page of activity (next_cursor) and answers the result card as a message of its
// own, with its links, and the tasks its cards name.
func TestDuetTimelineReadsTheResultCardPastActivity(t *testing.T) {
	const tl = "/v1/code/channels/chan_persona/timeline"
	activity := func(id, at string) map[string]any {
		return duetRow(id, `{"kind":"activity","tool":"Read","status":"done"}`, at, false)
	}
	card := `{"card":{"type":"task_result","task_id":"task_01Muster","status":"completed","title":"方案完成：Muster 动态角色流水线",` +
		`"markdown":"文档：https://docs.example.com/muster-pipeline","task_url":"https://claude.ai/code/task_01Muster"}}`
	started := `{"card":{"type":"task","task_id":"task_01Muster","status":"running","title":"Design Muster-based dynamic role pipeline"}}`
	routes := map[string]any{
		// Newest first: page one is the result card then activity filling the limit; page two the activity before it
		// and the acknowledgement; page three the request.
		tl + "?limit=4": map[string]any{"data": []any{
			duetRow("m_done", card, "2026-12-15T23:12:00Z", false),
			activity("a4", "2026-12-15T23:11:00Z"), activity("a3", "2026-12-15T22:00:00Z"), activity("a2", "2026-12-15T21:00:00Z"),
		}, "next_cursor": "c2"},
		tl + "?limit=4&cursor=c2": map[string]any{"data": []any{
			activity("a1", "2026-12-15T20:00:00Z"),
			duetRow("m_task", started, "2026-12-15T19:59:12Z", false),
			duetRow("m_ack", "好，就按你给的这份资料来做方案，不读仓库。", "2026-12-15T19:59:11Z", false),
			duetRow("m_bad", "{not json", "2026-12-15T19:59:00Z", false),
		}, "next_cursor": "c3"},
		tl + "?limit=4&cursor=c3": map[string]any{"data": []any{
			duetRow("m_ask", "出个方案", "2026-12-15T19:58:40Z", true),
		}, "next_cursor": nil},
	}
	var got struct {
		Messages []siteMessage `json:"messages"`
		Tasks    []duetTask    `json:"tasks"`
	}
	fetched := runDuetPrelude(t, routes, `__timelineRead("chan_persona", 4)`, &got)
	var ids []string
	for _, m := range got.Messages {
		ids = append(ids, m.ID)
	}
	// Oldest first, activity left out, a body that only looks like JSON kept as text, the limit's newest four.
	if strings.Join(ids, ",") != "m_bad,m_ack,m_task,m_done" {
		t.Fatalf("messages %v (fetched %v)", ids, fetched)
	}
	done := got.Messages[3]
	for _, want := range []string{"[卡片]", "方案完成", "https://docs.example.com/muster-pipeline", "https://claude.ai/code/task_01Muster", "completed"} {
		if !strings.Contains(done.Text, want) {
			t.Errorf("result card text %q lacks %q", done.Text, want)
		}
	}
	if done.Role != "assistant" || done.CreatedAt != "2026-12-15T23:12:00Z" {
		t.Errorf("result card %+v", done)
	}
	if len(fetched) != 2 {
		t.Errorf("fetched %v, want two pages (stop once the limit is met)", fetched)
	}
	if len(got.Tasks) != 2 || got.Tasks[0].Status != "completed" || got.Tasks[0].URL != "https://claude.ai/code/task_01Muster" || got.Tasks[1].Status != "running" {
		t.Fatalf("tasks %+v", got.Tasks)
	}
	// The newest card of a task is its state: completed, not running.
	if status, tasks := duetTaskStatus(got.Tasks, nil); status != "ready" || len(tasks) != 1 || tasks[0].Title != "方案完成：Muster 动态角色流水线" {
		t.Fatalf("status %q tasks %+v", status, tasks)
	}

	// __timeline (send's read-back) is the same read's messages.
	var plain []siteMessage
	runDuetPrelude(t, routes, `__timeline("chan_persona", 4)`, &plain)
	if len(plain) != 4 || plain[3].ID != "m_done" {
		t.Fatalf("__timeline = %+v", plain)
	}
}

// A later page that does not answer leaves what the first ones read; the first one not answering is an error.
func TestDuetTimelineLaterPageFails(t *testing.T) {
	const tl = "/v1/code/channels/chan_x/timeline"
	routes := map[string]any{tl + "?limit=3": map[string]any{"data": []any{
		duetRow("m2", "two", "2026-12-15T10:00:02Z", false), duetRow("a", `{"kind":"activity"}`, "2026-12-15T10:00:01Z", false),
	}, "next_cursor": "gone"}}
	var got []siteMessage
	runDuetPrelude(t, routes, `__timeline("chan_x", 3)`, &got)
	if len(got) != 1 || got[0].ID != "m2" {
		t.Fatalf("got %+v", got)
	}
	var e struct {
		Err string `json:"err"`
	}
	runDuetPrelude(t, map[string]any{}, `__timeline("chan_x", 3).then(() => ({ err: "" }), e => ({ err: String(e.message) }))`, &e)
	if e.Err != "http 404" {
		t.Fatalf("first page missing: %q", e.Err)
	}
}

// The channel's tasks endpoint, and for a side channel the main chat's tasks naming it.
func TestDuetTasksEndpoint(t *testing.T) {
	routes := map[string]any{
		"/v1/code/aibo/channels/chan_main/tasks": map[string]any{"data": []any{
			map[string]any{"id": "task_a", "title": "Design Muster-based dynamic role pipeline", "status": "in_progress", "channel_id": "chan_persona",
				"url": "https://claude.ai/code/task_a"},
			map[string]any{"id": "task_b", "title": "Other channel's", "status": "running", "channel_id": "chan_other"},
		}},
	}
	var got []duetTask
	runDuetPrelude(t, routes, `__duetTasks("chan_persona", "chan_main")`, &got)
	if len(got) != 1 || got[0].ID != "task_a" || got[0].Status != "in_progress" || got[0].URL != "https://claude.ai/code/task_a" {
		t.Fatalf("tasks %+v", got)
	}
	status, tasks := duetTaskStatus(nil, &got)
	if status != "running" || len(tasks) != 1 {
		t.Fatalf("status %q tasks %+v", status, tasks)
	}
	// No endpoint answering: unknown (null), not none.
	var none *[]duetTask
	runDuetPrelude(t, map[string]any{}, `__duetTasks("chan_persona", "")`, &none)
	if none != nil {
		t.Fatalf("no endpoint: %+v", *none)
	}
}

func TestDuetTaskStatus(t *testing.T) {
	cards := []duetTask{{ID: "t1", Status: "completed", Title: "Done", URL: "https://claude.ai/code/t1"}, {ID: "t1", Status: "running"}, {ID: "t2", Status: "queued"}}
	if s, ts := duetTaskStatus(cards, nil); s != "running" || len(ts) != 2 || ts[0].Status != "completed" || ts[1].Status != "queued" {
		t.Fatalf("cards: %q %+v", s, ts)
	}
	// The endpoint wins over a card, keeping the card's link when it has none.
	listed := []duetTask{{ID: "t2", Status: "succeeded"}}
	if s, ts := duetTaskStatus(cards, &listed); s != "ready" || len(ts) != 2 || ts[0].ID != "t2" || ts[1].URL != "https://claude.ai/code/t1" {
		t.Fatalf("listed: %q %+v", s, ts)
	}
	empty := []duetTask{}
	if s, ts := duetTaskStatus(nil, &empty); s != "ready" || ts != nil {
		t.Fatalf("none listed: %q %+v", s, ts)
	}
	if s, ts := duetTaskStatus(nil, nil); s != "" || ts != nil {
		t.Fatalf("unknown: %q %+v", s, ts)
	}
}
