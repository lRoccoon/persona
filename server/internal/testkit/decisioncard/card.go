// Package decisioncard inspects the rendered CardKit wire payload in decision tests.
//
//persona:layer testkit
package decisioncard

import (
	"encoding/json"
	"html"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// RenderedCard represents the CardKit 2.0 JSON sent to Feishu.
type RenderedCard struct {
	Schema string `json:"schema"`
	Header *struct {
		Title struct {
			Content string `json:"content"`
		} `json:"title"`
		Template    string `json:"template"`
		TextTagList []struct {
			Tag  string `json:"tag"`
			Text struct {
				Content string `json:"content"`
			} `json:"text"`
			Color string `json:"color"`
		} `json:"text_tag_list"`
	} `json:"header"`
	Body struct {
		Elements []map[string]any `json:"elements"`
	} `json:"body"`
}

var cardFontTagRe = lazyre.New(`</?font[^>]*>`)

func VisibleCardMarkdownRunes(raw string) int {
	plain := cardFontTagRe.ReplaceAllString(raw, "")
	plain = html.UnescapeString(plain)
	return utf8.RuneCountInString(plain)
}

// AssertNoMidWordCut verifies that any ellipsis in text follows a clean word, CJK, or punctuation boundary
// rather than slicing through the middle of an ASCII word, version, or URL token.
func AssertNoMidWordCut(t *testing.T, label, text, source string) {
	t.Helper()
	plain := html.UnescapeString(cardFontTagRe.ReplaceAllString(text, ""))
	for _, line := range strings.Split(plain, "\n") {
		idx := strings.Index(line, "…")
		if idx < 0 {
			continue
		}
		prefix := line[:idx]
		if prefix == "" {
			continue
		}
		// Extract the last ASCII/Latin token right before "…".
		runes := []rune(prefix)
		end := len(runes)
		start := end
		for start > 0 && decisionformat.IsTokenRune(runes[start-1]) {
			start--
		}
		if start == end {
			continue // ended on CJK, space, or punctuation
		}
		tok := string(runes[start:end])
		// Every trailing ASCII token before "…" must exist as a complete token in source (not a truncated prefix).
		if !containsWholeToken(source, tok) {
			t.Errorf("%s appears mid-word truncated at %q in line %q", label, tok+"…", line)
		}
	}
}

func containsWholeToken(source, tok string) bool {
	if tok == "" {
		return true
	}
	sr := []rune(source)
	tr := []rune(tok)
	for i := 0; i+len(tr) <= len(sr); i++ {
		match := true
		for j := range tr {
			if unicode.ToLower(sr[i+j]) != unicode.ToLower(tr[j]) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		leftOK := i == 0 || !decisionformat.IsTokenRune(sr[i-1])
		rightOK := i+len(tr) == len(sr) || !decisionformat.IsTokenRune(sr[i+len(tr)])
		if leftOK && rightOK {
			return true
		}
	}
	return false
}

// CountFeishuCardComponents counts all Feishu Card JSON 2.0 components in a card body, matching
// botcard's recursive component counter (including collapsible_panel header title and standard_icon).
func CountFeishuCardComponents(els []any) int {
	n := 0
	for _, raw := range els {
		el, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		n++
		switch el["tag"] {
		case "table":
			rows, _ := el["rows"].([]any)
			cols, _ := el["columns"].([]any)
			n += (len(rows) + 1) * len(cols)
		case "column_set":
			cols, _ := el["columns"].([]any)
			for _, rawCol := range cols {
				col, _ := rawCol.(map[string]any)
				n++
				inner, _ := col["elements"].([]any)
				n += CountFeishuCardComponents(inner)
			}
		case "collapsible_panel":
			if hdr, ok := el["header"].(map[string]any); ok {
				if hdr["title"] != nil {
					n++
				}
				if hdr["icon"] != nil {
					n++
				}
			}
			inner, _ := el["elements"].([]any)
			n += CountFeishuCardComponents(inner)
		case "form", "interactive_container":
			inner, _ := el["elements"].([]any)
			n += CountFeishuCardComponents(inner)
		}
	}
	return n
}

// AssertStyledDecisionPanelAndCardLimits verifies Feishu Card JSON 2.0 validity: overflow invariant,
// byte limit (<= botcard.MaxBytes), component limit (<= 200), and that every collapsible_panel uses
// botcard.Panel styling (rounded grey border, padding, and right-side down-small-ccm_outlined chevron).
func AssertStyledDecisionPanelAndCardLimits(t *testing.T, cardJSON string, expectPanel bool) {
	t.Helper()
	if err := botcard.ValidateOverflowActions(cardJSON); err != nil {
		t.Fatalf("card violated overflow invariant: %v\n%s", err, cardJSON)
	}
	if len(cardJSON) > botcard.MaxBytes {
		t.Fatalf("card JSON = %d bytes, exceeds MaxBytes %d", len(cardJSON), botcard.MaxBytes)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(cardJSON), &root); err != nil {
		t.Fatalf("unmarshal card JSON: %v\n%s", err, cardJSON)
	}
	body, _ := root["body"].(map[string]any)
	els, _ := body["elements"].([]any)
	if total := CountFeishuCardComponents(els); total > 200 {
		t.Fatalf("card component count = %d, exceeds Feishu limit 200", total)
	}
	panelCount := 0
	for _, raw := range els {
		el, ok := raw.(map[string]any)
		if !ok || el["tag"] != "collapsible_panel" {
			continue
		}
		panelCount++
		hdr, _ := el["header"].(map[string]any)
		titleObj, _ := hdr["title"].(map[string]any)
		hdrTitle, _ := titleObj["content"].(string)
		// The standalone screenshot group is open; a budget-driven fallback can keep images in
		// the collapsed details panel, whose title is the details title instead.
		isShots := hdrTitle == "Visual captures" || hdrTitle == "可视化截图" || hdrTitle == "スクリーンショット"
		if exp, ok := el["expanded"].(bool); !ok || exp != isShots {
			t.Errorf("collapsible_panel %q expanded = %v, want %v", hdrTitle, el["expanded"], isShots)
		}
		border, _ := el["border"].(map[string]any)
		if border["color"] != "grey" || border["corner_radius"] != "6px" {
			t.Errorf("collapsible_panel border = %v, want color=grey corner_radius=6px", el["border"])
		}
		if pad, _ := el["padding"].(string); pad == "" {
			t.Errorf("collapsible_panel missing padding:\n%s", cardJSON)
		}
		icon, _ := hdr["icon"].(map[string]any)
		if icon["tag"] != "standard_icon" || icon["token"] != "down-small-ccm_outlined" {
			t.Errorf("collapsible_panel header.icon = %v, want standard_icon down-small-ccm_outlined", hdr["icon"])
		}
		if hdr["icon_position"] != "right" {
			t.Errorf("collapsible_panel header.icon_position = %v, want right", hdr["icon_position"])
		}
	}
	if expectPanel && panelCount == 0 {
		t.Fatalf("expected at least one styled collapsible_panel:\n%s", cardJSON)
	}
}

func InspectVisualDecisionCard(t *testing.T, raw string) (
	card RenderedCard,
	preButtonRunes int,
	preButtonBlocks []string,
	btnIdx int,
	panelIdx int,
	panelTitle string,
	panelImgKeys []string,
	panelMetricRows []map[string]any,
	panelMarkdown string,
) {
	t.Helper()
	AssertStyledDecisionPanelAndCardLimits(t, raw, true)
	if err := botcard.ValidateCardNesting(raw); err != nil {
		t.Fatalf("card violated Feishu Card JSON 2.0 nesting invariant: %v\n%s", err, raw)
	}
	if err := json.Unmarshal([]byte(raw), &card); err != nil {
		t.Fatalf("unmarshal card JSON: %v\n%s", err, raw)
	}
	btnIdx, panelIdx = -1, -1
	for i, el := range card.Body.Elements {
		tag, _ := el["tag"].(string)
		switch tag {
		case "markdown":
			content, _ := el["content"].(string)
			if btnIdx < 0 {
				preButtonRunes += VisibleCardMarkdownRunes(content)
				preButtonBlocks = append(preButtonBlocks, content)
			}
		case "img", "table":
			if btnIdx < 0 {
				t.Errorf("rich visual element %q appeared before action buttons on first screen", tag)
			}
		case "column_set":
			if btnIdx < 0 {
				btnIdx = i
			}
		case "collapsible_panel":
			panelIdx = i
			if hdr, ok := el["header"].(map[string]any); ok {
				if titleObj, ok := hdr["title"].(map[string]any); ok {
					panelTitle, _ = titleObj["content"].(string)
				}
			}
			panelEls, _ := el["elements"].([]any)
			for _, rawPE := range panelEls {
				pe, ok := rawPE.(map[string]any)
				if !ok {
					continue
				}
				switch pe["tag"] {
				case "table":
					t.Errorf("Feishu Card JSON 2.0 forbids tag=table inside collapsible_panel:\n%s", raw)
				case "img":
					if k, _ := pe["img_key"].(string); k != "" {
						panelImgKeys = append(panelImgKeys, k)
					}
				case "column_set":
					panelMetricRows = append(panelMetricRows, pe)
				case "markdown":
					if c, _ := pe["content"].(string); c != "" {
						panelMarkdown += c + "\n"
					}
				}
			}
		}
	}
	if btnIdx < 0 {
		t.Fatalf("decision card missing action button row:\n%s", raw)
	}
	if panelIdx < 0 || panelIdx <= btnIdx {
		t.Fatalf("collapsible_panel (idx=%d) must appear after action buttons (idx=%d):\n%s", panelIdx, btnIdx, raw)
	}
	return
}

func ParseCollapsiblePanels(t *testing.T, rawCard string) (RenderedCard, []string, string) {
	t.Helper()
	var card RenderedCard
	if err := json.Unmarshal([]byte(rawCard), &card); err != nil {
		t.Fatalf("unmarshal card: %v", err)
	}
	var panelTitles []string
	var panelBodies []string
	for _, el := range card.Body.Elements {
		if el["tag"] != "collapsible_panel" {
			continue
		}
		if hdr, ok := el["header"].(map[string]any); ok {
			if title, ok := hdr["title"].(map[string]any); ok {
				if content, ok := title["content"].(string); ok {
					panelTitles = append(panelTitles, content)
				}
			}
		}
		if children, ok := el["elements"].([]any); ok {
			for _, ch := range children {
				if m, ok := ch.(map[string]any); ok {
					if content, ok := m["content"].(string); ok {
						panelBodies = append(panelBodies, content)
					}
				}
			}
		}
	}
	return card, panelTitles, strings.Join(panelBodies, "\n")
}

func ExtractCollapsibleContent(t *testing.T, cardJSON string) string {
	t.Helper()
	var card RenderedCard
	if err := json.Unmarshal([]byte(cardJSON), &card); err != nil {
		t.Fatalf("unmarshal card: %v", err)
	}
	var out strings.Builder
	for _, el := range card.Body.Elements {
		if el["tag"] != "collapsible_panel" {
			continue
		}
		panelEls, _ := el["elements"].([]any)
		for _, pe := range panelEls {
			pm, _ := pe.(map[string]any)
			if c, ok := pm["content"].(string); ok {
				out.WriteString(c)
				out.WriteByte('\n')
			}
		}
	}
	return out.String()
}

func FirstBehavior(btn map[string]any) (kind, defaultURL string) {
	behs, _ := btn["behaviors"].([]any)
	if len(behs) == 0 {
		return "", ""
	}
	b, _ := behs[0].(map[string]any)
	kind, _ = b["type"].(string)
	defaultURL, _ = b["default_url"].(string)
	return kind, defaultURL
}

func CountMarkdownFences(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			n++
		}
	}
	return n
}
