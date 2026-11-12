package feishu

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
)

// Doer is the subset of *http.Client used by the webhook sender.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Webhook posts to the main chat surface via a custom-bot webhook. It cannot
// learn message ids, edit messages or post into threads.
type Webhook struct {
	URL     string
	Secret  string // optional signing secret
	HTTP    Doer
	Timeout time.Duration // used when HTTP is nil
	Now     func() time.Time
}

var _ im.Broadcaster = (*Webhook)(nil)

// PostCard posts an interactive card (several when it is oversized).
func (w *Webhook) PostCard(ctx context.Context, c im.Card) error {
	for _, payload := range Render(c) {
		if err := w.post(ctx, map[string]any{"msg_type": "interactive", "card": json.RawMessage(payload)}); err != nil {
			return err
		}
	}
	return nil
}

// PostText posts a plain text message.
func (w *Webhook) PostText(ctx context.Context, text string) error {
	return w.post(ctx, map[string]any{"msg_type": "text", "content": map[string]string{"text": text}})
}

func (w *Webhook) post(ctx context.Context, body map[string]any) error {
	if w.Secret != "" {
		ts, sign := w.sign()
		body["timestamp"], body["sign"] = ts, sign
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client().Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL: it is a secret
		}
		return fmt.Errorf("webhook request: %w", err)
	}
	defer resp.Body.Close()
	return checkWebhookResponse(resp)
}

func (w *Webhook) client() Doer {
	if w.HTTP != nil {
		return w.HTTP
	}
	return &http.Client{Timeout: w.Timeout}
}

// sign implements the custom-bot signature: base64(HMAC-SHA256 keyed with
// "timestamp\nsecret" over an empty message).
func (w *Webhook) sign() (string, string) {
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	ts := strconv.FormatInt(now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(ts+"\n"+w.Secret))
	return ts, base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func checkWebhookResponse(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("webhook http %d: %s", resp.StatusCode, b)
	}
	var r struct {
		Code       *int   `json:"code"`
		StatusCode *int   `json:"StatusCode"`
		Msg        string `json:"msg"`
	}
	_ = json.Unmarshal(b, &r)
	if r.Code != nil && *r.Code != 0 {
		return fmt.Errorf("webhook code %d: %s", *r.Code, r.Msg)
	}
	if r.StatusCode != nil && *r.StatusCode != 0 {
		return fmt.Errorf("webhook status %d: %s", *r.StatusCode, b)
	}
	return nil
}
