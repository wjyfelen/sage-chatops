package main

import (
	"os"
	"testing"
)

func TestMainExitsWithCommandCode(t *testing.T) {
	code := -1
	exit = func(c int) { code = c }
	defer func() { exit = os.Exit }()
	saved := os.Args
	defer func() { os.Args = saved }()
	os.Args = []string{"sage-chatops", "version"}
	main()
	if code != 0 {
		t.Fatalf("exit code %d", code)
	}
}
