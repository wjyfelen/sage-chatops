# 接入其他 IM 平台

[English](adding-an-im-adapter.md) | **简体中文**

bot 核心从不直接对接聊天平台，只使用 `internal/im/im.go` 里的接口
（`Reader`、`Actor`、`Broadcaster`、`Auth` 以及可选的 `EventSource`）；
**适配器**为某个平台实现这些接口。目前唯一内置的适配器是飞书 / Lark
（`internal/im/feishu`）。本文说明扩展点、飞书适配器如何对应这些接口、
钉钉和企业微信需要什么，以及如何测试新适配器。

> 本文中的平台事实只是起点。聊天平台会改动 API、限制和权限模型；
> 依赖任何一条之前，**请自行确认平台当前的官方文档**。

---

## 目录

1. [扩展点](#1-扩展点)
2. [以飞书适配器为参考](#2-以飞书适配器为参考)
3. [注册适配器](#3-注册适配器)
4. [钉钉](#4-钉钉)
5. [企业微信](#5-企业微信)
6. [能力对照表](#6-能力对照表)
7. [能力缺失时的降级](#7-能力缺失时的降级)
8. [测试](#8-测试)

---

## 1. 扩展点

所有类型都在 `internal/im/im.go`。`im.Message` 是平台无关的消息视图；
`im.Card` 是平台无关的富消息（标题、状态标签、色调、Markdown 正文——其中
`##` / `###` 行开启分节、页脚）。

核心依赖 `im.Message` 的这些字段：

| 字段 | 用途 |
|---|---|
| `ID` | 去重、表情回复、话题回复；没有 id 的消息会被忽略 |
| `GroupID`、`ThreadID` | 读取上下文，以及 `im.thread_link` 模板 |
| `InThread` | 仅对话题内的回复为 `true`：此时答案回到话题里，否则发到主聊天 |
| `SenderID`、`SenderIsBot` | `chats[].askers` 过滤；机器人消息永远不会被当作提问 |
| `Mentions[].ID` | 只有其中包含 `bots[].member_id` 时 bot 才作答（`Message.HasMention`） |
| `Text`、`ImageKeys` | 构成提示词；每个图片 key 会传给 `FetchImage` |
| `CreateMs` | 读取 cursor、上下文时间窗、话题水位（unix 毫秒） |

### Reader —— 以运维者身份读

| 方法 | 核心何时调用 | 约定 | 出错时 |
|---|---|---|---|
| `Recent(ctx, groupID, sinceMs)` | 每次轮询（`limits.poll_sec`，失败时退避到最多 `poll_backoff_max_sec`），传入已保存的 cursor | 返回创建时间 **大于等于** `sinceMs` 的消息，旧的在前，**话题回复要展开进来**并置 `InThread=true`。有重叠没关系：按 id 去重 | cursor 不前移；连续失败 `im.alert_after_failures` 次后，核心调用 `Auth.Identity`，若无人登录则发登录告警（每 `im.alert_quiet_sec` 至多一次） |
| `Window(ctx, groupID, sinceMs)`（可选，`WindowReader`） | 事件模式的安全轮询（启用时按 `im.events.reconcile_sec`） | 与 `Recent` 形状相同，但应把最近窗口分页读全，而不是只返回一页；有重叠没关系 | 只记日志；已经成功的 cursor 轮询继续生效 |
| `Earlier(ctx, groupID, untilMs, n)` | 主聊天提问的背景（取 `limits.context_cap + 1` 条），以及 `ids` 命令（n ≤ 50） | 至多 `n` 条创建时间 **小于等于** `untilMs` 的消息，旧的在前 | 记日志；不带背景直接作答 |
| `Thread(ctx, threadID)` | 话题内提问的背景；以及每次轮询时重读最近 `limits.rescan_threads` 个有 session 的话题 | 根消息和全部回复，旧的在前 | 记日志；本轮跳过该话题 |
| `FetchImage(ctx, messageID, key, dir)` | 提问的 `Message.ImageKeys` 中每个 key 一次 | 把图片存到 `dir` 下（需自行创建，权限 0700）并返回文件路径 | 记日志；提示词里注明图片缺失 |

cursor 只根据主聊天消息（`InThread=false`）前移，因此如果 `Recent` 从不返回
主聊天消息，就会一直重读同一个时间窗。

### Actor —— 以运维者身份写

| 方法 | 时机 | 出错时 |
|---|---|---|
| `React(ctx, messageID, emoji)` | 提问被接收后立刻调用；`emoji` 即 `im.reaction`（为 `"none"` 或空时不调用） | 只记日志 |
| `ThreadCard(ctx, messageID, card)` | 回答话题内的提问 | 核心退回 `ThreadText(card.PlainText())` |
| `ThreadText(ctx, messageID, text)` | 话题内的短回复，以及卡片失败后的回退 | 整个「先卡片、后文本」的尝试按 `limits.thread_retry_gaps_sec` 的间隔重试；全部失败后，在主聊天发一条简短通知（不含答案内容，带 `im.thread_link` 链接） |

单条平台消息放不下的内容，适配器必须自己拆分（飞书适配器会把卡片分页，
见 `internal/im/feishu/card.go` 的 `Render`）。

### Broadcaster —— 在主聊天发消息

`PostCard` / `PostText` 发到群里所有人都能看到的地方，通常通过入站 webhook。
每个群按其 bot（`bots[].webhook`、`bots[].signing_key`）构建一个 Broadcaster。
`PostCard` 失败时，核心会用 `PostText(card.PlainText())` 重发；`PostText`
失败只记日志。webhook URL 属于密钥：不要把它写进错误信息（飞书 webhook 会从
`*url.Error` 中去掉 URL）。

### EventSource —— 可选的推送输入

适配器还可以实现 `EventSource.Run(ctx, deliver)`，用推送代替等待轮询。
核心会在轮询 worker 之外启动它一次，按 `GroupID` 把每个 `im.Message` 路由到对应的
worker，同时保留周期性轮询作为补偿兜底（启用时的间隔是
`im.events.reconcile_sec`，每次回看 `im.events.reconcile_window_sec`）。`Run` 必须
持续重试传输直到 `ctx` 结束；断开不是返回的理由。同一个 `im.Message` 可能从两条
路径到达，所以 id 必须稳定，核心会去重。

### Auth —— 运维者身份

`Identity(ctx)` 返回 `SignedIn`、`ExpiresMs`（未知时为 0）和 `Note`。
用于 `doctor`（"IM CLI has a signed-in operator"）、连续读取失败后的登录告警，
以及可选的 token 保活。

### 错误

返回普通 `error` 即可，核心不检查其类型。写入对运维者有帮助的信息（退出码、
stderr、平台错误码），但**不要**写消息正文、token 或 webhook URL：错误会进日志文件。

---

## 2. 以飞书适配器为参考

| 接口 | 飞书实现 | 位置 |
|---|---|---|
| `Reader.Recent` / `Earlier` / `Thread` | `lark-cli` 子进程（`im.ops.read_recent` / `read_before` / `read_thread`），输出宽松解析为 `im.Message` | `internal/im/feishu/client.go`、`parse.go` |
| `Reader.Window`（可选） | `lark-cli` 的 `im.ops.read_window`，从新到旧并用 `--page-all` 分页，复用同一套列表解析 | `client.go` |
| `Reader.FetchImage` | `lark-cli` 的 `im.ops.fetch_image`，以 `dir` 为工作目录运行 | `client.go` |
| `Actor.React` / `ThreadCard` / `ThreadText` | `lark-cli` 的 `im.ops.react` / `thread_card` / `thread_text`，以运维者身份 | `client.go` |
| `Broadcaster` | 自定义机器人入站 webhook，可选签名（`timestamp` + `sign` 放在请求体里） | `webhook.go` |
| `Broadcaster`（事件模式） | 群没有 webhook 时，用应用机器人执行 `im.ops.send_card` / `send_text` | `botchat.go` |
| `EventSource`（可选） | `im.ops.event_consume` 子进程（`lark-cli event consume`），每个事件一行 NDJSON | `events.go` |
| `Auth` | `lark-cli auth status`（`im.ops.whoami`） | `client.go`、`token.go` |
| 卡片渲染 | `im.Card` → 卡片 JSON 2.0，按 webhook 20 KB 请求体上限分页 | `card.go` |
| token 保活（可选） | `Freshener` 在上报的过期时间之前调用 `im.ops.renew` | `token.go` |

每次短的子进程调用都持有跨进程锁 `im.lock_file`（`internal/flock`），因此守护进程、
`cli-guard` 命令和可选的 shim 不会同时刷新运维者 token。新的基于 CLI 的适配器
出于同样原因应复用这把锁。长连接消费者是例外：它随守护进程常驻，并使用应用机器人
身份，因此会显式跳过 shim 的锁。

---

## 3. 注册适配器

1. 新建 `internal/im/<name>`，提供实现 `im.Reader`、`im.Actor`、`im.Auth`
   的类型，以及一个 Broadcaster 类型（实现推送的适配器再加 `EventSource`）。
   加上 `var _ im.Reader = (*Client)(nil)`
   这类编译期断言。
2. 在 `internal/app/app.go` 里写一个与 `feishuAdapter` 同形的构造函数，并注册进
   `adapters` 表：
   ```go
   var adapters = map[string]func(cfg *config.Config, cmd execx.OS, log *slog.Logger) adapter{
       "feishu": feishuAdapter,
       "<name>": <name>Adapter,
   }
   ```
   构造函数填充未导出的 `adapter` 结构体：`reader`、`actor`、`auth`、可选的
   `events` 事件源、可选的 `background` 循环（token 保活）以及
   `broadcast func(ch config.Chat) im.Broadcaster`。
   `Wire` 按 `im.adapter` 选择构造函数，未知名字直接报错。
3. 配置（`internal/config`）：
   * `im.adapter` 选择适配器（默认 `feishu`，见 `internal/config/defaults.go`）。
   * `im.ops` 是按操作的 argv 模板。允许的操作名和占位符是 `OpVars`，默认值是
     `internal/config/templates.go` 里的 `DefaultOps`。`fillTemplates` 目前对
     **所有**适配器都合并飞书的 `DefaultOps`，因此操作集不同的适配器需要在那里
     加上自己的默认值和校验。
   * `bots[].webhook` / `bots[].signing_key` 经由 `config.Chat`
     （`internal/config/chats.go`）传给 Broadcaster。`signing_key` 只接受
     `env:NAME` 引用（`internal/config/config.go` 的 `resolveSecrets`）；
     webhook 也请放进 secrets 文件。
4. 更新 `config.example.jsonc`，只写占位符（`<...>`），不写真实 id、主机或密钥。

---

## 4. 钉钉

> 仅为方向性说明。每一点都请对照钉钉当前的官方文档自行确认；撰写本文时
> 钉钉文档页面未能重新核对。

**读群消息。** 没有以个人身份读群历史的公开 CLI。企业内部应用的机器人可以收到
@ 它的消息，推送方式是 HTTP 回调或 **Stream 模式**（由你的进程建立的长连接）。
这是推送模式，而 bot 核心是轮询，所以常见做法是一个小桥接程序：接收事件、存到本地，
适配器的 `Recent` / `Earlier` / `Thread` 从这份本地存储读取。机器人能否看到未 @
它的消息、你的应用类型是否有历史消息 API，取决于应用权限——**需自行接入并确认**。
没有历史 API 时，`Earlier` 只能返回桥接程序启动以来存下的内容。

**在主聊天发消息。** 自定义机器人 webhook
（`https://oapi.dingtalk.com/robot/send?access_token=…`；主机请做成可配置）。
消息类型包括 `text`、`markdown`（`title` + `text`）和 `actionCard`；@ 人用 `at`
对象（用户 id 或手机号），被 @ 的 id 通常还需要出现在正文里。启用「加签」安全设置时，
公开文档常见的算法是：`timestamp` 取毫秒，待签名串为 `timestamp + "\n" + secret`，
以 secret 为 key 做 HMAC-SHA256，Base64 后再 URL 编码，以 `&timestamp=…&sign=…`
拼到 URL 上（与飞书不同，飞书放在请求体里）。每个机器人有发送频率限制（常见说法是
每分钟 20 条）。消息格式、大小上限、频率限制和签名允许的时间偏差，**以官方文档为准**。

**话题与表情。** 普通群没有与飞书话题回复对应的模型，机器人可用的公开表情 API
未经确认。见[第 7 节](#7-能力缺失时的降级)。

---

## 5. 企业微信

> 仅为方向性说明；以官方文档为准。

**读群消息。** 没有以个人身份读群历史的公开 CLI。可评估的方向：通过回调接收
@ 消息的应用或智能机器人，或用于合规读取的付费「会话内容存档」能力。两者都是推送
或导出模式，因此适用与钉钉相同的本地存储桥接，权限需自行接入并确认。

**在主聊天发消息。** 群机器人 webhook
（`https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…`；主机请做成可配置；
key 属于密钥）。根据官方页面（developer.work.weixin.qq.com，文档路径 91770，
2026-11 阅读）：
* `markdown`：`{"msgtype":"markdown","markdown":{"content":"…"}}`，content 最长
  **4096 字节**，UTF-8 编码。Broadcaster 必须把更长的卡片按 UTF-8 边界拆成多条
  （按字节算，不按字符算）。
* `text`：content 最长 **2048 字节**。
* @ 人：在 `text` / `markdown` 的 content 里用 `<@userid>`；`text` 还支持
  `mentioned_list` / `mentioned_mobile_list`。
* 每个 webhook 每分钟至多 **20 条**。
* 没有签名选项，URL 里的 key 就是唯一的密钥。

**话题与表情。** 群机器人不能在话题里回复，也不能加表情；见[第 7 节](#7-能力缺失时的降级)。

---

## 6. 能力对照表

| | 读消息 | 话题回复 | 表情 | 群发卡片 | 加签 |
|---|---|---|---|---|---|
| 飞书 / Lark | 内置（`lark-cli`，运维者身份） | 内置 | 内置 | 内置（卡片 JSON 2.0） | 内置（可选） |
| 钉钉 | 需桥接（回调 / Stream 模式）——待确认 | 未知有对应能力——降级 | 未确认——降级 | 经 webhook `markdown` / `actionCard`——待实现 | 平台支持（URL 参数）——待实现 |
| 企业微信 | 需桥接（回调 / 会话存档）——待确认 | 群机器人不支持——降级 | 群机器人不支持——降级 | 经 webhook `markdown`，4096 字节上限——待实现 | 无（key 在 URL 里） |

「待实现」指平台提供该能力，但本仓库尚无对应代码。

---

## 7. 能力缺失时的降级

| 缺失 | 适配器建议做法 | 对核心的影响 |
|---|---|---|
| 话题 | 永不设置 `InThread`；`Thread` 返回空列表 | 所有答案发到主聊天；话题重读什么都不做 |
| 表情 | `React` 什么都不做直接返回 `nil`，或把 `im.reaction` 设为 `"none"` | 没有「已接收」标记 |
| 富卡片 | `PostCard` 渲染成 Markdown，或返回错误 | 返回错误时核心会用 `PostText` 重发 `card.PlainText()` |
| 历史（`Earlier`） | 返回桥接程序存下的内容 | 模型拿到的背景变少；`ids` 命令只显示已存的消息 |
| 身份 / 过期 | `Identity` 根据桥接程序健康状况报 `SignedIn`；`ExpiresMs: 0` | `doctor` 和登录告警照常工作；没有 token 保活 |
| 大小上限 | 按平台上限拆分（企业微信按字节） | 无——否则超长消息会被平台拒绝 |

请把所做的降级写进适配器的包注释，让使用者知道能得到什么。

---

## 8. 测试

仓库规则：每个外部程序和 HTTP 端点都放在接口后面，测试里用假实现
（`go test -race -gcflags="all=-l -N" ./...`，每包覆盖率 ≥ 80%）。

* **基于 CLI 的读写：** 用 `execx.Fake`（`internal/execx/fake.go`）。它的
  `Handler` 收到每次调用的 `execx.Spec`（name、args、dir、env），返回预置的
  `execx.Result{Stdout: …, ExitCode: …}`；用 `Calls()` 断言 argv。列表解析、
  非零退出、空输出的写法见 `internal/im/feishu/feishu_test.go`。
* **webhook：** 用 `httptest.NewServer` 作端点；断言方法、JSON 请求体和 query
  串，并返回平台的成功和错误响应体。签名要测**已知向量**：先用独立方式算一次
  （例如 `openssl dgst -sha256 -hmac`），并注入固定时钟（`Now` 字段）让时间戳稳定。
* **拆分：** 分别喂刚好低于、等于、超过上限的内容（含多字节文本），断言每段都在
  上限内且内容不丢。
* **锁：** 适配器若运行 CLI，断言它持有 `flock`（见 `internal/flock`）并传了
  `GuardHeldEnv`。
* **脚本夹具：** 不要往仓库里加 `.sh` 文件；在测试中把假可执行文件写到
  `t.TempDir()`，做法同 `internal/app/app_test.go` 的 `newSandbox`。

**doctor 与本地端到端。**
1. 在仓库之外写一份配置：`im.adapter` 设为你的适配器，`im.cli` 指向一个假 IM
   可执行文件（按操作输出预置 JSON，并报告已登录身份），`bots[].webhook` 指向本地
   接收端，例如 `http://127.0.0.1:<port>/hook`（测试里用 `httptest` 服务，或任意
   本地小 HTTP 监听），`claude.exec` 指向真实或假的 `claude`。
2. `sage-chatops -config <file> doctor` 检查配置、已登录身份（`Auth.Identity`）、
   每个群的 Claude Code、webhook 主机的 TCP 可达性（不发任何消息）和工作目录。
3. `sage-chatops -config <file> ids <group_id>` 走一遍 `Reader.Earlier`。
4. `sage-chatops -config <file> run`，然后让假 IM 返回一条 @ 了 `bots[].member_id`
   的消息；本地接收端应收到答案卡片，假 IM 应看到 `react` 调用。
   `internal/app/app_test.go` 把这一模式自动化了。
