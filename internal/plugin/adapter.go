package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

// Restart backoff: after a program failed to start, or died before answering anything, the next start waits
// backoffBase, doubling up to backoffMax. Variables so that tests can shorten them.
var (
	backoffBase = time.Second
	backoffMax  = time.Minute
)

// Adapter is a running plugin as a provider.Provider. It implements every capability interface a plugin may have
// (QuotaReader, SendConfirmer, LiveStater, TurnStater, Interrupter, SessionCreator, SessionCreatorWithOptions,
// ModelLister, HistoryWanter, CredentialRefresher) plus provider.CapabilityDeclarer (only the capabilities the
// handshake declared that are in pluginsdk.PluginCapabilities and not InProcessOnly; start_options is offered iff
// start is), provider.Describer (Origin plugin, label, version, protocol version) and io.Closer.
//
// If its program dies, the next call starts it again (and does the handshake again); a program that keeps failing
// is started again no sooner than its backoff allows, and calls meanwhile fail at once with a retryable
// UNAVAILABLE refusal. A program that comes back under another name or with other capabilities is not used again
// until Ensemble restarts: the core decided what to offer the owner from the first handshake.
type Adapter struct {
	name string
	spec *Spec // nil for NewConn: nothing to start again
	opts Options
	log  *slog.Logger

	// From the first handshake, never changed.
	label           string
	version         string
	hint            string
	protocolVersion int
	caps            []provider.Capability

	mu       sync.Mutex // guards what follows; never held while a program starts
	cur      *instance
	starting *startRun // the restart in progress, nil when none
	gen      uint64    // bumped by Close: a restart begun before it is discarded
	failures int       // consecutive failed starts, and programs that died before answering anything
	nextTry  time.Time // no start before this
	broken   bool      // a restarted program changed its name or capabilities
}

// startRun is one restart of the program. Every call that finds the program dead waits for the same run; its
// outcome is set before done is closed.
type startRun struct {
	done   chan struct{}
	cancel context.CancelFunc // ends the start (Close)
	in     *instance
	err    error
}

// instance is one connection to the plugin (and its program, for a started plugin).
type instance struct {
	conn     *rpcConn
	proc     *process // nil for NewConn
	answered atomic.Bool
}

// handshake is what initialize settled.
type handshake struct {
	result pluginsdk.InitializeResult
	caps   []provider.Capability
}

// Compile-time checks: the Adapter has every interface a plugin's capability may need.
var (
	_ provider.Provider                  = (*Adapter)(nil)
	_ provider.QuotaReader               = (*Adapter)(nil)
	_ provider.SendConfirmer             = (*Adapter)(nil)
	_ provider.LiveStater                = (*Adapter)(nil)
	_ provider.TurnStater                = (*Adapter)(nil)
	_ provider.Interrupter               = (*Adapter)(nil)
	_ provider.SessionCreator            = (*Adapter)(nil)
	_ provider.SessionCreatorWithOptions = (*Adapter)(nil)
	_ provider.ModelLister               = (*Adapter)(nil)
	_ provider.HistoryWanter             = (*Adapter)(nil)
	_ provider.CredentialRefresher       = (*Adapter)(nil)
	_ provider.CapabilityDeclarer        = (*Adapter)(nil)
	_ provider.Describer                 = (*Adapter)(nil)
	_ io.Closer                          = (*Adapter)(nil)
)

// Start runs the plugin's program, does the handshake and returns its provider. The program outlives ctx, which
// bounds only the start (and the handshake, within Options.StartTimeout); Close stops it.
func Start(ctx context.Context, spec Spec, opts Options) (*Adapter, error) {
	if err := validate(spec); err != nil {
		return nil, err
	}
	opts = opts.normalized()
	a := &Adapter{name: spec.Manifest.Name, spec: &spec, opts: opts, log: opts.Log.With("plugin", spec.Manifest.Name)}
	in, hs, err := a.startProgram(ctx)
	if err != nil {
		return nil, err
	}
	a.adopt(in, hs)
	return a, nil
}

// NewConn is Start's handshake over an already-open connection (tests, and an in-process plugin): no program. When
// the connection ends, calls fail with UNAVAILABLE; it is never opened again.
func NewConn(ctx context.Context, name string, conn io.ReadWriteCloser, opts Options) (*Adapter, error) {
	if !provider.ValidName(name) {
		return nil, fmt.Errorf("plugin: %q is not a valid provider name", clipBytes(name, 64))
	}
	opts = opts.normalized()
	a := &Adapter{name: name, opts: opts, log: opts.Log.With("plugin", name)}
	c := newRPCConn(name, a.log, opts.CallTimeout, conn, conn, nil, conn.Close)
	in := &instance{conn: c}
	hs, err := a.handshake(ctx, c)
	if err != nil {
		c.end(errors.New("the handshake failed"))
		return nil, err
	}
	a.adopt(in, hs)
	return a, nil
}

func (a *Adapter) adopt(in *instance, hs handshake) {
	a.label = clipRunes(hs.result.Label, maxTitle)
	a.version = clipRunes(hs.result.Version, maxShort)
	a.hint = clipRunes(hs.result.CredentialHint, maxDescription)
	a.protocolVersion = hs.result.ProtocolVersion
	a.caps = hs.caps
	a.cur = in
}

// startProgram launches the program and does the handshake; on failure the program is stopped.
func (a *Adapter) startProgram(ctx context.Context) (*instance, handshake, error) {
	p, err := launch(*a.spec, a.opts, a.log)
	if err != nil {
		return nil, handshake{}, err
	}
	in := &instance{conn: p.conn(a.name, a.opts, a.log), proc: p}
	hs, err := a.handshake(ctx, in.conn)
	if err != nil {
		in.conn.end(errors.New("the handshake failed"))
		p.kill()
		return nil, handshake{}, err
	}
	return in, hs, nil
}

// handshake calls initialize within StartTimeout and checks the answer: a protocol version the host offered, the
// expected name, and the capabilities filtered to what a plugin may have.
func (a *Adapter) handshake(ctx context.Context, c *rpcConn) (handshake, error) {
	ctx, cancel := context.WithTimeout(ctx, a.opts.StartTimeout)
	defer cancel()
	var versions []int
	for v := pluginsdk.MinProtocolVersion; v <= pluginsdk.ProtocolVersion; v++ {
		versions = append(versions, v)
	}
	var res pluginsdk.InitializeResult
	err := c.call(ctx, pluginsdk.MethodInitialize, "", pluginsdk.InitializeParams{
		ProtocolVersions: versions,
		Host:             "ensemble",
		HostVersion:      a.opts.HostVersion,
	}, &res)
	if err != nil {
		if provider.IsRefusal(err) {
			// A refusal says nothing about the protocol; the handshake failed all the same.
			return handshake{}, fmt.Errorf("plugin %s: initialize: %w", a.name, err)
		}
		return handshake{}, err
	}
	if !slices.Contains(versions, res.ProtocolVersion) {
		return handshake{}, fmt.Errorf("plugin %s: the plugin chose protocol version %d; this host speaks %v", a.name, res.ProtocolVersion, versions)
	}
	if res.Name != a.name {
		return handshake{}, fmt.Errorf("plugin %s: %w: %q", a.name, errNameChanged, clipBytes(res.Name, 64))
	}
	return handshake{result: res, caps: a.filterCaps(res.Capabilities)}, nil
}

// filterCaps keeps the declared capabilities a plugin may have: those in pluginsdk.PluginCapabilities that the core
// knows and that are not InProcessOnly. A capability only a built-in provider may have is dropped with a warning (the
// plugin asked for something it will not get); a name the core does not know is ignored, as the protocol promises,
// so that a plugin can declare a newer capability to a host that predates it. start_options comes with start: a
// plugin's start_session always takes the options.
func (a *Adapter) filterCaps(declared []string) []provider.Capability {
	var caps []provider.Capability
	for _, name := range declared {
		c := provider.Capability(name)
		info, known := provider.Lookup(c)
		switch {
		case !known:
			a.log.Debug("plugin: unknown capability ignored", "capability", clipBytes(name, 64))
		case info.InProcessOnly:
			a.log.Warn("plugin: capability refused: only a provider built into Ensemble may have it", "capability", name)
		case !slices.Contains(pluginsdk.PluginCapabilities, name):
			a.log.Warn("plugin: capability refused: a plugin may not declare it", "capability", name)
		case !slices.Contains(caps, c):
			caps = append(caps, c)
		}
	}
	if slices.Contains(caps, provider.CapStart) {
		caps = append(caps, provider.CapStartOptions)
	}
	// The catalog's order, whatever the plugin's: the same order provider.Describe lists them in, and a restarted
	// plugin's set compares equal however it orders its declaration.
	catalog := provider.Catalog()
	pos := func(c provider.Capability) int {
		return slices.IndexFunc(catalog, func(ci provider.CapabilityInfo) bool { return ci.Capability == c })
	}
	slices.SortFunc(caps, func(x, y provider.Capability) int { return pos(x) - pos(y) })
	return caps
}

// backoff is how long to wait before the next start after n consecutive failures: none after the first (a program
// that died once is started again at the next call), then backoffBase doubling up to backoffMax.
func backoff(n int) time.Duration {
	if n <= 1 {
		return 0
	}
	if n-2 >= 30 {
		return backoffMax
	}
	return min(backoffBase<<(n-2), backoffMax)
}

func unavailable(retryable bool) error {
	return &provider.Error{Code: provider.CodeUnavailable, Retryable: retryable}
}

// get is the live instance, starting the program again when it died and its backoff allows.
//
// A restart runs once however many calls need it, in the background, bounded by Options.StartTimeout and by
// nothing of the callers': a caller whose ctx ends while it waits gets a retryable UNAVAILABLE refusal (its call
// never reached the plugin) and the restart goes on for the others. So a caller's short deadline never fails a start,
// and never counts toward the backoff.
func (a *Adapter) get(ctx context.Context) (*instance, error) {
	a.mu.Lock()
	if a.broken {
		a.mu.Unlock()
		return nil, unavailable(false)
	}
	if in := a.cur; in != nil {
		if in.conn.alive() {
			a.mu.Unlock()
			return in, nil
		}
		a.cur = nil
		go in.reap()
		if in.answered.Load() {
			a.failures = 0
		}
		a.failures++
		a.nextTry = time.Now().Add(backoff(a.failures))
		a.log.Warn("plugin: the connection ended", "reason", in.conn.reason(in.conn.err))
	}
	if a.spec == nil {
		a.mu.Unlock()
		return nil, unavailable(false)
	}
	run := a.starting
	if run == nil {
		if wait := time.Until(a.nextTry); wait > 0 {
			a.mu.Unlock()
			return nil, &provider.Error{Code: provider.CodeUnavailable, Retryable: true, RetryAfter: wait}
		}
		sctx, cancel := context.WithTimeout(context.Background(), a.opts.StartTimeout)
		run = &startRun{done: make(chan struct{}), cancel: cancel}
		a.starting = run
		go a.restart(sctx, run, a.gen)
	}
	a.mu.Unlock()
	select {
	case <-run.done:
		return run.in, run.err
	case <-ctx.Done():
		return nil, unavailable(true)
	}
}

// restart starts the program again for run, then settles the outcome under a.mu: the new instance, or a failure
// counted toward the backoff. A restart Close overtook (gen changed) is discarded and counts for nothing.
func (a *Adapter) restart(ctx context.Context, run *startRun, gen uint64) {
	defer run.cancel()
	in, hs, err := a.startProgram(ctx)
	a.mu.Lock()
	defer func() {
		if a.starting == run {
			a.starting = nil
		}
		a.mu.Unlock()
		close(run.done)
	}()
	if a.gen != gen {
		if err == nil {
			in.conn.end(errors.New("the plugin was closed"))
			go in.proc.kill()
		}
		run.err = unavailable(true)
		return
	}
	if err == nil && !slices.Equal(hs.caps, a.caps) {
		in.conn.end(errors.New("the plugin's capabilities changed"))
		go in.proc.kill()
		a.broken = true
		a.log.Error("plugin: the restarted plugin declares other capabilities; it is not used until Ensemble restarts",
			"before", a.caps, "after", hs.caps)
		run.err = unavailable(false)
		return
	}
	if err != nil {
		if errors.Is(err, errNameChanged) {
			a.broken = true
			a.log.Error("plugin: the restarted plugin answers under another name; it is not used until Ensemble restarts")
			run.err = unavailable(false)
			return
		}
		a.failures++
		a.nextTry = time.Now().Add(backoff(a.failures))
		a.log.Warn("plugin: restart failed", "err", err, "next_try_in", backoff(a.failures))
		run.err = unavailable(true)
		return
	}
	a.log.Info("plugin: restarted")
	a.cur = in
	run.in = in
}

// reap stops what is left of an instance whose connection ended.
func (in *instance) reap() {
	if in.proc != nil {
		in.proc.kill()
	}
}

// call calls method on the live instance. A call that reached the plugin and got an answer (a result or a
// refusal) marks the instance healthy, resetting the restart backoff.
func (a *Adapter) call(ctx context.Context, method, credential string, params, result any) error {
	in, err := a.get(ctx)
	if err != nil {
		return err
	}
	err = in.conn.call(ctx, method, credential, params, result)
	if err == nil || provider.IsRefusal(err) {
		in.answered.Store(true)
	}
	return err
}

// offers says whether the handshake declared c.
func (a *Adapter) offers(c provider.Capability) bool { return slices.Contains(a.caps, c) }

// require refuses a call for a capability the plugin did not declare, without calling it.
func (a *Adapter) require(c provider.Capability) error {
	if !a.offers(c) {
		return unavailable(false)
	}
	return nil
}

// Close stops the plugin: "shutdown" (at most shutdownWait), then its stdin is closed, then it has exitWait to exit
// before it is killed. A started plugin's next call starts its program again (provider.Registry.Close relies on
// that); a NewConn plugin stays closed.
//
// A restart in progress is canceled and its program stopped; Close waits for that at most shutdownWait+exitWait, and
// never for the restart's whole StartTimeout.
func (a *Adapter) Close() error {
	a.mu.Lock()
	in := a.cur
	a.cur = nil
	a.failures = 0
	a.nextTry = time.Time{}
	a.gen++
	run := a.starting
	a.starting = nil
	a.mu.Unlock()
	if run != nil {
		run.cancel()
		t := time.NewTimer(shutdownWait + exitWait)
		select {
		case <-run.done:
		case <-t.C:
		}
		t.Stop()
	}
	if in == nil {
		return nil
	}
	if in.conn.alive() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
		_ = in.conn.call(ctx, pluginsdk.MethodShutdown, "", nil, nil)
		cancel()
	}
	in.conn.shutWrite()
	if in.proc != nil {
		in.proc.stop()
	}
	in.conn.end(errors.New("the plugin was closed"))
	return nil
}

// Name is the manifest's name.
func (a *Adapter) Name() string { return a.name }

// Connection is always protocol.ConnectionServer: a plugin never drives the owner's browser, so it never enters the
// browser gate.
func (a *Adapter) Connection() string { return protocol.ConnectionServer }

// Capabilities are the capabilities the handshake declared that a plugin may have.
func (a *Adapter) Capabilities() []provider.Capability { return slices.Clone(a.caps) }

// Describe says the provider is a plugin, with its label, version and protocol version, and, for a started plugin,
// how its program is confined (SandboxLandlock or SandboxNone; "" for NewConn, which runs no program).
func (a *Adapter) Describe() provider.Descriptor {
	sandbox := ""
	if a.spec != nil {
		sandbox = sandboxKind()
	}
	return provider.Descriptor{
		Sandbox:         sandbox,
		Name:            a.name,
		Label:           a.label,
		Connection:      protocol.ConnectionServer,
		Origin:          provider.OriginPlugin,
		Version:         a.version,
		ProtocolVersion: a.protocolVersion,
		Capabilities:    a.Capabilities(),
	}
}

// CredentialHint tells the owner what to paste when pairing an account ("" when the plugin did not say).
func (a *Adapter) CredentialHint() string { return a.hint }

// WantsHistory says whether the plugin declared history: it keeps no transcript, and each send carries the stored
// turns.
func (a *Adapter) WantsHistory() bool { return a.offers(provider.CapHistory) }

// Verify asks who credential belongs to.
func (a *Adapter) Verify(ctx context.Context, credential string) (provider.RemoteAccount, error) {
	var r pluginsdk.Account
	if err := a.call(ctx, pluginsdk.MethodVerify, credential, pluginsdk.CredentialParams{Credential: credential}, &r); err != nil {
		return provider.RemoteAccount{}, err
	}
	return account(r)
}

// ListSessions lists the account's sessions.
func (a *Adapter) ListSessions(ctx context.Context, credential string) ([]provider.RemoteSession, error) {
	var r pluginsdk.SessionsResult
	if err := a.call(ctx, pluginsdk.MethodListSessions, credential, pluginsdk.CredentialParams{Credential: credential}, &r); err != nil {
		return nil, err
	}
	return sessions(r.Sessions), nil
}

// ListMessages reads a session's most recent messages (opts.Limit; Known and Partial are for built-in providers).
func (a *Adapter) ListMessages(ctx context.Context, credential string, s provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	var r pluginsdk.MessagesResult
	p := pluginsdk.ListMessagesParams{Credential: credential, Session: toWireRef(s), Limit: max(opts.Limit, 0)}
	if err := a.call(ctx, pluginsdk.MethodListMessages, credential, p, &r); err != nil {
		return provider.RemotePage{}, err
	}
	return provider.RemotePage{Messages: messages(r.Messages)}, nil
}

// Send sends one message. Only the plugin's explicit refusal is a refusal; any other failure leaves it unconfirmed.
func (a *Adapter) Send(ctx context.Context, credential string, s provider.SessionRef, msg provider.Outgoing, sc provider.SendContext) (provider.SendResult, error) {
	p := pluginsdk.SendParams{Credential: credential, Session: toWireRef(s), ClientID: msg.ClientID, Text: msg.Text, Model: msg.Model}
	if a.WantsHistory() {
		for _, t := range sc.History {
			p.History = append(p.History, pluginsdk.Turn{Role: t.Role, Text: t.Text})
		}
	}
	var r pluginsdk.SendResult
	if err := a.call(ctx, pluginsdk.MethodSend, credential, p, &r); err != nil {
		return provider.SendResult{}, err
	}
	return sendResult(r), nil
}

// ReadQuota reads the account's allowance (quota).
func (a *Adapter) ReadQuota(ctx context.Context, credential string) ([]provider.QuotaReading, error) {
	if err := a.require(provider.CapQuota); err != nil {
		return nil, err
	}
	var r pluginsdk.QuotaResult
	if err := a.call(ctx, pluginsdk.MethodReadQuota, credential, pluginsdk.CredentialParams{Credential: credential}, &r); err != nil {
		return nil, err
	}
	return quota(r.Quota), nil
}

// ConfirmSend asks, read-only, whether an unconfirmed send arrived (confirm_send). An answer the host cannot read is
// unknown.
func (a *Adapter) ConfirmSend(ctx context.Context, credential string, s provider.SessionRef, clientID string) (provider.Confirmation, error) {
	if err := a.require(provider.CapConfirmSend); err != nil {
		return provider.Confirmation{}, err
	}
	var r pluginsdk.Confirmation
	p := pluginsdk.ConfirmSendParams{Credential: credential, Session: toWireRef(s), ClientID: clientID}
	if err := a.call(ctx, pluginsdk.MethodConfirmSend, credential, p, &r); err != nil {
		return provider.Confirmation{}, err
	}
	return confirmation(r), nil
}

// LiveState says whether the agent is working on the session (live_state).
func (a *Adapter) LiveState(ctx context.Context, credential string, s provider.SessionRef) (provider.LiveState, error) {
	if err := a.require(provider.CapLiveState); err != nil {
		return provider.LiveState{}, err
	}
	var r pluginsdk.LiveState
	if err := a.call(ctx, pluginsdk.MethodLiveState, credential, pluginsdk.SessionParams{Credential: credential, Session: toWireRef(s)}, &r); err != nil {
		return provider.LiveState{}, err
	}
	return provider.LiveState{Running: r.Running, Composing: r.Composing}, nil
}

// TurnState is the session's turn state (turn_state).
func (a *Adapter) TurnState(ctx context.Context, credential string, s provider.SessionRef) (provider.TurnState, error) {
	if err := a.require(provider.CapTurnState); err != nil {
		return provider.TurnState{}, err
	}
	var r pluginsdk.TurnState
	if err := a.call(ctx, pluginsdk.MethodTurnState, credential, pluginsdk.SessionParams{Credential: credential, Session: toWireRef(s)}, &r); err != nil {
		return provider.TurnState{}, err
	}
	return turnState(r), nil
}

// Interrupt stops the turn the agent is working on (interrupt).
func (a *Adapter) Interrupt(ctx context.Context, credential string, s provider.SessionRef) error {
	if err := a.require(provider.CapInterrupt); err != nil {
		return err
	}
	return a.call(ctx, pluginsdk.MethodInterrupt, credential, pluginsdk.SessionParams{Credential: credential, Session: toWireRef(s)}, nil)
}

// CreateSession opens a session with its first message (start).
func (a *Adapter) CreateSession(ctx context.Context, credential string, title, text string) (provider.RemoteSession, provider.SendResult, error) {
	return a.start(ctx, pluginsdk.StartParams{Credential: credential, Title: title, Text: text})
}

// CreateSessionWithOptions opens a session with its first message, with a title and a model (start).
func (a *Adapter) CreateSessionWithOptions(ctx context.Context, credential string, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	return a.start(ctx, pluginsdk.StartParams{Credential: credential, Title: opts.Title, Text: text, Model: opts.Model})
}

// start calls start_session. An answer that names no usable session is START_UNCONFIRMED: the first message may
// have gone, and starting again could start it twice.
func (a *Adapter) start(ctx context.Context, p pluginsdk.StartParams) (provider.RemoteSession, provider.SendResult, error) {
	if err := a.require(provider.CapStart); err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	var r pluginsdk.StartResult
	if err := a.call(ctx, pluginsdk.MethodStartSession, p.Credential, p, &r); err != nil {
		return provider.RemoteSession{}, provider.SendResult{}, err
	}
	rs, ok := session(r.Session)
	if !ok {
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	return rs, sendResult(r.Result), nil
}

// ListModels reads the models the account may use (models).
func (a *Adapter) ListModels(ctx context.Context, credential string) (provider.ModelCatalog, error) {
	if err := a.require(provider.CapModels); err != nil {
		return provider.ModelCatalog{}, err
	}
	var r pluginsdk.ModelCatalog
	if err := a.call(ctx, pluginsdk.MethodListModels, credential, pluginsdk.CredentialParams{Credential: credential}, &r); err != nil {
		return provider.ModelCatalog{}, err
	}
	return models(r), nil
}

// RefreshCredential swaps a refused credential for a fresh one, "" when it cannot be refreshed
// (credential_refresh). A new credential outside the core's bounds (minCredential to maxCredential bytes) is refused
// as BAD_RESPONSE.
func (a *Adapter) RefreshCredential(ctx context.Context, credential string) (string, error) {
	if err := a.require(provider.CapCredentialRefresh); err != nil {
		return "", err
	}
	var r pluginsdk.RefreshResult
	if err := a.call(ctx, pluginsdk.MethodRefreshCredential, credential, pluginsdk.CredentialParams{Credential: credential}, &r); err != nil {
		return "", err
	}
	if r.Credential != "" && (len(r.Credential) < minCredential || len(r.Credential) > maxCredential) {
		return "", &provider.Error{Code: provider.CodeBadResponse}
	}
	return r.Credential, nil
}

// errNameChanged marks a handshake whose plugin answered under another name than its manifest's.
var errNameChanged = errors.New("the plugin answers under another name")
