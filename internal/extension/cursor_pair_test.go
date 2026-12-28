package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cue"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// The Cursor page leads to Cursor's own key page before it asks for the key.
func TestCursorPairPageLeadsToTheKeyPage(t *testing.T) {
	offline := &http.Client{Transport: cursorFixtureHTTP(func(r *http.Request) (*http.Response, error) {
		t.Errorf("drawing the page contacted %s", r.URL.Host)
		return nil, http.ErrHandlerTimeout
	})}
	club := core.New(core.Options{Registry: provider.NewRegistry(cursorcloud.New(offline, ""), cue.New(cue.Options{}), echo.New()), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), nil)
	draw := func(p, locale string) (*wire.View, string) {
		var v wire.View
		if err := h.Call("ui.render", wire.UIParams{Contribution: AccountsUI, Placement: wire.PlacementPluginPage, Size: "full",
			UIVersion: 6, Locale: locale, State: stateOf(pageState{Page: pagePair, Provider: p})}, &v); err != nil {
			t.Fatal(err)
		}
		checkView(t, &v)
		raw, _ := json.MarshalIndent(v, "", " ")
		return &v, string(raw)
	}
	for locale, words := range map[string][]string{
		"zh-Hans": {"打开 Cursor API Keys", "登录要接入的那个 Cursor 账号", "不要发给助手", "不用先配置环境", "消耗 Cursor 额度", settingCursorEnv},
		"en":      {"Open Cursor API Keys", "Sign in to the Cursor account", "Never send it to an assistant", "No environment is needed", "name of your saved Cursor environment", "labeled in Chinese", "may use your Cursor quota", settingCursorEnv},
	} {
		v, raw := draw(cursorcloud.Name, locale)
		for _, w := range words {
			if !strings.Contains(raw, w) {
				t.Errorf("%s lacks %q", locale, w)
			}
		}
		link, secret, submit, n := -1, -1, -1, 0
		for _, s := range v.Sections {
			for _, c := range s.Items {
				switch {
				case c.Type == "link":
					link = n
					if c.URL != "https://cursor.com/dashboard/api-keys" || c.Action != nil {
						t.Errorf("link %+v", c)
					}
				case c.Name == fieldCredential:
					secret = n
					if c.Kind != wire.FieldKindSecret || c.Value != "" {
						t.Errorf("key field %+v", c)
					}
				case c.Action != nil:
					if submit != -1 || c.Action.ID != actPair || !c.Action.Submit {
						t.Errorf("another action %+v", c.Action)
					}
					submit = n
				}
				n++
			}
		}
		if link < 0 || link > secret || secret > submit {
			t.Errorf("%s order: link %d, key %d, add %d", locale, link, secret, submit)
		}
	}
	// Other services keep their page.
	for _, p := range []string{cue.Name, echo.Name} {
		if v, raw := draw(p, "zh-Hans"); len(v.Sections) != 1 || strings.Contains(raw, "cursor.com") || strings.Contains(raw, `"link"`) {
			t.Errorf("%s changed: %s", p, raw)
		}
	}
}

// slowCursor is a synthetic Cursor whose key check and task list can hang or fail. It takes no writes.
type slowCursor struct {
	t                *testing.T
	me, agents       atomic.Int32 // status, 0 for 200
	holdMe, holdList atomic.Pointer[chan struct{}]
	lists, listing   atomic.Int32
	overlap          atomic.Bool
}

func (c *slowCursor) RoundTrip(r *http.Request) (*http.Response, error) {
	wait := func(p *atomic.Pointer[chan struct{}]) error {
		if ch := p.Load(); ch != nil {
			select {
			case <-*ch:
			case <-r.Context().Done():
				return r.Context().Err()
			}
		}
		return nil
	}
	status, body := int32(0), `{"items":[]}`
	switch {
	case r.Method != http.MethodGet:
		c.t.Errorf("wrote %s %s", r.Method, r.URL.Path)
	case r.URL.Path == "/v1/me":
		if err := wait(&c.holdMe); err != nil {
			return nil, err
		}
		status, body = c.me.Load(), `{"userId":73,"userEmail":"owner@example.test"}`
	case r.URL.Path == "/v1/agents":
		c.lists.Add(1)
		if c.listing.Add(1) > 1 {
			c.overlap.Store(true)
		}
		defer c.listing.Add(-1)
		if err := wait(&c.holdList); err != nil {
			return nil, err
		}
		status = c.agents.Load()
	}
	if status == 0 {
		status = 200
	}
	return &http.Response{StatusCode: int(status), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestCursorPairAnswersBeforeItsFirstSync(t *testing.T) {
	const key = "synthetic-cursor-key-123"
	type fixture struct {
		c          *slowCursor
		h          *exttest.Host
		space      *core.Space
		add        func() (pageState, string, string) // the page answered, its JSON, its toast
		press      func(pageState, string) (string, string)
		eventually func(string, func() bool)
	}
	open := func(t *testing.T) fixture {
		var logs lockedBuffer
		c := &slowCursor{t: t}
		club := core.New(core.Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: c}, "")), FollowUps: []time.Duration{},
			WatchLimit: -1, AsyncInitialSyncDelay: -1, Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
		h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), nil)
		space, err := club.Space(t.Context(), core.DefaultSpace)
		if err != nil {
			t.Fatal(err)
		}
		f := fixture{c: c, h: h, space: space}
		f.press = func(st pageState, action string) (string, string) {
			res := act(t, h, st, action, map[string]string{fieldCredential: key})
			raw := cloudJSON(t, res)
			if strings.Contains(raw, key) || strings.Contains(logs.String(), key) {
				t.Fatal("the key left the form")
			}
			return raw, res.Toast
		}
		f.add = func() (pageState, string, string) {
			res := act(t, h, pageState{Page: pagePair, Provider: cursorcloud.Name}, actPair, map[string]string{fieldCredential: key})
			raw := cloudJSON(t, res)
			if strings.Contains(raw, key) || strings.Contains(logs.String(), key) {
				t.Fatal("the key left the form")
			}
			var st pageState
			_ = json.Unmarshal([]byte(res.View.State), &st)
			return st, raw, res.Toast
		}
		f.eventually = func(what string, ok func() bool) {
			t.Helper()
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				if ok() {
					return
				}
			}
			t.Fatal("never: " + what)
		}
		return f
	}
	accounts := func(t *testing.T, f fixture) []protocol.Account {
		t.Helper()
		s, err := f.space.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return s.Accounts
	}
	t.Run("slow sync, pressed again", func(t *testing.T) {
		f := open(t)
		hold := make(chan struct{})
		f.c.holdList.Store(&hold)
		began := time.Now()
		st, raw, _ := f.add()
		if took := time.Since(began); took > 2*time.Second || st.Page != pageDone || !strings.Contains(raw, "密钥已保存") || !strings.Contains(raw, "正在后台同步") {
			t.Fatalf("%v %+v %s", took, st, raw)
		}
		f.eventually("the sync started", func() bool { return f.c.lists.Load() == 1 })
		again, raw, toast := f.add()
		if again.Page != pageDone || again.Account != st.Account || !strings.Contains(toast, "没有重复添加") || len(accounts(t, f)) != 1 {
			t.Fatalf("%+v %s %s", again, toast, raw)
		}
		for range 3 {
			if raw, _ := f.press(st, actSync); !strings.Contains(raw, "正在后台同步") {
				t.Fatal(raw)
			}
		}
		close(hold)
		f.eventually("synced", func() bool { return strings.Contains(cloudJSON(t, render(t, f.h, st)), "已有任务已经同步") })
		if f.c.lists.Load() != 1 || f.c.overlap.Load() {
			t.Fatalf("%d lists", f.c.lists.Load())
		}
	})
	t.Run("503, then synced again", func(t *testing.T) {
		f := open(t)
		f.c.agents.Store(503)
		st, _, _ := f.add()
		f.eventually("the failure is shown", func() bool { return strings.Contains(cloudJSON(t, render(t, f.h, st)), "同步没成功") })
		v := render(t, f.h, st)
		if raw := cloudJSON(t, v); !strings.Contains(raw, "密钥已保存") || !strings.Contains(raw, "重新同步") || len(accounts(t, f)) != 1 {
			t.Fatal(raw)
		}
		// The assistant stays off until the user presses the button for it.
		level := func() core.Control {
			c, err := f.space.AssistantControl(t.Context(), st.Account)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		var choose *wire.Action
		for _, s := range v.Sections {
			for _, c := range s.Items {
				if c.Type == "button" && c.Title == "设为「可代发（逐次确认）」" {
					choose = c.Action
				}
			}
		}
		if level() != core.ControlOff || choose == nil {
			t.Fatalf("level %s, button %+v", level(), choose)
		}
		// On the account's page the level comes right after what the account is.
		if own := render(t, f.h, pageState{Page: pageAccount, Account: st.Account}); len(own.Sections) < 2 || len(own.Sections[1].Items) == 0 || own.Sections[1].Items[0].Name != fieldControl {
			t.Fatal("the assistant level is not at the top of the account's page")
		}
		act(t, f.h, st, choose.ID, choose.Values)
		if level() != core.ControlConfirm {
			t.Fatal(level())
		}
		f.c.agents.Store(0)
		f.press(st, actSync)
		f.eventually("synced", func() bool { return strings.Contains(cloudJSON(t, render(t, f.h, st)), "已有任务已经同步") })
	})
	t.Run("key check hangs or is refused", func(t *testing.T) {
		old := cursorVerifyBudget
		cursorVerifyBudget = 200 * time.Millisecond
		defer func() { cursorVerifyBudget = old }()
		f := open(t)
		hold := make(chan struct{})
		defer close(hold)
		f.c.holdMe.Store(&hold)
		began := time.Now()
		if st, raw, toast := f.add(); time.Since(began) > 2*time.Second || st.Page != pagePair || !strings.Contains(toast, "账号没有保存") || len(accounts(t, f)) != 0 {
			t.Fatalf("%+v %s %s", st, toast, raw)
		}
		f.c.holdMe.Store(nil)
		f.c.me.Store(401)
		if _, _, toast := f.add(); !strings.Contains(toast, "不接受这个密钥") || len(accounts(t, f)) != 0 {
			t.Fatal(toast)
		}
		f.c.me.Store(0)
		if st, _, _ := f.add(); st.Page != pageDone || len(accounts(t, f)) != 1 {
			t.Fatal("a later press did not add it")
		}
	})
	t.Run("two presses at once", func(t *testing.T) {
		f := open(t)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				var res wire.ActionResult
				if err := f.h.Call("ui.action", wire.UIParams{Contribution: AccountsUI, Placement: wire.PlacementPluginPage, Size: "full", UIVersion: 6, Locale: "zh-Hans",
					State: stateOf(pageState{Page: pagePair, Provider: cursorcloud.Name}), Action: actPair, Values: map[string]string{fieldCredential: key}}, &res); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if n := len(accounts(t, f)); n != 1 {
			t.Fatalf("%d accounts", n)
		}
	})
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// refusingStore cannot save an assistant level.
type refusingStore struct{ *store.Memory }

func (s refusingStore) UpdateAccount(ctx context.Context, id string, p store.AccountPatch, now int64) error {
	if p.AssistantControl != nil {
		return errors.New("disk full")
	}
	return s.Memory.UpdateAccount(ctx, id, p, now)
}

// A level that was not saved is never shown as chosen, and the page says so.
func TestCursorLevelNotSavedIsNotShown(t *testing.T) {
	db, keys := refusingStore{store.NewMemory()}, vault.NewMemory()
	club := core.New(core.Options{Registry: provider.NewRegistry(cursorcloud.New(&http.Client{Transport: &slowCursor{t: t}}, "")), FollowUps: []time.Duration{}, WatchLimit: -1,
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return db, keys, nil }})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), nil)
	res := act(t, h, pageState{Page: pagePair, Provider: cursorcloud.Name}, actPair, map[string]string{fieldCredential: "synthetic-cursor-key-123"})
	var st pageState
	_ = json.Unmarshal([]byte(res.View.State), &st)
	res = act(t, h, st, actControl, map[string]string{fieldControl: string(core.ControlConfirm)})
	if strings.Contains(res.Toast, "已设为") || res.Toast == "" || !strings.Contains(cloudJSON(t, res.View), res.Toast) {
		t.Fatalf("toast %q", res.Toast)
	}
	for _, s := range res.View.Sections {
		for _, c := range s.Items {
			if c.Type == "segmented" && c.Name == fieldControl && c.Value != string(core.ControlOff) {
				t.Fatalf("shown as %q", c.Value)
			}
		}
	}
}
