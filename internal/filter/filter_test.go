package filter

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/execx"
	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestPassthrough(t *testing.T) {
	d, err := Passthrough{}.Check(context.Background(), Input{Content: "x"})
	tu.Must(t, !(err != nil || d.Action != Allow), "passthrough must allow")
}

// The example filter replaces a test word.
var replaceScript = []string{"python3", "-c", `import json,sys; d=json.load(sys.stdin); c=d["content"]; print(json.dumps({"action":"replace","text":c.replace("FOO","***")}) if "FOO" in c else json.dumps({"action":"allow"}))`}

func TestExecRealProgram(t *testing.T) {
	e := &Exec{Argv: replaceScript, Cmd: execx.OS{}, Timeout: 10 * time.Second}
	d, err := e.Check(context.Background(), Input{Content: "a FOO b"})
	tu.Mustf(t, !(err != nil || d.Action != Replace || d.Text != "a *** b"), "%v %+v", err, d)
	d, err = e.Check(context.Background(), Input{Content: "clean"})
	tu.Mustf(t, !(err != nil || d.Action != Allow), "%v %+v", err, d)
}

func TestExecFailuresAndGuard(t *testing.T) {
	cases := [][]string{{"sh", "-c", "exit 3"}, {"echo", "notjson"}, {"echo", `{"action":"weird"}`}, {"sleep", "5"}, {}, {"{chat}"}}
	for _, c := range cases {
		e := &Exec{Argv: c, Cmd: execx.OS{}, Timeout: 200 * time.Millisecond}
		if _, err := e.Check(context.Background(), Input{}); err == nil {
			t.Errorf("%q: want error", c)
		}
		closed := &Guarded{Inner: e, OnError: "withhold", Log: discard()}
		if d, _ := closed.Check(context.Background(), Input{}); d.Action != Block {
			t.Errorf("%q: withhold must block", c)
		}
		open := &Guarded{Inner: e, OnError: "deliver", Log: discard()}
		if d, _ := open.Check(context.Background(), Input{}); d.Action != Allow {
			t.Errorf("%q: deliver must allow", c)
		}
	}
	e := &Exec{Argv: []string{"echo", `{"action":"block"}`}, Cmd: execx.OS{}}
	if d, _ := (&Guarded{Inner: e, Log: discard()}).Check(context.Background(), Input{}); d.Action != Block {
		t.Fatal("block passthrough")
	}
}
