package runtime

import (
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
	SendAssistantChat(ctx context.Context, accountID, id, after string, m provider.ChatMessage) (provider.ChatRun, error)
	LatestAssistantRun(ctx context.Context, accountID, id string) (provider.ChatRun, error)
	WatchAssistantRun(ctx context.Context, accountID, id, runID string, text func(string)) (provider.ChatRun, error)
	CancelAssistantRun(ctx context.Context, accountID, id, runID string) error
}

var _ chatClient = (*DirectClient)(nil)

const (
	chatStarting = "start"
	chatSending  = "send"

	maxChatImages     = 5
	maxChatImageBytes = 15 << 20
	maxPostedIDs      = 50
	chatStopTimeout   = 30 * time.Second
	chatLookTries     = 5 // after a restart, while the service cannot be reached
)

var (
	chatImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}
	// Persona may send a message again when it was not delivered, and must not when that is unknown.
	notDelivered     = json.RawMessage(`{"delivered":"none"}`)
	unknownDelivered = json.RawMessage(`{"delivered":"unknown"}`)
	errChatStopped   = errors.New("stopped")
)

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
		s.binding.Chat, s.binding.SessionKey, s.binding.BootstrapSent = &ChatBinding{}, "", false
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
	again := p.msgID != "" && slices.Contains(c.Posted, p.msgID)
	if again && (s.status == "working" || c.Unsure == "" || c.Posted[len(c.Posted)-1] != p.msgID) {
		b.mu.Unlock()
		return map[string]any{"ok": true}, nil
	}
	if p.unseen && !again {
		b.mu.Unlock()
		return nil, &RPCError{Code: "echo_unconfirmed", Message: "no unconfirmed send record found"}
	}
	if s.status == "working" {
		b.mu.Unlock()
		return nil, busyError()
	}
	base := b.rootCtx
	if base == nil {
		base = ctx
	}
	tctx, cancel := context.WithCancel(base)
	s.turnEpoch++
	epoch := s.turnEpoch
	s.turnCancel = cancel
	s.status, s.readOnly = "working", p.readOnly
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
		b.addNotice(s, epoch, "上一条消息查不到送达记录，没有重发。需要的话请再说一次。")
	}

	b.mu.Lock()
	if s.turnEpoch != epoch {
		b.mu.Unlock()
		cancel()
		return map[string]any{"ok": true}, nil
	}
	item := b.appendItemLocked(s, "user", "text", shown, p.msgID, "", "", nil, false)
	first := !s.binding.BootstrapSent
	b.mu.Unlock()
	b.pushNewItems(p.sessionID, []Item{item})

	outbound, offered := b.outboundText(ctx, p.sessionID, p.context, text, p.assistant, p.readOnly, first)
	runID, err := b.postChat(ctx, s, epoch, p.msgID, provider.ChatMessage{Text: outbound, Images: images, ReadOnly: p.readOnly})
	if errors.Is(err, errChatStopped) {
		cancel()
		return map[string]any{"ok": true}, nil
	}
	if err != nil {
		cancel()
		return nil, b.refuseChat(ctx, s, epoch, err, false)
	}
	b.goChatTurn(tctx, cancel, s, epoch, runID, offered)
	return map[string]any{"ok": true}, nil
}

func busyError() *RPCError {
	return &RPCError{Code: "busy", Message: "它还在写上一条的回复。等它写完，或者先按停止，再发这条。这条没有发出去。", Data: notDelivered}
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
	case c == provider.CodeChatBusy:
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

// lookForRun settles what an earlier turn left open, by reading only.
func (b *Bridge) lookForRun(ctx context.Context, s *sessionState, epoch uint64) (lookOutcome, provider.ChatRun, error) {
	b.mu.Lock()
	c, acct := *s.binding.Chat, s.binding.AccountID
	b.mu.Unlock()
	if c.ID == "" || !c.Awaiting && c.Unsure == "" {
		return lookNothing, provider.ChatRun{}, nil
	}
	run, err := b.opts.Client.(chatClient).LatestAssistantRun(ctx, acct, c.ID)
	if err != nil {
		if c.Unsure == chatStarting && provider.CodeOf(err) != provider.CodeAuthFailed {
			err = fmt.Errorf("%w: %w", errChatUnresolved, err)
		}
		return 0, run, err
	}
	out := lookAnswered
	switch {
	case run.Active:
		out = lookFollow
	case c.Unsure != "" && run.ID == c.RunID:
		out = lookMissing
	}
	b.mu.Lock()
	if s.turnEpoch == epoch {
		s.binding.Chat.RunID, s.binding.Chat.Awaiting, s.binding.Chat.Unsure = run.ID, run.Active, ""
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

// postChat makes the one request that sends a message, opening the conversation when there is none. When the turn was
// stopped meanwhile, the run it started is stopped too.
func (b *Bridge) postChat(ctx context.Context, s *sessionState, epoch uint64, msgID string, m provider.ChatMessage) (string, error) {
	cc := b.opts.Client.(chatClient)
	b.mu.Lock()
	// Not the turn's context: a request cut off by Stop may have started a run that nobody could then stop.
	if b.rootCtx != nil {
		ctx = b.rootCtx
	}
	acct, id := s.binding.AccountID, s.binding.Chat.ID
	b.mu.Unlock()
	starting, key := id == "", ""
	if starting {
		var err error
		if id, key, err = cc.NewAssistantChatID(ctx, acct); err != nil {
			return "", err
		}
	}

	b.mu.Lock()
	if s.turnEpoch != epoch {
		b.mu.Unlock()
		return "", errChatStopped
	}
	c := s.binding.Chat
	before, beforeKey := *c, s.binding.SessionKey
	c.Unsure = chatSending
	if starting {
		c.ID, c.Unsure, s.binding.SessionKey = id, chatStarting, key
	}
	if msgID != "" {
		c.Posted = append(slices.Clone(c.Posted), msgID)
		c.Posted = c.Posted[max(0, len(c.Posted)-maxPostedIDs):]
	}
	after := c.RunID
	if err := b.persistStateLocked(); err != nil {
		*c, s.binding.SessionKey = before, beforeKey
		b.mu.Unlock()
		return "", errors.New("对话状态存不下来，所以没有发。请检查那台电脑的磁盘空间。")
	}
	b.mu.Unlock()

	var run provider.ChatRun
	var err error
	if starting {
		b.syncAssistantSessionsBestEffort(ctx) // before it exists: it is never offered as an ordinary session
		run, err = cc.StartAssistantChat(ctx, acct, id, m)
	} else {
		run, err = cc.SendAssistantChat(ctx, acct, id, after, m)
	}

	b.mu.Lock()
	switch provider.CodeOf(err) {
	case provider.CodeStartUnconfirmed, provider.CodeSendUnconfirmed:
	default:
		if err != nil {
			*c, s.binding.SessionKey = before, beforeKey
			break
		}
		c.RunID, c.Awaiting, c.Unsure = run.ID, true, ""
		s.binding.BootstrapSent = true
	}
	stopped := s.turnEpoch != epoch
	_ = b.persistStateLocked()
	var stop func(context.Context) error
	if stopped && err == nil {
		stop = b.chatRunLocked(s)
	}
	b.mu.Unlock()
	if starting && err != nil {
		b.syncAssistantSessionsBestEffort(ctx)
	}
	if stopped {
		if stop != nil {
			b.saidStop(ctx, s, stop)
		}
		return "", errChatStopped
	}
	return run.ID, err
}

// chatRunLocked is how to stop the run a conversation waits for, nil when it waits for none. b.mu is held.
func (b *Bridge) chatRunLocked(s *sessionState) func(context.Context) error {
	c := s.binding.Chat
	if c == nil || !c.Awaiting || c.RunID == "" {
		return nil
	}
	acct, id, runID := s.binding.AccountID, c.ID, c.RunID
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatStopTimeout)
		defer cancel()
		err := b.opts.Client.(chatClient).CancelAssistantRun(ctx, acct, id, runID)
		if err == nil {
			b.mu.Lock()
			if c.RunID == runID {
				c.Awaiting = false
				_ = b.persistStateLocked()
			}
			b.mu.Unlock()
		}
		return err
	}
}

// saidStop stops a run, and says so in the conversation when it could not.
func (b *Bridge) saidStop(ctx context.Context, s *sessionState, stop func(context.Context) error) bool {
	if stop(ctx) == nil {
		return true
	}
	b.addNotice(s, b.sessionEpoch(s), "没能确认云端已经停下，它可能还在运行并消耗用量。请到 Cursor 的网页里看一下，名字是「Persona」。")
	return false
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
	cc := b.opts.Client.(chatClient)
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
		if !b.confirmTool(ctx, s, epoch, step, name, args) {
			b.addNotice(s, epoch, "没有执行工具「"+name+"」：你没有同意，或没能问到你。它不会收到任何结果。")
			b.finishTurnDone(s, epoch)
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
			b.finishTurnError(s, epoch, kind, code, "工具「"+name+"」已经处理，但结果没能确认发回给它。"+text, nil)
			return
		}
	}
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
	epoch, cancel, wasWorking := s.turnEpoch, s.turnCancel, s.status == "working"
	s.turnCancel = nil
	stop, live := b.chatRunLocked(s), strings.TrimSpace(s.liveText)
	// A request on its way is stopped by who made it, as soon as the run it started is known.
	settled := !wasWorking || s.binding.Chat.Unsure == ""
	s.status = "idle"
	s.binding.UpdatedAt = b.now().UTC()
	_ = b.persistStateLocked()
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if live != "" && !callLike(live) {
		b.showRun(s, epoch, provider.ChatRun{Text: live})
	}
	b.endLive(s)
	if stop != nil {
		settled = b.saidStop(ctx, s, stop)
	}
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
	for _, s := range b.sessions {
		if !s.resume {
			continue
		}
		s.resume = false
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
				b.finishTurnError(s, epoch, "transient", "", "Ensemble 重启前的最后一条消息查不到送达记录，没有重发。需要的话请再说一次。", nil)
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
	if errors.Is(err, errChatUnresolved) {
		return "transient", "", "上次在 Cursor 新开对话时没有得到答复，现在还查不到它，所以不会再开一个，免得重复。过一会儿再发会先查一次；急用的话请新建一个 Persona 对话。" + kept
	}
	switch provider.CodeOf(err) {
	case provider.CodeStartUnconfirmed:
		return "transient", "", "不确定 Cursor 有没有收到：新开对话时没有得到答复。下次发消息会先去查。" + kept
	case provider.CodeSendUnconfirmed:
		return "transient", "", "不确定 Cursor 有没有收到这条消息，也查不到它。下次发消息会先去查。" + kept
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
