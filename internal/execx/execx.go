// Package execx abstracts running external commands so that every external
// dependency (the IM CLI, the claude CLI, outbound filters) can be faked in tests.
package execx

import (
	"bufio"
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

// Streamer runs a long-lived command and delivers its stdout line by line.
// onLine is called from the Streamer's goroutine; a line is complete and
// does not include the trailing newline. The child's stdin is held open so
// consumers that treat stdin EOF as a shutdown signal stay connected.
type Streamer interface {
	Stream(ctx context.Context, s Spec, onLine func([]byte)) (Result, error)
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

// Stream executes the command and calls onLine for every stdout line until
// the process exits or ctx is cancelled. Process-group cancellation and the
// output cap work as in Run; stdout itself is not retained.
func (o OS) Stream(ctx context.Context, s Spec, onLine func([]byte)) (Result, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Name, s.Args...)
	cmd.Dir = s.Dir
	if len(s.Env) > 0 {
		cmd.Env = append(os.Environ(), s.Env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{ExitCode: -1}, errors.Join(ErrNotStarted, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return Result{ExitCode: -1}, errors.Join(ErrNotStarted, err)
	}
	errb := &capBuffer{max: o.MaxOutput}
	cmd.Stderr = errb
	setProcessGroup(cmd)
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		return Result{ExitCode: -1}, errors.Join(ErrNotStarted, err)
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		onLine(append([]byte(nil), sc.Bytes()...))
	}
	scanErr := sc.Err()
	if scanErr != nil {
		// The scanner stopped before EOF (for example an oversized line);
		// cancel so a child blocked on stdout cannot keep Wait hanging.
		cancel()
	}
	waitErr := cmd.Wait()
	_ = stdin.Close()
	res := Result{Stderr: errb.Bytes(), ExitCode: exitCode(cmd, waitErr)}
	if waitErr != nil && cmd.ProcessState == nil {
		return res, errors.Join(ErrNotStarted, waitErr)
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if scanErr != nil {
		return res, scanErr
	}
	return res, waitErr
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
