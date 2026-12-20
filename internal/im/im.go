// Package im is the contract between the bot core and a chat platform. An
// adapter (see im/feishu) reads messages, reacts, replies inside threads and
// posts on the main chat surface.
package im

import (
	"context"
	"strings"
)

// Mention is one @-mention inside a message.
type Mention struct {
	ID   string // member id
	Key  string // placeholder used in the text, if any
	Name string
}

// Message is the platform-neutral view of one chat message.
type Message struct {
	ID          string
	GroupID     string
	ThreadID    string // set for thread replies (and thread roots with replies)
	InThread    bool   // true for replies inside a thread
	SenderID    string
	SenderName  string
	SenderIsBot bool
	Kind        string // platform message type
	Text        string // readable text (cards flattened, forwards expanded)
	Mentions    []Mention
	ImageKeys   []string
	CreateMs    int64 // unix milliseconds
}

// HasMention reports whether the message @-mentions member id.
func (m Message) HasMention(id string) bool {
	for _, x := range m.Mentions {
		if x.ID == id {
			return true
		}
	}
	return false
}

// Tone is the outcome a card stands for; adapters map it to a colour.
type Tone string

// Card tones.
const (
	ToneAnswer   Tone = "answer"
	ToneApproval Tone = "approval"
	ToneFailure  Tone = "failure"
	ToneInfo     Tone = "info"
)

// Card is a platform-neutral rich message.
type Card struct {
	Title    string
	Tag      string // short status label shown next to the title
	Tone     Tone
	Subtitle string
	Mention  string // member to @ at the top of the body
	Body     string // Markdown; "##"/"###" lines start sections
	Footer   string
}

// PlainText flattens the card for text-only fallbacks.
func (c Card) PlainText() string {
	head := c.Title
	if c.Tag != "" {
		head = "[" + c.Tag + "] " + head
	}
	var parts []string
	for _, p := range []string{head, c.Body, c.Footer} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n\n")
}

// Reader reads chat messages with the operator's identity.
type Reader interface {
	// Recent returns messages created at or after sinceMs, oldest first,
	// with thread replies flattened in.
	Recent(ctx context.Context, groupID string, sinceMs int64) ([]Message, error)
	// Earlier returns up to n messages created at or before untilMs, oldest first.
	Earlier(ctx context.Context, groupID string, untilMs int64, n int) ([]Message, error)
	// Thread returns a thread's root and replies, oldest first.
	Thread(ctx context.Context, threadID string) ([]Message, error)
	// FetchImage saves an image resource under dir and returns the file path.
	FetchImage(ctx context.Context, messageID, key, dir string) (string, error)
}

// WindowReader is an optional extension of Reader. The event-mode safety poll
// calls Window to re-read a recent time window by paging through results
// (the normal Recent call is one page from the cursor). Adapters that do not
// implement it fall back to Recent with a window start.
type WindowReader interface {
	Window(ctx context.Context, groupID string, sinceMs int64) ([]Message, error)
}

// Actor writes with the operator's identity: reactions and thread replies.
type Actor interface {
	React(ctx context.Context, messageID, emoji string) error
	ThreadCard(ctx context.Context, messageID string, c Card) error
	ThreadText(ctx context.Context, messageID, text string) error
}

// Broadcaster posts on the main chat surface (for example via a webhook).
type Broadcaster interface {
	PostCard(ctx context.Context, c Card) error
	PostText(ctx context.Context, text string) error
}

// Identity is the state of the operator identity used for reading.
type Identity struct {
	SignedIn  bool
	ExpiresMs int64 // 0 when unknown
	Note      string
}

// Auth reports the operator identity.
type Auth interface {
	Identity(ctx context.Context) (Identity, error)
}

// EventSource pushes chat messages as they arrive instead of the bot asking
// for them on a timer. Run blocks until ctx is done; adapters are expected
// to keep retrying their transport themselves, so an error return is a last
// resort signal rather than a normal disconnect.
type EventSource interface {
	Run(ctx context.Context, deliver func(Message)) error
}
