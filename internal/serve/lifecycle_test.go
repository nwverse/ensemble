package serve

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
)

func TestLifecycleStandaloneRestart(t *testing.T) {
	t.Setenv(browser.EnvTabIdle, "")
	root := t.TempDir()
	for _, expected := range []string{"auto", "90s"} {
		func() {
			dir, err := datadir.Open(root, "")
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			muse := browser.New(browser.SiteMuse, nil)
			dots := browser.New(browser.SiteDots, nil)
			club := core.New(core.Options{StandaloneLifecycle: true, OpenSpace: dir.OpenSpace, Registry: provider.NewRegistry(muse, dots)})
			defer club.Close()
			srv := httptest.NewServer(New(club, nil).Handler())
			defer srv.Close()
			c := &client{t: t, http: srv.Client(), base: srv.URL}
			var settings protocol.Settings
			if err := c.Call("club.settings.get", nil, &settings); err != nil || settings.BrowserTabIdle != expected || settings.LifecycleLocked {
				t.Fatalf("get: %+v %v", settings, err)
			}
			for _, a := range []*browser.Adapter{muse, dots} {
				if a.MaxMemorySavings() != (expected == "auto") {
					t.Fatal("incorrect restored policy")
				}
			}
			if err := c.Call("club.settings.set", map[string]string{"browser_tab_idle": "bad"}, nil); err == nil {
				t.Fatal("accepted invalid value")
			}
			if err := c.Call("club.settings.set", map[string]string{"browser_tab_idle": "90s"}, &settings); err != nil || settings.BrowserTabIdle != "90s" || muse.TabRecycle().Idle != 90*time.Second || dots.TabRecycle().Idle != 90*time.Second {
				t.Fatalf("set: %+v %v", settings, err)
			}
		}()
	}
}
