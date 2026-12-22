package cursorcloud

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
)

const (
	envID     = "8f14e45f-ceea-4e6b-9c3a-1d2e3f4a5b6c"
	envPath   = "/v1/environments/" + envID
	bid       = "bld-20260930-3c59dc04-8a1d-4b6e-9f2a-7e5d1c0b9a8f"
	match     = `{"id":"` + envID + `","name":"mac-smoke"}`
	macConfig = `{"id":"` + envID + `","name":"mac-smoke","environmentJson":"{\"platform\":\"macos\"}"}`
	builds    = `{"items":[{"id":"` + bid + `","environmentId":"` + envID + `","status":"SUCCEEDED","draft":false}]}`
	active    = `{"type":"build","buildId":"` + bid + `"}`
)

func envFixture(t *testing.T, r *http.Request) *http.Response {
	t.Helper()
	if r.Method != "GET" {
		t.Fatal("unexpected write")
	}
	switch r.URL.Path {
	case "/v1/environments":
		if r.URL.Query().Get("query") != "mac-smoke" || r.URL.Query().Get("named") != "true" {
			t.Fatalf("filter %s", r.URL)
		}
		return response(r, 200, `{"items":[`+match+`]}`)
	case envPath:
		return response(r, 200, macConfig)
	case envPath + "/builds":
		if r.URL.RawQuery != "limit=1" {
			t.Fatal("must check newest regardless of status")
		}
		return response(r, 200, builds)
	case envPath + "/builds/active":
		return response(r, 200, active)
	default:
		t.Fatalf("unexpected route %s", r.URL)
		return nil
	}
}

func TestStartRefusesUnverifiedTargetsBeforeWriting(t *testing.T) {
	const list = "/v1/environments"
	const last = envPath + "/builds"
	for _, tc := range []struct{ label, path, body, code string }{
		{"unnamed", list, `{"items":[]}`, CodeEnvironment},
		{"partial", list, `{"items":[{"name":"mac-smoke-old"}]}`, CodeEnvironment},
		{"ambiguous", list, `{"items":[` + match + "," + match + `]}`, CodeEnvironment},
		{"ambiguous later page", list, `{"items":[` + match + `],"nextCursor":"next"}`, CodeEnvironment},
		{"unfinished pages", list, `{"items":[],"nextCursor":"next"}`, provider.CodeBadResponse},
		{"bad cursor", list, `{"items":[` + match + `],"nextCursor":null}`, provider.CodeBadResponse},
		{"invalid id", list, `{"items":[{"name":"mac-smoke","id":"../agents"}]}`, provider.CodeBadResponse},
		{"renamed", envPath, strings.Replace(macConfig, "mac-smoke", "other", 1), CodeEnvironment},
		{"ubuntu", envPath, strings.Replace(macConfig, "macos", "ubuntu", 1), CodePlatform},
		{"repo override", envPath, strings.Replace(macConfig, `{"id"`, `{"repoFile":{},"id"`, 1), CodePlatform},
		{"default", envPath, match, CodePlatform},
		{"invalid config", envPath, strings.Replace(macConfig, "platform", "not-platform", 1), CodePlatform},
		{"draft", last, strings.Replace(builds, "false", "true", 1), CodeBuild},
		{"draft missing", last, strings.Replace(builds, `,"draft":false`, "", 1), CodeBuild},
		{"failed", last, strings.Replace(builds, "SUCCEEDED", "FAILED", 1), CodeBuild},
		{"in progress", last, strings.Replace(builds, "SUCCEEDED", "IN_PROGRESS", 1), CodeBuild},
		{"no build", last, `{"items":[]}`, CodeBuild},
		{"deleted snapshot", last, strings.Replace(builds, `"draft":false`, `"draft":false,"snapshotState":"DELETED"`, 1), CodeBuild},
		{"different env", last, strings.Replace(builds, envID, "other", 1), CodeBuild},
		{"default image", last + "/active", `{"type":"universal_image"}`, CodeBuild},
		{"older build", last + "/active", strings.Replace(active, "0930", "0929", 1), CodeBuild},
	} {
		t.Run(tc.label, func(t *testing.T) {
			a := stub(t, "mac-smoke", func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" {
					t.Fatal("unexpected write")
				}
				if r.URL.Path == tc.path {
					return response(r, 200, tc.body), nil
				}
				return envFixture(t, r), nil
			})
			_, _, err := a.CreateSession(context.Background(), "fake-cursor-test-key", "Smoke", "OS only")
			if provider.CodeOf(err) != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}
}

func TestCheckStartPaginatesAndStopsOnReadError(t *testing.T) {
	for _, status := range []int{200, 403, 404, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			pages := 0
			a := stub(t, "mac-smoke", func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v1/environments" {
					pages++
					if pages == 1 {
						return response(r, 200, `{"items":[],"nextCursor":"a+b"}`), nil
					}
					if r.URL.Query().Get("cursor") != "a+b" {
						t.Fatal(r.URL)
					}
				}
				if r.URL.Path == envPath && status != 200 {
					return response(r, status, `{"message":"do-not-expose"}`), nil
				}
				return envFixture(t, r), nil
			})
			v, err := a.CheckStart(context.Background(), "fake-cursor-test-key")
			if pages != 2 || (status == 200 && (err != nil || v.EnvironmentID != envID || v.BuildID != bid)) || (status != 200 && (err == nil || strings.Contains(err.Error(), "do-not-expose"))) {
				t.Fatalf("pages=%d target=%+v err=%v", pages, v, err)
			}
		})
	}
}

func TestPlatformSelectionFailClosed(t *testing.T) {
	for _, tc := range []struct {
		target, guest string
		change        bool
	}{
		{"", "ubuntu", false}, {"windows", "ubuntu", false}, {"ubuntu", "windows", false},
		{"linux", "linux", false}, {"windows", "windows", true}, {"macos", "macos", true},
	} {
		t.Run(tc.target+"-"+tc.guest, func(t *testing.T) {
			var a *Adapter
			a = stub(t, "", func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" {
					t.Fatal("unexpected write")
				}
				if r.URL.Path == envPath {
					return response(r, 200, strings.Replace(macConfig, "macos", tc.guest, 1)), nil
				}
				if tc.change && r.URL.Path == envPath+"/builds/active" {
					a.SetTarget("mac-smoke", "ubuntu")
				}
				return envFixture(t, r), nil
			})
			a.SetTarget("mac-smoke", tc.target)
			_, _, err := a.CreateSession(t.Context(), "fake-cursor-test-key", "Smoke", "Only OS")
			if err == nil {
				t.Fatal("unexpected launch")
			}
		})
	}
}

func TestTaskLocalTargetAndRevokedGrant(t *testing.T) {
	a := stub(t, "other", func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("revoked grant allowed write")
		}
		return envFixture(t, r), nil
	})
	a.SetTarget("other", "ubuntu")
	called := false
	task := a.ForTask("mac-smoke", "macos", func(got provider.StartTarget, _ string) error {
		called = true
		if got.BuildID != bid || got.EnvironmentID != envID || got.Platform != "macos" {
			t.Fatal("unverified target")
		}
		return &provider.Error{Code: provider.CodeUnavailable}
	})
	_, _, err := task.CreateSession(context.Background(), "fake-cursor-test-key", "test", "test")
	if !called || provider.CodeOf(err) != provider.CodeUnavailable {
		t.Fatal("missing live grant check")
	}
	if n, os := a.Target(); n != "other" || os != "ubuntu" {
		t.Fatal("registry settings changed")
	}
}

func TestNamedEnvironmentPages(t *testing.T) {
	a := stub(t, "", func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Path != "/v1/environments" || r.URL.Query().Get("named") != "true" {
			t.Fatal("expected only named metadata")
		}
		if r.URL.Query().Get("cursor") == "" {
			return response(r, 200, `{"items":[`+match+`],"nextCursor":"next"}`), nil
		}
		return response(r, 200, `{"items":[`+match+`,{"id":"`+envID+`","name":"second","setup":"not returned"}]}`), nil
	})
	got, e := a.NamedEnvironments(context.Background(), "fake-cursor-test-key")
	if e != nil || len(got) != 2 || got[0] != "mac-smoke" || got[1] != "second" {
		t.Fatal("unexpected environment listing")
	}
}
