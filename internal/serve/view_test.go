package serve

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

type countingEcho struct {
	*echo.Provider
	reads atomic.Int64
}

func (p *countingEcho) ListMessages(ctx context.Context, cred string, ref provider.SessionRef, o provider.ListOptions) (provider.RemotePage, error) {
	p.reads.Add(1)
	return p.Provider.ListMessages(ctx, cred, ref, o)
}

// Only the Web Hub's own open (X-Ensemble-View: open) refreshes a session; other readers of /rpc (the assistant
// runtime's ServeClient) never do.
func TestViewHeaderRefreshesOnlyOnOpen(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).UnixMilli())
	clock := func() time.Time { return time.UnixMilli(now.Load()) }
	p := &countingEcho{Provider: echo.New()}
	p.Provider.Now = clock
	club := core.New(core.Options{Registry: provider.NewRegistry(p), Now: clock, FollowUps: []time.Duration{}})
	t.Cleanup(club.Close)
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: "echo-fixture-one"}); err != nil {
		t.Fatal(err)
	}
	sessions, err := space.Sessions(ctx)
	if err != nil || len(sessions.Sessions) == 0 {
		t.Fatalf("sessions: %v %v", sessions, err)
	}
	key := sessions.Sessions[0].SessionKey
	now.Add(time.Hour.Milliseconds())
	srv := httptest.NewServer(New(club, nil).Handler())
	defer srv.Close()
	post := func(view string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/spaces/default/rpc",
			strings.NewReader(`{"method":"agentsrc.messages","params":{"session_key":"`+key+`"}}`))
		if view != "" {
			req.Header.Set(HeaderView, view)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	base := p.reads.Load()
	post("")
	post("other")
	time.Sleep(50 * time.Millisecond)
	if got := p.reads.Load(); got != base {
		t.Fatalf("reads without the open header = %d, want %d", got, base)
	}
	post(ViewOpen)
	deadline := time.Now().Add(3 * time.Second)
	for p.reads.Load() == base {
		if time.Now().After(deadline) {
			t.Fatal("no background refresh after an open")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
