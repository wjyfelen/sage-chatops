// Package execx abstracts running external commands so that every external
// dependency (the IM CLI, the claude CLI, outbound filters) can be faked in tests.
package execx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// Spec describes one external command invocation.
type Spec struct {
	Name  string   // executable name or path
	Args  []string // arguments
	Dir   string   // working directory; empty = inherit
	Env   []string // extra environment entries (KEY=VALUE) appended to the current environment
	Stdin []byte   // optional standard input
}

// Result is the outcome of a finished command.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int // -1 when the process could not be started or was killed
}

// Commander runs external commands. Implementations must honour ctx
// cancellation by terminating the whole process tree.
type Commander interface {
	Run(ctx context.Context, s Spec) (Result, error)
}

// ErrNotStarted is wrapped when the executable could not be started.
var ErrNotStarted = errors.New("command not started")

// OS is the real Commander backed by os/exec. Each child is placed in its own
// process group so cancellation kills the entire tree.
type OS struct {
	// MaxOutput caps the captured stdout/stderr bytes (0 = unlimited).
	MaxOutput int
}

// Run executes the command and waits for it.
func (o OS) Run(ctx context.Context, s Spec) (Result, error) {
	cmd := exec.CommandContext(ctx, s.Name, s.Args...)
	cmd.Dir = s.Dir
	if len(s.Env) > 0 {
		cmd.Env = append(os.Environ(), s.Env...)
	}
	if s.Stdin != nil {
		cmd.Stdin = bytes.NewReader(s.Stdin)
	}
	out := &capBuffer{max: o.MaxOutput}
	errb := &capBuffer{max: o.MaxOutput}
	cmd.Stdout, cmd.Stderr = out, errb
	setProcessGroup(cmd)
	cmd.WaitDelay = 3 * time.Second
	err := cmd.Run()
	res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes(), ExitCode: exitCode(cmd, err)}
	if err != nil && cmd.ProcessState == nil {
		return res, errors.Join(ErrNotStarted, err)
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	return res, err
}

func exitCode(cmd *exec.Cmd, err error) int {
	if cmd.ProcessState == nil {
		return -1
	}
	if err != nil && cmd.ProcessState.ExitCode() == 0 {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

// capBuffer is a bytes.Buffer that silently drops data beyond max bytes.
// It deliberately does not embed bytes.Buffer so io.Copy cannot bypass Write
// through ReadFrom.
type capBuffer struct {
	buf bytes.Buffer
	max int
}

// Bytes returns the captured data.
func (c *capBuffer) Bytes() []byte { return c.buf.Bytes() }

func (c *capBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if c.max > 0 && c.buf.Len()+len(p) > c.max {
		room := c.max - c.buf.Len()
		if room <= 0 {
			return n, nil
		}
		p = p[:room]
	}
	_, _ = c.buf.Write(p)
	return n, nil
}
