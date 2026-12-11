package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

// Session always-allow ("一直允许") for in-page development command cards. All of it stays off until the owner
// switches on action_always_allow; then:
//   - club_agent_always_allow_grant (write action, in manifest confirm_always, never offered an auto-confirm
//     credential) and club_agent_action_resolve's optional always_allow argument grant a lease, always on the
//     owner's phone card: Persona's "always allow" on that card is this argument;
//   - club_agent_always_allow_list (read tool) shows leases;
//   - club_agent_always_allow_revoke (write action, NOT in confirm_always: taking a permission back needs no card)
//     revokes at once; so does `personal-agent-club always-allow revoke`.
//
// While a lease covers a session, club_agent_action_resolve(allow) on a card that clears core.EvaluateAlwaysAllowCard
// offers the hub a guarded-auto-confirm-v1 credential bound to the lease (Persona Hub keeps the final say through its
// connector_auto_confirm policy). actions.do re-checks the lease, the live card's fingerprint and the filter, counts
// one turn atomically, audits the lease, mode and card digest, and only then clicks.
const (
	toolAlwaysAllowGrant  = "club_agent_always_allow_grant"
	toolAlwaysAllowList   = "club_agent_always_allow_list"
	toolAlwaysAllowRevoke = "club_agent_always_allow_revoke"

	grantedViaResolve = "club_agent_action_resolve"
	grantedViaGrant   = "club_agent_always_allow_grant"
)

// alwaysAllowSpecProps are alwaysAllowSpec's JSON Schema properties (without the enclosing object).
const alwaysAllowSpecProps = `"scope":{"type":"string","enum":["session","ttl","turns","until_revoked"],"description":"session：仅当前会话（最长 24 小时）；ttl：指定时长（配合 ttl）；turns：指定次数（配合 max_turns）；until_revoked：一直有效直到手动撤销"},` +
	`"ttl":{"type":"string","description":"时长，如 30m、8h、7d（1 分钟到 30 天）"},` +
	`"max_turns":{"type":"integer","minimum":1,"maximum":1000,"description":"最多自动放行多少张卡"},` +
	`"account_wide":{"type":"boolean","description":"可选：对该账号的所有会话生效（不能用 session 作用域）"},` +
	`"note":{"type":"string","description":"可选备注（200 字内）"}`

var alwaysAllowReadTool = wire.ConnectorTool{
	Name: toolAlwaysAllowList,
	Description: "只读列出用户为个人 Agent 会话（Gemini 任务、Muse）开启的「一直允许」租约（aal_ 开头）：作用域、到期时间、已用/上限轮次、状态（active / expired / exhausted / revoked）。" +
		"可按 session_key 或 account_id 过滤，默认只列生效中的。",
	InputSchema: schema(`{"type":"object","properties":{"session_key":{"type":"string"},"account_id":{"type":"string"},"include_inactive":{"type":"boolean","description":"也列出已到期、已用完、已撤销的租约"}}}`),
}

var alwaysAllowWriteTools = []wire.ConnectorTool{
	{
		Name: toolAlwaysAllowGrant,
		Description: "请用户在手机上确认后，为一个个人 Agent 会话（或 account_wide 时为整个账号）开启「一直允许」：之后该会话里的研发类页内命令确认卡（adb、构建/测试、带管道和常规环境变量的本地只读/测试命令，以及含反引号命令的研发类 confirm_action 卡）可由 club_agent_action_resolve 免手机确认放行。" +
			"登录/OAuth/账号授权、sudo 提权、删除、git push、联网外发/上传、读凭据路径等高危卡片永远不在此列。需要用户已打开扩展设置「页内命令卡：会话一直允许」（action_always_allow）。每次都会弹手机确认卡（永不自动确认）。",
		InputSchema: schema(`{"type":"object","properties":{"session_key":{"type":"string"},"account_id":{"type":"string","description":"account_wide 时可只给账号"},` +
			alwaysAllowSpecProps + `}}`),
	},
	{
		Name:        toolAlwaysAllowRevoke,
		Description: "立即撤销「一直允许」租约（不需要手机确认）：给 lease_id 撤销那一条；给 session_key 撤销该会话自己的租约；给 account_id 撤销该账号的全部租约（含账号级）；all=true 撤销全部。撤销后这些会话的命令卡恢复逐张手机确认。",
		InputSchema: schema(`{"type":"object","properties":{"lease_id":{"type":"string"},"session_key":{"type":"string"},"account_id":{"type":"string"},"all":{"type":"boolean"},"reason":{"type":"string"}}}`),
	},
}

func init() {
	readTools.Tools = append(readTools.Tools, alwaysAllowReadTool)
	writeTools.Tools = append(writeTools.Tools, alwaysAllowWriteTools...)
}

// alwaysAllowSpec is what an always-allow grant asks for.
type alwaysAllowSpec struct {
	Scope       string `json:"scope"`
	TTL         string `json:"ttl"`
	MaxTurns    int    `json:"max_turns"`
	AccountWide bool   `json:"account_wide"`
	Note        string `json:"note"`
}

// alwaysAllowArg is club_agent_action_resolve's always_allow: an object (alwaysAllowSpec), true (the session scope),
// a scope name, or false / null (none).
type alwaysAllowArg struct{ spec *alwaysAllowSpec }

func (a *alwaysAllowArg) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch string(b) {
	case "", "null", "false":
		a.spec = nil
		return nil
	case "true":
		a.spec = &alwaysAllowSpec{}
		return nil
	}
	if b[0] == '"' {
		var scope string
		if err := json.Unmarshal(b, &scope); err != nil {
			return err
		}
		a.spec = &alwaysAllowSpec{Scope: scope}
		return nil
	}
	var s alwaysAllowSpec
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	a.spec = &s
	return nil
}

// normalized checks the spec and returns its scope and ttl.
func (s *alwaysAllowSpec) normalized() (string, int64, error) {
	return core.NormalizeAlwaysAllow(s.Scope, s.AccountWide, s.TTL, 0, s.MaxTurns)
}

// alwaysAllowScopeWords says in plain words what a grant covers and for how long.
func alwaysAllowScopeWords(scope string, ttlMs int64, maxTurns int, accountWide bool) string {
	var b strings.Builder
	if accountWide {
		b.WriteString("该账号的所有会话；")
	} else {
		b.WriteString("仅这个会话；")
	}
	switch scope {
	case store.AlwaysAllowScopeSession:
		fmt.Fprintf(&b, "当前会话期间（最长 %s）", time.Duration(ttlMs)*time.Millisecond)
	case store.AlwaysAllowScopeTTL:
		fmt.Fprintf(&b, "%s 内有效", time.Duration(ttlMs)*time.Millisecond)
	case store.AlwaysAllowScopeTurns:
		b.WriteString("按次数计")
		if ttlMs > 0 {
			fmt.Fprintf(&b, "，且 %s 内有效", time.Duration(ttlMs)*time.Millisecond)
		}
	case store.AlwaysAllowScopeUntilRevoked:
		b.WriteString("一直有效，直到手动撤销")
	}
	if maxTurns > 0 {
		fmt.Fprintf(&b, "；最多自动放行 %d 张卡", maxTurns)
	}
	return b.String()
}

const alwaysAllowBoundary = "只覆盖研发类命令卡（adb、构建/测试、带管道和常规环境变量的本地只读/测试命令，含反引号命令的研发类确认卡）；" +
	"登录/OAuth/账号授权、sudo 提权、删除、git push、联网外发/上传、读凭据路径永远要你在手机上确认。每次放行前都会实时复核卡片指纹并记审计日志；随时可一键撤销（club_agent_always_allow_revoke 或 personal-agent-club always-allow revoke）。"

// ---- grant ----

type alwaysAllowGrantArgs struct {
	SessionKey string `json:"session_key"`
	AccountID  string `json:"account_id"`
	alwaysAllowSpec
}

// alwaysAllowGrantTarget resolves what a grant would cover and checks the assistant may ask for it: the session (or
// the account) is visible at a level that lets it ask to send.
func (t *tools) alwaysAllowGrantTarget(ctx context.Context, a alwaysAllowGrantArgs, turn cardTurn) (*core.Space, protocol.Session, core.Control, string, error) {
	if !t.club.ActionPolicy().AlwaysAllow {
		return nil, protocol.Session{}, "", "", protocol.Invalid("用户没有打开扩展设置「页内命令卡：会话一直允许」（action_always_allow），不能开启一直允许；请让用户先在 Ensemble 扩展设置里打开它。")
	}
	if turn.background {
		return nil, protocol.Session{}, "", "", protocol.Invalid("后台无人值守任务不能申请「一直允许」：必须由用户在手机上确认。")
	}
	if strings.TrimSpace(a.SessionKey) != "" {
		space, sess, level, _, _, err := t.sessionWithLease(ctx, strings.TrimSpace(a.SessionKey), core.OpSend, false, toolAlwaysAllowGrant)
		if err != nil {
			return nil, protocol.Session{}, "", "", err
		}
		if a.AccountID != "" && a.AccountID != sess.AccountID {
			return nil, protocol.Session{}, "", "", protocol.Conflict("session does not belong to account").Because(protocol.ReasonAccountMismatch)
		}
		return space, sess, level, sess.AccountID, nil
	}
	if !a.AccountWide || strings.TrimSpace(a.AccountID) == "" {
		return nil, protocol.Session{}, "", "", protocol.Invalid("session_key is required (or account_id with account_wide=true)")
	}
	space, _, levels, err := t.visible(ctx)
	if err != nil {
		return nil, protocol.Session{}, "", "", err
	}
	level, ok := levels[a.AccountID]
	if !ok {
		return nil, protocol.Session{}, "", "", protocol.NotFound("没有这个账号，或用户没有把它交给助手")
	}
	if level != core.ControlConfirm && level != core.ControlFollow && level != core.ControlAuto {
		return nil, protocol.Session{}, "", "", protocol.Invalid(fmt.Sprintf("用户只允许对这个账号%s", levelWords(level)))
	}
	return space, protocol.Session{AccountID: a.AccountID}, level, a.AccountID, nil
}

func (t *tools) alwaysAllowGrantDescribe(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorDescribeResult, error) {
	turn := newCardTurn(p.Track, p.TrackKind, string(p.OriginDeviceID), string(p.ConversationID))
	var a alwaysAllowGrantArgs
	if err := args(p.Args, &a); err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	space, sess, level, acctID, err := t.alwaysAllowGrantTarget(ctx, a, turn)
	if err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	scope, ttlMs, err := a.normalized()
	if err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	acct, _ := space.Account(ctx, acctID)
	target := accountNameWithEmail(acct)
	if !a.AccountWide {
		target += "「" + sess.Title + "」"
	}
	space.RecordAudit(core.AuditEntry{AccountID: acctID, SessionKey: sess.SessionKey, Tool: toolAlwaysAllowGrant,
		Operation: core.OpManage, Level: level, Unattended: turn.unattended, Verdict: core.Confirm,
		Guard: "always_allow_grant_confirm_always", Mode: scope, Reason: "always_allow_grant_requested"})
	// Never an auto-confirm credential: a grant is the owner's to make, on the phone.
	return wire.ConnectorDescribeResult{
		Action:  wire.ConnectorAction{Name: "对 " + target + " 开启「一直允许」研发命令卡", Visible: providerName("zh", acct.Provider)},
		Summary: fmt.Sprintf("范围：%s\n%s", alwaysAllowScopeWords(scope, ttlMs, a.MaxTurns, a.AccountWide), alwaysAllowBoundary),
	}, nil
}

func (t *tools) alwaysAllowGrantDo(ctx context.Context, p wire.ConnectorDoParams, approved *autoConfirmRecord) (wire.ConnectorCallResult, error) {
	if approved != nil {
		return wire.ConnectorCallResult{}, protocol.Invalid("「一直允许」只能由用户在手机上确认开启，不接受自动审批令牌。")
	}
	turn := newCardTurn(p.Track, p.TrackKind, string(p.OriginDeviceID), string(p.ConversationID))
	var a alwaysAllowGrantArgs
	if err := args(p.Args, &a); err != nil {
		return wire.ConnectorCallResult{}, err
	}
	space, sess, _, acctID, err := t.alwaysAllowGrantTarget(ctx, a, turn)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	view, err := space.GrantAlwaysAllow(ctx, core.AlwaysAllowGrant{AccountID: acctID, SessionKey: sess.SessionKey,
		AccountWide: a.AccountWide, Scope: a.Scope, TTL: a.TTL, MaxTurns: a.MaxTurns, Note: a.Note,
		GrantedVia: grantedViaGrant, Tool: toolAlwaysAllowGrant})
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	b, _ := json.Marshal(map[string]any{"lease": view})
	return wire.ConnectorCallResult{Text: "已开启「一直允许」（" + view.LeaseID + "）。之后此范围内通过判定的研发命令卡，用 club_agent_action_resolve(decision=allow) 即可免手机确认放行；撤销用 club_agent_always_allow_revoke。\n" + string(b)}, nil
}

// ---- list ----

type alwaysAllowListArgs struct {
	SessionKey      string `json:"session_key"`
	AccountID       string `json:"account_id"`
	IncludeInactive bool   `json:"include_inactive"`
}

func (t *tools) alwaysAllowList(ctx context.Context, raw json.RawMessage) (wire.ConnectorCallResult, error) {
	var a alwaysAllowListArgs
	if err := args(raw, &a); err != nil {
		return wire.ConnectorCallResult{}, err
	}
	space, _, levels, err := t.visible(ctx)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	rows, err := space.AlwaysAllowLeases(ctx, a.AccountID, strings.TrimSpace(a.SessionKey), !a.IncludeInactive)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	out := make([]core.AlwaysAllowLeaseView, 0, len(rows))
	for _, r := range rows {
		if _, ok := levels[r.AccountID]; ok {
			out = append(out, r)
		}
	}
	b, _ := json.Marshal(map[string]any{"enabled": t.club.ActionPolicy().AlwaysAllow, "leases": out})
	text := fmt.Sprintf("共 %d 条「一直允许」租约。", len(out))
	if !t.club.ActionPolicy().AlwaysAllow {
		text += "（扩展设置 action_always_allow 未打开：这些租约目前都不起作用。）"
	}
	return wire.ConnectorCallResult{Text: text + "\n" + string(b)}, nil
}

// ---- revoke ----

type alwaysAllowRevokeArgs struct {
	LeaseID    string `json:"lease_id"`
	SessionKey string `json:"session_key"`
	AccountID  string `json:"account_id"`
	All        bool   `json:"all"`
	Reason     string `json:"reason"`
}

func (a alwaysAllowRevokeArgs) request() (core.AlwaysAllowRevoke, string, error) {
	r := core.AlwaysAllowRevoke{LeaseID: strings.TrimSpace(a.LeaseID), AccountID: strings.TrimSpace(a.AccountID),
		SessionKey: strings.TrimSpace(a.SessionKey), All: a.All, Reason: a.Reason, Tool: toolAlwaysAllowRevoke}
	switch {
	case r.LeaseID != "":
		return r, "租约 " + r.LeaseID, nil
	case r.SessionKey != "":
		return r, "会话 " + r.SessionKey + " 的租约", nil
	case r.AccountID != "":
		return r, "账号 " + r.AccountID + " 的全部租约", nil
	case r.All:
		return r, "全部「一直允许」租约", nil
	}
	return r, "", protocol.Invalid("lease_id, session_key, account_id or all=true is required")
}

func (t *tools) alwaysAllowRevokeDescribe(_ context.Context, p wire.ConnectorCallParams) (wire.ConnectorDescribeResult, error) {
	var a alwaysAllowRevokeArgs
	if err := args(p.Args, &a); err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	_, what, err := a.request()
	if err != nil {
		return wire.ConnectorDescribeResult{}, err
	}
	return wire.ConnectorDescribeResult{
		Action:  wire.ConnectorAction{Name: "撤销" + what + "（一直允许）"},
		Summary: "撤销后，这些会话的页内命令卡恢复逐张手机确认。撤销立即生效，不需要确认。",
	}, nil
}

func (t *tools) alwaysAllowRevokeDo(ctx context.Context, p wire.ConnectorDoParams) (wire.ConnectorCallResult, error) {
	var a alwaysAllowRevokeArgs
	if err := args(p.Args, &a); err != nil {
		return wire.ConnectorCallResult{}, err
	}
	r, what, err := a.request()
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	space, err := t.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	n, err := space.RevokeAlwaysAllow(ctx, r)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	b, _ := json.Marshal(map[string]any{"revoked": n})
	return wire.ConnectorCallResult{Text: fmt.Sprintf("已撤销%s：%d 条。\n%s", what, n, string(b))}, nil
}

// ---- club_agent_action_resolve ----

// actionAlwaysAllowWithheld is the lease and verdict under which a guarded-auto-confirm-v1 credential bound to an
// always-allow lease may be offered for this card, or why not ("" when it may).
func (t *tools) actionAlwaysAllowWithheld(ctx context.Context, space *core.Space, approvalProtocol string, turn cardTurn,
	sess protocol.Session, decision string, snap *core.PendingActionSnapshot) (store.AlwaysAllowLease, core.AlwaysAllowVerdict, string) {
	var none core.AlwaysAllowVerdict
	switch {
	case !t.club.ActionPolicy().AlwaysAllow:
		return store.AlwaysAllowLease{}, none, "owner_opt_in_off"
	case approvalProtocol != autoConfirmProtocolV1:
		return store.AlwaysAllowLease{}, none, "hub_protocol_not_negotiated"
	case decision != provider.ActionDecisionAllow:
		return store.AlwaysAllowLease{}, none, "only_allow_is_auto_confirmed"
	case snap == nil || snap.Source != "":
		return store.AlwaysAllowLease{}, none, "not_a_page_card"
	case turn.background:
		return store.AlwaysAllowLease{}, none, "background_track"
	}
	lease, ok, err := space.ActiveAlwaysAllow(ctx, sess.AccountID, sess.SessionKey)
	if err != nil || !ok {
		return store.AlwaysAllowLease{}, none, "no_active_always_allow_lease"
	}
	v := core.EvaluateAlwaysAllowCard(snap.Kind, snap.Title, snap.Command, snap.Prompt, snap.Summary)
	if !v.Pass {
		return lease, v, "always_allow_redline:" + v.Reason
	}
	return lease, v, ""
}

// consumeActionAlwaysAllow is the last check of an always-allowed card before the click: the lease still covers the
// session and is active, the live card is the one described (fingerprint) and still clears the filter; then one turn
// is counted atomically. It audits the outcome either way (never the token).
func (t *tools) consumeActionAlwaysAllow(ctx context.Context, space *core.Space, sess protocol.Session, level core.Control,
	turn cardTurn, fp, leaseID, requestID string) (store.AlwaysAllowLease, core.AlwaysAllowVerdict, error) {
	var none core.AlwaysAllowVerdict
	deny := func(reason, digest string, err error) (store.AlwaysAllowLease, core.AlwaysAllowVerdict, error) {
		space.RecordAudit(core.AuditEntry{AccountID: sess.AccountID, SessionKey: sess.SessionKey, Tool: toolActionResolve,
			Operation: core.OpSend, Level: level, Unattended: turn.unattended, Verdict: core.Deny, LeaseID: leaseID,
			Guard: "action_always_allow_rechecked", Reason: reason, Card: digest})
		return store.AlwaysAllowLease{}, none, err
	}
	lease, ok, err := space.Store().AlwaysAllowLease(ctx, leaseID)
	if err != nil {
		return store.AlwaysAllowLease{}, none, err
	}
	if !ok || !lease.Covers(sess.AccountID, sess.SessionKey) || !lease.IsActive(t.club.Now().UnixMilli()) {
		status := "missing"
		if ok {
			status = lease.Status(t.club.Now().UnixMilli())
		}
		return deny("lease_"+status, "", protocol.Invalid("「一直允许」租约已失效（"+status+"：已撤销、到期或次数用完），未执行任何点击；请改用手机确认。"))
	}
	rctx, cancel := context.WithTimeout(ctx, actionInspectTimeout)
	snap, err := space.ReadPendingAction(rctx, sess.SessionKey)
	cancel()
	if err != nil {
		return store.AlwaysAllowLease{}, none, t.explained(ctx, sess.AccountID, err)
	}
	if snap == nil {
		return deny("no_pending_action", "", protocol.Conflict("页面上已经没有待确认的操作卡片，未执行任何点击。").Because(protocol.ReasonNoPendingAction))
	}
	if snap.Fingerprint != fp {
		return deny("fingerprint_mismatch", "", protocol.Conflict(fmt.Sprintf(
			"「一直允许」放行前复核发现待确认卡片已变化（期望指纹 %s，当前 %s），已中止点击。请重新调用 club_agent_action_inspect。",
			fp, snap.Fingerprint)).Because(protocol.ReasonFingerprintMismatch))
	}
	v := core.EvaluateAlwaysAllowCard(snap.Kind, snap.Title, snap.Command, snap.Prompt, snap.Summary)
	if !v.Pass {
		return deny("always_allow_redline:"+v.Reason, "", protocol.Conflict(fmt.Sprintf(
			"该卡片命中「一直允许」红线（%s），严禁免确认放行，未执行任何点击。请改用 club_agent_action_resolve 走手机确认卡。", v.Reason)).
			Because(protocol.ReasonUnsafeAction))
	}
	digest := core.AlwaysAllowCardDigest(snap.Kind, snap.Command, strings.Join([]string{snap.Title, snap.Prompt, snap.Summary}, "\n"))
	used, ok, err := space.ConsumeAlwaysAllow(ctx, leaseID, requestID)
	if err != nil {
		return store.AlwaysAllowLease{}, none, err
	}
	if !ok {
		return deny("lease_unavailable", digest, protocol.Invalid("「一直允许」租约已失效（已撤销、到期或次数用完），未执行任何点击；请改用手机确认。"))
	}
	space.RecordAudit(core.AuditEntry{AccountID: sess.AccountID, SessionKey: sess.SessionKey, Tool: toolActionResolve,
		Operation: core.OpSend, Level: level, Unattended: turn.unattended, Verdict: core.Allow, Bypass: true,
		LeaseID: used.LeaseID, LeaseUsed: used.UsedTurns, LeaseMax: used.MaxTurns, Guard: "action_always_allow",
		Mode: v.Mode, Card: digest, Reason: "always_allow_" + used.Scope + ":" + v.Reason})
	return used, v, nil
}

// alwaysAllowGrantFromResolve checks club_agent_action_resolve's always_allow before the phone card: the owner's
// switch is on, the call can reach the phone, and the request is well-formed. It returns the card's extra lines.
func (t *tools) alwaysAllowGrantFromResolve(spec *alwaysAllowSpec, turn cardTurn, decision string, textChoice bool) (string, error) {
	if !t.club.ActionPolicy().AlwaysAllow {
		return "", protocol.Invalid("用户没有打开扩展设置「页内命令卡：会话一直允许」（action_always_allow），always_allow 不可用；去掉 always_allow 后重试。")
	}
	if turn.background {
		return "", protocol.Invalid("后台无人值守任务不能申请「一直允许」：必须由用户在手机上确认。")
	}
	if decision != provider.ActionDecisionAllow || textChoice {
		return "", protocol.Invalid("always_allow 只能和页内命令卡的 decision=allow 一起用。")
	}
	scope, ttlMs, err := spec.normalized()
	if err != nil {
		return "", err
	}
	return "\n同时开启「一直允许」：" + alwaysAllowScopeWords(scope, ttlMs, spec.MaxTurns, spec.AccountWide) + "。\n" + alwaysAllowBoundary, nil
}

// alwaysAllowGuide is club_agent_action_inspect's line about the session's always-allow standing.
func (t *tools) alwaysAllowGuide(snap *core.PendingActionSnapshot) string {
	if !t.club.ActionPolicy().AlwaysAllow || snap == nil || snap.Source != "" || snap.Kind == provider.ActionKindChoice {
		return ""
	}
	a := snap.AlwaysAllow
	switch {
	case a == nil:
		return "此会话还没有开启「一直允许」：若用户希望本会话的研发命令卡以后不再逐张确认，可在 club_agent_action_resolve 里加 always_allow（如 {\"scope\":\"session\"}），由用户在这张手机卡上一并授权。"
	case a.Pass:
		return "此会话已开启「一直允许」（" + a.LeaseID + "），此卡通过判定（" + a.Mode + "）：先自己审查命令是否符合用户交代的任务，认可才以 decision=allow 调用 club_agent_action_resolve，Persona Hub 策略覆盖时免手机确认。"
	default:
		return "此会话虽已开启「一直允许」（" + a.LeaseID + "），但此卡命中红线（" + a.Reason + "），只能由用户在手机上确认。"
	}
}
