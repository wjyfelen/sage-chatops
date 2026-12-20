# Adding an IM adapter

**English** | [简体中文](adding-an-im-adapter.zh-CN.md)

The bot core never talks to a chat platform directly. It only uses the
interfaces in `internal/im/im.go` (`Reader`, `Actor`, `Broadcaster`, `Auth`
and the optional `EventSource`); an *adapter* implements them for one
platform. The only built-in adapter is Feishu / Lark (`internal/im/feishu`).
This guide explains the extension points, how the Feishu adapter maps onto
them, what DingTalk and WeCom (WeChat Work) would need, and how to test a new
adapter.

> Platform facts in this guide are a starting point only. Chat platforms
> change their APIs, limits and permission models; **check the platform's
> current official documentation** before relying on any of them.

---

## Contents

1. [Extension points](#1-extension-points)
2. [The Feishu adapter as reference](#2-the-feishu-adapter-as-reference)
3. [Registering an adapter](#3-registering-an-adapter)
4. [DingTalk](#4-dingtalk)
5. [WeCom](#5-wecom)
6. [Capability matrix](#6-capability-matrix)
7. [Degrading missing capabilities](#7-degrading-missing-capabilities)
8. [Testing](#8-testing)

---

## 1. Extension points

All types live in `internal/im/im.go`. `im.Message` is the neutral message
view; `im.Card` is a neutral rich message (title, status tag, tone, Markdown
body whose `##` / `###` lines start sections, footer).

The core relies on these fields of `im.Message`:

| Field | Used for |
|---|---|
| `ID` | de-duplication, reactions, thread replies; messages without an id are ignored |
| `GroupID`, `ThreadID` | context reads and the `im.thread_link` template |
| `InThread` | `true` only for replies inside a thread: the answer then goes to the thread, otherwise to the main chat |
| `SenderID`, `SenderIsBot` | `chats[].askers` filter; bot messages are never treated as questions |
| `Mentions[].ID` | the bot answers only when `bots[].member_id` is among them (`Message.HasMention`) |
| `Text`, `ImageKeys` | the prompt; each image key is passed to `FetchImage` |
| `CreateMs` | the read cursor, context windows, thread watermarks (unix milliseconds) |

### Reader — reading with the operator identity

| Method | When the core calls it | Contract | On error |
|---|---|---|---|
| `Recent(ctx, groupID, sinceMs)` | every poll (`limits.poll_sec`, backing off up to `poll_backoff_max_sec`) with the stored cursor | messages created **at or after** `sinceMs`, oldest first, **thread replies flattened in** with `InThread=true`. Overlap is fine: ids are de-duplicated | the cursor does not move; after `im.alert_after_failures` failures in a row the core calls `Auth.Identity` and, if nobody is signed in, posts a sign-in alert (at most once per `im.alert_quiet_sec`) |
| `Window(ctx, groupID, sinceMs)` (optional, `WindowReader`) | event-mode safety poll (`im.events.reconcile_sec` when enabled) | same shape as `Recent`, but should page through a recent window instead of returning one page; overlap is fine | logged; the cursor round that already succeeded still proceeds |
| `Earlier(ctx, groupID, untilMs, n)` | background for a main-chat question (`limits.context_cap + 1` messages), and the `ids` command (n ≤ 50) | up to `n` messages created **at or before** `untilMs`, oldest first | logged; the question is answered without background |
| `Thread(ctx, threadID)` | background for a thread question, and every poll for the `limits.rescan_threads` most recent threads that have a session | the root and all replies, oldest first | logged; that thread is skipped this round |
| `FetchImage(ctx, messageID, key, dir)` | once per key in `Message.ImageKeys` of a question | save the image under `dir` (create it, mode 0700) and return the file path | logged; the prompt says the image is missing |

The cursor only advances over main-chat messages (`InThread=false`), so a
`Recent` that never returns main-chat messages keeps re-reading the same window.

### Actor — writing with the operator identity

| Method | When | On error |
|---|---|---|
| `React(ctx, messageID, emoji)` | right after a question is accepted; `emoji` is `im.reaction` (`"none"` or empty disables the call) | logged only |
| `ThreadCard(ctx, messageID, card)` | answering a question asked inside a thread | the core falls back to `ThreadText(card.PlainText())` |
| `ThreadText(ctx, messageID, text)` | short replies in a thread, and the card fallback | the whole card-then-text attempt is retried after each gap in `limits.thread_retry_gaps_sec`; when every attempt fails a short notice (no answer content, plus the `im.thread_link` link) goes to the main chat |

An adapter must split content that is too large for one platform message
itself (the Feishu adapter paginates cards, see `Render` in
`internal/im/feishu/card.go`).

### Broadcaster — posting on the main chat

`PostCard` / `PostText` post where everyone in the group sees them, usually
through an incoming webhook. One Broadcaster is built per chat from its bot
(`bots[].webhook`, `bots[].signing_key`). If `PostCard` fails the core resends
the card as `PostText(card.PlainText())`; a failed `PostText` is logged.
Webhook URLs are secrets: never put them in error messages (the Feishu webhook
strips the URL from `*url.Error`).

### EventSource — optional push input

An adapter may also implement `EventSource.Run(ctx, deliver)` to push messages
instead of waiting for the poller. The core starts it once next to the polling
workers, routes each `im.Message` by `GroupID` to the matching worker, and
keeps the periodic poll running as a reconciliation fallback (the interval is
`im.events.reconcile_sec`, and each pass re-reads the last
`im.events.reconcile_window_sec`). `Run` must keep retrying its transport until
`ctx` is done; a disconnect is not a reason to return. The same
`im.Message` may arrive from both paths, so ids must be stable and the core
de-duplicates them.

### Auth — operator identity

`Identity(ctx)` returns `SignedIn`, `ExpiresMs` (0 when unknown) and a `Note`.
It is used by `doctor` ("IM CLI has a signed-in operator"), by the sign-in
alert after repeated read failures, and by the optional token keeper.

### Errors

Return a plain `error`; the core never inspects its type. Include whatever helps
the operator (exit code, stderr, platform error code) but **not** message
bodies, tokens or webhook URLs: errors end up in the log file.

---

## 2. The Feishu adapter as reference

| Interface | Feishu implementation | Where |
|---|---|---|
| `Reader.Recent` / `Earlier` / `Thread` | `lark-cli` subprocess (`im.ops.read_recent` / `read_before` / `read_thread`), output parsed leniently into `im.Message` | `internal/im/feishu/client.go`, `parse.go` |
| `Reader.Window` (optional) | `lark-cli` `im.ops.read_window`, newest-first with `--page-all`, parsed by the same list parser | `client.go` |
| `Reader.FetchImage` | `lark-cli` `im.ops.fetch_image`, run with `dir` as working directory | `client.go` |
| `Actor.React` / `ThreadCard` / `ThreadText` | `lark-cli` `im.ops.react` / `thread_card` / `thread_text` as the operator | `client.go` |
| `Broadcaster` | custom-bot incoming webhook with optional signature (`timestamp` + `sign` in the body) | `webhook.go` |
| `Broadcaster` (event mode) | `im.ops.send_card` / `send_text` as the app bot when the chat has no webhook | `botchat.go` |
| `EventSource` (optional) | `im.ops.event_consume` child (`lark-cli event consume`), one NDJSON line per event | `events.go` |
| `Auth` | `lark-cli auth status` (`im.ops.whoami`) | `client.go`, `token.go` |
| card rendering | `im.Card` → card JSON 2.0, paginated under the 20 KB webhook body limit | `card.go` |
| token keeper (optional) | `Freshener` calls `im.ops.renew` before the reported expiry | `token.go` |

Every short subprocess call holds the cross-process lock `im.lock_file`
(`internal/flock`), so the daemon, the `cli-guard` command and the optional
shim never refresh the operator token at the same time. A new CLI-based
adapter should reuse that lock for the same reason. The long-connection
consumer is the exception: it lives for the daemon's lifetime and uses the
app bot identity, so it explicitly skips the shim's lock.

---

## 3. Registering an adapter

1. Create `internal/im/<name>` with a type that implements `im.Reader`,
   `im.Actor`, `im.Auth`, and a Broadcaster type. Add
   `var _ im.Reader = (*Client)(nil)` style assertions.
2. In `internal/app/app.go` add a constructor with the same shape as
   `feishuAdapter` and register it in the `adapters` map:
   ```go
   var adapters = map[string]func(cfg *config.Config, cmd execx.OS, log *slog.Logger) adapter{
       "feishu": feishuAdapter,
       "<name>": <name>Adapter,
   }
   ```
   The constructor fills the unexported `adapter` struct: `reader`, `actor`,
   `auth`, an optional `events` source, an optional `background` loop (token
   keeping) and `broadcast func(ch config.Chat) im.Broadcaster`. `Wire` picks the
   constructor by `im.adapter` and rejects unknown names.
3. Settings (`internal/config`):
   * `im.adapter` selects the adapter (default `feishu`, `internal/config/defaults.go`).
   * `im.ops` holds per-operation argv templates. Allowed operation names and
     placeholders are `OpVars`; the defaults are `DefaultOps` in
     `internal/config/templates.go`. `fillTemplates` currently merges the
     Feishu `DefaultOps` for **every** adapter, so an adapter with other
     operations needs its own defaults and validation there.
   * `bots[].webhook` / `bots[].signing_key` reach the Broadcaster through
     `config.Chat` (`internal/config/chats.go`). `signing_key` must be an
     `env:NAME` reference (`resolveSecrets` in `internal/config/config.go`);
     keep webhooks in the secrets file as well.
4. Update `config.example.jsonc` with placeholders only (`<...>`), never real
   ids, hosts or keys.

---

## 4. DingTalk

> Directional only. Verify every point against DingTalk's current official
> documentation; the DingTalk pages could not be re-checked while writing this.

**Reading group messages.** There is no public CLI that reads a group's history
as a person. Robots of an internal enterprise app receive messages that
@-mention them, pushed either to an HTTP callback or over **Stream mode** (a
long-lived connection opened by your process). This is push, while the bot core
polls, so the usual shape is a small bridge: it receives events, stores them
locally, and the adapter's `Recent` / `Earlier` / `Thread` read from that store.
Whether the robot also sees messages that do not mention it, and whether any
history API exists for your app type, depends on the app's permissions — you
have to integrate and confirm this yourself. Without history, `Earlier` can only
return what the bridge has stored since it started.

**Posting on the main chat.** Custom robot webhook
(`https://oapi.dingtalk.com/robot/send?access_token=…`; make the host
configurable). Message types include `text`, `markdown` (`title` + `text`) and
`actionCard`; @-mentions use the `at` object (user ids or mobiles), and the
mentioned id is also expected in the text. With the "signing" security setting,
the commonly documented algorithm is: `timestamp` in milliseconds,
string to sign `timestamp + "\n" + secret`, HMAC-SHA256 keyed with the secret,
Base64, URL-encoded, appended as `&timestamp=…&sign=…` to the URL (unlike
Feishu, which puts them in the body). A rate limit per robot (commonly cited as
20 messages per minute) applies. **The official documentation is
authoritative** for message formats, size limits, rate limits and the clock
skew accepted for signatures.

**Threads and reactions.** Ordinary groups have no thread model matching
Feishu's thread replies, and a public reaction API for robots is not confirmed.
See [section 7](#7-degrading-missing-capabilities).

---

## 5. WeCom

> Directional only; the official documentation is authoritative.

**Reading group messages.** No public CLI reads group history as a person.
Options to evaluate: an application or intelligent robot that receives
@-messages through a callback, or the paid conversation-archive capability for
compliance reading. Both are push or export style, so the same local-store
bridge as for DingTalk applies, and you have to integrate and confirm the
permissions yourself.

**Posting on the main chat.** Group robot webhook
(`https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…`; make the host
configurable; the key is a secret). According to the official page
(developer.work.weixin.qq.com, document path 91770, read 2026-11):
* `markdown`: `{"msgtype":"markdown","markdown":{"content":"…"}}`, content at
  most **4096 bytes**, UTF-8. A Broadcaster must split longer cards into
  several messages on a UTF-8 boundary (bytes, not characters).
* `text`: content at most **2048 bytes**.
* @-mention: `<@userid>` inside `text` / `markdown` content; `text` also
  accepts `mentioned_list` / `mentioned_mobile_list`.
* at most **20 messages per minute** per webhook.
* There is no signature option; the key in the URL is the only secret.

**Threads and reactions.** Group robots cannot reply in threads or react; see
[section 7](#7-degrading-missing-capabilities).

---

## 6. Capability matrix

| | Read messages | Thread reply | Reaction | Main-chat card | Webhook signing |
|---|---|---|---|---|---|
| Feishu / Lark | built in (`lark-cli`, operator identity) | built in | built in | built in (card JSON 2.0) | built in (optional) |
| DingTalk | needs a bridge (callback / Stream mode) — verify | no equivalent known — degrade | not confirmed — degrade | via webhook `markdown` / `actionCard` — to implement | supported by the platform (URL parameters) — to implement |
| WeCom | needs a bridge (callback / archive) — verify | not available to group robots — degrade | not available to group robots — degrade | via webhook `markdown`, 4096-byte limit — to implement | none (key in URL) |

"To implement" means the platform offers it but this repository has no code
for it yet.

---

## 7. Degrading missing capabilities

| Missing | Recommended adapter behaviour | Effect in the core |
|---|---|---|
| threads | never set `InThread`; `Thread` returns an empty list | every answer goes to the main chat; thread rescans are no-ops |
| reactions | `React` returns `nil` without doing anything, or set `im.reaction` to `"none"` | no receipt mark |
| rich cards | `PostCard` renders Markdown, or returns an error | an error makes the core resend `card.PlainText()` via `PostText` |
| history (`Earlier`) | return what the bridge stored | less background for the model; the `ids` command shows only stored messages |
| identity / expiry | `Identity` reports `SignedIn` from the bridge's health; `ExpiresMs: 0` | `doctor` and the sign-in alert still work; no token keeping |
| size limits | split per platform limit (bytes for WeCom) | none — oversized posts are rejected by the platform otherwise |

Write any degradation down in the adapter's package comment so users know what
they get.

---

## 8. Testing

The repository rule is that every external program and HTTP endpoint sits
behind an interface and is faked in tests (`go test -race
-gcflags="all=-l -N" ./...`, coverage per package ≥ 80%).

* **CLI-based reads/writes:** use `execx.Fake` (`internal/execx/fake.go`). Its
  `Handler` receives each `execx.Spec` (name, args, dir, env) and returns a
  canned `execx.Result{Stdout: …, ExitCode: …}`; `Calls()` lets you assert the
  argv. See `internal/im/feishu/feishu_test.go` for list parsing, error exits
  and empty output.
* **Webhooks:** `httptest.NewServer` as the endpoint; assert method, JSON body
  and query string, and return the platform's success and error bodies.
  For signatures, test a **known vector** computed independently once (for
  example with `openssl dgst -sha256 -hmac`) and inject a fixed clock (`Now`
  field) so the timestamp is stable.
* **Splitting:** feed content just under, at and over the limit (multi-byte
  text included) and assert every part is within the limit and nothing is lost.
* **Lock:** if the adapter runs a CLI, assert it holds `flock` (see
  `internal/flock`) and passes `GuardHeldEnv`.
* **Shell fixtures:** do not add `.sh` files to the repository; write fake
  executables into `t.TempDir()` from the test, as `newSandbox` in
  `internal/app/app_test.go` does.

**Doctor and local end-to-end.**
1. Write a settings file outside the repository with `im.adapter` set to your
   adapter, `im.cli` pointing at a fake IM executable (one that prints canned
   JSON per operation and a signed-in identity), `bots[].webhook` pointing at a
   local receiver such as `http://127.0.0.1:<port>/hook` (an `httptest` server
   in a test, or any small local HTTP listener), and `claude.exec` pointing at a
   real or fake `claude`.
2. `sage-chatops -config <file> doctor` checks settings, the signed-in identity
   (`Auth.Identity`), Claude Code per chat, TCP reachability of the webhook host
   (nothing is posted) and the working directory.
3. `sage-chatops -config <file> ids <group_id>` exercises `Reader.Earlier`.
4. `sage-chatops -config <file> run`, then make the fake IM return a message
   that mentions `bots[].member_id`; the local receiver should get the answer
   card, and the fake IM should see the `react` call.
   `internal/app/app_test.go` automates this pattern.
