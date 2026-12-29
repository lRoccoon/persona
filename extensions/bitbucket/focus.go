package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxFocusScanPages bounds how many 50-PR pages bitbucket_focus may read.
	maxFocusScanPages     = 5
	defaultFocusScanPages = 2
	maxFocusLimit         = 50
	defaultFocusLimit     = 20
	maxFocusQueryRunes    = 200
	maxFocusAuthorRunes   = 200
	maxFocusReviewerRunes = 200
	focusPageSize         = 50
	maxFocusOutputRunes   = 90000
	maxFocusOutputBytes   = 90000
)

type focusArgs struct {
	project  string
	repo     string
	author   string
	reviewer string
	query    string
	filter   string
	pages    int
	limit    int
}

func prHasApproval(item pullRequest) bool {
	for _, reviewer := range item.Reviewers {
		if reviewer.Approved || reviewer.Status == "APPROVED" {
			return true
		}
	}
	return false
}

func prHasNeedsWork(item pullRequest) bool {
	for _, reviewer := range item.Reviewers {
		if reviewer.Status == "NEEDS_WORK" {
			return true
		}
	}
	return false
}

// focusFilterMatches applies the focus tool filter to one open pull request.
func focusFilterMatches(item pullRequest, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "needs_review":
		return !prHasApproval(item) || prHasNeedsWork(item)
	case "approved":
		return prHasApproval(item) && !prHasNeedsWork(item)
	case "needs_work":
		return prHasNeedsWork(item)
	default:
		return false
	}
}

// focusPRMatchesPageFilter applies the list page quick filter to an already
// loaded pull request.
func focusPRMatchesPageFilter(item pullRequest, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "needs_review", "approved":
		return focusFilterMatches(item, filter)
	default:
		return false
	}
}

// focusMatchText removes controls, BiDi overrides and invisible formatting
// characters, collapses whitespace and folds case, so a query cannot be broken
// or bypassed by zero-width characters inserted into a field or the query.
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
		if r == '\n' || r == '\r' || r == '\t' || isLineSeparator(r) || unicode.IsSpace(r) {
			space = true
			continue
		}
		if unicode.IsControl(r) || isRemovableFormat(r) {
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

func focusMatchKey(s string) string {
	return strings.TrimSpace(cleanInlineText(s))
}

// focusUserMatches compares a remote user name or display name after
// redaction, so matching never reveals whether a hidden secret equals a query.
func focusUserMatches(u user, target, token string) bool {
	if target == "" {
		return true
	}
	name := focusMatchKey(redactedInline(u.Name, token))
	display := focusMatchKey(redactedInline(u.DisplayName, token))
	return strings.EqualFold(name, target) || strings.EqualFold(display, target)
}

func focusAuthorMatches(item pullRequest, author, token string) bool {
	if author == "" {
		return true
	}
	return focusUserMatches(item.Author.User, focusMatchKey(author), token)
}

func focusReviewerMatches(item pullRequest, reviewer, token string) bool {
	if reviewer == "" {
		return true
	}
	target := focusMatchKey(reviewer)
	for _, entry := range item.Reviewers {
		if focusUserMatches(entry.User, target, token) {
			return true
		}
	}
	return false
}

func focusPRMatchesQuery(item pullRequest, query, token string) bool {
	needle := focusMatchText(query)
	if needle == "" {
		return true
	}
	fields := [...]string{
		"#" + strconv.FormatInt(item.ID, 10),
		redactedInline(item.Title, token),
		redactedMultiline(item.Description, token),
		redactedInline(item.FromRef.DisplayID, token),
		redactedInline(item.ToRef.DisplayID, token),
		redactedInline(item.Author.User.Name, token),
		redactedInline(item.Author.User.DisplayName, token),
	}
	for _, field := range fields {
		if strings.Contains(focusMatchText(field), needle) {
			return true
		}
	}
	return false
}

type focusScan struct {
	Items   []pullRequest
	Pages   int
	HasMore bool
}

// scanFocusPullRequests reads pages 1 through pages over the existing
// c.pullRequests endpoint (state=OPEN, limit=50), following nextPageStart,
// deduplicating by PR ID and stopping on a missing, non-advancing or already
// seen cursor. HasMore is set only when scanning stops at the page budget on a
// page that is not last and carries an unseen advancing cursor.
func scanFocusPullRequests(ctx context.Context, cl *client, project, repo string, pages int) (focusScan, error) {
	var scan focusScan
	seenIDs := map[int64]bool{}
	seenStarts := map[int]bool{0: true}
	start := 0
	for page := 1; page <= pages; page++ {
		if err := ctx.Err(); err != nil {
			return focusScan{}, err
		}
		batch, err := cl.pullRequests(ctx, project, repo, start)
		if err != nil {
			return focusScan{}, err
		}
		scan.Pages++
		for _, item := range batch.Values {
			if item.ID <= 0 || seenIDs[item.ID] {
				continue
			}
			seenIDs[item.ID] = true
			scan.Items = append(scan.Items, item)
		}
		if batch.IsLastPage || batch.NextPageStart == nil {
			return scan, nil
		}
		next := *batch.NextPageStart
		if next <= start || seenStarts[next] {
			return scan, nil
		}
		if page == pages {
			if !batch.IsLastPage && batch.NextPageStart != nil && next > start && !seenStarts[next] {
				scan.HasMore = true
			}
			return scan, nil
		}
		seenStarts[next] = true
		start = next
	}
	return scan, nil
}

type focusCounts struct {
	Scanned int
	Matched int
}

// summarizeFocus filters scanned pull requests by author, reviewer, query and
// filter, keeping the scanned order (Bitbucket returns newest first). Remote
// text fields are redacted before matching so the matched count cannot reveal
// a hidden secret through a side channel.
func summarizeFocus(scan focusScan, args focusArgs, token string) ([]pullRequest, focusCounts) {
	counts := focusCounts{Scanned: len(scan.Items)}
	matched := make([]pullRequest, 0, len(scan.Items))
	for _, item := range scan.Items {
		if !focusAuthorMatches(item, args.author, token) {
			continue
		}
		if !focusReviewerMatches(item, args.reviewer, token) {
			continue
		}
		if !focusPRMatchesQuery(item, args.query, token) {
			continue
		}
		if !focusFilterMatches(item, args.filter) {
			continue
		}
		matched = append(matched, item)
	}
	counts.Matched = len(matched)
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

func focusUserLabel(u user, token string) string {
	name := redactedInline(u.DisplayName, token)
	login := redactedInline(u.Name, token)
	switch {
	case name != "" && login != "":
		return name + " (@" + login + ")"
	case login != "":
		return "@" + login
	case name != "":
		return name
	default:
		return ""
	}
}

// formatFocusPRBlock renders one complete pull request entry. Every dynamic
// field is normalized and redacted exactly once from its own source text.
func formatFocusPRBlock(item pullRequest, token string) string {
	title := clipText(redactedInline(item.Title, token), 500)
	if title == "" {
		title = "(no title)"
	}
	state := redactedInline(item.State, token)
	if state == "" {
		state = "unknown"
	}
	author := focusUserLabel(item.Author.User, token)
	if author == "" {
		author = "unknown"
	}
	from := redactedInline(item.FromRef.DisplayID, token)
	if from == "" {
		from = "unknown"
	}
	to := redactedInline(item.ToRef.DisplayID, token)
	if to == "" {
		to = "unknown"
	}
	reviewers := make([]string, 0, len(item.Reviewers))
	for _, reviewer := range item.Reviewers {
		label := focusUserLabel(reviewer.User, token)
		if label == "" {
			label = "unknown"
		}
		status := redactedInline(reviewer.Status, token)
		if status == "" {
			status = "unknown"
		}
		approved := yesNo(reviewer.Approved || reviewer.Status == "APPROVED")
		reviewers = append(reviewers, fmt.Sprintf("%s (approved=%s, status=%s)", label, approved, status))
	}
	reviewerText := "none"
	if len(reviewers) > 0 {
		reviewerText = strings.Join(reviewers, ", ")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- PR #%d: %s\n", item.ID, title)
	fmt.Fprintf(&b, "  State: %s | author: %s | from %s to %s | reviewers: %s\n",
		clipText(state, 64), clipText(author, 200),
		clipText(from, 200), clipText(to, 200), clipText(reviewerText, 800))
	return b.String()
}

func focusRepoLabel(args focusArgs, token string) string {
	if args.project == "" || args.repo == "" {
		return "all"
	}
	return clipText(redactedInline(args.project, token), 128) + "/" + clipText(redactedInline(args.repo, token), 128)
}

func focusArgLabel(value string, maxRunes int, token string) string {
	if value == "" {
		return "all"
	}
	cleaned := redactedInline(value, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxRunes)
}

func focusHeaderLine(scan focusScan, args focusArgs, counts focusCounts, showing int, token string) string {
	return fmt.Sprintf("Bitbucket focus | filter: %s | repository: %s | author: %s | reviewer: %s | query: %s | pages scanned: %d | pull requests scanned: %d | has more pages: %s | matched: %d | showing: %d\n",
		focusFilterLabel(args.filter), focusRepoLabel(args, token),
		focusArgLabel(args.author, maxFocusAuthorRunes, token),
		focusArgLabel(args.reviewer, maxFocusReviewerRunes, token),
		focusArgLabel(args.query, maxFocusQueryRunes, token),
		scan.Pages, counts.Scanned, yesNo(scan.HasMore), counts.Matched, showing)
}

func focusEmptyLine(args focusArgs) string {
	return fmt.Sprintf("No pull requests match filter %q in the scanned pages.\n", focusFilterLabel(args.filter))
}

func focusCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched pull requests; (output cap reached).\n", emitted, matched)
}

func focusLimitFooter(args focusArgs, emitted, matched int) string {
	if args.limit < maxFocusLimit {
		return fmt.Sprintf("Showing first %d of %d matched pull requests; raise limit to see more or narrow author, reviewer, query or filter.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched pull requests; narrow author, reviewer, query or filter to see more.\n", emitted, matched)
}

// formatFocusReport renders only counts derived from the scanned pages and the
// matched pull requests in scanned order. Complete pull request blocks are
// emitted one by one within a 90000-character and 90000-byte budget that
// reserves the worst-case header and tail notice; the header reports the actual
// emitted count, and hitting the output cap is disclosed with "(output cap
// reached)".
func formatFocusReport(scan focusScan, args focusArgs, candidates []pullRequest, counts focusCounts, token string) string {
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
	for _, item := range shown {
		block := formatFocusPRBlock(item, token)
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
