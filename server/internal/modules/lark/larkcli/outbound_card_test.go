package larkcli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func decodeTestCard(t *testing.T, raw string) map[string]any {
	t.Helper()
	var card map[string]any
	if err := json.Unmarshal([]byte(raw), &card); err != nil {
		t.Fatalf("invalid card JSON: %v\nraw: %s", err, raw)
	}
	return card
}

func cardElements(t *testing.T, card map[string]any) []map[string]any {
	t.Helper()
	body, ok := card["body"].(map[string]any)
	if !ok {
		t.Fatalf("missing card body: %#v", card)
	}
	rawEls, ok := body["elements"].([]any)
	if !ok {
		t.Fatalf("missing body.elements: %#v", body)
	}
	out := make([]map[string]any, 0, len(rawEls))
	for _, el := range rawEls {
		m, ok := el.(map[string]any)
		if !ok {
			t.Fatalf("non-object element: %#v", el)
		}
		out = append(out, m)
	}
	return out
}

func TestShouldRenderOutboundCard(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"plain short greeting", "hello", false},
		{"plain multi-line chat", "Line one\nLine two\nLine three", false},
		{"bare hyphen", "-", false},
		{"bare hash", "#", false},
		{"bare thematic break", "---", false},
		{"bare blockquote marker", "> ", false},
		{"plain text with bare url", "See https://example.com/status for details", false},
		{"shell globs with single star", "Check foo*.go and bar*.go", false},
		{"plain mention text", `<at user_id="ou_synthetic_1">Alice</at> please check`, false},
		{"leading mentions with h1 and plain paragraph", `<at user_id="ou_synthetic_1">Alice</at> <at user_id="ou_synthetic_2">Bob</at> # AI News v2` + "\n\nSummary paragraph without other markdown.", true},
		{"atx heading", "# Daily Summary\nAll green.", true},
		{"fenced code block", "```go\nfmt.Println(1)\n```", true},
		{"bullet list", "- Item A\n- Item B", true},
		{"ordered list", "1. First\n2. Second", true},
		{"blockquote", "> Important note", true},
		{"bold emphasis", "Status: **healthy**", true},
		{"cjk punctuation broken bold", "**空数据边界：**当前全部通过", true}, // i18n-ignore: CJK bold fixture
		{"inline code", "Run `go test ./...` locally", true},
		{"markdown link", "Review [PR #1](https://example.com/pr/1)", true},
		{"strikethrough", "Old ~~deprecated~~ path", true},
		{"gfm table", "| Name | State |\n| --- | --- |\n| api | ok |", true},
		{"thematic break with prose", "Part 1\n\n---\n\nPart 2", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgType, content, err := marshalOutboundMessage("bot", tc.text)
			if err != nil {
				t.Fatalf("marshalOutboundMessage err = %v", err)
			}
			gotCard := msgType == "interactive"
			if gotCard != tc.want {
				t.Fatalf("msgType = %q (want card=%v), content = %s", msgType, tc.want, content)
			}
			if !gotCard && !strings.HasPrefix(content, `{"text":`) {
				t.Fatalf("plain fallback content = %q", content)
			}
		})
	}
}

func TestMarshalOutboundMessageUserIdentityAlwaysPlainText(t *testing.T) {
	md := "# Daily Report\n\n- **Status:** green\n- Link: [docs](https://example.com)"
	msgType, content, err := marshalOutboundMessage("user", md)
	if err != nil {
		t.Fatalf("marshalOutboundMessage(user) err = %v", err)
	}
	if msgType != "text" {
		t.Fatalf("user identity msgType = %q, want text", msgType)
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		t.Fatalf("invalid text JSON: %v", err)
	}
	if payload.Text != md {
		t.Fatalf("user text mismatch: got %q, want %q", payload.Text, md)
	}
}

func TestRenderOutboundCardSkeletonAndHeadingPromotion(t *testing.T) {
	md := strings.Join([]string{
		"# Weekly Digest",
		"Intro paragraph with **bold** text.",
		"## Highlights",
		"- Shipped card rendering",
		"### Details",
		"More context here.",
		"#### **Already Bold Subheading**",
		"Trailing line.",
	}, "\n")

	raw, ok := renderOutboundCard(md, nil)
	if !ok {
		t.Fatal("renderOutboundCard returned ok=false, want true")
	}
	card := decodeTestCard(t, raw)

	if card["schema"] != "2.0" {
		t.Fatalf("schema = %v, want 2.0", card["schema"])
	}
	if _, hasHeader := card["header"]; hasHeader {
		t.Fatalf("minimalist card must omit colored header, got %#v", card["header"])
	}
	cfg, ok := card["config"].(map[string]any)
	if !ok || cfg["update_multi"] != true || cfg["width_mode"] != "fill" {
		t.Fatalf("config = %#v, want update_multi=true width_mode=fill", card["config"])
	}
	body := card["body"].(map[string]any)
	if body["direction"] != "vertical" {
		t.Fatalf("body.direction = %v, want vertical", body["direction"])
	}

	els := cardElements(t, card)
	if len(els) != 4 {
		t.Fatalf("len(elements) = %d, want 4: %#v", len(els), els)
	}
	if els[0]["tag"] != "markdown" || els[0]["text_size"] != "heading-2" || els[0]["content"] != "Weekly Digest" {
		t.Fatalf("element[0] = %#v", els[0])
	}
	if els[1]["tag"] != "markdown" || els[1]["content"] != "Intro paragraph with **bold** text." {
		t.Fatalf("element[1] = %#v", els[1])
	}
	if els[2]["tag"] != "markdown" || els[2]["text_size"] != "heading-2" || els[2]["content"] != "Highlights" {
		t.Fatalf("element[2] = %#v", els[2])
	}
	body3, _ := els[3]["content"].(string)
	if !strings.Contains(body3, "- Shipped card rendering") ||
		!strings.Contains(body3, "**Details**") ||
		!strings.Contains(body3, "**Already Bold Subheading**") ||
		strings.Contains(body3, "****") {
		t.Fatalf("element[3] content = %q", body3)
	}
	// No mentions and no metadata -> no orphan hr or footer.
	for _, el := range els {
		if el["tag"] == "hr" || el["text_size"] == "notation" {
			t.Fatalf("unexpected footer element when mentions/meta are absent: %#v", el)
		}
	}
}

func TestRenderOutboundCardPromotedHeadingCap(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 8; i++ {
		b.WriteString("## Section ")
		b.WriteByte(byte('0' + i))
		b.WriteString("\nParagraph ")
		b.WriteByte(byte('0' + i))
		b.WriteString(".\n\n")
	}
	raw, ok := renderOutboundCard(b.String(), nil)
	if !ok {
		t.Fatal("renderOutboundCard returned ok=false")
	}
	els := cardElements(t, decodeTestCard(t, raw))
	promoted := 0
	for _, el := range els {
		if el["text_size"] == "heading-2" {
			promoted++
		}
	}
	if promoted != maxPromotedCardHeadings {
		t.Fatalf("promoted headings = %d, want %d", promoted, maxPromotedCardHeadings)
	}
	lastContent, _ := els[len(els)-1]["content"].(string)
	if !strings.Contains(lastContent, "**Section 7**") || !strings.Contains(lastContent, "**Section 8**") {
		t.Fatalf("overflow headings should degrade to bold, got %q", lastContent)
	}
}

func TestRepairCardStrongPunctuation(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "cjk trailing colon inside bold",
			in:   "**空数据边界：**当前全部通过", // i18n-ignore: CJK bold fixture
			want: "**空数据边界**：当前全部通过", // i18n-ignore: CJK bold fixture
		},
		{
			name: "cjk both leading and trailing parens inside bold",
			in:   "说明**（重要）**后面继续", // i18n-ignore: CJK bold fixture
			want: "说明（**重要**）后面继续", // i18n-ignore: CJK bold fixture
		},
		{
			name: "ascii closing paren next to letter",
			in:   "**Title (12-05)**text",
			want: "**Title (12-05**)text",
		},
		{
			name: "multiple pairs on one line",
			in:   "**原因：**超时；**结论：**重试", // i18n-ignore: CJK bold fixture
			want: "**原因**：超时；**结论**：重试", // i18n-ignore: CJK bold fixture
		},
		{
			name: "already valid bold stays unchanged",
			in:   "**Label:** text and **粗体** 正文", // i18n-ignore: CJK bold fixture
			want: "**Label:** text and **粗体** 正文", // i18n-ignore: CJK bold fixture
		},
		{
			name: "inline code inside bold preserves code span",
			in:   "**用 `go test`：**已通过", // i18n-ignore: CJK bold fixture
			want: "**用 `go test`**：已通过", // i18n-ignore: CJK bold fixture
		},
		{
			name: "fenced code block stays untouched",
			in:   "```\n**空数据边界：**当前\n```", // i18n-ignore: CJK bold fixture
			want: "```\n**空数据边界：**当前\n```", // i18n-ignore: CJK bold fixture
		},
		{
			name: "inline code span stays untouched",
			in:   "Use `**空数据边界：**当前` literally", // i18n-ignore: CJK bold fixture
			want: "Use `**空数据边界：**当前` literally", // i18n-ignore: CJK bold fixture
		},
		{
			name: "bold inside link text stays untouched",
			in:   "[**空数据边界：**当前](https://example.com)", // i18n-ignore: CJK bold fixture
			want: "[**空数据边界：**当前](https://example.com)", // i18n-ignore: CJK bold fixture
		},
		{
			name: "escaped punctuation stays untouched",
			in:   `**a\:**b`,
			want: `**a\:**b`,
		},
		{
			name: "bare url stays untouched",
			in:   "https://example.com/**a:**b",
			want: "https://example.com/**a:**b",
		},
		{
			name: "single emphasis stays untouched",
			in:   "foo *bar* baz",
			want: "foo *bar* baz",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := repairCardStrongPunctuation(tc.in)
			if got != tc.want {
				t.Fatalf("repairCardStrongPunctuation(%q)\ngot:  %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderOutboundCardMentionsAndFooter(t *testing.T) {
	md := strings.Join([]string{
		`<at user_id="ou_synthetic_alice">Alice Chen</at> <at user_id="ou_synthetic_bob">Bob</at>`,
		"# Release Summary",
		`Owner: <at user_id="ou_synthetic_alice">Alice Chen</at> and <at user_id="ou_synthetic_rd">R&amp;D &lt;Core&gt;</at>`,
		"```",
		`<at user_id="ou_synthetic_code">Code User</at>`,
		"```",
		"Inline `<at user_id=\"ou_synthetic_inline\">Inline User</at>` stays literal.",
	}, "\n")

	raw, ok := renderOutboundCard(md, []string{"Daily Digest"})
	if !ok {
		t.Fatal("renderOutboundCard returned ok=false")
	}
	if strings.Contains(raw, `\u003c`) {
		t.Fatalf("card JSON should not HTML-escape tags: %s", raw)
	}

	els := cardElements(t, decodeTestCard(t, raw))
	if len(els) < 4 {
		t.Fatalf("expected heading + body + hr + footer, got %#v", els)
	}
	// Leading mention-only line was removed so heading comes first.
	if els[0]["text_size"] != "heading-2" || els[0]["content"] != "Release Summary" {
		t.Fatalf("element[0] = %#v, want heading-2 Release Summary", els[0])
	}
	bodyContent, _ := els[1]["content"].(string)
	if !strings.Contains(bodyContent, "Owner: @Alice Chen and @R&D &lt;Core&gt;") {
		t.Fatalf("inline mention text missing or corrupted: %q", bodyContent)
	}
	if !strings.Contains(bodyContent, `<at user_id="ou_synthetic_code">Code User</at>`) {
		t.Fatalf("fenced code mention was rewritten: %q", bodyContent)
	}
	if !strings.Contains(bodyContent, "`<at user_id=\"ou_synthetic_inline\">Inline User</at>`") {
		t.Fatalf("inline code mention was rewritten: %q", bodyContent)
	}

	hrEl := els[len(els)-2]
	footerEl := els[len(els)-1]
	if hrEl["tag"] != "hr" {
		t.Fatalf("penultimate element = %#v, want hr", hrEl)
	}
	wantFooter := "<font color='grey'>Daily Digest · <at id=ou_synthetic_alice></at> <at id=ou_synthetic_bob></at> <at id=ou_synthetic_rd></at></font>"
	if footerEl["tag"] != "markdown" || footerEl["text_size"] != "notation" || footerEl["content"] != wantFooter {
		t.Fatalf("footer = %#v\nwant content = %q", footerEl, wantFooter)
	}
	if strings.Contains(footerEl["content"].(string), "ou_synthetic_code") ||
		strings.Contains(footerEl["content"].(string), "ou_synthetic_inline") {
		t.Fatalf("code-block mention leaked into footer: %#v", footerEl)
	}
}

func TestRenderOutboundCardLeadingInlineMentionsBeforeHeadingAndProse(t *testing.T) {
	t.Run("leading mentions followed by h1 and inline prose mention", func(t *testing.T) {
		md := strings.Join([]string{
			`<at user_id="ou_1">Alice</at> <at user_id="ou_2">Bob</at> # Weekly Digest`,
			"",
			`Please ask <at user_id="ou_1">Alice</at> to review the release notes.`,
		}, "\n")

		msgType, content, err := marshalOutboundMessage("bot", md)
		if err != nil {
			t.Fatalf("marshalOutboundMessage(bot) err = %v", err)
		}
		if msgType != "interactive" {
			t.Fatalf("msgType = %q, want interactive", msgType)
		}

		els := cardElements(t, decodeTestCard(t, content))
		if len(els) != 4 {
			t.Fatalf("len(elements) = %d, want 4: %#v", len(els), els)
		}
		if els[0]["tag"] != "markdown" || els[0]["text_size"] != "heading-2" || els[0]["content"] != "Weekly Digest" {
			t.Fatalf("element[0] = %#v, want heading-2 Weekly Digest", els[0])
		}
		bodyText, _ := els[1]["content"].(string)
		if bodyText != "Please ask @Alice to review the release notes." {
			t.Fatalf("element[1] content = %q", bodyText)
		}
		if strings.Contains(bodyText, "#") || strings.Contains(bodyText, "@Bob") {
			t.Fatalf("leading mention or raw # leaked into body: %q", bodyText)
		}
		if els[2]["tag"] != "hr" {
			t.Fatalf("element[2] = %#v, want hr", els[2])
		}
		wantFooter := "<font color='grey'><at id=ou_1></at> <at id=ou_2></at></font>"
		if els[3]["tag"] != "markdown" || els[3]["text_size"] != "notation" || els[3]["content"] != wantFooter {
			t.Fatalf("footer = %#v, want content %q", els[3], wantFooter)
		}

		// --as user remains plain text with the original text untouched.
		userType, userContent, err := marshalOutboundMessage("user", md)
		if err != nil {
			t.Fatalf("marshalOutboundMessage(user) err = %v", err)
		}
		var userPayload struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(userContent), &userPayload); err != nil {
			t.Fatalf("invalid user text JSON: %v", err)
		}
		if userType != "text" || userPayload.Text != md {
			t.Fatalf("user identity send changed: (%q, %q)", userType, userPayload.Text)
		}
	})

	t.Run("leading mentions with punctuation and plain prose or list", func(t *testing.T) {
		cases := []struct {
			name     string
			in       string
			wantHead string
			wantBody string
			wantFoot string
		}{
			{
				name:     "leading mentions with colon before h2 and plain paragraph",
				in:       `<at user_id="ou_1">Alice</at>, <at user_id="ou_2">Bob</at>: ## Daily Update` + "\n\nAll checks passed.",
				wantHead: "Daily Update",
				wantBody: "All checks passed.",
				wantFoot: "<font color='grey'><at id=ou_1></at> <at id=ou_2></at></font>",
			},
			{
				name:     "leading mention with cjk colon before h1",
				in:       "\n\n  <at user_id=\"ou_1\">Alice</at>：# Release Notes\n\nPlain summary.", // i18n-ignore: CJK punctuation fixture
				wantHead: "Release Notes",
				wantBody: "Plain summary.",
				wantFoot: "<font color='grey'><at id=ou_1></at></font>",
			},
			{
				name:     "leading mention before prose with inline mention and list",
				in:       `<at user_id="ou_1">Alice</at> Please ask <at user_id="ou_2">Bob</at> to check:` + "\n- **Item:** ready",
				wantBody: "Please ask @Bob to check:\n- **Item:** ready",
				wantFoot: "<font color='grey'><at id=ou_1></at> <at id=ou_2></at></font>",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				msgType, raw, err := marshalOutboundMessage("bot", tc.in)
				if err != nil {
					t.Fatalf("marshalOutboundMessage err = %v", err)
				}
				if msgType != "interactive" {
					t.Fatalf("msgType = %q, want interactive (%s)", msgType, raw)
				}
				els := cardElements(t, decodeTestCard(t, raw))
				idx := 0
				if tc.wantHead != "" {
					if els[0]["text_size"] != "heading-2" || els[0]["content"] != tc.wantHead {
						t.Fatalf("element[0] = %#v, want heading-2 %q", els[0], tc.wantHead)
					}
					idx = 1
				}
				if els[idx]["content"] != tc.wantBody {
					t.Fatalf("body element = %#v, want %q", els[idx], tc.wantBody)
				}
				if els[idx+1]["tag"] != "hr" || els[idx+2]["content"] != tc.wantFoot {
					t.Fatalf("footer elements = %#v, want %q", els[idx+1:], tc.wantFoot)
				}
			})
		}
	})

	t.Run("non-leading second line at tag stays inline", func(t *testing.T) {
		md := "# Status\n\n<at user_id=\"ou_1\">Alice</at> is reviewing."
		msgType, raw, err := marshalOutboundMessage("bot", md)
		if err != nil {
			t.Fatalf("marshalOutboundMessage err = %v", err)
		}
		if msgType != "interactive" {
			t.Fatalf("msgType = %q, want interactive", msgType)
		}
		els := cardElements(t, decodeTestCard(t, raw))
		if els[1]["content"] != "@Alice is reviewing." {
			t.Fatalf("second-line mention was unexpectedly stripped: %#v", els[1])
		}
	})
}

func TestRenderOutboundCardTableAndCodeBlocks(t *testing.T) {
	md := strings.Join([]string{
		"## Build Matrix",
		"Summary line:",
		"```go",
		"a := 1",
		"",
		"b := 2",
		"```",
		"",
		"| **Service** | Status | Count |",
		"| :--- | :---: | ---: |",
		"| `hub` | **ok** | 12 |",
		"| `node` | ready | 3 |",
		"",
		"1. Run check:",
		"   ```sh",
		"   go test ./...",
		"   ```",
		"   Done after check.",
	}, "\n")

	raw, ok := renderOutboundCard(md, nil)
	if !ok {
		t.Fatal("renderOutboundCard returned ok=false")
	}
	els := cardElements(t, decodeTestCard(t, raw))

	var (
		hasHeading bool
		hasTable   bool
		hasCode    bool
		hasNested  bool
		hasAfter   bool
	)
	for _, el := range els {
		switch el["tag"] {
		case "markdown":
			content, _ := el["content"].(string)
			if el["text_size"] == "heading-2" && content == "Build Matrix" {
				hasHeading = true
			}
			if strings.Contains(content, "Summary line:\n\n```go\na := 1\n\nb := 2\n```") {
				hasCode = true
			}
			if content == "```sh\ngo test ./...\n```" {
				hasNested = true
			}
			if strings.Contains(content, "Done after check.") {
				hasAfter = true
			}
		case "table":
			hasTable = true
			cols := el["columns"].([]any)
			if len(cols) != 3 {
				t.Fatalf("table columns = %d, want 3", len(cols))
			}
			c0 := cols[0].(map[string]any)
			c1 := cols[1].(map[string]any)
			c2 := cols[2].(map[string]any)
			if c0["display_name"] != "Service" || c1["horizontal_align"] != "center" || c2["horizontal_align"] != "right" {
				t.Fatalf("unexpected columns: %#v", cols)
			}
			rows := el["rows"].([]any)
			if len(rows) != 2 {
				t.Fatalf("table rows = %d, want 2", len(rows))
			}
			r0 := rows[0].(map[string]any)
			if r0["c0"] != "`hub`" || r0["c1"] != "**ok**" || r0["c2"] != "12" {
				t.Fatalf("row[0] = %#v", r0)
			}
		}
	}
	if !hasHeading || !hasTable || !hasCode || !hasNested || !hasAfter {
		t.Fatalf("missing expected card parts: heading=%v table=%v code=%v nested=%v after=%v\nels=%#v",
			hasHeading, hasTable, hasCode, hasNested, hasAfter, els)
	}
}

func TestRenderOutboundCard30KBBudgetFallback(t *testing.T) {
	// Near-limit structured message that fits under 30,000 bytes stays interactive.
	fitting := "# Report\n\n" + strings.Repeat("a", 28000)
	msgType, content, err := marshalOutboundMessage("bot", fitting)
	if err != nil {
		t.Fatalf("fitting marshalOutboundMessage err = %v", err)
	}
	if msgType != "interactive" || len(content) > maxOutboundCardBytes {
		t.Fatalf("fitting payload = (%q, %d bytes), want interactive <= %d", msgType, len(content), maxOutboundCardBytes)
	}

	// Oversized structured message (> 30,000 bytes) falls back cleanly to plain text
	// with full content and original <at user_id=...> preserved.
	oversized := `<at user_id="ou_synthetic_alice">Alice</at>` + "\n# Large Report\n\n```text\n" + strings.Repeat("x", 31000) + "\n```"
	msgType, content, err = marshalOutboundMessage("bot", oversized)
	if err != nil {
		t.Fatalf("oversized marshalOutboundMessage err = %v", err)
	}
	if msgType != "text" {
		t.Fatalf("oversized msgType = %q, want text fallback", msgType)
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		t.Fatalf("oversized text JSON invalid: %v", err)
	}
	if payload.Text != oversized {
		t.Fatalf("oversized fallback truncated or altered text: len=%d want=%d", len(payload.Text), len(oversized))
	}
}

func TestRenderOutboundCardTableComponentLimitFallback(t *testing.T) {
	buildTableMD := func(cols, rows int) string {
		var b strings.Builder
		b.WriteString("|")
		for c := 0; c < cols; c++ {
			b.WriteString(" C")
			b.WriteByte(byte('0' + c))
			b.WriteString(" |")
		}
		b.WriteString("\n|")
		for c := 0; c < cols; c++ {
			b.WriteString(" --- |")
		}
		for r := 0; r < rows; r++ {
			b.WriteString("\n|")
			for c := 0; c < cols; c++ {
				b.WriteString(" x |")
			}
		}
		return b.String()
	}

	// 10 columns x 18 rows = 1 + 19*10 = 191 components (<= 200) -> interactive card.
	smallTable := buildTableMD(10, 18)
	msgType, _, err := marshalOutboundMessage("bot", smallTable)
	if err != nil {
		t.Fatalf("small table err = %v", err)
	}
	if msgType != "interactive" {
		t.Fatalf("191-component table msgType = %q, want interactive", msgType)
	}

	// 10 columns x 20 rows = 1 + 21*10 = 211 components (> 200) even though well under 30 KB -> plain text fallback.
	largeTable := buildTableMD(10, 20)
	if len(largeTable) >= maxOutboundCardBytes {
		t.Fatalf("test fixture unexpectedly exceeded byte budget: %d", len(largeTable))
	}
	msgType, content, err := marshalOutboundMessage("bot", largeTable)
	if err != nil {
		t.Fatalf("large table err = %v", err)
	}
	if msgType != "text" {
		t.Fatalf("211-component table msgType = %q, want text fallback", msgType)
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &payload); err != nil || payload.Text != largeTable {
		t.Fatalf("large table fallback corrupted text: err=%v len=%d want=%d", err, len(payload.Text), len(largeTable))
	}
}

func TestRunnerSendAndReplyStructuredMarkdownCardAndFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	logPath := filepath.Join(t.TempDir(), "args.log")
	t.Setenv("LARKCLI_FAKE_LOG", logPath)
	r := New(fakeConfig(t, "inbox"))

	structured := "<at user_id=\"ou_synthetic_alice\">Alice</at>\n# Status\n\n**空数据边界：**当前全部通过" // i18n-ignore: CJK bold fixture

	if _, err := r.SendTextAs(context.Background(), "bot", "oc_example_group", structured, "idem-send-card"); err != nil {
		t.Fatalf("SendTextAs(bot) err = %v", err)
	}
	if _, err := r.ReplyTextAs(context.Background(), "bot", "om_example_parent", structured, "idem-reply-card", true); err != nil {
		t.Fatalf("ReplyTextAs(bot) err = %v", err)
	}
	if _, err := r.SendTextAs(context.Background(), "user", "oc_example_group", structured, "idem-send-user"); err != nil {
		t.Fatalf("SendTextAs(user) err = %v", err)
	}
	oversized := "# Huge\n\n" + strings.Repeat("z", 31000)
	if _, err := r.SendTextAs(context.Background(), "bot", "oc_example_group", oversized, "idem-send-over"); err != nil {
		t.Fatalf("SendTextAs(bot oversized) err = %v", err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected exactly 4 CLI calls (no double send), got %d:\n%s", len(lines), string(raw))
	}
	if !strings.Contains(lines[0], "+messages-send --chat-id oc_example_group --msg-type interactive --content ") ||
		!strings.Contains(lines[0], "--idempotency-key idem-send-card --as bot") ||
		!strings.Contains(lines[0], `"text_size":"heading-2"`) ||
		!strings.Contains(lines[0], `**空数据边界**：当前全部通过`) || // i18n-ignore: CJK bold assertion
		!strings.Contains(lines[0], `<at id=ou_synthetic_alice></at>`) {
		t.Fatalf("bot send line unexpected:\n%s", lines[0])
	}
	if !strings.Contains(lines[1], "+messages-reply --message-id om_example_parent --msg-type interactive --content ") ||
		!strings.Contains(lines[1], "--idempotency-key idem-reply-card --reply-in-thread --as bot") {
		t.Fatalf("bot reply line unexpected:\n%s", lines[1])
	}
	if !strings.Contains(lines[2], "+messages-send --chat-id oc_example_group --msg-type text --content ") ||
		!strings.Contains(lines[2], "--idempotency-key idem-send-user --as user") {
		t.Fatalf("user send line unexpected:\n%s", lines[2])
	}
	if !strings.Contains(lines[3], "+messages-send --chat-id oc_example_group --msg-type text --content ") ||
		!strings.Contains(lines[3], "--idempotency-key idem-send-over --as bot") {
		t.Fatalf("oversized bot fallback line unexpected:\n%s", lines[3])
	}
}
