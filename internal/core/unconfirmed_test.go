package core

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// unconfirmedSend sends text into the main session with the fake leaving it unconfirmed.
func (fx *fixture) unconfirmedSend(t *testing.T, id int, text string) {
	t.Helper()
	fx.fake.mu.Lock()
	fx.fake.sendFn = func(provider.Outgoing) (provider.SendResult, error) {
		return provider.SendResult{Status: provider.Unconfirmed, Error: "SEND_UNCONFIRMED"}, nil
	}
	fx.fake.mu.Unlock()
	m, err := fx.space.Send(context.Background(), protocol.SendParams{SessionKey: fx.main, ClientID: uuid(id), Text: text})
	if err != nil || m.Local == nil || m.Local.Status != protocol.LocalUnconfirmed {
		t.Fatalf("send %d: %+v %v", id, m.Local, err)
	}
}

func (fx *fixture) advance(d time.Duration) {
	fx.clock.mu.Lock()
	fx.clock.t = fx.clock.t.Add(d)
	fx.clock.mu.Unlock()
}

func TestSettleUnconfirmedYoungSendStillBlocks(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	fx.unconfirmedSend(t, 1, "just sent")
	res, err := fx.space.SettleUnconfirmed(ctx, fx.main, "something else")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Remaining || res.Blocking.ClientID != uuid(1) || res.Settled != 0 {
		t.Fatalf("young send: %+v", res)
	}
	if fx.fake.confirms == 0 {
		t.Fatal("the provider was not asked whether the send arrived")
	}
}

func TestSettleUnconfirmedOldSendIsClosed(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	fx.unconfirmedSend(t, 1, "[pac e2e] ping")
	fx.advance(3 * time.Minute)
	res, err := fx.space.SettleUnconfirmed(ctx, fx.main, "a new message")
	if err != nil {
		t.Fatal(err)
	}
	if res.Remaining || res.Settled != 1 {
		t.Fatalf("old send: %+v", res)
	}
	if o := fx.outbox(t, uuid(1)); o.Status != protocol.LocalFailed || o.LastError != CodeUnconfirmedSettled {
		t.Fatalf("row %+v", o)
	}
	if _, unconfirmed, _ := fx.space.HasUnconfirmedSend(ctx, fx.main); unconfirmed {
		t.Fatal("still unconfirmed")
	}
	if n := fx.fake.count(uuid(1)); n != 1 {
		t.Fatalf("settled send was sent %d times", n)
	}
}

func TestSettleUnconfirmedSameTextKeepsBlocking(t *testing.T) {
	fx := setup(t)
	fx.unconfirmedSend(t, 1, "do the thing")
	fx.advance(3 * time.Minute)
	res, err := fx.space.SettleUnconfirmed(context.Background(), fx.main, "  do the\nthing ")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Remaining || res.Settled != 0 {
		t.Fatalf("same text: %+v", res)
	}
}

func TestSettleUnconfirmedShownSendIsSent(t *testing.T) {
	fx := setup(t)
	ctx := context.Background()
	fx.unconfirmedSend(t, 1, "line one\n\nline   two")
	fx.fake.mu.Lock()
	fx.fake.messages = []provider.RemoteMessage{{ExternalID: "u1", Role: "user",
		Blocks: []protocol.Block{{Type: "text", Text: "line one line two"}}}}
	fx.fake.mu.Unlock()
	res, err := fx.space.SettleUnconfirmed(ctx, fx.main, "next")
	if err != nil {
		t.Fatal(err)
	}
	if res.Remaining || res.Confirmed != 1 {
		t.Fatalf("shown send: %+v", res)
	}
	if o := fx.outbox(t, uuid(1)); o.Status != protocol.LocalSent {
		t.Fatalf("row %+v", o)
	}
}

func TestSettleUnconfirmedProviderConfirms(t *testing.T) {
	fx := setup(t)
	fx.unconfirmedSend(t, 1, "hello")
	fx.fake.mu.Lock()
	fx.fake.confirmFn = func(string) provider.Confirmation { return provider.Confirmation{Status: provider.ConfirmSent} }
	fx.fake.mu.Unlock()
	res, err := fx.space.SettleUnconfirmed(context.Background(), fx.main, "next")
	if err != nil || res.Remaining {
		t.Fatalf("%+v %v", res, err)
	}
	if o := fx.outbox(t, uuid(1)); o.Status != protocol.LocalSent {
		t.Fatalf("row %+v", o)
	}
}
