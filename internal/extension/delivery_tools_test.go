package extension

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/delivery"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/browser/duettest"
	"github.com/nwverse/ensemble/internal/store"
)

// duetDeliveryFake is Claude Duet's own adapter over a synthetic claude.ai, its listing left out. A send fails the test.
type duetDeliveryFake struct {
	*browser.Adapter
	t *testing.T
}

func (f duetDeliveryFake) Verify(_ context.Context, cred string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "claude_duet:" + duettest.Sum(cred)[:8], Alias: "Claude Duet"}, nil
}
func (f duetDeliveryFake) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	return nil, nil
}

// Siblings is none. The adapter's own are claude.ai's chat, Cowork and Claude Code: a login that synced gets their
// accounts in the background, and those go to the host's browser, which this fixture has none of and is not about.
func (f duetDeliveryFake) Siblings() []string { return nil }
func (f duetDeliveryFake) Send(context.Context, string, provider.SessionRef, provider.Outgoing, provider.SendContext) (provider.SendResult, error) {
	f.t.Error("the pickup sent a message")
	return provider.SendResult{}, nil
}

const (
	dlvTask = "task_01Five"
	dlvAt   = "2026-12-20T10:00:00Z"
)

type deliveryFixture struct {
	t     *testing.T
	h     *exttest.Host
	club  *core.Club
	space *core.Space
	site  *duettest.Site
	id    string // the account
	other string // another account of the same service
	key   string // the conversation's session

	channel string
}

func newDeliveryFixture(t *testing.T, rows ...duettest.Row) *deliveryFixture {
	t.Helper()
	return newDeliveryFixtureIn(t, "chan_side", rows...)
}

// newDeliveryFixtureIn is a conversation, a side channel or "main", with the dispatch, the task's receipt, then rows.
func newDeliveryFixtureIn(t *testing.T, session string, rows ...duettest.Row) *deliveryFixture {
	t.Helper()
	channel, kind := session, protocol.KindSide
	if session == "main" {
		channel, kind = "chan_main", protocol.KindMain
	}
	duettest.NeedNode(t)
	card := fmt.Sprintf(`{"card":{"type":"task","task_id":%q,"status":"done","title":"Five patches","task_url":"https://claude.ai/code/%s"}}`, dlvTask, dlvTask)
	site := &duettest.Site{Channels: map[string][]duettest.Row{channel: append([]duettest.Row{
		{ID: "m_ask", Body: "出五个补丁", At: dlvAt, User: "acct_1"}, {ID: "m_card", Body: card, At: dlvAt}}, rows...)}}
	if session == "main" { // the page at /duet names the main chat by asking for its tasks
		site.Tasks = map[string][]map[string]any{channel: {{"id": dlvTask, "status": "done", "created_at": dlvAt}}}
	}
	club := core.New(core.Options{Registry: provider.NewRegistry(duetDeliveryFake{browser.New(browser.SiteClaudeDuet, site), t}), FollowUps: []time.Duration{}, WatchLimit: -1})
	fx := &deliveryFixture{t: t, club: club, site: site, channel: channel}
	fx.h = startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	fx.h.Answer("browser.run", func(json.RawMessage) (any, error) {
		t.Error("the host's browser was asked for something")
		return nil, errors.New("synthetic: no browser here")
	})
	fx.h.Answer("browser.machines", func(json.RawMessage) (any, error) {
		return wire.BrowserMachinesResult{Machines: []wire.BrowserMachine{{MachineID: "m1", Name: "synthetic", Backend: "ego", Online: true, Ready: true}}}, nil
	})
	ctx := context.Background()
	fx.space, _ = club.Space(ctx, core.DefaultSpace)
	for i, m := range []string{"m1", "m2"} {
		a, err := fx.space.AddAccount(ctx, protocol.AddAccountParams{Provider: "claude_duet", Credential: `{"machine_id":"` + m + `"}`})
		if err != nil {
			t.Fatal(err)
		}
		setControl(t, club, a.AccountID, core.ControlRead)
		key := core.SessionKey("claude_duet", a.AccountID, session)
		if _, err := fx.space.Store().UpsertSessions(ctx, []store.Session{{SessionKey: key, AccountID: a.AccountID, Provider: "claude_duet",
			ExternalID: session, Title: "Synthetic", Kind: kind, CanSend: true, RankTimeMs: 1}}, 1); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			fx.id, fx.key = a.AccountID, key
		} else {
			fx.other = key
		}
	}
	t.Cleanup(club.Close) // before the host looks at what it was asked: nothing in the background comes after that
	return fx
}

// pickup takes one answer, after looking at what none may hold.
func (fx *deliveryFixture) pickup(items []delivery.Item, more ...any) (deliveryAnswer, error) {
	fx.t.Helper()
	args := map[string]any{"session_key": fx.key, "task_id": dlvTask, "dispatch_message_id": "m_ask", "files": items}
	for i := 0; i < len(more); i += 2 {
		args[more[i].(string)] = more[i+1]
	}
	var r deliveryAnswer
	text, err := listFixture{h: fx.h}.call(toolDeliveryPickup, args)
	if err != nil {
		if text != "" || strings.Contains(err.Error(), "signed.example") || strings.Contains(err.Error(), "p.patch") {
			fx.t.Errorf("a refusal that tells: %q %v", text, err)
		}
		return r, err
	}
	if strings.Contains(text, "signed.example") || strings.Contains(text, "synthetic-secret") {
		fx.t.Errorf("an address of the service came through: %s", text)
	}
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		fx.t.Fatalf("%s: %v", text, err)
	}
	return r, nil
}

// all goes on from next to next until every file's bytes are there.
func (fx *deliveryFixture) all(items []delivery.Item) (map[string]string, deliveryAnswer) {
	fx.t.Helper()
	out := map[string]string{}
	var more []any
	for range 40 {
		r, err := fx.pickup(items, more...)
		if err != nil {
			fx.t.Fatal(err)
		}
		size := 0
		for _, c := range r.Content {
			b := []byte(c.Content)
			if c.Encoding == "base64" {
				b, _ = base64.StdEncoding.DecodeString(c.Content)
			}
			if size += len(b); c.Offset != len(out[c.Name]) {
				fx.t.Fatalf("%s goes on at %d after %d bytes", c.Name, c.Offset, len(out[c.Name]))
			}
			out[c.Name] += string(b)
		}
		if size > deliveryContentBytes {
			fx.t.Errorf("%d bytes in one answer", size)
		}
		if r.Next == nil {
			return out, r
		}
		more = []any{"name", r.Next.Name, "offset", r.Next.Offset}
	}
	fx.t.Fatal("it never ends")
	return nil, deliveryAnswer{}
}

func fileStates(r deliveryAnswer) string {
	var s []string
	for _, f := range r.Files {
		s = append(s, f.State)
	}
	return strings.Join(s, " ")
}

func notes(r deliveryAnswer) string { return strings.Join(r.Notes, "\n") }

// noBlame says an answer does not tell that the agent sent nothing: the one note that names it forbids saying so.
func noBlame(t *testing.T, r deliveryAnswer) {
	t.Helper()
	text := strings.ReplaceAll(notes(r), "不要告诉用户“Agent 没有发”", "")
	for _, words := range []string{"没有发", "没发", "未发", "没有贴", "漏发"} {
		if strings.Contains(text, words) {
			t.Errorf("the answer says %q: %s", words, text)
		}
	}
}

func onePiece(t *testing.T) (*deliveryFixture, []delivery.Item, string) {
	file := duettest.Patch("p", 3000)
	fx := newDeliveryFixture(t, duettest.Row{ID: "m_1", Body: duettest.Fence("p.patch 1/1", file), At: dlvAt})
	return fx, []delivery.Item{{Name: "p.patch", SHA256: duettest.Sum(file)}}, file
}

func gitFive(t *testing.T) (repo, base string, items []delivery.Item, files []string) {
	t.Helper()
	duettest.Need(t, "git")
	repo = t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=Synthetic", "-c", "user.email=synthetic@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		b, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	write := func(i, lines int) {
		var b strings.Builder
		for l := range lines {
			fmt.Fprintf(&b, "file %d line %d 合成数据 %s \t \n", i, l, strings.Repeat("x", l%60))
		}
		if err := os.WriteFile(filepath.Join(repo, fmt.Sprintf("f%d.txt", i)), []byte(b.String()+"no newline at the end"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	for i := range 5 {
		write(i, 3)
	}
	git("add", ".")
	git("commit", "-q", "-m", "baseline")
	base = git("rev-parse", "HEAD")
	for i, n := range []int{5, 2, 3, 5, 16} {
		git("checkout", "-q", "-b", fmt.Sprintf("p%d", i+1), base)
		write(i, n*50)
		git("commit", "-q", "-a", "-m", fmt.Sprintf("patch %d", i+1))
		out := t.TempDir()
		git("format-patch", "-q", "-1", "--base="+base, "-o", out)
		b, err := os.ReadFile(filepath.Join(out, fmt.Sprintf("0001-patch-%d.patch", i+1)))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, string(b))
		items = append(items, delivery.Item{Name: fmt.Sprintf("p%d.patch", i+1), SHA256: duettest.Sum(string(b)), Segments: n, BaseCommit: base})
	}
	git("checkout", "-q", "main")
	return repo, base, items, files
}

// segments are the five files' 31 pieces as rows, numbered over the whole delivery from 1.
func segments(items []delivery.Item, files []string) []duettest.Row {
	var rows []duettest.Row
	for i, f := range files {
		for j, p := range duettest.Split(f, items[i].Segments) {
			rows = append(rows, duettest.Row{ID: fmt.Sprintf("m_%02d", len(rows)+1), At: dlvAt,
				Body: duettest.Fence(fmt.Sprintf("%s %d/%d", items[i].Name, j+1, items[i].Segments), p)})
		}
	}
	return rows
}

// What this is for: the main chat has only a summary with checksums. Five patches come in 31 pieces, partly in the
// channel and partly in the task's own session, over several pages, in a side channel and in the main chat. What is not
// there yet is told by number, never as not sent. In the end all are answered byte for byte, and apply to their baseline.
func TestDeliveryOfFivePatches(t *testing.T) {
	repo, base, items, files := gitFive(t)
	rows := segments(items, files)
	summary := "已完成五份补丁"
	for _, it := range items {
		summary += "\n" + it.Name + " " + it.SHA256
	}
	for _, session := range []string{"chan_side", "main"} {
		fx := newDeliveryFixtureIn(t, session, duettest.Row{ID: "m_sum", Body: summary, At: dlvAt})
		r, err := fx.pickup(items)
		if err != nil || r.TaskReported != "done" || r.Delivery != "none" || len(r.Content) != 0 || fileStates(r) != "not_found not_found not_found not_found not_found" || !strings.Contains(notes(r), "不等于源端没有") {
			t.Fatalf("%s, the summary alone: %s %v %q", session, fileStates(r), err, r.Notes)
		}
		noBlame(t, r)

		var evs []duettest.Event // pieces 2-18 in the channel, 27-31 in the session
		for _, row := range rows[26:] {
			evs = append(evs, duettest.Say("ev_"+row.ID, dlvAt, row.Body.(string)))
		}
		fx.site.Update(func(s *duettest.Site) {
			s.Channels[fx.channel] = append(s.Channels[fx.channel], rows[1:18]...)
			s.Tasks = map[string][]map[string]any{fx.channel: {{"id": dlvTask, "status": "done", "created_at": dlvAt, "url": "https://claude.ai/code/cse_Abc"}}}
			s.Channels[fx.channel][1].Body = fmt.Sprintf(`{"card":{"type":"task","task_id":%q,"status":"done"}}`, dlvTask)
			s.Sessions = map[string][]duettest.Event{"Abc": evs}
		})
		r, err = fx.pickup(items)
		if err != nil || fileStates(r) != "partial verified verified verified partial" || r.Delivery != "partial" || r.Deliverable != 3 ||
			!slices.Equal(r.Files[0].SegmentsAbsent, []int{1}) || !slices.Equal(r.Files[4].SegmentsAbsent, []int{4, 5, 6, 7, 8, 9, 10, 11}) {
			t.Fatalf("%s, 22 of 31: %s %v %+v", session, fileStates(r), err, r.Files)
		}
		noBlame(t, r)

		fx.site.Update(func(s *duettest.Site) {
			s.Channels[fx.channel] = append(s.Channels[fx.channel], rows[0])
			s.Channels[fx.channel] = append(s.Channels[fx.channel], rows[18:26]...)
		})
		got, r := fx.all(items)
		if r.Delivery != "complete" {
			t.Fatalf("%s, all: %s", session, fileStates(r))
		}
		for i, f := range files {
			if got[items[i].Name] != f {
				t.Errorf("%s: %s is %d bytes, want %d", session, items[i].Name, len(got[items[i].Name]), len(f))
			}
			p := filepath.Join(t.TempDir(), items[i].Name)
			if err := os.WriteFile(p, []byte(got[items[i].Name]), 0o600); err != nil {
				t.Fatal(err)
			}
			if b, err := exec.Command("git", "-C", repo, "apply", "--check", p).CombinedOutput(); err != nil {
				t.Errorf("%s does not apply to %s: %s", items[i].Name, base, b)
			}
		}
	}
}

// At every step of a pickup, and after its answer is made, the account may be taken back or another person may sign in:
// nothing is answered then, and once all is as before it is.
func TestDeliveryOfAnotherLoginOrNoAccess(t *testing.T) {
	fx, items, file := onePiece(t)
	fx.site.Update(func(s *duettest.Site) {
		s.Channels["chan_side"][1].Body = fmt.Sprintf(`{"card":{"type":"task","task_id":%q,"status":"done","task_url":"https://claude.ai/code/cse_Abc"}}`, dlvTask)
		s.Sessions = map[string][]duettest.Event{"Abc": {duettest.Say("ev_1", dlvAt, "进展")}}
	})
	off := func(*duettest.Site) { setControl(t, fx.club, fx.id, core.ControlOff) }
	other := func(s *duettest.Site) { s.Login = "acct_9" }
	closed := func(s *duettest.Site) { s.Fail = map[string]int{"/events": 403} }
	reset := func() {
		fx.site.Update(func(s *duettest.Site) { s.Before, s.Login, s.Fail = nil, "", nil })
		setControl(t, fx.club, fx.id, core.ControlRead)
	}
	defer func() { deliveryMade = func() {} }()
	for _, c := range []struct {
		step   string
		what   string
		change func(s *duettest.Site)
		words  string
	}{
		{"scan", "the account", off, "没有这个会话"}, {"task", "the account", off, "没有这个会话"}, {"events", "the account", off, "没有这个会话"},
		{"fetch", "the account", off, "没有这个会话"}, {"made", "the account", off, "没有这个会话"}, {"login", "the account", off, "没有这个会话"},
		{"task", "the login", other, "换了登录账号"}, {"events", "the login", other, "换了登录账号"}, {"fetch", "the login", other, "换了登录账号"},
		{"made", "the login", other, "换了登录账号"}, {"login", "the login", other, "换了登录账号"},
		{"made", "the session", closed, "已经不让当前登录的人读"}, {"login", "the channel", func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 404} }, "找不到这个频道"},
		{"login", "the session's answer", func(s *duettest.Site) { s.Fail = map[string]int{"/events": 500} }, "没能确认任务自己的会话"},
	} {
		n := 0
		if c.step == "made" {
			deliveryMade = func() { n++; fx.site.Update(c.change) }
		} else {
			fx.site.Update(func(s *duettest.Site) {
				s.Before = func(at string, s *duettest.Site) {
					if at == c.step {
						n++
						c.change(s)
					}
				}
			})
		}
		r, err := fx.pickup(items)
		deliveryMade = func() {}
		if n == 0 || err == nil || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s changed at %s (%d times): %s %v", c.what, c.step, n, fileStates(r), err)
		}
		if steps, _ := fx.site.Since(0); c.step == "made" && c.what == "the account" && steps[len(steps)-1] != "fetch" {
			t.Errorf("the service was asked once more after the account was taken back: %v", steps)
		}
		reset()
	}
	if got, r := fx.all(items); got["p.patch"] != file || r.Delivery != "complete" {
		t.Errorf("once all is as before: %+v", r)
	}
	setControl(t, fx.club, fx.id, core.ControlOff)
	_, before := fx.site.Since(0)
	if _, err := fx.pickup(items); err == nil {
		t.Error("an account taken back was read")
	}
	if steps, _ := fx.site.Since(before); len(steps) != 0 {
		t.Errorf("and the service asked: %v", steps)
	}
}

// Whose the task is has to be proven before anything is read on, and each refusal says what to do, never what the
// service said.
func TestDeliveryRefusalsInWords(t *testing.T) {
	fx, items, _ := onePiece(t)
	base := slices.Clone(fx.site.Channels["chan_side"])
	for name, c := range map[string]struct {
		change func(s *duettest.Site)
		words  string
	}{
		"no such channel":   {func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 404} }, "已失效"},
		"refused":           {func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 403} }, "无权限"},
		"expired":           {func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 410} }, "已过期"},
		"nobody signed in":  {func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 401} }, "没有登录"},
		"another's message": {func(s *duettest.Site) { s.Login = "acct_9" }, "也可能是两种编号本来就不同形"},
		"no receipt":        {func(s *duettest.Site) { s.Channels["chan_side"] = append(slices.Clone(base[:1]), base[2]) }, "没有找到这个任务的回执"},
		"an older receipt": {func(s *duettest.Site) {
			s.Channels["chan_side"] = slices.Concat(base[1:2], base[:1], []duettest.Row{{ID: "m_again", Body: base[1].Body, At: dlvAt}}, base[2:])
		}, "更早的一轮"},
		"a message between": {func(s *duettest.Site) {
			s.Channels["chan_side"] = slices.Insert(slices.Clone(base), 1, duettest.Row{ID: "m_b", Body: "换一个", At: dlvAt, User: "acct_1"})
		}, "另一条用户消息"},
		"no dispatch": {func(s *duettest.Site) { s.Channels["chan_side"] = base[1:] }, "找不到 dispatch_message_id"},
	} {
		fx.site.Update(c.change)
		if _, err := fx.pickup(items); err == nil || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s: %v", name, err)
		}
		fx.site.Update(func(s *duettest.Site) {
			s.Fail, s.Login, s.Channels = nil, "", map[string][]duettest.Row{"chan_side": base}
		})
	}
	steps, _ := fx.site.Since(0)
	if slices.Contains(steps, "fetch") {
		t.Error("messages were downloaded for a task that was not proven")
	}
	for name, more := range map[string][]any{
		"no files": {"files", nil}, "no task": {"task_id", " "}, "no dispatch": {"dispatch_message_id", ""}, "a path": {"files", []delivery.Item{{Name: "../p.patch", SHA256: items[0].SHA256}}},
		"a file not listed": {"name", "q.patch"}, "a negative offset": {"name", "p.patch", "offset", -1}, "an offset of no file": {"offset", 5},
	} {
		if _, err := fx.pickup(items, more...); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	if now, _ := fx.site.Since(0); len(now) != len(steps) {
		t.Error("the service was asked with arguments that are none")
	}
	for _, err := range []error{&os.PathError{Op: "open", Path: "/private/p.patch", Err: os.ErrPermission}, fmt.Errorf("node answered %q", "signed.example"), context.Canceled} {
		if got := (&tools{}).deliveryRefused(context.Background(), "", err); strings.Contains(got.Error(), "private") || strings.Contains(got.Error(), "signed") || !strings.Contains(got.Error(), "没有返回内容") {
			t.Errorf("%v: %v", err, got)
		}
	}
}

// What has its SHA-256 and may not be handed on is told, without a byte of it; the others of the same list are answered.
func TestDeliveryWithholds(t *testing.T) {
	good, plain := duettest.Patch("good", 2000), duettest.Patch("plain", 2000)
	secret := plain + "+ghp_" + strings.Repeat("A1b2", 10) + "\n"
	zip := plain + "PK\x03\x04\n"
	var rows []duettest.Row
	for name, f := range map[string]string{"good.patch": good, "plain.patch": plain, "secret.patch": secret, "zip.patch": zip} {
		rows = append(rows, duettest.Row{ID: "m_" + name, Body: duettest.Fence(name, f), At: dlvAt})
	}
	fx := newDeliveryFixture(t, rows...)
	r, err := fx.pickup([]delivery.Item{{Name: "plain.patch", SHA256: duettest.Sum(plain), BaseCommit: strings.Repeat("ab", 20)}, {Name: "secret.patch", SHA256: duettest.Sum(secret)},
		{Name: "zip.patch", SHA256: duettest.Sum(zip)}, {Name: "wrong.patch", SHA256: duettest.Sum("x")}, {Name: "good.patch", SHA256: duettest.Sum(good)}})
	if err != nil || fileStates(r) != "verified verified verified not_found verified" || r.Deliverable != 1 || len(r.Content) != 1 || r.Content[0].Name != "good.patch" || r.Content[0].Content != good {
		t.Fatalf("%+v %v", r, err)
	}
	for _, words := range []string{"没有声明基线提交", "疑似带凭据", "是压缩包"} {
		if !strings.Contains(notes(r), words) {
			t.Errorf("no word of %s: %s", words, notes(r))
		}
	}
	for _, name := range []string{"secret.patch", "wrong.patch"} {
		if r, err := fx.pickup([]delivery.Item{{Name: "secret.patch", SHA256: duettest.Sum(secret)}, {Name: "wrong.patch", SHA256: duettest.Sum("x")}}, "name", name); err != nil || len(r.Content) != 0 || !strings.Contains(notes(r), "没有可返回的内容") {
			t.Errorf("%s asked for: %+v %v", name, r.Content, err)
		}
	}
}

// Files longer than an answer are had in parts, cut between characters, and bytes that are no text as base64.
func TestDeliveryInParts(t *testing.T) {
	defer func(n int) { deliveryContentBytes = n }(deliveryContentBytes)
	deliveryContentBytes = 1001
	a, b := "+"+strings.Repeat("补丁", 400)+"\n", "+b\n"
	fx := newDeliveryFixture(t, duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch", a), At: dlvAt}, duettest.Row{ID: "m_2", Body: duettest.Fence("b.patch", b), At: dlvAt})
	items := []delivery.Item{{Name: "a.patch", SHA256: duettest.Sum(a)}, {Name: "b.patch", SHA256: duettest.Sum(b)}}
	if got, r := fx.all(items); got["a.patch"] != a || got["b.patch"] != b || r.Delivery != "complete" {
		t.Errorf("%q", got)
	}
	r, err := fx.pickup(items)
	if err != nil || len(r.Content) != 1 || r.Content[0].Encoding != "utf8" || r.Next == nil || r.Next.Offset != 1000 || !strings.Contains(notes(r), "内容还没返回完") {
		t.Errorf("the first part: %+v %v", r, err)
	}
	if r, err = fx.pickup(items, "name", "a.patch", "offset", 2); err != nil || r.Content[0].Encoding != "base64" {
		t.Errorf("from inside a character: %+v %v", r.Content, err)
	}
	odd := deliveryAnswer{Files: []delivery.File{{Name: "x", Deliverable: true, Body: []byte("\xff\xfe")}, {Name: "y"}, {Name: "z", Deliverable: true, Body: []byte("z")}}}
	if odd.fill(0, 0); len(odd.Content) != 2 || odd.Content[0].Encoding != "base64" || odd.Content[1].Name != "z" || odd.Next != nil {
		t.Errorf("no text, and one that is withheld: %+v", odd)
	}
}

// What could not be read, or may be another task's, is said; and names the service lists are cleaned.
func TestDeliverySaysWhatItDidNotRead(t *testing.T) {
	half := duettest.Split(duettest.Patch("p", 3000), 2)
	items := []delivery.Item{{Name: "p.patch", SHA256: duettest.Sum(half[0] + half[1])}}
	first := duettest.Row{ID: "m_1", Body: duettest.Fence("p.patch 1/2", half[0]), At: dlvAt}
	fx := newDeliveryFixture(t, first, duettest.Row{ID: "m_w", Body: "随便说说", At: dlvAt})
	fx.site.Tasks = map[string][]map[string]any{"chan_side": {{"id": dlvTask, "status": "do\nne\u202e", "url": "https://claude.ai/code/cse_Abc", "files": []any{
		map[string]any{"name": "all\n\u202e.zip"}, "https://signed.example/?token=synthetic-secret", "\u200b"}}}}
	fx.site.Fail = map[string]int{"/events": 403}
	r, err := fx.pickup(items)
	if err != nil || fileStates(r) != delivery.Partial || !slices.Equal(r.Files[0].SegmentsAbsent, []int{2}) {
		t.Fatalf("%+v %v", r, err)
	}
	if len(r.Listed) != 2 || r.Listed[0].Name != "all.zip" || r.Listed[1].Name != "?" || r.TaskReported != "done" {
		t.Errorf("listed %+v, %q", r.Listed, r.TaskReported)
	}
	noBlame(t, r)
	for _, words := range []string{"有来源拒绝读取", "认不出是不是分段", "打不开的链接", "没有已知的下载接口"} {
		if !strings.Contains(notes(r), words) {
			t.Errorf("no word of %q: %s", words, notes(r))
		}
	}
	var session provider.DeliveryScan
	for _, s := range r.Sources {
		if s.Source == provider.DeliveryTaskSession {
			session = s
		}
	}
	if session.State != provider.ScanUnavailable || !slices.Equal(session.Reasons, []string{"forbidden", "unsupported_link"}) {
		t.Errorf("the session: %+v", session)
	}
	// The second piece comes after another task was started.
	fx.site.Update(func(s *duettest.Site) {
		s.Fail = nil
		s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_ask2", Body: "再做一个", At: dlvAt, User: "acct_1"},
			duettest.Row{ID: "m_card2", Body: `{"card":{"type":"task","task_id":"task_02Other","status":"done"}}`, At: dlvAt}, duettest.Row{ID: "m_2", Body: duettest.Fence("p.patch 2/2", half[1]), At: dlvAt})
	})
	if r, err = fx.pickup(items); err != nil || r.Delivery != "complete" || !r.Files[0].Shared || !strings.Contains(notes(r), "不证明这条消息属于本任务") {
		t.Errorf("a piece that may be another task's: %+v %v", r, err)
	}
}

// A caller that goes away ends the pickup, in the reading and in putting it together.
func TestDeliveryIsCancelled(t *testing.T) {
	fx, items, _ := onePiece(t)
	tl := &tools{club: fx.club}
	raw, _ := json.Marshal(map[string]any{"session_key": fx.key, "task_id": dlvTask, "dispatch_message_id": "m_ask", "files": items})
	for _, step := range []string{"scan", "fetch", "login"} {
		ctx, cancel := context.WithCancel(context.Background())
		var at time.Time
		fx.site.Update(func(s *duettest.Site) {
			s.Before = func(now string, _ *duettest.Site) {
				if now == step && at.IsZero() {
					at = time.Now()
					cancel()
				}
			}
		})
		r, err := tl.deliveryPickup(ctx, raw)
		if took := time.Since(at); err == nil || r.Text != "" || at.IsZero() || took > time.Second {
			t.Errorf("cancelled at %s: %q %v after %v", step, r.Text, err, took)
		}
		cancel()
	}
}

// slowPickup is a short file and a long one whose bytes take several scripts, with the time of a pickup lowered: 9 seconds
// to read, half of one to put together and 5 for the last check.
func slowPickup(t *testing.T) (fx *deliveryFixture, items []delivery.Item, short string) {
	old := deliveryTimes
	t.Cleanup(func() { deliveryTimes = old })
	deliveryTimes.all, deliveryTimes.assemble, deliveryTimes.recheck = 14500*time.Millisecond, 500*time.Millisecond, 5*time.Second
	short, long := duettest.Patch("short", 2000), duettest.Patch("long", 70000)
	fx = newDeliveryFixture(t, duettest.Row{ID: "m_1", Body: duettest.Fence("short.patch", short), At: dlvAt}, duettest.Row{ID: "m_2", Body: duettest.Fence("long.patch", long), At: dlvAt})
	return fx, []delivery.Item{{Name: "short.patch", SHA256: duettest.Sum(short)}, {Name: "long.patch", SHA256: duettest.Sum(long)}}, short
}

// hang has the nth script of a step not end by itself, and the last check take a while.
func hang(fx *deliveryFixture, step string, nth int, login time.Duration) {
	fx.site.Update(func(s *duettest.Site) {
		n := 0
		s.Slow = func(now string) time.Duration {
			if now == step {
				if n++; n == nth {
					return time.Hour
				}
			}
			if now == "login" {
				return login
			}
			return 0
		}
	})
}

// The service hangs in the middle of the bytes: the whole call ends in its time all the same, the file that was there is
// answered, and the message that was not is told as pending.
func TestDeliveryEndsWithinTheCall(t *testing.T) {
	fx, items, short := slowPickup(t)
	hang(fx, "fetch", 2, 0)
	start := time.Now()
	r, err := fx.pickup(items)
	if took := time.Since(start); took > deliveryTimes.all {
		t.Errorf("it took %v of %v", took, deliveryTimes.all)
	}
	if err != nil || r.Delivery != "partial" || r.Pending != 1 || len(r.Content) != 1 || r.Content[0].Content != short || !strings.Contains(notes(r), "本次时间用完") {
		t.Errorf("%s, %d pending, %d contents, %q: %v", r.Delivery, r.Pending, len(r.Content), r.Notes, err)
	}
	noBlame(t, r)
	if steps, _ := fx.site.Since(0); steps[len(steps)-1] != "login" {
		t.Errorf("answered without the last check: %q", steps)
	}
}

// The reading used all of its time. The last check has its own still, and a slow one can be done; one that does not end
// has nothing answered, in time and in words of its own.
func TestDeliveryLeavesTimeForTheRecheck(t *testing.T) {
	fx, items, short := slowPickup(t)
	hang(fx, "fetch", 2, 2*time.Second)
	start := time.Now()
	r, err := fx.pickup(items)
	if took := time.Since(start); err != nil || len(r.Content) != 1 || r.Content[0].Content != short || took > deliveryTimes.all {
		t.Errorf("a slow check: %d contents after %v, %v", len(r.Content), took, err)
	}
	hang(fx, "fetch", 2, time.Hour)
	start = time.Now()
	r, err = fx.pickup(items)
	if took := time.Since(start); err == nil || !strings.Contains(err.Error(), "没能做完返回前的登录和来源核对") || len(r.Content) != 0 || took > deliveryTimes.all {
		t.Errorf("a check that does not end: %d contents after %v, %v", len(r.Content), took, err)
	}
}

// The times are those the hub leaves: with the longest of each step there is some left of its two minutes.
func TestDeliveryTimesFitTheCall(t *testing.T) {
	if d := deliveryTimes; d.all > 110*time.Second || d.assemble < delivery.Longest || d.recheck < 20*time.Second || d.all-d.assemble-d.recheck < time.Minute {
		t.Errorf("%+v", d)
	}
}

// A caller that goes away while a script hangs does not wait for it.
func TestDeliveryIsCancelledWhileAScriptHangs(t *testing.T) {
	fx, items, _ := onePiece(t)
	tl := &tools{club: fx.club}
	raw, _ := json.Marshal(map[string]any{"session_key": fx.key, "task_id": dlvTask, "dispatch_message_id": "m_ask", "files": items})
	for _, step := range []string{"scan", "fetch", "login"} {
		ctx, cancel := context.WithCancel(context.Background())
		var at time.Time
		fx.site.Update(func(s *duettest.Site) {
			s.Slow = func(now string) time.Duration {
				if now != step {
					return 0
				}
				at = time.Now().Add(200 * time.Millisecond)
				time.AfterFunc(200*time.Millisecond, cancel)
				return time.Hour
			}
		})
		r, err := tl.deliveryPickup(ctx, raw)
		if took := time.Since(at); err == nil || r.Text != "" || at.IsZero() || took > time.Second || strings.Contains(err.Error(), "时间用完") {
			t.Errorf("cancelled at %s: %q %v after %v", step, r.Text, err, took)
		}
		cancel()
	}
}

// Every piece is there and they do not fit: with a source that was not read whole, a corrected piece may be what was not
// read, and that is said. When all was read it is not.
func TestDeliveryOfAWrongSumSaysWhatWasNotRead(t *testing.T) {
	fx, _, _ := onePiece(t)
	items := []delivery.Item{{Name: "p.patch", SHA256: duettest.Sum("the corrected one")}}
	const words = "更正后的分段没读到"
	fx.site.Update(func(s *duettest.Site) {
		s.Channels["chan_side"][1].Body = fmt.Sprintf(`{"card":{"type":"task","task_id":%q,"status":"done","task_url":"https://claude.ai/code/cse_Abc"}}`, dlvTask)
		s.Sessions = map[string][]duettest.Event{"Abc": {}}
	})
	if r, err := fx.pickup(items); err != nil || fileStates(r) != delivery.DigestMismatch || strings.Contains(notes(r), words) {
		t.Errorf("all was read: %s %v %q", fileStates(r), err, r.Notes)
	}
	fx.site.Update(func(s *duettest.Site) { // words are read, if not taken for a piece
		s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_w", Body: "随便说说", At: dlvAt})
	})
	if r, err := fx.pickup(items); err != nil || fileStates(r) != delivery.DigestMismatch || strings.Contains(notes(r), words) {
		t.Errorf("there are words: %s %v %q", fileStates(r), err, r.Notes)
	}
	fx.site.Update(func(s *duettest.Site) {
		s.Fail = map[string]int{"/events": 500}
	})
	if r, err := fx.pickup(items); err != nil || fileStates(r) != delivery.DigestMismatch || !strings.Contains(notes(r), words) {
		t.Errorf("the session was not read: %s %v %q", fileStates(r), err, r.Notes)
	}
}

// A patch with binary content is named and not handed on, and why is said.
func TestDeliveryWithholdsABinaryPatch(t *testing.T) {
	file := "diff --git a/x.bin b/x.bin\nnew file mode 100644\nindex 0000000..1111111\nGIT binary patch\nliteral 4\nLcmZQzU|?V{0RjL3\n\n"
	fx := newDeliveryFixture(t, duettest.Row{ID: "m_1", Body: duettest.Fence("x.patch", file), At: dlvAt})
	r, err := fx.pickup([]delivery.Item{{Name: "x.patch", SHA256: duettest.Sum(file)}})
	if err != nil || fileStates(r) != "verified" || r.Files[0].Withheld != "binary_patch" || len(r.Content) != 0 || r.Delivery != "none" || !strings.Contains(notes(r), "GIT binary patch") {
		t.Errorf("%+v %v", r, err)
	}
}
