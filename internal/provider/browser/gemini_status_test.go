package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// runGeminiTurnsStatus runs geminiTurnsJS in node for task_1 (checkRunning on) against hNvQHb answering turns (JS,
// newest first) and a sidebar whose filters list the given ids: running [2], waiting [3,5], ready [4].
func runGeminiTurnsStatus(t *testing.T, turns string, running, waiting, ready []string) (msgs []geminiMessage, status string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	ids := func(xs []string) string {
		b, _ := json.Marshal(xs)
		return string(b)
	}
	src := `
const ARGS = { task: "task_1", turns: 10, checkRunning: true, budget: 40000 };
const __mainID = () => "";
const __ms = t => Array.isArray(t) ? t[0] * 1000 : 0;
const __lists = { "2": ` + ids(running) + `, "3,5": ` + ids(waiting) + `, "4": ` + ids(ready) + ` };
const __tasks = async (codes) => (__lists[codes.join(",")] || []).map(id => ({ id }));
const __rpc = async (id) => id === "hNvQHb" ? [[` + turns + `]] : null;
(async () => {
  const run = async () => {
` + geminiTurnsJS + `
    return { messages, status };
  };
  console.log(JSON.stringify(await run()));
})();
`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r struct {
		Messages []geminiMessage `json:"messages"`
		Status   string          `json:"status"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("parse: %v\n%.500s", err, out)
	}
	return r.Messages, r.Status
}

// The read of one Gemini task says its status, so a sync of that task alone settles it: running (its newest answer
// held back), waiting, ready as the sidebar's filters list it, and ready for a task none of them lists any more whose
// newest turn is answered (the case that left finished tasks "running" for good); unknown when it is not answered.
func TestGeminiTurnsJSSaysTheTaskStatus(t *testing.T) {
	answered := geminiLongTurn(2, "继续", `"全部完成"`) + ", " + geminiLongTurn(1, "开始", `"收到"`)
	unanswered := `[["c_task_1", "r_1"], null, [["开始"]], null, [100, 0]]`
	for _, tc := range []struct {
		name                    string
		turns                   string
		running, waiting, ready []string
		want                    string
		answers                 int
	}{
		{"running", answered, []string{"task_1"}, nil, nil, "running", 1},
		{"waiting", answered, nil, []string{"task_1"}, nil, "waiting", 2},
		{"ready", answered, nil, nil, []string{"task_1"}, "ready", 2},
		{"done but listed nowhere", answered, []string{"other"}, nil, []string{"other"}, "ready", 2},
		{"not answered, listed nowhere", unanswered, nil, nil, nil, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs, status := runGeminiTurnsStatus(t, tc.turns, tc.running, tc.waiting, tc.ready)
			if status != tc.want {
				t.Fatalf("status = %q, want %q", status, tc.want)
			}
			n := 0
			for _, m := range msgs {
				if !m.Owner {
					n++
				}
			}
			if n != tc.answers {
				t.Fatalf("answers = %d, want %d: %+v", n, tc.answers, msgs)
			}
		})
	}
}

// listMessages hands the status the page said on (RemotePage.Status), and nothing it does not know.
func TestGeminiTasksListMessagesCarriesStatus(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	for _, tc := range []struct{ page, want string }{
		{"ready", "ready"}, {"running", "running"}, {"waiting", "waiting"}, {"", ""}, {"bogus", ""},
	} {
		fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
			if strings.Contains(req.Script, `"checkRunning":true`) && strings.Contains(req.Script, "return { messages, omitted, status }") {
				return hubOutput(t, map[string]any{"status": tc.page, "messages": []map[string]any{
					{"id": "r_1:u", "at": 1795681464152, "owner": true, "text": "开始"},
					{"id": "rc_1", "at": 1795681464153, "owner": false, "text": "全部完成"},
				}}), nil
			}
			return RunResult{}, errors.New("unexpected script")
		}}
		page, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 20})
		if err != nil {
			t.Fatalf("%q: %v", tc.page, err)
		}
		if page.Status != tc.want || len(page.Messages) != 2 {
			t.Fatalf("%q: status = %q (want %q), messages = %d", tc.page, page.Status, tc.want, len(page.Messages))
		}
	}
}
