# Gemini Agent（gemini.google.com/agent）接入设计

状态：**读取已实现，发送待实测**。2026-12-20 已通过用户的 Ego 浏览器只读观察真实登录页（界面语言 en，未发送任何消息），已确认的事实写在 `internal/provider/browser/gemini_agent.go` 的 `geminiAgentObserved`。读线程、区分主动推送与回答、定位输入框已实现；发送按钮、停止按钮、运行中状态值、审批提示要**发一条测试消息后实测**，在那之前发送一律拒绝，提供方也不注册。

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

## 3. 独立提供方还是复用 gemini_tasks（据 2026-12-20 实测重新评估）

实测结果：/agent 不跳 /app，是**每个账号一条持续的单线程**（像个人助理的消息流），里面有用户发起的轮次，也有 Agent 主动推送的轮次（早报、截止提醒、问要不要加日历）。它没有 /agent/<id>，有自己的 Lexical 输入框和 vega-* DOM，跟 gemini_tasks 的「多任务列表、/app/<id>、rich-textarea、MaZiqc / hNvQHb RPC」几乎不共用页面层代码。

| | 独立单会话提供方 `gemini_agent`（现推荐） | 挂进 gemini_tasks |
|---|---|---|
| 形态匹配 | 正好是 `Site.SingleSession`：一个账号一条主会话 | 要在任务列表旁塞一个「伪会话」，和现有主聊天（main）抢 KindMain 语义 |
| 标签页 | 自己的槽位 `pac-gemini-agent`，常驻 /agent，读它不会把 gemini_tasks 正在等回答的标签页挪走 | 共用 `pac-gemini`，读 /agent 要把任务标签页导航走，和发送互相等闸门 |
| 页面层代码 | 全新（vega DOM、Lexical 输入框），与 /app 脚本互不影响 | 同样全新，只是放进同一个已经很大的实现 |
| 账号路由 | 复用 `geminiAccountTarget`、`__ensureGeminiAccount`（/u/<n>、按 email 校验与纠偏），凭据格式与 gemini_tasks 相同 | 天然复用 |
| 代价 | 同一 Google 账号要再配对一次（可在配对时复用 gemini 的账号探测，后续再做）；提供方 ID 需要登记到名称、头像、工具说明等处 | 无额外配对 |
| 主动推送 | 作为这条会话的新消息，文本块标 `kind: proactive` | 同左，但混在任务里不好区分 |

结论：**改为独立的单会话提供方 `gemini_agent`**，底层复用 gemini_tasks 的账号路由。若以后实测发现 /agent 线程也出现在 MaZiqc 任务列表里且能用 hNvQHb 读，可以把读取改走 RPC，但提供方形态不变。

## 4. 已实现（本地分支）

- `SiteGeminiAgent`：`gemini_agent`，单会话，入口 `https://gemini.google.com/agent`，槽位 `pac-gemini-agent`。**尚未登记到 `registry.Builtin`**（有单测守着），所以除测试外没有任何路径会用到它。
- 进入线程：标签页已在该账号的 /agent 就留在原地，否则导航到 `/u/<n>/agent`（未固定账号的旧凭据用 `/agent`），并校验页面登录的是目标 Google 账号；页面不在 /agent（比如被重定向）时报不可用。
- `verify`：在 /agent 上取到账号 email 且有输入框才算配对成功，账号 ID 为 `gemini_agent:<email>`。
- `listSessions`：一条主会话「Gemini Agent」，链接指向该账号的 /agent；`CanSend` 跟随「发送相关事实是否已实测」，目前为假。
- `listMessages`：读线程里最新的 N 个轮次（只读，不点开任何东西）。用户轮 → user，Agent 轮 → assistant；同一请求的用户轮与回答共用 `r_<hex>`，所以消息 ID 记为 `u:<id>` / `a:<id>`；`data-turn-origin="proactive"` 的轮次文本块标 `kind: proactive`；去掉气泡自带按钮的标签行；单轮超过 12000 字符截断并标 truncated。页面不给时间，按页面顺序给 Position。
- `send`：在发送相关事实实测前一律返回不可用，不会碰浏览器。
- 单测：地址解析与停留规则、已实测 / 未实测事实、DOM 夹具上各选择器的命中数（且在 /app 录制页上一个都不命中）、夹具 → 消息的映射、页面脚本在 node 桩页面上的行为（顺序、来源、截断、按钮标签过滤、只取最新 N 轮）、生成脚本的 node 语法检查、经 Adapter 的配对 / 列表 / 读取 / 错误码 / 拒绝发送。
- 夹具 `testdata/gemini/agent-thread.html` 是**按实测属性重建的，不是录制的**（文件头已注明）；发完测试消息后应录制真实页面替换。

## 5. 实测清单与进度

| 事实 | 状态（2026-12-20） | 内容 / 要看什么 |
|---|---|---|
| `landing` | 已确认 | 停留在 `/agent`，不跳 `/app`；侧栏 New chat 之上有独立的 Agent 入口 |
| `conversation path` | 已确认 | `/agent` 本身就是唯一线程，未见 `/agent/<id>` |
| `listed in MaZiqc` | **未确认** | 侧栏没有进行中 / 需要注意 / 准备就绪筛选，只有 Filter 按钮；需在网络面板看这条线程是否出现在 MaZiqc 里，以及读线程用的 RPC 名 |
| `composer` | 已确认 | `div[contenteditable="true"][data-test-id="prompt-input"][role="textbox"][data-lexical-editor="true"][aria-label="Ask Gemini"]`（Lexical） |
| `send button` | **待发送一条测试消息后实测** | 输入文字后出现的发送按钮及其可用 / 禁用状态；Lexical 编辑器接受哪种输入方式（键入、粘贴、`insertText`） |
| `stop button` | **待发送一条测试消息后实测** | 运行中的停止按钮 |
| `run status` | **待发送一条测试消息后实测** | `data-turn-status` 在运行中、等待用户时的取值（目前只见过 `settled`）；`vega-thinking-header`（"Agent, open activity"）与 `remy-goal-status-badge` 在运行时的变化 |
| `approval prompt` | **待发送一条测试消息后实测** | Agent 请求批准某一步时的卡片元素与按钮 |
| `output` | 已确认 | `div[data-test-id="model-response"][data-testid="vega-assistant-turn-stack"]`，带 `data-turn-id` / `data-turn-origin` / `data-turn-status`；正文链接 `a[data-test-id="inline-prose-link"]` |
| `observed at` | 已确认 | 2026-12-20，界面语言 en |

另待确认：/agent 与 `/gemini-spark`「使用任务模式委托工作」开关的关系、是否有独立模型选择器、`/usage` 是否单列 Agent 额度、轮次文本的精确容器（目前取整个轮次的可见文字并去掉按钮标签）、Agent 回复里的「Reply to message」是否会生成可续聊的子线程。

收到发送相关实测后：把对应事实填进 `geminiAgentObserved`，实现 `send`（含停止与审批），录制真实页面替换夹具，再把 `gemini_agent` 登记到 `registry.Builtin` 及名称、头像、工具说明、额度等处，并做真机验收。
