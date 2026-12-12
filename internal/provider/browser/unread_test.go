package browser

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// Every site whose service keeps an unread state reads it and can clear it; the generic DOM site cannot. Only Muse's
// reads open the session (and so clear its mark).
func TestSitesUnreadCapabilities(t *testing.T) {
	for _, c := range []struct {
		site        Site
		clears      bool
		readClears  bool
		reportsRead bool
	}{
		{SiteDots, true, false, true},
		{SiteClaudeDuet, true, false, true},
		{SiteGeminiTasks, true, false, true},
		{SiteMuse, true, true, true},
		{SiteClaudeWork, true, false, true},
		{SiteClaudeCode, true, false, true},
		{SiteClaudeChat, false, false, false},
		{SiteChatGPTCodex, false, false, false},
		{genericSite, false, false, false},
	} {
		a := New(c.site, &fakeDriver{name: "ego"})
		if provider.CanClearUnread(a) != c.clears || provider.ReadingClearsUnread(a) != c.readClears || provider.ReportsUnread(a) != c.reportsRead {
			t.Errorf("%s: clears %v readClears %v reports %v", c.site.Provider, provider.CanClearUnread(a),
				provider.ReadingClearsUnread(a), provider.ReportsUnread(a))
		}
	}
	// The generic site's ClearUnread does nothing and runs nothing.
	d := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { t.Fatal("ran a script"); return RunResult{}, nil }}
	if err := New(genericSite, d).ClearUnread(context.Background(), EncodeCredential(Credential{MachineID: "m", Backend: "ego"}),
		provider.SessionRef{ExternalID: "main"}); err != nil {
		t.Fatal(err)
	}
}

// A Dot is unread in ChatGPT while its room's newest item is after the room's read mark; the list reads both from
// the room preview, and a clear posts the room's read mark.
func TestDotsUnreadReadAndClear(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	d := siteDriver(t, map[string]any{
		"include_room_preview=true": map[string]any{"items": []map[string]any{
			{"id": "dot-a", "messaging_room_id": "room-a", "status": "active", "updated_at": "2026-12-04T17:59:47Z",
				"last_read_at": "2026-12-04T00:04:00.377000Z", "latest_at": "2026-12-04T17:59:47.859009Z"},
			{"id": "dot-b", "messaging_room_id": "room-b", "status": "active", "updated_at": "2026-12-04T17:59:47Z",
				"last_read_at": "2026-12-04T18:00:00Z", "latest_at": "2026-12-04T17:59:47.859009Z"},
			{"id": "dot-c", "messaging_room_id": "room-c", "status": "active", "updated_at": "2026-12-04T17:59:47Z"},
		}},
		`/read", { method: "POST"`: map[string]any{},
	})
	a := New(SiteDots, d)
	ss, err := a.ListSessions(ctx, cred)
	if err != nil || len(ss) != 3 {
		t.Fatalf("%+v %v", ss, err)
	}
	for i, want := range []struct {
		unread int
		known  bool
	}{{1, true}, {0, true}, {0, false}} {
		if ss[i].Unread != want.unread || ss[i].UnreadKnown != want.known {
			t.Errorf("%s: %d %v", ss[i].ExternalID, ss[i].Unread, ss[i].UnreadKnown)
		}
	}
	if sc := d.gotReqs[0].Script; !strings.Contains(sc, "messaging_room_preview") || !strings.Contains(sc, "latest_item_timestamp") {
		t.Fatal("the list does not read the room's read mark")
	}
	if err := a.ClearUnread(ctx, cred, ss[0].SessionRef()); err != nil {
		t.Fatal(err)
	}
	sc := d.gotReqs[len(d.gotReqs)-1].Script
	for _, want := range []string{`"room":"room-a"`, `/backend-api/messaging/rooms/`, `"/read"`, `last_read_at: new Date().toISOString()`, openJS(dotsOrigin+"/", dotsStay)} {
		if !strings.Contains(sc, want) {
			t.Errorf("clear script lacks %q", want)
		}
	}
	for _, never := range []string{"page.click", "keyboard", "/messages\", { method"} {
		if strings.Contains(sc, never) {
			t.Errorf("clear script does %q", never)
		}
	}
	// A signed-out page is the credential's problem.
	d2 := siteDriver(t, map[string]any{`/read", { method: "POST"`: map[string]any{"error": "auth"}})
	if err := New(SiteDots, d2).ClearUnread(ctx, cred, ss[0].SessionRef()); provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Fatal(err)
	}
}

// Duet's sidebar shows a channel's unread as the row's new-dot; the list counts only those, and a clear calls the
// channel's mark_read. The main chat's unread is not read, so it is never cleared.
func TestDuetUnreadReadAndClear(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	d := siteDriver(t, map[string]any{
		"channels: chans": map[string]any{"main": "chan_aibo", "mainLast": "2026-11-21T00:00:00Z", "channels": []map[string]any{
			{"id": "chan_unread", "title": "nwverse-反馈", "last": "2026-12-04T05:18:08Z", "unread": 36, "unreadKnown": true},
			{"id": "chan_read", "title": "jarvis", "last": "2026-11-10T16:38:59Z", "unread": 0, "unreadKnown": true},
			{"id": "chan_odd", "title": "odd", "last": "2026-11-10T16:38:59Z"},
		}},
		"/mark_read": map[string]any{},
	})
	a := New(SiteClaudeDuet, d)
	ss, err := a.ListSessions(ctx, cred)
	if err != nil || len(ss) != 4 {
		t.Fatalf("%+v %v", ss, err)
	}
	if m := ss[0]; m.ExternalID != "main" || m.UnreadKnown {
		t.Fatalf("main = %+v", m)
	}
	if ss[1].Unread != 36 || !ss[1].UnreadKnown || ss[2].Unread != 0 || !ss[2].UnreadKnown || ss[3].UnreadKnown {
		t.Fatalf("%+v", ss[1:])
	}
	ls := d.gotReqs[0].Script
	for _, want := range []string{`[data-part="new-dot"]`, `getAttribute('data-part') === 'room-row'`, `ch.has_unread === false`, `ch.unread_count`} {
		if !strings.Contains(ls, want) {
			t.Errorf("list script lacks %q", want)
		}
	}
	n := len(d.gotReqs)
	if err := a.ClearUnread(ctx, cred, ss[0].SessionRef()); err != nil || len(d.gotReqs) != n {
		t.Fatalf("cleared the main chat: %v %d", err, len(d.gotReqs)-n)
	}
	if err := a.ClearUnread(ctx, cred, ss[1].SessionRef()); err != nil {
		t.Fatal(err)
	}
	sc := d.gotReqs[len(d.gotReqs)-1].Script
	for _, want := range []string{`"chan":"chan_unread"`, `"/mark_read", { method: "POST"`, openJS(duetOrigin+"/duet", duetStay)} {
		if !strings.Contains(sc, want) {
			t.Errorf("clear script lacks %q", want)
		}
	}
	if strings.Contains(sc, "page.click") || strings.Contains(sc, "keyboard") {
		t.Error("clear script types or clicks")
	}
}

// Gemini's list reads each conversation's unread metadata; a clear updates only it (MUAZcd), from the page as it is.
func TestGeminiUnreadReadAndClear(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	d := siteDriver(t, map[string]any{
		"return { main": map[string]any{"main": "c0ffee", "chats": []map[string]any{
			{"id": "c0ffee", "title": "kept", "at": 1795681000000, "unread": 1, "unreadKnown": true},
			{"id": "aa11", "title": "chat", "at": 1795681100000, "unread": 0, "unreadKnown": true},
		}, "tasks": []map[string]any{
			{"id": "8857", "title": "done", "at": 1795681477385, "status": "ready", "unread": 1, "unreadKnown": true},
			{"id": "9001", "title": "running", "at": 1795681400000, "status": "running"},
		}},
		`"MUAZcd"`: map[string]any{},
	})
	a := New(SiteGeminiTasks, d)
	ss, err := a.ListSessions(ctx, cred)
	if err != nil || len(ss) != 4 {
		t.Fatalf("%+v %v", ss, err)
	}
	got := map[string][2]any{}
	for _, s := range ss {
		got[s.ExternalID] = [2]any{s.Unread, s.UnreadKnown}
	}
	if got["main"] != [2]any{1, true} || got["aa11"] != [2]any{0, true} || got["8857"] != [2]any{1, true} || got["9001"] != [2]any{0, false} {
		t.Fatalf("%v", got)
	}
	for _, ref := range []provider.SessionRef{{ExternalID: "8857"}, {ExternalID: "main"}} {
		if err := a.ClearUnread(ctx, cred, ref); err != nil {
			t.Fatal(err)
		}
		sc := d.gotReqs[len(d.gotReqs)-1].Script
		for _, want := range []string{`"task":"` + ref.ExternalID + `"`, `[["unread_metadata"]]`, `[[cid, ""], 0]`} {
			if !strings.Contains(sc, want) {
				t.Errorf("clear script lacks %q", want)
			}
		}
		if strings.Contains(sc, "keyboard") || strings.Contains(sc, "page.click") {
			t.Error("clear script types or clicks")
		}
	}
}

// The in-page halves of Gemini's unread: the list's reading of MaZiqc's unread metadata, and the clear's MUAZcd
// request, run in node against a stand-in page that answers as gemini.google.com did (2026-12-04).
func TestGeminiUnreadInPage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	rows := []any{
		[]any{"c_unread", "done", false, nil, nil, []any{1796403398, 875776415}, []any{nil, 1}},
		[]any{"c_read", "read", false, nil, nil, []any{1796353624, 169687285}, nil},
		[]any{"c_cleared", "cleared", false, nil, nil, []any{1796353624, 169687285}, []any{[]any{"c_cleared", ""}, 0}},
		[]any{"c_short", "short", false, nil, nil, []any{1796353624, 169687285}},
	}
	rowsJSON, _ := json.Marshal([]any{nil, nil, rows})
	body := strings.TrimSpace(geminiScriptFor(geminiAccountTarget{}, map[string]any{"task": "abc", "mainKey": geminiMainKey}, `
    const raw = ARGS.task === "main" ? __mainID() : ARGS.task;
    const cid = "c_" + String(raw).replace(/^c_/, "");
    await __rpc("MUAZcd", [null, [["unread_metadata"]], [cid, null, null, null, null, null, [[cid, ""], 0]]]);
    return { tasks: await __tasks([4], 30) };
`))
	src := `
const ROWS = ` + string(rowsJSON) + `;
const sent = [];
globalThis.window = globalThis;
window.WIZ_global_data = { SNlM0e: "tok" };
globalThis.localStorage = { getItem: () => null, setItem() {} };
Object.defineProperty(globalThis, "location", { get: () => ({ href: "https://gemini.google.com/app", origin: "https://gemini.google.com", hostname: "gemini.google.com", pathname: "/app" }) });
globalThis.document = { readyState: "complete", title: "", body: { innerText: "" }, documentElement: { lang: "en" }, querySelector: () => null, querySelectorAll: () => [] };
globalThis.fetch = async (url, opts) => {
  const req = JSON.parse(new URLSearchParams(String(opts.body)).get("f.req"))[0][0];
  sent.push({ id: req[0], args: JSON.parse(req[1]) });
  const payload = req[0] === "MaZiqc" ? ROWS : [null, []];
  const text = ")]}'\n" + JSON.stringify([["wrb.fr", req[0], JSON.stringify(payload)]]);
  return { status: 200, ok: true, url: String(url), text: async () => text };
};
const page = { evaluate: async (fn, arg) => fn(arg), url: () => location.href, goto: async u => { sent.push({ goto: u }); }, waitForLoadState: async () => {}, waitForFunction: async () => {} };
(async () => {
  const v = await (async () => {
` + body + `
  })();
  console.log(JSON.stringify({ v, sent }));
})().catch(e => console.log(JSON.stringify({ thrown: String(e) })));
`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r struct {
		V struct {
			Error string `json:"error"`
			Tasks []struct {
				ID          string `json:"id"`
				Unread      int    `json:"unread"`
				UnreadKnown bool   `json:"unreadKnown"`
			} `json:"tasks"`
		} `json:"v"`
		Sent []struct {
			ID   string `json:"id"`
			Args []any  `json:"args"`
			Goto string `json:"goto"`
		} `json:"sent"`
		Thrown string `json:"thrown"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &r); err != nil || r.Thrown != "" || r.V.Error != "" {
		t.Fatalf("%v %s", err, out)
	}
	want := map[string][2]any{"unread": {1, true}, "read": {0, true}, "cleared": {0, true}, "short": {0, false}}
	if len(r.V.Tasks) != 4 {
		t.Fatalf("%s", out)
	}
	for _, x := range r.V.Tasks {
		if w := want[x.ID]; w != [2]any{x.Unread, x.UnreadKnown} {
			t.Errorf("%s: %d %v", x.ID, x.Unread, x.UnreadKnown)
		}
	}
	var clear []any
	for _, s := range r.Sent {
		if s.Goto != "" {
			t.Errorf("navigated to %s", s.Goto)
		}
		if s.ID == "MUAZcd" {
			clear = s.Args
		}
	}
	b, _ := json.Marshal(clear)
	if string(b) != `[null,[["unread_metadata"]],["c_abc",null,null,null,null,null,[["c_abc",""],0]]]` {
		t.Fatalf("MUAZcd args %s", b)
	}
}

// Muse's rows say hasUnread; Muse is read from the thread's page, so its reads clear it, and a clear opens the
// thread's page once and does nothing else.
func TestMuseUnreadReadAndClear(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	d := siteDriver(t, map[string]any{
		"threads.push": map[string]any{"threads": []map[string]any{
			{"id": museSideID, "title": "a", "when": "周日", "unread": true},
			{"id": "664f4567-e43b-497d-a2d4-aa827e02a801", "title": "b", "when": "周日", "unread": false},
			{"id": "764f4567-e43b-497d-a2d4-aa827e02a801", "title": "c", "when": "周日"},
		}},
		`return __museOn(ARGS.thread) ? {} : { error: "no thread" }`: map[string]any{},
	})
	a := New(SiteMuse, d)
	ss, err := a.ListSessions(ctx, cred)
	if err != nil || len(ss) != 4 {
		t.Fatalf("%+v %v", ss, err)
	}
	if ss[0].UnreadKnown || ss[1].Unread != 1 || !ss[1].UnreadKnown || ss[2].Unread != 0 || !ss[2].UnreadKnown || ss[3].UnreadKnown {
		t.Fatalf("%+v", ss)
	}
	if !strings.Contains(d.gotReqs[0].Script, `typeof p.hasUnread === "boolean"`) {
		t.Fatal("the list does not read the rows' hasUnread")
	}
	n := len(d.gotReqs)
	if err := a.ClearUnread(ctx, cred, ss[0].SessionRef()); err != nil || len(d.gotReqs) != n {
		t.Fatalf("cleared the main chat: %v", err)
	}
	if err := a.ClearUnread(ctx, cred, ss[1].SessionRef()); err != nil {
		t.Fatal(err)
	}
	sc := d.gotReqs[len(d.gotReqs)-1].Script
	if !strings.Contains(sc, "https://muse.ai/thread/"+museSideID) {
		t.Fatal("clear does not open the thread")
	}
	for _, never := range []string{"page.click", "keyboard", "insertText", museSendSel} {
		if strings.Contains(sc, never) {
			t.Errorf("clear script does %q", never)
		}
	}
}
