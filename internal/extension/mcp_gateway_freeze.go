package extension

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/mcpgw"
)

// The 反向 MCP 网关 page's 紧急冻结 section: the owner's one switch that stops every write through the gateway
// (mcpgw/freeze.go: every tool that is not read-only and PUT /upload/, whatever each account's control says; the
// read-only tools keep working), each way confirmed, with the last day's calls summed by tool and result code from
// the gateway's low-cardinality call audit. A gateway database without the freeze table (an older gateway) reads not
// frozen and the section says so instead of offering a switch that would do nothing.

const (
	actGWFreeze   = "gw_freeze"
	actGWUnfreeze = "gw_unfreeze"

	fieldGWFreezeReason = "gw_freeze_reason"

	// gwFreezeReasonRunes bounds the owner's note on a freeze.
	gwFreezeReasonRunes = 120
	// gwCallRowsMost is how many tool/result lines the section shows.
	gwCallRowsMost = 6
)

// gwFreezeOldGateway says the running gateway predates the freeze (it never recorded that it enforces it).
func gwFreezeOldGateway(view gwView) bool {
	return view.Live && view.Meta != nil && view.Freeze.Available && view.Freeze.EnforcerAt < view.Meta.StartedAt
}

// gwCallsLine is the last day's calls in one line.
func gwCallsLine(l lang, s mcpgw.CallAuditSummary) string {
	return fmt.Sprintf(l.t("共 %d 次 · 成功 %d · 冻结拦截 %d · 其他失败 %d", "%d in all · %d ok · %d frozen · %d other failures"),
		s.Total, s.OK, s.Frozen, s.Failed)
}

func (a *accounts) gwFreezeSection(l lang, c clock, view gwView) wire.Section {
	f := view.Freeze
	sec := wire.Section{Title: l.t("紧急冻结写入", "Emergency write freeze"),
		Footer: l.t("出现异常（令牌可能泄露、Agent 行为失控）时一键冻结：所有会写东西的工具（状态汇报、产物、上传票据、交接、GitHub 提议）和 /upload/ 上传一律拒绝，不论账号自己的权限；收件箱、上下文和 GitHub 只读工具照常可用。冻结存在网关数据库里，网关重启后仍然生效，直到你恢复写入。下方调用汇总只按账号、工具、结果码（GitHub 只读另记仓库名）按分钟计数，不记录参数、路径、正文或令牌，保留 30 天。",
			"For an emergency (a token may have leaked, an agent misbehaves): every tool that writes (status reports, artifacts, upload tickets, hand-offs, GitHub proposals) and every /upload/ is refused, whatever each account allows; the inbox, context and GitHub reads keep working. The freeze lives in the gateway's database and survives a restart until you resume writes. The call summary below counts calls per minute by account, tool and result (and, for GitHub reads, the repository) only: no arguments, paths, bodies or tokens, kept 30 days.")}
	if !f.Available {
		sec.Items = []wire.Component{
			{Type: "row", Key: "gw-freeze", Title: l.t("状态", "Status"), Badge: &wire.Badge{Text: l.t("不可用", "Unavailable"), Tone: wire.ToneNeutral},
				Value: l.t("未冻结", "Not frozen")},
			{Type: "text", Text: l.t("这个网关数据库还没有冻结表（旧版网关）：现在视为未冻结。升级 personal-agent-club 并重启网关后，这里就能冻结写入。",
				"This gateway database has no freeze table yet (an older gateway): writes count as not frozen. Upgrade personal-agent-club and restart the gateway to freeze writes here.")},
		}
		return sec
	}
	if f.Frozen {
		value := c.at(l, f.FrozenAt)
		if f.Reason != "" {
			value += " · " + clipRunes(f.Reason, gwFreezeReasonRunes)
		}
		sec.Items = []wire.Component{{Type: "row", Key: "gw-freeze", Title: l.t("状态", "Status"),
			Badge: &wire.Badge{Text: l.t("已冻结写入", "Writes frozen"), Tone: wire.ToneDanger}, Value: value}}
	} else {
		value := l.t("写入正常", "Writes allowed")
		if f.UnfrozenAt > 0 {
			value += " · " + l.t("上次恢复 ", "resumed ") + c.at(l, f.UnfrozenAt)
		}
		sec.Items = []wire.Component{{Type: "row", Key: "gw-freeze", Title: l.t("状态", "Status"),
			Badge: &wire.Badge{Text: l.t("未冻结", "Not frozen"), Tone: wire.TonePositive}, Value: value}}
	}
	if gwFreezeOldGateway(view) {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("正在运行的网关是旧版本，不会执行冻结：请升级 personal-agent-club 并重启网关。",
			"The running gateway is an older version that does not enforce the freeze: upgrade personal-agent-club and restart the gateway.")})
	}
	calls := view.Calls
	if calls.Available {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Key: "gw-calls", Title: l.t("最近 24 小时调用", "Calls (24 h)"), Value: gwCallsLine(l, calls)})
		for i, cc := range calls.ByTool {
			if i == gwCallRowsMost {
				break
			}
			sec.Items = append(sec.Items, wire.Component{Type: "row", Title: cc.Tool + " · " + cc.Code, Value: fmt.Sprint(cc.Count)})
		}
	}
	if f.Frozen {
		sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("恢复写入", "Resume writes"),
			Action: &wire.Action{ID: actGWUnfreeze, Confirm: l.t("恢复后，已配对的 Agent 又能写入：状态汇报、上传产物、交接和 GitHub 提议（各账号自己的权限照常生效）。继续吗？",
				"Once resumed, paired agents can write again: status reports, artifacts, hand-offs and GitHub proposals (each account's own control still applies). Continue?")}})
		return sec
	}
	sec.Items = append(sec.Items,
		wire.Component{Type: "field", Name: fieldGWFreezeReason, Label: l.t("原因（可选，只给你自己看）", "Reason (optional, for you only)"), Kind: wire.FieldKindText},
		wire.Component{Type: "button", Title: l.t("冻结所有写入", "Freeze all writes"), Role: "destructive",
			Action: &wire.Action{ID: actGWFreeze, Submit: true, Confirm: l.t("冻结后，所有外部 Agent 都不能再通过网关写入（状态汇报、产物与上传、交接、GitHub 提议都会被拒绝），只读工具照常可用；网关重启后仍保持冻结，直到你在这里恢复。继续吗？",
				"Once frozen, no external agent can write through the gateway (status reports, artifacts and uploads, hand-offs and GitHub proposals are refused); read-only tools keep working. It stays frozen across gateway restarts until you resume it here. Continue?")}})
	return sec
}

// gwFreezeAction handles the freeze's two actions; handled says whether it was one of them.
func (a *accounts) gwFreezeAction(r actionReq, view gwView, gst *mcpgw.Store) (msg, tone string, handled bool, err error) {
	l := r.l
	if r.action != actGWFreeze && r.action != actGWUnfreeze {
		return "", "", false, nil
	}
	freeze := r.action == actGWFreeze
	reason := ""
	if freeze {
		reason = clipRunes(strings.TrimSpace(r.values[fieldGWFreezeReason]), gwFreezeReasonRunes)
	}
	_, changed, err := gst.SetGatewayFreeze(r.ctx, freeze, mcpgw.FreezeByOwner, reason, r.now)
	if errors.Is(err, mcpgw.ErrFreezeUnsupported) {
		return l.t("这个网关数据库还不支持冻结（旧版网关）：升级并重启网关后再试", "This gateway database cannot freeze yet (an older gateway): upgrade and restart it, then try again"),
			wire.ToneDanger, true, nil
	}
	if err != nil {
		return "", "", true, err
	}
	switch {
	case freeze && !changed:
		return l.t("写入本来就已冻结", "Writes were already frozen"), wire.ToneNeutral, true, nil
	case !freeze && !changed:
		return l.t("写入本来就没有冻结", "Writes were not frozen"), wire.ToneNeutral, true, nil
	case freeze:
		msg = l.t("已冻结所有写入：外部 Agent 只能使用只读工具", "All writes are frozen: external agents can use the read-only tools only")
		if gwFreezeOldGateway(view) {
			msg += l.t("（正在运行的网关是旧版本，要升级并重启后才会执行）", " (the running gateway is older: it enforces this once upgraded and restarted)")
		}
		return msg, wire.ToneCaution, true, nil
	}
	return l.t("已恢复写入", "Writes resumed"), wire.TonePositive, true, nil
}
