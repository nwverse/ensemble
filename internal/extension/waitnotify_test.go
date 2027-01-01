package extension

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

type waitFixture struct {
	club   *core.Club
	space  *core.Space
	fg     *fakeGeminiActions
	acct   string
	watch  *waitWatch
	mu     sync.Mutex
	events []wire.AssistantEventParams
	alerts []notification
	evErr  error
	now    time.Time
}

func (fx *waitFixture) clock() time.Time {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.now
}

func (fx *waitFixture) advance(d time.Duration) {
	fx.mu.Lock()
	fx.now = fx.now.Add(d)
	fx.mu.Unlock()
}

func newWaitFixture(t *testing.T, card *provider.PendingAction, path string) *waitFixture {
	t.Helper()
	fx := &waitFixture{now: time.Now()}
	fx.fg = &fakeGeminiActions{
		sessions: []provider.RemoteSession{
			{ExternalID: "t_job", Title: "下载公开数据", Kind: protocol.KindTask, CanSend: true, LastActivityMs: fx.now.UnixMilli(), Ref: map[string]string{"status": "running"}},
		},
		messages: map[string][]provider.RemoteMessage{},
		card:     card,
	}
	fx.club = core.New(core.Options{Registry: provider.NewRegistry(fx.fg), FollowUps: []time.Duration{}, WatchLimit: -1})
	t.Cleanup(fx.club.Close)
	ctx := context.Background()
	space, err := fx.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	fx.space = space
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "gemini_tasks", Credential: "fixture-gemini-wait-cred"})
	if err != nil {
		t.Fatal(err)
	}
	fx.acct = acct.AccountID
	fx.watch = newWaitWatch(fx.club, func() eventFunc {
		return func(_ context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
			fx.mu.Lock()
			defer fx.mu.Unlock()
			if fx.evErr != nil {
				return wire.AssistantEventResult{}, fx.evErr
			}
			fx.events = append(fx.events, p)
			return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
		}
	}, func(_ context.Context, n notification) error {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		fx.alerts = append(fx.alerts, n)
		return nil
	})
	fx.watch.now = fx.clock
	fx.watch.setPath(path)
	return fx
}

func (fx *waitFixture) key() string { return core.SessionKey("gemini_tasks", fx.acct, "t_job") }

// status sets the remote session's status and syncs it in.
func (fx *waitFixture) status(t *testing.T, st string) {
	t.Helper()
	fx.fg.mu.Lock()
	fx.fg.sessions[0].Ref = map[string]string{"status": st}
	fx.fg.mu.Unlock()
	if err := fx.space.SyncAccount(context.Background(), fx.acct); err != nil {
		t.Fatal(err)
	}
}

func (fx *waitFixture) setCard(c *provider.PendingAction) {
	fx.fg.mu.Lock()
	fx.fg.card = c
	fx.fg.mu.Unlock()
}

func (fx *waitFixture) look() { fx.watch.evaluate(context.Background()) }

func (fx *waitFixture) counts() (int, int) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return len(fx.events), len(fx.alerts)
}

func downloadCard(fp string) *provider.PendingAction {
	return &provider.PendingAction{SessionID: "t_job", Kind: provider.ActionKindRunCommand, Title: "Run Command",
		Command: "curl -O https://example.com/data.csv", Summary: "下载公开数据 data.csv", AllowLabel: "Allow",
		DenyLabel: "Don't allow", Fingerprint: fp}
}

func TestWaitingWakesTheOriginConversationOnce(t *testing.T) {
	fx := newWaitFixture(t, downloadCard("gcf1_aaa"), "")
	fx.watch.origin(fx.key(), "conv_42", "todo_7")
	fx.status(t, "running")
	fx.look()
	if e, a := fx.counts(); e != 0 || a != 0 {
		t.Fatalf("running told: events=%d alerts=%d", e, a)
	}
	fx.status(t, "waiting")
	fx.look()
	fx.look()
	if e, a := fx.counts(); e != 1 || a != 0 {
		t.Fatalf("waiting: events=%d alerts=%d", e, a)
	}
	ev := fx.events[0]
	if ev.ConversationID != "conv_42" || ev.Severity != wire.AssistantEventSeverityWarning || ev.Key != waitEventKeyPrefix+fx.key() {
		t.Fatalf("event: %+v", ev)
	}
	if !strings.Contains(ev.Title, "下载公开数据") {
		t.Fatalf("title: %q", ev.Title)
	}
	body := ev.Body[strings.Index(ev.Body, "{"):]
	var got waitCard
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("body %q: %v", ev.Body, err)
	}
	if got.SessionKey != fx.key() || got.CardFingerprint != "gcf1_aaa" || got.SafeEligible == nil || *got.SafeEligible ||
		got.Summary == "" || got.TodoID != "todo_7" || got.Command == "" {
		t.Fatalf("card: %+v", got)
	}
	// Still the same card on later syncs: not told again, also after a restart of the watch.
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 1 {
		t.Fatalf("same card told again: %d", e)
	}
	// Handled (the session runs again), then a new card: told again.
	fx.setCard(nil)
	fx.status(t, "running")
	fx.look()
	fx.setCard(downloadCard("gcf1_bbb"))
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 2 {
		t.Fatalf("new card not told: %d", e)
	}
	if !strings.Contains(fx.events[1].Body, "gcf1_bbb") {
		t.Fatalf("second event: %s", fx.events[1].Body)
	}
}

func TestWaitingTheSameFingerprintIsNeverToldTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wait-notify.json")
	fx := newWaitFixture(t, downloadCard("gcf1_same"), path)
	fx.watch.origin(fx.key(), "conv_1", "")
	fx.status(t, "waiting")
	fx.look()
	// The session flickers to running and back with the very same card.
	fx.status(t, "running")
	fx.look()
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 1 {
		t.Fatalf("same fingerprint told %d times", e)
	}
	// A restarted watch reads what was told.
	w2 := newWaitWatch(fx.club, fx.watch.event, fx.watch.push)
	w2.now = fx.clock
	w2.setPath(path)
	w2.evaluate(context.Background())
	if e, a := fx.counts(); e != 1 || a != 0 {
		t.Fatalf("after restart: events=%d alerts=%d", e, a)
	}
}

func TestWaitingWithoutOriginAlertsThePhone(t *testing.T) {
	fx := newWaitFixture(t, downloadCard("gcf1_phone"), "")
	fx.status(t, "waiting")
	fx.look()
	fx.look()
	if e, a := fx.counts(); e != 0 || a != 1 {
		t.Fatalf("no origin: events=%d alerts=%d", e, a)
	}
	n := fx.alerts[0]
	if strings.Contains(n.Title+n.Body, "下载公开数据") || strings.Contains(n.Title+n.Body, "curl") {
		t.Fatalf("alert shows the chat: %+v", n)
	}
	// Not news: an old waiting session nobody handed work is left alone.
	fx2 := newWaitFixture(t, downloadCard("gcf1_old"), "")
	fx2.advance(waitWindow + time.Hour)
	fx2.status(t, "waiting")
	fx2.look()
	if e, a := fx2.counts(); e != 0 || a != 0 {
		t.Fatalf("old session: events=%d alerts=%d", e, a)
	}
}

func TestWaitingConversationGoneFallsBackToThePhone(t *testing.T) {
	fx := newWaitFixture(t, downloadCard("gcf1_gone"), "")
	fx.watch.origin(fx.key(), "conv_gone", "")
	fx.evErr = &ext.Error{Code: wire.AssistantErrorCodeNotFound, Message: "no such conversation"}
	fx.status(t, "waiting")
	fx.look()
	fx.look()
	if e, a := fx.counts(); e != 0 || a != 1 {
		t.Fatalf("gone: events=%d alerts=%d", e, a)
	}
}

func TestWaitingTransientFailureIsTriedAgain(t *testing.T) {
	fx := newWaitFixture(t, downloadCard("gcf1_retry"), "")
	fx.watch.origin(fx.key(), "conv_busy", "")
	fx.evErr = &ext.Error{Code: wire.AssistantErrorCodeAssistantOffline, Message: "offline"}
	fx.status(t, "waiting")
	fx.look()
	fx.look() // before the retry time: no second try
	fx.mu.Lock()
	fx.evErr = nil
	fx.mu.Unlock()
	fx.look()
	if e, a := fx.counts(); e != 0 || a != 0 {
		t.Fatalf("retried too soon: events=%d alerts=%d", e, a)
	}
	fx.advance(waitRetry + time.Second)
	fx.look()
	fx.look()
	if e, a := fx.counts(); e != 1 || a != 0 {
		t.Fatalf("after retry: events=%d alerts=%d", e, a)
	}
}

func TestWaitingWithoutACardIsToldOncePerEpisode(t *testing.T) {
	fx := newWaitFixture(t, nil, "")
	fx.watch.origin(fx.key(), "conv_9", "")
	fx.status(t, "waiting")
	fx.look()
	fx.look()
	if e, _ := fx.counts(); e != 1 {
		t.Fatalf("no card: %d", e)
	}
	if strings.Contains(fx.events[0].Body, "card_fingerprint") {
		t.Fatalf("fingerprint made up: %s", fx.events[0].Body)
	}
	// The card shows up later in the same episode: already told, not again.
	fx.setCard(downloadCard("gcf1_late"))
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 1 {
		t.Fatalf("late card told again: %d", e)
	}
	// A new episode with no card: told again.
	fx.setCard(nil)
	fx.status(t, "running")
	fx.look()
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 2 {
		t.Fatalf("new episode: %d", e)
	}
}

func TestWaitOriginKeepsTheConversationOnAnOlderHub(t *testing.T) {
	fx := newWaitFixture(t, nil, "")
	fx.watch.origin(fx.key(), "conv_a", "todo_a")
	fx.watch.origin(fx.key(), "", "")
	o := fx.watch.st.Origins[fx.key()]
	if o.ConversationID != "conv_a" || o.TodoID != "todo_a" {
		t.Fatalf("origin: %+v", o)
	}
}

func TestWaitEventKeyFitsTheLimit(t *testing.T) {
	ev := waitEvent(waitOrigin{ConversationID: "c"}, waitCard{SessionKey: strings.Repeat("k", 200), Provider: "gemini_tasks", Title: "t"})
	if n := len([]rune(ev.Key)); n > 128 {
		t.Fatalf("key %d chars", n)
	}
}

// End to end through the program: a send handed over by a conversation, then the session waits for a card: the hub
// gets an assistant.event for that conversation, once.
func TestWaitingTellsTheSendingConversationThroughTheHub(t *testing.T) {
	h, club, fg, acctID, kRun, _, _ := startGeminiActionEnv(t, nil)
	var mu sync.Mutex
	var got []wire.AssistantEventParams
	h.Answer("assistant.event", func(raw json.RawMessage) (any, error) {
		var p wire.AssistantEventParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
	})
	setControl(t, club, acctID, core.ControlAuto)
	raw, _ := json.Marshal(map[string]any{"session_key": kRun, "text": "下载公开数据"})
	var card wire.ConnectorDescribeResult
	if err := h.Call("connector.actions.describe", wire.ConnectorCallParams{Contribution: Connector, Name: toolSend, Args: raw,
		ConversationID: "conv_origin", OriginDeviceID: attendedOrigin}, &card); err != nil {
		t.Fatal(err)
	}
	var res wire.ConnectorCallResult
	if err := h.Call("connector.actions.do", wire.ConnectorDoParams{Contribution: Connector, Name: toolSend, Args: raw,
		RequestID: "r-wait-1", ConversationID: "conv_origin", OriginDeviceID: attendedOrigin}, &res); err != nil {
		t.Fatal(err)
	}
	fg.mu.Lock()
	fg.card = downloadCard("gcf1_e2e")
	fg.card.SessionID = "t_run"
	fg.sessions[0].Ref = map[string]string{"status": "waiting"}
	fg.sessions[0].LastActivityMs = time.Now().UnixMilli()
	fg.mu.Unlock()
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	if err := space.SyncAccount(context.Background(), acctID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = space.SyncAccount(context.Background(), acctID) // another change: still told once
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	var mine []wire.AssistantEventParams
	for _, e := range got {
		if e.ConversationID == "conv_origin" {
			mine = append(mine, e)
		}
	}
	if len(mine) != 1 || !strings.Contains(mine[0].Body, "gcf1_e2e") || !strings.Contains(mine[0].Body, kRun) {
		t.Fatalf("events: %+v", got)
	}
}

// Resolving a page card records the resolving conversation: the session's next card is told to it.
func TestWaitingAfterResolveTellsTheResolvingConversation(t *testing.T) {
	h, club, fg, acctID, _, kWait, _ := startGeminiActionEnv(t, nil)
	var mu sync.Mutex
	var got []wire.AssistantEventParams
	h.Answer("assistant.event", func(raw json.RawMessage) (any, error) {
		var p wire.AssistantEventParams
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
	})
	setControl(t, club, acctID, core.ControlAuto)
	space, _ := club.Space(context.Background(), core.DefaultSpace)
	setWait := func(c *provider.PendingAction) {
		fg.mu.Lock()
		fg.card = c
		for i := range fg.sessions {
			if fg.sessions[i].ExternalID == "t_wait" {
				fg.sessions[i].LastActivityMs = time.Now().UnixMilli()
				fg.sessions[i].Ref = map[string]string{"status": "waiting"}
			}
		}
		fg.mu.Unlock()
		if err := space.SyncAccount(context.Background(), acctID); err != nil {
			t.Fatal(err)
		}
	}
	first := downloadCard("gcf1_first")
	first.SessionID = "t_wait"
	setWait(first)
	raw, _ := json.Marshal(map[string]any{"session_key": kWait, "decision": "deny", "card_fingerprint": "gcf1_first"})
	var res wire.ConnectorCallResult
	if err := h.Call("connector.actions.do", wire.ConnectorDoParams{Contribution: Connector, Name: toolActionResolve, Args: raw,
		RequestID: "r-resolve-1", ConversationID: "conv_resolver", OriginDeviceID: attendedOrigin}, &res); err != nil {
		t.Fatal(err)
	}
	next := downloadCard("gcf1_next")
	next.SessionID = "t_wait"
	setWait(next)
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		found := false
		for _, e := range got {
			if e.ConversationID == "conv_resolver" && strings.Contains(e.Body, "gcf1_next") {
				found = true
			}
		}
		mu.Unlock()
		if found {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("next card not told to the resolving conversation: %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func gradleCard(fp, prompt string) *provider.PendingAction {
	return &provider.PendingAction{SessionID: "t_job", Kind: provider.ActionKindRunCommand, Title: "Run Command",
		Command: "./gradlew check assembleDebug --offline --no-daemon", Prompt: prompt,
		Summary: "Run Command: ./gradlew check assembleDebug --offline --no-daemon", AllowLabel: "Allow",
		DenyLabel: "Don't allow", Fingerprint: fp}
}

// The same command asked again in a later round (another repository, another turn) wakes the conversation again,
// whichever sign of a new round there is: work handed over, activity moved on, or out of waiting for a while.
func TestWaitingSameCommandAfterLeavingWaitingIsToldAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wait-notify.json")
	fx := newWaitFixture(t, gradleCard("gcf1_gradle", "在 xr-butler 里构建"), path)
	fx.watch.origin(fx.key(), "conv_1", "")
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 1 {
		t.Fatalf("first round: %d", e)
	}
	// 1. Handed work (a resolve or a send), then the identical card again.
	fx.watch.origin(fx.key(), "conv_1", "")
	fx.status(t, "running")
	fx.look()
	fx.status(t, "waiting")
	fx.look()
	fx.look()
	if e, _ := fx.counts(); e != 2 {
		t.Fatalf("after hand-off, same command told %d times, want 2", e)
	}
	// 2. Out of waiting longer than a flicker, nothing else.
	fx.status(t, "idle")
	fx.look()
	fx.advance(waitFlicker + time.Second)
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 3 {
		t.Fatalf("after a long pause, same command told %d times, want 3", e)
	}
	// 3. The session's activity moved on while it ran.
	fx.status(t, "running")
	fx.look()
	fx.fg.mu.Lock()
	fx.fg.sessions[0].LastActivityMs = fx.clock().Add(time.Minute).UnixMilli()
	fx.fg.mu.Unlock()
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 4 {
		t.Fatalf("after new activity, same command told %d times, want 4", e)
	}
	for i, ev := range fx.events {
		if !strings.Contains(ev.Body, "gcf1_gradle") || !strings.Contains(ev.Body, "./gradlew check") {
			t.Fatalf("event %d: %s", i, ev.Body)
		}
	}
	// The gcf1_ fingerprint told is the page's own, unchanged: resolve still checks it before clicking.
	var got waitCard
	body := fx.events[3].Body
	if err := json.Unmarshal([]byte(body[strings.Index(body, "{"):]), &got); err != nil || got.CardFingerprint != "gcf1_gradle" {
		t.Fatalf("card: %+v %v", got, err)
	}
}

func TestWaitingSameCommandWithAnotherPromptIsToldAgain(t *testing.T) {
	fx := newWaitFixture(t, gradleCard("gcf1_gradle", "在 xr-butler 里构建"), "")
	fx.watch.origin(fx.key(), "conv_1", "")
	fx.status(t, "waiting")
	fx.look()
	// A flicker with the same fingerprint (it hashes the command only) but other words around it: a new card.
	fx.setCard(gradleCard("gcf1_gradle", "在 persona-ios 里再构建一次"))
	fx.status(t, "running")
	fx.look()
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 2 {
		t.Fatalf("new prompt told %d times, want 2", e)
	}
	if !strings.Contains(fx.events[1].Body, "persona-ios") {
		t.Fatalf("second event lacks the new prompt: %s", fx.events[1].Body)
	}
	// The very same card flickering again: not told.
	fx.status(t, "running")
	fx.look()
	fx.status(t, "waiting")
	fx.look()
	if e, _ := fx.counts(); e != 2 {
		t.Fatalf("unchanged card after a flicker told again: %d", e)
	}
}

func TestWaitingOneRoundUnchangedIsToldOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wait-notify.json")
	fx := newWaitFixture(t, gradleCard("gcf1_gradle", "构建"), path)
	fx.watch.origin(fx.key(), "conv_1", "")
	fx.status(t, "waiting")
	for range 5 {
		fx.look()
		fx.advance(waitEvery)
	}
	w2 := newWaitWatch(fx.club, fx.watch.event, fx.watch.push)
	w2.now = fx.clock
	w2.setPath(path)
	w2.evaluate(context.Background())
	if e, a := fx.counts(); e != 1 || a != 0 {
		t.Fatalf("one round: events=%d alerts=%d", e, a)
	}
}

// A task that stopped before it was done is told once (no card to answer): the origin conversation hears what
// happened and that going on is the owner's to say; with no conversation the phone is alerted, without the chat.
func TestStoppedEarlyIsToldOnce(t *testing.T) {
	stop := func(fx *waitFixture) {
		fx.fg.mu.Lock()
		fx.fg.sessions[0].Ref = map[string]string{"status": "idle", "last_turn_error": protocol.TurnStoppedEarly}
		fx.fg.mu.Unlock()
		if err := fx.space.SyncAccount(context.Background(), fx.acct); err != nil {
			t.Fatal(err)
		}
	}
	fx := newWaitFixture(t, nil, "")
	fx.watch.origin(fx.key(), "conv_42", "todo_7")
	fx.status(t, "running")
	fx.look()
	stop(fx)
	fx.look()
	fx.look()
	if e, a := fx.counts(); e != 1 || a != 0 {
		t.Fatalf("events=%d alerts=%d", e, a)
	}
	ev := fx.events[0]
	if !strings.Contains(ev.Title, "没做完就停下了") || ev.State != "waiting" || !strings.Contains(ev.ActionHint, "不要自行续跑") ||
		!strings.Contains(ev.Body, `"kind":"stopped_early"`) {
		t.Fatalf("event = %+v", ev)
	}

	phone := newWaitFixture(t, nil, "")
	phone.status(t, "running")
	stop(phone)
	phone.look()
	if e, a := phone.counts(); e != 0 || a != 1 || !strings.Contains(phone.alerts[0].Title, "没做完就停下了") ||
		strings.Contains(phone.alerts[0].Body, "下载公开数据") {
		t.Fatalf("phone: events=%d alerts=%+v", e, phone.alerts)
	}
}
