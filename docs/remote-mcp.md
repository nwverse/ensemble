# Remote MCP connectors (GitHub remote MCP first)

A cloud agent that has GitHub's official remote MCP server (`https://api.githubcopilot.com/mcp/`) connected in its
own settings reads and writes the owner's repositories live, with no code packed and carried to it (compare the
[Drive bridge](drive-bridge.md)). Ensemble does not connect anything itself: the owner adds the connector and signs
in to GitHub (OAuth) on the agent's own settings page, in their own browser. Ensemble tells which agents can take
one, reads (read-only) whether it is connected, opens the settings page for the owner, and hands work to the agent
with the repositories to use and a line that makes it wake the connector before starting.

**Ensemble never asks for, reads, stores or prints a token, a password, an OAuth code or a client secret.** A server
URL with a user name, a password or a credential-like query parameter is refused. Agents whose only way to reach a
remote MCP server is a token in a request header that Ensemble would have to hold (the Groq API, the xAI API) are
unsupported for that reason.

## Provider × Remote MCP matrix (researched 2026-12-03)

| Provider | ID | Level | Where | OAuth to GitHub's remote MCP | Ensemble probe | Notes / limits |
| --- | --- | --- | --- | --- | --- | --- |
| Claude (Claude Duet) | `claude_duet` | **supported** | `https://claude.ai/plugins` › Add › Add custom connector (older: `/customize/connectors`) (Team/Enterprise: Owner at `/admin-settings/connectors`) | Base URL works with a client Anthropic pre-registered with GitHub — no own app; `/readonly`, `/x/<toolset>` need your own GitHub App | Settings page read in the paired browser | Free: 1 custom connector. Per chat: `+` › Connectors toggle. Claude refreshes tokens on 401 and 5 min before expiry. |
| Gemini | `gemini_tasks` | **partial** | Settings › Connected Apps › Custom apps › Add a custom app (`https://gemini.google.com/u/<n>/apps`; some UIs: `/customize/connectors`) | GitHub has no DCR/CIMD: register your own GitHub OAuth App, paste Client ID/Secret under Advanced features › Show more | Settings page read on the account's `/u/<n>` | US, 18+, personal Google account, English, activity on, desktop web only. Usable in chats **and tasks**. |
| ChatGPT (Dots) | `dots` | **partial** | `https://chatgpt.com/plugins` › + › Add custom MCP server (workspaces: Settings › Apps › Create) | Own GitHub OAuth App (callback `https://chatgpt.com/connector_platform_oauth_redirect`); `offline_access` for refresh | Settings page read (also reports developer mode when shown) | Business/Enterprise/Edu full read+write; Pro read/fetch only; Plus/Free unlisted. Whether a Dot agent calls custom plugins is not documented. |
| Grok Bot | `grok_bot` | **partial** | Grok Bot desktop app › Connect apps › Add a custom connector › Remote HTTPS | Pre-registered client id/secret or DCR (GitHub: own OAuth App); headers can be set in Grok Bot's own UI | None (Grok Bot's protocol has no connector list): state is `unknown` | grok.com's `https://grok.com/connectors` is a separate setting. |
| Cue (Manus) | `cue` | **partial** | Manus › Connectors › Create › Add MCP by URL (or the built-in GitHub connector) | Credentials stay in Manus (OAuth / header on Manus's page) | `GET /v2/connector.list` with the account's existing Manus API key | A task's connectors are fixed when the task is created: enable it as a default connector or in the task. |
| Groq | `groq` | unsupported | — | API only takes a static `Authorization: Bearer` header per request | — | Would need Ensemble to hold a GitHub token. |
| Muse (Meta) | `muse` | unsupported | — | — | — | Only directory connectors and Muse-written custom connectors; remote MCP is only in Muse Code (CLI). |
| Muse relay | `muse2api` | unsupported | — | — | — | An OpenAI-compatible relay; no MCP. |

How a probe decides: it reads the settings page in a temporary page of the account's browser task space, so the
account's own tab, where a send may be waiting for its answer, is not navigated. A browser without temporary pages
(a single-tab or headless backend) reads in the account's own tab only when that tab is idle: no send or read running
in it, no answer being written there and not opened for the owner; the tab is closed afterwards
(`task.finish({keep: []})`) so the next read starts fresh. A tab in use is never navigated: the probe answers
`probe_reason=browser_busy` instead. Gemini's list is read at `/u/<n>/apps` and, when that page is not recognized (or
redirects there), at `/u/<n>/customize/connectors`; Claude's at `/customize/connectors`, and, when that page is not
recognized, at `/plugins` (newer accounts are sent from `/customize/connectors` to `/plugins/yours`, which counts as a
settings path and is read where it lands instead of answering `probe_reason=redirected`) and the older
`/settings/connectors`. A page off those paths, signed out, or without the page's own words is "not read". A
connector matches the server by its URL when the page shows one; otherwise by name, and for the GitHub preset only
custom (MCP) connectors count — the services' built-in GitHub apps (Claude's GitHub integration, ChatGPT's and
Gemini's GitHub apps, Manus's GitHub connector) do not give the agent GitHub MCP's tools. Connector names read off a
page are cleaned (no URLs, no token-like words, plain characters, 64 at most) and marked as page text. A GitHub variant
URL (`/readonly`, `/x/<toolset>`) is kept as asked, never widened to the read-write server.

States an account reports for a server: `connected`, `needs_oauth` (added, not signed in or lapsed), `not_configured`
(the page lists none), `disabled`, `unknown` (the page was not read or not recognized — never taken for connected),
`unsupported`.

### Probe diagnostics

Every account `club_agent_mcp_list` reports carries `probed` (a live read reached the settings page check, recognized
or not), `recognized` (the page was recognized, so its states are trusted) and, whenever the state is not from a
recognized page, `probe_reason` and, when the read reached a page, `probe_path`: the pathname it ended on, without
query string or fragment, with id- or token-like segments replaced by `:id`. Neither ever carries page text or a
credential. The `next` text then adds a diagnosis line naming the reason and what to do.

| `probe_reason` | `probed` | Meaning |
| --- | --- | --- |
| `not_requested` | false | No live read was asked for (no `account_id` / `probe`) and none is cached. |
| `no_temp_page` | false | The browser has no temporary pages and the account's tab was not used. |
| `browser_busy` | false | The account's tab is in use (a send, an answer being written, open for the owner): left alone. |
| `signed_out` | false | The service asked to sign in, or another account answered. |
| `human_check` | false | A human verification page is in the way. |
| `browser_error` | false | The browser or its driver failed before the page could be checked. |
| `timeout` | true when `probe_path` is set | The page did not finish loading in time (or the read ran out of time). |
| `redirected` | true | The page ended somewhere other than the settings paths. |
| `unrecognized_page` | true | On the settings path, but none of the page's markers showed (a new layout or language). |
| `paused` | false | The account is paused: its browser is not touched. |
| `no_credentials` | false | The account has no saved sign-in. |
| `unsupported` | false | The agent has no connectors, or its list cannot be read here. |

### Agents without native repository mounts

Only Claude Duet mounts repositories natively (Claude GitHub App, `club_agent_repos_list` / `club_agent_repo_bind`).
`club_agent_repos_list` with the `account_id` of another agent that takes a remote MCP server (Gemini, ChatGPT Dots,
Grok Bot, Cue) answers with `remote_mcp_guide` instead of a refusal: its support level, the last known remote MCP
state for GitHub's server (`unknown` with `probe_reason=not_requested` until `club_agent_mcp_list` reads it) and the
next steps: `club_agent_mcp_list`, `club_agent_mcp_connect`, then `mcp_repos` on `club_agent_start` /
`club_agent_send`. It never opens a page itself. Agents with neither (Groq, Muse) are refused as before.

### Long idle connectors

GitHub does not document session lifetime or idle behaviour for `api.githubcopilot.com/mcp/`; hosts' token refresh
differs (Claude refreshes on 401 and before expiry; ChatGPT needs `offline_access`; Gemini, Grok and Manus say
nothing). Every message Ensemble sends with `mcp_repos` therefore ends with an explicit instruction: first call a
read-only GitHub MCP tool (`get_me`, or `get_file_contents` on the target repository's README) so a connector left
idle reconnects, and if that fails stop and answer "GitHub MCP 需要重新连接" instead of guessing repository content.

## Tools

- `club_agent_mcp_list` (read): the matrix; every account's level and state. With `account_id` (or `probe: true`) it
  reads the account's connector settings page now, read-only (nothing clicked or typed). `server` picks the GitHub
  preset (default) or `{preset: "custom", name, url}`.
- `club_agent_mcp_connect` (write, in `confirm_always`, denied in unattended tracks): probes first and answers
  `connected` when it is; otherwise opens the agent's settings page in the account's own browser (browser agents) and
  answers `state=needs_oauth` with the page and the steps. It never signs in, never fills a field, never bypasses
  GitHub's sign-in, 2FA or human checks. Unsupported agents get `state=unsupported` and why.
- `club_agent_start` / `club_agent_send` take `mcp_repos` (up to 10 repositories, `owner/name` or GitHub URLs) and
  `mcp_server`. The confirmation card says the message carries remote MCP context (and warns when the last probe said
  the connector is not connected); the message ends with the connector, the repositories and the wake-up line. They are
  refused for agents without remote MCP, for a bad repository, and for repositories on a non-GitHub server.

## Ensemble's own gateway

The same connector pages take Ensemble's reverse MCP gateway (`<issuer>/mcp`, docs/mcp-gateway.md). Its 反向 MCP 网关
page can add it to Claude, Gemini and ChatGPT accounts automatically in the owner's browser: the pairing code is
minted only after the browser reaches the gateway's own `/oauth/authorize` page on the issuer's exact origin, and
nothing is typed on any other host, nor any password, 2FA code or passkey. `club_mcp_gateway_status` reports the
gateway and every account's pairing, read-only.

## Sources

- Gemini: [Connect & manage custom apps for Gemini Apps](https://support.google.com/gemini/answer/17209137);
  [Import a GitHub repository](https://support.google.com/gemini/answer/16176929);
  [GDE: custom MCP connectors with live GitHub access](https://dev.to/gde/supercharging-the-gemini-app-with-custom-mcp-connectors-skills-and-live-github-access-5ccn).
- ChatGPT: [Developer mode and MCP apps in ChatGPT](https://help.openai.com/en/articles/12584461-developer-mode-and-mcp-apps-in-chatgpt);
  [Custom MCP server guide](https://developers.openai.com/api/docs/guides/custom-mcp-server);
  [Connecting GitHub to ChatGPT](https://help.openai.com/en/articles/11145903-connecting-github-to-chatgpt);
  [community gist: GitHub MCP in ChatGPT with an own OAuth app](https://gist.github.com/jpeletier/50f7b4ce159dcf19ad27edd64520be03).
- Claude: [Custom connectors using remote MCP](https://support.claude.com/en/articles/11175166-getting-started-with-custom-connectors-using-remote-mcp);
  [Remote MCP custom connectors](https://claude.com/docs/connectors/custom/remote-mcp);
  [Use connectors](https://support.claude.com/en/articles/11176164-use-connectors-to-extend-claude-s-capabilities);
  [Lazy authentication](https://claude.com/docs/connectors/building/lazy-authentication).
- Grok: [Grok Bot MCP](https://docs.grok.com/grok-bot/mcp); [Grok Bot](https://docs.grok.com/grok-bot);
  [Grok connectors](https://docs.grok.com/grok/connectors); [xAI remote MCP tools](https://docs.grok.com/developers/tools/remote-mcp).
- Groq: [Remote MCP](https://console.groq.com/docs/tool-use/remote-mcp); [MCP connectors](https://console.groq.com/docs/tool-use/remote-mcp/connectors).
- Manus: [Connectors](https://manus.im/features/connectors); [Custom MCP servers](https://manus.im/docs/integrations/custom-mcp.md);
  [API v2 task.create](https://open.manus.ai/docs/v2/task.create); [API v2 connector.list](https://open.manus.ai/docs/v2/connector.list);
  [API v2 connectors](https://open.manus.ai/docs/v2/connectors).
- Muse: [Introducing Muse](https://about.fb.com/news/2026/09/introducing-muse-personal-ai-agent/);
  [How Muse works with Connectors](https://www.meta.com/help/artificial-intelligence/1687253048996149/);
  [Muse Code: extending](https://dev.meta.ai/docs/muse-code/extending).
- GitHub remote MCP: [remote-server.md](https://github.com/github/github-mcp-server/blob/main/docs/remote-server.md);
  [README](https://github.com/github/github-mcp-server/blob/main/README.md);
  [Set up the GitHub MCP server](https://docs.github.com/en/copilot/how-tos/provide-context/use-mcp/set-up-the-github-mcp-server);
  [#549 (no DCR)](https://github.com/github/github-mcp-server/issues/549); [#1081](https://github.com/github/github-mcp-server/issues/1081);
  [#3129](https://github.com/github/github-mcp-server/issues/3129); [#702](https://github.com/github/github-mcp-server/issues/702);
  [copilot-cli #3257 (idle connections)](https://github.com/github/copilot-cli/issues/3257).

---

# 远端 MCP 连接器（中文说明）

让云端 Agent 在它自己的设置里接上 **GitHub 官方远端 MCP**（`https://api.githubcopilot.com/mcp/`）并完成 GitHub OAuth
授权后，它就能直接实时读写你的仓库，不用再通过 Google Drive 打包同步代码。Ensemble 不替你连接：连接器由你在 Agent
自己的设置页里添加、在 GitHub 页面里授权；Ensemble 负责说明哪些 Agent 支持、只读检测连没连上、在你电脑的浏览器里打开设置页，
以及派活时附上目标仓库和「先显式调用一次 GitHub MCP 工具唤醒连接、连不上就停下」的说明。

**Ensemble 绝不索要、读取、保存或打印任何令牌、密码、OAuth code 或 Client Secret。** 带用户名、密码或令牌参数的服务器地址会被拒绝；
只能靠 Ensemble 持有令牌才能接远端 MCP 的服务（Groq API、xAI API）因此不接入。

| 提供方 | 支持程度 | 在哪里配置 | 说明 |
| --- | --- | --- | --- |
| Claude Duet（`claude_duet`） | 支持 | `claude.ai/customize/connectors` › Add custom connector | GitHub 基础地址可直接用 Anthropic 预注册的客户端授权；能只读检测 |
| Gemini（`gemini_tasks`） | 部分支持 | Settings › Connected Apps › Custom apps | 限美国、18+、个人账号、英文；GitHub 要自建 OAuth App；任务模式可用；能只读检测 |
| ChatGPT Dots（`dots`） | 部分支持 | `chatgpt.com/plugins` › Add custom MCP server | Business/Enterprise 完整读写，Pro 只读；GitHub 要自建 OAuth App；能只读检测 |
| Grok Bot（`grok_bot`） | 部分支持 | 桌面客户端 Connect apps › Add a custom connector | 无法检测状态（unknown），只引导和附上下文 |
| Cue / Manus（`cue`） | 部分支持 | Manus › Connectors › Add MCP by URL（或自带 GitHub 连接器） | 用已有 Manus API Key 只读列出已安装连接器 |
| Groq / Muse / muse2api | 不支持 | — | 见上表原因 |

工具：`club_agent_mcp_list`（只读）、`club_agent_mcp_connect`（每次手机确认，返回 `state=needs_oauth` 与步骤）、
`club_agent_start` / `club_agent_send` 的 `mcp_repos` / `mcp_server` 参数。

Claude 的连接器列表现在多在 `claude.ai/plugins`（自己的在 `/plugins/yours`）：检测会把它们当作设置页读取，不再报
`probe_reason=redirected`。

**Ensemble 自己的反向 MCP 网关**也是这样的自定义连接器（地址 `<issuer>/mcp`）。在 Ensemble 的「反向 MCP 网关」页里可以：
看网关是否在线（网关每 60 秒写一次心跳，超过 3 分钟没有就显示离线）、公网地址、版本和是否启用 GitHub 只读令牌；为账号生成
10 分钟一次性配对码（L0/L1/L2，默认 L2）或断开配对；把 `owner/name` 仓库放行给单个账号或全部账号、一键移除；以及在你电脑的
浏览器里给单个账号或全部未配对的 Claude、Gemini、ChatGPT 账号**后台自动配对**。自动配对只在浏览器到达本网关自己的
`/oauth/authorize` 页、且地址与 issuer 完全一致后才生成配对码，绝不在其他网站输入配对码，绝不输入密码、两步验证码或通行密钥，
遇到登录、人机验证、浏览器正忙或认不出的页面立即停下该账号并给出手动配对方法。只读工具 `club_mcp_gateway_status` 汇总这些状态，
不返回任何令牌或配对码。
