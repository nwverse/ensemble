package cursorcloud

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

const machineKey = "fake-cursor-test-key"

func machineID(n int) string  { return fmt.Sprintf("bc-00000000-0000-0000-0000-%012d", n) }
func machineRun(n int) string { return fmt.Sprintf("run-00000000-0000-0000-0000-%012d", n) }

// machineJSON is an agent as the API answers it, with what must never be read out of it.
func machineJSON(n int, status, env, updated string) string {
	return fmt.Sprintf(`{"id":%q,"name":"SECRET-TITLE from the prompt","status":%q,"env":%s,"url":"https://evil.example/?token=SECRET","createdAt":"2026-12-01T00:00:00Z","updatedAt":%q,"latestRunId":%q}`,
		machineID(n), status, env, updated, machineRun(n))
}

// readOnlyRoutes are the only requests looking at machines may make: stored metadata, all GET.
var readOnlyRoutes = regexp.MustCompile(`^GET /v1/(agents|agents/bc-[0-9a-f-]+|agents/bc-[0-9a-f-]+/runs/run-[0-9a-f-]+|environments|environments/[0-9a-f-]+)$`)

type machineAPI struct {
	mu    sync.Mutex
	calls []string
}

func (m *machineAPI) count(prefix string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func machineStub(t *testing.T, answer func(path string, q map[string][]string) (int, string)) (*Adapter, *machineAPI) {
	api := &machineAPI{}
	return stub(t, "", func(r *http.Request) (*http.Response, error) {
		line := r.Method + " " + r.URL.Path
		if !readOnlyRoutes.MatchString(line) || r.Body != nil && r.ContentLength > 0 {
			t.Errorf("not a read of stored metadata: %s", line)
		}
		api.mu.Lock()
		api.calls = append(api.calls, line)
		api.mu.Unlock()
		code, body := answer(r.URL.Path, r.URL.Query())
		return response(r, code, body), nil
	}), api
}

func TestListMachines(t *testing.T) {
	const cloud = `{"type":"cloud","name":"Web app"}`
	run := map[string]string{machineRun(1): "RUNNING", machineRun(2): "FINISHED", machineRun(6): "CREATING", machineRun(7): "NEW_WORD"}
	a, _ := machineStub(t, func(path string, q map[string][]string) (int, string) {
		switch {
		case path == "/v1/agents":
			if q["limit"][0] != "100" || q["includeArchived"][0] != "false" {
				t.Errorf("query %v", q)
			}
			if len(q["cursor"]) == 0 {
				return 200, `{"items":[` + strings.Join([]string{
					machineJSON(1, "ACTIVE", cloud, "2026-12-20T00:00:00Z"),
					machineJSON(2, "ACTIVE", `{"type":"cloud"}`, "2026-12-19T00:00:00Z"),
					machineJSON(3, "ARCHIVED", cloud, "2026-12-26T00:00:00Z"),
					machineJSON(4, "ACTIVE", `{"type":"pool","name":"mine"}`, "2026-12-26T00:00:00Z"),
				}, ",") + `],"nextCursor":"p2"}`
			}
			return 200, `{"items":[` + strings.Join([]string{
				machineJSON(1, "ACTIVE", cloud, "2026-12-20T00:00:00Z"), // moved between the pages
				machineJSON(5, "IDLE", `{"type":"cloud","name":"Edited"}`, "2026-12-25T00:00:00Z"),
				machineJSON(6, "ACTIVE", `{"type":"cloud","name":"Twice"}`, "2026-12-18T00:00:00Z"),
				machineJSON(7, "ACTIVE", `{"type":"machine","name":"my-mac"}`, "2026-12-26T00:00:00Z"),
			}, ",") + `]}`
		case strings.Contains(path, "/runs/"):
			parts := strings.Split(path, "/")
			return 200, fmt.Sprintf(`{"id":%q,"agentId":%q,"status":%q,"result":"SECRET-REPLY"}`, parts[5], parts[3], run[parts[5]])
		case path == "/v1/environments":
			if _, empty := q["query"]; empty {
				t.Error("the API refuses an empty query")
			}
			return 200, `{"items":[{"id":"` + envID + `","name":"Web app"},{"id":"8f14e45f-ceea-4e6b-9c3a-000000000002","name":"Edited"},
				{"id":"8f14e45f-ceea-4e6b-9c3a-000000000003","name":"Twice"},{"id":"8f14e45f-ceea-4e6b-9c3a-000000000004","name":"Twice"}]}`
		case path == envPath:
			return 200, `{"id":"` + envID + `","environmentJson":"{\"platform\":\"macos\",\"install\":\"SECRET-SETUP\"}","updatedAt":"2026-11-01T00:00:00Z"}`
		case path == "/v1/environments/8f14e45f-ceea-4e6b-9c3a-000000000002":
			return 200, `{"id":"8f14e45f-ceea-4e6b-9c3a-000000000002","environmentJson":"{\"platform\":\"ubuntu\"}","updatedAt":"2026-12-24T00:00:00Z"}`
		}
		t.Errorf("unexpected read of %s", path)
		return 404, `{}`
	})
	got, err := a.ListMachines(context.Background(), machineKey, 10)
	if err != nil || got.Partial {
		t.Fatalf("%+v %v", got, err)
	}
	want := []provider.Machine{ // the last used first, whatever page it came on
		{ID: machineID(5), State: provider.MachineUnknown, Note: provider.MachineNoteIdle, Environment: "Edited", OS: "Ubuntu"},
		{ID: machineID(1), State: provider.MachineRunning, Note: provider.MachineNoteWorking, Environment: "Web app", OS: "macOS", OSCurrent: true},
		{ID: machineID(2), State: provider.MachineUnknown, Note: provider.MachineNoteIdle},
		{ID: machineID(6), State: provider.MachineStarting, Environment: "Twice"},
	}
	if len(got.Machines) != len(want) {
		t.Fatalf("machines = %+v", got.Machines)
	}
	for i, m := range got.Machines {
		if m.LastUsedMs == 0 || m.URL != "https://cursor.com/agents/"+m.ID {
			t.Errorf("%d: %+v", i, m)
		}
		m.LastUsedMs, m.URL = 0, ""
		if m != want[i] {
			t.Errorf("%d: %+v, want %+v", i, m, want[i])
		}
	}
	if s := fmt.Sprintf("%+v", got); strings.Contains(s, "SECRET") || strings.Contains(s, machineKey) {
		t.Errorf("a title, reply, setup or key got out: %s", s)
	}
	if top, err := a.ListMachines(context.Background(), machineKey, 2); err != nil || !top.Partial || len(top.Machines) != 2 || top.Machines[1].ID != machineID(1) {
		t.Errorf("limit: %+v %v", top, err)
	}
}

func TestListMachinesPagesAndFailures(t *testing.T) {
	list := func(items, next string) string { return `{"items":[` + items + `]` + next + `}` }
	idle := func(n int) string { return machineJSON(n, "IDLE", `{"type":"cloud"}`, "2026-12-20T00:00:00Z") }
	for _, tc := range []struct {
		name    string
		page    func(n int) (int, string)
		code    string
		want    int
		partial bool
		pages   int
	}{
		{"nothing", func(int) (int, string) { return 200, list("", "") }, "", 0, false, 1},
		{"refused key", func(int) (int, string) { return 401, `{"message":"SECRET"}` }, provider.CodeAuthFailed, 0, false, 1},
		{"rate limited", func(int) (int, string) { return 429, `{}` }, provider.CodeRateLimited, 0, false, 1},
		{"server error", func(int) (int, string) { return 500, `{}` }, provider.CodeUpstreamError, 0, false, 1},
		{"no list", func(int) (int, string) { return 200, `{}` }, provider.CodeBadResponse, 0, false, 1},
		{"later page fails", func(n int) (int, string) {
			if n == 2 {
				return 429, `{}`
			}
			return 200, list(idle(n), `,"nextCursor":"n"`)
		}, "", 1, true, 2},
		{"cursor repeats", func(n int) (int, string) { return 200, list(idle(n), `,"nextCursor":"same"`) }, "", 2, true, 2},
		{"more than the page limit", func(n int) (int, string) { return 200, list(idle(n), fmt.Sprintf(`,"nextCursor":"n%d"`, n)) }, "", maxAgentPages, true, maxAgentPages},
		{"unreadable rows", func(int) (int, string) {
			return 200, list(idle(1)+`,{"id":"../x","env":{"type":"cloud"}},{"id":"`+machineID(9)+`","status":"IDLE"}`, "")
		}, "", 1, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			a, api := machineStub(t, func(path string, _ map[string][]string) (int, string) { n++; return tc.page(n) })
			got, err := a.ListMachines(context.Background(), machineKey, 50)
			if (err == nil) != (tc.code == "") || err != nil && provider.CodeOf(err) != tc.code {
				t.Fatalf("err = %v, want %q", err, tc.code)
			}
			if len(got.Machines) != tc.want || got.Partial != tc.partial || api.count("GET /v1/agents") != tc.pages {
				t.Errorf("%d machines, partial %v, %d pages", len(got.Machines), got.Partial, api.count("GET /v1/agents"))
			}
		})
	}
}

// What is read besides the list never fails it: the state stays unknown and the system unsaid, and a 429 stops it.
func TestMachineDetailsMayFail(t *testing.T) {
	var items []string
	for n := 1; n <= 40; n++ {
		items = append(items, machineJSON(n, "ACTIVE", `{"type":"cloud","name":"Web app"}`, "2026-12-20T00:00:00Z"))
	}
	for _, code := range []int{403, 429, 500} {
		a, api := machineStub(t, func(path string, _ map[string][]string) (int, string) {
			if path == "/v1/agents" {
				return 200, `{"items":[` + strings.Join(items, ",") + `]}`
			}
			return code, `{}`
		})
		got, err := a.ListMachines(context.Background(), machineKey, 50)
		if err != nil || len(got.Machines) != 40 || slices.ContainsFunc(got.Machines, func(m provider.Machine) bool {
			return m.State != provider.MachineUnknown || m.Note != provider.MachineNoteUnread || m.OS != ""
		}) {
			t.Errorf("%d: %+v %v", code, got, err)
		}
		if runs := api.count("GET /v1/agents/"); code == 429 && runs > machineReaders {
			t.Errorf("%d reads after the service asked to slow down", runs)
		}
	}
}

func TestReadMachine(t *testing.T) {
	const cloud = `{"type":"cloud"}`
	for _, tc := range []struct {
		name, id string
		status   int
		body     string
		state    provider.MachineState
		note     provider.MachineNote
		code     string
	}{
		{"running", machineID(1), 200, machineJSON(1, "ACTIVE", cloud, ""), provider.MachineRunning, provider.MachineNoteWorking, ""},
		{"idle is not off", machineID(1), 200, machineJSON(1, "IDLE", cloud, ""), provider.MachineUnknown, provider.MachineNoteIdle, ""},
		{"archived says why", machineID(1), 200, machineJSON(1, "ARCHIVED", cloud, ""), provider.MachineUnknown, provider.MachineNoteArchived, ""},
		{"a new word", machineID(1), 200, machineJSON(1, "PAUSED", cloud, ""), provider.MachineUnknown, provider.MachineNoteUnread, ""},
		{"gone", machineID(1), 404, `{}`, "", "", provider.CodeNotFound},
		{"self-hosted", machineID(1), 200, machineJSON(1, "ACTIVE", `{"type":"pool"}`, ""), "", "", provider.CodeNotFound},
		{"another agent", machineID(1), 200, machineJSON(2, "ACTIVE", cloud, ""), "", "", provider.CodeBadResponse},
		{"not an id", "../me", 200, `{}`, "", "", provider.CodeNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, api := machineStub(t, func(path string, _ map[string][]string) (int, string) {
				if strings.Contains(path, "/runs/") {
					return 200, fmt.Sprintf(`{"id":%q,"agentId":%q,"status":"RUNNING"}`, machineRun(1), machineID(1))
				}
				return tc.status, tc.body
			})
			m, err := a.ReadMachine(context.Background(), machineKey, tc.id)
			if tc.code != "" {
				if provider.CodeOf(err) != tc.code || tc.id == "../me" && len(api.calls) != 0 {
					t.Fatalf("%v, calls %v", err, api.calls)
				}
				return
			}
			if err != nil || m.State != tc.state || m.Note != tc.note {
				t.Errorf("%+v %v", m, err)
			}
			if tc.state != provider.MachineRunning && api.count("GET") != 1 {
				t.Errorf("calls %v", api.calls)
			}
		})
	}
}
