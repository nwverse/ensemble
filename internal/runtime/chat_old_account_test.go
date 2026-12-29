package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// oldCloudEnv has an account that was paired before anything was recorded about cloud conversations. unrecord takes the
// record away again. Nothing runs yet.
func oldCloudEnv(t *testing.T) (c *cloudEnv, unrecord func()) {
	t.Helper()
	srv, mem := cursortest.New(t), store.NewMemory()
	club := core.New(core.Options{Version: "test", Registry: provider.NewRegistry(srv.Adapter("")), FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return mem, vault.NewMemory(), nil }})
	t.Cleanup(func() { club.Close() })
	space, err := club.Space(t.Context(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(t.Context(), protocol.AddAccountParams{Provider: cursorcloud.Name, Credential: cursortest.Key})
	if err != nil {
		t.Fatal(err)
	}
	unrecord = func() {
		if err := mem.PutSetting(context.Background(), "assistant.cloud.v1."+acct.AccountID, ""); err != nil {
			t.Fatal(err)
		}
	}
	unrecord()
	dir := shortSockDir(t)
	e := &fleetEnv{t: t, club: club, space: space, node: startMultiNode(t, filepath.Join(dir, "rt.sock"))}
	e.opts = Options{Client: NewDirectClient(club, core.DefaultSpace), SocketPath: filepath.Join(dir, "rt.sock"),
		StatePath: filepath.Join(dir, "runtime-state.json"), ToolRelay: true, PollInterval: 10 * time.Millisecond, IdleDebounce: 10 * time.Millisecond}
	return &cloudEnv{srv: srv, fleetEnv: e, acct: acct}, unrecord
}

// An account from before the record raises no alarm when it never sent anything, or when all it sent is known to have
// ended. One that may still run, or whose saved conversations are gone, does.
func TestCloudOldAccountIsOnlyDoubtedWithReason(t *testing.T) {
	first := func(c *cloudEnv) {
		c.run()
		c.set(c.acct, true)
		c.p = c.peer(c.acct)
	}
	chat := func(c *cloudEnv) {
		first(c)
		c.sid = c.start(c.p)
		c.ready("ok")
	}
	for _, x := range []struct {
		name  string
		do    func(c *cloudEnv, unrecord func())
		doubt bool
	}{
		{"never used", func(c *cloudEnv, _ func()) { first(c) }, false},
		{"never used, after a restart", func(c *cloudEnv, _ func()) { first(c); c.restart(nil) }, false},
		{"all ended", func(c *cloudEnv, _ func()) { chat(c) }, false},
		{"all ended, after a restart", func(c *cloudEnv, _ func()) { chat(c); c.restart(nil) }, false},
		{"cannot be stopped", func(c *cloudEnv, _ func()) {
			chat(c)
			c.mustSend("long")
			c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
		}, true},
		{"no answer", func(c *cloudEnv, _ func()) {
			chat(c)
			c.lose(cursortest.Fault{Lose: true})
			if err := c.send("lost"); rpcCode(err) != "send_unconfirmed" {
				c.t.Fatal(err)
			}
		}, true},
		{"used, and what was saved is gone", func(c *cloudEnv, _ func()) {
			chat(c)
			c.restart(func() {
				if err := os.Remove(c.statePath()); err != nil {
					c.t.Fatal(err)
				}
			})
		}, true},
		{"agreed before the record, nothing saved", func(c *cloudEnv, unrecord func()) {
			c.set(c.acct, true)
			unrecord()
			c.run()
			c.p = c.peer(c.acct)
		}, true},
	} {
		for off, patch := range map[string]string{"switched off": `"assistant_backend":false`, "paused": `"paused":true`} {
			t.Run(x.name+", "+off, func(t *testing.T) {
				c, unrecord := oldCloudEnv(t)
				x.do(c, unrecord)
				if got := cloudRunning(c.update(patch)); got != x.doubt {
					t.Errorf("said that something may run: %v, want %v (%d writes)", got, x.doubt, len(c.srv.Posts()))
				}
			})
		}
	}
}

// Removing an account with its transcripts deletes what was saved of it, also while no Bridge runs, and nothing of
// another account.
func TestCloudPurgeWithoutABridge(t *testing.T) {
	for _, purge := range []bool{true, false} {
		c := newCloudEnv(t)
		c.ready("private answer")
		c.fleetEnv.stop()
		c.gone()
		c.club.OnAccountPurge(core.DefaultSpace, DeleteSaved(c.opts.StatePath))
		mine := c.statePath()
		others := []string{c.opts.StatePath, filepath.Join(filepath.Dir(mine), "runtime-state-acct_other.json")}
		for _, p := range others {
			if err := os.WriteFile(p, []byte("theirs"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if !strings.Contains(c.saved(), "private answer") {
			t.Fatal("nothing was saved")
		}
		c.remove(purge)
		if _, err := os.Stat(mine); os.IsNotExist(err) != purge {
			t.Errorf("purge=%v: the account's file: %v", purge, err)
		}
		for _, p := range others {
			if raw, _ := os.ReadFile(p); string(raw) != "theirs" {
				t.Errorf("purge=%v: %s is %q", purge, filepath.Base(p), raw)
			}
		}
	}
}
