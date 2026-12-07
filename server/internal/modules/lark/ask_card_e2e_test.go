package lark

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQuestionCardShowsBoundedContextViewFallbackBeforeOptions(t *testing.T) {
	fallback := "[Review](https://example.com) " + strings.Repeat("x", maxContextFallbackRunes) + " hidden-tail"
	view, err := json.Marshal(map[string]any{"fallback": fallback, "sections": []any{map[string]any{
		"items": []any{map[string]any{"type": "text", "text": "Visual-only text"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{Kind: proto.IxQuestion, ContextView: wire.ContextViewJSON(view),
		Questions: []proto.Question{{Question: "Proceed?", Options: []proto.QuestionOption{{Label: "Wait"}}}}}
	for _, multiSelect := range []bool{false, true} {
		ix.Questions[0].MultiSelect = multiSelect
		body := interactionCard(i18n.En, ix, assistantwire.AskView{}).JSON()
		summary, option := strings.Index(body, "#91;Review"), strings.Index(body, "Wait")
		if summary < 0 || option <= summary || strings.Contains(body, "[Review]") || strings.Contains(body, "hidden-tail") || strings.Contains(body, "Visual-only text") {
			t.Fatalf("multiSelect=%v: fallback was absent, unescaped, unbounded or after the options: %s", multiSelect, body)
		}
	}
}

func TestQuestionCardShowsBodyAsBoundedPlainTextBeforeOptions(t *testing.T) {
	const question = "Proceed?"
	const preview = "Draft wording"
	ix := proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{
		Question: question, BodyFormat: "markdown",
		Body: "**" + preview + "** [refer to the outline](https://example.com/hidden)\n\n" +
			strings.Repeat("\u2028\U0001F4DD", maxQuestionBodyJSONBytes/3) + " hidden-tail",
		Options: []proto.QuestionOption{{Label: "Wait", Description: "Review the risks first"}},
	}}}
	for _, multiSelect := range []bool{false, true} {
		ix.Questions[0].MultiSelect = multiSelect
		card := interactionCard(i18n.En, ix, assistantwire.AskView{}).JSON()
		q, body, option := strings.LastIndex(card, question), strings.Index(card, preview+" refer to the outline"), strings.Index(card, "Review the risks first")
		if q < 0 || body <= q || option <= body || strings.Contains(card, "hidden") ||
			!strings.Contains(card, `"tag":"div","text":{"content":"`+preview) || !strings.Contains(card, `…","tag":"plain_text"`) ||
			!utf8.ValidString(card) || len(card) > maxCardJSONBytes {
			t.Fatalf("multiSelect=%v: card did not put the bounded plain-text body between the question and options: %s", multiSelect, card)
		}
	}
}

func TestQuestionCardKeepsUnformattedBodyLiteral(t *testing.T) {
	const preview = "<at id=all></at> **literal**\nSecond line"
	ix := proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{
		{Question: "First question?", Body: preview, Options: []proto.QuestionOption{{Label: "First option"}}},
		{Question: "Second question?", Options: []proto.QuestionOption{{Label: "Second option"}}},
	}}
	card := interactionCard(i18n.En, ix, assistantwire.AskView{})
	for _, el := range card.Body.Elements {
		form, _ := el.(map[string]any)
		if form["tag"] != "form" {
			continue
		}
		elements := form["elements"].([]any)
		body, _ := elements[1].(map[string]any)
		content, _ := body["text"].(map[string]any)
		if elements[0].(map[string]any)["content"] != "First question?" || body["tag"] != "div" ||
			content["tag"] != "plain_text" || content["content"] != preview || elements[2].(map[string]any)["name"] != "q0" {
			t.Fatalf("form did not place the literal text preview before its select field: %s", card.JSON())
		}
		return
	}
	t.Fatalf("card lost its form: %s", card.JSON())
}

// A blocked screen of any size stays a card with its answer buttons: the laid-out screen and the folded raw panel
// together cannot push it past what Feishu takes (safeCard would drop the card for a "too long" one instead).
func TestScreenCardStaysWithinFeishuLimit(t *testing.T) {
	screens := map[string]string{
		"u2028": "A" + strings.Repeat(" ", 2400) + "Z",
		"cjk":   strings.Repeat("中", 2400),
		"hash":  strings.Repeat("#", 2400),
		"rules": strings.Repeat(strings.Repeat("-", 16)+"\n", 2400),
		"long":  strings.Repeat("word ", 100000),
	}
	l := i18n.En
	for name, scr := range screens {
		ix := proto.Interaction{ID: "ix_" + name, Kind: proto.IxScreen, Screen: scr}
		c := interactionCard(l, ix, assistantwire.AskView{Agent: "a", Machine: "box"})

		var card map[string]any
		if err := json.Unmarshal([]byte(c.JSON()), &card); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := len(c.JSON()); n > maxCardJSONBytes {
			t.Fatalf("%s: card is %d bytes, over %d (safeCard would drop it)", name, n, maxCardJSONBytes)
		}
		body := c.JSON()
		for _, want := range []string{"enter", "esc", "screen_text"} { // Enter, Esc, and the typed-answer form
			if !strings.Contains(body, want) {
				t.Fatalf("%s: the card lost its %q control: %s", name, want, body[:min(len(body), 200)])
			}
		}
	}
}

// A parsed dialog card keeps its question, options and form — the screen layout must not swallow it.
func TestDialogCardKeepsItsContent(t *testing.T) {
	ix := proto.Interaction{ID: "ix_d", Kind: proto.IxScreen, Secret: false,
		Dialog: &dialogwire.Dialog{Detail: "git status", Question: "Run?",
			Options: []dialogwire.Option{{Key: "1", Label: "Yes"}}}}
	c := interactionCard(i18n.En, ix, assistantwire.AskView{Agent: "a", Machine: "box"})
	body := c.JSON()
	for _, want := range []string{"git status", "Run?", "Yes", "screen_text"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dialog card lost %q", want)
		}
	}
}

// A screen whose raw panel alone is huge, plus a URL that eats the room, still keeps its buttons.
func TestScreenCardHugeRawKeepsButtons(t *testing.T) {
	ix := proto.Interaction{ID: "ix_r", Kind: proto.IxScreen, Screen: strings.Repeat("\u2028", 2500)}
	v := assistantwire.AskView{Agent: "a", Machine: "box", OpenLabel: "Open", OpenURL: "https://example.com/" + strings.Repeat("a", 2500)}
	c := interactionCard(i18n.En, ix, v)
	if n := len(c.JSON()); n > maxCardJSONBytes {
		t.Fatalf("card is %d bytes", n)
	}
	for _, want := range []string{"enter", "esc", "screen_text"} {
		if !strings.Contains(c.JSON(), want) {
			t.Fatalf("huge-raw card lost %q", want)
		}
	}
}
