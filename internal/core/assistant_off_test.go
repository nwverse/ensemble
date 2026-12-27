package core

import (
	"context"
	"errors"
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

// Agreeing is recorded once, and never over what is known. With no bridge the account is doubted still.
func TestFirstConsentIsRecorded(t *testing.T) {
	yes, no := true, false
	for _, x := range []struct {
		provider, before, after string
		agreed                  bool
	}{
		{cursorcloud.Name, "", "agreed", false},
		{cursorcloud.Name, "", "", true},
		{cursorcloud.Name, "0", "0", false},
		{cursorcloud.Name, "1", "1", false},
		{echo.Name, "", "", false},
	} {
		ctx := t.Context()
		c := New(Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: meOnly{}}, ""), echo.New()), NoRecovery: true, FollowUps: []time.Duration{}})
		defer c.Close()
		s, err := c.Space(ctx, DefaultSpace)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.InsertAccount(ctx, store.Account{AccountID: "old", Provider: x.provider, Status: protocol.AccountActive}); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(s.setAccountFlag(ctx, settingAssistantConsents, "old", x.agreed), s.store.PutSetting(ctx, cloudChatKey("old"), x.before)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: "old", AssistantConsent: &yes}); err != nil {
			t.Fatal(err)
		}
		if v, _, _ := s.store.Setting(ctx, cloudChatKey("old")); v != x.after {
			t.Errorf("%+v: recorded %q", x, v)
		}
		if may, want := s.MayRunInCloud(ctx, "old"), x.after == "1" || x.agreed; may != want {
			t.Errorf("%+v: may run %v, want %v", x, may, want)
		}
		a, err := s.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: "old", AssistantConsent: &no})
		if want := x.provider == cursorcloud.Name && x.after != "0"; err != nil || a.CloudRunning != want {
			t.Errorf("%+v: with no bridge running %v, want %v, %v", x, a.CloudRunning, want, err)
		}
	}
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
