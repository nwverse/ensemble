package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

func TestDiscover(t *testing.T) {
	root := t.TempDir()
	good := func(name string) string {
		return `{"protocol":"ensemble-plugin","name":"` + name + `","command":"./run","args":["-x"]}`
	}
	// A directory of plugin directories.
	writeManifest(t, filepath.Join(root, "many", "b_agent"), good("b_agent"))
	writeManifest(t, filepath.Join(root, "many", "a_agent"), good("a_agent"))
	writeManifest(t, filepath.Join(root, "many", "off"), `{"protocol":"ensemble-plugin","name":"off_agent","command":"x","disabled":true}`)
	writeManifest(t, filepath.Join(root, "many", "broken"), `{"protocol":`)
	writeManifest(t, filepath.Join(root, "many", "wrongproto"), `{"protocol":"other","name":"w_agent","command":"x"}`)
	writeManifest(t, filepath.Join(root, "many", "badname"), `{"protocol":"ensemble-plugin","name":"Bad-Name","command":"x"}`)
	writeManifest(t, filepath.Join(root, "many", "nocmd"), `{"protocol":"ensemble-plugin","name":"nocmd_agent"}`)
	// A plugin directory, and a manifest named directly.
	writeManifest(t, filepath.Join(root, "one"), good("one_agent"))
	writeManifest(t, filepath.Join(root, "file"), good("file_agent"))

	specs, errs := Discover(filepath.Join(root, "many"), filepath.Join(root, "one"),
		filepath.Join(root, "file", manifestFile), filepath.Join(root, "missing"), "",
		filepath.Join(root, "one")) // twice: found once
	var names []string
	for _, s := range specs {
		names = append(names, s.Manifest.Name)
	}
	if want := []string{"a_agent", "b_agent", "one_agent", "file_agent"}; !slices.Equal(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
	if len(errs) != 4 {
		t.Errorf("errs = %v, want 4 (malformed, protocol, name, command)", errs)
	}
	one := specs[2]
	if one.Dir != filepath.Join(root, "one") || one.Path != filepath.Join(root, "one", manifestFile) {
		t.Errorf("spec = %+v", one)
	}
	if got := one.command(); got != filepath.Join(root, "one", "run") {
		t.Errorf("command = %q", got)
	}
	if specs, errs := Discover(filepath.Join(root, "nothing-here")); len(specs) != 0 || len(errs) != 0 {
		t.Errorf("missing path: %v, %v", specs, errs)
	}
}

func TestProcessEnvAllowlistAndDescribe(t *testing.T) {
	t.Setenv("PERSONA_HUB_TOKEN", "hub-secret")
	t.Setenv("MY_SECRET_KEY", "secret")
	t.Setenv("LANG", "C.UTF-8")
	log, logs := testLogger()
	opts, _ := fakeOpts(t, "env", "env_agent", log, "EXTRA_OK=1")
	a, err := Start(context.Background(), fakeSpec(t, "env_agent"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ss, err := a.ListSessions(context.Background(), "cred")
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]bool{}
	for _, s := range ss {
		env[s.Title] = true
		if k, _, _ := strings.Cut(s.Title, "="); strings.HasPrefix(k, "PERSONA_") || k == "MY_SECRET_KEY" {
			t.Errorf("the plugin got %s", k)
		}
		k, _, _ := strings.Cut(s.Title, "=")
		if !slices.Contains(envAllowlist, k) && !slices.Contains([]string{"EXTRA_OK", "ENSEMBLE_PLUGIN_PROTOCOL",
			"FAKE_PLUGIN", "FAKE_NAME", "FAKE_STATE"}, k) {
			t.Errorf("unexpected variable %s", k)
		}
	}
	for _, want := range []string{"ENSEMBLE_PLUGIN_PROTOCOL=1", "EXTRA_OK=1", "LANG=C.UTF-8"} {
		if !env[want] {
			t.Errorf("the plugin lacks %s", want)
		}
	}
	d := provider.Describe(a)
	if d.Origin != provider.OriginPlugin || d.Label != "Fake env_agent" || d.Version != "0.0.1" || d.ProtocolVersion != 1 ||
		d.Connection != protocol.ConnectionServer || len(d.Capabilities) != 0 {
		t.Errorf("Describe = %+v", d)
	}
	if a.CredentialHint() != "any key" {
		t.Errorf("hint = %q", a.CredentialHint())
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "fake plugin starting") {
		t.Errorf("stderr not forwarded: %s", logs)
	}
}

func TestHandshake(t *testing.T) {
	ctx := context.Background()
	a := newConnAdapter(t, &fakePlugin{name: "hs_agent"}, Options{})
	if a.protocolVersion != pluginsdk.ProtocolVersion {
		t.Errorf("version = %d", a.protocolVersion)
	}
	for _, tc := range []struct {
		name string
		f    *fakePlugin
		want string
	}{
		{"version", &fakePlugin{name: "hs_agent", version: pluginsdk.ProtocolVersion + 1}, "protocol version"},
		{"no common version", &fakePlugin{name: "hs_agent", initErr: &rpcErr{code: -32602, msg: "speaks 7"}}, "-32602"},
		{"name", &fakePlugin{name: "other_agent"}, "another name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewConn(ctx, "hs_agent", connect(tc.f), Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := NewConn(ctx, "Bad Name", connect(&fakePlugin{name: "Bad Name"}), Options{}); err == nil {
		t.Error("an invalid name was accepted")
	}
	// A plugin that never answers is given up after StartTimeout.
	silentR, _ := io.Pipe()
	_, silentW := io.Pipe()
	start := time.Now()
	if _, err := NewConn(ctx, "hs_agent", duplex{silentR, silentW, func() error { return silentR.Close() }},
		Options{StartTimeout: 100 * time.Millisecond}); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("silent plugin: %v after %v", err, time.Since(start))
	}
}

func TestCapabilities(t *testing.T) {
	log, logs := testLogger()
	var sent pluginsdk.SendParams
	f := &fakePlugin{name: "cap_agent",
		caps: []string{"history", "machine", "teleport", "start", "quota", "start_options", "quota", "pending_actions"},
		handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "send":
				_ = json.Unmarshal(params, &sent)
				return map[string]any{"status": "sent"}, nil
			case "read_quota":
				return map[string]any{"quota": []map[string]any{{"kind": "tokens", "limit": 10, "remaining": 4}}}, nil
			case "start_session":
				var p pluginsdk.StartParams
				_ = json.Unmarshal(params, &p)
				return map[string]any{"session": map[string]any{"external_id": "s-" + p.Model, "title": p.Title},
					"result": map[string]any{"status": "sent"}}, nil
			}
			t.Errorf("unexpected call %s", method)
			return nil, &rpcErr{code: -32601, msg: "no"}
		}}
	a := newConnAdapter(t, f, Options{Log: log})
	want := []provider.Capability{provider.CapQuota, provider.CapStart, provider.CapStartOptions, provider.CapHistory}
	if got := a.Capabilities(); !slices.Equal(got, want) {
		t.Errorf("Capabilities = %v, want %v", got, want)
	}
	for _, c := range []string{"machine", "start_options", "pending_actions"} {
		if !strings.Contains(logs.String(), "capability="+c) || !strings.Contains(logs.String(), "level=WARN") {
			t.Errorf("no warning about %s: %s", c, logs)
		}
	}
	if !strings.Contains(logs.String(), `level=DEBUG msg="plugin: unknown capability ignored" plugin=cap_agent capability=teleport`) {
		t.Errorf("teleport: %s", logs)
	}

	ctx := context.Background()
	if _, ok := provider.As[provider.ModelLister](a, provider.CapModels); ok {
		t.Error("models offered without being declared")
	}
	if _, ok := provider.As[provider.Interrupter](a, provider.CapInterrupt); ok {
		t.Error("interrupt offered without being declared")
	}
	if _, ok := provider.As[provider.MCPConnectorReader](a, provider.CapMCPRead); ok {
		t.Error("an interface the adapter lacks")
	}
	q, ok := provider.As[provider.QuotaReader](a, provider.CapQuota)
	if !ok {
		t.Fatal("quota not offered")
	}
	if r, err := q.ReadQuota(ctx, "c"); err != nil || len(r) != 1 || r[0].Remaining != 4 {
		t.Errorf("ReadQuota = %v, %v", r, err)
	}
	so, ok := provider.As[provider.SessionCreatorWithOptions](a, provider.CapStartOptions)
	if !ok || !provider.CanStart(a) {
		t.Fatal("start_options not offered")
	}
	if rs, sr, err := so.CreateSessionWithOptions(ctx, "c", "hi", provider.StartOptions{Title: "T", Model: "m1"}); err != nil ||
		rs.ExternalID != "s-m1" || rs.Title != "T" || sr.Status != provider.Sent {
		t.Errorf("CreateSessionWithOptions = %+v, %+v, %v", rs, sr, err)
	}
	if !a.WantsHistory() {
		t.Error("history declared but not wanted")
	}
	// Undeclared capabilities are refused without calling the plugin (handle fails the test if called).
	if _, err := a.ListModels(ctx, "c"); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Errorf("ListModels err = %v", err)
	}
	if err := a.Interrupt(ctx, "c", provider.SessionRef{ExternalID: "s"}); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Errorf("Interrupt err = %v", err)
	}
	if _, err := a.Send(ctx, "c", provider.SessionRef{ExternalID: "s", Ref: map[string]string{"k": "v"}},
		provider.Outgoing{ClientID: "cid", Text: "hello", Model: "m"},
		provider.SendContext{History: []provider.Turn{{Role: "user", Text: "before"}}}); err != nil {
		t.Fatal(err)
	}
	if sent.Credential != "c" || sent.ClientID != "cid" || sent.Text != "hello" || sent.Model != "m" ||
		sent.Session.Ref["k"] != "v" || len(sent.History) != 1 || sent.History[0].Text != "before" {
		t.Errorf("send params = %+v", sent)
	}
	d := provider.Describe(a)
	if !slices.Equal(d.Capabilities, want) {
		t.Errorf("Describe capabilities = %v", d.Capabilities)
	}

	// Without history, no history is sent.
	b := newConnAdapter(t, &fakePlugin{name: "nohist_agent", handle: f.handle}, Options{})
	sent = pluginsdk.SendParams{}
	if _, err := b.Send(ctx, "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"},
		provider.SendContext{History: []provider.Turn{{Role: "user", Text: "before"}}}); err != nil {
		t.Fatal(err)
	}
	if len(sent.History) != 0 || b.WantsHistory() || provider.CanStart(b) {
		t.Errorf("no-history plugin: %+v", sent)
	}
}

func TestErrorMapping(t *testing.T) {
	const cred = "sk-very-secret-credential-123"
	long := strings.Repeat("x", 1000)
	var answer error
	var result any
	f := &fakePlugin{name: "err_agent", handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return result, answer
	}}
	a := newConnAdapter(t, f, Options{})
	ctx := context.Background()
	ref := provider.SessionRef{ExternalID: "s"}

	refusals := []struct {
		data any
		want provider.Error
	}{
		{map[string]any{"code": "AUTH_FAILED", "http_status": 401}, provider.Error{Code: "AUTH_FAILED", HTTPStatus: 401}},
		{map[string]any{"code": "RATE_LIMITED", "retryable": true, "retry_after_ms": 1500},
			provider.Error{Code: "RATE_LIMITED", Retryable: true, RetryAfter: 1500 * time.Millisecond}},
		{map[string]any{"code": "MY_OWN_CODE", "http_status": 999, "retry_after_ms": int64(math.MaxInt64)},
			provider.Error{Code: "MY_OWN_CODE", RetryAfter: 24 * time.Hour}},
	}
	for _, r := range refusals {
		answer = &rpcErr{code: pluginsdk.CodeRefused, msg: "refused", data: r.data}
		_, err := a.Send(ctx, cred, ref, provider.Outgoing{Text: "x"}, provider.SendContext{})
		var pe *provider.Error
		if !errors.As(err, &pe) || *pe != r.want {
			t.Errorf("%v: err = %#v, want %+v", r.data, err, r.want)
		}
	}

	plain := []error{
		&rpcErr{code: pluginsdk.CodeRefused, msg: "no data"},
		&rpcErr{code: pluginsdk.CodeRefused, msg: "lower-case", data: map[string]any{"code": "auth_failed"}},
		&rpcErr{code: pluginsdk.CodeRefused, msg: "bad data", data: "AUTH_FAILED"},
		&rpcErr{code: -32603, msg: "boom " + cred + " " + long},
		&rpcErr{code: -32602, msg: long + cred},
		errors.New("anything"),
	}
	for _, e := range plain {
		answer = e
		_, err := a.Send(ctx, cred, ref, provider.Outgoing{Text: "x"}, provider.SendContext{})
		if err == nil || provider.IsRefusal(err) {
			t.Errorf("%v: err = %v, want a non-refusal", e, err)
			continue
		}
		if strings.Contains(err.Error(), cred) || strings.Contains(err.Error(), cred[:12]) {
			t.Errorf("the credential is in %q", err)
		}
		if strings.Contains(err.Error(), strings.Repeat("x", maxErrorText+1)) {
			t.Errorf("too much plugin text in %q", err)
		}
	}

	// A malformed answer: not a refusal.
	answer, result = nil, json.RawMessage(`"not an object"`)
	if _, err := a.Send(ctx, cred, ref, provider.Outgoing{Text: "x"}, provider.SendContext{}); err == nil || provider.IsRefusal(err) {
		t.Errorf("malformed answer: %v", err)
	}
	// A request too large for a frame never leaves the host: a refusal.
	big := strings.Repeat("y", pluginsdk.MaxFrameBytes)
	if _, err := a.Send(ctx, cred, ref, provider.Outgoing{Text: big}, provider.SendContext{}); provider.CodeOf(err) != codeTooLarge {
		t.Errorf("too large: %v", err)
	}
	// Verify without an account id is BAD_RESPONSE.
	result = map[string]any{"alias": "nobody"}
	if _, err := a.Verify(ctx, cred); provider.CodeOf(err) != provider.CodeBadResponse {
		t.Errorf("Verify without id: %v", err)
	}
}

func TestSanitize(t *testing.T) {
	longTitle := strings.Repeat("é", maxTitle+10)
	longID := strings.Repeat("i", maxID+1)
	ss := sessions([]pluginsdk.Session{
		{ExternalID: "a", Title: longTitle, Kind: "weird", LastActivityMs: -5, AvatarURL: "http://x/a.png",
			Ref: map[string]string{"k": "v", "": "e", "big": longID}},
		{ExternalID: ""},
		{ExternalID: longID},
		{ExternalID: "a", Title: "duplicate"},
		{ExternalID: "b", Kind: "side", ParentExternalID: longID, AvatarURL: "https://example.com/a.png"},
		{ExternalID: "c", AvatarURL: "data:image/png;base64,iVBORw0KGgo="},
		{ExternalID: "d", AvatarURL: "data:text/html;base64,PGI+"},
		{ExternalID: "e", AvatarURL: "data:image/png;base64," + strings.Repeat("A", maxAvatarData)},
		{ExternalID: "f", AvatarURL: "https://user:pw@example.com/a.png"},
		{ExternalID: "g", AvatarURL: "javascript:alert(1)"},
	})
	if len(ss) != 7 {
		t.Fatalf("sessions = %+v", ss)
	}
	a := ss[0]
	if len([]rune(a.Title)) != maxTitle || a.Kind != protocol.KindMain || a.LastActivityMs != 0 || a.AvatarURL != "" ||
		len(a.Ref) != 1 || a.Ref["k"] != "v" {
		t.Errorf("session a = %+v", a)
	}
	if b := ss[1]; b.Kind != protocol.KindSide || b.ParentExternalID != "" || b.AvatarURL != "https://example.com/a.png" {
		t.Errorf("session b = %+v", b)
	}
	if ss[2].AvatarURL == "" {
		t.Error("a small data:image avatar was dropped")
	}
	for _, s := range ss[3:] {
		if s.AvatarURL != "" {
			t.Errorf("avatar kept: %s", s.ExternalID)
		}
	}
	many := map[string]string{}
	for i := range 100 {
		many[string(rune('a'+i%26))+strings.Repeat("k", i)] = "v"
	}
	if got := ref(many); len(got) != maxRefEntries {
		t.Errorf("ref entries = %d", len(got))
	}
	var lots []pluginsdk.Session
	for i := range maxSessions + 10 {
		lots = append(lots, pluginsdk.Session{ExternalID: strings.Repeat("s", 1+i%200) + string(rune('a'+i/200))})
	}
	if got := sessions(lots); len(got) != maxSessions {
		t.Errorf("sessions = %d", len(got))
	}

	ms := messages([]pluginsdk.Message{
		{ExternalID: "m1", Role: "robot", CreateTimeMs: -1, Blocks: []pluginsdk.Block{
			{Type: "text", Text: strings.Repeat("t", maxBlockText+5)},
			{Type: "html", Text: "<b>x</b>"},
			{Type: "html"},
			{Type: "attachment", Name: "f", URL: "http://insecure/f"},
			{Type: "attachment", Name: "g", URL: "https://example.com/g"},
			{Type: "tool-call", Name: "run", Input: json.RawMessage(`{"a":1}`)},
		}},
		{ExternalID: "", Role: "user"},
		{ExternalID: "m2", Role: "tool"},
	})
	if len(ms) != 2 || ms[0].Role != protocol.RoleAssistant || ms[1].Role != protocol.RoleTool || ms[0].CreateTimeMs != 0 {
		t.Fatalf("messages = %+v", ms)
	}
	bl := ms[0].Blocks
	if len(bl) != 5 || len(bl[0].Text) != maxBlockText || !bl[0].Truncated || bl[1].Type != "text" || bl[1].Text != "<b>x</b>" ||
		bl[2].URL != "" || bl[3].URL != "https://example.com/g" || string(bl[4].Input) != `{"a":1}` {
		t.Errorf("blocks = %+v", bl)
	}
	for _, b := range bl {
		if b.Raw != nil {
			t.Error("Raw set")
		}
	}
	var page []pluginsdk.Message
	for i := range maxMessages + 5 {
		page = append(page, pluginsdk.Message{ExternalID: "m" + strings.Repeat("x", i%100) + string(rune('A'+i/100)), Position: int64(i)})
	}
	if got := messages(page); len(got) != maxMessages || got[0].Position != 5 {
		t.Errorf("messages = %d, first %d", len(got), got[0].Position)
	}

	q := quota([]pluginsdk.Quota{
		{Kind: "tokens", Limit: 10, Remaining: -3, ResetsAt: -1},
		{Kind: "bananas", Limit: 1},
		{Kind: "requests", Limit: math.NaN()},
		{Kind: "credits", Remaining: math.Inf(1)},
		{Kind: "window", Window: "5h", Exhausted: true},
	})
	if len(q) != 2 || q[0].Remaining != 0 || q[0].ResetsAt != 0 || q[1].Window != "5h" || !q[1].Exhausted {
		t.Errorf("quota = %+v", q)
	}

	for _, tc := range []struct {
		in   pluginsdk.SendResult
		want provider.SendResult
	}{
		{pluginsdk.SendResult{Status: "sent", ExternalID: "x"}, provider.SendResult{Status: provider.Sent, ExternalID: "x"}},
		{pluginsdk.SendResult{Status: "unconfirmed", Error: "TIMEOUT"}, provider.SendResult{Status: provider.Unconfirmed, Error: "TIMEOUT"}},
		{pluginsdk.SendResult{Status: "unconfirmed", Error: "a long story"}, provider.SendResult{Status: provider.Unconfirmed}},
		{pluginsdk.SendResult{Status: "maybe"}, provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeBadResponse}},
		{pluginsdk.SendResult{Status: ""}, provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeBadResponse}},
	} {
		got := sendResult(tc.in)
		if got.Status != tc.want.Status || got.Error != tc.want.Error || got.ExternalID != tc.want.ExternalID {
			t.Errorf("sendResult(%+v) = %+v", tc.in, got)
		}
	}
	if c := confirmation(pluginsdk.Confirmation{Status: "perhaps"}); c.Status != provider.ConfirmUnknown {
		t.Errorf("confirmation = %+v", c)
	}
	if c := confirmation(pluginsdk.Confirmation{Status: "failed", Error: "GONE"}); c.Status != provider.ConfirmFailed || c.Error != "GONE" {
		t.Errorf("confirmation = %+v", c)
	}
	var opts []pluginsdk.ModelOption
	for i := range maxModels + 20 {
		opts = append(opts, pluginsdk.ModelOption{ID: "m" + strings.Repeat("x", i)})
	}
	opts = append([]pluginsdk.ModelOption{{ID: ""}, {ID: longID}}, opts...)
	if mc := models(pluginsdk.ModelCatalog{Current: longID, Models: opts}); len(mc.Models) != maxModels || mc.Current != "" {
		t.Errorf("models = %d, current %q", len(mc.Models), mc.Current)
	}
	if _, err := account(pluginsdk.Account{ExternalAccountID: longID}); provider.CodeOf(err) != provider.CodeBadResponse {
		t.Errorf("account with a long id: %v", err)
	}
	if ra, err := account(pluginsdk.Account{ExternalAccountID: "x", Alias: strings.Repeat("a", 1000)}); err != nil || len(ra.Alias) != maxAlias {
		t.Errorf("account = %+v, %v", ra, err)
	}
	if got := safeText("a\nb\x00c", "", 10); got != "a b c" {
		t.Errorf("safeText = %q", got)
	}
}

func TestRefreshCredentialBound(t *testing.T) {
	answer := ""
	f := &fakePlugin{name: "ref_agent", caps: []string{"credential_refresh"},
		handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"credential": answer}, nil
		}}
	a := newConnAdapter(t, f, Options{})
	answer = "fresh-credential"
	if got, err := a.RefreshCredential(context.Background(), "old"); err != nil || got != "fresh-credential" {
		t.Errorf("RefreshCredential = %q, %v", got, err)
	}
	answer = strings.Repeat("c", maxCredential+1)
	if _, err := a.RefreshCredential(context.Background(), "old"); provider.CodeOf(err) != provider.CodeBadResponse {
		t.Errorf("too long: %v", err)
	}
}

func TestCancelSendsCancel(t *testing.T) {
	f := &fakePlugin{name: "cancel_agent", cancels: make(chan int64, 4),
		handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	a := newConnAdapter(t, f, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err := a.ListSessions(ctx, "c")
	if !errors.Is(err, context.Canceled) || provider.IsRefusal(err) {
		t.Fatalf("err = %v", err)
	}
	select {
	case id := <-f.cancels:
		if id < 2 { // 1 was initialize
			t.Errorf("canceled id %d", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no $/cancel")
	}
	// A call without a deadline gets CallTimeout.
	b := newConnAdapter(t, &fakePlugin{name: "slow_agent", handle: f.handle}, Options{CallTimeout: 50 * time.Millisecond})
	if _, err := b.ListSessions(context.Background(), "c"); !errors.Is(err, context.DeadlineExceeded) || provider.IsRefusal(err) {
		t.Errorf("timeout err = %v", err)
	}
}

func TestCrashDuringSendIsUnconfirmed(t *testing.T) {
	f := &fakePlugin{name: "crash_agent", handle: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "send" {
			return nil, errCrash
		}
		return map[string]any{"sessions": []any{}}, nil
	}}
	a := newConnAdapter(t, f, Options{})
	_, err := a.Send(context.Background(), "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{})
	if err == nil || provider.IsRefusal(err) {
		t.Fatalf("err = %v, want a non-refusal", err)
	}
	// A NewConn plugin is never reopened.
	if _, err := a.ListSessions(context.Background(), "c"); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Errorf("after the crash: %v", err)
	}
}

func TestRawProtocol(t *testing.T) {
	log, logs := testLogger()
	hostR, plugW := io.Pipe()
	plugR, hostW := io.Pipe()
	type result struct {
		a   *Adapter
		err error
	}
	done := make(chan result, 1)
	go func() {
		a, err := NewConn(context.Background(), "raw_agent", duplex{hostR, hostW, func() error {
			_ = hostW.Close()
			return hostR.Close()
		}}, Options{Log: log})
		done <- result{a, err}
	}()
	dec := json.NewDecoder(plugR)
	writeLine := func(s string) {
		if _, err := plugW.Write([]byte(s + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	var init struct {
		ID     int64                      `json:"id"`
		Method string                     `json:"method"`
		Params pluginsdk.InitializeParams `json:"params"`
	}
	if err := dec.Decode(&init); err != nil || init.Method != "initialize" || init.Params.Host != "ensemble" ||
		!slices.Equal(init.Params.ProtocolVersions, []int{pluginsdk.MinProtocolVersion, pluginsdk.ProtocolVersion}[:pluginsdk.ProtocolVersion-pluginsdk.MinProtocolVersion+1]) {
		t.Fatalf("initialize = %+v, %v", init, err)
	}
	// A request to the host gets "method not found"; a log notification is logged; garbage is ignored.
	writeLine(`{"jsonrpc":"2.0","id":"p1","method":"club_agent_send","params":{}}`)
	var reply struct {
		ID    string `json:"id"`
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := dec.Decode(&reply); err != nil || reply.ID != "p1" || reply.Error.Code != pluginsdk.CodeMethodNotFound {
		t.Fatalf("reply = %+v, %v", reply, err)
	}
	writeLine(`{"jsonrpc":"2.0","method":"log","params":{"level":"warn","message":"hello ` + strings.Repeat("z", 2000) + `"}}`)
	writeLine(`not json`)
	writeLine(`{"jsonrpc":"2.0","id":` + jsonInt(init.ID) + `,"result":{"protocol_version":1,"name":"raw_agent","capabilities":[]}}`)
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	a := r.a
	if !strings.Contains(logs.String(), "level=WARN msg=\"plugin log\" plugin=raw_agent message=\"hello zz") ||
		strings.Contains(logs.String(), strings.Repeat("z", maxLogMessage)) {
		t.Errorf("log: %s", logs)
	}
	// A line longer than MaxFrameBytes ends the connection; the call in flight fails, not as a refusal.
	errc := make(chan error, 1)
	go func() {
		_, err := a.ListSessions(context.Background(), "c")
		errc <- err
	}()
	var req struct {
		Method string `json:"method"`
	}
	if err := dec.Decode(&req); err != nil || req.Method != "list_sessions" {
		t.Fatalf("request = %+v, %v", req, err)
	}
	go func() {
		_, _ = plugW.Write([]byte(strings.Repeat("a", pluginsdk.MaxFrameBytes+10) + "\n"))
	}()
	if err := <-errc; err == nil || provider.IsRefusal(err) {
		t.Errorf("err = %v", err)
	}
	_ = a.Close()
	_ = plugW.Close()
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestProcessRestart(t *testing.T) {
	opts, state := fakeOpts(t, "restart", "restart_agent", nil)
	a, err := Start(context.Background(), fakeSpec(t, "restart_agent"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	_, err = a.Send(ctx, "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{})
	if err == nil || provider.IsRefusal(err) {
		t.Fatalf("crash: %v", err)
	}
	acct, err := a.Verify(ctx, "c")
	if err != nil || acct.ExternalAccountID != "acct-2" {
		t.Fatalf("after restart: %+v, %v", acct, err)
	}
	if sr, err := a.Send(ctx, "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{}); err != nil || sr.Status != provider.Sent {
		t.Errorf("send after restart: %+v, %v", sr, err)
	}
	if n := starts(t, state); n != 2 {
		t.Errorf("starts = %d", n)
	}
}

func TestProcessRestartBackoff(t *testing.T) {
	opts, state := fakeOpts(t, "backoff", "backoff_agent", nil)
	a, err := Start(context.Background(), fakeSpec(t, "backoff_agent"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	if _, err := a.Send(ctx, "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{}); err == nil || provider.IsRefusal(err) {
		t.Fatalf("crash: %v", err)
	}
	// The first restart is at once, and fails (the program exits).
	_, err = a.Verify(ctx, "c")
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Code != provider.CodeUnavailable || !pe.Retryable {
		t.Fatalf("restart: %v", err)
	}
	if n := starts(t, state); n != 2 {
		t.Fatalf("starts = %d", n)
	}
	// In backoff: fails fast, nothing started.
	_, err = a.Verify(ctx, "c")
	if !errors.As(err, &pe) || pe.Code != provider.CodeUnavailable || !pe.Retryable || pe.RetryAfter <= 0 || pe.RetryAfter > backoffBase {
		t.Fatalf("in backoff: %#v", err)
	}
	if n := starts(t, state); n != 2 {
		t.Fatalf("started in backoff: %d", n)
	}
	time.Sleep(backoffBase + 20*time.Millisecond)
	if _, err := a.Verify(ctx, "c"); provider.CodeOf(err) != provider.CodeUnavailable {
		t.Fatalf("second restart: %v", err)
	}
	if n := starts(t, state); n != 3 {
		t.Fatalf("starts = %d", n)
	}
	// The backoff doubled.
	_, err = a.Verify(ctx, "c")
	if !errors.As(err, &pe) || pe.RetryAfter <= backoffBase {
		t.Errorf("doubled backoff: %#v", err)
	}
	// Close forgets the backoff: the next call starts the program at once.
	_ = a.Close()
	_, _ = a.Verify(ctx, "c")
	if n := starts(t, state); n != 4 {
		t.Errorf("starts after Close = %d", n)
	}
}

func TestProcessRestartChanged(t *testing.T) {
	for _, mode := range []string{"rename", "caps"} {
		t.Run(mode, func(t *testing.T) {
			opts, state := fakeOpts(t, mode, "chg_agent", nil, "FAKE_CAPS=quota", "FAKE_CAPS2=quota,interrupt")
			a, err := Start(context.Background(), fakeSpec(t, "chg_agent"), opts)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			ctx := context.Background()
			_, _ = a.Send(ctx, "c", provider.SessionRef{ExternalID: "s"}, provider.Outgoing{Text: "x"}, provider.SendContext{})
			for range 2 {
				_, err = a.Verify(ctx, "c")
				var pe *provider.Error
				if !errors.As(err, &pe) || pe.Code != provider.CodeUnavailable || pe.Retryable {
					t.Fatalf("changed plugin: %#v", err)
				}
			}
			if n := starts(t, state); n != 2 {
				t.Errorf("starts = %d", n)
			}
			if !slices.Equal(a.Capabilities(), []provider.Capability{provider.CapQuota}) {
				t.Errorf("capabilities = %v", a.Capabilities())
			}
		})
	}
}

func TestProcessCloseKillsHungPlugin(t *testing.T) {
	opts, state := fakeOpts(t, "hang", "hang_agent", nil)
	a, err := Start(context.Background(), fakeSpec(t, "hang_agent"), opts)
	if err != nil {
		t.Fatal(err)
	}
	p := a.cur.proc
	start := time.Now()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
	default:
		t.Fatal("the program still runs after Close")
	}
	if d := time.Since(start); d < shutdownWait || d > shutdownWait+exitWait+5*time.Second {
		t.Errorf("Close took %v", d)
	}
	// After Close, a call starts the program again.
	if _, err := a.Verify(context.Background(), "c"); err != nil {
		t.Fatal(err)
	}
	if n := starts(t, state); n != 2 {
		t.Errorf("starts = %d", n)
	}
	_ = a.Close()
}

func TestRegister(t *testing.T) {
	log, _ := testLogger()
	reg := provider.NewRegistry()
	specs := []Spec{fakeSpec(t, "groq"), fakeSpec(t, "dup_agent"), fakeSpec(t, "dup_agent"), fakeSpec(t, "ok_agent")}
	// Every spec gets the same environment; FAKE_NAME is per program, so it comes from each manifest's name.
	var errs []error
	for _, name := range []string{"groq", "dup_agent", "ok_agent"} {
		var batch []Spec
		for _, s := range specs {
			if s.Manifest.Name == name {
				batch = append(batch, s)
			}
		}
		opts, _ := fakeOpts(t, "env", name, log)
		errs = append(errs, Register(context.Background(), reg, batch, opts)...)
	}
	defer reg.Close()
	if names := reg.Names(); !slices.Equal(names, []string{"dup_agent", "ok_agent"}) {
		t.Errorf("names = %v", names)
	}
	if len(errs) != 2 || !strings.Contains(errs[0].Error(), "built in") || !strings.Contains(errs[1].Error(), "registered already") {
		t.Errorf("errs = %v", errs)
	}
	// A spec whose program does not exist fails to start.
	bad := Spec{Path: "/x/plugin.json", Dir: t.TempDir(), Manifest: pluginsdk.Manifest{Protocol: pluginsdk.ProtocolName, Name: "bad_agent", Command: "missing"}}
	if errs := Register(context.Background(), reg, []Spec{bad}, Options{Log: log}); len(errs) != 1 {
		t.Errorf("missing program: %v", errs)
	}
	ds := reg.Describe()
	if len(ds) != 2 || ds[0].Origin != provider.OriginPlugin {
		t.Errorf("Describe = %+v", ds)
	}
}
