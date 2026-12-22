# Ensemble 权限模型（5 级助手指挥、FollowLease 与安全护栏）

本文档说明 `nwverse/ensemble`（`personal-agent-club`）的 5 级助手指挥权限模型（`assistant_control`）、按对话持续跟进租约（`FollowLease`）、`auto`（直接放行 / Bypass）安全护栏，以及与 Persona Hub 门禁的分工与安全边界。

---

## 一、5 级权限模型（`assistant_control`）

每个已配对账号独立维护 `assistant_control` 等级（定义在 `internal/core/control.go`）。新配对账号与通过导入包导入的账号默认均为 **`off`**。

| 等级 (`Control`) | UI 名称（中文 / 英文） | 允许的操作 (`OpList` / `OpRead`) | 写操作 (`OpSend` / `OpStart` / `OpInterrupt`) | 后台 / 无人值守 (`unattended=true`) | 管理操作 (`OpManage`) |
|---|---|---|---|---|---|
| `off` | 关闭 / Off | 拒绝（对助手不可见） | 拒绝 | 拒绝 | 永远拒绝（仅限主人） |
| `read` | 只读 / Read | 允许 | 拒绝 | 仅读允许，写拒绝 | 永远拒绝（仅限主人） |
| `confirm` | 可代发（逐次确认） / Confirm | 允许 | 逐次确认 (`Confirm`)；manifest `confirm_always` 会把 Hub 的宽泛 allow 规则重新夹回手机卡片 | 仅读允许，写拒绝 | 永远拒绝（仅限主人） |
| `follow` | 持续跟进 / Follow | 允许 | 扩展内部仅对精确匹配 `session_key` 且未过期、未耗尽轮次的 `FollowLease` 放行 `OpSend`/`OpInterrupt`；Hub 是否免卡片还取决于显式的 `connector_auto_confirm` 策略。没有策略时，有在线设备来源的调用仍手机确认；无人值守拒绝 | 仅持有精确匹配、未过期、未耗尽且 `allow_background=true` 的租约时允许；无人值守写入仍必须拿到 Hub 的 guarded auto-confirm 授权，否则拒绝 | 永远拒绝（仅限主人） |
| `auto` | 直接放行 / Auto | 允许 | 扩展内部允许在线发送、新开会话和打断；Hub 是否免卡片还取决于显式的 `connector_auto_confirm` 策略。没有策略时，有在线设备来源的调用仍手机确认；无人值守拒绝。仓库挂载与授权永远强制手机确认 | 仅读允许，写拒绝 | 永远拒绝（仅限主人） |

### 安全红线：`OpManage` 永远仅限主人（Owner-only）

以下管理操作归类为 `OpManage`，**在任何等级（包括 `follow` 与 `auto`）以及持有任何 `FollowLease` 的情况下，对助手永远返回 `Deny`**：

- 账号配对、解绑移除、替换或刷新凭据（API Key / 登录态）
- 修改账号的 `assistant_control` 权限等级或切换「主助手」开关（助手的 `club_*` 工具永远改不了；只有主人在账号页上改，或经 Persona Hub 的「按条目设置」`entry_settings.update` 改，见下文）
- 签发、修改或撤销 `FollowLease`（`club.leases.grant` / `club.leases.revoke`）
- 签发「一直允许」租约（只能经主人的手机确认卡，见第五节 C 档；撤销则任何时候都可以，且无需确认）
- 修改 GitHub 仓库授权范围或任何凭据保险箱（Vault）访问

### 经 Persona 助手对话修改账号设置（`entry_settings`）

每个已配对账号在账号页上能改的设置（名称、暂停同步、助手指挥、主助手、进收件箱、头像上的额度、默认模型）也以 Persona 的扩展点 `entry_settings` 交给 Persona 助手的 `persona_settings`：键为 `extension.personal-agent-club.<账号 ID>`（一次改多项）与 `extension.personal-agent-club.<账号 ID>.<字段>`（改一项），新配对的账号自动出现（实现于 `internal/extension/entry_settings.go`）。

- **每次修改都要主人在手机上确认**：Hub 先把改前 → 改后显示在手机卡片上，主人允许后才调用 `entry_settings.update`；这类设置在 Hub 侧固定为必须主人本人确认，任何受信调用方、自动批准或限定授权都不能免卡。助手指挥改高、改低都可以：降档和其他设置一张卡片，开启「直接放行」要两张（见下一条）。
- **开启「直接放行」要确认两次**：扩展在 `entry_settings.list` 里用 `second_confirmations` 标明这一档，并附上与账号页同一段风险和护栏说明；Hub 依次弹出两张卡片，两张都写着这段说明，主人两次都允许后才写入，并在 `entry_settings.update` 的 `second_confirmed` 里注明。任何一次拒绝、没回答，或期间账号设置有变化，都不保存；和其他设置一起改时，整组都要两次确认。这个标记只由 Hub 填写，助手传的参数进不来。Hub 版本较旧、只会弹一张卡片时，扩展拒绝开启这一档，请更新 Persona 服务器或到账号页开启。
- **取值与账号页一致**：字段与选项来自账号页同一套定义（助手指挥五档、额度显示的选项等），修改走账号页同一条 `club.accounts.update` 路径，校验与副作用相同：降到 `off` / `read` / `confirm` 照旧撤销该账号的 `FollowLease`，降到 `off` / `read` 照旧撤销「一直允许」租约；未开启「让这些账号可以当主助手」时不能打开主助手。
- **防并发覆盖**：卡片带着读取时的版本号（`revision`），批准时账号已被别处改过则什么也不保存，助手需重新读取。
- **审计**：经此路径的助手指挥变更在审计里记为 `entry_settings.update`（而非账号页的 `club.accounts.update`）。
- `entry_settings.*` 是 Hub 调用扩展的命名空间，不是连接器工具：助手的 `club_*` 工具与反向 MCP 网关都到不了它，`OpManage` 对助手工具仍然永远拒绝。

---

## 二、按会话持续跟进租约（`FollowLease`）

当用户希望主 Agent 在**某一个指定对话**中围绕同一件事连续跟进多轮，同时不希望放开整个账号的所有会话时，可将账号设为 `follow`（持续跟进），并为目标会话创建一条 `FollowLease`（实现于 `internal/core/follow.go` 与 `internal/store/`）。扩展内部的租约放行不会自行跳过 Persona Hub 的手机确认；要免卡片，Hub 还必须配置本节后面的 `connector_auto_confirm` 策略。

### 1. 数据模型与持久化字段

每条 `FollowLease` 持久化在存储层（SQLite `agent_follow_leases` 表及内存 `Memory` 实现）：

- `lease_id`：租约唯一标识（如 `fl_...`）
- `account_id`：所属账号 ID
- `session_key`：精确绑定的会话标识（如 `agent:<provider>:<account_id>:<external_id>`，只读会话不可签发租约）
- `created_at` / `expires_at`：创建时间与到期时间戳（毫秒），支持常用档位 **`2h`**（默认）、**`6h`**、**`24h`**（上限 24 小时）
- `max_turns`：允许连续跟进的最大轮次上限，支持常用档位 **`10`**（默认）、**`20`**、**`50`**（上限 50 轮）
- `used_turns`：已消耗轮次。只有 `actions.do` 携带有效、单次使用的 guarded auto-confirm 凭证并被扩展接受时，才在存储层**原子递增**（SQLite 单语句条件 `UPDATE ... WHERE used_turns < max_turns RETURNING` / 内存互斥锁）；手机卡片确认的写入不消耗轮次，严禁并发竞态超额
- `allow_background`：是否允许后台跟进；即使开启，也**必须同时受同一 `max_turns` 与 `expires_at` 双重封顶**
- `revoked_at` / `revoke_reason`：撤销时间戳与撤销原因（`manual`、`replaced`、`control_confirm`、`control_read`、`control_off`、`account_removed` 等）
- `note`：主人填写的跟进备注（可选）
- `status`：由当前时间与计数实时推导为 `active`（生效中）、`expired`（已到期）、`exhausted`（轮次已用尽）或 `revoked`（已撤销）

### 2. 生命周期与降级一致性

1. **同会话单活跃租约**：为同一 `session_key` 新建租约时，存储层在同一事务内自动将该会话此前未撤销的旧租约标记为已撤销（`revoke_reason = "replaced"`）。
2. **轮次耗尽或 TTL 到期自动降级**：
   - 当 `used_turns >= max_turns` 或 `now >= expires_at` 时，租约立即失效；
   - 在线写操作（`unattended=false`）**自动降级回 `confirm`（逐次手机确认）**；
   - 后台跟进操作（`unattended=true`）**立即拒绝（`Deny`）**。
3. **控制等级降级自动撤销（包含降级为 `confirm`、`read`、`off`）**：
   - 当主人将账号的 `assistant_control` 降级为 **`off`**、**`read`** 或 **`confirm`** 时（见 `core.RevokesLeasesOnControlChange` 与 `Space.UpdateAccount`），系统自动批量撤销该账号下所有活跃 `FollowLease`（原因记为 `control_off` / `control_read` / `control_confirm`）。
   - **关于降级为 `confirm` 的对齐说明**：用户显式将账号切回「可代发（逐次确认）」，代表要求该账号所有对话立即回到每次手机确认模式；立即撤销所有活跃租约可杜绝残留租约继续免确认发送，且再次切回 `follow` 时不会意外恢复旧租约。
4. **账号移除自动撤销与清理**：
   - 移除账号但保留聊天记录（`delete_data=false`）时，自动撤销该账号下所有未撤销租约（`revoke_reason = "account_removed"`）；
   - 移除账号并删除聊天记录（`delete_data=true`）时，一并物理删除该账号的租约记录。
5. **手动撤销**：主人可在账号详情页随时手动撤销单条租约或一键撤销该账号的全部租约。

---

## 三、`auto`（Bypass）模式与安全护栏

当主人希望某个个人 Agent 账号允许主助手在在线对话中直接发消息、新开会话或打断时，可将其切为 `auto`（直接放行）。这是**扩展内核**的放行；Persona Hub 仍拥有最终的手机确认决定权。只有 Hub 的 `connector_auto_confirm` 策略匹配，且扩展为这次调用签发并通过单次校验的凭证时，`actions.do` 才会不带卡片执行；否则有在线设备来源的调用会出现普通手机确认卡片，无人值守调用则拒绝。

### 1. 显式二次确认（防误触落盘）

在账号页或配对完成页点选「直接放行」时，**不会立即落盘**，而是先在页面上弹出「确认开启直接放行」二次确认卡片，详细提示风险与四项生效护栏；只有主人在确认卡片上再次点击「确认开启直接放行」并确认弹窗后，才真正写入数据库。在 Persona 对话里开启时，对应的是手机上先后两张确认卡片（见第一节「经 Persona 助手对话修改账号设置」）。

### 2. 四道运行时安全护栏

即便在 `auto`（或持有 `FollowLease` 的 `follow`）模式下，每次写操作仍必须通过以下护栏（实现于 `internal/extension/tools.go` 与 `internal/core/follow.go`）：

1. **额度与冷却预检（Quota Pre-check）**：
   - 发送前检查账号是否存在已知额度耗尽或上游 429 限流冷却（`quotaExhaustedActive`）。若已耗尽，直接拦截并返回预计恢复时间或同步指引，绝不盲发。
2. **未确认发送防护（`LocalUnconfirmed` Guard）**：
   - 发送前通过 `Space.HasUnconfirmedSend` 检查目标会话是否存在状态为 `unconfirmed` 且尚未被远端消息回显的本地发送记录。
   - 若存在未确认消息，立即拦截后续自动发送并提示先调用 `club_agent_read` 或手动同步核对，防止在网络超时或状态不明时重复连发。
3. **单会话突发频率限制（Per-session Burst Rate Limit）**：
   - 按单会话（或新开会话按账号）维护滑动时间窗计数器（`BurstWindowMs = 60s`，`BurstMaxWrites = 5`）。
   - 短时间内高频突发写入达到上限时自动触发 `RATE_LIMITED` 拦截（幂等重试相同 `RequestID` 不重复扣减），防止 Agent 死循环高频刷屏。
4. **完整审计日志（Structured Audit Log）**：
   - 每次权限判定、租约签发/消耗/撤销、`auto` 放行以及护栏拦截均通过 `Space.RecordAudit` 记录结构化审计事件（含时间戳、账号、会话、工具、操作、控制等级、判定结果、租约轮次、护栏原因）。
   - **隐私红线**：审计日志与工具输出（包括 `club_agents_list`）严禁包含 API Key、Token、Cookie 等任何凭据字段。

---

## 四、与 Persona Hub 门禁的分工

### 1. `confirm_always`：硬性确认底线

`persona-extension.json` 中 `club` 连接器的 `confirm_always` 显式覆盖所有需要手机确认或 guarded auto-confirm 的写操作：

```json
"confirm_always": [
  "club_agent_send",
  "club_agent_start",
  "club_agent_interrupt",
  "club_agent_repo_authorize",
  "club_agent_repo_bind",
  "club_agent_action_resolve",
  "club_agent_always_allow_grant",
  "club_drive_bind",
  "club_drive_sync_in",
  "club_drive_pull_out",
  "club_agent_mcp_connect",
  "club_mcp_handoff_resolve",
  "club_mcp_gh_resolve"
]
```

Persona Hub 的 `connector_gate` 先按规则决定 `allow` / `confirm` / `deny`；若命中的是 `allow`，但 action 在 `confirm_always` 里，Hub 会把它重新夹回 `confirm`。因此：

- `{"connector":"*","action":"*","decision":"allow"}` 或任何匹配 `club` 的宽泛 allow 规则，**不能**让 `club_agent_send`、`club_agent_start`、`club_agent_interrupt`、仓库、页内卡片审批、Drive 或 MCP 写操作绕过手机确认。
- `confirm` 级别的账号始终停在手机确认；这正是扩展侧的硬底线，而不是 `actions.do` 里的审计标签。
- `deny` 仍然优先；显式 `confirm` 规则也仍然优先于 guarded auto-confirm。
- **永远强制手机确认（绝不签发 auto-confirm、绝不消耗 `FollowLease`、后台无人值守一律拒绝）的写操作**：
  - **GitHub 仓库授权（`club_agent_repo_authorize`）与频道仓库挂载（`club_agent_repo_bind`）**：在扩展内部 `repos_tools.go` 中也显式锁定为 `Confirm`（绝不标记 `Bypass=true`）。
  - **通用页内权限/命令卡片审批（`club_agent_action_resolve`）**：默认同样每次手机确认。例外只有两个，都要求 Hub 配置覆盖它的 `connector_auto_confirm`：主人显式打开扩展设置「页内命令卡：允许 Persona 助手受控自动审批」（`action_auto_confirm`，默认关）后，通过 Go 侧红线守门的 `run_command` 卡可走 guarded auto-confirm（B 档）；主人打开「页内命令卡：会话一直允许」（`action_always_allow`，默认关）并在手机卡上为某个会话授权了「一直允许」租约后，该会话内通过 `EvaluateAlwaysAllowCard` 判定的研发类卡片可走 guarded auto-confirm（C 档）。见下文「五、页内确认卡」。
  - **开启「一直允许」（`club_agent_always_allow_grant`，以及 `club_agent_action_resolve` 的 `always_allow` 参数）**：每次手机确认，扩展永不为它签发 auto-confirm 令牌，后台 track 一律拒绝。撤销（`club_agent_always_allow_revoke`）刻意**不在** `confirm_always` 里：收回权限不需要确认。
  - **Drive 文件桥写操作（`club_drive_bind` / `club_drive_sync_in` / `club_drive_pull_out`）**：确认卡展示 dry-run 的文件数、总大小与按原因分类的排除统计；后台无人值守轨道一律拒绝（`drive_confirm_always_unattended`），审计记录 `drive_confirm_always` 且绝不 `Bypass`。详见 [drive-bridge.md](drive-bridge.md)。
  - **远端 MCP 连接器引导（`club_agent_mcp_connect`）**：只读检测连接状态、在账号所在电脑的浏览器里打开该 Agent 的连接器设置页，并返回 `state=needs_oauth` 与步骤；绝不点击、填写或索要令牌/密码/Client Secret，不绕过 GitHub 的登录、2FA 或人机验证；暂停的账号不会被操作；后台无人值守轨道一律拒绝（`mcp_confirm_always_unattended`），审计记录 `mcp_confirm_always` 且绝不 `Bypass`。`club_agent_start` / `club_agent_send` 的 `mcp_repos` / `mcp_server` 只在消息末尾附上仓库与唤醒说明，仍走常规写操作门禁。详见 [remote-mcp.md](remote-mcp.md)。
  - **反向 MCP 网关的工作移交（`club_mcp_handoff_resolve`）**：外部 Agent 通过 `ensemble_request_handoff` 只能写入一条待批准记录；扩展用 `assistant.event`（未授权时退回手机提醒）唤醒助手，批准或拒绝只能经由这个工具的手机确认卡。确认卡与 `actions.do` 都会校验 `handoff_fingerprint`（与记录、以及按记录字段重算的值都必须一致），请求在此期间被改动或已处理则拒绝；后台无人值守轨道一律拒绝（`mcp_handoff_confirm_always_unattended`），审计记录 `mcp_handoff_confirm_always` 且绝不 `Bypass`。详见 [mcp-gateway.md](mcp-gateway.md)。
- **严格白名单免打扰放行（`club_agent_action_approve_safe`）**：不放入 `confirm_always`，仅在 Go 侧确定性安全白名单（`core.EvaluateSafePendingActionWith`；默认即严格只读白名单，主人打开 `action_dev_build_whitelist` 后额外接受本地离线构建/测试命令）判定通过（单条只读无副作用命令，禁止任何 shell 注入、管道、重定向、提权、网络外发、删除或敏感凭据路径读取）且页面实时 `card_fingerprint` 校验完全一致时才允许放行；任何不符合白名单的命令都会被直接拒绝（`UNSAFE_ACTION`）并引导走 `club_agent_action_resolve` 手机确认卡。

### 2. Guarded conditional auto-confirm（`connector_auto_confirm`）

只有当 Hub 侧显式配置了匹配的 `connector_auto_confirm` 策略时，`auto` 或持有精确会话租约的 `follow` 才能对 `club_agent_send`、`club_agent_start`、`club_agent_interrupt` 免卡片。策略默认关闭；没有它时，有真实在线设备来源（非空 `origin_device_id`）的调用仍会手机确认；无人值守或没有该在线来源信号的写操作会被拒绝，而不是靠卡片完成。

`manager.json` 示例（按实际安装来源和版本调整）：

```json
{
  "connector_auto_confirm": [
    {
      "name": "Ensemble guarded writes",
      "extension": "personal-agent-club",
      "connector": "club",
      "actions": [
        "club_agent_send",
        "club_agent_start",
        "club_agent_interrupt"
      ],
      "min_version": "0.7.39",
      "max_ttl_seconds": 120
    }
  ]
}
```

协议要点：

1. Hub 只在自身策略、调用者身份、`ConfirmEach`/deny/confirm 规则、重复字段等条件都通过时，在 `actions.describe` 发送 `approval_protocol: "guarded-auto-confirm-v1"`。
2. Ensemble 仅在以下情况返回 `auto_confirm: {token, expires_at}`：账号为 `auto`，或 `follow` 且该 `session_key` 有生效中的精确租约；额度、`LocalUnconfirmed`、突发限流等护栏已通过；写操作是 `club_agent_send` / `club_agent_start` / `club_agent_interrupt`，或（主人打开 `action_auto_confirm` 且卡片通过红线守门时，或主人打开 `action_always_allow`、该会话有生效中的「一直允许」租约且卡片通过 `EvaluateAlwaysAllowCard` 时）`club_agent_action_resolve` 的 `allow`。`confirm`、仓库工具、Drive 工具、`club_agent_mcp_connect`、`club_mcp_handoff_resolve`、`OpManage` 永不签发。
3. token 只存在进程内存中，短时有效（本版本 60 秒），并与 `(action, 原始 args 字节, account, session, lease, control level, operation)` 绑定；单次使用，用完即删，不记日志、不落盘。
4. `actions.do` 带 `approval_mode: "auto_confirm"` 与 `approval_token` 时，扩展重新校验绑定和当前权限；任何过期、重放、参数变化、会话不匹配、租约失效或等级降级都会直接报错，不会降级成卡片，也不会执行写入。
5. `follow` 只在 auto-confirm 被接受时消耗一轮租约；普通手机确认的写入不消耗租约。后台 follow 也必须有有效 auto-confirm 凭证，否则拒绝。
6. 仓库授权/绑定（`club_agent_repo_authorize`、`club_agent_repo_bind`）、Drive 写操作（`club_drive_*`）、远端 MCP 引导（`club_agent_mcp_connect`）与反向 MCP 网关的工作移交（`club_mcp_handoff_resolve`）继续每次强制手机确认，不参与 auto-confirm；`OpManage` 永远仅限主人。

## 五、页内确认卡（Run Command 等）：事件唤醒、A 档白名单、B 档受控自动审批与 C 档会话一直允许

Gemini 任务、Muse 等页面弹出「Run Command / Allow · Don't allow」卡片时，会话进入 `waiting`，扩展用 `ensemble.waiting`（`assistant.event`）唤醒派活的那个 Persona 对话（未授权事件时改为手机提醒）。

### 1. 唤醒去重：按「等待轮次」

`gcf1_` 卡片指纹只哈希会话、卡片类型与命令正文（命令为空时才含标题与提示），与浏览器端 `__cardFingerprint` 逐位一致，继续用作点击前的防 TOCTOU 校验。唤醒去重不再跨轮次记忆该指纹：

- 同一轮 `waiting` 中同一张未处理卡片只报一次（重启后读持久化状态，仍不重复）。
- 会话离开 `waiting` 后再次进入，只要出现新一轮的迹象（期间有 `club_agent_send` / `club_agent_start` / 卡片被处理，会话活动时间前进，或离开 `waiting` 超过 2 分钟），即便是同一条命令（例如在另一个仓库里再次请求 `./gradlew check assembleDebug --offline --no-daemon`）也会重新唤醒。
- 仅仅是状态同步抖动（同一张卡离开又回来，其间无任何活动）视为同一轮，不刷屏。
- 每轮首次都会实时读卡；卡片的提示文字（prompt）、标题或选项变了而命令相同（指纹相同）时，按内容摘要判为新卡片，也会重新唤醒。

### 2. 谁能处理卡片

| 调用来源 | `club_agent_action_resolve`（手机确认） | `club_agent_action_approve_safe`（确定性白名单） | 受控自动审批（B 档令牌） |
|---|---|---|---|
| 有在线设备来源（`origin_device_id`） | 按档位：`confirm`/`follow`/`auto` 可发起 | 按档位 | `auto`，或该会话生效中的 `follow` 租约 |
| 事件唤醒的对话轮次（无设备来源，有 `conversation_id`，非后台 track） | **可以发起手机确认卡**，主人确认后执行；`off`/`read`、暂停账号、租约不符照旧拒绝 | 按档位（同在线） | `auto`，或开启了后台跟进（`allow_background`）的 `follow` 租约 |
| 后台 track（cron / scheduled / job / subtask…）或不在任何对话里 | 拒绝（无人能确认手机卡） | 仅 `follow` + 后台租约 | 仅 `follow` + 后台租约 |

`actions.do` 在没有令牌时，只会在 Hub 已让主人在手机上确认之后被调用（该动作在 `confirm_always` 里），所以事件唤醒轮次发起手机卡不会绕过确认。

### 3. A 档：本地离线构建/测试确定性白名单（`action_dev_build_whitelist`，默认关）

关闭时，`EvaluateSafeCommand` / `EvaluateSafePendingAction` 与原严格只读白名单逐位一致（有单测对比）。打开后 `core.EvaluateDevBuildCommand` 只额外接受下面这一种形态：

```
[cd <安全本地目录> && ][白名单环境变量=值 ...] <构建/测试命令>
```

- 环境变量白名单：`JAVA_HOME`、`ANDROID_HOME`、`ANDROID_SDK_ROOT`、`GRADLE_USER_HOME`、`GOPATH`、`GOCACHE`、`GOMODCACHE`、`RUSTUP_HOME`、`CARGO_HOME`（必须是绝对路径、无 `..`、无敏感路径），`NODE_ENV`、`CI`、`LANG`、`LC_ALL`、`TZ`、`NO_COLOR`（短纯文本），`GOPROXY=off`、`GOTOOLCHAIN=local`。`LD_*`、`DYLD_*`、`PATH`、`GIT_*`、`BASH_ENV`、`ENV`、`IFS`、`PYTHONPATH`、`NODE_OPTIONS`、`JAVA_TOOL_OPTIONS`、`_JAVA_OPTIONS`、`GRADLE_OPTS`、`RUBYOPT`、`PERL5OPT`、各类 `*_PROXY`、`GOFLAGS`、`CC` 等一律硬拒绝，其他未列名变量也拒绝。
- 最多一个 `cd <dir> &&`：目录无元字符、无 `..`、无 `~`、非敏感路径、非系统目录（`/`、`/etc`、`/usr/bin` …）。第二个 `&&`、`||`、`;`、`|`、`>`、`<`、反引号、`$()`、括号、通配符、换行一律拒绝。
- 命令：`./gradlew`（必须带 `--offline`；任务只限 `check`、`test`、`test*UnitTest`、`assemble`、`assembleDebug`、`lint`、`lintDebug`、`compile*`、`ktlintCheck`、`detekt`、`spotlessCheck`、`build` 等及 `:module:` 前缀；`publish*`、`upload*`、`release*`、`install*`、`clean` 等拒绝；`--init-script`、`-I`、`-P`、`-D`、`--project-prop`、`--scan`、`-b` 等拒绝，未知参数拒绝），`go test` / `go vet` / `go build`（`-toolexec`、`-exec`、`-overlay`、`-o`、`-ldflags` 等拒绝，`-mod` 只允许 `readonly`/`vendor`），`npm`/`pnpm`/`yarn test`（不带其他参数），`pytest` / `python -m pytest`（`-p`、`-c`、`--rootdir` 等拒绝），`cargo test` / `cargo check`（`--config`、`-Z`、`--manifest-path` 等拒绝）；`cd`/环境变量前缀后面也可以是原有的严格只读命令（如 `git status`）。
- 依然拒绝 URL、远端推送、删除、改权限与凭据路径。**风险**：构建和测试会运行该项目自己的代码（Go/Cargo 缺依赖时可能按锁文件拉取），只对你信任的仓库开启。

### 4. B 档：`club_agent_action_resolve` 接入 `guarded-auto-confirm-v1`（`action_auto_confirm`，默认关）

`actions.describe` 只有在以下条件**全部**满足时才返回 `auto_confirm`（`ac1_` 一次性令牌，60 秒，绑定动作与原始参数字节、账号、会话、档位、操作与租约）：

1. 主人打开了扩展设置 `action_auto_confirm`；
2. Hub 传入 `approval_protocol: "guarded-auto-confirm-v1"`（即 `manager.json` 的 `connector_auto_confirm` 覆盖 `club_agent_action_resolve`）；
3. `decision` 为 `allow`，并且是页面卡片（不是回复文本里的选项）；
4. 实时读到的卡片 `card_fingerprint` 与参数一致；
5. 通过 `core.EvaluateActionAutoConfirmRedline` 不可绕过红线：只限 `run_command`；`confirm_action`（登录、Google OAuth、权限授权）和 `choice` 卡永远人工；命令为空、超长、多行、控制字符、除单个 `cd … &&` 外的任何 shell 结构一律拒绝；`sudo`/`su`/`doas`、`rm`/`rmdir`/`dd`/`mkfs`/`diskutil`/`chmod`/`chown`/`kill`/`killall`/`pkill`/`launchctl`/`systemctl`/`iptables`/`pfctl`、`curl`/`wget`/`ssh`/`scp`/`sftp`/`rsync`/`nc`/`ncat`/`telnet`/`ftp`、`git push`/`reset`/`clean`/`checkout --`、`gh`、`docker run`、`kubectl apply`/`delete`、`env`/`printenv`/`security`/`keychain`、内联代码解释器（`bash -c`、`python -c`、`node -e`、`xargs`…）、publish/upload/deploy、URL、敏感路径（`.ssh`、`.aws`、`.kube`、`.gnupg`、`.env`、`token`、`secret`、`key`、`persona/manager.json`…）以及白名单外的任何环境变量（`LD_*`、`DYLD_*`、`PATH`、`GIT_SSH_COMMAND`…）；
6. 档位：见上表（`auto`，或该会话生效中的 `follow` 租约；无设备来源时 `follow` 需要 `allow_background`）。

任一条件不满足都不签发令牌，回落为手机确认卡（审计 `action_confirm_always`，原因里带 `auto_confirm_withheld:<原因>`）；后台 track 拿不到令牌则直接拒绝。

`actions.do` 带令牌时：原子消费令牌（过期、重放、参数改变一律报错，不降级成卡片），再次校验账号/会话/档位/租约、开关仍开启、`decision=allow`，实时重读卡片并核对指纹与红线，`follow` 消耗一轮租约，然后才点击（浏览器内点击前还会再核一次 DOM 指纹）。成功时审计 `Guard=action_auto_confirm`、`Verdict=allow`、`Bypass=true`、`Reason=guarded_auto_confirm_redline_clear`（含租约 ID/轮次）；被拒时审计 `action_auto_confirm_rechecked` / `action_auto_confirm_redline`。令牌从不写入日志或审计。

Persona Hub `manager.json` 配置样例（**风险提示**：打开后，通过红线的命令卡由助手自行判断放行，不再经你过目；红线挡不住项目自身构建/测试代码里的行为。只给你信任的账号设为 `auto` 或开跟进租约）：

```json
{
  "connector_auto_confirm": [
    {
      "name": "Ensemble guarded writes and command cards",
      "extension": "personal-agent-club",
      "connector": "club",
      "actions": [
        "club_agent_send",
        "club_agent_start",
        "club_agent_interrupt",
        "club_agent_action_resolve"
      ],
      "min_version": "0.7.54",
      "max_ttl_seconds": 120
    }
  ]
}
```

### 5. C 档：会话「一直允许」（`action_always_allow`，默认关）

Gemini 任务 / Muse 的长会话里，研发命令卡（`adb … | grep …`、`ADB=… ./gradlew …`、页内中文说明 + 反引号命令的 `confirm_action` 卡）会一张接一张地弹。B 档红线把管道、重定向、非白名单环境变量和所有 `confirm_action` 一律硬拦，所以这些卡每一张都要上手机。C 档让主人对**一个会话**（可选：整个账号）显式授权「一直允许」，之后该会话内通过更宽但仍有硬红线的判定器的研发卡，免手机确认放行。

**授权（只能在手机卡上）**

- 总开关：扩展设置 `action_always_allow`（默认关）。关着时已有租约全部不起作用，`always_allow` 参数与 `club_agent_always_allow_grant` 直接报错。
- 两种入口，都在 `confirm_always` 里、扩展永不签发令牌、后台 track 拒绝：
  1. `club_agent_action_resolve` 增加可选参数 `always_allow`（对象 `{scope, ttl, max_turns, account_wide, note}`；也可传 `true` 表示仅当前会话，或直接传作用域字符串）。手机卡在原有命令正文、指纹之外写明「同时开启一直允许」的范围与不覆盖的红线；主人确认后先按指纹点击 Allow，成功后签发租约（`granted_via=club_agent_action_resolve`）。只能与页面卡片的 `decision=allow` 一起用。
  2. `club_agent_always_allow_grant`（参数同上，加 `session_key` / `account_id`）：不点卡片，只开租约。
- **与 Persona 侧审批卡「一直允许」的对接**：Persona 在 `club_agent_action_resolve` 的手机审批卡上提供「一直允许」按钮时，应以**同一组参数加上 `always_allow`** 重新 `actions.describe`（摘要随之包含授权范围，令牌与原始参数字节绑定，不会串用），主人确认后以同样参数 `actions.do`。之后同会话的卡片由 Hub 的 `connector_auto_confirm`（`actions` 含 `club_agent_action_resolve`，与 B 档相同配置）接受扩展签发的令牌即可免卡；Hub 保留最终决定权。

**租约（`store.AlwaysAllowLease`，SQLite 表 `agent_always_allow_leases`，ID 前缀 `aal_`）**

| 作用域 `scope` | 含义 | 约束 |
|---|---|---|
| `session`（默认） | 当前会话 | 自动加 24 小时上限（`ttl` 可更短）；不能用于账号级 |
| `ttl` | 指定时长 | 必须给 `ttl`，1 分钟～30 天（如 `30m`、`8h`、`7d`） |
| `turns` | 指定次数 | 必须给 `max_turns`（1～1000），可另加 `ttl` |
| `until_revoked` | 一直有效直到撤销 | 不能带 `ttl` / `max_turns`；账号级默认此作用域 |

- 字段：`lease_id`、`account_id`、`session_key`（空 = 账号级 `account_wide`）、`scope`、`created_at`、`expires_at`（0 = 不过期）、`max_turns`（0 = 不限）、`used_turns`、`granted_via`、`revoked_at` / `revoke_reason`、`note`；状态实时推导为 `active` / `expired` / `exhausted` / `revoked`。
- 同一会话（或同一账号的账号级）新租约会把旧的标记为 `replaced`；会话自己的租约优先于账号级租约。
- `used_turns` 只在带令牌的 `actions.do` 被接受时**原子递增**（SQLite 单语句条件 `UPDATE … RETURNING`；同一 `request_id` 重试不重复扣）。
- 账号降到 `off` / `read` 时自动撤销（`control_off` / `control_read`）；降到 `confirm` 保留（C 档本就可在 `confirm` 下用）；移除账号时撤销或随数据删除。

**判定器 `core.EvaluateAlwaysAllowCard`（比 B 档宽，硬红线不变）**

- `run_command`：允许最多 6 段 `&&`（含 `cd <安全目录>`）、每段最多 6 级 `|` 管道，管道后级只能是只读文本过滤器（`grep`/`egrep`/`fgrep`/`rg`/`head`/`tail`/`wc`/`sort`/`uniq`/`cut`/`tr`/`column`/`jq`/`nl`/`tac`/`cat`）；重定向只允许 `2>&1` 类合流与写 `/dev/null`；`$`、反引号、反斜杠、`$()`、括号、花括号、未加引号的通配符、`~`、`#`、`!`、`;`、`||`、`&`、`<`、写文件的 `>` 一律拒绝。
- 常规环境变量前缀（最多 12 个，如 `ADB=…`、`ANDROID_SERIAL=…`、`JAVA_HOME=…`）：值只能是普通路径/单词字符；`LD_*`、`DYLD_*`、`PATH`、`GIT_*`、`NODE_OPTIONS`、`*_PROXY` 等危险变量，以及名字含 `TOKEN`/`SECRET`/`PASSWORD`/`CREDENTIAL`/`API_KEY`/`AUTH`/`COOKIE`/`SESSION`/`*_KEY` 的凭据类变量一律拒绝。
- `adb`：允许 `devices`、`shell`/`exec-out`、`logcat`、`install`、`pull`、`bugreport`、`get-state` 等；`adb shell …` 的设备端命令按同一规则再判一次（禁止 `su`、`rm`、`reboot`、`setprop`、`svc`、`run-as`、`pm uninstall/clear/grant/revoke`、`settings put/delete`、交互式 `adb shell` 等）；`uninstall`、`root`、`remount`、`reboot`、`sideload`、`push`、`connect`、`tcpip`、`forward`、`reverse`、`-H`/`-P` 一律拒绝。
- `confirm_action`：只有卡片说明里用反引号（行内或 ``` 代码块）给出命令、最多 3 条且**每条**都通过上面的命令判定，并且说明文字（去掉命令后）不涉及登录、OAuth、授权、账号、凭据、密码、令牌、支付/购买/订阅（中英文关键词）时才放行；没有命令的确认卡永远人工。`choice` 卡永远人工。
- **不可绕过的硬红线（与 B 档共用同一份 `redlineArgv`）**：登录/OAuth/账号授权（任意程序的 `login`/`logout`/`auth`/`oauth`/`token` 等参数）、`sudo`/`su`/`doas` 提权、`rm`/`dd`/`chmod`/`kill` 等破坏性命令、`git push`（含 `--force`）/`reset`/`clean`、`curl`/`wget`/`ssh`/`scp`/`rsync`/`gh`/`aws` 等联网与外发、publish/upload/deploy、包管理器安装与发布、`docker run`、`kubectl apply`/`delete`、内联代码解释器、`env`/`printenv`/`security` 等凭据探测、URL、`.ssh`/`.aws`/`.env`/`token`/`secret`/`persona/manager.json` 等敏感路径。
- 同时修补了 B 档：`adb` 现在在共享红线里按上面的 adb 规则判定（此前 `adb shell su …`、`adb shell rm …`、`adb uninstall …` 能通过 B 档红线）。

**放行流程（复用 B 档令牌 / TOCTOU 管线，不新增绕过 Hub 的通道）**

1. `actions.describe`：B 档能签发时照旧；否则在 `action_always_allow` 开启、Hub 协商了 `guarded-auto-confirm-v1`、`decision=allow`、页面卡片、非后台 track、有覆盖本会话的生效租约、实时卡片指纹一致且通过 `EvaluateAlwaysAllowCard` 时，签发绑定该租约 ID 的 `ac1_` 一次性令牌（档位 `confirm` / `follow` / `auto` 均可）。审计 `Guard=action_always_allow_offered`（`LeaseID`、`Mode`、`Card` 摘要）。任一条件不满足则回落手机卡，原因里带 `always_allow_withheld:<原因>`。
2. `actions.do`：原子消费令牌并复核账号/会话/档位；复核总开关、`decision`、非后台；重读租约（仍覆盖本会话且 `active`）、实时卡片指纹与判定器；然后原子扣一轮；最后点击（浏览器内点击前再核一次 DOM 指纹）。
3. 审计：成功为 `Guard=action_always_allow`、`Verdict=allow`、`Bypass=true`、`LeaseID` / `LeaseUsed` / `LeaseMax`、`Mode`（`run_command` / `confirm_action_command`）、`Card`（如 `run_command: adb shell dumpsys battery | grep level`，最长 160 字）、`Reason=always_allow_<scope>:always_allow_dev_command`；被拒为 `action_always_allow_rechecked`（`fingerprint_mismatch`、`always_allow_redline:<原因>`、`lease_revoked` / `lease_expired` / `lease_exhausted`、`owner_opt_in_off` …）。授权与撤销分别审计 `always_allow_granted` / `always_allow_revoked`。令牌从不写入日志或审计。

**查询与撤销（一键、无需确认、立即生效）**

- `club_agent_always_allow_list`（只读工具）：按 `session_key` / `account_id` 过滤，默认只列生效中的，`include_inactive=true` 看历史。`club_agent_action_inspect` / `club_agent_read` 的 `pending_action.always_allow` 也会给出该卡在租约下的判定。
- `club_agent_always_allow_revoke`（写操作，不在 `confirm_always`）：`lease_id` / `session_key`（只撤该会话自己的租约）/ `account_id`（该账号全部，含账号级）/ `all=true`。
- 命令行（扩展或 serve 运行中也可用；撤销直接对 `club.db` 发一条 `UPDATE`，扩展每次判定都实时查库）：

```
personal-agent-club always-allow list [-account ID] [-session KEY] [-all] [-json]
personal-agent-club always-allow revoke (-lease aal_… | -session KEY | -account ID | -everything) [-reason TEXT]
```

**风险提示**：打开后，租约覆盖的会话里通过判定的研发命令由助手自行审查放行，不再经你过目；红线挡不住项目自身构建/测试代码里的行为，`adb install` 会把本地构建装到连接的设备上。只对你信任的仓库和设备开启，用完可一键撤销。

English summary: card wake-ups are now de-duplicated per waiting round (the same command asked again in a later round wakes the conversation again; a prompt change under the same `gcf1_` fingerprint counts as a new card). Event-woken assistant turns may raise the phone card for `club_agent_action_resolve`; explicit background tracks may not. Two owner opt-ins, both off by default: `action_dev_build_whitelist` (tier A: deterministic local offline build/test whitelist for `club_agent_action_approve_safe`) and `action_auto_confirm` (tier B: `club_agent_action_resolve` joins `guarded-auto-confirm-v1`, gated by the Go red-line filter `EvaluateActionAutoConfirmRedline`, one-use tokens re-checked against the live card in `actions.do`, and audited without the token). Add `club_agent_action_resolve` to the hub's `connector_auto_confirm.actions` as shown above to let the hub accept those tokens.

Tier C, session always-allow (`action_always_allow`, off by default): the owner grants an `aal_` lease for one session (or, with `account_wide`, one account) only on a phone card — via the new optional `always_allow` argument of `club_agent_action_resolve` (Persona's "always allow" on its approval card re-describes the same arguments plus `always_allow`) or via `club_agent_always_allow_grant` (in `confirm_always`, never auto-confirmed). Scopes: `session` (capped at 24 h), `ttl` (1 m–30 d), `turns` (1–1000), `until_revoked`. While a lease is active, `club_agent_action_resolve(allow)` offers a `guarded-auto-confirm-v1` token bound to the lease ID for cards that pass `core.EvaluateAlwaysAllowCard`: `&&` chains and `|` pipelines into read-only filters, `2>&1` / `/dev/null` redirections, ordinary env prefixes such as `ADB=…`, `adb` with device-side commands judged recursively, and `confirm_action` cards whose backticked commands all qualify and whose text mentions no sign-in/OAuth/account/credential/payment. The hard red lines are shared with tier B and never lift (sign-in/OAuth, `sudo`, destructive commands, `git push` incl. `--force`, network/upload, credential paths and variables). `actions.do` re-checks the lease, the live fingerprint and the filter, atomically counts one turn, then clicks; every auto-allow is audited with the lease ID, mode and a card digest. Leases are listed with `club_agent_always_allow_list` and revoked at once, without confirmation, with `club_agent_always_allow_revoke` or `personal-agent-club always-allow revoke`; switching an account to `off`/`read` revokes them. This change also makes tier B judge `adb` device commands (previously `adb shell su …` passed its red lines).
