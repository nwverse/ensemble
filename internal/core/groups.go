package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// GroupMember identifies one existing destination in this owner's PAC space.
type GroupMember struct {
	Account string `json:"account_id"`
	Session string `json:"session_key"`
}
type Group struct {
	ID      string        `json:"group_id"`
	Name    string        `json:"name,omitempty"`
	Members []GroupMember `json:"members"`
	Tasks   []string      `json:"task_ids"`
}
type GroupTask struct {
	Group       string      `json:"group_id"`
	ID          string      `json:"task_id"`
	Recipient   GroupMember `json:"recipient"`
	Text        string      `json:"text"`
	Fingerprint string      `json:"fingerprint"`
	Status      string      `json:"status"`
	Expires     int64       `json:"expires_at"`
	Result      string      `json:"result,omitempty"`
}

const groupIndex = "groups.v1"
const groupTaskKey = "groups.task.v1."
const groupPrefix = "club.groups."

func GroupMethod(method string) (read, ok bool) {
	switch method {
	case "club.groups.list", "club.groups.get", "club.groups.status":
		return true, true
	case "club.groups.create", "club.groups.propose", "club.groups.approve", "club.groups.revoke", "club.groups.send":
		return false, true
	}
	return false, false
}

func (s *Space) groupSave(ctx context.Context, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.store.PutSetting(ctx, key, string(b))
}
func (s *Space) groupLoad(ctx context.Context, key string, value any) (bool, error) {
	raw, ok, err := s.store.Setting(ctx, key)
	if err != nil || !ok {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), value)
}
func (s *Space) groupMemberOK(ctx context.Context, m GroupMember) bool {
	sess, err := s.requireSession(ctx, m.Session)
	if err != nil || sess.AccountID != m.Account || !sess.CanSend || sess.IsHidden {
		return false
	}
	a, err := s.requireAccount(ctx, m.Account)
	return err == nil && a.Status == protocol.AccountActive && a.Provider == sess.Provider
}
func (s *Space) groupCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	op := strings.TrimPrefix(method, groupPrefix)
	var p struct {
		Group       string        `json:"group_id"`
		Name        string        `json:"name,omitempty"`
		Members     []GroupMember `json:"members"`
		ID          string        `json:"task_id"`
		Recipient   GroupMember   `json:"recipient"`
		Text        string        `json:"text"`
		Fingerprint string        `json:"fingerprint"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 0 && (dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF) {
		return nil, badInput("invalid group params")
	}
	// One writer owns a PAC space. Never hold the metadata lock across a provider call.
	s.groupsMu.Lock()
	defer s.groupsMu.Unlock()
	groups := []Group{}
	if _, err := s.groupLoad(ctx, groupIndex, &groups); err != nil {
		return nil, err
	}
	visible := func(g Group) bool {
		for _, m := range g.Members {
			if !s.groupMemberOK(ctx, m) {
				return false
			}
		}
		return true
	}
	if op == "list" {
		return slices.DeleteFunc(groups, func(g Group) bool { return !visible(g) }), nil
	}
	if !ValidClientID(p.Group) {
		return nil, badInput("group_id must be a UUID")
	}
	i := slices.IndexFunc(groups, func(g Group) bool { return g.ID == p.Group })
	missing := protocol.NotFound("group or task unavailable")
	conflict := protocol.Conflict("group or task changed")
	if op == "create" {
		if strings.IndexFunc(p.Name, unicode.IsControl) >= 0 || len([]rune(p.Name)) > 80 {
			return nil, badInput("expected group name up to 80 printable characters")
		}
		p.Name = strings.TrimSpace(p.Name)
		if len(p.Members) < 2 || len(p.Members) > 32 {
			return nil, badInput("expected 2 to 32 members")
		}
		seen := map[string]bool{}
		for _, m := range p.Members {
			if seen[m.Session] || !s.groupMemberOK(ctx, m) {
				return nil, missing
			}
			seen[m.Session] = true
		}
		if i >= 0 {
			if groups[i].Name != p.Name || !slices.Equal(p.Members, groups[i].Members) {
				return nil, conflict
			}
			return groups[i], nil
		}
		g := Group{ID: p.Group, Name: p.Name, Members: p.Members, Tasks: []string{}}
		return g, s.groupSave(ctx, groupIndex, append(groups, g))
	}
	if i < 0 {
		return nil, missing
	}
	g := &groups[i]
	if op != "revoke" && !visible(*g) {
		return nil, missing
	}
	if op == "get" {
		return g, nil
	}
	if !ValidClientID(p.ID) {
		return nil, badInput("task_id must be a UUID")
	}
	key := groupTaskKey + p.ID
	var task GroupTask
	exists, err := s.groupLoad(ctx, key, &task)
	if err != nil {
		return nil, err
	}
	if exists && task.Group != p.Group {
		return nil, missing
	}
	if op == "propose" {
		if !slices.Contains(g.Members, p.Recipient) {
			return nil, missing
		}
		if strings.TrimSpace(p.Text) == "" || strings.TrimSpace(p.Text) != p.Text || len(utf16.Encode([]rune(p.Text))) > protocol.MaxText {
			return nil, badInput("expected nonempty trimmed text within the provider limit")
		}
		if exists {
			if task.Text != p.Text || task.Recipient != p.Recipient {
				return nil, conflict
			}
		} else {
			if _, taken, err := s.store.Outbox(ctx, p.ID); err != nil {
				return nil, err
			} else if taken {
				return nil, conflict
			}
			task = GroupTask{Group: p.Group, ID: p.ID, Recipient: p.Recipient, Text: p.Text, Status: "pending_approval", Expires: s.now() + int64(15*time.Minute/time.Millisecond)}
			payload, _ := json.Marshal([]any{s.name, g.ID, g.Members, task})
			task.Fingerprint = fmt.Sprintf("%x", sha256.Sum256(payload))
			if err := s.groupSave(ctx, key, task); err != nil {
				return nil, err
			}
		}
		// A retry also repairs an interrupted index write, without dispatching.
		if !slices.Contains(g.Tasks, p.ID) {
			g.Tasks = append(g.Tasks, p.ID)
			if err := s.groupSave(ctx, groupIndex, groups); err != nil {
				return nil, err
			}
		}
	} else if !exists || !slices.Contains(g.Tasks, p.ID) {
		return nil, missing
	}
	if (task.Status == "approved" || task.Status == "pending_approval") && task.Expires <= s.now() {
		task.Status = "expired"
	}
	switch op {
	case "status", "propose":
		return s.groupReceipt(ctx, task)
	case "approve":
		if p.Fingerprint != task.Fingerprint || (task.Status != "pending_approval" && task.Status != "approved") {
			return nil, conflict
		}
		task.Status = "approved"
	case "revoke":
		if task.Status != "pending_approval" && task.Status != "approved" && task.Status != "revoked" {
			return nil, conflict
		}
		task.Status = "revoked"
	case "send":
		if task.Status == "dispatching" || task.Status == "failed" {
			return s.groupReceipt(ctx, task)
		}
		if task.Status != "approved" {
			return nil, conflict
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		task.Status = "dispatching"
		if err := s.groupSave(ctx, key, task); err != nil {
			return nil, err
		}
		s.groupsMu.Unlock()
		var result string
		_, sendErr := s.Send(context.WithValue(ctx, groupAnswerKey{}, &result), protocol.SendParams{SessionKey: task.Recipient.Session, Text: task.Text, ClientID: task.ID})
		s.groupsMu.Lock()
		ctx = context.WithoutCancel(ctx)
		if sendErr != nil {
			task.Status = "failed"
		}
		// An immediate background sync may have settled the task before Send returned.
		if result == "" {
			var current GroupTask
			if _, err := s.groupLoad(ctx, key, &current); err != nil {
				return nil, err
			}
			result = current.Result
		}
		task.Result = result
		if err := s.groupSave(ctx, key, task); err != nil {
			return nil, err
		}
		return s.groupReceipt(ctx, task)
	default:
		return nil, protocol.Unsupported("unknown group method")
	}
	return task, s.groupSave(ctx, key, task)
}

func (s *Space) groupReceipt(ctx context.Context, t GroupTask) (GroupTask, error) {
	if t.Status != "dispatching" {
		return t, nil
	}
	row, ok, err := s.store.Outbox(ctx, t.ID)
	if err != nil {
		return GroupTask{}, err
	}
	if !ok {
		t.Status = "unconfirmed"
		return t, nil
	}
	if row.SessionKey != t.Recipient.Session || row.AccountID != t.Recipient.Account || row.Text != t.Text {
		return GroupTask{}, protocol.Conflict("outbox mismatch")
	}
	t.Status = row.Status
	if t.Status == protocol.LocalSent {
		t.Status = "delivered"
		if t.Result != "" {
			t.Status = "done"
		}
	}
	return t, nil
}

// WithGroupAuthorization rechecks the host grant immediately before a provider attempt.
func WithGroupAuthorization(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, groupAuthorizationKey{}, check)
}

type groupAuthorizationKey struct{}
type groupAnswerKey struct{}

// Only accept the exact exchange returned by Send. A later session tail may belong to another group.
func groupAnswer(ctx context.Context, res provider.SendResult, text string) {
	dest, _ := ctx.Value(groupAnswerKey{}).(*string)
	if dest == nil || len(res.Messages) != 2 || res.ExternalID == "" {
		return
	}
	user, answer := res.Messages[0], res.Messages[1]
	if user.ExternalID != res.ExternalID || user.Role != protocol.RoleUser || len(user.Blocks) != 1 || user.Blocks[0].Text != text || answer.Role != protocol.RoleAssistant {
		return
	}
	for _, b := range answer.Blocks {
		if b.Type == "text" {
			*dest += b.Text
		}
	}
}
