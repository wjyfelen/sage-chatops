// Package runner invokes Claude Code headlessly (`claude -p`) with timeout,
// cancellation (whole process tree), stream-json parsing and output
// truncation.
package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wjyfelen/claude-chatops-bot/internal/execx"
	"github.com/wjyfelen/claude-chatops-bot/internal/tmpl"
)

// Errors distinguishing why a run ended without an answer.
var (
	ErrTimeout      = errors.New("claude run timed out")
	ErrAborted      = errors.New("claude run aborted")
	ErrResumeFailed = errors.New("claude could not resume the session")
)

// Request is one headless invocation.
type Request struct {
	Prompt  string
	Cwd     string
	Home    string // value of {home}
	Exec    string // executable overriding Runner.Bin (from a profile)
	AddDirs []string
	Model   string
	MCP     string
	Guide   string // appended system prompt ({guide})
	Resume  string
	Tools   []string
	Mode    string
	Timeout time.Duration
}

// Result is a finished run.
type Result struct {
	Text      string
	SessionID string
	Truncated bool
	Duration  time.Duration
}

// Runner runs claude. The executable, argv template and environment
// template all come from configuration (see config.DefaultClaudeArgv).
type Runner struct {
	Bin            string
	Args           []string          // argv template
	Env            map[string]string // environment template
	Cmd            execx.Commander
	MaxOutputRunes int // answer text cap (0 = unlimited)
}

// truncationNote is appended when the answer text is cut.
const truncationNote = "\n\n[answer shortened: it exceeded the configured length]"

// BuildSpec expands the configured templates for req. The prompt goes
// through stdin unless the argv template references {prompt}.
func (r *Runner) BuildSpec(req Request) execx.Spec {
	v := tmpl.Vars{
		Scalars: map[string]string{
			"prompt": req.Prompt, "model": req.Model, "mcp": req.MCP, "resume": req.Resume,
			"mode": req.Mode, "guide": req.Guide, "tools": strings.Join(req.Tools, ","),
			"home": req.Home, "cwd": req.Cwd,
		},
		Lists: map[string][]string{"add_dir": req.AddDirs, "tool": req.Tools},
	}
	bin := r.Bin
	if req.Exec != "" {
		bin = req.Exec
	}
	spec := execx.Spec{Name: bin, Args: tmpl.Expand(r.Args, v), Dir: req.Cwd, Env: r.env(v)}
	if !tmpl.Uses(r.Args, "prompt") {
		spec.Stdin = []byte(req.Prompt)
	}
	return spec
}

func (r *Runner) env(v tmpl.Vars) []string {
	keys := make([]string, 0, len(r.Env))
	for k := range r.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		if vals := tmpl.Expand([]string{r.Env[k]}, v); len(vals) == 1 {
			out = append(out, k+"="+vals[0])
		}
	}
	return out
}

// Run executes the request. ctx cancellation means "aborted by the user";
// the per-request timeout yields ErrTimeout. Both kill the process tree.
func (r *Runner) Run(ctx context.Context, req Request) (Result, error) {
	start := time.Now()
	runCtx := ctx
	var cancel context.CancelFunc = func() {}
	if req.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, req.Timeout)
	}
	defer cancel()
	res, err := r.Cmd.Run(runCtx, r.BuildSpec(req))
	out := Result{Duration: time.Since(start)}
	if ctx.Err() != nil {
		return out, ErrAborted
	}
	if runCtx.Err() != nil {
		return out, ErrTimeout
	}
	parsed, perr := ParseStream(res.Stdout)
	out.SessionID = parsed.SessionID
	if failed := classify(req, res, err, parsed, perr); failed != nil {
		return out, failed
	}
	out.Text, out.Truncated = truncate(parsed.Text, r.MaxOutputRunes)
	return out, nil
}

func classify(req Request, res execx.Result, runErr error, p Parsed, perr error) error {
	if req.Resume != "" && looksLikeResumeFailure(string(res.Stderr)+p.Text) {
		return fmt.Errorf("%w: %s", ErrResumeFailed, summary(string(res.Stderr)+p.Text))
	}
	if runErr != nil || res.ExitCode != 0 {
		return exitError(res, runErr)
	}
	if perr != nil {
		return perr
	}
	if p.IsError {
		return fmt.Errorf("claude reported an error: %s", summary(p.Text))
	}
	return nil
}

// exitError describes a run that did not exit cleanly. The cause reported by
// the process layer (such as "executable file not found") is kept, because a
// process that never started writes nothing to stderr.
func exitError(res execx.Result, runErr error) error {
	if errors.Is(runErr, execx.ErrNotStarted) {
		return fmt.Errorf("claude could not be started: %s", summary(runErr.Error()))
	}
	detail := summary(string(res.Stderr))
	if detail == "" && runErr != nil {
		detail = summary(runErr.Error())
	}
	return fmt.Errorf("claude exited with %d: %s", res.ExitCode, detail)
}

// resumeFailureHints are substrings Claude Code prints when a session id
// cannot be resumed.
var resumeFailureHints = []string{"no conversation found", "session not found", "could not find session", "invalid session"}

func looksLikeResumeFailure(s string) bool {
	ls := strings.ToLower(s)
	for _, h := range resumeFailureHints {
		if strings.Contains(ls, h) {
			return true
		}
	}
	return false
}

// summary returns a short single-line excerpt for user-facing error cards.
func summary(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if t, cut := truncate(s, 200); cut {
		return strings.TrimSuffix(t, truncationNote) + "…"
	}
	return s
}

func truncate(s string, max int) (string, bool) {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s, false
	}
	return string([]rune(s)[:max]) + truncationNote, true
}

// Parsed is the information extracted from stream-json output.
type Parsed struct {
	SessionID string
	Text      string
	IsError   bool
}

// ErrNoResult is returned when the stream contains no result event.
var ErrNoResult = errors.New("claude output contained no result event")

type streamEvent struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Result    string `json:"result"`
	IsError   bool   `json:"is_error"`
}

// ParseStream extracts the session id and final result from stream-json
// (one JSON object per line); non-JSON lines are ignored.
func ParseStream(out []byte) (Parsed, error) {
	var p Parsed
	found := false
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		var ev streamEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.SessionID != "" {
			p.SessionID = ev.SessionID
		}
		if ev.Type == "result" {
			found = true
			p.Text, p.IsError = ev.Result, ev.IsError || (ev.Subtype != "" && ev.Subtype != "success")
		}
	}
	if !found {
		return p, ErrNoResult
	}
	return p, nil
}
