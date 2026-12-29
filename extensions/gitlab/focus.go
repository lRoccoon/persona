package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxFocusScanPages bounds how many 50-merge-request pages gitlab_mr_focus may read per scope.
	maxFocusScanPages     = 5
	defaultFocusScanPages = 2
	maxFocusDays          = 90
	defaultFocusDays      = 7
	maxFocusLimit         = 50
	defaultFocusLimit     = 20
	maxFocusQueryRunes    = 200
	maxFocusProjectRunes  = 255
	maxFocusOutputRunes   = 90000
	maxFocusOutputBytes   = 90000
)

type focusRequest struct {
	Scope   string
	Project string
	Query   string
	Filter  string
	Days    int
	Pages   int
	Limit   int
}

type focusArgs = focusRequest

type focusScan struct {
	Items   []mergeRequest
	Pages   int
	HasMore bool
}

type focusCounts struct {
	Scanned   int
	Scoped    int
	Ready     int
	Draft     int
	Discussed int
	Stale     int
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

func focusMRUpdatedAt(item mergeRequest) (time.Time, bool) {
	raw := strings.TrimSpace(item.UpdatedAt)
	if raw == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.UTC(), true
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC(), true
	}
	return time.Time{}, false
}

func mrIsDraft(item mergeRequest) bool {
	return (item.Draft != nil && *item.Draft) || (item.WorkInProgress != nil && *item.WorkInProgress)
}

func mrIsReady(item mergeRequest) bool { return !mrIsDraft(item) }

// focusMRIsStale reports whether the parsed UpdatedAt timestamp is strictly
// older than days days before now in UTC.
func focusMRIsStale(item mergeRequest, now time.Time, days int) bool {
	if days <= 0 {
		return false
	}
	updated, ok := focusMRUpdatedAt(item)
	if !ok {
		return false
	}
	cutoff := now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
	return updated.Before(cutoff)
}

func focusFilterMatches(item mergeRequest, filter string, now time.Time, days int) bool {
	switch filter {
	case "all", "":
		return true
	case "ready":
		return mrIsReady(item)
	case "draft":
		return mrIsDraft(item)
	case "discussed":
		return item.UserNotesCount > 0
	case "stale":
		return focusMRIsStale(item, now, days)
	default:
		return false
	}
}

// focusMRMatchesPageFilter applies the list page quick filter over loaded merge
// requests.
func focusMRMatchesPageFilter(item mergeRequest, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "ready":
		return mrIsReady(item)
	case "discussed":
		return item.UserNotesCount > 0
	default:
		return false
	}
}

// focusMRProjectPath returns the project path prefix of references.full, for
// example group/repo from group/repo!123.
func focusMRProjectPath(item mergeRequest) string {
	full := cleanInlineText(item.References.Full)
	if full == "" {
		return ""
	}
	if i := strings.LastIndexByte(full, '!'); i > 0 {
		full = full[:i]
	}
	return strings.TrimSpace(full)
}

// focusMRInProject matches an exact project path prefix from references.full
// (case-insensitive) or an exact numeric project ID string.
func focusMRInProject(item mergeRequest, project string) bool {
	if project == "" {
		return true
	}
	target := strings.TrimSpace(cleanInlineText(project))
	if target == "" {
		return true
	}
	if allASCIIDigits(target) {
		return strconv.FormatInt(item.ProjectID, 10) == target
	}
	if path := focusMRProjectPath(item); path != "" && strings.EqualFold(path, target) {
		return true
	}
	full := cleanInlineText(item.References.Full)
	return full != "" && strings.EqualFold(full, target)
}

func focusMRSortKey(item mergeRequest) string {
	if item.ID > 0 {
		return "id:" + strconv.FormatInt(item.ID, 10)
	}
	return fmt.Sprintf("mr-%d-%d", item.ProjectID, item.IID)
}

func focusMRSearchText(item mergeRequest, token string) string {
	parts := []string{
		cleanInlineText(redactedInline(item.References.Full, token)),
		cleanInlineText(redactedInline(item.Title, token)),
		cleanInlineText(redactedInline(item.SourceBranch, token)),
		cleanInlineText(redactedInline(item.TargetBranch, token)),
		cleanInlineText(redactedInline(item.Author.Username, token)),
		cleanInlineText(redactedInline(item.Author.Name, token)),
	}
	return strings.ToLower(strings.Join(parts, "\n"))
}

// focusMRMatchesQuery matches a case-insensitive substring over the six
// documented fields. Both the query and the searchable text are normalized
// first so control characters and invisible format characters cannot split a
// match.
func focusMRMatchesQuery(item mergeRequest, query, token string) bool {
	if query == "" {
		return true
	}
	needle := strings.ToLower(strings.TrimSpace(cleanInlineText(query)))
	if needle == "" {
		return true
	}
	return strings.Contains(focusMRSearchText(item, token), needle)
}

// sortFocusMergeRequests orders matched merge requests by parsed UpdatedAt
// descending (unparsable timestamps last), then by project ID and IID ascending.
func sortFocusMergeRequests(items []mergeRequest) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		at, aok := focusMRUpdatedAt(a)
		bt, bok := focusMRUpdatedAt(b)
		if aok != bok {
			return aok
		}
		if aok && !at.Equal(bt) {
			return at.After(bt)
		}
		if a.ProjectID != b.ProjectID {
			return a.ProjectID < b.ProjectID
		}
		return a.IID < b.IID
	})
}

// scanFocusMergeRequests reads up to pages pages from each requested scope
// using the existing mergeRequests read-only pagination API, advancing with
// X-Next-Page, stopping early on an empty page, a missing or invalid next page
// or the page limit, deduplicating by global ID or project ID plus IID, and
// reporting whether more pages remain.
func scanFocusMergeRequests(ctx context.Context, c *client, scopes []string, pages int) (focusScan, error) {
	var scan focusScan
	seen := map[string]bool{}
	for _, scope := range scopes {
		curPage := 1
		readPages := 0
		for readPages < pages {
			if err := ctx.Err(); err != nil {
				return focusScan{}, err
			}
			batch, err := c.mergeRequests(ctx, scope, "", curPage)
			if err != nil {
				return focusScan{}, err
			}
			scan.Pages++
			readPages++
			if len(batch.Items) == 0 {
				break
			}
			for _, item := range batch.Items {
				if item.ProjectID <= 0 || item.IID <= 0 {
					continue
				}
				key := focusMRSortKey(item)
				if seen[key] {
					continue
				}
				seen[key] = true
				scan.Items = append(scan.Items, item)
			}
			next, nextNum, ok := parseNextPage(batch.Next, curPage)
			if !ok || next == "" {
				break
			}
			if readPages >= pages {
				scan.HasMore = true
				break
			}
			curPage = nextNum
		}
	}
	return scan, nil
}

// summarizeFocus applies the project and query filters before every bucket
// count, then applies the focus filter, sorts and truncates to limit.
func summarizeFocus(scan focusScan, req focusRequest, now time.Time, tokens ...string) ([]mergeRequest, focusCounts) {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	counts := focusCounts{Scanned: len(scan.Items)}
	scoped := make([]mergeRequest, 0, len(scan.Items))
	for _, item := range scan.Items {
		if !focusMRInProject(item, req.Project) {
			continue
		}
		if !focusMRMatchesQuery(item, req.Query, token) {
			continue
		}
		scoped = append(scoped, item)
	}
	counts.Scoped = len(scoped)
	for _, item := range scoped {
		if mrIsReady(item) {
			counts.Ready++
		}
		if mrIsDraft(item) {
			counts.Draft++
		}
		if item.UserNotesCount > 0 {
			counts.Discussed++
		}
		if focusMRIsStale(item, now, req.Days) {
			counts.Stale++
		}
	}
	candidates := make([]mergeRequest, 0, len(scoped))
	for _, item := range scoped {
		if focusFilterMatches(item, req.Filter, now, req.Days) {
			candidates = append(candidates, item)
		}
	}
	sortFocusMergeRequests(candidates)
	counts.Matched = len(candidates)
	shown := candidates
	if req.Limit > 0 && len(shown) > req.Limit {
		shown = shown[:req.Limit]
	}
	counts.Shown = len(shown)
	return shown, counts
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// formatFocusMRBlock renders one complete merge request entry. Every dynamic
// field is normalized and redacted exactly once from its own source text.
func formatFocusMRBlock(item mergeRequest, token string) string {
	var b strings.Builder
	title := redactedInline(item.Title, token)
	if title == "" {
		title = fmt.Sprintf("!%d", item.IID)
	}
	fmt.Fprintf(&b, "- MR !%d: %s\n", item.IID, clipText(title, 500))
	projectPath := redactedInline(focusMRProjectPath(item), token)
	if projectPath == "" {
		projectPath = "unknown"
	}
	state := redactedInline(item.State, token)
	if state == "" {
		state = "unknown"
	}
	draft := "no"
	if mrIsDraft(item) {
		draft = "yes"
	}
	authorName := redactedInline(item.Author.Name, token)
	authorUser := redactedInline(item.Author.Username, token)
	author := authorName
	if author == "" {
		author = authorUser
	}
	if author == "" {
		author = "unknown"
	}
	if authorName != "" && authorUser != "" {
		author = authorName + " (@" + authorUser + ")"
	} else if authorUser != "" {
		author = "@" + authorUser
	}
	source := redactedInline(item.SourceBranch, token)
	if source == "" {
		source = "none"
	}
	target := redactedInline(item.TargetBranch, token)
	if target == "" {
		target = "none"
	}
	updated := "unknown"
	if parsed, ok := focusMRUpdatedAt(item); ok {
		updated = parsed.Format(time.RFC3339)
	} else if raw := redactedInline(item.UpdatedAt, token); raw != "" {
		updated = clipText(raw, 64)
	}
	comments := item.UserNotesCount
	if comments < 0 {
		comments = 0
	}
	fmt.Fprintf(&b, "  Project: %s | project ID: %d | global ID: %d | state: %s | draft: %s | author: %s | from %s to %s | updated: %s | comments: %d\n",
		clipText(projectPath, 200), item.ProjectID, item.ID, clipText(state, 64), draft, clipText(author, 200),
		clipText(source, 200), clipText(target, 200), updated, comments)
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

func focusScopeLabel(scope string) string {
	if scope == "" {
		return "all"
	}
	return scope
}

func focusHeaderLine(scan focusScan, req focusRequest, counts focusCounts, projectLabel, queryLabel string, showing int) string {
	return fmt.Sprintf("GitLab MR focus | scope: %s | filter: %s | project: %s | query: %s | days: %d | merge requests scanned: %d | pages scanned: %d | has more pages: %s | scoped merge requests: %d | ready: %d | draft: %d | discussed: %d | stale: %d | matched: %d | showing: %d\n",
		focusScopeLabel(req.Scope), focusFilterLabel(req.Filter), projectLabel, queryLabel, req.Days, counts.Scanned, scan.Pages, yesNo(scan.HasMore),
		counts.Scoped, counts.Ready, counts.Draft, counts.Discussed, counts.Stale, counts.Matched, showing)
}

func focusEmptyLine(req focusRequest) string {
	return fmt.Sprintf("No merge requests match filter %q in the scanned pages.\n", focusFilterLabel(req.Filter))
}

func focusCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched merge requests; (output cap reached).\n", emitted, matched)
}

func focusLimitFooter(req focusRequest, emitted, matched int) string {
	if req.Limit >= maxFocusLimit {
		return fmt.Sprintf("Showing first %d of %d matched merge requests; narrow scope, project, query or filter to see more.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched merge requests; raise limit to see more.\n", emitted, matched)
}

// formatFocusReport renders only counts derived from the scanned pages and the
// matched merge requests sorted deterministically.
func formatFocusReport(scan focusScan, req focusRequest, shown []mergeRequest, counts focusCounts, now time.Time, tokens ...string) string {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	return formatFocusReportBudget(scan, req, shown, counts, now, token, maxFocusOutputRunes, maxFocusOutputBytes)
}

// formatFocusReportBudget assembles the report within both the rune and byte
// budgets. It reserves space for the worst-case header at the maximum shown
// count and for the worst-case tail notice in both runes and bytes, adds whole
// merge request blocks one by one, reports the actual emitted showing count,
// and says explicitly when the output cap stopped early.
func formatFocusReportBudget(scan focusScan, req focusRequest, shown []mergeRequest, counts focusCounts, now time.Time, token string, maxRunes, maxBytes int) string {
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
	maxShown := len(shown)
	if maxShown == 0 {
		var b strings.Builder
		b.WriteString(focusHeaderLine(scan, req, counts, projectLabel, queryLabel, 0))
		b.WriteString(focusEmptyLine(req))
		return clipOutput(b.String(), maxRunes, maxBytes)
	}
	worstHeader := focusHeaderLine(scan, req, counts, projectLabel, queryLabel, maxShown)
	capTail := focusCapNotice(maxShown, counts.Matched)
	otherTail := ""
	if counts.Matched > maxShown {
		otherTail = focusLimitFooter(req, maxShown, counts.Matched)
	}
	worstTailRunes, worstTailBytes := utf8.RuneCountInString(capTail), len(capTail)
	if otherTail != "" {
		worstTailRunes = max(worstTailRunes, utf8.RuneCountInString(otherTail))
		worstTailBytes = max(worstTailBytes, len(otherTail))
	}
	budgetRunes := maxRunes - utf8.RuneCountInString(worstHeader) - worstTailRunes
	budgetBytes := maxBytes - len(worstHeader) - worstTailBytes
	if budgetRunes < 0 {
		budgetRunes = 0
	}
	if budgetBytes < 0 {
		budgetBytes = 0
	}
	blocks := make([]string, 0, maxShown)
	usedRunes, usedBytes := 0, 0
	capReached := false
	for _, item := range shown {
		block := formatFocusMRBlock(item, token)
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
	out.WriteString(focusHeaderLine(scan, req, counts, projectLabel, queryLabel, emitted))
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
		return clipOutput(text, maxRunes, maxBytes)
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
