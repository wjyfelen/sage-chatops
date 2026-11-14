package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/config"
	"github.com/wjyfelen/sage-chatops/internal/filter"
	"github.com/wjyfelen/sage-chatops/internal/im"
	"github.com/wjyfelen/sage-chatops/internal/runner"
	"github.com/wjyfelen/sage-chatops/internal/state"
	tu "github.com/wjyfelen/sage-chatops/internal/testutil"
)

func TestPollSkipsBotsAndMovesCursor(t *testing.T) {
	r := newRig(t, "", "")
	fromBot := ask("bot text")
	fromBot.SenderIsBot = true
	q := ask("hello")
	r.poll(fromBot, q)
	tu.Mustf(t, len(r.claude.all()) == 1, "want 1 run, got %d", len(r.claude.all()))
	tu.Must(t, r.w.store.Cursor() == q.CreateMs, "cursor")
	r.poll()
	tu.Must(t, r.reader.since[1] == q.CreateMs, "next read starts at the cursor")
}

func TestReadFailureKeepsCursorAndBacksOff(t *testing.T) {
	r := newRig(t, "", "")
	r.poll(ask("first"))
	cur := r.w.store.Cursor()
	r.reader.errs = []error{errors.New(`lark-cli exit=1 stderr="token invalid"`)}
	tu.Must(t, r.w.PollOnce(context.Background()) != nil, "want error")
	tu.Must(t, r.w.store.Cursor() == cur && strings.Contains(r.logs.String(), "token invalid"), "cursor kept, stderr logged")
	tu.Must(t, r.w.PollOnce(context.Background()) == nil, "retry succeeds")
	tu.Must(t, growDelay(time.Second, 3, time.Minute) == 8*time.Second && growDelay(time.Second, 9, 5*time.Second) == 5*time.Second, "backoff")
}

func TestDuplicatesAnsweredOnce(t *testing.T) {
	r := newRig(t, "", "")
	q := ask("once")
	r.poll(q)
	r.poll(q)
	r.build() // restart from disk
	r.poll(q)
	tu.Must(t, len(r.claude.all()) == 1, "answered more than once")
}

func TestMentionAndAskers(t *testing.T) {
	r := newRig(t, "", "")
	r.cfg.Chats[0].Askers = []string{"m_alice"}
	r.w.chat.Askers = []string{"m_alice"}
	elsewhere := ask("for someone else")
	elsewhere.Mentions = []im.Mention{{ID: "m_other"}}
	stranger := ask("let me in")
	stranger.SenderID = "m_stranger"
	bare := ask("![Image](img_shot)")
	bare.ImageKeys = []string{"img_shot"}
	r.poll(chatter("no mention"), elsewhere, stranger, bare)
	reqs := r.claude.all()
	tu.Mustf(t, len(reqs) == 1, "only the bare mention should run, got %d", len(reqs))
	tu.Mustf(t, strings.Contains(reqs[0].Prompt, "no text of its own") && strings.Contains(reqs[0].Prompt, "img_shot.png"), "bare mention prompt:\n%s", reqs[0].Prompt)
	tu.Must(t, strings.Contains(r.logs.String(), "not in askers"), "stranger logged")
}

func TestReceiptAndAnswerCard(t *testing.T) {
	r := newRig(t, "", "")
	r.poll(ask("what is up"))
	cards, _ := r.post.got()
	reactions, _, _ := r.actor.got()
	tu.Mustf(t, len(reactions) == 1 && strings.HasSuffix(reactions[0], ":Typing"), "reaction: %v", reactions)
	tu.Mustf(t, len(cards) == 1, "only the result card goes to the main chat, got %d", len(cards))
	c := cards[0]
	tu.Mustf(t, c.Tone == im.ToneAnswer && c.Tag == "Answer" && c.Title == "what is up" && c.Mention == "m_alice" && strings.HasSuffix(c.Footer, "· default"), "card: %+v", c)
	r2 := newRig(t, "", `,"im":{"reaction":"none"}`)
	r2.poll(inThread(ask("in thread"), "t1"))
	reactions, tc, _ := r2.actor.got()
	tu.Mustf(t, len(reactions) == 0 && len(tc) == 1 && tc[0].Subtitle == "" && !strings.Contains(tc[0].Footer, "\n"), "thread: %v %+v", reactions, tc)
}

func TestPromptStructure(t *testing.T) {
	r := newRig(t, "", "")
	q := ask("explain <this>")
	stale := chatter("too old")
	stale.CreateMs = q.CreateMs - (time.Hour).Milliseconds()
	alert := chatter("disk 95% on node-3")
	alert.SenderIsBot, alert.CreateMs = true, q.CreateMs-60_000
	shot := chatter("![Image](img_ok) ![Image](img_bad)")
	shot.ImageKeys, shot.CreateMs = []string{"img_ok", "img_bad"}, q.CreateMs-30_000
	reply := inThread(chatter("thread talk"), "t9")
	reply.CreateMs = q.CreateMs - 10_000
	later := chatter("after the question")
	later.CreateMs = q.CreateMs + 1
	r.reader.badImg["img_bad"] = true
	r.reader.earlier = []im.Message{stale, alert, shot, reply, later}
	r.poll(q)
	req := r.claude.last()
	p := req.Prompt
	for _, want := range []string{`<context surface="main chat"`, `bot="yes"`, "disk 95%", "img_ok.png", `key="img_bad" missing`, `<question from="Alice"`, "explain &lt;this&gt;", "</question>"} {
		tu.Mustf(t, strings.Contains(p, want), "missing %q in:\n%s", want, p)
	}
	for _, not := range []string{"too old", "thread talk", "after the question", "approved_changes"} {
		tu.Mustf(t, !strings.Contains(p, not), "unexpected %q in:\n%s", not, p)
	}
	tu.Must(t, strings.Index(p, "<context") < strings.Index(p, "<question"), "context precedes the question")
	tu.Must(t, strings.Contains(req.Guide, `<access level="observe">`) && strings.Contains(req.Guide, config.DefaultMarker), "observe guide")
	tu.Must(t, strings.Contains(req.Guide, `surface="main chat"`) && strings.Contains(req.Guide, `name="Alice"`), "asker block")
}

func TestContextCapAndThread(t *testing.T) {
	r := newRig(t, "", `,"limits":{"context_cap":2,"thread_retry_gaps_sec":[1]}`)
	q := inThread(ask("why"), "t7")
	var thread []im.Message
	for _, s := range []string{"root text", "second", "third"} {
		m := inThread(chatter(s), "t7")
		thread = append(thread, m)
	}
	q.CreateMs = thread[2].CreateMs + 1
	r.reader.threads["t7"] = append(thread, q)
	r.reader.earlier = []im.Message{chatter("group chatter")}
	r.poll(q)
	p := r.claude.last().Prompt
	tu.Mustf(t, strings.Contains(p, `surface="thread"`) && strings.Contains(p, "third") && !strings.Contains(p, "root text") && !strings.Contains(p, "group chatter"), "thread context:\n%s", p)
	r.reader.ctxErr = errors.New("boom")
	r.poll(ask("no context"))
	tu.Must(t, !strings.Contains(r.claude.last().Prompt, "<context"), "context read failure means no context")
}

func TestRequestAndFailures(t *testing.T) {
	r := newRig(t, `,"model":"model-x","mcp_file":"/mcp.json"`, "")
	r.poll(ask("q1"))
	req := r.claude.last()
	got := tu.Sprint(req.Cwd, req.Home, req.AddDirs, req.Model, req.MCP, "resume="+req.Resume, "mode="+req.Mode, req.Tools, req.Timeout)
	tu.Mustf(t, got == "/work /home-a [/src] model-x /mcp.json resume= mode= [Read Grep Glob] 15m0s", "request: %s", got)
	r.claude.fn = func(context.Context, runner.Request, int) (runner.Result, error) {
		return runner.Result{}, runner.ErrTimeout
	}
	r.poll(ask("slow"))
	cards, _ := r.post.got()
	c := lastCard(t, cards)
	tu.Mustf(t, c.Tone == im.ToneFailure && c.Tag == "Failed" && strings.Contains(c.Body, "No answer within 15m0s"), "timeout card %+v", c)
	tu.Must(t, r.w.store.Session(state.GroupScope).ID == "s1", "session survives a timeout")
	r.claude.fn = func(context.Context, runner.Request, int) (runner.Result, error) {
		return runner.Result{}, errors.New("claude exited with 2: boom")
	}
	r.poll(ask("broken"))
	cards, _ = r.post.got()
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "boom"), "error card")
	r.cfg.Claude.GuideFile = "/nonexistent/guide.tmpl"
	r.poll(ask("bad guide"))
	cards, _ = r.post.got()
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "guide file"), "guide error card")
}

func TestCustomGuide(t *testing.T) {
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "g.tmpl"), filepath.Join(dir, "b.tmpl")
	_ = os.WriteFile(good, []byte("custom {{.Asker}} act={{.Act}}"), 0o600)
	_ = os.WriteFile(bad, []byte("{{.Nope"), 0o600)
	r := newRig(t, `,"guide_file":"`+good+`"`, "")
	r.poll(ask("q"))
	tu.Must(t, r.claude.last().Guide == "custom Alice act=false", r.claude.last().Guide)
	r.cfg.Claude.GuideFile = bad
	_, err := r.w.guide(false, ask("x"))
	tu.Must(t, err != nil, "template parse error")
}

func TestSessionsPerScope(t *testing.T) {
	r := newRig(t, "", "")
	r.claude.fn = func(_ context.Context, req runner.Request, n int) (runner.Result, error) {
		if req.Resume == "dead" {
			return runner.Result{}, runner.ErrResumeFailed
		}
		id := req.Resume
		if id == "" {
			id = "s" + string(rune('0'+n))
		}
		return runner.Result{Text: "ok", SessionID: id}, nil
	}
	r.poll(ask("a"))
	r.poll(ask("b"))
	r.poll(inThread(ask("t-a"), "tA"))
	r.poll(inThread(ask("t-b"), "tB"))
	reqs := r.claude.all()
	tu.Must(t, reqs[1].Resume == "s1", "main chat continues its session")
	tu.Must(t, reqs[2].Resume == "" && reqs[3].Resume == "", "threads start their own sessions")
	tu.Must(t, r.w.store.Session("tA").ID != r.w.store.Session("tB").ID, "threads are isolated")
	tu.Must(t, r.w.store.Session(state.GroupScope).Turns == 2, "turns counted")
	r.w.store.PutSession(state.GroupScope, state.Session{ID: "dead"})
	r.poll(ask("c"))
	cards, _ := r.post.got()
	c := lastCard(t, cards)
	tu.Mustf(t, strings.Contains(c.Body, "could not be resumed") && c.Tone == im.ToneAnswer, "fresh-start note: %+v", c)
}

func proposingClaude(r *rig) {
	r.claude.fn = func(_ context.Context, req runner.Request, n int) (runner.Result, error) {
		if req.Mode != "" {
			return runner.Result{Text: "restarted", SessionID: req.Resume}, nil
		}
		return runner.Result{Text: "The worker is stuck.\n- " + config.DefaultMarker + " restart worker-2", SessionID: "sess-p"}, nil
	}
}

func TestApprovalRunsOnceInSameScope(t *testing.T) {
	r := newRig(t, `,"act_tools":["Bash"]`, "")
	proposingClaude(r)
	r.poll(ask("fix the worker"))
	cards, _ := r.post.got()
	c := lastCard(t, cards)
	tu.Mustf(t, c.Tone == im.ToneApproval && c.Tag == "Approval needed" && strings.Contains(c.Body, "- restart worker-2") && !strings.Contains(c.Body, "[[") && strings.Contains(c.Body, "`approve`"), "approval card: %+v", c)
	r.poll(inThread(ask("approve"), "elsewhere"))
	_, waiting := r.w.store.Ask(state.GroupScope)
	tu.Must(t, waiting, "another scope must not consume the approval")
	r.poll(ask(" APPROVE "))
	last := r.claude.last()
	tu.Mustf(t, last.Mode == "acceptEdits" && last.Resume == "sess-p" && last.Tools[0] == "Bash" && strings.Contains(last.Prompt, "<change>restart worker-2</change>"), "approved run: %+v", last)
	tu.Must(t, strings.Contains(last.Guide, `<access level="act">`), "act guide")
	cards, _ = r.post.got()
	tu.Must(t, lastCard(t, cards).Tone == im.ToneAnswer, "approved result is an answer")
	_, waiting = r.w.store.Ask(state.GroupScope)
	tu.Must(t, !waiting, "approval consumed")
	r.poll(ask("approve"))
	tu.Must(t, r.claude.last().Mode == "", "approve without a waiting change is a normal question")
}

func TestApprovalRejectSupersedeExpire(t *testing.T) {
	r := newRig(t, "", "")
	proposingClaude(r)
	r.poll(ask("fix"))
	r.poll(ask("reject"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, "Pending changes dropped"), "reject reply")
	r.poll(ask("fix again"))
	r.claude.fn = nil
	r.poll(ask("unrelated"))
	cards, _ := r.post.got()
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "newer question replaced"), "superseded note")
	proposingClaude(r)
	r.poll(ask("fix once more"))
	r.now = r.now.Add(time.Hour)
	r.claude.fn = nil
	r.poll(ask("approve"))
	tu.Must(t, r.claude.last().Mode == "", "expired approval must not run")
}

func TestApprovalOnlyByAskerWithoutApprovers(t *testing.T) {
	r := newRig(t, `,"act_tools":["Bash"]`, "")
	proposingClaude(r)
	r.poll(ask("fix the worker")) // asked by m_alice
	r.poll(from(ask("approve"), "m_bob"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, "Only an approver"), "someone else's approval is refused")
	tu.Must(t, r.claude.last().Mode == "", "refused approval must not run the changes")
	r.poll(from(ask("reject"), "m_bob"))
	_, waiting := r.w.store.Ask(state.GroupScope)
	tu.Must(t, waiting, "a refused reject must not drop the changes")
	r.poll(ask("approve"))
	tu.Must(t, r.claude.last().Mode == "acceptEdits", "the asker may approve")
	proposingClaude(r)
	r.poll(ask("fix it again"))
	r.claude.fn = nil
	r.poll(from(ask("unrelated"), "m_bob"))
	cards, _ := r.post.got()
	_, waiting = r.w.store.Ask(state.GroupScope)
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "newer question replaced") && !waiting, "without approvers anyone's question supersedes")
}

func TestApprovalByApproversOnly(t *testing.T) {
	r := newRig(t, `,"act_tools":["Bash"]`, "")
	r.cfg.Chats[0].Askers, r.cfg.Chats[0].Approvers = []string{"m_alice"}, []string{"m_dev"}
	r.w.chat.Askers, r.w.chat.Approvers = []string{"m_alice"}, []string{"m_dev"}
	proposingClaude(r)
	r.poll(ask("fix the worker"))
	r.poll(ask("approve"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, "Only an approver"), "the asker is not an approver here")
	tu.Must(t, r.claude.last().Mode == "", "asker approval must not run")
	r.poll(from(ask("approve"), "m_outsider"))
	_, waiting := r.w.store.Ask(state.GroupScope)
	tu.Must(t, waiting, "a member outside askers and approvers is ignored")
	r.poll(from(ask("approve"), "m_dev")) // not in askers, admitted as an approver
	tu.Must(t, r.claude.last().Mode == "acceptEdits", "an approver may approve")
}

// approverRig serves a chat where m_alice asks and only m_dev may approve.
func approverRig(t *testing.T) *rig {
	r := newRig(t, `,"act_tools":["Bash"]`, "")
	r.cfg.Chats[0].Askers, r.cfg.Chats[0].Approvers = []string{"m_alice", "m_bob"}, []string{"m_dev"}
	r.w.chat.Askers, r.w.chat.Approvers = []string{"m_alice", "m_bob"}, []string{"m_dev"}
	proposingClaude(r)
	r.poll(ask("fix the worker"))
	return r
}

func TestApproversKeepChangesOnOthersQuestions(t *testing.T) {
	r := approverRig(t)
	r.claude.fn = nil
	r.poll(from(ask("unrelated"), "m_bob"))
	cards, _ := r.post.got()
	c := lastCard(t, cards)
	tu.Mustf(t, c.Tone == im.ToneAnswer && !strings.Contains(c.Body, "newer question replaced"), "plain answer: %+v", c)
	r.poll(ask("and another one")) // the asker is not an approver either
	a, waiting := r.w.store.Ask(state.GroupScope)
	tu.Mustf(t, waiting && a.Changes[0] == "restart worker-2" && a.Asker == "m_alice", "changes must keep waiting: %+v", a)
	proposingClaude(r)
	r.claude.fn = func(_ context.Context, req runner.Request, _ int) (runner.Result, error) {
		if req.Mode != "" {
			return runner.Result{Text: "done", SessionID: req.Resume}, nil
		}
		return runner.Result{Text: "Also.\n- " + config.DefaultMarker + " drop the cache", SessionID: "sess-q"}, nil
	}
	r.poll(from(ask("fix the cache"), "m_bob"))
	cards, _ = r.post.got()
	c = lastCard(t, cards)
	tu.Mustf(t, strings.Contains(c.Body, "- drop the cache") && strings.Contains(c.Body, "not queued") && !strings.Contains(c.Body, "`approve`"), "busy card: %+v", c)
	a, _ = r.w.store.Ask(state.GroupScope)
	tu.Mustf(t, a.Changes[0] == "restart worker-2" && a.SessionID == "sess-p", "changes must not be replaced: %+v", a)
	r.poll(from(ask("approve"), "m_dev"))
	last := r.claude.last()
	tu.Mustf(t, last.Mode == "acceptEdits" && last.Resume == "sess-p" && strings.Contains(last.Prompt, "<change>restart worker-2</change>"), "approver runs the kept changes: %+v", last)
}

func TestApproversEndTheWait(t *testing.T) {
	r := approverRig(t)
	r.poll(from(ask("reject"), "m_dev"))
	_, texts := r.post.got()
	_, waiting := r.w.store.Ask(state.GroupScope)
	tu.Must(t, anyContains(texts, "Pending changes dropped") && !waiting, "an approver may reject")

	r = approverRig(t)
	r.claude.fn = nil
	r.poll(from(ask("unrelated"), "m_dev"))
	cards, _ := r.post.got()
	_, waiting = r.w.store.Ask(state.GroupScope)
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "newer question replaced") && !waiting, "an approver's question supersedes")

	r = approverRig(t)
	r.now = r.now.Add(time.Hour)
	r.claude.fn = nil
	r.poll(from(ask("approve"), "m_dev"))
	_, waiting = r.w.store.Ask(state.GroupScope)
	tu.Must(t, r.claude.last().Mode == "" && !waiting, "expired changes must not run")
}

func TestApprovalWithoutRecordedAskerIsRefused(t *testing.T) {
	r := newRig(t, "", "")
	r.w.store.SetAsk(state.GroupScope, &state.Ask{Changes: []string{"x"}, SessionID: "s", At: r.now})
	r.poll(ask("approve"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, "Only an approver"), "approval saved before upgrade fails closed")
}

func TestApprovalOffWithoutWords(t *testing.T) {
	r := newRig(t, "", "")
	r.cfg.Approval.Approve = nil
	proposingClaude(r)
	r.poll(ask("fix"))
	cards, _ := r.post.got()
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "not configured"), "approval-off note")
	_, waiting := r.w.store.Ask(state.GroupScope)
	tu.Must(t, !waiting, "nothing stored when approvals are off")
	ch, rest := splitChanges("a\n* `X do` \n- X \nb", "X")
	tu.Mustf(t, len(ch) == 1 && ch[0] == "do" && rest == "a\nb", "split: %v %q", ch, rest)
}

func TestAbortOnlyItsScope(t *testing.T) {
	r := newRig(t, "", "")
	started := make(chan struct{})
	r.claude.fn = func(ctx context.Context, _ runner.Request, n int) (runner.Result, error) {
		if n == 1 {
			close(started)
			<-ctx.Done()
			return runner.Result{}, runner.ErrAborted
		}
		return runner.Result{Text: "ok", SessionID: "s1"}, nil
	}
	r.poll(ask("halt"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, "no run to stop"), "idle reply")
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.poll(ask("long job"))
	}()
	<-started
	r.reader.mu.Lock()
	r.reader.next = []im.Message{inThread(ask("halt"), "tz")}
	r.reader.mu.Unlock()
	_ = r.w.PollOnce(context.Background())
	r.reader.mu.Lock()
	r.reader.next = []im.Message{ask("HALT")}
	r.reader.mu.Unlock()
	_ = r.w.PollOnce(context.Background())
	<-done
	cards, texts := r.post.got()
	tu.Mustf(t, anyContains(texts, "Run stopped."), "abort reply: %v", texts)
	tu.Mustf(t, len(cards) == 0, "an aborted run posts no card: %+v", cards)
	_, _, tt := r.actor.got()
	tu.Must(t, anyContains(tt, "no run to stop"), "thread abort does not touch the main run")
}

func TestProgressCheckpoints(t *testing.T) {
	r := newRig(t, "", "")
	r.w.progressAt = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, time.Hour}
	r.claude.fn = func(context.Context, runner.Request, int) (runner.Result, error) {
		time.Sleep(80 * time.Millisecond)
		return runner.Result{Text: "ok", SessionID: "s"}, nil
	}
	r.poll(ask("slow"))
	_, texts := r.post.got()
	n := 0
	for _, s := range texts {
		if strings.HasPrefix(s, "Still on it:") {
			n++
		}
	}
	tu.Mustf(t, n == 2, "want 2 progress notes, got %d (%v)", n, texts)
}

func TestThreadFailureNotice(t *testing.T) {
	r := newRig(t, "", `,"im":{"thread_link":"https://chat.invalid/{group_id}/{thread_id}"}`)
	r.actor.cardErr, r.actor.textErr = errors.New("auth"), errors.New("auth")
	r.poll(inThread(ask("q"), "t1"))
	cards, texts := r.post.got()
	tu.Mustf(t, len(cards) == 0 && len(texts) == 1 && strings.Contains(texts[0], "after 3 attempts") && strings.HasSuffix(texts[0], "https://chat.invalid/g_main/t1"), "notice: %v", texts)
	tu.Must(t, !strings.Contains(texts[0], "the answer"), "the answer itself must not reach the main chat")
	r2 := newRig(t, "", "")
	r2.actor.cardErr = errors.New("card rejected")
	r2.poll(inThread(ask("q"), "t1"))
	_, _, tt := r2.actor.got()
	tu.Must(t, len(tt) == 1, "card failure falls back to thread text")
	r2.actor.textErr = errors.New("down")
	r2.poll(inThread(ask("q2"), "t1"))
	_, texts = r2.post.got()
	tu.Mustf(t, len(texts) == 1 && !strings.Contains(texts[0], "http"), "no link without a template: %v", texts)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r2.w.toThread(ctx, inThread(ask("x"), "t1"), im.Card{}, "x")
}

func TestMainCardFallsBackToText(t *testing.T) {
	r := newRig(t, "", "")
	r.post.cardErr = errors.New("too big")
	r.poll(ask("q"))
	_, texts := r.post.got()
	tu.Mustf(t, len(texts) == 1 && strings.Contains(texts[0], "[Answer] q"), "text fallback: %v", texts)
}

func TestSignInAlert(t *testing.T) {
	r := newRig(t, "", "")
	fail := errors.New("read failed")
	var hooks []string
	r.w.deps.Alert = func(_ context.Context, chat, title, _ string) { hooks = append(hooks, chat+":"+title) }
	r.reader.errs = []error{fail, fail, fail, fail, fail}
	for i := 0; i < 5; i++ {
		_ = r.w.PollOnce(context.Background())
	}
	tu.Mustf(t, len(hooks) == 1 && hooks[0] == "main:IM sign-in needed", "hook once: %v", hooks)
	cards, _ := r.post.got()
	tu.Mustf(t, len(cards) == 1 && cards[0].Tone == im.ToneFailure, "one alert card: %+v", cards)
	r.auth.signedIn = true
	r.now = r.now.Add(2 * time.Hour)
	r.reader.errs = []error{fail, fail, fail}
	for i := 0; i < 3; i++ {
		_ = r.w.PollOnce(context.Background())
	}
	cards, _ = r.post.got()
	tu.Must(t, len(cards) == 1, "no alert while signed in")
}

func TestForgetKeepsDedupAndCursor(t *testing.T) {
	r := newRig(t, "", "")
	q := ask("x")
	r.poll(q)
	tu.Must(t, r.w.Forget() == nil, "forget")
	r.poll(q)
	tu.Must(t, len(r.claude.all()) == 1 && r.w.store.Session(state.GroupScope).ID == "" && r.w.store.Cursor() > 0, "dedup and cursor kept")
	r.poll(ask("y"))
	tu.Must(t, r.claude.last().Resume == "", "fresh session after forget")
}

func TestRolloverByTurns(t *testing.T) {
	r := newRig(t, "", `,"limits":{"rollover_turns":2}`)
	r.claude.fn = func(_ context.Context, req runner.Request, n int) (runner.Result, error) {
		if req.Prompt == handoverRequest {
			return runner.Result{Text: "- fact: 42 <b>", SessionID: req.Resume}, nil
		}
		id := req.Resume
		if id == "" {
			id = fmt.Sprintf("s%d", n)
		}
		return runner.Result{Text: "ok", SessionID: id}, nil
	}
	r.poll(ask("one"))
	first := r.w.store.Session(state.GroupScope).ID
	tu.Must(t, first != "", "session started")
	r.poll(ask("two"))
	s := r.w.store.Session(state.GroupScope)
	tu.Mustf(t, s.ID == "" && s.Handover == "- fact: 42 <b>", "retired, note parked: %+v", s)
	calls := len(r.claude.all())
	r.poll(ask("three"))
	last := r.claude.last()
	tu.Mustf(t, len(r.claude.all()) == calls+1, "no extra run to seed the new session")
	tu.Mustf(t, last.Resume == "" && strings.Contains(last.Guide, "<handover") && strings.Contains(last.Guide, "fact: 42 &lt;b&gt;"), "note in system prompt: %q", last.Guide)
	tu.Must(t, !strings.Contains(last.Prompt, "handover"), "the question itself is unchanged")
	s = r.w.store.Session(state.GroupScope)
	tu.Mustf(t, s.ID != "" && s.ID != first && s.Handover == "" && s.Turns == 1, "new session: %+v", s)
	r.poll(ask("four"))
	tu.Must(t, r.claude.last().Resume == s.ID && !strings.Contains(r.claude.last().Guide, "<handover"), "continues without the note")

	r.claude.fn = func(context.Context, runner.Request, int) (runner.Result, error) {
		return runner.Result{}, errors.New("x")
	}
	r.w.store.PutSession(state.GroupScope, state.Session{ID: "keep", Turns: 9})
	r.w.maybeRollover(context.Background(), task{scope: state.GroupScope})
	tu.Must(t, r.w.store.Session(state.GroupScope).ID == "keep", "failed rollover keeps the session")
	tu.Must(t, withHandover("g", state.Session{ID: "x", Handover: "n"}) == "g", "live session ignores a stale note")
}

func TestRolloverTriggers(t *testing.T) {
	r := newRig(t, "", `,"limits":{"rollover_hours":1,"rollover_kb":1}`)
	home := t.TempDir()
	r.w.chat.Launch.Home = home
	tu.Must(t, !r.w.dueForRollover(state.Session{}), "no session")
	tu.Must(t, r.w.dueForRollover(state.Session{ID: "a", Born: r.now.Add(-2 * time.Hour)}), "age")
	_ = os.MkdirAll(filepath.Join(home, "projects", "p"), 0o700)
	_ = os.WriteFile(filepath.Join(home, "projects", "p", "big.jsonl"), make([]byte, 2048), 0o600)
	tu.Must(t, r.w.dueForRollover(state.Session{ID: "big", Born: r.now}), "size")
	tu.Must(t, !r.w.dueForRollover(state.Session{ID: "small", Born: r.now}), "small")
	tu.Must(t, transcriptBytes(home, "../x") == 0 && transcriptBytes("", "a") == 0, "unsafe ids")
}

type filterFunc func(filter.Input) filter.Decision

func (f filterFunc) Check(_ context.Context, in filter.Input) (filter.Decision, error) {
	if f == nil {
		return filter.Decision{}, errors.New("filter crashed")
	}
	return f(in), nil
}

func TestOutboundFilter(t *testing.T) {
	r := newRig(t, "", "")
	r.filt = filterFunc(func(in filter.Input) filter.Decision {
		switch {
		case strings.Contains(in.Content, "SECRET"):
			return filter.Decision{Action: filter.Replace, Text: strings.ReplaceAll(in.Content, "SECRET", "***")}
		case strings.Contains(in.Content, "FORBIDDEN"):
			return filter.Decision{Action: filter.Block}
		}
		return filter.Decision{Action: filter.Allow}
	})
	r.build()
	r.claude.fn = func(_ context.Context, req runner.Request, _ int) (runner.Result, error) {
		if strings.Contains(req.Prompt, "leak") {
			return runner.Result{Text: "the SECRET is x", SessionID: "s"}, nil
		}
		return runner.Result{Text: "FORBIDDEN text", SessionID: "s"}, nil
	}
	r.poll(ask("leak"))
	cards, _ := r.post.got()
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "the *** is x"), "replace")
	r.poll(ask("other"))
	_, texts := r.post.got()
	tu.Must(t, anyContains(texts, r.cfg.Texts.Withheld), "withheld")
	r.filt = filterFunc(nil)
	r.build()
	r.poll(ask("err"))
	_, texts = r.post.got()
	tu.Must(t, len(texts) == 2, "filter error withholds by default")
	r.cfg.Outbound.OnError = "deliver"
	r.poll(ask("deliver anyway"))
	cards, _ = r.post.got()
	tu.Must(t, strings.Contains(lastCard(t, cards).Body, "FORBIDDEN"), "deliver on error")
	r.w.sendText(context.Background(), ask("x"), "blocked?")
}

func TestThreadRescan(t *testing.T) {
	r := newRig(t, "", "")
	r.poll(inThread(ask("start"), "t5"))
	late := inThread(ask("follow-up"), "t5")
	r.reader.threads["t5"] = []im.Message{late}
	r.w.store.PutSession("broken", state.Session{ID: "x", LastUsed: r.now})
	r.poll()
	tu.Must(t, strings.Contains(r.claude.last().Prompt, "follow-up"), "reply under an old thread root is picked up")
	tu.Must(t, strings.Contains(r.logs.String(), "thread rescan failed"), "rescan error logged")
}

func TestQueueFullAndRun(t *testing.T) {
	r := newRig(t, "", `,"limits":{"queue_depth":1}`)
	r.reader.next = []im.Message{ask("a"), ask("b")}
	_ = r.w.PollOnce(context.Background())
	tu.Must(t, strings.Contains(r.logs.String(), "queue full"), "overflow logged")
	r.drain()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	r.w.pollEvery, r.w.backoffMax = 10*time.Millisecond, 20*time.Millisecond
	r.reader.errs = []error{errors.New("x")}
	r.reader.next = []im.Message{ask("c")}
	b := &Bot{workers: []*Worker{r.w}}
	b.Run(ctx)
	_, err := os.Stat(StatePath(r.cfg.DataDir, "main"))
	tu.Must(t, err == nil, "state flushed on shutdown")
	tu.Must(t, fileSafe("a/b.c d") == "a-b-c-d", "file-safe names")
}
