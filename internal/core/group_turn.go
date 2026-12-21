package core

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

func groupTurnKey(session, turn string) string {
	return fmt.Sprintf("groups.turn.v1.%x", sha256.Sum256([]byte(session+"\x00"+turn)))
}

func (s *Space) bindGroupTurn(ctx context.Context, row store.Outbox, turn string) error {
	s.groupsMu.Lock()
	defer s.groupsMu.Unlock()
	key := groupTurnKey(row.SessionKey, turn)
	var id string
	if ok, err := s.groupLoad(ctx, key, &id); err != nil {
		return err
	} else if ok && id != row.ClientID {
		// A reused provider turn is ambiguous. Never assign it to either task.
		return s.groupSave(ctx, key, "")
	}
	return s.groupSave(ctx, key, row.ClientID)
}

// Only consume explicit reply relationships from the existing authorized sync.
// No extra browser requests, polling worker or guessed "latest message".
func (s *Space) receiveGroupReplies(ctx context.Context, session string, msgs []provider.RemoteMessage) error {
	for _, m := range msgs {
		if m.Role != protocol.RoleAssistant || m.ReplyTo == "" || m.ExternalID == "" {
			continue
		}
		var b strings.Builder
		for _, block := range m.Blocks {
			if block.Truncated {
				b.Reset()
				break
			}
			if block.Type == "text" {
				b.WriteString(block.Text)
			}
		}
		if b.Len() == 0 {
			continue
		}
		if err := s.receiveGroupReply(ctx, session, m.ReplyTo, b.String()); err != nil {
			return err
		}
	}
	return nil
}
func (s *Space) receiveGroupReply(ctx context.Context, session, turn, result string) error {
	s.groupsMu.Lock()
	defer s.groupsMu.Unlock()
	var id string
	if ok, err := s.groupLoad(ctx, groupTurnKey(session, turn), &id); err != nil || !ok || id == "" {
		return err
	}
	var task GroupTask
	if ok, err := s.groupLoad(ctx, groupTaskKey+id, &task); err != nil || !ok {
		return err
	}
	if task.ID != id || task.Status != "dispatching" || task.Result != "" || task.Recipient.Session != session || !s.groupMemberOK(ctx, task.Recipient) {
		return nil
	}
	task.Result = result
	return s.groupSave(ctx, groupTaskKey+id, task)
}
