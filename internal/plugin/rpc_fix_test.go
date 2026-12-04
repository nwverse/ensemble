package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

// rawPlugin is the plugin's end of an in-memory connection, driven line by line by a test: it reads only when the
// test asks, so that a test can stop reading the host's lines altogether.
type rawPlugin struct {
	t  *testing.T
	a  *Adapter
	in *bufio.Reader  // what the host writes
	w  *io.PipeWriter // what the plugin writes
	r  *io.PipeReader
}

type rawLine struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// newRawPlugin connects a NewConn adapter to a raw plugin and answers its handshake.
func newRawPlugin(t *testing.T, name string) *rawPlugin {
	t.Helper()
	log, _ := testLogger()
	hostR, plugW := io.Pipe()
	plugR, hostW := io.Pipe()
	p := &rawPlugin{t: t, in: bufio.NewReader(plugR), w: plugW, r: plugR}
	type result struct {
		a   *Adapter
		err error
	}
	done := make(chan result, 1)
	go func() {
		a, err := NewConn(context.Background(), name, duplex{hostR, hostW, func() error {
			_ = hostW.Close()
			return hostR.Close()
		}}, Options{Log: log})
		done <- result{a, err}
	}()
	init := p.read()
	if init.Method != pluginsdk.MethodInitialize {
		t.Fatalf("first line = %+v", init)
	}
	p.write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocol_version":%d,"name":%q,"capabilities":[]}}`,
		init.ID, pluginsdk.ProtocolVersion, name))
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	p.a = r.a
	t.Cleanup(func() {
		_ = p.w.Close()
		_ = p.r.Close()
		_ = p.a.Close()
	})
	return p
}

// read reads the host's next line.
func (p *rawPlugin) read() rawLine {
	p.t.Helper()
	b, err := p.in.ReadBytes('\n')
	if err != nil {
		p.t.Fatalf("reading the host's line: %v", err)
	}
	var l rawLine
	if err := json.Unmarshal(b, &l); err != nil {
		p.t.Fatalf("the host wrote %q: %v", b, err)
	}
	return l
}

// write writes one line as the plugin.
func (p *rawPlugin) write(line string) {
	p.t.Helper()
	if _, err := p.w.Write([]byte(line + "\n")); err != nil {
		p.t.Fatal(err)
	}
}

// conn is the adapter's current connection.
func (p *rawPlugin) conn() *rpcConn {
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	return p.a.cur.conn
}

// waitEnded waits for c to end, failing the test after d.
func waitEnded(t *testing.T, c *rpcConn, d time.Duration) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(d):
		t.Fatal("the connection did not end")
	}
}

// shortWriteTimeout sets writeTimeout to d for the test.
func shortWriteTimeout(t *testing.T, d time.Duration) {
	old := writeTimeout.Load()
	writeTimeout.Store(int64(d))
	t.Cleanup(func() { writeTimeout.Store(old) })
}

func TestValidPluginID(t *testing.T) {
	for id, want := range map[string]bool{
		`1`: true, `-12.5e3`: true, `"p1"`: true, `""`: true,
		`"` + strings.Repeat("a", maxPluginID) + `"`:   true,
		`"` + strings.Repeat("a", maxPluginID+1) + `"`: false,
		strings.Repeat("9", maxPluginID):               true,
		strings.Repeat("9", maxPluginID+1):             false,
		`{"a":1}`:                                      false,
		`[1]`:                                          false,
		`true`:                                         false,
		`"é` + strings.Repeat("a", 60) + `"`:           true, // 62 bytes once decoded, 67 escaped
	} {
		if got := validPluginID(json.RawMessage(id)); got != want {
			t.Errorf("validPluginID(%.20s…) = %v", id, got)
		}
	}
}

func TestPluginRequestWithHugeIDEndsConnection(t *testing.T) {
	for _, id := range []string{
		`"` + strings.Repeat("x", 1<<20) + `"`,
		strings.Repeat("7", 1<<20),
		`{"nested":"object"}`,
	} {
		p := newRawPlugin(t, "bigid_agent")
		c := p.conn()
		// The plugin does not read: had the host queued an answer, the connection would only end with the reply bound.
		go func() { _, _ = p.w.Write([]byte(`{"jsonrpc":"2.0","id":` + id + `,"method":"x"}` + "\n")) }()
		waitEnded(t, c, 5*time.Second)
		if !strings.Contains(c.reason(c.err), "invalid id") {
			t.Errorf("reason = %v", c.err)
		}
		c.qmu.Lock()
		queued := len(c.queue)
		c.qmu.Unlock()
		if queued != 0 {
			t.Errorf("%d frames queued", queued)
		}
		// The next call is refused: nothing reached the plugin.
		if _, err := p.a.ListSessions(context.Background(), "c"); provider.CodeOf(err) != provider.CodeUnavailable {
			t.Errorf("after the end: %v", err)
		}
	}
}

func TestPluginRequestFloodEndsConnection(t *testing.T) {
	before := runtime.NumGoroutine()
	p := newRawPlugin(t, "flood_agent")
	c := p.conn()
	// The plugin floods requests and never reads the answers.
	flooded := make(chan int, 1)
	go func() {
		n := 0
		for ; n < 100_000; n++ {
			if _, err := fmt.Fprintf(p.w, `{"jsonrpc":"2.0","id":"r%d","method":"club_agent_send","params":{}}`+"\n", n); err != nil {
				break
			}
		}
		flooded <- n
	}()
	waitEnded(t, c, 5*time.Second)
	if !strings.Contains(c.reason(c.err), "does not read") {
		t.Errorf("reason = %v", c.err)
	}
	_ = p.w.Close() // the flood ends with the pipe, if the host's reader is still blocked in it
	if n := <-flooded; n > 10*maxQueuedReplies {
		t.Errorf("the host read %d requests before ending the connection", n)
	}
	c.qmu.Lock()
	queued, replies := len(c.queue), c.replies
	c.qmu.Unlock()
	if queued > maxQueuedReplies || replies > maxQueuedReplies {
		t.Errorf("queued %d frames, %d replies", queued, replies)
	}
	// No goroutine per request: what is left is the test's own, and the connection's, ending.
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+10 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+10 {
		t.Errorf("goroutines: %d before, %d after", before, n)
	}
}

func TestPluginRequestRepliesInOrder(t *testing.T) {
	p := newRawPlugin(t, "reply_agent")
	go func() {
		for i := range 3 {
			p.write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"m"}`, i))
		}
	}()
	for i := range 3 {
		l := p.read()
		if string(l.ID) != fmt.Sprint(i) {
			t.Fatalf("reply %d has id %s", i, l.ID)
		}
	}
}

func TestWriteStallEndsConnection(t *testing.T) {
	shortWriteTimeout(t, 200*time.Millisecond)
	p := newRawPlugin(t, "stall_agent")
	c := p.conn()
	start := time.Now()
	// The plugin no longer reads: the request's write never completes.
	_, err := p.a.Send(context.Background(), "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{})
	if err == nil || provider.IsRefusal(err) {
		t.Fatalf("err = %v, want unconfirmed", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the call took %v", d)
	}
	waitEnded(t, c, time.Second)
	if !strings.Contains(c.reason(c.err), "did not read") {
		t.Errorf("reason = %v", c.err)
	}
}

func TestCancelNeverPrecedesItsRequest(t *testing.T) {
	p := newRawPlugin(t, "order_agent")
	// The plugin does not read yet: the writer takes A and blocks writing it; B waits in the queue behind it.
	type outcome struct {
		name string
		err  error
	}
	out := make(chan outcome, 2)
	ctxA, cancelA := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancelA()
	go func() {
		_, err := p.a.Send(ctxA, "c", provider.SessionRef{ExternalID: "a"}, provider.Outgoing{Text: "A"}, provider.SendContext{})
		out <- outcome{"A", err}
	}()
	time.Sleep(30 * time.Millisecond)
	ctxB, cancelB := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelB()
	go func() {
		_, err := p.a.Send(ctxB, "c", provider.SessionRef{ExternalID: "b"}, provider.Outgoing{Text: "B"}, provider.SendContext{})
		out <- outcome{"B", err}
	}()
	for range 2 {
		o := <-out
		switch o.name {
		case "A": // taken by the writer: it may have arrived, so it is unconfirmed
			if !errors.Is(o.err, context.DeadlineExceeded) || provider.IsRefusal(o.err) {
				t.Errorf("A: %v", o.err)
			}
		case "B": // still queued: certainly not sent
			if provider.CodeOf(o.err) != provider.CodeUnavailable {
				t.Errorf("B: %v", o.err)
			}
		}
	}
	// A call whose ctx ended already is refused and written nowhere.
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.a.Send(dead, "c", provider.SessionRef{ExternalID: "d"}, provider.Outgoing{Text: "D"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Errorf("dead ctx: %v", err)
	}
	// A last call the plugin answers, to know where the host's lines end.
	errc := make(chan error, 1)
	go func() {
		_, err := p.a.ListSessions(context.Background(), "c")
		errc <- err
	}()
	var got []string
	for {
		l := p.read()
		if l.Method == pluginsdk.MethodListSessions {
			p.write(`{"jsonrpc":"2.0","id":` + string(l.ID) + `,"result":{"sessions":[]}}`)
			break
		}
		desc := l.Method + " " + string(l.ID)
		if l.Method == pluginsdk.MethodSend {
			var sp pluginsdk.SendParams
			_ = json.Unmarshal(l.Params, &sp)
			desc += " " + sp.Text
		}
		if l.Method == pluginsdk.NotifyCancel {
			desc += " " + string(l.Params)
		}
		got = append(got, desc)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	want := []string{`send 2 A`, `$/cancel  {"id":2}`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("the plugin read %q, want %q", got, want)
	}
}

// stallScript is a plugin program that answers the handshake and then stops reading, without exiting.
const stallScript = `#!/bin/sh
echo x >> "$STALL_STATE"
read -r line
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocol_version":` + "PV" + `,"name":"stall_agent","capabilities":[]}}'
exec sleep 30
`

// wrapScript runs the fake plugin program (linked next to it), first sleeping WRAP_SLEEP seconds when the file
// WRAP_SLOW exists.
const wrapScript = `#!/bin/sh
if [ -e "$WRAP_SLOW" ]; then sleep "$WRAP_SLEEP" </dev/null >/dev/null 2>&1; fi
exec ./fake-plugin -test.run=^$
`

// scriptSpec is a spec running script (written next to its manifest, with a copy of the test binary as fake-plugin).
// Everything a test's program touches lives in the plugin's directory, which a confined plugin may use.
func scriptSpec(t *testing.T, name, script string) Spec {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugin.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A copy, not a link: a confined plugin may execute only what lies in its own directory (and its command).
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fake-plugin"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	return Spec{Path: filepath.Join(dir, manifestFile), Dir: dir,
		Manifest: pluginsdk.Manifest{Protocol: pluginsdk.ProtocolName, Name: name, Command: "plugin.sh"}}
}

func TestProcessWriteStallRestarts(t *testing.T) {
	shortWriteTimeout(t, 200*time.Millisecond)
	log, _ := testLogger()
	spec := scriptSpec(t, "stall_agent", strings.Replace(stallScript, "PV", fmt.Sprint(pluginsdk.ProtocolVersion), 1))
	state := filepath.Join(spec.Dir, "starts")
	a, err := Start(context.Background(), spec, Options{Log: log, Env: []string{"STALL_STATE=" + state}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	c := a.cur.conn
	// More than a pipe's buffer: the write cannot complete while the program does not read.
	text := strings.Repeat("y", 1<<20)
	start := time.Now()
	_, err = a.Send(context.Background(), "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: text}, provider.SendContext{})
	if err == nil || provider.IsRefusal(err) {
		t.Fatalf("err = %v, want unconfirmed", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the call took %v", d)
	}
	if c.alive() {
		t.Fatal("the connection is still alive")
	}
	// The next call starts the program again (which stalls too: the call times out, after the restart).
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _ = a.Verify(ctx, "c")
	if n := linesIn(t, state); n != 2 {
		t.Errorf("starts = %d", n)
	}
}

func linesIn(t *testing.T, path string) int {
	t.Helper()
	b, _ := os.ReadFile(path)
	return strings.Count(string(b), "\n")
}

// wrapSpec is a spec running the fake program in mode through wrapScript, with its Options; touching the returned
// slow file makes the next starts sleep for sleep seconds first.
func wrapSpec(t *testing.T, mode, name string, sleep int) (Spec, Options, string, string) {
	t.Helper()
	spec := scriptSpec(t, name, wrapScript)
	opts, _ := fakeOpts(t, mode, name, nil)
	state, slow := filepath.Join(spec.Dir, "starts"), filepath.Join(spec.Dir, "slow")
	// A later entry wins: the start counter moves into the plugin's directory.
	opts.Env = append(opts.Env, "FAKE_STATE="+state, "WRAP_SLOW="+slow, fmt.Sprintf("WRAP_SLEEP=%d", sleep))
	return spec, opts, state, slow
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRestartIgnoresCallerContext(t *testing.T) {
	spec, opts, state, slow := wrapSpec(t, "restart", "slowstart_agent", 1)
	a, err := Start(context.Background(), spec, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Send(context.Background(), "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{}); err == nil || provider.IsRefusal(err) {
		t.Fatalf("crash: %v", err)
	}
	touch(t, slow)
	// A caller with a short deadline gives up while the program starts: refused, its call never sent.
	var wg sync.WaitGroup
	wg.Add(2)
	var errA, errB error
	var acct provider.RemoteAccount
	start := time.Now()
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, errA = a.Verify(ctx, "c")
	}()
	go func() {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		acct, errB = a.Verify(context.Background(), "c")
	}()
	wg.Wait()
	var pe *provider.Error
	if !errors.As(errA, &pe) || pe.Code != provider.CodeUnavailable || !pe.Retryable {
		t.Errorf("short caller: %v", errA)
	}
	// The caller with a live ctx gets the restarted program.
	if errB != nil || acct.ExternalAccountID != "acct-2" {
		t.Errorf("live caller: %+v, %v", acct, errB)
	}
	if d := time.Since(start); d < time.Second {
		t.Errorf("the restart took only %v: the slow start did not happen", d)
	}
	if n := starts(t, state); n != 2 {
		t.Errorf("starts = %d", n)
	}
	a.mu.Lock()
	failures, wait := a.failures, time.Until(a.nextTry)
	a.mu.Unlock()
	if failures > 1 || wait > 0 {
		t.Errorf("failures = %d, next try in %v", failures, wait)
	}
}

func TestRestartWithCanceledCallerNotBackedOff(t *testing.T) {
	spec, opts, state, slow := wrapSpec(t, "restart", "cancelstart_agent", 1)
	a, err := Start(context.Background(), spec, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	_, _ = a.Send(context.Background(), "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{})
	touch(t, slow)
	// Only callers whose ctx ends during the start: the start completes all the same, and counts as no failure.
	for range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		if _, err := a.Verify(ctx, "c"); provider.CodeOf(err) != provider.CodeUnavailable {
			t.Errorf("short caller: %v", err)
		}
		cancel()
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		a.mu.Lock()
		cur := a.cur
		a.mu.Unlock()
		if cur != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if acct, err := a.Verify(context.Background(), "c"); err != nil || acct.ExternalAccountID != "acct-2" {
		t.Errorf("after the start: %+v, %v", acct, err)
	}
	if n := starts(t, state); n != 2 {
		t.Errorf("starts = %d", n)
	}
}

func TestCloseDuringSlowRestart(t *testing.T) {
	spec, opts, state, slow := wrapSpec(t, "restart", "closestart_agent", 5)
	a, err := Start(context.Background(), spec, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	_, _ = a.Send(context.Background(), "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{})
	touch(t, slow)
	errc := make(chan error, 1)
	go func() {
		_, err := a.Verify(context.Background(), "c")
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > shutdownWait+exitWait+time.Second {
		t.Errorf("Close took %v", d)
	}
	select {
	case err := <-errc:
		var pe *provider.Error
		if !errors.As(err, &pe) || pe.Code != provider.CodeUnavailable || !pe.Retryable {
			t.Errorf("the waiting call: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting call did not return after Close")
	}
	a.mu.Lock()
	cur, starting := a.cur, a.starting
	a.mu.Unlock()
	if cur != nil || starting != nil {
		t.Errorf("after Close: cur %v, starting %v", cur, starting)
	}
	// The next call starts the program again, at once. The canceled start was stopped while its wrapper slept, before
	// the fake program counted it: this is the second start the program sees.
	if err := os.Remove(slow); err != nil {
		t.Fatal(err)
	}
	if acct, err := a.Verify(context.Background(), "c"); err != nil || acct.ExternalAccountID != "acct-2" {
		t.Errorf("after Close: %+v, %v", acct, err)
	}
	if n := starts(t, state); n != 2 {
		t.Errorf("starts = %d", n)
	}
}

func TestRefreshCredentialCoreBounds(t *testing.T) {
	var answer string
	var mu sync.Mutex
	f := &fakePlugin{name: "bounds_agent", caps: []string{"credential_refresh"},
		handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			mu.Lock()
			defer mu.Unlock()
			return map[string]any{"credential": answer}, nil
		}}
	a := newConnAdapter(t, f, Options{})
	for _, tc := range []struct {
		n  int
		ok bool
	}{{0, true}, {1, false}, {minCredential - 1, false}, {minCredential, true}, {maxCredential, true}, {maxCredential + 1, false}} {
		mu.Lock()
		answer = strings.Repeat("k", tc.n)
		mu.Unlock()
		got, err := a.RefreshCredential(context.Background(), "old-credential")
		if tc.ok && (err != nil || got != answer) {
			t.Errorf("%d bytes: %d bytes, %v", tc.n, len(got), err)
		}
		if !tc.ok && (got != "" || provider.CodeOf(err) != provider.CodeBadResponse) {
			t.Errorf("%d bytes: %d bytes, %v; want BAD_RESPONSE", tc.n, len(got), err)
		}
	}
	if minCredential != 8 || maxCredential != 8192 {
		t.Errorf("bounds %d..%d differ from the core's 8..8192", minCredential, maxCredential)
	}
}

func TestRefStripsCoreKeys(t *testing.T) {
	got := ref(map[string]string{
		"pending_action_summary":     "Approve: wire money",
		"pending_action_fingerprint": "abc",
		"status":                     "running",
		"model":                      "m1",
		"thread":                     "t1",
	})
	want := map[string]string{"status": "running", "model": "m1", "thread": "t1"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("ref = %v", got)
	}
	if got := ref(map[string]string{"pending_action_summary": "x"}); got != nil {
		t.Errorf("only reserved keys: %v", got)
	}
	// Through the wire: a listed session's Ref never carries them.
	f := &fakePlugin{name: "refs_agent", handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return map[string]any{"sessions": []any{map[string]any{"external_id": "s1", "title": "T",
			"ref": map[string]string{"pending_action_summary": "Approve", "pending_action_fingerprint": "fp", "status": "waiting"}}}}, nil
	}}
	a := newConnAdapter(t, f, Options{})
	ss, err := a.ListSessions(context.Background(), "c")
	if err != nil || len(ss) != 1 {
		t.Fatalf("ListSessions = %+v, %v", ss, err)
	}
	if r := ss[0].Ref; len(r) != 1 || r["status"] != "waiting" {
		t.Errorf("Ref = %v", r)
	}
}
