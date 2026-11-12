package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/execx"
	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

const okStream = `{"type":"system","subtype":"init","session_id":"s-1"}
not json
{"type":"assistant","message":{}}
{"type":"result","subtype":"success","is_error":false,"result":"the answer","session_id":"s-1"}
`

func newRunner() *Runner {
	return &Runner{Bin: "claude", Args: config.DefaultClaudeArgv, Env: config.DefaultClaudeEnv}
}

func TestBuildSpec(t *testing.T) {
	s := newRunner().BuildSpec(Request{
		Prompt: "q", Cwd: "/wd", Home: "/cfg", AddDirs: []string{"/src1", "/src2"}, Model: "m1",
		MCP: "/mcp.json", Guide: "sys", Resume: "s-1", Tools: []string{"Read", "Grep"}, Mode: "acceptEdits",
	})
	a := strings.Join(s.Args, " ")
	tu.Mustf(t, a == "--print --verbose --output-format=stream-json --append-system-prompt=sys --allowedTools=Read,Grep --permission-mode=acceptEdits --model=m1 --resume=s-1 --mcp-config=/mcp.json --add-dir=/src1 --add-dir=/src2", "args: %s", a)
	tu.Mustf(t, tu.Sprint(s.Dir, s.Env, string(s.Stdin), s.Name) == "/wd [CLAUDE_CONFIG_DIR=/cfg] q claude", "bad spec %+v", s)
	s2 := newRunner().BuildSpec(Request{Exec: "/bin/launcher"})
	tu.Mustf(t, tu.Sprint(s2.Args, s2.Name, len(s2.Env)) == "[--print --verbose --output-format=stream-json] /bin/launcher 0", "empty options must be omitted: %+v", s2)
	r := &Runner{Bin: "x", Args: []string{"run", "--msg={prompt}"}}
	s3 := r.BuildSpec(Request{Prompt: "hello"})
	tu.Must(t, s3.Stdin == nil && s3.Args[1] == "--msg=hello", "prompt placeholder must replace stdin")
}

func fake(out string, code int, stderr string, err error) *execx.Fake {
	return &execx.Fake{Handler: func(context.Context, execx.Spec) (execx.Result, error) {
		return execx.Result{Stdout: []byte(out), ExitCode: code, Stderr: []byte(stderr)}, err
	}}
}

func TestRunSuccessAndTruncate(t *testing.T) {
	r := &Runner{Bin: "claude", Cmd: fake(okStream, 0, "", nil), MaxOutputRunes: 3}
	res, err := r.Run(context.Background(), Request{Timeout: time.Second})
	tu.Mustf(t, !(err != nil || res.SessionID != "s-1" || !res.Truncated || !strings.HasPrefix(res.Text, "the")), "%v %+v", err, res)
}

func TestRunFailures(t *testing.T) {
	cases := []struct {
		name string
		cmd  *execx.Fake
		req  Request
		want error
		text string
	}{
		{"exit", fake("", 1, strings.Repeat("boom ", 100), errors.New("exit 1")), Request{}, nil, "exited with 1"},
		{"notstarted", fake("", -1, "", errors.Join(execx.ErrNotStarted, errors.New(`exec: "claude": executable file not found in $PATH`))),
			Request{}, nil, "could not be started: command not started exec: \"claude\": executable file not found"},
		{"killed", fake("", -1, "", errors.New("signal: killed")), Request{}, nil, "exited with -1: signal: killed"},
		{"noresult", fake(`{"type":"system","session_id":"x"}`, 0, "", nil), Request{}, ErrNoResult, ""},
		{"iserror", fake(`{"type":"result","subtype":"error_max_turns","result":"limit"}`, 0, "", nil), Request{}, nil, "reported an error"},
		{"resume", fake("", 1, "No conversation found with session ID: s-9", errors.New("x")), Request{Resume: "s-9"}, ErrResumeFailed, ""},
	}
	for _, c := range cases {
		_, err := (&Runner{Cmd: c.cmd}).Run(context.Background(), c.req)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}

func block() *execx.Fake {
	return &execx.Fake{Handler: func(ctx context.Context, _ execx.Spec) (execx.Result, error) {
		<-ctx.Done()
		return execx.Result{ExitCode: -1}, ctx.Err()
	}}
}

func TestRunTimeoutAndAbort(t *testing.T) {
	_, err := (&Runner{Cmd: block()}).Run(context.Background(), Request{Timeout: 30 * time.Millisecond})
	tu.Mustf(t, errors.Is(err, ErrTimeout), "want timeout, got %v", err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	_, err = (&Runner{Cmd: block()}).Run(ctx, Request{Timeout: time.Minute})
	tu.Mustf(t, errors.Is(err, ErrAborted), "want aborted, got %v", err)
}

func TestRunRealProcessTimeout(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30 &\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := (&Runner{Bin: script, Cmd: execx.OS{}}).Run(context.Background(), Request{Timeout: 100 * time.Millisecond})
	tu.Mustf(t, !(!errors.Is(err, ErrTimeout) || time.Since(start) > 5*time.Second), "want quick timeout, got %v after %v", err, time.Since(start))
}
