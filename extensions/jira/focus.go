package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxFocusScanPages bounds how many search pages jira_focus may read.
	maxFocusScanPages     = 5
	defaultFocusScanPages = 2
	maxFocusDays          = 90
	defaultFocusDays      = 7
	maxFocusLimit         = 50
	defaultFocusLimit     = 20
	maxFocusOutputRunes   = 90000
	maxFocusOutputBytes   = 90000
	// focusPageRecentDays is the issue list quick filter's recent window.
	focusPageRecentDays     = 7
	maxFocusQueryRunes      = 200
	maxFocusProjectRunes    = 200
	maxFocusPriorityRunes   = 100
	maxFocusQueryLabelRunes = 80
)

// Jira returns Updated as either RFC3339 or a millisecond timestamp with a
// numeric offset such as 2026-11-09T10:00:00.000+0800.
const (
	jiraUpdatedMillisLayout = "2006-01-02T15:04:05.999999999-0700"
	jiraUpdatedLayout       = "2006-01-02T15:04:05-0700"
)

// focusIssue pairs an issue with its parsed UTC update time. Both formats are
// normalized to UTC so results do not depend on the process local time zone.
type focusIssue struct {
	item       issue
	updated    time.Time
	source     string
	hasUpdated bool
}

func parseJiraUpdated(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, jiraUpdatedMillisLayout, jiraUpdatedLayout} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func focusIssueInfo(item issue) focusIssue {
	raw := strings.TrimSpace(item.Fields.Updated)
	parsed, ok := parseJiraUpdated(raw)
	return focusIssue{item: item, updated: parsed, source: raw, hasUpdated: ok}
}

func focusCutoff(now time.Time, days int) time.Time {
	return now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
}

// focusIsRecent reports whether the issue was updated within the last days
// days, including the exact boundary, using the injected UTC clock.
func focusIsRecent(fi focusIssue, now time.Time, days int) bool {
	if !fi.hasUpdated || days <= 0 {
		return false
	}
	return !fi.updated.Before(focusCutoff(now, days))
}

// focusIsStale reports whether the issue was last updated more than days days
// ago.
func focusIsStale(fi focusIssue, now time.Time, days int) bool {
	if !fi.hasUpdated || days <= 0 {
		return false
	}
	return fi.updated.Before(focusCutoff(now, days))
}

func focusFilterMatches(fi focusIssue, filter string, now time.Time, days int) bool {
	switch filter {
	case "", "all":
		return true
	case "recent":
		return focusIsRecent(fi, now, days)
	case "stale":
		return focusIsStale(fi, now, days)
	default:
		return false
	}
}

// issueMatchesPageFocusFilter applies the list page quick filter, whose recent
// and stale windows are fixed at 7 days.
func issueMatchesPageFocusFilter(fi focusIssue, filter string, now time.Time) bool {
	switch filter {
	case "":
		return true
	case "recent":
		return focusIsRecent(fi, now, focusPageRecentDays)
	case "stale":
		return focusIsStale(fi, now, focusPageRecentDays)
	default:
		return false
	}
}

// focusInScope applies the optional project and priority scope. Project matches
// either Fields.Project.Key or Fields.Project.Name exactly and
// case-insensitively; priority matches Fields.Priority.Name the same way.
func focusInScope(fi focusIssue, project, priority string) bool {
	if project != "" {
		key := strings.TrimSpace(fi.item.Fields.Project.Key)
		name := strings.TrimSpace(fi.item.Fields.Project.Name)
		if !strings.EqualFold(key, project) && !strings.EqualFold(name, project) {
			return false
		}
	}
	if priority != "" {
		if !strings.EqualFold(strings.TrimSpace(fi.item.Fields.Priority.Name), priority) {
			return false
		}
	}
	return true
}

// focusMatchText removes controls, BiDi overrides and invisible formatting
// characters and folds case, so a query cannot be broken or bypassed by
// zero-width characters inserted into a field or the query.
func focusMatchText(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsControl(r) || isRemovableFormat(r) {
			continue
		}
		if unicode.IsSpace(r) {
			space = true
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

func focusQueryMatches(item issue, query string) bool {
	needle := focusMatchText(query)
	if needle == "" {
		return true
	}
	fields := [...]string{
		item.Key,
		item.Fields.Summary,
		item.Fields.Project.Key,
		item.Fields.Project.Name,
		item.Fields.Status.Name,
		item.Fields.IssueType.Name,
		item.Fields.Priority.Name,
	}
	for _, field := range fields {
		if strings.Contains(focusMatchText(field), needle) {
			return true
		}
	}
	return false
}

// sortFocusIssues orders by parsed Updated descending with unparseable times
// last, and by issue Key ascending within the same update time.
func sortFocusIssues(items []focusIssue) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.hasUpdated != b.hasUpdated {
			return a.hasUpdated
		}
		if a.hasUpdated && !a.updated.Equal(b.updated) {
			return a.updated.After(b.updated)
		}
		if a.item.Key != b.item.Key {
			return a.item.Key < b.item.Key
		}
		return a.item.ID < b.item.ID
	})
}

type focusScan struct {
	Items   []focusIssue
	Pages   int
	HasMore bool
}

func focusDedupeKey(item issue) string {
	if key := strings.TrimSpace(item.Key); key != "" {
		return "key:" + key
	}
	if id := strings.TrimSpace(item.ID); id != "" {
		return "id:" + id
	}
	return ""
}

// scanFocusIssues reads up to pages pages of the existing assigned issue
// search, advancing with searchPage.next() and nextPageToken. It deduplicates
// issues by Key (or ID when Key is empty), stops early on an empty page, a
// missing or invalid next token, a repeated token cycle, or after pages pages,
// and reports whether an unread next page remains.
func scanFocusIssues(ctx context.Context, cl *client, pages int) (focusScan, error) {
	var scan focusScan
	if cl == nil {
		return scan, errors.New("Jira instance URL is not configured")
	}
	seen := map[string]bool{}
	seenTokens := map[string]bool{"": true}
	token := ""
	for page := 1; page <= pages; page++ {
		batch, err := cl.search(ctx, token)
		if err != nil {
			return focusScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Issues {
			key := focusDedupeKey(item)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			scan.Items = append(scan.Items, focusIssueInfo(item))
		}
		next := batch.next()
		if len(batch.Issues) == 0 || next == "" || next == token || seenTokens[next] ||
			validPageToken(next) != nil || utf8.RuneCountInString(next) > wire.StringMost {
			scan.HasMore = false
			return scan, nil
		}
		if page == pages {
			scan.HasMore = true
			return scan, nil
		}
		seenTokens[next] = true
		token = next
	}
	return scan, nil
}

type focusArgs struct {
	project  string
	priority string
	query    string
	filter   string
	days     int
	pages    int
	limit    int
}

type focusCounts struct {
	Scanned int
	Scoped  int
	Matched int
}

// summarizeFocus scopes scanned issues by project and priority before
// computing counts, then applies the query and time filter, sorts matched
// issues deterministically and returns every matched candidate (limit is
// applied when the report is assembled).
func summarizeFocus(scan focusScan, args focusArgs, now time.Time) ([]focusIssue, focusCounts) {
	counts := focusCounts{Scanned: len(scan.Items)}
	scoped := make([]focusIssue, 0, len(scan.Items))
	for _, fi := range scan.Items {
		if !focusInScope(fi, args.project, args.priority) {
			continue
		}
		scoped = append(scoped, fi)
	}
	counts.Scoped = len(scoped)
	matched := make([]focusIssue, 0, len(scoped))
	for _, fi := range scoped {
		if !focusQueryMatches(fi.item, args.query) {
			continue
		}
		if !focusFilterMatches(fi, args.filter, now, args.days) {
			continue
		}
		matched = append(matched, fi)
	}
	sortFocusIssues(matched)
	counts.Matched = len(matched)
	return matched, counts
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func focusStateLabel(fi focusIssue, now time.Time, days int) string {
	switch {
	case !fi.hasUpdated:
		return "unknown"
	case focusIsRecent(fi, now, days):
		return "recent"
	case focusIsStale(fi, now, days):
		return "stale"
	default:
		return "unknown"
	}
}

// formatFocusIssueBlock renders one complete issue entry. Every dynamic field
// is normalized and redacted exactly once from its own source text.
func formatFocusIssueBlock(fi focusIssue, now time.Time, days int, token string) string {
	var b strings.Builder
	key := redactedInline(fi.item.Key, token)
	if key == "" {
		key = redactedInline(fi.item.ID, token)
	}
	if key == "" {
		key = "?"
	}
	summary := redactedInline(fi.item.Fields.Summary, token)
	fmt.Fprintf(&b, "- %s: %s\n", clipText(key, 128), clipText(summary, 500))
	projectName := redactedInline(fi.item.Fields.Project.Name, token)
	projectKey := redactedInline(fi.item.Fields.Project.Key, token)
	project := projectName
	if projectKey != "" && projectName != "" {
		project = projectName + " (" + projectKey + ")"
	} else if project == "" {
		project = projectKey
	}
	if project == "" {
		project = "unknown"
	}
	issueType := redactedInline(fi.item.Fields.IssueType.Name, token)
	if issueType == "" {
		issueType = "unknown"
	}
	status := redactedInline(fi.item.Fields.Status.Name, token)
	if status == "" {
		status = "unknown"
	}
	priority := redactedInline(fi.item.Fields.Priority.Name, token)
	if priority == "" {
		priority = "none"
	}
	assignee := "unassigned"
	if fi.item.Fields.Assignee != nil {
		if name := redactedInline(fi.item.Fields.Assignee.DisplayName, token); name != "" {
			assignee = name
		}
	}
	updated := "unknown"
	if fi.source != "" {
		if cleaned := redactedInline(fi.source, token); cleaned != "" {
			updated = cleaned
		}
	}
	fmt.Fprintf(&b, "  ID: %s | project: %s | type: %s | status: %s | priority: %s | assignee: %s | updated: %s | state: %s\n",
		clipText(redactedInline(fi.item.ID, token), 128), clipText(project, 200), clipText(issueType, 100),
		clipText(status, 100), clipText(priority, 100), clipText(assignee, 200), clipText(updated, 64),
		focusStateLabel(fi, now, days))
	return b.String()
}

func focusProjectLabel(args focusArgs, token string) string {
	if args.project == "" {
		return "all"
	}
	cleaned := redactedInline(args.project, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxFocusProjectRunes)
}

func focusPriorityLabel(args focusArgs, token string) string {
	if args.priority == "" {
		return "all"
	}
	cleaned := redactedInline(args.priority, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxFocusPriorityRunes)
}

func focusQueryLabel(args focusArgs, token string) string {
	if args.query == "" {
		return "all"
	}
	cleaned := redactedInline(args.query, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxFocusQueryLabelRunes)
}

func focusHeaderLine(scan focusScan, args focusArgs, counts focusCounts, showing int, token string) string {
	return fmt.Sprintf("Jira focus | filter: %s | days: %d | project: %s | priority: %s | query: %s | issues scanned: %d | pages scanned: %d | has more pages: %s | scoped issues: %d | matched: %d | showing: %d\n",
		args.filter, args.days, focusProjectLabel(args, token), focusPriorityLabel(args, token), focusQueryLabel(args, token),
		counts.Scanned, scan.Pages, yesNo(scan.HasMore), counts.Scoped, counts.Matched, showing)
}

func focusCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched issues; (output cap reached).\n", emitted, matched)
}

func focusLimitFooter(args focusArgs, emitted, matched int) string {
	if args.limit < maxFocusLimit {
		return fmt.Sprintf("Showing first %d of %d matched issues; raise limit to see more.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched issues; narrow project, priority, query, filter or days to see more.\n", emitted, matched)
}

func focusEmptyLine(args focusArgs) string {
	return fmt.Sprintf("No issues match filter %q in the scanned pages.\n", args.filter)
}

// formatFocusReport renders only counts derived from the scanned pages and the
// matched issues sorted deterministically. Complete issue blocks are emitted
// one by one within a 90000-character and 90000-byte budget that reserves the
// worst-case header and tail notice; the header reports the actual emitted
// count, and hitting the output cap is disclosed with "(output cap reached)".
func formatFocusReport(scan focusScan, args focusArgs, candidates []focusIssue, counts focusCounts, now time.Time, token string) string {
	shown := candidates
	if args.limit > 0 && len(shown) > args.limit {
		shown = shown[:args.limit]
	}
	maxShown := len(shown)
	worstHeader := focusHeaderLine(scan, args, counts, maxShown, token)
	capTail := focusCapNotice(maxShown, len(candidates))
	otherTail := ""
	if maxShown == 0 {
		otherTail = focusEmptyLine(args)
	} else if len(candidates) > maxShown {
		otherTail = focusLimitFooter(args, maxShown, len(candidates))
	}
	worstTailRunes, worstTailBytes := utf8.RuneCountInString(capTail), len(capTail)
	if otherTail != "" {
		worstTailRunes = max(worstTailRunes, utf8.RuneCountInString(otherTail))
		worstTailBytes = max(worstTailBytes, len(otherTail))
	}
	budgetRunes := maxFocusOutputRunes - utf8.RuneCountInString(worstHeader) - worstTailRunes
	budgetBytes := maxFocusOutputBytes - len(worstHeader) - worstTailBytes
	if budgetRunes < 0 {
		budgetRunes = 0
	}
	if budgetBytes < 0 {
		budgetBytes = 0
	}
	blocks := make([]string, 0, maxShown)
	usedRunes, usedBytes := 0, 0
	capReached := false
	for _, fi := range shown {
		block := formatFocusIssueBlock(fi, now, args.days, token)
		blockRunes, blockBytes := utf8.RuneCountInString(block), len(block)
		if usedRunes+blockRunes > budgetRunes || usedBytes+blockBytes > budgetBytes {
			capReached = true
			break
		}
		blocks = append(blocks, block)
		usedRunes += blockRunes
		usedBytes += blockBytes
	}
	emitted := len(blocks)
	var out strings.Builder
	out.WriteString(focusHeaderLine(scan, args, counts, emitted, token))
	if maxShown == 0 {
		out.WriteString(focusEmptyLine(args))
		return out.String()
	}
	for _, block := range blocks {
		out.WriteString(block)
	}
	if capReached {
		out.WriteString(focusCapNotice(emitted, len(candidates)))
	} else if len(candidates) > emitted {
		out.WriteString(focusLimitFooter(args, emitted, len(candidates)))
	}
	return out.String()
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

// clipOutput bounds text to maxRunes characters and maxBytes UTF-8 bytes,
// reserving space for a trailing ellipsis when anything is cut.
func clipOutput(text string, maxRunes, maxBytes int) string {
	if maxRunes <= 0 || maxBytes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxRunes && len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limitRunes := maxRunes - utf8.RuneCountInString(ellipsis)
	limitBytes := maxBytes - len(ellipsis)
	if limitRunes < 0 || limitBytes < 0 {
		return clipRunesBytes(text, maxRunes, maxBytes)
	}
	return clipRunesBytes(text, limitRunes, limitBytes) + ellipsis
}

// nowTime returns the extension's injectable clock in UTC so results do not
// depend on the process local time zone.
func (a *app) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}
