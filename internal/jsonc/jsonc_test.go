package jsonc

import (
	"strings"
	"testing"

	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

const doc = `{
  // line comment with "quote" and , trailing
  "a": 1, /* block */
  "s": "http://x//y /* not a comment */",
  "arr": [1, 2, 3,],
  "obj": {
    "model": "old", // keep me
    "n": null,
  },
  "empty": {},
}
`

func TestStripAndUnmarshal(t *testing.T) {
	var v struct {
		A   int            `json:"a"`
		S   string         `json:"s"`
		Arr []int          `json:"arr"`
		Obj map[string]any `json:"obj"`
	}
	if err := Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}
	tu.Mustf(t, !(v.A != 1 || v.S != "http://x//y /* not a comment */" || len(v.Arr) != 3 || v.Obj["model"] != "old"), "bad decode: %+v", v)
}

func TestStripUnterminated(t *testing.T) {
	if got := string(Strip([]byte(`{"a":"x` + "\\" + `"}/* open`))); !strings.HasPrefix(got, `{"a":"x\"}`) {
		t.Fatalf("got %q", got)
	}
	if got := string(Strip([]byte("1 // tail"))); strings.TrimSpace(got) != "1" {
		t.Fatalf("got %q", got)
	}
}

func TestSetReplaceKeepsComments(t *testing.T) {
	out, err := Set([]byte(doc), []any{"obj", "model"}, "new-model")
	tu.Must(t, err == nil, err)
	s := string(out)
	tu.Mustf(t, !(!strings.Contains(s, `"model": "new-model", // keep me`) || !strings.Contains(s, "/* block */")), "comments lost:\n%s", s)
	var v map[string]any
	if err := Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
}

func TestSetInsertAndArray(t *testing.T) {
	out, err := Set([]byte(doc), []any{"obj", "claude_config_dir"}, "/x")
	tu.Must(t, err == nil, err)
	out, err = Set(out, []any{"empty", "k"}, true)
	tu.Must(t, err == nil, err)
	out, err = Set(out, []any{"arr", 1}, 9)
	tu.Must(t, err == nil, err)
	var v struct {
		Arr   []int          `json:"arr"`
		Obj   map[string]any `json:"obj"`
		Empty map[string]any `json:"empty"`
	}
	if err := Unmarshal(out, &v); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	tu.Mustf(t, !(v.Obj["claude_config_dir"] != "/x" || v.Empty["k"] != true || v.Arr[1] != 9), "bad: %+v\n%s", v, out)
	tu.Must(t, strings.Contains(string(out), "// keep me"), "comment lost")
}

func TestSetErrors(t *testing.T) {
	cases := []struct {
		src  string
		path []any
	}{
		{doc, nil},
		{doc, []any{"missing", "x"}},
		{doc, []any{"arr", 7}},
		{`{"a": `, []any{"a"}},
		{`{"a" 1}`, []any{"a"}},
		{`{1: 2}`, []any{"a"}},
		{``, []any{"a"}},
		{`{"a": ]}`, []any{"a"}},
		{`{"a": [1`, []any{"a"}},
	}
	for i, c := range cases {
		if _, err := Set([]byte(c.src), c.path, 1); err == nil {
			t.Errorf("case %d: want error", i)
		}
	}
	if _, err := Set([]byte(doc), []any{"a"}, func() {}); err == nil {
		t.Error("want marshal error")
	}
}
