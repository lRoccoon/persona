package larkcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	gmtext "github.com/yuin/goldmark/text"
)

const (
	maxOutboundCardBytes      = 30000
	maxPromotedCardHeadings   = 6
	maxOutboundCardTables     = 5
	maxOutboundCardElements   = 200
	strongRepairFallbackChunk = 32
)

var outboundCardParser = goldmark.New(
	goldmark.WithExtensions(extension.Table, extension.Strikethrough),
).Parser()

type outboundCardV2 struct {
	Schema string             `json:"schema"`
	Config outboundCardConfig `json:"config"`
	Body   outboundCardBody   `json:"body"`
}

type outboundCardConfig struct {
	UpdateMulti bool   `json:"update_multi"`
	WidthMode   string `json:"width_mode"`
}

type outboundCardBody struct {
	Direction string           `json:"direction"`
	Elements  []map[string]any `json:"elements"`
}

type byteRange struct {
	start int
	end   int
}

// marshalOutboundMessage chooses the wire format for SendTextAs and ReplyTextAs.
// User-identity sends and plain conversational bot messages remain plain text.
// Structured Markdown bot messages render as a minimalist Card JSON 2.0 payload
// when the serialized card fits within Feishu's 30,000-byte budget; oversized
// payloads fall back to plain text before invoking lark-cli so the full message,
// mentions, and idempotency key stay intact in a single write.
func marshalOutboundMessage(identity, text string) (msgType, content string, err error) {
	if identity == "bot" {
		if cardJSON, ok := renderOutboundCard(text, nil); ok {
			return "interactive", cardJSON, nil
		}
	}
	content, err = marshalTextMessageContent(text)
	if err != nil {
		return "", "", err
	}
	return "text", content, nil
}

// renderOutboundCard turns structured Markdown into a borderless Feishu Card
// JSON 2.0 string. It returns ("", false) when the input is not structured
// Markdown, renders no body elements, exceeds Feishu's component cap, or
// exceeds the 30,000-byte payload budget.
func renderOutboundCard(raw string, meta []string) (string, bool) {
	normalized := normalizeCardNewlines(raw)
	if strings.TrimSpace(normalized) == "" {
		return "", false
	}

	bodyText, mentions := extractCardMentions(normalized)
	repaired := repairCardStrongPunctuation(bodyText)
	if !shouldRenderOutboundCard(repaired) {
		return "", false
	}

	elements := buildOutboundCardBodyElements(repaired)
	if len(elements) == 0 {
		return "", false
	}
	elements = append(elements, buildOutboundCardFooter(mentions, meta)...)
	if countOutboundCardComponents(elements) > maxOutboundCardElements {
		return "", false
	}

	card := outboundCardV2{
		Schema: "2.0",
		Config: outboundCardConfig{
			UpdateMulti: true,
			WidthMode:   "fill",
		},
		Body: outboundCardBody{
			Direction: "vertical",
			Elements:  elements,
		},
	}

	encoded, err := marshalCardJSON(card)
	if err != nil || len(encoded) > maxOutboundCardBytes {
		return "", false
	}
	return encoded, true
}

func normalizeCardNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func marshalCardJSON(card outboundCardV2) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(card); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// countOutboundCardComponents counts Feishu Card JSON 2.0 components across
// body elements, including table header and body cells (1 + (rows+1)*cols per
// table) so cards stay within Feishu's 200-component cap.
func countOutboundCardComponents(elements []map[string]any) int {
	total := 0
	for _, el := range elements {
		if el["tag"] == "table" {
			cols, _ := el["columns"].([]map[string]any)
			rows, _ := el["rows"].([]map[string]any)
			total += 1 + (len(rows)+1)*len(cols)
			continue
		}
		total++
	}
	return total
}

// --- Code range discovery (fenced blocks, indented code blocks, inline code) ---

func parseFenceOpenLine(line string) (ch byte, runLen int, ok bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch = line[i]
	start := i
	for i < len(line) && line[i] == ch {
		i++
	}
	runLen = i - start
	if runLen < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(line[i:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, runLen, true
}

func isFenceCloseLine(line string, ch byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	start := i
	for i < len(line) && line[i] == ch {
		i++
	}
	if i-start < minLen {
		return false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i == len(line)
}

func computeLineStarts(s string) []int {
	starts := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func byteOffsetToLine(starts []int, offset int) int {
	lo, hi := 0, len(starts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if starts[mid] <= offset {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

func scanInlineCodeRanges(s string, chunkStart, chunkEnd int, dst []byteRange) []byteRange {
	chunk := s[chunkStart:chunkEnd]
	for i := 0; i < len(chunk); {
		if chunk[i] == '\\' && i+1 < len(chunk) {
			i += 2
			continue
		}
		if chunk[i] != '`' {
			i++
			continue
		}
		ticks := 1
		for i+ticks < len(chunk) && chunk[i+ticks] == '`' {
			ticks++
		}
		k := i + ticks
		found := -1
		for k < len(chunk) {
			if chunk[k] == '\n' && k+1 < len(chunk) && chunk[k+1] == '\n' {
				break
			}
			if chunk[k] == '`' {
				runLen := 1
				for k+runLen < len(chunk) && chunk[k+runLen] == '`' {
					runLen++
				}
				if runLen == ticks {
					found = k + runLen
					break
				}
				k += runLen
				continue
			}
			k++
		}
		if found > 0 {
			dst = append(dst, byteRange{start: chunkStart + i, end: chunkStart + found})
			i = found
			continue
		}
		i += ticks
	}
	return dst
}

// collectMarkdownCodeRanges returns non-overlapping byte ranges for fenced code
// blocks, indented code blocks, and inline code spans so mention extraction and
// punctuation repair never rewrite literal code.
func collectMarkdownCodeRanges(s string) []byteRange {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	starts := computeLineStarts(s)
	var ranges []byteRange

	chunkStart := 0
	for i := 0; i < len(lines); {
		if ch, n, ok := parseFenceOpenLine(lines[i]); ok {
			j := i + 1
			for j < len(lines) && !isFenceCloseLine(lines[j], ch, n) {
				j++
			}
			fenceStart := starts[i]
			fenceEnd := len(s)
			if j < len(lines) {
				fenceEnd = starts[j] + len(lines[j])
				if fenceEnd < len(s) && s[fenceEnd] == '\n' {
					fenceEnd++
				}
			}
			if fenceStart > chunkStart {
				ranges = scanInlineCodeRanges(s, chunkStart, fenceStart, ranges)
			}
			ranges = append(ranges, byteRange{start: fenceStart, end: fenceEnd})
			chunkStart = fenceEnd
			if j < len(lines) {
				i = j + 1
			} else {
				i = len(lines)
			}
			continue
		}
		i++
	}
	if chunkStart < len(s) {
		ranges = scanInlineCodeRanges(s, chunkStart, len(s), ranges)
	}

	// Include indented code blocks and nested fenced code blocks recognized by Goldmark.
	src := []byte(s)
	doc := outboundCardParser.Parse(gmtext.NewReader(src))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.CodeBlock:
			if node.Lines().Len() > 0 {
				seg0 := node.Lines().At(0)
				segLast := node.Lines().At(node.Lines().Len() - 1)
				startLine := byteOffsetToLine(starts, seg0.Start)
				endLine := byteOffsetToLine(starts, segLast.Start)
				rStart := starts[startLine]
				rEnd := starts[endLine] + len(lines[endLine])
				if rEnd < len(s) && s[rEnd] == '\n' {
					rEnd++
				}
				ranges = append(ranges, byteRange{start: rStart, end: rEnd})
			}
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			if startLine, endLine, ok := fencedCodeLineSpan(node, lines, starts, 0); ok && startLine < endLine {
				rStart := starts[startLine]
				last := endLine - 1
				rEnd := starts[last] + len(lines[last])
				if rEnd < len(s) && s[rEnd] == '\n' {
					rEnd++
				}
				ranges = append(ranges, byteRange{start: rStart, end: rEnd})
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})

	return ranges
}

func overlapsAnyRange(ranges []byteRange, start, end int) bool {
	for _, r := range ranges {
		if start < r.end && end > r.start {
			return true
		}
	}
	return false
}

// --- Mention extraction and bottom footer consolidation ---

type parsedAtTag struct {
	start    int
	end      int
	targetID string
	label    string
}

func parseAtTagAt(s string, pos int) (parsedAtTag, bool) {
	if pos+4 >= len(s) || s[pos] != '<' {
		return parsedAtTag{}, false
	}
	if (s[pos+1] != 'a' && s[pos+1] != 'A') || (s[pos+2] != 't' && s[pos+2] != 'T') {
		return parsedAtTag{}, false
	}
	if s[pos+3] != ' ' && s[pos+3] != '\t' {
		return parsedAtTag{}, false
	}
	gt := strings.IndexByte(s[pos+3:], '>')
	if gt < 0 {
		return parsedAtTag{}, false
	}
	openEnd := pos + 3 + gt
	attrs := strings.TrimSpace(s[pos+3 : openEnd])
	if strings.ContainsAny(attrs, "\r\n<>") {
		return parsedAtTag{}, false
	}
	closeRel := indexCaseFoldClosingAt(s, openEnd+1)
	if closeRel < 0 {
		return parsedAtTag{}, false
	}
	inner := s[openEnd+1 : closeRel]
	if strings.ContainsAny(inner, "\r\n<>") {
		return parsedAtTag{}, false
	}

	targetID, ok := parseAtTagTargetID(attrs)
	if !ok {
		return parsedAtTag{}, false
	}
	return parsedAtTag{
		start:    pos,
		end:      closeRel + len("</at>"),
		targetID: targetID,
		label:    inner,
	}, true
}

func indexCaseFoldClosingAt(s string, from int) int {
	for i := from; i+5 <= len(s); i++ {
		if s[i] == '<' && s[i+1] == '/' &&
			(s[i+2] == 'a' || s[i+2] == 'A') &&
			(s[i+3] == 't' || s[i+3] == 'T') &&
			s[i+4] == '>' {
			return i
		}
	}
	return -1
}

func parseAtTagTargetID(attrs string) (string, bool) {
	eq := strings.IndexByte(attrs, '=')
	if eq <= 0 {
		return "", false
	}
	key := strings.ToLower(strings.TrimSpace(attrs[:eq]))
	if key != "user_id" && key != "id" {
		return "", false
	}
	val := strings.TrimSpace(attrs[eq+1:])
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		val = val[1 : len(val)-1]
	}
	if strings.EqualFold(val, "all") {
		return "all", true
	}
	if ValidOpenID(val) {
		return val, true
	}
	return "", false
}

var cardInlineMentionEscaper = strings.NewReplacer(
	"\\", "\\\\",
	"<", "&lt;",
	">", "&gt;",
	"*", "\\*",
	"_", "\\_",
	"`", "\\`",
	"[", "\\[",
	"]", "\\]",
	"~", "\\~",
)

func escapeCardMentionLabel(raw string) string {
	unescaped := strings.TrimSpace(html.UnescapeString(raw))
	if unescaped == "" {
		return ""
	}
	return cardInlineMentionEscaper.Replace(unescaped)
}

func isMentionOnlyRemainder(rem string, tagCount int) bool {
	for _, r := range rem {
		if unicode.IsSpace(r) {
			continue
		}
		if tagCount >= 2 && (r == ',' || r == '，' || r == '、' || r == ';' || r == '；') {
			continue
		}
		return false
	}
	return true
}

func isLeadingMentionGap(gap string) bool {
	punctCount := 0
	for _, r := range gap {
		if unicode.IsSpace(r) {
			continue
		}
		if r == ',' || r == '，' || r == '、' || r == ';' || r == '；' || r == ':' || r == '：' {
			punctCount++
			if punctCount > 1 {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func isBlankSpaceOnly(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func isLeadingMentionTrailPunct(r rune) bool {
	return r == ':' || r == '：' || r == ',' || r == '，'
}

// leadingCardMentionPrefix identifies a contiguous block of <at> tags at the
// start of the first non-empty line, returning how many tags were consumed and
// the byte offset where the remaining line content begins (after trailing
// whitespace and an optional isolated colon or comma immediately following the
// block).
func leadingCardMentionPrefix(line string, tags []parsedAtTag) (consumed int, cutPos int) {
	if len(tags) == 0 || !isBlankSpaceOnly(line[:tags[0].start]) {
		return 0, 0
	}
	lastIdx := 0
	for k := 1; k < len(tags); k++ {
		if !isLeadingMentionGap(line[tags[k-1].end:tags[k].start]) {
			break
		}
		lastIdx = k
	}
	endPos := tags[lastIdx].end
	after := line[endPos:]
	if after == "" {
		return lastIdx + 1, len(line)
	}

	r, size := utf8.DecodeRuneInString(after)
	if unicode.IsSpace(r) {
		i := size
		for i < len(after) {
			nr, nsize := utf8.DecodeRuneInString(after[i:])
			if !unicode.IsSpace(nr) {
				break
			}
			i += nsize
		}
		if i < len(after) {
			nr, nsize := utf8.DecodeRuneInString(after[i:])
			if isLeadingMentionTrailPunct(nr) {
				rest := after[i+nsize:]
				if rest == "" {
					return lastIdx + 1, len(line)
				}
				rr, _ := utf8.DecodeRuneInString(rest)
				if unicode.IsSpace(rr) {
					j := i + nsize
					for j < len(after) {
						sr, ssize := utf8.DecodeRuneInString(after[j:])
						if !unicode.IsSpace(sr) {
							break
						}
						j += ssize
					}
					return lastIdx + 1, endPos + j
				}
			}
		}
		return lastIdx + 1, endPos + i
	}

	if isLeadingMentionTrailPunct(r) {
		rest := after[size:]
		if rest != "" {
			r2, _ := utf8.DecodeRuneInString(rest)
			if isLeadingMentionTrailPunct(r2) {
				return 0, 0
			}
		}
		i := size
		for i < len(after) {
			nr, nsize := utf8.DecodeRuneInString(after[i:])
			if !unicode.IsSpace(nr) {
				break
			}
			i += nsize
		}
		return lastIdx + 1, endPos + i
	}

	return 0, 0
}

// extractCardMentions collects valid Feishu <at> tags outside code blocks and
// inline code spans for the bottom card footer. Mention-only lines and leading
// contiguous <at> blocks on the first non-empty line are stripped so headings,
// lists, and prose begin at column 0; inline mentions later in prose become
// readable @Name text while their real <at id=...> bindings move into the footer.
func extractCardMentions(input string) (body string, mentions []string) {
	if !strings.Contains(input, "<") {
		return input, nil
	}
	codeRanges := collectMarkdownCodeRanges(input)
	lines := strings.Split(input, "\n")
	starts := computeLineStarts(input)

	seen := make(map[string]struct{})
	addMention := func(id string) {
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		mentions = append(mentions, id)
	}

	outLines := make([]string, 0, len(lines))
	seenFirstNonEmpty := false
	for li, line := range lines {
		if strings.TrimSpace(line) == "" {
			outLines = append(outLines, line)
			continue
		}
		lineStart := starts[li]
		if !strings.ContainsRune(line, '<') {
			seenFirstNonEmpty = true
			outLines = append(outLines, line)
			continue
		}
		var tags []parsedAtTag
		for pos := 0; pos < len(line); {
			if line[pos] == '<' {
				if tag, ok := parseAtTagAt(line, pos); ok {
					absStart := lineStart + tag.start
					absEnd := lineStart + tag.end
					if !overlapsAnyRange(codeRanges, absStart, absEnd) {
						tags = append(tags, tag)
						pos = tag.end
						continue
					}
				}
			}
			pos++
		}
		if len(tags) == 0 {
			seenFirstNonEmpty = true
			outLines = append(outLines, line)
			continue
		}
		for _, tag := range tags {
			addMention(tag.targetID)
		}

		var remainder strings.Builder
		cur := 0
		for _, tag := range tags {
			remainder.WriteString(line[cur:tag.start])
			cur = tag.end
		}
		remainder.WriteString(line[cur:])
		if isMentionOnlyRemainder(remainder.String(), len(tags)) {
			// Drop standalone mention lines cleanly; the footer carries them.
			continue
		}

		cur = 0
		if !seenFirstNonEmpty {
			if consumed, cutPos := leadingCardMentionPrefix(line, tags); consumed > 0 {
				tags = tags[consumed:]
				cur = cutPos
				if cur >= len(line) {
					continue
				}
			}
		}
		seenFirstNonEmpty = true

		var rewritten strings.Builder
		for _, tag := range tags {
			rewritten.WriteString(line[cur:tag.start])
			label := escapeCardMentionLabel(tag.label)
			switch {
			case label != "":
				rewritten.WriteByte('@')
				rewritten.WriteString(label)
			case tag.targetID == "all":
				rewritten.WriteString("@all")
			default:
				rewritten.WriteString("<at id=")
				rewritten.WriteString(tag.targetID)
				rewritten.WriteString("></at>")
			}
			cur = tag.end
		}
		rewritten.WriteString(line[cur:])
		outLines = append(outLines, rewritten.String())
	}

	return strings.Trim(strings.Join(outLines, "\n"), "\n"), mentions
}

func buildOutboundCardFooter(mentions []string, meta []string) []map[string]any {
	var parts []string
	for _, seg := range meta {
		trimmed := strings.TrimSpace(seg)
		if trimmed == "" {
			continue
		}
		trimmed = strings.Join(strings.Fields(trimmed), " ")
		parts = append(parts, cardInlineMentionEscaper.Replace(trimmed))
	}
	if len(mentions) > 0 {
		var atParts []string
		for _, id := range mentions {
			if id == "all" || ValidOpenID(id) {
				atParts = append(atParts, fmt.Sprintf("<at id=%s></at>", id))
			}
		}
		if len(atParts) > 0 {
			parts = append(parts, strings.Join(atParts, " "))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []map[string]any{
		{"tag": "hr"},
		{
			"tag":       "markdown",
			"text_size": "notation",
			"content":   "<font color='grey'>" + strings.Join(parts, " · ") + "</font>",
		},
	}
}

// --- CommonMark CJK punctuation-adjacent **strong** repair ---

const (
	strongClassSpace = iota
	strongClassPunct
	strongClassOther
)

func classifyStrongRune(r rune, present bool) int {
	if !present || unicode.IsSpace(r) {
		return strongClassSpace
	}
	if isCommonMarkPunct(r) {
		return strongClassPunct
	}
	return strongClassOther
}

func isCommonMarkPunct(r rune) bool {
	if r < utf8.RuneSelf {
		return (r >= '!' && r <= '/') || (r >= ':' && r <= '@') || (r >= '[' && r <= '`') || (r >= '{' && r <= '~')
	}
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func isMovableStrongPunct(r rune) bool {
	if !isCommonMarkPunct(r) {
		return false
	}
	switch r {
	case '\\', '*', '_', '`', '[', ']', '<', '>', '|', '~', '&':
		return false
	default:
		return true
	}
}

type strongCandidate struct {
	start  int
	before string
	after  string
}

type strongDocMetrics struct {
	strong            int
	strongAcrossLines int
	strongInLink      int
	links             int
	em                int
	literalStars      int
}

func measureStrongMetrics(input string) strongDocMetrics {
	src := []byte(input)
	doc := outboundCardParser.Parse(gmtext.NewReader(src))
	var m strongDocMetrics
	type openStrong struct {
		inLink      bool
		acrossLines bool
	}
	var stack []openStrong
	linkDepth := 0
	imageDepth := 0

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch node := n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock, *ast.CodeSpan, *ast.HTMLBlock, *ast.RawHTML, *ast.AutoLink:
			if entering {
				return ast.WalkSkipChildren, nil
			}
		case *ast.Link:
			if entering {
				m.links++
				linkDepth++
			} else if linkDepth > 0 {
				linkDepth--
			}
		case *ast.Image:
			if entering {
				imageDepth++
			} else if imageDepth > 0 {
				imageDepth--
			}
		case *ast.Emphasis:
			if entering {
				if node.Level == 2 {
					stack = append(stack, openStrong{inLink: linkDepth > 0 || imageDepth > 0})
				} else if node.Level == 1 {
					m.em++
				}
			} else if node.Level == 2 && len(stack) > 0 {
				span := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				switch {
				case span.inLink:
					m.strongInLink++
				case span.acrossLines:
					m.strongAcrossLines++
				default:
					m.strong++
				}
			}
		case *ast.Text:
			if entering {
				if imageDepth == 0 {
					m.literalStars += bytes.Count(node.Segment.Value(src), []byte("*"))
				}
				if node.SoftLineBreak() || node.HardLineBreak() {
					for i := range stack {
						stack[i].acrossLines = true
					}
				}
			}
		case *ast.String:
			if entering && imageDepth == 0 {
				m.literalStars += bytes.Count(node.Value, []byte("*"))
			}
		}
		return ast.WalkContinue, nil
	})
	return m
}

func strongMetricsImprovedBy(before, after strongDocMetrics, pairs int) bool {
	dissolved := before.strongAcrossLines - after.strongAcrossLines
	return dissolved >= 0 &&
		after.strong == before.strong+pairs &&
		after.strongInLink == before.strongInLink &&
		after.links == before.links &&
		after.em == before.em &&
		after.literalStars == before.literalStars-4*pairs+4*dissolved
}

func findExactDoubleStarRuns(line string) []int {
	var runs []int
	for i := 0; i < len(line); {
		if line[i] == '\\' {
			i += 2
			continue
		}
		if line[i] != '*' {
			i++
			continue
		}
		end := i
		for end < len(line) && line[end] == '*' {
			end++
		}
		if end-i == 2 {
			runs = append(runs, i)
		}
		i = end
	}
	return runs
}

func collectStrongLiteralRanges(input string) []byteRange {
	ranges := collectMarkdownCodeRanges(input)
	src := []byte(input)
	doc := outboundCardParser.Parse(gmtext.NewReader(src))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.HTMLBlock:
			if node.Lines().Len() > 0 {
				ranges = append(ranges, byteRange{
					start: node.Lines().At(0).Start,
					end:   node.Lines().At(node.Lines().Len() - 1).Stop,
				})
			}
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			if node.Segments.Len() > 0 {
				ranges = append(ranges, byteRange{
					start: node.Segments.At(0).Start,
					end:   node.Segments.At(node.Segments.Len() - 1).Stop,
				})
			}
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			if node.FirstChild() != nil {
				if t, ok := node.FirstChild().(*ast.Text); ok {
					ranges = append(ranges, byteRange{start: t.Segment.Start, end: t.Segment.Stop})
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.Link, *ast.Image:
			if minS, maxE, ok := nodeTextByteSpan(node); ok {
				ranges = append(ranges, byteRange{start: minS, end: maxE})
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return ranges
}

func nodeTextByteSpan(root ast.Node) (int, int, bool) {
	minS, maxE := -1, -1
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if t, ok := n.(*ast.Text); ok {
			if minS < 0 || t.Segment.Start < minS {
				minS = t.Segment.Start
			}
			if t.Segment.Stop > maxE {
				maxE = t.Segment.Stop
			}
		}
		return ast.WalkContinue, nil
	})
	return minS, maxE, minS >= 0
}

func hasForbiddenStrongInnerChar(s string) bool {
	return strings.ContainsAny(s, "*&<>[]|~")
}

func lineStrongCandidates(line string, lineStart int, literalRanges []byteRange) []strongCandidate {
	runs := findExactDoubleStarRuns(line)
	if len(runs) < 2 {
		return nil
	}
	var out []strongCandidate
	for k := 0; k+1 < len(runs); k++ {
		open := runs[k]
		closeIdx := runs[k+1]
		inner := line[open+2 : closeIdx]
		if inner == "" || hasForbiddenStrongInnerChar(inner) {
			continue
		}
		if overlapsAnyRange(literalRanges, lineStart+open, lineStart+open+2) ||
			overlapsAnyRange(literalRanges, lineStart+closeIdx, lineStart+closeIdx+2) {
			continue
		}

		// Skip bare URLs so their characters are never treated as prose.
		prefixToClose := line[:closeIdx]
		word := prefixToClose
		if ws := strings.LastIndexAny(prefixToClose, " \t"); ws >= 0 {
			word = prefixToClose[ws+1:]
		}
		lowerWord := strings.ToLower(word)
		if strings.Contains(lowerWord, "://") || strings.Contains(lowerWord, "www.") {
			continue
		}

		innerRunes := []rune(inner)
		prevRune, prevSize := utf8.DecodeLastRuneInString(line[:open])
		hasPrev := open > 0 && prevSize > 0 && !(prevRune == utf8.RuneError && prevSize == 1)
		nextRune, nextSize := utf8.DecodeRuneInString(line[closeIdx+2:])
		hasNext := closeIdx+2 < len(line) && nextSize > 0 && !(nextRune == utf8.RuneError && nextSize == 1)

		lead := 0
		if classifyStrongRune(prevRune, hasPrev) == strongClassOther &&
			classifyStrongRune(innerRunes[0], true) == strongClassPunct {
			for lead < len(innerRunes) && isMovableStrongPunct(innerRunes[lead]) {
				lead++
			}
		}
		trail := 0
		if classifyStrongRune(nextRune, hasNext) == strongClassOther &&
			classifyStrongRune(innerRunes[len(innerRunes)-1], true) == strongClassPunct {
			for trail < len(innerRunes)-lead && isMovableStrongPunct(innerRunes[len(innerRunes)-1-trail]) {
				trail++
			}
		}
		if lead == 0 && trail == 0 {
			continue
		}
		core := innerRunes[lead : len(innerRunes)-trail]
		if len(core) == 0 ||
			classifyStrongRune(core[0], true) == strongClassSpace ||
			classifyStrongRune(core[len(core)-1], true) == strongClassSpace ||
			core[len(core)-1] == '\\' {
			continue
		}

		before := line[open : closeIdx+2]
		after := string(innerRunes[:lead]) + "**" + string(core) + "**" + string(innerRunes[len(innerRunes)-trail:])
		out = append(out, strongCandidate{
			start:  lineStart + open,
			before: before,
			after:  after,
		})
	}
	return out
}

func applyStrongCandidates(input string, candidates []strongCandidate) string {
	var b strings.Builder
	b.Grow(len(input))
	cursor := 0
	for _, c := range candidates {
		b.WriteString(input[cursor:c.start])
		b.WriteString(c.after)
		cursor = c.start + len(c.before)
	}
	b.WriteString(input[cursor:])
	return b.String()
}

// repairCardStrongPunctuation fixes CommonMark flanking failures where
// punctuation sits inside a **strong** span next to a letter/CJK character
// (for example "**Label:**text" -> "**Label**:text"). Every candidate rewrite
// is verified against Goldmark's whole-document AST so code, links, escapes,
// and already-valid bold spans remain byte-identical.
func repairCardStrongPunctuation(input string) string {
	if !strings.Contains(input, "**") {
		return input
	}
	literalRanges := collectStrongLiteralRanges(input)
	lines := strings.Split(input, "\n")
	var candidates []strongCandidate
	lineStart := 0
	for _, line := range lines {
		if strings.Contains(line, "**") {
			for _, cand := range lineStrongCandidates(line, lineStart, literalRanges) {
				if len(candidates) == 0 || cand.start >= candidates[len(candidates)-1].start+len(candidates[len(candidates)-1].before) {
					candidates = append(candidates, cand)
				}
			}
		}
		lineStart += len(line) + 1
	}
	if len(candidates) == 0 {
		return input
	}

	baseline := measureStrongMetrics(input)
	batched := applyStrongCandidates(input, candidates)
	if strongMetricsImprovedBy(baseline, measureStrongMetrics(batched), len(candidates)) {
		return batched
	}

	output := input
	current := baseline
	for i := 0; i < len(candidates); i += strongRepairFallbackChunk {
		end := min(i+strongRepairFallbackChunk, len(candidates))
		var chunk []strongCandidate
		for _, c := range candidates[i:end] {
			if c.start+len(c.before) <= len(output) && output[c.start:c.start+len(c.before)] == c.before {
				chunk = append(chunk, c)
			}
		}
		if len(chunk) == 0 {
			continue
		}
		next := applyStrongCandidates(output, chunk)
		nextMetrics := measureStrongMetrics(next)
		if strongMetricsImprovedBy(current, nextMetrics, len(chunk)) {
			output = next
			current = nextMetrics
			continue
		}
		for _, c := range chunk {
			if c.start+len(c.before) > len(output) || output[c.start:c.start+len(c.before)] != c.before {
				continue
			}
			single := applyStrongCandidates(output, []strongCandidate{c})
			singleMetrics := measureStrongMetrics(single)
			if strongMetricsImprovedBy(current, singleMetrics, 1) {
				output = single
				current = singleMetrics
			}
		}
	}
	return output
}

// --- Structured Markdown detection ---

func nodeHasVisibleText(root ast.Node, src []byte) bool {
	found := false
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || found {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Text:
			if len(bytes.TrimSpace(node.Segment.Value(src))) > 0 {
				found = true
				return ast.WalkStop, nil
			}
		case *ast.String:
			if len(bytes.TrimSpace(node.Value)) > 0 {
				found = true
				return ast.WalkStop, nil
			}
		case *ast.CodeSpan, *ast.FencedCodeBlock, *ast.CodeBlock:
			found = true
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return found
}

// shouldRenderOutboundCard reports whether md contains Markdown structure that
// benefits from Feishu Card JSON 2.0 rendering rather than plain text.
func shouldRenderOutboundCard(md string) bool {
	if strings.TrimSpace(md) == "" {
		return false
	}
	src := []byte(md)
	doc := outboundCardParser.Parse(gmtext.NewReader(src))

	nonEmptyBlocks := 0
	hasThematicBreak := false
	for child := doc.FirstChild(); child != nil; child = child.NextSibling() {
		if _, ok := child.(*ast.ThematicBreak); ok {
			hasThematicBreak = true
			continue
		}
		if nodeHasVisibleText(child, src) {
			nonEmptyBlocks++
		}
	}
	if hasThematicBreak && nonEmptyBlocks > 0 {
		return true
	}

	structured := false
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || structured {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Heading:
			if nodeHasVisibleText(node, src) {
				structured = true
				return ast.WalkStop, nil
			}
		case *ast.FencedCodeBlock:
			structured = true
			return ast.WalkStop, nil
		case *ast.Blockquote:
			if nodeHasVisibleText(node, src) {
				structured = true
				return ast.WalkStop, nil
			}
		case *ast.List:
			if nodeHasVisibleText(node, src) {
				structured = true
				return ast.WalkStop, nil
			}
		case *extast.Table:
			structured = true
			return ast.WalkStop, nil
		case *ast.Emphasis:
			if node.Level >= 2 && nodeHasVisibleText(node, src) {
				structured = true
				return ast.WalkStop, nil
			}
		case *ast.CodeSpan:
			structured = true
			return ast.WalkStop, nil
		case *ast.Link:
			structured = true
			return ast.WalkStop, nil
		case *extast.Strikethrough:
			if nodeHasVisibleText(node, src) {
				structured = true
				return ast.WalkStop, nil
			}
		}
		return ast.WalkContinue, nil
	})
	return structured
}

// --- Card 2.0 body builder ---

func isATXHeadingLine(line string) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	return i < len(line) && line[i] == '#'
}

func extractHeadingInlineText(h *ast.Heading, src []byte) string {
	var parts []string
	for i := 0; i < h.Lines().Len(); i++ {
		seg := h.Lines().At(i)
		part := strings.TrimSpace(string(seg.Value(src)))
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " ")
}

func headingLineSpan(h *ast.Heading, lines []string, starts []int) (startLine, endLine int, isATX, ok bool) {
	if h.Lines().Len() == 0 {
		return 0, 0, false, false
	}
	firstLine := byteOffsetToLine(starts, h.Lines().At(0).Start)
	lastLine := byteOffsetToLine(starts, h.Lines().At(h.Lines().Len()-1).Start)
	if isATXHeadingLine(lines[firstLine]) {
		return firstLine, firstLine + 1, true, true
	}
	end := lastLine + 2
	if end > len(lines) {
		end = len(lines)
	}
	return firstLine, end, false, true
}

func renderFencedCodeBlock(cb *ast.FencedCodeBlock, src []byte) string {
	var bodyBuf strings.Builder
	for i := 0; i < cb.Lines().Len(); i++ {
		seg := cb.Lines().At(i)
		bodyBuf.Write(seg.Value(src))
	}
	body := strings.TrimRight(bodyBuf.String(), "\n")

	maxTicks := 0
	curTicks := 0
	for i := 0; i < len(body); i++ {
		if body[i] == '`' {
			curTicks++
			if curTicks > maxTicks {
				maxTicks = curTicks
			}
		} else {
			curTicks = 0
		}
	}
	fenceLen := max(3, maxTicks+1)
	fence := strings.Repeat("`", fenceLen)

	info := ""
	if cb.Info != nil {
		info = strings.TrimSpace(string(cb.Info.Segment.Value(src)))
	}
	if body == "" {
		return fence + info + "\n" + fence
	}
	return fence + info + "\n" + body + "\n" + fence
}

func stripQuoteAndIndentPrefix(line string) string {
	s := line
	for {
		trimmed := strings.TrimLeft(s, " \t")
		if strings.HasPrefix(trimmed, ">") {
			s = strings.TrimPrefix(trimmed, ">")
			continue
		}
		return trimmed
	}
}

func fencedCodeLineSpan(cb *ast.FencedCodeBlock, lines []string, starts []int, cursorLine int) (startLine, endLine int, ok bool) {
	openLine := -1
	if cb.Lines().Len() > 0 {
		firstInner := byteOffsetToLine(starts, cb.Lines().At(0).Start)
		if firstInner > 0 {
			openLine = firstInner - 1
		}
	} else if cb.Info != nil {
		openLine = byteOffsetToLine(starts, cb.Info.Segment.Start)
	} else {
		for l := cursorLine; l < len(lines); l++ {
			if _, _, isOpen := parseFenceOpenLine(stripQuoteAndIndentPrefix(lines[l])); isOpen {
				openLine = l
				break
			}
		}
	}
	if openLine < 0 || openLine >= len(lines) {
		return 0, 0, false
	}

	ch, minLen, isOpen := parseFenceOpenLine(stripQuoteAndIndentPrefix(lines[openLine]))
	if !isOpen {
		return 0, 0, false
	}

	lastInner := openLine
	if cb.Lines().Len() > 0 {
		lastInner = byteOffsetToLine(starts, cb.Lines().At(cb.Lines().Len()-1).Start)
	}
	closeLine := lastInner + 1
	if closeLine < len(lines) && isFenceCloseLine(stripQuoteAndIndentPrefix(lines[closeLine]), ch, minLen) {
		return openLine, closeLine + 1, true
	}
	return openLine, len(lines), true
}

func extractNodePlainText(root ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Text:
			b.Write(node.Segment.Value(src))
			if node.SoftLineBreak() || node.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(node.Value)
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(strings.TrimSpace(b.String())), " ")
}

func extractTableCellMarkdown(cell *extast.TableCell, src []byte) string {
	if cell.Lines().Len() == 0 {
		return extractNodePlainText(cell, src)
	}
	var parts []string
	for i := 0; i < cell.Lines().Len(); i++ {
		seg := cell.Lines().At(i)
		part := strings.TrimSpace(string(seg.Value(src)))
		if part != "" {
			parts = append(parts, part)
		}
	}
	out := strings.Join(parts, " ")
	return strings.ReplaceAll(out, `\|`, "|")
}

func tableLineSpan(tbl *extast.Table, lines []string, starts []int, cursorLine int) (startLine, endLine int, ok bool) {
	firstOffset := -1
	bodyRows := 0
	for child := tbl.FirstChild(); child != nil; child = child.NextSibling() {
		switch row := child.(type) {
		case *extast.TableHeader:
			for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
				if tc, ok := cell.(*extast.TableCell); ok && tc.Lines().Len() > 0 {
					off := tc.Lines().At(0).Start
					if firstOffset < 0 || off < firstOffset {
						firstOffset = off
					}
				}
			}
		case *extast.TableRow:
			bodyRows++
		}
	}
	if firstOffset >= 0 {
		startLine = byteOffsetToLine(starts, firstOffset)
	} else {
		startLine = -1
		for l := cursorLine; l < len(lines); l++ {
			if strings.ContainsRune(lines[l], '|') {
				startLine = l
				break
			}
		}
	}
	if startLine < 0 {
		return 0, 0, false
	}
	endLine = min(startLine+2+bodyRows, len(lines))
	return startLine, endLine, true
}

func buildCardTableElement(tbl *extast.Table, src []byte) map[string]any {
	var headers []string
	var rows [][]string
	for child := tbl.FirstChild(); child != nil; child = child.NextSibling() {
		switch row := child.(type) {
		case *extast.TableHeader:
			for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
				if tc, ok := cell.(*extast.TableCell); ok {
					h := extractNodePlainText(tc, src)
					if h == "" {
						h = " "
					}
					headers = append(headers, h)
				}
			}
		case *extast.TableRow:
			var r []string
			for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
				if tc, ok := cell.(*extast.TableCell); ok {
					r = append(r, extractTableCellMarkdown(tc, src))
				}
			}
			rows = append(rows, r)
		}
	}
	if len(headers) == 0 || len(rows) == 0 {
		return nil
	}

	cols := make([]map[string]any, 0, len(headers))
	for i, h := range headers {
		col := map[string]any{
			"name":         fmt.Sprintf("c%d", i),
			"display_name": h,
			"data_type":    "lark_md",
			"width":        "auto",
		}
		if i < len(tbl.Alignments) {
			switch tbl.Alignments[i] {
			case extast.AlignCenter:
				col["horizontal_align"] = "center"
			case extast.AlignRight:
				col["horizontal_align"] = "right"
			}
		}
		cols = append(cols, col)
	}

	rowObjs := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		obj := make(map[string]any, len(headers))
		for i := range headers {
			val := ""
			if i < len(r) {
				val = r[i]
			}
			obj[fmt.Sprintf("c%d", i)] = val
		}
		rowObjs = append(rowObjs, obj)
	}

	pageSize := min(10, max(1, len(rowObjs)))
	return map[string]any{
		"tag":        "table",
		"page_size":  pageSize,
		"row_height": "low",
		"header_style": map[string]any{
			"text_align":       "left",
			"text_size":        "normal",
			"background_style": "grey",
			"bold":             true,
			"lines":            1,
		},
		"columns": cols,
		"rows":    rowObjs,
	}
}

func formatCompactHeading(text string) string {
	if strings.HasPrefix(text, "**") && strings.HasSuffix(text, "**") && len(text) > 4 &&
		!strings.Contains(text[2:len(text)-2], "**") {
		return text
	}
	return "**" + text + "**"
}

func trimBlankLines(lines []string) []string {
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[start:end]
}

func dedentAccidentalCodeIndent(line string) string {
	spaces := 0
	for spaces < len(line) && line[spaces] == ' ' {
		spaces++
	}
	hasTab := len(line) > 0 && line[0] == '\t'
	if spaces < 4 && !hasTab {
		return line
	}
	trimmed := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "- ") ||
		strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") {
		return line
	}
	return trimmed
}

func buildOutboundCardBodyElements(md string) []map[string]any {
	src := []byte(md)
	doc := outboundCardParser.Parse(gmtext.NewReader(src))
	lines := strings.Split(md, "\n")
	starts := computeLineStarts(md)

	var (
		elements         []map[string]any
		buf              []string
		promotedHeadings int
		tableCount       int
		cursorLine       int
	)

	appendProseRange := func(upToLine int, dedentContinuation bool) {
		if upToLine <= cursorLine {
			return
		}
		slice := trimBlankLines(lines[cursorLine:upToLine])
		if len(slice) > 0 {
			if dedentContinuation {
				cleaned := make([]string, len(slice))
				for i, l := range slice {
					cleaned[i] = dedentAccidentalCodeIndent(l)
				}
				buf = append(buf, strings.Join(cleaned, "\n"))
			} else {
				buf = append(buf, strings.Join(slice, "\n"))
			}
		}
		cursorLine = upToLine
	}

	flushBuf := func() {
		if len(buf) == 0 {
			return
		}
		content := strings.TrimSpace(strings.Join(buf, "\n\n"))
		if content != "" {
			elements = append(elements, map[string]any{
				"tag":     "markdown",
				"content": content,
			})
		}
		buf = buf[:0]
	}

	for child := doc.FirstChild(); child != nil; child = child.NextSibling() {
		switch node := child.(type) {
		case *ast.Heading:
			startLine, endLine, isATX, ok := headingLineSpan(node, lines, starts)
			if !ok {
				continue
			}
			text := extractHeadingInlineText(node, src)
			if text == "" {
				continue
			}
			appendProseRange(startLine, false)
			if isATX && node.Level <= 2 && promotedHeadings < maxPromotedCardHeadings {
				flushBuf()
				promotedHeadings++
				elements = append(elements, map[string]any{
					"tag":       "markdown",
					"text_size": "heading-2",
					"content":   text,
				})
			} else {
				buf = append(buf, formatCompactHeading(text))
			}
			cursorLine = endLine

		case *extast.Table:
			if tableCount >= maxOutboundCardTables {
				continue
			}
			startLine, endLine, ok := tableLineSpan(node, lines, starts, cursorLine)
			if !ok {
				continue
			}
			tableEl := buildCardTableElement(node, src)
			if tableEl == nil {
				continue
			}
			appendProseRange(startLine, false)
			flushBuf()
			tableCount++
			elements = append(elements, tableEl)
			cursorLine = endLine

		case *ast.FencedCodeBlock:
			startLine, endLine, ok := fencedCodeLineSpan(node, lines, starts, cursorLine)
			if !ok {
				continue
			}
			appendProseRange(startLine, false)
			buf = append(buf, renderFencedCodeBlock(node, src))
			cursorLine = endLine

		case *ast.List, *ast.Blockquote:
			// Lift nested fenced code blocks out into standalone markdown elements
			// because Feishu's markdown component can drop fences nested inside
			// lists or blockquotes.
			var nestedFences []*ast.FencedCodeBlock
			_ = ast.Walk(node, func(inner ast.Node, entering bool) (ast.WalkStatus, error) {
				if entering {
					if fcb, ok := inner.(*ast.FencedCodeBlock); ok {
						nestedFences = append(nestedFences, fcb)
						return ast.WalkSkipChildren, nil
					}
				}
				return ast.WalkContinue, nil
			})
			if len(nestedFences) == 0 {
				continue
			}
			lifted := false
			for _, fcb := range nestedFences {
				fStart, fEnd, ok := fencedCodeLineSpan(fcb, lines, starts, cursorLine)
				if !ok || fStart < cursorLine {
					continue
				}
				appendProseRange(fStart, lifted)
				flushBuf()
				elements = append(elements, map[string]any{
					"tag":     "markdown",
					"content": renderFencedCodeBlock(fcb, src),
				})
				cursorLine = fEnd
				lifted = true
			}
			if lifted {
				// Dedent any trailing continuation lines belonging to this container.
				containerEnd := containerLastLine(node, starts) + 1
				if containerEnd > cursorLine && containerEnd <= len(lines) {
					appendProseRange(containerEnd, true)
				}
			}
		}
	}

	appendProseRange(len(lines), false)
	flushBuf()
	return elements
}

func containerLastLine(root ast.Node, starts []int) int {
	lastLine := -1
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
			l := byteOffsetToLine(starts, n.Lines().At(n.Lines().Len()-1).Start)
			if l > lastLine {
				lastLine = l
			}
		}
		return ast.WalkContinue, nil
	})
	return lastLine
}
