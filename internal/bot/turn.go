package bot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/config"
	"github.com/wjyfelen/sage-chatops/internal/im"
	"github.com/wjyfelen/sage-chatops/internal/runner"
	"github.com/wjyfelen/sage-chatops/internal/state"
)

// handle routes one queued question: profile command, then the approval
// state of its scope, then a plain answer.
func (w *Worker) handle(ctx context.Context, t task) {
	if w.profileCommand(ctx, t) {
		return
	}
	ask, waiting := w.liveAsk(t.scope)
	cfg := w.deps.Cfg
	switch {
	case !waiting:
		w.answer(ctx, t, turnOpts{})
	case (isWord(cfg.Approval.Approve, t.question) || isWord(cfg.Approval.Reject, t.question)) && !w.mayApprove(ask, t.msg.SenderID):
		w.sendText(ctx, t.msg, cfg.Texts.NotApprover) // the changes keep waiting
	case isWord(cfg.Approval.Approve, t.question):
		w.store.SetAsk(t.scope, nil)
		w.answer(ctx, t, turnOpts{changes: ask.Changes, session: ask.SessionID})
	case isWord(cfg.Approval.Reject, t.question):
		w.store.SetAsk(t.scope, nil)
		w.sendText(ctx, t.msg, cfg.Texts.Rejected)
	case len(w.Chat().Approvers) > 0 && !w.mayApprove(ask, t.msg.SenderID):
		// Only an approver may end the wait: a newer question from anyone
		// else is answered, but the waiting changes stay untouched.
		w.answer(ctx, t, turnOpts{keepAsk: true})
	default:
		w.store.SetAsk(t.scope, nil)
		w.answer(ctx, t, turnOpts{note: cfg.Texts.Superseded})
	}
}

// mayApprove reports whether sender may run or drop the waiting changes:
// one of the chat's approvers when configured, otherwise the member whose
// question proposed them. An approval stored without its asker is refused.
func (w *Worker) mayApprove(a state.Ask, sender string) bool {
	if approvers := w.Chat().Approvers; len(approvers) > 0 {
		return slices.Contains(approvers, sender)
	}
	return a.Asker != "" && a.Asker == sender
}

// liveAsk returns the approval waiting in scope, dropping it once expired.
func (w *Worker) liveAsk(scope string) (state.Ask, bool) {
	a, ok := w.store.Ask(scope)
	if ok && w.now().Sub(a.At) > seconds(w.deps.Cfg.Limits.ApprovalTTL) {
		w.store.SetAsk(scope, nil)
		return state.Ask{}, false
	}
	return a, ok
}

type turnOpts struct {
	changes []string // approved changes: run with the act tool set
	session string   // session to continue for an approved run
	note    string   // shown above the answer
	keepAsk bool     // other changes are waiting: never store or replace them
}

// answer runs Claude once and posts the outcome card.
func (w *Worker) answer(ctx context.Context, t task, o turnOpts) {
	started := w.now()
	w.receipt(ctx, t.msg)
	sess := w.store.Session(t.scope)
	if o.session != "" {
		sess.ID = o.session
	}
	req, err := w.request(ctx, t, o.changes, sess)
	if err != nil {
		w.sendCard(ctx, t.msg, w.failureCard(t, err.Error(), started))
		return
	}
	res, err, fresh := w.runTracked(ctx, t, req)
	if fresh {
		o.note = joinNotes(o.note, w.deps.Cfg.Texts.FreshStart)
		sess = state.Session{}
	}
	card, ok := w.outcome(t, o, sess, res, err, started)
	if card.Title != "" {
		w.sendCard(ctx, t.msg, card)
	}
	w.log.Info("turn finished", "scope", t.scope, "msg_id", t.msg.ID, "ok", ok,
		"elapsed", w.now().Sub(started).Round(time.Millisecond), "session", res.SessionID)
	if ok {
		w.maybeRollover(ctx, t)
	}
}

func joinNotes(a, b string) string {
	if a == "" {
		return b
	}
	return a + " " + b
}

// receipt marks the question as picked up with the configured reaction.
func (w *Worker) receipt(ctx context.Context, m im.Message) {
	emoji := w.deps.Cfg.IM.Reaction
	if emoji == "" || emoji == "none" {
		return
	}
	if err := w.deps.Actor.React(ctx, m.ID, emoji); err != nil {
		w.log.Warn("reaction failed", "msg_id", m.ID, "err", err)
	}
}

// request builds the Claude invocation for the chat's launch setup, resuming
// sess. Approved changes switch to the act tool set and permission mode; a
// retired session contributes its handover note to the guide.
func (w *Worker) request(ctx context.Context, t task, changes []string, sess state.Session) (runner.Request, error) {
	cfg, ch := w.deps.Cfg, w.Chat()
	act := len(changes) > 0
	guide, err := w.guide(act, t.msg)
	if err != nil {
		return runner.Request{}, err
	}
	req := w.base(ch.Launch, ch.Cwd)
	req.Prompt, req.Guide, req.Resume = w.prompt(ctx, t, changes), withHandover(guide, sess), sess.ID
	req.Timeout = seconds(cfg.Limits.AnswerTimeout)
	if act {
		req.Tools, req.Mode = cfg.Claude.ActTools, cfg.Claude.ActMode
	}
	return req, nil
}

// base is the request skeleton shared by answers, rollovers and probes.
func (w *Worker) base(l config.Launch, cwd string) runner.Request {
	c := w.deps.Cfg.Claude
	return runner.Request{Cwd: cwd, Home: l.Home, Exec: l.Exec, Model: l.Model,
		AddDirs: c.AddDirs, MCP: c.MCPFile, Tools: c.ObserveTools}
}

// runTracked runs Claude, registers the run for abort, posts progress notes
// and retries once without the session when it cannot be resumed.
func (w *Worker) runTracked(ctx context.Context, t task, req runner.Request) (runner.Result, error, bool) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	w.mu.Lock()
	w.current = &activeRun{scope: t.scope, cancel: cancel}
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.current = nil
		w.mu.Unlock()
	}()
	done := make(chan struct{})
	defer close(done)
	go w.progress(runCtx, t.msg, done)
	res, err := w.deps.Claude.Run(runCtx, req)
	if !errors.Is(err, runner.ErrResumeFailed) {
		return res, err, false
	}
	w.log.Warn("session could not be resumed; starting over", "scope", t.scope, "err", err)
	req.Resume = ""
	res, err = w.deps.Claude.Run(runCtx, req)
	return res, err, true
}

// progress posts a short note at each configured checkpoint (measured from
// the start of the run) until the run ends.
func (w *Worker) progress(ctx context.Context, m im.Message, done <-chan struct{}) {
	start := time.Now()
	for _, at := range w.progressAt {
		wait := time.Until(start.Add(at))
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		elapsed := time.Since(start).Round(time.Second).String()
		w.sendText(ctx, m, config.Fill(w.deps.Cfg.Texts.Progress, "elapsed", elapsed))
	}
}

// outcome turns the run result into a card and records the session. An
// aborted run yields no card (the abort reply was already sent).
func (w *Worker) outcome(t task, o turnOpts, sess state.Session, res runner.Result, err error, started time.Time) (im.Card, bool) {
	texts := w.deps.Cfg.Texts
	switch {
	case errors.Is(err, runner.ErrAborted):
		return im.Card{}, false
	case errors.Is(err, runner.ErrTimeout):
		limit := seconds(w.deps.Cfg.Limits.AnswerTimeout).String()
		return w.failureCard(t, config.Fill(texts.Timeout, "limit", limit), started), false
	case err != nil:
		w.log.Error("claude run failed", "scope", t.scope, "msg_id", t.msg.ID, "err", err)
		return w.failureCard(t, config.Fill(texts.Failed, "reason", oneLine(err.Error(), 200)), started), false
	}
	w.remember(t, sess, res.SessionID)
	card := w.answerCard(t, o, res, started)
	if o.note != "" {
		card.Body = "_" + o.note + "_\n\n" + card.Body
	}
	return card, true
}

func (w *Worker) failureCard(t task, body string, started time.Time) im.Card {
	return im.Card{Title: oneLine(t.question, 60), Tag: w.deps.Cfg.Texts.TagFailed, Tone: im.ToneFailure,
		Mention: t.msg.SenderID, Body: body, Footer: w.footer(started)}
}

func (w *Worker) footer(started time.Time) string {
	name := w.Chat().Launch.Profile
	if name == "" {
		name = "default"
	}
	return config.Fill(w.deps.Cfg.Texts.AnswerFooter, "elapsed", w.now().Sub(started).Round(time.Second).String(), "profile", name)
}

// answerCard builds the answer card, or an approval card when the answer
// proposes changes (only outside approved runs).
func (w *Worker) answerCard(t task, o turnOpts, res runner.Result, started time.Time) im.Card {
	cfg := w.deps.Cfg
	card := im.Card{Title: oneLine(t.question, 60), Tag: cfg.Texts.TagAnswer, Tone: im.ToneAnswer,
		Mention: t.msg.SenderID, Body: res.Text, Footer: w.footer(started)}
	if len(o.changes) > 0 {
		return card
	}
	changes, rest := splitChanges(res.Text, cfg.Approval.Marker)
	if len(changes) == 0 {
		return card
	}
	card.Tag, card.Tone = cfg.Texts.TagApproval, im.ToneApproval
	var b strings.Builder
	b.WriteString(rest + "\n\n## " + cfg.Texts.ApprovalHeading + "\n")
	for _, c := range changes {
		b.WriteString("- " + c + "\n")
	}
	switch {
	case len(cfg.Approval.Approve) == 0:
		b.WriteString("\n" + cfg.Texts.ApprovalOff)
	case o.keepAsk:
		b.WriteString("\n" + cfg.Texts.ApprovalBusy)
	default:
		w.store.SetAsk(t.scope, &state.Ask{Changes: changes, SessionID: res.SessionID, At: w.now(), Asker: t.msg.SenderID})
		reject := "-"
		if len(cfg.Approval.Reject) > 0 {
			reject = cfg.Approval.Reject[0]
		}
		b.WriteString("\n" + config.Fill(cfg.Texts.ApprovalHint, "approve", cfg.Approval.Approve[0], "reject", reject))
	}
	card.Body = strings.TrimSpace(b.String())
	return card
}

// splitChanges separates marker lines (the proposed changes) from the rest
// of the answer. A marker may be preceded by list bullets or backticks.
func splitChanges(text, marker string) (changes []string, rest string) {
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimLeft(strings.TrimSpace(line), "-*•` ")
		if after, ok := strings.CutPrefix(l, marker); ok && marker != "" {
			if c := strings.Trim(strings.TrimSpace(after), "`"); c != "" {
				changes = append(changes, c)
			}
			continue
		}
		keep = append(keep, line)
	}
	return changes, strings.TrimSpace(strings.Join(keep, "\n"))
}

// remember stores the session after a successful answer.
func (w *Worker) remember(t task, prev state.Session, id string) {
	if id == "" {
		return
	}
	s := prev
	if s.ID != id {
		s = state.Session{ID: id, Born: w.now(), SeenMs: prev.SeenMs}
	}
	s.Turns++
	s.LastUsed = w.now()
	s.Handover = "" // a live session never carries a note
	if t.msg.InThread {
		s.SeenMs = max(s.SeenMs, t.msg.CreateMs)
	}
	w.store.PutSession(t.scope, s)
}
