# sage-chatops

[English](README.md) | **简体中文**

一个小型守护进程：团队在群聊里提问，由**运行在你自己机器上的 Claude Code**
作答。有人 @ 机器人，守护进程就在你指定的工作目录里运行 `claude --print`，
回答以卡片形式发回群里。

机器人实际能做什么，由这个工作目录决定：它的 `CLAUDE.md`、skills、MCP server
和命令行工具。守护进程本身只负责来回传递消息，并强制执行变更的审批环节。

自带的聊天适配器面向飞书 / Lark。它用公开的
[`lark-cli`](https://github.com/larksuite/cli) 以**你**（运维者）的身份登录来读取群聊，
并通过自定义机器人的 **incoming webhook**（入站 webhook）在主聊天界面发消息。
也可以改为通过飞书的**事件长连接**（WebSocket，不需要公网回调地址）接收 @；
轮询会保留作为兜底补偿。该模式下应用机器人也能通过 `lark-cli` 发主聊天消息，
因此不再需要自定义机器人 webhook。见[快速上手](#快速上手)第 4 步。

**平台：** 当前内置飞书 / Lark；钉钉、企业微信等见[接入其他 IM](#接入其他-im)。

> 模块路径：`github.com/wjyfelen/sage-chatops`。fork 后应在 `go.mod` 和各 import 路径中修改它。

---

## 目录

1. [一个问题怎么流转](#一个问题怎么流转)
2. [快速上手](#快速上手)
3. [与 bot 对话](#与-bot-对话)
4. [配置](#配置)
5. [默认值及理由](#默认值及理由)
6. [命令行](#命令行)
7. [风险模型](#风险模型)
8. [已知缺口](#已知缺口)
9. [接入其他 IM](#接入其他-im)
10. [参与开发](#参与开发)

---

## 一个问题怎么流转

### 架构

```mermaid
flowchart LR
    subgraph Chat["群聊（飞书 / Lark）"]
        U["成员：@bot 提问"]
        CARD["回答卡片"]
        TH["话题内回复"]
    end

    subgraph Host["你的机器"]
        subgraph Bot["sage-chatops（Go，单个二进制）"]
            POLL["轮询器<br/>每个群一个"]
            Q["队列"]
            W["worker<br/>每个 scope 同时只跑一次"]
            ST[("状态<br/>data_dir，原子写 JSON")]
            F["出站过滤<br/>（可选钩子）"]
        end
        CLI["lark-cli<br/>（运维者身份）"]
        CC["claude --print<br/>在你的工作目录中"]
        WD["工作目录：<br/>CLAUDE.md · skills · MCP"]
        CFG["config.jsonc + secrets.env<br/>（仓库之外）"]
    end

    U -- "读取消息" --> CLI --> POLL
    POLL --> Q --> W
    W <--> ST
    W -- "prompt：上下文 + 问题 + guide" --> CC
    CC --- WD
    CC -- "stream-json 回答" --> W
    W --> F
    F -- "incoming webhook" --> CARD
    F -- "lark-cli 回复" --> TH
    CFG -. "所有外部调用：<br/>argv 模板、id、webhook" .-> Bot
```

Claude 提出的变更从不直接执行：回答里带审批标记，机器人发出审批卡片，
只有群里发来批准词，才会用 act 级工具启动第二次运行（见
[变更审批](#变更审批)）。

### 典型场景

输入有两条路径。默认由 worker 按 cursor 轮询；打开 `im.events.enabled` 后，
一个常驻的 `lark-cli event consume` 进程把 `im.message.receive_v1` 事件推给同样的
worker。同时仍会按 `im.events.reconcile_sec`（默认 5 分钟）执行兜底轮询，每次回看最近
`im.events.reconcile_window_sec`（默认 30 分钟）的会话，补上事件流或某次读取漏掉的
@，并按消息 id 去重、不会重复回答；保存的 cursor 继续覆盖比窗口更长的停机。
事件不是队列：连接断开期间平台发送的事件不会重放。

**1. 在主聊天里提问**

```mermaid
sequenceDiagram
    autonumber
    actor M as 成员
    participant C as 群聊
    participant L as lark-cli
    participant B as sage-chatops
    participant CL as claude --print
    participant W as Webhook
    M->>C: @bot 昨晚的任务为什么失败？
    loop 每 limits.poll_sec
        B->>L: read_recent（从 cursor 起）
        L-->>B: 新消息
    end
    B->>B: 保留：@了机器人、发送者在提问者或审批人名单、未处理过
    B->>L: 给问题加表情回应（Typing）
    B->>L: read_before → 上下文（近 20 分钟，最多 12 条）
    B->>CL: guide（observe）+ 上下文 + 问题，恢复该 scope 的 session
    Note over B,W: 仍在运行时于 90s / 300s / 720s 发进度提示
    CL-->>B: stream-json 回答
    B->>B: 出站过滤（如已配置）
    B->>W: 回答卡片
    W-->>C: 卡片出现在群里
    B->>B: 保存 session id 与 cursor（原子写）
```

**2. 需要审批的变更**

```mermaid
sequenceDiagram
    autonumber
    actor M as 成员
    participant B as sage-chatops
    participant CL as claude --print
    participant C as 群聊
    M->>B: @bot worker 卡住了，能重启一下吗？
    B->>CL: observe 模式（只读工具）
    CL-->>B: 诊断 + "[[needs-approval]] restart worker-2"
    B->>C: 回答卡片 + "待审批的变更"
    alt 审批人在同一 scope 内、approval_ttl_sec 之内发来批准词
        M->>B: @bot <批准词>
        B->>CL: act 模式（act_tools），同一 session，执行所列变更一次
        CL-->>B: 结果
        B->>C: 结果卡片
    else 拒绝词 / 另一个问题（配置了审批人时须是审批人发的）/ 超时
        B->>B: 丢弃待审批变更
        B->>C: "待审批变更已丢弃"（拒绝）或"已被替换"（新问题）
    end
```

**3. 在话题（thread）内提问**

```mermaid
sequenceDiagram
    autonumber
    actor M as 成员
    participant B as sage-chatops
    participant L as lark-cli
    participant CL as claude --print
    participant W as Webhook
    M->>L: @bot 追问（在话题内）
    B->>L: read_thread → 话题内此前的消息（最多 12 条）
    B->>CL: 该话题自己的 session
    CL-->>B: 回答
    loop 最多 4 次（间隔 5s / 20s / 60s / 180s）
        B->>L: thread_card 回复（运维者身份）
    end
    alt 回复发出
        L-->>M: 话题内的回答
    else 全部尝试失败
        B->>W: 在主聊天发简短通知（不含回答正文，配了 im.thread_link 时附链接）
    end
```

### 逐步流程

```
 群聊                        sage-chatops（每个群一个 worker）                  你的机器
 ────                       ──────────────────────────────────                ────────────
 @bot X 为什么失败？ ──────▶ 轮询（lark-cli，运维者身份），或事件
                            ├─ 丢弃：机器人消息、重复、没 @、不在提问者或审批人名单
                            ├─ 中止词？停止该 scope 的运行
                            └─ 入队 ──▶ 消费者（同时只跑一次）
                                         ├─ 给问题加表情回应
                                         ├─ profile 命令 / 审批词
                                         ├─ prompt = <context> + <question>      claude --print
                                         │   + guide（observe 或 act）     ──▶  在你的工作目录中
                                         ├─ 到检查点发进度提示                    （CLAUDE.md、skills、MCP）
 回答卡片  ◀── webhook / 应用机器人 ─────┤
 话题回复  ◀── lark-cli 回复 ────────────┘（先过出站过滤）
```

* **Scope（作用域）。** 主聊天界面是一个会话；每个话题各自是一个会话，有自己的
  Claude session。批准和中止只在发出它们的那个 scope 内生效。
* **Session（会话）。** 每个 scope 都会恢复自己的 Claude session。session 过长、
  过旧或过大时会被*轮换*（rollover）：先让它写一份交接说明，存下来替代原 session。
  该 scope 的下一个问题开启新 session，交接说明追加到其 system prompt；
  开启新 session 不额外花一次运行。
* **状态**存于 `data_dir`（每个群一个 JSON 文件，原子写入）：读取 cursor、
  最近见过的消息 id、session 以及待审批项。

### 模型收到什么

追加的 system prompt（即 *guide*，`internal/bot/guide.tmpl`，可用
`claude.guide_file` 替换）由几个带标签的块组成：`<role>`、`<access
level="observe|act">`、`<reply_format>` 和 `<asker …/>`。user prompt 为：

```
<context surface="main chat" note="earlier messages, oldest first; background only">
<message from="…" at="…" [bot="yes"]> … <image path="…" hint="…"/> </message>
</context>

<question from="…" at="…"> … </question>

<approved_changes> <change>…</change> </approved_changes>   ← approved runs only
```

消息正文做了 HTML 转义，群聊内容无法闭合或伪造这些标签。

### 上下文选取

只使用问题**之前**的消息，从不使用之后的。

* 主聊天：问题之前 `limits.context_minutes` 分钟内的消息，取最新的
  `limits.context_cap` 条。机器人发的消息会保留（被问的往往正是某张告警卡片），
  并标记 `bot="yes"`；话题内回复永远不会混入主聊天上下文。
* 话题：该话题此前的消息，取最新的 `limits.context_cap` 条；不设时间窗口，
  因为整个话题都与问题相关。

上下文或问题中的图片会下载到 `data_dir/images/`，以文件路径传给模型，模型可自行打开。

### 卡片

卡片使用平台的 card schema 2.0，布局如下：

* **标题栏**：问题（截断到 48 个字符）、一种颜色和一个状态标签——
  绿色 *Answer*、黄色 *Approval needed*、胭脂红 *Failed*、靛蓝 *Info*。
  话题回复以你的身份发出；`texts.relay_label` 可为其加副标题（默认无）。
* **开头**：@提问者，后接第一个 `##`/`###` 标题之前的全部内容——
  模型被要求把答案本身放在这里。
* **分节**：每个标题开启一节。不超过 1,200 个字符的节是一个灰色 `column_set` 块：
  标题以标题字号的纯文本显示，正文在其下。更长的节变成一个以标题命名的*折叠*面板。
  代码围栏内的标题不处理。
* **页脚**：一行小字，显示运行耗时和 profile（可配置）。
* **大小**：每张卡片的预算是 19,488 字节的卡片 JSON。来源是自定义机器人
  webhook 每个请求体 20 KB 的上限（话题回复所用的回复 API 允许 30 KB，因此
  webhook 是起约束作用的那个），按 20,000 字节计，再减去 webhook 外层封装的
  512 字节。超出的内容拆成多张卡片，标题为 `… · 2/3`；单个超大块会被截断并附说明。
  推导过程和出处见 `internal/im/feishu/card.go`。

布局已对照 card schema 文档并在测试中核对过，但没有在每个客户端上实际渲染验证。

---

## 快速上手

前置条件：Go 1.22+、macOS 或 Linux、`claude`（Claude Code），以及以你的**用户**身份
登录的 `lark-cli`（需有读取群消息、以你的身份发消息的 scope（权限范围））。

1. **构建并安装。** `install` 把当前运行的二进制复制到 `~/.local/bin`，
   写入配置模板，创建空的 secrets 文件，并注册一个用户级服务
   （launchd 或 `systemd --user`）：
   ```sh
   go build -o ./sage-chatops ./cmd/sage-chatops
   ./sage-chatops install --dry-run     # print the plan, change nothing
   ./sage-chatops install               # --shim also queues lark-cli calls; --no-service skips the service
   ```
   已存在的配置文件和 secrets 文件永远不会被覆盖。
2. **真实配置不要放进仓库。** 模板落在
   `~/.config/sage-chatops/config.jsonc`；编辑这份副本（或仓库外的任意文件，
   用 `-config` 传入），永远不要提交它。模板里只有 `<placeholders>` 和中性默认值；
   只要还剩任何 `<placeholder>`，机器人就拒绝启动，并逐个列出仍带占位符的键。
3. **机器人与群 id。** 在群里添加一个自定义机器人，把它的 webhook 写进 secrets
   文件；配置里按名字引用它：
   ```sh
   echo 'SAGE_WEBHOOK_TEAM=<webhook URL>' >> ~/.config/sage-chatops/secrets.env
   # settings: "bots": [{"name": "team", "member_id": "<…>", "webhook": "env:SAGE_WEBHOOK_TEAM"}]
   ```
   `member_id` 的取法：在群里 @ 一次机器人，然后运行
   `sage-chatops ids <group_id>`：它会列出最近的消息及发送者 id，以及每个被 @ 者的 id。
   同一份输出也给出 `chats[].askers` 所需的 id。`group_id` 即 `lark-cli` 报告的群 id。
4. **长连接输入（可选）。** 如果想不再以轮询为主、改用飞书事件长连接接收 @：
   * 配置一个带**机器人**能力的自建应用。在其开发者后台添加
     `im.message.receive_v1` 事件，订阅方式选择“使用长连接接收事件”；授予读取群聊中
     @ 机器人消息和以应用身份发消息的权限；发布应用并把应用机器人拉进群。
   * 让 `lark-cli` 能用上该应用的凭证（见其文档）。默认的
     `im.ops.event_consume` 用 `--as bot` 订阅。上下文读取和话题回复仍然需要你的
     **用户**登录，所以保留 `lark-cli auth login`。
   * 把 `bots[].member_id` 设为应用机器人的 id（同样可用 `ids` 查到）。把
     `webhook` 留空，主聊天卡片就由应用机器人经 `lark-cli` 发送；如果仍想让自定义
     机器人发消息，就保留原来的 webhook。
   * 打开事件流并重启：
     ```jsonc
     "im": {"events": {"enabled": true, "reconcile_sec": 300, "reconcile_window_sec": 1800}}
     ```
   兜底轮询每 `reconcile_sec` 回看最近 `reconcile_window_sec`，补上断线或某次读取
   漏掉的事件；保存的 cursor 继续覆盖比窗口更长的停机。不需要公网地址或入站端口。
5. **Claude home（可选）。** 想让机器人的 session 与你自己的分开，就给它一个
   独立的 Claude Code 配置目录，在那里登录一次，再设置 `claude.home`：
   ```sh
   CLAUDE_CONFIG_DIR=<directory> claude     # sign in, then quit
   ```
6. **聊天指令词。** 批准、中止和 profile 命令在你为它们选定词语之前都是**关闭**的
   （`approval.approve`、`approval.reject`、`commands.abort`、`commands.profile`）。
7. **先检查，再重启服务。** `doctor`、`status`、`forget`、`ids` 和 `run` 都会自行读取
   `install.env_file` 指定的 secrets 文件，无需事先 export：
   ```sh
   sage-chatops doctor
   launchctl kickstart -k gui/$(id -u)/sage-chatops   # macOS
   systemctl --user restart sage-chatops               # Linux
   ```

想在前台运行：`sage-chatops -config <file> run`。
`sage-chatops uninstall` 会移除服务、二进制和 shim，但保留配置、secrets 和数据。

### lark-cli shim

`install --shim` 会在 `install.shim_dir`（默认 `~/.local/bin`，它在 `PATH` 中必须排在最前）
放一个名为 `lark-cli` 的链接。链接指向 `sage-chatops`；以这个名字启动时，它先拿到共享锁，
再运行真正的 `lark-cli`，后者的位置记录在二进制旁边的 `sage-chatops.shim.json` 中。
安装程序从不替换不是它自己创建的文件：

* 如果真正的 `lark-cli` 就在 shim 要放的位置，安装会停下，请你把真正的二进制挪走并传
  `--real-cli <new path>`，或换一个 `--shim-dir`；
* 该位置上的任何其他外来文件也会让安装停止。

---

## 与 bot 对话

| 你发送 | 结果 |
|---|---|
| `@bot <question>` | 在你提问的地方作答：主聊天或同一话题 |
| 只发 `@bot` | 机器人查看最近的上下文和附件并加以解释 |
| `@bot <approve word>` | 执行本 scope 中待审批的变更，一次 |
| `@bot <reject word>` | 丢弃这些变更 |
| `@bot <abort word>` | 停止本 scope 的运行 |
| `@bot <profile word>` | 列出各 profile 及健康标记；◀ 标出当前 profile |
| `@bot <profile word> 2` / `… <exact name>` | 把本群切换到该 profile（不做部分名称猜测） |

每个词都可配置，默认都不设置。

### 变更审批

回答在 **observe** 模式下运行：guide 禁止变更，只允许 `claude.observe_tools`。
模型需要做变更时，在回答末尾每项变更写一行：

```
[[needs-approval]] restart worker-2 on the staging cluster
```

机器人去掉这些行，把它们显示在 *Changes waiting for approval* 下，并为当前 scope
记住它们。随后审批人在**同一** scope 回复批准词；变更以 **act** 模式
（`claude.act_tools`、`claude.act_mode`）在同一 session 中执行一次。
拒绝词、该 scope 内的另一个问题（其回答上方显示 `texts.superseded`），或超过
`limits.approval_ttl_sec`，都会丢弃它们；配置了 `chats[].approvers` 时，只有审批人的
拒绝词或问题才能结束等待（见下文）。
未配置批准词时，提出的变更会显示但无法执行。标记由 `approval.marker` 配置。

谁是审批人，按群用 `chats[].approvers` 配置：

* **为空**（默认）：只有提出这个问题的人；
* **已配置**：只有名单里的人，提问者不在名单里就不能批。
  适用于提问的人（产品、运营）判断不了变更风险、需要工程师或服务负责人拍板的场景。

审批人即使不在 `askers` 里，发的消息也会被接收，因此审批人也能自己提问：
把某人列进 `approvers`，等于同时允许他提问和审批。

其他人发批准词或拒绝词，会收到 `texts.not_approver` 的提示，变更继续等待。
配置了 `approvers` 时，其他人（包括提问者本人）发的新问题照常作答，但既不丢弃也不替换
待审批变更；其回答里提出的变更只显示、不入队（`texts.approval_busy`）。
只有审批人的批准词、拒绝词或其本人的新问题，或超过 `limits.approval_ttl_sec`，才结束等待。
未配置 `approvers` 时，该 scope 内任何新问题仍会替换待审批变更。
旧版本保存、没有记录提问者的待审批变更，一律拒绝（fail-closed），直到超时失效。

---

## 配置

JSONC 格式（允许注释和尾逗号），启动时读取一次；修改后需重启。运行时唯一的写入是
群的 `profile`，写入时保留注释和其余所有字节不变。**`config.example.jsonc` 列出并解释了
每一个键**（缺一个测试就会失败），因此下表只给出结构。

通用规则：

* **外部调用一律是参数列表**，从不是 shell 字符串。`{name}` 占位符会被填充；
  所有占位符都为空的参数会被丢弃（可选 flag 写成 `--flag={value}`）；`{tool}` 和
  `{add_dir}` 按每一项重复该参数。未知占位符会阻止启动。
* **Secrets** 写成 `"env:VARIABLE"`；`signing_key` 只接受这种写法。
* **部署相关的值都没有默认值**：id、webhook、目录、模型、聊天指令词和链接在你设置前
  都为空。只有可执行文件名 `claude` / `lark-cli` 和中性数值有默认值。

| 分组 | 用途 | 键 |
|---|---|---|
| `bots[]` | 机器人身份 | `name`, `member_id`, `webhook`（启用 `im.events.enabled` 时可留空）, `signing_key` |
| `chats[]` | 服务的群 | `name`, `group_id`, `bot`, `askers`（空 = 任何人）, `approvers`（空 = 提问者本人；配置后只有他们能结束等待，且不在 `askers` 里也能提问）, `cwd`, `profile` |
| `claude` | Claude Code 如何启动 | `exec`, `argv`, `env`, `home`, `model`, `cwd`, `add_dirs`, `mcp_file`, `observe_tools`, `act_tools`, `act_mode`, `guide_file`, `health_prompt`, `max_chars`, `profiles[]`（`name`, `home`, `exec`, `model`） |
| `im` | 聊天适配器 | `adapter`, `cli`, `ops`（各操作的 argv）, `events`（`enabled`, `reconcile_sec`, `reconcile_window_sec`, `retry_sec`）, `lock_file`, `thread_link`, `reaction`, `keep_token_fresh`, `renew_ahead_sec`, `renew_check_sec`, `renew_retry_sec`, `alert_after_failures`, `alert_quiet_sec`, `webhook_timeout_sec` |
| `limits` | 时间与大小 | 见下一节 |
| `approval` | 变更审批 | `marker`, `approve`, `reject` |
| `commands` | 聊天指令词 | `abort`, `profile` |
| `texts` | 机器人写出的所有文字 | 每条消息一个键；`{name}` 标记会被填充 |
| `outbound` | 内容过滤 | `argv`, `on_error`（`withhold` / `deliver`） |
| `alert` | 额外告警钩子 | `argv`（`{chat}` `{title}` `{body}`） |
| `log` | 守护进程日志 | `level`, `max_mb`, `keep` |
| — | 数据位置 | `data_dir` |
| `install` | 由安装程序读取 | `label`, `bin_dir`, `shim_dir`, `env_file` |

占位符：`claude.argv`/`env` —— `{prompt} {model} {mcp} {resume} {mode}
{guide} {tools} {home} {cwd}`，列表型 `{tool} {add_dir}`（除非使用 `{prompt}`，
prompt 走 stdin）。`im.ops` —— `read_recent` `{group_id} {since}`，
`read_window` `{group_id} {since}`，
`read_before` `{group_id} {until} {count}`，`read_thread` `{thread_id}`，
`fetch_image` `{message_id} {key} {file}`，`react` `{message_id} {emoji}
{body}`，`thread_card` `{message_id} {card}`，`thread_text` `{message_id}
{text}`，`whoami`，`renew`，`event_consume`，`send_card` `{group_id} {card}`，
`send_text` `{group_id} {text}`。`im.thread_link` —— `{group_id} {message_id}
{thread_id}`。`outbound.argv` —— `{chat} {sender}`。

**Profile。** profile 来自 `claude.profiles` 列表。profile 中为空的字段回落到 `claude`
一节。切换时先对 profile 做健康检查，再把名字存进该群的 `profile`；`home` 不同的
profile 会让该群的会话重新开始，因为 session 归属于某个 Claude home。

**出站过滤。** 过滤程序从 stdin 收到 JSON `{"content","chat","sender","question"}`，
输出 `{"action":"allow"}`、`{"action":"replace",
"text":"…"}` 或 `{"action":"block"}`。`examples/filter` 是一个最小的 Go 实现。
项目不附带任何规则。

---

## 默认值及理由

| 键 | 默认值 | 理由 |
|---|---|---|
| `limits.poll_sec` | 8 | 每次轮询都会启动一个 `lark-cli` 进程。相比几十秒的模型运行，8 秒的拾取延迟很小，同时让进程开销和 API 调用保持适度。启用 `im.events.enabled` 后由 `im.events.reconcile_sec` 取代它作为轮询间隔。 |
| `limits.poll_backoff_max_sec` | 240 | 读取失败后间隔逐次翻倍，最多 4 分钟：故障期间足够安静，恢复后又能较快察觉。 |
| `limits.rescan_threads` | 5 | 有 session 的话题每次轮询都重读，以捕获旧根消息下的回复；5 个足以覆盖活跃讨论，又不会成倍增加调用。 |
| `limits.queue_depth` | 32 | 每个群一次只答一个问题；排队超过 32 个说明出了问题，丢弃好过无限积压。 |
| `limits.answer_timeout_sec` | 900 | 带 MCP 工具的 agent 式运行常常要几分钟；15 分钟能止住失控的运行，又不会打断真正的排查。 |
| `limits.progress_at_sec` | 90, 300, 720 | 沉默 1.5 分钟时大家开始犯嘀咕；之后再发两条，不持续刷屏。 |
| `limits.context_minutes` / `context_cap` | 20 / 12 | 问题通常指向最近几分钟说过的话；12 条消息足以承载，又不会淹没问题本身。 |
| `limits.thread_memory` | 32 | 保留的话题 session 数，超出后遗忘最久未用的那个。 |
| `limits.dedup_memory` | 4096 | 相当于繁忙群几天的流量；代价只是状态文件里几 KB。 |
| `limits.thread_retry_gaps_sec` | 5, 20, 60, 180 | 话题回复用的是你的凭证，通常几分钟内就能恢复；逐渐拉长的间隔在发主聊天通知前留出约 4.5 分钟。 |
| `limits.rollover_turns` / `hours` / `kb` | 30 / 12 / 768 | 长 session 会变慢变贵；交接说明保留有用的部分。半个工作日是自然的分界点。 |
| `limits.approval_ttl_sec` | 900 | 批准应紧跟提议；15 分钟后情况可能已经变了。 |
| `limits.probe_timeout_sec` / `probe_cache_sec` | 45 / 600 | 一句话的健康检查要么很快答上，要么根本答不上；十分钟内两次列出 profile 会复用结果。 |
| `limits.startup_probe_sec` | 60 | 启动后的第一次调用可能还要刷新凭证，所以稍微放宽。 |
| `limits.hook_timeout_sec` | 20 | 过滤和告警钩子应当在本地且快速。 |
| `im.renew_ahead_sec` / `renew_check_sec` / `renew_retry_sec` | 300 / 900 / 30 | 过期前五分钟续期；其余时间每 15 分钟检查一次；在续期窗口内快速重试。 |
| `im.alert_after_failures` / `alert_quiet_sec` | 3 / 3600 | 一次读取失败是噪音；连续三次且无人登录才是真问题。每小时最多告警一次。 |
| `im.webhook_timeout_sec` | 10 | webhook 请求很小；更慢就是网络问题。 |
| `im.events.reconcile_sec` | 300 | 启用事件后，兜底轮询每 5 分钟一次；实时性由长连接负责，定时器只限制漏掉的消息或失效的事件流能潜伏多久。 |
| `im.events.reconcile_window_sec` | 1800 | 每次兜底回看最近 30 分钟，事件流或某次读取漏掉的 @ 仍能被发现。`im.ops.read_window` 从新到旧分页读取（`--page-all`，最多 20 × 50 条），繁忙的窗口不会被单页截断；已处理的 id 会去重，更长的停机由 cursor 单独覆盖。 |
| `im.events.retry_sec` | 5 | 事件消费者首次重连延迟；每次失败翻倍，最多到 `limits.poll_backoff_max_sec`。 |
| `claude.max_chars` | 40000 | 超过这个长度聊天卡片就没法读了；它也限定了卡片拆分的上限。 |
| `log.max_mb` / `keep` | 20 / 3 | 以有限的磁盘开销保留几天的排障历史。 |
| `im.reaction` | `Typing` | 中性的"已看到、处理中"表情类型；设为 `none` 关闭。 |

---

## 命令行

```
sage-chatops [-config FILE] COMMAND
```

| 命令 | 用途 |
|---|---|
| `run` | 服务所有群（默认）。Claude Code 启动检查失败时，先向受影响的群发卡片，再以退出码 75 退出；服务管理器 45 秒后重试。 |
| `doctor` | 每项检查一行——配置、IM 登录、各群的 Claude Code、webhook 主机可达性（仅 TCP，不发任何消息；没有 webhook 的群跳过）、工作目录——每个失败项下给出修复方法 |
| `status` | 按群列出：群、profile、读取 cursor、session、待审批项、记住的 id |
| `forget CHAT` | 丢弃某个群的会话和待审批项；cursor 和已见 id 保留，因此不会重复作答（之后需重启守护进程） |
| `ids GROUP [N]` | 按时间正序列出某群最近 N 条消息（默认 20，最多 50），附发送者 id 和每个被 @ 者的 id；配置未填完时也能用 |
| `install` | 安装二进制、配置模板、secrets 文件和用户级服务。flag：`--dry-run`（只打印计划）、`--no-service`、`--shim`、`--real-cli PATH`、`--shim-dir DIR`、`--bin DIR`、`--secrets FILE`、`--data DIR`、`--name LABEL`；为空的 flag 回落到配置中的 `install` 键 |
| `uninstall` | 停止并移除服务、二进制和 shim（shim 仅在由 `install` 写入时才移除）；`--dry-run`、`--name`、`--bin`、`--shim-dir` |
| `cli-guard ARGS` | 持有共享锁运行真正的 `lark-cli`（shim 就是这么做的） |
| `version` | 构建版本 |

---

## 风险模型

| 风险 | 限制手段 | 剩余风险 |
|---|---|---|
| 群里任何人都能让 Claude 在你的工作目录里执行操作 | 默认 observe 模式；变更需要同一 scope 内由提问者本人发出批准词（配置了 `chats[].approvers` 时只认名单里的人），且只执行一次；`chats[].askers` 可收窄谁能提问 | guide 只是指令，不是沙箱，`observe_tools` 也可能过宽（一个通用 shell 工具就让它形同虚设）。凡是工作目录能触达的 MCP server 和 CLI，都应视为群成员可触达。 |
| 通过聊天内容进行 prompt 注入 | 消息正文在带标签的块内做转义；上下文标注为背景信息 | 模型仍可能被它读到的内容说服。act 工具要保持窄。 |
| 凭证泄露 | webhook 和密钥只能经 `env:` 提供；secrets 文件和配置为 600 权限，数据目录为 700；日志只记录模板，不记录消息正文或 webhook URL | 能登录你用户账号的人都能读到它们。 |
| 你的用户 token 被两个进程同时刷新 | 守护进程的每次 `lark-cli` 调用都持有同一把跨进程锁；可选的 shim 让你的终端和其他 agent 也在这把锁后排队 | 不经 `lark-cli` 直接调用平台 API 的工具不在覆盖范围内。 |
| 以你的名义回复 | `texts.relay_label` / `texts.relay_footer` 可给话题回复加标注（默认都为空） | 回复仍显示为你本人。 |
| 话题内容泄露给全群 | 话题回复最终失败时，主聊天只收到一条简短通知，绝不包含回答 | — |
| Shell 注入 | 命令都是参数列表，不经过 shell | — |
| 敏感输出 | 可选的外部过滤器（`outbound`），默认失败即拦截（fail-closed） | 不附带规则，需要你自己提供。 |

---

## 已知缺口

* 机器人只在机器开机、未休眠且在线时工作；之后会从 cursor 处补上。
* 每个群同时只跑一次；成本随群数和 session 长度增长（轮换限制了后者）。
* webhook 发出的消息无法编辑，也拿不到其 id，因此没有实时更新的卡片。
* webhook 不能往话题里发消息；话题回答使用你的身份。
* 长连接输入需要自建应用机器人和相应事件权限；只授予窄的群 @ 机器人消息权限时，
  @ 的对象必须是应用机器人；授予更宽的群消息权限时，应用机器人也能观察到对自定义
  机器人的 @。断线后事件不会重放，补漏由每 5 分钟回看最近 30 分钟并按 id 去重的
  兜底轮询负责。消息事件只带发送者的
  open_id 而没有显示名，因此由事件接纳的问题在 prompt 里按 id 署名（上下文读取仍会
  提供名字）。
* 安全窗口的读取受 `im.ops.read_window` 限制（默认 20 页 × 50 条，从新到旧）。如果
  30 分钟内有超过 1000 条消息，窗口只会被部分重读；遇到这么繁忙的群请调高
  `--page-limit`。
* 根消息早于 cursor 的话题，只有在已有 session 时，其下的回复才会被看到
  （最近的 `rescan_threads` 个会被重读）。在旧话题深处第一次 @ 机器人会被漏掉。
* @ 出现在尚无回复的话题根消息上时，会在主聊天作答。
* `lark-cli` 的输出按宽松方式解析（可选的 `data` 外层、id 可为字符串或对象、时间可为秒、
  毫秒或文本）；格式变化仍可能需要更新适配器。token 过期时间取自 `auth status` 中
  任一提到 "expire" 但不含 "refresh" 的用户字段；找不到时，续期退回到定期检查。
* `cli-guard`、`install` 和 `ids` 读取配置时不解析 `env:` 值、也不做校验；
  文件无法读取时，`cli-guard` 使用默认锁路径。
* **token 续期未经验证。** 默认的 `im.ops.renew` 调用
  `/open-apis/authen/v1/user_info`，预期一次已鉴权的调用会让 `lark-cli` 刷新即将过期的
  用户 token。这一点**尚未用真实账号验证**；如果你的 token 仍会失效，就把 `renew`
  指向一个确实会刷新 token 的调用，或关闭 `keep_token_fresh`，依靠登录告警。

---

## 接入其他 IM

当前只内置飞书 / Lark。bot 核心只通过 `internal/im/im.go` 里的接口与聊天平台交互，
因此接入其他平台需要写一个适配器。
[docs/adding-an-im-adapter.zh-CN.md](docs/adding-an-im-adapter.zh-CN.md) 说明了各接口
及其调用时机、飞书适配器如何对应这些接口、新适配器在哪里注册、钉钉和企业微信在读消息与
发消息上各提供什么（附能力对照表和缺失能力的降级方式），以及如何用假实现和本地端到端
运行来测试适配器。

---

## 参与开发

| 包 | 职责 |
|---|---|
| `cmd/sage-chatops` | 入口 |
| `internal/app` | 组装与命令行、`ids`、shim 入口 |
| `internal/install` | `install` / `uninstall`：计划、shim 检查、服务模板（内嵌） |
| `internal/bot` | 每个群的 worker：准入、审批流程、prompt 与上下文、投递、进度、中止、profile、轮换 |
| `internal/im` | 适配器契约；`internal/im/feishu` 实现它（lark-cli 客户端、webhook、卡片、token 续期） |
| `internal/runner` | `claude` 调用：argv、超时、进程树终止、stream-json 解析 |
| `internal/config` | 配置 schema、默认值、校验、profile 回写 |
| `internal/state` | 每个群的状态，原子写入 |
| `internal/filter` | 出站过滤 |
| `internal/flock` | 跨进程锁（`flock(2)`）加进程内互斥锁 |
| `internal/tmpl` | argv 模板展开 |
| `internal/jsonc`, `execx`, `logx`, `testutil` | 辅助包 |
| 仓库根目录 | 为 `install` 内嵌 `config.example.jsonc` |
| `examples/filter` | 出站过滤示例 |

仓库只包含 Go 代码；服务定义是内嵌进二进制的文本模板。

所有外部程序和 webhook 都在接口之后，测试中用假实现替代；安装程序对服务管理器的调用
是注入的，只做记录：

```sh
go build ./... && go vet ./...
go test -race -gcflags="all=-l -N" -cover ./...
```
