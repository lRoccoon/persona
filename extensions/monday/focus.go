package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxFocusOutputRunes = 90000
	maxFocusOutputBytes = 90000
	// focusPageRecentDays is the list page quick filter's fixed recent window.
	focusPageRecentDays = 7
)

type focusRequest struct {
	BoardID int64
	Filter  string
	Days    int
	Status  string
	Query   string
	Limit   int
}

type focusArgs = focusRequest

type focusScan struct {
	Items   []item
	Pages   int
	HasMore bool
}

type focusCounts struct {
	Scanned int
	Scoped  int
	Recent  int
	Stale   int
	Matched int
	Shown   int
}

// nowTime returns the extension's injectable clock in UTC so results do not
// depend on the process local time zone.
func (a *app) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}

// parseFocusTime parses RFC3339 timestamps including offsets and fractional
// seconds of arbitrary precision. Precision beyond nanoseconds is truncated,
// matching Go's time parsing behavior on older toolchains.
func parseFocusTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil && t.Year() > 0 {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil && t.Year() > 0 {
		return t.UTC(), true
	}
	if normalized, ok := trimTimestampFraction(s); ok {
		if t, err := time.Parse(time.RFC3339Nano, normalized); err == nil && t.Year() > 0 {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// trimTimestampFraction shortens fractional second digits beyond nine so
// arbitrary-precision RFC3339 fractional timestamps parse on every Go
// toolchain.
func trimTimestampFraction(s string) (string, bool) {
	dot := strings.IndexAny(s, ".,")
	if dot < 0 {
		return "", false
	}
	i := dot + 1
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i-(dot+1) <= 9 {
		return "", false
	}
	return s[:dot+1] + s[dot+1:dot+10] + s[i:], true
}

// focusItemActivity returns the item's activity time: updated_at, falling back
// to created_at when updated_at is empty or cannot be parsed.
func focusItemActivity(item item) (time.Time, bool) {
	if t, ok := parseFocusTime(item.UpdatedAt); ok {
		return t, true
	}
	return parseFocusTime(item.CreatedAt)
}

// focusItemIsRecent reports whether the item's activity time falls inside the
// inclusive UTC window [now-days, now].
func focusItemIsRecent(item item, now time.Time, days int) bool {
	if days <= 0 {
		return false
	}
	activity, ok := focusItemActivity(item)
	if !ok {
		return false
	}
	u := now.UTC()
	start := u.Add(-time.Duration(days) * 24 * time.Hour)
	return !activity.Before(start) && !activity.After(u)
}

func focusFilterMatches(item item, filter string, now time.Time, days int) bool {
	switch filter {
	case "all", "":
		return true
	case "recent":
		return focusItemIsRecent(item, now, days)
	case "stale":
		return !focusItemIsRecent(item, now, days)
	default:
		return false
	}
}

// focusItemMatchesPageFilter applies the list page quick filter. The page
// filter has no days argument and uses a fixed 7-day recent window.
func focusItemMatchesPageFilter(item item, filter string, now time.Time) bool {
	switch filter {
	case "", "all":
		return true
	case "recent":
		return focusItemIsRecent(item, now, focusPageRecentDays)
	case "stale":
		return !focusItemIsRecent(item, now, focusPageRecentDays)
	default:
		return false
	}
}

func boardColumnTypes(board board) map[string]string {
	types := map[string]string{}
	for _, column := range board.Columns {
		if column.ID != "" {
			types[column.ID] = column.Type
		}
	}
	return types
}

func boardColumnTitles(board board) map[string]string {
	titles := map[string]string{}
	for _, column := range board.Columns {
		if column.ID != "" && column.Title != "" {
			titles[column.ID] = column.Title
		}
	}
	return titles
}

// columnValueTexts returns the visible text of one column value plus any
// status label or text field carried in its JSON value, so a status filter
// matches either column text or the status column's value.
func columnValueTexts(columnID, text, value string, types map[string]string) []string {
	texts := []string{text}
	if types[columnID] == "status" || strings.Contains(value, "\"label\"") || strings.Contains(value, "\"text\"") {
		var parsed map[string]any
		if json.Unmarshal([]byte(value), &parsed) == nil {
			for _, key := range []string{"label", "text"} {
				if s, ok := parsed[key].(string); ok {
					texts = append(texts, s)
				}
			}
		}
	}
	return texts
}

func normalizedMatchText(value, token string) string {
	return strings.ToLower(strings.TrimSpace(cleanInlineText(redactedInline(value, token))))
}

// focusItemMatchesStatus matches the status argument case-insensitively
// against column text and status column label values.
func focusItemMatchesStatus(item item, status, token string, board board) bool {
	needle := strings.ToLower(strings.TrimSpace(cleanInlineText(status)))
	if needle == "" {
		return true
	}
	types := boardColumnTypes(board)
	for _, column := range item.ColumnValues {
		for _, candidate := range columnValueTexts(column.ID, column.Text, column.Value, types) {
			if normalized := normalizedMatchText(candidate, token); normalized != "" && strings.Contains(normalized, needle) {
				return true
			}
		}
	}
	return false
}

func focusItemSearchText(item item, token string, board board) string {
	parts := []string{cleanInlineText(redactedInline(item.Name, token))}
	types := boardColumnTypes(board)
	for _, column := range item.ColumnValues {
		for _, candidate := range columnValueTexts(column.ID, column.Text, column.Value, types) {
			parts = append(parts, cleanInlineText(redactedInline(candidate, token)))
		}
	}
	return strings.ToLower(strings.Join(parts, "\n"))
}

// focusItemMatchesQuery matches a case-insensitive substring over the item name
// and column value text.
func focusItemMatchesQuery(item item, query, token string, board board) bool {
	if query == "" {
		return true
	}
	needle := strings.ToLower(strings.TrimSpace(cleanInlineText(query)))
	if needle == "" {
		return true
	}
	return strings.Contains(focusItemSearchText(item, token, board), needle)
}

func sortFocusItems(items []item) {
	sort.SliceStable(items, func(i, j int) bool {
		ai, aok := focusItemActivity(items[i])
		bi, bok := focusItemActivity(items[j])
		if aok != bok {
			return aok
		}
		if aok && !ai.Equal(bi) {
			return ai.After(bi)
		}
		return items[i].ID < items[j].ID
	})
}

func validFocusCursor(cursor string) bool {
	return len(cursor) <= 2048 && !strings.ContainsAny(cursor, "\x00\r\n\"'")
}

// scanFocusItems reads up to maxFocusPages pages of the existing items_page
// cursor API, deduplicating item IDs and stopping on empty batches, repeated
// or invalid cursors. HasMore is true only when the scan stopped at the page
// cap while the server returned an unseen non-empty cursor.
func scanFocusItems(ctx context.Context, c *client, boardID int64) (focusScan, error) {
	var scan focusScan
	seenItemIDs := map[int64]bool{}
	seenCursors := map[string]bool{"": true}
	cursor := ""
	for page := 0; page < maxFocusPages; page++ {
		if err := ctx.Err(); err != nil {
			return focusScan{}, err
		}
		batch, err := c.items(ctx, boardID, cursor)
		if err != nil {
			return focusScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Items {
			if item.ID <= 0 || seenItemIDs[item.ID] {
				continue
			}
			seenItemIDs[item.ID] = true
			scan.Items = append(scan.Items, item)
		}
		if len(batch.Items) == 0 {
			scan.HasMore = false
			return scan, nil
		}
		next := batch.Cursor
		if next == "" || seenCursors[next] || !validFocusCursor(next) {
			scan.HasMore = false
			return scan, nil
		}
		if page+1 == maxFocusPages {
			scan.HasMore = true
			return scan, nil
		}
		seenCursors[next] = true
		cursor = next
	}
	return scan, nil
}

// summarizeFocus applies the status and query filters before every bucket
// count, then applies the focus filter, sorts and truncates to limit.
func summarizeFocus(scan focusScan, req focusRequest, boardInfo board, now time.Time, token string) ([]item, focusCounts) {
	counts := focusCounts{Scanned: len(scan.Items)}
	scoped := make([]item, 0, len(scan.Items))
	for _, item := range scan.Items {
		if req.Status != "" && !focusItemMatchesStatus(item, req.Status, token, boardInfo) {
			continue
		}
		if !focusItemMatchesQuery(item, req.Query, token, boardInfo) {
			continue
		}
		scoped = append(scoped, item)
	}
	counts.Scoped = len(scoped)
	for _, item := range scoped {
		if focusItemIsRecent(item, now, req.Days) {
			counts.Recent++
		} else {
			counts.Stale++
		}
	}
	matched := make([]item, 0, len(scoped))
	for _, item := range scoped {
		if focusFilterMatches(item, req.Filter, now, req.Days) {
			matched = append(matched, item)
		}
	}
	sortFocusItems(matched)
	counts.Matched = len(matched)
	if req.Limit > 0 && len(matched) > req.Limit {
		matched = matched[:req.Limit]
	}
	counts.Shown = len(matched)
	return matched, counts
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func focusFilterLabel(filter string) string {
	if filter == "" {
		return "all"
	}
	return filter
}

func focusBoardLabel(boardID int64, boardInfo board, token string) string {
	if boardInfo.Name != "" {
		name := clipText(redactedInline(boardInfo.Name, token), 200)
		if name != "" {
			return fmt.Sprintf("Board #%d: %s", boardID, name)
		}
	}
	return fmt.Sprintf("Board #%d", boardID)
}

func focusHeaderLine(scan focusScan, req focusRequest, counts focusCounts, boardLabel, statusLabel, queryLabel string, showing int) string {
	return fmt.Sprintf("Monday focus | board: %s | filter: %s | days: %d | status: %s | query: %s | items scanned: %d | pages scanned: %d | has more pages: %s | scoped items: %d | recent: %d | stale: %d | matched: %d | showing: %d\n",
		boardLabel, focusFilterLabel(req.Filter), req.Days, statusLabel, queryLabel, counts.Scanned, scan.Pages, yesNo(scan.HasMore),
		counts.Scoped, counts.Recent, counts.Stale, counts.Matched, showing)
}

func focusEmptyLine(req focusRequest) string {
	return fmt.Sprintf("No items match filter %q on board #%d in the scanned pages.\n", focusFilterLabel(req.Filter), req.BoardID)
}

func focusMoreFooter(scan focusScan) string {
	if !scan.HasMore {
		return ""
	}
	return fmt.Sprintf("More pages remain unscanned at the %d-page scan limit; narrow status or query filters to see more.\n", maxFocusPages)
}

func focusLimitFooter(req focusRequest, shown, matched int) string {
	if matched <= shown {
		return ""
	}
	if req.Limit >= maxFocusLimit {
		return fmt.Sprintf("Showing first %d of %d matched items; narrow status or query to see more.\n", shown, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched items; raise limit (up to %d) or narrow status or query to see more.\n", shown, matched, maxFocusLimit)
}

func focusCapFooter(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched items (output cap reached).\n", emitted, matched)
}

// formatFocusItemBlock renders one complete item entry. Every dynamic field is
// normalized and redacted exactly once from its own source text.
func formatFocusItemBlock(item item, boardInfo board, token string) string {
	name := clipText(redactedInline(item.Name, token), 500)
	if name == "" {
		name = "(no title)"
	}
	updated := clipText(redactedInline(item.UpdatedAt, token), 100)
	if updated == "" {
		updated = "unknown"
	}
	created := clipText(redactedInline(item.CreatedAt, token), 100)
	if created == "" {
		created = "unknown"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- Item #%d: %s\n", item.ID, name)
	fmt.Fprintf(&b, "  Updated: %s | Created: %s\n", updated, created)
	if link := safeBoardLink(item.URL, token); link != "" {
		fmt.Fprintf(&b, "  URL: %s\n", link)
	}
	titles := boardColumnTitles(boardInfo)
	types := boardColumnTypes(boardInfo)
	for _, column := range item.ColumnValues {
		values := columnValueTexts(column.ID, column.Text, column.Value, types)
		shown := ""
		for _, candidate := range values {
			if cleaned := clipText(redactedInline(candidate, token), 1000); cleaned != "" {
				shown = cleaned
				break
			}
		}
		if shown == "" {
			continue
		}
		label := titles[column.ID]
		if label == "" {
			label = column.ID
		}
		label = clipText(redactedInline(label, token), 200)
		if label == "" {
			label = "column"
		}
		fmt.Fprintf(&b, "  %s: %s\n", label, shown)
	}
	return b.String()
}

// formatFocusReport renders only counts derived from the scanned pages and
// the matched items in deterministic order.
func formatFocusReport(scan focusScan, req focusRequest, boardInfo board, shown []item, counts focusCounts, now time.Time, token string) string {
	return formatFocusReportBudget(scan, req, boardInfo, shown, counts, now, token, maxFocusOutputRunes, maxFocusOutputBytes)
}

// formatFocusReportBudget assembles the report within both the rune and byte
// budgets, reserving space for the worst-case header and tail notice and
// emitting whole item blocks only.
func formatFocusReportBudget(scan focusScan, req focusRequest, boardInfo board, shown []item, counts focusCounts, now time.Time, token string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	boardLabel := focusBoardLabel(req.BoardID, boardInfo, token)
	statusLabel := "none"
	if req.Status != "" {
		statusLabel = fmt.Sprintf("%q", clipText(redactedInline(req.Status, token), maxFocusStatusRunes))
	}
	queryLabel := "none"
	if req.Query != "" {
		queryLabel = fmt.Sprintf("%q", clipText(redactedInline(req.Query, token), maxFocusQueryRunes))
	}
	totalMatched := max(counts.Matched, len(shown))
	if len(shown) == 0 {
		var b strings.Builder
		b.WriteString(focusHeaderLine(scan, req, counts, boardLabel, statusLabel, queryLabel, 0))
		b.WriteString(focusEmptyLine(req))
		b.WriteString(focusMoreFooter(scan))
		return clipFocusOutput(b.String(), maxRunes, maxBytes)
	}
	maxShown := len(shown)
	worstHeader := focusHeaderLine(scan, req, counts, boardLabel, statusLabel, queryLabel, maxShown)
	worstCap := focusCapFooter(maxShown, totalMatched)
	worstLimit := ""
	if totalMatched > req.Limit {
		worstLimit = focusLimitFooter(req, maxShown, totalMatched)
	}
	worstLimitMore := worstLimit + focusMoreFooter(scan)
	worstTailRunes := max(utf8.RuneCountInString(worstCap), utf8.RuneCountInString(worstLimitMore))
	worstTailBytes := max(len(worstCap), len(worstLimitMore))
	budgetRunes := maxRunes - utf8.RuneCountInString(worstHeader) - worstTailRunes
	budgetBytes := maxBytes - len(worstHeader) - worstTailBytes
	blocks := make([]string, 0, maxShown)
	usedRunes, usedBytes := 0, 0
	capReached := false
	if budgetRunes < 0 || budgetBytes < 0 {
		capReached = true
	} else {
		for _, entry := range shown {
			block := formatFocusItemBlock(entry, boardInfo, token)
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
	out.WriteString(focusHeaderLine(scan, req, counts, boardLabel, statusLabel, queryLabel, emitted))
	for _, block := range blocks {
		out.WriteString(block)
	}
	if capReached {
		out.WriteString(focusCapFooter(emitted, totalMatched))
	} else {
		out.WriteString(focusLimitFooter(req, emitted, totalMatched))
		out.WriteString(focusMoreFooter(scan))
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
