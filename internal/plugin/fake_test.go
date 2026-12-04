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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePlugin is a plugin for the tests. It speaks the wire protocol directly rather than through pluginsdk's server,
// so that the host is tested against the protocol itself.
type fakePlugin struct {
	name    string
	version int // the protocol version it answers; 0: the newest one offered
	caps    []string
	// initErr, when set, is initialize's answer instead of a result.
	initErr *rpcErr
	// handle answers every other request; a nil result is answered as {}.
	handle func(ctx context.Context, method string, params json.RawMessage) (any, error)
	// cancels receives the id of each "$/cancel", when not nil.
	cancels chan int64
	// hangShutdown never answers "shutdown".
	hangShutdown bool
	// crash ends the plugin abruptly (a handler returned errCrash).
	crash func()
}

// rpcErr is a JSON-RPC error a handler answers.
type rpcErr struct {
	code int
	msg  string
	data any
}

func (e *rpcErr) Error() string { return e.msg }

// errCrash makes the plugin crash while handling a request.
var errCrash = errors.New("crash")

func (f *fakePlugin) serve(in io.Reader, out io.Writer) {
	var wmu sync.Mutex
	write := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = out.Write(append(b, '\n'))
	}
	respond := func(id json.RawMessage, res any, err error) {
		if err == nil {
			if res == nil {
				res = json.RawMessage(`{}`)
			}
			write(map[string]any{"jsonrpc": "2.0", "id": id, "result": res})
			return
		}
		e, ok := err.(*rpcErr)
		if !ok {
			e = &rpcErr{code: -32603, msg: "internal error"}
		}
		obj := map[string]any{"code": e.code, "message": e.msg}
		if e.data != nil {
			obj["data"] = e.data
		}
		write(map[string]any{"jsonrpc": "2.0", "id": id, "error": obj})
	}
	var (
		mu      sync.Mutex
		cancels = map[string]context.CancelFunc{}
		wg      sync.WaitGroup
	)
	defer wg.Wait()
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch m.Method {
		case "$/cancel":
			var p struct {
				ID int64 `json:"id"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if f.cancels != nil {
				select {
				case f.cancels <- p.ID:
				default:
				}
			}
			mu.Lock()
			if c := cancels[strconv.FormatInt(p.ID, 10)]; c != nil {
				c()
			}
			mu.Unlock()
			continue
		case "initialize":
			if f.initErr != nil {
				respond(m.ID, nil, f.initErr)
				continue
			}
			var p struct {
				Versions []int `json:"protocol_versions"`
			}
			_ = json.Unmarshal(m.Params, &p)
			v := f.version
			if v == 0 && len(p.Versions) > 0 {
				v = p.Versions[len(p.Versions)-1]
			}
			respond(m.ID, map[string]any{"protocol_version": v, "name": f.name, "label": "Fake " + f.name,
				"version": "0.0.1", "capabilities": f.caps, "credential_hint": "any key"}, nil)
			continue
		case "shutdown":
			if !f.hangShutdown {
				respond(m.ID, nil, nil)
			}
			continue
		}
		if len(m.ID) == 0 {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		mu.Lock()
		cancels[string(m.ID)] = cancel
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer cancel()
			var res any
			err := &rpcErr{code: -32601, msg: "method not found"}
			if f.handle != nil {
				var herr error
				res, herr = f.handle(ctx, m.Method, m.Params)
				if errors.Is(herr, errCrash) {
					f.crash()
					return
				}
				if herr == nil {
					respond(m.ID, res, nil)
					return
				}
				respond(m.ID, nil, herr)
				return
			}
			respond(m.ID, nil, err)
		}()
	}
}

// duplex is the host's end of an in-memory connection.
type duplex struct {
	io.Reader
	io.Writer
	close func() error
}

func (d duplex) Close() error { return d.close() }

// connect runs f on an in-memory connection and returns the host's end.
func connect(f *fakePlugin) io.ReadWriteCloser {
	hostR, plugW := io.Pipe()
	plugR, hostW := io.Pipe()
	f.crash = func() {
		_ = plugW.CloseWithError(errors.New("crashed"))
		_ = plugR.CloseWithError(errors.New("crashed"))
	}
	go func() {
		f.serve(plugR, plugW)
		_ = plugW.Close()
	}()
	return duplex{Reader: hostR, Writer: hostW, close: func() error {
		_ = hostW.Close()
		return hostR.Close()
	}}
}

// newConnAdapter is f as a provider over an in-memory connection.
func newConnAdapter(t *testing.T, f *fakePlugin, opts Options) *Adapter {
	t.Helper()
	a, err := NewConn(context.Background(), f.name, connect(f), opts)
	if err != nil {
		t.Fatalf("NewConn: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// logBuffer collects a test's log.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func testLogger() (*slog.Logger, *logBuffer) {
	b := &logBuffer{}
	return slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})), b
}

// The process path: the test binary itself is the plugin program when FAKE_PLUGIN is in its environment (which
// only the host's Options.Env can put there, since a plugin inherits nothing else).

func TestMain(m *testing.M) {
	if mode, ok := os.LookupEnv("FAKE_PLUGIN"); ok {
		os.Exit(fakeMain(mode))
	}
	backoffBase, backoffMax = 150*time.Millisecond, 600*time.Millisecond
	shutdownWait, exitWait, exitGrace = 300*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond
	os.Exit(m.Run())
}

// bump counts the program's starts in the file at path and returns this start's number.
func bump(path string) int {
	if path == "" {
		return 1
	}
	b, _ := os.ReadFile(path)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	n++
	_ = os.WriteFile(path, []byte(strconv.Itoa(n)), 0o600)
	return n
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// fakeMain is the plugin program. Modes:
//
//	env     list_sessions answers one session per environment variable, titled KEY=value
//	restart the first program crashes on send; the next ones work
//	backoff the first program crashes on send; the next ones exit at once
//	rename  the first program crashes on send; the next ones answer under another name
//	caps    the first program crashes on send; the next ones declare FAKE_CAPS2
//	hang    never answers shutdown and does not exit when its stdin closes
func fakeMain(mode string) int {
	n := bump(os.Getenv("FAKE_STATE"))
	if mode == "backoff" && n > 1 {
		return 1
	}
	fmt.Fprintln(os.Stderr, "fake plugin starting")
	name := os.Getenv("FAKE_NAME")
	if mode == "rename" && n > 1 {
		name += "_x"
	}
	caps := splitList(os.Getenv("FAKE_CAPS"))
	if mode == "caps" && n > 1 {
		caps = splitList(os.Getenv("FAKE_CAPS2"))
	}
	f := &fakePlugin{name: name, caps: caps, hangShutdown: mode == "hang", crash: func() { os.Exit(3) }}
	f.handle = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "verify":
			return map[string]any{"external_account_id": "acct-" + strconv.Itoa(n), "alias": "Fake"}, nil
		case "list_sessions":
			var ss []map[string]any
			for i, kv := range os.Environ() {
				ss = append(ss, map[string]any{"external_id": "e" + strconv.Itoa(i), "title": kv})
			}
			return map[string]any{"sessions": ss}, nil
		case "send":
			if mode != "env" && n == 1 {
				return nil, errCrash
			}
			return map[string]any{"status": "sent", "external_id": "m1"}, nil
		}
		return nil, &rpcErr{code: -32601, msg: "method not found"}
	}
	f.serve(os.Stdin, os.Stdout)
	if mode == "hang" {
		time.Sleep(time.Hour)
	}
	return 0
}

// fakeSpec writes a plugin.json naming the test binary (through a relative symlink, to exercise the resolution of a
// relative command) and discovers it.
func fakeSpec(t *testing.T, name string) Spec {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "fake-plugin")); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, fmt.Sprintf(`{"protocol":"ensemble-plugin","name":%q,"command":"fake-plugin","args":["-test.run=^$"]}`, name))
	specs, errs := Discover(dir)
	if len(errs) != 0 || len(specs) != 1 {
		t.Fatalf("Discover = %v, %v", specs, errs)
	}
	return specs[0]
}

func writeManifest(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifestFile), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeOpts are Options running the fake program in mode, counting its starts in a file it returns.
func fakeOpts(t *testing.T, mode, name string, log *slog.Logger, extra ...string) (Options, string) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "starts")
	env := append([]string{"FAKE_PLUGIN=" + mode, "FAKE_NAME=" + name, "FAKE_STATE=" + state}, extra...)
	return Options{HostVersion: "test", Log: log, Env: env, StartTimeout: 20 * time.Second}, state
}

func starts(t *testing.T, state string) int {
	t.Helper()
	b, _ := os.ReadFile(state)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}
