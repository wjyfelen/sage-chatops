package feishu

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/config"
	"github.com/wjyfelen/sage-chatops/internal/execx"
	"github.com/wjyfelen/sage-chatops/internal/im"
	"github.com/wjyfelen/sage-chatops/internal/logx"
	tu "github.com/wjyfelen/sage-chatops/internal/testutil"
)

func TestParseEvent(t *testing.T) {
	line := `{"type":"im.message.receive_v1","message_id":"om_9","create_time":"1700000009000",
		"chat_id":"oc_1","chat_type":"group","message_type":"text","sender_id":"ou_u","sender_type":"user",
		"thread_id":"omt_1","content":"@_user_1 [Image: img_abc]",
		"mentions":[{"key":"@_user_1","id":"ou_bot","name":"Bot"}]}`
	m, ok, err := parseEvent([]byte(line))
	tu.Must(t, err == nil && ok, err, ok)
	got := tu.Sprint(m.ID, m.GroupID, m.InThread, m.ThreadID, m.SenderID, m.SenderIsBot, m.Kind, m.CreateMs)
	tu.Mustf(t, got == "om_9 oc_1 true omt_1 ou_u false text 1700000009000", "bad event: %s", got)
	tu.Mustf(t, m.HasMention("ou_bot") && strings.Contains(m.Text, "@_user_1") && len(m.ImageKeys) == 1 && m.ImageKeys[0] == "img_abc", "bad content: %+v", m)

	// A thread reply whose thread_id is absent still belongs to the root's thread.
	reply := `{"type":"im.message.receive_v1","message_id":"om_10","chat_id":"oc_1","message_type":"text",
		"root_id":"om_root","content":"hi"}`
	m, ok, err = parseEvent([]byte(reply))
	tu.Must(t, err == nil && ok && m.InThread && m.ThreadID == "om_root", "root fallback", err, m)

	// Card content stays raw JSON from lark-cli and is flattened for prompts.
	card := `{"type":"im.message.receive_v1","message_id":"om_11","chat_id":"oc_1","message_type":"interactive",
		"content":"{\"elements\":[{\"text\":{\"content\":\"cpu high\"}}]}"}`
	m, ok, err = parseEvent([]byte(card))
	tu.Must(t, err == nil && ok && strings.Contains(m.Text, "cpu high"), "card content", err, m)

	for _, ignored := range []string{"", `{"type":"im.chat.updated_v1","chat_id":"oc_1"}`, `{"message_id":""}`} {
		_, ok, err = parseEvent([]byte(ignored))
		tu.Mustf(t, err == nil && !ok, "want ignored %q: %v %v", ignored, ok, err)
	}
	_, _, err = parseEvent([]byte("not json"))
	tu.Must(t, err != nil, "malformed line must error")
}

func TestEventSourceStreamsUntilCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &execx.Fake{StreamHandler: func(_ context.Context, _ execx.Spec, onLine func([]byte)) (execx.Result, error) {
		onLine([]byte(`{"type":"im.message.receive_v1","message_id":"om_1","create_time":"1","chat_id":"oc_1","message_type":"text","sender_id":"ou_a","sender_type":"user","content":"one"}`))
		onLine([]byte(`not-json`))
		onLine([]byte(`{"type":"im.message.receive_v1","message_id":"om_2","create_time":"2","chat_id":"oc_2","message_type":"text","sender_id":"ou_b","sender_type":"user","content":"two"}`))
		cancel()
		return execx.Result{}, nil
	}}
	src := &EventSource{Bin: "lark-cli", Args: []string{"event", "consume", "im.message.receive_v1", "--as", "bot"},
		Cmd: f, Log: logx.Discard(), Retry: time.Millisecond}
	var got []im.Message
	err := src.Run(ctx, func(m im.Message) { got = append(got, m) })
	tu.Must(t, err == nil, err)
	tu.Mustf(t, len(got) == 2 && got[0].ID == "om_1" && got[1].ID == "om_2", "delivered: %+v", got)
	calls := f.Calls()
	tu.Mustf(t, len(calls) == 1 && calls[0].Name == "lark-cli" && strings.Join(calls[0].Args, " ") == "event consume im.message.receive_v1 --as bot", "call: %+v", calls)
}

func TestBotChatUsesAppBot(t *testing.T) {
	c, f := fakeCLI(func(execx.Spec) (execx.Result, error) { return ok(`{"ok":true}`) })
	b := &BotChat{Client: c, ChatID: "oc_9"}
	ctx := context.Background()
	tu.Must(t, b.PostText(ctx, "hello") == nil, "post text")
	tu.Must(t, b.PostCard(ctx, im.Card{Title: "T", Tag: "Info", Body: "b"}) == nil, "post card")
	calls := f.Calls()
	args := strings.Join(calls[0].Args, " ")
	tu.Mustf(t, strings.Contains(args, "+messages-send") && strings.Contains(args, "--as bot") &&
		strings.Contains(args, "--chat-id oc_9") && strings.Contains(args, "--text hello"), "text args: %s", args)
	cardArgs := strings.Join(calls[1].Args, " ")
	tu.Mustf(t, strings.Contains(cardArgs, "--msg-type interactive") && strings.Contains(cardArgs, "--content {"), "card args: %s", cardArgs)
	tu.Must(t, len(config.DefaultOps["event_consume"]) > 0, "default event op")
}

func TestClientWindowUsesPagedRead(t *testing.T) {
	c, f := fakeCLI(func(execx.Spec) (execx.Result, error) { return ok(listJSON) })
	msgs, err := c.Window(context.Background(), "oc_1", 1700000000000)
	tu.Must(t, err == nil && len(msgs) == 3, err, len(msgs))
	args := strings.Join(f.Calls()[0].Args, " ")
	for _, want := range []string{"+chat-messages-list", "--order desc", "--page-all", "--page-limit 20",
		"--chat-id oc_1", "--start="} {
		tu.Mustf(t, strings.Contains(args, want), "window args miss %q: %s", want, args)
	}
}
