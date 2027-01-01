# 取回 Claude Duet 后台任务交付的补丁

Duet 的主会话常常只有一句“完成”、几个 SHA-256 和任务链接，补丁本身贴在任务自己的会话或频道消息里。
`club_agent_delivery_pickup` 去这两个地方找，拼好、整件 SHA-256 对上，就当场返回内容。

它只读：不发消息、不催 Agent、不申请权限，也不执行或应用补丁。结果不保存，每次调用都重新读取、重新证明归属、重新核对。

## 怎么用

```json
{"name": "club_agent_delivery_pickup", "args": {
  "session_key": "…", "task_id": "task_…", "dispatch_message_id": "…",
  "files": [{"name": "0001-a.patch", "sha256": "…", "segments": 5, "size_bytes": 18231, "base_commit": "…"}]}}
```

- `session_key`、`task_id` 和 `dispatch_message_id`（用户派发任务的那条消息）都从 `club_agent_read` 的结果里取。账号要有 *只读* 以上的权限。
- `files` 按补丁编号排列。`name` 和 `sha256` 必填；`segments`、`size_bytes` 只是帮助拼合的提示；给了 `base_commit`，补丁就要用
  `git format-patch --base` 声明同一个提交。
- `content` 一次最多约 48 KB。有 `next` 时，用同样的参数加上 `next` 里的 `name` 和 `offset` 再调一次。

Agent 贴分段时，每段一个代码块，前面一行写文件名和段号，例如 `0001-a.patch 3/5`、`补丁 1 · 第 3/5 段`。整件贴在一个代码块里的，
没有标题也认得。只写文件名不写段号，或段号是整批连着编的，都不会拼，列在 `unassigned_blocks`。

## 结果怎么看

- `delivery` 是 `complete`、`partial` 或 `none`，按能交付的份数算。`task_reported` 只是任务自报的状态，`done` 不代表交齐。
- 每份文件的 `state`：

| `state` | 意思 |
| --- | --- |
| `verified` | 整件 SHA-256 对上了。`deliverable=true` 才有内容，否则看 `withheld` |
| `partial`、`not_found` | 找到一部分，或一段也没找到。`segments_not_found` 是没找到的段号 |
| `truncated` | 有代码块没有结尾，消息可能被截断 |
| `conflict` | 同一段有不同的内容，或写的总段数不一致，各种组合都对不上 |
| `digest_mismatch` | 每段都有，拼出来的 SHA-256 不符 |
| `unproven` | 拼法没试完（`tries_exhausted`），或有代码块写了文件名、没写清段号 |

- `withheld`：`baseline_not_declared`、`baseline_mismatch`、`baseline_needs_patches`（基线没声明、不符，或还依赖别的补丁）；
  `credential`（疑似带凭据）；`archive`（压缩包，里面没有检查）；`not_checked`（没能在时限内查完凭据）。
- `may_be_another_tasks`：有一段取自另一个任务开始之后的消息。SHA-256 只证明内容一致，不证明这条消息属于本任务。
- `sources` 说明频道、任务列表和任务会话各读到什么程度，`reasons` 是没读全的原因。

**没找到不等于对方没发**：可能还没贴出，也可能没读到。工具不下“对方没发”的结论。

## 怎么证明任务归属

下面几条都要有直接证据，缺一就拒绝，不取正文：

1. 派发消息的发送者编号（`author_account_id`）与当前登录的编号（`/api/account` 的 `uuid`）完全相同。
2. 派发之后有这个任务的回执：由 Agent 发出、带任务 id 的卡片。文字里提到、用户自己贴的都不算。
3. 派发和首次回执之间没有别的用户消息，派发之前也没有这个任务的回执。为此要读到会话开头；这些地方有没有作者、损坏或为空的行，也不能证明。
4. 从首次回执到会话开头要读两遍，两遍必须是同一份列表，而且列表顺序、行序号和时间不矛盾。

任务列表里的创建时间只用来否定，不用来证明。

读取期间每取一页都核对一次登录，每次请求前都核对助手的权限。结果组好以后、返回之前，再核对一次登录、频道、任务会话和助手权限；
有一项变了，就什么也不返回。

## 限制

- **没有用真实账号验证过。** 消息的作者编号和登录编号若不是同一种，所有取件都会以 `other_sender` 拒绝：不会错放，但用不了。
- Duet 没有已知的附件下载接口，只列出名字的文件（`listed_files`）取不到。
- 只读任务链接到的 `claude.ai/code/cse_…` 或 `session_…` 会话；`claude.ai/code/task_…` 这种链接不能换算成会话，不会去读。
- 读取最多约 75 秒，拼合最多约 15 秒。没取完的消息数在 `pending_messages`；再调一次会从头读，不保证取得完。
- 清单最多 64 份。频道和任务会话各最多列 1000 条带代码块的消息、合计 8 MiB，超出标 `limit`。
- 频道里派发之后的部分会再读一遍，看有没有漏行；两遍都漏了同一行时看不出来。任务会话只读一遍。
- 换号又换回都发生在两次核对之间时，页面里看不出来。
