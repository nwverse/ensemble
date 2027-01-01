package browser_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/browser/duettest"
)

const (
	dlCred = `{"machine_id":"m1"}`
	dlAt   = "2026-12-20T10:00:00Z"
	dlTask = "task_01Synthetic"
)

var dlChan = provider.SessionRef{ExternalID: "chan_side"}

func dlCard(task, status, url string) string {
	return fmt.Sprintf(`{"card":{"type":"task","task_id":%q,"status":%q,"title":"Five patches","task_url":%q}}`, task, status, url)
}

// dlSite is a dispatch, the task's card, then rows.
func dlSite(rows ...duettest.Row) *duettest.Site {
	all := []duettest.Row{
		{ID: "m_old", Body: duettest.Fence("a.patch 1/1", "+an earlier round\n"), At: dlAt},
		{ID: "m_ask", Body: "出五个补丁", At: dlAt, User: "acct_1"},
		{ID: "m_card", Body: dlCard(dlTask, "done", "https://claude.ai/code/"+dlTask), At: dlAt},
	}
	return &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": append(all, rows...)}}
}

func dlRead(s *duettest.Site, q provider.DeliveryQuery) (provider.DeliveryRead, error) {
	if q.TaskID == "" {
		q.TaskID = dlTask
	}
	if q.DispatchID == "" {
		q.DispatchID = "m_ask"
	}
	return browser.New(browser.SiteClaudeDuet, s).ReadDelivery(context.Background(), dlCred, dlChan, q)
}

func dlScan(r provider.DeliveryRead, source string) string {
	for _, s := range r.Scans {
		if s.Source == source {
			return strings.TrimSuffix(s.State+" "+strings.Join(s.Reasons, " "), " ")
		}
	}
	return "absent"
}

func dlRefused(err error) string {
	var r provider.DeliveryRefused
	if errors.As(err, &r) {
		return r.Reason
	}
	return provider.CodeOf(err)
}

func dlIDs(r provider.DeliveryRead) string {
	var ids []string
	for _, t := range r.Texts {
		ids = append(ids, t.MessageID)
	}
	slices.Sort(ids)
	return strings.Join(ids, ",")
}

// The gap this reader is for, measured on one conversation: 31 numbered pieces of which some are longer than 8000
// characters, among more than 50 rows, well over 40 KB. The chat read loses most of them without a word; this one
// brings back every byte.
func TestDuetDeliveryReadsWhatTheChatReadLoses(t *testing.T) {
	duettest.NeedNode(t)
	var rows []duettest.Row
	want := map[string]string{}
	for i := range 31 {
		size := 3700
		if i%10 == 3 {
			size = 12000 // over 8000 characters
		}
		body := " \n" + duettest.Fence(fmt.Sprintf("第 %d/31 段", i+1), duettest.Patch(fmt.Sprintf("p%d", i), size)) + "\n  \n"
		id := fmt.Sprintf("m_%02d", i+1)
		rows = append(rows, duettest.Row{ID: id, Body: body, At: dlAt}, // every time the same
			duettest.Row{ID: "a" + id, Body: `{"kind":"activity","tool":"Bash"}`, At: dlAt},
			duettest.Row{ID: "b" + id, Body: `{"kind":"activity","tool":"Read"}`, At: dlAt})
		want[id] = body
	}
	s := dlSite(rows...)
	total := 0
	for _, b := range want {
		total += len(b)
	}
	a := browser.New(browser.SiteClaudeDuet, s)
	page, err := a.ListMessages(context.Background(), dlCred, dlChan, provider.ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	whole := 0
	for _, m := range page.Messages {
		if b, ok := want[m.ExternalID]; ok && len(m.Blocks) > 0 && m.Blocks[0].Text == b {
			whole++
		}
	}
	listed := len(page.Messages)
	r, err := dlRead(s, provider.DeliveryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, x := range r.Texts {
		if string(x.Body) == want[x.MessageID] {
			got++
		}
	}
	t.Logf("%d rows, %d bytes in 31 pieces: the chat read answers %d messages, %d pieces whole; the delivery read %d pieces whole, largest answer %d bytes",
		len(rows)+3, total, listed, whole, got, s.Largest)
	if whole >= 31 {
		t.Error("the chat read lost nothing: this test no longer shows the gap")
	}
	if got != 31 || len(r.Texts) != 31 || r.Pending != 0 {
		t.Fatalf("delivery read: %d whole of %d, %d pending", got, len(r.Texts), r.Pending)
	}
	if r.TaskStatus != "done" || dlScan(r, provider.DeliveryChannel) != "complete" || dlScan(r, provider.DeliveryTasks) != "unavailable not_found" ||
		dlScan(r, provider.DeliveryTaskSession) != "unavailable unsupported_link" || r.From.Login == "" || strings.Contains(r.From.Login, "acct_1") {
		t.Errorf("read %q %+v", r.TaskStatus, r.Scans)
	}
}

// One message of 150 KB is carried in parts, and 3000 rows are walked from cursor to cursor, each answer within the
// limit (the driver fails one that is not).
func TestDuetDeliveryGoesOnFromCursors(t *testing.T) {
	duettest.NeedNode(t)
	big := duettest.Fence("a.patch 1/1", duettest.Patch("big", 150000))
	rows := []duettest.Row{{ID: "m_big", Body: big, At: dlAt}}
	for i := range 3000 {
		body := `{"kind":"activity"}`
		if i%10 == 0 {
			body = duettest.Fence(fmt.Sprintf("b.patch %d/300", i/10+1), fmt.Sprintf("+%d\n", i))
		}
		rows = append(rows, duettest.Row{ID: fmt.Sprintf("m_%d", i), Body: body, At: dlAt})
	}
	s := dlSite(rows...)
	r, err := dlRead(s, provider.DeliveryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Texts) != 301 || !slices.ContainsFunc(r.Texts, func(x provider.DeliveryText) bool { return x.MessageID == "m_big" && string(x.Body) == big }) {
		t.Fatalf("%d texts, the big one whole: no", len(r.Texts))
	}
	t.Logf("%d rows in %d scripts, largest answer %d bytes", len(rows)+3, s.Runs, s.Largest)
}

// The main chat's session names no channel: the page at /duet does. Its own tasks and session are read as a side
// channel's are, and a side channel's dispatch is not found in it.
func TestDuetDeliveryOfTheMainChat(t *testing.T) {
	duettest.NeedNode(t)
	site := func() *duettest.Site {
		s := dlSite()
		s.Channels["chan_main"] = []duettest.Row{
			{ID: "m_main", Body: "出两个补丁", At: dlAt, User: "acct_1"},
			{ID: "m_mcard", Body: dlCard(dlTask, "running", ""), At: dlAt},
			{ID: "m_1", Body: duettest.Fence("a.patch 1/2", "+1\n"), At: dlAt},
		}
		s.Tasks = map[string][]map[string]any{"chan_main": {{"id": dlTask, "status": "completed", "url": "https://claude.ai/code/cse_Main"}}}
		s.Sessions = map[string][]duettest.Event{"Main": {duettest.Say("ev_2", "2026-12-20T11:00:00Z", duettest.Fence("a.patch 2/2", "+2\n"))}}
		return s
	}
	for name, ref := range map[string]provider.SessionRef{"without its channel": {ExternalID: "main"},
		"with it": {ExternalID: "main", Ref: map[string]string{"chan": "chan_main"}}} {
		a := browser.New(browser.SiteClaudeDuet, site())
		r, err := a.ReadDelivery(context.Background(), dlCred, ref, provider.DeliveryQuery{TaskID: dlTask, DispatchID: "m_main"})
		if err != nil || dlIDs(r) != "ev_2#0,m_1" || r.TaskStatus != "completed" || dlScan(r, provider.DeliveryTaskSession) != "complete" {
			t.Errorf("%s: %s %q %+v %v", name, dlIDs(r), r.TaskStatus, r.Scans, err)
		}
		_, err = a.ReadDelivery(context.Background(), dlCred, ref, provider.DeliveryQuery{TaskID: dlTask, DispatchID: "m_ask"})
		if dlRefused(err) != provider.DeliveryNoDispatch {
			t.Errorf("%s: a side channel's dispatch: %v", name, err)
		}
	}
}

// The task's first receipt has to answer the dispatch, and the dispatch has to be the signed-in person's: every way
// round, whatever the task's title says and whoever mentions its id.
func TestDuetDeliveryBelongsToTheDispatch(t *testing.T) {
	duettest.NeedNode(t)
	const second = "task_02Synthetic"
	piece := duettest.Fence("a.patch 1/1", "+x\n")
	person := func(id, who, at string) duettest.Row { return duettest.Row{ID: id, Body: "请做", At: at, User: who} }
	say := func(id, body string) duettest.Row { return duettest.Row{ID: id, Body: body, At: dlAt} }
	rounds := func(more ...duettest.Row) *duettest.Site {
		return dlSite(append([]duettest.Row{say("m_1", piece), person("m_ask2", "acct_1", dlAt), say("m_card2", dlCard(second, "done", "")),
			say("m_other", `{"card":{"type":"task_result","task_id":"`+second+`","status":"done","markdown":"a.patch 1/1\n`+"```diff\\n+other\\n```"+`"}}`),
			say("m_late", piece)}, more...)...)
	}
	listed := func(rows []duettest.Row, created string) *duettest.Site {
		return &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": rows},
			Tasks: map[string][]map[string]any{"chan_side": {{"id": dlTask, "status": "done", "created_at": created}}}}
	}
	const t1, t2, t3 = "2026-12-20T10:00:00Z", "2026-12-20T11:00:00Z", "2026-12-20T12:00:00Z"
	for _, c := range []struct {
		name string
		site *duettest.Site
		q    provider.DeliveryQuery
		want string
	}{
		{"the first round's task under the second dispatch", rounds(), provider.DeliveryQuery{DispatchID: "m_ask2"}, provider.DeliveryEarlierRound},
		{"the second round's task under the first dispatch", rounds(), provider.DeliveryQuery{TaskID: second}, provider.DeliveryOtherDispatch},
		{"the second round's task under its own", rounds(), provider.DeliveryQuery{TaskID: second, DispatchID: "m_ask2"}, ""},
		{"a new receipt of the old task in the second round", rounds(say("m_again", dlCard(dlTask, "done", ""))), provider.DeliveryQuery{DispatchID: "m_ask2"}, provider.DeliveryEarlierRound},
		{"the id in words only", dlSite(say("m_words", "见 task_03Synthetic")), provider.DeliveryQuery{TaskID: "task_03Synthetic"}, provider.DeliveryNotLinked},
		{"a receipt someone pasted", dlSite(duettest.Row{ID: "m_paste", Body: dlCard("task_03Synthetic", "done", ""), At: dlAt, User: "acct_1"}), provider.DeliveryQuery{TaskID: "task_03Synthetic"}, provider.DeliveryNotLinked},
		{"a dispatch of nowhere", rounds(), provider.DeliveryQuery{DispatchID: "m_none"}, provider.DeliveryNoDispatch},
		{"the agent's own message", rounds(), provider.DeliveryQuery{DispatchID: "m_card"}, provider.DeliveryNotDispatch},
		{"a task whose id only starts alike", rounds(), provider.DeliveryQuery{TaskID: "task_01Synth"}, provider.DeliveryNotLinked},
		{"no task id", rounds(), provider.DeliveryQuery{TaskID: "../x"}, provider.CodeNotFound},
		{"another person's dispatch", dlSite(person("m_them", "acct_2", dlAt), say("m_card3", dlCard("task_03Synthetic", "done", ""))),
			provider.DeliveryQuery{TaskID: "task_03Synthetic", DispatchID: "m_them"}, provider.DeliveryOtherSender},
		{"another person between the dispatch and the receipt", dlSite(person("m_ask3", "acct_1", dlAt), person("m_them", "acct_2", dlAt), say("m_card3", dlCard("task_03Synthetic", "done", ""))),
			provider.DeliveryQuery{TaskID: "task_03Synthetic", DispatchID: "m_ask3"}, provider.DeliveryOtherDispatch},
		{"no receipt, made after the dispatch: a time is no proof", listed([]duettest.Row{person("m_ask", "acct_1", t1), person("m_ask2", "acct_1", t3)}, t2), provider.DeliveryQuery{}, provider.DeliveryNotLinked},
		{"no receipt, made after a later message", listed([]duettest.Row{person("m_ask", "acct_1", t1), person("m_ask2", "acct_1", t2)}, t3), provider.DeliveryQuery{}, provider.DeliveryNotLinked},
		{"no receipt, made before the dispatch", listed([]duettest.Row{person("m_ask", "acct_1", t2)}, t1), provider.DeliveryQuery{}, provider.DeliveryEarlierRound},
		{"no receipt, the times cannot tell", listed([]duettest.Row{person("m_ask", "acct_1", t1), person("m_ask2", "acct_1", t2)}, t2), provider.DeliveryQuery{}, provider.DeliveryNotLinked},
	} {
		if r, err := dlRead(c.site, c.q); (err != nil || c.want != "") && (dlRefused(err) != c.want || len(r.Texts) != 0) {
			t.Errorf("%s: %v, %d texts, want %q", c.name, err, len(r.Texts), c.want)
		}
	}
	// The first round's own read leaves out the earlier round and the other task's card, and says which message may be
	// the second round's.
	r, err := dlRead(rounds(), provider.DeliveryQuery{})
	if err != nil || dlIDs(r) != "m_1,m_late" {
		t.Fatalf("first round: %s %v", dlIDs(r), err)
	}
	for _, x := range r.Texts {
		if x.Shared != (x.MessageID == "m_late") {
			t.Errorf("%s: shared %v", x.MessageID, x.Shared)
		}
	}

	// The only person there is not known to be the signed-in one, whether the ids differ in person or in form: refused,
	// a time in the tasks list changing nothing.
	unknown := func() *duettest.Site {
		s := dlSite(say("m_1", piece))
		s.Login = "7b0c-synthetic"
		s.Tasks = map[string][]map[string]any{"chan_side": {{"id": dlTask, "status": "done", "created_at": t2}}}
		return s
	}
	if r, err := dlRead(unknown(), provider.DeliveryQuery{}); dlRefused(err) != provider.DeliveryOtherSender || len(r.Texts) != 0 {
		t.Errorf("unknown sender: %+v %v", r, err)
	}

	// The conversation's beginning cannot be read: an older receipt may be there.
	var old []duettest.Row
	for i := range 120 {
		old = append(old, say(fmt.Sprintf("m_o%d", i), "旧消息"))
	}
	s := dlSite()
	s.Channels["chan_side"] = append(old, s.Channels["chan_side"]...)
	s.Fail = map[string]int{"cursor=c23": 500} // the second page back
	if _, err := dlRead(s, provider.DeliveryQuery{}); dlRefused(err) != provider.DeliveryUnconfirmed {
		t.Errorf("beginning not read: %v", err)
	}
	// A time in the tasks list stands for none of it, whether it may be so or the receipt is older than it.
	for created, want := range map[string]string{dlAt: provider.DeliveryUnconfirmed, t2: provider.DeliveryOrderUnclear} {
		s.Tasks = map[string][]map[string]any{"chan_side": {{"id": dlTask, "status": "done", "created_at": created}}}
		if r, err := dlRead(s, provider.DeliveryQuery{}); dlRefused(err) != want || len(r.Texts) != 0 {
			t.Errorf("beginning not read, made at %s: %+v %v, want %s", created, r, err, want)
		}
	}

	for status, want := range map[int]string{401: provider.CodeAuthFailed, 403: provider.DeliveryForbidden, 404: provider.DeliveryNotFound,
		410: provider.DeliveryGone, 429: provider.CodeRateLimited, 500: provider.CodeUpstreamError} {
		s := rounds()
		s.Fail = map[string]int{"/timeline": status}
		_, err := dlRead(s, provider.DeliveryQuery{})
		if dlRefused(err) != want {
			t.Errorf("%d: %v, want %s", status, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "signed.example") {
			t.Errorf("%d: the service's words came through: %v", status, err)
		}
	}
}

func TestDuetDeliveryReadsTheTaskSession(t *testing.T) {
	duettest.NeedNode(t)
	site := func(link string) *duettest.Site {
		s := dlSite()
		s.Channels["chan_side"][2].Body = dlCard(dlTask, "done", link)
		s.Tasks = map[string][]map[string]any{"chan_side": {{"id": dlTask, "status": "completed", "url": link,
			"files": []any{map[string]any{"name": "all.zip", "url": "https://signed.example/?token=synthetic-secret"}}}}}
		s.Sessions = map[string][]duettest.Event{"Abc": {
			duettest.Say("ev_old", "2026-12-19T10:00:00Z", duettest.Fence("a.patch 1/1", "+an earlier round\n")),
			{ID: "ev_user", Type: "user", At: dlAt, Payload: map[string]any{"message": map[string]any{"content": duettest.Fence("a.patch 1/1", "+the owner's\n")}}},
			duettest.Say("ev_1", "2026-12-20T11:00:00Z", "  "+duettest.Fence("a.patch 1/2", "+x\n")+" ", duettest.Fence("a.patch 2/2", "+y\n")),
		}}
		return s
	}
	r, err := dlRead(site("https://claude.ai/code/cse_Abc"), provider.DeliveryQuery{})
	if err != nil || dlIDs(r) != "ev_1#0,ev_1#1" || dlScan(r, provider.DeliveryTaskSession) != "complete" || r.TaskStatus != "completed" {
		t.Fatalf("%s %+v %v", dlIDs(r), r.Scans, err)
	}
	if len(r.Files) != 1 || r.Files[0].Name != "all.zip" || strings.Contains(fmt.Sprint(r.Files, r.Scans), "signed") {
		t.Errorf("listed files %+v", r.Files)
	}
	for _, link := range []string{"https://claude.ai/code/" + dlTask, "https://evil.example/code/cse_Abc", "https://claude.ai.evil.example/code/cse_Abc"} {
		s := site(link)
		if r, err := dlRead(s, provider.DeliveryQuery{}); err != nil || dlScan(r, provider.DeliveryTaskSession) != "unavailable unsupported_link" {
			t.Errorf("%s: %+v %v", link, r.Scans, err)
		}
		for _, p := range s.Requests {
			if strings.Contains(p, "/events") || strings.Contains(p, "evil") {
				t.Errorf("%s: requested %s", link, p)
			}
		}
	}
	for status, want := range map[int]string{403: "forbidden", 404: "not_found", 410: "gone", 429: "rate_limited", 503: "upstream"} {
		s := site("https://claude.ai/code/session_Abc")
		s.Fail = map[string]int{"/events": status}
		if r, err := dlRead(s, provider.DeliveryQuery{}); err != nil || dlScan(r, provider.DeliveryTaskSession) != "unavailable "+want {
			t.Errorf("%d: %+v %v", status, r.Scans, err)
		}
	}
}

// Rows without an id are all kept, and a message that changes or moves while it is
// read is never put together from two versions.
func TestDuetDeliveryDedupesAndNoticesChanges(t *testing.T) {
	duettest.NeedNode(t)
	one, two := duettest.Fence("a.patch 1/2", "+1\n"), duettest.Fence("a.patch 2/2", "+2\n")
	r, err := dlRead(dlSite(duettest.Row{Body: one, At: dlAt}, duettest.Row{Body: two, At: dlAt}), provider.DeliveryQuery{})
	if err != nil || len(r.Texts) != 2 {
		t.Fatalf("rows without an id: %d %v", len(r.Texts), err)
	}

	edit := func(f func(rows []duettest.Row) []duettest.Row) (*duettest.Site, provider.DeliveryRead) {
		s := dlSite(duettest.Row{ID: "m_long", Body: duettest.Fence("a.patch 1/1", duettest.Patch("long", 70000)), At: dlAt})
		n := 0
		s.Before = func(step string, s *duettest.Site) {
			if step == "fetch" {
				n++
			}
			if n == 2 && step == "fetch" { // the first part was read
				s.Channels["chan_side"] = f(s.Channels["chan_side"])
			}
		}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if err != nil {
			t.Fatal(err)
		}
		return s, r
	}
	_, r = edit(func(rows []duettest.Row) []duettest.Row {
		rows[len(rows)-1].Body = duettest.Fence("a.patch 1/1", duettest.Patch("gnol", 70000))
		return rows
	})
	if len(r.Texts) != 0 || dlScan(r, provider.DeliveryChannel) != "incomplete changed" {
		t.Errorf("edited while read: %d texts, %+v", len(r.Texts), r.Scans)
	}
	_, r = edit(func(rows []duettest.Row) []duettest.Row {
		for i := range 60 {
			rows = append(rows, duettest.Row{ID: fmt.Sprintf("m_new%d", i), Body: "新消息", At: dlAt})
		}
		return rows
	})
	if len(r.Texts) != 1 || dlScan(r, provider.DeliveryChannel) != "complete" {
		t.Errorf("moved to another page while read: %d texts, %+v", len(r.Texts), r.Scans)
	}
}

// What was not read, or not understood, is said by its source, so nobody takes it for nothing there.
func TestDuetDeliverySaysWhatItDidNotRead(t *testing.T) {
	duettest.NeedNode(t)
	link := "https://claude.ai/code/cse_Abc"
	for name, c := range map[string]struct {
		change       func(s *duettest.Site)
		source, want string
	}{
		"all there":          {func(*duettest.Site) {}, provider.DeliveryTaskSession, "complete"},
		"tasks refused":      {func(s *duettest.Site) { s.Fail = map[string]int{"/tasks": 403} }, provider.DeliveryTasks, "unavailable forbidden"},
		"tasks rate limited": {func(s *duettest.Site) { s.Fail = map[string]int{"/tasks": 429} }, provider.DeliveryTasks, "unavailable rate_limited"},
		"task not listed":    {func(s *duettest.Site) { s.Tasks["chan_side"][0]["id"] = "task_09Other" }, provider.DeliveryTasks, "incomplete not_listed"},
		"two sessions":       {func(s *duettest.Site) { s.Tasks["chan_side"][0]["link"] = "https://claude.ai/code/cse_Def" }, provider.DeliveryTaskSession, "unavailable ambiguous"},
		"a body of no text": {func(s *duettest.Site) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_x", Body: map[string]any{"rich": 1}, At: dlAt})
		}, provider.DeliveryChannel, "incomplete unreadable"},
		"a card cut short": {func(s *duettest.Site) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_x", Body: `{"card":{"mark`, At: dlAt})
		}, provider.DeliveryChannel, "incomplete unreadable"},
		"words in the channel": {func(s *duettest.Site) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_x", Body: "第 3 段\n+x\n+y", At: dlAt})
		}, provider.DeliveryChannel, "incomplete unrecognized"},
		"words in a card": {func(s *duettest.Site) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_x", Body: `{"card":{"type":"note","markdown":"+x"}}`, At: dlAt})
		}, provider.DeliveryChannel, "incomplete unrecognized"},
		"a card's result": {func(s *duettest.Site) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_x", Body: `{"card":{"type":"note","result":"+x"}}`, At: dlAt})
		}, provider.DeliveryChannel, "incomplete unrecognized"},
		"a card's output, deeper": {func(s *duettest.Site) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_x", Body: `{"card":{"type":"note","steps":[{"output":["+x"]}]}}`, At: dlAt})
		}, provider.DeliveryChannel, "incomplete unrecognized"},
		"a card that only names": {func(s *duettest.Site) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_x", Body: `{"card":{"type":"note","title":"done"}}`, At: dlAt})
		}, provider.DeliveryChannel, "complete"},
		"a turn's end": {func(s *duettest.Site) {
			s.Sessions["Abc"] = append(s.Sessions["Abc"], duettest.Event{ID: "ev_x", Type: "result", At: dlAt, Payload: map[string]any{"result": "+x"}})
		}, provider.DeliveryTaskSession, "incomplete unrecognized"},
		"the session's cursor": {func(s *duettest.Site) { s.Cursors = map[string]any{"Abc|": 7} }, provider.DeliveryTaskSession, "incomplete bad_cursor"},
		"words in the session": {func(s *duettest.Site) {
			s.Sessions["Abc"] = append(s.Sessions["Abc"], duettest.Say("ev_x", dlAt, "+x\n+y"))
		}, provider.DeliveryTaskSession, "incomplete unrecognized"},
		"another link beside the session's": {func(s *duettest.Site) {
			s.Channels["chan_side"][2].Body = dlCard(dlTask, "done", "https://claude.ai/code/"+dlTask)
		}, provider.DeliveryTaskSession, "incomplete unsupported_link"},
		"an event of no time": {func(s *duettest.Site) {
			s.Sessions["Abc"] = append(s.Sessions["Abc"], duettest.Say("ev_x", "", duettest.Fence("", "+x\n")))
		}, provider.DeliveryTaskSession, "incomplete no_time"},
		"an event's picture": {func(s *duettest.Site) {
			s.Sessions["Abc"] = append(s.Sessions["Abc"], duettest.Event{ID: "ev_p", Type: "assistant", At: dlAt, Payload: map[string]any{"message": map[string]any{"content": []any{map[string]any{"type": "image"}}}}})
		}, provider.DeliveryTaskSession, "incomplete unreadable"},
	} {
		s := dlSite()
		s.Tasks = map[string][]map[string]any{"chan_side": {{"id": dlTask, "status": "done", "url": link, "created_at": dlAt}}}
		s.Channels["chan_side"][2].Body = dlCard(dlTask, "done", link)
		s.Sessions = map[string][]duettest.Event{"Abc": {}}
		c.change(s)
		if r, err := dlRead(s, provider.DeliveryQuery{}); err != nil || dlScan(r, c.source) != c.want {
			t.Errorf("%s: %+v %v, want %s", name, r.Scans, err, c.want)
		}
	}
}

// One login reads a delivery from end to end.
func TestDuetDeliveryKeepsToOneLogin(t *testing.T) {
	duettest.NeedNode(t)
	site := func() *duettest.Site {
		return dlSite(duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/1", duettest.Patch("a", 70000)), At: dlAt})
	}
	s, n := site(), 0
	s.Before = func(step string, s *duettest.Site) {
		if step == "fetch" {
			if n++; n == 2 {
				s.Login = "acct_9"
			}
		}
	}
	if _, err := dlRead(s, provider.DeliveryQuery{}); dlRefused(err) != provider.DeliveryLoginChanged {
		t.Errorf("changed between two parts: %v", err)
	}
}

// Someone else signed in for a while in the middle of a read, and back again before it ends, is noticed: every page is
// followed by a look at who it is. Each case says which requests the script makes, so that the change is known to have
// happened where it is meant to: one that never came to pass proves nothing.
func TestDuetDeliveryNoticesALoginChangedBack(t *testing.T) {
	duettest.NeedNode(t)
	work := map[string]any{"message": map[string]any{"content": []any{map[string]any{"type": "tool_use"}}}}
	site := func(events, everyNth int) *duettest.Site { // of the session's events every nth holds a piece
		var rows []duettest.Row
		for i := range 120 {
			rows = append(rows, duettest.Row{ID: fmt.Sprintf("m_%d", i), Body: `{"kind":"activity"}`, At: dlAt})
		}
		var evs []duettest.Event
		for i := range events {
			e := duettest.Event{ID: fmt.Sprintf("ev_%d", i), Type: "assistant", At: dlAt, Payload: work}
			if i%everyNth == 0 {
				e = duettest.Say(e.ID, dlAt, duettest.Fence(fmt.Sprintf("a.patch %d/%d", i/everyNth+1, events), "+x\n"))
			}
			evs = append(evs, e)
		}
		s := dlSite(rows...)
		s.Tasks = map[string][]map[string]any{"chan_side": {{"id": dlTask, "url": "https://claude.ai/code/cse_Abc", "created_at": dlAt}}}
		s.Sessions = map[string][]duettest.Event{"Abc": evs}
		return s
	}
	kinds := func(s *duettest.Site, step string) []string { // the requests of the step's scripts, in words
		var out []string
		for i, name := range s.Steps {
			if name != step {
				continue
			}
			var w []string
			for _, p := range s.Trace[i] {
				switch {
				case p == "/api/account":
					w = append(w, "who")
				case strings.Contains(p, "/api/organizations"):
					w = append(w, "org")
				case strings.Contains(p, "/events") || strings.Contains(p, "/timeline"):
					w = append(w, "page")
				default:
					w = append(w, "other")
				}
			}
			out = append(out, strings.Join(w, " "))
		}
		return out
	}
	const twoPages, onePage = "who org page who page who", "who org page who"
	// 160 events with a piece in every tenth are two pages of one script; with one in each, a script stops at the end of
	// the page that fills its list, and the next page is another's.
	inOne, inTwo := func() *duettest.Site { return site(160, 10) }, func() *duettest.Site { return site(160, 1) }
	for name, c := range map[string]struct {
		site  func() *duettest.Site
		texts int
		want  []string
	}{"in one script": {inOne, 16, []string{twoPages}}, "in two": {inTwo, 160, []string{onePage, onePage}}} {
		s := c.site()
		r, err := dlRead(s, provider.DeliveryQuery{})
		if err != nil || len(r.Texts) != c.texts || s.Swapped != 0 || !slices.Equal(kinds(s, "events"), c.want) || kinds(s, "scan")[0] != "who page who page who page who" {
			t.Fatalf("undisturbed, %s: %d texts, %v; events %q, scan %q", name, len(r.Texts), err, kinds(s, "events"), kinds(s, "scan"))
		}
	}
	for name, c := range map[string]struct {
		site func() *duettest.Site
		swap duettest.Swap
	}{
		"the channel's first page":            {inOne, duettest.Swap{Step: "scan", From: 2, To: 3}},
		"the channel's second page":           {inOne, duettest.Swap{Step: "scan", From: 4, To: 5}},
		"the tasks list":                      {inOne, duettest.Swap{Step: "task", From: 3, To: 4}},
		"the session's first page":            {inOne, duettest.Swap{Step: "events", Nth: 1, From: 3, To: 4}},
		"its second page, in the same script": {inOne, duettest.Swap{Step: "events", Nth: 1, From: 5, To: 6}},
		"its second page, in the next script": {inTwo, duettest.Swap{Step: "events", Nth: 2, From: 3, To: 4}},
		"the whole next script, and back":     {inTwo, duettest.Swap{Step: "events", Nth: 2, From: 1, To: 9}},
		"the second look at the channel":      {inOne, duettest.Swap{Step: "scan", Nth: 3, From: 2, To: 3}},
		"the bytes":                           {inOne, duettest.Swap{Step: "fetch", Nth: 1, From: 3, To: 4}},
	} {
		s := c.site()
		c.swap.Login = "acct_9"
		s.Swap = &c.swap
		r, err := dlRead(s, provider.DeliveryQuery{})
		if s.Swapped < 2 || s.SwappedLooks < 1 {
			t.Errorf("%s: the change never came to pass (%d requests, %d looks): %q", name, s.Swapped, s.SwappedLooks, kinds(s, c.swap.Step))
		}
		if dlRefused(err) != provider.DeliveryLoginChanged || len(r.Texts) != 0 {
			t.Errorf("%s: %d texts, %v", name, len(r.Texts), err)
		}
	}
}

// What proves a task the dispatch's has to be whole: a receipt that names the agent, the first there is, and nothing
// before it that may be one or could not be read. In a side channel and in the main chat, the first time and again.
func TestDuetDeliveryProofIsWhole(t *testing.T) {
	duettest.NeedNode(t)
	const later = "2026-12-20T11:00:00Z"
	ask := duettest.Row{ID: "m_ask", Body: "出补丁", At: dlAt, User: "acct_1"}
	card := duettest.Row{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: dlAt}
	piece := duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/1", "+x\n"), At: dlAt}
	broken := duettest.Row{ID: "m_bad", Body: `{"card":{"type":"task","task_id":"task_`, At: dlAt}
	nameless := duettest.Row{ID: "m_bad", Body: `{"card":{"type":"task","status":"running"}}`, At: dlAt}
	anon := func(r duettest.Row) duettest.Row { r.Anonymous = true; return r }
	both := card
	both.User, both.Agent = "acct_1", "cagt_1"
	askBoth := ask
	askBoth.Agent = "cagt_1"
	odd := card
	odd.Agent = 7
	many := func(n int) []duettest.Row {
		var rows []duettest.Row
		for i := range n {
			rows = append(rows, duettest.Row{ID: fmt.Sprintf("o_%d", i), Body: `{"kind":"activity"}`, At: dlAt})
		}
		return rows
	}
	rows := func(rs ...any) []duettest.Row {
		var out []duettest.Row
		for _, r := range rs {
			switch r := r.(type) {
			case duettest.Row:
				out = append(out, r)
			case []duettest.Row:
				out = append(out, r...)
			}
		}
		return out
	}
	const row, cursor, author, order = provider.DeliveryUnclearRow, provider.DeliveryBadCursor, provider.DeliveryNoAuthor, provider.DeliveryOrderUnclear
	for name, c := range map[string]struct {
		rows    []duettest.Row
		created string
		cursors map[string]any // by the page's own cursor
		want    string
	}{
		"whole":                                    {rows(ask, card, piece), "", nil, ""},
		"whole, pages back":                        {rows(many(120), ask, card, piece), "", nil, ""},
		"a receipt of no author":                   {rows(ask, anon(card), piece), "", nil, row},
		"of no author, with a time":                {rows(ask, anon(card), piece), later, nil, row},
		"of two authors":                           {rows(ask, both, piece), later, nil, row},
		"of an author that is no id":               {rows(ask, odd, piece), later, nil, row},
		"a broken card before the first receipt":   {rows(ask, broken, card, piece), later, nil, row},
		"a card of a task it does not name":        {rows(ask, nameless, card, piece), later, nil, row},
		"an empty row before it":                   {rows(ask, duettest.Row{ID: "m_bad", Body: nil, At: dlAt}, card, piece), later, nil, row},
		"a broken card after it":                   {rows(ask, card, broken, piece), "", nil, ""},
		"a broken card before the dispatch":        {rows(broken, ask, card, piece), "", nil, row},
		"the same, made in its receipt's second":   {rows(broken, ask, card, piece), dlAt, nil, row},
		"the same, made after its own receipt":     {rows(broken, ask, card, piece), later, nil, order},
		"nothing else, made after its own receipt": {rows(ask, card, piece), later, nil, order},
		"a broken card pages back":                 {rows(broken, many(120), ask, card, piece), "", nil, row},
		"a row of no author pages back":            {rows(anon(piece), many(120), ask, card), "", nil, row},
		"a cursor that stays":                      {rows(many(120), ask, card, piece), "", map[string]any{"c73": "c73"}, cursor},
		"cursors in a circle":                      {rows(many(120), ask, card, piece), "", map[string]any{"c23": "c73"}, cursor},
		"a cursor that is none":                    {rows(many(120), ask, card, piece), "", map[string]any{"c73": 7}, cursor},
		"one on the dispatch's own page":           {rows(many(120), ask, card, piece), dlAt, map[string]any{"": map[string]any{}}, cursor},
		"one before the dispatch is reached":       {rows(ask, card, many(120)), later, map[string]any{"c72": true}, cursor},
		"a dispatch of no author":                  {rows(anon(ask), card, piece), later, nil, author},
		"a dispatch of two authors":                {rows(askBoth, card, piece), later, nil, author},
		"the receipt's message is gone":            {rows(ask, piece), later, nil, provider.DeliveryNotLinked},
	} {
		for session, channel := range map[string]string{"chan_side": "chan_side", "main": "chan_main"} {
			task := map[string]any{"id": dlTask, "status": "done"}
			if c.created != "" {
				task["created_at"] = c.created
			}
			s := &duettest.Site{Channels: map[string][]duettest.Row{channel: c.rows}, Tasks: map[string][]map[string]any{channel: {task}}, Cursors: map[string]any{}}
			for cur, next := range c.cursors {
				s.Cursors[channel+"|"+cur] = next
			}
			want := c.want
			r, err := browser.New(browser.SiteClaudeDuet, s).ReadDelivery(context.Background(), dlCred, provider.SessionRef{ExternalID: session},
				provider.DeliveryQuery{TaskID: dlTask, DispatchID: "m_ask"})
			if (err != nil || want != "") && (dlRefused(err) != want || len(r.Texts) != 0) {
				t.Errorf("%s, %s: %+v %v, want %q", name, session, r, err, want)
			}
			// The rows came to the product with the authors the case is about, and no others.
			sent := map[string]string{"m_ask": "account", "m_card": "agent"}
			switch name {
			case "a dispatch of no author":
				sent["m_ask"] = "none"
			case "a dispatch of two authors":
				sent["m_ask"] = "account+agent"
			case "a receipt of no author", "of no author, with a time":
				sent["m_card"] = "none"
			case "of two authors":
				sent["m_card"] = "account+agent"
			}
			for id, authors := range sent {
				if got, there := s.Authors[id]; there && got != authors {
					t.Errorf("%s, %s: %s was sent with authors %q, want %q", name, session, id, got, authors)
				}
			}
			if s.Authors["m_ask"] == "" && want != cursor {
				t.Errorf("%s, %s: the dispatch was never sent", name, session)
			}
		}
	}
}

// Times are only as good as they are written out, and a place in a list is no time. Where neither they nor the service's
// numbers say which of two rows is the older, nothing is proven by it.
func TestDuetDeliveryTimesTooCoarseToTell(t *testing.T) {
	duettest.NeedNode(t)
	const second, half, next, before = "2026-12-20T10:00:00Z", "2026-12-20T10:00:00.500Z", "2026-12-20T10:00:01Z", "2026-12-20T09:59:59Z"
	ask := func(at string) duettest.Row { return duettest.Row{ID: "m_ask", Body: "请做", At: at, User: "acct_1"} }
	ask2 := func(at string) duettest.Row {
		return duettest.Row{ID: "m_ask2", Body: "再做", At: at, User: "acct_1"}
	}
	card := func(id, at string) duettest.Row {
		return duettest.Row{ID: id, Body: dlCard(dlTask, "done", ""), At: at}
	}
	numbered := func(r duettest.Row, n int) duettest.Row { r.Seq = n; return r }
	const unclear, earlier, other = provider.DeliveryOrderUnclear, provider.DeliveryEarlierRound, provider.DeliveryOtherDispatch
	for name, c := range map[string]struct {
		rows    []duettest.Row
		created string
		numbers bool
		want    string
	}{
		"one time for all: the list's order will do for a proof": {[]duettest.Row{ask(second), card("m_card", second)}, "", false, ""},
		"made in the dispatch's own second":                      {[]duettest.Row{ask(half), card("m_card", next)}, second, false, ""},
		"made in the second before":                              {[]duettest.Row{ask(half), card("m_card", next)}, before, false, earlier},
		"an older receipt by its place alone":                    {[]duettest.Row{card("m_first", second), ask(second), card("m_card", second)}, "", false, unclear},
		"the same second, written out differently":               {[]duettest.Row{card("m_first", second), ask(half), card("m_card", next)}, "", false, unclear},
		"no times at all, in the right order":                    {[]duettest.Row{ask(""), card("m_card", "")}, "", false, unclear},
		"no times, but numbers":                                  {[]duettest.Row{ask(""), card("m_card", "")}, "", true, ""},
		"a time of the receipt's only":                           {[]duettest.Row{ask(""), card("m_card", next)}, "", false, unclear},
		"no times at all":                                        {[]duettest.Row{card("m_first", ""), ask(""), card("m_card", "")}, "", false, unclear},
		"an older receipt by its time":                           {[]duettest.Row{card("m_first", before), ask(half), card("m_card", next)}, "", false, earlier},
		"an older receipt by its number":                         {[]duettest.Row{card("m_first", second), ask(second), card("m_card", second)}, "", true, earlier},
		"a message between by its place alone":                   {[]duettest.Row{ask(second), ask2(second), card("m_card", second)}, "", false, unclear},
		"a message between by its time":                          {[]duettest.Row{ask(before), ask2(half), card("m_card", next)}, "", false, other},
		"a message between by its number":                        {[]duettest.Row{ask(second), ask2(second), card("m_card", second)}, "", true, other},
		"numbers against the list":                               {[]duettest.Row{numbered(ask(second), 9), numbered(card("m_card", second), 3)}, "", true, unclear},
		"numbers against the times":                              {[]duettest.Row{numbered(card("m_first", next), 1), numbered(ask(before), 2), numbered(card("m_card", next), 3)}, "", true, unclear},
	} {
		task := map[string]any{"id": dlTask, "status": "done"}
		if c.created != "" {
			task["created_at"] = c.created
		}
		s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": c.rows}, Tasks: map[string][]map[string]any{"chan_side": {task}}, NoSeq: !c.numbers}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if (c.want == "" && (err != nil)) || (c.want != "" && dlRefused(err) != c.want) {
			t.Errorf("%s: %+v %v, want %q", name, r, err, c.want)
		}
	}
}

// What two rows say against their places in the list counts however many rows stand between them that say nothing, or
// say it too coarsely, or are read twice: on one page or on several. A list with nothing against it goes through with the same rows in it.
func TestDuetDeliveryOrderIsHeldAcrossRows(t *testing.T) {
	duettest.NeedNode(t)
	const ten, eleven, noon = "2026-12-20T10:00:00.250Z", "2026-12-20T11:00:00.250Z", "2026-12-20T12:00:00.250Z"
	row := func(r duettest.Row, seq int) duettest.Row {
		if seq > 0 {
			r.Seq = seq
		} else {
			r.Seq = "none" // no number: left out by the page
		}
		return r
	}
	ask := func(at string, seq int) duettest.Row {
		return row(duettest.Row{ID: "m_ask", Body: "请做", At: at, User: "acct_1"}, seq)
	}
	card := func(at string, seq int) duettest.Row {
		return row(duettest.Row{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: at}, seq)
	}
	piece := func(at string) duettest.Row {
		return row(duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/1", "+a\n"), At: at}, 0)
	}
	made := 0
	other := func(n int, at string, seq int) []duettest.Row { // cards of other tasks: they are no one's receipt here, and no message
		var rows []duettest.Row
		for range n {
			made++
			rows = append(rows, row(duettest.Row{ID: fmt.Sprintf("o_%d", made), Body: dlCard("task_09Other", "done", ""), At: at}, seq))
		}
		return rows
	}
	list := func(parts ...any) []duettest.Row { // oldest first
		var rows []duettest.Row
		for _, p := range parts {
			switch p := p.(type) {
			case duettest.Row:
				rows = append(rows, p)
			case []duettest.Row:
				rows = append(rows, p...)
			}
		}
		return rows
	}
	const unclear = provider.DeliveryOrderUnclear
	for name, c := range map[string]struct {
		rows []duettest.Row
		want string
	}{
		// The case it is about: the receipt is of ten, the dispatch of eleven, and what stands between has no time.
		"a row without a time between":             {list(ask(eleven, 0), other(1, "", 0), card(ten, 0), piece(noon)), unclear},
		"many of them":                             {list(ask(eleven, 0), other(20, "", 0), card(ten, 0), piece(noon)), unclear},
		"pages of them":                            {list(ask(eleven, 0), other(130, "", 0), card(ten, 0), piece(noon)), unclear},
		"a day's coarse time between":              {list(ask(eleven, 0), other(1, "2026-12-20", 0), card(ten, 0), piece(noon)), unclear},
		"a coarse one that overlaps both":          {list(ask("2026-12-20T10:00:00.900Z", 0), other(1, "2026-12-20T10:00:00Z", 0), card("2026-12-20T10:00:00.100Z", 0), piece(noon)), unclear},
		"a receipt older by its number":            {list(ask("", 9), other(2, "", 0), card("", 4), piece(noon)), unclear},
		"by its number, though its time is right":  {list(ask(ten, 9), other(2, "", 0), card(eleven, 4), piece(noon)), unclear},
		"by its time, though its number is right":  {list(ask(eleven, 4), other(2, "", 0), card(ten, 9), piece(noon)), unclear},
		"the same number twice":                    {list(ask(ten, 4), other(1, "", 0), card(eleven, 4), piece(noon)), unclear},
		"rows further down that belie the list":    {list(other(1, noon, 0), other(2, "", 0), ask(ten, 0), card(eleven, 0), piece(noon)), unclear},
		"rows further up that do":                  {list(ask(ten, 0), card(eleven, 0), other(2, "", 0), other(1, ten, 0), piece(noon)), unclear},
		"numbers that some rows lack":              {list(ask("", 4), other(2, "", 0), card("", 9), piece(noon)), ""},
		"a number of the one, a time of the other": {list(ask(ten, 0), other(2, "", 0), card("", 9), piece(noon)), unclear},
		"in order, with rows without a time":       {list(ask(ten, 0), other(20, "", 0), card(eleven, 0), piece(noon)), ""},
		"in order, over pages":                     {list(other(130, "", 0), ask(ten, 0), other(130, "", 0), card(eleven, 0), piece(noon)), ""},
		"all of one second":                        {list(ask("2026-12-20T10:00:00Z", 0), other(3, "2026-12-20T10:00:00Z", 0), card("2026-12-20T10:00:00Z", 0), piece("2026-12-20T10:00:00Z")), ""},
		"in order by both":                         {list(ask(ten, 4), other(3, "", 0), card(eleven, 9), piece(noon)), ""},
	} {
		s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": c.rows}}
		fetched := 0
		s.Before = func(step string, _ *duettest.Site) {
			if step == "fetch" {
				fetched++
			}
		}
		r, err := dlRead(s, provider.DeliveryQuery{})
		switch {
		case c.want == "" && (err != nil || len(r.Texts) != 1):
			t.Errorf("%s: %d texts, %v, want it taken", name, len(r.Texts), err)
		case c.want != "" && (dlRefused(err) != c.want || len(r.Texts) != 0 || fetched != 0):
			t.Errorf("%s: %d texts, %d fetched, %v, want %s", name, len(r.Texts), fetched, err, c.want)
		}
	}
	// A row read on two pages is one row; one that says something else the second time is not to be relied on.
	for name, change := range map[string]func(r *duettest.Row){
		"says the same twice": func(*duettest.Row) {}, "has another time": func(r *duettest.Row) { r.At = "2026-12-20T09:00:00.250Z" }, "has another sender": func(r *duettest.Row) { r.User = "acct_7" }} {
		first := duettest.Row{ID: "m_before", Body: "更早的话", At: ten, User: "acct_1", Seq: "none"}
		s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": list(other(130, "", 0), first, ask(eleven, 0), card(noon, 0), piece(noon))}}
		s.Before = func(step string, s *duettest.Site) {
			if step == "scan" && s.Again() { // the dispatch's page is read again
				change(&s.Channels["chan_side"][130])
			}
		}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if same := name == "says the same twice"; len(dlReading(s, "again")) < 2 || (same && (err != nil)) || (!same && dlRefused(err) != unclear) {
			t.Errorf("a row that %s, read again on %q: %+v %v", name, dlReading(s, "again"), r, err)
		}
	}
}

// Rows that come while the conversation is read back are newer than the dispatch, whatever page they are met on: none of
// them makes the task one of an earlier round, or anything else.
func TestDuetDeliveryRowsArriveWhileItGoesBack(t *testing.T) {
	duettest.NeedNode(t)
	filler := func(tag string, n int) []duettest.Row {
		var rows []duettest.Row
		for i := range n {
			rows = append(rows, duettest.Row{ID: fmt.Sprintf("%s_%d", tag, i), Body: `{"kind":"activity"}`, At: dlAt})
		}
		return rows
	}
	card := func(id, task string) duettest.Row {
		return duettest.Row{ID: id, Body: dlCard(task, "done", ""), At: dlAt}
	}
	for name, c := range map[string]struct {
		older, arrive []duettest.Row
		want          string
	}{
		"nothing":                         {nil, nil, ""},
		"a new card of the task":          {nil, []duettest.Row{card("m_new", dlTask)}, ""},
		"a new message and a broken card": {nil, []duettest.Row{{ID: "m_ask2", Body: "再来", At: dlAt, User: "acct_1"}, {ID: "m_cut", Body: `{"card":{`, At: dlAt}}, ""},
		"so many that the page moves":     {nil, append(filler("n", 70), card("m_new", dlTask)), ""},
		"an older card, really":           {[]duettest.Row{card("m_first", dlTask)}, []duettest.Row{card("m_new", dlTask)}, provider.DeliveryEarlierRound},
		"an older broken card, really":    {[]duettest.Row{{ID: "m_cut", Body: `{"card":{`, At: dlAt}}, append(filler("n", 70), card("m_new", dlTask)), provider.DeliveryUnclearRow},
	} {
		s := dlSite()
		base := s.Channels["chan_side"]
		s.Channels["chan_side"] = append(append(slices.Clone(c.older), filler("o", 120)...), base...)
		s.Before = func(step string, s *duettest.Site) {
			if step == "scan" && s.Again() {
				s.Channels["chan_side"] = append(s.Channels["chan_side"], c.arrive...)
			}
		}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if len(dlReading(s, "again")) == 0 {
			t.Errorf("%s: pages %q, none again: nothing could arrive between two readings", name, dlPages(s))
		}
		if (c.want == "" && (err != nil)) || (c.want != "" && dlRefused(err) != c.want) {
			t.Errorf("%s: %+v %v, want %q", name, r, err, c.want)
		}
	}
	// A list whose order and times contradict each other proves nothing.
	s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": {
		{ID: "m_first", Body: dlCard(dlTask, "done", ""), At: "2026-12-20T12:00:00Z"}, {ID: "m_ask", Body: "请做", At: dlAt, User: "acct_1"}}}}
	if _, err := dlRead(s, provider.DeliveryQuery{}); dlRefused(err) != provider.DeliveryOrderUnclear {
		t.Errorf("order and times: %v", err)
	}
}

// dlPages are the timeline pages each scan script asked for, by their cursors ("" the first).
func dlPages(s *duettest.Site) [][]string {
	var out [][]string
	for i, step := range s.Steps {
		if step != "scan" {
			continue
		}
		pages := []string{}
		for _, p := range s.Trace[i] {
			if strings.Contains(p, "/timeline") {
				_, cur, _ := strings.Cut(p, "cursor=")
				pages = append(pages, cur)
			}
		}
		out = append(out, pages)
	}
	return out
}

// dlReading are the pages of a reading, over its scripts: "first" is down to the dispatch and back to the beginning, "again"
// the second from the receipt on, and "over" the second of the rows since the dispatch.
func dlReading(s *duettest.Site, which string) []string {
	var out []string
	n := 0
	for i, step := range s.Steps {
		if step == "scan" {
			if mode := s.Modes[i]; mode == which || (which == "first" && (mode == "down" || mode == "back")) {
				out = append(out, dlPages(s)[n]...)
			}
			n++
		}
	}
	return out
}

// dlUndecided says what is wrong with a refusal that must take nothing in and nothing back ("" when nothing is).
func dlUndecided(s *duettest.Site, r provider.DeliveryRead, err error) string {
	switch {
	case dlRefused(err) != provider.DeliveryOrderUnclear:
		return fmt.Sprintf("%d texts, %v, want it refused as order_unclear", len(r.Texts), err)
	case len(r.Texts) != 0 || slices.Contains(s.Steps, "fetch") || slices.Contains(s.Steps, "events"):
		return fmt.Sprintf("%d texts, steps %v: something was read on", len(r.Texts), s.Steps)
	}
	return ""
}

// On the way back to the conversation's beginning the dispatch's page is read again. What a row says then that it did
// not say before leaves open what is true: the dispatch, the receipt and any row about them. Nothing is proven by it,
// and nothing read; rows that say the same, and rows on top that are new, do not matter.
func TestDuetDeliveryRowsReadAgainSayTheSame(t *testing.T) {
	duettest.NeedNode(t)
	const nine, ten, half, eleven, noon = "2026-12-20T09:00:00.250Z", "2026-12-20T10:00:00.250Z", "2026-12-20T10:30:00.250Z", "2026-12-20T11:00:00.250Z", "2026-12-20T12:00:00.250Z"
	const work = `{"kind":"activity"}`
	site := func(sender string) (s *duettest.Site, at map[string]int) {
		var rows []duettest.Row
		for i := range 120 {
			rows = append(rows, duettest.Row{ID: fmt.Sprintf("o_%d", i), Body: work})
		}
		rows = append(rows, duettest.Row{ID: "m_before", Body: "更早的话", At: nine, User: "acct_1"}, duettest.Row{ID: "m_ask", Body: "请做", At: ten, User: sender},
			duettest.Row{ID: "m_work", Body: work, At: half}, duettest.Row{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: eleven},
			duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/1", "+a\n"), At: noon})
		at = map[string]int{}
		for i, r := range rows {
			at[r.ID] = i
		}
		return &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": rows}}, at
	}
	edit := func(id string, f func(r *duettest.Row)) func(*duettest.Site, map[string]int) {
		return func(s *duettest.Site, at map[string]int) { f(&s.Channels["chan_side"][at[id]]) }
	}
	for name, c := range map[string]struct {
		sender string
		change func(*duettest.Site, map[string]int)
		want   string // "" taken, "?" undecided, else the reason
	}{
		"the same: nothing": {"acct_1", func(*duettest.Site, map[string]int) {}, ""},
		"the same: rows on top are new": {"acct_1", func(s *duettest.Site, _ map[string]int) {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_new", Body: "再来", At: noon, User: "acct_1"}, duettest.Row{ID: "m_card2", Body: dlCard(dlTask, "done", ""), At: noon})
		}, ""},
		"changed: the receipt's time":             {"acct_1", edit("m_card", func(r *duettest.Row) { r.At = "2026-12-20T11:00:00.251Z" }), "?"},
		"changed: the receipt's number":           {"acct_1", edit("m_card", func(r *duettest.Row) { r.Seq = 900 }), "?"},
		"changed: the receipt's words":            {"acct_1", edit("m_card", func(r *duettest.Row) { r.Body = dlCard(dlTask, "running", "") }), "?"},
		"changed: the receipt's task":             {"acct_1", edit("m_card", func(r *duettest.Row) { r.Body = dlCard("task_09Other", "done", "") }), "?"},
		"changed: the receipt's author":           {"acct_1", edit("m_card", func(r *duettest.Row) { r.Anonymous = true }), "?"},
		"changed: the dispatch's time":            {"acct_1", edit("m_ask", func(r *duettest.Row) { r.At = "2026-12-20T10:00:00.251Z" }), "?"},
		"changed: the dispatch's number":          {"acct_1", edit("m_ask", func(r *duettest.Row) { r.Seq = 900 }), "?"},
		"changed: the dispatch's words":           {"acct_1", edit("m_ask", func(r *duettest.Row) { r.Body = "别做" }), "?"},
		"changed: the dispatch's sender":          {"acct_1", edit("m_ask", func(r *duettest.Row) { r.User = "acct_7" }), "?"},
		"changed: the dispatch is the agent's":    {"acct_1", edit("m_ask", func(r *duettest.Row) { r.User = "" }), "?"},
		"changed: work between is a message":      {"acct_1", edit("m_work", func(r *duettest.Row) { r.User, r.Body = "acct_1", "换一个" }), "?"},
		"changed: an older row's time":            {"acct_1", edit("m_before", func(r *duettest.Row) { r.At = "2026-12-20T09:00:00.251Z" }), "?"},
		"mine only then: the dispatch":            {"acct_7", edit("m_ask", func(r *duettest.Row) { r.User = "acct_1" }), provider.DeliveryOtherSender},
		"another's both times: the receipt's own": {"acct_7", edit("m_card", func(r *duettest.Row) { r.At = "2026-12-20T11:00:00.251Z" }), provider.DeliveryOtherSender},
		"unseen before: a message between": {"acct_1", func(s *duettest.Site, at map[string]int) {
			s.Channels["chan_side"] = slices.Insert(s.Channels["chan_side"], at["m_card"], duettest.Row{ID: "m_ask2", Body: "换一个", At: half, User: "acct_1"})
		}, "?"},
	} {
		s, at := site(c.sender)
		s.NoSeq = true // a row put in between moves no number
		s.Before = func(step string, s *duettest.Site) {
			if step == "scan" && s.Again() {
				c.change(s, at)
			}
		}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if first, again := dlReading(s, "first"), dlReading(s, "again"); len(c.want) < 2 && (!slices.Equal(first, []string{"", "c75", "c25"}) || len(again) != 3 || again[0] != "") {
			t.Errorf("%s: pages %q and again %q, want all of them twice", name, first, again)
		}
		switch wrong := dlUndecided(s, r, err); {
		case c.want == "" && (err != nil || len(r.Texts) != 1):
			t.Errorf("%s: %d texts, %v, want it taken", name, len(r.Texts), err)
		case c.want == "?" && wrong != "":
			t.Errorf("%s: %s", name, wrong)
		case len(c.want) > 1 && (dlRefused(err) != c.want || len(r.Texts) != 0):
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
}

// A row listed twice in one read is one row when it says the same and stands where it stood, and none to rely on when it
// does not, however far apart the two are; dropping the second must not hide a person's message. Rows of no id are the same row only when
// all they say is: the same words of another person, or of another time, are another message.
func TestDuetDeliveryRowsListedTwice(t *testing.T) {
	duettest.NeedNode(t)
	const ten, half, eleven, noon = "2026-12-20T10:00:00.250Z", "2026-12-20T10:30:00.250Z", "2026-12-20T11:00:00.250Z", "2026-12-20T12:00:00.250Z"
	const work = `{"kind":"activity"}`
	row := func(id, body, at, user string) duettest.Row {
		return duettest.Row{ID: id, Body: body, At: at, User: user}
	}
	ask, card := row("m_ask", "请做", ten, "acct_1"), row("m_card", dlCard(dlTask, "done", ""), eleven, "")
	piece := row("m_1", duettest.Fence("a.patch 1/1", "+a\n"), noon, "")
	many := func(tag string, n int, body string, twice ...duettest.Row) []duettest.Row { // with twice[0] at 5 and twice[1] near the end
		var rows []duettest.Row
		for i := range n {
			rows = append(rows, row(fmt.Sprintf("%s_%d", tag, i), body, "", ""))
		}
		if len(twice) == 2 {
			rows[5], rows[n-5] = twice[0], twice[1]
		}
		return rows
	}
	list := func(parts ...any) []duettest.Row { // oldest first
		var rows []duettest.Row
		for _, p := range parts {
			switch p := p.(type) {
			case duettest.Row:
				rows = append(rows, p)
			case []duettest.Row:
				rows = append(rows, p...)
			}
		}
		return rows
	}
	other := func(task string) duettest.Row { return row("m_twice", dlCard(task, "done", ""), "", "") }
	block := func(text string) duettest.Row {
		return row("m_twice", duettest.Fence("b.patch 1/9", text), "", "")
	}
	cards, pieces := dlCard("task_09Other", "done", ""), duettest.Fence("b.patch 2/9", "+b\n")
	const contrary = provider.DeliveryOtherDispatch
	for name, c := range map[string]struct {
		rows   []duettest.Row
		want   string // "" taken, "?" undecided, else the reason
		script int    // how many scripts it takes to list both, for a first proof
	}{
		"one page: a message between hides behind work":        {list(ask, row("m_twice", "换一个", half, "acct_1"), card, row("m_twice", work, noon, ""), piece), "?", 1},
		"two pages: a message between hides behind work":       {list(ask, row("m_twice", "换一个", half, "acct_1"), card, many("w", 60, work), row("m_twice", work, noon, ""), piece), "?", 1},
		"one page: the dispatch again, as the agent's":         {list(row("m_ask", "请做", ten, ""), ask, card, piece), "?", 1},
		"the agent's first: the dispatch, as a person's below": {list(ask, card, row("m_ask", "请做", noon, ""), piece), "?", 1},
		"one page: the same twice":                             {list(ask, row("m_twice", work, half, ""), row("m_twice", work, half, ""), card, piece), "", 1},
		"far apart: another task's card, since the dispatch":   {list(ask, card, many("o", 170, cards, other("task_07Other"), other("task_08Other")), piece), "?", 2},
		"far apart: the same card, since the dispatch":         {list(ask, card, many("o", 170, cards, other("task_07Other"), other("task_07Other")), piece), "?", 2},
		"far apart: a piece, since the dispatch":               {list(ask, card, many("p", 170, pieces, block("+1\n"), block("+2\n"))), "?", 4},
		"further back: another task's card":                    {list(many("o", 170, cards, other("task_07Other"), other("task_08Other")), ask, many("w", 45, work), card, piece), "?", 3},
		"further back: the same card":                          {list(many("o", 170, cards, other("task_07Other"), other("task_07Other")), ask, many("w", 45, work), card, piece), "?", 3},
		"no id: the same words later":                          {list(ask, row("", "继续", half, "acct_1"), card, row("", "继续", noon, "acct_1"), piece), contrary, 1},
		"no id: the same words, by someone else":               {list(ask, row("", "继续", half, "acct_1"), card, row("", "继续", noon, "acct_7"), piece), contrary, 1},
		"no id: the same words, by the agent later":            {list(ask, row("", "继续", half, "acct_1"), card, row("", "继续", noon, ""), piece), contrary, 1},
	} {
		for i := range c.rows {
			c.rows[i].Seq = "none" // no number of the service's
		}
		want := c.want
		s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": c.rows}}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if n := len(dlPages(s)); n < c.script {
			t.Errorf("%s: listed in %d scripts, want %d at least: %q", name, n, c.script, dlPages(s))
		}
		switch wrong := dlUndecided(s, r, err); {
		case want == "" && (err != nil):
			t.Errorf("%s: %v, want it taken", name, err)
		case want == "?" && wrong != "":
			t.Errorf("%s: %s", name, wrong)
		case want == contrary && dlRefused(err) != want:
			t.Errorf("%s: %v, want %s", name, err, want)
		}
	}
}

// The receipt at the end of one page and the dispatch at the head of the next, or pages further back: the way back to the
// beginning takes in both and all between, not the dispatch's page alone. The list it finds has to be the one that was
// read: the same rows side by side, saying the same. What came on top does not matter.
func TestDuetDeliveryTheSpanIsReadAgain(t *testing.T) {
	duettest.NeedNode(t)
	const ten, half, eleven, noon = "2026-12-20T10:00:00.250Z", "2026-12-20T10:30:00.250Z", "2026-12-20T11:00:00.250Z", "2026-12-20T12:00:00.250Z"
	type rows = []duettest.Row
	work := func(tag string, n int) (out rows) {
		for i := range n {
			out = append(out, duettest.Row{ID: fmt.Sprintf("%s_%d", tag, i), Body: `{"kind":"activity"}`})
		}
		return out
	}
	// The first page is the newest 50: the receipt and all after it, but where the dispatch is pages apart. In one layout
	// the dispatch's page is the last there is.
	list := func(layout string) rows { // oldest first
		before, between, after := 60, 0, 47
		switch layout {
		case "pages apart":
			between, after = 120, 0
		case "read whole":
			before = 20
		}
		return slices.Concat(work("o", before), rows{{ID: "m_ask", Body: "请做", At: ten, User: "acct_1"}}, work("w", between), rows{{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: eleven}},
			work("n", after), rows{{ID: "m_1", Body: duettest.Fence("a.patch 1/1", "+a\n"), At: noon}, {ID: "m_late", Body: "再说一句", At: noon, User: "acct_1"}})
	}
	at := func(l rows, id string) int {
		return slices.IndexFunc(l, func(r duettest.Row) bool { return r.ID == id })
	}
	put := func(place func(l rows) int) func(*duettest.Site, rows) rows {
		return func(_ *duettest.Site, l rows) rows {
			return slices.Insert(l, place(l), duettest.Row{ID: "m_put", Body: "换一个", At: half, User: "acct_1"})
		}
	}
	gone := func(id string) func(*duettest.Site, rows) rows {
		return func(_ *duettest.Site, l rows) rows {
			i := at(l, id)
			if id == "the last" {
				i = at(l, "m_ask") - 1
			}
			return slices.Delete(l, i, i+1)
		}
	}
	move := func(id, before string) func(*duettest.Site, rows) rows {
		return func(_ *duettest.Site, l rows) rows {
			i := at(l, id)
			r := l[i]
			l = slices.Delete(l, i, i+1)
			return slices.Insert(l, at(l, before), r)
		}
	}
	change := func(id string, f func(r *duettest.Row)) func(*duettest.Site, rows) rows {
		return func(_ *duettest.Site, l rows) rows { f(&l[at(l, id)]); return l }
	}
	top := func(more ...duettest.Row) func(*duettest.Site, rows) rows {
		return func(_ *duettest.Site, l rows) rows { return append(l, more...) }
	}
	fail := func(s *duettest.Site, l rows) rows {
		from := len(l) - 50
		s.Fail = map[string]int{"cursor=" + map[bool]string{true: "b" + l[from].ID, false: fmt.Sprintf("c%d", from)}[s.Anchored]: 500}
		return l
	}
	for name, c := range map[string]struct {
		change func(*duettest.Site, rows) rows
		want   string // "" taken, "?" undecided, else the reason
		flat   bool   // all of one second
		put    bool   // the message stood between them from the first
	}{
		"same: nothing":                         {top(), "", false, false},
		"same: a message on top":                {top(duettest.Row{ID: "m_new", Body: "再来", At: noon, User: "acct_1"}), "", false, false},
		"same: 70 on top":                       {top(work("t", 70)...), "", false, false},
		"same: all of one second":               {top(), "", true, false},
		"gone: the oldest row":                  {gone("o_0"), "?", false, false},
		"put between, next to the dispatch":     {put(func(l rows) int { return at(l, "m_ask") + 1 }), "?", false, false},
		"put between, next to the receipt":      {put(func(l rows) int { return at(l, "m_card") }), "?", false, false},
		"put between, halfway":                  {put(func(l rows) int { return (at(l, "m_ask") + at(l, "m_card") + 1) / 2 }), "?", false, false},
		"moved: a later message into the span":  {move("m_late", "m_card"), "?", false, false},
		"moved: the receipt below the dispatch": {move("m_card", "m_ask"), "?", false, false},
		"moved: the same, all of one second":    {move("m_card", "m_ask"), "?", true, false},
		"gone: the receipt":                     {gone("m_card"), "?", false, false},
		"gone: the dispatch":                    {gone("m_ask"), "?", false, false},
		"gone: the row before the dispatch":     {gone("the last"), "?", false, false},
		"replaced: the newest row":              {change("m_late", func(r *duettest.Row) { r.ID, r.Body = "m_other", "别的" }), "?", false, false},
		"changed: the receipt's words":          {change("m_card", func(r *duettest.Row) { r.Body = dlCard(dlTask, "running", "") }), "?", false, false},
		"skipped: a page": {func(s *duettest.Site, l rows) rows {
			s.Cursors = map[string]any{"chan_side|": map[bool]string{true: "bo_11", false: "c11"}[s.Anchored]}
			return l
		}, "?", false, false},
		"stable: a message between": {top(), provider.DeliveryOtherDispatch, false, true},
		"failed: a page":            {fail, provider.DeliveryUnconfirmed, false, false},
	} {
		for _, layout := range []string{"a page apart", "pages apart", "read whole"} {
			for _, anchored := range []bool{false, true} {
				l := list(layout)
				if c.put {
					l = put(func(l rows) int { return at(l, "m_card") })(nil, l)
				}
				for i := range l {
					if c.flat {
						l[i].At = dlAt
					}
				}
				s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": l}, NoSeq: true, Anchored: anchored}
				s.Before = func(step string, s *duettest.Site) {
					if step == "scan" && s.Again() {
						s.Channels["chan_side"] = c.change(s, slices.Clone(l))
					}
				}
				r, err := dlRead(s, provider.DeliveryQuery{})
				what := fmt.Sprintf("%s, %s, anchored %v", name, layout, anchored)
				if first, again := dlReading(s, "first"), dlReading(s, "again"); len(c.want) < 2 && (len(first) < 2 || len(again) < 2 || again[0] != "") {
					t.Errorf("%s: pages %q and again %q, want several, and then again from the receipt's, the first", what, first, again)
				}
				switch wrong := dlUndecided(s, r, err); {
				case c.want == "" && (err != nil || len(r.Texts) != 1):
					t.Errorf("%s: %d texts, %v, want it taken", what, len(r.Texts), err)
				case c.want == "?" && wrong != "":
					t.Errorf("%s: %s", what, wrong)
				case len(c.want) > 1 && (dlRefused(err) != c.want || len(r.Texts) != 0):
					t.Errorf("%s: %v, %d texts, want %s", what, err, len(r.Texts), c.want)
				}
			}
		}
	}
}

// A cursor that counts from the newest row leads one row too far when a newer one goes between two pages: the next row
// is on neither, though it is there all the time. Whatever kind of cursor the service has and whichever page the row goes
// after, an older receipt that was passed over in one of the two readings does not let the task through.
func TestDuetDeliveryARowPassedOver(t *testing.T) {
	duettest.NeedNode(t)
	type rows = []duettest.Row
	work := func(tag string, n int) (out rows) {
		for i := range n {
			out = append(out, duettest.Row{ID: fmt.Sprintf("%s_%d", tag, i), Body: `{"kind":"activity"}`})
		}
		return out
	}
	ask := duettest.Row{ID: "m_ask", Body: "请做", At: "2026-12-20T10:00:00.250Z", User: "acct_1"}
	card := duettest.Row{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: "2026-12-20T11:00:00.250Z"}
	piece := duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/1", "+a\n"), At: "2026-12-20T12:00:00.250Z"}
	first := duettest.Row{ID: "m_first", Body: dlCard(dlTask, "done", ""), At: "2026-12-20T09:00:00.250Z"}
	// The newest 50 rows end with the dispatch; the older receipt is the 51st, or the 101st, which the next page begins with.
	list := func(before int, older bool) rows {
		l := work("o", 60)
		if older {
			l = append(l, first)
		}
		return slices.Concat(l, work("b", before), rows{ask, card, piece}, work("n", 47))
	}
	drop := func(l rows, id string) rows {
		return slices.DeleteFunc(slices.Clone(l), func(r duettest.Row) bool { return r.ID == id })
	}
	turn := func(after int, l rows) duettest.Turn {
		return duettest.Turn{After: after, Channels: map[string][]duettest.Row{"chan_side": l}}
	}
	site := func(cursor string, l rows, turns ...duettest.Turn) *duettest.Site {
		return &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": l}, NoSeq: true, Anchored: cursor == "anchored", Offset: cursor == "offset", Turns: turns}
	}
	passed := 0
	for _, cursor := range []string{"counted", "anchored", "offset"} {
		for at, before := range map[string]int{"51st": 0, "101st": 50} {
			for after := 1; after <= 8; after++ {
				l := list(before, true)
				s := site(cursor, l, turn(after, drop(l, "n_46")))
				r, err := dlRead(s, provider.DeliveryQuery{})
				what := fmt.Sprintf("%s, the %s, a row gone after page %d", cursor, at, after)
				pages := 6 + 2*before/50
				if came := after < pages; came != (s.Turned == 1) {
					t.Errorf("%s: it came to pass %d times, of pages %q", what, s.Turned, dlPages(s))
				}
				if cursor == "offset" && s.Turned == 1 {
					passed++
				}
				// Undecided when the two readings saw two lists; an earlier round when both saw the older receipt.
				if wrong := dlUndecided(s, r, err); wrong != "" && dlRefused(err) != provider.DeliveryEarlierRound {
					t.Errorf("%s: %s", what, wrong)
				}
				if s.Turned == 1 && cursor == "offset" && (after == 1+before/50 || after == 4+2*before/50) && dlRefused(err) != provider.DeliveryOrderUnclear {
					t.Errorf("%s, right where the receipt is passed over: %v, want it undecided", what, err)
				}
				// Without the older receipt the same may be undecided too, but what stays is taken the next time.
				l = list(before, false)
				s = site(cursor, l, turn(after, drop(l, "n_46")))
				if r, err := dlRead(s, provider.DeliveryQuery{}); err != nil && dlUndecided(s, r, err) != "" {
					t.Errorf("%s, no older receipt: %+v %v", what, r, err)
				}
				s.Turns = nil // what came to pass stays
				if r, err := dlRead(s, provider.DeliveryQuery{}); err != nil || len(r.Texts) != 1 {
					t.Errorf("%s, no older receipt, the next time: %d texts, %v, want it taken", what, len(r.Texts), err)
				}
			}
		}
	}
	if passed < 10 {
		t.Errorf("a row went between two pages %d times", passed)
	}
	// It is the oldest row of all, so that nothing comes after what was passed over.
	for _, cursor := range []string{"counted", "anchored", "offset"} {
		l := append(rows{first}, list(0, false)[60:]...)
		s := site(cursor, l, turn(1, drop(l, "n_46")))
		want := map[bool]string{true: provider.DeliveryOrderUnclear, false: provider.DeliveryEarlierRound}[cursor == "offset"]
		if _, err := dlRead(s, provider.DeliveryQuery{}); dlRefused(err) != want || s.Turned != 1 {
			t.Errorf("%s, the oldest of all: %v, want %s", cursor, err, want)
		}
	}
	// The limit of it: a row that goes, comes back and goes again, each time right there, so that both readings pass over
	// the older receipt. Neither has seen it.
	l := list(0, true)
	s := site("offset", l, turn(1, drop(l, "n_46")), turn(3, l), turn(4, drop(l, "n_46")))
	if r, err := dlRead(s, provider.DeliveryQuery{}); err != nil || s.Turned != 3 {
		t.Errorf("passed over twice: %+v %v, %d turns: the limit that is written down is another now", r, err, s.Turned)
	}
}

// A long conversation is read twice, over scripts; when the time or the rows kept track of do not suffice, in the first
// reading or in the second, nothing is proven.
func TestDuetDeliveryBoundsOfTheReading(t *testing.T) {
	duettest.NeedNode(t)
	var l []duettest.Row
	for i := range 1200 {
		l = append(l, duettest.Row{ID: fmt.Sprintf("o_%d", i), Body: `{"kind":"activity"}`})
	}
	l = append(l, duettest.Row{ID: "m_ask", Body: "请做", At: "2026-12-20T10:00:00.250Z", User: "acct_1"}, duettest.Row{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: "2026-12-20T11:00:00.250Z"},
		duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/1", "+a\n"), At: "2026-12-20T12:00:00.250Z"})
	for name, c := range map[string]struct {
		mode string // when the time is up
		rows int
		want string
	}{
		"enough":                           {"", 20000, ""},
		"no time left for the way back":    {"back", 20000, provider.DeliveryUnconfirmed},
		"no time left for the second look": {"again", 20000, provider.DeliveryUnconfirmed},
		"more rows than are kept track of": {"", 600, provider.DeliveryUnconfirmed},
	} {
		for _, sender := range []string{"acct_1", "acct_7"} {
			restore := browser.SetDeliveryBounds(time.Minute, time.Minute, c.rows)
			l[1200].User = sender
			s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": l}}
			s.Before = func(step string, s *duettest.Site) {
				if step == "scan" && c.mode != "" && s.Modes[len(s.Modes)-1] == c.mode {
					browser.SetDeliveryBounds(time.Minute, 0, c.rows)
				}
			}
			r, err := dlRead(s, provider.DeliveryQuery{})
			restore()
			want := c.want
			if sender == "acct_7" { // the first look shows it
				want = provider.DeliveryOtherSender
			}
			if dlRefused(err) != want && (want != "" || err != nil) {
				t.Errorf("%s, sent by %s: %+v %v, want %q", name, sender, r, err, want)
			}
			if n, m := len(dlReading(s, "first")), len(dlReading(s, "again")); want == "" && (n != 25 || m != 25) {
				t.Errorf("%s, sent by %s: %d pages, and %d again, want 25 each", name, sender, n, m)
			}
		}
	}
}

// One id pages and scripts apart, once as the agent's words or a piece, once as a person's message, a receipt or another
// task's card: the list contradicts itself, which comes before whatever either of the two would show. Two rows that are
// two rows, in a list that agrees, show what they show.
func TestDuetDeliveryOneRowFarApart(t *testing.T) {
	duettest.NeedNode(t)
	const nine, ten, half, eleven, noon = "2026-12-20T09:00:00.250Z", "2026-12-20T10:00:00.250Z", "2026-12-20T10:30:00.250Z", "2026-12-20T11:00:00.250Z", "2026-12-20T12:00:00.250Z"
	type rows = []duettest.Row
	message := func(id, at string) rows { return rows{{ID: id, Body: "换一个", At: at, User: "acct_1"}} }
	receipt := func(id string) rows { return rows{{ID: id, Body: dlCard(dlTask, "done", ""), At: nine}} }
	words := rows{{ID: "m_x", Body: "说明", At: noon}}
	piece := rows{{ID: "m_x", Body: duettest.Fence("b.patch 1/9", "+b\n"), At: noon}}
	work := rows{{ID: "m_x", Body: `{"kind":"activity"}`, At: noon}}
	const other, earlier = provider.DeliveryOtherDispatch, provider.DeliveryEarlierRound
	for name, c := range map[string]struct {
		below, between, top rows // before the dispatch, between it and the receipt, and newest of all
		want                string
	}{
		"nothing twice":                     {nil, nil, nil, ""},
		"words, then a message between":     {nil, message("m_x", half), words, "?"},
		"a piece, then a message between":   {nil, message("m_x", half), piece, "?"},
		"work, then a message between":      {nil, message("m_x", half), work, "?"},
		"words, then an older receipt":      {receipt("m_x"), nil, words, "?"},
		"a piece, then an older receipt":    {receipt("m_x"), nil, piece, "?"},
		"a piece, then another task's card": {nil, rows{{ID: "m_x", Body: dlCard("task_09Other", "done", ""), At: half}}, piece, "?"},
		"one message in two places":         {nil, message("m_x", ""), message("m_x", ""), "?"},
		"another message between":           {nil, message("m_y", half), words, other},
		"an older receipt":                  {receipt("m_y"), nil, words, earlier},
	} {
		l := slices.Concat(c.below, rows{{ID: "m_ask", Body: "请做", At: ten, User: "acct_1"}}, c.between, rows{{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: eleven}})
		for i := range 120 { // each page of these ends a script
			l = append(l, duettest.Row{ID: fmt.Sprintf("p_%d", i), Body: duettest.Fence("b.patch 2/9", fmt.Sprintf("+%d\n", i))})
		}
		l = append(l, c.top...)
		s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": l}, NoSeq: true}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if p := dlPages(s); len(p) < 2 || slices.Contains(p[1], "") {
			t.Errorf("%s: pages %q, want the first reading to take more than one script", name, p)
		}
		switch wrong := dlUndecided(s, r, err); {
		case c.want == "" && (err != nil):
			t.Errorf("%s: %v, want it taken", name, err)
		case c.want == "?" && wrong != "":
			t.Errorf("%s: %s", name, wrong)
		case len(c.want) > 1 && dlRefused(err) != c.want:
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
}

// The tasks list's time spares no look for an older receipt, however well it fits; and a task said to be made after its
// own first receipt is in doubt. What the real service means by the time is not known.
func TestDuetDeliveryATimeSparesNoReading(t *testing.T) {
	duettest.NeedNode(t)
	const ten, eleven, noon = "2026-12-20T10:00:00.250Z", "2026-12-20T11:00:00.250Z", "2026-12-20T12:00:00.250Z"
	rows := func(first ...duettest.Row) []duettest.Row {
		for i := range 120 {
			first = append(first, duettest.Row{ID: fmt.Sprintf("o_%d", i), Body: `{"kind":"activity"}`})
		}
		return append(first, duettest.Row{ID: "m_ask", Body: "请做", At: ten, User: "acct_1"}, duettest.Row{ID: "m_card", Body: dlCard(dlTask, "done", ""), At: noon},
			duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/1", "+a\n"), At: noon})
	}
	old := duettest.Row{ID: "m_first", Body: dlCard(dlTask, "done", ""), At: "2026-12-20T09:00:00.250Z"}
	broken := duettest.Row{ID: "m_bad", Body: `{"card":{"type":"task","task_id":"ta`}
	const order = provider.DeliveryOrderUnclear
	for name, c := range map[string]struct {
		first   []duettest.Row
		created string
		want    string
	}{
		"between the two, an older receipt pages back":    {[]duettest.Row{old}, eleven, provider.DeliveryEarlierRound},
		"between the two, a broken card pages back":       {[]duettest.Row{broken}, eleven, provider.DeliveryUnclearRow},
		"between the two, nothing older":                  {nil, eleven, ""},
		"the receipt's own time":                          {nil, noon, ""},
		"the receipt's own second, written out no better": {nil, "2026-12-20T12:00:00Z", ""},
		"a day only":        {nil, "2026-12-21", ""},
		"after the receipt": {nil, "2026-12-20T12:00:00.251Z", order},
		"after the receipt, an older one pages back": {[]duettest.Row{old}, "2026-12-20T12:00:01Z", order},
	} {
		want := c.want
		s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": rows(c.first...)}, Tasks: map[string][]map[string]any{"chan_side": {{"id": dlTask, "status": "done", "created_at": c.created}}}}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if (want == "" && (err != nil || len(r.Texts) != 1)) || (want != "" && (dlRefused(err) != want || len(r.Texts) != 0)) {
			t.Errorf("made %s: %d texts, %v, want %q", name, len(r.Texts), err, want)
		}
		if first, again := dlReading(s, "first"), dlReading(s, "again"); want != order && (len(first) != 3 || !slices.Equal(first, again)) {
			t.Errorf("made %s: pages %q and again %q, want the beginning read twice", name, first, again)
		}
	}
}

// A channel is only said to be read whole when its rows since the dispatch were the same twice, pages newer than the
// receipt as well. A piece passed over between two pages, or any other change, leaves it not read whole. It is no refusal:
// whose the task is stands.
func TestDuetDeliveryTheFilesAreReadTwice(t *testing.T) {
	duettest.NeedNode(t)
	type rows = []duettest.Row
	at := func(hour int) string { return fmt.Sprintf("2026-12-20T%02d:00:00.250Z", hour) }
	work := func(tag string, n int) (out rows) {
		for i := range n {
			out = append(out, duettest.Row{ID: fmt.Sprintf("%s_%d", tag, i), Body: `{"kind":"activity"}`})
		}
		return out
	}
	piece := func(id string) duettest.Row {
		return duettest.Row{ID: id, Body: duettest.Fence("a.patch 1/2", "+"+id+"\n"), At: at(12)}
	}
	// The dispatch is on the third page of four; m_1 is the 51st row from the top, which the second page begins with.
	good := slices.Concat(work("o", 60), rows{{ID: "m_ask", Body: "请做", At: at(10), User: "acct_1"}, {ID: "m_card", Body: dlCard(dlTask, "done", ""), At: at(11)}},
		work("b", 78), rows{piece("m_1")}, work("n", 49), rows{piece("m_2")})
	index := func(id string) int { return slices.IndexFunc(good, func(r duettest.Row) bool { return r.ID == id }) }
	without := func(id string) rows { return slices.Delete(slices.Clone(good), index(id), index(id)+1) }
	with := func(id string, f func(r *duettest.Row)) rows {
		l := slices.Clone(good)
		f(&l[index(id)])
		return l
	}
	const whole, changed, short = "complete", "incomplete changed", "incomplete unconfirmed"
	const both = "m_1,m_2"
	for _, c := range []struct {
		name  string
		after int  // so many pages later, or, when it is 0, before the last look,
		then  rows // the list is this
		fail  string
		late  bool // the time is up by then
		scan  string
	}{
		{"stable", 0, good, "", false, whole},
		{"a row gone after the first page", 1, without("n_5"), "", false, changed},
		{"the piece gone, the second time", 0, without("m_1"), "", false, changed},
		{"the newest row gone, the second time", 0, without("m_2"), "", false, changed},
		{"a row of work gone, the second time", 0, without("b_40"), "", false, changed},
		{"the receipt gone, the second time", 0, without("m_card"), "", false, changed},
		{"the dispatch gone, the second time", 0, without("m_ask"), "", false, changed},
		{"a row put between, the second time", 0, slices.Insert(slices.Clone(good), index("b_40"), piece("m_x")), "", false, changed},
		{"another time, the second time", 0, with("m_1", func(r *duettest.Row) { r.At = at(13) }), "", false, changed},
		{"a piece on top, the second time", 0, append(slices.Clone(good), piece("m_new")), "", false, changed},
		{"70 rows on top, the second time", 0, append(slices.Clone(good), work("t", 70)...), "", false, changed},
		{"what is further back than the dispatch, the second time", 0, without("o_5"), "", false, whole},
		{"a page that fails, the second time", 0, good, "cursor=", false, short},
		{"a page that is not there any more, the second time", 0, good, "gone: cursor=", false, short},
		{"no time for it", 0, good, "", true, short},
	} {
		for _, cursor := range []string{"counted", "anchored", "offset"} {
			what := fmt.Sprintf("%s, %s", c.name, cursor)
			s := &duettest.Site{Channels: map[string][]duettest.Row{"chan_side": good}, NoSeq: true, Anchored: cursor == "anchored", Offset: cursor == "offset"}
			if c.after > 0 {
				s.Turns = []duettest.Turn{{After: c.after, Channels: map[string][]duettest.Row{"chan_side": c.then}}}
			}
			restore := browser.SetDeliveryBounds(time.Minute, time.Minute, 20000)
			looks := 0
			s.Before = func(step string, s *duettest.Site) {
				if c.late && s.Modes[len(s.Modes)-1] == "again" { // the last script of the proof
					browser.SetDeliveryBounds(time.Minute, 0, 20000)
				}
				if step == "fetch" && c.after == 0 { // the bytes are had as if nothing had been
					s.Channels["chan_side"], s.Fail = good, nil
				}
				if step == "scan" && s.Modes[len(s.Modes)-1] == "over" {
					if looks++; looks == 1 && c.after == 0 {
						s.Channels["chan_side"] = c.then
					}
					if c.fail != "" {
						s.Fail = map[string]int{c.fail: 500}
						if path, gone := strings.CutPrefix(c.fail, "gone: "); gone {
							s.Fail = map[string]int{path: 404}
						}
					}
				}
			}
			r, err := dlRead(s, provider.DeliveryQuery{})
			restore()
			texts := both
			if c.after > 0 && cursor == "offset" { // m_1 is on neither page
				texts = "m_2"
			}
			if err != nil {
				t.Errorf("%s: %v, want it taken", what, err)
				continue
			}
			if got := dlScan(r, provider.DeliveryChannel); got != c.scan || dlIDs(r) != texts {
				t.Errorf("%s: %s, %s, want %s, %s", what, got, dlIDs(r), c.scan, texts)
			}
			if n := len(dlReading(s, "over")); (looks > 0) == c.late || (c.scan == whole && n != 3) {
				t.Errorf("%s: looked over in %d scripts, pages %q", what, looks, dlReading(s, "over"))
			}
			if c.after > 0 && s.Turned != 1 {
				t.Errorf("%s: it never came to pass", what)
			}
		}
	}
}

// A second look that fails is not always a source read in part. When it cannot be told who is signed in, when that is another,
// or when reading is not allowed any more or there is nothing to read, nothing is handed on, nothing of the session either. A page that merely fails leaves its source not read whole.
func TestDuetDeliveryWhatEndsTheSecondLook(t *testing.T) {
	duettest.NeedNode(t)
	const page = "the page"
	for name, c := range map[string]struct {
		path   string
		status int
		want   string // "": the source is not read whole, and the rest is had
	}{
		"who it is cannot be asked": {"/api/account", 500, provider.CodeUpstreamError},
		"nobody is signed in":       {"/api/account", 401, provider.CodeAuthFailed},
		"someone else is":           {"", 0, provider.DeliveryLoginChanged},
		"its page wants a login":    {page, 401, provider.CodeAuthFailed},
		"its page is refused":       {page, 403, provider.DeliveryForbidden},
		"it is not there any more":  {page, 404, provider.DeliveryNotFound},
		"it has expired":            {page, 410, provider.DeliveryGone},
		"its page is limited":       {page, 429, ""},
		"its page fails":            {page, 500, ""},
	} {
		for source, path := range map[string]string{provider.DeliveryChannel: "/timeline"} {
			s := dlSite(duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/2", "+1\n"), At: dlAt})
			s.Channels["chan_side"][2].Body = dlCard(dlTask, "done", "https://claude.ai/code/cse_Abc")
			s.Sessions = map[string][]duettest.Event{"Abc": {duettest.Say("ev_1", dlAt, duettest.Fence("a.patch 2/2", "+2\n"))}}
			s.Before = func(step string, s *duettest.Site) {
				s.Fail, s.Login = nil, ""
				if step == "scan" && s.Modes[len(s.Modes)-1] == "over" {
					switch c.path {
					case "":
						s.Login = "acct_9"
					case page:
						s.Fail = map[string]int{path: c.status}
					default:
						s.Fail = map[string]int{c.path: c.status}
					}
				}
			}
			r, err := dlRead(s, provider.DeliveryQuery{})
			switch what := "the second look at the " + source + ", " + name; {
			case c.want != "" && (dlRefused(err) != c.want || len(r.Texts) != 0 || slices.Contains(s.Steps, "fetch")):
				t.Errorf("%s: %d texts, steps %v, %v, want %s", what, len(r.Texts), s.Steps, err, c.want)
			case c.want == "" && (err != nil || len(r.Texts) != 2 || dlScan(r, source) != "incomplete unconfirmed"):
				t.Errorf("%s: %d texts, %+v, %v, want the source not read whole", what, len(r.Texts), r.Scans, err)
			}
		}
	}
}

// The bytes stop on the way, after one message was read. A service that is busy or fails leaves that one, and says why the
// others are to be asked for again. Who is signed in not being known, someone else, or a source that is closed leaves
// nothing. A page of the list that is not there any more, while its first one is, is no closed source: a message that was
// on it is gone, and the others are had.
func TestDuetDeliveryTheBytesStopOnTheWay(t *testing.T) {
	duettest.NeedNode(t)
	const page = "the page"
	short, long := duettest.Fence("a.patch 1/2", "+1\n"), duettest.Fence("a.patch 2/2", duettest.Patch("long", 70000))
	for name, c := range map[string]struct {
		path   string
		status int
		want   string // the error; "": what was read stands
		why    string
	}{
		"who it is cannot be asked": {"/api/account", 500, provider.CodeUpstreamError, ""},
		"nobody is signed in":       {"/api/account", 401, provider.CodeAuthFailed, ""},
		"someone else is":           {"", 0, provider.DeliveryLoginChanged, ""},
		"it wants a login":          {page, 401, provider.CodeAuthFailed, ""},
		"it is refused":             {page, 403, provider.DeliveryForbidden, ""},
		"it is not there any more":  {page, 404, provider.DeliveryNotFound, ""},
		"it has expired":            {page, 410, provider.DeliveryGone, ""},
		"it is limited":             {page, 429, "", "rate_limited"},
		"it fails":                  {page, 500, "", "upstream"},
	} {
		for source, path := range map[string]string{provider.DeliveryChannel: "/timeline", provider.DeliveryTaskSession: "/events"} {
			s := dlSite()
			s.Channels["chan_side"][2].Body = dlCard(dlTask, "done", "https://claude.ai/code/cse_Abc")
			s.Sessions = map[string][]duettest.Event{"Abc": {}}
			if source == provider.DeliveryChannel {
				s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_1", Body: short, At: dlAt}, duettest.Row{ID: "m_2", Body: long, At: dlAt})
			} else {
				s.Sessions["Abc"] = []duettest.Event{duettest.Say("ev_1", dlAt, short), duettest.Say("ev_2", dlAt, long)}
			}
			fetched := 0
			s.Before = func(step string, s *duettest.Site) {
				if s.Fail, s.Login = nil, ""; step != "fetch" {
					return
				}
				if fetched++; fetched != 2 { // the first one brings the short message and the beginning of the long one
					return
				}
				switch c.path {
				case "":
					s.Login = "acct_9"
				case page:
					s.Fail = map[string]int{path: c.status}
				default:
					s.Fail = map[string]int{c.path: c.status}
				}
			}
			r, err := dlRead(s, provider.DeliveryQuery{})
			switch what := "the " + source + ", " + name; {
			case fetched != 2:
				t.Errorf("%s: %d scripts for the bytes, want the second to be the last", what, fetched)
			case c.want != "" && (dlRefused(err) != c.want || len(r.Texts) != 0):
				t.Errorf("%s: %d texts, %v, want %s and nothing", what, len(r.Texts), err, c.want)
			case c.want == "" && (err != nil || len(r.Texts) != 1 || string(r.Texts[0].Body) != short || r.Pending != 1 || r.PendingWhy != c.why || dlScan(r, source) != "incomplete "+c.why):
				t.Errorf("%s: %d texts, %d pending for %q, %+v, %v, want the first and the reason %s", what, len(r.Texts), r.Pending, r.PendingWhy, r.Scans, err, c.why)
			}
		}
	}
	// m_1 is on the second page, and its cursor goes; with the first page gone too, it is the channel.
	for name, c := range map[string]struct {
		fail map[string]int
		want string
	}{"a cursor that went": {map[string]int{"cursor=": 404}, ""}, "and the channel with it": {map[string]int{"/timeline": 404}, provider.DeliveryNotFound}} {
		s := dlSite(duettest.Row{ID: "m_1", Body: short, At: dlAt})
		for i := range 60 {
			s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: fmt.Sprintf("n_%d", i), Body: `{"kind":"activity"}`, At: dlAt})
		}
		s.Channels["chan_side"] = append(s.Channels["chan_side"], duettest.Row{ID: "m_2", Body: duettest.Fence("a.patch 2/2", "+22\n"), At: dlAt})
		s.Before = func(step string, s *duettest.Site) {
			if step == "fetch" {
				s.Fail = c.fail
			}
		}
		r, err := dlRead(s, provider.DeliveryQuery{})
		if c.want == "" && (err != nil || dlIDs(r) != "m_2" || r.Pending != 0 || dlScan(r, provider.DeliveryChannel) != "incomplete changed") || c.want != "" && (dlRefused(err) != c.want || len(r.Texts) != 0) {
			t.Errorf("%s: %s, %d pending, %+v, %v, want %q", name, dlIDs(r), r.Pending, r.Scans, err, c.want)
		}
	}
}

// What is read again before an answer is let out: who is signed in, and one page of each place it came from. Someone
// else is said before anything of theirs, a session closed or changed is no leave to answer, and one that was read as
// empty may be so still.
func TestDuetDeliveryRecheck(t *testing.T) {
	duettest.NeedNode(t)
	from := provider.DeliveryOrigin{Channel: "chan_side", Session: "Abc"}
	side, main := dlChan, provider.SessionRef{ExternalID: "main"}
	for name, c := range map[string]struct {
		ref    provider.SessionRef
		change func(s *duettest.Site)
		from   func(o *provider.DeliveryOrigin)
		want   string
	}{
		"as it was":                         {side, nil, nil, ""},
		"someone else":                      {side, func(s *duettest.Site) { s.Login = "acct_9" }, nil, provider.DeliveryLoginChanged},
		"someone else, who does not see it": {side, func(s *duettest.Site) { s.Login, s.Fail = "acct_9", map[string]int{"/timeline": 403} }, nil, provider.DeliveryLoginChanged},
		"nobody":                            {side, func(s *duettest.Site) { s.Fail = map[string]int{"/api/account": 401} }, nil, provider.CodeAuthFailed},
		"the channel refused":               {side, func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 403} }, nil, provider.DeliveryForbidden},
		"the channel gone":                  {side, func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 404} }, nil, provider.DeliveryNotFound},
		"the channel limited":               {side, func(s *duettest.Site) { s.Fail = map[string]int{"/timeline": 429} }, nil, provider.CodeRateLimited},
		"the channel empty":                 {side, func(s *duettest.Site) { s.Channels["chan_side"] = []duettest.Row{} }, nil, provider.CodeUpstreamError},
		"the session refused":               {side, func(s *duettest.Site) { s.Fail = map[string]int{"/events": 403} }, nil, provider.DeliverySessionClosed},
		"the session gone":                  {side, func(s *duettest.Site) { delete(s.Sessions, "Abc") }, nil, provider.DeliverySessionClosed},
		"the session fails":                 {side, func(s *duettest.Site) { s.Fail = map[string]int{"/events": 500} }, nil, provider.DeliverySessionUnsure},
		"the session empty now":             {side, func(s *duettest.Site) { s.Sessions["Abc"] = []duettest.Event{} }, nil, provider.DeliverySessionUnsure},
		"the session empty then and now":    {side, func(s *duettest.Site) { s.Sessions["Abc"] = []duettest.Event{} }, func(o *provider.DeliveryOrigin) { o.Empty = true }, ""},
		"no session read":                   {side, func(s *duettest.Site) { s.Fail = map[string]int{"/events": 403} }, func(o *provider.DeliveryOrigin) { o.Session = "" }, ""},
		"another channel than the chat's":   {side, nil, func(o *provider.DeliveryOrigin) { o.Channel = "chan_other" }, provider.CodeNotFound},
		"no channel":                        {side, nil, func(o *provider.DeliveryOrigin) { o.Channel = "" }, provider.CodeNotFound},
		"no login":                          {side, nil, func(o *provider.DeliveryOrigin) { o.Login = "" }, provider.CodeNotFound},
		"the main chat leads elsewhere now": {main, func(s *duettest.Site) { s.Main = "chan_new" }, nil, ""},
	} {
		s := dlSite()
		s.Sessions = map[string][]duettest.Event{"Abc": {duettest.Say("ev_1", dlAt, "+1")}}
		o := from
		o.Login = duettest.Sum("acct_1")[:32]
		if c.from != nil {
			c.from(&o)
		}
		if c.change != nil {
			c.change(s)
		}
		err := browser.New(browser.SiteClaudeDuet, s).RecheckDelivery(context.Background(), dlCred, c.ref, o)
		if (c.want == "") != (err == nil) || (err != nil && dlRefused(err) != c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// Whether the read is still allowed is asked before every script, and the first no ends it with nothing.
func TestDuetDeliveryStopsWhenNotAllowed(t *testing.T) {
	duettest.NeedNode(t)
	site := func() *duettest.Site {
		s := dlSite(duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/2", duettest.Patch("a", 70000)), At: dlAt})
		s.Channels["chan_side"][2].Body = dlCard(dlTask, "done", "https://claude.ai/code/cse_Abc")
		s.Sessions = map[string][]duettest.Event{"Abc": {duettest.Say("ev_1", dlAt, duettest.Fence("a.patch 2/2", "+2\n"))}}
		return s
	}
	all := site()
	asked := 0
	if _, err := dlRead(all, provider.DeliveryQuery{Allowed: func() error { asked++; return nil }}); err != nil || asked != all.Runs || asked < 7 {
		t.Fatalf("asked %d times for %d scripts: %v", asked, all.Runs, err)
	}
	no := errors.New("taken back")
	for n := range all.Runs {
		s, asked := site(), 0
		r, err := dlRead(s, provider.DeliveryQuery{Allowed: func() error {
			if asked++; asked > n {
				return no
			}
			return nil
		}})
		if !errors.Is(err, no) || s.Runs != n || len(r.Texts) != 0 {
			t.Errorf("taken back after %d scripts (%s): %d ran, %d texts, %v", n, all.Steps[n], s.Runs, len(r.Texts), err)
		}
	}
}

// What the bounds leave out is said: too many messages or bytes of a source, and no time left for the rest of them.
func TestDuetDeliverySaysWhatTheBoundsLeftOut(t *testing.T) {
	duettest.NeedNode(t)
	var rows []duettest.Row
	for i := range 4 {
		rows = append(rows, duettest.Row{ID: fmt.Sprintf("m_%d", i), Body: duettest.Fence("a.patch 1/9", strings.Repeat("+", 3<<20+i)), At: dlAt})
	}
	s := dlSite(rows...)
	s.Before = func(step string, _ *duettest.Site) {
		if step == "fetch" {
			browser.SetDeliveryBounds(0, time.Minute, 20000) // one script, and the time is up
		}
	}
	defer browser.SetDeliveryBounds(time.Minute, time.Minute, 20000)()
	r, err := dlRead(s, provider.DeliveryQuery{})
	if err != nil || len(r.Texts) != 0 || r.Pending != 2 || r.PendingWhy != "time" || dlScan(r, provider.DeliveryChannel) != "incomplete limit time" {
		t.Errorf("%d texts, %d pending for %q, %+v %v", len(r.Texts), r.Pending, r.PendingWhy, r.Scans, err)
	}
}

// The browser stops answering after a message was read: that one stands, and the others are told as not read. When
// nothing was read yet, or the caller went away, it is an error.
func TestDuetDeliveryWhenTheBrowserStops(t *testing.T) {
	duettest.NeedNode(t)
	for stop, want := range map[int]int{1: 0, 2: 1} {
		ctx, cancel := context.WithCancel(context.Background())
		for _, gone := range []bool{false, true} {
			s, fetched := dlSite(duettest.Row{ID: "m_1", Body: duettest.Fence("a.patch 1/2", "+1\n"), At: dlAt},
				duettest.Row{ID: "m_2", Body: duettest.Fence("a.patch 2/2", duettest.Patch("long", 70000)), At: dlAt}), 0
			s.Before = func(step string, s *duettest.Site) {
				if step == "fetch" {
					if fetched++; fetched == stop {
						s.Cursors = map[string]any{"chan_side|": func() {}} // it cannot be run
						if gone {
							cancel()
						}
					}
				}
			}
			r, err := browser.New(browser.SiteClaudeDuet, s).ReadDelivery(ctx, dlCred, dlChan, provider.DeliveryQuery{TaskID: dlTask, DispatchID: "m_ask"})
			if ok := want > 0 && !gone; ok != (err == nil) || ok && (len(r.Texts) != want || r.Pending != 1 || r.PendingWhy != "browser" || dlScan(r, provider.DeliveryChannel) != "incomplete browser") || !ok && len(r.Texts) != 0 {
				t.Errorf("stopped at script %d, gone %v: %d texts, %d pending for %q, %v", stop, gone, len(r.Texts), r.Pending, r.PendingWhy, err)
			}
		}
		cancel()
	}
}

// A later page that is refused is no page that failed: reading is not allowed any more, in whichever reading it comes.
func TestDuetDeliveryALaterPageIsRefused(t *testing.T) {
	duettest.NeedNode(t)
	work := func(tag string) (out []duettest.Row) {
		for i := range 60 {
			out = append(out, duettest.Row{ID: fmt.Sprintf("%s_%d", tag, i), Body: `{"kind":"activity"}`, At: dlAt})
		}
		return out
	}
	for _, mode := range []string{"down", "back", "again", "over"} {
		for status, want := range map[int]string{403: provider.DeliveryForbidden, 401: provider.CodeAuthFailed} {
			s := dlSite(work("n")...)
			s.Channels["chan_side"] = append(work("o"), s.Channels["chan_side"]...)
			s.Before = func(_ string, s *duettest.Site) {
				if s.Fail = nil; s.Modes[len(s.Modes)-1] == mode {
					s.Fail = map[string]int{"cursor=": status}
				}
			}
			if r, err := dlRead(s, provider.DeliveryQuery{}); dlRefused(err) != want || len(r.Texts) != 0 || !slices.Contains(s.Modes, mode) {
				t.Errorf("%d on a later page of %q: %v, modes %q", status, mode, err, s.Modes)
			}
		}
	}
}

// A task dispatched before this one that is still at work may have posted what came since: that is said of every message
// since the dispatch. Of one that had ended it is not.
func TestDuetDeliveryAnEarlierTaskStillRunning(t *testing.T) {
	duettest.NeedNode(t)
	const other = "task_00Before"
	say := func(id, body string) duettest.Row { return duettest.Row{ID: id, Body: body, At: dlAt} }
	ask := func(id string) duettest.Row { return duettest.Row{ID: id, Body: "请做", At: dlAt, User: "acct_1"} }
	piece := duettest.Fence("a.patch 1/1", "+x\n")
	for name, c := range map[string]struct {
		before, after []duettest.Row // after the earlier dispatch, and after this one's receipt
		want          string         // the messages that may be another task's
	}{
		"it runs":                     {[]duettest.Row{say("o_1", dlCard(other, "running", ""))}, nil, "m_1,m_2"},
		"it runs, and says so again":  {[]duettest.Row{say("o_1", dlCard(other, "queued", "")), say("o_2", dlCard(other, "in_progress", ""))}, nil, "m_1,m_2"},
		"it gives no status":          {[]duettest.Row{say("o_1", dlCard(other, "", ""))}, nil, "m_1,m_2"},
		"it had ended":                {[]duettest.Row{say("o_1", dlCard(other, "running", "")), say("o_2", dlCard(other, "done", ""))}, nil, ""},
		"it ends after this dispatch": {[]duettest.Row{say("o_1", dlCard(other, "done", ""))}, []duettest.Row{say("o_2", dlCard(other, "done", ""))}, "m_1,m_2"},
		"it is first heard of since":  {nil, []duettest.Row{say("o_1", dlCard(other, "done", ""))}, "m_1,m_2"},
		"there is none":               {nil, nil, ""},
	} {
		rows := slices.Concat([]duettest.Row{ask("m_before")}, c.before, []duettest.Row{ask("m_ask"), say("m_card", dlCard(dlTask, "done", "")), say("m_1", piece)},
			c.after, []duettest.Row{say("m_2", piece)})
		r, err := dlRead(&duettest.Site{Channels: map[string][]duettest.Row{"chan_side": rows}}, provider.DeliveryQuery{})
		var marked []string
		for _, x := range r.Texts {
			if x.Shared {
				marked = append(marked, x.MessageID)
			}
		}
		slices.Sort(marked)
		if got := strings.Join(marked, ","); err != nil || dlIDs(r) != "m_1,m_2" || got != c.want {
			t.Errorf("%s: %q of %s may be another task's, want %q: %v", name, got, dlIDs(r), c.want, err)
		}
	}
}

// Wherever a script hangs, the read ends by its deadline, and the script was not given longer than that. Before the task
// is proven that is a refusal; after it, what was read stands and the rest is told as not read.
func TestDuetDeliveryEndsByItsDeadline(t *testing.T) {
	duettest.NeedNode(t)
	const within = 10 * time.Second
	short, long := duettest.Fence("a.patch 1/2", "+1\n"), duettest.Fence("a.patch 2/2", duettest.Patch("long", 70000))
	for name, c := range map[string]struct {
		step, mode string
		nth        int // of the scripts of that step and mode
		refused    string
		texts      string
		pending    int
		channel    string
		session    string
	}{
		"going down":         {"scan", "down", 1, provider.DeliveryScanLimit, "", 0, "", ""},
		"the tasks list":     {"task", "", 1, provider.DeliveryUnconfirmed, "", 0, "", ""},
		"going back":         {"scan", "back", 1, provider.DeliveryUnconfirmed, "", 0, "", ""},
		"the second reading": {"scan", "again", 1, provider.DeliveryUnconfirmed, "", 0, "", ""},
		"the session":        {"events", "", 1, "", "", 2, "incomplete unconfirmed time", "unavailable time"},
		"the last look":      {"scan", "over", 1, "", "", 3, "incomplete unconfirmed time", "incomplete time"},
		"the first bytes":    {"fetch", "", 1, "", "", 3, "incomplete time", "incomplete time"},
		"the bytes after it": {"fetch", "", 2, "", "ev_1#0,m_1", 1, "incomplete time", "complete"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var old []duettest.Row
			for i := range 60 {
				old = append(old, duettest.Row{ID: fmt.Sprintf("o_%d", i), Body: `{"kind":"activity"}`, At: dlAt})
			}
			s := dlSite(duettest.Row{ID: "m_1", Body: short, At: dlAt}, duettest.Row{ID: "m_2", Body: long, At: dlAt})
			s.Channels["chan_side"][2].Body = dlCard(dlTask, "done", "https://claude.ai/code/cse_Abc")
			s.Channels["chan_side"] = append(old, s.Channels["chan_side"]...)
			s.Sessions = map[string][]duettest.Event{"Abc": {duettest.Say("ev_1", dlAt, duettest.Fence("b.patch", "+1\n"))}}
			start, met := time.Now(), 0
			var at time.Duration
			s.Slow = func(step string) time.Duration {
				if step != c.step || s.Modes[len(s.Modes)-1] != c.mode {
					return 0
				}
				if met++; met != c.nth {
					return 0
				}
				at = time.Since(start)
				return time.Hour
			}
			ctx, cancel := context.WithDeadline(context.Background(), start.Add(within))
			defer cancel()
			a := browser.New(browser.SiteClaudeDuet, s)
			r, err := a.ReadDelivery(ctx, dlCred, dlChan, provider.DeliveryQuery{TaskID: dlTask, DispatchID: "m_ask"})
			if h := a.HealthSnapshot(dlCred); h.TimeoutStreak != 0 {
				t.Errorf("the tab is blamed for the time we gave it: %+v", h)
			}
			if took := time.Since(start); took > within || met != c.nth {
				t.Fatalf("%v, met %d: %v; steps %q", took, met, err, s.Steps)
			}
			if given := s.Limits[len(s.Limits)-1]; given > within-at {
				t.Errorf("the last script was given %v with %v left", given, within-at)
			}
			if c.refused != "" {
				if dlRefused(err) != c.refused || len(r.Texts) != 0 {
					t.Errorf("%d texts, %v, want %s", len(r.Texts), err, c.refused)
				}
				return
			}
			if err != nil || dlIDs(r) != c.texts || r.Pending != c.pending || r.PendingWhy != "time" || dlScan(r, provider.DeliveryChannel) != c.channel || dlScan(r, provider.DeliveryTaskSession) != c.session {
				t.Errorf("%q, %d pending for %q, %+v, %v", dlIDs(r), r.Pending, r.PendingWhy, r.Scans, err)
			}
		})
	}
}

// dlWedged is a browser that gives no result, and takes a while for it.
type dlWedged struct {
	takes time.Duration
	given []time.Duration
}

func (d *dlWedged) Name() string                                        { return "wedged" }
func (d *dlWedged) Machines(context.Context) ([]browser.Machine, error) { return nil, nil }
func (d *dlWedged) Run(_ context.Context, req browser.RunRequest) (browser.RunResult, error) {
	d.given = append(d.given, time.Duration(req.TimeoutMS)*time.Millisecond)
	time.Sleep(d.takes)
	return browser.RunResult{}, errors.New("ego-browser 没有给出结果")
}

// A script without a result is run once more by itself, with what time is left and not its whole time again, and not at
// all when none is. That the last check was not done for that is said as such.
func TestDuetDeliveryTheSecondTryHasWhatIsLeft(t *testing.T) {
	from := provider.DeliveryOrigin{Login: "x", Channel: "chan_side"}
	for _, c := range []struct {
		takes, within time.Duration
		runs          int
		want          string
	}{{500 * time.Millisecond, 20 * time.Second, 2, provider.CodeUpstreamError}, {2 * time.Second, 5 * time.Second, 2, provider.DeliveryNoRecheck}, {2 * time.Second, 3 * time.Second, 1, provider.DeliveryNoRecheck}, {0, time.Second, 0, provider.DeliveryNoRecheck}} {
		d := &dlWedged{takes: c.takes}
		a := browser.New(browser.SiteClaudeDuet, d)
		a.SetTabRecycle(browser.TabRecycle{}) // with every tab closed after its read there is no second try
		ctx, cancel := context.WithTimeout(context.Background(), c.within)
		err := a.RecheckDelivery(ctx, dlCred, dlChan, from)
		cancel()
		if dlRefused(err) != c.want || len(d.given) != c.runs {
			t.Errorf("%v of %v: given %v, %v, want %d runs and %s", c.takes, c.within, d.given, err, c.runs, c.want)
		}
		for i, given := range d.given {
			if left := c.within - time.Duration(i)*c.takes; given > left {
				t.Errorf("%v of %v: try %d was given %v with %v left", c.takes, c.within, i+1, given, left)
			}
		}
	}
}
