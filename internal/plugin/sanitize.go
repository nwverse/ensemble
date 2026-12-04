package plugin

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/pluginsdk"
)

// Bounds on what a plugin's answers may carry into the core. A plugin is a program Ensemble does not control: every
// answer is cut to these before the core stores, shows or acts on it, so that a broken or hostile plugin cannot fill
// the store, the owner's screen or a log.
const (
	maxID           = 256     // bytes: an id longer than this is dropped with what it names, never cut
	maxTitle        = 512     // runes
	maxAlias        = 256     // runes
	maxName         = 256     // runes: a block's name, a model's name
	maxSummary      = 4096    // runes
	maxShort        = 128     // runes: a block's status and kind, a quota window
	maxBlockText    = 1 << 20 // bytes of one block's text
	maxBlockInput   = 64 << 10
	maxBlocks       = 256 // per message
	maxMessages     = 2000
	maxSessions     = 5000
	maxRefEntries   = 32
	maxRefBytes     = 256 // a Ref key or value
	maxQuota        = 16
	maxModels       = 200
	maxDescription  = 1024 // runes
	maxURL          = 8 << 10
	maxAvatarData   = 256 << 10
	minCredential   = 8    // bytes: the core's bounds on a credential (core.checkCredential)
	maxCredential   = 8192 // bytes
	maxTurnErrorLen = 512  // runes
)

var avatarDataPattern = regexp.MustCompile(`^data:image/(png|jpeg|gif|webp);base64,([A-Za-z0-9+/]+={0,2})$`)

// clipBytes is s cut to at most n bytes, on a rune boundary.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clipRunes is s cut to at most n runes.
func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// safeText is a plugin's free text made fit for an error message: secret (a credential) replaced, control
// characters turned into spaces, at most n runes.
func safeText(s, secret string, n int) string {
	if secret != "" {
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return clipRunes(strings.ToValidUTF8(s, "�"), n)
}

// id is s when it can be an id, "" otherwise.
func id(s string) string {
	if len(s) > maxID {
		return ""
	}
	return s
}

// code is s when it looks like a reason code ("" otherwise): the only error text a plugin can put in front of the
// owner is a code.
func code(s string) string {
	if reasonPattern.MatchString(s) {
		return s
	}
	return ""
}

// httpsURL is s when it is an https URL with a host and no user information, "" otherwise.
func httpsURL(s string) string {
	if s == "" || len(s) > maxURL || !strings.HasPrefix(s, "https://") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return s
}

// avatarURL is s when it is an https URL, or a base64 data:image URL of a common format within maxAvatarData.
func avatarURL(s string) string {
	if u := httpsURL(s); u != "" {
		return u
	}
	if len(s) > maxAvatarData {
		return ""
	}
	m := avatarDataPattern.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	if _, err := base64.StdEncoding.DecodeString(m[2]); err != nil {
		return ""
	}
	return s
}

// reservedRefKeys are session Ref keys only the core writes: the summary and fingerprint of a page card waiting for
// the owner's confirmation (internal/core/actions.go). A plugin has no pending_actions capability, so a plugin's
// session never carries them; taken from a plugin they would forge a card the owner might confirm.
var reservedRefKeys = []string{"pending_action_summary", "pending_action_fingerprint"}

// ref is m bounded: at most maxRefEntries entries (the first by key, so the cut is stable), without empty keys,
// keys or values longer than maxRefBytes, or the core's reservedRefKeys.
func ref(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := map[string]string{}
	for _, k := range keys {
		if len(out) == maxRefEntries {
			break
		}
		v := m[k]
		if k == "" || len(k) > maxRefBytes || len(v) > maxRefBytes || slices.Contains(reservedRefKeys, k) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toWireRef(s provider.SessionRef) pluginsdk.SessionRef {
	return pluginsdk.SessionRef{ExternalID: s.ExternalID, Ref: s.Ref}
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// quota keeps the readings of a known kind with finite numbers, negative ones raised to 0.
func quota(qs []pluginsdk.Quota) []provider.QuotaReading {
	var out []provider.QuotaReading
	for _, q := range qs {
		if len(out) == maxQuota {
			break
		}
		switch q.Kind {
		case protocol.QuotaKindTokens, protocol.QuotaKindRequests, protocol.QuotaKindCredits, protocol.QuotaKindWindow:
		default:
			continue
		}
		if !finite(q.Limit) || !finite(q.Remaining) {
			continue
		}
		out = append(out, provider.QuotaReading{
			Kind:      q.Kind,
			Limit:     max(q.Limit, 0),
			Remaining: max(q.Remaining, 0),
			ResetsAt:  max(q.ResetsAt, 0),
			Window:    clipRunes(q.Window, maxShort),
			Exhausted: q.Exhausted,
		})
	}
	return out
}

// account is a verify answer, or a BAD_RESPONSE refusal when it names no usable account id.
func account(a pluginsdk.Account) (provider.RemoteAccount, error) {
	if a.ExternalAccountID == "" || id(a.ExternalAccountID) == "" {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeBadResponse}
	}
	return provider.RemoteAccount{
		ExternalAccountID: a.ExternalAccountID,
		Alias:             clipRunes(a.Alias, maxAlias),
		Quota:             quota(a.Quota),
	}, nil
}

// session is s bounded; ok is false when it has no usable id.
func session(s pluginsdk.Session) (provider.RemoteSession, bool) {
	if s.ExternalID == "" || id(s.ExternalID) == "" {
		return provider.RemoteSession{}, false
	}
	kind := s.Kind
	switch kind {
	case protocol.KindMain, protocol.KindSide, protocol.KindTask:
	default:
		kind = protocol.KindMain
	}
	return provider.RemoteSession{
		ExternalID:       s.ExternalID,
		Title:            clipRunes(s.Title, maxTitle),
		Kind:             kind,
		ParentExternalID: id(s.ParentExternalID),
		LastActivityMs:   max(s.LastActivityMs, 0),
		CanSend:          s.CanSend,
		AvatarURL:        avatarURL(s.AvatarURL),
		Ref:              ref(s.Ref),
	}, true
}

// sessions keeps the first maxSessions usable sessions, each id once.
func sessions(ss []pluginsdk.Session) []provider.RemoteSession {
	out := make([]provider.RemoteSession, 0, min(len(ss), maxSessions))
	seen := map[string]bool{}
	for _, s := range ss {
		if len(out) == maxSessions {
			break
		}
		rs, ok := session(s)
		if !ok || seen[rs.ExternalID] {
			continue
		}
		seen[rs.ExternalID] = true
		out = append(out, rs)
	}
	return out
}

// block is b bounded; a block of a type the core does not know becomes a text block of its text, and ok is false
// for one that then holds nothing.
func block(b pluginsdk.Block) (protocol.Block, bool) {
	switch b.Type {
	case "text", "tool-call", "tool-result", "status", "attachment", "error":
	default:
		if b.Text == "" {
			return protocol.Block{}, false
		}
		b = pluginsdk.TextBlock(b.Text)
	}
	out := protocol.Block{
		Type:    b.Type,
		Name:    clipRunes(b.Name, maxName),
		Status:  clipRunes(b.Status, maxShort),
		Summary: clipRunes(b.Summary, maxSummary),
		Kind:    clipRunes(b.Kind, maxShort),
		URL:     httpsURL(b.URL),
	}
	out.Text = clipBytes(b.Text, maxBlockText)
	out.Truncated = len(out.Text) < len(b.Text)
	if len(b.Input) > 0 && len(b.Input) <= maxBlockInput && string(b.Input) != "null" && json.Valid(b.Input) {
		out.Input = slices.Clone(b.Input)
	}
	return out, true
}

// message is m bounded; ok is false when it has no usable id.
func message(m pluginsdk.Message) (provider.RemoteMessage, bool) {
	if m.ExternalID == "" || id(m.ExternalID) == "" {
		return provider.RemoteMessage{}, false
	}
	role := m.Role
	switch role {
	case protocol.RoleUser, protocol.RoleAssistant, protocol.RoleTool, protocol.RoleSystem:
	default:
		role = protocol.RoleAssistant
	}
	blocks := make([]protocol.Block, 0, min(len(m.Blocks), maxBlocks))
	for _, b := range m.Blocks {
		if len(blocks) == maxBlocks {
			break
		}
		if pb, ok := block(b); ok {
			blocks = append(blocks, pb)
		}
	}
	return provider.RemoteMessage{
		ExternalID:   m.ExternalID,
		Role:         role,
		Blocks:       blocks,
		CreateTimeMs: max(m.CreateTimeMs, 0),
		Position:     m.Position,
	}, true
}

// messages keeps the usable messages, the most recent maxMessages of them (a page is oldest first).
func messages(ms []pluginsdk.Message) []provider.RemoteMessage {
	out := make([]provider.RemoteMessage, 0, min(len(ms), maxMessages))
	for _, m := range ms {
		if rm, ok := message(m); ok {
			out = append(out, rm)
		}
	}
	if len(out) > maxMessages {
		out = slices.Clone(out[len(out)-maxMessages:])
	}
	return out
}

// sendResult is a send's answer. A status other than sent or unconfirmed is read as unconfirmed: the core then
// never sends it again, the safe reading of an answer the host cannot understand.
func sendResult(r pluginsdk.SendResult) provider.SendResult {
	out := provider.SendResult{
		ExternalID: id(r.ExternalID),
		Messages:   messages(r.Messages),
		Quota:      quota(r.Quota),
		Model:      id(r.Model),
	}
	switch r.Status {
	case pluginsdk.StatusSent:
		out.Status = provider.Sent
	case pluginsdk.StatusUnconfirmed:
		out.Status = provider.Unconfirmed
		out.Error = code(r.Error)
	default:
		out.Status = provider.Unconfirmed
		out.Error = provider.CodeBadResponse
	}
	return out
}

func confirmation(c pluginsdk.Confirmation) provider.Confirmation {
	out := provider.Confirmation{Status: provider.ConfirmUnknown, Error: code(c.Error)}
	switch c.Status {
	case pluginsdk.ConfirmSent:
		out.Status = provider.ConfirmSent
	case pluginsdk.ConfirmFailed:
		out.Status = provider.ConfirmFailed
	}
	return out
}

func turnState(t pluginsdk.TurnState) provider.TurnState {
	return provider.TurnState{
		Running:        t.Running,
		Composing:      t.Composing,
		WaitingForUser: t.WaitingForUser,
		LastTurnError:  safeText(t.LastTurnError, "", maxTurnErrorLen),
	}
}

// models keeps the first maxModels models with a usable id, each id once.
func models(c pluginsdk.ModelCatalog) provider.ModelCatalog {
	out := provider.ModelCatalog{Current: id(c.Current)}
	seen := map[string]bool{}
	for _, m := range c.Models {
		if len(out.Models) == maxModels {
			break
		}
		if m.ID == "" || id(m.ID) == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out.Models = append(out.Models, provider.ModelOption{
			ID:          m.ID,
			Name:        clipRunes(m.Name, maxName),
			Description: clipRunes(m.Description, maxDescription),
			Current:     m.Current,
			Disabled:    m.Disabled,
		})
	}
	return out
}
