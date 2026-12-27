package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// confirmTimeout is how long a tool call waits for the owner. No answer is a no.
const confirmTimeout = 10 * time.Minute

var wholeToolCallRe = regexp.MustCompile(`(?is)^\s*<persona-tool-call>\s*\{.*\}\s*</persona-tool-call>\s*$`)

// relayedCall is the tool call a reply consists of. A call quoted inside other text is text, and so is one for a tool
// that was not offered.
func relayedCall(reply string, offered []MCPTool) (name string, args json.RawMessage, ok bool) {
	if !wholeToolCallRe.MatchString(reply) || strings.Count(strings.ToLower(reply), "<persona-tool-call>") != 1 {
		return "", nil, false
	}
	name, args, ok = ParseToolCall(reply)
	return name, args, ok && slices.ContainsFunc(offered, func(t MCPTool) bool { return t.Name == name })
}

// confirmTool asks the owner about one tool call a reply asked for. The reply is the service's content, so nothing in
// it authorizes the call; only the owner's own answer to this card does, once. A refusal, a hand-back, a timeout, a lost
// hub and an error are all no, and "always allow" counts for this call alone. So is an allow the owner did not give
// here: Persona names who answered for them in answered_by (its assistant, under autonomous orchestration) and marks an
// allow it repeats from an earlier "always allow" as remembered. Both are absent when the owner answered.
func (b *Bridge) confirmTool(ctx context.Context, s *sessionState, epoch uint64, step int, name string, args json.RawMessage) bool {
	p := b.currentPeer()
	if p == nil {
		return false
	}
	b.mu.Lock()
	sid, title := s.binding.SessionID, s.binding.Title
	b.mu.Unlock()
	id := "ix_" + DeterministicUUID(fmt.Sprintf("%s:%s:%d:%d", b.instance, sid, epoch, step))
	actx, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	var res struct {
		Allow      *bool  `json:"allow"`
		Dismiss    bool   `json:"dismiss"`
		AnsweredBy string `json:"answered_by"`
		Remembered bool   `json:"remembered"`
	}
	err := p.Call(actx, "interaction.create", map[string]any{
		"interaction": map[string]any{
			"id": id, "session_id": sid, "kind": "permission", "tool_name": name, "tool_input": args,
			"tool_use_id": id, "session_title": title,
			"summary": "「" + title + "」在回复里要求调用这个 Persona 工具。同意后只执行这一次，执行结果会发给它（离开这台电脑）。",
		},
		"timeout_seconds": int(confirmTimeout / time.Second),
	}, &res)
	if err != nil {
		_ = p.Notify("interaction.cancel", map[string]any{"id": id})
		return false
	}
	byOwner := res.AnsweredBy == "" && !res.Remembered
	return ctx.Err() == nil && byOwner && !res.Dismiss && res.Allow != nil && *res.Allow
}

// turnFailure words a failure for the conversation, with the kind and code Persona knows it by. Nothing is ever sent
// again or to another assistant because of one.
func turnFailure(raw string) (kind, code, text string) {
	const kept = "这条消息没有转给别的助手。"
	switch {
	case raw == provider.CodeAuthFailed:
		return "user", "not_logged_in", "登录已失效。请到「我的 AI 助手」打开这个账号，重新登录后再发。" + kept
	case raw == provider.CodeHumanCheck:
		return "user", "not_logged_in", "网页要求确认你是真人。请在那台电脑的浏览器里打开这个网站完成验证，然后再发。" + kept
	case raw == provider.CodeBrowserBusy:
		return "transient", "", "那台电脑的浏览器正忙，过一会儿再发。" + kept
	case raw == provider.CodeUnavailable, raw == provider.CodeNetworkError:
		return "transient", "", "现在连不上这个服务，或者那台电脑的浏览器没打开。检查后再发。" + kept
	}
	return "transient", "", raw
}

// accountFailure is why the account cannot be read any more, "" while it can.
func (b *Bridge) accountFailure(ctx context.Context, accountID string) string {
	st, err := b.opts.Client.Status(ctx)
	if err != nil {
		return ""
	}
	for _, a := range st.Accounts {
		if a.AccountID != accountID {
			continue
		}
		if a.Status == protocol.AccountError || a.LastError == provider.CodeAuthFailed || a.LastError == provider.CodeHumanCheck {
			return a.LastError
		}
	}
	return ""
}

var errNoImages = errors.New("这个助手只能收文字，图片没有发出去。去掉图片再发，或者换一个能看图的助手。")
