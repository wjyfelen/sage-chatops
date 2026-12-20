package bot

import (
	"context"
	"slices"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/im"
	"github.com/wjyfelen/sage-chatops/internal/state"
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
	cursorMsgs, err := w.deps.Reader.Recent(ctx, ch.GroupID, w.store.Cursor())
	if err != nil {
		w.readFailed(ctx, err)
		return err
	}
	w.readOK()

	// Event mode: re-read a rolling window as a safety net. The cursor read
	// above still covers downtime longer than the window and stays the only
	// source of cursor advancement, so a truncated window can never skip
	// backlog between the cursor and the window start.
	var windowMsgs []im.Message
	if w.reconcileWindow > 0 {
		windowStart := w.now().UnixMilli() - w.reconcileWindow.Milliseconds()
		if wr, ok := w.deps.Reader.(im.WindowReader); ok {
			windowMsgs, err = wr.Window(ctx, ch.GroupID, windowStart)
		} else {
			windowMsgs, err = w.deps.Reader.Recent(ctx, ch.GroupID, windowStart)
		}
		if err != nil {
			// Losing the safety net must not lose the cursor round that
			// already succeeded; log it and try again next time.
			w.log.Warn("window read failed", "since_ms", windowStart, "err", err)
			windowMsgs = nil
		}
	}

	msgs := append(cursorMsgs, windowMsgs...)
	msgs = append(msgs, w.threadNews(ctx)...)
	w.admitMu.Lock()
	var newest int64
	for _, m := range cursorMsgs {
		if !m.InThread {
			newest = max(newest, m.CreateMs)
		}
	}
	for _, m := range msgs {
		w.admit(ctx, m)
	}
	w.store.AdvanceCursor(newest)
	w.admitMu.Unlock()
	w.save()
	return nil
}

// AcceptEvent admits a message pushed by the long-connection event source.
// Polling keeps running next to it, so the same message can arrive from both
// paths; admitMu plus the processed-id set make sure only one takes effect.
func (w *Worker) AcceptEvent(ctx context.Context, m im.Message) {
	w.admitMu.Lock()
	w.admit(ctx, m)
	w.admitMu.Unlock()
	w.save()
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
	w.save()
	return nil
}
