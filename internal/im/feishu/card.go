package feishu

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
)

// Size budget of one card payload. Main-chat cards are posted through the
// custom-bot webhook, whose public documentation caps the request body at
// 20 KB ("请求体的数据大小不能超过 20 KB",
// https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot).
// Thread cards go through the reply API, which allows 30 KB for card content
// (https://open.feishu.cn/document/server-docs/im-v1/message/reply), so the
// webhook limit is the binding one. "KB" is read as 1000 bytes to stay on
// the safe side, and envelopeReserve covers the webhook wrapper
// {"msg_type","card","timestamp","sign"} (about 120 bytes) with room to spare.
// The reply API carries the card as an escaped string; with ordinary text
// that adds well under the 10 KB gap between the two limits (estimate, not
// measured against the API).
const (
	webhookBodyLimit = 20 * 1000
	envelopeReserve  = 512
	cardByteBudget   = webhookBodyLimit - envelopeReserve
)

// Layout constants.
const (
	titleRunes = 48
	foldRunes  = 1200
	trimNote   = "\n\n_(cut here: the card size limit was reached)_"
)

// palette maps a tone to the header template and the status tag colour.
var palette = map[im.Tone]string{
	im.ToneAnswer:   "green",
	im.ToneApproval: "yellow",
	im.ToneFailure:  "carmine",
	im.ToneInfo:     "indigo",
}

var reSection = regexp.MustCompile(`^#{2,3}[ \t]+(\S.*)$`)

type node = map[string]any

// Render turns a card into one or more card JSON payloads (schema 2.0).
//
// Layout: the mention and the text before the first "##"/"###" heading form
// the opening block. Every heading starts a section, drawn as a grey
// column_set whose first line is the heading in heading-size plain text with
// the section text below it; a section longer than foldRunes becomes a
// collapsed panel titled with the heading instead. The footer is small print.
// When the payload would exceed cardByteBudget the blocks are spread over
// several cards whose titles end in " · i/n"; a single oversized block is cut.
func Render(c im.Card) [][]byte {
	pages := paginate(c, layout(c))
	out := make([][]byte, 0, len(pages))
	for i, p := range pages {
		title := c.Title
		if len(pages) > 1 {
			title = fmt.Sprintf("%s · %d/%d", c.Title, i+1, len(pages))
		}
		out = append(out, encode(c, title, p))
	}
	return out
}

type blockKind int

const (
	textBlock blockKind = iota
	sectionBlock
	foldedBlock
	footerBlock
)

// block is one body element before it is turned into card JSON; keeping the
// text apart from the JSON shape lets fit cut any kind the same way.
type block struct {
	kind    blockKind
	heading string
	body    string
}

func layout(c im.Card) []block {
	lead, sections := splitSections(c.Body)
	if c.Mention != "" {
		lead = strings.TrimSpace(fmt.Sprintf("<at id=%s></at> %s", c.Mention, lead))
	}
	var blocks []block
	if lead != "" {
		blocks = append(blocks, block{kind: textBlock, body: lead})
	}
	for _, s := range sections {
		kind := sectionBlock
		if utf8.RuneCountInString(s.body) > foldRunes {
			kind = foldedBlock
		}
		blocks = append(blocks, block{kind: kind, heading: s.heading, body: s.body})
	}
	if c.Footer != "" {
		blocks = append(blocks, block{kind: footerBlock, body: c.Footer})
	}
	return blocks
}

type section struct{ heading, body string }

// splitSections returns the text before the first heading and the sections.
// Lines inside fenced code blocks are never treated as headings.
func splitSections(md string) (string, []section) {
	var lead []string
	var secs []section
	var cur []string
	inFence := false
	flush := func() {
		if len(secs) > 0 {
			secs[len(secs)-1].body = strings.TrimSpace(strings.Join(cur, "\n"))
		} else {
			lead = cur
		}
		cur = nil
	}
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
		}
		if m := reSection.FindStringSubmatch(line); m != nil && !inFence {
			flush()
			secs = append(secs, section{heading: strings.TrimSpace(m[1])})
			continue
		}
		cur = append(cur, line)
	}
	flush()
	return strings.TrimSpace(strings.Join(lead, "\n")), secs
}

func (b block) node() node {
	switch b.kind {
	case sectionBlock:
		inner := []node{plain(b.heading, "heading")}
		if b.body != "" {
			inner = append(inner, markdown(b.body))
		}
		return node{
			"tag": "column_set", "background_style": "grey", "horizontal_spacing": "default",
			"columns": []node{{"tag": "column", "width": "weighted", "weight": 1, "elements": inner}},
		}
	case foldedBlock:
		return node{
			"tag": "collapsible_panel", "expanded": false,
			"header":   node{"title": node{"tag": "plain_text", "content": b.heading}},
			"elements": []node{markdown(b.body)},
		}
	case footerBlock:
		n := markdown(b.body)
		n["text_size"] = "notation"
		return n
	}
	return markdown(b.body)
}

func markdown(s string) node { return node{"tag": "markdown", "content": s} }

func plain(s, size string) node {
	return node{"tag": "div", "text": node{"tag": "plain_text", "content": s, "text_size": size}}
}

func shortTitle(s string) string {
	if utf8.RuneCountInString(s) <= titleRunes {
		return s
	}
	return string([]rune(s)[:titleRunes-1]) + "…"
}

func encode(c im.Card, title string, blocks []block) []byte {
	colour := palette[c.Tone]
	if colour == "" {
		colour = "grey"
	}
	header := node{
		"title":    node{"tag": "plain_text", "content": shortTitle(title)},
		"template": colour,
	}
	if c.Tag != "" {
		header["text_tag_list"] = []node{{
			"tag": "text_tag", "color": colour,
			"text": node{"tag": "plain_text", "content": c.Tag},
		}}
	}
	if c.Subtitle != "" {
		header["subtitle"] = node{"tag": "plain_text", "content": c.Subtitle}
	}
	elements := make([]node, 0, len(blocks))
	for _, b := range blocks {
		elements = append(elements, b.node())
	}
	doc := node{"schema": "2.0", "header": header, "body": node{"elements": elements}}
	raw, _ := json.Marshal(doc)
	return raw
}

// size is the encoded size of b plus the separating comma.
func (b block) size() int {
	raw, _ := json.Marshal(b.node())
	return len(raw) + 1
}

// paginate groups blocks into pages that fit the budget.
func paginate(c im.Card, blocks []block) [][]block {
	room := cardByteBudget - len(encode(c, c.Title+" · 00/00", nil))
	var pages [][]block
	var page []block
	used := 0
	for _, b := range blocks {
		b = fit(b, room)
		n := b.size()
		if used+n > room && len(page) > 0 {
			pages, page, used = append(pages, page), nil, 0
		}
		page = append(page, b)
		used += n
	}
	if len(page) > 0 || len(pages) == 0 {
		pages = append(pages, page)
	}
	return pages
}

// fit shortens the text of b until it stays within room bytes; JSON escaping
// can make one cut fall short, hence the loop.
func fit(b block, room int) block {
	for over := b.size() - room; over > 0; over = b.size() - room {
		keep := len(b.body) - over - len(trimNote) - 96
		if keep < 0 {
			keep = 0
		}
		for keep > 0 && !utf8.RuneStart(b.body[keep]) {
			keep--
		}
		b.body = b.body[:keep] + trimNote
		if keep == 0 { // only the heading is left to shorten
			b.heading = shortTitle(b.heading)
			return b
		}
	}
	return b
}
