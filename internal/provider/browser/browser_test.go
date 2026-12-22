package browser

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

type fakeDriver struct {
	name     string
	machines []Machine
	gotReqs  []RunRequest
	answer   func(RunRequest) (RunResult, error)
}

func (f *fakeDriver) Name() string                                { return f.name }
func (f *fakeDriver) Machines(context.Context) ([]Machine, error) { return f.machines, nil }
func (f *fakeDriver) Run(_ context.Context, req RunRequest) (RunResult, error) {
	f.gotReqs = append(f.gotReqs, req)
	return f.answer(req)
}

// genericSite is a site without its own scripts: it runs the generic DOM ones.
var genericSite = Site{
	Provider:       "generic",
	Label:          "Generic",
	AppURL:         "https://agent.example/",
	Slot:           "pac-generic",
	SingleSession:  true,
	ComposerSel:    "textarea",
	SendButtonSel:  "button.send",
	MessageLogSel:  "[data-message-id]",
	SignedOutHosts: []string{"login"},
}

func TestGenericSiteVerifyListReadSend(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	fd := &fakeDriver{
		name: "ego",
		answer: func(req RunRequest) (RunResult, error) {
			switch {
			case strings.Contains(req.Script, "signedOut") && !strings.Contains(req.Script, "messages: msgs"):
				return RunResult{Backend: "ego", Output: "[notice] ok\n" + `{"url":"https://agent.example/","title":"Agent","signedOut":false,"composer":true}`}, nil
			case strings.Contains(req.Script, "messages: msgs"):
				return RunResult{Backend: "ego", Output: `{"messages":[{"id":"m1","role":"user","text":"ping"},{"id":"m2","role":"assistant","text":"pong"}]}`}, nil
			case strings.Contains(req.Script, "sent: true"):
				return RunResult{Backend: "ego", Output: `{"sent":true}`}, nil
			default:
				return RunResult{Backend: "ego", Output: `{}`}, nil
			}
		},
	}
	a := New(genericSite, fd)
	if a.Name() != "generic" || a.Connection() != protocol.ConnectionBrowser {
		t.Fatalf("unexpected adapter metadata: %s %s", a.Name(), a.Connection())
	}
	acct, err := a.Verify(ctx, cred)
	if err != nil || acct.Alias != "Agent" || acct.ExternalAccountID != "generic:mac-2" {
		t.Fatalf("Verify = %+v, err=%v", acct, err)
	}
	sessions, err := a.ListSessions(ctx, cred)
	if err != nil || len(sessions) != 1 || sessions[0].ExternalID != "main" || sessions[0].LastActivityMs != 0 {
		t.Fatalf("ListSessions = %+v, err=%v", sessions, err)
	}
	page, err := a.ListMessages(ctx, cred, sessions[0].SessionRef(), provider.ListOptions{Limit: 10})
	if err != nil || len(page.Messages) != 2 || page.Messages[1].Blocks[0].Text != "pong" {
		t.Fatalf("ListMessages = %+v, err=%v", page, err)
	}
	sendRes, err := a.Send(ctx, cred, sessions[0].SessionRef(), provider.Outgoing{ClientID: "c1", Text: "hello"}, provider.SendContext{})
	if err != nil || sendRes.Status != provider.Sent {
		t.Fatalf("Send = %+v, err=%v", sendRes, err)
	}
	if len(fd.gotReqs) != 3 || fd.gotReqs[0].Slot != "pac-generic" || fd.gotReqs[0].Backend != "ego" {
		t.Fatalf("driver requests = %+v", fd.gotReqs)
	}

	// A signed-out redirect, and a landing page that does not redirect (no composer), are not a signed-in account.
	for _, out := range []string{
		`{"url":"https://agent.example/login","title":"Agent","signedOut":true,"composer":true}`,
		`{"value":{"url":"https://agent.example/","title":"Welcome","signedOut":false,"composer":false}}`,
		`{"value":{"url":"https://agent.example/","title":"Welcome","signedOut":false}}`,
	} {
		out := out
		d := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { return RunResult{Backend: "ego", Output: out}, nil }}
		if _, err := New(genericSite, d).Verify(ctx, cred); !isAuthFailed(err) {
			t.Fatalf("Verify on %s = %v, want AUTH_FAILED", out, err)
		}
	}
}

// siteDriver answers each of a site's scripts by the first marker it contains.
func siteDriver(t *testing.T, answers map[string]any) *fakeDriver {
	return &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		for marker, v := range answers {
			if strings.Contains(req.Script, marker) {
				return hubOutput(t, v), nil
			}
		}
		t.Fatalf("no answer for script:\n%s", req.Script)
		return RunResult{}, nil
	}}
}

func TestClaudeDuetSite(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	d := siteDriver(t, map[string]any{
		"/api/account": map[string]any{"uuid": "acct-1", "name": "Rowan"},
		"channels: chans": map[string]any{"main": "chan_aibo", "mainLast": "2026-11-21T00:00:00Z", "channels": []map[string]any{
			{"id": "chan_old", "title": "old", "last": "2026-11-20T00:00:00Z"},
			{"id": "chan_new", "title": "new", "last": "2026-11-25T00:00:00Z"},
		}},
		"__timelineRead(ARGS.chan, ARGS.limit)": map[string]any{"messages": []map[string]any{
			{"id": "cmsg_1", "role": "user", "text": "ping", "created_at": "2026-11-25T00:00:00Z"},
			{"id": "cmsg_2", "role": "assistant", "text": "pong", "created_at": "2026-11-25T00:00:05Z"},
		}, "cardTasks": []map[string]any{{"id": "task_1", "title": "Design", "status": "running"}},
			"tasks": []map[string]any{{"id": "task_1", "status": "in_progress", "url": "https://claude.ai/code/task_1"}}},
		"since: startedAt": map[string]any{"sent": true, "clicked": true, "id": "cmsg_3"},
	})
	a := New(SiteClaudeDuet, d)
	acct, err := a.Verify(ctx, cred)
	if err != nil || acct.ExternalAccountID != "claude_duet:mac-2" || acct.Alias != "Rowan" {
		t.Fatalf("Verify = %+v, err=%v", acct, err)
	}
	// The main chat is Duet's own (claude.ai/duet, its "aibo" channel), whichever channel was active last; every
	// sidebar channel is a side chat of it, so only one session is main.
	sessions, err := a.ListSessions(ctx, cred)
	if err != nil || len(sessions) != 3 {
		t.Fatalf("ListSessions = %+v, err=%v", sessions, err)
	}
	if m := sessions[0]; m.ExternalID != "main" || m.Kind != protocol.KindMain || m.Ref["chan"] != "chan_aibo" || m.Ref["url"] != "https://claude.ai/duet" ||
		m.Title != "Claude Duet" || m.LastActivityMs == 0 {
		t.Fatalf("main = %+v", m)
	}
	for _, s := range sessions[1:] {
		if s.Kind != protocol.KindSide || s.ParentExternalID != "main" {
			t.Fatalf("channel = %+v", s)
		}
	}
	if sessions[2].Ref["url"] != "https://claude.ai/duet/chan_new" {
		t.Fatalf("channel url = %+v", sessions[2])
	}
	page, err := a.ListMessages(ctx, cred, sessions[2].SessionRef(), provider.ListOptions{Limit: 500})
	if err != nil || len(page.Messages) != 2 || page.Messages[1].CreateTimeMs == 0 || page.Messages[1].Role != protocol.RoleAssistant {
		t.Fatalf("ListMessages = %+v, err=%v", page, err)
	}
	if !strings.Contains(d.gotReqs[len(d.gotReqs)-1].Script, `"limit":50`) {
		t.Fatal("the read limit is not clamped to 50")
	}
	// The channel's background task (the endpoint's state, the card's title) makes the read say running.
	if page.Status != "running" || len(page.Tasks) != 1 || page.Tasks[0].Status != "in_progress" || page.Tasks[0].Title != "Design" ||
		page.Tasks[0].URL != "https://claude.ai/code/task_1" {
		t.Fatalf("ListMessages status %q tasks %+v", page.Status, page.Tasks)
	}
	res, err := a.Send(ctx, cred, sessions[2].SessionRef(), provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.ExternalID != "cmsg_3" {
		t.Fatalf("Send = %+v, err=%v", res, err)
	}
	// The main chat reads and sends through its channel, typed into claude.ai/duet's own composer.
	if _, err := a.ListMessages(ctx, cred, sessions[0].SessionRef(), provider.ListOptions{}); err != nil ||
		!strings.Contains(d.gotReqs[len(d.gotReqs)-1].Script, `"chan":"chan_aibo"`) {
		t.Fatalf("main ListMessages: %v", err)
	}
	res, err = a.Send(ctx, cred, sessions[0].SessionRef(), provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if sc := d.gotReqs[len(d.gotReqs)-1].Script; err != nil || res.Status != provider.Sent || !strings.Contains(sc, `"chan":"chan_aibo"`) ||
		!strings.Contains(sc, `"https://claude.ai/duet"`) {
		t.Fatalf("main Send = %+v, err=%v", res, err)
	}
	// A main session synced before its channel was known finds it from the page at /duet.
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{}); err != nil ||
		!strings.Contains(d.gotReqs[len(d.gotReqs)-1].Script, "__duetMain()") {
		t.Fatalf("main without its channel: %v", err)
	}
	// No main channel found on the page: refused, not left unconfirmed (nothing was typed).
	none := siteDriver(t, map[string]any{"since: startedAt": map[string]any{"error": "no thread"}})
	if _, err := New(SiteClaudeDuet, none).Send(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("main without a channel: %v", err)
	}
	// A session that is neither the main chat nor a channel is not found.
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "other"}, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("ListMessages on another session: %v", err)
	}
	auth := siteDriver(t, map[string]any{"/api/account": map[string]any{"error": "auth"}})
	if _, err := New(SiteClaudeDuet, auth).Verify(ctx, cred); !isAuthFailed(err) {
		t.Fatalf("Verify signed out = %v, want AUTH_FAILED", err)
	}
}

func TestLiveEgoSmoke(t *testing.T) {
	if os.Getenv("PAC_LIVE_EGO") != "1" {
		t.Skip("set PAC_LIVE_EGO=1 to run live ego-browser smoke test")
	}
	ctx := context.Background()
	drv := &LocalEgoDriver{}
	cred := EncodeCredential(Credential{MachineID: "local", Backend: "ego"})
	sites := []Site{SiteMuse, SiteClaudeDuet, SiteGeminiTasks, SiteDots}
	if only := os.Getenv("PAC_LIVE_EGO_SITES"); only != "" {
		sites = sites[:0]
		for _, s := range []Site{SiteMuse, SiteClaudeDuet, SiteGeminiTasks, SiteDots} {
			if strings.Contains(","+only+",", ","+s.Provider+",") {
				sites = append(sites, s)
			}
		}
	}
	for _, site := range sites {
		a := New(site, drv)
		acct, err := a.Verify(ctx, cred)
		if err != nil {
			t.Fatalf("%s Verify failed: %v", site.Provider, err)
		}
		t.Logf("%s verified: %+v", site.Provider, acct)
		sessions, err := a.ListSessions(ctx, cred)
		if err != nil || len(sessions) == 0 {
			t.Fatalf("%s ListSessions = %d sessions, err=%v", site.Provider, len(sessions), err)
		}
		main := sessions[0]
		for _, s := range sessions {
			if s.Kind == protocol.KindMain {
				main = s
			}
		}
		// PAC_LIVE_EGO_SESSION=<title> reads (and sends to) that session instead of the main one.
		if want := os.Getenv("PAC_LIVE_EGO_SESSION"); want != "" {
			for _, s := range sessions {
				if s.Title == want || s.ExternalID == want {
					main = s
				}
			}
		}
		for _, s := range sessions {
			t.Logf("%s session %s %q kind=%s last=%d", site.Provider, s.ExternalID, s.Title, s.Kind, s.LastActivityMs)
		}
		t.Logf("%s: %d sessions, main %q (%s)", site.Provider, len(sessions), main.Title, main.ExternalID)
		page, err := a.ListMessages(ctx, cred, main.SessionRef(), provider.ListOptions{Limit: 10})
		if err != nil {
			t.Fatalf("%s ListMessages failed: %v", site.Provider, err)
		}
		t.Logf("%s: %d messages in %q", site.Provider, len(page.Messages), main.Title)
		// PAC_LIVE_EGO_SEND=<text> also sends it to that session and waits for a reply that reads back.
		if text := os.Getenv("PAC_LIVE_EGO_SEND"); text != "" {
			res, err := a.Send(ctx, cred, main.SessionRef(), provider.Outgoing{Text: text}, provider.SendContext{})
			if err != nil || res.Status != provider.Sent || res.ExternalID == "" {
				t.Fatalf("%s Send = %+v, err=%v", site.Provider, res, err)
			}
			t.Logf("%s: sent %s", site.Provider, res.ExternalID)
			var reply string
			for i := 0; i < 12 && reply == ""; i++ {
				time.Sleep(10 * time.Second)
				p, err := a.ListMessages(ctx, cred, main.SessionRef(), provider.ListOptions{Limit: 10})
				if err != nil {
					t.Logf("%s ListMessages after send: %v", site.Provider, err)
					continue
				}
				after := false
				for _, m := range p.Messages {
					if m.ExternalID == res.ExternalID {
						after = true
						continue
					}
					if after && m.Role == protocol.RoleAssistant && len(m.Blocks) > 0 {
						reply = m.Blocks[0].Text
					}
				}
			}
			if reply == "" {
				t.Fatalf("%s: no reply read back after %s", site.Provider, res.ExternalID)
			}
			if len(reply) > 200 {
				reply = reply[:200]
			}
			t.Logf("%s: reply %q", site.Provider, reply)
		}
	}
}

func isAuthFailed(err error) bool {
	var pe *provider.Error
	return errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed
}

// Duet's main chat is the channel the page at /duet asked for its tasks, once that channel says it is the aibo one;
// a channel it named that is not (or none) is no main chat.
func TestDuetMainChannelFromThePage(t *testing.T) {
	script := `
globalThis.performance = { getEntriesByType: () => [
  { name: "https://claude.ai/v1/code/channel-groups" },
  { name: "https://claude.ai/v1/code/aibo/channels/chan_other/tasks?limit=200" },
  { name: "https://claude.ai/v1/code/aibo/channels/chan_aibo/tasks?limit=200&include_today=true" },
] };
` + duetPrelude + `
return { main: await __duetMain() };
`
	// chan_other does not answer (404): it is not the main chat, and the lookup goes on.
	r := runTabScript(t, script, "https://claude.ai/duet", "complete", map[string]string{
		"/v1/code/channels/chan_aibo": `{"channel":{"id":"chan_aibo","template":"aibo","name":"Aibo"}}`,
	})
	if string(r.Value) != `{"main":"chan_aibo"}` {
		t.Fatalf("main = %s", r.Value)
	}
	r = runTabScript(t, strings.Replace(script, "chan_aibo/tasks", "chan_x/tasks", 1), "https://claude.ai/duet", "complete", map[string]string{
		"/v1/code/channels/": `{"channel":{"template":""}}`,
	})
	if string(r.Value) != `{"main":""}` {
		t.Fatalf("no aibo channel: main = %s", r.Value)
	}
}

// A site without scripts of its own reads its chats from the page's links, which carry no time: no row is stamped
// with the time of the read (which ranked every chat on top at every sync), with chats listed or without.
func TestGenericSiteListHasNoReadTime(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	site := genericSite
	site.SingleSession = false
	for _, out := range []string{
		`{"sessions":[{"id":"abcd1","title":"First","url":"https://agent.example/c/abcd1"},{"id":"abcd2","title":"Second","url":"https://agent.example/c/abcd2"}]}`,
		`{"sessions":[]}`,
	} {
		out := out
		d := &fakeDriver{name: "ego", answer: func(RunRequest) (RunResult, error) { return RunResult{Backend: "ego", Output: out}, nil }}
		for round := 0; round < 2; round++ {
			sessions, err := New(site, d).ListSessions(ctx, cred)
			if err != nil || len(sessions) == 0 {
				t.Fatalf("ListSessions on %s = %+v, err=%v", out, sessions, err)
			}
			for _, s := range sessions {
				if s.LastActivityMs != 0 || s.ActivityApprox {
					t.Fatalf("round %d: %s listed with activity %d (approx %v), want 0", round, s.ExternalID, s.LastActivityMs, s.ActivityApprox)
				}
			}
			if sessions[0].Kind != protocol.KindMain {
				t.Fatalf("first session = %+v, want main", sessions[0])
			}
		}
	}
}

func TestAdapterOpenForUser(t *testing.T) {
	ctx := context.Background()
	var got RunRequest
	drv := &fakeDriver{name: "persona-hub", answer: func(req RunRequest) (RunResult, error) {
		got = req
		return RunResult{Backend: "ego", Output: `{"value":{"opened":true}}`}, nil
	}}
	// Multi-account Gemini opens its exact /u/<n>/app URL in its per-account slot and brings the tab to front without
	// closing/recycling the task space.
	idx := 2
	gemCred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "work@example.com", AuthUser: &idx})
	gem := New(SiteGeminiTasks, drv)
	if err := gem.OpenForUser(ctx, gemCred); err != nil {
		t.Fatalf("gemini OpenForUser: %v", err)
	}
	if got.MachineID != "mac-1" || got.Backend != "ego" || !strings.HasPrefix(got.Slot, "pac-gemini-") {
		t.Fatalf("gemini OpenForUser req = %+v", got)
	}
	if !strings.Contains(got.Script, "https://gemini.google.com/u/2/app") || !strings.Contains(got.Script, "bringToFront") || strings.Contains(got.Script, "task.finish") {
		t.Fatalf("gemini OpenForUser script unexpected: %s", got.Script)
	}

	// Non-Gemini browser site (ChatGPT Dots) opens its AppURL in its slot.
	dotsCred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	dots := New(SiteDots, drv)
	if err := dots.OpenForUser(ctx, dotsCred); err != nil {
		t.Fatalf("dots OpenForUser: %v", err)
	}
	if got.MachineID != "mac-2" || got.Slot != SiteDots.Slot || !strings.Contains(got.Script, "https://chatgpt.com/") {
		t.Fatalf("dots OpenForUser req = %+v", got)
	}

	// OpenForUser coordinates via the adapter's tab lease so it waits for an in-flight Send on the same slot instead
	// of navigating away mid-send, and never injects task.finish.
	sendStarted := make(chan struct{})
	releaseSend := make(chan struct{})
	openStarted := make(chan struct{})
	openDone := make(chan error, 1)
	coordDrv := &fakeDriver{name: "persona-hub", answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, "bringToFront") {
			close(openStarted)
			return RunResult{Backend: "ego", Output: `{"value":{"opened":true}}`}, nil
		}
		close(sendStarted)
		<-releaseSend
		return RunResult{Backend: "ego", Output: `{"value":{"sent":true}}`}, nil
	}}
	coord := New(genericSite, coordDrv)
	coordCred := EncodeCredential(Credential{MachineID: "mac-3", Backend: "ego"})
	sendDone := make(chan error, 1)
	go func() {
		_, err := coord.Send(ctx, coordCred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		sendDone <- err
	}()
	<-sendStarted
	go func() { openDone <- coord.OpenForUser(ctx, coordCred) }()
	select {
	case <-openStarted:
		close(releaseSend)
		t.Fatal("OpenForUser ran concurrently with an in-flight Send on the same slot")
	case <-time.After(60 * time.Millisecond):
	}
	close(releaseSend)
	if err := <-sendDone; err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if err := <-openDone; err != nil {
		t.Fatalf("OpenForUser failed after Send released lease: %v", err)
	}
}

func TestDriverErrorClassificationAndCleanGeminiAlias(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})

	for _, tc := range []struct {
		name     string
		runErr   error
		resErr   string
		wantCode string
	}{
		{"deadline exceeded", context.DeadlineExceeded, "", provider.CodeBrowserBusy},
		{"rpc timed out", errors.New("rpc call timed out after 15s"), "", provider.CodeBrowserBusy},
		{"zh node timeout", errors.New("超时（45s）"), "", provider.CodeBrowserBusy},
		{"browser busy", errors.New("browser is busy"), "", provider.CodeBrowserBusy},
		{"script timeout in res.Error", nil, "page.goto: Timeout 15000ms exceeded", provider.CodeBrowserBusy},
		{"ego-browser no result", errors.New("ego-browser 没有给出结果"), "", provider.CodeUpstreamError},
		{"ego-browser runtime error", errors.New("ego-browser：TypeError: boom"), "", provider.CodeUpstreamError},
		{"browser_failed rpc", errors.New("browser_failed: script crashed"), "", provider.CodeUpstreamError},
		{"machine offline", errors.New("machine is offline"), "", provider.CodeNetworkError},
		{"browser_unavailable offline", errors.New("browser_unavailable: machine is offline"), "", provider.CodeNetworkError},
		{"connection refused", errors.New("dial tcp 127.0.0.1:1: connection refused"), "", provider.CodeNetworkError},
		{"dial tcp io timeout", errors.New("dial tcp 10.0.0.2:443: i/o timeout"), "", provider.CodeNetworkError},
		{"network unreachable", errors.New("network is unreachable (timed out)"), "", provider.CodeNetworkError},
		{"generic script error", nil, "ReferenceError: foo is not defined", provider.CodeUpstreamError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New(SiteGeminiTasks, &fakeDriver{name: "persona-hub", answer: func(RunRequest) (RunResult, error) {
				if tc.runErr != nil {
					return RunResult{}, tc.runErr
				}
				return RunResult{Backend: "ego", Error: tc.resErr}, nil
			}})
			_, err := a.Verify(ctx, cred)
			if got := provider.CodeOf(err); got != tc.wantCode {
				t.Fatalf("Verify(%s) code = %q, want %q (err=%v)", tc.name, got, tc.wantCode, err)
			}
		})
	}

	// Waiting on a held tab lease with an expired ctx classifies as CodeBrowserBusy (not offline NETWORK_ERROR).
	releaseSend := make(chan struct{})
	sendStarted := make(chan struct{})
	aBusy := New(SiteMuse, &fakeDriver{name: "persona-hub", answer: func(RunRequest) (RunResult, error) {
		close(sendStarted)
		<-releaseSend
		return hubOutput(t, map[string]any{"sent": true}), nil
	}})
	sendDone := make(chan error, 1)
	go func() {
		_, err := aBusy.Send(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		sendDone <- err
	}()
	<-sendStarted
	shortCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	err := aBusy.OpenForUser(shortCtx, cred)
	cancel()
	close(releaseSend)
	<-sendDone
	if got := provider.CodeOf(err); got != provider.CodeBrowserBusy {
		t.Fatalf("OpenForUser tab lease timeout code = %q, want %q", got, provider.CodeBrowserBusy)
	}

	// geminiAccountAlias stays clean (no parenthesized email) and falls back to email when name is blank or bare brand.
	for _, tc := range []struct{ name, email, want string }{
		{"Rowan", "rowan@example.com", "Rowan"},
		{"Ada Lovelace", "ADA@Example.com", "Ada Lovelace"},
		{"", "solo@example.com", "solo@example.com"},
		{"Gemini", "brand@example.com", "brand@example.com"},
		{"rowan@example.com", "rowan@example.com", "rowan@example.com"},
	} {
		if got := geminiAccountAlias(tc.name, tc.email); got != tc.want {
			t.Errorf("geminiAccountAlias(%q, %q) = %q, want %q", tc.name, tc.email, got, tc.want)
		}
	}
}

func TestSlotAutoRotatesOnWedgedEgoBrowserNoResult(t *testing.T) {
	t.Setenv(EnvTabIdle, "30s") // warm reuse mode
	ctx := context.Background()
	auth1 := 1
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego", AccountEmail: "rowan@example.com", AuthUser: &auth1})

	// 1. Read (Verify) hitting "ego-browser 没有给出结果" on base slot rotates to -r1 and recovers in the same call.
	var seenSlots []string
	a := New(SiteGeminiTasks, &fakeDriver{name: "persona-hub", answer: func(req RunRequest) (RunResult, error) {
		seenSlots = append(seenSlots, req.Slot)
		if !strings.HasSuffix(req.Slot, "-r1") {
			return RunResult{}, errors.New("ego-browser 没有给出结果")
		}
		return hubOutput(t, map[string]any{"email": "rowan@example.com", "name": "Rowan", "tasks": 0, "authUser": 1}), nil
	}})
	acct, err := a.Verify(ctx, cred)
	if err != nil || acct.ExternalAccountID != "gemini:rowan@example.com" || acct.Alias != "Rowan" {
		t.Fatalf("Verify after slot rotation = %+v, %v (slots=%v)", acct, err, seenSlots)
	}
	if len(seenSlots) != 2 || !strings.HasSuffix(seenSlots[1], "-r1") || seenSlots[0]+"-r1" != seenSlots[1] {
		t.Fatalf("expected base -> -r1 slot rotation, got %v", seenSlots)
	}
	// Subsequent calls stay on the recovered -r1 slot directly without hitting the wedged base slot again.
	if _, err := a.Verify(ctx, cred); err != nil {
		t.Fatalf("second Verify on recovered slot: %v", err)
	}
	if len(seenSlots) != 3 || seenSlots[2] != seenSlots[1] {
		t.Fatalf("expected third call to reuse %q, got %v", seenSlots[1], seenSlots)
	}

	// 2. Write (Send) hitting "ego-browser 没有给出结果" does NOT auto-retry (never double-sends), classifies as
	// CodeUpstreamError (never falsely CodeNetworkError), and rotates the slot so the next call lands on a clean slot.
	var sendSlots []string
	aSend := New(SiteMuse, &fakeDriver{name: "persona-hub", answer: func(req RunRequest) (RunResult, error) {
		sendSlots = append(sendSlots, req.Slot)
		if req.Slot == "pac-muse" {
			return RunResult{}, errors.New("ego-browser 没有给出结果")
		}
		return hubOutput(t, map[string]any{"opened": true}), nil
	}})
	museCred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	res, err := aSend.Send(ctx, museCred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
	gotCode := provider.CodeOf(err)
	if err == nil && res.Status == provider.Unconfirmed {
		gotCode = res.Error
	}
	if gotCode != provider.CodeUpstreamError {
		t.Fatalf("Send no-result error code = %q, want %q (res=%+v, err=%v)", gotCode, provider.CodeUpstreamError, res, err)
	}
	if len(sendSlots) != 1 || sendSlots[0] != "pac-muse" {
		t.Fatalf("Send must not auto-retry on write, got slots=%v", sendSlots)
	}
	// Next call (OpenForUser) lands directly on rotated pac-muse-r1 and succeeds.
	if err := aSend.OpenForUser(ctx, museCred); err != nil {
		t.Fatalf("OpenForUser after Send slot rotation: %v", err)
	}
	if len(sendSlots) != 2 || sendSlots[1] != "pac-muse-r1" {
		t.Fatalf("expected OpenForUser on pac-muse-r1, got %v", sendSlots)
	}

	// 3. DiscoverGeminiAccounts recovers if pac-gemini-probe returns "ego-browser 没有给出结果".
	var probeSlots []string
	found, err := DiscoverGeminiAccounts(ctx, &fakeDriver{name: "persona-hub", answer: func(req RunRequest) (RunResult, error) {
		probeSlots = append(probeSlots, req.Slot)
		if req.Slot == geminiProbeSlot {
			return RunResult{}, errors.New("ego-browser 没有给出结果")
		}
		return hubOutput(t, map[string]any{"accounts": []map[string]any{
			{"email": "rowan@example.com", "name": "Rowan", "auth_user": 0},
		}}), nil
	}}, "mac-1", "ego")
	if err != nil || len(found) != 1 || found[0].Email != "rowan@example.com" {
		t.Fatalf("DiscoverGeminiAccounts rotation = %+v, %v (slots=%v)", found, err, probeSlots)
	}
	if len(probeSlots) != 2 || probeSlots[0] != geminiProbeSlot || probeSlots[1] != geminiProbeSlot+"-r1" {
		t.Fatalf("expected probe rotation, got %v", probeSlots)
	}
}
