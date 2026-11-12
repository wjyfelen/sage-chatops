package bot

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/filter"
	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	"github.com/wjyfelen/claude-chatops-bot/internal/tmpl"
)

// screen passes content through the outbound filter. ok=false means the
// content must not be sent.
func (w *Worker) screen(ctx context.Context, m im.Message, content string) (string, bool) {
	d, err := w.deps.Filter.Check(ctx, filter.Input{Content: content, Chat: w.Chat().Name, Sender: m.SenderID, Question: questionOf(m)})
	if err != nil {
		w.log.Error("outbound filter error", "err", err)
		d = filter.Decision{Action: filter.Block}
		if w.deps.Cfg.Outbound.OnError == "deliver" {
			d.Action = filter.Allow
		}
	}
	switch d.Action {
	case filter.Replace:
		return d.Text, true
	case filter.Block:
		w.log.Warn("outbound content withheld", "msg_id", m.ID)
		return "", false
	}
	return content, true
}

// sendCard delivers a card where m was asked: the main chat through the
// broadcaster, a thread through the operator identity (labelled as relayed).
func (w *Worker) sendCard(ctx context.Context, m im.Message, c im.Card) {
	body, ok := w.screen(ctx, m, c.Body)
	if !ok {
		w.deliver(ctx, m, im.Card{}, w.deps.Cfg.Texts.Withheld)
		return
	}
	c.Body = body
	if m.InThread {
		t := w.deps.Cfg.Texts
		c.Subtitle = t.RelayLabel
		c.Footer = strings.TrimSpace(c.Footer + "\n" + t.RelayFooter)
	}
	w.deliver(ctx, m, c, "")
}

// sendText delivers a short text where m was asked.
func (w *Worker) sendText(ctx context.Context, m im.Message, text string) {
	body, ok := w.screen(ctx, m, text)
	if !ok {
		body = w.deps.Cfg.Texts.Withheld
	}
	w.deliver(ctx, m, im.Card{}, body)
}

// deliver sends a card (when text is empty) or a text.
func (w *Worker) deliver(ctx context.Context, m im.Message, c im.Card, text string) {
	if m.InThread {
		w.toThread(ctx, m, c, text)
		return
	}
	w.broadcast(ctx, c, text)
}

// broadcast posts on the main chat; a rejected card is resent as text.
func (w *Worker) broadcast(ctx context.Context, c im.Card, text string) {
	if text == "" {
		err := w.post.PostCard(ctx, c)
		if err == nil {
			return
		}
		w.log.Warn("card post failed; sending text instead", "err", err)
		text = c.PlainText()
	}
	if err := w.post.PostText(ctx, text); err != nil {
		w.log.Error("text post failed", "err", err)
	}
}

// toThread replies in the thread. Each attempt tries the card, then its
// text form; between attempts it waits the next limits.thread_retry_gaps_sec
// entry (operator credentials often come back within minutes). When every
// attempt fails, a short notice — without the answer itself, which may not
// belong on the main surface — goes to the main chat, with a link to the
// thread when im.thread_link is configured.
func (w *Worker) toThread(ctx context.Context, m im.Message, c im.Card, text string) {
	for i := 0; ; i++ {
		if w.threadOnce(ctx, m, c, text) {
			return
		}
		if i >= len(w.retryGaps) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.retryGaps[i]):
		}
	}
	attempts := len(w.retryGaps) + 1
	w.log.Error("thread reply gave up", "msg_id", m.ID, "attempts", attempts)
	notice := config.Fill(w.deps.Cfg.Texts.ThreadLost, "attempts", strconv.Itoa(attempts), "link", w.threadLink(m))
	w.broadcast(ctx, im.Card{}, strings.TrimSpace(notice))
}

func (w *Worker) threadOnce(ctx context.Context, m im.Message, c im.Card, text string) bool {
	if text == "" {
		err := w.deps.Actor.ThreadCard(ctx, m.ID, c)
		if err == nil {
			return true
		}
		w.log.Warn("thread card failed", "msg_id", m.ID, "err", err)
		text = c.PlainText()
	}
	if err := w.deps.Actor.ThreadText(ctx, m.ID, text); err != nil {
		w.log.Warn("thread text failed", "msg_id", m.ID, "err", err)
		return false
	}
	return true
}

func (w *Worker) threadLink(m im.Message) string {
	tpl := w.deps.Cfg.IM.ThreadLink
	if tpl == "" {
		return ""
	}
	out := tmpl.Expand([]string{tpl}, tmpl.Vars{Scalars: map[string]string{
		"group_id": m.GroupID, "message_id": m.ID, "thread_id": m.ThreadID}})
	return strings.Join(out, "")
}
