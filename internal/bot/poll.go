package bot

import (
	"context"
	"slices"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	"github.com/wjyfelen/claude-chatops-bot/internal/state"
)

func (w *Worker) pollLoop(ctx context.Context) {
	misses := 0
	for {
		wait := w.pollEvery
		if err := w.PollOnce(ctx); err != nil {
			misses++
			wait = growDelay(w.pollEvery, misses, w.backoffMax)
		} else {
			misses = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// growDelay doubles base once per consecutive miss, never beyond limit.
func growDelay(base time.Duration, misses int, limit time.Duration) time.Duration {
	d := base
	for i := 0; i < misses && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// PollOnce reads new messages and admits questions. The cursor only moves
// after a successful read, so nothing is skipped across failures.
func (w *Worker) PollOnce(ctx context.Context) error {
	ch := w.Chat()
	msgs, err := w.deps.Reader.Recent(ctx, ch.GroupID, w.store.Cursor())
	if err != nil {
		w.readFailed(ctx, err)
		return err
	}
	w.readOK()
	msgs = append(msgs, w.threadNews(ctx)...)
	var newest int64
	for _, m := range msgs {
		if !m.InThread {
			newest = max(newest, m.CreateMs)
		}
		w.admit(ctx, m)
	}
	w.store.AdvanceCursor(newest)
	return w.store.Save()
}

// threadNews re-reads the threads that have a session (most recently used
// first, limits.rescan_threads of them) and returns replies newer than each
// thread's watermark. Replies to thread roots older than the cursor are
// otherwise invisible to the main listing.
func (w *Worker) threadNews(ctx context.Context) []im.Message {
	scopes := w.store.ThreadScopes()
	scopes = scopes[:min(len(scopes), w.deps.Cfg.Limits.RescanThreads)]
	var out []im.Message
	for _, sc := range scopes {
		msgs, err := w.deps.Reader.Thread(ctx, sc)
		if err != nil {
			w.log.Warn("thread rescan failed", "thread", sc, "err", err)
			continue
		}
		sess := w.store.Session(sc)
		mark := sess.SeenMs
		for _, m := range msgs {
			if m.CreateMs > sess.SeenMs {
				out = append(out, m)
				mark = max(mark, m.CreateMs)
			}
		}
		if mark != sess.SeenMs {
			sess.SeenMs = mark
			w.store.PutSession(sc, sess)
		}
	}
	return out
}

// admit filters one message: bots, duplicates, missing mention and senders
// outside the askers list are dropped; abort words act at once; anything
// else is queued for the consumer.
func (w *Worker) admit(ctx context.Context, m im.Message) {
	if m.SenderIsBot || m.ID == "" || w.store.Seen(m.ID) {
		return
	}
	w.store.MarkProcessed(m.ID)
	ch := w.Chat()
	if !m.HasMention(ch.MemberID) {
		return
	}
	log := w.log.With("scope", scopeOf(m), "msg_id", m.ID)
	if len(ch.Askers) > 0 && !slices.Contains(ch.Askers, m.SenderID) && !slices.Contains(ch.Approvers, m.SenderID) {
		log.Info("mention ignored: sender is not in askers", "sender", m.SenderID)
		return
	}
	q := questionOf(m)
	log.Info("question admitted", "sender", m.SenderName, "question", oneLine(q, 60))
	if isWord(w.deps.Cfg.Commands.Abort, q) {
		w.abort(ctx, m)
		return
	}
	select {
	case w.queue <- task{msg: m, question: q, scope: scopeOf(m)}:
	default:
		log.Error("queue full, question dropped")
	}
}

// scopeOf is the conversation a message belongs to: its thread, or the
// main chat surface.
func scopeOf(m im.Message) string {
	if m.InThread && m.ThreadID != "" {
		return m.ThreadID
	}
	return state.GroupScope
}

// abort stops the run of the message's own scope, if there is one.
func (w *Worker) abort(ctx context.Context, m im.Message) {
	w.mu.Lock()
	r := w.current
	w.mu.Unlock()
	texts := w.deps.Cfg.Texts
	if r == nil || r.scope != scopeOf(m) {
		w.sendText(ctx, m, texts.Idle)
		return
	}
	r.cancel()
	w.sendText(ctx, m, texts.Aborted)
}

// Forget clears the chat's conversations and pending approvals.
func (w *Worker) Forget() error {
	w.store.ResetSessions()
	return w.store.Save()
}
