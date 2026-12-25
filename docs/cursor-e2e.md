# Cursor 云 Agent 端到端验证

派 Cursor Cloud 任务时可选「做端到端验证」。云 Agent 会在自己的云电脑上运行改动、录屏或截图，并推送分支，把步骤和结果写进 PR 描述。Ensemble 随后只读检查有没有本轮的截图或录屏，并显示 Agent 自报的结果，不核对画面内容。资料查阅日期为 2026-12-25 UTC。

## 研究结论

直接复用 Cursor 自带的桌面操作、录屏和制品存储。Ensemble 只负责提要求，再检查证据属于哪一轮，不需要再做录制工具，也没有使用 Capture 的代码或素材。

### Codex Capture 怎么做

| 项目 | 查到的内容 | 出处 |
| --- | --- | --- |
| 用途 | 可选插件。为运行中的应用截图、做前后对比或录短视频 | [官方帮助][help] |
| 手动触发 | 在 Codex 对话里提到 @Capture 并说明要展示什么 | [官方帮助][help]、[官方代码审查文档][review] |
| 从 PR 触发 | 打开有可见变化的 PR 后可能主动询问。代码审查的 Summary 里可能出现 Record a demo | [官方帮助][help]、[官方代码审查文档][review] |
| 自动录制偏好 | 每次询问、总是录制、从不询问。总是录制时，分享前仍要本人看过 | [官方帮助][help]。默认值为「每次询问」只见于[第三方实测][sulat] |
| 放进 PR | 先在本地检查，再让 Codex 附到 GitHub PR 或 GitLab MR。附件链接可能在私有仓库之外也能打开 | [官方帮助][help] |
| 录制工具 | 自带录制和剪辑工具 Cirro，Linux 上录 X11 屏幕 | 仅[第三方实测][sulat] |

第三方文章列出八个技能。[另一篇报道][arex]列出的名称与此一致，但也有[报道][alpha]只写了三个。

| 技能 | 分工 |
| --- | --- |
| plan-demo | 只写演示步骤或镜头清单 |
| capture-screenshot | 截图、标注和前后对比 |
| capture-demo-video | 录制应用或屏幕 |
| create-demo-video | 剪辑，加字幕、缩放和隐私遮挡 |
| share-demo-video | 发到 GitHub、GitLab 或指定位置 |
| offer-pr-demo | 打开 PR 后，有可见变化时询问是否录制 |
| check-auto-capture | 读取自动录制偏好 |
| cirro-setup | 检查录制工具是否就绪 |

没查到的部分：

- 官方帮助和文档没有列出八个技能，也没有提到 Cirro 和 X11。插件页的内容需要在应用内加载，未能核对。
- 没有找到 Cirro 的公开源码、许可，或上传 PR 附件的具体接口。第三方实测也没有测试上传。

### Cursor 自带什么

Cursor 文档现在跳转到 docs.grok.com，页面里的产品名混用 Cursor 和 Grok Build。

| 能力 | 官方说明 | 这里怎么用 |
| --- | --- | --- |
| 桌面操作 | 每个云 Agent 有独立虚机和完整桌面，可用鼠标、键盘和浏览器。[能力页][cap] | 直接复用 |
| 截图、录屏 | Agent 会生成截图、视频和日志引用来展示工作。[能力页][cap] | 直接复用。录制工具、分辨率和时长上限没有查到 |
| 制品 | 按 Agent 保存，跨运行保留。接口返回路径、大小和更新时间，下载地址 15 分钟有效。[接口文档][api] | 只读列表，不下载 |
| 嵌进 GitHub PR 描述 | 由 **Post artifacts to GitHub** 设置决定。[能力页][cap] | 由用户选择 |
| 用户接管桌面 | 可以随时接管，再交还给 Agent。[能力页][cap] | 需要时在 Cursor 里操作 |

能力页把这个设置写成需要自行开启。但 2026-12-25 查看实际设置页，下拉只有 Default、Post artifact 和 Link only 三项，各项没有单独说明。**默认行为页面未写明，没有完全关闭的选项。**

官方说明，嵌进 PR 描述的图片和视频使用很长且难猜的网址，**无需登录就能查看**。Link only 放的链接是否需要登录，页面没有写明。

### 是否额外收费

云 Agent 按所选模型扣套餐用量，与编辑器里的 Agent 相同（[云 Agent 说明][usage]）。云 Agent 需要 Premium 及以上、Teams、Enterprise 或符合条件的旧套餐。

计费文档没有列出虚机、录屏或制品存储的单独价格，也没有写明它们免费。验证会多用模型用量，因为 Agent 要运行应用、看截图并操作桌面。第三方模型在 X 订阅上从预付余额扣费。

两种情况会更贵：

- 旧的按次计费套餐里，云 Agent 始终走 Max Mode，按模型的 API 价格另加 20%，再折算成包含的请求数，一次任务不只算一次请求（[云 Agent 说明][usage]、[旧按次计费套餐][legacy]）。
- Grok 4.7 500k 版的输入、缓存读取和输出单价都是普通版的两倍（[模型和定价][price]）。

## 使用

1. 网页端：在「新建任务」里选择 Cursor 账号并检查环境，勾选「做端到端验证」，再确认启动。默认不勾选。
2. 助手端：调用 club_agent_start 时传 verify: true。确认卡会写明要录屏或截图、推送分支和备好 PR 描述，并提醒可能要点 Create PR，以及媒体链接可能无需登录就能查看。其他账号传这个参数会被拒绝。
3. 任务结束后，打开「账号 → 云电脑 → 任务」，点「只读查询运行和制品」。

附加的要求固定在 [proof.go](../internal/provider/cursorcloud/proof.go)，每次派活生成一个新编号。Ensemble 自身不推送代码，也不修改 PR。autoCreatePR 仍为关闭，因为官方没有说明它开出的是不是草稿。2026-12-25 试跑时，云 Agent 因此没有直接开出 PR，只备好了标题和描述，需要用户在 Cursor 任务页点 **Create PR**。中文界面的按钮是「创建草稿 PR」，默认选中草稿。

## 结果怎么判断

以下条件全部满足时，显示「Agent 自报通过，有本轮截图或录屏（内容未核对）」。

- 最新运行就是这次派活启动的那一轮，并且状态为 FINISHED。
- 至少有一个非空的图片或视频，文件名带本次编号，更新时间不早于这一轮的开始时间。
- 这一轮最终回复的最后一行写着本次编号和 PASS。

| 情况 | 显示 |
| --- | --- |
| 只有旧图或旧视频 | 未验证，只有旧制品 |
| 没有图、空文件、只有日志，或文件名没有本次编号 | 未验证，缺少本轮截图或录屏 |
| 有图但没有结果行 | 未验证，缺少结果说明 |
| 之后又追问，产生了新的一轮 | 未验证，最新运行不是派活的那一轮 |
| 运行出错、取消或过期 | 未验证，运行没有正常完成 |
| 制品列表或时间读不到 | 未验证，无法读取证据 |
| 启动时没收到回应，首轮运行还没确认 | 未验证，还不能确认首轮运行，请稍后再查 |
| Agent 自报失败或无法验证 | 未通过，或未验证 |

通过与否是 Agent 自己说的。Agent 存一张带本次编号的无关图片再写 PASS，也会得到这个显示。Ensemble 不看画面内容，也不核对 PR 是否为草稿、描述是否写全或图片是否真的嵌入。合并前必须本人查看。

启动时没收到回应的任务，会在「只读复查上次启动」成功后，或在「云电脑」查询时补记首轮运行。官方接口写明创建任务时会同时产生首轮运行，因此只有运行列表读全且恰好一条时才补记。已经有后续运行时不补记，显示「最新运行不是派活的那一轮」，之后也不会变成通过。

## 真实云机试跑

### 2026-12-25 结果

在一个公开 fork 上用 Grok 4.7 跑了一次，只改命令行帮助里的一句话。启动用的是现成的 Cursor 接口工具，任务末尾手动附上同一份验证要求。所以这次**没有测到** Ensemble 的勾选和读回。结果由人工按上面的规则核对。

| 核对项 | 结果 |
| --- | --- |
| 运行 | 正常完成，用时 3 分 1 秒 |
| 改动 | 只有一个提交，只改了指定的一行 |
| 本轮证据 | 有一张带本次编号的截图，在运行开始后写入。没有录屏 |
| 结果行 | 最后一行格式正确，自报 PASS |
| 草稿 PR | Agent **没有直接创建**，只备好了标题和描述。之后人工点了一次，开出一个草稿 PR，目标是 fork 的 main |
| PR 描述 | 有环境、命令、步骤、预期、实际结果、证据文件名和没测的部分 |
| 上游仓库 | 没有来自这次试跑的分支或 PR |
| Always create PRs | 设置页为开启，请求里关闭自动开 PR。这一次没有自动开出 PR |
| 描述里的媒体 | 只有截图文件名，没有嵌入图片，也没有截图链接。这次的任务正文本来就要求只写文件名，所以**不能据此判断** Link only 的默认行为 |
| 未登录打开任务页 | 用全新的浏览器配置打开描述末尾的 Open in Web，只看到登录页，没有看到任务内容或截图 |

截图画面需要账号主人打开核对。实际用量没有读到。

手动开 PR 时还要知道：

- 自动开 PR 关闭后必须手动点。点之前，任务页看不到备好的标题和描述，只能开出草稿后再检查。
- Cursor 会在描述末尾自动加 Open in Web 和 Open in Cursor 两个按钮，链接里带云任务编号。在公开仓库里，这个编号任何人都能看到。
- `cursor[bot]` 会自动在 PR 里留一条评论，说明在评论里 @ 它就会启动改动。只想讨论时不要 @ 它，否则可能产生新的运行和用量。

下面是用 Ensemble 再试一次的步骤。试跑会消耗用量，并向所选仓库推送一个分支，需要用户先同意。

### 用户先确认

1. 在 [Usage](https://grok.com/dashboard/usage) 查看套餐、剩余用量和重置日期。旧套餐查看 [Billing](https://grok.com/dashboard/billing)。设好额外消费上限。
2. 准备一个已保存的 Ubuntu 环境，写明平台为 ubuntu，包含测试仓库且最新构建已生效。仓库里不能有覆盖它的 .cursor/environment.json，否则 Ensemble 会拒绝启动。
3. 确认 Cursor 对测试仓库有推送和开 PR 的权限。
4. 在 [Cloud Agents 设置](https://grok.com/dashboard/cloud-agents/preferences)选择 **Post artifacts to GitHub** 的选项。不想嵌入媒体就选 Link only。默认行为页面未写明，没有完全关闭的选项。同页的 **Always create PRs** 也要核对，它可能让 Cursor 自动开 PR。
5. Enterprise 团队还要确认管理员没有关闭 **Computer use**。

### 步骤

1. 在 Ensemble 选 Cursor 账号、上述环境和 Ubuntu，点「只读检查系统和构建」。
2. 模型选套餐包含的一种，例如 Grok 4.7。
3. 填入下面的任务，勾选「做端到端验证」，核对后确认启动一次。结果未知时先点「只读复查上次启动」，不要重发。

   ```text
   只改一处文案：把 Ensemble 网页「新建任务」弹窗里首条任务指令输入框的占位文字改成「写下要做的事」。
   用 go run ./cmd/personal-agent-club serve -demo -listen 127.0.0.1:7655 -socket none 启动演示页，打开弹窗确认新文字。不要改其他内容。
   ```

4. 运行超过 30 分钟就在 Cursor 里取消，不追加第二次。
5. 结束后在「云电脑」读取结果，并在 Cursor 和 GitHub 核对以下各项。
   - Agent ID 和运行 ID 与 Ensemble 显示的一致。
   - 画面确实是新文字，没有私人信息。
   - 如果还没有 PR，由用户决定是否点 Create PR。创建后只有一个 PR，且为草稿。描述写了步骤、结果和没测的部分。
   - PR 描述里的媒体与 **Post artifacts to GitHub** 的选项一致。
6. 记录用量页前后的差值。也可以用 GET /v1/agents/{id}/usage 读取本任务的 token 数。

### 预计用量

试跑没有读到实际用量。下面按一次小改动的假设估算，不能当作报价。

| 假设 | 数量 | Grok 4.7 标价 | 折合 |
| --- | --- | --- | --- |
| 新输入 | 30 万 token | 每百万 2 美元 | 0.60 美元 |
| 缓存读取 | 500 万 token | 每百万 0.5 美元 | 2.50 美元 |
| 输出 | 4 万 token | 每百万 6 美元 | 0.24 美元 |

合计约 3.3 美元，建议按 1 到 6 美元的等值用量预留。选 Grok 4.7 500k 时单价翻倍，同样用量约 6.7 美元，建议按 2 到 12 美元预留。这两种在 X 订阅里都从每周包含用量扣除，用量足够时不另外付费。旧的按次计费套餐见上文「是否额外收费」。单价来自[模型和定价][price]。

## 没测的部分

- 用 Ensemble 勾选、启动并读回真实任务。
- 录屏、带界面的应用，以及实际用量。
- **Post artifacts to GitHub** 各选项的实际效果，包括任务正文不限制媒体时 Link only 会放什么、链接是否需要登录。
- 请求里关闭 autoCreatePR 是否总能盖过 **Always create PRs**，目前只有一次观察。
- 追问轮次的验证。目前只能在新派活时选择。

[help]: https://help.openai.com/en/articles/20001731-capturing-screenshots-and-videos-in-codex
[review]: https://learn.chatgpt.com/docs/code-review
[sulat]: https://news.sulat.com/2026/12/08/codex-capture/
[arex]: https://www.arex-research.com/articles/0e26b47c-de8f-4c11-93c1-c5860a56bd20
[alpha]: https://alphasignal.ai/news/openai-s-capture-plugin-turns-codex-sessions-into-pull-request-videos
[cap]: https://docs.grok.com/build/agents-window/cloud-agent/capabilities
[api]: https://docs.grok.com/build/agents-window/cloud-agent/api/endpoints
[usage]: https://docs.grok.com/build/agents-window/help/ai-features/cloud-agents
[legacy]: https://docs.grok.com/build/agents-window/account/pricing/request-based-legacy
[price]: https://docs.grok.com/build/agents-window/models-and-pricing
