package browser

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

func TestGeminiTasksReadsThroughTheHubFormat(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		switch {
		case strings.Contains(req.Script, `"checkRunning":true`):
			return hubOutput(t, map[string]any{"messages": []map[string]any{
				{"id": "r_1:u", "at": 1795681464152, "owner": true, "text": "查一下今天旧金山的天气"},
				{"id": "rc_1", "at": 1795681464153, "owner": false, "text": "今天多云，最高 18°C。"},
				{"id": "r_2:u", "at": 1795681500000, "owner": true, "text": " "},
			}}), nil
		case strings.Contains(req.Script, "return { email"):
			return hubOutput(t, map[string]any{"email": "Ada@Example.com", "name": "Ada", "tasks": 0}), nil
		case strings.Contains(req.Script, "return { main"):
			return hubOutput(t, map[string]any{"main": "c0ffee", "chats": []map[string]any{
				{"id": "c0ffee", "title": "kept", "at": 1795681000000},
				{"id": "aa11", "title": "", "at": 1795681100000},
			}, "tasks": []map[string]any{
				{"id": "8857", "title": "旧金山实时天气查询", "at": 1795681477385, "status": "ready"},
				{"id": "9001", "title": "", "at": 1795681400000, "status": "running"},
				{"id": "8857", "title": "dup", "at": 1, "status": "waiting"},
			}}), nil
		}
		return RunResult{}, errors.New("unexpected script")
	}}
	a := New(SiteGeminiTasks, fd)

	acct, err := a.Verify(ctx, cred)
	if err != nil || acct.ExternalAccountID != "gemini:ada@example.com" || acct.Alias != "Ada" {
		t.Fatalf("Verify = %+v, %v", acct, err)
	}
	if !strings.Contains(fd.gotReqs[0].Script, `startsWith("/sorry")`) {
		t.Fatalf("verify script does not tell Google's unusual-traffic page from signed out")
	}
	if !strings.Contains(fd.gotReqs[0].Script, openJS("https://gemini.google.com/app", `^https://gemini\.google\.com/(?!u/[1-9]\d*(?:[/?#]|$))`)) {
		t.Fatalf("a read moves a page already on Gemini (it would pull a waiting send's task away)")
	}
	if !strings.Contains(fd.gotReqs[0].Script, `"MaZiqc"`) || !strings.Contains(fd.gotReqs[0].Script, "https://gemini.google.com/app") {
		t.Fatalf("verify script does not read the tasks on gemini.google.com")
	}
	ss, err := a.ListSessions(ctx, cred)
	if err != nil || len(ss) != 4 {
		t.Fatalf("ListSessions = %+v, %v", ss, err)
	}
	// The main chat (its kept conversation not listed again as a side chat), the other conversations as its side
	// chats, then the tasks.
	if m := ss[0]; m.ExternalID != "main" || m.Kind != protocol.KindMain || !m.CanSend || m.Ref["url"] != "https://gemini.google.com/app/c0ffee" || m.LastActivityMs != 1795681000000 {
		t.Fatalf("main = %+v", m)
	}
	if s := ss[1]; s.ExternalID != "aa11" || s.Kind != protocol.KindSide || s.ParentExternalID != "main" || s.Title != "Gemini 对话" || !s.CanSend {
		t.Fatalf("side = %+v", s)
	}
	ss = ss[2:]
	if s := ss[0]; s.ExternalID != "8857" || s.Title != "旧金山实时天气查询" || s.Kind != protocol.KindTask || !s.CanSend ||
		s.Ref["url"] != "https://gemini.google.com/app/8857" || s.Ref["status"] != "ready" || s.LastActivityMs != 1795681477385 {
		t.Fatalf("session = %+v", s)
	}
	if ss[1].Title != "Gemini 任务" || ss[1].Ref["status"] != "running" {
		t.Fatalf("untitled running task = %+v", ss[1])
	}
	pg, err := a.ListMessages(ctx, cred, ss[0].SessionRef(), provider.ListOptions{Limit: 100})
	if err != nil || len(pg.Messages) != 2 {
		t.Fatalf("ListMessages = %+v, %v", pg, err)
	}
	if m := pg.Messages[0]; m.Role != protocol.RoleUser || m.ExternalID != "r_1:u" || m.CreateTimeMs != 1795681464152 || m.Position != m.CreateTimeMs {
		t.Fatalf("first = %+v", m)
	}
	if m := pg.Messages[1]; m.Role != protocol.RoleAssistant || m.ExternalID != "rc_1" || m.Blocks[0].Text != "今天多云，最高 18°C。" {
		t.Fatalf("second = %+v", m)
	}
	last := fd.gotReqs[len(fd.gotReqs)-1].Script
	if !strings.Contains(last, `"hNvQHb"`) || !strings.Contains(last, `"task":"8857"`) || !strings.Contains(last, `"turns":20`) {
		t.Fatalf("messages script args: %s", last[len(last)-200:])
	}
}

func TestGeminiTasksVerifyRefusesSignedOut(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	for _, tc := range []struct {
		value any
		code  string
	}{
		{map[string]any{"error": "auth"}, provider.CodeAuthFailed},
		{map[string]any{"email": ""}, provider.CodeAuthFailed},
		{map[string]any{"error": "http 429"}, provider.CodeRateLimited},
		{map[string]any{"error": "human check"}, provider.CodeHumanCheck},
	} {
		a := New(SiteGeminiTasks, &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.value), nil }})
		if _, err := a.Verify(ctx, cred); provider.CodeOf(err) != tc.code {
			t.Errorf("%v: %v, want %s", tc.value, err, tc.code)
		}
	}
	a := New(SiteGeminiTasks, &fakeDriver{answer: func(RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"error": "no task"}), nil
	}})
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "gone"}, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Errorf("a gone task: %v", err)
	}
}

func TestGeminiTasksSend(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1"})
	ref := provider.SessionRef{ExternalID: "8857"}
	for _, tc := range []struct {
		value  any
		status provider.SendStatus
		id     string
		code   string
	}{
		{map[string]any{"sent": true, "clicked": true}, provider.Sent, "", ""},
		{map[string]any{"sent": false, "clicked": true}, provider.Unconfirmed, "", ""},
		{map[string]any{"error": "auth"}, "", "", provider.CodeAuthFailed},
		// A rate limit, or Google's human check, before anything was typed: refused, nothing went out.
		{map[string]any{"error": "human check"}, "", "", provider.CodeHumanCheck},
		{map[string]any{"error": "http 429"}, "", "", provider.CodeRateLimited},
		// Still in the composer after the wait: it did not go, so it is refused and can be sent again.
		{map[string]any{"error": "not sent", "clicked": true}, "", "", provider.CodeUpstreamError},
		{map[string]any{"error": "no task"}, "", "", provider.CodeNotFound},
	} {
		fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return hubOutput(t, tc.value), nil }}
		res, err := New(SiteGeminiTasks, fd).Send(ctx, cred, ref, provider.Outgoing{Text: `hi "there"`}, provider.SendContext{})
		if tc.code != "" {
			if provider.CodeOf(err) != tc.code {
				t.Errorf("%v: %v", tc.value, err)
			}
			continue
		}
		if err != nil || res.Status != tc.status || res.ExternalID != tc.id {
			t.Errorf("%v: %+v, %v", tc.value, res, err)
		}
		if sc := fd.gotReqs[0].Script; !strings.Contains(sc, `"id":"8857"`) || !strings.Contains(sc, `"text":"hi \"there\""`) ||
			!strings.Contains(sc, `document.execCommand("delete")`) || !strings.Contains(sc, `if (!ready)`) {
			t.Errorf("script does not clear the draft and type the text into the task")
		}
	}
	fd := &fakeDriver{answer: func(RunRequest) (RunResult, error) { return RunResult{Error: "timeout"}, nil }}
	if res, err := New(SiteGeminiTasks, fd).Send(ctx, cred, ref, provider.Outgoing{Text: "x"}, provider.SendContext{}); err != nil || res.Status != provider.Unconfirmed {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestGeminiTasksRunsInItsOwnSlot(t *testing.T) {
	d := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) {
		return RunResult{Backend: "ego", Output: `{"value":{"tasks":[{"id":"g1234","title":"Trip plan","status":"ready"}]}}`}, nil
	}}
	ss, err := New(SiteGeminiTasks, d).ListSessions(context.Background(), EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"}))
	if err != nil || len(ss) != 2 || ss[0].ExternalID != "main" || ss[1].ExternalID != "g1234" || d.gotReqs[0].Slot != "pac-gemini" {
		t.Fatalf("ListSessions = %+v, %v (slot %q)", ss, err, d.gotReqs[0].Slot)
	}
}

// geminiPartArgs is the part ({id, offset, tail}) a continuation script asks for.
var geminiPartArgs = regexp.MustCompile(`"part":\{"id":"([^"]*)","offset":(\d+)(?:,"tail":("(?:[^"\\]|\\.)*"))?\}`)

// geminiPartAnswer is what __fitPart answers for part args m (geminiPartArgs) of message full (BMP text, so runes
// are UTF-16 units) read in slices of step: a mismatch when full does not have the asked tail right before offset.
func geminiPartAnswer(t *testing.T, m []string, full []rune, step int) RunResult {
	off, _ := strconv.Atoi(m[2])
	tail := ""
	if m[3] != "" {
		if err := json.Unmarshal([]byte(m[3]), &tail); err != nil {
			t.Fatalf("tail %s: %v", m[3], err)
		}
	}
	tr := []rune(tail)
	if off > len(full) || (tail != "" && (off < len(tr) || string(full[off-len(tr):off]) != tail)) {
		return hubOutput(t, map[string]any{"part": map[string]any{"id": m[1], "mismatch": true}})
	}
	end := min(off+step, len(full))
	return hubOutput(t, map[string]any{"part": map[string]any{"id": m[1], "offset": off, "text": string(full[off:end]),
		"total_chars": len(full), "done": end >= len(full)}})
}

// geminiPartDriver answers a messages page with page and each continuation part of the message full (BMP text, so
// runes are UTF-16 units) in slices of step; fail makes every part fail.
func geminiPartDriver(t *testing.T, page map[string]any, id string, full []rune, step int, fail bool) *fakeDriver {
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		switch {
		case strings.Contains(req.Script, `"checkRunning":true`):
			return hubOutput(t, page), nil
		case strings.Contains(req.Script, `"part":`):
			if fail {
				return RunResult{}, errors.New("tab closed")
			}
			m := geminiPartArgs.FindStringSubmatch(req.Script)
			if m == nil || m[1] != id {
				return hubOutput(t, map[string]any{"part": nil}), nil
			}
			return geminiPartAnswer(t, m, full, step), nil
		}
		return RunResult{}, errors.New("unexpected script")
	}}
}

func TestGeminiTasksListMessagesCompletesTruncatedAnswer(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	full := []rune(strings.Repeat("长文", 7000))
	fd := geminiPartDriver(t, map[string]any{"messages": []map[string]any{
		{"id": "r_1:u", "at": 1000, "owner": true, "text": "写一份报告"},
		{"id": "rc_1", "at": 1001, "owner": false, "text": string(full[:10000]), "truncated": true, "full_chars": len(full)},
	}}, "rc_1", full, 1000, false)
	pg, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40})
	if err != nil || len(pg.Messages) != 2 {
		t.Fatalf("ListMessages = %+v, %v", pg, err)
	}
	b := pg.Messages[1].Blocks[0]
	if b.Text != string(full) || b.Truncated || b.FullChars != 0 {
		t.Fatalf("answer not completed: len=%d truncated=%v full_chars=%d", len([]rune(b.Text)), b.Truncated, b.FullChars)
	}
	if n := len(fd.gotReqs); n != 1+4 || n > 1+geminiMaxPartRuns {
		t.Fatalf("%d runs", n)
	}
	if !strings.Contains(fd.gotReqs[0].Script, `"budget":48000`) {
		t.Fatalf("the page is not read within geminiReadBudget")
	}
	if !strings.Contains(fd.gotReqs[1].Script, `"budget":40000`) || !strings.Contains(fd.gotReqs[1].Script, `"checkRunning":false`) ||
		!strings.Contains(fd.gotReqs[1].Script, `"part":{"id":"rc_1","offset":10000,"tail":"`+string(full[10000-fitTailUnits:10000])+`"}`) {
		t.Fatalf("part script args wrong")
	}

	// Parts too small to finish within geminiMaxPartRuns: the rest stays flagged for a later sync.
	fd = geminiPartDriver(t, map[string]any{"messages": []map[string]any{
		{"id": "rc_1", "at": 1001, "owner": false, "text": string(full[:10000]), "truncated": true, "full_chars": len(full)},
	}}, "rc_1", full, 100, false)
	pg, err = New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40})
	if err != nil || len(pg.Messages) != 1 {
		t.Fatalf("ListMessages = %+v, %v", pg, err)
	}
	b = pg.Messages[0].Blocks[0]
	if len(fd.gotReqs) != 1+geminiMaxPartRuns || b.Text != string(full[:10000+100*geminiMaxPartRuns]) || !b.Truncated || b.FullChars != len(full) {
		t.Fatalf("runs=%d len=%d truncated=%v full_chars=%d", len(fd.gotReqs), len([]rune(b.Text)), b.Truncated, b.FullChars)
	}
}

func TestGeminiTasksListMessagesKeepsPartialWhenPartFails(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	full := []rune(strings.Repeat("长文", 7000))
	fd := geminiPartDriver(t, map[string]any{"messages": []map[string]any{
		{"id": "rc_1", "at": 1001, "owner": false, "text": string(full[:10000]), "truncated": true, "full_chars": len(full)},
	}}, "rc_1", full, 1000, true)
	pg, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40})
	if err != nil || len(pg.Messages) != 1 {
		t.Fatalf("ListMessages = %+v, %v", pg, err)
	}
	if b := pg.Messages[0].Blocks[0]; b.Text != string(full[:10000]) || !b.Truncated || b.FullChars != len(full) {
		t.Fatalf("len=%d truncated=%v full_chars=%d", len([]rune(b.Text)), b.Truncated, b.FullChars)
	}
	if len(fd.gotReqs) != 2 {
		t.Fatalf("%d runs", len(fd.gotReqs))
	}
}

func TestGeminiTasksListMessagesFetchesOmittedAnswer(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	full := []rune(strings.Repeat("旧答", 15000))
	fd := geminiPartDriver(t, map[string]any{
		"messages": []map[string]any{
			{"id": "r_2:u", "at": 2000, "owner": true, "text": "继续"},
			{"id": "rc_2", "at": 2001, "owner": false, "text": "好的"},
		},
		"omitted": []map[string]any{
			{"id": "rc_1", "chars": len(full), "at": 1001, "owner": false},
			{"id": "r_1:u", "chars": 0, "at": 1000, "owner": true},
		},
	}, "rc_1", full, 20000, false)
	pg, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range pg.Messages {
		ids = append(ids, m.ExternalID)
	}
	// rc_1 is read in two parts; r_1:u is empty (chars 0), so not asked for.
	if strings.Join(ids, ",") != "rc_1,r_2:u,rc_2" {
		t.Fatalf("ids = %v", ids)
	}
	if m := pg.Messages[0]; m.Role != protocol.RoleAssistant || m.CreateTimeMs != 1001 || m.Position != 1001 || m.Blocks[0].Text != string(full) || m.Blocks[0].Truncated {
		t.Fatalf("omitted answer = role %q at %d len %d truncated %v", m.Role, m.CreateTimeMs, len([]rune(m.Blocks[0].Text)), m.Blocks[0].Truncated)
	}
	if !strings.Contains(fd.gotReqs[1].Script, `"part":{"id":"rc_1","offset":0}`) {
		t.Fatalf("no part run for the omitted answer")
	}
	if len(fd.gotReqs) != 1+2 {
		t.Fatalf("%d runs", len(fd.gotReqs))
	}
}

// geminiPartsDriver is geminiPartDriver for several messages, by id, each read in slices of step.
func geminiPartsDriver(t *testing.T, page map[string]any, full map[string][]rune, step int) *fakeDriver {
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		switch {
		case strings.Contains(req.Script, `"checkRunning":true`):
			return hubOutput(t, page), nil
		case strings.Contains(req.Script, `"part":`):
			m := geminiPartArgs.FindStringSubmatch(req.Script)
			text, ok := full[m[1]]
			if !ok {
				return hubOutput(t, map[string]any{"part": nil}), nil
			}
			return geminiPartAnswer(t, m, text, step), nil
		}
		return RunResult{}, errors.New("unexpected script")
	}}
}

// geminiPartRuns are the parts ("id@offset") the driver's continuation scripts asked for, in order.
func geminiPartRuns(fd *fakeDriver) []string {
	var out []string
	for _, r := range fd.gotReqs {
		if m := geminiPartArgs.FindStringSubmatch(r.Script); m != nil {
			out = append(out, m[1]+"@"+m[2])
		}
	}
	return out
}

func TestGeminiTasksListMessagesSkipsWhatIsKeptInFull(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	long, old := []rune(strings.Repeat("长文", 7000)), []rune(strings.Repeat("旧答", 3000))
	page := map[string]any{
		"messages": []map[string]any{
			{"id": "rc_2", "at": 2001, "owner": false, "text": string(long[:10000]), "truncated": true, "full_chars": len(long)},
		},
		"omitted": []map[string]any{{"id": "rc_1", "chars": len(old), "at": 1001, "owner": false}},
	}
	full := map[string][]rune{"rc_2": long, "rc_1": old}
	fd := geminiPartsDriver(t, page, full, 100000)
	a := New(SiteGeminiTasks, fd)
	pg, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40})
	if err != nil || len(pg.Messages) != 2 || len(fd.gotReqs) != 1+2 {
		t.Fatalf("first read = %d messages, %d runs, %v", len(pg.Messages), len(fd.gotReqs), err)
	}

	// The second sync knows both are kept in full: no part run, and the page's cut answer stays flagged truncated so
	// the store keeps its full copy.
	fd.gotReqs = nil
	pg, err = a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"},
		provider.ListOptions{Limit: 40, Known: map[string]int{"rc_2": len(long), "rc_1": len(old)}})
	if err != nil || len(fd.gotReqs) != 1 {
		t.Fatalf("second read: %d runs (%v), %v", len(fd.gotReqs), geminiPartRuns(fd), err)
	}
	if len(pg.Messages) != 1 || pg.Messages[0].ExternalID != "rc_2" {
		t.Fatalf("second read = %+v", pg.Messages)
	}
	if b := pg.Messages[0].Blocks[0]; b.Text != string(long[:10000]) || !b.Truncated || b.FullChars != len(long) {
		t.Fatalf("len=%d truncated=%v full_chars=%d", len([]rune(b.Text)), b.Truncated, b.FullChars)
	}

	// A message kept shorter than the page says it is now is read again.
	fd.gotReqs = nil
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"},
		provider.ListOptions{Limit: 40, Known: map[string]int{"rc_2": len(long), "rc_1": len(old) - 1}}); err != nil {
		t.Fatal(err)
	}
	if runs := geminiPartRuns(fd); strings.Join(runs, ",") != "rc_1@0" {
		t.Fatalf("runs = %v", runs)
	}
}

func TestGeminiTasksListMessagesReachesOmittedPastOneSyncsRuns(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	const n = geminiMaxPartRuns + 3
	var omitted []map[string]any
	full := map[string][]rune{}
	for i := n; i >= 1; i-- { // newest first
		id := "rc_" + strconv.Itoa(i)
		full[id] = []rune(strings.Repeat("答", 100+i))
		omitted = append(omitted, map[string]any{"id": id, "chars": 100 + i, "at": 1000 + i, "owner": false})
	}
	page := map[string]any{
		"messages": []map[string]any{{"id": "rc_new", "at": 9000, "owner": false, "text": "好的"}},
		"omitted":  omitted,
	}
	fd := geminiPartsDriver(t, page, full, 100000)
	a := New(SiteGeminiTasks, fd)
	known := map[string]int{}
	got := map[string]bool{}
	for sync := 0; sync < 2; sync++ {
		fd.gotReqs = nil
		pg, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40, Known: known})
		if err != nil || len(fd.gotReqs) > 1+geminiMaxPartRuns {
			t.Fatalf("sync %d: %d runs, %v", sync, len(fd.gotReqs), err)
		}
		for _, m := range pg.Messages {
			if b := m.Blocks[0]; !b.Truncated {
				got[m.ExternalID] = true
				known[m.ExternalID] = len16(b.Text)
			}
		}
		if sync == 0 && (got["rc_1"] || !got["rc_"+strconv.Itoa(n)]) {
			t.Fatalf("first sync read the oldest within its runs, or missed the newest: %v", geminiPartRuns(fd))
		}
	}
	for i := 1; i <= n; i++ {
		if !got["rc_"+strconv.Itoa(i)] {
			t.Fatalf("rc_%d never read in two syncs (last runs %v)", i, geminiPartRuns(fd))
		}
	}
	if runs := geminiPartRuns(fd); len(runs) != n-geminiMaxPartRuns {
		t.Fatalf("second sync read %v again", runs)
	}
}

func TestGeminiTasksListMessagesResumesFromStoredPartial(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	long, old := []rune(strings.Repeat("长文", 7000)), []rune(strings.Repeat("旧答", 3000))
	page := map[string]any{
		"messages": []map[string]any{
			{"id": "rc_2", "at": 2001, "owner": false, "text": string(long[:10000]), "truncated": true, "full_chars": len(long)},
		},
		"omitted": []map[string]any{{"id": "rc_1", "chars": len(old), "at": 1001, "owner": false}},
	}
	fd := geminiPartsDriver(t, page, map[string][]rune{"rc_2": long, "rc_1": old}, 100000)
	pg, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40,
		Partial: map[string]string{"rc_2": string(long[:12345]), "rc_1": string(old[:777])}})
	if err != nil || len(pg.Messages) != 2 {
		t.Fatalf("ListMessages = %d messages, %v", len(pg.Messages), err)
	}
	if runs := geminiPartRuns(fd); strings.Join(runs, ",") != "rc_2@12345,rc_1@777" {
		t.Fatalf("runs = %v", runs)
	}
	for _, m := range pg.Messages {
		want := map[string][]rune{"rc_2": long, "rc_1": old}[m.ExternalID]
		if b := m.Blocks[0]; b.Text != string(want) || b.Truncated {
			t.Fatalf("%s: len=%d truncated=%v", m.ExternalID, len([]rune(b.Text)), b.Truncated)
		}
	}

	// A stored partial that is not the page's beginning (the message changed) or no longer than its cut is not resumed.
	fd.gotReqs = nil
	if _, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40,
		Partial: map[string]string{"rc_2": "别的" + string(long[:12000]), "rc_1": ""}}); err != nil {
		t.Fatal(err)
	}
	if runs := geminiPartRuns(fd); strings.Join(runs, ",") != "rc_2@10000,rc_1@0" {
		t.Fatalf("runs = %v", runs)
	}
}

func TestGeminiTasksListMessagesDropsChangedStoredPartial(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	// The answer was regenerated after the store kept its beginning: it still begins with the page's cut, but the
	// stored text past the cut is not the live one.
	long := []rune(strings.Repeat("长文", 7000))
	stale := string(long[:10000]) + strings.Repeat("旧", 2345)
	page := map[string]any{"messages": []map[string]any{
		{"id": "rc_2", "at": 2001, "owner": false, "text": string(long[:10000]), "truncated": true, "full_chars": len(long)},
	}}
	fd := geminiPartsDriver(t, page, map[string][]rune{"rc_2": long}, 100000)
	pg, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"},
		provider.ListOptions{Limit: 40, Partial: map[string]string{"rc_2": stale}})
	if err != nil || len(pg.Messages) != 1 {
		t.Fatalf("ListMessages = %d messages, %v", len(pg.Messages), err)
	}
	// The stale partial is tried, refused, and the read starts over from the page's cut.
	if runs := geminiPartRuns(fd); strings.Join(runs, ",") != "rc_2@12345,rc_2@10000" {
		t.Fatalf("runs = %v", runs)
	}
	if b := pg.Messages[0].Blocks[0]; b.Text != string(long) || b.Truncated || strings.Contains(b.Text, "旧") {
		t.Fatalf("len=%d truncated=%v stitched=%v", len([]rune(b.Text)), b.Truncated, strings.Contains(b.Text, "旧"))
	}

	// An omitted message's stale partial starts over from the beginning; one that changed under the page's cut too
	// (between the page read and the part) is read from the start.
	old := []rune(strings.Repeat("新答", 3000))
	page = map[string]any{
		"messages": []map[string]any{
			{"id": "rc_2", "at": 2001, "owner": false, "text": string(long[:9998]) + "别的", "truncated": true, "full_chars": len(long)},
		},
		"omitted": []map[string]any{{"id": "rc_1", "chars": len(old), "at": 1001, "owner": false}},
	}
	fd = geminiPartsDriver(t, page, map[string][]rune{"rc_2": long, "rc_1": old}, 100000)
	pg, err = New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"},
		provider.ListOptions{Limit: 40, Partial: map[string]string{"rc_1": strings.Repeat("旧答", 300)}})
	if err != nil || len(pg.Messages) != 2 {
		t.Fatalf("ListMessages = %d messages, %v", len(pg.Messages), err)
	}
	if runs := geminiPartRuns(fd); strings.Join(runs, ",") != "rc_2@10000,rc_2@0,rc_1@600,rc_1@0" {
		t.Fatalf("runs = %v", runs)
	}
	for _, m := range pg.Messages {
		want := map[string][]rune{"rc_2": long, "rc_1": old}[m.ExternalID]
		if b := m.Blocks[0]; b.Text != string(want) || b.Truncated {
			t.Fatalf("%s: len=%d truncated=%v", m.ExternalID, len([]rune(b.Text)), b.Truncated)
		}
	}
}

func TestGeminiTasksListMessagesCompletesBlankBeginning(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	full := []rune(strings.Repeat(" ", 100) + strings.Repeat("长文", 500))
	page := map[string]any{"messages": []map[string]any{
		{"id": "rc_1", "at": 1001, "owner": false, "text": string(full[:50]), "truncated": true, "full_chars": len(full)},
		{"id": "rc_2", "at": 1002, "owner": false, "text": "   "},
	}}
	fd := geminiPartDriver(t, page, "rc_1", full, 100000, false)
	pg, err := New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40})
	if err != nil || len(pg.Messages) != 1 || pg.Messages[0].ExternalID != "rc_1" {
		t.Fatalf("ListMessages = %+v, %v", pg, err)
	}
	if b := pg.Messages[0].Blocks[0]; b.Text != string(full) || b.Truncated {
		t.Fatalf("len=%d truncated=%v", len([]rune(b.Text)), b.Truncated)
	}

	// Still blank after the parts fail: left out, as a blank message is.
	fd = geminiPartDriver(t, page, "rc_1", full, 100000, true)
	pg, err = New(SiteGeminiTasks, fd).ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 40})
	if err != nil || len(pg.Messages) != 0 || len(fd.gotReqs) != 2 {
		t.Fatalf("ListMessages = %+v, %d runs, %v", pg, len(fd.gotReqs), err)
	}
}

func TestOnlyGeminiTasksWantsStoredTexts(t *testing.T) {
	for _, site := range []Site{SiteMuse, SiteClaudeDuet, SiteDots} {
		if New(site, &fakeDriver{}).WantsStoredTexts() {
			t.Fatalf("%s wants stored texts", site.Provider)
		}
	}
	if !New(SiteGeminiTasks, &fakeDriver{}).WantsStoredTexts() {
		t.Fatal("Gemini Tasks does not want stored texts")
	}
}
