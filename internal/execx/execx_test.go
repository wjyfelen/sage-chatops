package execx

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tu "github.com/wjyfelen/sage-chatops/internal/testutil"
)

func TestOSRunCapturesOutput(t *testing.T) {
	r, err := OS{}.Run(context.Background(), Spec{Name: "sh", Args: []string{"-c", "cat; echo $X >&2; exit 3"}, Stdin: []byte("hi"), Env: []string{"X=err"}, Dir: t.TempDir()})
	tu.Mustf(t, !(err == nil || r.ExitCode != 3), "want exit 3, got %d %v", r.ExitCode, err)
	tu.Mustf(t, !(string(r.Stdout) != "hi" || strings.TrimSpace(string(r.Stderr)) != "err"), "bad output %q %q", r.Stdout, r.Stderr)
}

func TestOSRunNotStarted(t *testing.T) {
	_, err := OS{}.Run(context.Background(), Spec{Name: "/nonexistent/bin/x"})
	tu.Mustf(t, errors.Is(err, ErrNotStarted), "want ErrNotStarted, got %v", err)
}

func TestOSRunCancelKillsTree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := OS{}.Run(ctx, Spec{Name: "sh", Args: []string{"-c", "sleep 30 & sleep 30"}})
	tu.Mustf(t, !(err == nil || time.Since(start) > 5*time.Second), "cancel did not stop process tree: %v %v", err, time.Since(start))
}

func TestCapBuffer(t *testing.T) {
	r, _ := OS{MaxOutput: 4}.Run(context.Background(), Spec{Name: "sh", Args: []string{"-c", "echo 123456789"}})
	tu.Mustf(t, !(string(r.Stdout) != "1234"), "cap failed: %q", r.Stdout)
}

func TestFake(t *testing.T) {
	f := &Fake{}
	if _, err := f.Run(context.Background(), Spec{Name: "a"}); err != nil {
		t.Fatal(err)
	}
	f.Handler = func(context.Context, Spec) (Result, error) { return Result{ExitCode: 2}, nil }
	r, _ := f.Run(context.Background(), Spec{Name: "b"})
	tu.Must(t, !(r.ExitCode != 2 || len(f.Calls()) != 2), "fake misbehaved")
}

func TestOSStreamLines(t *testing.T) {
	var got []string
	r, err := OS{}.Stream(context.Background(), Spec{Name: "sh", Args: []string{"-c", "printf 'a\\nb\\n'"}},
		func(line []byte) { got = append(got, string(line)) })
	tu.Must(t, err == nil && r.ExitCode == 0, err, r)
	tu.Mustf(t, len(got) == 2 && got[0] == "a" && got[1] == "b", "lines: %v", got)
}
