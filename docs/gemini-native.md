# Gemini 直连（`gemini_native`）

`gemini_native` 用 Gemini App 自己的原生协议（gRPC over HTTP/2，`robinfrontend-pa.googleapis.com` 的
`/assistant.mobile.robin.RobinService/ProcessQuery`）收发消息：纯 Go，不开浏览器、不要 Gemini.app、也不需要另起常驻进程。
协议、模型模式和生图做法来自 [gemini-app2api](https://github.com/ShawTim/gemini-app2api)（MIT，v1.15.0，ShawTim），
按 Ensemble 的 Provider / 凭据保险箱 / PAC 扩展的边界重写，只取一次普通对话需要的那部分。

它和另外两个 Gemini 入口互不影响：

| | `gemini_tasks` | `gemini_app` | `gemini_native` |
| --- | --- | --- | --- |
| 走哪条路 | 已配对电脑浏览器里的 gemini.google.com | 这台 Mac 上的 Gemini.app（GeminiDock 辅助程序） | 直连 Gemini App 原生协议 |
| 需要什么 | Persona Hub + `browser.run` | macOS + 辅助功能授权 | 一份 Google 登录凭据 |
| 会话 | 网页上的对话 / 任务（远程计算机） | 任务模式 + 项目文件夹 | 临时对话，Ensemble 保存上下文 |
| 适合 | 任务模式、跑命令、MCP | 本机文件夹里干活 | 纯问答、联网、生图、批量 |

## 风控提示（先读）

**这不是 Google 公开的接口。** Google 可能限流、要求验证，甚至停用使用它的账号。

- 请优先用**副号**或**家庭组里的小号**，不要用你的主账号。
- 多个账号放进同一份凭据时会**轮流**用；某个账号额度用完或登录失效，会自动**歇着**，别的账号接着干。
- 每条消息都是**临时对话**（`temporary chat`），不会留在 Google 账号的 Gemini 记录里。
- 回答必须来自你选的模型：被降级（resolved mode、attribution、fallback、downgrade reason 任一不符）就报
  `MODEL_UNAVAILABLE`，不会把别的模型的回答当成它的。
- 验证账号（`Verify`）只刷新令牌、读 userinfo，**从不跑模型**，不产生额度消耗。

## 怎么接上

1. **拿到登录凭据。** Ensemble **不内置**任何 Google OAuth 客户端（上游 `oauth-client-defaults.mjs` 里那组从官方客户端
   取来的 client_id / client_secret 和 18 个大范围 scope，我们不再分发）。凭据要你自己提供，三种写法都认：
   - 一个账号：`{"client_id":"…apps.googleusercontent.com","client_secret":"…","refresh_token":"…"}`
   - 多个账号（最多 8 个）：`{"client_id":"…","client_secret":"…","accounts":[{"label":"副号1","refresh_token":"…"},…]}`
   - 已经在用 gemini-app2api：直接粘贴它的 `state.json`。只会取 `profile`（clientId / clientSecret / scopes）和启用的
     `accounts[].refreshToken`；它的网关 API key 等其它内容一律丢弃。

   独立运行 `serve` 时，也可以把客户端放进环境变量 `PERSONAL_AGENT_CLUB_GEMINI_NATIVE_CLIENT_ID` /
   `PERSONAL_AGENT_CLUB_GEMINI_NATIVE_CLIENT_SECRET`，凭据里就只需要 `refresh_token`。
2. **添加账号。** Persona 里打开「我的 AI 助手 › 添加账号 › 粘贴密钥 › Gemini 直连」，把 JSON 粘进去。页面上会先给出上面的风控提示。
3. **保存方式。** 凭据只在添加时提交一次，存进 Ensemble 的加密保险箱（AES-256-GCM）。第一次同步时会把它改写成只含
   `client_id / client_secret / scopes / accounts[].refresh_token / account` 的最小形式（`PinCredential`，compare-and-put）。
   access token 只在内存里缓存，日志、错误、`%v` / `%#v` 都不会带出任何令牌（单测覆盖）。

## 模型

每次发送都可以传 `model`（`club_agent_send` 的 `model`，或账号默认模型），名字、ID、别名都认，不区分大小写：

| ID | 名称 | 原生模式 | 说明 |
| --- | --- | --- | --- |
| `gemini-neon`（默认） | Gemini 4 Neon | ModeCategory 3，thinking 2 | 512K 上下文 |
| `gemini-carbon` | Gemini 4 Carbon | 8，thinking 2 | 需 Google AI Pro / Ultra |
| `gemini-hydrogen` | Gemini 4 Hydrogen | 1，thinking 2 | 快 |
| `gemini-neon-search` | Gemini 4 Neon · 联网 | 3 + 原生工具（字段 15 = 0） | Google 搜索 / YouTube |
| `nano-banana` | Nano Banana 生图 | 1，thinking 0 + 生图能力 1/374/579 + message tree | 这条消息就是画图要求 |

Nano Banana 生成的图片在 `lh3.googleusercontent.com/gg-dl/…` 上，只有这个账号的 OAuth 令牌能取：Ensemble 只对严格匹配
这个主机和路径的 https 地址带令牌下载（`=s0` 原图、拒绝重定向、≤20 MiB、校验图片魔数），以 0600 存进媒体目录（Persona
里是扩展数据目录下的 `gemini-native/`），回答里以 `attachment`（`kind: image`，`name` 为本机路径）给出，和 `gemini_app` 一致。
其它主机的图片地址一律不取。

## 多账号与冷却

- 轮询：同一份凭据里的账号按顺序轮流接每一轮（round robin），跳过在歇着的账号。
- 只有 Google **明确拒绝**这一轮（HTTP 429 / gRPC `RESOURCE_EXHAUSTED`、回答里的额度降级 2/3/6/8、令牌被拒）时才换下一个账号重试；
  一旦这一轮可能已被接收（连接中断、回答被降级、被拒答、读不懂的回答），就**绝不**再发给别的账号，结果按「未确认」或拒绝处理。
- 冷却（内存中）：额度用完 1 小时（按模型）；预算偏低 5 分钟（按模型）；429 按 `Retry-After`，没有则 10 分钟（按模型）；
  登录被拒 30 分钟（整个账号；换了新的 refresh token 就是新账号）。令牌被拒先强制刷新一次再试。
- 所有账号都在歇着时，发送直接以 `RATE_LIMITED` 拒绝，并带上最早恢复的时间（`RetryAfter`），不会去碰任何账号。

## 不照搬的部分

- 不内置上游的第一方 OAuth client_id / secret 和超大 scope 集合（drive、calendar、cloud-platform…）。
- 不做 OpenAI 兼容网关、管理后台、API key 管理、admin 控制台、Pi / OpenCode / OpenClaw 扩展：Ensemble 自己就是入口。
- 不做调用方工具（caller tools）协议、Deep Think（thinking 3）、smart model selection（auto 模型）。
- 不自动接受 Gemini 服务条款（上游需显式开关）；不读取 `GetUserStatus` 订阅层级（未来可作为只读额度来源）。
- 不做服务端续聊（continuation handle）：Ensemble 保存上下文，这样多账号轮询不会串会话。
- 参考图上传（`push.clients6.google.com` resumable upload）暂不接：Ensemble 的发送目前不带附件；请求编码已支持 blob 引用，
  有了附件入口再接。
