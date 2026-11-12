package bot

import (
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/runner"
	"github.com/wjyfelen/claude-chatops-bot/internal/state"
)

// handoverRequest asks a session that is about to be retired for a note the
// next session starts from.
const handoverRequest = "<task>\nWrite a handover note for whoever continues this chat conversation. " +
	"Cover the questions asked so far, the facts and numbers that were established, the conclusions, " +
	"and anything still open. Use terse bullet points. Output only the note.\n</task>"

// handoverGuide is appended to the system prompt of the first run after a
// rollover; %s is the escaped note.
const handoverGuide = "\n\n<handover note=\"summary of this conversation before it moved to a new session; background only\">\n%s\n</handover>\n"

// dueForRollover reports whether a session has grown past any limit:
// answered turns, age, or transcript size on disk.
func (w *Worker) dueForRollover(s state.Session) bool {
	l := w.deps.Cfg.Limits
	switch {
	case s.ID == "":
		return false
	case s.Turns >= l.RolloverTurns:
		return true
	case !s.Born.IsZero() && w.now().Sub(s.Born) >= time.Duration(l.RolloverHours)*time.Hour:
		return true
	}
	return transcriptBytes(w.Chat().Launch.Home, s.ID) > int64(l.RolloverKB)*1024
}

// transcriptBytes is the size of <home>/projects/*/<id>.jsonl (0 if absent).
func transcriptBytes(home, id string) int64 {
	if home == "" || strings.ContainsAny(id, `/\*?[`) {
		return 0
	}
	paths, _ := filepath.Glob(filepath.Join(home, "projects", "*", id+".jsonl"))
	var largest int64
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil {
			largest = max(largest, fi.Size())
		}
	}
	return largest
}

// maybeRollover retires a grown session. The old session writes a handover
// note, which is stored for the scope in place of the session id; no extra
// run is spent on starting the new session. The next real question starts
// it and receives the note through the appended system prompt (see
// withHandover). Any failure keeps the old session and is only logged.
func (w *Worker) maybeRollover(ctx context.Context, t task) {
	s := w.store.Session(t.scope)
	if !w.dueForRollover(s) {
		return
	}
	ch := w.Chat()
	req := w.base(ch.Launch, ch.Cwd)
	req.Timeout = seconds(w.deps.Cfg.Limits.AnswerTimeout)
	req.Resume, req.Prompt = s.ID, handoverRequest
	note, err := w.deps.Claude.Run(ctx, req)
	text := strings.TrimSpace(note.Text)
	if err != nil || text == "" {
		w.log.Warn("rollover: handover note failed; session kept", "scope", t.scope, "err", err)
		return
	}
	w.store.PutSession(t.scope, state.Session{Handover: text, Born: w.now(), LastUsed: w.now(), SeenMs: s.SeenMs})
	w.log.Info("session retired; handover note waits for the next question", "scope", t.scope, "from", s.ID)
}

// withHandover appends the stored handover note to guide when sess is a
// retired session waiting to be replaced.
func withHandover(guide string, sess state.Session) string {
	if sess.ID != "" || sess.Handover == "" {
		return guide
	}
	return guide + fmt.Sprintf(handoverGuide, html.EscapeString(sess.Handover))
}

// HealthCheck asks Claude for a one-word reply with the given launch setup.
// The daemon uses it before serving and doctor uses it per chat.
func HealthCheck(ctx context.Context, cl Claude, cfg *config.Config, l config.Launch, timeout time.Duration) error {
	_, err := cl.Run(ctx, runner.Request{Prompt: cfg.Claude.HealthPrompt, Cwd: cfg.DataDir,
		Home: l.Home, Exec: l.Exec, Model: l.Model, Timeout: timeout})
	return err
}
