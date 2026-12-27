package extension

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud/cursortest"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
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
	// Pausing promises no more than it can do.
	raw, _ := json.Marshal(render(t, h, page))
	for _, want := range []string{"最多等 15 秒，不保证能停下", "云端可能继续消耗用量，请到 Cursor 里核对"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("pausing does not say %q", want)
		}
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
	// What cannot be confirmed to have stopped is said with each change that should have stopped it.
	club.OnAccountOff(core.DefaultSpace, func(context.Context, string) (bool, func(bool, bool)) { return false, func(bool, bool) {} })
	act(t, h, page, actAssistantConsent, nil)
	for action, want := range map[string]string{actAssistantBackend: "会继续尝试停止", actPause: "会继续尝试停止"} {
		if got := act(t, h, page, action, map[string]string{fieldAssistantBackend: "off"}).Toast; !strings.Contains(got, "可能还在运行并消耗用量") || !strings.Contains(got, want) {
			t.Errorf("%s said %q", action, got)
		}
	}
	if got := act(t, h, page, actRemove, nil).Toast; !strings.Contains(got, "已移除") || !strings.Contains(got, "这里已经停不了它") {
		t.Errorf("removing said %q", got)
	}
	if n := len(srv.Posts()); n != 0 {
		t.Fatalf("switching it wrote to Cursor %d times", n)
	}
}

// Pausing and removing say what may go on in the cloud, in both languages, for an account that can run there and no other.
// What removing deletes is still said.
func TestCloudLimitsAreSaidBeforePausingAndRemoving(t *testing.T) {
	srv := cursortest.New(t)
	club := core.New(core.Options{Registry: provider.NewRegistry(srv.Adapter(""), echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"assistant_runtime":true,"demo_echo":true}`))
	space, err := club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	for prov, key := range map[string]string{cursorcloud.Name: cursortest.Key, echo.Name: demoCredential} {
		a, err := space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: prov, Credential: key})
		if err != nil {
			t.Fatal(err)
		}
		for locale, w := range map[string]struct{ limits, removed, purged []string }{
			"zh-Hans": {[]string{"最多等 15 秒", "不保证能停下", "可能继续消耗用量", "到 Cursor 里核对"}, []string{"保存的密钥或登录会被删除"}, []string{"不能恢复"}},
			"en":      {[]string{"up to 15 seconds", "may not work", "go on using your allowance", "check in Cursor"}, []string{"deletes the saved key"}, []string{"for good"}},
		} {
			v := renderIn(t, h, locale, pageState{Page: pageAccount, Account: a.AccountID})
			said := map[string]string{}
			for _, sec := range v.Sections {
				for _, it := range sec.Items {
					if it.Action != nil {
						said[it.Action.ID] = it.Action.Confirm
					}
				}
			}
			for _, id := range []string{actPause, actRemove, actPurge} {
				if said[id] == "" {
					t.Fatalf("%s %s: %s asks nothing", prov, locale, id)
				}
				for _, l := range w.limits {
					if got := strings.Contains(said[id], l); got != (prov == cursorcloud.Name) {
						t.Errorf("%s %s %s: %q said: %v", prov, locale, id, l, got)
					}
				}
			}
			for id, words := range map[string][]string{actRemove: w.removed, actPurge: w.purged} {
				for _, l := range words {
					if !strings.Contains(said[id], l) {
						t.Errorf("%s %s %s no longer says %q", prov, locale, id, l)
					}
				}
			}
		}
	}
}

// With the assistant feature off, removing an account with its transcripts still deletes what it saved of them.
func TestPurgeDeletesAssistantChatsWhileTheFeatureIsOff(t *testing.T) {
	data := t.TempDir()
	club := core.New(core.Options{Registry: provider.NewRegistry(echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := exttest.StartWith(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), func(p *wire.InitializeParams) {
		p.Config, p.Extension.DataDir = json.RawMessage(`{"assistant_runtime":false,"demo_echo":true}`), data
	})
	space, err := club.Space(context.Background(), core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	a, err := space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: echo.Name, Credential: demoCredential})
	if err != nil {
		t.Fatal(err)
	}
	mine, shared := filepath.Join(data, "runtime-state-"+a.AccountID+".json"), filepath.Join(data, "runtime-state.json")
	for _, p := range []string{mine, shared} {
		if err := os.WriteFile(p, []byte("private words"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	act(t, h, pageState{Page: pageAccount, Account: a.AccountID}, actPurge, nil)
	if _, err := os.Stat(mine); !os.IsNotExist(err) {
		t.Errorf("the account's file is still there: %v", err)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Errorf("the shared file: %v", err)
	}
}
