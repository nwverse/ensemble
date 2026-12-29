package browser

import (
	"context"
	"testing"
	"time"
)

// answerDriver answers every script with the same page state.
type answerDriver struct {
	answer string
	during func()
}

func (d *answerDriver) Name() string { return "ego" }
func (d *answerDriver) Machines(context.Context) ([]Machine, error) {
	return []Machine{{MachineID: "m", Backend: "ego", Online: true, Ready: true}}, nil
}
func (d *answerDriver) Run(context.Context, RunRequest) (RunResult, error) {
	if d.during != nil {
		d.during()
	}
	return RunResult{Backend: "ego", Output: `{"value":` + d.answer + `}`}, nil
}

// A background check keeps away from a page with an approval card or a live conversation, one a message is being sent
// in, and one the owner has just opened; an answer being written is no reason, as only reading it settles it.
func TestPageHold(t *testing.T) {
	d := &answerDriver{answer: `{}`}
	a := New(SiteGeminiTasks, d)
	now := time.UnixMilli(1_800_000_000_000)
	a.SetClock(func() time.Time { return now })
	cred := EncodeCredential(Credential{MachineID: "m", Backend: "ego"})
	run := func(answer string, read bool) {
		t.Helper()
		d.answer = answer
		var out map[string]any
		if err := a.exec(context.Background(), cred, "return {}", &out, read); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when, hold string) {
		t.Helper()
		if got := a.PageHold(cred); got != hold {
			t.Errorf("%s: hold %q, want %q", when, got, hold)
		}
	}
	want("never used", "")
	if a.PageHold("not a credential") != "" {
		t.Error("a bad credential is held")
	}
	run(`{"busy":true}`, true)
	want("an answer being written", "")
	for _, card := range []string{`{"card":{"id":"1"}}`, `{"pendingAction":true}`, `{"needsApproval":true}`, `{"live":true}`, `{"status":"waiting"}`} {
		run(card, true)
		want(card, "approval")
		run(`{"busy":true}`, true)
		want("after "+card, "")
	}
	run(`{"signedIn":false}`, true) // only the next check finds out that the owner signed in
	want("signed out", "")

	var during string
	d.during = func() { during = a.PageHold(cred) }
	run(`{"busy":true}`, false)
	if during != "sending" {
		t.Errorf("during a send: hold %q", during)
	}
	d.during = nil
	want("after the send", "")

	d.answer = `{"opened":true}`
	if err := a.OpenForUser(context.Background(), cred); err != nil {
		t.Fatal(err)
	}
	want("opened for the owner", "open")
	now = now.Add(userOpenHold - time.Second)
	want("still", "open")
	now = now.Add(time.Second)
	want("half an hour later", "")
	if !a.tabs.use[func() string { _, k := a.slotLeaseKey(Credential{MachineID: "m", Backend: "ego"}); return k }()].userOpen {
		t.Error("the tab itself may now be closed")
	}
}
