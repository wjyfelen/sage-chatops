package feishu

import (
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/im"
)

// flexString accepts a JSON string, number, or an object carrying an id
// (open_id / id / union_id), which covers the shapes seen for ids.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if json.Unmarshal(b, &n) == nil {
		*f = flexString(n.String())
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil // tolerate anything else as empty
	}
	for _, k := range []string{"open_id", "id", "user_id", "union_id"} {
		if v, ok := obj[k].(string); ok && v != "" {
			*f = flexString(v)
			return nil
		}
	}
	return nil
}

type rawSender struct {
	ID         flexString `json:"id"`
	IDType     string     `json:"id_type"`
	SenderType string     `json:"sender_type"`
	Name       string     `json:"name"`
}

type rawMention struct {
	ID   flexString `json:"id"`
	Key  string     `json:"key"`
	Name string     `json:"name"`
}

type rawMsg struct {
	MessageID  string          `json:"message_id"`
	MsgType    string          `json:"msg_type"`
	CreateTime flexString      `json:"create_time"`
	Sender     rawSender       `json:"sender"`
	Content    json.RawMessage `json:"content"`
	Body       *struct {
		Content json.RawMessage `json:"content"`
	} `json:"body"`
	Deleted       bool         `json:"deleted"`
	Mentions      []rawMention `json:"mentions"`
	ThreadID      string       `json:"thread_id"`
	ChatID        string       `json:"chat_id"`
	ThreadReplies []rawMsg     `json:"thread_replies"`
}

type rawList struct {
	Messages []rawMsg `json:"messages"`
	Items    []rawMsg `json:"items"`
}

// parseList decodes a lark-cli message list. Thread replies are flattened in
// and marked InThread. Result is sorted oldest first.
func parseList(out []byte, groupID string) ([]im.Message, error) {
	data, err := unwrap(out)
	if err != nil {
		return nil, err
	}
	var l rawList
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, err
	}
	raws := append(l.Messages, l.Items...)
	var msgs []im.Message
	for _, r := range raws {
		if r.Deleted {
			continue
		}
		msgs = append(msgs, convert(r, groupID, false))
		for _, rep := range r.ThreadReplies {
			if rep.Deleted || rep.MessageID == r.MessageID {
				continue
			}
			m := convert(rep, groupID, true)
			if m.ThreadID == "" {
				m.ThreadID = r.ThreadID
			}
			msgs = append(msgs, m)
		}
	}
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].CreateMs < msgs[j].CreateMs })
	return msgs, nil
}

func convert(r rawMsg, groupID string, inThread bool) im.Message {
	content := r.Content
	if len(content) == 0 && r.Body != nil {
		content = r.Body.Content
	}
	text := contentText(content)
	m := im.Message{
		ID: r.MessageID, GroupID: firstNonEmpty(r.ChatID, groupID), ThreadID: r.ThreadID, InThread: inThread,
		SenderID: string(r.Sender.ID), SenderName: r.Sender.Name, SenderIsBot: isBotSender(r.Sender),
		Kind: r.MsgType, Text: text, ImageKeys: imageKeys(string(content)), CreateMs: parseTimeMs(string(r.CreateTime)),
	}
	for _, mm := range r.Mentions {
		m.Mentions = append(m.Mentions, im.Mention{ID: string(mm.ID), Key: mm.Key, Name: mm.Name})
	}
	return m
}

func isBotSender(s rawSender) bool {
	t := strings.ToLower(s.SenderType)
	return t == "app" || t == "bot" || s.IDType == "app_id" || strings.HasPrefix(string(s.ID), "cli_")
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// contentText turns message content into readable text: a plain string is
// used as is (unless it is itself JSON, e.g. a card), JSON values are
// flattened to their human-readable string leaves.
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		var inner any
		if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") && json.Unmarshal([]byte(t), &inner) == nil {
			return strings.Join(flatten(inner, nil), "\n")
		}
		return s
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	return strings.Join(flatten(v, nil), "\n")
}

// textKeys are the JSON keys whose string values are human-readable.
var textKeys = map[string]bool{"text": true, "content": true, "title": true, "name": true, "subtitle": true}

func flatten(v any, out []string) []string {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = flattenField(k, t[k], out)
		}
	case []any:
		for _, x := range t {
			out = flatten(x, out)
		}
	}
	return out
}

func flattenField(k string, v any, out []string) []string {
	if s, ok := v.(string); ok {
		if textKeys[k] && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		return out
	}
	return flatten(v, out)
}

var (
	reImgMarker = regexp.MustCompile(`!\[[^\]]*\]\((img_[A-Za-z0-9_\-]+)\)`)
	reImgKey    = regexp.MustCompile(`"image_key"\s*:\s*\\?"(img_[A-Za-z0-9_\-]+)`)
	// lark-cli renders an image event message as "[Image: img_xxx]".
	reImgBracket = regexp.MustCompile(`\[Image:\s*(img_[A-Za-z0-9_\-]+)\]`)
)

// imageKeys finds image resource keys in rendered or raw content.
func imageKeys(content string) []string {
	seen := map[string]bool{}
	var keys []string
	for _, re := range []*regexp.Regexp{reImgMarker, reImgKey, reImgBracket} {
		for _, m := range re.FindAllStringSubmatch(content, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				keys = append(keys, m[1])
			}
		}
	}
	return keys
}

// timeLayouts are the textual time formats accepted besides unix numbers.
var timeLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05"}

// parseTimeMs accepts unix seconds, unix milliseconds or common textual
// layouts (local time) and returns unix milliseconds (0 when unknown).
func parseTimeMs(s string) int64 {
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n < 1e12 {
			return n * 1000
		}
		return n
	}
	for _, l := range timeLayouts {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}
