package runtime

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// Conversations of an account whose provider is a provider.AssistantChatter (Cursor Cloud): one cloud agent per Persona
// conversation, and one run of it per message. They use none of the account's ordinary sessions and never StartSession,
// which would start a job bound to a repository and an environment.
//
// A request that starts something is made once. What it was is saved before it goes out (ChatBinding), so when its answer
// is lost, over a restart too, it is only looked for.

// chatClient is a ClubClient that can reach an AssistantChatter: only the one in the process that has the credentials.
type chatClient interface {
	NewAssistantChatID(ctx context.Context, accountID string) (id, sessionKey string, err error)
	StartAssistantChat(ctx context.Context, accountID, id string, m provider.ChatMessage) (provider.ChatRun, error)
	SendAssistantChat(ctx context.Context, accountID, id string, m provider.ChatMessage) (provider.ChatRun, error)
	AssistantChatExists(ctx context.Context, accountID, id string) error
	ReadAssistantRun(ctx context.Context, accountID, id, runID string) (provider.ChatRun, error)
	WatchAssistantRun(ctx context.Context, accountID, id, runID string, text func(string)) (provider.ChatRun, error)
	CancelAssistantRun(ctx context.Context, accountID, id, runID string) error
}

var _ chatClient = (*DirectClient)(nil)

const (
	chatStarting = "start"
	chatSending  = "send"

	maxChatImages     = 5
	maxChatImageBytes = 15 << 20
	maxPostedIDs      = 200 // as many as the messages kept
	// Lost ids are never dropped, or the message could go out a second time. A conversation with this many takes no more.
	maxLostIDs      = 200
	chatStopTimeout = 30 * time.Second
	chatLookTries   = 5 // after a restart, while the service cannot be reached

	// A closed conversation whose run could not be stopped is tried again, less and less often, this long.
	chatClosingFor = 24 * time.Hour
	chatClosingGap = 5 * time.Minute
)

var (
	chatImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}
	// Persona may send a message again when it was not delivered, and must not when that is unknown.
	notDelivered     = json.RawMessage(`{"delivered":"none"}`)
	unknownDelivered = json.RawMessage(`{"delivered":"unknown"}`)
	errChatStopped   = errors.New("stopped")
	errNotPosted     = errors.New("stopped before it went out")
	// errUntraceable: a request got no answer. Which run is its own cannot be known, so none
	// is stopped or read for it.
	errUntraceable  = errors.New("no run can be told to be this request's")
	errOtherRequest = errors.New("the conversation is about another request now")
	errStopPending  = errors.New("上一条还没能确认停下，它可能还在云端运行，所以这条没有发出去。可以再按一次停止，或者到 Cursor 的网页里停止，名字是「Persona」。")
	errNotSaved     = errors.New("对话状态存不下来，所以没有发。请检查那台电脑的磁盘空间。")
	errStateUnread  = errors.New("以前的对话状态读不出来。为免漏掉还在运行的云端对话，没有覆盖它，也没有发出新的消息。请检查那台电脑上 Ensemble 数据目录里的 runtime-state 文件。")
	errNoChats      = errors.New("现在的启动方式用不了 Cursor Cloud 对话，什么都没有发出去。请通过 Persona 里的 Ensemble 扩展使用，或用 runtime -standalone 启动。")
)

// chats is the client as one that holds cloud conversations. Saved ones may meet a client that cannot, when Ensemble is
// started in another way than before.
func (b *Bridge) chats() (chatClient, error) {
	if cc, ok := b.opts.Client.(chatClient); ok {
		return cc, nil
	}
	return nil, errNoChats
}

// mayAssist says whether an account is offered as an assistant. all offers accounts nobody switched on (a flag of the
// runtime command); one that holds cloud conversations always needs its owner's consent, and a client that can hold them.
func mayAssist(client ClubClient, a protocol.Account, all bool) bool {
	if a.Status == protocol.AccountPaused {
		return false
	}
	if a.AssistantChat {
		_, ok := client.(chatClient)
		return ok && a.AssistantBackend
	}
	return all || a.AssistantBackend
}

// isChat says whether a session is held here. One kept from before its account's provider was goes on here, with a
// cloud conversation of its own and not in the session it used.
func (b *Bridge) isChat(sessionID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[sessionID]
	if s == nil {
		return false
	}
	if s.binding.Chat == nil && slices.ContainsFunc(b.accounts, func(t accountTarget) bool {
		return t.account.AccountID == s.binding.AccountID && t.account.AssistantChat
	}) {
		s.binding.Chat, s.binding.SessionKey, s.binding.BootstrapSent = newChatBinding(), "", false
	}
	return s.binding.Chat != nil
}

type chatSend struct {
	sessionID, text, msgID, context string
	assistant, readOnly, unseen     bool
	images                          []json.RawMessage
}

func (b *Bridge) handleChatSend(ctx context.Context, p chatSend) (any, error) {
	images, err := chatImages(p.images)
	if err != nil {
		return nil, &RPCError{Code: "unsupported", Message: err.Error(), Data: notDelivered}
	}
	text := strings.TrimSpace(StripPersonaContext(p.text))
	shown := text
	if n := len(images); n > 0 {
		shown = strings.TrimSpace(fmt.Sprintf("%s\n［图片 ×%d］", text, n))
		if text == "" {
			text = "请看图片。"
		}
	}
	if text == "" {
		return nil, &RPCError{Code: "invalid_params", Message: "session.send requires non-empty text"}
	}

	b.mu.Lock()
	s := b.sessions[p.sessionID]
	if s == nil {
		b.mu.Unlock()
		return nil, &RPCError{Code: "not_found", Message: "session not found"}
	}
	c := s.binding.Chat
	again := p.msgID != "" && (slices.Contains(c.Posted, p.msgID) || slices.Contains(c.Lost, p.msgID) || slices.Contains(c.Old, p.msgID) || c.Unsure != "" && c.UnsureMsg == p.msgID)
	unsure := c.Unsure != "" && c.UnsureMsg == p.msgID
	// Also after Stop: until the request it met, and the stop itself, are dealt with, nothing new begins.
	pending := s.status == "working" || s.req != nil || s.stopping > 0
	switch {
	case again && (slices.Contains(c.Lost, p.msgID) || slices.Contains(c.Old, p.msgID) || unsure && pending):
		b.mu.Unlock()
		_, _, text := chatFailure(&provider.Error{Code: provider.CodeSendUnconfirmed})
		return nil, &RPCError{Code: "send_unconfirmed", Message: text, Data: unknownDelivered}
	case again && !unsure:
		b.mu.Unlock()
		return map[string]any{"ok": true}, nil
	}
	if p.unseen && !again {
		b.mu.Unlock()
		return nil, &RPCError{Code: "echo_unconfirmed", Message: "no unconfirmed send record found"}
	}
	if pending {
		b.mu.Unlock()
		return nil, busyError()
	}
	if b.off[s.binding.AccountID] {
		b.mu.Unlock()
		return nil, &RPCError{Code: "send_failed", Message: "这个账号正在暂停或关掉，这条没有发出去。", Data: notDelivered}
	}
	base := b.rootCtx
	if base == nil {
		base = ctx
	}
	tctx, cancel := context.WithCancel(base)
	s.turnEpoch++
	epoch := s.turnEpoch
	s.turnCancel = cancel
	s.status, s.readOnly, s.askClose = "working", p.readOnly, false
	s.turnError, s.turnErrorKind, s.turnErrorCode, s.turnErrorReset = "", "", "", nil
	b.mu.Unlock()
	b.pushSessions()

	// First what is still open from before: an answer nobody waited for, or a request that got none.
	out, run, err := b.lookForRun(tctx, s, epoch)
	switch {
	case err != nil:
		cancel()
		return nil, b.refuseChat(ctx, s, epoch, err, again)
	case out == lookFollow:
		b.goChatTurn(tctx, cancel, s, epoch, run.ID, nil)
		if again {
			return map[string]any{"ok": true}, nil
		}
		return nil, busyError()
	case again && out == lookAnswered:
		cancel()
		b.finishTurnDone(s, epoch)
		return map[string]any{"ok": true}, nil
	case again: // still nothing to be seen of this very message, which is not sent twice
		cancel()
		return nil, b.refuseChat(ctx, s, epoch, &provider.Error{Code: provider.CodeSendUnconfirmed}, true)
	case out == lookMissing:
		b.noteMissing(s, epoch)
	}

	b.mu.Lock()
	if s.turnEpoch != epoch {
		b.mu.Unlock()
		cancel()
		return nil, stoppedUnsent()
	}
	noted, saved := b.noteToolLocked(s)
	if !saved {
		err := b.notSavedLocked()
		b.mu.Unlock()
		cancel()
		b.pushNewItems(p.sessionID, noted)
		return nil, b.refuseChat(ctx, s, epoch, err, false)
	}
	item := b.appendItemLocked(s, "user", "text", shown, p.msgID, "", "", nil, false)
	first := !s.binding.BootstrapSent
	b.mu.Unlock()
	b.pushNewItems(p.sessionID, append(noted, item))

	outbound, offered := b.outboundText(ctx, p.sessionID, p.context, text, p.assistant, p.readOnly, first)
	runID, err := b.postChat(ctx, s, epoch, p.msgID, provider.ChatMessage{Text: outbound, Images: images, ReadOnly: p.readOnly})
	if errors.Is(err, errChatStopped) {
		cancel()
		switch code := provider.CodeOf(err); {
		case err == errChatStopped:
			return map[string]any{"ok": true}, nil
		case code == provider.CodeStartUnconfirmed, code == provider.CodeSendUnconfirmed:
			_, _, text := chatFailure(err)
			return nil, &RPCError{Code: "send_unconfirmed", Message: text, Data: unknownDelivered}
		}
		return nil, stoppedUnsent()
	}
	if err != nil {
		cancel()
		return nil, b.refuseChat(ctx, s, epoch, err, false)
	}
	b.goChatTurn(tctx, cancel, s, epoch, runID, offered)
	return map[string]any{"ok": true}, nil
}

func busyError() *RPCError {
	return &RPCError{Code: "busy", Message: "它还在写上一条的回复，或者上一条还没停好。等它写完，或者先按停止、稍等一下，再发这条。这条没有发出去。", Data: notDelivered}
}

func stoppedUnsent() *RPCError {
	return &RPCError{Code: "send_failed", Message: "你按了停止，这条没有发出去。", Data: notDelivered}
}

// refuseChat ends a turn whose message did not go out, or may have, and is the answer to Persona. sent: the message is
// one that went out before, so that nothing is known of it is all that can be said.
func (b *Bridge) refuseChat(ctx context.Context, s *sessionState, epoch uint64, err error, sent bool) *RPCError {
	kind, code, text := chatFailure(err)
	var reset *time.Time
	if provider.CodeOf(err) == provider.CodeRateLimited {
		_, _, reset = b.classifySendFailure(ctx, s.binding.AccountID, provider.CodeRateLimited)
	}
	b.finishTurnError(s, epoch, kind, code, text, reset)
	b.emitUsageWindows(b.currentPeer())
	switch c := provider.CodeOf(err); {
	case sent, c == provider.CodeStartUnconfirmed, c == provider.CodeSendUnconfirmed:
		return &RPCError{Code: "send_unconfirmed", Message: text, Data: unknownDelivered}
	case c == provider.CodeChatBusy, errors.Is(err, errStopPending):
		return &RPCError{Code: "busy", Message: text, Data: notDelivered}
	}
	return &RPCError{Code: "send_failed", Message: text, Data: notDelivered}
}

type lookOutcome int

const (
	lookNothing  lookOutcome = iota // nothing was open
	lookFollow                      // the run is still going
	lookAnswered                    // it ended, and its answer is in the conversation now
	lookMissing                     // the last message left no trace
)

// errChatUnresolved: the request that was to open the conversation got no answer, and the conversation cannot be seen.
var errChatUnresolved = errors.New("unresolved")

// lookForRun settles what an earlier turn left open, by reading only. A run that is known is read itself. A request that
// got no answer has none that can be told to be its own: of a start only the conversation is looked for, which is surely
// there because of it, and can then go on. What was to be stopped stays so until it is known to have ended.
func (b *Bridge) lookForRun(ctx context.Context, s *sessionState, epoch uint64) (lookOutcome, provider.ChatRun, error) {
	b.mu.Lock()
	c, acct := *s.binding.Chat, s.binding.AccountID
	b.mu.Unlock()
	if !c.open() {
		return lookNothing, provider.ChatRun{}, nil
	}
	if c.Unsure == chatSending {
		return lookMissing, provider.ChatRun{}, nil
	}
	cc, err := b.chats()
	if err != nil {
		return 0, provider.ChatRun{}, err
	}
	if c.Unsure == chatStarting {
		if err := cc.AssistantChatExists(ctx, acct, c.ID); err != nil {
			if provider.CodeOf(err) != provider.CodeAuthFailed {
				err = fmt.Errorf("%w: %w", errChatUnresolved, err)
			}
			return 0, provider.ChatRun{}, err
		}
		b.mu.Lock()
		if now := s.binding.Chat; now.Req == c.Req && now.Unsure == chatStarting {
			now.Unsure, s.binding.BootstrapSent = chatSending, true
			_ = b.persistStateLocked()
		}
		b.mu.Unlock()
		return lookMissing, provider.ChatRun{}, nil
	}
	run, err := cc.ReadAssistantRun(ctx, acct, c.ID, c.RunID)
	if err != nil {
		return 0, run, err
	}
	if run.Active && c.Stopped {
		if b.stopChat(ctx, s, c.Req) != nil {
			return 0, run, errStopPending
		}
		return lookNothing, run, nil
	}
	out := lookAnswered
	if run.Active {
		out = lookFollow
	}
	b.mu.Lock()
	if s.turnEpoch == epoch && s.binding.Chat.Req == c.Req {
		s.binding.Chat.foundRun(run)
		s.binding.Chat.endStop() // it is followed again
		s.binding.BootstrapSent = true
		_ = b.persistStateLocked()
	}
	b.mu.Unlock()
	if out == lookAnswered {
		b.addNotice(s, epoch, "上一条消息的回复：")
		if text := b.showRun(s, epoch, run); text != "" {
			b.addNotice(s, epoch, text)
		}
	}
	return out, run, nil
}

// foundRun notes the run an open request or turn turned out to be.
func (c *ChatBinding) foundRun(run provider.ChatRun) {
	c.RunID, c.Awaiting, c.Unsure, c.UnsureMsg, c.Tool = run.ID, run.Active, "", "", ""
}

func toolMayHaveRun(name string) string {
	return "工具「" + name + "」可能已经执行，但结果没能确认发给它。请先核对有没有生效，不要直接让它重做。没有自动重发。"
}

const untraceableText = "没有收到答复，认不出它对应 Cursor 里的哪次运行，所以没有显示、也没有停止那边的任何运行。请到 Cursor 里查看，名字是「Persona」。没有重发"

// missingText says that a request left no trace. what is what the request was.
func (b *Bridge) missingText(s *sessionState, what string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c := s.binding.Chat; c.Tool != "" {
		return toolMayHaveRun(c.Tool) + "这个结果" + untraceableText + "。"
	}
	return what + untraceableText + "，需要的话请再说一次。"
}

// noteMissing says it in the conversation, once for each request.
func (b *Bridge) noteMissing(s *sessionState, epoch uint64) {
	b.mu.Lock()
	c, what := s.binding.Chat, "上一条消息"
	said := s.missed == c.Req
	s.missed = c.Req
	if c.UnsureMsg == "" {
		what = "工具的结果"
	}
	b.mu.Unlock()
	if !said {
		b.addNotice(s, epoch, what+untraceableText+"。")
	}
}

// noteToolLocked puts into the conversation that a tool which had started may have done its work, and forgets the tool
// only once that is saved. saved is false when it is not. b.mu is held.
func (b *Bridge) noteToolLocked(s *sessionState) (items []Item, saved bool) {
	c := s.binding.Chat
	if c.Tool == "" {
		return nil, true
	}
	if !s.noted {
		items = []Item{b.appendItemLocked(s, "assistant", "notice", toolMayHaveRun(c.Tool), "", "", "", nil, false)}
		s.noted = true
	}
	tool := c.Tool
	c.Tool = ""
	if b.persistStateLocked() != nil {
		c.Tool = tool
		return items, false
	}
	s.noted = false
	return items, true
}

// interruptedLocked says what a turn that is cut off now was doing with a tool: one that started may have done its work,
// one whose card is open did nothing. b.mu is held.
func (b *Bridge) interruptedLocked(s *sessionState) (items []Item, tool, asking string) {
	tool, asking = s.binding.Chat.Tool, s.asking
	s.asking = ""
	items, _ = b.noteToolLocked(s)
	if asking != "" {
		items = append(items, b.appendItemLocked(s, "assistant", "notice", "已停止：工具「"+asking+"」还在等你确认，没有执行。", "", "", "", nil, false))
	}
	return items, tool, asking
}

func (b *Bridge) notSavedLocked() error {
	if b.keepsUnreadLocked() {
		return errStateUnread
	}
	return errNotSaved
}

func keepLast(ids []string, id string) []string {
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	ids = append(slices.Clone(ids), id)
	return ids[max(0, len(ids)-maxPostedIDs):]
}

// chatRequest is one request that sends something, while it is on its way. id is ChatBinding.Req.
type chatRequest struct {
	id   string
	done chan struct{}
}

// postChat makes the one request that sends a message, opening the conversation when there is none. When the turn was
// stopped meanwhile, the run it started is stopped too, and only then may another request begin.
func (b *Bridge) postChat(ctx context.Context, s *sessionState, epoch uint64, msgID string, m provider.ChatMessage) (string, error) {
	cc, err := b.chats()
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	// Not the turn's context: a request cut off by Stop may have started a run that nobody could then stop.
	if b.rootCtx != nil {
		ctx = b.rootCtx
	}
	acct, id := s.binding.AccountID, s.binding.Chat.ID
	b.mu.Unlock()
	starting, key := id == "", ""
	if starting {
		if id, key, err = cc.NewAssistantChatID(ctx, acct); err != nil {
			return "", err
		}
	}

	b.mu.Lock()
	if s.turnEpoch != epoch || s.req != nil {
		b.mu.Unlock()
		return "", fmt.Errorf("%w: %w", errChatStopped, errNotPosted)
	}
	if b.off[acct] {
		b.mu.Unlock()
		return "", protocol.Conflict("the account is being switched off").Because(protocol.ReasonAccountPaused)
	}
	c := s.binding.Chat
	if c.Unsure != "" && c.UnsureMsg != "" && len(c.Lost) >= maxLostIDs {
		b.mu.Unlock()
		return "", errors.New("这个对话里没能确认送达的消息太多了，为免重复发送，不再发新的。请新建一个 Persona 对话。这条没有发出去。")
	}
	before, beforeKey := *c, s.binding.SessionKey
	if c.Unsure != "" && c.UnsureMsg != "" && !slices.Contains(c.Lost, c.UnsureMsg) {
		c.Lost = append(slices.Clone(c.Lost), c.UnsureMsg)
	}
	req := &chatRequest{id: randomUUID(), done: make(chan struct{})}
	c.Unsure, c.UnsureMsg, c.Req, c.Awaiting = chatSending, msgID, req.id, false
	c.endStop()
	if starting {
		c.ID, c.Unsure, s.binding.SessionKey = id, chatStarting, key
	}
	c.Posted = keepLast(c.Posted, msgID)
	if b.persistStateLocked() != nil {
		c.restore(before)
		s.binding.SessionKey = beforeKey
		err := b.notSavedLocked()
		b.mu.Unlock()
		return "", err
	}
	s.req = req
	b.mu.Unlock()

	var run provider.ChatRun
	if starting {
		b.syncAssistantSessionsBestEffort(ctx) // before it exists: it is never offered as an ordinary session
		run, err = cc.StartAssistantChat(ctx, acct, id, m)
	} else {
		run, err = cc.SendAssistantChat(ctx, acct, id, m)
	}

	b.mu.Lock()
	stopped := s.turnEpoch != epoch
	// Not when a close or an account going away found the run by itself meanwhile, or the state is another request's.
	mine := c.Req == req.id && c.Unsure != ""
	if mine {
		switch code := provider.CodeOf(err); {
		case err == nil:
			c.foundRun(run)
			c.Awaiting = true // also when it ended already: its answer was not shown
			s.binding.BootstrapSent = true
		case code == provider.CodeStartUnconfirmed, code == provider.CodeSendUnconfirmed:
		default:
			c.restore(before)
			s.binding.SessionKey = beforeKey
		}
		if stopped {
			c.askStop(b.now())
		}
		_ = b.persistStateLocked()
	}
	if !stopped {
		b.endRequestLocked(s, req) // under the same lock as the look at whether it was stopped
	}
	b.mu.Unlock()
	if starting && err != nil {
		b.syncAssistantSessionsBestEffort(ctx)
	}
	if !stopped {
		return run.ID, err
	}
	if mine {
		b.saidStop(ctx, s)
	}
	b.mu.Lock()
	b.endRequestLocked(s, req)
	b.mu.Unlock()
	if err != nil {
		return "", fmt.Errorf("%w: %w", errChatStopped, err)
	}
	return "", errChatStopped
}

func (b *Bridge) endRequestLocked(s *sessionState, req *chatRequest) {
	if s.req == req {
		s.req = nil
	}
	close(req.done)
}

// stopChat makes sure that nothing Persona sent is running in the cloud. nil: nothing is. The run of a request that got no
// answer cannot be told from its owner's, so that is an error and nothing is touched. req, when not "", is the request it
// is about: another one's run is left alone, and that is an error too, as it says nothing of that run.
func (b *Bridge) stopChat(ctx context.Context, s *sessionState, req string) error {
	b.mu.Lock()
	c, now, acct := s.binding.Chat, *s.binding.Chat, s.binding.AccountID
	b.mu.Unlock()
	if req != "" && now.Req != req {
		return errOtherRequest
	}
	if !now.open() {
		return nil
	}
	if now.Unsure != "" {
		return errUntraceable
	}
	cc, err := b.chats()
	if err != nil {
		return err
	}
	if err := cc.CancelAssistantRun(ctx, acct, now.ID, now.RunID); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.Req == now.Req && c.RunID == now.RunID && c.Unsure == "" {
		c.Awaiting = false
		c.endStop()
		_ = b.persistStateLocked()
	}
	return nil
}

func stopContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), chatStopTimeout)
}

// saidStop stops what runs, and says so in the conversation when that could not be confirmed.
func (b *Bridge) saidStop(ctx context.Context, s *sessionState) bool {
	ctx, cancel := stopContext(ctx)
	defer cancel()
	err := b.stopChat(ctx, s, "")
	if err == nil {
		return true
	}
	text := "没能确认云端已经停下，它可能还在运行并消耗用量。可以再按一次停止，或者到 Cursor 的网页里看一下，名字是「Persona」。"
	if errors.Is(err, errUntraceable) {
		text = "没能确认云端已经停下。上一条" + untraceableText + "。它可能还在运行并消耗用量。"
	}
	b.addNotice(s, b.sessionEpoch(s), text)
	b.mu.Lock()
	_ = b.persistStateLocked()
	b.mu.Unlock()
	return false
}

// handleChatClose closes a conversation and stops its run. When that cannot be confirmed the first close says so and
// leaves the conversation there. The next one closes it whatever happens, and the run goes on being looked for.
func (b *Bridge) handleChatClose(ctx context.Context, sessionID string) (any, error) {
	b.mu.Lock()
	s := b.sessions[sessionID]
	if s == nil {
		b.mu.Unlock()
		return map[string]any{"ok": true}, nil
	}
	s.turnEpoch++
	cancel, req, c := s.turnCancel, s.req, s.binding.Chat
	s.turnCancel, s.status = nil, "idle"
	c.askStop(b.now())
	items, tool, _ := b.interruptedLocked(s)
	s.stopping++
	_ = b.persistStateLocked()
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	b.pushNewItems(sessionID, items)
	b.endLive(s)
	sctx, done := context.WithTimeout(context.WithoutCancel(ctx), cmp.Or(b.opts.closeWait, chatStopTimeout))
	defer done()
	if req != nil {
		select {
		case <-req.done:
		case <-sctx.Done():
		}
	}
	err := b.stopChat(sctx, s, "")
	if b.opts.closeStopped != nil {
		b.opts.closeStopped()
	}

	b.mu.Lock()
	s.stopping--
	// What was found out can be out of date: what counts is whether something is open now.
	if !c.open() {
		err = nil
	} else if err == nil {
		err = errOtherRequest
	}
	if (err != nil || tool != "") && !s.askClose {
		s.askClose = true
		b.mu.Unlock()
		b.pushSessions()
		text := ""
		if tool != "" {
			text = toolMayHaveRun(tool)
		}
		switch {
		case errors.Is(err, errUntraceable):
			text += "没能确认云端已经停下：上一条" + untraceableText + "。它可能还在运行并消耗用量，Ensemble 不会替你停止。"
		case err != nil:
			text += "没能确认云端已经停下，它可能还在运行并消耗用量。关闭后，从第一次要求停止起的一天内，Ensemble 会继续尝试停止它。也可以到 Cursor 的网页里停止，名字是「Persona」。"
		}
		return nil, &RPCError{Code: "stop_unconfirmed", Message: text + "对话还没有关闭；可以再关闭一次，就会关掉。"}
	}
	if b.sessions[sessionID] == s {
		delete(b.sessions, sessionID)
		if err != nil {
			c.Closed = true
			b.closing = append(b.closing, s)
			b.goStoppingLocked(ctx, s)
		}
	}
	_ = b.persistStateLocked()
	b.mu.Unlock()
	b.syncAssistantSessionsBestEffort(ctx)
	b.pushSessions()
	return map[string]any{"ok": true}, nil
}

func (b *Bridge) goChatTurn(ctx context.Context, cancel context.CancelFunc, s *sessionState, epoch uint64, runID string, offered []MCPTool) {
	b.turnWG.Add(1)
	go func() {
		defer b.turnWG.Done()
		defer cancel()
		b.runChatTurn(ctx, s, epoch, runID, offered)
	}()
}

// runChatTurn follows a run to its end, and a tool call it ends with to the owner's card, the tool and the next run.
func (b *Bridge) runChatTurn(ctx context.Context, s *sessionState, epoch uint64, runID string, offered []MCPTool) {
	cc, err := b.chats()
	if err != nil {
		b.finishTurnError(s, epoch, "user", "", err.Error(), nil)
		return
	}
	b.mu.Lock()
	acct, id := s.binding.AccountID, s.binding.Chat.ID
	b.mu.Unlock()
	for step := 1; ; step++ {
		wctx, cancel := context.WithTimeout(ctx, b.opts.MaxTurnWait)
		run, err := cc.WatchAssistantRun(wctx, acct, id, runID, func(text string) { b.pushLive(s, epoch, text) })
		late := wctx.Err() != nil
		cancel()
		if ctx.Err() != nil || b.sessionEpoch(s) != epoch {
			return // stopped, or Ensemble is closing: what is saved says the run is still to be read
		}
		b.endLive(s)
		if err != nil {
			kind, code, text := chatFailure(err)
			if late {
				kind, code, text = "transient", "", "等了很久它还没写完，已经不再等。它在云端还没停，会继续消耗用量；按停止可以让它停下。再发消息时会先看它写完没有，没有自动重发。"
			}
			b.finishTurnError(s, epoch, kind, code, text, nil)
			return
		}
		b.mu.Lock()
		if s.turnEpoch != epoch {
			b.mu.Unlock()
			return
		}
		s.binding.Chat.Awaiting = false
		readOnly := s.readOnly
		_ = b.persistStateLocked()
		b.mu.Unlock()

		name, args, ok := relayedCall(run.Text, offered)
		if !ok || run.Failed != "" || !b.opts.ToolRelay || step > maxToolSteps || !b.hubConnectedSnapshot() {
			if text := b.showRun(s, epoch, run); text != "" {
				b.finishTurnError(s, epoch, "transient", "", text, nil)
			} else {
				b.finishTurnDone(s, epoch)
			}
			b.emitUsageWindows(b.currentPeer())
			return
		}
		if !b.setAsking(s, epoch, name) {
			return
		}
		allowed := b.confirmTool(ctx, s, epoch, step, name, args)
		if ctx.Err() != nil || b.sessionEpoch(s) != epoch {
			return
		}
		if allowed && !b.stillAssistant(ctx, acct) {
			b.setAsking(s, epoch, "")
			b.addNotice(s, epoch, "没有执行工具「"+name+"」：这个账号已经暂停，或者不再是主助手。")
			b.finishTurnDone(s, epoch)
			return
		}
		if !allowed {
			b.setAsking(s, epoch, "")
			b.addNotice(s, epoch, "没有执行工具「"+name+"」：你没有亲自同意，或没能问到你。它不会收到任何结果。")
			b.finishTurnDone(s, epoch)
			return
		}
		b.mu.Lock()
		if s.turnEpoch != epoch {
			b.mu.Unlock()
			return
		}
		s.binding.Chat.Tool, s.asking, s.noted = name, "", false
		err = b.persistStateLocked()
		if err != nil {
			s.binding.Chat.Tool = ""
		}
		b.mu.Unlock()
		if err != nil {
			b.finishTurnError(s, epoch, "transient", "", "对话状态存不下来，所以没有执行工具「"+name+"」。请检查那台电脑的磁盘空间。", nil)
			return
		}
		res, callErr := b.executeRelayedTool(ctx, s, epoch, name, args)
		if ctx.Err() != nil || b.sessionEpoch(s) != epoch {
			return
		}
		runID, err = b.postChat(ctx, s, epoch, "", provider.ChatMessage{Text: FitMaxText("", formatToolRelayResult(name, res, callErr)), ReadOnly: readOnly})
		if errors.Is(err, errChatStopped) {
			return
		}
		if err != nil {
			kind, code, text := chatFailure(err)
			b.finishTurnError(s, epoch, kind, code, toolMayHaveRun(name)+text, nil)
			return
		}
	}
}

// setAsking notes the tool whose card is open, "" for none. false: the turn is over.
func (b *Bridge) setAsking(s *sessionState, epoch uint64, tool string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.turnEpoch != epoch {
		return false
	}
	s.asking = tool
	return true
}

// stillAssistant says whether the owner's consent holds now: a card may have been open for minutes.
func (b *Bridge) stillAssistant(ctx context.Context, accountID string) bool {
	st, err := b.opts.Client.Status(ctx)
	return err == nil && slices.ContainsFunc(st.Accounts, func(a protocol.Account) bool {
		return a.AccountID == accountID && mayAssist(b.opts.Client, a, false)
	})
}

// showRun puts a run's answer into the conversation. The text it returns says why there was none, "" when there was.
func (b *Bridge) showRun(s *sessionState, epoch uint64, run provider.ChatRun) string {
	switch {
	case wholeToolCallRe.MatchString(run.Text):
		b.addNotice(s, epoch, "它要求使用一个工具，这次没有执行：工具不可用，或者 Ensemble 刚重启过。需要的话请再说一次。")
	case run.Text != "":
		b.mu.Lock()
		if s.turnEpoch != epoch {
			b.mu.Unlock()
			return ""
		}
		it := b.appendItemLocked(s, "assistant", "text", run.Text, "", "", "", nil, false)
		b.mu.Unlock()
		b.pushNewItems(s.binding.SessionID, []Item{it})
	case run.Failed == "":
		b.addNotice(s, epoch, "它这次没有写回复。")
	}
	switch run.Failed {
	case provider.ChatRunCancelled:
		return "这次运行在 Cursor 那边被停止了。没有自动重发。"
	case provider.ChatRunExpired:
		return "这次运行在 Cursor 那边过期了，没有写完。没有自动重发。"
	case provider.ChatRunError:
		return "Cursor 云端运行出错了，没有写完。没有自动重发。"
	}
	return ""
}

func (b *Bridge) handleChatInterrupt(ctx context.Context, sessionID string) (any, error) {
	b.mu.Lock()
	s := b.sessions[sessionID]
	if s == nil {
		b.mu.Unlock()
		return nil, &RPCError{Code: "not_found", Message: "session not found"}
	}
	s.turnEpoch++
	epoch, cancel := s.turnEpoch, s.turnCancel
	s.turnCancel = nil
	c, live, posting := s.binding.Chat, strings.TrimSpace(s.liveText), s.req != nil
	open := c.open()
	s.status = "idle"
	c.askStop(b.now())
	items, _, _ := b.interruptedLocked(s)
	s.binding.UpdatedAt = b.now().UTC()
	s.stopping++
	_ = b.persistStateLocked()
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if live != "" && !callLike(live) {
		b.showRun(s, epoch, provider.ChatRun{Text: live})
	}
	b.endLive(s)
	b.pushNewItems(sessionID, items)
	// A request on its way is stopped by who made it, as soon as the run it started is known.
	settled := !posting && (!open || b.saidStop(ctx, s))
	b.mu.Lock()
	s.stopping--
	b.mu.Unlock()
	b.pushSessions()
	if settled {
		return map[string]any{"ok": true, "settled": true}, nil
	}
	return map[string]any{"ok": true}, nil
}

// resumeChats goes on reading the answers a restart cut off.
func (b *Bridge) resumeChats(ctx context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.closing {
		b.goStoppingLocked(ctx, s)
	}
	for _, s := range b.sessions {
		if !s.resume {
			continue
		}
		s.resume = false
		if c := s.binding.Chat; c.Stopped {
			switch {
			case c.Unsure != "":
				s.turnError, s.turnErrorKind = "没能确认云端已经停下。上一条"+untraceableText+"。它可能还在运行并消耗用量。", "transient"
				if c.Tool != "" {
					s.turnError = toolMayHaveRun(c.Tool) + s.turnError
				}
			case b.stopOverdueLocked(s):
				s.turnError, s.turnErrorKind = stopOverdueText, "transient"
			default:
				s.stopping++
				b.turnWG.Add(1)
				go func() {
					defer b.turnWG.Done()
					b.saidStop(ctx, s)
					b.mu.Lock()
					s.stopping--
					b.mu.Unlock()
				}()
			}
			continue
		}
		s.turnEpoch++
		epoch, c := s.turnEpoch, *s.binding.Chat
		tctx, cancel := context.WithCancel(ctx)
		s.turnCancel = cancel
		b.turnWG.Add(1)
		go func() {
			defer b.turnWG.Done()
			defer cancel()
			if c.Unsure == "" {
				b.runChatTurn(tctx, s, epoch, c.RunID, nil)
				return
			}
			var out lookOutcome
			var run provider.ChatRun
			var err error
			for try := range chatLookTries {
				out, run, err = b.lookForRun(tctx, s, epoch)
				if err == nil || !sleep(tctx, time.Duration(try+1)*b.opts.PollInterval) {
					break
				}
			}
			switch {
			case tctx.Err() != nil:
			case err != nil:
				kind, code, text := chatFailure(err)
				b.finishTurnError(s, epoch, kind, code, text, nil)
			case out == lookFollow:
				b.runChatTurn(tctx, s, epoch, run.ID, nil)
			case out == lookMissing:
				b.finishTurnError(s, epoch, "transient", "", b.missingText(s, "Ensemble 重启前的最后一条消息"), nil)
			default:
				b.finishTurnDone(s, epoch)
			}
		}()
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// pushLive shows what is written so far. A tool call being written is not something to read.
func (b *Bridge) pushLive(s *sessionState, epoch uint64, text string) {
	b.mu.Lock()
	if s.turnEpoch != epoch {
		b.mu.Unlock()
		return
	}
	s.liveText = text
	p, sid := b.peer, s.binding.SessionID
	show := p != nil && s.watched && strings.TrimSpace(text) != "" && !callLike(text)
	s.liveSent = s.liveSent || show
	b.mu.Unlock()
	if show {
		_ = p.Notify("session.delta", map[string]any{"session_id": sid, "text": text})
	}
}

// endLive takes the text being written off the screen: the finished one is an item of the conversation.
func (b *Bridge) endLive(s *sessionState) {
	b.mu.Lock()
	p, sid, sent := b.peer, s.binding.SessionID, s.liveSent
	s.liveText, s.liveSent = "", false
	b.mu.Unlock()
	if sent && p != nil {
		_ = p.Notify("session.delta", map[string]any{"session_id": sid, "text": ""})
	}
}

// callLike says whether text is, or may become, a reply that is a tool call.
func callLike(text string) bool {
	const tag = "<persona-tool-call"
	t := strings.ToLower(strings.TrimSpace(text))
	return strings.HasPrefix(t, tag) || strings.HasPrefix(tag, t)
}

// chatImages reads a message's pictures. One that cannot be sent refuses the whole message: its text alone would ask
// about something that is not there.
func chatImages(raw []json.RawMessage) ([]provider.ChatImage, error) {
	if len(raw) > maxChatImages {
		return nil, fmt.Errorf("一次最多发 %d 张图片，这条没有发出去。", maxChatImages)
	}
	var out []provider.ChatImage
	for _, r := range raw {
		var im struct{ Mime, Data string }
		if json.Unmarshal(r, &im) != nil || im.Data == "" || !slices.Contains(chatImageTypes, im.Mime) {
			return nil, errors.New("有一张图片的格式不支持，这条没有发出去。只能发 PNG、JPEG、GIF 或 WebP。")
		}
		n, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(im.Data)))
		if err != nil {
			return nil, errors.New("有一张图片的数据不完整，这条没有发出去。请重新选图再发。")
		}
		if n > maxChatImageBytes {
			return nil, errors.New("有一张图片超过 15 MB，这条没有发出去。")
		}
		out = append(out, provider.ChatImage{Mime: im.Mime, Data: im.Data})
	}
	return out, nil
}

// chatFailure words why a cloud conversation could not go on. Nothing is sent again, or to another assistant.
func chatFailure(err error) (kind, code, text string) {
	const kept = "没有自动重发，也没有转给别的助手。"
	if errors.Is(err, errStopPending) {
		return "transient", "", err.Error()
	}
	if errors.Is(err, errChatUnresolved) {
		return "transient", "", "上次在 Cursor 新开对话时没有得到答复，现在还查不到它，所以不会再开一个，免得重复。过一会儿再发会先查一次；急用的话请新建一个 Persona 对话。" + kept
	}
	switch provider.CodeOf(err) {
	case provider.CodeStartUnconfirmed:
		return "transient", "", "不确定 Cursor 有没有收到：新开对话时没有得到答复，也认不出它对应那边的哪次运行。请到 Cursor 里查看，名字是「Persona」。" + kept
	case provider.CodeSendUnconfirmed:
		return "transient", "", "不确定 Cursor 有没有收到这条消息，也认不出它对应那边的哪次运行。请到 Cursor 里查看，名字是「Persona」。" + kept
	case provider.CodeAuthFailed:
		return "user", "not_logged_in", "Cursor 的 API Key 失效了。请到「我的 AI 助手」打开这个账号，换一个新的 Key 再发。" + kept
	case provider.CodePlanRequired:
		return "user", "", "这个 Cursor 账号的套餐不包含云端 Agent。请到 Cursor 查看套餐。" + kept
	case provider.CodeForbidden:
		return "user", "", "这个 API Key 没有权限使用云端 Agent，或者账号还没开放这个功能。请到 Cursor 检查。" + kept
	case provider.CodeUsageLimit:
		return "usage_limit", "usage_limit", "Cursor 的用量或消费上限到了。请到 Cursor 查看用量，或者等它重置。" + kept
	case provider.CodeRateLimited:
		return "usage_limit", "rate_limited", "Cursor 说请求太频繁，过一会儿再发。" + kept
	case provider.CodeChatBusy:
		return "transient", "", "这个云端对话正在忙，可能是你在 Cursor 里也在用它。等它写完再发。这条没有发出去。"
	case provider.CodeChatGone:
		return "user", "", "这个云端对话在 Cursor 那边已经归档或删除，不能接着聊。请新建一个 Persona 对话。" + kept
	case provider.CodeModelUnavailable:
		return "user", "", "Cursor 不提供这个账号设置的模型。请到「我的 AI 助手」打开这个账号，换一个模型再发。" + kept
	case provider.CodeNetworkError, provider.CodeUpstreamError, provider.CodeBadResponse:
		return "transient", "", "现在连不上 Cursor，过一会儿再试。" + kept
	case provider.CodeRequestFailed:
		return "transient", "", "Cursor 没有接受这条消息。" + kept
	}
	var pe *protocol.Error
	if errors.As(err, &pe) {
		return "user", "", "这个账号已经暂停、移除，或者不再是主助手。请到「我的 AI 助手」查看。" + kept
	}
	return "transient", "", err.Error()
}
