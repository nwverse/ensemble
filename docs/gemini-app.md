# Gemini 桌面版（`gemini_app`，仅 macOS）

`gemini_app` 把这台 Mac 上的 Gemini 桌面版（`/Applications/Gemini.app`）当作一个后台 Agent 接进 Ensemble。它在 Gemini.app 的任务模式里干活，全程不把窗口切到前面。思路和原生辅助程序都来自 [GeminiDock](https://github.com/hejingzhouai/geminidock)（MIT）。Ensemble 不内置 Swift 代码，而是调用 GeminiDock 编译出的 `gemini-ax-helper`，按它的 JSON 子命令协议工作：`check`、`conv-status`、`dispatch`、`continue-conv`、`stop-conv`。

## 怎么接上

1. **安装辅助程序。** 按 GeminiDock 的说明运行 `bash install.sh`（需要 Xcode Command Line Tools，会编译出 `~/.local/share/geminidock/gemini-ax-helper`）。在 系统设置 › 隐私与安全性 › 辅助功能 里给它授权。
2. **连接项目文件夹。** 在 Gemini.app 里连接你的项目文件夹（或它的上级目录）。
3. **告诉 Ensemble 辅助程序在哪。** 设置 `PERSONAL_AGENT_CLUB_GEMINI_APP=/Users/<you>/.local/share/geminidock/gemini-ax-helper`（必须是绝对路径）。对这个文件有三项要求，否则拒绝运行：
   - 是普通可执行文件；
   - 属于你本人或 root；
   - 同组和其他人都不可写。
   - 所在目录同样属于你本人或 root，且同组和其他人都不可写。路径是软链接的话，按它最终指向的文件检查。

   因此，像 `/usr/local/bin` 这样常见权限为 0775（root:admin）的目录会被拒绝，请把辅助程序留在 GeminiDock 的安装目录里。

   可选设置 `PERSONAL_AGENT_CLUB_GEMINI_APP_STATE`，用来指定会话池目录。默认是 `~/Library/Application Support/ensemble/gemini-app`。
   **在 Persona 里用（PAC 扩展）：** 也可以不设环境变量，改在 Persona 的「设置 › 扩展 › Ensemble」里填「Gemini 桌面版辅助程序的位置」（`gemini_app_helper`）。环境变量有值时以环境变量为准。设置项生效时，会话池放在扩展数据目录下的 `gemini-app/` 里。注意：Persona 在 macOS 上默认把从本地包安装的扩展放进沙箱运行。沙箱会挡住读取用户主目录（辅助程序、项目文件夹、`account_config` 都在里面），还会把 `HOME` 改成扩展的数据目录。所以必须先关掉 Ensemble 的沙箱（`personad extension sandbox personal-agent-club off`，或在管理页面里关），再重启扩展。如果读不到辅助程序，配对页会直接提示原因。
4. **添加账号。** 在「我的 AI 助手 › 添加账号 › 这台 Mac 上的 App」里填项目文件夹，例如 `/Users/you/work/proj`。想固定某个 Google 账号，就写成 `user2@/Users/you/work/proj`，其中 `user2` 是 Gemini.app 的账号别名。

不是 macOS、或者没设置辅助程序路径时，`gemini_app` 根本不注册，Linux 上的构建和测试不受影响。

## 它怎么工作

- **会话 = 任务。** `club_agent_start` 会做两件事：
  - 新建 `<项目>/.gemini-task/<任务号>/` 目录，把你的话原样写进 `brief-1.md`；
  - 让 Gemini.app 读这个文件照做，把回答分批写进 `result-1.md`，全部做完后最后一行写 `DONE`。

  续聊（`club_agent_send`）写 `brief-2.md` / `result-2.md`，依此类推。
- **回答只从文件读，不抓窗口文字。** 没写到 `DONE` 的回答会标成 `truncated`，稍后再读即可。任务目录里新生成的图片以 `attachments` 列出，`name` 是本机路径；提示词要求 Gemini 按原始分辨率保存图片。
- **会话池**（`conv_pool.json` + `conv_pool.lock`，flock）。新任务会优先复用同一文件夹、同一账号下空闲的会话：
  - 任务做完后，它的会话先为续聊保留 2 小时；
  - 每个文件夹加账号组合最多保留 3 个空闲会话；
  - 持锁的进程退出后，它的租约会被回收。

## 四重防串话护栏

1. **持锁租约。** 会话在锁内绑定到唯一的任务。「哪个任务拥有哪个会话」只记在会话池里（状态目录），不信任 Gemini 可写的任务目录。所有不是空闲候选的会话都通过 `--exclude-conv` 传给辅助程序；如果辅助程序返回的是被排除的会话，这次发送标为「未确认」，该任务不拥有任何会话，也不会再自动重发。续聊、停止、读运行状态都只作用于本任务仍拥有的会话，并且都在锁内进行，任何两次辅助程序调用都不会同时操作窗口。保留期内的会话不会被清理掉。
2. **现场检查。** 复用或续聊之前，先用 `conv-status` 读侧栏。会话「进行中」时不打字；「需要注意」（等你在 Gemini.app 里确认）时同样拒绝。
3. **账号与文件夹。** 账号别名比较时不区分大小写。两处读到的当前账号必须一致：辅助程序报告的 `active_user_alias`，和 Ensemble 自己按 GeminiDock 的做法从 `account_config`（protobuf 字段 4）读出的别名。两者不一致就拒绝，而且解析时不做猜测。此外：
   - 固定了别名的账号必须正是当前登录的账号；
   - 任务只在它创建时的账号和已连接文件夹下继续。
4. **隔离。** 每个任务有独立目录，每一轮有独立的 brief 和 result 文件，每条提示词都以「独立新任务：忽略本对话此前所有历史消息……」结尾。回答只从本轮自己的文件读取。

## 在 Ensemble 和 Persona 里怎么显示

- **提前停下（`stopped_early`）。** 列会话时，会对最新的 3 个未完成任务现场读一次状态，其余任务用上次读到的结果。没写 `DONE` 又已空闲的任务，状态是 `idle`，并带 `lastTurnError: stopped_early`，不会再被显示成「运行中」。各处的表现：
  - `club_agents_list` 和 `club_agent_read` 返回 `last_turn_error` 和 `turn_hint`；
  - `club_agent_read` 的 `state` 为 `waiting`（Persona 的任务运行据此判断）；
  - 任务面板显示「等你决定：……没做完就停下了，回复「继续」可让它接着做」，不会当成完成。
  - 每一轮只提醒一次：有派活对话就唤醒那个对话，没有就推送到手机，推送里不带对话内容。
  - 如果 Gemini.app 里已经找不到这个任务的对话，`last_turn_error` 为 `conversation_lost`，这个任务不能再续聊。
- **图片。** `club_agent_read` 的 `attachments` 列出图片：网页图片给出 https 原图地址，桌面端图片给出本机路径。收件箱里显示成 `[图片] 文件名`。
- **额度。** Gemini 在回答里提示已达用量上限时，额度页的数据来源显示为「…在回答里提示已达用量上限」，发送被拦截时也会说明是上一次回答提示的。

## 不照搬的部分

- **不自动续跑。** Gemini 提前停下（会话空闲却没有 `DONE`）时，`TurnState` 报告 `stopped_early`。要不要发「继续」由主人或助手决定，而且这次发送照常走确认。Ensemble 的约定是绝不自己发消息。
- **不自动点「允许」。** Gemini.app 弹出的工具确认卡只体现为「需要注意」，由主人在 Gemini.app 里处理。
