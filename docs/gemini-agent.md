# Gemini Agent（gemini.google.com/agent）接入设计

状态：**读取和发送已实现，已登记为正式提供方 `gemini_agent`；停止和审批不支持**。事实来自 2026-12-20 两次真实登录页观察（用户的 Ego 浏览器，界面语言 en）：一次只读；一次经用户同意发了一条测试消息「Reply with OK only」，只观察，什么都没批准。已确认的事实写在 `internal/provider/browser/gemini_agent.go` 的 `geminiAgentObserved`。停止按钮、审批提示都没观察到，所以不实现，明确报不支持。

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

- `SiteGeminiAgent`：`gemini_agent`，单会话，入口 `https://gemini.google.com/agent`，槽位 `pac-gemini-agent`，发送超时与 gemini_tasks 相同（110 秒）。已登记到 `provider.Builtin`，随其他浏览器站点注册（见第 6 节）。
- **进入线程**：标签页已经在该账号的 /agent 就留在原地，否则导航到 `/u/<n>/agent`（未固定账号的旧凭据用 `/agent`），并校验页面登录的是目标 Google 账号。页面不在 /agent（比如被重定向）时报不可用。
- **`verify`**：在 /agent 上取到账号 email 且页面有输入框才算配对成功，账号 ID 为 `gemini_agent:<email>`。
- **`listSessions`**：一条主会话「Gemini Agent」，链接指向该账号的 /agent，可发送。
- **`listMessages`**：读线程里最新的 N 个轮次，只读，不点开任何东西。
  - 用户轮 → user，Agent 轮 → assistant。消息 ID 记为 `u:<id>` / `a:<id>`，因为同一请求的用户轮和回答共用 `r_<hex>`。
  - `data-turn-origin="proactive"` 的轮次，文本块标 `kind: proactive`。
  - 去掉气泡按钮的标签行；单轮超过 12000 字符就截断并标出。
  - 有 Agent 轮处于 `pending` / `streaming` 时页面状态为 running，否则为 ready。pending 轮次还没有文字，不算消息；streaming 轮次带着已写出的部分，读到 settled 后会更新。
- **`send`**：
  1. 页面必须是目标账号的 /agent 且有输入框。有 Agent 轮正在 pending / streaming 时不发（报忙，可重试）。输入框里有用户自己没发的草稿时也不发、不动它（可重试）。
  2. 点输入框、键入文字。之后必须出现发送按钮 `button[data-test-id="send-button"][type="submit"]`，输入框里也必须正好是这段文字，否则把文字删掉，不发。
  3. 点发送按钮。不用 Enter 兜底，因为只观察到按钮能发送。
  4. 用户轮数增加且最新一轮含这段文字，才算已发送。文字还留在输入框里就删掉，算没发出（可重试）。两者都不是时，结果为「不确定是否发出」，核心不会自动重发。
  5. 已发送后，等新的 Agent 轮变成 `settled`，最多 60 秒，并受整次运行的时限约束。已 settled 的回答随发送结果一起返回（`a:<id>`）；没等到就留给下次读取。
- **停止、审批**：不实现。`SupportsPendingActions`、`SupportsStart`、`SupportsModels` 均为假。
- **单测**：
  - 地址解析与停留规则；已实测 / 未实测的事实。
  - 选择器在 4 个夹具上的命中数（且在 /app 录制页上一个都不命中）：读线程、输入后（有发送按钮）、pending、streaming。
  - 夹具 → 消息的映射；读取脚本在 node 桩页面上的行为。
  - 发送脚本在 node 模拟 /agent 页（`testdata/gemini/agent-sim.mjs`）上的 6 种场景：正常、回答未及时 settled、已有 Agent 轮在跑、有用户草稿、没出现发送按钮、点了没反应。
  - 生成脚本的 node 语法检查；经适配器的配对、列表、读取、发送结果和各错误码。
- 4 个夹具 `testdata/gemini/agent-*.html` 都是**按实测属性重建的，不是录制的**（文件头已注明），以后能录到真实页面时应替换。

## 5. 实测清单与进度

| 事实 | 状态（2026-12-20） | 内容 / 要看什么 |
|---|---|---|
| `landing` | 已确认 | 停留在 `/agent`，不跳 `/app`；侧栏 New chat 之上有独立的 Agent 入口 |
| `conversation path` | 已确认 | `/agent` 本身就是唯一线程，未见 `/agent/<id>` |
| `listed in MaZiqc` | **未确认** | 侧栏没有进行中 / 需要注意 / 准备就绪筛选，只有 Filter 按钮；需在网络面板看这条线程是否出现在 MaZiqc 里，以及读线程用的 RPC 名 |
| `composer` | 已确认 | `div[contenteditable="true"][data-test-id="prompt-input"][role="textbox"][data-lexical-editor="true"][aria-label="Ask Gemini"]`（Lexical）；点击后键盘输入可正常写入 |
| `send button` | 已确认（发送测试消息） | 输入框为空时只有上传菜单和 Dictate 两个按钮；有文字后出现 `button[data-test-id="send-button"][type="submit"][aria-label="Send message"]`，点击即发出 |
| `stop button` | **未确认** | pending / streaming 期间每 1.5 秒采样，组合区只有上传和 Dictate，没见到停止类按钮；回复太短，可能只是没采到。需用一条回复较长的消息再看 |
| `run status` | 已确认（发送测试消息） | 新 Agent 轮的 `data-turn-status`：发送后约 1.5 秒出现即为 `pending`，约 3 秒变 `streaming`，约 7.5 秒变 `settled`；用户触发的回答 `data-turn-origin="user"`，主动推送为 `proactive`；`vega-thinking-header` 全程只有 1 个，无变化 |
| `approval prompt` | **未确认** | 测试消息没触发；需一条会让 Agent 请求批准的消息（例如加日历），且只观察不批准 |
| `output` | 已确认 | `div[data-test-id="model-response"][data-testid="vega-assistant-turn-stack"]`，带 `data-turn-id` / `data-turn-origin` / `data-turn-status`；正文链接 `a[data-test-id="inline-prose-link"]` |
| `observed at` | 已确认 | 2026-12-20，界面语言 en |

另待确认：
- /agent 与 `/gemini-spark`「使用任务模式委托工作」开关的关系。
- 是否有独立的模型选择器；`/usage` 是否单列 Agent 额度。
- 轮次文本的精确容器：目前取整个轮次的可见文字并去掉按钮标签，用户轮里是否带有「You said」之类的读屏标签。
- Agent 回复上的「Reply to message」是否会生成可续聊的子线程。
- 等待用户（Agent 提问或请求批准）时 `data-turn-status` 的取值。

## 6. 登记为正式提供方（用户 2026-12-20 决定：直接登记并开 PR）

已登记：`gemini_agent` 在 `provider.Builtin` 里，并随 ego / Orca 浏览器与 Persona 扩展的其他浏览器站点一起注册。

- **用户可见**：Ensemble 的账号列表、配对流程里会出现「Gemini Agent」（图块字母 Ag，图标用 Gemini 的官方图标）。配对沿用 Gemini 的多 Google 账号探测，但同一个 Google 账号要**单独再配对一次**，账号 ID 为 `gemini_agent:<email>`。配对后这条线程（含 Agent 主动推送的早报、提醒）会同步进 Ensemble，`club_agent_send` 能往 /agent 发消息，确认策略与其他浏览器提供方相同。
- **浏览器**：每个配对的账号会在那台电脑的浏览器里**多开一个常驻标签页**（槽位 `pac-gemini-agent`），后台同步会定期读它；发一条消息最长会占用这个标签页约 110 秒。
- **改动范围**：
  - 注册：`internal/provider/registry.go`、`internal/providers/providers.go`、`internal/extension/extension.go`。
  - 配对：`internal/extension/browser_pair.go`（多 Google 账号、账号 ID 前缀）、`internal/core/space.go`（从账号 ID 取 email）。
  - 名称和头像：`internal/names/names.go`、`internal/names/avatar.go`、`internal/names/tiles/`。
  - 用户可见的文案：`internal/extension` 下的 `quota.go`、`problems.go`、`terminal.go`、`tools.go`。
  - README。
- **能力**：读、发；额度只按本地发送记录估算（/agent 没有单列的实时额度）；不能新开会话、不能选模型、不能处理审批、没有远程 MCP。
- **风险**：
  - 选择器来自两次观察，夹具是重建的，不是录制页。
  - 停止和审批不支持：Agent 请求批准时，只能由用户在网页上处理。
  - 额度是否与 Gemini 共用未知。
  - 合并后应做一次真机验收：配对、读线程、发一条消息、看主动推送是否同步进来。
