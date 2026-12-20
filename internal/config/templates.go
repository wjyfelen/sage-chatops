package config

import (
	"fmt"
	"sort"

	"github.com/wjyfelen/sage-chatops/internal/tmpl"
)

// ClaudeVars are the placeholders accepted in claude.argv and claude.env.
// "tool" and "add_dir" are list placeholders (the element repeats per item).
var ClaudeVars = []string{"prompt", "model", "mcp", "resume", "mode", "guide", "tools", "tool", "add_dir", "home", "cwd"}

// DefaultClaudeArgv starts Claude Code in print mode with stream-json output.
// Optional flags use "--flag={value}" so they vanish when the value is empty;
// the prompt goes to stdin because {prompt} is not referenced.
var DefaultClaudeArgv = []string{
	"--print", "--verbose", "--output-format=stream-json",
	"--append-system-prompt={guide}", "--allowedTools={tools}", "--permission-mode={mode}",
	"--model={model}", "--resume={resume}", "--mcp-config={mcp}", "--add-dir={add_dir}",
}

// DefaultClaudeEnv points Claude Code at the configured home; the variable is
// left unset when no home is configured.
var DefaultClaudeEnv = map[string]string{"CLAUDE_CONFIG_DIR": "{home}"}

// OpVars lists, per im.ops key, the placeholders that operation accepts.
var OpVars = map[string][]string{
	"read_recent":   {"group_id", "since"},
	"read_window":   {"group_id", "since"},
	"read_before":   {"group_id", "until", "count"},
	"read_thread":   {"thread_id"},
	"fetch_image":   {"message_id", "key", "file"},
	"react":         {"message_id", "emoji", "body"},
	"thread_card":   {"message_id", "card"},
	"thread_text":   {"message_id", "text"},
	"whoami":        {},
	"renew":         {},
	"event_consume": {},
	"send_card":     {"group_id", "card"},
	"send_text":     {"group_id", "text"},
}

// DefaultOps are the lark-cli argument templates (without the executable).
var DefaultOps = map[string][]string{
	"read_recent": {"im", "+chat-messages-list", "--as", "user", "--format", "json", "--no-reactions",
		"--chat-id", "{group_id}", "--order", "asc", "--page-size", "40", "--start={since}"},
	// Event-mode safety net: newest pages first, up to 20 pages of 50, so the
	// recent window is complete even when one page would be too small.
	"read_window": {"im", "+chat-messages-list", "--as", "user", "--format", "json", "--no-reactions",
		"--chat-id", "{group_id}", "--order", "desc", "--page-size", "50", "--start={since}",
		"--page-all", "--page-limit", "20"},
	"read_before": {"im", "+chat-messages-list", "--as", "user", "--format", "json", "--no-reactions",
		"--chat-id", "{group_id}", "--order", "desc", "--page-size={count}", "--end={until}"},
	"read_thread": {"im", "+threads-messages-list", "--as", "user", "--format", "json", "--no-reactions",
		"--thread", "{thread_id}", "--order", "asc", "--page-size", "40"},
	"fetch_image": {"im", "+messages-resources-download", "--as", "user", "--format", "json",
		"--message-id", "{message_id}", "--file-key", "{key}", "--type", "image", "--output", "{file}"},
	"react":       {"im", "reactions", "create", "--as", "user", "--message-id", "{message_id}", "--data", "{body}"},
	"thread_card": {"im", "+messages-reply", "--as", "user", "--reply-in-thread", "--message-id", "{message_id}", "--msg-type", "interactive", "--content", "{card}"},
	"thread_text": {"im", "+messages-reply", "--as", "user", "--reply-in-thread", "--message-id", "{message_id}", "--markdown", "{text}"},
	"whoami":      {"auth", "status"},
	"renew":       {"api", "GET", "/open-apis/authen/v1/user_info", "--as", "user"},
	// The long-connection stream. It stays open for the daemon's lifetime;
	// the bot identity is the only one that can subscribe to receive events.
	"event_consume": {"event", "consume", "im.message.receive_v1", "--as", "bot"},
	// Main-chat posts as the app bot, used when bots[].webhook is empty.
	"send_card": {"im", "+messages-send", "--as", "bot", "--chat-id", "{group_id}",
		"--msg-type", "interactive", "--content", "{card}"},
	"send_text": {"im", "+messages-send", "--as", "bot", "--chat-id", "{group_id}", "--text", "{text}"},
}

// OutboundVars are accepted in outbound.argv; AlertVars in alert.argv;
// LinkVars in im.thread_link.
var (
	OutboundVars = []string{"chat", "sender"}
	AlertVars    = []string{"chat", "title", "body"}
	LinkVars     = []string{"group_id", "message_id", "thread_id"}
)

func (c *Config) checkTemplates() []error {
	var errs []error
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	add(tmpl.Check("claude.argv", c.Claude.Argv, ClaudeVars...))
	for k, v := range c.Claude.Env {
		add(tmpl.Check("claude.env."+k, []string{v}, ClaudeVars...))
	}
	ops := make([]string, 0, len(c.IM.Ops))
	for k := range c.IM.Ops {
		ops = append(ops, k)
	}
	sort.Strings(ops)
	for _, k := range ops {
		vars, ok := OpVars[k]
		if !ok {
			add(fmt.Errorf("im.ops: unknown operation %q", k))
			continue
		}
		add(tmpl.Check("im.ops."+k, c.IM.Ops[k], vars...))
	}
	add(tmpl.Check("outbound.argv", c.Outbound.Argv, OutboundVars...))
	add(tmpl.Check("alert.argv", c.Alert.Argv, AlertVars...))
	add(tmpl.Check("im.thread_link", []string{c.IM.ThreadLink}, LinkVars...))
	return errs
}

func (c *Config) fillTemplates() {
	if len(c.Claude.Argv) == 0 {
		c.Claude.Argv = append([]string(nil), DefaultClaudeArgv...)
	}
	if c.Claude.Env == nil {
		c.Claude.Env = map[string]string{}
		for k, v := range DefaultClaudeEnv {
			c.Claude.Env[k] = v
		}
	}
	ops := map[string][]string{}
	for k, v := range DefaultOps {
		ops[k] = append([]string(nil), v...)
	}
	for k, v := range c.IM.Ops {
		ops[k] = v
	}
	c.IM.Ops = ops
}
