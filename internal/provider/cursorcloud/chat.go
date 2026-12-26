package cursorcloud

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// Persona's assistant conversations. Each is a Cursor agent created without repos and without env, which the public
// API documents as a no-repo agent, and every further message is a run of that same agent. Nothing here reads the saved
// environment or calls CheckStart, and CreateSession never calls anything here.

// chatName is what the agent is called in Cursor's own list.
const chatName = "Persona"

const (
	chatImageTimeout = 2 * time.Minute // a request that carries pictures
	maxStreamLine    = 8 << 20
	maxLiveText      = 1 << 20
	maxMissing       = 3 // reads that do not find a run just created, before it counts as gone
)

type chatTiming struct {
	settle   []time.Duration // waits before each read that looks for a request that got no answer
	retry    time.Duration   // first wait before connecting again; doubles up to maxRetry
	maxRetry time.Duration
	silence  time.Duration // a stream without even a heartbeat this long is dead
	text     time.Duration // least time between two texts
}

var defaultChatTiming = chatTiming{settle: []time.Duration{0, 2 * time.Second, 5 * time.Second}, retry: time.Second,
	maxRetry: 15 * time.Second, silence: 90 * time.Second, text: 150 * time.Millisecond}

// HurryChat divides the waits between requests by n, for tests against a fake service.
func (a *Adapter) HurryChat(n int) {
	t, by := defaultChatTiming, time.Duration(n)
	t.settle = slices.Clone(t.settle)
	for i := range t.settle {
		t.settle[i] /= by
	}
	t.retry, t.maxRetry, t.text = t.retry/by, t.maxRetry/by, 0
	a.chat = t
}

var _ provider.AssistantChatter = (*Adapter)(nil)

func (*Adapter) NewChatID() string { return "bc-" + uuid.NewString() }

func (a *Adapter) StartChat(ctx context.Context, key, id string, m provider.ChatMessage) (provider.ChatRun, error) {
	if !agentID(id) {
		return provider.ChatRun{}, &provider.Error{Code: provider.CodeRequestFailed}
	}
	// repos and env are left out, not sent empty: that is what makes it a no-repo agent.
	body := chatBody(m)
	body["agentId"], body["name"], body["autoCreatePR"] = id, chatName, false
	if m.Model != "" {
		body["model"] = map[string]string{"id": m.Model}
	}
	r := a.chatPost(ctx, key, "/v1/agents", body, m)
	if refused(r) && errorCode(r) != "agent_id_conflict" {
		return provider.ChatRun{}, chatError(r)
	}
	data := web.Record(r.Data)
	if run, ok := chatRunOf(web.Record(data["run"]), id); r.OK && ok && field(web.Record(data["agent"]), "id") == id {
		return run, nil
	}
	if run, ok := a.findRun(ctx, key, id, provider.ChatSent{}); ok {
		return run, nil
	}
	return provider.ChatRun{}, &provider.Error{Code: provider.CodeStartUnconfirmed, HTTPStatus: r.Status}
}

func (a *Adapter) SendChat(ctx context.Context, key, id string, sent provider.ChatSent, m provider.ChatMessage) (provider.ChatRun, error) {
	if !agentID(id) {
		return provider.ChatRun{}, &provider.Error{Code: provider.CodeChatGone}
	}
	r := a.chatPost(ctx, key, "/v1/agents/"+id+"/runs", chatBody(m), m)
	if refused(r) {
		return provider.ChatRun{}, chatError(r)
	}
	if run, ok := chatRunOf(web.Record(web.Record(r.Data)["run"]), id); r.OK && ok {
		return run, nil
	}
	if run, ok := a.findRun(ctx, key, id, sent); ok {
		return run, nil
	}
	return provider.ChatRun{}, &provider.Error{Code: provider.CodeSendUnconfirmed, HTTPStatus: r.Status}
}

func chatBody(m provider.ChatMessage) map[string]any {
	prompt := map[string]any{"text": m.Text}
	if len(m.Images) > 0 {
		images := make([]map[string]string, len(m.Images))
		for i, im := range m.Images {
			images[i] = map[string]string{"data": im.Data, "mimeType": im.Mime}
		}
		prompt["images"] = images
	}
	mode := "agent"
	if m.ReadOnly {
		mode = "plan"
	}
	return map[string]any{"prompt": prompt, "mode": mode}
}

func (a *Adapter) chatPost(ctx context.Context, key, path string, body any, m provider.ChatMessage) web.Result {
	timeout := web.DefaultTimeout
	if len(m.Images) > 0 {
		timeout = chatImageTimeout
	}
	return web.Request(ctx, a.client, http.MethodPost, origin+path, chatHeaders(key, "application/json"), body, timeout)
}

func chatHeaders(key, accept string) map[string]string {
	return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(strings.TrimSpace(key)+":")),
		"Content-Type": "application/json", "Accept": accept}
}

// refused says the service answered no, so nothing was started. Anything else that is not a proper answer may have been.
func refused(r web.Result) bool {
	return !r.OK && !r.Transport && r.Status >= 400 && r.Status < 500 && r.Status != http.StatusRequestTimeout
}

// findRun looks a few times, by reading only, for the run of a request that got no proper answer.
func (a *Adapter) findRun(ctx context.Context, key, id string, sent provider.ChatSent) (provider.ChatRun, bool) {
	for _, d := range a.chat.settle {
		if !wait(ctx, d) {
			break
		}
		if run, err := a.FindRun(ctx, key, id, sent); err == nil {
			return run, true
		}
	}
	return provider.ChatRun{}, false
}

// FindRun goes by order and time: the API has nothing in a run that names the request or its text.
func (a *Adapter) FindRun(ctx context.Context, key, id string, sent provider.ChatSent) (provider.ChatRun, error) {
	if !agentID(id) {
		return provider.ChatRun{}, &provider.Error{Code: provider.CodeChatGone}
	}
	m, _, err := a.chatRead(ctx, key, "/v1/agents/"+id+"/runs?limit=100")
	if err != nil {
		return provider.ChatRun{}, err
	}
	items, err := records(m) // newest first
	if err != nil {
		return provider.ChatRun{}, err
	}
	unsure := &provider.Error{Code: provider.CodeSendUnconfirmed}
	end := slices.IndexFunc(items, func(r map[string]any) bool { return field(r, "id") == sent.After })
	if sent.After == "" && field(m, "nextCursor") == "" {
		end = len(items)
	}
	if end <= 0 { // none is newer, or the one before is too far back to say which came next
		return provider.ChatRun{}, unsure
	}
	first := items[end-1]
	if sent.After != "" {
		inTime := 0
		for _, r := range items[:end] {
			at, err := time.Parse(time.RFC3339Nano, field(r, "createdAt"))
			if err != nil {
				return provider.ChatRun{}, unsure
			}
			if !at.After(sent.Until) {
				inTime++
			}
		}
		if inTime != 1 { // the first is the earliest: with one in time, it is that one
			return provider.ChatRun{}, unsure
		}
	}
	return a.ReadRun(ctx, key, id, field(first, "id"))
}

func (a *Adapter) LatestRun(ctx context.Context, key, id string) (provider.ChatRun, error) {
	if !agentID(id) {
		return provider.ChatRun{}, &provider.Error{Code: provider.CodeChatGone}
	}
	m, now, err := a.chatRead(ctx, key, "/v1/agents/"+id)
	if err != nil {
		return provider.ChatRun{}, err
	}
	rid := field(m, "latestRunId")
	if field(m, "id") != id || !runID(rid) {
		return provider.ChatRun{}, badResponse()
	}
	run, err := a.chatRun(ctx, key, id, rid)
	run.SeenAt = now
	return run, err
}

func (a *Adapter) ReadRun(ctx context.Context, key, id, rid string) (provider.ChatRun, error) {
	if !agentID(id) || !runID(rid) {
		return provider.ChatRun{}, &provider.Error{Code: provider.CodeChatGone}
	}
	return a.chatRun(ctx, key, id, rid)
}

func (a *Adapter) chatRun(ctx context.Context, key, id, rid string) (provider.ChatRun, error) {
	m, _, err := a.chatRead(ctx, key, "/v1/agents/"+id+"/runs/"+rid)
	if err != nil {
		return provider.ChatRun{}, err
	}
	run, ok := chatRunOf(m, id)
	if !ok || run.ID != rid {
		return provider.ChatRun{}, badResponse()
	}
	return run, nil
}

// chatRead is one read, with the service's own time, or this computer's when it gives none.
func (a *Adapter) chatRead(ctx context.Context, key, path string) (map[string]any, time.Time, error) {
	r := web.Request(ctx, a.client, http.MethodGet, origin+path, chatHeaders(key, "application/json"), nil, web.DefaultTimeout)
	if !r.OK {
		e := chatError(r)
		e.ReadLimit = r.Status == http.StatusTooManyRequests
		return nil, time.Time{}, e
	}
	m, ok := r.Data.(map[string]any)
	if !ok {
		return nil, time.Time{}, badResponse()
	}
	now, err := http.ParseTime(r.Header.Get("Date"))
	if err != nil {
		now = time.Now()
	}
	return m, now, nil
}

func chatRunOf(m map[string]any, id string) (provider.ChatRun, bool) {
	run := provider.ChatRun{ID: field(m, "id"), Text: strings.TrimSpace(field(m, "result"))}
	run.Active, run.Failed = chatStatus(field(m, "status"))
	return run, runID(run.ID) && field(m, "agentId") == id
}

// chatStatus reads a run's status. One it does not know is still running: only a status documented as final ends a turn.
func chatStatus(status string) (active bool, failed string) {
	switch status {
	case "FINISHED":
		return false, ""
	case "ERROR":
		return false, provider.ChatRunError
	case "CANCELLED":
		return false, provider.ChatRunCancelled
	case "EXPIRED":
		return false, provider.ChatRunExpired
	}
	return true, ""
}

func errorCode(r web.Result) string {
	m := web.Record(r.Data)
	if e := web.Record(m["error"]); len(e) > 0 {
		return field(e, "code")
	}
	return field(m, "code") // how a key that fails authentication is answered
}

// chatError names a refusal by the service's documented code; its message is never shown or logged.
func chatError(r web.Result) *provider.Error {
	e := web.ReadError(r)
	switch code := errorCode(r); code {
	case "agent_busy":
		e.Code = provider.CodeChatBusy
	case "agent_archived", "agent_not_found", "run_not_found":
		e.Code = provider.CodeChatGone
	case "plan_required":
		e.Code = provider.CodePlanRequired
	case "usage_limit_exceeded":
		e.Code, e.Retryable = provider.CodeUsageLimit, false
	case "invalid_model":
		e.Code = provider.CodeModelUnavailable
	case "unauthorized", "api_key_not_found":
		e.Code = provider.CodeAuthFailed
	default:
		// A 403 is about what the key may do, not about whether it is valid.
		if r.Status == http.StatusForbidden {
			e.Code = provider.CodeForbidden
		}
		if r.Status == http.StatusNotFound {
			e.Code = provider.CodeChatGone
		}
	}
	return e
}

func (a *Adapter) WatchRun(ctx context.Context, key, id, rid string, text func(string)) (provider.ChatRun, error) {
	if !agentID(id) || !runID(rid) {
		return provider.ChatRun{}, &provider.Error{Code: provider.CodeChatGone}
	}
	w := &runWatch{a: a, key: key, id: id, rid: rid, emit: text}
	delay, streaming, missing := a.chat.retry, true, 0
	for {
		if streaming {
			before := w.last
			end, err := w.stream(ctx)
			if end != nil {
				return *end, nil
			}
			streaming = !errors.Is(err, errNoStream)
			if w.last != before {
				delay = a.chat.retry
			}
		}
		if ctx.Err() != nil {
			return provider.ChatRun{}, ctx.Err()
		}
		// The stream is only for showing text early. Whether the run ended is what its own record says.
		run, err := a.chatRun(ctx, key, id, rid)
		pause := delay
		switch code := provider.CodeOf(err); {
		case err == nil:
			missing = 0
			if !run.Active {
				return w.ended(run), nil
			}
		case code == provider.CodeChatGone:
			if missing++; missing >= maxMissing {
				return provider.ChatRun{}, err
			}
		case code == provider.CodeAuthFailed, code == provider.CodeForbidden, code == provider.CodePlanRequired:
			return provider.ChatRun{}, err
		default:
			var pe *provider.Error
			if errors.As(err, &pe) {
				pause = max(pause, min(pe.RetryAfter, time.Minute))
			}
		}
		if !wait(ctx, pause) {
			return provider.ChatRun{}, ctx.Err()
		}
		delay = min(delay*2, a.chat.maxRetry)
	}
}

// errNoStream: this run's stream is no longer kept, or cannot be had. Its record can still be read.
var errNoStream = errors.New("cursor cloud: no stream")

type runWatch struct {
	a            *Adapter
	key, id, rid string
	emit         func(string)
	last         string // the event to go on after
	text         strings.Builder
	shownAt      time.Time
	shown        int
}

// ended gives the run the text seen in the stream when its record has none.
func (w *runWatch) ended(run provider.ChatRun) provider.ChatRun {
	if run.Text == "" {
		run.Text = strings.TrimSpace(w.text.String())
	}
	return run
}

func (w *runWatch) show(force bool) {
	if w.emit == nil || w.text.Len() == w.shown || !force && time.Since(w.shownAt) < w.a.chat.text {
		return
	}
	w.shown, w.shownAt = w.text.Len(), time.Now()
	w.emit(w.text.String())
}

// stream reads the run's events until the connection or the run ends. It returns the run only when it ended.
func (w *runWatch) stream(parent context.Context) (*provider.ChatRun, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/v1/agents/"+w.id+"/runs/"+w.rid+"/stream", nil)
	if err != nil {
		return nil, errNoStream
	}
	for k, v := range chatHeaders(w.key, "text/event-stream") {
		req.Header.Set(k, v)
	}
	if w.last != "" {
		req.Header.Set("Last-Event-ID", w.last)
	} else {
		w.text.Reset() // it starts over from the first event
		w.shown = 0
	}
	silence := time.AfterFunc(w.a.chat.silence, cancel)
	defer silence.Stop()
	resp, err := w.a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusRequestTimeout {
			return nil, errNoStream
		}
		return nil, errors.New("cursor cloud: stream not available now")
	}
	defer w.show(true)
	var ev struct {
		id, name string
		data     bytes.Buffer
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 16<<10), maxStreamLine)
	for sc.Scan() {
		silence.Reset(w.a.chat.silence)
		line := sc.Text()
		if line == "" {
			end := w.event(ev.id, ev.name, ev.data.Bytes())
			ev.id, ev.name = "", ""
			ev.data.Reset()
			if end != nil {
				return end, nil
			}
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "id":
			ev.id = value
		case "event":
			ev.name = value
		case "data":
			if ev.data.Len() > 0 {
				ev.data.WriteByte('\n')
			}
			ev.data.WriteString(value)
		}
	}
	return nil, sc.Err()
}

func (w *runWatch) event(id, name string, data []byte) *provider.ChatRun {
	var d struct {
		RunID  string `json:"runId"`
		Status string `json:"status"`
		Text   string `json:"text"`
	}
	switch name {
	case "assistant":
		if json.Unmarshal(data, &d) == nil && w.text.Len() < maxLiveText {
			w.text.WriteString(d.Text)
			w.show(false)
		}
	case "tool_call":
		// What it writes after working on its machine is a new paragraph.
		if s := w.text.String(); s != "" && !strings.HasSuffix(s, "\n\n") {
			w.show(true)
			w.text.WriteString("\n\n")
			w.shown = w.text.Len()
		}
	case "heartbeat":
		w.show(true)
	case "result":
		if json.Unmarshal(data, &d) == nil && d.RunID == w.rid && d.Status != "" {
			if active, failed := chatStatus(d.Status); !active {
				run := w.ended(provider.ChatRun{ID: w.rid, Failed: failed, Text: strings.TrimSpace(d.Text)})
				return &run
			}
		}
	}
	// interaction_update repeats another event under that event's id. Going on after it could skip the other one.
	if id != "" && name != "interaction_update" {
		w.last = id
	}
	return nil
}

func (a *Adapter) CancelRun(ctx context.Context, key, id, rid string) error {
	if !agentID(id) || !runID(rid) {
		return &provider.Error{Code: provider.CodeChatGone}
	}
	r := web.Request(ctx, a.client, http.MethodPost, origin+"/v1/agents/"+id+"/runs/"+rid+"/cancel", chatHeaders(key, "application/json"), nil, web.DefaultTimeout)
	if r.OK {
		return nil
	}
	// It may have ended on its own (run_not_cancellable), or the answer was lost.
	if run, err := a.chatRun(ctx, key, id, rid); err == nil && !run.Active {
		return nil
	}
	return chatError(r)
}

func wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
