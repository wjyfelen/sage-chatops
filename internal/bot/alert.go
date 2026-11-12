package bot

import (
	"context"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
)

func (w *Worker) readOK() {
	w.mu.Lock()
	w.failures = 0
	w.mu.Unlock()
}

// readFailed logs a failed read (lark-cli stderr included in err). After
// im.alert_after_failures failures in a row it checks the operator identity;
// when nobody is signed in it raises one alert per im.alert_quiet_sec, on
// the main chat and through alert.argv.
func (w *Worker) readFailed(ctx context.Context, err error) {
	w.log.Error("chat read failed", "err", err)
	cfg := w.deps.Cfg
	w.mu.Lock()
	w.failures++
	due := w.failures >= cfg.IM.StaleAfter && w.now().Sub(w.lastAlert) >= seconds(cfg.IM.AlertQuiet)
	w.mu.Unlock()
	if !due {
		return
	}
	if id, ierr := w.deps.Auth.Identity(ctx); ierr == nil && id.SignedIn {
		return
	}
	w.mu.Lock()
	w.lastAlert = w.now()
	w.mu.Unlock()
	t := cfg.Texts
	w.broadcast(ctx, im.Card{Title: t.AuthTitle, Tag: t.TagFailed, Tone: im.ToneFailure, Body: t.AuthBody}, "")
	if w.deps.Alert != nil {
		w.deps.Alert(ctx, w.Chat().Name, t.AuthTitle, t.AuthBody)
	}
}
