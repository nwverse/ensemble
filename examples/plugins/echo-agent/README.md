# echo-agent

Ensemble 智能体插件的参考实现：一个虚构的服务，每条回复都是把收到的消息原样回显（`echo: <text>`）。状态只保存在内存里。第三方写插件时可以直接复制它。

The reference Ensemble agent plugin: a made-up service that answers every message with `echo: <text>`. State lives in memory only. Copy it to start your own plugin.

## 构建 / Build

```sh
go build -o echo-agent .
```

## 安装 / Install

把 `echo-agent` 和 `plugin.json` 放进同一个目录：

Put `echo-agent` and `plugin.json` in one directory:

- 扩展 / the extension: `<extension data dir>/plugins/echo-agent/`
- 命令行 / the CLI: a directory listed in `PERSONAL_AGENT_CLUB_PLUGINS`

`plugin.json`:

```json
{"protocol":"ensemble-plugin","name":"echo_agent","command":"./echo-agent"}
```

## 绑定账号 / Pair an account

在 Ensemble 里添加 Echo Agent 账号，凭据填任意以 `echo-agent-` 开头、至少 16 个字符的文本，例如 `echo-agent-xxxxxxxx`。每个凭据都是一个独立账号，有两个会话：`main`（可发送）和 `notes`（只读）。

Add an Echo Agent account in Ensemble with any credential that starts with `echo-agent-` and is at least 16 characters long, such as `echo-agent-xxxxxxxx`. Each credential is its own account, with two sessions: `main` (takes messages) and `notes` (read-only).

消息里含 `#fail` 会被拒绝（`ECHO_REFUSED`），含 `#unconfirmed` 会被保存但返回未确认，用来试验 Ensemble 的处理。

A message containing `#fail` is refused (`ECHO_REFUSED`); one containing `#unconfirmed` is stored but answered as unconfirmed, to try how Ensemble handles both.

## 协议 / Protocol

见 / see [docs/plugins.md](../../../docs/plugins.md) 和 / and the `pluginsdk` package.
