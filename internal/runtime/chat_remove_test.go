package runtime

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
)

func (c *cloudEnv) remove(deleteData bool) (cloudRunning bool) {
	c.t.Helper()
	res, err := c.club.Call(c.t.Context(), core.DefaultSpace, protocol.MethodClubAccountsRemove, []byte(`{"account_id":"`+c.acct.AccountID+`","delete_data":`+map[bool]string{true: "true", false: "false"}[deleteData]+`}`))
	if err != nil {
		c.t.Fatal(err)
	}
	r, _ := res.(protocol.RemoveAccountResult)
	return r.CloudRunning
}

func (c *cloudEnv) saved() string {
	raw, _ := os.ReadFile(NewFleet(c.opts).memberOptions(c.acct.AccountID).StatePath)
	return string(raw)
}

// Removing an account takes its key away, so what runs in the cloud is stopped before. Its computer, its consent and,
// with the data, its transcript go too.
func TestCloudAccountRemoved(t *testing.T) {
	for _, state := range []string{"running", "switched off", "on its way", "closed but running"} {
		t.Run(state, func(t *testing.T) {
			c := newCloudEnv(t)
			if err := c.space.SetTaskMachine(t.Context(), c.acct.AccountID, "scope", "computer-1"); err != nil {
				t.Fatal(err)
			}
			switch state {
			case "on its way":
				arrived, release := c.holdPost(cursortest.Fault{})
				go func() { _ = c.send("private words") }()
				<-arrived
				time.AfterFunc(100*time.Millisecond, release)
			default:
				c.mustSend("private words")
			}
			switch state {
			case "switched off":
				c.set(c.acct, false)
				eventually(t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
			case "closed but running":
				c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
				_, _ = c.close(), c.close()
				c.srv.Fault(nil)
			}
			if c.remove(true) {
				t.Error("said to be running still")
			}
			c.state(c.srv.Latest(), "CANCELLED")
			eventually(t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
			if strings.Contains(c.saved(), "private words") {
				t.Error("the transcript was left behind")
			}
			if n, err := c.space.TaskMachineCount(t.Context(), c.acct.AccountID); n != 0 || err != nil {
				t.Errorf("computers bound = %d, %v", n, err)
			}
			if c.space.AssistantConsented(t.Context(), c.acct.AccountID) {
				t.Error("consent was left behind")
			}
			eventually(t, "no backing sessions", func() bool { // the step after the disconnect
				keys, err := c.space.AssistantSessionKeys(t.Context())
				return err == nil && len(keys) == 0
			})
			posts := len(c.srv.Posts())
			c.fleetEnv.stop()
			c.run()
			if len(c.srv.Posts()) != posts {
				t.Error("wrote after the account was gone")
			}
		})
	}
}

// It is removed all the same when Cursor does not take the stop, and that is said.
func TestCloudAccountRemovedWhileItCannotBeStopped(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("private words")
	c.lose(cursortest.Fault{Status: 500, Code: "internal_error"})
	if !c.remove(false) {
		t.Error("nothing was said about the run")
	}
	if st, err := c.space.Status(t.Context()); err != nil || len(st.Accounts) != 0 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	eventually(t, "the disconnect", func() bool { return c.node.get(func() bool { return len(c.node.peers) == 0 }) })
	if !strings.Contains(c.saved(), "private words") {
		t.Error("the transcript its owner kept is gone")
	}
}

// An account that goes the moment its Bridge begins: what was saved is read first.
func TestCloudAccountOffWaitsForWhatWasSaved(t *testing.T) {
	c := newCloudEnv(t)
	c.mustSend("hi")
	c.fleetEnv.stop()
	c.gone()
	b := New(NewFleet(c.opts).memberOptions(c.acct.AccountID))
	stopped := make(chan bool, 1)
	go func() { ok, done := b.accountOff(t.Context(), c.acct.AccountID); done(false, false); stopped <- ok }()
	time.Sleep(50 * time.Millisecond)
	if err := b.loadPersistedState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !<-stopped || c.srv.Latest().State() != "CANCELLED" {
		t.Errorf("the run is %s", c.srv.Latest().State())
	}
}
