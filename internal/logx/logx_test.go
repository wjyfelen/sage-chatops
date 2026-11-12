package logx

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

func TestRotatingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log", "bot.log")
	r, err := OpenRotating(p, 10, 2)
	tu.Must(t, err == nil, err)
	for _, s := range []string{"0123456789", "abc", "0123456789", "zz"} {
		if _, err := r.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	_ = r.Close()
	for _, f := range []string{p, p + ".1", p + ".2"} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("missing %s", f)
		}
	}
	r2, _ := OpenRotating(filepath.Join(t.TempDir(), "x.log"), 1, 0)
	_, _ = r2.Write([]byte("a"))
	_, _ = r2.Write([]byte("b"))
	_ = r2.Close()
	if _, err := OpenRotating("/dev/null/x/y.log", 1, 1); err == nil {
		t.Fatal("want error")
	}
}

func TestLevelsAndHelpers(t *testing.T) {
	for in, want := range map[string]slog.Level{"debug": slog.LevelDebug, "WARN": slog.LevelWarn, "error": slog.LevelError, "": slog.LevelInfo} {
		tu.Mustf(t, !(ParseLevel(in) != want), "level %s", in)
	}
	var b bytes.Buffer
	New(&b, "warn").Info("hidden")
	New(&b, "warn").Warn("shown", "k", 1)
	tu.Must(t, !(strings.Contains(b.String(), "hidden") || !strings.Contains(b.String(), "shown")), b.String())
	Discard().Info("x")
	tu.Must(t, !(MaskURL("short") != "***" || MaskURL("https://example.invalid/hook/abcdef123") != "***def123"), "mask wrong")
}
