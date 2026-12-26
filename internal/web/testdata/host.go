// Test-only synthetic Persona host. The bridge uses stdin/stdout, never a network listener.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/serve"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
	"github.com/nwverse/ensemble/internal/web/companion"
	"github.com/nwverse/persona/sdk/go/ext"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// The real adapter uses this transport exclusively. Never forward a request.
type cursorFixture struct {
	lost     atomic.Bool
	accepted atomic.Value
	reads    atomic.Int32
	launches atomic.Int32
	changed  atomic.Bool
	renamed  atomic.Bool
	verified atomic.Bool
}

func (f *cursorFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	const env = "8f14e45f-ceea-4e6b-9c3a-1d2e3f4a5b6c"
	const path = "/v1/environments/" + env
	build := "bld-20260930-3c59dc04-8a1d-4b6e-9f2a-7e5d1c0b9a8f"
	if f.changed.Load() {
		build = "bld-20260930-3c59dc04-8a1d-4b6e-9f2a-7e5d1c0b9a80"
	}
	if r.URL.Host != "api.cursor.com" || r.Header.Get("Authorization") == "" {
		return nil, errors.New("unexpected endpoint")
	}
	type obj = map[string]any
	var body obj
	switch r.URL.Path {
	case "/v1/me":
		body = obj{"userId": 42, "userEmail": "fixture@example.invalid"}
	case "/v1/environments":
		body = obj{"items": []obj{{"id": env, "name": "mac-smoke"}}}
	case path:
		name := "mac-smoke"
		if f.renamed.Load() {
			name = "renamed"
		}
		body = obj{"id": env, "name": name, "environmentJson": `{"platform":"macos"}`}
	case path + "/builds":
		body = obj{"items": []obj{{"id": build, "environmentId": env, "draft": false, "status": "SUCCEEDED", "snapshotState": "ACTIVE"}}}
	case path + "/builds/active":
		body = obj{"type": "build", "buildId": build}
	case "/v1/agents":
		if r.Method == "POST" {
			f.launches.Add(1)
			var in struct {
				AgentID string
				Env     struct{ Name string }
				Prompt  struct{ Text string }
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.Env.Name != "mac-smoke" || (in.Prompt.Text != "fixture task" && !(strings.HasPrefix(in.Prompt.Text, "fixture task\n") && strings.Contains(in.Prompt.Text, "端到端验证要求"))) {
				return nil, errors.New("unexpected task")
			}
			f.verified.Store(in.Prompt.Text != "fixture task")
			if f.lost.Load() {
				f.accepted.Store(in.AgentID)
				return nil, io.ErrUnexpectedEOF
			}
			body = obj{"agent": obj{"id": in.AgentID, "name": "Fixture launched", "status": "RUNNING"}, "run": obj{"id": "run-3c59dc04-8a1d-4b6e-9f2a-7e5d1c0b9a8f", "agentId": in.AgentID}}
		} else {
			body = obj{"items": []obj{}}
		}
	default:
		body = obj{"items": []obj{}}
		if id, ok := f.accepted.Load().(string); ok && r.Method == "GET" && r.URL.Path == "/v1/agents/"+id {
			f.reads.Add(1)
			if f.lost.Load() {
				return nil, io.ErrUnexpectedEOF
			}
			body = obj{"id": id, "latestRunId": "run-3c59dc04-8a1d-4b6e-9f2a-7e5d1c0b9a8f"}
		}
	}
	b, _ := json.Marshal(body)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
}
func main() {
	fixture := new(cursorFixture)
	ctx := context.Background()
	open := func(name string) *core.Club {
		path := filepath.Join(os.Args[1], name+".sqlite")
		_, err := os.Stat(path)
		c := core.New(core.Options{Registry: provider.NewRegistry(echo.New(), cursorcloud.New(&http.Client{Transport: fixture}, "")), FollowUps: []time.Duration{}, OpenSpace: func(space string) (store.Store, vault.Vault, error) {
			db, e := store.OpenSQLite(path)
			return db, vault.NewMemory(), e
		}})
		s, e := c.Space(ctx, core.DefaultSpace)
		must(e)
		if os.IsNotExist(err) {
			for _, id := range []string{"alpha", "beta"} {
				_, e = s.AddAccount(ctx, protocol.AddAccountParams{Provider: "echo", Credential: "echo-fixture-" + id})
				must(e)
			}
		}
		return c
	}
	standalone := open("standalone")
	defer standalone.Close()
	key := serve.NewLocalKey()
	server := httptest.NewServer(serve.NewWithOptions(standalone, serve.Options{Web: true, LocalKey: key}).Handler())
	defer server.Close()
	// Acquire the startup URL using the same one-time local key as serve --web.
	granted := true
	pages := map[string]ext.Page{}
	for _, id := range []string{"one", "two"} {
		c := open(id)
		defer c.Close()
		pages[id] = companion.Page(c, func(context.Context, string, json.RawMessage) error {
			if !granted {
				return errors.New("revoked")
			}
			return nil
		})
	}
	enc := json.NewEncoder(os.Stdout)
	must(enc.Encode(map[string]string{"url": server.URL + "/?key=" + key}))
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var in struct {
			Owner, Kind, Name string
			Params            json.RawMessage
		}
		must(json.Unmarshal(scan.Bytes(), &in))
		var data json.RawMessage
		var err error
		switch in.Kind {
		case "fault":
			fixture.lost.Store(in.Name == "on")
			data, _ = json.Marshal(map[string]any{"id": fixture.accepted.Load(), "reads": fixture.reads.Load(), "posts": fixture.launches.Load()})
		case "count":
			data, _ = json.Marshal(fixture.launches.Load())
		case "verified":
			data, _ = json.Marshal(fixture.verified.Load())
		case "rename":
			fixture.renamed.Store(in.Name == "on")
		case "change":
			fixture.changed.Store(in.Name == "on")
		case "revoke":
			granted = false
		case "query":
			var req ext.QueryRequest
			req.Query = in.Name
			req.Params = in.Params
			result, e := pages[in.Owner].Query(ctx, &req)
			err = e
			if e == nil {
				data = result.Data
			}
		case "action":
			var req ext.UIRequest
			req.Action = in.Name
			req.Params = in.Params
			result, e := pages[in.Owner].BundleAction(ctx, &req)
			err = e
			if e == nil {
				data = result.Data
			}
		default:
			err = fmt.Errorf("unexpected bridge call")
		}
		must(enc.Encode(map[string]any{"ok": err == nil, "data": data}))
	}
}
