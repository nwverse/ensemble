package cursorcloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestCloudInspect(t *testing.T) {
	const base = "/v1/agents/" + testAgent
	const key = "fake-cursor-test-key"
	for _, tc := range []struct {
		scenario string
		reads    int
		code     string
	}{
		{"normal", 3, ""}, {"no screenshot", 3, ""}, {"artifact denied", 3, ""}, {"malformed artifact", 3, ""}, {"no run", 2, ""}, {"expired", 3, ""}, {"unauthorized", 1, provider.CodeAuthFailed}, {"bad run", 1, provider.CodeBadResponse}, {"foreign agent", 2, provider.CodeBadResponse}, {"bad status", 2, provider.CodeBadResponse},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			n := 0
			a := stub(t, "", func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" || r.URL.RawQuery != "" {
					t.Fatal("unexpected mutation or query")
				}
				n++
				switch r.URL.Path {
				case base:
					rid := testRun
					switch tc.scenario {
					case "unauthorized":
						return response(r, 401, `{"error":"private"}`), nil
					case "no run":
						rid = ""
					case "bad run":
						rid = "../invalid"
					}
					return response(r, 200, fmt.Sprintf(`{"id":%q,"status":"IDLE","latestRunId":%q,"url":"https://invalid.example/private"}`, testAgent, rid)), nil
				case base + "/runs/" + testRun:
					id, status := testAgent, "FINISHED"
					switch tc.scenario {
					case "foreign agent":
						id = "bc-00000000-0000-0000-0000-000000000099"
					case "bad status":
						status = "private"
					case "expired":
						status = "EXPIRED"
					}
					return response(r, 200, fmt.Sprintf(`{"id":%q,"agentId":%q,"status":%q,"result":"private","createdAt":"2026-04-13T18:30:00Z","updatedAt":"2026-04-13T18:31:00Z"}`, testRun, id, status)), nil
				case base + "/artifacts":
					switch tc.scenario {
					case "no screenshot":
						return response(r, 200, `{"items":[]}`), nil
					case "artifact denied":
						return response(r, 403, `{"url":"private"}`), nil
					case "malformed artifact":
						return response(r, 200, `{"items":[null]}`), nil
					}
					return response(r, 200, `{"items":[{"path":"private.PNG","sizeBytes":500,"updatedAt":"2026-04-13T18:29:00Z"},{"path":"private.mov","sizeBytes":11,"updatedAt":"2026-04-13T18:30:30Z"},{"path":"private.png","sizeBytes":0,"updatedAt":"2026-04-13T18:31:00Z"}]}`), nil
				default:
					t.Fatal("unexpected endpoint")
				}
				return nil, nil
			})
			report, err := a.InspectCloud(t.Context(), key, testAgent)
			if n != tc.reads {
				t.Fatalf("%d requests", n)
			}
			if tc.code != "" {
				var e *provider.Error
				if !errors.As(err, &e) || e.Code != tc.code {
					t.Fatal(err)
				}
				return
			}
			b, _ := json.Marshal(report)
			if err != nil || strings.Contains(string(b), "private") || report.AgentID != testAgent {
				t.Fatalf("%s %v", b, err)
			}
			m := report.Artifacts
			switch tc.scenario {
			case "normal":
				if m == nil || m.Images != 1 || m.Videos != 1 || m.OlderMedia != 1 || m.LatestMediaMs <= report.RunStartMs {
					t.Fatal(string(b))
				}
			case "expired":
				if report.RunStatus != "EXPIRED" {
					t.Fatal(string(b))
				}
			case "artifact denied", "malformed artifact":
				if m != nil {
					t.Fatal("unknown treated as empty")
				}
			case "no screenshot":
				if m == nil || m.Images != 0 || m.Videos != 0 {
					t.Fatal("missing screenshot")
				}
			case "no run":
				if report.RunID != "" || m == nil || m.OlderMedia != 0 {
					t.Fatal("inferred a run")
				}
			}
		})
	}
}

func TestCloudListDeduplicatesAgentIDs(t *testing.T) {
	count := 0
	a := stub(t, "", func(r *http.Request) (*http.Response, error) {
		count++
		next := ""
		if count == 1 {
			next = "page2"
		}
		return response(r, 200, fmt.Sprintf(`{"items":[{"id":%q},{"id":"../invalid"}],"nextCursor":%q}`, testAgent, next)), nil
	})
	sessions, err := a.ListSessions(t.Context(), "fake-cursor-test-key")
	if err != nil || count != 2 || len(sessions) != 1 || sessions[0].ExternalID != testAgent {
		t.Fatal(sessions, err)
	}
}
