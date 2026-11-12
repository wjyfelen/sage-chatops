package bot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	"github.com/wjyfelen/claude-chatops-bot/internal/runner"
	"github.com/wjyfelen/claude-chatops-bot/internal/state"
	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

const profiles = `,"profiles":[{"name":"fast","model":"model-f"},{"name":"broken","model":"model-b"},{"name":"other-home","home":"/home-b"}]`

func TestProfileListAndSwitch(t *testing.T) {
	r := newRig(t, profiles, "")
	r.claude.fn = func(_ context.Context, req runner.Request, _ int) (runner.Result, error) {
		if req.Prompt == r.cfg.Claude.HealthPrompt && req.Model == "model-b" {
			return runner.Result{}, errors.New("model unavailable")
		}
		return runner.Result{Text: "ok", SessionID: "s1"}, nil
	}
	r.poll(ask("profile"))
	cards, _ := r.post.got()
	c := lastCard(t, cards)
	tu.Mustf(t, c.Tone == im.ToneInfo && strings.Contains(c.Body, "`1` **fast** — ready") && strings.Contains(c.Body, "`2` **broken** — unavailable (model unavailable)"), "list:\n%s", c.Body)
	tu.Must(t, strings.Contains(c.Body, "`profile <number>`"), "hint names the command")
	r.poll(ask("profile 2"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, "failed its health check"), "broken profile refused")
	probes := len(r.claude.all())
	r.poll(ask("profile FAST"))
	tu.Must(t, len(r.claude.all()) == probes, "health checks are cached")
	r.poll(ask("next question"))
	tu.Must(t, r.claude.last().Model == "model-f", "switch applied")
	raw, _ := os.ReadFile(r.cfg.Path)
	tu.Must(t, strings.Contains(string(raw), `"profile": "fast"`) && strings.Contains(string(raw), "// test settings"), "written back with comments", string(raw))
	reloaded, err := config.Load(r.cfg.Path)
	tu.Must(t, err == nil && reloaded.ResolvedChats()[0].Launch.Model == "model-f", "survives restart", err)
	r.poll(ask("profile"))
	cards, _ = r.post.got()
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "**fast** — ready ◀"), "current profile marked")
	r.w.store.PutSession(state.GroupScope, state.Session{ID: "old"})
	r.poll(ask("profile other-home"))
	tu.Must(t, r.w.store.Session(state.GroupScope).ID == "" && r.w.Chat().Launch.Home == "/home-b", "new home drops sessions")
}

func TestProfileStrictMatching(t *testing.T) {
	r := newRig(t, profiles, "")
	for _, q := range []string{"profile fas", "profile 9", "profile 0"} {
		r.poll(ask(q))
	}
	_, texts := r.post.got()
	tu.Mustf(t, len(texts) == 3 && strings.Contains(texts[0], "no profile `fas`"), "no guessing: %v", texts)
	r.poll(ask("profiles please"))
	tu.Must(t, strings.Contains(r.claude.last().Prompt, "profiles please"), "a longer word is a normal question")
	r.cfg.Commands.Profile = ""
	r.poll(ask("profile"))
	tu.Must(t, strings.Contains(r.claude.last().Prompt, ">\nprofile\n"), "disabled command is a normal question")
}

func TestProfileEdgeCases(t *testing.T) {
	r := newRig(t, "", "")
	r.poll(ask("profile"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, "No profiles are configured"), "no profiles")
	r2 := newRig(t, profiles, "")
	r2.cfg.Path = filepath.Join(t.TempDir(), "missing", "config.jsonc")
	r2.poll(ask("profile fast"))
	_, texts = r2.post.got()
	tu.Must(t, anyContains(texts, "could not be saved"), "write-back failure reported")
}

func TestHealthCheckRequest(t *testing.T) {
	r := newRig(t, "", "")
	err := HealthCheck(context.Background(), r.claude, r.cfg, config.Launch{Home: "/h", Exec: "/bin/c", Model: "m"}, 0)
	req := r.claude.last()
	tu.Must(t, err == nil && req.Prompt == config.DefaultHealthPrompt && req.Cwd == r.cfg.DataDir && req.Exec == "/bin/c", "probe request")
}
