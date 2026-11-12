package bot

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
)

//go:embed guide.tmpl
var builtinGuide string

// emptyAsk stands in for the question when a message only @-mentions the bot.
const emptyAsk = "(The message has no text of its own. Look at the context and any attachments, " +
	"say what they show, and point out anything that needs attention.)"

var (
	reAtElement = regexp.MustCompile(`<at[^>]*>[^<]*</at>`)
	reImageRef  = regexp.MustCompile(`!\[[^\]]*\]\(img_[A-Za-z0-9_\-]+\)`)
)

// questionOf removes mentions and inline image references from a message.
func questionOf(m im.Message) string {
	t := reAtElement.ReplaceAllString(m.Text, "")
	for _, x := range m.Mentions {
		if x.Key != "" {
			t = strings.ReplaceAll(t, x.Key, "")
		}
		if x.Name != "" {
			t = strings.ReplaceAll(t, "@"+x.Name, "")
		}
	}
	t = strings.TrimSpace(reImageRef.ReplaceAllString(t, ""))
	if t == "" {
		return emptyAsk
	}
	return t
}

// oneLine collapses whitespace and shortens s to n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// isWord reports whether text is one of words (case-insensitive, trimmed).
func isWord(words []string, text string) bool {
	t := strings.TrimSpace(text)
	for _, w := range words {
		if w = strings.TrimSpace(w); w != "" && strings.EqualFold(t, w) {
			return true
		}
	}
	return false
}

type guideData struct {
	Act    bool
	Marker string
	Asker  string
	Thread bool
}

// guide renders the appended system prompt for one run.
func (w *Worker) guide(act bool, m im.Message) (string, error) {
	src := builtinGuide
	if p := w.deps.Cfg.Claude.GuideFile; p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("guide file: %w", err)
		}
		src = string(raw)
	}
	tpl, err := template.New("guide").Parse(src)
	if err != nil {
		return "", fmt.Errorf("guide file: %w", err)
	}
	var b bytes.Buffer
	err = tpl.Execute(&b, guideData{Act: act, Marker: w.deps.Cfg.Approval.Marker, Asker: author(m), Thread: m.InThread})
	return b.String(), err
}

func author(m im.Message) string {
	if m.SenderName != "" {
		return m.SenderName
	}
	return m.SenderID
}

func stamp(ms int64) string {
	if ms == 0 {
		return "unknown"
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}

// prompt assembles the user prompt from tagged blocks:
// <context>, <question> and, for approved runs, <approved_changes>.
func (w *Worker) prompt(ctx context.Context, t task, changes []string) string {
	var b strings.Builder
	if earlier := w.context(ctx, t.msg); len(earlier) > 0 {
		fmt.Fprintf(&b, "<context surface=%q note=\"earlier messages, oldest first; background only\">\n", surface(t.msg))
		for _, m := range earlier {
			w.writeMessage(ctx, &b, m)
		}
		b.WriteString("</context>\n\n")
	}
	fmt.Fprintf(&b, "<question from=%q at=%q>\n%s\n", author(t.msg), stamp(t.msg.CreateMs), html.EscapeString(t.question))
	for _, line := range w.images(ctx, t.msg) {
		b.WriteString(line + "\n")
	}
	b.WriteString("</question>\n")
	if len(changes) > 0 {
		b.WriteString("\n<approved_changes>\n")
		for _, c := range changes {
			fmt.Fprintf(&b, "<change>%s</change>\n", html.EscapeString(c))
		}
		b.WriteString("</approved_changes>\n")
	}
	return b.String()
}

func surface(m im.Message) string {
	if m.InThread {
		return "thread"
	}
	return "main chat"
}

func (w *Worker) writeMessage(ctx context.Context, b *strings.Builder, m im.Message) {
	bot := ""
	if m.SenderIsBot {
		bot = ` bot="yes"`
	}
	fmt.Fprintf(b, "<message from=%q at=%q%s>\n%s\n", author(m), stamp(m.CreateMs), bot, html.EscapeString(strings.TrimSpace(m.Text)))
	for _, line := range w.images(ctx, m) {
		b.WriteString(line + "\n")
	}
	b.WriteString("</message>\n")
}

// images downloads a message's images into the data directory and returns
// one tag per image: a readable file, or the reason it is missing.
func (w *Worker) images(ctx context.Context, m im.Message) []string {
	var out []string
	dir := filepath.Join(w.deps.Cfg.DataDir, "images", fileSafe(w.Chat().Name))
	for _, key := range m.ImageKeys {
		p, err := w.deps.Reader.FetchImage(ctx, m.ID, key, dir)
		if err != nil {
			w.log.Warn("image download failed", "msg_id", m.ID, "key", key, "err", err)
			out = append(out, fmt.Sprintf("<image key=%q missing=\"download failed\"/>", key))
			continue
		}
		out = append(out, fmt.Sprintf("<image path=%q hint=\"open this file with the Read tool to see it\"/>", p))
	}
	return out
}
