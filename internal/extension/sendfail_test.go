package extension

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/store"
)

func failedRow(fx *waitFixture) store.Outbox {
	return store.Outbox{ClientID: "837cca22-5e6e-5afe-8070-e53994c5ebda", SessionKey: fx.key(), AccountID: fx.acct,
		Text: "帮我搜一下 2026 年黑五/网一 VPS 特价", Status: protocol.LocalFailed, LastError: "NOT_FOUND", CreatedAt: 1_795_000_000_000}
}

func TestFailedSendWakesTheConversationThatSentIt(t *testing.T) {
	fx := newWaitFixture(t, nil, "")
	fx.status(t, "idle")
	fx.watch.origin(fx.key(), "conv_1", "")
	if ok, _ := fx.watch.tellSendFailed(context.Background(), core.DefaultSpace, failedRow(fx)); !ok {
		t.Fatal("not told")
	}
	if e, a := fx.counts(); e != 1 || a != 0 {
		t.Fatalf("events=%d alerts=%d", e, a)
	}
	ev := fx.events[0]
	if string(ev.ConversationID) != "conv_1" || ev.Key != sendFailedEventKeyPrefix+"837cca22-5e6e-5afe-8070-e53994c5ebda" ||
		!strings.Contains(ev.Title, "没发出去") || !strings.Contains(ev.Body, "NOT_FOUND") || !strings.Contains(ev.Body, "黑五") ||
		!strings.Contains(ev.ActionHint, "不要自己重发") || ev.State != "failed" {
		t.Fatalf("event %+v", ev)
	}
}

func TestFailedSendWithoutConversationAlertsThePhone(t *testing.T) {
	fx := newWaitFixture(t, nil, "")
	fx.status(t, "idle")
	if ok, _ := fx.watch.tellSendFailed(context.Background(), core.DefaultSpace, failedRow(fx)); !ok {
		t.Fatal("not told")
	}
	if e, a := fx.counts(); e != 0 || a != 1 {
		t.Fatalf("events=%d alerts=%d", e, a)
	}
	n := fx.alerts[0]
	if !strings.Contains(n.Title, "没发出去") || strings.Contains(n.Title+n.Body, "黑五") {
		t.Fatalf("alert %+v (must not show the message on a lock screen)", n)
	}
}

func TestReadShowsAFailedSendInItsPlace(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	st := f.space.Store()
	if _, err := st.UpsertMessages(ctx, f.main, []store.Message{
		{SessionKey: f.main, ExternalID: "old", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("旧回答")}, CreateTimeMs: 1_794_000_000_000},
		{SessionKey: f.main, ExternalID: "new", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("新回答")}, CreateTimeMs: 1_796_000_000_000},
	}, 1); err != nil {
		t.Fatal(err)
	}
	id := "837cca22-5e6e-5afe-8070-e53994c5ebda"
	if _, _, err := st.EnqueueOutbox(ctx, store.Outbox{ClientID: id, SessionKey: f.main, AccountID: f.id, Text: "黑五 VPS", CreatedAt: 1_795_000_000_000}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimOutbox(ctx, id, 1_795_000_000_000); err != nil {
		t.Fatal(err)
	}
	if err := st.SettleOutbox(ctx, id, protocol.LocalFailed, "NOT_FOUND", 1_795_000_000_000); err != nil {
		t.Fatal(err)
	}
	out, err := f.call(toolRead, map[string]any{"session_key": f.main, "turns": 20})
	if err != nil {
		t.Fatal(err)
	}
	var res readResult
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &res); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var order []string
	at := -1
	for i, m := range res.Messages {
		switch m.ID {
		case "old", "new", "local:" + id:
			order = append(order, m.ID)
		}
		if m.ID == "local:"+id {
			at = i
		}
	}
	if strings.Join(order, " ") != "old local:"+id+" new" {
		t.Fatalf("order %v", order)
	}
	m := res.Messages[at]
	if m.Status != "failed" || m.Error != "NOT_FOUND" || !strings.Contains(m.Note, "发送失败") || m.Text != "黑五 VPS" {
		t.Fatalf("failed send %+v", m)
	}
}
