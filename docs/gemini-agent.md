# Gemini Agent（gemini.google.com/agent）接入设计

状态：**脚手架阶段**。只落了 `/agent` 的地址路由和「待实测事实」占位，页面脚本要等真实登录态页面的观察结果（通过用户的 Ego 浏览器）补齐后再写。代码见 `internal/provider/browser/gemini_agent.go`。

## 1. 现有浏览器接入架构（2026-12，main @ 5abf970）

| 层 | 位置 | 作用 |
|---|---|---|
| 提供方注册 | `internal/provider/registry.go`（`Builtin`）、`internal/providers/providers.go` | 内置提供方 ID 列表；`LocalEgo` / `OrcaBrowser` 打开时，把浏览器类提供方（muse、claude_duet、gemini_tasks、aistudio、dots、chatgpt_*、claude_*）挂到 `LocalEgoDriver` / Orca 浏览器 / `MultiDriver` 上 |
| 站点描述 | `internal/provider/browser/browser.go`（`Site`、`SiteGeminiTasks`） | 每个网页 Agent 一个 `Site`：入口 URL、隔离槽位（`pac-gemini`）、输入框/发送/消息选择器、登出域名，以及可选的 `siteImpl` 自定义脚本 |
| 通用适配器 | `internal/provider/browser/*.go`（`Adapter`） | 凭据解析（机器 ID、后端、Google 账号 email、`/u/<n>`）、标签页租约与浏览器闸门、在页面里跑脚本、错误码映射 |
| Gemini 实现 | `gemini.go`、`gemini_task.go`、`gemini_computer.go`、`gemini_accounts.go`、`gemini_models.go` | 主聊天 / 侧聊 / 任务的列表、读取（页面自身 RPC：MaZiqc 列任务、hNvQHb 读轮次）、发送、新开任务（`/app` 输入框的「任务」开关 data-value="40"）、远程计算机状态（W8adn）与 WebShell、多账号路由与 localStorage 按账号隔离、模型选择 |
| HTTP 类 Web 提供方 | `internal/provider/web` | 非浏览器的网页接口提供方，与本功能无关 |
| 扩展 / 工具层 | `internal/extension`（`tools.go`、`terminal.go`、`quota.go`、`problems.go`） | `club_agents_list` / `club_agent_start` / `send` / `read` 等工具、TASK_MODE_UNAVAILABLE 等错误的转告文案、额度（`/usage`）、远程终端页（直达 `/gemini-spark`） |
| 名称与头像 | `internal/names` | 提供方显示名、图标 |

配对：浏览器提供方的凭据是「机器 + 浏览器后端 + Google 账号」；Gemini 在隔离探测槽位 `pac-gemini-probe` 里枚举 `/u/0…/u/7` 已登录账号，不打扰正在用的标签页。

## 2. 是否已有 /agent 的支持

- main 全仓搜索 `gemini.google.com/agent`、`gemini_agent`、`GeminiAgent`：无（仅 `/gemini-spark` 设置页的根元素名 `gemini-agent-settings`，属于现有任务模式）。
- 远端全部 128 个 PR 头引用（`refs/pull/*/head`）中未合入 main 的，逐个比对与 main 的差异：无任何相关改动。

## 3. 独立提供方还是复用 gemini_tasks

| | 独立提供方 `gemini_agent` | 复用 `gemini_tasks`（推荐） |
|---|---|---|
| 账号与配对 | 要再配一遍同一个 Google 账号，两个提供方共用一个浏览器标签页与 `pac-gemini` 槽位会互相抢租约 | 同一账号、同一凭据、同一租约 |
| 会话 | 同一账号的任务会在两个提供方里各出现一次（MaZiqc 是账号级的） | 会话只出现一次，用 kind 区分 |
| 额度 | `/usage` 是账号级的，两边重复计 | 一份 |
| 代码 | 要复制或抽出 gemini_*.go 的多账号路由、RPC、读取逻辑 | 只加 `/agent` 的入口与（实测后）专属脚本 |
| 适合的情况 | 实测发现 /agent 是完全不同的产品：不同的会话存储、不在 MaZiqc 里、不同的额度 | /agent 是任务模式 / 远程计算机的新入口或新外壳 |

现有证据（`/gemini-spark` 的根元素叫 `gemini-agent-settings`、任务模式开关、远程计算机）都指向「/agent 与任务模式是同一能力」，所以**推荐复用 gemini_tasks**：在 `geminiSite` 内加 `/agent` 入口，新开任务时若实测确认 /agent 更稳定再改走它，读取、列表、续聊、停止继续用现有 RPC。若下表实测结果显示 `listed in MaZiqc` 为否、会话路径不在 `/app/<id>`，再改为独立提供方，届时把 `gemini_accounts.go` 的账号路由抽成公共底座。

## 4. 已落的脚手架

- `geminiAgentURLFor(prefix)`：`https://gemini.google.com[/u/<n>]/agent`。
- `geminiAgentRoute(raw)`：识别 `/agent` 地址并取出 `/u/<n>` 与其后路径；只看地址，不推断页面内容。
- `geminiAgentFacts` / `geminiAgentObserved`：页面脚本需要的全部事实，目前全空；`geminiAgentReady()` 为假时不把任何流量导向 `/agent`，gemini_tasks 继续走已验证的 `/app` 任务开关。
- 单测：地址解析（含 `/u/<n>`、伪造域名、`/agents` 等反例）、未实测前不得出现任何事实、本清单与代码事实名一致。

## 5. 需要 Ego 实测确认的清单

在用户已登录 Google 的 Ego 浏览器里打开 `https://gemini.google.com/agent`（以及 `/u/1/agent` 若有多账号），逐项记录，**附截图与观察日期**；不需要也不要提供 Cookie、token。

| 事实 | 要看什么 |
|---|---|
| `landing` | 停在 `/agent`，还是跳到 `/app`（是否自动处于「任务」模式）或别的路径；未开通/地区不支持时显示什么 |
| `conversation path` | 发出第一条消息后地址栏的形状（`/app/<id>`、`/agent/<id>` 或其他），侧边栏点开历史 agent 会话时的地址 |
| `listed in MaZiqc` | 这些会话是否出现在侧边栏的「进行中 / 需要注意 / 准备就绪」筛选里（即现有任务列表）；网络面板里列会话的 RPC 名 |
| `composer` | 输入框元素（标签名、稳定的属性，如 `aria-label`、`data-*`；不要只给样式类名） |
| `send button` | 发送按钮元素与可用/禁用的区别 |
| `stop button` | 运行中的停止按钮元素 |
| `run status` | 运行中、等待用户、已完成各自的页面指示（文字、图标、属性） |
| `approval prompt` | Agent 请求用户批准某一步（如打开网站、付款、提交表单）时的提示卡片元素与按钮 |
| `output` | 回答/产出所在的元素，是否与普通对话的 `model-response` 相同 |
| `observed at` | 观察日期（YYYY-MM-DD）与界面语言 |

另请顺带确认：/agent 与 `/gemini-spark`「使用任务模式委托工作」开关的关系（关掉后 /agent 是否不可用）、/agent 是否另有模型选择器、是否另算额度（`/usage` 页是否单列）。

收到实测结果后：把事实填进 `geminiAgentObserved`（带日期），按结果实现入口与专属脚本，并补充对应的 DOM 夹具单测（同 `gemini_dom_test.go` 的做法）。
