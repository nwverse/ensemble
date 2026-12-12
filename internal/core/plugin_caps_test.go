package core

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// capsFake is a provider whose Go type has the start, interrupt, models, watch, history and live_state interfaces,
// but which declares (provider.CapabilityDeclarer) only the capabilities in declared. It is how an out-of-process
// plugin's proxy looks to the core: every interface, and a handshake that names a few. The core must behave as if
// an undeclared interface were absent, and it counts every call so a test can see that it never reached one.
type capsFake struct {
	declared []provider.Capability

	mu         sync.Mutex
	history    bool // WantsHistory's answer
	sends      int
	histories  [][]provider.Turn // sc.History of each send
	created    int
	interrupts int
	models     int
	watches    int
	lives      int
	watched    chan struct{} // receives once per Watch call
}

func newCapsFake(declared ...provider.Capability) *capsFake {
	return &capsFake{declared: declared, history: true, watched: make(chan struct{}, 16)}
}

// allCaps is every capability capsFake's type has.
var allCaps = []provider.Capability{provider.CapStart, provider.CapInterrupt, provider.CapModels, provider.CapWatch,
	provider.CapHistory, provider.CapLiveState}

var (
	_ provider.SessionCreator     = (*capsFake)(nil)
	_ provider.Interrupter        = (*capsFake)(nil)
	_ provider.ModelLister        = (*capsFake)(nil)
	_ provider.Watcher            = (*capsFake)(nil)
	_ provider.HistoryWanter      = (*capsFake)(nil)
	_ provider.LiveStater         = (*capsFake)(nil)
	_ provider.CapabilityDeclarer = (*capsFake)(nil)
)

func (f *capsFake) Name() string                        { return "capfake" }
func (f *capsFake) Connection() string                  { return protocol.ConnectionServer }
func (f *capsFake) Capabilities() []provider.Capability { return slices.Clone(f.declared) }

func (f *capsFake) Verify(context.Context, string) (provider.RemoteAccount, error) {
	return provider.RemoteAccount{ExternalAccountID: "cap-1", Alias: "Caps"}, nil
}

func (f *capsFake) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	return []provider.RemoteSession{{ExternalID: "main", Title: "Main", Kind: protocol.KindMain, CanSend: true,
		LastActivityMs: 1_800_000_000_000}}, nil
}

func (f *capsFake) ListMessages(context.Context, string, provider.SessionRef, provider.ListOptions) (provider.RemotePage, error) {
	return provider.RemotePage{}, nil
}

func (f *capsFake) Send(_ context.Context, _ string, _ provider.SessionRef, msg provider.Outgoing, sc provider.SendContext) (provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends++
	f.histories = append(f.histories, slices.Clone(sc.History))
	n := int64(f.sends)
	return provider.SendResult{Status: provider.Sent, Messages: []provider.RemoteMessage{
		{ExternalID: msg.ClientID + "-u", Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock(msg.Text)},
			CreateTimeMs: 1_800_000_000_000 + 2*n, Position: 2 * n},
		{ExternalID: msg.ClientID + "-a", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("ack: " + msg.Text)},
			CreateTimeMs: 1_800_000_000_001 + 2*n, Position: 2*n + 1},
	}}, nil
}

func (f *capsFake) CreateSession(_ context.Context, _ string, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created++
	return provider.RemoteSession{ExternalID: "new", Title: title, Kind: protocol.KindMain, CanSend: true,
			LastActivityMs: 1_800_000_000_100},
		provider.SendResult{Status: provider.Sent, Messages: []provider.RemoteMessage{{ExternalID: "new-u",
			Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock(text)}, CreateTimeMs: 1_800_000_000_100}}}, nil
}

func (f *capsFake) Interrupt(context.Context, string, provider.SessionRef) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupts++
	return nil
}

func (f *capsFake) ListModels(context.Context, string) (provider.ModelCatalog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.models++
	return provider.ModelCatalog{Current: "m-small", Models: []provider.ModelOption{{ID: "m-small", Name: "Small", Current: true},
		{ID: "m-large", Name: "Large"}}}, nil
}

func (f *capsFake) Watch(context.Context, string, provider.SessionRef, func(provider.WatchEvent) bool) error {
	f.mu.Lock()
	f.watches++
	f.mu.Unlock()
	f.watched <- struct{}{}
	return nil
}

func (f *capsFake) WantsHistory() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.history
}

func (f *capsFake) LiveState(context.Context, string, provider.SessionRef) (provider.LiveState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lives++
	return provider.LiveState{Running: true}, nil
}

// counts reads a counter under the fake's lock.
func (f *capsFake) counts() (sends, created, interrupts, models, watches, lives int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sends, f.created, f.interrupts, f.models, f.watches, f.lives
}

func (f *capsFake) lastHistory() []provider.Turn {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.histories) == 0 {
		return nil
	}
	return f.histories[len(f.histories)-1]
}

// capsClub is a club with f registered, an account paired with it, and its main session's key. The watch limit is
// short and the follow-ups are off, so a test sees only what a send itself starts.
func capsClub(t *testing.T, f *capsFake) (*Club, *Space, protocol.Account, string) {
	t.Helper()
	clk := &clock{t: time.UnixMilli(1_800_000_000_000)}
	club := New(Options{Version: "test", Registry: provider.NewRegistry(f), Now: clk.Now, FollowUps: []time.Duration{},
		WatchLimit: time.Second})
	t.Cleanup(club.Close)
	space, err := club.Space(context.Background(), DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(context.Background(), protocol.AddAccountParams{Provider: f.Name(), Credential: "caps-credential-0001"})
	if err != nil {
		t.Fatal(err)
	}
	return club, space, acct, SessionKey(f.Name(), acct.AccountID, "main")
}

// A provider that has an interface but does not declare its capability is treated as not having it: the core never
// calls it, and answers as it does for a provider without the interface.
func TestUndeclaredCapabilitiesAreNotUsed(t *testing.T) {
	ctx := context.Background()
	f := newCapsFake(provider.CapLiveState)
	club, space, acct, main := capsClub(t, f)

	if got := provider.Describe(f).Capabilities; !slices.Equal(got, []provider.Capability{provider.CapLiveState}) {
		t.Fatalf("described capabilities: %v", got)
	}

	// start
	if space.CanStart(f.Name()) {
		t.Fatal("CanStart with start undeclared")
	}
	_, err := space.StartSession(ctx, protocol.StartSessionParams{AccountID: acct.AccountID, Text: "hi"})
	if protocol.CodeOf(err) != protocol.CodeUnsupported || reason(err) != protocol.ReasonProviderUnavailable {
		t.Fatalf("start with start undeclared: %v", err)
	}

	// interrupt
	err = space.InterruptSession(ctx, protocol.SessionParams{SessionKey: main})
	if protocol.CodeOf(err) != protocol.CodeUnsupported || reason(err) != protocol.ReasonProviderUnavailable {
		t.Fatalf("interrupt with interrupt undeclared: %v", err)
	}

	// models: neither the pairing's sync nor a forced one asks, and the owner's refresh is unsupported
	if err := space.SyncAccount(ctx, acct.AccountID); err != nil {
		t.Fatal(err)
	}
	if space.SupportsModels(f.Name()) {
		t.Fatal("SupportsModels with models undeclared")
	}
	if _, err := space.RefreshAccountModels(ctx, protocol.AccountParams{AccountID: acct.AccountID}); protocol.CodeOf(err) != protocol.CodeUnsupported {
		t.Fatalf("model refresh with models undeclared: %v", err)
	}

	// history and watch: two sends, the second after the first's messages are stored; neither is given history,
	// and no watch is opened after either (WantsHistory answers true, which would otherwise also skip the watch)
	for i, text := range []string{"one", "two"} {
		if _, err := space.Send(ctx, protocol.SendParams{SessionKey: main, ClientID: uuid(i + 1), Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if h := f.lastHistory(); len(h) != 0 {
		t.Fatalf("history passed with history undeclared: %+v", h)
	}

	// live_state is declared, and used
	if live, err := space.Live(ctx, protocol.SessionParams{SessionKey: main}); err != nil || !live.Supported || !live.Running {
		t.Fatalf("live with live_state declared: %+v %v", live, err)
	}

	club.Close() // waits for every goroutine a send started, so a watch would have been called by now
	sends, created, interrupts, models, watches, lives := f.counts()
	if sends != 2 || created != 0 || interrupts != 0 || models != 0 || watches != 0 || lives != 1 {
		t.Fatalf("calls: sends=%d created=%d interrupts=%d models=%d watches=%d lives=%d",
			sends, created, interrupts, models, watches, lives)
	}
}

// The same provider declaring everything it has: each capability is used.
func TestDeclaredCapabilitiesAreUsed(t *testing.T) {
	ctx := context.Background()
	f := newCapsFake(allCaps...)
	f.history = false // a provider that keeps its transcript: the core watches for the reply after a send
	club, space, acct, main := capsClub(t, f)

	if got := provider.Describe(f).Capabilities; len(got) != len(allCaps)-1 || slices.Contains(got, provider.CapHistory) {
		// history is declared but switched off by WantsHistory=false, so it is not effective
		t.Fatalf("described capabilities: %v", got)
	}

	// models: the pairing's sync read the catalog
	if !space.SupportsModels(f.Name()) {
		t.Fatal("SupportsModels with models declared")
	}
	if _, _, _, models, _, _ := f.counts(); models == 0 {
		t.Fatal("the sync did not read the models")
	}
	if _, err := space.RefreshAccountModels(ctx, protocol.AccountParams{AccountID: acct.AccountID}); err != nil {
		t.Fatalf("model refresh: %v", err)
	}

	// watch: a send opens one
	if _, err := space.Send(ctx, protocol.SendParams{SessionKey: main, ClientID: uuid(1), Text: "one"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.watched:
	case <-time.After(5 * time.Second):
		t.Fatal("no watch after a send with watch declared")
	}

	// history: a provider that wants it gets the stored turns
	f.mu.Lock()
	f.history = true
	f.mu.Unlock()
	if _, err := space.Send(ctx, protocol.SendParams{SessionKey: main, ClientID: uuid(2), Text: "two"}); err != nil {
		t.Fatal(err)
	}
	if h := f.lastHistory(); len(h) == 0 {
		t.Fatal("no history passed with history declared")
	}

	// start and interrupt
	if !space.CanStart(f.Name()) {
		t.Fatal("CanStart with start declared")
	}
	// A repository or branch is refused by a provider that cannot start in one, before anything is created.
	if _, err := space.StartSession(ctx, protocol.StartSessionParams{AccountID: acct.AccountID, Text: "hi", Repo: "o/r"}); err == nil {
		t.Fatal("a start in a repository was not refused by a provider without StartsWithRepo")
	}
	if _, err := space.StartSession(ctx, protocol.StartSessionParams{AccountID: acct.AccountID, Text: "hi", Branch: "main"}); err == nil {
		t.Fatal("a branch without a repository was not refused")
	}
	started, err := space.StartSession(ctx, protocol.StartSessionParams{AccountID: acct.AccountID, Text: "hi", Title: "New"})
	if err != nil || !started.CanSend {
		t.Fatalf("start: %+v %v", started, err)
	}
	if err := space.InterruptSession(ctx, protocol.SessionParams{SessionKey: main}); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if live, err := space.Live(ctx, protocol.SessionParams{SessionKey: main}); err != nil || !live.Supported {
		t.Fatalf("live: %+v %v", live, err)
	}

	club.Close()
	sends, created, interrupts, models, watches, lives := f.counts()
	if sends != 2 || created != 1 || interrupts != 1 || models < 2 || watches != 1 || lives != 1 {
		t.Fatalf("calls: sends=%d created=%d interrupts=%d models=%d watches=%d lives=%d",
			sends, created, interrupts, models, watches, lives)
	}
}
