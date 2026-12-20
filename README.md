# sage-chatops

**English** | [简体中文](README.zh-CN.md)

A small daemon that lets a team ask questions in a group chat and get answers
from **Claude Code running on your own machine**. Someone @-mentions the bot,
the daemon runs `claude --print` in a working directory you picked, and the
reply comes back to the chat as a card.

What the bot can actually do is decided by that working directory: its
`CLAUDE.md`, skills, MCP servers and command-line tools. The daemon itself only
carries messages back and forth and enforces the approval step for changes.

The included chat adapter targets Feishu / Lark. It reads the chat with the
public [`lark-cli`](https://github.com/larksuite/cli) signed in as **you** (the
operator) and posts on the main chat surface through a custom-bot **incoming
webhook**. It can instead receive @-mentions over a Feishu **event long
connection** (a WebSocket, no public callback URL); polling stays on as a
reconciliation fallback. In that mode the app bot can also post through
`lark-cli`, so no custom-bot webhook is needed. See step 4 under
[Getting started](#getting-started).

**Platforms:** Feishu / Lark is built in. For DingTalk, WeCom and other
platforms, see [Other IM platforms](#other-im-platforms).

> Module path: `github.com/wjyfelen/sage-chatops`. Forks should change it in `go.mod` and the import paths.

---

## Contents

1. [How a question travels](#how-a-question-travels)
2. [Getting started](#getting-started)
3. [Talking to the bot](#talking-to-the-bot)
4. [Settings](#settings)
5. [Defaults and why](#defaults-and-why)
6. [Command line](#command-line)
7. [Risk model](#risk-model)
8. [Known gaps](#known-gaps)
9. [Other IM platforms](#other-im-platforms)
10. [Working on the code](#working-on-the-code)

---

## How a question travels

### Architecture

```mermaid
flowchart LR
    subgraph Chat["Group chat (Feishu / Lark)"]
        U["member: @bot question"]
        CARD["answer card"]
        TH["thread reply"]
    end

    subgraph Host["Your machine"]
        subgraph Bot["sage-chatops (Go, one binary)"]
            POLL["poller<br/>per chat"]
            Q["queue"]
            W["worker<br/>one run per scope"]
            ST[("state<br/>data_dir, atomic JSON")]
            F["outbound filter<br/>(optional hook)"]
        end
        CLI["lark-cli<br/>(operator identity)"]
        CC["claude --print<br/>in your working dir"]
        WD["working dir:<br/>CLAUDE.md · skills · MCP"]
        CFG["config.jsonc + secrets.env<br/>(outside the repo)"]
    end

    U -- "read messages" --> CLI --> POLL
    POLL --> Q --> W
    W <--> ST
    W -- "prompt: context + question + guide" --> CC
    CC --- WD
    CC -- "stream-json answer" --> W
    W --> F
    F -- "incoming webhook" --> CARD
    F -- "lark-cli reply" --> TH
    CFG -. "every external call:<br/>argv templates, ids, webhooks" .-> Bot
```

Changes proposed by Claude are never run directly: the answer carries an
approval marker, the bot posts an approval card, and only an approve word from
the chat starts a second run with the act-level tools (see
[Approval of changes](#approval-of-changes)).

### Typical scenarios

There are two input paths. By default the worker polls with a cursor. With
`im.events.enabled`, a long-lived `lark-cli event consume` process pushes
`im.message.receive_v1` events into the same workers. A safety poll still
runs every `im.events.reconcile_sec` (default 5 min) and re-reads the last
`im.events.reconcile_window_sec` of conversation (default 30 min), so a
mention missed by the stream or by an earlier read is caught without answering
a question twice; the cursor still covers downtime longer than that window.
Events are not a queue: the platform does not replay what was sent while the
stream was down.

**1. A question in the main chat**

```mermaid
sequenceDiagram
    autonumber
    actor M as Member
    participant C as Group chat
    participant L as lark-cli
    participant B as sage-chatops
    participant CL as claude --print
    participant W as Webhook
    M->>C: @bot why did last night's job fail?
    loop every limits.poll_sec
        B->>L: read_recent (since cursor)
        L-->>B: new messages
    end
    B->>B: keep: mentions the bot, asker or approver allowed, not seen before
    B->>L: react (Typing) on the question
    B->>L: read_before → context (last 20 min, max 12)
    B->>CL: guide (observe) + context + question, resume scope session
    Note over B,W: progress notes at 90s / 300s / 720s if still running
    CL-->>B: stream-json answer
    B->>B: outbound filter (if configured)
    B->>W: answer card
    W-->>C: card shown in the chat
    B->>B: save session id and cursor (atomic write)
```

**2. A change that needs approval**

```mermaid
sequenceDiagram
    autonumber
    actor M as Member
    participant B as sage-chatops
    participant CL as claude --print
    participant C as Group chat
    M->>B: @bot the worker is stuck, can you restart it?
    B->>CL: observe mode (read-only tools)
    CL-->>B: diagnosis + "[[needs-approval]] restart worker-2"
    B->>C: answer card + "Changes waiting for approval"
    alt approve word from an approver, same scope, within approval_ttl_sec
        M->>B: @bot <approve word>
        B->>CL: act mode (act_tools), same session, run the listed change once
        CL-->>B: result
        B->>C: result card
    else reject word / another question (an approver's, when approvers are set) / timeout
        B->>B: drop the pending change
        B->>C: "Pending changes dropped" (reject) or "replaced" (new question)
    end
```

**3. A question asked inside a thread**

```mermaid
sequenceDiagram
    autonumber
    actor M as Member
    participant B as sage-chatops
    participant L as lark-cli
    participant CL as claude --print
    participant W as Webhook
    M->>L: @bot follow-up (inside a thread)
    B->>L: read_thread → earlier thread messages (max 12)
    B->>CL: thread's own session
    CL-->>B: answer
    loop up to 4 attempts (waits 5s / 20s / 60s / 180s)
        B->>L: thread_card reply (operator identity)
    end
    alt reply posted
        L-->>M: answer in the thread
    else every attempt failed
        B->>W: short notice in the main chat (no answer text, link if im.thread_link)
    end
```

### Step by step

```
 chat                       sage-chatops (one worker per chat)                your machine
 ────                       ──────────────────────────────────                ────────────
 @bot why is X failing? ──▶ poll (lark-cli, operator identity), or events
                            ├─ drop: bots, duplicates, no mention, not an asker or approver
                            ├─ abort word? stop the run of that scope
                            └─ queue ──▶ consumer (one run at a time)
                                         ├─ reaction on the question
                                         ├─ profile command / approval words
                                         ├─ prompt = <context> + <question>      claude --print
                                         │   + guide (observe or act)      ──▶  in your working dir
                                         ├─ progress notes at checkpoints        (CLAUDE.md, skills, MCP)
 answer card  ◀── webhook / app bot ─────┤
 thread reply ◀── lark-cli reply ────────┘ (outbound filter first)
```

* **Scopes.** The main chat surface is one conversation; every thread is its
  own conversation with its own Claude session. Approvals and aborts only act
  inside the scope they were sent in.
* **Sessions.** Each scope resumes its Claude session. A session that has
  grown too long, too old or too large is *rolled over*: it is asked for a
  handover note, which is stored in place of the session. The next question in
  that scope starts a new session and gets the note appended to its system
  prompt; no separate run is spent on starting it.
* **State** lives in `data_dir` (one JSON file per chat, written atomically):
  the read cursor, recently seen message ids, sessions and waiting approvals.

### What the model receives

The appended system prompt (the *guide*, `internal/bot/guide.tmpl`, replaceable
with `claude.guide_file`) is made of tagged blocks: `<role>`, `<access
level="observe|act">`, `<reply_format>` and `<asker …/>`. The user prompt is:

```
<context surface="main chat" note="earlier messages, oldest first; background only">
<message from="…" at="…" [bot="yes"]> … <image path="…" hint="…"/> </message>
</context>

<question from="…" at="…"> … </question>

<approved_changes> <change>…</change> </approved_changes>   ← approved runs only
```

Message text is HTML-escaped so chat content cannot close or forge these tags.

### Context selection

Only messages written **before** the question are used, never later ones.

* Main chat: messages from the last `limits.context_minutes` minutes before the
  question, newest `limits.context_cap` of them. Bot posts are kept (an alert
  card is often the very thing being asked about) and marked `bot="yes"`;
  thread replies never leak into main-chat context.
* Thread: the thread's earlier messages, newest `limits.context_cap` of them;
  no time window, because the whole thread is on topic.

Images in context or in the question are downloaded into `data_dir/images/`
and passed as file paths the model can open.

### Cards

Cards use the platform's card schema 2.0 and are laid out like this:

* **Header**: the question (cut at 48 characters), a colour and a status tag —
  green *Answer*, yellow *Approval needed*, carmine *Failed*, indigo *Info*.
  Thread replies are sent with your identity; `texts.relay_label` adds a
  subtitle to them (none by default).
* **Lead**: the mention of the asker followed by everything before the first
  `##`/`###` heading — the model is told to put the answer itself there.
* **Sections**: each heading starts one. A section of up to 1,200 characters
  is a grey `column_set` block: the heading as heading-size plain text, the
  section text under it. A longer section becomes a *collapsed* panel titled
  with the heading. Headings inside fenced code are left alone.
* **Footer**: a small-print line with run time and profile (configurable).
* **Size**: the budget per card is 19,488 bytes of card JSON. It comes from the
  custom-bot webhook limit of 20 KB per request body (the reply API used for
  threads allows 30 KB, so the webhook is the binding limit), read as 20,000
  bytes, minus 512 bytes for the webhook envelope. Larger content is spread
  over several cards titled `… · 2/3`; a single oversized block is cut with a
  note. The derivation and sources are in `internal/im/feishu/card.go`.

The layout has been checked against the card schema documentation and in
tests, not by rendering it in every client.

---

## Getting started

Needs: Go 1.22+, macOS or Linux, `claude` (Claude Code) and `lark-cli` signed
in with your **user** identity (scopes to read group messages and to send
messages as you).

1. **Build and install.** `install` copies the running binary to
   `~/.local/bin`, writes the settings template, creates an empty secrets
   file and registers a user service (launchd or `systemd --user`):
   ```sh
   go build -o ./sage-chatops ./cmd/sage-chatops
   ./sage-chatops install --dry-run     # print the plan, change nothing
   ./sage-chatops install               # --shim also queues lark-cli calls; --no-service skips the service
   ```
   Settings and secrets files that already exist are never overwritten.
2. **Keep your real settings out of the repository.** The template lands in
   `~/.config/sage-chatops/config.jsonc`; edit that copy (or any file
   outside the repo, passed with `-config`) and never commit it. The template
   contains only `<placeholders>` and neutral defaults, and the bot refuses to
   start while any `<placeholder>` is left, naming each key that still has one.
3. **Bot and chat ids.** Add a custom bot to the group and put its webhook in
   the secrets file; the settings refer to it by name:
   ```sh
   echo 'SAGE_WEBHOOK_TEAM=<webhook URL>' >> ~/.config/sage-chatops/secrets.env
   # settings: "bots": [{"name": "team", "member_id": "<…>", "webhook": "env:SAGE_WEBHOOK_TEAM"}]
   ```
   For `member_id`, @-mention the bot in the group once and run
   `sage-chatops ids <group_id>`: it lists the latest messages with sender ids
   and the id of everyone mentioned. The same output gives the ids for
   `chats[].askers`. `group_id` is the chat id as `lark-cli` reports it.
4. **Long-connection input (optional).** To receive @-mentions over a Feishu
   event long connection instead of polling as the primary input:
   * Configure a self-built Feishu app with the **Bot** capability. In its
     developer console add the `im.message.receive_v1` event and set the
     subscription mode to *Use long connection to receive events*; grant the
     permission to read group messages that @ the bot and to send messages
     as the bot; publish the app and add its bot to the group.
   * Make the app's credentials available to `lark-cli` (see its
     documentation). The default `im.ops.event_consume` subscribes with
     `--as bot`. Your **user** sign-in is still needed for context reads and
     thread replies, so keep `lark-cli auth login`.
   * Set `bots[].member_id` to the app bot's id (the same `ids` command
     lists it). Leave `webhook` empty to make the app bot post main-chat
     cards through `lark-cli`; keep the custom-bot webhook if you want that
     bot to post instead.
   * Enable the stream and restart:
     ```jsonc
     "im": {"events": {"enabled": true, "reconcile_sec": 300, "reconcile_window_sec": 1800}}
     ```
   Every `reconcile_sec` the fallback re-reads the last `reconcile_window_sec`,
   so events missed during a disconnect (or by a read) are caught; the saved
   cursor still covers downtime longer than the window. No public URL or
   inbound port is required.
5. **Claude home (optional).** To keep the bot's sessions apart from yours,
   give it its own Claude Code config directory, sign in there once and set
   `claude.home`:
   ```sh
   CLAUDE_CONFIG_DIR=<directory> claude     # sign in, then quit
   ```
6. **Chat words.** Approval, abort and profile commands are **off** until you
   choose words for them (`approval.approve`, `approval.reject`,
   `commands.abort`, `commands.profile`).
7. **Check, then restart the service.** `doctor`, `status`, `forget`, `ids` and
   `run` all read the secrets file named by `install.env_file` themselves, so
   nothing has to be exported first:
   ```sh
   sage-chatops doctor
   launchctl kickstart -k gui/$(id -u)/sage-chatops   # macOS
   systemctl --user restart sage-chatops               # Linux
   ```

To run in the foreground instead: `sage-chatops -config <file> run`.
`sage-chatops uninstall` removes the service, the binary and the shim but keeps
settings, secrets and data.

### The lark-cli shim

`install --shim` puts a link named `lark-cli` in `install.shim_dir` (default
`~/.local/bin`, which must come first in `PATH`). The link points at
`sage-chatops`; started under that name, it takes the shared lock and runs the
real `lark-cli`, whose location is recorded in `sage-chatops.shim.json` next to
the binary. The installer never replaces a file it did not create:

* if the real `lark-cli` itself sits where the shim would go, it stops and
  asks you to move the real binary and pass `--real-cli <new path>`, or to
  choose another `--shim-dir`;
* any other foreign file at that place also stops the installation.

---

## Talking to the bot

| You send | What happens |
|---|---|
| `@bot <question>` | answered where you asked: main chat or the same thread |
| `@bot` with nothing else | the bot looks at the recent context and attachments and explains them |
| `@bot <approve word>` | runs the changes waiting in this scope, once |
| `@bot <reject word>` | drops them |
| `@bot <abort word>` | stops the run of this scope |
| `@bot <profile word>` | lists profiles with a health mark; ◀ marks the current one |
| `@bot <profile word> 2` / `… <exact name>` | switches this chat to that profile (no partial-name guessing) |

Every word is configurable and none is set by default.

### Approval of changes

Answers run in the **observe** mode: the guide forbids changes and only
`claude.observe_tools` are allowed. When the model needs a change it ends the
answer with one line per change:

```
[[needs-approval]] restart worker-2 on the staging cluster
```

The bot strips those lines, shows them under *Changes waiting for approval*
and remembers them for this scope. An approver then replies with an approve
word in the **same** scope; the changes run once in the **act** mode
(`claude.act_tools`, `claude.act_mode`) continuing the same session. A reject
word, another question in that scope (with `texts.superseded` shown above its
answer), or `limits.approval_ttl_sec` drops them; when `chats[].approvers` is
set, only an approver's reject word or question ends the wait (see below).
Without approve words, proposed changes are shown but cannot be run.
The marker is `approval.marker`.

Who is an approver is set per chat with `chats[].approvers`:

* **empty** (default): only the member whose question led to the proposal;
* **set**: only the listed members — the asker is not included unless listed.
  Use this when the people asking (product, operations) cannot judge the risk
  of a change and an engineer or service owner must decide.

Approvers are admitted even when they are not in `askers`, so an approver may
also ask questions of their own: listing someone in `approvers` lets them ask
as well as approve.

An approve or reject word from anyone else is answered with `texts.not_approver`
and the changes keep waiting. With `approvers` set, a new question from anyone
else (the asker included) is answered as usual but neither drops nor replaces
the waiting changes; changes its answer proposes are shown but not queued
(`texts.approval_busy`). Only an approver's approve word, reject word or own
new question, or `limits.approval_ttl_sec`, ends the wait. Without `approvers`,
any new question in the scope still replaces the waiting changes. A waiting approval saved by an older version,
which did not record its asker, is refused (fail-closed) until it expires.

---

## Settings

JSONC (comments and trailing commas allowed), read once at start; restart after
editing. The only runtime write is a chat's `profile`, which keeps comments and
all other bytes intact. **`config.example.jsonc` lists and explains every key**
(a test fails if one is missing), so the tables below only give the shape.

Rules that apply everywhere:

* **External calls are argument lists**, never shell strings. `{name}`
  placeholders are filled in; an argument whose placeholders are all empty is
  dropped (write optional flags as `--flag={value}`); `{tool}` and `{add_dir}`
  repeat the argument per item. Unknown placeholders stop the start-up.
* **Secrets** are written `"env:VARIABLE"`; `signing_key` accepts nothing else.
* **No deployment value has a default**: ids, webhooks, directories, models,
  chat words and links are empty until you set them. Only the executable names
  `claude` / `lark-cli` and neutral numbers have defaults.

| Group | Purpose | Keys |
|---|---|---|
| `bots[]` | bot identities | `name`, `member_id`, `webhook` (optional when `im.events.enabled`), `signing_key` |
| `chats[]` | served groups | `name`, `group_id`, `bot`, `askers` (empty = anyone), `approvers` (empty = the asker; when set, only they end a wait, and they may ask even outside `askers`), `cwd`, `profile` |
| `claude` | how Claude Code starts | `exec`, `argv`, `env`, `home`, `model`, `cwd`, `add_dirs`, `mcp_file`, `observe_tools`, `act_tools`, `act_mode`, `guide_file`, `health_prompt`, `max_chars`, `profiles[]` (`name`, `home`, `exec`, `model`) |
| `im` | chat adapter | `adapter`, `cli`, `ops` (per-operation argv), `events` (`enabled`, `reconcile_sec`, `reconcile_window_sec`, `retry_sec`), `lock_file`, `thread_link`, `reaction`, `keep_token_fresh`, `renew_ahead_sec`, `renew_check_sec`, `renew_retry_sec`, `alert_after_failures`, `alert_quiet_sec`, `webhook_timeout_sec` |
| `limits` | timing and sizes | see the next section |
| `approval` | change approval | `marker`, `approve`, `reject` |
| `commands` | chat words | `abort`, `profile` |
| `texts` | everything the bot writes | one key per message; `{name}` markers are filled in |
| `outbound` | content filter | `argv`, `on_error` (`withhold` / `deliver`) |
| `alert` | extra alert hook | `argv` (`{chat}` `{title}` `{body}`) |
| `log` | daemon log | `level`, `max_mb`, `keep` |
| — | data location | `data_dir` |
| `install` | read by the installer | `label`, `bin_dir`, `shim_dir`, `env_file` |

Placeholders: `claude.argv`/`env` — `{prompt} {model} {mcp} {resume} {mode}
{guide} {tools} {home} {cwd}`, lists `{tool} {add_dir}` (the prompt goes to
stdin unless `{prompt}` is used). `im.ops` — `read_recent` `{group_id} {since}`,
`read_window` `{group_id} {since}`,
`read_before` `{group_id} {until} {count}`, `read_thread` `{thread_id}`,
`fetch_image` `{message_id} {key} {file}`, `react` `{message_id} {emoji}
{body}`, `thread_card` `{message_id} {card}`, `thread_text` `{message_id}
{text}`, `whoami`, `renew`, `event_consume`, `send_card` `{group_id} {card}`,
`send_text` `{group_id} {text}`. `im.thread_link` — `{group_id} {message_id}
{thread_id}`. `outbound.argv` — `{chat} {sender}`.

**Profiles.** Profiles come from the `claude.profiles` list. A profile's empty
fields fall back to the `claude` section. Switching health-checks the profile
first and stores its name in the chat's `profile`; a profile with a different `home` starts the chat's
conversations afresh, because sessions belong to a Claude home.

**Outbound filter.** The program gets `{"content","chat","sender","question"}`
as JSON on stdin and prints `{"action":"allow"}`, `{"action":"replace",
"text":"…"}` or `{"action":"block"}`. `examples/filter` is a minimal Go
implementation. No rules ship with the project.

---

## Defaults and why

| Key | Default | Reasoning |
|---|---|---|
| `limits.poll_sec` | 8 | Each poll starts a `lark-cli` process. An 8 s pickup delay is small next to a model run of tens of seconds and keeps process churn and API calls modest. With `im.events.enabled`, `im.events.reconcile_sec` replaces it as the poll interval. |
| `limits.poll_backoff_max_sec` | 240 | After read failures the interval doubles up to 4 min: quiet enough during an outage, quick enough to notice recovery. |
| `limits.rescan_threads` | 5 | Threads with a session are re-read every poll to catch replies under old roots; five covers active discussions without multiplying calls. |
| `limits.queue_depth` | 32 | Questions are answered one at a time per chat; more than 32 waiting means something is wrong, and dropping is better than an endless backlog. |
| `limits.answer_timeout_sec` | 900 | Agentic runs with MCP tools regularly take several minutes; 15 min stops runaway runs without cutting off real investigations. |
| `limits.progress_at_sec` | 90, 300, 720 | Silence for 1.5 min is when people start wondering; then two more notes, not a steady stream. |
| `limits.context_minutes` / `context_cap` | 20 / 12 | A question usually refers to what was said in the last few minutes; 12 messages carry that without drowning the question. |
| `limits.thread_memory` | 32 | Thread sessions kept before the least recently used is forgotten. |
| `limits.dedup_memory` | 4096 | Several days of traffic in a busy group; the cost is a few KB in the state file. |
| `limits.thread_retry_gaps_sec` | 5, 20, 60, 180 | Thread replies use your credentials, which usually recover within minutes; growing gaps give ~4.5 min before the main-chat notice. |
| `limits.rollover_turns` / `hours` / `kb` | 30 / 12 / 768 | Long sessions get slow and expensive; a handover note keeps the useful part. Half a working day is a natural break. |
| `limits.approval_ttl_sec` | 900 | An approval should follow the proposal closely; after 15 min the situation may have changed. |
| `limits.probe_timeout_sec` / `probe_cache_sec` | 45 / 600 | A one-word health check either answers quickly or not at all; listing profiles twice in ten minutes reuses the results. |
| `limits.startup_probe_sec` | 60 | The first call after boot may also refresh credentials, so it gets a little longer. |
| `limits.hook_timeout_sec` | 20 | Filter and alert hooks are expected to be local and fast. |
| `im.renew_ahead_sec` / `renew_check_sec` / `renew_retry_sec` | 300 / 900 / 30 | Renew five minutes before expiry; otherwise check every 15 min; retry quickly inside the window. |
| `im.alert_after_failures` / `alert_quiet_sec` | 3 / 3600 | One failed read is noise; three in a row with nobody signed in is real. At most one alert an hour. |
| `im.webhook_timeout_sec` | 10 | Webhook posts are tiny; anything slower is a network problem. |
| `im.events.reconcile_sec` | 300 | With events enabled, the fallback poll runs every 5 min; the long connection provides the latency, while the timer bounds how long a missed message or a dead stream can go unnoticed. |
| `im.events.reconcile_window_sec` | 1800 | Each fallback re-reads the last 30 min, so a mention the stream or one read missed is still found. `im.ops.read_window` pages newest-first (`--page-all`, up to 20 × 50 messages) so a busy window is not cut off at one page. Processed ids are de-duplicated; the cursor separately covers downtime longer than the window. |
| `im.events.retry_sec` | 5 | First reconnect delay of the event consumer; it doubles per failed start up to `limits.poll_backoff_max_sec`. |
| `claude.max_chars` | 40000 | Above that a chat card stops being readable; it also bounds the card splitting. |
| `log.max_mb` / `keep` | 20 / 3 | Enough history for a few days of debugging at a bounded disk cost. |
| `im.reaction` | `Typing` | A neutral "seen, working on it" emoji type; `none` turns it off. |

---

## Command line

```
sage-chatops [-config FILE] COMMAND
```

| Command | Purpose |
|---|---|
| `run` | serve every chat (default). Exits with 75 when Claude Code fails its start-up check, after posting a card to the affected chats; the service manager retries after 45 s. |
| `doctor` | one line per check — settings, IM sign-in, Claude Code per chat, webhook host reachability (TCP only, nothing is posted; skipped for chats without a webhook), working directory — with a fix under each failure |
| `status` | per chat: group, profile, read cursor, sessions, waiting approvals, remembered ids |
| `forget CHAT` | drop a chat's conversations and approvals; the cursor and seen ids stay so nothing is answered twice (restart the daemon afterwards) |
| `ids GROUP [N]` | list the last N (default 20, at most 50) messages of a group, oldest first, with sender ids and the ids of everyone mentioned; works before the settings are filled in |
| `install` | install the binary, settings template, secrets file and user service. Flags: `--dry-run` (print the plan only), `--no-service`, `--shim`, `--real-cli PATH`, `--shim-dir DIR`, `--bin DIR`, `--secrets FILE`, `--data DIR`, `--name LABEL`; empty flags fall back to the `install` keys of the settings |
| `uninstall` | stop and remove the service, the binary and the shim (the shim only if `install` wrote it); `--dry-run`, `--name`, `--bin`, `--shim-dir` |
| `cli-guard ARGS` | run the real `lark-cli` while holding the shared lock (the shim does this) |
| `version` | build version |

---

## Risk model

| Risk | What limits it | What remains |
|---|---|---|
| Anyone in the group can make Claude act in your working directory | observe mode by default; changes need an approve word in the same scope from the member who asked, or from `chats[].approvers` when set, and run once; `chats[].askers` narrows who may ask | The guide is an instruction, not a sandbox, and `observe_tools` can be too broad (a generic shell tool defeats the purpose). Treat every MCP server and CLI reachable from the working directory as reachable by the group. |
| Prompt injection through chat content | message text is escaped inside tagged blocks; context is marked as background | A model can still be persuaded by content it reads. Keep act tools narrow. |
| Leaking credentials | webhooks and keys only via `env:`; secrets file and settings mode 600, data dir mode 700; logs show templates, not message bodies or webhook URLs | Anyone with your user account can read them. |
| Your user token being refreshed by two processes at once | every short `lark-cli` call from the daemon holds one cross-process lock; the optional shim queues your terminal and other agents behind the same lock | Tools that call the platform API without `lark-cli` are not covered. The long-connection consumer runs as the app bot and stays outside the user-token lock. |
| Replies under your name | `texts.relay_label` / `texts.relay_footer` can label thread replies (both empty by default) | They still appear as you. |
| Leaking thread content to the whole group | if a thread reply finally fails, the main chat only gets a short notice, never the answer | — |
| Shell injection | commands are argument lists, no shell is involved | — |
| Sensitive output | optional external filter (`outbound`), fail-closed by default | No rules ship; you supply them. |

---

## Known gaps

* The bot works only while the machine is on, awake and online; it catches up
  from its cursor afterwards.
* One run at a time per chat; cost grows with chats and with session length
  (rollover bounds the latter).
* Webhook posts cannot be edited and their ids are unknown, so there is no
  live-updating card.
* Webhooks cannot post into threads; thread answers use your identity.
* Long-connection input needs a self-built app bot and its event permission;
  with the narrow group permission the app bot must be the @ target, while a
  broader group-message permission lets the app bot observe mentions of a
  custom bot. Events are not replayed after a disconnect, so the 5-minute
  fallback (which re-reads the last 30 minutes and de-duplicates ids) controls
  catch-up. Message events carry the sender's open_id
  but no display name, so a question admitted by event is attributed by id in
  the prompt (context reads still provide names).
* The safety window read is capped by `im.ops.read_window` (default 20 pages
  of 50 messages, newest first). A 30-minute window with more than 1000
  messages is only partially re-read; raise `--page-limit` if a group is that
  busy.
* A reply under a thread root older than the cursor is seen only if the thread
  already has a session (the `rescan_threads` most recent ones are re-read).
  A first mention deep inside an old thread is missed.
* A mention on a thread root that has no replies yet is answered on the main
  chat.
* `lark-cli` output is parsed leniently (optional `data` envelope, ids as
  strings or objects, times as seconds, milliseconds or text); a format change
  may still need an adapter update. The token expiry is taken from any user
  field in `auth status` that mentions "expire" but not "refresh"; when none is
  found, renewal falls back to periodic checks.
* `cli-guard`, `install` and `ids` read the settings without resolving `env:`
  values or validating them; if the file cannot be read, `cli-guard` uses the
  default lock path.
* **Token renewal is unverified.** The default `im.ops.renew` calls
  `/open-apis/authen/v1/user_info` in the expectation that an authenticated
  call makes `lark-cli` refresh an expiring user token. This has **not been
  verified with a real account**; if your tokens still lapse, point `renew`
  at a call that does refresh them, or turn `keep_token_fresh` off and rely on
  the sign-in alert.

---

## Other IM platforms

Only Feishu / Lark is built in. The bot core talks to a chat platform only
through the interfaces in `internal/im/im.go`, so another platform needs an
adapter. [docs/adding-an-im-adapter.md](docs/adding-an-im-adapter.md) explains
the interfaces and when they are called, how the Feishu adapter maps onto them,
where to register a new adapter, what DingTalk and WeCom offer for reading and
posting (with a capability matrix and how to degrade missing features), and how
to test an adapter with fakes and a local end-to-end run.

---

## Working on the code

| Package | Role |
|---|---|
| `cmd/sage-chatops` | entry point |
| `internal/app` | wiring and command line, `ids`, the shim entry point |
| `internal/install` | `install` / `uninstall`: plan, shim checks, service templates (embedded) |
| `internal/bot` | per-chat worker: admission, approval flow, prompt and context, delivery, progress, abort, profiles, rollover |
| `internal/im` | adapter contract; `internal/im/feishu` implements it (lark-cli client, webhook, cards, token renewal) |
| `internal/runner` | `claude` invocation: argv, timeout, process-tree kill, stream-json parsing |
| `internal/config` | settings schema, defaults, validation, profile write-back |
| `internal/state` | per-chat state with atomic writes |
| `internal/filter` | outbound filter |
| `internal/flock` | cross-process lock (`flock(2)`) plus an in-process mutex |
| `internal/tmpl` | argv template expansion |
| `internal/jsonc`, `execx`, `logx`, `testutil` | helpers |
| repository root | embeds `config.example.jsonc` for `install` |
| `examples/filter` | example outbound filter |

The repository holds Go code only; the service definitions are text
templates embedded into the binary.

Every external program and the webhook sit behind interfaces and are faked in
tests; the installer's service-manager calls are injected and only recorded:

```sh
go build ./... && go vet ./...
go test -race -gcflags="all=-l -N" -cover ./...
```
