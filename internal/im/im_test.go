package im

import (
	"testing"

	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

func TestHasMentionAndPlainText(t *testing.T) {
	m := Message{Mentions: []Mention{{ID: "a"}}}
	tu.Must(t, m.HasMention("a") && !m.HasMention("b"), "mention lookup")
	tu.Must(t, (Card{Title: "t"}).PlainText() == "t", "title only")
	got := (Card{Title: "t", Tag: "Info", Body: "b", Footer: "f"}).PlainText()
	tu.Mustf(t, got == "[Info] t\n\nb\n\nf", "flattened: %q", got)
}
