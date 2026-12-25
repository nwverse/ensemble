package extension

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
	"github.com/nwverse/persona/sdk/go/exttest"
)

// A Cursor Cloud account can be the main assistant without an environment for jobs. It is off at first, and its owner
// reads where the words go, what it costs and what the cloud agent does without asking before it is on.
func TestCursorCloudAsMainAssistant(t *testing.T) {
	srv := cursortest.New(t)
	club := core.New(core.Options{Registry: provider.NewRegistry(srv.Adapter("")), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"assistant_runtime":true}`))
	done := act(t, h, pageState{Page: pagePair, Provider: cursorcloud.Name}, actPair, map[string]string{fieldCredential: cursortest.Key})
	if !strings.Contains(text(done.View), "直接当你的主助手") {
		t.Fatalf("not offered after pairing: %s", text(done.View))
	}
	space, err := club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	on := func() bool {
		st, err := space.Status(context.Background())
		if err != nil || len(st.Accounts) != 1 {
			t.Fatalf("status = %+v, %v", st, err)
		}
		return st.Accounts[0].AssistantBackend
	}
	st, _ := space.Status(context.Background())
	page := pageState{Page: pageAccount, Account: st.Accounts[0].AccountID}
	if v := text(render(t, h, page)); on() || strings.Contains(v, "不能当主助手") || !strings.Contains(v, "不绑仓库的云端 Agent") {
		t.Fatalf("at first: on=%v %s", on(), v)
	}
	asked := text(act(t, h, page, actAssistantBackend, map[string]string{fieldAssistantBackend: "on"}).View)
	if on() {
		t.Fatal("on before its owner agreed")
	}
	for _, want := range []string{"Persona 附带的背景", "消耗你在那边的用量", "不经过 Persona 的确认卡", "碰不到你的电脑", "我明白，同意开启"} {
		if !strings.Contains(asked, want) {
			t.Errorf("consent does not say %q: %s", want, asked)
		}
	}
	act(t, h, page, actAssistantConsent, nil)
	if !on() {
		t.Fatal("not on after its owner agreed")
	}
	act(t, h, page, actAssistantBackend, map[string]string{fieldAssistantBackend: "off"})
	if on() {
		t.Fatal("still on")
	}
	if n := len(srv.Posts()); n != 0 {
		t.Fatalf("switching it wrote to Cursor %d times", n)
	}
}
