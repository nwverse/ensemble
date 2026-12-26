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

// accountOffer is a client that says beforehand when an account is about to go.
type accountOffer interface{ OnAccountOff(core.AccountOff) }

// accountOff is core.AccountOff for the conversations of this Bridge.
func (b *Bridge) accountOff(ctx context.Context, accountID string) (bool, func(removed, deleteData bool)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accountOffTimeout)
	defer cancel()
	select {
	case <-b.loaded: // before, a run that goes on would not be known
	case <-ctx.Done():
	}
	b.mu.Lock()
	if b.off == nil {
		b.off = map[string]bool{}
	}
	b.off[accountID] = true
	var chats, busy []*sessionState
	ran := map[*sessionState]bool{}
	var posting []chan struct{}
	for _, s := range b.sessions {
		if s.binding.AccountID != accountID || s.binding.Chat == nil {
			continue
		}
		chats = append(chats, s)
		if s.status == "working" {
			busy = append(busy, s)
			s.turnEpoch++
			if s.turnCancel != nil {
				s.turnCancel()
				s.turnCancel = nil
			}
			s.status = "idle"
		}
		if s.posting != nil {
			posting = append(posting, s.posting)
		}
		ran[s] = s.binding.Chat.open() || s.posting != nil
		s.binding.Chat.Stopped = s.binding.Chat.open()
	}
	for _, s := range b.closing {
		if s.binding.AccountID == accountID {
			chats = append(chats, s)
		}
	}
	if len(chats) > 0 {
		_ = b.persistStateLocked()
	}
	b.mu.Unlock()
	for _, s := range busy {
		b.endLive(s)
	}
	for _, p := range posting {
		select {
		case <-p:
		case <-ctx.Done():
		}
	}
	stopped := true
	for _, s := range chats {
		err := b.stopChat(ctx, s)
		stopped = stopped && err == nil
		if err != nil || slices.Contains(busy, s) {
			b.noteOff(s, ran[s], err == nil)
		}
	}
	b.pushSessions()
	return stopped, func(removed, deleteData bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.off, accountID)
		if !removed || !deleteData {
			return
		}
		for id, s := range b.sessions {
			if s.binding.AccountID == accountID {
				delete(b.sessions, id)
			}
		}
		b.closing = slices.DeleteFunc(b.closing, func(s *sessionState) bool { return s.binding.AccountID == accountID })
		_ = b.persistStateLocked()
	}
}

// noteOff says, where the conversation is read again once the account is back, what became of its run. Not ran: it had
// ended, and a tool it asked for was being dealt with.
func (b *Bridge) noteOff(s *sessionState, ran, stopped bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := "账号被暂停或关掉时，这次运行已经停止，没有写完。没有自动重发。"
	if !ran {
		text = "账号被暂停或关掉时，它要用的工具还在等你确认，没有执行。"
	} else if !stopped {
		text = "账号被暂停或关掉时，没能确认云端已经停下，它可能还在运行并消耗用量。Ensemble 会继续尝试停止，也可以到 Cursor 的网页里停止，名字是「Persona」。"
	}
	if c := s.binding.Chat; c.Tool != "" {
		if ran {
			text = toolMayHaveRun(c.Tool) + text
		} else {
			text = toolMayHaveRun(c.Tool)
		}
	}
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
			s.binding.Chat.Stopped = true
			b.goStoppingLocked(ctx, s)
		}
	}
	for _, s := range b.closing {
		b.goStoppingLocked(ctx, s)
	}
	b.mu.Unlock()
	b.waitTurns()
}

// goStoppingLocked goes on trying to stop a run its owner wants stopped: that of a conversation that was closed, or of an
// account that is off. b.mu is held.
func (b *Bridge) goStoppingLocked(ctx context.Context, s *sessionState) {
	if b.rootCtx != nil {
		ctx = b.rootCtx
	}
	b.turnWG.Add(1)
	go func() {
		defer b.turnWG.Done()
		for gap := b.opts.PollInterval; ; gap = min(gap*2, chatClosingGap) {
			err := b.stopChat(ctx, s)
			var pe *protocol.Error
			if errors.Is(err, errNoChats) || errors.As(err, &pe) {
				return // kept for a start that can, or the account is gone
			}
			b.mu.Lock()
			// Gone with a run that was known to be there: its owner deleted it.
			gone := provider.CodeOf(err) == provider.CodeChatGone && s.binding.Chat.Awaiting
			late := b.now().Sub(s.binding.UpdatedAt) > chatClosingFor
			b.mu.Unlock()
			if err == nil || gone || late {
				if err != nil {
					b.log.Warn("a cloud conversation was not confirmed to have stopped", "account", s.binding.AccountID, "code", provider.CodeOf(err))
				}
				if !s.binding.Chat.Closed && !late {
					b.noteOff(s, true, true)
				}
				b.mu.Lock()
				b.closing = slices.DeleteFunc(b.closing, func(x *sessionState) bool { return x == s })
				_ = b.persistStateLocked()
				b.mu.Unlock()
				return
			}
			if !sleep(ctx, gap) {
				return
			}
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
