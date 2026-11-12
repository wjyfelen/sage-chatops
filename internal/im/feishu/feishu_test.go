package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/execx"
	"github.com/wjyfelen/claude-chatops-bot/internal/flock"
	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

const listJSON = `{"ok":true,"data":{"messages":[
 {"message_id":"om_2","msg_type":"text","create_time":"1700000002000","sender":{"id":"ou_u1","sender_type":"user","name":"Alice"},
  "content":"@_user_1 what is this? ![Image](img_abc)","mentions":[{"id":"ou_bot","key":"@_user_1","name":"Bot"}],
  "thread_id":"omt_1","thread_replies":[
    {"message_id":"om_3","msg_type":"text","create_time":"1700000003","sender":{"id":{"open_id":"ou_u2"},"sender_type":"user"},"content":"reply"},
    {"message_id":"om_x","deleted":true}
  ]},
 {"message_id":"om_1","msg_type":"interactive","create_time":"1700000001000","sender":{"id":"cli_app","sender_type":"app"},
  "content":"{\"header\":{\"title\":{\"content\":\"Alert\"}},\"elements\":[{\"tag\":\"div\",\"text\":{\"content\":\"cpu high\"}}]}"},
 {"message_id":"om_d","deleted":true}
]}}`

func TestParseList(t *testing.T) {
	msgs, err := parseList([]byte(listJSON), "oc_1")
	tu.Must(t, err == nil && len(msgs) == 3, err, msgs)
	got := tu.Sprint(msgs[0].ID, msgs[1].ID, msgs[2].ID)
	tu.Mustf(t, got == "om_1 om_2 om_3", "bad order/filter: %s", got)
	card := msgs[0]
	tu.Mustf(t, card.SenderIsBot && strings.Contains(card.Text, "cpu high") && strings.Contains(card.Text, "Alert"), "card flatten wrong: %+v", card)
	m := msgs[1]
	got = tu.Sprint(m.HasMention("ou_bot"), m.HasMention("ou_other"), m.ImageKeys, m.GroupID, m.SenderIsBot)
	tu.Mustf(t, got == "true false [img_abc] oc_1 false", "bad msg: %s", got)
	r := msgs[2]
	got = tu.Sprint(r.InThread, r.ThreadID, r.SenderID, r.CreateMs)
	tu.Mustf(t, got == "true omt_1 ou_u2 1700000003000", "bad reply: %s", got)
}

func TestParseListErrors(t *testing.T) {
	for _, in := range []string{"nope", `{"ok":false,"error":{"msg":"x"}}`, `{"messages":"x"}`} {
		_, err := parseList([]byte(in), "")
		tu.Mustf(t, err != nil, "want error for %s", in)
	}
}

func TestContentText(t *testing.T) {
	if contentText(nil) != "" || contentText(json.RawMessage(`{"text":"hi","x":1,"arr":[{"title":"t"}]}`)) != "t\nhi" {
		t.Fatal("object flatten wrong")
	}
	tu.Must(t, !(contentText(json.RawMessage(`notjson`)) != "notjson"), "raw fallback wrong")
	if got := imageKeys(`{"image_key":"img_k1"} ![Image](img_k1) ![x](img_k2)`); len(got) != 2 {
		t.Fatalf("image keys %v", got)
	}
}

func TestParseTimeMs(t *testing.T) {
	cases := map[string]bool{"1700000000": true, "1700000000123": true, "2026-01-02 03:04:05": true, "2026-01-02T03:04:05Z": true, "2026-01-02 03:04": true, "garbage": false}
	for in, ok := range cases {
		if (parseTimeMs(in) > 0) != ok {
			t.Errorf("parse %q", in)
		}
	}
	var f flexString
	_ = f.UnmarshalJSON([]byte(`12`))
	_ = f.UnmarshalJSON([]byte(`[1]`))
	tu.Must(t, !(f != "12"), f)
}

func fakeCLI(h func(s execx.Spec) (execx.Result, error)) (*Client, *execx.Fake) {
	f := &execx.Fake{Handler: func(_ context.Context, s execx.Spec) (execx.Result, error) { return h(s) }}
	return &Client{CLI: &CLI{Bin: "lark-cli", Cmd: f}, Ops: config.DefaultOps}, f
}

func ok(out string) (execx.Result, error) { return execx.Result{Stdout: []byte(out)}, nil }

func TestClientReads(t *testing.T) {
	c, f := fakeCLI(func(s execx.Spec) (execx.Result, error) { return ok(listJSON) })
	ctx := context.Background()
	_, err := c.Recent(ctx, "oc_1", 1700000000000)
	tu.Must(t, err == nil, err)
	_, err = c.Earlier(ctx, "oc_1", 1700000000000, 99)
	tu.Must(t, err == nil, err)
	th, err := c.Thread(ctx, "omt_9")
	tu.Mustf(t, err == nil && th[0].InThread && th[0].ThreadID == "omt_9", "thread: %v %+v", err, th)
	calls := f.Calls()
	args := strings.Join(calls[0].Args, " ")
	for _, want := range []string{"+chat-messages-list", "--as user", "--chat-id oc_1", "--start="} {
		tu.Mustf(t, strings.Contains(args, want), "missing %q in %s", want, args)
	}
	tu.Must(t, strings.Contains(strings.Join(calls[1].Args, " "), "--page-size=50"), "page size not capped")
	_, _ = c.Recent(ctx, "oc_1", 0)
	last := f.Calls()[len(f.Calls())-1]
	tu.Must(t, !strings.Contains(strings.Join(last.Args, " "), "--start"), "empty start must drop the flag")
	c.Ops = map[string][]string{}
	_, err = c.Recent(ctx, "oc_1", 0)
	tu.Must(t, err != nil && strings.Contains(err.Error(), "not configured"), "missing op must error")
	for _, call := range []func() error{
		func() error { _, e := c.Earlier(ctx, "g", 0, 1); return e },
		func() error { _, e := c.Thread(ctx, "t"); return e },
		func() error { _, e := c.Identity(ctx); return e },
	} {
		tu.Must(t, call() != nil, "missing op must error")
	}
}

func TestCLIFailures(t *testing.T) {
	c, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) {
		return execx.Result{ExitCode: 1, Stderr: []byte("token expired")}, errors.New("exit status 1")
	})
	_, err := c.Recent(context.Background(), "oc", 0)
	var ce *CLIError
	tu.Mustf(t, errors.As(err, &ce) && ce.ExitCode == 1 && strings.Contains(err.Error(), "token expired"), "want CLIError with stderr, got %v", err)
	c2, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) { return ok("  ") })
	_, err = c2.Thread(context.Background(), "t")
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "empty output"), "want empty output error: %v", err)
	c3, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) { return execx.Result{ExitCode: 2}, nil })
	err = c3.ThreadText(context.Background(), "om", "secret body")
	tu.Mustf(t, err != nil && !strings.Contains(err.Error(), "secret body"), "body must not leak into errors: %v", err)
	_, err = parseIdentity([]byte("nope"))
	tu.Must(t, err != nil, "want identity parse error")
}

func TestLockIsHeld(t *testing.T) {
	c, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) { return ok(`{}`) })
	c.CLI.Lock = flock.New(filepath.Join(t.TempDir(), "l.lock"))
	rel, _ := c.CLI.Lock.Acquire(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	tu.Must(t, c.React(ctx, "om", "Typing") != nil, "call must wait for the lock")
	rel()
	tu.Must(t, c.React(context.Background(), "om", "Typing") == nil, "call after release")
}

func TestWriteArgs(t *testing.T) {
	c, f := fakeCLI(func(s execx.Spec) (execx.Result, error) { return ok(`{"message_id":"om_r"}`) })
	ctx := context.Background()
	_ = c.React(ctx, "om_1", "Typing")
	_ = c.ThreadCard(ctx, "om_1", im.Card{Title: "t", Tone: im.ToneAnswer, Body: "x"})
	_ = c.ThreadText(ctx, "om_1", "x")
	_ = c.Renew(ctx)
	calls := f.Calls()
	tu.Must(t, strings.Contains(calls[0].Args[len(calls[0].Args)-1], `"emoji_type":"Typing"`), "reaction body")
	for _, i := range []int{1, 2} {
		a := strings.Join(calls[i].Args, " ")
		tu.Mustf(t, strings.Contains(a, "--reply-in-thread") && strings.Contains(a, "--as user"), "reply args: %s", a)
	}
	tu.Must(t, strings.Contains(strings.Join(calls[3].Args, " "), "--as user"), "renew uses the operator identity")
	bad, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) { return execx.Result{ExitCode: 1}, nil })
	tu.Must(t, bad.ThreadCard(ctx, "om", im.Card{Title: "t"}) != nil, "card failure surfaces")
}

func TestFetchImage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "img")
	c, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) {
		_ = os.WriteFile(filepath.Join(s.Dir, "img_k.png"), []byte("x"), 0o600)
		return ok(`{"saved_path":"img_k.png"}`)
	})
	p, err := c.FetchImage(context.Background(), "om", "img_k", dir)
	tu.Mustf(t, err == nil && strings.HasSuffix(p, "img_k.png"), "%v %s", err, p)
	c2, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) {
		_ = os.WriteFile(filepath.Join(s.Dir, "img_z.jpg"), []byte("x"), 0o600)
		return ok(`{"ok":true,"data":{"path":"/nonexistent/x"}}`)
	})
	p, err = c2.FetchImage(context.Background(), "om", "img_z", dir)
	tu.Mustf(t, err == nil && strings.HasSuffix(p, ".jpg"), "glob fallback: %v %s", err, p)
	_, err = c2.FetchImage(context.Background(), "om", "img_missing", dir)
	tu.Must(t, err != nil, "want not found")
	_, err = c2.FetchImage(context.Background(), "om", "k", "/dev/null/x")
	tu.Must(t, err != nil, "want mkdir error")
	c3, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) { return execx.Result{ExitCode: 1}, nil })
	_, err = c3.FetchImage(context.Background(), "om", "k", dir)
	tu.Must(t, err != nil, "want cli error")
}

func TestIdentity(t *testing.T) {
	exp := time.Now().Add(time.Hour).Unix()
	out := `{"identities":{"user":{"available":true,"message":"ok","refreshExpiresAt":1,"tokenExpiresAt":` + itoa64(exp) + `}}}`
	c, _ := fakeCLI(func(s execx.Spec) (execx.Result, error) { return ok(out) })
	id, err := c.Identity(context.Background())
	tu.Mustf(t, err == nil && id.SignedIn && id.ExpiresMs == exp*1000 && id.Note == "ok", "%v %+v", err, id)
	tu.Must(t, expiryOf(map[string]any{"expires_at": "2030-01-01T00:00:00Z"}) > 0, "text expiry")
	tu.Must(t, expiryOf(map[string]any{"expire": true}) == 0, "non-time expiry")
}

func itoa64(n int64) string { b, _ := json.Marshal(n); return string(b) }

type fakeAuth struct {
	ids   []im.Identity
	err   error
	calls int
}

func (f *fakeAuth) Identity(context.Context) (im.Identity, error) {
	f.calls++
	if f.err != nil {
		return im.Identity{}, f.err
	}
	return f.ids[min(f.calls-1, len(f.ids)-1)], nil
}

type fakeRenewer struct {
	n   int
	err error
}

func (f *fakeRenewer) Renew(context.Context) error { f.n++; return f.err }

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestFreshener(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	far, near := now.Add(time.Hour).UnixMilli(), now.Add(time.Minute).UnixMilli()
	a := &fakeAuth{ids: []im.Identity{{ExpiresMs: far}}}
	r := &fakeRenewer{}
	f := &Freshener{Auth: a, Renewer: r, Ahead: 5 * time.Minute, Check: 15 * time.Minute, Retry: 30 * time.Second, Now: func() time.Time { return now }, Log: discard()}
	tu.Must(t, f.tick(context.Background()) == 15*time.Minute, "far expiry sleeps the check interval")
	a.ids, a.calls = []im.Identity{{ExpiresMs: now.Add(10 * time.Minute).UnixMilli()}}, 0
	tu.Must(t, f.tick(context.Background()) == 5*time.Minute, "sleeps until the renewal point")
	a.ids, a.calls = []im.Identity{{ExpiresMs: near}}, 0
	tu.Must(t, f.tick(context.Background()) == 30*time.Second && r.n == 1, "renews inside the window")
	r.err = errors.New("offline")
	tu.Must(t, f.tick(context.Background()) == 30*time.Second && r.n == 2, "failed renewal retries")
	a.ids, a.calls = []im.Identity{{}}, 0
	tu.Must(t, f.tick(context.Background()) == 15*time.Minute, "unknown expiry")
	a.err = errors.New("x")
	tu.Must(t, f.tick(context.Background()) == 30*time.Second, "identity error retries")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.Run(ctx)
	tu.Must(t, !(&Freshener{}).now().IsZero(), "real clock")
}

func TestWebhook(t *testing.T) {
	var bodies []map[string]any
	code := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		bodies = append(bodies, m)
		_, _ = w.Write([]byte(`{"code":` + itoa64(int64(code)) + `,"msg":"m"}`))
	}))
	defer srv.Close()
	w := &Webhook{URL: srv.URL, Secret: "s", HTTP: srv.Client(), Now: func() time.Time { return time.Unix(100, 0) }}
	tu.Must(t, w.PostCard(context.Background(), im.Card{Title: "T", Tone: im.ToneInfo}) == nil, "card")
	tu.Must(t, w.PostText(context.Background(), "hello") == nil, "text")
	got := tu.Sprint(bodies[0]["msg_type"], bodies[0]["sign"] != "", bodies[1]["timestamp"])
	tu.Mustf(t, got == "interactive true 100", "bad bodies %+v", bodies)
	code = 19021
	tu.Must(t, w.PostText(context.Background(), "x") != nil, "want code error")
}

func TestWebhookErrors(t *testing.T) {
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/500" {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte(`{"StatusCode":1}`))
	}))
	defer srv2.Close()
	for _, u := range []string{srv2.URL + "/500", srv2.URL + "/sc", "http://127.0.0.1:1/x", "::bad"} {
		err := (&Webhook{URL: u}).PostText(context.Background(), "x")
		if err == nil || (strings.HasPrefix(u, "http://127") && strings.Contains(err.Error(), u)) {
			t.Errorf("want error without the URL for %s: %v", u, err)
		}
	}
}
