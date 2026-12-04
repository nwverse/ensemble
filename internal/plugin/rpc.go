package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

// codeTooLarge refuses a call whose request would not fit in one frame. Nothing reached the plugin, so it is a
// refusal: a send refused this way was certainly not sent.
const codeTooLarge = "REQUEST_TOO_LARGE"

// maxRetryAfter bounds how long a plugin may ask the core to wait before trying again.
const maxRetryAfter = 24 * time.Hour

// maxErrorText is the most of a plugin's own error message kept in an error the host returns.
const maxErrorText = 200

// maxLogMessage is the most of a plugin's "log" notification written to the host's log.
const maxLogMessage = 1 << 10

// reasonPattern is what a refusal's reason code must look like (pluginsdk.ErrorData.Code) to be taken as one.
var reasonPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)

// wireMessage is any message read from a plugin: a response, a notification or a request.
type wireMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *wireError      `json:"error,omitempty"`
}

type wireError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type wireRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type wireNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type wireErrorResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   wireError       `json:"error"`
}

// errConnEnded is why calls fail once the connection is gone and no better reason is known.
var errConnEnded = errors.New("the plugin's connection ended")

// maxPluginID is the longest id a plugin's own request may carry, in bytes of its JSON form (a number) or of the
// string. A longer one, or one that is neither, is a protocol violation and ends the connection: the host keeps each
// id until its answer is written, and a plugin must not be able to make it keep megabytes.
const maxPluginID = 64

// maxQueuedReplies bounds the answers to a plugin's own requests waiting to be written. A plugin that keeps asking
// without reading what the host writes fills it, and the connection ends.
const maxQueuedReplies = 32

// writeTimeout bounds one write to the plugin, in nanoseconds (atomic, so that tests can shorten it while other
// connections run). A write that does not complete in time means the plugin stopped reading its stdin; the
// connection ends, and the next call starts the program again.
var writeTimeout atomic.Int64

func init() { writeTimeout.Store(int64(10 * time.Second)) }

// Frame states: queued, taken by the writer (being written or written), or withdrawn by its caller before the writer
// took it. Only a frame that was taken may have reached the plugin.
const (
	frameQueued int32 = iota
	frameTaken
	frameWithdrawn
)

// frame is one line waiting for the writer.
type frame struct {
	line  []byte // the message and its newline
	reply bool   // an answer to a plugin's own request, counted against maxQueuedReplies
	state atomic.Int32
	// written, when not nil, receives the write's outcome once the writer is done with the frame.
	written chan error
}

// rpcConn is the host's side of one connection to a plugin: JSON-RPC 2.0 calls multiplexed over a pair of byte
// streams, one JSON object per line.
//
// Every line the host writes goes through one writer goroutine, in the order it was queued: a request's "$/cancel"
// is always written after the request itself, and a call can tell whether its request was taken by the writer (it
// may have reached the plugin) or was still queued (it certainly did not).
type rpcConn struct {
	name        string
	log         *slog.Logger
	callTimeout time.Duration

	w io.Writer

	// closeWrite ends the host's writing side only (the plugin's stdin), letting the plugin finish on its own;
	// closeAll ends the connection both ways. Either may be nil.
	closeWrite func() error
	closeAll   func() error

	qmu     sync.Mutex // guards the queue
	queue   []*frame
	replies int           // queued frames with reply set
	wake    chan struct{} // signals the writer that the queue is not empty

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan *wireMessage

	done    chan struct{} // closed when the connection ended
	endOnce sync.Once
	err     error // why it ended, set before done is closed
}

func newRPCConn(name string, log *slog.Logger, callTimeout time.Duration, r io.Reader, w io.Writer, closeWrite, closeAll func() error) *rpcConn {
	c := &rpcConn{
		name:        name,
		log:         log,
		callTimeout: callTimeout,
		w:           w,
		closeWrite:  closeWrite,
		closeAll:    closeAll,
		wake:        make(chan struct{}, 1),
		pending:     map[int64]chan *wireMessage{},
		done:        make(chan struct{}),
	}
	go c.readLoop(r)
	go c.writeLoop()
	return c
}

// alive says whether the connection has not ended.
func (c *rpcConn) alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// end ends the connection for reason, failing every call still waiting. Only the first reason is kept. Closing both
// streams also unblocks a write the plugin does not read.
func (c *rpcConn) end(reason error) {
	c.endOnce.Do(func() {
		c.err = reason
		close(c.done)
		if c.closeAll != nil {
			_ = c.closeAll()
		}
	})
}

// shutWrite closes the host's writing side, the plugin's signal to finish.
func (c *rpcConn) shutWrite() {
	if c.closeWrite != nil {
		_ = c.closeWrite()
	}
}

func (c *rpcConn) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	// A line may hold MaxFrameBytes plus its newline. A longer one cannot be skipped reliably (there is no way to
	// find where the next message starts without reading the rest of it), so it ends the connection.
	sc.Buffer(make([]byte, 0, 64<<10), pluginsdk.MaxFrameBytes+1)
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		c.handle(line)
	}
	if err := sc.Err(); errors.Is(err, bufio.ErrTooLong) {
		c.log.Warn("plugin: a line longer than the protocol allows; ending the connection", "limit", pluginsdk.MaxFrameBytes)
		c.end(fmt.Errorf("the plugin sent a line longer than %d bytes", pluginsdk.MaxFrameBytes))
		return
	}
	c.end(errConnEnded)
}

func (c *rpcConn) handle(line []byte) {
	var m wireMessage
	if err := json.Unmarshal(line, &m); err != nil {
		// The line's content is not logged: it is the plugin's, and may hold anything.
		c.log.Warn("plugin: unreadable line ignored", "bytes", len(line))
		return
	}
	hasID := len(m.ID) > 0 && string(m.ID) != "null"
	switch {
	case m.Method != "" && hasID:
		// The host offers nothing to call: a plugin has no way to reach Ensemble, the Hub or the owner.
		if !validPluginID(m.ID) {
			c.log.Warn("plugin: a request with an invalid id; ending the connection", "bytes", len(m.ID))
			c.end(errors.New("the plugin sent a request with an invalid id"))
			return
		}
		c.replyNotFound(m.ID)
	case m.Method != "":
		if m.Method == pluginsdk.NotifyLog {
			c.logNotification(m.Params)
		}
	case hasID:
		var id int64
		if err := json.Unmarshal(m.ID, &id); err != nil {
			c.log.Debug("plugin: answer to an id the host never used ignored")
			return
		}
		c.mu.Lock()
		ch, ok := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ok {
			ch <- &m
		}
	}
}

// validPluginID says whether id, the id of a plugin's own request, is a JSON number or a string, of at most
// maxPluginID bytes.
func validPluginID(id json.RawMessage) bool {
	if len(id) > maxPluginID+2 { // a string's quotes, at most
		return false
	}
	if id[0] == '"' {
		var s string
		return json.Unmarshal(id, &s) == nil && len(s) <= maxPluginID
	}
	var n json.Number
	return len(id) <= maxPluginID && json.Unmarshal(id, &n) == nil
}

// replyNotFound queues "method not found" for a plugin's request. Too many answers waiting mean the plugin asks
// without reading: the connection ends.
func (c *rpcConn) replyNotFound(id json.RawMessage) {
	line, err := json.Marshal(wireErrorResponse{JSONRPC: "2.0", ID: id,
		Error: wireError{Code: pluginsdk.CodeMethodNotFound, Message: "method not found"}})
	if err != nil {
		return
	}
	if !c.enqueue(&frame{line: withNewline(line), reply: true}) && c.alive() {
		c.log.Warn("plugin: requests to the host pile up unread; ending the connection", "limit", maxQueuedReplies)
		c.end(errors.New("the plugin does not read the host's answers"))
	}
}

func (c *rpcConn) logNotification(params json.RawMessage) {
	var p pluginsdk.LogParams
	if json.Unmarshal(params, &p) != nil {
		return
	}
	level := slog.LevelInfo
	switch strings.ToLower(p.Level) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	c.log.Log(context.Background(), level, "plugin log", "message", clipBytes(p.Message, maxLogMessage))
}

func withNewline(line []byte) []byte {
	buf := make([]byte, 0, len(line)+1)
	return append(append(buf, line...), '\n')
}

// enqueue puts f at the end of the writer's queue. It is false when the connection ended, or when f is a reply and
// maxQueuedReplies are waiting already.
func (c *rpcConn) enqueue(f *frame) bool {
	c.qmu.Lock()
	if !c.alive() || (f.reply && c.replies >= maxQueuedReplies) {
		c.qmu.Unlock()
		return false
	}
	c.queue = append(c.queue, f)
	if f.reply {
		c.replies++
	}
	c.qmu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true
}

// next takes the first frame of the queue, nil when it is empty.
func (c *rpcConn) next() *frame {
	c.qmu.Lock()
	defer c.qmu.Unlock()
	if len(c.queue) == 0 {
		return nil
	}
	f := c.queue[0]
	c.queue[0] = nil
	c.queue = c.queue[1:]
	if f.reply {
		c.replies--
	}
	return f
}

// withdraw takes f back before the writer took it, and says whether it did: a withdrawn frame is never written.
func (f *frame) withdraw() bool { return f.state.CompareAndSwap(frameQueued, frameWithdrawn) }

// writeLoop writes the queued frames one at a time, in order, until the connection ends. A write that does not
// complete within writeTimeout ends the connection, which closes the streams and so unblocks the write.
func (c *rpcConn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case <-c.wake:
		}
		for f := c.next(); f != nil; f = c.next() {
			if !c.alive() {
				// What is left stays queued: its callers withdraw it, certain that it never reached the plugin.
				return
			}
			if !f.state.CompareAndSwap(frameQueued, frameTaken) {
				continue // withdrawn
			}
			limit := time.Duration(writeTimeout.Load())
			stall := time.AfterFunc(limit, func() {
				c.log.Warn("plugin: the plugin does not read what the host writes; ending the connection", "timeout", limit)
				c.end(fmt.Errorf("the plugin did not read for %v", limit))
			})
			_, err := c.w.Write(f.line)
			stall.Stop()
			if err != nil {
				// A host that cannot write to the plugin cannot use the connection any more.
				c.end(fmt.Errorf("writing to the plugin: %w", err))
			}
			if f.written != nil {
				f.written <- err
			}
			if err != nil {
				return
			}
		}
	}
}

// notify queues a notification, best effort, without waiting for the write.
func (c *rpcConn) notify(method string, params any) {
	line, err := json.Marshal(wireNotification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return
	}
	c.enqueue(&frame{line: withNewline(line)})
}

// call calls method with params and decodes its result into result (nil: the result is not read). secret is the
// credential the call carries, kept out of every error returned.
//
// The errors keep the core's send semantics. A call that never reached the plugin fails with an *provider.Error:
// nothing was accepted. That is the case when the connection was gone, the request too large, ctx already ended
// before the call, or ctx or the connection ended while the request still waited for the writer (it is then never
// written). A plugin's explicit refusal (pluginsdk.CodeRefused with a well-formed reason) is an *provider.Error too.
// Everything after the writer took the request may have reached the plugin (a crash, a broken pipe, a stalled write,
// a timeout, a canceled ctx, any other error, a malformed answer) and is a plain error: for a send it means
// unconfirmed, and the core never sends it again on its own. When ctx ends after the request was taken, "$/cancel"
// is queued behind it, so the plugin always reads the request before its cancel.
func (c *rpcConn) call(ctx context.Context, method, secret string, params, result any) error {
	if ctx.Err() != nil || !c.alive() {
		return &provider.Error{Code: provider.CodeUnavailable, Retryable: true}
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.callTimeout)
		defer cancel()
	}
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan *wireMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}

	line, err := json.Marshal(wireRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		forget()
		return fmt.Errorf("plugin %s: %s: encoding the request: %w", c.name, method, err)
	}
	if len(line) > pluginsdk.MaxFrameBytes {
		forget()
		return &provider.Error{Code: codeTooLarge}
	}
	f := &frame{line: withNewline(line), written: make(chan error, 1)}
	if !c.enqueue(f) {
		forget()
		return &provider.Error{Code: provider.CodeUnavailable, Retryable: true}
	}

	written := f.written
	var m *wireMessage
	for m == nil {
		select {
		case err := <-written:
			if err != nil {
				forget()
				return fmt.Errorf("plugin %s: %s: the request may not have arrived: %s", c.name, method, c.reason(err))
			}
			written = nil // now wait for the answer only
		case m = <-ch:
		case <-ctx.Done():
			forget()
			if f.withdraw() {
				return &provider.Error{Code: provider.CodeUnavailable, Retryable: true}
			}
			c.notify(pluginsdk.NotifyCancel, map[string]int64{"id": id})
			return fmt.Errorf("plugin %s: %s: %w", c.name, method, ctx.Err())
		case <-c.done:
			// An answer read just before the connection ended still counts.
			select {
			case m = <-ch:
				continue
			default:
			}
			forget()
			if f.withdraw() {
				return &provider.Error{Code: provider.CodeUnavailable, Retryable: true}
			}
			return fmt.Errorf("plugin %s: %s: no answer: %s", c.name, method, c.reason(c.err))
		}
	}
	if m.Error != nil {
		return c.mapError(method, secret, m.Error)
	}
	if m.Result == nil {
		return fmt.Errorf("plugin %s: %s: the answer has neither a result nor an error", c.name, method)
	}
	if result != nil {
		if err := json.Unmarshal(m.Result, result); err != nil {
			return fmt.Errorf("plugin %s: %s: unreadable answer", c.name, method)
		}
	}
	return nil
}

// reason is err's text for an error message. Transport errors are the host's own and hold no plugin text.
func (c *rpcConn) reason(err error) string {
	if err == nil {
		return errConnEnded.Error()
	}
	return err.Error()
}

// mapError turns a plugin's JSON-RPC error into the error the core sees: a refusal (*provider.Error) only for a
// well-formed pluginsdk.CodeRefused, a plain error otherwise. A plain error keeps at most maxErrorText characters of
// the plugin's message, with the call's credential taken out first, so that neither a long text from the plugin
// nor a credential it echoed ever reaches the core's logs or the owner.
func (c *rpcConn) mapError(method, secret string, e *wireError) error {
	if e.Code == pluginsdk.CodeRefused {
		var d pluginsdk.ErrorData
		if len(e.Data) > 0 && json.Unmarshal(e.Data, &d) == nil && reasonPattern.MatchString(d.Code) {
			pe := &provider.Error{Code: d.Code, Retryable: d.Retryable}
			if d.HTTPStatus >= 100 && d.HTTPStatus <= 599 {
				pe.HTTPStatus = d.HTTPStatus
			}
			if d.RetryAfterMs > 0 {
				pe.RetryAfter = time.Duration(min(d.RetryAfterMs, maxRetryAfter.Milliseconds())) * time.Millisecond
			}
			return pe
		}
	}
	return fmt.Errorf("plugin %s: %s failed (code %d): %s", c.name, method, e.Code, safeText(e.Message, secret, maxErrorText))
}
