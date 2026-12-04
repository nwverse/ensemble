package pluginsdk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
)

// Info is who the plugin is: InitializeResult without the version negotiation and the capabilities, which the
// server works out itself.
type Info struct {
	// Name is the provider name (Manifest.Name): lower-case letters, digits and underscores, 2 to 32, starting with a
	// letter.
	Name string
	// Label is how the owner sees the provider ("Echo Agent").
	Label string
	// Version is the plugin's own version.
	Version string
	// CredentialHint tells the owner what to paste when pairing an account.
	CredentialHint string
}

// Agent is the core interface a plugin implements. Every method gets the context of its request, which ends when the
// host cancels the request ("$/cancel") or the connection ends; a method should stop and return when it does.
//
// A method refuses with a *Error (or an error wrapping one): the host then knows the service turned the call down
// and, for Send, that nothing was sent. Any other error is answered as a generic internal error, its text only
// written to the plugin's log (with the credential of the call masked), and leaves a send unconfirmed: Ensemble never
// sends it again on its own.
type Agent interface {
	Info() Info
	Verify(ctx context.Context, credential string) (Account, error)
	ListSessions(ctx context.Context, credential string) ([]Session, error)
	ListMessages(ctx context.Context, p ListMessagesParams) ([]Message, error)
	// Send sends one message. A result without a Status is taken as StatusSent, since the call did not fail.
	Send(ctx context.Context, p SendParams) (SendResult, error)
}

// Optional capabilities. The server declares a capability when the Agent implements its interface (a
// CapabilityDeclarer narrows that list) and routes its method to it; a method of a capability not declared is
// answered "method not found".

// QuotaReader reads an account's allowance (CapQuota, read_quota).
type QuotaReader interface {
	ReadQuota(ctx context.Context, credential string) ([]Quota, error)
}

// SendConfirmer says, read-only, whether an unconfirmed send arrived (CapConfirmSend, confirm_send).
type SendConfirmer interface {
	ConfirmSend(ctx context.Context, p ConfirmSendParams) (Confirmation, error)
}

// LiveStater says whether a session is answering right now (CapLiveState, live_state).
type LiveStater interface {
	LiveState(ctx context.Context, p SessionParams) (LiveState, error)
}

// TurnStater says where a session's current turn stands (CapTurnState, turn_state).
type TurnStater interface {
	TurnState(ctx context.Context, p SessionParams) (TurnState, error)
}

// Interrupter stops a session's running turn (CapInterrupt, interrupt).
type Interrupter interface {
	Interrupt(ctx context.Context, p SessionParams) error
}

// SessionStarter opens a new session with its first message (CapStart, start_session).
type SessionStarter interface {
	StartSession(ctx context.Context, p StartParams) (Session, SendResult, error)
}

// ModelLister lists the models an account may use (CapModels, list_models).
type ModelLister interface {
	ListModels(ctx context.Context, credential string) (ModelCatalog, error)
}

// HistoryWanter asks for SendParams.History (CapHistory). It is declared only when WantsHistory returns true, so a
// plugin can decide at start-up, for example from its configuration.
type HistoryWanter interface {
	WantsHistory() bool
}

// CredentialRefresher exchanges a credential for a fresh one (CapCredentialRefresh, refresh_credential).
type CredentialRefresher interface {
	RefreshCredential(ctx context.Context, credential string) (string, error)
}

// CapabilityDeclarer overrides the capabilities derived from the interfaces above. Unknown names are dropped, and so
// is a capability whose interface the Agent does not implement, since the host would otherwise call a method nobody
// answers; CapHistory needs no interface when declared this way.
type CapabilityDeclarer interface {
	Capabilities() []string
}

// Serve serves a on os.Stdin and os.Stdout until stdin closes or the host calls "shutdown". Logs go to os.Stderr,
// which the host keeps as the plugin's log; nothing else may write to os.Stdout while Serve runs.
func Serve(a Agent) error {
	return ServeConn(context.Background(), a, os.Stdin, os.Stdout)
}

// ServeConn serves a on in and out until in ends, ctx ends, or the host calls "shutdown". It returns nil when in ends
// or after a shutdown, ctx's error when ctx ends, and an error when in or out fail or a line is longer than
// MaxFrameBytes (the stream cannot be resynchronized after that). Before returning it waits for the requests still
// being handled; except after a shutdown, their contexts are canceled first.
//
// A read from in that never returns keeps one goroutine of ServeConn's alive after it returned, until in ends;
// closing in is the caller's business.
func ServeConn(ctx context.Context, a Agent, in io.Reader, out io.Writer) error {
	return serveConn(ctx, a, in, out, log.New(os.Stderr, "", log.LstdFlags))
}

// ErrFrameTooLarge is ServeConn's error when the host sent a line longer than MaxFrameBytes.
var ErrFrameTooLarge = errors.New("pluginsdk: message longer than MaxFrameBytes")

// validName is the provider name pattern of Manifest.Name.
var validName = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)

// validReason is the pattern of a refusal's reason code (ErrorData.Code).
var validReason = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)

// handler answers one request; params are the request's raw params (nil when it had none).
type handler func(ctx context.Context, params json.RawMessage) (any, error)

// server is one connection's state. initialized and shuttingDown are only touched by the read loop.
type server struct {
	info    Info
	caps    []string
	methods map[string]handler
	logger  *log.Logger

	out     io.Writer
	writeMu sync.Mutex
	// broken is closed, and writeErr set, the first time a write to out fails: the host is gone.
	broken    chan struct{}
	writeErr  error
	breakOnce sync.Once

	mu       sync.Mutex
	inflight map[string]context.CancelFunc
	wg       sync.WaitGroup

	initialized  bool
	shuttingDown bool
}

func serveConn(ctx context.Context, a Agent, in io.Reader, out io.Writer, logger *log.Logger) error {
	if a == nil {
		return errors.New("pluginsdk: nil Agent")
	}
	info := a.Info()
	if !validName.MatchString(info.Name) {
		return fmt.Errorf("pluginsdk: Info().Name %q must be 2 to 32 lower-case letters, digits or underscores, starting with a letter", info.Name)
	}
	s := &server{
		info:     info,
		logger:   logger,
		out:      out,
		broken:   make(chan struct{}),
		inflight: map[string]context.CancelFunc{},
	}
	s.caps, s.methods = capabilities(a)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Reading runs on its own goroutine so that ctx ending, a failed write or a finished shutdown can end ServeConn
	// while a read is blocked; stop tells it to drop what it reads from then on.
	frames := make(chan frame)
	stop := make(chan struct{})
	defer close(stop)
	go readFrames(in, frames, stop)

	var shutdownDone chan struct{}
	for {
		select {
		case <-ctx.Done():
			s.finish(cancel, shutdownDone)
			return ctx.Err()
		case <-s.broken:
			s.finish(cancel, shutdownDone)
			return s.writeErr
		case <-shutdownDone:
			return nil
		case f := <-frames:
			if f.err != nil {
				if errors.Is(f.err, ErrFrameTooLarge) {
					s.writeError(nil, CodeParseError, "parse error: message longer than MaxFrameBytes", nil)
				}
				s.finish(cancel, shutdownDone)
				if errors.Is(f.err, io.EOF) {
					return nil
				}
				return f.err
			}
			if done := s.handleFrame(ctx, f.data); done != nil {
				shutdownDone = done
			}
		}
	}
}

// finish cancels every request still being handled and waits for them, and for the answer of a shutdown under way
// (shutdownDone, nil when there is none).
func (s *server) finish(cancel context.CancelFunc, shutdownDone <-chan struct{}) {
	cancel()
	s.wg.Wait()
	if shutdownDone != nil {
		<-shutdownDone
	}
}

// frame is one line read from the host, or the error that ended reading.
type frame struct {
	data []byte
	err  error
}

func readFrames(in io.Reader, frames chan<- frame, stop <-chan struct{}) {
	r := bufio.NewReaderSize(in, 64<<10)
	for {
		data, err := readLine(r)
		if len(data) > 0 {
			select {
			case frames <- frame{data: data}:
			case <-stop:
				return
			}
		}
		if err != nil {
			select {
			case frames <- frame{err: err}:
			case <-stop:
			}
			return
		}
	}
}

// readLine reads one line without its line ending. A last line without a newline is still a line, followed by
// io.EOF; a line longer than MaxFrameBytes is ErrFrameTooLarge, read no further than the limit.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > MaxFrameBytes+2 { // room for "\r\n"
			return nil, ErrFrameTooLarge
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		if len(line) > MaxFrameBytes {
			return nil, ErrFrameTooLarge
		}
		if err == nil && len(line) == 0 {
			continue // an empty line is no message
		}
		return line, err
	}
}

// request is an incoming JSON-RPC message. ID is nil for a notification and the raw id (a number, a string or null)
// otherwise, echoed back verbatim.
type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// handleFrame handles one line on the read loop. It returns a channel closed once a shutdown it started is complete.
func (s *server) handleFrame(ctx context.Context, data []byte) chan struct{} {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		s.writeError(nil, CodeInvalidRequest, "invalid request: batches are not supported", nil)
		return nil
	}
	var req request
	if err := json.Unmarshal(trimmed, &req); err != nil {
		s.writeError(nil, CodeParseError, "parse error: not a JSON-RPC message", nil)
		return nil
	}
	if req.ID != nil && !validID(req.ID) {
		s.writeError(nil, CodeInvalidRequest, "invalid request: id must be a number or a string", nil)
		return nil
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		if req.ID != nil {
			s.writeError(req.ID, CodeInvalidRequest, `invalid request: expected jsonrpc "2.0" and a method`, nil)
		}
		return nil
	}
	if req.ID == nil {
		// A notification never gets an answer, so one naming a request method is not run: nobody would learn its
		// outcome, and a send nobody waits for is exactly what the host must never cause.
		if req.Method == NotifyCancel {
			s.cancelRequest(req.Params)
		}
		return nil
	}

	switch {
	case req.Method == MethodInitialize:
		s.initialize(req)
		return nil
	case !s.initialized:
		s.writeError(req.ID, CodeInvalidRequest, "invalid request: not initialized", nil)
		return nil
	case s.shuttingDown:
		s.writeError(req.ID, CodeInvalidRequest, "invalid request: shutting down", nil)
		return nil
	case req.Method == MethodShutdown:
		// The answer is written once every request still being handled has answered, so the host that reads it
		// knows nothing more will come.
		s.shuttingDown = true
		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			s.writeResult(req.ID, struct{}{})
			close(done)
		}()
		return done
	}

	h, ok := s.methods[req.Method]
	if !ok {
		s.writeError(req.ID, CodeMethodNotFound, "method not found: "+req.Method, nil)
		return nil
	}
	key := idKey(req.ID)
	rctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if _, dup := s.inflight[key]; dup {
		s.mu.Unlock()
		cancel()
		s.writeError(req.ID, CodeInvalidRequest, "invalid request: id already in use", nil)
		return nil
	}
	s.inflight[key] = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.inflight, key)
			s.mu.Unlock()
			cancel()
		}()
		s.run(rctx, req, h)
	}()
	return nil
}

// run calls h and writes its answer. A panic in h is answered as an internal error, like any other failure: for a
// send that leaves it unconfirmed, which is the truth.
func (s *server) run(ctx context.Context, req request, h handler) {
	defer func() {
		if p := recover(); p != nil {
			s.logf(req, "%s panicked: %v", req.Method, p)
			s.writeError(req.ID, CodeInternalError, "internal error", nil)
		}
	}()
	result, err := h(ctx, req.Params)
	if err != nil {
		var invalid *invalidParamsError
		var refusal *Error
		switch {
		case errors.As(err, &invalid):
			s.writeError(req.ID, CodeInvalidParams, "invalid params", nil)
		case errors.As(err, &refusal):
			code := refusal.Code
			if !validReason.MatchString(code) {
				// A code is shown to the owner as it is; one that is not a reason code could carry anything.
				s.logf(req, "%s refused with an invalid reason code; answered %s", req.Method, ReasonUpstreamError)
				code = ReasonUpstreamError
			}
			data := &ErrorData{
				Code:         code,
				HTTPStatus:   refusal.HTTPStatus,
				Retryable:    refusal.Retryable,
				RetryAfterMs: refusal.RetryAfter.Milliseconds(),
			}
			s.writeError(req.ID, CodeRefused, (&Error{Code: code, HTTPStatus: refusal.HTTPStatus}).Error(), data)
		default:
			// The error's text may hold anything the service said, the credential included: it only goes to the
			// plugin's log, masked, and the host gets a fixed text.
			s.logf(req, "%s failed: %v", req.Method, err)
			s.writeError(req.ID, CodeInternalError, "internal error", nil)
		}
		return
	}
	s.writeResult(req.ID, result)
}

// logf writes to the plugin's log with the request's credential masked.
func (s *server) logf(req request, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	var p struct {
		Credential string `json:"credential"`
	}
	if json.Unmarshal(req.Params, &p) == nil && p.Credential != "" {
		msg = strings.ReplaceAll(msg, p.Credential, "[credential]")
	}
	s.logger.Print(msg)
}

func (s *server) initialize(req request) {
	if s.initialized {
		s.writeError(req.ID, CodeInvalidRequest, "invalid request: already initialized", nil)
		return
	}
	var p InitializeParams
	if err := decodeParams(req.Params, &p); err != nil {
		s.writeError(req.ID, CodeInvalidParams, "invalid params", nil)
		return
	}
	version := 0
	for _, v := range p.ProtocolVersions {
		if v >= MinProtocolVersion && v <= ProtocolVersion && v > version {
			version = v
		}
	}
	if version == 0 {
		s.writeError(req.ID, CodeInvalidParams, fmt.Sprintf(
			"no common protocol version: the plugin speaks versions %d to %d, the host offered %v",
			MinProtocolVersion, ProtocolVersion, p.ProtocolVersions), nil)
		return
	}
	s.initialized = true
	s.writeResult(req.ID, InitializeResult{
		ProtocolVersion: version,
		Name:            s.info.Name,
		Label:           s.info.Label,
		Version:         s.info.Version,
		Capabilities:    append([]string{}, s.caps...),
		CredentialHint:  s.info.CredentialHint,
	})
}

// cancelRequest handles "$/cancel". An id that is not in flight (already answered, never sent) is ignored.
func (s *server) cancelRequest(params json.RawMessage) {
	var p struct {
		ID json.RawMessage `json:"id"`
	}
	if decodeParams(params, &p) != nil || p.ID == nil {
		return
	}
	s.mu.Lock()
	cancel := s.inflight[idKey(p.ID)]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *server) writeResult(id json.RawMessage, result any) {
	raw, err := json.Marshal(result)
	if err != nil {
		s.logger.Printf("cannot encode a result: %v", err)
		s.writeError(id, CodeInternalError, "internal error", nil)
		return
	}
	s.write(response{JSONRPC: "2.0", ID: id, Result: raw})
}

func (s *server) writeError(id json.RawMessage, code int, message string, data *ErrorData) {
	s.write(response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message, Data: data}})
}

// write writes one message as one line. One the host could not read (longer than MaxFrameBytes) becomes an internal
// error instead, so the request still gets its answer.
func (s *server) write(resp response) {
	line, err := json.Marshal(resp)
	if err == nil && len(line) > MaxFrameBytes {
		s.logger.Printf("an answer of %d bytes is longer than MaxFrameBytes", len(line))
		line, err = json.Marshal(response{JSONRPC: "2.0", ID: resp.ID,
			Error: &rpcError{Code: CodeInternalError, Message: "internal error: answer too large"}})
	}
	if err != nil {
		s.logger.Printf("cannot encode an answer: %v", err)
		return
	}
	line = append(line, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	select {
	case <-s.broken:
		return
	default:
	}
	if _, err := s.out.Write(line); err != nil {
		s.breakOnce.Do(func() {
			s.writeErr = fmt.Errorf("pluginsdk: writing to the host: %w", err)
			close(s.broken)
		})
	}
}

// validID reports whether raw is a JSON-RPC id: a number, a string or null.
func validID(raw json.RawMessage) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch v.(type) {
	case nil, float64, string:
		return true
	}
	return false
}

// idKey is the id as a map key: its compact JSON text, so the id of "$/cancel" finds its request.
func idKey(raw json.RawMessage) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// invalidParamsError is a request whose params do not decode.
type invalidParamsError struct{ err error }

func (e *invalidParamsError) Error() string { return "invalid params: " + e.err.Error() }

// decodeParams decodes params into v; absent or null params leave v as it is.
func decodeParams(params json.RawMessage, v any) error {
	if len(params) == 0 || string(params) == "null" {
		return nil
	}
	if err := json.Unmarshal(params, v); err != nil {
		return &invalidParamsError{err}
	}
	return nil
}

// method makes a handler of a typed function.
func method[P, R any](f func(context.Context, P) (R, error)) handler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var p P
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return f(ctx, p)
	}
}

// capabilities works out what a declares, in PluginCapabilities order, and the methods it answers.
func capabilities(a Agent) ([]string, map[string]handler) {
	methods := map[string]handler{
		MethodVerify: method(func(ctx context.Context, p CredentialParams) (Account, error) {
			return a.Verify(ctx, p.Credential)
		}),
		MethodListSessions: method(func(ctx context.Context, p CredentialParams) (SessionsResult, error) {
			sessions, err := a.ListSessions(ctx, p.Credential)
			return SessionsResult{Sessions: nonNil(sessions)}, err
		}),
		MethodListMessages: method(func(ctx context.Context, p ListMessagesParams) (MessagesResult, error) {
			messages, err := a.ListMessages(ctx, p)
			return MessagesResult{Messages: nonNil(messages)}, err
		}),
		MethodSend: method(func(ctx context.Context, p SendParams) (SendResult, error) {
			r, err := a.Send(ctx, p)
			if r.Status == "" {
				r.Status = StatusSent
			}
			return r, err
		}),
	}

	// optional are the capabilities a implements, each with its methods.
	optional := map[string]map[string]handler{}
	if q, ok := a.(QuotaReader); ok {
		optional[CapQuota] = map[string]handler{MethodReadQuota: method(func(ctx context.Context, p CredentialParams) (QuotaResult, error) {
			quota, err := q.ReadQuota(ctx, p.Credential)
			return QuotaResult{Quota: nonNil(quota)}, err
		})}
	}
	if c, ok := a.(SendConfirmer); ok {
		optional[CapConfirmSend] = map[string]handler{MethodConfirmSend: method(c.ConfirmSend)}
	}
	if l, ok := a.(LiveStater); ok {
		optional[CapLiveState] = map[string]handler{MethodLiveState: method(l.LiveState)}
	}
	if t, ok := a.(TurnStater); ok {
		optional[CapTurnState] = map[string]handler{MethodTurnState: method(t.TurnState)}
	}
	if i, ok := a.(Interrupter); ok {
		optional[CapInterrupt] = map[string]handler{MethodInterrupt: method(func(ctx context.Context, p SessionParams) (struct{}, error) {
			return struct{}{}, i.Interrupt(ctx, p)
		})}
	}
	if st, ok := a.(SessionStarter); ok {
		optional[CapStart] = map[string]handler{MethodStartSession: method(func(ctx context.Context, p StartParams) (StartResult, error) {
			session, r, err := st.StartSession(ctx, p)
			if r.Status == "" {
				r.Status = StatusSent
			}
			return StartResult{Session: session, Result: r}, err
		})}
	}
	if m, ok := a.(ModelLister); ok {
		optional[CapModels] = map[string]handler{MethodListModels: method(func(ctx context.Context, p CredentialParams) (ModelCatalog, error) {
			catalog, err := m.ListModels(ctx, p.Credential)
			catalog.Models = nonNil(catalog.Models)
			return catalog, err
		})}
	}
	if r, ok := a.(CredentialRefresher); ok {
		optional[CapCredentialRefresh] = map[string]handler{MethodRefreshCredential: method(func(ctx context.Context, p CredentialParams) (RefreshResult, error) {
			credential, err := r.RefreshCredential(ctx, p.Credential)
			return RefreshResult{Credential: credential}, err
		})}
	}

	// Without a CapabilityDeclarer every implemented capability is declared, and history when the Agent wants it;
	// a declarer's list can only narrow what is implemented.
	declared := func(c string) bool {
		_, implemented := optional[c]
		if c == CapHistory {
			h, ok := a.(HistoryWanter)
			implemented = ok && h.WantsHistory()
		}
		return implemented
	}
	if d, ok := a.(CapabilityDeclarer); ok {
		wanted := map[string]bool{}
		for _, c := range d.Capabilities() {
			wanted[c] = true
		}
		declared = func(c string) bool {
			_, implemented := optional[c]
			return wanted[c] && (implemented || c == CapHistory)
		}
	}

	caps := []string{}
	for _, c := range PluginCapabilities {
		if !declared(c) {
			continue
		}
		caps = append(caps, c)
		for name, h := range optional[c] {
			methods[name] = h
		}
	}
	return caps, methods
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
