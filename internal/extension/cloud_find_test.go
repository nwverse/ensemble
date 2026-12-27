package extension

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
)

// pressAs presses the button of a drawn view as the apps do: the page's fields go along only when its action submits.
func pressAs(v *wire.View, action string, typed map[string]string) (values map[string]string, found bool) {
	fields := map[string]string{}
	var press *wire.Action
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == "field" {
				fields[c.Name] = c.Value
			}
			if c.Type == "button" && c.Action != nil && c.Action.ID == action {
				press = c.Action
			}
		}
	}
	if press == nil {
		return nil, false
	}
	if press.Submit {
		values = map[string]string{}
		for k, start := range fields {
			values[k] = start
			if t, ok := typed[k]; ok {
				values[k] = t
			}
		}
	}
	return values, true
}

func TestCloudFindSendsItsForm(t *testing.T) {
	const (
		mine   = "bc-11111111-1111-4111-8111-111111111111"
		others = "bc-22222222-2222-4222-8222-222222222222"
	)
	offline := &http.Client{Transport: cursorFixtureHTTP(func(r *http.Request) (*http.Response, error) {
		t.Errorf("finding a task contacted Cursor: %s %s", r.Method, r.URL.Path)
		return nil, http.ErrHandlerTimeout
	})}
	club := core.New(core.Options{Registry: provider.NewRegistry(cursorcloud.New(offline, "")), FollowUps: []time.Duration{}, WatchLimit: -1, NoRecovery: true})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), nil)
	space, err := club.Space(t.Context(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	for account, id := range map[string]string{"one": mine, "two": others} {
		if err := space.Store().InsertAccount(t.Context(), store.Account{AccountID: account, Provider: cursorcloud.Name, Status: protocol.AccountActive}); err != nil {
			t.Fatal(err)
		}
		if _, err := space.Store().UpsertSessions(t.Context(), []store.Session{{SessionKey: core.SessionKey(cursorcloud.Name, account, id), Provider: cursorcloud.Name,
			AccountID: account, ExternalID: id, Title: "synthetic", Kind: protocol.KindTask}}, 1); err != nil {
			t.Fatal(err)
		}
	}
	page := pageState{Page: pageCloud, Account: "one"}
	find := func(typed map[string]string) (pageState, *wire.ActionResult) {
		t.Helper()
		values, ok := pressAs(render(t, h, page), actCloudFind, typed)
		if !ok {
			t.Fatal("no find button")
		}
		res := act(t, h, page, actCloudFind, values)
		var st pageState
		if res.View == nil || json.Unmarshal([]byte(res.View.State), &st) != nil {
			t.Fatal("no page state")
		}
		return st, res
	}

	st, res := find(map[string]string{"cloud_agent_id": " " + mine + "\n", "cloud_source": "Cursor Web"})
	if st.CloudSession != core.SessionKey(cursorcloud.Name, "one", mine) || st.CloudSource != "Cursor Web" || st.Account != "one" || res.Toast != "" {
		t.Fatalf("not found: %+v, toast %q", st, res.Toast)
	}
	// The source left as it was drawn.
	if st, _ := find(map[string]string{"cloud_agent_id": mine}); st.CloudSession == "" || st.CloudSource != "unknown" {
		t.Fatalf("%+v", st)
	}
	for what, typed := range map[string]map[string]string{
		"nothing typed":          nil,
		"another account's task": {"cloud_agent_id": others},
		"not synced":             {"cloud_agent_id": "bc-33333333-3333-4333-8333-333333333333"},
		"upper case":             {"cloud_agent_id": "bc-AAAAAAAA-1111-4111-8111-111111111111"},
		"cut short":              {"cloud_agent_id": mine[:len(mine)-1]},
		"no prefix":              {"cloud_agent_id": mine[3:]},
		"a link":                 {"cloud_agent_id": "https://cursor.com/agents/" + mine},
		"unknown source":         {"cloud_agent_id": mine, "cloud_source": "made up"},
	} {
		if st, res := find(typed); st.CloudSession != "" || res.Toast == "" {
			t.Errorf("%s opened a task: %+v", what, st)
		}
	}
}
