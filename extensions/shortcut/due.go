package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxDueScanPages bounds how many story pages shortcut_due may read.
	maxDueScanPages     = 5
	defaultDueScanPages = 2
	maxDueDays          = 30
	defaultDueDays      = 7
	maxDueLimit         = 50
	defaultDueLimit     = 20
	maxDueOutputRunes   = 90000
	maxDueOutputBytes   = 90000
	// duePageUpcomingDays is the story list quick filter's upcoming window.
	duePageUpcomingDays = 7
)

// dueStory pairs a story with its UTC deadline day. Deadline is parsed as
// RFC3339 or YYYY-MM-DD; both are classified by their UTC calendar day so
// results do not depend on the process local time zone.
type dueStory struct {
	item   story
	due    time.Time
	day    string
	source string
	hasDue bool
}

func dueStoryInfo(item story) dueStory {
	raw := strings.TrimSpace(item.Deadline)
	if raw == "" {
		return dueStory{item: item}
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		u := parsed.UTC()
		midnight := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		return dueStory{item: item, due: midnight, day: midnight.Format("2006-01-02"), source: raw, hasDue: true}
	}
	if parsed, err := time.Parse("2006-01-02", raw); err == nil {
		u := parsed.UTC()
		midnight := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		return dueStory{item: item, due: midnight, day: midnight.Format("2006-01-02"), source: raw, hasDue: true}
	}
	return dueStory{item: item}
}

func dueTodayTime(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func dueIsOverdue(dt dueStory, now time.Time) bool {
	return dt.hasDue && dt.due.Before(dueTodayTime(now))
}

func dueIsToday(dt dueStory, now time.Time) bool {
	return dt.hasDue && dt.due.Equal(dueTodayTime(now))
}

// dueIsUpcoming reports whether the story is due from today through days days
// ahead (UTC calendar days), including stories due today.
func dueIsUpcoming(dt dueStory, now time.Time, days int) bool {
	if !dt.hasDue || days <= 0 {
		return false
	}
	today := dueTodayTime(now)
	end := today.AddDate(0, 0, days)
	return !dt.due.Before(today) && !dt.due.After(end)
}

func dueBucketMatches(dt dueStory, bucket string, now time.Time, days int) bool {
	switch bucket {
	case "all":
		return true
	case "overdue":
		return dueIsOverdue(dt, now)
	case "today":
		return dueIsToday(dt, now)
	case "upcoming":
		return dueIsUpcoming(dt, now, days)
	default:
		return false
	}
}

// storyMatchesDueFilter applies the list page quick filter. The page filter
// has no today option, its upcoming window is fixed at 7 days, and completed
// stories are never overdue or upcoming.
func storyMatchesDueFilter(dt dueStory, filter string, now time.Time) bool {
	switch filter {
	case "":
		return true
	case "overdue":
		return !dt.item.Completed && dueIsOverdue(dt, now)
	case "upcoming":
		return !dt.item.Completed && dueIsUpcoming(dt, now, duePageUpcomingDays)
	default:
		return false
	}
}

func storyInScope(item story, storyType string, workflowID int64) bool {
	if storyType != "" && storyType != "all" && item.StoryType != storyType {
		return false
	}
	if workflowID != 0 && item.WorkflowID != workflowID {
		return false
	}
	return true
}

// sortDueStories orders matched stories deterministically: dated stories
// first by UTC midnight ascending, undated stories last, and stories on the
// same day by story ID ascending.
func sortDueStories(items []dueStory) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.hasDue != b.hasDue {
			return a.hasDue
		}
		if a.hasDue && !a.due.Equal(b.due) {
			return a.due.Before(b.due)
		}
		return a.item.ID < b.item.ID
	})
}

type dueScan struct {
	Items   []dueStory
	Pages   int
	HasMore bool
}

// scanDueStories reads up to pages pages of the existing owner search using
// the returned next link, deduplicating story IDs and next tokens and stopping
// on an empty page, an invalid link or a repeated/cyclic token. It never
// guesses a page number.
func scanDueStories(ctx context.Context, cl *client, pages int) (dueScan, error) {
	me, err := cl.member(ctx)
	if err != nil {
		return dueScan{}, err
	}
	var scan dueScan
	seenID := map[int64]bool{}
	seenNext := map[string]bool{}
	next := ""
	currentToken := ""
	for page := 1; page <= pages; page++ {
		batch, err := cl.stories(ctx, me.MentionName, next)
		if err != nil {
			return dueScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Data {
			if item.Completed || item.ID <= 0 || seenID[item.ID] {
				continue
			}
			seenID[item.ID] = true
			scan.Items = append(scan.Items, dueStoryInfo(item))
		}
		nextTok := ""
		if batch.Next != "" && utf8.RuneCountInString(batch.Next) <= wire.StringMost {
			if tok, err := nextToken(batch.Next); err == nil && tok != currentToken && !seenNext[tok] {
				nextTok = tok
			}
		}
		if nextTok == "" {
			return scan, nil
		}
		if page == pages || len(batch.Data) == 0 {
			scan.HasMore = true
			return scan, nil
		}
		seenNext[nextTok] = true
		currentToken = nextTok
		next = batch.Next
	}
	return scan, nil
}

type dueArgs struct {
	storyType  string
	workflowID int64
	bucket     string
	days       int
	pages      int
	limit      int
}

type dueCounts struct {
	Scoped   int
	Overdue  int
	Today    int
	Upcoming int
	NoDue    int
	Matched  int
	Shown    int
}

func summarizeDue(scan dueScan, args dueArgs, now time.Time) ([]dueStory, dueCounts) {
	scoped := make([]dueStory, 0, len(scan.Items))
	for _, dt := range scan.Items {
		if !storyInScope(dt.item, args.storyType, args.workflowID) {
			continue
		}
		scoped = append(scoped, dt)
	}
	counts := dueCounts{Scoped: len(scoped)}
	for _, dt := range scoped {
		if dueIsOverdue(dt, now) {
			counts.Overdue++
		}
		if dueIsToday(dt, now) {
			counts.Today++
		}
		if dueIsUpcoming(dt, now, args.days) {
			counts.Upcoming++
		}
		if !dt.hasDue {
			counts.NoDue++
		}
	}
	matched := make([]dueStory, 0, len(scoped))
	for _, dt := range scoped {
		if dueBucketMatches(dt, args.bucket, now, args.days) {
			matched = append(matched, dt)
		}
	}
	sortDueStories(matched)
	counts.Matched = len(matched)
	if args.limit > 0 && len(matched) > args.limit {
		matched = matched[:args.limit]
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

func dueStateLabel(dt dueStory, now time.Time, days int) string {
	switch {
	case !dt.hasDue:
		return "no deadline"
	case dueIsOverdue(dt, now):
		return "overdue"
	case dueIsToday(dt, now):
		return "today"
	case dueIsUpcoming(dt, now, days):
		return "upcoming"
	default:
		return "later"
	}
}

// formatDueStoryBlock renders one complete story entry. Every dynamic field is
// normalized and redacted exactly once from its own source text.
func formatDueStoryBlock(dt dueStory, now time.Time, days int, token string) string {
	var b strings.Builder
	title := redactedInline(dt.item.Name, token)
	if title == "" {
		title = fmt.Sprintf("#%d", dt.item.ID)
	}
	fmt.Fprintf(&b, "- Story #%d: %s\n", dt.item.ID, clipText(title, 500))
	deadline := "none"
	if dt.hasDue {
		if cleaned := redactedInline(dt.source, token); cleaned != "" {
			deadline = cleaned
		}
	}
	storyType := redactedInline(dt.item.StoryType, token)
	if storyType == "" {
		storyType = "unknown"
	}
	fmt.Fprintf(&b, "  Type: %s | state ID: %d | workflow ID: %d | deadline: %s | state: %s\n",
		clipText(storyType, 64), dt.item.WorkflowStateID, dt.item.WorkflowID, clipText(deadline, 64), dueStateLabel(dt, now, days))
	if desc := redactedMultiline(dt.item.Description, token); desc != "" {
		flat := strings.Join(strings.Fields(desc), " ")
		fmt.Fprintf(&b, "  Description: %s\n", clipText(flat, 500))
	}
	return b.String()
}

// formatDueReport renders only counts derived from the scanned pages and the
// matched stories sorted deterministically. Every dynamic field is normalized
// and redacted once on its own, never as a second pass over the assembled
// report. Complete story blocks are emitted one by one within a budget that
// reserves the header and worst-case tail notice, the header reports the
// actual emitted count, and hitting the output cap is disclosed with
// "(output cap reached)".
func formatDueReport(scan dueScan, args dueArgs, shown []dueStory, counts dueCounts, now time.Time, token string) string {
	workflow := "all"
	if args.workflowID != 0 {
		workflow = fmt.Sprintf("%d", args.workflowID)
	}
	headerFor := func(emitted int) string {
		return fmt.Sprintf("Shortcut due | bucket: %s | story type: %s | workflow: %s | stories scanned: %d | pages scanned: %d | has more pages: %s | scoped stories: %d | overdue: %d | due today: %d | upcoming within %d days: %d | no deadline: %d | matched: %d | showing: %d\n",
			args.bucket, args.storyType, workflow, len(scan.Items), scan.Pages, yesNo(scan.HasMore), counts.Scoped, counts.Overdue, counts.Today, args.days, counts.Upcoming, counts.NoDue, counts.Matched, emitted)
	}
	if len(shown) == 0 {
		var b strings.Builder
		b.WriteString(headerFor(0))
		fmt.Fprintf(&b, "No stories match bucket %q in the scanned pages.\n", args.bucket)
		return b.String()
	}
	tailFor := func(emitted int, capReached bool) string {
		if capReached {
			return fmt.Sprintf("Showing first %d of %d matched stories; (output cap reached).\n", emitted, counts.Matched)
		}
		if counts.Matched > emitted {
			if args.limit < maxDueLimit {
				return fmt.Sprintf("Showing first %d of %d matched stories; raise limit to see more.\n", emitted, counts.Matched)
			}
			return fmt.Sprintf("Showing first %d of %d matched stories; narrow story_type, workflow_id, bucket or days to see more.\n", emitted, counts.Matched)
		}
		return ""
	}
	maxHeader := headerFor(len(shown))
	capTail := tailFor(len(shown), true)
	otherTail := tailFor(len(shown), false)
	tailRunes := max(utf8.RuneCountInString(capTail), utf8.RuneCountInString(otherTail))
	tailBytes := max(len(capTail), len(otherTail))
	budgetRunes := maxDueOutputRunes - utf8.RuneCountInString(maxHeader) - tailRunes
	budgetBytes := maxDueOutputBytes - len(maxHeader) - tailBytes
	if budgetRunes < 0 {
		budgetRunes = 0
	}
	if budgetBytes < 0 {
		budgetBytes = 0
	}
	blocks := make([]string, 0, len(shown))
	usedRunes, usedBytes := 0, 0
	capReached := false
	for _, dt := range shown {
		block := formatDueStoryBlock(dt, now, args.days, token)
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
	var b strings.Builder
	b.WriteString(headerFor(emitted))
	for _, block := range blocks {
		b.WriteString(block)
	}
	b.WriteString(tailFor(emitted, capReached))
	return b.String()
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
