package gemininative

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

const testClient = "123456789-abcdef.apps.googleusercontent.com"

// pngBytes is a picture's first bytes.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 64)...)

// fakeGoogle is Google's token endpoint, userinfo, ProcessQuery and generated-image host, offline, over HTTP/2.
type fakeGoogle struct {
	t  *testing.T
	ts *httptest.Server

	mu        sync.Mutex
	refreshes map[string]int // refresh token -> refreshes
	refused   map[string]bool
	turns     []seenTurn
	// answer decides what ProcessQuery answers to the access token's account.
	answer func(w http.ResponseWriter, account string, n int)
	images int
}

type seenTurn struct {
	Account string
	Header  http.Header
	Text    string
	Mode    uint64
}

func newFake(t *testing.T) *fakeGoogle {
	f := &fakeGoogle{t: t, refreshes: map[string]int{}, refused: map[string]bool{}}
	f.ts = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.ts.EnableHTTP2 = true
	f.ts.StartTLS()
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeGoogle) adapter(t *testing.T, o Options) *Adapter {
	o.Client = f.ts.Client()
	o.Origin, o.TokenURL, o.UserinfoURL, o.ImageOrigin = f.ts.URL, f.ts.URL+"/token", f.ts.URL+"/userinfo", f.ts.URL
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Second
	}
	return New(o)
}

func (f *fakeGoogle) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/token":
		_ = r.ParseForm()
		rt := r.PostForm.Get("refresh_token")
		f.mu.Lock()
		f.refreshes[rt]++
		n := f.refreshes[rt]
		refused := f.refused[rt]
		f.mu.Unlock()
		if r.PostForm.Get("client_id") != testClient || r.PostForm.Get("grant_type") != "refresh_token" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
			return
		}
		if refused {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"echo `+rt+`"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("at-%s-%d", rt, n), "expires_in": 3600})
	case r.URL.Path == "/userinfo":
		acct := account(r)
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": "sub-" + acct, "email": acct + "@example.com"})
	case r.URL.Path == RPCPath:
		if r.ProtoMajor != 2 {
			f.t.Errorf("ProcessQuery over HTTP/%d", r.ProtoMajor)
		}
		body, _ := io.ReadAll(r.Body)
		frames := splitFrames(f.t, body)
		tmpl := field(f.t, frames[0], 1000, 1001, 1).Bytes
		acct := account(r)
		f.mu.Lock()
		f.turns = append(f.turns, seenTurn{Account: acct, Header: r.Header.Clone(), Text: string(field(f.t, tmpl, 1, 1).Bytes),
			Mode: field(f.t, tmpl, 47).Uint})
		n := len(f.turns)
		answer := f.answer
		f.mu.Unlock()
		answer(w, acct, n)
	case strings.HasPrefix(r.URL.Path, "/gg-dl/"):
		f.mu.Lock()
		f.images++
		f.mu.Unlock()
		if r.Header.Get("authorization") == "" || !strings.HasSuffix(r.URL.Path, "=s0") {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write(pngBytes)
	default:
		w.WriteHeader(404)
	}
}

// account is the refresh token an access token "at-<rt>-<n>" was made from.
func account(r *http.Request) string {
	tok := strings.TrimPrefix(r.Header.Get("authorization"), "Bearer ")
	tok = strings.TrimPrefix(tok, "at-")
	if i := strings.LastIndex(tok, "-"); i > 0 {
		tok = tok[:i]
	}
	return tok
}

// stream writes frames then a gRPC status trailer.
func stream(w http.ResponseWriter, status string, frames ...[]byte) {
	w.Header().Set("content-type", "application/grpc")
	w.Header().Set("Trailer", "Grpc-Status")
	w.WriteHeader(200)
	for _, f := range frames {
		_, _ = w.Write(frameGRPC(f))
		w.(http.Flusher).Flush()
	}
	w.Header().Set("Grpc-Status", status)
}

func ok(text string, mode uint64, attribution string) func(http.ResponseWriter, string, int) {
	return func(w http.ResponseWriter, _ string, _ int) {
		half := text[:len(text)/2]
		stream(w, "0", resp{text: ptr(half), responseID: "r", mode: mode}.frame(),
			resp{text: ptr(text), responseID: "r", mode: mode, attribution: attribution, completed: true}.frame())
	}
}

func cred(accounts ...string) string {
	var slots []map[string]string
	for _, a := range accounts {
		slots = append(slots, map[string]string{"label": a, "refresh_token": a})
	}
	b, _ := json.Marshal(map[string]any{"client_id": testClient, "client_secret": "s3cret", "accounts": slots})
	return string(b)
}

func send(t *testing.T, a *Adapter, c, model, text string, history ...provider.Turn) (provider.SendResult, error) {
	t.Helper()
	return a.Send(context.Background(), c, provider.SessionRef{ExternalID: SessionID},
		provider.Outgoing{ClientID: "11111111-1111-4111-8111-111111111111", Text: text, Model: model},
		provider.SendContext{History: history})
}

func TestVerifyNamesOneAccountAndAPool(t *testing.T) {
	f := newFake(t)
	a := f.adapter(t, Options{})
	got, err := a.Verify(context.Background(), cred("alice"))
	if err != nil || got.ExternalAccountID != "google:sub-alice" || got.Alias != "alice@example.com" {
		t.Fatalf("%+v %v", got, err)
	}
	p1, err := a.Verify(context.Background(), cred("alice", "bob"))
	p2, _ := a.Verify(context.Background(), cred("bob", "alice"))
	if err != nil || !strings.HasPrefix(p1.ExternalAccountID, "pool:") || p1.ExternalAccountID != p2.ExternalAccountID ||
		p1.Alias != "alice@example.com +1" {
		t.Fatalf("%+v %+v %v", p1, p2, err)
	}
	if len(f.turns) != 0 {
		t.Fatal("verifying must never run a (billable) model turn")
	}
	f.refused["carol"] = true
	_, err = a.Verify(context.Background(), cred("carol"))
	if provider.CodeOf(err) != provider.CodeAuthFailed || strings.Contains(fmt.Sprint(err), "carol") {
		t.Fatalf("refused grant: %v", err)
	}
}

func TestSendAnswersWithTheModelAskedAndTheTranscript(t *testing.T) {
	f := newFake(t)
	f.answer = ok("Hello from Neon", 3, "Gemini 4 Neon")
	a := f.adapter(t, Options{})
	res, err := send(t, a, cred("alice"), "", "and now?",
		provider.Turn{Role: protocol.RoleUser, Text: "hi"}, provider.Turn{Role: protocol.RoleAssistant, Text: "hello"})
	if err != nil || res.Status != provider.Sent || res.Model != "gemini-neon" || len(res.Messages) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if b := res.Messages[1].Blocks; b[0].Text != "Hello from Neon" || b[0].Truncated || res.Messages[1].Role != protocol.RoleAssistant {
		t.Fatalf("answer %+v", res.Messages[1])
	}
	turn := f.turns[0]
	if turn.Mode != 3 || turn.Header.Get("content-type") != "application/grpc" || turn.Header.Get("te") != "trailers" ||
		turn.Header.Get("authorization") != "Bearer at-alice-1" {
		t.Fatalf("turn %+v", turn)
	}
	if want := "[Conversation]\n[User]\nhi\n\n[Assistant]\nhello\n\n[User]\nand now?"; turn.Text != want {
		t.Fatalf("prompt %q", turn.Text)
	}
	// The access token is cached: a second turn does not refresh again.
	f.answer = ok("Carbon here", 8, "Gemini 4 Carbon")
	if res, err := send(t, a, cred("alice"), "Gemini 4 Carbon", "x"); err != nil || res.Model != "gemini-carbon" || f.refreshes["alice"] != 1 {
		t.Fatalf("%+v %v refreshes %d", res, err, f.refreshes["alice"])
	}
	if f.turns[1].Mode != 8 {
		t.Fatal("Carbon is mode 8")
	}
	if _, err := send(t, a, cred("alice"), "gpt-9", "x"); provider.CodeOf(err) != provider.CodeModelUnavailable {
		t.Fatalf("unknown model: %v", err)
	}
}

func TestDowngradedAnswerIsRefusedNotShown(t *testing.T) {
	f := newFake(t)
	f.answer = ok("I am Hydrogen", 1, "Gemini 4 Hydrogen")
	a := f.adapter(t, Options{})
	if _, err := send(t, a, cred("alice", "bob"), "gemini-carbon", "x"); provider.CodeOf(err) != provider.CodeModelUnavailable {
		t.Fatalf("%v", err)
	}
	if len(f.turns) != 1 {
		t.Fatal("a downgrade may have been taken: it is never sent to another account")
	}
}

func TestQuotaRestsTheAccountAndFailsOverToTheNext(t *testing.T) {
	f := newFake(t)
	f.answer = func(w http.ResponseWriter, acct string, _ int) {
		if acct == "alice" {
			w.Header().Set("retry-after", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		ok("from bob", 3, "Gemini 4 Neon")(w, acct, 0)
	}
	now := time.Unix(1_800_000_000, 0)
	a := f.adapter(t, Options{Now: func() time.Time { return now }})
	c := cred("alice", "bob")
	res, err := send(t, a, c, "", "one")
	if err != nil || res.Messages[1].Blocks[0].Text != "from bob" {
		t.Fatalf("%+v %v", res, err)
	}
	// Round robin would start at bob now, then alice; alice rests for Neon, so only bob is asked.
	f.turns = nil
	for range 3 {
		if _, err := send(t, a, c, "", "again"); err != nil {
			t.Fatal(err)
		}
	}
	for _, turn := range f.turns {
		if turn.Account != "bob" {
			t.Fatalf("resting alice was asked: %+v", f.turns)
		}
	}
	// Hydrogen's allowance is another: alice may answer it.
	f.turns = nil
	f.answer = ok("fast", 1, "Gemini 4 Hydrogen")
	for range 2 {
		if _, err := send(t, a, c, "hydrogen", "x"); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.turns) != 2 || f.turns[0].Account == f.turns[1].Account {
		t.Fatalf("round robin over both for Hydrogen: %+v", f.turns)
	}
	st := a.PoolStatus(c)
	if st[0].Reason != "quota" || !st[0].RestUntil.Equal(now.Add(2*time.Minute)) || !st[1].RestUntil.IsZero() {
		t.Fatalf("status %+v", st)
	}
	// Once every account rests, the send is refused with when to try again.
	f.answer = func(w http.ResponseWriter, _ string, _ int) { stream(w, "8") }
	_, err = send(t, a, c, "", "x")
	var pe *provider.Error
	if !asErr(err, &pe) || pe.Code != provider.CodeRateLimited || pe.RetryAfter <= 0 {
		t.Fatalf("%v", err)
	}
	n := len(f.turns)
	_, err = send(t, a, c, "", "x")
	if provider.CodeOf(err) != provider.CodeRateLimited || len(f.turns) != n {
		t.Fatal("a resting pool asks nobody")
	}
	now = now.Add(2 * time.Hour)
	f.answer = ok("back", 3, "Gemini 4 Neon")
	if _, err := send(t, a, c, "", "x"); err != nil {
		t.Fatalf("after the rest: %v", err)
	}
}

func asErr(err error, pe **provider.Error) bool {
	e, ok := err.(*provider.Error)
	*pe = e
	return ok
}

func TestQuotaDowngradeInTheAnswerFailsOver(t *testing.T) {
	f := newFake(t)
	f.answer = func(w http.ResponseWriter, acct string, _ int) {
		if acct == "alice" {
			stream(w, "0", resp{mode: 1, downgrade: 2}.frame())
			return
		}
		ok("bob", 3, "neon")(w, acct, 0)
	}
	a := f.adapter(t, Options{})
	if res, err := send(t, a, cred("alice", "bob"), "", "x"); err != nil || res.Messages[1].Blocks[0].Text != "bob" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRefusedTokenIsRefreshedOnceThenTheAccountRests(t *testing.T) {
	f := newFake(t)
	f.answer = func(w http.ResponseWriter, acct string, n int) {
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ok("after refresh", 3, "neon")(w, acct, 0)
	}
	a := f.adapter(t, Options{})
	res, err := send(t, a, cred("alice"), "", "x")
	if err != nil || res.Messages[1].Blocks[0].Text != "after refresh" || f.refreshes["alice"] != 2 {
		t.Fatalf("%+v %v %d", res, err, f.refreshes["alice"])
	}
	// A revoked grant rests that account; the other answers.
	f.refused["alice"] = true
	a = f.adapter(t, Options{})
	f.answer = ok("bob", 3, "neon")
	if res, err := send(t, a, cred("alice", "bob"), "", "x"); err != nil || res.Messages[1].Blocks[0].Text != "bob" {
		t.Fatalf("%+v %v", res, err)
	}
	if st := a.PoolStatus(cred("alice", "bob")); st[0].Reason != "auth" {
		t.Fatalf("%+v", st)
	}
	_, err = send(t, a, cred("alice"), "", "x")
	if provider.CodeOf(err) != provider.CodeRateLimited && provider.CodeOf(err) != provider.CodeAuthFailed {
		t.Fatalf("%v", err)
	}
}

func TestBrokenOrRefusedTurnsAreNeverRetriedElsewhere(t *testing.T) {
	f := newFake(t)
	a := f.adapter(t, Options{})
	f.answer = func(w http.ResponseWriter, _ string, _ int) {
		w.Header().Set("content-type", "application/grpc")
		w.WriteHeader(200)
		_, _ = w.Write(frameGRPC(resp{text: ptr("partial"), mode: 3}.frame())[:9])
	}
	res, err := send(t, a, cred("alice", "bob"), "", "x")
	if err != nil || res.Status != provider.Unconfirmed || len(f.turns) != 1 {
		t.Fatalf("%+v %v turns %d", res, err, len(f.turns))
	}
	f.turns = nil
	f.answer = func(w http.ResponseWriter, _ string, _ int) { stream(w, "0", resp{refused: true}.frame()) }
	res, err = send(t, a, cred("alice", "bob"), "", "x")
	if err != nil || res.Messages[1].Blocks[0].Status != "refused" || len(f.turns) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	f.answer = func(w http.ResponseWriter, _ string, _ int) { stream(w, "14") }
	if _, err := send(t, a, cred("alice"), "", "x"); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Fatalf("%v", err)
	}
	f.answer = func(w http.ResponseWriter, _ string, _ int) {
		stream(w, "0", resp{text: ptr("not done"), mode: 3}.frame())
	}
	res, _ = send(t, a, cred("alice"), "", "x")
	if !res.Messages[1].Blocks[0].Truncated {
		t.Fatal("an answer that never said complete is truncated")
	}
}

func TestNanoBananaSavesPicturesAndFetchesOnlyGoogle(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	good := "https://" + ImageHost + "/gg-dl/abcdefghijklmnopqrstuvwxyz"
	evil := "https://evil.example/gg-dl/abcdefghijklmnopqrstuvwxyz"
	f.answer = func(w http.ResponseWriter, _ string, _ int) {
		stream(w, "0", resp{text: ptr("Here it is http://googleusercontent.com/image_generation_content/0"), mode: 1, completed: true,
			images: []string{good, evil}}.frame())
	}
	a := f.adapter(t, Options{MediaDir: dir})
	res, err := send(t, a, cred("alice"), "nano banana", "a cat")
	if err != nil {
		t.Fatal(err)
	}
	if shown, note := (&Adapter{}).ShowOutgoing("a cat", "nano-banana", false); shown != f.turns[0].Text || note != "" {
		t.Fatalf("the card shows %q %q, %q went out", shown, note, f.turns[0].Text)
	}
	if shown, note := (&Adapter{}).ShowOutgoing("a cat", "", false); shown != "a cat" || note != provider.HistoryNote {
		t.Fatalf("a plain turn's card: %q %q", shown, note)
	}
	if f.turns[0].Text != imagePrompt("a cat") || f.turns[0].Mode != 1 {
		t.Fatalf("%+v", f.turns[0])
	}
	blocks := res.Messages[1].Blocks
	if blocks[0].Text != "Here it is" || blocks[1].Type != "attachment" || blocks[1].Kind != "image" {
		t.Fatalf("%+v", blocks)
	}
	fi, err := os.Stat(blocks[1].Name)
	if err != nil || fi.Mode().Perm() != 0o600 || filepath.Dir(blocks[1].Name) != dir {
		t.Fatalf("%v %v", fi, err)
	}
	if f.images != 1 || !strings.Contains(blocks[2].Text, "1 张") {
		t.Fatalf("only Google's picture is fetched: %d %+v", f.images, blocks)
	}
}

func TestPlainHTTP1ClientIsRefused(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = io.WriteString(w, `{"access_token":"at","expires_in":3600}`)
			return
		}
		w.WriteHeader(200)
	}))
	defer ts.Close()
	a := New(Options{Client: ts.Client(), Origin: ts.URL, TokenURL: ts.URL + "/token"})
	if _, err := send(t, a, cred("alice"), "", "x"); provider.CodeOf(err) != "HTTP2_UNAVAILABLE" {
		t.Fatalf("%v", err)
	}
}

func TestSafeImageURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://lh3.googleusercontent.com/gg-dl/abcdefghijklmnop":      "https://lh3.googleusercontent.com/gg-dl/abcdefghijklmnop=s0",
		"https://lh3.googleusercontent.com/gg-dl/abcdefghijklmnop=w512": "https://lh3.googleusercontent.com/gg-dl/abcdefghijklmnop=w512",
		"http://lh3.googleusercontent.com/gg-dl/abcdefghijklmnop":       "",
		"https://lh3.googleusercontent.com.evil/gg-dl/abcdefghijklmnop": "",
		"https://u@lh3.googleusercontent.com/gg-dl/abcdefghijklmnop":    "",
		"https://lh3.googleusercontent.com/gg-dl/abcdefghijklmnop?x=1":  "",
		"https://lh3.googleusercontent.com/other/abcdefghijklmnop":      "",
		"https://lh3.googleusercontent.com/gg-dl/../../etc/passwd":      "",
	} {
		got, _ := safeImageURL(raw, ImageHost)
		if got != want {
			t.Errorf("%s: %q", raw, got)
		}
	}
}

func TestCapabilitiesMatchTheType(t *testing.T) {
	a := New(Options{})
	for _, c := range a.Capabilities() {
		if !provider.Offers(a, c) {
			t.Errorf("declares %s it does not have", c)
		}
	}
	if !provider.SupportsModels(a) || provider.CanStart(a) {
		t.Fatal("models yes, start no")
	}
	cat, _ := a.ListModels(context.Background(), "")
	if len(cat.Models) != len(Models) || cat.Current != DefaultModel {
		t.Fatalf("%+v", cat)
	}
}
