package cursorcloud

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestProofNeedsEvidenceFromTheLaunchedRun(t *testing.T) {
	const tag = "abc234def567"
	const pass = "done\n\nENSEMBLE_E2E " + tag + " PASS"
	const otherRun = "run-00000000-0000-0000-0000-000000000009"
	art := func(name string, size int, at string) string {
		return fmt.Sprintf(`{"path":"artifacts/%s","sizeBytes":%d,"updatedAt":"2026-04-13T%sZ"}`, name, size, at)
	}
	shot := art("e2e-"+tag+"-after.png", 9, "18:40:00")
	for _, tc := range []struct {
		name, status, result, items, run, want string
	}{
		{"screenshot", "FINISHED", pass, shot, testRun, provider.ProofReported},
		{"video", "FINISHED", "`ENSEMBLE_E2E " + tag + " PASS`", art("demo/e2e-"+tag+"-flow.mp4", 9, "18:40:00"), testRun, provider.ProofReported},
		{"older media beside fresh", "FINISHED", pass, art("old.png", 9, "18:00:00") + "," + shot, testRun, provider.ProofReported},
		{"no media", "FINISHED", pass, "", testRun, provider.ProofMissing},
		{"empty file", "FINISHED", pass, art("e2e-"+tag+"-after.png", 0, "18:40:00"), testRun, provider.ProofMissing},
		{"only a log", "FINISHED", pass, art("e2e-"+tag+"-run.log", 9, "18:40:00"), testRun, provider.ProofMissing},
		{"fresh but untagged", "FINISHED", pass, art("after.png", 9, "18:40:00"), testRun, provider.ProofMissing},
		{"tag of another launch", "FINISHED", pass, art("e2e-zzz234def567-after.png", 9, "18:40:00"), testRun, provider.ProofMissing},
		{"tagged but old", "FINISHED", pass, art("e2e-"+tag+"-after.png", 9, "18:29:59"), testRun, provider.ProofStale},
		{"old media", "FINISHED", pass, art("old.png", 9, "18:00:00"), testRun, provider.ProofStale},
		{"old media and fresh untagged", "FINISHED", pass, art("old.png", 9, "18:00:00") + "," + art("after.png", 9, "18:40:00"), testRun, provider.ProofMissing},
		{"bad artifact time", "FINISHED", pass, `{"path":"e2e-` + tag + `-a.png","sizeBytes":9,"updatedAt":"later"}`, testRun, provider.ProofUnavailable},
		{"artifacts denied", "FINISHED", pass, "denied", testRun, provider.ProofUnavailable},
		{"no verdict", "FINISHED", "looks good", shot, testRun, provider.ProofNoReport},
		{"verdict not last", "FINISHED", pass + "\nmore", shot, testRun, provider.ProofNoReport},
		{"verdict of another launch", "FINISHED", "ENSEMBLE_E2E zzz234def567 PASS", shot, testRun, provider.ProofNoReport},
		{"request echoed", "FINISHED", ProofRequest(tag), shot, testRun, provider.ProofNoReport},
		{"reported failure", "FINISHED", "ENSEMBLE_E2E " + tag + " FAIL", shot, testRun, provider.ProofFailed},
		{"reported blocked", "FINISHED", "ENSEMBLE_E2E " + tag + " BLOCKED", "", testRun, provider.ProofBlocked},
		{"still running", "RUNNING", "", shot, testRun, provider.ProofRunning},
		{"errored", "ERROR", pass, shot, testRun, provider.ProofUnfinished},
		{"cancelled", "CANCELLED", pass, shot, testRun, provider.ProofUnfinished},
		{"later run", "FINISHED", pass, shot, otherRun, provider.ProofOtherRun},
		{"launch unconfirmed", "FINISHED", pass, shot, "", provider.ProofUntracked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := stub(t, "", func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet {
					t.Fatal("inspection wrote")
				}
				switch {
				case strings.HasSuffix(r.URL.Path, "/artifacts"):
					if tc.items == "denied" {
						return response(r, 403, `{}`), nil
					}
					return response(r, 200, `{"items":[`+tc.items+`]}`), nil
				case strings.Contains(r.URL.Path, "/runs/"):
					result, _ := json.Marshal(tc.result)
					return response(r, 200, fmt.Sprintf(`{"id":%q,"agentId":%q,"status":%q,"result":%s,"createdAt":"2026-04-13T18:30:00Z","updatedAt":"2026-04-13T18:45:00Z","git":{"branches":[{"repoUrl":"github.com/private/repo","prUrl":"https://github.com/private/repo/pull/1"}]}}`, testRun, testAgent, tc.status, result)), nil
				}
				return response(r, 200, fmt.Sprintf(`{"id":%q,"status":"IDLE","latestRunId":%q}`, testAgent, testRun)), nil
			})
			got, err := a.InspectProof(t.Context(), "fake-cursor-test-key", testAgent, &Proof{Tag: tag, Run: tc.run})
			if err != nil || got.Proof != tc.want || !got.PullRequest {
				t.Fatalf("got %q, want %q: %v", got.Proof, tc.want, err)
			}
			if b, _ := json.Marshal(got); strings.Contains(string(b), "private") || strings.Contains(string(b), tag) {
				t.Fatalf("report leaks names: %s", b)
			}
			// The same agent without a request never gains a verdict.
			if got, err = a.InspectCloud(t.Context(), "fake-cursor-test-key", testAgent); err != nil || got.Proof != "" {
				t.Fatalf("unrequested verdict %q %v", got.Proof, err)
			}
		})
	}
}
