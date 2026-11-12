// Package bot is the daemon core. Every configured chat gets one Worker: a
// poller that admits @-mentions and a single consumer that answers them one
// at a time (approval flow, context, delivery, progress notes, abort,
// profile switching and session rollover).
package bot

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/filter"
	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	"github.com/wjyfelen/claude-chatops-bot/internal/runner"
	"github.com/wjyfelen/claude-chatops-bot/internal/state"
)

// Claude runs one headless Claude Code invocation.
type Claude interface {
	Run(ctx context.Context, req runner.Request) (runner.Result, error)
}

// Deps are the bot's collaborators; tests replace every one of them.
type Deps struct {
	Cfg         *config.Config
	Reader      im.Reader
	Actor       im.Actor
	Auth        im.Auth
	Broadcaster func(ch config.Chat) im.Broadcaster
	Claude      Claude
	Filter      filter.Filter
	Log         *slog.Logger
	Now         func() time.Time
	// Alert, when set, also receives operator alerts (alert.argv).
	Alert func(ctx context.Context, chat, title, body string)
}

// Bot owns one Worker per chat.
type Bot struct {
	workers []*Worker
}

// New opens every chat's state and builds the workers.
func New(d Deps) (*Bot, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Filter == nil {
		d.Filter = filter.Passthrough{}
	}
	if err := os.MkdirAll(d.Cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	b := &Bot{}
	for _, ch := range d.Cfg.ResolvedChats() {
		w, err := newWorker(d, ch)
		if err != nil {
			return nil, err
		}
		b.workers = append(b.workers, w)
	}
	return b, nil
}

// Workers returns the per-chat workers.
func (b *Bot) Workers() []*Worker { return b.workers }

// Run runs every worker until ctx is done.
func (b *Bot) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, w := range b.workers {
		wg.Add(1)
		go func(w *Worker) {
			defer wg.Done()
			w.Run(ctx)
		}(w)
	}
	wg.Wait()
}

// StatePath is the state file of a chat.
func StatePath(dataDir, chat string) string {
	return filepath.Join(dataDir, "chats", fileSafe(chat)+".json")
}

func fileSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\. :`, r) {
			return '-'
		}
		return r
	}, s)
}

// task is one admitted question.
type task struct {
	msg      im.Message
	question string
	scope    string
}

// Worker serves one chat.
type Worker struct {
	deps  Deps
	log   *slog.Logger
	store *state.Store
	post  im.Broadcaster
	queue chan task

	mu      sync.Mutex
	chat    config.Chat
	current *activeRun
	probes  map[string]probeResult

	failures  int
	lastAlert time.Time

	// durations derived from limits; tests shorten them.
	pollEvery  time.Duration
	backoffMax time.Duration
	retryGaps  []time.Duration
	progressAt []time.Duration
}

type activeRun struct {
	scope  string
	cancel context.CancelFunc
}

func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

func secondsList(ns []int) []time.Duration {
	out := make([]time.Duration, 0, len(ns))
	for _, n := range ns {
		out = append(out, seconds(n))
	}
	return out
}

func newWorker(d Deps, ch config.Chat) (*Worker, error) {
	log := d.Log.With("chat", ch.Name)
	l := d.Cfg.Limits
	st, warn, err := state.Open(StatePath(d.Cfg.DataDir, ch.Name), l.DedupMemory, l.ThreadMemory)
	if err != nil {
		return nil, err
	}
	if warn != nil {
		log.Error("state was reset", "err", warn)
	}
	return &Worker{
		deps: d, log: log, store: st, post: d.Broadcaster(ch), queue: make(chan task, l.QueueDepth),
		chat: ch, probes: map[string]probeResult{},
		pollEvery: seconds(l.PollSec), backoffMax: seconds(l.PollBackoffMax),
		retryGaps: secondsList(l.ThreadRetryGaps), progressAt: secondsList(l.ProgressAt),
	}, nil
}

// Store exposes the chat state.
func (w *Worker) Store() *state.Store { return w.store }

// Chat returns the chat's current resolved settings.
func (w *Worker) Chat() config.Chat {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.chat
}

func (w *Worker) now() time.Time { return w.deps.Now() }

// Run polls and answers until ctx is done, then flushes the state.
func (w *Worker) Run(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.consume(ctx)
	}()
	w.pollLoop(ctx)
	<-done
	if err := w.store.Save(); err != nil {
		w.log.Error("final state save failed", "err", err)
	}
}

func (w *Worker) consume(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-w.queue:
			w.handle(ctx, t)
			w.save()
		}
	}
}

func (w *Worker) save() {
	if err := w.store.Save(); err != nil {
		w.log.Error("state save failed", "err", err)
	}
}
