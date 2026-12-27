# 云端机器（Persona 的 cloud_hosts）

有些服务会给账号配一台云端电脑。Ensemble 把它们作为云服务器提供给 Persona 的「机器」页：列出机器、显示状态、打开原页面。接口由 Persona 定义，见 [machine-cloud-ops.md](https://github.com/nwverse/persona/blob/main/docs/design/machine-cloud-ops.md)。

只查看。列出和查看不会发消息、起任务、唤醒机器或占用套餐用量，也没有开机、关机和删除。对话、派活和跑命令仍在 Ensemble 原来的页面，需要的确认不变。

## 接入的服务

| 贡献 id | 一台机器是什么 | 读哪些接口 |
| --- | --- | --- |
| `cursor` | 一个 Cursor 云端 Agent 的虚拟机。保存的环境是模板，不算机器 | `GET /v1/agents`、`/v1/agents/{id}`、`/v1/agents/{id}/runs/{runId}`、`/v1/environments`、`/v1/environments/{id}` |
| `grok-bot` | 一个 Grok 账号的电脑。同账号的多个 Bot 共用这一台，只列一次 | `GetSandBoxRunState`（桌面客户端使用的接口，没有公开文档） |

其他服务没有接入。新增一家要同时改清单里的 `cloud_hosts` 和 `internal/extension/cloud_hosts.go` 的 `cloudHostProviders`，并实现 `provider.MachineReader`。

## 状态

服务没有明说的，一律报 `unknown` 并在 `state_detail` 写原因。

| Cursor | 状态 |
| --- | --- |
| Agent 为 ACTIVE，最近一次运行为 RUNNING 或 WAITING_FOR_BACKGROUND_WORK | `running` |
| Agent 为 ACTIVE，最近一次运行为 CREATING | `starting` |
| Agent 为 ACTIVE，但最近一次运行已结束或没读到 | `unknown` |
| IDLE（官方：机器可能已休眠或存成快照） | `unknown` |
| ARCHIVED | 不列出。已关联电脑的仍可查询，报 `unknown` |
| 跑在自己机器上的 Agent（`env.type` 为 `pool` 或 `machine`） | 不列出 |

| Grok Bot | 状态 |
| --- | --- |
| running、ready、active | `running` |
| starting、booting、creating、resuming | `starting` |
| pausing、suspending、stopping | `stopping` |
| paused、sleeping、suspended、hibernated | `stopped`，注明已休眠 |
| stopped、off | `stopped` |
| 其他或没有返回 | `unknown` |

Grok Bot 的电脑画面只能在它的应用里看，「打开原页面」打开的是 [Grok 控制台的 Grok Bot 页](https://grok.com/dashboard/grok-bot)。Ensemble 不提供唤醒。

## 规则

- 每家最多列 50 台，按最近使用排序。Cursor 按创建时间分页，所以先读最多 5 页（500 个）再排序。没列全时 `partial` 为真。
- Cursor 机器的名称是「环境 · 系统 · 编号末 8 位」。不用任务标题：没有起名时 Cursor 会按提示词生成标题，等于把对话内容交出去。
- 系统取自环境保存的配置。环境在机器创建后改过的，会注明是环境现在的设置。
- 结果在内存里保留 30 秒。服务返回 429 后，在它要求的时间内（没说就 1 分钟，最长 10 分钟）不再请求，手动刷新也一样。
- 同一个登录接入两次只列一次。暂停的账号不请求。一个账号失败不影响其他账号；全部失败才报错。
- 凭据只在 Ensemble 里使用。返回值没有凭据、邮箱、标题、提示词、回复和服务返回的原文，链接由编号拼出，不用服务返回的地址。

## 和扩展 cursor-cloud 的分工

扩展 `cursor-cloud` 管 Cursor 任务，不提供 `cloud_hosts`。Cursor 的机器只由 Ensemble 列出，同时装两个扩展也不会重复。

## 兼容

`cloud_hosts` 从 Persona 构建 202611270000 开始提供，低于本扩展原有的最低版本，所以没有提高下限，也没有新增权限和网络地址。
