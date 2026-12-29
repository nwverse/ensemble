// Package cursortest is a stand-in for Cursor's Cloud Agents API, for tests: agents, runs, their event streams, and the
// ways a request can go wrong. It reaches no network but its own loopback server.
package cursortest

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
)

// Key is the only API key the server takes.
const Key = "fake-cursor-test-key"

// Request is one write the server got.
type Request struct {
	Path string
	Raw  string
	Body map[string]any
}

// Text is the prompt's text.
func (r Request) Text() string {
	p, _ := r.Body["prompt"].(map[string]any)
	s, _ := p["text"].(string)
	return s
}

// Fault is what goes wrong with a write. The zero Fault is none.
type Fault struct {
	Status int    // answered instead of doing it
	Code   string // the error's code
	Lose   bool   // it is done, and the connection ends before the answer
	Drop   bool   // it is not done, and the connection ends
	Hide   bool   // reads find no agent from now on, as after Hide
	// Hold: it is done, and its answer, or with Lose the lost connection, waits until this is closed.
	Hold <-chan struct{}
}

type event struct{ id, name, data string }

// Run is one run of an agent.
type Run struct {
	s                         *Server
	ID, Agent, Status, Result string
	events                    []event
	expired                   bool
	created                   time.Time
}

// Server is the fake.
type Server struct {
	mu      sync.Mutex
	changed *sync.Cond
	http    *httptest.Server
	begun   atomic.Int32
	latest  map[string]*Run
	runs    map[string]*Run
	order   []*Run        // oldest first
	ahead   time.Duration // of the real clock
	posts   []Request
	reads   []string
	resumed []string // Last-Event-ID of every stream request, "" for none
	cut     int
	fault   func(Request) Fault
	auto    func(prompt string) string
	list    func(newestFirst []string) (items []string, nextCursor string)
	badKey  bool
	hidden  bool
	closed  bool
}

// New starts a server that ends with the test.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{latest: map[string]*Run{}, runs: map[string]*Run{}}
	s.changed = sync.NewCond(&s.mu)
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		s.set(func() { s.closed = true })
		s.http.CloseClientConnections()
		s.http.Close()
	})
	return s
}

type toServer struct {
	to    *url.URL
	base  http.RoundTripper
	begun *atomic.Int32
}

func (r toServer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "api.cursor.com" {
		return nil, fmt.Errorf("request to %s", req.URL.Host)
	}
	if req.Method == http.MethodPost {
		r.begun.Add(1)
	}
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host = r.to.Scheme, r.to.Host
	return r.base.RoundTrip(out)
}

// Adapter is a Cursor Cloud provider that talks to the server, with its waits cut short. environment is the saved
// environment ordinary jobs start in, "" for none.
func (s *Server) Adapter(environment string) *cursorcloud.Adapter {
	to, _ := url.Parse(s.http.URL)
	a := cursorcloud.New(&http.Client{Transport: toServer{to, &http.Transport{}, &s.begun}}, environment)
	a.HurryChat(100)
	return a
}

func (s *Server) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
	s.changed.Broadcast()
}

// Fault decides, per write, what goes wrong. f may block: other requests go on meanwhile.
func (s *Server) Fault(f func(Request) Fault) { s.set(func() { s.fault = f }) }

// List changes how an agent's runs are listed.
func (s *Server) List(f func(newestFirst []string) (items []string, nextCursor string)) {
	s.set(func() { s.list = f })
}

// SameTime gives every run the time of the first.
func (s *Server) SameTime() {
	s.set(func() {
		for _, r := range s.order {
			r.created = s.order[0].created
		}
	})
}

// Auto answers every prompt at once. "" leaves the run going.
func (s *Server) Auto(f func(prompt string) string) { s.set(func() { s.auto = f }) }

// RejectKey makes the key invalid, or valid again.
func (s *Server) RejectKey(on bool) { s.set(func() { s.badKey = on }) }

// Hide makes reads find no agent, as if a new one were not listed yet.
func (s *Server) Hide(on bool) { s.set(func() { s.hidden = on }) }

// CutStreams ends every open stream in the middle.
func (s *Server) CutStreams() { s.set(func() { s.cut++ }) }

// Posts are the writes so far.
func (s *Server) Posts() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.posts...)
}

// Begun counts the writes clients began, as they began them: one that is cut off can reach the server, and Posts, later.
func (s *Server) Begun() int { return int(s.begun.Load()) }

// Reads are the paths read so far.
func (s *Server) Reads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reads...)
}

// Resumed is the Last-Event-ID of every stream request so far.
func (s *Server) Resumed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.resumed...)
}

// Agents are the ids of all agents.
func (s *Server) Agents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id := range maps.Keys(s.latest) {
		ids = append(ids, id)
	}
	return ids
}

// Latest is the newest run of the only agent, nil when there is none.
func (s *Server) Latest() *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.latest {
		return r
	}
	return nil
}

// Outside is what the owner starting a run of an agent in Cursor itself does.
func (s *Server) Outside(id string) *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newRun(id)
}

func (s *Server) newRun(agent string) *Run {
	r := &Run{s: s, ID: "run-" + uuid.NewString(), Agent: agent, Status: "RUNNING", created: time.Now().Add(s.ahead)}
	s.runs[r.ID], s.latest[agent] = r, r
	s.order = append(s.order, r)
	return r
}

// Advance moves the server's clock on.
func (s *Server) Advance(d time.Duration) { s.set(func() { s.ahead += d }) }

// Forget deletes an agent, as its owner can in Cursor.
func (s *Server) Forget(id string) { s.set(func() { delete(s.latest, id) }) }

func (r *Run) add(name, data string) {
	r.events = append(r.events, event{fmt.Sprintf("%s-%d", r.ID[len(r.ID)-4:], len(r.events)+1), name, data})
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

// Write streams a piece of the reply.
func (r *Run) Write(text string) { r.s.set(func() { r.add("assistant", `{"text":`+quote(text)+`}`) }) }

// Tool streams that the agent used a tool on its machine.
func (r *Run) Tool() {
	r.s.set(func() { r.add("tool_call", `{"callId":"c1","name":"run_terminal_cmd","status":"completed"}`) })
}

// End ends the run.
func (r *Run) End(status, result string) { r.s.set(func() { r.end(status, result) }) }

func (r *Run) end(status, result string) {
	r.Status, r.Result = status, result
	r.add("result", fmt.Sprintf(`{"runId":%q,"status":%q,"text":%s,"durationMs":5}`, r.ID, status, quote(result)))
	r.add("done", `{}`)
}

// ExpireStream makes the stream unavailable from now on (410).
func (r *Run) ExpireStream() { r.s.set(func() { r.expired = true; r.s.cut++ }) }

// State is the run's status.
func (r *Run) State() string { r.s.mu.Lock(); defer r.s.mu.Unlock(); return r.Status }

func fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"secret upstream words"}}`, code)
}

func (s *Server) start(agent, prompt string) *Run {
	r := s.newRun(agent)
	if s.auto != nil {
		if a := s.auto(prompt); a != "" {
			r.add("assistant", `{"text":`+quote(a)+`}`)
			r.end("FINISHED", a)
		}
	}
	return r
}

func (r *Run) json() string {
	res := ""
	if r.Result != "" {
		res = `,"result":` + quote(r.Result)
	}
	return fmt.Sprintf(`{"id":%q,"agentId":%q,"status":%q,"createdAt":%q,"updatedAt":"2026-12-25T12:00:00Z"%s}`, r.ID, r.Agent, r.Status, r.created.UTC().Format(time.RFC3339Nano), res)
}

func (s *Server) serve(w http.ResponseWriter, q *http.Request) {
	user, pass, _ := q.BasicAuth()
	raw, _ := io.ReadAll(q.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Date", time.Now().Add(s.ahead).UTC().Format(http.TimeFormat))
	if user != Key || pass != "" || s.badKey {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"unauthorized","message":"Invalid User API Key"}`)
		return
	}
	parts := strings.Split(strings.Trim(q.URL.Path, "/"), "/")
	if q.Method == http.MethodPost {
		req := Request{Path: q.URL.Path, Raw: string(raw)}
		_ = json.Unmarshal(raw, &req.Body)
		s.posts = append(s.posts, req)
		var f Fault
		if fault := s.fault; fault != nil {
			s.mu.Unlock()
			f = fault(req)
			s.mu.Lock()
		}
		s.hidden = s.hidden || f.Hide
		if f.Drop {
			panic(http.ErrAbortHandler)
		}
		if f.Status != 0 {
			fail(w, f.Status, f.Code)
			return
		}
		s.write(w, parts, req, f)
		return
	}
	s.reads = append(s.reads, q.URL.Path)
	if s.hidden && len(parts) > 2 {
		fail(w, http.StatusNotFound, "agent_not_found")
		return
	}
	switch {
	case q.URL.Path == "/v1/me":
		_, _ = io.WriteString(w, `{"userId":42}`)
	case q.URL.Path == "/v1/models":
		_, _ = io.WriteString(w, `{"items":[]}`)
	case q.URL.Path == "/v1/agents":
		// One ordinary job, bound to a repository. No assistant message may ever go to it.
		_, _ = io.WriteString(w, `{"items":[{"id":"bc-00000000-0000-0000-0000-00000000000f","name":"repo job","status":"ACTIVE"}]}`)
	case len(parts) == 4 && parts[3] == "runs":
		var items []string // newest first
		for i := len(s.order) - 1; i >= 0; i-- {
			if s.order[i].Agent == parts[2] {
				items = append(items, s.order[i].json())
			}
		}
		next := ""
		if s.list != nil {
			if items, next = s.list(items); next != "" {
				next = `,"nextCursor":` + quote(next)
			}
		}
		_, _ = io.WriteString(w, `{"items":[`+strings.Join(items, ",")+`]`+next+`}`)
	case len(parts) == 3 && s.latest[parts[2]] != nil:
		_, _ = fmt.Fprintf(w, `{"id":%q,"status":"ACTIVE","repos":[],"latestRunId":%q}`, parts[2], s.latest[parts[2]].ID)
	case len(parts) >= 5 && s.latest[parts[2]] != nil && s.runs[parts[4]] != nil && s.runs[parts[4]].Agent == parts[2]:
		if r := s.runs[parts[4]]; len(parts) == 6 {
			s.stream(w, q, r)
		} else {
			_, _ = io.WriteString(w, r.json())
		}
	default:
		fail(w, http.StatusNotFound, "agent_not_found")
	}
}

func (s *Server) write(w http.ResponseWriter, parts []string, req Request, f Fault) {
	answer := func(status int, body string) {
		if f.Hold != nil {
			s.mu.Unlock()
			<-f.Hold
			s.mu.Lock()
		}
		if f.Lose {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	switch {
	case len(parts) == 2:
		id, _ := req.Body["agentId"].(string)
		if s.latest[id] != nil {
			fail(w, http.StatusConflict, "agent_id_conflict")
			return
		}
		r := s.start(id, req.Text())
		answer(http.StatusCreated, fmt.Sprintf(`{"agent":{"id":%q,"status":"ACTIVE","repos":[]},"run":%s}`, id, r.json()))
	case s.latest[parts[2]] == nil:
		fail(w, http.StatusNotFound, "agent_not_found")
	case parts[len(parts)-1] == "cancel":
		r := s.runs[parts[4]]
		if r == nil || r.Status != "RUNNING" {
			fail(w, http.StatusConflict, "run_not_cancellable")
			return
		}
		r.end("CANCELLED", "")
		s.changed.Broadcast()
		answer(http.StatusOK, fmt.Sprintf(`{"id":%q}`, r.ID))
	case s.latest[parts[2]].Status == "RUNNING":
		fail(w, http.StatusConflict, "agent_busy")
	default:
		answer(http.StatusCreated, `{"run":`+s.start(parts[2], req.Text()).json()+`}`)
	}
}

func (s *Server) stream(w http.ResponseWriter, q *http.Request, r *Run) {
	from := q.Header.Get("Last-Event-ID")
	s.resumed = append(s.resumed, from)
	if r.expired {
		fail(w, http.StatusGone, "stream_expired")
		return
	}
	next := 0
	for i, e := range r.events {
		if e.id == from {
			next = i + 1
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "event: status\ndata: {\"runId\":%q,\"status\":%q}\n\n", r.ID, r.Status)
	cut := s.cut
	for {
		for ; next < len(r.events); next++ {
			e := r.events[next]
			// The same id twice, as the real one does: the richer event first.
			_, _ = fmt.Fprintf(w, "id: %s\nevent: interaction_update\ndata: {\"type\":\"x\"}\n\nid: %s\nevent: %s\ndata: %s\n\n", e.id, e.id, e.name, e.data)
			if e.name == "done" {
				return
			}
		}
		w.(http.Flusher).Flush()
		if s.closed || q.Context().Err() != nil {
			return
		}
		if s.cut != cut {
			panic(http.ErrAbortHandler)
		}
		s.changed.Wait()
	}
}
