package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/im"
	"github.com/wjyfelen/sage-chatops/internal/tmpl"
)

// Client implements im.Reader, im.Actor and im.Auth on top of lark-cli. The
// arguments of every operation come from Ops (see config.DefaultOps).
type Client struct {
	CLI *CLI
	Ops map[string][]string
}

var (
	_ im.Reader       = (*Client)(nil)
	_ im.WindowReader = (*Client)(nil)
	_ im.Actor        = (*Client)(nil)
	_ im.Auth         = (*Client)(nil)
)

// pageCap is the largest page lark-cli accepts for message listings.
const pageCap = 50

func rfc3339(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).Format(time.RFC3339)
}

func (c *Client) do(ctx context.Context, op, dir string, vars map[string]string) ([]byte, error) {
	tpl, ok := c.Ops[op]
	if !ok {
		return nil, fmt.Errorf("im.ops.%s is not configured", op)
	}
	return c.CLI.run(ctx, tpl, dir, tmpl.Expand(tpl, tmpl.Vars{Scalars: vars})...)
}

// Recent lists messages created at or after sinceMs.
func (c *Client) Recent(ctx context.Context, groupID string, sinceMs int64) ([]im.Message, error) {
	out, err := c.do(ctx, "read_recent", "", map[string]string{"group_id": groupID, "since": rfc3339(sinceMs)})
	if err != nil {
		return nil, err
	}
	return parseList(out, groupID)
}

// Window lists messages created at or after sinceMs, using the paged
// read_window operation. It is the safety-net read of the event-mode poller;
// the main cursor read stays a single ascending page.
func (c *Client) Window(ctx context.Context, groupID string, sinceMs int64) ([]im.Message, error) {
	out, err := c.do(ctx, "read_window", "", map[string]string{"group_id": groupID, "since": rfc3339(sinceMs)})
	if err != nil {
		return nil, err
	}
	return parseList(out, groupID)
}

// Earlier lists up to n messages created at or before untilMs.
func (c *Client) Earlier(ctx context.Context, groupID string, untilMs int64, n int) ([]im.Message, error) {
	n = max(1, min(n, pageCap))
	out, err := c.do(ctx, "read_before", "", map[string]string{"group_id": groupID, "until": rfc3339(untilMs), "count": strconv.Itoa(n)})
	if err != nil {
		return nil, err
	}
	return parseList(out, groupID)
}

// Thread lists a thread's root and replies, all marked as thread messages.
func (c *Client) Thread(ctx context.Context, threadID string) ([]im.Message, error) {
	out, err := c.do(ctx, "read_thread", "", map[string]string{"thread_id": threadID})
	if err != nil {
		return nil, err
	}
	msgs, err := parseList(out, "")
	for i := range msgs {
		msgs[i].ThreadID, msgs[i].InThread = threadID, true
	}
	return msgs, err
}

// FetchImage downloads an image into dir. lark-cli wants a relative output
// path, so it runs with dir as its working directory.
func (c *Client) FetchImage(ctx context.Context, messageID, key, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	out, err := c.do(ctx, "fetch_image", dir, map[string]string{"message_id": messageID, "key": key, "file": key})
	if err != nil {
		return "", err
	}
	return savedFile(out, dir, key)
}

// savedFile finds the downloaded file: a path named in the output, else the
// first file in dir starting with key (the CLI may add an extension).
func savedFile(out []byte, dir, key string) (string, error) {
	var r map[string]any
	if data, err := unwrap(out); err == nil && json.Unmarshal(data, &r) == nil {
		for _, k := range []string{"saved_path", "local_path", "path", "output"} {
			p, _ := r[k].(string)
			if p == "" {
				continue
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
		}
	}
	matches, _ := filepath.Glob(filepath.Join(dir, key+"*"))
	if len(matches) == 0 {
		return "", errors.New("downloaded image not found")
	}
	return matches[0], nil
}

// React adds an emoji reaction as the operator.
func (c *Client) React(ctx context.Context, messageID, emoji string) error {
	body, _ := json.Marshal(map[string]any{"reaction_type": map[string]string{"emoji_type": emoji}})
	_, err := c.do(ctx, "react", "", map[string]string{"message_id": messageID, "emoji": emoji, "body": string(body)})
	return err
}

// ThreadCard replies in the message's thread with a card (several cards when
// the content is too large for one).
func (c *Client) ThreadCard(ctx context.Context, messageID string, card im.Card) error {
	for _, payload := range Render(card) {
		if _, err := c.do(ctx, "thread_card", "", map[string]string{"message_id": messageID, "card": string(payload)}); err != nil {
			return err
		}
	}
	return nil
}

// ThreadText replies in the message's thread with Markdown text.
func (c *Client) ThreadText(ctx context.Context, messageID, text string) error {
	_, err := c.do(ctx, "thread_text", "", map[string]string{"message_id": messageID, "text": text})
	return err
}

// Identity reads the operator identity from "auth status".
func (c *Client) Identity(ctx context.Context) (im.Identity, error) {
	out, err := c.do(ctx, "whoami", "", nil)
	if err != nil {
		return im.Identity{}, err
	}
	return parseIdentity(out)
}

// Renew makes a cheap operator-identity API call; lark-cli refreshes its
// token on such a call when the token is close to expiry.
func (c *Client) Renew(ctx context.Context) error {
	_, err := c.do(ctx, "renew", "", nil)
	return err
}

func parseIdentity(out []byte) (im.Identity, error) {
	var s struct {
		Identities struct {
			User map[string]any `json:"user"`
		} `json:"identities"`
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return im.Identity{}, fmt.Errorf("auth status is not JSON: %w", err)
	}
	u := s.Identities.User
	id := im.Identity{ExpiresMs: expiryOf(u)}
	id.SignedIn, _ = u["available"].(bool)
	id.Note, _ = u["message"].(string)
	return id, nil
}
