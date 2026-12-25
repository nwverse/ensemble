# Cursor Cloud 当 Persona 助手

在 Persona 的模型选择里选 Cursor Cloud 账号，就能和它多轮对话。每个 Persona 对话对应一个 Cursor 云端 Agent，后面的消息在同一个 Agent 上继续。
这和[派活](cursor-cloud.md)是两条路：派活仍要已保存的环境和启动前检查，聊天消息走不到那里。

代码：`internal/provider/assistant_chat.go`（接口）、`internal/provider/cursorcloud/chat.go`（请求和流）、`internal/core/assistant_chat.go`（同意和凭据）、
`internal/runtime/chat.go`（对话）。测试用的模拟接口在 `internal/provider/cursorcloud/cursortest`。

## 开启

默认关闭，默认助手不变，也不需要先设置 Cursor 云端环境。步骤同[其他账号](assistant-members.md#开启)。第一次开启时，页面会说明这些，同意后才生效：

- 你说的话和 Persona 附带的背景会发到 Cursor 云端，保存在你的 Cursor 账号里。
- 每条消息都让云端 Agent 运行一次，消耗 Cursor 用量，可能产生费用。你同意的工具把结果发回去，也算一次。
- 云端 Agent 在自己的机器上直接运行命令、访问网络，不经过 Persona 确认卡。它碰不到你的电脑。

## 发给 Cursor 的内容

| 请求 | 带什么 |
| --- | --- |
| 新开对话 `POST /v1/agents` | `agentId`（本机先生成）、`name`（固定为 Persona）、`prompt`、`mode`、`autoCreatePR: false`；账号设了默认模型时带 `model` |
| 后续消息 `POST /v1/agents/{id}/runs` | `prompt`、`mode` |

不带 `repos`、`env`、`envVars` 和 `mcpServers`。Persona 的令牌、本机地址和 API Key 都不进请求正文。`prompt` 里是 Persona 的背景、可用工具的名字和说明、你的话和图片。
Persona 只读模式下 `mode` 是 `plan`，并且不提供工具。

## 各种情况怎么处理

| 情况 | 处理 |
| --- | --- |
| 边写边看 | 读 Cursor 的事件流，断线后用 `Last-Event-ID` 接着读。流过期或读不了时，改为定时查这次运行的状态 |
| 是否写完 | 以 Cursor 给出的最终状态为准：完成、出错、已停止、已过期。没见过的状态当作还在运行 |
| 停止 | 取消这一次运行，已写出的部分留在对话里。不确定消息有没有送达时，先只读查找，找到就取消。没能确认停下就会说明，不会当作已停下 |
| 关闭对话 | 也会停止。没能确认停下时，第一次关闭会说明原因并保留对话；再关闭一次就会关掉，Ensemble 在一天内继续尝试停止它，重启后也继续 |
| 忙 | 上一条没写完，或你在 Cursor 里也在用这个 Agent：不发送，提示等它写完 |
| 图片 | 一次最多 5 张，每张 15 MB，PNG、JPEG、GIF、WebP。有一张不合要求就整条不发 |
| 重启、退出、暂停或关掉账号 | 再次启动或开启后，重新读取没看完的回复，之后在同一个 Agent 上继续。当时正要用的工具不会执行 |
| 结果不明 | 请求发出前先存下对话编号。没收到答复时只读查找，不重发、不再开一个。查不到的消息一直按「未确认」回报，再重试也不会发。新开对话一直查不到时，这个 Persona 对话不再发送，需要新建对话 |
| 等太久 | 30 分钟后不再等，但云端没有停。下次发消息先看它写完没有，按停止仍能停下 |
| Key 失效、套餐不含、没有权限、用量到上限、请求太频繁、模型不可用、Agent 已删除 | 分别说明原因，不重发，也不转给别的助手 |

工具和其他账号一样：回复整条是一个工具请求时，每次弹确认卡，拒绝、超时、断开都算不同意。确认卡打开期间暂停账号或关掉「主助手」，再点同意也不会执行。

## 限制

- Cursor 没有系统提示字段。Persona 的规则随第一条消息一起发，它不一定照做。
- 只有和账号在同一个进程里的桥接能用：Persona 扩展，或 `runtime -standalone`。连到另一个 `serve` 进程的 `runtime` 不会列出 Cursor Cloud。
- Persona 和 Ensemble 之间一次最多传 16 MB，几张大图加起来会先碰到这个限制。
- 消息加背景最多 20000 字，超出的部分会截断并注明。
- 关掉「主助手」后不再发送任何内容，但已经在运行的那一次不会被取消，要先按停止。
- 你在 Cursor 里自己用同一个 Agent，那些运行不会显示在这里，也不会被停止。只有一种情况分不清：消息没收到答复的那几秒里，你恰好也在 Cursor 里发了消息，可能把那边的运行当成这条消息的。

## 套餐、空闲、模型和计费

2026-12-25 查 Cursor 官方文档的结果：

| 问题 | 结果 |
| --- | --- |
| 要什么套餐 | 云端 Agent 需要 Premium 及以上、Teams、Enterprise 或旧版付费套餐，Free 和 Plus 不含（[云端 Agent](https://docs.grok.com/build/agents-window/cloud-agent)）。不绑仓库有没有额外要求：没查到 |
| 怎么算不绑仓库 | 创建时同时省略 `repos` 和 `env`（[接口定义](https://docs.grok.com/build/agents-window/cloud-agents-openapi.yaml)） |
| 空闲后怎样 | 对话记录默认一直保留，企业可以设期限；环境快照 30 天不活动后删除（[安全与网络](https://docs.grok.com/build/agents-window/cloud-agent/security-network)）。机器多久休眠、空闲是否计费、快照删除后不绑仓库的 Agent 能否继续：没查到 |
| 能用哪些模型 | 云端 Agent 只开放一部分模型，以 `GET /v1/models` 返回的为准。这里用账号页设的默认模型，没设就用 Cursor 的默认。对话开始后换默认模型，只影响新对话 |
| 怎么计费 | 按所选模型的价格消耗套餐用量，首次使用时 Cursor 会要求设消费上限。不绑仓库是否有不同价格：没查到 |

## 以后要不要用 MCP（只是方案，没有实现）

Cursor 的 `mcpServers` 能让云端 Agent 直接调用工具，不必写成文字。现在不用，因为云端连得上的只能是公网地址，而且要把一份凭据交给 Cursor。要做的话，至少需要：

1. 每个对话一份单独的短期凭据，只能用列出的工具，关闭对话就作废，不能是 Persona 自己的令牌。
2. 每次调用仍在 Persona 弹确认卡，由本机执行，云端只收到结果。
3. 单独的开关和单独的同意说明。

[反向 MCP 网关](mcp-gateway.md)可以作为起点，实现前需要另外评审。

## 用真实账号试跑

会产生用量，请由账号主人操作：

1. 在 Cursor 设好消费上限，新建一个测试用 API Key。
2. 在 Ensemble 添加 Cursor Cloud 账号，打开「主助手」，读完说明后同意；在 Persona「设置」的「发现的本机工具」里打开它。
3. 新建对话，选 Cursor Cloud，发「只回答：你好」。到 Cursor 网页确认多了一个名为 Persona 的 Agent，没有仓库。
4. 再发一条，确认还在同一个 Agent 里，并且记得上一条。
5. 发一个要写很久的问题，看到文字逐步出现后断网十秒再恢复，确认没有缺字和重复。再发一次，中途按停止，到 Cursor 确认已取消。
6. 让它写到一半时重启 Ensemble，确认回复会补上，Cursor 里没有多出新的 Agent。
7. 发一张图片。再让它用一个 Persona 工具，先拒绝一次，再同意一次。
8. 在 Cursor 撤销这个 Key，再发一条，确认提示 Key 失效。最后关闭「主助手」，删除测试 Agent。
