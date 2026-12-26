package runtime

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// What runs in the cloud when its account is paused, switched off or removed, or its conversation closed.

// accountOffTimeout bounds how long pausing, switching off or removing an account waits for its runs to stop.
const accountOffTimeout = 15 * time.Second

const stopOverdueText = "一天内都没能确认云端已经停下，不再自动尝试。它可能还在运行并消耗用量，请到 Cursor 的网页里停止，名字是「Persona」。"

// accountOffer is a client that says beforehand when an account is about to go.
type accountOffer interface{ OnAccountOff(core.AccountOff) }

// keepsUnreadLocked says that the file of saved conversations must not be written over: it could not be read, and may
// name cloud runs that go on. Accounts that have none begin a new file, as they always did. b.mu is held.
func (b *Bridge) keepsUnreadLocked() bool {
	return b.loadErr != nil && (len(b.accounts) == 0 || slices.ContainsFunc(b.accounts, func(t accountTarget) bool { return t.account.AssistantChat }))
}

// accountOff is core.AccountOff for the conversations of this Bridge. What it cannot know has not stopped: it says so
// when the saved conversations were not read in time, or could not be read.
func (b *Bridge) accountOff(ctx context.Context, accountID string) (bool, func(removed, deleteData bool)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accountOffTimeout)
	defer cancel()
	known := false
	select {
	case <-b.loaded:
		known = true
	case <-ctx.Done():
	}
	type cut struct {
		s            *sessionState
		req          *chatRequest
		busy, ran    bool
		tool, asking string
		items        []Item
	}
	var chats []*cut
	var again []*sessionState // to go on stopping once the account is off
	b.mu.Lock()
	known = known && b.loadErr == nil && !b.forgot
	if b.off == nil {
		b.off = map[string]bool{}
	}
	b.off[accountID] = true
	for _, s := range b.sessions {
		if s.binding.AccountID != accountID || s.binding.Chat == nil {
			continue
		}
		c := &cut{s: s, req: s.req, busy: s.status == "working", ran: s.binding.Chat.open() || s.req != nil}
		chats = append(chats, c)
		if c.busy {
			s.turnEpoch++
			if s.turnCancel != nil {
				s.turnCancel()
				s.turnCancel = nil
			}
			s.status = "idle"
		}
		s.binding.Chat.askStop(b.now())
		c.items, c.tool, c.asking = b.interruptedLocked(s)
	}
	for _, s := range b.closing {
		if s.binding.AccountID == accountID {
			chats = append(chats, &cut{s: s})
		}
	}
	if len(chats) > 0 {
		_ = b.persistStateLocked()
	}
	b.mu.Unlock()
	for _, c := range chats {
		b.pushNewItems(c.s.binding.SessionID, c.items)
		if c.busy {
			b.endLive(c.s)
		}
	}
	for _, c := range chats {
		if c.req != nil {
			select {
			case <-c.req.done:
			case <-ctx.Done():
			}
		}
	}
	stopped := known
	for _, c := range chats {
		var err error
		b.mu.Lock()
		gaveUp, closed := c.s.binding.Chat.GaveUp, c.s.binding.Chat.Closed
		b.mu.Unlock()
		if gaveUp {
			err = b.stillOpen(ctx, c.s)
		} else {
			err = b.stopChat(ctx, c.s, "")
		}
		stopped = stopped && err == nil
		if err == nil && closed {
			b.forgetClosed(c.s)
		}
		if err != nil && !gaveUp {
			again = append(again, c.s)
		}
		if err == nil && !c.busy {
			continue
		}
		text := ""
		if c.tool != "" {
			text = toolMayHaveRun(c.tool)
		}
		switch {
		case errors.Is(err, errUntraceable):
			text += "账号被暂停或关掉时，没能确认云端已经停下：上一条" + untraceableText + "。它可能还在运行并消耗用量。"
		case err != nil:
			text += "账号被暂停或关掉时，没能确认云端已经停下，它可能还在运行并消耗用量。从第一次要求停止起的一天内，Ensemble 会继续尝试停止，也可以到 Cursor 的网页里停止，名字是「Persona」。"
		case c.asking != "":
			text += "账号被暂停或关掉时，工具「" + c.asking + "」还在等你确认，没有执行。"
		case c.ran:
			text += offStoppedText
		case c.tool == "":
			text += "账号被暂停或关掉时，这一轮已经中断，没有再发出新的请求。"
		}
		b.noteOff(c.s, text)
	}
	b.pushSessions()
	return stopped, func(removed, deleteData bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.off, accountID)
		if !removed && b.rootCtx != nil && b.rootCtx.Err() == nil {
			for _, s := range again { // a Bridge that Fleet ends now hands this over by its file
				b.goStoppingLocked(b.rootCtx, s)
			}
		}
		if !removed || !deleteData {
			return
		}
		for id, s := range b.sessions {
			if s.binding.AccountID == accountID {
				delete(b.sessions, id)
			}
		}
		b.closing = slices.DeleteFunc(b.closing, func(s *sessionState) bool { return s.binding.AccountID == accountID })
		if b.opts.AccountID == accountID {
			b.loadErr = nil // the file is this account's alone, and its owner wants it gone
		}
		_ = b.persistStateLocked()
	}
}

const offStoppedText = "账号被暂停或关掉时，这次运行已经停止，没有写完。没有自动重发。"

// noteOff says, where the conversation is read again once the account is back, what became of its run.
func (b *Bridge) noteOff(s *sessionState, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s.turnError, s.turnErrorKind, s.turnErrorCode, s.turnErrorReset = text, "transient", "", nil
	_ = b.persistStateLocked()
}

// stopLeftovers goes on stopping, without a connection to Persona, what an account that is off still runs in the cloud. It
// returns when nothing is left to stop, or ctx ends.
func (b *Bridge) stopLeftovers(ctx context.Context) {
	b.mu.Lock()
	b.rootCtx = ctx
	for _, s := range b.sessions {
		if s.binding.Chat.open() {
			if s.status == "working" {
				s.status = "idle" // cut off by a crash: it is not followed while the account is off
			}
			b.goStoppingLocked(ctx, s)
		}
	}
	for _, s := range b.closing {
		b.goStoppingLocked(ctx, s)
	}
	b.mu.Unlock()
	b.waitTurns()
}

// stopOverdueLocked says whether the day in which a run is tried to be stopped is over. b.mu is held.
func (b *Bridge) stopOverdueLocked(s *sessionState) bool {
	since := s.binding.Chat.StopSince
	return !since.IsZero() && !b.now().Before(since.Add(chatClosingFor))
}

// stillOpen says why a closed conversation that is not tried to be stopped any more still may run, nil when it ended by
// itself. It only reads.
func (b *Bridge) stillOpen(ctx context.Context, s *sessionState) error {
	b.mu.Lock()
	c, acct := *s.binding.Chat, s.binding.AccountID
	b.mu.Unlock()
	if c.Unsure != "" {
		return errUntraceable
	}
	cc, err := b.chats()
	if err != nil {
		return err
	}
	run, err := cc.ReadAssistantRun(ctx, acct, c.ID, c.RunID)
	if err == nil && run.Active {
		err = errStopPending
	}
	return err
}

func (b *Bridge) forgetClosed(s *sessionState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closing = slices.DeleteFunc(b.closing, func(x *sessionState) bool { return x == s })
	_ = b.persistStateLocked()
}

// goStoppingLocked goes on trying to stop a run its owner wants stopped: that of a conversation that was closed, or of an
// account that is off. A request that is still on its way is waited for. It is about the request of now only, and ends
// when another one takes its place. b.mu is held.
func (b *Bridge) goStoppingLocked(ctx context.Context, s *sessionState) {
	if b.rootCtx != nil {
		ctx = b.rootCtx
	}
	c := s.binding.Chat
	if s.retrying || c.GaveUp || !c.open() {
		return
	}
	c.askStop(b.now())
	_ = b.persistStateLocked()
	s.retrying = true
	name := c.Req
	b.turnWG.Add(1)
	go func() {
		defer b.turnWG.Done()
		defer func() {
			b.mu.Lock()
			s.retrying = false
			b.mu.Unlock()
		}()
		for gap := b.opts.PollInterval; ; gap = min(gap*2, chatClosingGap) {
			b.mu.Lock()
			moved, overdue, closed := c.Req != name || !c.Stopped, b.stopOverdueLocked(s), c.Closed
			b.mu.Unlock()
			if moved && !closed {
				return
			}
			var err error
			text := stopOverdueText
			if !overdue {
				err = b.stopChat(ctx, s, name)
				if errors.Is(err, errUntraceable) {
					b.mu.Lock()
					req, unsure := s.req, c.Unsure != ""
					b.mu.Unlock()
					if req != nil {
						select {
						case <-req.done:
							continue
						case <-ctx.Done():
							return
						}
					}
					if !unsure {
						continue // its answer came just now
					}
					return // kept, as what is not confirmed
				}
				var pe *protocol.Error
				if errors.Is(err, errNoChats) || errors.As(err, &pe) {
					return // kept for a start that can; or the account is gone
				}
				b.mu.Lock()
				gone := provider.CodeOf(err) == provider.CodeChatGone && c.Awaiting
				b.mu.Unlock()
				switch {
				case err == nil:
					text = offStoppedText
				case gone:
					text = "没能确认云端已经停下：这个云端对话在 Cursor 那边已经归档或删除，没法再停止它。"
				default:
					if !sleep(ctx, gap) {
						return
					}
					continue
				}
			}
			unknown := overdue || err != nil
			if unknown {
				b.log.Warn("a cloud conversation was not confirmed to have stopped", "account", s.binding.AccountID, "overdue", overdue, "code", provider.CodeOf(err))
			}
			switch {
			case !closed:
				b.noteOff(s, text)
			case unknown:
				b.mu.Lock()
				c.GaveUp = true
				c.Posted, c.Lost, c.Old, c.UnsureMsg = nil, nil, nil, "" // nothing is sent to it again
				s.binding.Cwd, s.binding.Title = "", ""
				_ = b.persistStateLocked()
				b.mu.Unlock()
			default:
				b.forgetClosed(s)
			}
			return
		}
	}()
}

// accountOff is core.AccountOff for every account: one that is off, or was never connected, has only its file.
func (f *Fleet) accountOff(ctx context.Context, accountID string) (bool, func(removed, deleteData bool)) {
	f.mu.Lock()
	b := f.bridges[accountID]
	f.mu.Unlock()
	if b == nil {
		b = New(f.memberOptions(accountID))
		if err := b.loadPersistedState(ctx); err != nil {
			b.log.Warn("load runtime state", "err", err)
		}
	}
	return b.accountOff(ctx, accountID)
}
