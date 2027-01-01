package extension

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// What the owner's phone card shows, and what stops a card that could never be allowed.
//
// Persona's apps lock Allow on an outward card that carries only a summary ("未收到正文，无法批准"): the full text has
// to come as the canonical message preview (wire.ApprovalMessagePreview). Every write tool's card goes through
// finishCard, so a tool added later gets a preview too:
//   - a tool that sends text builds the preview itself (messageCard): its body is exactly the text that goes out,
//     with everything Ensemble adds to it (drive_refs, mcp_repos, the verify request);
//   - every other tool gets operationCard: the body says it is an operation, not a message, and what will be done.
//
// A card whose text would not fit is refused before the owner is asked, with words for the assistant on how to
// shorten it. Nothing is ever cut to make it fit.

// maxCardRunes is Persona's cardMost (server/internal/connector/gate.go): a longer summary is cut on the card. The
// preview body has no cap of its own there, but summary and body say the same thing, so one limit covers both.
const maxCardRunes = 16000

// Values of the preview's channel and operation. The channel is none of Persona's own outward channels
// (proto.OutwardMessageChannel), which have rules of their own.
const (
	previewChannel     = "ensemble"
	previewOpSend      = "send"
	previewOpStart     = "start"
	previewOpInterrupt = "interrupt_and_send"
	previewOpOperation = "operation"
)

// operationHead starts the body of a card that is not a message.
const operationHead = "【操作确认，不是聊天消息】"

// outgoing is one text as a card shows it and as it is sent.
type outgoing struct {
	op      string
	target  string // account, session and model in words
	id      string // session_key or account_id
	subject string // what else the yes covers, "" when nothing
	body    string // the text that goes out, whole
	added   int    // characters of body the assistant did not write
}

// messageCard is the preview of a text that will be sent, or the refusal when it is too long to send or to show.
func messageCard(o outgoing) (*wire.ApprovalMessagePreview, error) {
	n, n16 := utf8.RuneCountInString(o.body), len(utf16.Encode([]rune(o.body)))
	if strings.TrimSpace(o.body) == "" {
		return nil, protocol.Invalid("text is required")
	}
	if n > maxCardRunes || n16 > protocol.MaxText {
		added := ""
		if o.added > 0 {
			added = fmt.Sprintf("（其中 %d 字是自动附带的仓库、Drive 或验证说明）", o.added)
		}
		return nil, protocol.Invalid(fmt.Sprintf("这条消息共 %d 字%s，超过手机批准卡能完整显示的 %d 字，所以没有弹出批准卡，也没有发送任何内容。"+
			"请把你写的正文缩短到 %d 字以内再试；或者拆成几条，等上一条发出后再发下一条（每条单独批准）。长资料请放进仓库或文件，消息里只写位置。"+
			"不要原样重试，也不要自行删掉用户要求保留的内容。", n, added, maxCardRunes, max(0, shortTarget(n, n16)-o.added)))
	}
	return &wire.ApprovalMessagePreview{Channel: previewChannel, Operation: o.op, TargetName: o.target,
		TargetID: wire.ApprovalMessageTargetID(o.id), Subject: o.subject, BodyFormat: "plain", Body: o.body}, nil
}

// addedRunes is how many characters of sent the assistant did not write.
func addedRunes(sent, written string) int {
	return max(0, utf8.RuneCountInString(strings.TrimSpace(sent))-utf8.RuneCountInString(strings.TrimSpace(written)))
}

// shortTarget is how many characters fit: fewer than maxCardRunes when many of them (emoji) count twice in
// protocol.MaxText.
func shortTarget(runes, units int) int {
	fit := maxCardRunes
	if units > runes {
		fit = min(fit, protocol.MaxText*runes/units)
	}
	return fit / 100 * 100
}

// ownerOnlyNote is the one entry of every card's attachment list, unless Ensemble issued an auto-confirm credential
// for the call. A whole preview has a side effect in Persona: under its "full autonomy" the hub answers such a card by
// itself (server/internal/assistant/autonomy), where a card without one went to the owner. A preview that lists an
// attachment makes the hub ask the owner every time (extmgr callConnector: OwnerOnly, Private), which is what
// confirm_always promises. The list is shown on the card, so the entry says what is true. Drop it once Persona keeps
// confirm_always actions from its autonomous answers. With a credential the owner's own account level and the hub's
// connector_auto_confirm policy decide, as before.
const ownerOnlyNote = "没有文件；这一项每次都要你本人批准"

// finishCard gives a described write its preview and refuses one that cannot be shown whole.
func finishCard(name string, res wire.ConnectorDescribeResult, err error) (wire.ConnectorDescribeResult, error) {
	if err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	if res.Preview == nil {
		act := strings.TrimSpace(res.Action.Name)
		body := operationHead + "\n将要做：" + act
		if s := strings.TrimSpace(res.Summary); s != "" {
			body += "\n\n" + s
		}
		res.Preview = &wire.ApprovalMessagePreview{Channel: previewChannel, Operation: previewOpOperation,
			Subject: "操作：" + act, BodyFormat: "plain", Body: body}
	}
	if res.AutoConfirm == nil {
		res.Preview.Attachments = []string{ownerOnlyNote}
	}
	n := max(utf8.RuneCountInString(res.Preview.Body), utf8.RuneCountInString(res.Summary))
	if n > maxCardRunes {
		how := "请减少一次处理的数量，分几次做。"
		switch name {
		case toolActionResolve, toolActionApproveSafe:
			how = "这张页内卡片的内容太长，请用户直接在该服务的网页上看完整内容后处理；要拒绝可以用 club_agent_action_resolve 的 decision=deny。"
		case toolGHResolve:
			how = "请让来源 Agent 把提案拆短后重新提交；这一份可以先用 decision=deny 拒绝。"
		}
		return wire.ConnectorDescribeResult{}, protocol.Invalid(fmt.Sprintf(
			"这项操作的说明共 %d 字，超过手机批准卡能完整显示的 %d 字，所以没有弹出批准卡，也没有执行任何操作。%s不要原样重试。", n, maxCardRunes, how))
	}
	return res, nil
}

// maxExcerptRunes is how much of a long text the card for refusing it quotes.
const maxExcerptRunes = 1500

// excerpt is the start of a text the owner is refusing, saying so when it is not all of it. It is only for a no:
// nothing in the text is carried out then. A yes always shows the whole text.
func excerpt(s string) string {
	r := []rune(s)
	if len(r) <= maxExcerptRunes {
		return s
	}
	return fmt.Sprintf("%s\n（以上是节选：全文 %d 字，这里只显示前 %d 字。这次是拒绝，不会执行其中任何内容。）", string(r[:maxExcerptRunes]), len(r), maxExcerptRunes)
}

// effectiveModel is the model a send or start on the account will ask for, "" when none is chosen.
func effectiveModel(ctx context.Context, space *core.Space, accountID, providerID, explicit string) string {
	if !space.SupportsModels(providerID) {
		return ""
	}
	if explicit != "" {
		return explicit
	}
	return space.AccountDefaultModel(ctx, accountID)
}

// targetWords names the account, the session ("" for a new one) and the model on the card.
func targetWords(acct protocol.Account, providerID, session, model, current string, supportsModels bool) string {
	s := accountNameWithEmail(acct)
	if s == "" {
		s = providerName("zh", providerID)
	}
	if acct.Email != "" && !strings.Contains(strings.ToLower(s), strings.ToLower(acct.Email)) {
		s += "（" + acct.Email + "）"
	}
	if session != "" {
		s += " · 会话「" + session + "」"
	}
	switch {
	case model != "":
		s += " · 模型：" + model
	case supportsModels && current != "":
		s += " · 模型：不切换（上次用的是 " + current + "）"
	case supportsModels:
		s += " · 模型：不切换，用对方当前的"
	}
	return s
}

// sessionTarget is targetWords for a message to an existing session.
func sessionTarget(ctx context.Context, space *core.Space, sess protocol.Session, model string) string {
	acct, _ := space.Account(ctx, sess.AccountID)
	return targetWords(acct, sess.Provider, sess.Title, model, sess.Model, space.SupportsModels(sess.Provider))
}

// joinSubject joins what a card's subject has to say.
func joinSubject(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "；")
}

// shownCards remembers what the card of every write that sends a text showed, so that after the yes the same text goes
// to the same model. Both can change in between: a Drive binding, the account's default model. No record, no send.
// Persona describes a write before every way it lets one through (the phone card, guarded auto-confirm, a connector_gate
// rule), so a missing record means the card is from before this process started, or too old. It lives in memory only,
// on purpose: nothing vouches for a card of an earlier run.
type shownCards struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]*shownCard
}

type shownCard struct {
	digests []([sha256.Size]byte) // one for each card not answered yet
	tag     string                // the verify request's tag, the same on every card of these arguments
	stale   bool                  // a yes came for a card that no longer matched
	at      time.Time
}

// shownCardTTL outlives Persona's card (15 minutes).
const shownCardTTL = 30 * time.Minute

// shownKey identifies a call: its tool and arguments, whatever the order of their fields.
func shownKey(tool string, args json.RawMessage) [sha256.Size]byte {
	canon := []byte(args)
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) == nil {
		if b, err := json.Marshal(v); err == nil {
			canon = b
		}
	}
	return sha256.Sum256(append([]byte(tool+"\x00"), canon...))
}

func shownDigest(text, model string) [sha256.Size]byte {
	return sha256.Sum256([]byte(model + "\x00" + strings.TrimSpace(text)))
}

// live is the key's entry, dropping it when it is too old. Called with mu held.
func (s *shownCards) live(key [sha256.Size]byte, now time.Time) *shownCard {
	c := s.m[key]
	if c != nil && now.Sub(c.at) > shownCardTTL {
		delete(s.m, key)
		return nil
	}
	return c
}

// tagFor is the verify tag a card of these arguments shows: the one already on an unanswered card, else fresh.
func (s *shownCards) tagFor(key [sha256.Size]byte, now time.Time, fresh func() string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.live(key, now); c != nil && !c.stale && c.tag != "" {
		return c.tag
	}
	return fresh()
}

func (s *shownCards) show(key, digest [sha256.Size]byte, tag string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[[sha256.Size]byte]*shownCard{}
	}
	for k := range s.m {
		s.live(k, now)
	}
	c := s.m[key]
	if c == nil || c.stale {
		c = &shownCard{}
		s.m[key] = c
	}
	c.digests, c.tag, c.at = append(c.digests, digest), tag, now
}

// showAgain ends every refusal of take. Persona cannot tell a refusal before the send from a failure during it, and wraps
// both in "the execution outcome is uncertain"; the words say which this is.
const showAgain = "这是确定的：在发出之前就拦下了，外层若说“结果不确定”，以这句为准。请重新发起一次，让用户看新的批准卡。"

// take checks that what is about to be sent is what every unanswered card of these arguments showed (which of them
// the yes was for is not known), uses one of them up and returns its verify tag. Callers answer a repeated request
// first (writtenOnce): its card is used up although it was sent.
func (s *shownCards) take(key, digest [sha256.Size]byte, now time.Time) (tag string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.live(key, now)
	if c == nil {
		return "", protocol.Conflict("找不到用户批准时看到的那张卡（扩展重启过，或批准时离出卡已超过 30 分钟），没有发送。" + showAgain)
	}
	same := !c.stale
	for _, d := range c.digests {
		same = same && d == digest
	}
	if !same {
		c.stale = true
		return "", protocol.Conflict("用户在手机上看到的内容和现在要发的不一样了（附带的 Drive 说明或账号的默认模型刚刚变过），没有发送。" + showAgain)
	}
	if c.digests = c.digests[1:]; len(c.digests) == 0 || c.tag != "" {
		delete(s.m, key) // a verify tag names one launch
	}
	return c.tag, nil
}

// promptCaps is how much of a page card's own words the page readers keep (provider/browser), in UTF-16 units.
var promptCaps = map[string]int{"gemini_tasks": 1000, "muse": 1000, "chatgpt_codex": 2000,
	"claude_code": 500, "claude_work": 500}

// promptCut says the card's words reached that cap, so there may be more on the page. Commands are never cut.
func promptCut(providerID string, snap *core.PendingActionSnapshot) bool {
	most := promptCaps[providerID]
	return most > 0 && snap.Source == "" && len(utf16.Encode([]rune(snap.Prompt))) >= most
}

// checkPromptWhole refuses a yes to a page card whose only content is words that were cut.
func checkPromptWhole(providerID string, snap *core.PendingActionSnapshot, decision string) error {
	if decision != provider.ActionDecisionAllow || snap.Command != "" || !promptCut(providerID, snap) {
		return nil
	}
	return protocol.Invalid("这张页内卡片的说明太长，没能读全，不能让用户在手机上照着不完整的内容批准，所以没有弹出批准卡。请用户直接在该服务的网页上看完整内容后处理；要拒绝可以用 decision=deny。")
}
