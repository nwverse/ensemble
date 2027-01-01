# Ensemble（`personal-agent-club`）

[English](README.md) | **简体中文**

**把分散在各处的个人 AI Agent 收拢成同一个统一对话中枢 —— 既可作为 Persona 原生扩展运行，也可在本地一键启动 Standalone 独立聚合服务。**

Ensemble（扩展 ID `personal-agent-club`，协议与代码命名空间为 `club`）将你在 **Gemini Tasks**、**Claude Duet**、**Grok Bot**、**ChatGPT Dots**、**Muse**、**Cue（Manus）**、**Groq** 与 **muse2api** 上的个人 Agent 账号汇聚到一处：统一的跨账号对话流、多时间窗实时额度监控、幂等去重发件箱（Outbox）、中日韩双字分词全文检索、Live Screen 远程画面恢复，以及细粒度的 5 级安全确认门禁。

![Ensemble Standalone 统一对话中枢](docs/assets/standalone-hub-zh.png)

---

## 为什么需要 Ensemble？

今天的个人 Agent 早已不只是“一问一答”的聊天框：Gemini Tasks 在云端沙箱跑测试、Claude Duet 挂载代码仓库改架构、Grok Bot 后台巡检节点、Muse 与 ChatGPT Dots 并行打磨方案，而且它们经常会在中途停下来等你拍板（`A：… / B：…`）或要求重新登录授权。当这些对话散落在五六个浏览器标签页和客户端里时，上下文与注意力会被彻底切碎。

Ensemble 用**单一 Go 静态二进制 + 同一套 `core.Club` 核心引擎**同时提供两种运行形态：

1. **作为 Persona 扩展（Personal Agent Club 插件）**：
   - 由 Persona Hub 通过标准输入/输出（stdio 扩展协议）直接拉起，向 Persona「Agents」页贡献 `pac` 对话源（`pac:<sessionKey>`），完整解锁浏览器平面与原生 API 全部个人 Agent；
   - 可选开启 **Persona 收件箱联动**（`ensemble` 连接器）：AI 新回复像邮件一样浮出，末尾给出的 `A / B / C` 选项自动变成可点按的快捷按钮，需要你拍板或重新登录时通过 P0 级推送直达手机；
   - 通过已配对电脑的 `ego lite` 浏览器（Persona `browser.run` 能力）驱动网页平面适配器（`gemini_tasks`、`gemini_agent`、`aistudio`、`claude_duet`、`claude_chat`、`claude_work`、`claude_code`、`dots`、`chatgpt_work`、`chatgpt_chat`、`chatgpt_codex`、`muse`）；
   - 向主助手暴露受 **5 级安全门禁** 与按会话 **`FollowLease` 持续跟进租约** 约束的 `club_agent_*` 工具集，并支持 `runtime.sock` 主助手桥接与接入 Persona Hub 的 [Orca 右侧栏插件](integrations/orca/README.md)。
2. **作为 Standalone 独立本地聚合服务（`personal-agent-club serve`）**：
   - **完全不依赖 Persona Hub 也能独立运行**，零 Node/前端构建依赖、零外部 CDN 请求；
   - **`serve --demo`**：一键零配置纯内存演示模式（默认监听 `http://127.0.0.1:7655`），内置 6 类个人 Agent 模拟会话、多维额度桶、中英文实时切换与交互回复（绝不触碰 `~/.personal-agent-club` 或任何真实凭据）；
   - **`serve --web --listen 127.0.0.1:7655`**：基于纯 Go SQLite（WAL）与 AES-256-GCM 加密凭据保险箱的本地持久化统一对话 Web 工作台，直连原生 API / 桌面协议适配器（`cue`、`grok_bot`、`groq`、`muse2api`）；
   - **`serve`（Unix Socket / Bearer Token TCP）**：面向飞书网关（Lark Gateway）Agent Bridge 或自定义自动化客户端的标准协议服务。

---

## 界面导览（Standalone 本地聚合工作台）

| 多个人 Agent 账号矩阵、多维额度桶与 5 级安全门禁 | 跨 Agent 新建任务与模型预选（Task 模式） |
| --- | --- |
| ![账号、额度与门禁总览](docs/assets/standalone-fleet-gates.png) | ![新建个人 Agent 任务](docs/assets/standalone-new-task.png) |

| 英文界面切换与点击 `A` 选项一键闭环回复 |
| --- |
| ![English Interactive Reply](docs/assets/standalone-hub-en.png) |

*以上全部截图均由本地 `personal-agent-club serve --demo` 实机渲染生成，仅使用合成 fixture 数据，不包含任何真实账号或凭据；界面右上角支持一键实时切换 `EN / 中文`。*

---

## 整体架构

```mermaid
flowchart TB
    subgraph Clients["统一交互入口"]
        P["Persona Hub 与 Orca 侧边栏\n（Agents 页 · 收件箱 · 手机 P0 推送 · Orca 经 Hub 接入）"]
        W["Standalone 本地 Web 工作台\n（127.0.0.1:7655 · 零外部依赖）"]
        L["Lark Gateway / 自定义客户端\n（Unix Socket · Bearer HTTP RPC + SSE）"]
    end

    subgraph Shells["轻量传输外壳（Thin Shells）"]
        SE["internal/extension\n（stdio 扩展协议外壳）"]
        SR["internal/runtime\n（runtime.sock 主助手桥接）"]
        SS["internal/serve + internal/web\n（HTTP RPC · SSE · Loopback 防重绑定/CSRF）"]
    end

    subgraph Core["共享核心引擎（internal/core.Club）"]
        C1["跨 Agent 统一会话排序与未读状态"]
        C2["client_id 幂等去重 Outbox 发件箱"]
        C3["多窗口实时额度聚合与发送前门禁"]
        C4["5 级助手指挥 + FollowLease 会话租约"]
        C5["按物理机浏览器串行门禁（10s 错峰 + 交互抢占）"]
    end

    subgraph Storage["本地加密存储"]
        DB[("纯 Go SQLite WAL\n（支持 CJK 双字分词检索）")]
        VT[("AES-256-GCM 凭据保险箱\n（只进不出 · 绑定 Space AAD）")]
    end

    subgraph Providers["个人 Agent 适配层（internal/provider）"]
        B["浏览器驱动平面（经 Persona）：Gemini Tasks · Claude Duet · ChatGPT Dots · Muse"]
        A["原生 API / 桌面协议平面：Grok Bot · Cue (Manus) · Groq · muse2api · Echo"]
    end

    P --> SE
    P --> SR
    W --> SS
    L --> SS
    SE --> Core
    SR --> Core
    SS --> Core
    Core --> DB
    Core --> VT
    Core --> B
    Core --> A
```

---

## 快速上手

### 1. 编译二进制

```sh
make build                     # 生成 bin/personal-agent-club
bin/personal-agent-club version
# personal-agent-club 0.7.19 (protocol 1)
```

### 2. 一键启动 Standalone 本地聚合服务（无需安装 Persona Hub）

**零凭据一键体验（`--demo` 模拟数据模式）：**

```sh
# 默认监听 http://127.0.0.1:7655，纯内存运行，不读写任何磁盘目录或真实凭据
bin/personal-agent-club serve --demo

# 指定自定义本地回环端口：
bin/personal-agent-club serve --demo --listen 127.0.0.1:7680
```

浏览器打开 `serve` 启动日志中打印的 `url=http://127.0.0.1:7655/?key=…` 地址（携带本次启动的一次性本地密钥，见下文）即可体验：左侧切换个人 Agent 与查看细线额度条、中间浏览跨 Agent 统一会话流与全文检索、右侧查看工具调用轨迹、点击 `A / B / C` 决策按钮直接回复、切换 `Gemini 2.5 Pro / Flash` 发起新任务，以及在「账号、额度与门禁」页管理 5 级权限和 `FollowLease`。

**本地持久化 Standalone Web 服务（`--web`）：**

```sh
# 使用 ~/.personal-agent-club（SQLite + AES-256-GCM 加密保险箱），在本地回环提供 Web 工作台
bin/personal-agent-club serve --web --listen 127.0.0.1:7655

# 如需监听非回环网卡，必须显式提供 read/write/admin 令牌文件：
bin/personal-agent-club serve --web --listen 0.0.0.0:7655 --tokens tokens.json

# 经 Tailscale Serve、cloudflared、nginx 等反向代理访问时，即使监听回环地址也必须提供 -tokens：
bin/personal-agent-club serve --web --listen 127.0.0.1:7655 --tokens tokens.json
```

配置了 `-tokens` 时，登录页可以让浏览器保持登录 30 天（「在此设备上保持登录」，默认不勾选）。此时浏览器只在 `HttpOnly`、
`SameSite=Strict` 的 Cookie 里保存一个随机密钥，不保存令牌，标签页也会丢掉令牌；服务器只在 `<data>/web-devices.json` 里保存该密钥的
哈希。点「**退出**」会在服务器上立即作废。从令牌文件里删掉某个令牌并重启 `serve`，用它登录的所有设备都会失效。

未配置 `-tokens` 时，`serve` 每次启动都会生成一个随机的**本地密钥**，并在日志中打印带密钥的 Web 工作台地址，例如
`url="http://127.0.0.1:7655/?key=3q2-…"`。打开该地址后，工作台会把密钥写入 `HttpOnly`、`SameSite=Strict` 的会话 Cookie，
并重定向去掉地址栏中的密钥。密钥从不落盘，每次重启都会更换（届时请打开新地址）；脚本可通过 `X-Ensemble-Local-Key: <key>`
请求头携带。能读到启动日志的人即可打开工作台，请妥善保管该日志。

### 3. 作为 Persona 扩展安装使用

```sh
make package                   # 打包多平台扩展包 dist/personal-agent-club-<version>.tar.gz (+ .sha256)
scripts/persona-test.sh        # 运行 Persona Hub 官方一致性校验（需本地装有 personad）
```

按照 [docs/persona-install.md](docs/persona-install.md) 将扩展安装至你的 Persona Hub。启用后在导航栏打开 **「我的 AI 助手」**（或点击概览页上的「我的 AI 助手 · 概况」卡片）即可按引导配对第一个账号。如需接入 Orca 桌面右侧栏，请参阅 [integrations/orca/README.md](integrations/orca/README.md)。

---

## 核心能力一览

- **统一对话流与中英混合全文检索**：将所有已配对个人 Agent 的主对话（`main`）、云端任务（`task`）与支线会话（`side`）统一按真实消息活跃时间（`rankTimeMs`，绝不用同步轮询时间冲刷排序）聚合呈现；内置支持 CJK 双字（bi-gram）切词的本地全文检索（`agentsrc.search`），所有外发消息经由 `client_id` 幂等去重 Outbox 投递（进程重启后飞行中消息自动转为 `unconfirmed`，绝不盲目重发双份）。
- **「等你决定」选项按钮与授权提醒**：自动识别 Agent 最新回复末尾的选项列表（`A：… / B：…` 或提问后的 `1. / 2.`，见 `internal/extension/options.go`）以及要求主人亲自点开的 OAuth / 设备码登录请求（`internal/extension/auth.go`），在收件箱与 Standalone Web 工作台直接渲染为一键回复胶囊。
- **多维度额度监控与发送前保护**：融合上游真实配额读数（Gemini `/usage`、Claude Duet `/usage` 含 `five_hour` / `seven_day` / `maple_sundial`、ChatGPT Dots `/backend-api/wham/usage`、Grok Bot `GetSandUsageStatus`、Muse 用量面板、Groq `x-ratelimit-*` 响应头及 `429 Retry-After`）与本地 5h/24h 活跃度统计。已知配额耗尽的账号在发消息前直接本地拦截（`conflict` / `QUOTA_EXHAUSTED`）并提示重置时间。
- **多账号智能命名与模型发现切换**：自动按「品牌 · 别名」生成不碰撞的清晰账号名（`names.Distinct`，邮箱自动缩写并保留完整邮箱供详情展示，主人自定义名称原样保留绝不改写）；支持模型目录探测（`club.accounts.models`）、账号默认模型以及按次/按任务指定模型（如 Gemini Tasks 的 `Gemini 2.5 Pro` / `Flash` / `Deep Research`，不可选时严格以 `MODEL_UNAVAILABLE` 失败关闭，绝不静默降级到错误模型）。
- **Live Screen 恢复、浏览器串行防风控与远程终端**：同一台电脑上的多个浏览器驱动账号通过 `browserGates` 严格串行调度（跨账号后台同步默认间隔 `10 s` 错峰，用户交互操作随时高优抢占），避免多标签并发触发 `/sorry` 或验证码风控；遇到人机验证可一键呼出 Live Screen 人工恢复，并支持两步确认的 SSH 状态探针、云端沙箱状态只读探测及 Gemini 独立 Task 会话 WebShell 执行。在支持扩展终端的 Persona 上，「远端终端」页还能在你确认后打开经 SSH / Tailscale SSH 的交互式网页终端（连接手动指定的授权目标）、直达这台电脑在 Persona 里的原生终端，并经手机批准用 `machines.exec` 执行单条命令。
- **5 级安全确认门禁与按会话 `FollowLease`**：每个账号独立配置 `off`（默认关闭）、`read`（只读）、`confirm`（逐次确认）、`follow`（持续跟进）或 `auto`（直接放行）。`follow` 模式支持绑定精确到单个 `session_key` 的 `FollowLease`（受 `max_turns` 轮次原子扣减与 `expires_at` 时长双重封顶，降级权限时同一事务自动批量撤销）；`auto` 模式需二次弹窗确认并强制开启四道运行时护栏（额度预检、`LocalUnconfirmed` 拦截、`60 s / 5 次` 单会话突发限流、无敏感信息结构化审计日志）。账号配对、凭据更换、租约签发与 GitHub 仓库授权等 `OpManage` 操作永远仅限主人本人。完整规范见 [docs/permission-model.md](docs/permission-model.md)。页内命令确认卡（如 Gemini「Run Command」）另有两个默认关闭的显式开关：`action_dev_build_whitelist`（A 档：本地离线构建/测试确定性白名单）与 `action_auto_confirm`（B 档：`club_agent_action_resolve` 接入 `guarded-auto-confirm-v1`，受 Go 侧不可绕过红线守门），以及 `action_always_allow`（C 档：会话「一直允许」——主人在手机卡上为某个会话或账号授权 `aal_` 租约，作用域可选当前会话 / 指定时长 / 指定次数 / 直到撤销；租约生效期间，adb、构建/测试、带管道和常规环境变量的本地命令以及含反引号命令的研发类确认卡可免手机确认，登录/OAuth、sudo、删除、`git push --force`、外发上传与凭据路径等硬红线永不放行，每次放行都实时复核卡片指纹并记录租约 ID、模式与卡片摘要；可用 `club_agent_always_allow_revoke` 或 `personal-agent-club always-allow revoke` 一键撤销），详见权限模型第五节。
- **插件化接入其它来源的 Agent**：一个核心 `Provider` interface 加若干命名的可选能力（`provider.As` 发现）；任何讲 stdio JSON-RPC 2.0 的程序（`pluginsdk`，协议 v1，带版本协商与能力声明）都能作为进程外插件接入，不改 Ensemble 主代码。插件仍在同一套门禁之后：调不了 Ensemble、拿不到其它账号的凭据，Linux 上以 Landlock 隔离。设计与接入指南见 [docs/plugins.md](docs/plugins.md)，最小示例见 [examples/plugins/echo-agent](examples/plugins/echo-agent)。

---

## 支持的个人 Agent 服务矩阵

| 服务名称 | Provider ID | 连接平面 | 配对 / 认证方式 | 额度数据来源 | 新建会话 / 模型切换 | 实时态 / 沙箱能力 |
| --- | --- | --- | --- | --- | --- | --- |
| **Gemini Tasks** | `gemini_tasks` | 浏览器 | 已配对电脑浏览器（支持 `/u/<n>` 多 Google 账号） | 独立临时标签读取 `/usage?hl=en` | 支持（`kind: "task"`，支持先切模型再发首句） | 实时生成态 + 独立 Task WebShell |
| **Gemini Agent** | `gemini_agent` | 浏览器 | 已配对电脑浏览器（支持 `/u/<n>` 多 Google 账号，需单独配对） | 本地估算 + 429 | 不支持（每个账号一条 `/agent` 持续会话；Agent 主动推送的轮次标为 `proactive`） | 生成态（pending / streaming / settled）；不支持停止和审批 |
| **Google AI Studio** | `aistudio` | 浏览器 | 已配对电脑浏览器（支持 `/u/<n>` 多 Google 账号；该账号须已允许 AI Studio 访问 Google Drive，否则报 `DRIVE_ACCESS_REQUIRED`） | 本地估算 + 429 | 支持（新开 Chat Prompt，`ListModels` + 页面模型选择器先切模型再发首句） | 生成态（Run / 生成中） |
| **Claude Duet** | `claude_duet` | 浏览器 | 已配对电脑浏览器 | `/api/organizations/<id>/usage`（`5h`、`7d`、`maple_sundial`） | 浏览器会话 + GitHub 仓库挂载 | 浏览器串行门禁 + Live Screen |
| **Claude 聊天** | `claude_chat` | 浏览器 | 已配对电脑浏览器（作为 Claude Duet 的同登录入口自动添加，或单独添加） | `/api/organizations/<id>/usage`（`5h`、`7d`） | 支持（claude.ai 新开对话，`model_selector` 模型目录 + 模型选择器，选不中就拒绝） | 浏览器串行门禁 + Live Screen |
| **Claude 工作（Cowork）** | `claude_work` | 浏览器 | 已配对电脑浏览器（Claude Duet 的同登录入口） | `/api/organizations/<id>/usage` | 支持（claude.ai「New task」工作模式；`/v1/code/sessions` 中带 `cowork-remote` 标签的会话） | 会话状态、平台未读（`mark_read`）、工具权限确认卡 |
| **Claude Code 网页版** | `claude_code` | 浏览器 | 已配对电脑浏览器（Claude Duet 的同登录入口） | `/api/organizations/<id>/usage` | 支持（claude.ai/code 云端会话，可选 `repo`、`branch` 与模型；读 `/v1/code/sessions` 事件流） | 会话状态、平台未读、工具权限确认卡 |
| **ChatGPT Codex** | `chatgpt_codex` | 浏览器 | 已配对电脑浏览器（ChatGPT Dots 的同登录入口，共用标签页） | `/backend-api/wham/usage` | 支持（Codex 模式云端任务，Codex `model/list` + 模型选择器；经页面的 Codex app-server WebSocket 读取） | 轮次状态、批准卡片 |
| **[Cursor Cloud](docs/cursor-cloud.md)** | `cursor_cloud` | 原生接口 | 用户 API Key | 在 Cursor 核对账单 | 任务列表、最新运行、媒体数量 | 确认后启动、追问与取消 · [夺舍计划 RFC](https://github.com/nwverse/ensemble/issues/156) |
| **Grok Bot** | `grok_bot` | 原生接口 | 设备码登录（`club.logins.grok_bot.*`）或粘贴 Token（支持自动刷新） | `GetSandUsageStatus`、`GetCurrentPeriodUsage` + 429 | 发送后 `90 s` 实时流监听 | `club.live` + 云沙箱休眠无感探测 |
| **ChatGPT Dots** | `dots` | 浏览器 | 已配对电脑浏览器 | `/backend-api/wham/usage` | 多角色 Dots 会话同步与回复 | 浏览器串行门禁 + Live Screen |
| **Muse 网页版** | `muse` | 浏览器 | 已配对电脑浏览器 | Settings › General › Usage | 主会话与侧边会话同步 | 手动配置的 SSH / Persona Link 核对 |
| **Cue（Manus）** | `cue` | 原生接口 | `x-manus-api-key`（直连 `api.manus.ai`） | 限流头 + 429 + 本地 5h/24h 发送统计 | 主任务可读写、子任务只读 | 轮询同步 |
| **Groq** | `groq` | 原生接口 | `Authorization: Bearer`（直连 `api.groq.com`） | 每次响应 `x-ratelimit-*`（RPD / TPM）+ 429 | 本地保存历史（附带最近 20 轮上下文） | 同次请求同步返回 |
| **Gemini 直连** | `gemini_native` | 服务端 | 粘贴 Google OAuth 登录凭据（客户端 + 1–8 个 refresh token，或 gemini-app2api 的 `state.json`），内存刷新；原生 gRPC over HTTP/2 直连 `robinfrontend-pa.googleapis.com` | 429 / `RESOURCE_EXHAUSTED` / 额度降级时按账号、按模型歇着；池内账号轮流用 | 临时对话、本地保存上下文；`gemini-neon` / `gemini-carbon` / `gemini-hydrogen` / `gemini-neon-search` / `nano-banana` | 同步回复；被降级的回答直接拒收 |
| **Muse 自建转接** | `muse2api` | 原生接口 | 自建 [muse2api](https://github.com/czg86389-hub/muse2api) 服务密钥 | 429（`Retry-After`）+ 本地统计 | 本地保存历史 | 同次请求返回（最长 `110 s`） |
| **演示账号** | `echo` | 纯内存 | `echo-*` 合成令牌（`-demo-echo` / `-demo`） | 合成测试数据 | 支持 `CreateSession` | 纯内存即时回显 |

*说明：浏览器驱动平面（`gemini_tasks`、`gemini_agent`、`aistudio`、`claude_duet`、`claude_chat`、`claude_work`、`claude_code`、`dots`、`chatgpt_work`、`chatgpt_chat`、`chatgpt_codex`、`muse`）需通过 Persona Hub 的远端浏览器驱动（`ego lite` / `browser.run`）运行。在无 Persona Hub 的独立 `serve` 模式下，原生 API 适配器（`cue`、`grok_bot`、`groq`、`gemini_native` 及可选 `muse2api`）通过禁止重定向的专用 HTTP 客户端直连上游（防止认证头跨域名泄露）；开启 `--demo` 时则自动注入 6 类个人 Agent 的纯内存模拟适配器以便本地预览与交互体验。*

---

## 命令行参数、数据目录与安全边界

### `serve` 参数一览

Go 标准 `flag` 解析器同时兼容单短横线（`-demo`）与双短横线（`--demo`）写法：

```sh
bin/personal-agent-club serve                                      # 默认监听 ~/.personal-agent-club/club.sock (权限 0600)
bin/personal-agent-club serve --demo                               # 纯内存零凭据启动本地 Web 工作台 http://127.0.0.1:7655
bin/personal-agent-club serve --web --listen 127.0.0.1:7655        # 本地持久化存储 + Loopback Web 工作台
bin/personal-agent-club serve --listen 127.0.0.1:7655 --tokens tokens.json
```

| 参数 | 说明 |
| --- | --- |
| `-data DIR` | 数据目录（默认 `~/.personal-agent-club`，权限 `0700`；`-demo` 模式下完全不读写磁盘） |
| `-key-file F` | 凭据加密主密钥路径（默认 `<data>/key`，64 位十六进制，权限 `0600`） |
| `-socket PATH` | Unix Socket 路径（默认 `<data>/club.sock`；传 `none` 仅监听 TCP；`-demo` 默认不创建 Socket） |
| `-listen ADDR` | TCP 监听地址（非 `-web` 模式或非回环网卡绑定时强制要求 `-tokens`） |
| `-tokens F` | JSON 令牌文件 `{"read": [...], "write": [...], "admin": [...]}`（每条至少 32 字符，内存仅存 SHA-256） |
| `-web` | 在 `/` 提供内嵌 Standalone 统一对话 Web 工作台（启用严格 CSP，无 Token 回环模式强制校验回环 `Host`、`Origin` 与 `X-Ensemble-Web: 1` 头防止 DNS 重绑定与跨站请求伪造；无 `-tokens` 时仅信任携带本次启动一次性本地密钥（启动日志中 `?key=` 地址）的直连回环连接，经 Tailscale Serve 或反向代理访问须配置 `-tokens`） |
| `-demo` | 启动零配置纯内存演示工作台并预置 6 类个人 Agent 模拟数据（自动开启 `-web`） |
| `-space NAME` | Standalone Web 工作台默认打开的 Space 名称（默认 `default`） |
| `-poll D` | 后台自动同步间隔（默认 `60s`；`0` 关闭轮询；最小 `15s`） |
| `-demo-echo` | 注册最小纯内存 `echo` 演示适配器 |

### 其他子命令

- **`runtime`**：将已开启主助手开关的账号桥接至 Persona 的 `runtime.sock`，供 Persona 直接选作主对话后端。每个账号一条连接，主人同意内容离开这台电脑后才生效；各类账号能做什么、做不到什么见 [docs/assistant-members.md](docs/assistant-members.md)（`personal-agent-club runtime -h`）。
- **`import`**：将从飞书网关导出的 Agent Bridge 数据包（格式见 [docs/import-bundle.md](docs/import-bundle.md)）原样保留 ID 导入指定 Space，并在导入后执行只读验活（`-dry-run` 不写任何文件）。
- **`accounts`**：直接以只读方式读取 SQLite 中的账号列表、会话/消息计数、助手控制等级与额度开关，不加锁、不打开凭据保险箱，可在 `serve` 运行期间安全并排调用（`personal-agent-club accounts [-json]`）。
- **`always-allow`**：只读列出、以及一键撤销页内命令卡的会话「一直允许」租约（`personal-agent-club always-allow list [-all] [-json]`、`always-allow revoke -lease aal_… | -session KEY | -account ID | -everything`）。扩展或 `serve` 运行期间也可撤销，下一张卡起立即生效；授权只能在主人的手机确认卡上完成。
- **`version`** / **`manifest`**：输出二进制与协议版本号（`personal-agent-club version`），或打印内嵌的 `persona-extension.json` 扩展清单（`personal-agent-club manifest`）。

### 数据目录结构

| 路径 | 用途 |
| --- | --- |
| `key` | 用于解封 `credentials.enc` 的 256-bit 主密钥（`0600`；备份数据目录时请与密钥分开存放） |
| `club.lock` | 进程排他锁，防止多个 `serve`、`import` 或 Persona 扩展同时写入同一目录 |
| `club.sock` | 默认 `0600` Unix 域套接字 |
| `spaces/<space>/club.db` | Space 级 SQLite WAL 数据库（`agent_accounts`、`agent_sessions`、`agent_messages`、`agent_outbox`、`agent_follow_leases` 等） |
| `spaces/<space>/credentials.enc` | AES-256-GCM 加密凭据文件（AEAD AAD 绑定 `<space>` 名称；凭据只进不出，无任何接口返回或打印明文） |

### 环境变量

| 变量名 | 作用 |
| --- | --- |
| `PERSONAL_AGENT_CLUB_PROXY` | 指定所有上游请求强制经过的代理（支持 `socks5://`、`socks5h://`、`http://`、`https://`；代理不可用时直接失败关闭，绝不静默直连） |
| `PERSONAL_AGENT_CLUB_GROQ_MODEL` | Groq 账号默认请求的模型（默认 `openai/gpt-oss-120b`） |
| `PERSONAL_AGENT_CLUB_MUSE2API_URL` | 自建 `muse2api` 转接服务地址（如 `http://<host>:18610`） |
| `PERSONAL_AGENT_CLUB_MUSE2API_MODEL` | `muse2api` 请求的模型名（默认 `muse-spark`） |
| `PERSONAL_AGENT_CLUB_GEMINI_APP` | 仅 macOS：[GeminiDock](https://github.com/hejingzhouai/geminidock) 编译出的 `gemini-ax-helper` 的绝对路径；设置后注册 `gemini_app`（在 Persona 里也可以填设置项 `gemini_app_helper`，两者都有时以环境变量为准；扩展需关闭沙箱运行），即在后台（零弹窗、不抢焦点）以任务模式驱动本机 Gemini 桌面版，在已连接的项目文件夹里干活。凭据填文件夹路径，或 `<账号别名>@<文件夹>`。详见 [docs/gemini-app.md](docs/gemini-app.md) |
| `PERSONAL_AGENT_CLUB_GEMINI_NATIVE_CLIENT_ID` / `_CLIENT_SECRET` | 凭据里没写 OAuth 客户端时，`gemini_native` 用来刷新的 Google OAuth 客户端（Ensemble 不内置任何客户端）。详见 [docs/gemini-native.md](docs/gemini-native.md) |
| `PERSONAL_AGENT_CLUB_GEMINI_NATIVE_MEDIA` | `gemini_native` 保存 Nano Banana 生成图片的目录（默认 `<用户缓存目录>/ensemble/gemini-native`；在 Persona 里是扩展数据目录下的 `gemini-native/`） |
| `PERSONAL_AGENT_CLUB_GEMINI_APP_STATE` | `gemini_app` 会话池（`conv_pool.json`）所在目录（默认 `~/Library/Application Support/ensemble/gemini-app`） |

---

## HTTP 与核心协议概览

HTTP 接口（`serve`）：
- `POST /v1/spaces/{space}/rpc`：请求体 `{"method", "params"}` → 返回 `{"result"}` 或 `{"error": {"code", "message", "reason"?}}`
- `GET /v1/spaces/{space}/events`：Server-Sent Events 实时事件流（`event: agentsrc.updated`，`data: {"session_keys"?: [...]}`）
- `GET /health`：`200 ok` 存活探针
- 开启 `-web` / `-demo` 时：`GET /`、`GET /assets/*`、`GET /v1/web/meta` 与 `GET /v1/tiles/{name}` 提供内嵌 Web 工作台与品牌 PNG 图标；无令牌本地回环模式的 RPC/SSE 请求须携带回环 `Host`/`Origin`、`X-Ensemble-Web: 1` 请求头以及本地密钥（Cookie 或 `X-Ensemble-Local-Key`）；缺少密钥时返回 `403`（`local_key_required`），且 `/v1/web/meta` 不透露任何 club 信息。
- 未配置 `-tokens` 时，Web 工作台只信任**直连**的回环连接：TCP 对端必须是回环 IP，且请求不得携带任何反向代理头（`X-Forwarded-*`、`Forwarded`、`X-Real-IP`、`Via`、`CF-*`、`Tailscale-*`、`True-Client-IP` 等）；否则页面、静态资源、meta 与 tiles 一律返回 `404`，RPC/SSE 返回 `403`。如需经 Tailscale Serve、cloudflared、nginx 等代理访问 Web 工作台，请以 `-tokens` 启动 `serve`。
- **安全警告：** 代理头检测只能识别会添加此类请求头的代理。同机上不添加任何转发头的反代或端口转发——nginx 裸写 `proxy_pass http://127.0.0.1:PORT;`、Go `httputil.ReverseProxy` 搭配 `Rewrite`/`SetURL`、`socat`、nginx `stream`、`ssh -R`——会让远端调用方与本机浏览器完全无法区分。真正把这类调用方挡在外面的是本地密钥（#128）：没有密钥，经此类代理的请求一律 `403`。持有密钥者即被视为所有者（无论是否经过代理），切勿把启动地址贴到他人可见之处；共享或远程访问请使用 `-tokens`。Unix socket（信任其所有者）与 `-tokens` 模式不使用本地密钥。

| 方法组 | 所需令牌级别 | 能力摘要 |
| --- | --- | --- |
| `agentsrc.status`、`sessions`、`messages`、`search` | `read` | 完整兼容 Persona `agent_sources` 协议，向后兼容扩展 `quota`、`previewText`、`availableModels` 字段 |
| `agentsrc.send`、`delete_message`、`mark_read` | `write` | `client_id` 幂等发送、发送前按需切换 `model`、未读清零 |
| 全部 `club.*` 方法（`club.info`、`club.live`、`club.accounts.*`、`club.sessions.start` / `interrupt`、`club.leases.*`、`club.settings.*`、`club.outbox.dismiss`、`club.logins.*`、`club.import` / `export`、`club.assistant_sessions.set`） | `admin` | 账号生命周期管理、模型目录刷新、会话实时运行态、`FollowLease` 签发与撤销、发件箱异常清理与导入导出 |

---

## 代码目录与本地开发

| 路径 | 职责说明 |
| --- | --- |
| `cmd/personal-agent-club` | 统一命令行入口：Persona 扩展模式（无参启动）、`serve`（含 `-web` / `-demo`）、`runtime`、`import`、`accounts`、`version` |
| `internal/core` | 核心领域引擎：多 Space 隔离、同步调度、Outbox、检索、额度聚合、模型目录、浏览器串行门禁、5 级权限与 `FollowLease` |
| `internal/serve` | Standalone HTTP RPC + SSE 服务外壳、三级令牌鉴权与本地回环 Web 安全护栏 |
| `internal/web` | 零外部依赖的内嵌双语 Standalone 统一对话工作台（`//go:embed assets/*`）与内置品牌 PNG 头像路由 |
| `internal/demo` | 供 `serve --demo` 使用的零凭据合成个人 Agent 适配器与多会话演示数据 |
| `internal/extension` | Persona 扩展外壳：`pac` 对话源、`ensemble` 收件箱连接器、声明式管理页、`club_agent_*` 工具与 Live Screen |
| `internal/provider` | Provider 接口定义、`browser/` 网页驱动（Gemini、Claude Duet、Dots、Muse）与原生接口适配器（`cue`、`grokbot`、`groq`、`muse2api`、`echo`） |
| `internal/store` & `internal/vault` | 纯 Go SQLite WAL 与内存双实现存储；AES-256-GCM 文件与内存凭据保险箱 |
| `integrations/orca` | 面向 [Orca](https://github.com/stablyai/orca) 的右侧栏个人 Agent 插件 |

```sh
make check    # 依次执行 gofmt 格式检查、go vet ./... 与 go test -race -count=1 ./...
make dist     # 交叉编译 linux-amd64、linux-arm64、darwin-arm64、darwin-amd64 四个静态二进制
make package  # 生成 dist/ 下的 Persona 扩展安装包与 SHA-256 校验文件
```

---

## 许可证与第三方致谢

许可证：尚未最终确定（License: not decided yet）。在正式添加开源许可证之前，除阅读源码外暂不授予其他权利。

第三方署名致谢（Third-party attributions）：
- Grok Bot 圆形图标（`internal/names/tiles/grok_bot.png`，由 `scripts/avatar-tiles.py` 渲染生成）：衍生自 [lobehub/lobe-icons](https://github.com/lobehub/lobe-icons) 中的 [`grokbot.svg`](https://github.com/lobehub/lobe-icons/blob/master/packages/static-svg/icons/grokbot.svg)（MIT License, Copyright (c) 2023 LobeHub）。
- Grok Bot 生成式几何头像算法（`internal/provider/grokbot/avatar.go`）：移植自 `grok-bot-sdk`（MIT License, RongleCat）。
