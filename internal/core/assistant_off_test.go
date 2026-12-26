package core

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
)

type meOnly struct{}

func (meOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"items":[]}`
	if r.URL.Path == "/v1/me" {
		body = `{"userId":42}`
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// Whether something may run in the cloud is what the bridge says. Nothing recorded does not overrule it, and with no
// bridge only an account that is recorded never to have begun a conversation runs nothing.
func TestAccountOffBelievesTheBridge(t *testing.T) {
	says := func(stopped bool) AccountOff {
		return func(context.Context, string) (bool, func(bool, bool)) { return stopped, func(bool, bool) {} }
	}
	for name, x := range map[string]struct {
		provider string
		old      bool // paired before anything was recorded
		bridge   AccountOff
		running  bool
	}{
		"cloud, old, bridge cannot confirm": {cursorcloud.Name, true, says(false), true},
		"cloud, new, bridge cannot confirm": {cursorcloud.Name, false, says(false), true},
		"cloud, old, bridge confirms":       {cursorcloud.Name, true, says(true), false},
		"cloud, old, no bridge":             {cursorcloud.Name, true, nil, true},
		"cloud, new and unused, no bridge":  {cursorcloud.Name, false, nil, false},
		"not a cloud one, bridge is unsure": {echo.Name, true, says(false), false},
		"not a cloud one, without a bridge": {echo.Name, true, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			c := New(Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: meOnly{}}, ""), echo.New()), NoRecovery: true, FollowUps: []time.Duration{}})
			defer c.Close()
			s, err := c.Space(ctx, DefaultSpace)
			if err != nil {
				t.Fatal(err)
			}
			id := "old"
			if x.old {
				if err := s.store.InsertAccount(ctx, store.Account{AccountID: id, Provider: x.provider, Status: protocol.AccountActive}); err != nil {
					t.Fatal(err)
				}
			} else {
				a, err := s.AddAccount(ctx, protocol.AddAccountParams{Provider: x.provider, Credential: "fixture-credential"})
				if err != nil {
					t.Fatal(err)
				}
				id = a.AccountID
			}
			c.OnAccountOff(DefaultSpace, x.bridge)
			on := true
			a, err := s.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: id, Paused: &on})
			if err != nil || a.CloudRunning != x.running {
				t.Errorf("paused: running %v, %v", a.CloudRunning, err)
			}
			res, err := s.removeAccount(ctx, protocol.RemoveAccountParams{AccountID: id})
			if err != nil || res.CloudRunning != x.running {
				t.Errorf("removed: running %v, %v", res.CloudRunning, err)
			}
		})
	}
}
