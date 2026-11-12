package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	cases := map[string]string{
		`{"content":"a EXAMPLE_WORD b"}`: `{"action":"replace","text":"a *** b"}`,
		`{"content":"fine"}`:             `{"action":"allow"}`,
	}
	for in, want := range cases {
		var out bytes.Buffer
		if err := run(strings.NewReader(in), &out); err != nil || strings.TrimSpace(out.String()) != want {
			t.Errorf("%s: got %q, %v", in, out.String(), err)
		}
	}
	if run(strings.NewReader("{"), &bytes.Buffer{}) == nil {
		t.Error("malformed input accepted")
	}
}

func TestMainExitsOnBadInput(t *testing.T) {
	code := 0
	exit = func(c int) { code = c }
	defer func() { exit = os.Exit }()
	r, w, _ := os.Pipe()
	saved := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = saved }()
	_, _ = w.WriteString("not json")
	w.Close()
	main()
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
}
