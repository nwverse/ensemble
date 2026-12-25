# Ensemble 云电脑验收指南

从「我的 AI 助手」或「设置 → 扩展 → Ensemble → 账号」打开已接入的账号，进入「云电脑」。页面只列出本账号已同步且可见的会话，每页 20 条。暂停或授权失效时先在账号页恢复。原任务链接使用提供方官网，打开后请先看登录的是哪个账号。切换登录态或继续运行可能改变环境、权限和费用。

## 0.7.71 启动前核对

「账号 → Cursor Cloud」显示的是下一次新任务的目标。旧任务的系统不会随设置改变。一次配置只选择一个目标。先在 Cursor 为每个系统单独保存一个有明确平台、无仓库覆盖且构建已生效的环境。再在扩展设置里同时选择「启动目标系统」和「已保存的环境名称」。切换时两项一起核对。未指定系统沿用 macOS，未指定环境名禁用启动。Ubuntu 必须在保存的配置中明确写为 ubuntu，不能从默认 Linux 镜像推断。Windows Beta 可能是 Server 版本。

在账号页点「只读检查系统和构建」。通过后，在本人确认卡上核对系统、名称及费用。Cursor 的创建接口按 env.type=cloud 与 env.name 选择托管环境，创建时没有按系统或 VM ID 锁定的参数。若确认后环境发生变化，取消并重查。检查不能保证计费状态。仅允许用套餐时，先看官方用量、额外消费上限及当前模型是否包含在套餐中，证据不足就不发送。账户与平台确认不能代替设备审批。

## 选择入口

| 入口 | Ensemble 可以做什么 | 仍需在原应用核实 |
| --- | --- | --- |
| Cursor Cloud，包括 GitHub @cursor 和 Slack @Build | 用完整 bc- ID 定位已同步任务，打开原任务，按需读取 agent、最新运行和媒体统计 | 原帖中的发起人、实际执行和计费身份、仓库权限、客机系统、桌面是否可用 |
| ChatGPT Dots | 打开原 Dot，查看缓存中的系统自报 | 确认目标为 Cloud，分别检查浏览器、云电脑操作与网络权限 |
| ChatGPT Work | 打开原任务，查看缓存中的系统自报 | 确认实际执行的是 Work Cloud，检查工作区限制 |
| ChatGPT Codex | 打开原编码任务，查看缓存中的系统自报 | 查看当前执行位置、选用的工作区和可用工具。链接含 local 不能单独判定执行位置 |
| ChatGPT 聊天 | 打开原对话核对网页操作 | 仅在原产品提供时查看浏览器截图或接管。普通聊天不提供本面板的系统检查 |
| Grok Bot | 找到原会话，按提示在原应用右侧打开电脑预览，查看缓存中的系统自报 | 同一用户的多个 Bot 共用文件和登录态，独立屏幕不能隔离秘密 |

OpenAI API 的[托管浏览器](https://developers.openai.com/api/docs/guides/agents-api/tools/computer-use)和[托管沙箱](https://developers.openai.com/api/docs/guides/agents-api/environments/openai-hosted)有独立的项目和执行环境。这一版没有调用它们，也没有导入已有 ChatGPT 网页会话、Cookie、浏览器控制链接或凭据。打开页面不启动任务，不自动向机器人发消息，不申请桌面权限，不创建 Persona 机器。既有账号的后台同步及其自身权限不变。

## ChatGPT 桌面与 WebShell

- 在 Standalone「统一对话」选择已同步的 Codex、Work 或 Dots 任务，点「桌面与 WebShell」。右栏按账号和任务编号打开对应的 ChatGPT 原页。请先核对原页的登录账号和环境。任务提供「桌面」时，可在原页展开并按需获取控制权。普通聊天没有此入口。
- 如需边聊边看，在同一浏览器打开原任务的桌面或已授权的 WebShell，返回 Ensemble 点「选择标签页预览」，只选对应标签页。整个标签页（含聊天、通知以及之后导航到的内容）都可能可见。请自行核对来源，切换页面、登录或输入敏感信息前停止共享。浏览器没有提供可靠的任务身份，画面不会计入机器在线或已配对。
- 预览仅在本机播放，无音频、录制、上传或键鼠转发。切换任务、切换桌面与 WebShell、关闭面板、按 Esc 或收到账号停用状态都会停止预览。停止预览不会结束原任务或关闭远端终端。浏览器不支持标签页共享时直接使用原站。需要安全上下文（HTTPS 或本地回环）且浏览器允许共享。整屏、窗口和无法确认类型的来源均不展示。
- 要交互式 WebShell，在 Persona 扩展「Ensemble → 账号 → 云电脑 → 任务 → 打开远端终端入口」配置已授权的独立 SSH 目标。目标按账号共用，可能与原任务完全无关。核对主机、连接方式和编号末八位，再由主人确认打开。ChatGPT 任务链接不含 SSH 地址。没有独立目标时，只在原桌面提供终端且获准时直接操作。
- 离线验收可运行 `go run ./cmd/personal-agent-club serve -demo -listen 127.0.0.1:7655 -socket none`，通过启动时的本地链接打开「Codex · 桌面预览」。演示数据不打开 ChatGPT。选择无敏感内容的测试标签页，核对动态更新、放大、关闭与再次授权。安装 Playwright 和 Chromium 的测试环境也可执行 `node scripts/test-task-desktop.cjs`，使用模拟媒体流验证拒绝、延迟授权与撤权等路径。

## Cursor 只读核查

1. 打开 Cursor Cloud 账号。若仅独立插件已登录，请由主人在 Ensemble 的官方密钥输入框独立授权。不要从其他扩展读取或转发密钥。
2. 选择已有任务，或在「查找已有任务」中仅填入原帖里的完整 agent ID，选择来源。找不到时先核对账号、团队、归档情况和同步记录。不会自动开另一台机器。来源标签只在当前页保留，不能用于切换身份。Slack 默认团队服务账号可与每条消息的审批、MCP 连接和计费身份不同。
3. 点「只读查询运行和制品」。按顺序读取 GET /v1/agents/{id}、有最新运行时的 GET /v1/agents/{id}/runs/{runId}，以及 GET /v1/agents/{id}/artifacts。读取上限 12 秒，无轮询。保存结果时记下 UTC 时间、agent ID、run ID 和各自状态。IDLE 可能已休眠，ARCHIVED 可意味着过期。没有 run ID 就没有可归因的运行。
4. 图片和视频按非空文件扩展名统计。缺少列表显示为不可用，返回空列表才显示 0。制品可跨运行保留。早于运行开始的媒体直接排除，其他媒体仍需在原任务按内容、时序和运行记录交叉核验。不会自动下载文件或展示路径、签名地址和原始返回。
5. 对已有工具和环境继续使用 [macOS 预检](cursor-cloud.md)。只有从正在使用的客机观察到 Darwin 和 arm64 才能记录 Apple Silicon。仅凭任务名、构建配置或 Bot 入口无法判断。

## 只读客机检查

确认所选云电脑允许打开终端后，可手动运行一行，无需网络或安装。

```sh
os=$(uname -s)
if [ "$os" = Linux ] && grep -Eq '^ID="?ubuntu"?$' /etc/os-release 2>/dev/null; then os=Ubuntu; fi
printf 'ENSEMBLE_OS_V1 %s %s\n' "$os" "$(uname -m)"
```

Windows PowerShell 使用以下检查。

```powershell
if ([Environment]::OSVersion.Platform -eq 'Win32NT') { "ENSEMBLE_OS_V1 Windows " + [Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant() }
```

如选择通过已有任务执行，先核对费用和权限，仅要求返回原样单行。页面只匹配已同步末条助手消息中的严格格式，识别 Ubuntu、Linux、Darwin 或 Windows 以及相应架构。回复包含额外文字、附件、截断或有新消息时不显示旧结论。手动终端输出无需粘进对话。自报可能是模拟或旧结果，不能证明在线、桌面可控或已配对。

## 在目标 Hub 接入两台独立设备

- 每个 agent 记录完整 ID，核对客机上 Ubuntu 的 /etc/os-release 或 Windows 的系统版本。只在对应系统验收，先通过公网 HTTPS 确认 Hub 身份。未经认证返回 401 不代表 WSS 已连通。配对前可用 [link-check](private-hub.md) 在云机上做无凭据检查。
- Ubuntu 用 Linux 流程。检查 systemd 用户服务可用性，无法常驻时不承诺重连。Windows 使用官方 Link 托盘和用户计划任务，核对是否允许后台运行。参考 [Link](https://github.com/nwverse/persona/blob/main/docs/operations/link.md) 和 [Windows](https://github.com/nwverse/persona/blob/main/docs/operations/windows.md)。
- 每台分别使用独立的短效配对流程。若只支持把配对材料放入 URL 查询或命令行，停止并等待合适的保密输入方式。不要共享凭据、持久化包含配对信息的环境快照或自动审批。卸载前先由主人在目标 Hub 撤销对应设备。
- 回滚到 0.7.70 或更早版本前，清空环境名并移除新增的 cursor_cloud_platform 配置键，避免旧版本忽略选定系统。既有账号不必重建。

## 一轮验收与回退

- 先记录触发入口、身份角色、费用来源、运行时限和目标。原帖无权查看时填「未知」。查账只看提供方账单，不根据模型用量猜测虚拟机是否免费。
- 在云浏览器中只打开无敏感信息的公开帮助页，确认页面内容或截图。浏览器权限禁用、截图缺失、授权过期三种情况分开记录。在提供方桌面用现有应用完成无害动作，并记录屏幕来源。上述任一项都不能替代 Persona 桌面验收。
- 机器配对单独由主人在已核实的目标 Hub 和官方 Persona Link 完成。核对公开域名、显示实例和可信身份信息。若不同实例共用标识，或不能隔离同时运行的 Agent 对凭据的访问，先停止。配对材料不得出现在命令行、模型、URL 查询、构建、录屏或日志中。保留原有 Access、ACL、网络及系统权限边界。
- 自然空闲后分别记录提供方运行状态、桌面可用性、Persona Machines 在线状态和恢复延时。授权允许时正常恢复，确认原设备身份及重连，最后从 Persona 操作一次无敏感信息的窗口。勿用自动点击、刷新或常开窗口保活。凭据过期或换机后停止，避免反复提交。
- 录屏仅保留允许公开的操作。屏蔽登录、配对、访问链接、账号、聊天内容和密钥。各段分别标注提供方窗口、Simulator、Persona 桌面和录制时间。缺少实操的阶段保留为未验。
- 离开面板即可停止查看。新功能没有常驻进程或数据迁移。补丁可在原应用基线上先用 git apply --reverse --check 核对后再由维护者回退。已授权的设备另行通过主人端撤销。

## 参考

[Cursor 入口](https://docs.grok.com/build/agents-window/cloud-agent) · [Slack 身份和费用](https://docs.grok.com/build/agents-window/integrations/slack) · [公开 v1 接口](https://docs.grok.com/build/agents-window/cloud-agent/api/endpoints) · [虚拟机生命周期](https://docs.grok.com/build/agents-window/cloud-agent/security) · [Grok Bot 电脑](https://docs.grok.com/grok-bot/computer-and-apps) · [ChatGPT 云浏览器](https://help.openai.com/en/articles/20001280-using-cloud-browser-in-chatgpt) · [Dots 与 Work Cloud 权限](https://help.openai.com/en/articles/20001554-managing-dots-in-chatgpt-workspaces)

## Cursor Cloud、Grok Bot 和 Muse 的 Persona Link 接入

参见[夺舍计划 RFC](https://github.com/nwverse/ensemble/issues/156)。仅在当前 Hub 核对记录。旧的自定义名称不会自动迁移。

1. 在「账号 → 云电脑」选已同步的会话，核对账号、任务和原电脑。仅操作本人拥有且供应商允许接入的机器。Cursor 使用账号和完整 Agent ID 匹配。恢复任务可能换机，须核实原机后再操作。Grok Bot 的不同 Bot 共用账号电脑，各自有独立屏幕，配对一次即可。Muse 以会话为匹配范围，无法从会话判断底层虚机是否共用，已有机器请用原条目。
2. 先在同一助手的「机器」页查重。没有对应机器时，回会话复制机器编号，在「机器 → 添加电脑」选择原机系统，粘贴为名称。配套 Web 版本会按该编号申请添加，已有编号会提示返回。旧客户端如生成了不同编号或添加了数字后缀，请停止并核对。移除重加账号后，任务的生成编号会变。原机已按旧编号登记时不必重新配对，按下文绑定旧编号。
   原机已在「机器」页但编号不同时，不必改名或重新配对。在任务页「使用已有机器」填入它的机器编号，核对 Hub 返回的名称和状态后绑定。只接受当前 Hub 中已由主人确认的机器，任务自己的登记已存在时不提供，同一台机器不能绑定到两个账号。Grok Bot 的绑定对同账号的所有 Bot 生效，Muse 和 Cursor 按会话绑定。不能填写另一个账号任务的生成编号，那个账号已暂停、已移除或任务已隐藏时也一样。同一供应商账号移除后重新添加，可以填写它以前的生成编号，前提是移除时保留了聊天记录。Muse 只能识别浏览器所在的电脑，还要求移除前后有同一个侧边会话。选了「移除并删除所有聊天记录」就无法确认旧编号属于谁，会拒绝绑定，需要在「机器」页移除旧登记后重新配对。绑定只保存对应关系，不发放凭据；解除绑定不会撤销机器。账号暂停或任务已隐藏时，可在该账号的「云电脑」列表解除全部绑定。绑定的机器被移除或重新等待确认时，页面提示停下核对。
3. 仅在原机允许安装和运行 Link 时，使用 Persona 自带的私密配对流程。不要把配对信息发送到聊天、日志或工单。由主人核对原机与编号，确认加入。编号只能匹配 Hub 记录，无法独立证明供应商物理机器身份。任何不一致都应拒绝。
4. 在「查看连接」观察 Link 在线、待确认、节点未就绪及断线。仅在该页每 30 秒读取 Hub，返回后停止。页面会记下本次查看期间的断线和恢复，用时从首次看到断线算到首次看到恢复。登记消失或重新等待确认时，页面提示停下核对，之后显示在线也不撤下，核对后返回并重新进入才重新开始。Hub 不提供设备身份，在两次刷新之间换机并重新确认时，页面无法发现，仍须核实原机。按[官方 Link 指南](https://github.com/nwverse/persona/blob/main/docs/operations/link.md)在授权环境使用可用的系统服务。系统服务负责重连，原机休眠、重置、失去权限或不支持常驻服务时不能保证在线。恢复原机后复用原登记。撤销时在 Persona「机器」移除授权，并在原机停用 Link。移除 Ensemble 账号不会卸载独立服务。
5. [Grok Bot 原应用](https://docs.grok.com/grok-bot/computer-and-apps)在会话右侧提供电脑预览。这里没有浏览器直连或模拟活动。Muse 的实时桌面与运行状态未验证。网页端仅在 Persona 自己的机器页提供屏幕入口且主人已授权时使用该入口。

### WebShell 回归

使用获准的独立 SSH 目标。核对页面显示的目标和确认框的末八位，再确认连接。SSH 登录用户拥有的权限适用于这次交互，输入不会逐条审批。变更地址后，旧入口应失效。关闭终端再重连应回到确认页。关闭不会保证远端后台作业退出。没有授权 SSH 地址时请用已确认的 Persona 机器入口或供应商原应用。

自动化使用 SDK 测试宿主、模拟供应商和只回显文本的伪终端。真人验收需检查真实原机的 Link 安装许可、机器列表、批准与拒绝、断网恢复、撤权，以及原应用的桌面预览。不要为验收新增付费任务。
