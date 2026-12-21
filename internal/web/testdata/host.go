// Test-only synthetic Persona host. The bridge uses stdin/stdout, never a network listener.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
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
func main() {
	ctx := context.Background()
	open := func(name string) *core.Club {
		path := filepath.Join(os.Args[1], name+".sqlite")
		_, err := os.Stat(path)
		c := core.New(core.Options{Registry: provider.NewRegistry(echo.New()), FollowUps: []time.Duration{}, OpenSpace: func(space string) (store.Store, vault.Vault, error) {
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
