package tmpl

import (
	"testing"

	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

func TestExpand(t *testing.T) {
	tpl := []string{"-p", "--model={model}", "--resume={session}", "--add-dir={dir}", "{a}-{b}", "lit"}
	got := Expand(tpl, Vars{Scalars: map[string]string{"model": "m", "a": "x"}, Lists: map[string][]string{"dir": {"/1", "/2"}}})
	tu.Mustf(t, tu.Sprint(got) == "[-p --model=m --add-dir=/1 --add-dir=/2 x- lit]", "got %v", got)
	got = Expand(tpl, Vars{})
	tu.Mustf(t, tu.Sprint(got) == "[-p lit]", "empty: %v", got)
}

func TestCheckAndUses(t *testing.T) {
	tu.Must(t, Check("x", []string{"{a}", "b"}, "a") == nil, "allowed")
	tu.Must(t, Check("x", []string{"{zz}"}, "a") != nil, "unknown must fail")
	tu.Must(t, Uses([]string{"--p={prompt}"}, "prompt") && !Uses([]string{"x"}, "prompt"), "uses")
}
