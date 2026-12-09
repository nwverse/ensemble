package extension

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/mcpgw"
)

// club_mcp_gateway_status: the reverse MCP gateway as the 反向 MCP 网关 page shows it, for the assistant. Read-only
// (not in confirm_always): it changes nothing and its answer carries no token, no hash, no pairing code and no
// secret: the gateway's public metadata, each visible account's pairing summary (tier, connection count, times) and
// its repository allowlist, and the last automated pairing's outcome per account.
const toolGatewayStatus = "club_mcp_gateway_status"

var gatewayStatusTool = wire.ConnectorTool{Name: toolGatewayStatus,
	Description: "查看 Ensemble 反向 MCP 网关的状态（只读，不改任何东西，不返回令牌、配对码或任何密钥）：网关是否在线（online / offline / stopped / not_set_up，依据网关写入的心跳）、对外连接地址 mcp_url（<issuer>/mcp）、版本、是否启用了 GitHub 只读令牌；你能看到的每个账号的配对状态（paired、权限档位 tier、连接数、首次配对和最近使用时间）、能否在浏览器里自动配对（auto_pair）、放行的 GitHub 仓库（repos）；以及最近一次自动配对的逐账号结果；配对窗口 pairing_window（open / closed，平时关闭，关着时未授权请求一律 404）和关闭时间、24 小时内关窗期间被挡掉的请求计数；Tailscale Funnel 状态 funnel.state（on / off）、Funnel 地址、前提条件是否满足及缺什么，和当前默认对外地址 public_url / mcp_url；紧急写入冻结 write_freeze（frozen / not_frozen，冻结时所有写工具和上传被拒绝，只读工具照常；supported=false 表示旧版网关库不支持）和最近 24 小时按工具与结果码汇总的调用次数 calls_24h（不含任何参数）。用户问外部 Agent 有没有连上 Ensemble、哪些仓库放行了时先调它；生成配对码、断开、放行仓库、自动配对、开启配对窗口、开关 Funnel 和冻结/恢复写入都在 Ensemble 的「反向 MCP 网关」页面里由用户自己操作。",
	InputSchema: schema(`{"type":"object","properties":{"account_id":{"type":"string","description":"只看这个账号"}}}`)}

func init() {
	readTools.Tools = append(readTools.Tools, gatewayStatusTool)
}

type gatewayStatusAccount struct {
	AccountID      string   `json:"account_id"`
	Name           string   `json:"name"`
	Provider       string   `json:"provider"`
	RemoteMCPLevel string   `json:"remote_mcp_level,omitempty"`
	CanPair        bool     `json:"can_pair"`
	AutoPair       bool     `json:"auto_pair"`
	Paired         bool     `json:"paired"`
	Tier           string   `json:"tier,omitempty"`
	Connections    int      `json:"active_connections,omitempty"`
	PairedAt       string   `json:"paired_at,omitempty"`
	LastUsedAt     string   `json:"last_used_at,omitempty"`
	Repos          []string `json:"repos"`
	// PairedAt are the gateway addresses (<issuer>/mcp) its live pairings were made at.
	PairedAtAddrs []string `json:"paired_at_addresses,omitempty"`
	// NeedsRepairForDefault: paired, but not at the default address (it keeps working where it is).
	NeedsRepairForDefault bool `json:"needs_repair_for_default,omitempty"`
}

type gatewayStatusFunnel struct {
	State     string   `json:"state"` // on or off
	Requested string   `json:"requested"`
	Progress  string   `json:"progress"` // off, pending, on or error
	URL       string   `json:"url,omitempty"`
	Port      int      `json:"port,omitempty"`
	IsDefault bool     `json:"is_default"`
	Detail    string   `json:"detail,omitempty"`
	Ready     bool     `json:"prerequisites_met"`
	Missing   []string `json:"missing,omitempty"`
	DNSName   string   `json:"tailscale_dns_name,omitempty"`
	CheckedAt string   `json:"checked_at,omitempty"`
}

type gatewayStatusFreeze struct {
	State string `json:"state"` // frozen or not_frozen
	// Supported is false for a gateway database without the freeze table (an older gateway): it reads not_frozen.
	Supported  bool   `json:"supported"`
	FrozenAt   string `json:"frozen_at,omitempty"`
	Reason     string `json:"reason,omitempty"`
	UnfrozenAt string `json:"unfrozen_at,omitempty"`
	// RunningGatewayOutdated: the gateway online now predates the freeze and does not enforce it.
	RunningGatewayOutdated bool `json:"running_gateway_outdated,omitempty"`
}

type gatewayStatusAnswer struct {
	Gateway struct {
		State            string `json:"state"`
		MCPURL           string `json:"mcp_url,omitempty"`
		Issuer           string `json:"issuer,omitempty"`
		Version          string `json:"version,omitempty"`
		HasGitHubROToken bool   `json:"has_github_ro_token"`
		StartedAt        string `json:"started_at,omitempty"`
		HeartbeatAt      string `json:"heartbeat_at,omitempty"`
		// PublicURL is the default address new pairings are given (<issuer>); Addresses every address it answers on.
		PublicURL string   `json:"public_url,omitempty"`
		Addresses []string `json:"addresses,omitempty"`
		// PairingWindow is "open" or "closed" (closed unless the owner opened it: then unauthenticated requests get 404).
		PairingWindow       string              `json:"pairing_window"`
		PairingWindowCloses string              `json:"pairing_window_closes_at,omitempty"`
		PairingWindowClosed string              `json:"pairing_window_closed_at,omitempty"`
		PairingWindowReason string              `json:"pairing_window_close_reason,omitempty"`
		PairingWindowBy     string              `json:"pairing_window_opened_by,omitempty"`
		PairingWindowFails  int                 `json:"pairing_window_failures,omitempty"`
		CloseOnPair         bool                `json:"pairing_window_close_on_pair,omitempty"`
		Funnel              gatewayStatusFunnel `json:"funnel"`
		Audit24h            *mcpgw.AuditSummary `json:"pairing_audit_24h,omitempty"`
		// WriteFreeze is the owner's emergency write freeze; Calls24h the last day's tool calls of the accounts shown,
		// summed by tool and result code (no arguments are ever recorded).
		WriteFreeze gatewayStatusFreeze     `json:"write_freeze"`
		Calls24h    *mcpgw.CallAuditSummary `json:"calls_24h,omitempty"`
	} `json:"gateway"`
	Accounts       []gatewayStatusAccount `json:"accounts"`
	HiddenAccounts []string               `json:"hidden_providers,omitempty"`
	AutoPair       *gwJob                 `json:"auto_pair_job,omitempty"`
	Note           string                 `json:"note"`
}

func rfc3339(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func (t *tools) gatewayStatus(ctx context.Context, raw json.RawMessage) (wire.ConnectorCallResult, error) {
	var a struct {
		AccountID string `json:"account_id"`
	}
	if err := args(raw, &a); err != nil {
		return wire.ConnectorCallResult{}, err
	}
	_, visible, _, hidden, err := t.accounts(ctx)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	var gw gwStore
	if t.handoffs != nil {
		gw = t.handoffs
	}
	now := t.club.Now()
	view, gst, err := readGW(ctx, t.club, gw, now)
	if err != nil {
		return wire.ConnectorCallResult{}, err
	}
	var out gatewayStatusAnswer
	switch {
	case !view.Set || view.Meta == nil:
		out.Gateway.State = "not_set_up"
	case view.Live:
		out.Gateway.State = "online"
	case view.Meta.StoppedAt != 0:
		out.Gateway.State = "stopped"
	default:
		out.Gateway.State = "offline"
	}
	if m := view.Meta; m != nil {
		out.Gateway.MCPURL, out.Gateway.Issuer, out.Gateway.Version = m.MCPURL(), m.Issuer, m.Version
		out.Gateway.HasGitHubROToken = m.HasGitHubROToken
		out.Gateway.StartedAt, out.Gateway.HeartbeatAt = rfc3339(m.StartedAt), rfc3339(m.UpdatedAt)
		out.Gateway.MCPURL, out.Gateway.PublicURL = view.mcpURL(), view.issuer()
		out.Gateway.Addresses = []string{m.Issuer}
		if view.Funnel.On() {
			out.Gateway.Addresses = append(out.Gateway.Addresses, view.Funnel.URL)
		}
	}
	w := view.Window
	out.Gateway.PairingWindow = w.State()
	if w.Open {
		out.Gateway.PairingWindowCloses, out.Gateway.PairingWindowBy = rfc3339(w.OpenUntil), w.OpenedBy
		out.Gateway.PairingWindowFails, out.Gateway.CloseOnPair = w.Failures, w.CloseOnPair
	} else if w.ClosedAt > 0 {
		out.Gateway.PairingWindowClosed, out.Gateway.PairingWindowReason = rfc3339(w.ClosedAt), w.CloseReason
	}
	f := view.Funnel
	fs := gatewayStatusFunnel{State: "off", Requested: "off", Progress: cmpOr(f.State, mcpgw.FunnelOff), Detail: f.Detail,
		Ready: f.Checks.Ready(), Missing: f.Checks.Missing, DNSName: f.Checks.DNSName, CheckedAt: rfc3339(f.Checks.CheckedAt)}
	if f.Desired {
		fs.Requested = "on"
	}
	if f.On() {
		fs.State, fs.URL, fs.Port, fs.IsDefault = "on", f.URL, f.Port, view.funnelDefault()
	}
	out.Gateway.Funnel = fs
	if view.Set {
		a := view.Audit
		out.Gateway.Audit24h = &a
	}
	ids := map[string]bool{}
	for _, acct := range visible {
		ids[acct.AccountID] = true
	}
	fz := view.Freeze
	out.Gateway.WriteFreeze = gatewayStatusFreeze{State: "not_frozen", Supported: fz.Available, UnfrozenAt: rfc3339(fz.UnfrozenAt),
		RunningGatewayOutdated: gwFreezeOldGateway(view)}
	if fz.Frozen {
		out.Gateway.WriteFreeze.State, out.Gateway.WriteFreeze.FrozenAt, out.Gateway.WriteFreeze.Reason = "frozen", rfc3339(fz.FrozenAt), fz.Reason
	}
	if gst != nil {
		// Only the accounts this answer may show (and the one asked for).
		shown := []string{}
		for _, acct := range visible {
			if a.AccountID == "" || acct.AccountID == a.AccountID {
				shown = append(shown, acct.AccountID)
			}
		}
		if s, err := gst.CallAudit(ctx, now.Add(-24*time.Hour), shown); err == nil {
			out.Gateway.Calls24h = &s
		}
	}
	out.Accounts = []gatewayStatusAccount{}
	for _, ga := range view.Accounts {
		if !ids[ga.Acct.AccountID] || (a.AccountID != "" && ga.Acct.AccountID != a.AccountID) {
			continue
		}
		s := gatewayStatusAccount{AccountID: ga.Acct.AccountID, Name: accountName(ga.Acct), Provider: ga.Acct.Provider,
			RemoteMCPLevel: string(ga.Level), CanPair: ga.Eligible, AutoPair: ga.Auto && ga.Eligible, Repos: slices.Clone(ga.Repos)}
		if s.Repos == nil {
			s.Repos = []string{}
		}
		if p := ga.Paired; p != nil {
			s.Paired, s.Tier, s.Connections = true, string(p.Tier), p.Families
			s.PairedAt, s.LastUsedAt = rfc3339(p.CreatedAt), rfc3339(p.LastUsedAt)
			s.PairedAtAddrs = slices.Clone(p.Resources)
			s.NeedsRepairForDefault = view.Meta != nil && !slices.Contains(p.Resources, view.mcpURL())
		}
		out.Accounts = append(out.Accounts, s)
	}
	out.HiddenAccounts = hidden
	if t.handoffs != nil && t.handoffs.jobs != nil {
		if j := t.handoffs.jobs.snapshot(); len(j.Rows) > 0 {
			kept := j.Rows[:0]
			for _, r := range j.Rows {
				if ids[r.AccountID] {
					kept = append(kept, r)
				}
			}
			j.Rows = kept
			out.AutoPair = &j
		}
	}
	out.Note = "Read-only. Pairing codes, disconnecting, repository grants, automatic pairing and freezing or resuming writes are done by the user on Ensemble's 反向 MCP 网关 page (each asks for confirmation); never ask the user for a pairing code or token."
	if out.Gateway.State == "not_set_up" {
		out.Note = "The reverse MCP gateway has not run yet (no metadata in mcp-gateway.db): the user starts `personal-agent-club mcp-gateway -data <extension data dir> -issuer https://...` on the computer running Persona. " + out.Note
	}
	b, _ := json.Marshal(out)
	return wire.ConnectorCallResult{Text: string(b)}, nil
}
