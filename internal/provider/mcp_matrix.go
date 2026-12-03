package provider

// The Provider × Remote MCP matrix, as researched on 2026-12-03 (docs/remote-mcp.md has every source). It is what each
// agent's service offers, not what one account set up: MCPConnectorReader reads that. A provider that is not here, or
// whose agent club cannot hand work that relies on a connector, is unsupported with the reason.
//
// GitHub's remote MCP server (https://api.githubcopilot.com/mcp/) has neither Dynamic Client Registration nor Client ID
// Metadata Documents: a host signs in to it with a client it registered with GitHub beforehand (claude.ai has one for
// the base URL) or with an OAuth App the owner registers on GitHub and pastes the client id and secret of into the
// host's advanced settings. The other way, a personal access token in a header, would put a token in club's hands, which
// club never does: every row below that needs one is unsupported for that reason.

// githubOwnOAuthApp is the steps for a host that needs the owner's own GitHub OAuth App to reach GitHub's server.
var githubOwnOAuthApp = "GitHub 官方远端 MCP 不支持自动注册客户端（DCR/CIMD）：先在 GitHub › Settings › Developer settings › OAuth Apps › New OAuth App 建一个自己的 OAuth App（回调地址填设置页「高级设置」里给出的那个），再把它的 Client ID 和 Client Secret 填进设置页的高级设置；Client Secret 只填在服务商的页面里，不要发给助手。"

var mcpMatrix = map[string]MCPSupport{
	"claude_duet": {
		Level:       MCPSupported,
		SettingsURL: "https://claude.ai/customize/connectors",
		AddSteps: []string{
			"打开 https://claude.ai/customize/connectors（Team/Enterprise 由 Owner 在 https://claude.ai/admin-settings/connectors 添加，成员再点 Connect）",
			"点 Add › Add custom connector，Name 填「{name}」，Remote MCP server URL 填 {url}，点 Continue",
			"在弹出的 GitHub 授权页登录并点 Authorize（密码、2FA、passkey 都由你自己在 GitHub 页面完成）",
			"回到连接器列表确认「{name}」显示为已连接，然后告诉助手「好了」",
		},
		OAuth:     "OAuth：GitHub 官方远端 MCP 的基础地址用 Anthropic 已在 GitHub 预注册的客户端登录，不用自建 OAuth App；/readonly、/x/<toolset> 等变体要自己的 GitHub App。回调 https://claude.ai/api/mcp/auth_callback。",
		Plans:     "Free（最多 1 个自定义连接器）、Pro、Max、Ultra、Team、Enterprise；Team/Enterprise 只有 Owner 能添加。",
		UseInChat: "连接器加在账号上；对话里在左下角「+」› Connectors 确认它的开关是打开的。组织私有仓库可能还要组织批准 OAuth 应用。",
		Idle:      "Claude 在 401 时和到期前 5 分钟会刷新令牌；云端会话长时间不活动会停止，等待连接器授权也算不活动。",
	},
	"gemini_tasks": {
		Level:       MCPPartial,
		Reason:      "Gemini 的自定义 MCP（Custom apps）只对美国、18 岁以上的个人 Google 账号开放（英文界面、需开启 Gemini Apps 活动记录，只能在电脑网页添加）；GitHub 官方远端 MCP 还要你自建 GitHub OAuth App。",
		SettingsURL: "https://gemini.google.com/apps",
		AddSteps: []string{
			"在电脑网页打开 Gemini › Settings › Connected Apps（没有就先进 Personal Intelligence 再找 Connected Apps；部分界面叫 Connectors，地址 https://gemini.google.com/customize/connectors）",
			"在 Custom apps 下点 Add a custom app，填 MCP server URL：{url}（名称写「{name}」），点 Next",
			githubOwnOAuthApp,
			"在弹出的 GitHub 页面登录并 Authorize，回到 Gemini 点 Connect，确认「{name}」出现在已连接的应用里，然后告诉助手「好了」",
		},
		OAuth:     "OAuth：服务器不支持 DCR 时在 Advanced features › Show more 填自己的 Client ID / Secret。网页端没有填令牌请求头的地方。",
		Plans:     "官方帮助页未列付费要求；限制是美国、18+、个人账号、英语、开启活动记录。Workspace 账号不支持。",
		UseInChat: "添加后在聊天和任务（Tasks）里都能用；写操作 Gemini 会先请你确认。",
		Idle:      "官方没有写令牌刷新/闲置重连行为：长时间没用后先让它显式调用一次 GitHub MCP 工具。",
	},
	"dots": {
		Level:       MCPPartial,
		Reason:      "ChatGPT 自定义 MCP（Plugins › Add custom MCP server）只有 Business / Enterprise / Edu 能完整读写，Pro 只能读（read/fetch），Plus/Free 未确认；Dot 智能体是否调用自定义插件官方未写明；GitHub 官方远端 MCP 还要你自建 GitHub OAuth App。",
		SettingsURL: "https://chatgpt.com/plugins",
		AddSteps: []string{
			"打开 https://chatgpt.com/plugins，点 + › Add custom MCP server（工作区里是 Settings › Apps › Create，需要「Create plugins with MCPs」权限）",
			"Name 填「{name}」，Server URL 填 {url}（要全部工具集可用 https://api.githubcopilot.com/mcp/x/all），Authentication 选 OAuth",
			githubOwnOAuthApp + "（ChatGPT 的回调地址是 https://chatgpt.com/connector_platform_oauth_redirect）",
			"确认风险提示后点 Create as a plugin，安装它并在 GitHub 页面登录授权，然后告诉助手「好了」",
		},
		OAuth:     "OAuth：ChatGPT 优先用你给的静态 Client ID/Secret，否则试 CIMD/DCR（GitHub 都不支持）。授权要带 offline_access 才有刷新令牌，否则过期后要重新登录。",
		Plans:     "Business、Enterprise/Edu 完整读写；Pro 只读；Plus/Go/Free 官方未列出。工作区管理员可关掉。",
		UseInChat: "在输入框里用 @ 选中这个插件；没有 readOnlyHint 的工具算写操作，ChatGPT 会先请你确认。",
		Idle:      "授权过期又没有刷新令牌时要在插件详情页重新登录；报 403 Resource not accessible by integration 时通常是授权要刷新。",
	},
	"muse": {
		Level:  MCPUnsupported,
		Reason: "Muse（Meta）只有官方目录里的 Connectors 和让 Muse 自己写的 Custom Connectors，官方文档没有按 URL 添加远端 MCP 的入口（只有 Muse Code 命令行支持 MCP）。",
	},
	"muse2api": {
		Level:  MCPUnsupported,
		Reason: "muse2api 是你自己部署的 OpenAI 兼容桥，只转发对话，没有远端 MCP 能力。",
	},
	"groq": {
		Level:  MCPUnsupported,
		Reason: "Groq API 的远端 MCP 只能在每次请求里带静态请求头（Authorization: Bearer <令牌>），没有 OAuth；这要 Ensemble 保管你的 GitHub 令牌，Ensemble 从不保管令牌，所以不接入。",
	},
	"grok_bot": {
		Level:       MCPPartial,
		Reason:      "Grok Bot 能在桌面客户端里加自定义远端 MCP（Connect apps › Add a custom connector › Remote HTTPS），但 Ensemble 用的接口读不到它的连接器列表，所以只能引导、派活时附上下文，没法检测连没连上；GitHub 官方远端 MCP 还要你自建 GitHub OAuth App。",
		SettingsURL: "https://docs.grok.com/grok-bot/mcp",
		AddSteps: []string{
			"在 Grok Bot 桌面客户端里打开 Connect apps › Add a custom connector",
			"Name 填「{name}」，Type 选 Remote HTTPS，Server URL 填 {url}",
			githubOwnOAuthApp + "（Grok Bot 也支持在自定义连接器里填请求头；令牌只填在 Grok Bot 自己的界面里，绝不要发给助手）",
			"点 Add plugin，按提示在 GitHub 页面登录授权，然后告诉助手「好了」",
		},
		OAuth:     "OAuth：预注册的 Client ID/Secret 或 DCR（GitHub 不支持 DCR，所以要自己的 OAuth App）；也支持在 Grok Bot 界面里配置静态请求头。",
		Plans:     "Grok Bot 用户；团队管理员的 MCP 策略可能禁止某些服务器。",
		UseInChat: "加好后 Bot 在对话里自己调用；grok.com 网页的 Connectors（https://grok.com/connectors）是另一套设置。",
		Idle:      "官方没有写闲置重连行为：长时间没用后先让它显式调用一次 GitHub MCP 工具。",
	},
	"cue": {
		Level:       MCPPartial,
		Reason:      "Manus 的自定义 MCP 连接器只能在 Manus 网页里添加和登录（API 不能安装连接器）；已有任务的连接器在任务创建时就定了，派到 Cue 主任务前要确认它在这个任务或默认连接器里是开着的。",
		SettingsURL: "https://manus.im/app",
		AddSteps: []string{
			"在 Manus 网页打开 Connectors › Create › Add MCP by URL（旧界面：Settings › Integrations › Custom MCP Servers › Add Server）",
			"名称填「{name}」，Server URL 填 {url}",
			"按页面提示完成授权（GitHub 也可以直接用 Manus 自带的 GitHub 连接器：Connectors › GitHub › 登录并在 GitHub 上给 Manus Connector 勾选仓库）",
			"把它设为默认连接器或在 Cue 的任务里开启，然后告诉助手「好了」",
		},
		OAuth:     "Manus 官方文档写的是 API Key / Bearer 令牌等凭据填在 Manus 自己的页面里；第三方报告自定义 MCP 也会走服务器的 OAuth。凭据只留在 Manus，Ensemble 只用你已有的 Manus API Key 读已安装连接器的列表（GET /v2/connector.list）。",
		Plans:     "预置连接器所有套餐可用；自定义 MCP 的套餐要求官方未写明。",
		UseInChat: "Manus 任务按任务创建时选的连接器（或默认连接器）调用。",
		Idle:      "连接失效时到 Manus 的 Connectors 页重新连接（GitHub 连接器可在 github.com/settings/installations 卸载 Manus Connector 后重连）。",
	},
	"echo": {
		Level:  MCPUnsupported,
		Reason: "演示账号不连接任何服务。",
	},
}

// MCPSupportFor is the matrix's row for providerName, unsupported when it has none.
func MCPSupportFor(providerName string) MCPSupport {
	s, ok := mcpMatrix[providerName]
	if !ok {
		return MCPSupport{Provider: providerName, Level: MCPUnsupported, Reason: "这个 Agent 没有已知的自定义远端 MCP 连接器入口。"}
	}
	s.Provider = providerName
	s.AddSteps = append([]string(nil), s.AddSteps...)
	return s
}

// MCPMatrix is every row, in a stable order (the providers club ships).
func MCPMatrix() []MCPSupport {
	order := []string{"claude_duet", "gemini_tasks", "dots", "grok_bot", "cue", "groq", "muse", "muse2api"}
	out := make([]MCPSupport, 0, len(order))
	for _, p := range order {
		out = append(out, MCPSupportFor(p))
	}
	return out
}
