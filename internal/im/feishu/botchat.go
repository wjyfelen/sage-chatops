package feishu

import (
	"context"

	"github.com/wjyfelen/sage-chatops/internal/im"
)

// BotChat posts on the main chat surface as the application bot itself. It
// is used instead of the incoming webhook when a chat has no webhook, which
// is the natural setup in long-connection mode: the same app bot that
// receives @-mention events sends the answer.
type BotChat struct {
	Client *Client
	ChatID string
}

var _ im.Broadcaster = (*BotChat)(nil)

// PostCard sends one or more cards with the app bot identity.
func (b *BotChat) PostCard(ctx context.Context, c im.Card) error {
	for _, payload := range Render(c) {
		vars := map[string]string{"group_id": b.ChatID, "card": string(payload)}
		if _, err := b.Client.do(ctx, "send_card", "", vars); err != nil {
			return err
		}
	}
	return nil
}

// PostText sends a plain text message with the app bot identity.
func (b *BotChat) PostText(ctx context.Context, text string) error {
	_, err := b.Client.do(ctx, "send_text", "", map[string]string{"group_id": b.ChatID, "text": text})
	return err
}
