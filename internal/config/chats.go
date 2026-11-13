package config

import (
	"fmt"
	"os"

	"github.com/wjyfelen/claude-chatops-bot/internal/jsonc"
	"github.com/wjyfelen/claude-chatops-bot/internal/state"
)

// Launch is the effective way to start Claude Code for one chat.
type Launch struct {
	Profile string // profile name; empty when the claude defaults apply
	Home    string
	Exec    string
	Model   string
}

// Chat is a chat entry with its bot and profile already resolved.
type Chat struct {
	Index      int
	Name       string
	GroupID    string
	MemberID   string
	Webhook    string
	SigningKey string
	Askers     []string
	Approvers  []string
	Cwd        string
	Launch     Launch
}

// ResolvedChats resolves every chat entry.
func (c *Config) ResolvedChats() []Chat {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Chat, 0, len(c.Chats))
	for i, e := range c.Chats {
		out = append(out, c.resolve(i, e))
	}
	return out
}

func (c *Config) resolve(i int, e ChatEntry) Chat {
	ch := Chat{Index: i, Name: e.Name, GroupID: e.GroupID, Askers: e.Askers, Approvers: e.Approvers, Cwd: c.Claude.Cwd}
	if e.Cwd != "" {
		ch.Cwd = ExpandHome(e.Cwd)
	}
	for _, b := range c.Bots {
		if b.Name == e.Bot {
			ch.MemberID, ch.Webhook, ch.SigningKey = b.MemberID, b.Webhook, b.SigningKey
		}
	}
	ch.Launch, _ = c.LaunchFor(e.Profile)
	return ch
}

// LaunchFor returns the launch setup for a profile name ("" = claude
// defaults); ok is false when the name is unknown. Empty profile fields fall
// back to the claude section.
func (c *Config) LaunchFor(name string) (Launch, bool) {
	l := Launch{Home: c.Claude.Home, Exec: c.Claude.Exec, Model: c.Claude.Model}
	if name == "" {
		return l, true
	}
	for _, p := range c.Claude.Profiles {
		if p.Name != name {
			continue
		}
		l.Profile = p.Name
		if p.Home != "" {
			l.Home = ExpandHome(p.Home)
		}
		if p.Exec != "" {
			l.Exec = p.Exec
		}
		if p.Model != "" {
			l.Model = p.Model
		}
		return l, true
	}
	return l, false
}

// SetProfile makes chat index use profile name, in memory and in the file
// (comments and untouched bytes are preserved).
func (c *Config) SetProfile(index int, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if index < 0 || index >= len(c.Chats) {
		return fmt.Errorf("no chat at index %d", index)
	}
	if c.Path != "" {
		if err := c.persist([]any{"chats", index, "profile"}, name); err != nil {
			return err
		}
	}
	c.Chats[index].Profile = name
	return nil
}

func (c *Config) persist(path []any, v any) error {
	raw, err := os.ReadFile(c.Path)
	if err != nil {
		return err
	}
	out, err := jsonc.Set(raw, path, v)
	if err != nil {
		return err
	}
	return state.WriteFileAtomic(c.Path, out, 0o600)
}
