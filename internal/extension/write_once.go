package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

// One request, one send. The hub names every actions.do with a request id; a repeat of one must get the first answer,
// whatever became of the card since. Otherwise "the card is gone, nothing was sent" could follow a send that went out,
// and the assistant would send it again. Three things answer a repeat, all before the card is looked at:
//   - writtenOnce, in this process: the same answer, waiting for the first run when it is still going;
//   - the outbox, after a restart: every send has its row under clientID(request id);
//   - the start receipts, after a restart: a new session has no outbox row.

// sendsText says whether p sends a text when it is carried out.
func sendsText(p wire.ConnectorDoParams) bool {
	switch p.Name {
	case toolSend, toolStart, toolInterrupt:
		return true
	case toolActionResolve:
		var a actionResolveArgs
		return args(p.Args, &a) == nil && isTextChoice(a.CardFingerprint)
	}
	return false
}

// writtenOnce keeps the answers of the writes that send a text, by request id.
type writtenOnce struct {
	mu sync.Mutex
	m  map[string]*writtenAnswer
}

type writtenAnswer struct {
	key  [sha256.Size]byte // tool and arguments
	at   time.Time
	done chan struct{} // closed once res and err are set
	res  wire.ConnectorCallResult
	err  error
}

const (
	writtenTTL  = 24 * time.Hour
	writtenMost = 512
)

func (w *writtenOnce) do(ctx context.Context, p wire.ConnectorDoParams, now func() time.Time, run func() (wire.ConnectorCallResult, error)) (wire.ConnectorCallResult, error) {
	if p.RequestID == "" || !sendsText(p) {
		return run()
	}
	key := shownKey(p.Name, p.Args)
	w.mu.Lock()
	if a := w.m[p.RequestID]; a != nil {
		w.mu.Unlock()
		if a.key != key {
			return wire.ConnectorCallResult{}, requestReused()
		}
		select {
		case <-a.done:
			return a.res, a.err
		case <-ctx.Done():
			return wire.ConnectorCallResult{}, ctx.Err()
		}
	}
	if w.m == nil {
		w.m = map[string]*writtenAnswer{}
	}
	w.prune(now())
	a := &writtenAnswer{key: key, at: now(), done: make(chan struct{}),
		err: protocol.Conflict("这次发送中途出错，不确定有没有发出。先用 club_agents_list 和 club_agent_read 核对，不要直接重发。")}
	w.m[p.RequestID] = a
	w.mu.Unlock()
	defer close(a.done) // also when run panics: a.err then says it is not known
	res, err := run()
	a.res, a.err = res, err
	return res, err
}

// prune drops old answers, and the oldest when there are too many; never one still running. Called with mu held.
func (w *writtenOnce) prune(now time.Time) {
	oldest := ""
	for id, a := range w.m {
		select {
		case <-a.done:
		default:
			continue
		}
		if now.Sub(a.at) > writtenTTL {
			delete(w.m, id)
		} else if oldest == "" || a.at.Before(w.m[oldest].at) {
			oldest = id
		}
	}
	if len(w.m) >= writtenMost && oldest != "" {
		delete(w.m, oldest)
	}
}

func requestReused() error {
	return protocol.Conflict("这个请求编号已经用于另一次内容不同的发送，这一次没有发送。" + showAgain)
}

const (
	interruptQueued = "没有打断成功（这个 Agent 不能打断），新指令排在当前这一轮之后。"
	interruptDone   = "已打断。"
)

// alreadyWritten answers a request an earlier run of this program carried out: ok is false when none did.
func (t *tools) alreadyWritten(ctx context.Context, p wire.ConnectorDoParams) (res wire.ConnectorCallResult, ok bool, err error) {
	if p.RequestID == "" || !sendsText(p) {
		return res, false, nil
	}
	space, err := t.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return res, false, err
	}
	if p.Name == toolStart {
		r, found, err := space.StartReceipt(ctx, clientID(p.RequestID))
		if err != nil || !found {
			return res, false, err
		}
		if r.Call != callHash(p) {
			return res, false, requestReused()
		}
		switch {
		case r.Text != "":
			return wire.ConnectorCallResult{Text: r.Text}, true, nil
		case r.Error != "":
			return res, true, protocol.Failure(r.Code, r.Error)
		}
		return res, true, protocol.Conflict("这次新开会话已经开始过，但没能确认结果。不要重新派活（可能会派两次）：先用 club_agents_list 看有没有多出一个会话，再用 club_agent_read 读它。")
	}
	row, found, err := space.Store().Outbox(ctx, clientID(p.RequestID))
	if err != nil || !found {
		return res, false, err
	}
	key, text, before := "", "", ""
	switch p.Name {
	case toolSend:
		var a sendArgs
		err = args(p.Args, &a)
		key, text = a.SessionKey, a.Text
	case toolInterrupt:
		var a interruptArgs
		err = args(p.Args, &a)
		key, text, before = a.SessionKey, a.Then, interruptQueued
		if supported(protocol.MethodClubSessionsInterrupt) {
			before = interruptDone
		}
	case toolActionResolve:
		var a actionResolveArgs
		err = args(p.Args, &a)
		key = a.SessionKey // the reply's text is not in the arguments
	}
	if err != nil {
		return res, false, err
	}
	// What Ensemble adds comes after the assistant's text.
	if row.SessionKey != key || !strings.HasPrefix(row.Text, strings.TrimSpace(text)) {
		return res, false, requestReused()
	}
	return t.sentWords(ctx, space, row.AccountID, protocol.Message{Local: &protocol.Local{ClientID: row.ClientID, Status: row.Status, Error: row.LastError}}, before), true, nil
}

func callHash(p wire.ConnectorDoParams) string {
	k := shownKey(p.Name, p.Args)
	return hex.EncodeToString(k[:])
}

// noteStart records that p's launch begins; settleStart, how it ended. A receipt left open means it is not known.
func (t *tools) noteStart(ctx context.Context, space *core.Space, p wire.ConnectorDoParams) error {
	if p.RequestID == "" {
		return nil
	}
	return space.PutStartReceipt(ctx, core.StartReceipt{ID: clientID(p.RequestID), Call: callHash(p), At: t.club.Now().UnixMilli()})
}

func (t *tools) settleStart(ctx context.Context, space *core.Space, p wire.ConnectorDoParams, text string, err error) {
	if p.RequestID == "" {
		return
	}
	r := core.StartReceipt{ID: clientID(p.RequestID), Call: callHash(p), At: t.club.Now().UnixMilli(), Text: text}
	if err != nil {
		r.Error, r.Code = err.Error(), protocol.ReasonOf(err)
	}
	// The launch happened whether or not the caller is still there. Unwritten, the receipt stays open.
	_ = space.PutStartReceipt(context.WithoutCancel(ctx), r)
}
