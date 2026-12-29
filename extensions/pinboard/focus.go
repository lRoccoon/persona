package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxFocusScanPages bounds how many 50-bookmark pages pinboard_focus may read.
	maxFocusScanPages     = 5
	defaultFocusScanPages = 2
	maxFocusLimit         = 50
	defaultFocusLimit     = 20
	maxFocusQueryRunes    = 200
	maxFocusOutputRunes   = 90000
	maxFocusOutputBytes   = 90000
	focusPageSize         = pageSize
)

type focusRequest struct {
	Filter string
	Tags   string
	Query  string
	Pages  int
	Limit  int
}

type focusArgs = focusRequest

type focusScan struct {
	Items     []bookmark
	Bookmarks []bookmark
	Pages     int
	Scanned   int
	HasMore   bool
}

func (s focusScan) scannedBookmarks() []bookmark {
	if len(s.Items) > 0 {
		return s.Items
	}
	if len(s.Bookmarks) > 0 {
		return s.Bookmarks
	}
	return nil
}

type focusCounts struct {
	Scanned int
	Matched int
	Shown   int
}

func focusFilterLabel(filter string) string {
	if filter == "" {
		return "all"
	}
	return filter
}

// focusFilterMatches applies the focus filter to one bookmark.
func focusFilterMatches(item bookmark, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "unread":
		return item.ToRead == "yes"
	case "private":
		return item.Shared == "no"
	case "annotated":
		return strings.TrimSpace(cleanInlineText(item.Extended)) != ""
	default:
		return false
	}
}

// bookmarkMatchesPageFocusFilter applies the list page quick filter.
func bookmarkMatchesPageFocusFilter(item bookmark, filter string) bool {
	switch filter {
	case "":
		return true
	case "unread":
		return item.ToRead == "yes"
	case "annotated":
		return strings.TrimSpace(cleanInlineText(item.Extended)) != ""
	default:
		return false
	}
}

// focusMatchText removes controls, BiDi overrides and invisible formatting
// characters, collapses whitespace and folds case, so a query cannot be
// broken or bypassed by zero-width characters inserted into a field or the
// query.
func focusMatchText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = stripANSI(s)
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if isRemovableFormat(r) {
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func focusBookmarkSearchText(item bookmark, tokens ...string) string {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	fields := []string{
		redactedInline(item.Description, token),
		redactedInline(item.Tags, token),
		redactedMultiline(item.Extended, token),
		safeBookmarkDisplayLink(item.Href, token),
	}
	var b strings.Builder
	for _, field := range fields {
		if cleaned := focusMatchText(field); cleaned != "" {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(cleaned)
		}
	}
	return b.String()
}

func focusBookmarkMatchesQuery(item bookmark, query string, tokens ...string) bool {
	needle := focusMatchText(query)
	if needle == "" {
		return true
	}
	return strings.Contains(focusBookmarkSearchText(item, tokens...), needle)
}

// scanFocusBookmarks reads up to pages pages of the existing posts/all
// endpoint (50 results per page), deduplicating by Href and stopping early on
// an empty or short page. When the last allowed page is exactly full it probes
// one further page to distinguish an exact pages*50 total from unseen
// bookmarks; the probe is not counted in Pages or Scanned.
func scanFocusBookmarks(ctx context.Context, cl *client, args ...any) (focusScan, error) {
	if cl == nil {
		return focusScan{}, errors.New("Pinboard client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tags := ""
	pages := defaultFocusScanPages
	for _, arg := range args {
		switch v := arg.(type) {
		case focusRequest:
			tags, pages = v.Tags, v.Pages
		case *focusRequest:
			if v != nil {
				tags, pages = v.Tags, v.Pages
			}
		case string:
			tags = v
		case int:
			pages = v
		}
	}
	if pages < 1 {
		pages = defaultFocusScanPages
	}
	var scan focusScan
	seen := map[string]bool{}
	lastFull := false
	for page := 0; page < pages; page++ {
		start := page * focusPageSize
		if start > maxArchiveStart {
			break
		}
		if err := ctx.Err(); err != nil {
			return focusScan{}, err
		}
		batch, err := cl.all(ctx, tags, start)
		if err != nil {
			return focusScan{}, err
		}
		scan.Pages++
		for _, item := range batch {
			if strings.TrimSpace(item.Href) == "" {
				continue
			}
			if seen[item.Href] {
				continue
			}
			seen[item.Href] = true
			scan.Items = append(scan.Items, item)
		}
		if len(batch) < focusPageSize {
			scan.HasMore = false
			scan.Bookmarks = scan.Items
			scan.Scanned = len(scan.Items)
			return scan, nil
		}
		lastFull = true
	}
	scan.HasMore = false
	if lastFull && pages > 0 {
		nextStart := pages * focusPageSize
		if nextStart <= maxArchiveStart {
			if err := ctx.Err(); err != nil {
				return focusScan{}, err
			}
			probe, err := cl.all(ctx, tags, nextStart)
			if err != nil {
				return focusScan{}, err
			}
			for _, item := range probe {
				href := item.Href
				if strings.TrimSpace(href) != "" && !seen[href] {
					scan.HasMore = true
					break
				}
			}
		}
	}
	scan.Bookmarks = scan.Items
	scan.Scanned = len(scan.Items)
	return scan, nil
}

func scanFocus(ctx context.Context, cl *client, args ...any) (focusScan, error) {
	return scanFocusBookmarks(ctx, cl, args...)
}

// summarizeFocus applies the focus filter and query to the scanned bookmarks
// without applying the display limit.
func summarizeFocus(scan focusScan, req focusRequest, tokens ...string) ([]bookmark, focusCounts) {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	items := scan.scannedBookmarks()
	counts := focusCounts{Scanned: len(items)}
	matched := make([]bookmark, 0, len(items))
	for _, item := range items {
		if !focusFilterMatches(item, req.Filter) {
			continue
		}
		if !focusBookmarkMatchesQuery(item, req.Query, token) {
			continue
		}
		matched = append(matched, item)
	}
	counts.Matched = len(matched)
	if req.Limit > 0 && counts.Matched > req.Limit {
		counts.Shown = req.Limit
	} else {
		counts.Shown = counts.Matched
	}
	return matched, counts
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatFocusBookmarkBlock renders one complete bookmark entry. Every dynamic
// field is normalized and redacted from its own source text, then the complete
// block is passed through the multiline redaction engine once more.
func formatFocusBookmarkBlock(item bookmark, token string) string {
	title := strings.TrimSpace(cleanInlineText(item.Description))
	if title == "" {
		title = "(untitled)"
	}
	title = clipText(redactedInline(title, token), 500)
	url := safeBookmarkDisplayLink(item.Href, token)
	tags := strings.TrimSpace(cleanInlineText(item.Tags))
	if tags == "" {
		tags = "none"
	}
	tags = clipText(redactedInline(tags, token), 500)
	toRead := strings.TrimSpace(cleanInlineText(item.ToRead))
	if toRead == "" {
		toRead = "no"
	}
	toRead = clipText(redactedInline(toRead, token), 32)
	private := yesNo(item.Shared == "no")
	saved := strings.TrimSpace(cleanInlineText(item.Time))
	if saved == "" {
		saved = "unknown"
	}
	saved = clipText(redactedInline(saved, token), 100)
	notes := strings.TrimSpace(cleanMultilineText(item.Extended))
	if notes != "" {
		notes = clipText(redactedMultiline(notes, token), 1000)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- %s\n", title)
	if url != "" {
		fmt.Fprintf(&b, "  URL: %s\n", url)
	}
	fmt.Fprintf(&b, "  Tags: %s | read later: %s | private: %s | saved: %s\n", tags, toRead, private, saved)
	if notes != "" {
		fmt.Fprintf(&b, "  Notes: %s\n", notes)
	}
	return redactSecretsMultiline(b.String(), token)
}

func focusTagsLabel(req focusRequest, token string) string {
	if req.Tags == "" {
		return "all"
	}
	cleaned := redactedInline(req.Tags, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, 300)
}

func focusQueryLabel(req focusRequest, token string) string {
	if req.Query == "" {
		return "all"
	}
	cleaned := redactedInline(req.Query, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxFocusQueryRunes)
}

func focusHeaderLine(scan focusScan, req focusRequest, counts focusCounts, showing int, token string) string {
	return fmt.Sprintf("Pinboard focus | filter: %s | tags: %s | query: %s | bookmarks scanned: %d | pages scanned: %d | has more pages: %s | matched: %d | showing: %d\n",
		focusFilterLabel(req.Filter), focusTagsLabel(req, token), focusQueryLabel(req, token),
		counts.Scanned, scan.Pages, yesNo(scan.HasMore), counts.Matched, showing)
}

func focusCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched bookmarks; (output cap reached).\n", emitted, matched)
}

func focusLimitFooter(req focusRequest, emitted, matched int) string {
	if req.Limit >= maxFocusLimit {
		return fmt.Sprintf("Showing first %d of %d matched bookmarks; narrow tags, query or filter to see more.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched bookmarks; raise limit to see more.\n", emitted, matched)
}

func focusEmptyLine(req focusRequest) string {
	return fmt.Sprintf("No bookmarks match filter %q in the scanned pages.\n", focusFilterLabel(req.Filter))
}

// formatFocusReport renders only counts derived from the scanned pages and the
// matched bookmarks in their scanned order.
func formatFocusReport(scan focusScan, req focusRequest, candidates []bookmark, counts focusCounts, tokens ...string) string {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	return formatFocusReportBudget(scan, req, candidates, counts, token, maxFocusOutputRunes, maxFocusOutputBytes)
}

// formatFocusReportBudget assembles the report within both the rune and byte
// budgets. It reserves space for the worst-case header at the maximum shown
// count and for the worst-case tail notice in both runes and bytes, adds whole
// bookmark blocks one by one, reports the actual emitted showing count, and
// says explicitly when the output cap stopped early.
func formatFocusReportBudget(scan focusScan, req focusRequest, candidates []bookmark, counts focusCounts, token string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	shown := candidates
	if req.Limit > 0 && len(shown) > req.Limit {
		shown = shown[:req.Limit]
	}
	if len(shown) == 0 {
		var b strings.Builder
		b.WriteString(focusHeaderLine(scan, req, counts, 0, token))
		b.WriteString(focusEmptyLine(req))
		return clipFocusOutput(b.String(), maxRunes, maxBytes)
	}
	maxShown := len(shown)
	worstHeader := focusHeaderLine(scan, req, counts, maxShown, token)
	worstCap := focusCapNotice(maxShown, counts.Matched)
	worstLimit := ""
	if counts.Matched > maxShown {
		worstLimit = focusLimitFooter(req, maxShown, counts.Matched)
	}
	worstTailRunes := max(utf8.RuneCountInString(worstCap), utf8.RuneCountInString(worstLimit))
	worstTailBytes := max(len(worstCap), len(worstLimit))
	budgetRunes := maxRunes - utf8.RuneCountInString(worstHeader) - worstTailRunes
	budgetBytes := maxBytes - len(worstHeader) - worstTailBytes
	blocks := make([]string, 0, maxShown)
	usedRunes, usedBytes := 0, 0
	capReached := false
	if budgetRunes < 0 || budgetBytes < 0 {
		capReached = true
	} else {
		for _, item := range shown {
			block := formatFocusBookmarkBlock(item, token)
			blockRunes, blockBytes := utf8.RuneCountInString(block), len(block)
			if usedRunes+blockRunes > budgetRunes || usedBytes+blockBytes > budgetBytes {
				capReached = true
				break
			}
			blocks = append(blocks, block)
			usedRunes += blockRunes
			usedBytes += blockBytes
		}
	}
	emitted := len(blocks)
	var out strings.Builder
	out.WriteString(focusHeaderLine(scan, req, counts, emitted, token))
	for _, block := range blocks {
		out.WriteString(block)
	}
	if capReached {
		out.WriteString(focusCapNotice(emitted, counts.Matched))
	} else if counts.Matched > emitted {
		out.WriteString(focusLimitFooter(req, emitted, counts.Matched))
	}
	text := out.String()
	if utf8.RuneCountInString(text) > maxRunes || len(text) > maxBytes {
		return clipFocusOutput(text, maxRunes, maxBytes)
	}
	return text
}

// clipRunesBytes clips s to at most maxRunes runes and maxBytes UTF-8 bytes.
func clipRunesBytes(s string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		size := utf8.RuneLen(r)
		if size < 0 {
			size = utf8.RuneLen(utf8.RuneError)
		}
		if b.Len()+size > maxBytes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func clipFocusOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	const note = "\n[output truncated: narrow the filters or lower limit]"
	noteRunes, noteBytes := utf8.RuneCountInString(note), len(note)
	if noteRunes > maxRunes || noteBytes > maxBytes {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, maxRunes-noteRunes, maxBytes-noteBytes) + note
}
