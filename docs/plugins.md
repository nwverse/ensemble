# Ensemble 插件：接入其它来源的 Agent

本文说明 Ensemble（`nwverse/ensemble`，Persona 扩展 `personal-agent-club`）的 Agent 来源插件设计，包括：要解决的问题、Go interface、两种接入方式（进程内 / 进程外）、生命周期、错误码、安全边界和版本兼容。最后一节是第三方接入指南。

- 进程内接口：`internal/provider`（`provider.go`、`capability.go`、`registry.go`）
- 进程外协议和 Go SDK：`pluginsdk`（公开包，第三方可 import）
- 进程外宿主：`internal/plugin`
- 最小示例插件：`examples/plugins/echo-agent`

---

## 一、要解决的问题

Ensemble 已经接了 Cue（Manus）、Grok Bot、Groq、Muse2API、Muse、Claude Duet、Gemini Tasks、ChatGPT Dots 等来源。每接一个都要改主代码，并且 core 以前是用散落在各处的裸类型断言（`adapter.(provider.QuotaReader)`）来发现能力的。由此有三个问题：

1. **能力没有名字、没有清单。** 想知道某个来源能做什么，只能读代码；外部程序无法声明自己的能力。
2. **无法在进程外接入。** 进程外代理只能用一个 Go 类型实现「所有可能的接口」。可在裸类型断言下，实现了接口就等于有这项能力：Watch 会被启动，history 模式会被打开，确认循环也会开始跑。
3. **安全边界不清晰。** 有些能力会驱动用户的浏览器和电脑、改写凭据库，或者决定 gate 的键，这些绝不能交给第三方程序。

这次的设计：

- 用一个**核心 `Provider` interface**，配合一组**命名的可选能力 interface**（`Capability`）。
- core 统一通过 `provider.As` 发现能力，**类型断言和能力声明必须同时满足**。
- **注册表**负责注册、拒绝名字冲突、列出描述符，并关闭进程外插件。
- **进程外插件**走 stdio JSON-RPC 2.0，带版本协商和能力声明。第三方不用改 Ensemble 主代码就能接入。

## 二、Go interface

### 2.1 核心 Provider

```go
// internal/provider/capability.go
type Provider = Adapter

// internal/provider/provider.go
type Adapter interface {
    Name() string       // provider 名，出现在 session key 里：agent:<provider>:<account>:<session>
    Connection() string // protocol.ConnectionServer 或 ConnectionBrowser
    Verify(ctx context.Context, credential string) (RemoteAccount, error)
    ListSessions(ctx context.Context, credential string) ([]RemoteSession, error)
    ListMessages(ctx context.Context, credential string, session SessionRef, opts ListOptions) (RemotePage, error)
    Send(ctx context.Context, credential string, session SessionRef, msg Outgoing, sc SendContext) (SendResult, error)
}
```

`Adapter` 是旧名，保留下来做兼容，已有代码和正在进行中的分支不用改。

各方法的契约：

- **每次调用只带一个账号的凭据。** provider 拿不到其它账号的凭据。
- **`Send` 的错误分两种：**
  - 返回 `*provider.Error`，表示被服务**拒绝**，没有任何东西被接受。
  - 返回其它错误，或者 `SendResult.Status == Unconfirmed`，表示**不确定是否送达**。core 绝不会自动重发，只会通过 `confirm_send` 只读核对。
- **`Outgoing.ClientID` 是幂等键。** ClientID 相同就是同一条消息。

### 2.2 可选能力

每项能力都有一个稳定的名字，也就是 `provider.Capability`。这个名字同时出现在进程外插件的握手里、`Describe` 的输出里和本文中。

| Capability | Interface | 说明 | 进程外插件可声明 |
|---|---|---|---|
| `quota` | `QuotaReader` | 只读额度（同步时节流读取） | ✅ |
| `confirm_send` | `SendConfirmer` | 只读核对未确认发送是否到达 | ✅ |
| `live_state` | `LiveStater` | 会话是否在运行或输入中 | ✅ |
| `turn_state` | `TurnStater` | 比 live_state 多出等待用户、最后一轮错误（优先于 live_state） | ✅ |
| `interrupt` | `Interrupter` | 中断当前一轮 | ✅ |
| `start` | `SessionCreator`（+`StartSupporter`） | 新开会话并发首条消息 | ✅ |
| `start_options` | `SessionCreatorWithOptions` | 新开会话时选模型 | ✅（声明 `start` 时自动带上） |
| `models` | `ModelLister`（+`ModelSupporter`） | 列出与选择模型 | ✅ |
| `history` | `HistoryWanter` | 来源不保存记录，每次发送时附上存储的历史 | ✅ |
| `credential_refresh` | `CredentialRefresher` | 用旧凭据换新凭据，只写回该账号 | ✅ |
| `tools` | `ToolCaller` | 原生 function calling 单步推理（助手运行时） | ❌（暂不开放） |
| `box_state` | `BoxStater`（+`BoxStateSupporter`） | 云端沙箱或电脑的只读状态 | ❌（暂不开放） |
| `mcp_read` | `MCPConnectorReader` | 读远端 MCP 连接器 | ❌（暂不开放） |
| `computer` | `ComputerRunner` | 在远端电脑执行用户确认过的命令 | ❌ 仅进程内 |
| `pending_actions` | `PendingActionHandler` | 页内确认卡读取与处理 | ❌ 仅进程内 |
| `stored_texts` | `StoredTextsWanter` | 同步时带上已存文本作提示 | ❌ 仅进程内 |
| `credential_pin` | `CredentialPinner` | 后台改写保存的凭据 | ❌ 仅进程内 |
| `credential_forget` | `CredentialForgetter` | 解绑后忘掉凭据 | ❌ 仅进程内 |
| `watch` | `Watcher` | 等待回复时的推送流 | ❌ 仅进程内 |
| `device_login` | `DeviceLogin` | 在用户浏览器里登录 | ❌ 仅进程内 |
| `machine` | `MachineBound` | 绑定到用户的某台电脑（决定浏览器 gate 的键） | ❌ 仅进程内 |
| `browser_open` | `BrowserOpener` | 在用户电脑上打开浏览器 | ❌ 仅进程内 |
| `browser_machines` | `BrowserMachineLister` | 列出用户的电脑 | ❌ 仅进程内 |
| `idle_tabs` | `IdleTabCloser` | 回收空闲标签页 | ❌ 仅进程内 |
| `repos` | `RepoMounter` | 挂仓库、改 GitHub App 授权 | ❌ 仅进程内 |
| `mcp_settings` | `MCPSettingsOpener` | 打开 MCP 设置页 | ❌ 仅进程内 |
| `mcp_pair` | `MCPAutoPairer` | 在用户浏览器里把 Ensemble 反向 MCP 网关加为连接器并完成配对 | ❌ 仅进程内 |
| `unread` | `UnreadClearer`（+`UnreadSupporter`） | 报告并清除服务自己的未读标记（未读同步设置） | ❌（暂不开放） |
| `entry_siblings` | `EntrySiblings` | 同一登录的其它入口（如 Dots → ChatGPT 工作 / 聊天），同步后自动添加 | ❌ 仅进程内 |
| `cloud_machines` | `MachineReader` | 只读列出账号在服务商云端的机器，供 Persona 的 `cloud_hosts` 使用（[说明](cloud-hosts.md)） | ❌ 仅进程内 |

完整清单见 `provider.Catalog()`，其中 `CapabilityInfo.InProcessOnly` 标出只能进程内使用的能力。

「头像」和「账号与登录检测」不是独立的能力：

- 头像走 `RemoteSession.AvatarURL`。
- 登录检测走 `Verify`：返回 `AUTH_FAILED` 就表示需要重新配对。

### 2.3 发现：`provider.As`

```go
// 可选：provider 声明自己提供哪些能力。声明了以后，core 只用声明过的能力。
type CapabilityDeclarer interface{ Capabilities() []Capability }

// core 发现能力的唯一方式：类型断言 ∧ 声明（不声明的 provider 视为提供它实现的全部接口）。
func As[T any](a Adapter, c Capability) (T, bool)
```

core 里所有能力调用点都改成了 `provider.As[provider.X](adapter, provider.CapX)`，不再有裸类型断言。`CanStart`、`SupportsModels`、`SupportsPendingActions`、`RemoteMCPOf` 这几个辅助函数也都遵守声明。

`*Supporter` 一类的运行时开关继续保留，例如 `SupportsStart()`、`SupportsModels()`、`SupportsBoxState()`。原因是浏览器 provider 用同一个 Go 类型驱动多个站点，同一项能力在不同站点上可能开，也可能关。

`provider.Implemented(a)` 是 Go 类型实现了的能力。`provider.Effective(a)` 是现在真正可用的能力：在实现的基础上，再要求声明过，并且 Supports\* 开关打开。

### 2.4 描述符与注册表

```go
type Descriptor struct {
    Name, Label, Connection string
    Origin          Origin // builtin | plugin
    Version         string // 插件自己的版本
    ProtocolVersion int    // 握手协商出的协议版本
    Capabilities    []Capability // Effective
}
type Describer interface{ Describe() Descriptor }

func (r *Registry) Register(a Adapter)       // 内置：同名替换（如 muse2api 按配置地址重建）
func (r *Registry) Add(a Adapter) error      // 插件：名字不合法、内置名（Builtin/Known）、重复 → 拒绝
func (r *Registry) Describe() []Descriptor
func (r *Registry) Close() error             // 关闭实现了 io.Closer 的 provider（插件进程）
```

所有内置 provider 都已迁移到新接口，迁移内容包括：

- 编译期断言 `provider.Provider`、`CapabilityDeclarer`、`Describer`。
- 显式声明 `Capabilities()`，与 Go 类型实现的接口**逐一相等**。
- 每个 provider 的 `Effective` 能力表由金表测试锁住（`internal/providers`）。

因为声明和实现完全一致，`As` 的答案与迁移前的裸类型断言完全相同，所以行为不变。

## 三、两种接入方式

### 3.1 进程内：编译进扩展的 Go 包

适合官方维护、需要驱动浏览器、或者需要「仅进程内」能力的来源。

1. 在 `internal/provider/<name>/` 实现 `provider.Provider` 和需要的能力 interface，并写编译期断言。
2. 实现 `Capabilities()`，显式列出提供的能力。实现 `Describe()`，给出 Label。
3. 在 `internal/providers/providers.go` 的 `Registry` 里 `Register`。如果是 Persona 专属的，放到扩展 `Init` 里注册。然后把名字加进 `provider.Builtin`。如果希望未启用时也在列表中显示，再加进 `Known`。
4. 把它加进能力金表测试（`internal/providers/builtin_caps_test.go`）。

### 3.2 进程外：独立可执行文件（stdio JSON-RPC 2.0）

适合第三方。插件是一个独立程序，不改 Ensemble 主代码。

- **传输**：插件进程的 stdin/stdout，JSON-RPC 2.0，每行一个 JSON 对象（UTF-8），单行不超过 4 MiB（`pluginsdk.MaxFrameBytes`）。stderr 是插件日志，宿主按行截断到 512 字节后以 debug 级别记录。
- **为什么不用 gRPC**：不需要额外的工具链（protobuf/codegen），任何语言都能直接实现。对于这种请求/应答的模型，JSON-RPC 已经够用。
- **SDK**：Go 插件用 `pluginsdk.Serve(agent)` 即可。其它语言照着本节和 `pluginsdk/protocol.go` 的类型实现。

#### 清单 `plugin.json`

```json
{ "protocol": "ensemble-plugin", "name": "echo_agent", "command": "./echo-agent", "args": [] }
```

| 字段 | 规则 |
|---|---|
| `protocol` | 固定为 `ensemble-plugin` |
| `name` | 小写字母、数字、下划线，2–32 位，字母开头；不能是任何内置 provider 名（`provider.Builtin`）；必须与握手返回的 `name` 一致 |
| `command` | 相对清单所在目录，或绝对路径 |
| `args` | 可选，程序参数 |
| `disabled` | 可选，`true` 时跳过 |

#### 发现

| 运行方式 | 插件目录 |
|---|---|
| Persona 扩展 | `<扩展数据目录>/plugins/<插件>/plugin.json`。启动时加载。这个目录是扩展沙箱内允许执行程序的位置，只有用户（机器主人）能往里放东西 |
| 命令行（`serve`、`runtime -standalone`、`import`） | 环境变量 `PERSONAL_AGENT_CLUB_PLUGINS`，多个路径用系统路径分隔符隔开。每个路径可以是 `plugin.json`、含有它的目录，或者每个子目录各含一个的目录 |

启动失败的插件会被跳过并记录日志，不会影响 Ensemble 和其它来源。

#### 方法

| 方法 | 参数 → 结果 | 需要的能力 |
|---|---|---|
| `initialize` | `InitializeParams` → `InitializeResult` | 总是第一个 |
| `verify` | `{credential}` → `Account` | 核心 |
| `list_sessions` | `{credential}` → `{sessions}` | 核心 |
| `list_messages` | `{credential, session, limit}` → `{messages}` | 核心 |
| `send` | `{credential, session, client_id, text, model, history}` → `SendResult` | 核心 |
| `read_quota` | `{credential}` → `{quota}` | `quota` |
| `confirm_send` | `{credential, session, client_id}` → `Confirmation` | `confirm_send` |
| `live_state` / `turn_state` | `{credential, session}` → `LiveState` / `TurnState` | 同名 |
| `interrupt` | `{credential, session}` → `{}` | `interrupt` |
| `start_session` | `{credential, title, text, model}` → `{session, result}` | `start` |
| `list_models` | `{credential}` → `ModelCatalog` | `models` |
| `refresh_credential` | `{credential}` → `{credential}` | `credential_refresh` |
| `shutdown` | → `{}` | 宿主关闭前调用 |

通知：

- 宿主 → 插件：`$/cancel {"id": …}`，表示宿主不再等这个请求，插件应停止处理。
- 插件 → 宿主：`log {"level","message"}`。

插件发给宿主的**任何请求**都会得到 `method not found`。宿主不提供回调。

## 四、生命周期

```
发现 plugin.json ─► 检查插件目录（不能是 /、HOME，也不能是数据目录、密钥目录、~/.persona 的祖先）
   ─► 启动进程：Linux 有 Landlock 时先经 Ensemble 自身二进制进入沙箱再 exec（见第六节）；
      最小环境变量，HOME/TMPDIR=插件目录下的 .home/.tmp，工作目录=插件目录
   ─► initialize（≤15s）：协商版本、核对 name、过滤能力
   ─► Registry.Add（拒绝内置名 / 重复名）
   ─► 被 core 按需调用（每个调用带 ctx；没有截止时间的调用最长 2 分钟）
         所有写入经同一个有序写队列：$/cancel 一定排在它的请求之后
         ctx 在请求写出前就结束 → 请求从队列撤回，返回 UNAVAILABLE 拒绝（确定没送到插件）
         请求已写出后 ctx 结束 → 发 $/cancel，返回非拒绝错误（send → 未确认）
         单次写入 10s 内写不完（插件不读 stdin）→ 视为连接已断，下次调用重启
   ─► 进程意外退出：在途调用失败（非拒绝；send → 未确认，绝不重发）
         下次调用时惰性重启 + 重新握手：第一次立刻重启，再失败则退避 1s 起、翻倍、最长 1 分钟
         （退避期间快速失败 UNAVAILABLE retryable）；重启只跑一份，用独立的 15s 握手时限，
         不受发起调用者 ctx 影响，其它调用各按自己的 ctx 等待
         重启后 name 或能力集变化 → 拒绝使用（UNAVAILABLE），需要重启 Ensemble
   ─► Club.Close → Registry.Close → shutdown（≤2s）→ 关 stdin → 等 3s → kill
```

## 五、错误码

插件拒绝一个调用时，返回 JSON-RPC 错误 `code = -32001`（`pluginsdk.CodeRefused`），并在 `data` 里带上：

```json
{ "code": "AUTH_FAILED", "http_status": 401, "retryable": false, "retry_after_ms": 0 }
```

宿主把它映射成 `*provider.Error`，这才算一次「拒绝」。其它情况都**不是**拒绝，包括：其它错误码、data 不合法、超时、进程崩溃、管道断开。对于 `send`，这些情况意味着**未确认**。

| data.code | 含义 / Ensemble 的处理 |
|---|---|
| `AUTH_FAILED` | 凭据错误或过期：账号需要重新配对；配对时直接拒绝 |
| `RATE_LIMITED` | 限流：按 `retry_after_ms` 进入冷却，期间写操作被额度预检拦截 |
| `NOT_FOUND` | 没有这个会话 |
| `UNAVAILABLE` | 服务或该操作暂不可用 |
| `BAD_RESPONSE` | 插件读不懂服务的回答（宿主自己发现插件的回答不合法时也用它） |
| `UPSTREAM_ERROR` | 服务出错 |
| `MODEL_UNAVAILABLE` | 要求的模型选不上：什么也没发，绝不悄悄换模型 |
| `READ_ONLY` | 会话不收消息 |
| 其它 `^[A-Z][A-Z0-9_]{1,63}$` | 插件自定义，原样显示 |

标准 JSON-RPC 错误码各有用途：

- `-32601`：方法不存在。
- `-32600`：未初始化。
- `-32602`：参数错误，或没有共同的协议版本。
- `-32603`：内部错误。注意不要在 message 里回显凭据，宿主也只保留截断后的文本。

## 六、安全边界

进程外插件与内置 provider 使用**同一条 gate 路径**。插件只是一个 `provider.Provider`，它被调用时，Ensemble 已经做完了所有判定：

1. **权限仍由 Ensemble 判定。**
   - 每次写操作（`club_agent_send`、`club_agent_start`、`club_agent_interrupt`）都先经过扩展的 5 级 `assistant_control`（off / read / confirm / follow / auto）和 `FollowLease` 精确会话校验，并且在 `actions.describe` 和 `actions.do` 两个阶段各重验一次。
   - 还要经过额度预检、未确认发送防护、单会话突发限流和审计日志。
   - 最后才到 Persona Hub 的 `confirm_always` 和手机确认。
   - 插件**没有任何方法能调用 Ensemble 或 Hub**（宿主对插件发来的请求一律回 `method not found`），所以拿不到、也绕不过用户确认。bypass（`auto`）是否放行由 Ensemble 决定，插件不知道也无法影响。
2. **拿不到其它账号的凭据。**
   - 每次调用只带**被调用账号自己的**凭据。凭据由 Ensemble 的加密 vault 保存，插件看不到 vault。
   - 插件不能占用内置 provider 的名字（`Registry.Add` 拒绝 `provider.Builtin` 和 `Known` 中的名字以及重复名），所以内置账号的凭据永远不会交给插件。
   - 同一个插件下多个账号的凭据会进入同一个插件进程。这些账号本来就是由这个来源服务的账号，用户配对时就把凭据交给了它。
   - `credential_refresh` 返回的新凭据只写回该账号（长度须在 8 到 8192 字节之间，与 core 对凭据的限制一致，否则按 `BAD_RESPONSE` 拒收）。插件**不能**后台改写凭据（`credential_pin` 仅进程内），解绑后也**不会**收到旧凭据（`credential_forget` 仅进程内）。
3. **仅进程内的能力被拒。** 驱动用户浏览器和电脑、决定浏览器 gate 键（`machine`）、仓库授权（`repos`）、页内确认卡（`pending_actions`：`approve_safe` 会信任卡片文本）、远端命令（`computer`）、设备登录（`device_login`，存在钓鱼风险）等能力，插件即使声明了也会被丢弃并记录日志。插件的 `Connection()` 恒为 `server`，永远不会进入浏览器 gate。
4. **进程隔离（OS 层）。** 上面几条是协议层保证；对一个恶意插件，还要挡住它直接去读磁盘和别的进程：
   - **Linux（内核支持 Landlock）**：插件不直接启动，而是由 Ensemble 自身的二进制带 `ENSEMBLE_PLUGIN_SANDBOX` 重新执行，在同一个线程上设置 `no_new_privs`、建 Landlock 规则集并 `restrict_self`，再 `exec` 插件程序。任何一步失败都以退出码 126 结束，**绝不在选择了隔离之后不隔离地运行插件**。规则：
     - 读与执行：`/usr /lib /lib32 /lib64 /bin /sbin /etc /opt /nix /snap`（存在的才加；若其中某个目录包含受保护路径，会绕开那一支）；
     - 只读：`/proc/self`（插件自己的进程目录，**不开放整个 /proc**，所以读不到父进程的 `/proc/<ppid>/environ`）、`/proc/cpuinfo`、`/proc/meminfo`、`/proc/stat`、`/sys/fs/cgroup`、`/sys/devices/system/cpu`、`/sys/kernel/mm/transparent_hugepage`，以及 `SSL_CERT_FILE`/`SSL_CERT_DIR` 指的证书；
     - 读写：`/dev/null /dev/zero /dev/random /dev/urandom`；
     - 全部权限：插件自己的目录；
     - 插件程序若在插件目录之外（绝对路径），只放行那一个文件；
     - ABI ≥ 6 时还限定抽象 Unix socket 与信号的作用域（插件不能给 Ensemble 发信号）。网络不受限（插件要连自己的服务）。
     
     于是插件**读不到** `<数据目录>/club.key`、`spaces/*/credentials.enc`（其它账号的凭据）、Ensemble 的环境变量、用户 HOME 和 `~/.persona`。描述符 `sandbox` 为 `landlock`。
   - **受保护路径**：数据目录、密钥所在目录、`~/.persona` 是插件目录不能覆盖的路径：插件目录等于或是它们的祖先（或是 `/`、用户 HOME）时拒绝启动，有没有 Landlock 都一样。
   - **不能隔离的系统**（macOS、旧内核、Landlock 被关掉或被 seccomp 挡住）：插件照常启动但**以扩展自身的 OS 权限运行**，记一条 warning，描述符 `sandbox` 为 `none`，账号页插件行显示「未隔离」。此时上述 OS 层保证不成立，只应安装可信的插件。设置 `PERSONAL_AGENT_CLUB_PLUGIN_SANDBOX=required` 可让这种情况直接拒绝启动插件。
   - **环境变量**：插件**不继承** Ensemble 的环境变量，只拿到白名单中的 `PATH`、`LANG`、`LC_ALL`、`TZ`、代理变量和证书路径，加上 `ENSEMBLE_PLUGIN_PROTOCOL`；`HOME` 与 `TMPDIR` 总是插件目录下私有的 `.home`、`.tmp`。Hub token 等都不会传给插件。
   - **残余风险**：Landlock（本 ABI）不管路径名 Unix socket 的 `connect`，也不限制路径遍历本身；同一用户的 `~/.persona/*.sock` 若在插件可达的文件系统视图里，插件仍可连接。在 Persona 扩展里插件和扩展同在 Hub 的沙箱内，出网仍走 Hub 的 egress 代理，受 manifest `permissions.network` 限制。
5. **回答都经过净化。**
   - 字段长度、条数、URL 都有限制：头像和附件只接受 https，头像也可以是 256 KiB 以内的 `data:image`。
   - 会话 kind、消息 role、block 类型、额度 kind 都只接受白名单值，NaN 和 Inf 会被丢弃。
   - Raw 字段一律不保存。
   - 不合法的 `send` 状态按未确认处理。
   - 插件给的会话 `ref` 中 core 保留的 `pending_action_summary`、`pending_action_fingerprint` 会被去掉（插件没有页内确认卡能力）。
   - 插件发给宿主的请求 id 超过 64 字节、或不是数字/字符串，视为违反协议并断开连接；宿主对插件请求的回复也走有界的写队列，插件不能借此耗尽宿主内存。

## 七、版本兼容

- **协议版本**：宿主在 `initialize` 里给出 `protocol_versions`（目前是 `[1]`），插件选一个回答，宿主核对它确实在列表里。没有共同版本时插件回 `-32602`，宿主拒绝加载。今后出现不兼容的变化时，会增加版本号；宿主在一段时间内同时支持新旧版本。
- **能力名**：新能力只会**新增名字**，已有名字的语义不变。宿主会忽略它不认识的能力名，所以插件可以先声明新能力，旧宿主照常工作。插件不必实现没有声明的方法。
- **字段**：JSON 字段只增不改，未知字段双方都忽略。
- **Go interface**：`provider.Adapter` 这个名字保留为 `Provider` 的别名。新能力以新的可选 interface 加入，核心 interface 不变。
- **Ensemble 自身版本**通过 `initialize.host_version` 告诉插件，仅供参考，不要据此做兼容判断，应以协议版本为准。

## 八、接入指南（第三方）

以示例插件 `examples/plugins/echo-agent` 为例。

1. **写插件**（Go）：

   ```go
   type agent struct{ /* … */ }
   func (agent) Info() pluginsdk.Info { return pluginsdk.Info{Name: "my_agent", Label: "My Agent", Version: "0.1.0"} }
   func (agent) Verify(ctx context.Context, cred string) (pluginsdk.Account, error) { … }
   func (agent) ListSessions(ctx context.Context, cred string) ([]pluginsdk.Session, error) { … }
   func (agent) ListMessages(ctx context.Context, p pluginsdk.ListMessagesParams) ([]pluginsdk.Message, error) { … }
   func (agent) Send(ctx context.Context, p pluginsdk.SendParams) (pluginsdk.SendResult, error) { … }
   // 需要哪些能力就再实现对应的 interface（QuotaReader、SessionStarter、ModelLister …），SDK 自动声明。
   func main() { if err := pluginsdk.Serve(agent{}); err != nil { os.Exit(1) } }
   ```

   拒绝时返回 `&pluginsdk.Error{Code: pluginsdk.ReasonAuthFailed, HTTPStatus: 401}`。如果不确定消息有没有送达，返回 `SendResult{Status: pluginsdk.StatusUnconfirmed}`，或者直接返回普通 error。

2. **构建**：`go build -o echo-agent ./examples/plugins/echo-agent`。插件运行在 Hub 所在的机器上，需要按那台机器的平台构建。

3. **安装**：把程序和 `plugin.json` 放到 `<扩展数据目录>/plugins/echo-agent/` 下，然后重启扩展（在 Persona 设置 › 扩展里关掉再打开，或执行 `personad extension disable/enable personal-agent-club`）。命令行版本则设置 `PERSONAL_AGENT_CLUB_PLUGINS=/path/to/echo-agent`。

4. **配对账号**：在「添加账号」页的「插件」一组里选择这个插件，粘贴凭据（echo-agent 的凭据形如 `echo-agent-xxxxxxxx`）。也可以通过 `club.accounts.add` RPC 配对。新账号默认是 `off`，助手看不见它；需要用户在账号页手动调到 `read`、`confirm` 等级别。

5. **自测**：参考 `internal/plugin` 与 `internal/extension` 的端到端测试（`plugin_e2e_test.go`）。这些测试会构建 echo-agent，经 `plugin.Start` 接入 club，覆盖配对、列会话、读、发、幂等和未确认，以及 off / read / confirm 等级下的 gate。
