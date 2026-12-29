package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxFocusScanPages bounds how many 50-issue pages youtrack_focus may read.
	maxFocusScanPages     = 5
	defaultFocusScanPages = 2
	maxFocusDays          = 90
	defaultFocusDays      = 7
	maxFocusLimit         = 50
	defaultFocusLimit     = 20
	maxFocusQueryRunes    = 200
	maxFocusProjectRunes  = 200
	focusPageSize         = 50
	maxFocusOutputRunes   = 90000
	maxFocusOutputBytes   = 90000
	// focusPageRecentDays is the list page quick filter's recent window.
	focusPageRecentDays = 7
)

type focusRequest struct {
	Project string
	Query   string
	Filter  string
	Days    int
	Pages   int
	Limit   int
}

type focusArgs = focusRequest

type focusScan struct {
	Issues  []issue
	Items   []issue
	Pages   int
	HasMore bool
}

func (s focusScan) scannedIssues() []issue {
	if len(s.Issues) > 0 {
		return s.Issues
	}
	return s.Items
}

type focusCounts struct {
	Scanned   int
	Scoped    int
	Recent    int
	Discussed int
	Matched   int
	Shown     int
}

// nowTime returns the extension's injectable clock in UTC so results do not
// depend on the process local time zone.
func (a *app) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}

// issueIsRecent reports whether Updated falls inside the inclusive UTC
// millisecond window [now-days, now].
func issueIsRecent(item issue, now time.Time, days int) bool {
	if days <= 0 || item.Updated <= 0 {
		return false
	}
	u := now.UTC()
	end := u.UnixMilli()
	start := u.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	return item.Updated >= start && item.Updated <= end
}

func focusFilterMatches(item issue, filter string, now time.Time, days int) bool {
	switch filter {
	case "all", "":
		return true
	case "recent":
		return issueIsRecent(item, now, days)
	case "discussed":
		return item.CommentsCount > 0
	default:
		return false
	}
}

// focusIssueMatchesPageFilter applies the list page quick filter. The page
// filter has no days argument and uses a fixed 7-day recent window.
func focusIssueMatchesPageFilter(item issue, filter string, now time.Time) bool {
	switch filter {
	case "":
		return true
	case "recent":
		return issueIsRecent(item, now, focusPageRecentDays)
	case "discussed":
		return item.CommentsCount > 0
	default:
		return false
	}
}

// issueInProject matches an exact project ID or ShortName, ignoring case.
func issueInProject(item issue, project string) bool {
	if project == "" {
		return true
	}
	target := cleanInlineText(project)
	id := cleanInlineText(item.Project.ID)
	short := cleanInlineText(item.Project.ShortName)
	return (id != "" && strings.EqualFold(id, target)) || (short != "" && strings.EqualFold(short, target))
}

func focusIssueSearchText(item issue, token string) string {
	parts := []string{
		cleanInlineText(redactedInline(item.IDReadable, token)),
		cleanInlineText(redactedInline(item.Summary, token)),
		cleanInlineText(redactedInline(item.Description, token)),
		cleanInlineText(redactedInline(item.Project.Name, token)),
		cleanInlineText(redactedInline(item.Project.ShortName, token)),
	}
	return strings.ToLower(strings.Join(parts, "\n"))
}

// focusIssueMatchesQuery matches a case-insensitive substring over the five
// documented fields. Both the query and the searchable text are normalized
// first so control characters and invisible format characters cannot split a
// match, while ordinary punctuation and spacing stay intact.
func focusIssueMatchesQuery(item issue, query, token string) bool {
	if query == "" {
		return true
	}
	needle := strings.ToLower(strings.TrimSpace(cleanInlineText(query)))
	if needle == "" {
		return true
	}
	return strings.Contains(focusIssueSearchText(item, token), needle)
}

func sortFocusIssues(items []issue) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Updated != b.Updated {
			return a.Updated > b.Updated
		}
		if a.IDReadable != b.IDReadable {
			return a.IDReadable < b.IDReadable
		}
		return a.ID < b.ID
	})
}

// scanFocusIssues reads pages 0 through pages-1 of the existing assigned
// issues endpoint using the fixed $top=50/$skip pagination, deduplicating by
// issue ID and stopping early on an empty or short page.
func scanFocusIssues(ctx context.Context, c *client, pages int) (focusScan, error) {
	var scan focusScan
	seenID := map[string]bool{}
	lastFull := false
	for page := 0; page < pages; page++ {
		if err := ctx.Err(); err != nil {
			return focusScan{}, err
		}
		batch, err := c.issues(ctx, page*focusPageSize)
		if err != nil {
			return focusScan{}, err
		}
		scan.Pages++
		for _, item := range batch {
			if item.ID == "" || seenID[item.ID] {
				continue
			}
			seenID[item.ID] = true
			scan.Issues = append(scan.Issues, item)
		}
		if len(batch) < focusPageSize {
			scan.HasMore = false
			return scan, nil
		}
		lastFull = true
	}
	scan.HasMore = false
	if lastFull && pages > 0 {
		// The last allowed page was full: probe one further page to tell an
		// exact pages*50 total apart from unseen issues. The probe is not
		// counted in Pages or Issues.
		if err := ctx.Err(); err != nil {
			return focusScan{}, err
		}
		probe, err := c.issues(ctx, pages*focusPageSize)
		if err != nil {
			return focusScan{}, err
		}
		for _, item := range probe {
			if item.ID != "" && !seenID[item.ID] {
				scan.HasMore = true
				break
			}
		}
	}
	return scan, nil
}

// summarizeFocus applies the project scope and query filter before every
// bucket count, then applies the focus filter, sorts and truncates to limit.
func summarizeFocus(scan focusScan, req focusRequest, now time.Time, tokens ...string) ([]issue, focusCounts) {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	issues := scan.scannedIssues()
	counts := focusCounts{Scanned: len(issues)}
	scoped := make([]issue, 0, len(issues))
	for _, item := range issues {
		if !issueInProject(item, req.Project) {
			continue
		}
		if !focusIssueMatchesQuery(item, req.Query, token) {
			continue
		}
		scoped = append(scoped, item)
	}
	counts.Scoped = len(scoped)
	for _, item := range scoped {
		if issueIsRecent(item, now, req.Days) {
			counts.Recent++
		}
		if item.CommentsCount > 0 {
			counts.Discussed++
		}
	}
	matched := make([]issue, 0, len(scoped))
	for _, item := range scoped {
		if focusFilterMatches(item, req.Filter, now, req.Days) {
			matched = append(matched, item)
		}
	}
	sortFocusIssues(matched)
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

// formatFocusIssueBlock renders one complete issue entry. Every dynamic field
// is normalized and redacted exactly once from its own source text.
func formatFocusIssueBlock(item issue, token string) string {
	idReadable := clipText(redactedInline(item.IDReadable, token), 128)
	if idReadable == "" {
		idReadable = clipText(redactedInline(item.ID, token), 128)
	}
	if idReadable == "" {
		idReadable = "unknown"
	}
	summary := clipText(redactedInline(item.Summary, token), 500)
	if summary == "" {
		summary = "(no summary)"
	}
	id := clipText(redactedInline(item.ID, token), 128)
	if id == "" {
		id = "unknown"
	}
	projectName := clipText(redactedInline(item.Project.Name, token), 200)
	if projectName == "" {
		projectName = "none"
	}
	shortName := clipText(redactedInline(item.Project.ShortName, token), 100)
	project := projectName
	if shortName != "" {
		project = projectName + " (" + shortName + ")"
	}
	comments := item.CommentsCount
	if comments < 0 {
		comments = 0
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- Issue %s: %s\n", idReadable, summary)
	fmt.Fprintf(&b, "  Database ID: %s | project: %s | updated: %s | comments: %d\n",
		id, project, issueTime(item.Updated), comments)
	if desc := redactedMultiline(item.Description, token); desc != "" {
		flat := strings.Join(strings.Fields(desc), " ")
		if flat != "" {
			fmt.Fprintf(&b, "  Description: %s\n", clipText(flat, 500))
		}
	}
	return b.String()
}

func focusFilterLabel(filter string) string {
	if filter == "" {
		return "all"
	}
	return filter
}

func focusHeaderLine(scan focusScan, req focusRequest, counts focusCounts, projectLabel, queryLabel string, showing int) string {
	return fmt.Sprintf("YouTrack focus | filter: %s | project: %s | query: %s | days: %d | issues scanned: %d | pages scanned: %d | has more pages: %s | scoped issues: %d | recent: %d | discussed: %d | matched: %d | showing: %d\n",
		focusFilterLabel(req.Filter), projectLabel, queryLabel, req.Days, counts.Scanned, scan.Pages, yesNo(scan.HasMore),
		counts.Scoped, counts.Recent, counts.Discussed, counts.Matched, showing)
}

func focusEmptyLine(req focusRequest) string {
	return fmt.Sprintf("No issues match filter %q in the scanned pages.\n", focusFilterLabel(req.Filter))
}

func focusMoreFooter(pages int, hasMore bool) string {
	if !hasMore {
		return ""
	}
	if pages < maxFocusScanPages {
		return "More pages remain unscanned; increase pages (up to 5) or narrow the filters.\n"
	}
	return "More pages remain unscanned at the 5-page scan limit; narrow the filters to see more.\n"
}

func focusLimitFooter(req focusRequest, shown, matched int) string {
	if matched <= shown {
		return ""
	}
	if req.Limit >= maxFocusLimit {
		return fmt.Sprintf("Showing first %d of %d matched issues; narrow project, query, or filter to see more.\n", shown, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched issues; raise limit (up to %d) or narrow project, query, or filter to see more.\n", shown, matched, maxFocusLimit)
}

func focusCapFooter(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched issues; (output cap reached).\n", emitted, matched)
}

// formatFocusReport renders only counts derived from the scanned pages and
// the matched issues in deterministic order.
func formatFocusReport(scan focusScan, req focusRequest, shown []issue, counts focusCounts, now time.Time, token string) string {
	return formatFocusReportBudget(scan, req, shown, counts, now, token, maxFocusOutputRunes, maxFocusOutputBytes)
}

// formatFocusReportBudget assembles the report within both the rune and byte
// budgets. It reserves space for the worst-case header at the maximum shown
// count and for the worst-case tail notice in both runes and bytes, adds whole
// issue blocks one by one, reports the actual emitted showing count, and says
// explicitly when the output cap stopped early.
func formatFocusReportBudget(scan focusScan, req focusRequest, shown []issue, counts focusCounts, now time.Time, token string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	projectLabel := "all"
	if req.Project != "" {
		projectLabel = clipText(redactedInline(req.Project, token), 128)
		if projectLabel == "" {
			projectLabel = "unknown"
		}
	}
	queryLabel := "none"
	if req.Query != "" {
		queryLabel = fmt.Sprintf("%q", clipText(redactedInline(req.Query, token), maxFocusQueryRunes))
	}
	totalMatched := max(counts.Matched, len(shown))
	if len(shown) == 0 {
		var b strings.Builder
		b.WriteString(focusHeaderLine(scan, req, counts, projectLabel, queryLabel, 0))
		b.WriteString(focusEmptyLine(req))
		b.WriteString(focusMoreFooter(req.Pages, scan.HasMore))
		return clipFocusOutput(b.String(), maxRunes, maxBytes)
	}
	maxShown := len(shown)
	worstHeader := focusHeaderLine(scan, req, counts, projectLabel, queryLabel, maxShown)
	worstCap := focusCapFooter(maxShown, totalMatched)
	worstLimit := ""
	if totalMatched > req.Limit {
		worstLimit = focusLimitFooter(req, maxShown, totalMatched)
	}
	worstLimitMore := worstLimit + focusMoreFooter(req.Pages, scan.HasMore)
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
		for _, item := range shown {
			block := formatFocusIssueBlock(item, token)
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
	out.WriteString(focusHeaderLine(scan, req, counts, projectLabel, queryLabel, emitted))
	for _, block := range blocks {
		out.WriteString(block)
	}
	if capReached {
		out.WriteString(focusCapFooter(emitted, totalMatched))
	} else {
		out.WriteString(focusLimitFooter(req, emitted, totalMatched))
		out.WriteString(focusMoreFooter(req.Pages, scan.HasMore))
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
