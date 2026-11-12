package feishu

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

type cardJSON struct {
	Schema string         `json:"schema"`
	Config map[string]any `json:"config"`
	Header struct {
		Title    struct{ Content string }  `json:"title"`
		Subtitle *struct{ Content string } `json:"subtitle"`
		Template string                    `json:"template"`
		Tags     []struct {
			Color string
			Text  struct{ Content string }
		} `json:"text_tag_list"`
	} `json:"header"`
	Body struct {
		Elements []map[string]any `json:"elements"`
	} `json:"body"`
}

func parseCard(t *testing.T, b []byte) cardJSON {
	t.Helper()
	var c cardJSON
	tu.Must(t, json.Unmarshal(b, &c) == nil, "card is not JSON")
	return c
}

func shape(c cardJSON) string {
	var parts []string
	for _, e := range c.Body.Elements {
		s := e["tag"].(string)
		if ts, ok := e["text_size"].(string); ok {
			s += ":" + ts
		}
		if open, ok := e["expanded"].(bool); ok && !open {
			s += ":folded"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ",")
}

func TestRenderLayout(t *testing.T) {
	long := strings.Repeat("detail ", 300)
	body := "Short lead.\n\n## Findings\nAll good.\n\n## Raw data\n" + long + "\n```\n## not a heading inside code\n```"
	out := Render(im.Card{Title: "Why?", Tag: "Answer", Tone: im.ToneAnswer, Subtitle: "relay label",
		Mention: "ou_x", Body: body, Footer: "12s · default"})
	tu.Mustf(t, len(out) == 1, "one card expected, got %d", len(out))
	c := parseCard(t, out[0])
	tu.Must(t, c.Schema == "2.0" && c.Config == nil, "schema 2.0 without a config block")
	tu.Mustf(t, c.Header.Template == "green" && c.Header.Tags[0].Text.Content == "Answer" && c.Header.Tags[0].Color == "green", "header: %+v", c.Header)
	tu.Must(t, c.Header.Subtitle != nil && c.Header.Subtitle.Content == "relay label", "subtitle")
	tu.Mustf(t, shape(c) == "markdown,column_set,collapsible_panel:folded,markdown:notation", "shape %s", shape(c))
	tu.Mustf(t, c.Body.Elements[0]["content"] == "<at id=ou_x></at> Short lead.", "lead: %v", c.Body.Elements[0]["content"])
	col := c.Body.Elements[1]["columns"].([]any)[0].(map[string]any)["elements"].([]any)
	heading := col[0].(map[string]any)["text"].(map[string]any)
	tu.Mustf(t, heading["content"] == "Findings" && heading["tag"] == "plain_text" && heading["text_size"] == "heading", "section heading: %v", heading)
	tu.Mustf(t, col[1].(map[string]any)["content"] == "All good.", "section body: %v", col[1])
	tu.Mustf(t, !strings.Contains(string(out[0]), "**Findings**"), "no bold-line headings")
	panelTitle := c.Body.Elements[2]["header"].(map[string]any)["title"].(map[string]any)
	tu.Mustf(t, panelTitle["content"] == "Raw data" && panelTitle["tag"] == "plain_text", "panel title: %v", panelTitle)
	inner := c.Body.Elements[2]["elements"].([]any)[0].(map[string]any)["content"].(string)
	tu.Must(t, strings.Contains(inner, "## not a heading inside code"), "heading inside a fence must stay in the section")
	empty := parseCard(t, Render(im.Card{Title: "e", Body: "## Only a heading"})[0])
	only := empty.Body.Elements[0]["columns"].([]any)[0].(map[string]any)["elements"].([]any)
	tu.Must(t, len(only) == 1, "a section without text has only its heading")
}

func TestRenderTitlesAndTones(t *testing.T) {
	c := parseCard(t, Render(im.Card{Title: strings.Repeat("t", 100), Tone: "other"})[0])
	tu.Mustf(t, len([]rune(c.Header.Title.Content)) == titleRunes && strings.HasSuffix(c.Header.Title.Content, "…"), "title %q", c.Header.Title.Content)
	tu.Must(t, c.Header.Template == "grey" && len(c.Body.Elements) == 0 && c.Header.Tags == nil, "unknown tone / empty body")
	for tone, colour := range palette {
		tu.Must(t, parseCard(t, Render(im.Card{Title: "x", Tone: tone})[0]).Header.Template == colour, tone)
	}
	c = parseCard(t, Render(im.Card{Title: "x", Mention: "ou_y"})[0])
	tu.Must(t, c.Body.Elements[0]["content"] == "<at id=ou_y></at>", "mention without lead")
}

func TestRenderPagesAndCuts(t *testing.T) {
	var secs []string
	for i := 0; i < 40; i++ {
		secs = append(secs, "## part\n"+strings.Repeat("w", 1100))
	}
	out := Render(im.Card{Title: "big", Tone: im.ToneAnswer, Body: strings.Join(secs, "\n")})
	tu.Mustf(t, len(out) >= 2, "want several pages, got %d", len(out))
	for _, b := range out {
		tu.Mustf(t, len(b) <= cardByteBudget, "page too large: %d", len(b))
	}
	tu.Must(t, strings.HasSuffix(parseCard(t, out[1]).Header.Title.Content, " · 2/"+itoa(len(out))), "page title")
	huge := Render(im.Card{Title: "huge", Body: strings.Repeat("<", 30000)})
	tu.Mustf(t, len(huge) == 1 && len(huge[0]) <= cardByteBudget && strings.Contains(string(huge[0]), "card size limit"), "lead cut: %d", len(huge[0]))
	panel := Render(im.Card{Title: "p", Body: "## big\n" + strings.Repeat("中", 30000)})
	tu.Must(t, len(panel) == 1 && len(panel[0]) <= cardByteBudget, "panel cut")
	heading := Render(im.Card{Title: "h", Body: "## " + strings.Repeat("h", 30000) + "\nx"})
	tu.Must(t, len(heading) == 1 && len(heading[0]) <= cardByteBudget, "oversized heading is shortened")
	tu.Must(t, cardByteBudget < webhookBodyLimit, "budget leaves room for the webhook envelope")
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }
