// Package feishu is the Feishu/Lark adapter: reads and operator-identity
// writes run the public lark-cli as a subprocess, main-chat posts go through
// an incoming custom-bot webhook.
package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wjyfelen/sage-chatops/internal/execx"
	"github.com/wjyfelen/sage-chatops/internal/flock"
)

// CLIError is a failed lark-cli call. Args is the unexpanded template, so
// message bodies never end up in logs; Stderr is kept verbatim.
type CLIError struct {
	Args     []string
	ExitCode int
	Stderr   string
	Reason   string
}

func (e *CLIError) Error() string {
	return fmt.Sprintf("lark-cli %s: %s (exit=%d) stderr=%q", strings.Join(e.Args, " "), e.Reason, e.ExitCode, e.Stderr)
}

// CLI runs lark-cli. Each call holds the shared cross-process lock from
// before the process starts until it exits, so two processes can never
// refresh the operator token at the same time.
type CLI struct {
	Bin  string
	Cmd  execx.Commander
	Lock *flock.Lock // nil disables locking (tests only)
	// Env is added to every call; the daemon passes GuardHeldEnv so an
	// installed lark-cli shim does not try to take the lock a second time.
	Env []string
}

// GuardHeldEnv tells the lark-cli shim that its caller already holds the lock.
const GuardHeldEnv = "SAGE_CHATOPS_GUARD_HELD=1"

// GuardSkipEnv tells the lark-cli shim not to take the lock at all. Long-lived
// consumers (the event stream) cannot hold the daemon's lock for their whole
// lifetime; the event stream authenticates as the app bot, not the operator.
const GuardSkipEnv = "SAGE_CHATOPS_GUARD_SKIP=1"

func (c *CLI) run(ctx context.Context, tpl []string, dir string, args ...string) ([]byte, error) {
	if c.Lock != nil {
		release, err := c.Lock.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	res, err := c.Cmd.Run(ctx, execx.Spec{Name: c.Bin, Args: args, Dir: dir, Env: c.Env})
	if err != nil || res.ExitCode != 0 {
		reason := "non-zero exit"
		if err != nil {
			reason = err.Error()
		}
		return nil, &CLIError{Args: tpl, ExitCode: res.ExitCode, Stderr: string(res.Stderr), Reason: reason}
	}
	out := bytes.TrimSpace(res.Stdout)
	if len(out) == 0 {
		return nil, &CLIError{Args: tpl, Stderr: string(res.Stderr), Reason: "empty output"}
	}
	return out, nil
}

// unwrap strips an optional {"ok":..,"data":{...}} envelope and turns an
// explicit failure into an error.
func unwrap(out []byte) (json.RawMessage, error) {
	var w struct {
		OK    *bool           `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(out, &w); err != nil {
		return nil, fmt.Errorf("lark-cli output is not JSON: %w", err)
	}
	if w.OK != nil && !*w.OK {
		return nil, fmt.Errorf("lark-cli reported failure: %s", string(w.Error))
	}
	if len(w.Data) > 0 && w.Data[0] == '{' {
		return w.Data, nil
	}
	return out, nil
}
