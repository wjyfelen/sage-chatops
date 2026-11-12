// Package filter is the pluggable outbound content filter. The project
// ships no rules or keywords: the default lets everything through, and an
// external program can be configured to decide.
package filter

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/execx"
	"github.com/wjyfelen/claude-chatops-bot/internal/tmpl"
)

// Action is a filter verdict.
type Action string

// Verdicts.
const (
	Allow   Action = "allow"
	Replace Action = "replace"
	Block   Action = "block"
)

// Input is the content about to be sent plus its context.
type Input struct {
	Content  string `json:"content"`
	Chat     string `json:"chat"`
	Sender   string `json:"sender"`
	Question string `json:"question"`
}

// Decision is the verdict; Text is the replacement when Action is Replace.
type Decision struct {
	Action Action `json:"action"`
	Text   string `json:"text,omitempty"`
}

// Filter decides about outbound content.
type Filter interface {
	Check(ctx context.Context, in Input) (Decision, error)
}

// Passthrough is the default filter: it allows everything.
type Passthrough struct{}

// Check always allows.
func (Passthrough) Check(context.Context, Input) (Decision, error) {
	return Decision{Action: Allow}, nil
}

// Exec runs an external program given as an argv template (no shell): the
// Input is written to its stdin as JSON and a Decision is read from its
// stdout as JSON. Placeholders: {chat}, {sender}.
type Exec struct {
	Argv    []string
	Cmd     execx.Commander
	Timeout time.Duration
}

// Check runs the external filter.
func (e *Exec) Check(ctx context.Context, in Input) (Decision, error) {
	if e.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, e.Timeout)
		defer cancel()
	}
	body, _ := json.Marshal(in)
	argv := tmpl.Expand(e.Argv, tmpl.Vars{Scalars: map[string]string{"chat": in.Chat, "sender": in.Sender}})
	if len(argv) == 0 {
		return Decision{}, fmt.Errorf("filter command is empty")
	}
	res, err := e.Cmd.Run(ctx, execx.Spec{Name: argv[0], Args: argv[1:], Stdin: body})
	if err != nil || res.ExitCode != 0 {
		return Decision{}, fmt.Errorf("filter exited %d: %v: %s", res.ExitCode, err, res.Stderr)
	}
	var d Decision
	if err := json.Unmarshal(res.Stdout, &d); err != nil {
		return Decision{}, fmt.Errorf("filter output: %w", err)
	}
	switch d.Action {
	case Allow, Block, Replace:
		return d, nil
	}
	return Decision{}, fmt.Errorf("filter returned unknown action %q", d.Action)
}

// Guarded decides what happens when the inner filter errors or times out:
// OnError "deliver" lets the content through, anything else withholds it.
// It never returns an error.
type Guarded struct {
	Inner   Filter
	OnError string
	Log     *slog.Logger
}

// Check runs the inner filter with the fail-mode policy.
func (g *Guarded) Check(ctx context.Context, in Input) (Decision, error) {
	d, err := g.Inner.Check(ctx, in)
	if err == nil {
		return d, nil
	}
	g.Log.Error("outbound filter failed", "err", err, "on_error", g.OnError, "chat", in.Chat)
	if g.OnError == "deliver" {
		return Decision{Action: Allow}, nil
	}
	return Decision{Action: Block}, nil
}
