package bot

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/im"
)

// probeResult is a cached health check of one launch setup.
type probeResult struct {
	err error
	at  int64 // unix seconds
}

// profileCommand handles "<word>", "<word> <number>" and "<word> <name>",
// where word is commands.profile (an empty word disables the command).
// Names must match a configured profile exactly (case-insensitive);
// nothing is guessed. Returns true when the message was the command.
func (w *Worker) profileCommand(ctx context.Context, t task) bool {
	word := strings.TrimSpace(w.deps.Cfg.Commands.Profile)
	q := strings.TrimSpace(t.question)
	if word == "" || !(strings.EqualFold(q, word) || hasWordPrefix(q, word)) {
		return false
	}
	arg := strings.TrimSpace(q[len(word):])
	if arg == "" {
		w.listProfiles(ctx, t)
		return true
	}
	p, ok := w.pickProfile(arg)
	if !ok {
		w.sendText(ctx, t.msg, config.Fill(w.deps.Cfg.Texts.ProfileUnknown, "name", arg, "command", word))
		return true
	}
	w.useProfile(ctx, t, p.Name)
	return true
}

func hasWordPrefix(q, word string) bool {
	return len(q) > len(word) && strings.EqualFold(q[:len(word)], word) && (q[len(word)] == ' ' || q[len(word)] == '\t')
}

// pickProfile resolves a 1-based number or an exact name.
func (w *Worker) pickProfile(arg string) (config.Profile, bool) {
	ps := w.deps.Cfg.Claude.Profiles
	if n, err := strconv.Atoi(arg); err == nil {
		if n >= 1 && n <= len(ps) {
			return ps[n-1], true
		}
		return config.Profile{}, false
	}
	for _, p := range ps {
		if strings.EqualFold(p.Name, arg) {
			return p, true
		}
	}
	return config.Profile{}, false
}

// probe health-checks a launch setup, cached for limits.probe_cache_sec.
func (w *Worker) probe(ctx context.Context, l config.Launch) error {
	key := l.Home + "|" + l.Exec + "|" + l.Model
	ttl := int64(w.deps.Cfg.Limits.ProbeCache)
	now := w.now().Unix()
	w.mu.Lock()
	r, ok := w.probes[key]
	w.mu.Unlock()
	if ok && now-r.at < ttl {
		return r.err
	}
	err := HealthCheck(ctx, w.deps.Claude, w.deps.Cfg, l, seconds(w.deps.Cfg.Limits.ProbeTimeout))
	w.mu.Lock()
	w.probes[key] = probeResult{err: err, at: now}
	w.mu.Unlock()
	return err
}

func (w *Worker) listProfiles(ctx context.Context, t task) {
	cfg := w.deps.Cfg
	texts := cfg.Texts
	if len(cfg.Claude.Profiles) == 0 {
		w.sendText(ctx, t.msg, texts.ProfileNone)
		return
	}
	current := w.Chat().Launch.Profile
	var b strings.Builder
	for i, p := range cfg.Claude.Profiles {
		l, _ := cfg.LaunchFor(p.Name)
		status := texts.ProfileReady
		if err := w.probe(ctx, l); err != nil {
			status = config.Fill(texts.ProfileDown, "reason", oneLine(err.Error(), 80))
		}
		mark := ""
		if p.Name == current {
			mark = " ◀"
		}
		fmt.Fprintf(&b, "`%d` **%s** — %s%s\n", i+1, p.Name, status, mark)
	}
	b.WriteString("\n" + config.Fill(texts.ProfileHint, "command", cfg.Commands.Profile))
	w.sendCard(ctx, t.msg, im.Card{Title: texts.ProfileTitle, Tag: texts.TagInfo, Tone: im.ToneInfo,
		Mention: t.msg.SenderID, Body: b.String()})
}

// useProfile health-checks the profile and, when it answers, saves it as
// the chat's profile. Sessions belong to a Claude home, so a different home
// starts every conversation of the chat afresh.
func (w *Worker) useProfile(ctx context.Context, t task, name string) {
	cfg := w.deps.Cfg
	l, _ := cfg.LaunchFor(name)
	if err := w.probe(ctx, l); err != nil {
		w.sendText(ctx, t.msg, config.Fill(cfg.Texts.ProfileRefused, "name", name, "reason", oneLine(err.Error(), 120)))
		return
	}
	old := w.Chat()
	if err := cfg.SetProfile(old.Index, name); err != nil {
		w.log.Error("saving profile failed", "err", err)
		w.sendText(ctx, t.msg, config.Fill(cfg.Texts.ProfileError, "reason", oneLine(err.Error(), 120)))
		return
	}
	w.mu.Lock()
	w.chat.Launch = l
	w.mu.Unlock()
	if old.Launch.Home != l.Home {
		w.store.ResetSessions()
	}
	w.log.Info("profile switched", "from", old.Launch.Profile, "to", name)
	w.sendText(ctx, t.msg, config.Fill(cfg.Texts.ProfileSaved, "name", name))
}
