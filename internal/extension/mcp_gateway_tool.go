package extension

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// club_mcp_gateway_status: the reverse MCP gateway as the 反向 MCP 网关 page shows it, for the assistant. Read-only
// (not in confirm_always): it changes nothing and its answer carries no token, no hash, no pairing code and no
// secret: the gateway's public metadata, each visible account's pairing summary (tier, connection count, times) and
// its repository allowlist, and the last automated pairing's outcome per account.
const toolGatewayStatus = "club_mcp_gateway_status"

var gatewayStatusTool = wire.ConnectorTool{Name: toolGatewayStatus,
	Description: "查看 Ensemble 反向 MCP 网关的状态（只读，不改任何东西，不返回令牌、配对码或任何密钥）：网关是否在线（online / offline / stopped / not_set_up，依据网关写入的心跳）、对外连接地址 mcp_url（<issuer>/mcp）、版本、是否启用了 GitHub 只读令牌；你能看到的每个账号的配对状态（paired、权限档位 tier、连接数、首次配对和最近使用时间）、能否在浏览器里自动配对（auto_pair）、放行的 GitHub 仓库（repos）；以及最近一次自动配对的逐账号结果。用户问外部 Agent 有没有连上 Ensemble、哪些仓库放行了时先调它；生成配对码、断开、放行仓库和自动配对都在 Ensemble 的「反向 MCP 网关」页面里由用户自己操作。",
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
	view, _, err := readGW(ctx, t.club, gw, now)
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
	}
	ids := map[string]bool{}
	for _, acct := range visible {
		ids[acct.AccountID] = true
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
	out.Note = "Read-only. Pairing codes, disconnecting, repository grants and automatic pairing are done by the user on Ensemble's 反向 MCP 网关 page (each asks for confirmation); never ask the user for a pairing code or token."
	if out.Gateway.State == "not_set_up" {
		out.Note = "The reverse MCP gateway has not run yet (no metadata in mcp-gateway.db): the user starts `personal-agent-club mcp-gateway -data <extension data dir> -issuer https://...` on the computer running Persona. " + out.Note
	}
	b, _ := json.Marshal(out)
	return wire.ConnectorCallResult{Text: string(b)}, nil
}
