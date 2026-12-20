package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/config"
	"github.com/wjyfelen/sage-chatops/internal/filter"
	"github.com/wjyfelen/sage-chatops/internal/im"
	"github.com/wjyfelen/sage-chatops/internal/runner"
	tu "github.com/wjyfelen/sage-chatops/internal/testutil"
)

const (
	botMember = "m_bot"
	groupID   = "g_main"
)

type fakeReader struct {
	mu          sync.Mutex
	next        []im.Message
	errs        []error
	since       []int64
	windowSince []int64
	windowNext  []im.Message
	windowErr   error
	earlier     []im.Message
	threads     map[string][]im.Message
	badImg      map[string]bool
	ctxErr      error
}

func (f *fakeReader) Recent(_ context.Context, _ string, since int64) ([]im.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.since = append(f.since, since)
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		return nil, err
	}
	return f.next, nil
}

func (f *fakeReader) Earlier(_ context.Context, _ string, until int64, n int) ([]im.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctxErr != nil {
		return nil, f.ctxErr
	}
	var out []im.Message
	for _, m := range f.earlier {
		if m.CreateMs <= until {
			out = append(out, m)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}

func (f *fakeReader) Window(_ context.Context, _ string, since int64) ([]im.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.windowSince = append(f.windowSince, since)
	if f.windowErr != nil {
		return nil, f.windowErr
	}
	return f.windowNext, nil
}

func (f *fakeReader) Thread(_ context.Context, id string) ([]im.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id == "broken" {
		return nil, errors.New("thread gone")
	}
	return f.threads[id], nil
}

func (f *fakeReader) FetchImage(_ context.Context, _, key, dir string) (string, error) {
	if f.badImg[key] {
		return "", errors.New("download failed")
	}
	return filepath.Join(dir, key+".png"), nil
}

type fakeActor struct {
	mu        sync.Mutex
	reactions []string
	cards     []im.Card
	texts     []string
	cardErr   error
	textErr   error
}

func (f *fakeActor) React(_ context.Context, id, emoji string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, id+":"+emoji)
	return nil
}

func (f *fakeActor) ThreadCard(_ context.Context, _ string, c im.Card) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cardErr != nil {
		return f.cardErr
	}
	f.cards = append(f.cards, c)
	return nil
}

func (f *fakeActor) ThreadText(_ context.Context, _ string, t string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.textErr != nil {
		return f.textErr
	}
	f.texts = append(f.texts, t)
	return nil
}

func (f *fakeActor) got() ([]string, []im.Card, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reactions...), append([]im.Card(nil), f.cards...), append([]string(nil), f.texts...)
}

type fakePost struct {
	mu      sync.Mutex
	cards   []im.Card
	texts   []string
	cardErr error
}

func (f *fakePost) PostCard(_ context.Context, c im.Card) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cardErr != nil {
		return f.cardErr
	}
	f.cards = append(f.cards, c)
	return nil
}

func (f *fakePost) PostText(_ context.Context, t string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.texts = append(f.texts, t)
	return nil
}

func (f *fakePost) got() ([]im.Card, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]im.Card(nil), f.cards...), append([]string(nil), f.texts...)
}

type fakeClaude struct {
	mu   sync.Mutex
	reqs []runner.Request
	fn   func(ctx context.Context, r runner.Request, n int) (runner.Result, error)
}

func (f *fakeClaude) Run(ctx context.Context, r runner.Request) (runner.Result, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	n, fn := len(f.reqs), f.fn
	f.mu.Unlock()
	if fn == nil {
		return runner.Result{Text: "the answer", SessionID: "s1"}, nil
	}
	return fn(ctx, r, n)
}

func (f *fakeClaude) all() []runner.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]runner.Request(nil), f.reqs...)
}

func (f *fakeClaude) last() runner.Request {
	r := f.all()
	return r[len(r)-1]
}

type fakeAuth struct{ signedIn bool }

func (f *fakeAuth) Identity(context.Context) (im.Identity, error) {
	return im.Identity{SignedIn: f.signedIn}, nil
}

type logSink struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *logSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type rig struct {
	t      *testing.T
	cfg    *config.Config
	reader *fakeReader
	actor  *fakeActor
	post   *fakePost
	claude *fakeClaude
	auth   *fakeAuth
	logs   *logSink
	now    time.Time
	filt   filter.Filter
	w      *Worker
}

func settings(dataDir, claudeExtra, extra string) string {
	return fmt.Sprintf(`{
  // test settings
  "bots": [{"name": "b", "member_id": %q, "webhook": "https://hook.invalid/x"}],
  "chats": [{"name": "main", "group_id": %q, "bot": "b"}],
  "claude": {"cwd": "/work", "add_dirs": ["/src"], "home": "/home-a"%s},
  "data_dir": %q,
  "approval": {"approve": ["approve"], "reject": ["reject"]},
  "commands": {"abort": ["halt"], "profile": "profile"},
  "limits": {"thread_retry_gaps_sec": [1, 1]}%s
}`, botMember, groupID, claudeExtra, dataDir, extra)
}

func newRig(t *testing.T, claudeExtra, extra string) *rig {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.jsonc")
	tu.Must(t, os.WriteFile(path, []byte(settings(filepath.Join(dir, "data"), claudeExtra, extra)), 0o600) == nil, "write settings")
	cfg, err := config.Load(path)
	tu.Must(t, err == nil, err)
	r := &rig{t: t, cfg: cfg, reader: &fakeReader{threads: map[string][]im.Message{}, badImg: map[string]bool{}},
		actor: &fakeActor{}, post: &fakePost{}, claude: &fakeClaude{}, auth: &fakeAuth{}, logs: &logSink{},
		now: time.Unix(1_700_000_000, 0)}
	r.build()
	return r
}

func (r *rig) build() {
	r.t.Helper()
	b, err := New(r.deps())
	tu.Must(r.t, err == nil, err)
	r.w = b.Workers()[0]
	r.w.retryGaps = []time.Duration{time.Millisecond, time.Millisecond}
	r.w.progressAt = nil
}

func (r *rig) deps() Deps {
	return Deps{
		Cfg: r.cfg, Reader: r.reader, Actor: r.actor, Auth: r.auth, Claude: r.claude, Filter: r.filt,
		Broadcaster: func(config.Chat) im.Broadcaster { return r.post },
		Log:         slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:         func() time.Time { return r.now },
	}
}

// poll serves one poll round and drains the queue synchronously.
func (r *rig) poll(msgs ...im.Message) {
	r.t.Helper()
	r.reader.mu.Lock()
	r.reader.next = msgs
	r.reader.mu.Unlock()
	_ = r.w.PollOnce(context.Background())
	r.drain()
}

func (r *rig) drain() {
	for {
		select {
		case t := <-r.w.queue:
			r.w.handle(context.Background(), t)
		default:
			return
		}
	}
}

var seq int64

// ask builds a message that @-mentions the bot.
func ask(text string) im.Message {
	seq++
	return im.Message{ID: fmt.Sprintf("om_%d", seq), GroupID: groupID, SenderID: "m_alice", SenderName: "Alice",
		Text: "@_user_1 " + text, Mentions: []im.Mention{{ID: botMember, Key: "@_user_1", Name: "Bot"}},
		CreateMs: 1_700_000_000_000 + seq*1000}
}

// from changes who sent the message.
func from(m im.Message, member string) im.Message {
	m.SenderID, m.SenderName = member, member
	return m
}

func inThread(m im.Message, thread string) im.Message {
	m.InThread, m.ThreadID = true, thread
	return m
}

func chatter(text string) im.Message {
	m := ask("")
	m.Text, m.Mentions = text, nil
	return m
}

func lastCard(t *testing.T, cards []im.Card) im.Card {
	t.Helper()
	tu.Must(t, len(cards) > 0, "no card was sent")
	return cards[len(cards)-1]
}

func anyContains(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
