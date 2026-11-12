package bot

import (
	"context"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
)

// context picks the background messages for a question.
//
// Strategy: only messages written before the question count, never after
// it. On the main chat surface they must also fall inside a time window
// ending at the question (limits.context_minutes); inside a thread the whole
// thread is relevant, so only the count cap applies. The newest
// limits.context_cap messages are kept, bot posts included (alert cards are
// often exactly what the question is about); thread replies never leak into
// main-chat context.
func (w *Worker) context(ctx context.Context, m im.Message) []im.Message {
	limit := w.deps.Cfg.Limits.ContextCap
	var pool []im.Message
	var err error
	if m.InThread {
		pool, err = w.deps.Reader.Thread(ctx, m.ThreadID)
	} else {
		pool, err = w.deps.Reader.Earlier(ctx, m.GroupID, m.CreateMs, limit+1)
	}
	if err != nil {
		w.log.Warn("context read failed", "msg_id", m.ID, "err", err)
		return nil
	}
	from := int64(0)
	if !m.InThread {
		from = m.CreateMs - (time.Duration(w.deps.Cfg.Limits.ContextMinutes) * time.Minute).Milliseconds()
	}
	var keep []im.Message
	for _, x := range pool {
		if usable(x, m, from) {
			keep = append(keep, x)
		}
	}
	if len(keep) > limit {
		keep = keep[len(keep)-limit:]
	}
	return keep
}

// usable reports whether x may serve as context for question q: written
// before it, not before from, and not a thread reply for a main-chat question.
func usable(x, q im.Message, from int64) bool {
	switch {
	case x.ID == q.ID, x.CreateMs > q.CreateMs, x.CreateMs < from:
		return false
	}
	return q.InThread || !x.InThread
}
