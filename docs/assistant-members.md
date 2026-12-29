# Ensemble 的账号当 Persona 助手

这里说的是「主助手」：账号自己来当你的助手，由它回答你。它和「助手指挥」（让 Persona 助手去用这个账号）是两个开关，互不影响。
代码：`internal/runtime`（连接 Persona 的 `runtime.sock`），`internal/provider/assistant_fit.go`（按能力判断），
`internal/extension/accounts.go`（开关和同意）。

## 开启

1. 在「我的 AI 助手」打开账号，把「主助手」设为开启。第一次会先说明哪些内容会离开这台电脑，点「我明白，同意开启」才生效。
   旧版本里已经开启、但没有同意过的账号，需要再开一次。
2. 到 Persona 的「设置」里，在「发现的本机工具」打开它。Persona 默认不启用自动发现的工具。
3. 在助手对话的模型选择里选它。默认助手不变。

每个账号有自己的一条连接（`Fleet`）。Persona 只认一条连接自己的那个 launcher 能当助手，开对话时也不说要哪个 launcher，
所以多个账号不能共用一条连接。关闭、暂停或移除账号会断开它的连接，不再发送任何内容。

## 网页类账号没有的能力怎么处理

| 缺少的能力 | 处理 |
| --- | --- |
| 系统提示 | Persona 的规则和背景放在第一条消息前面一起发，上限 8 KB。它不一定照做，所以权限从不依赖它是否听话 |
| 工具调用 | 回复整条就是一个 `<persona-tool-call>` 且工具在给出的列表里，才当作请求。每次都弹 Persona 确认卡，只对这一次有效 |
| 流式输出 | 不能边写边看，写完一次显示 |
| 是否写完 | 没有状态的，最后一条回复后安静几秒算写完 |
| 停止 | 不能打断的，只是不再等，并撤回还没回答的确认卡 |
| 独立对话 | 只有一个聊天的，几个 Persona 对话共用上下文，同一时间只允许一个在等回复 |
| 图片 | 拒绝整条消息，不会只发文字 |

回复是外部内容。夹在正文里的调用、自称已获授权的话、没有给出的工具，都只当文字。拒绝、超时、问不到、连接断开都算不同意；Persona 在「完全自主」档替你答的放行也不算，只认你本人在卡上的同意。
Persona 的只读模式下不提供工具。

登录失效、需要真人验证、浏览器忙或等太久，会在对话里说明原因。消息不会自动重发，也不会转给别的助手。
Ensemble 重启后，对话保留最近 200 条，继续用原来的聊天；重启时还没等到的回复会注明。
对话记录存在扩展数据目录的 `runtime-state-<账号>.json`，权限 0600。

Cursor Cloud 走另一条路，上面两张表里关于流式、停止、图片和重启的说法对它不适用，见 [cursor-cloud-assistant.md](cursor-cloud-assistant.md)。

## 哪些账号可以

由账号所属服务声明的能力决定（`provider.FitAssistant`，`internal/providers/builtin_caps_test.go` 逐个核对）。

| 账号 | 能否当主助手 | 工具 | 报告是否写完 | 能从 Persona 停止 | 每个对话独立 |
| --- | --- | --- | --- | --- | --- |
| Dot（ChatGPT Dots） | 能 | 逐次确认 | 否 | 否 | 否 |
| Grok Bot | 能 | 逐次确认 | 是 | 否 | 否 |
| Claude Duet、Muse、Gemini Agent、Cue、Muse2API、Gemini（native） | 能 | 逐次确认 | 否 | 否 | 否 |
| Claude 聊天 / Cowork / Code、ChatGPT 工作 / 聊天 / Codex、Gemini 任务、AI Studio | 能 | 逐次确认 | 否 | 否 | 是 |
| Gemini.app（macOS） | 能 | 逐次确认 | 是 | 是 | 是 |
| Groq | 能 | 直接调用，对外操作按 Persona 规则确认 | 不适用 | 否 | 否 |
| Cursor Cloud | 能，只用不绑仓库的云端 Agent（[说明](cursor-cloud-assistant.md)） | 逐次确认 | 是 | 是 | 是 |

「能」是按能力判断的结果。除 Dot 和 Cursor Cloud 用模拟服务走通外，其余没有逐个用真实账号验证。
