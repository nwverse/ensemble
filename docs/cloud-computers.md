# Ensemble 云电脑验收指南

从「我的 AI 助手」或「设置 → 扩展 → Ensemble → 账号」打开已接入的账号，进入「云电脑」。页面只列出本账号已同步且可见的会话，每页 20 条。暂停或授权失效时先在账号页恢复。原任务链接使用提供方官网，打开后请先看登录的是哪个账号。切换登录态或继续运行可能改变环境、权限和费用。

## 选择入口

| 入口 | Ensemble 可以做什么 | 仍需在原应用核实 |
| --- | --- | --- |
| Cursor Cloud，包括 GitHub @cursor 和 Slack @Build | 用完整 bc- ID 定位已同步任务，打开原任务，按需读取 agent、最新运行和媒体统计 | 原帖中的发起人、实际执行和计费身份、仓库权限、客机系统、桌面是否可用 |
| ChatGPT Dots | 打开原 Dot，查看缓存中的系统自报 | 确认目标为 Cloud，分别检查浏览器、云电脑操作与网络权限 |
| ChatGPT Work | 打开原任务，查看缓存中的系统自报 | 确认实际执行的是 Work Cloud，检查工作区限制 |
| ChatGPT Codex | 打开原编码任务，查看缓存中的系统自报 | 查看当前执行位置、选用的工作区和可用工具。链接含 local 不能单独判定执行位置 |
| ChatGPT 聊天 | 打开原对话核对网页操作 | 仅在原产品提供时查看浏览器截图或接管。普通聊天不提供本面板的系统检查 |
| Grok Bot | 找到原会话，按提示在原应用右侧打开电脑预览，查看缓存中的系统自报 | 同一用户的多个 Bot 共用文件和登录态，独立屏幕不能隔离秘密 |

OpenAI API 的[托管浏览器](https://developers.openai.com/api/docs/guides/agents-api/tools/computer-use)和[托管沙箱](https://developers.openai.com/api/docs/guides/agents-api/environments/openai-hosted)有独立的项目和执行环境。这一版没有调用它们，也没有导入已有 ChatGPT 网页会话、Cookie、浏览器控制链接或凭据。新增页面不启动任务，不自动向机器人发消息，不申请桌面权限，不创建 Persona 机器。既有账号的后台同步及其自身权限不变。

## Cursor 只读核查

1. 打开 Cursor Cloud 账号。若仅独立插件已登录，请由主人在 Ensemble 的官方密钥输入框独立授权。不要从其他扩展读取或转发密钥。
2. 选择已有任务，或在「查找已有任务」中仅填入原帖里的完整 agent ID，选择来源。找不到时先核对账号、团队、归档情况和同步记录。不会自动开另一台机器。来源标签只在当前页保留，不能用于切换身份。Slack 默认团队服务账号可与每条消息的审批、MCP 连接和计费身份不同。
3. 点「只读查询运行和制品」。按顺序读取 GET /v1/agents/{id}、有最新运行时的 GET /v1/agents/{id}/runs/{runId}，以及 GET /v1/agents/{id}/artifacts。读取上限 12 秒，无轮询。保存结果时记下 UTC 时间、agent ID、run ID 和各自状态。IDLE 可能已休眠，ARCHIVED 可意味着过期。没有 run ID 就没有可归因的运行。
4. 图片和视频按非空文件扩展名统计。缺少列表显示为不可用，返回空列表才显示 0。制品可跨运行保留。早于运行开始的媒体直接排除，其他媒体仍需在原任务按内容、时序和运行记录交叉核验。不会自动下载文件或展示路径、签名地址和原始返回。
5. 对已有工具和环境继续使用 [macOS 预检](cursor-cloud.md)。只有从正在使用的客机观察到 Darwin 和 arm64 才能记录 Apple Silicon。仅凭任务名、构建配置或 Bot 入口无法判断。

## 只读客机检查

确认所选云电脑允许打开终端后，可手动运行一行，无需网络或安装。

```sh
printf 'ENSEMBLE_OS_V1 %s %s\n' "$(uname -s)" "$(uname -m)"
```

如选择通过已有任务执行，先核对费用和权限，仅要求返回原样单行。页面只匹配已同步末条助手消息中的严格格式，识别 Linux 或 Darwin 和 x86_64、arm64、aarch64。回复包含额外文字、附件、截断或有新消息时不显示旧结论。手动终端输出无需粘进对话。自报可能是模拟或旧结果，不能证明在线、桌面可控或已配对。

## 一轮验收与回退

- 先记录触发入口、身份角色、费用来源、运行时限和目标。原帖无权查看时填「未知」。查账只看提供方账单，不根据模型用量猜测虚拟机是否免费。
- 在云浏览器中只打开无敏感信息的公开帮助页，确认页面内容或截图。浏览器权限禁用、截图缺失、授权过期三种情况分开记录。在提供方桌面用现有应用完成无害动作，并记录屏幕来源。上述任一项都不能替代 Persona 桌面验收。
- 机器配对单独由主人在已核实的目标 Hub 和官方 Persona Link 完成。核对公开域名、显示实例和可信身份信息。若不同实例共用标识，或不能隔离同时运行的 Agent 对凭据的访问，先停止。配对材料不得出现在命令行、模型、URL 查询、构建、录屏或日志中。保留原有 Access、ACL、网络及系统权限边界。
- 自然空闲后分别记录提供方运行状态、桌面可用性、Persona Machines 在线状态和恢复延时。授权允许时正常恢复，确认原设备身份及重连，最后从 Persona 操作一次无敏感信息的窗口。勿用自动点击、刷新或常开窗口保活。凭据过期或换机后停止，避免反复提交。
- 录屏仅保留允许公开的操作。屏蔽登录、配对、访问链接、账号、聊天内容和密钥。各段分别标注提供方窗口、Simulator、Persona 桌面和录制时间。缺少实操的阶段保留为未验。
- 离开面板即可停止查看。新功能没有常驻进程或数据迁移。补丁可在原应用基线上先用 git apply --reverse --check 核对后再由维护者回退。已授权的设备另行通过主人端撤销。

## 参考

[Cursor 入口](https://docs.grok.com/build/agents-window/cloud-agent) · [Slack 身份和费用](https://docs.grok.com/build/agents-window/integrations/slack) · [公开 v1 接口](https://docs.grok.com/build/agents-window/cloud-agent/api/endpoints) · [虚拟机生命周期](https://docs.grok.com/build/agents-window/cloud-agent/security) · [Grok Bot 电脑](https://docs.grok.com/grok-bot/computer-and-apps) · [ChatGPT 云浏览器](https://help.openai.com/en/articles/20001280-using-cloud-browser-in-chatgpt) · [Dots 与 Work Cloud 权限](https://help.openai.com/en/articles/20001554-managing-dots-in-chatgpt-workspaces)
