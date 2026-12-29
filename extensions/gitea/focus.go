package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// maxFocusScanPages bounds how many 50-PR pages gitea_focus may read.
	maxFocusScanPages     = 5
	defaultFocusScanPages = 2
	maxFocusDays          = 90
	defaultFocusDays      = 7
	maxFocusLimit         = 50
	defaultFocusLimit     = 20
	maxFocusQueryRunes    = 200
	maxFocusAuthorRunes   = 200
	maxFocusReviewerRunes = 200
	maxFocusOwnerRunes    = 128
	maxFocusRepoRunes     = 128
	focusPageSize         = 50
	maxFocusOutputRunes   = 90000
	maxFocusOutputBytes   = 90000
)

// Gitea returns UpdatedAt and CreatedAt as RFC3339, and some versions use a
// numeric offset without a colon such as 2026-11-09T10:00:00.000+0800.
const (
	giteaTimeMillisLayout = "2006-01-02T15:04:05.999999999-0700"
	giteaTimeLayout       = "2006-01-02T15:04:05-0700"
)

type focusArgs struct {
	owner    string
	repo     string
	author   string
	reviewer string
	query    string
	filter   string
	days     int
	pages    int
	limit    int
}

// focusPR pairs a pull request with its parsed UTC update time. Timestamps are
// normalized to UTC so results do not depend on the process local time zone.
type focusPR struct {
	item       pullRequest
	updated    time.Time
	source     string
	hasUpdated bool
}

func parseGiteaTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, giteaTimeMillisLayout, giteaTimeLayout} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// focusPRInfo parses UpdatedAt first and falls back to CreatedAt when
// UpdatedAt is missing or unparseable.
func focusPRInfo(item pullRequest) focusPR {
	rawUpdated := strings.TrimSpace(item.UpdatedAt)
	rawCreated := strings.TrimSpace(item.CreatedAt)
	source := rawUpdated
	if source == "" {
		source = rawCreated
	}
	if parsed, ok := parseGiteaTime(rawUpdated); ok {
		return focusPR{item: item, updated: parsed, source: source, hasUpdated: true}
	}
	if parsed, ok := parseGiteaTime(rawCreated); ok {
		return focusPR{item: item, updated: parsed, source: source, hasUpdated: true}
	}
	return focusPR{item: item, source: source}
}

func focusCutoff(now time.Time, days int) time.Time {
	return now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
}

// focusIsStale reports whether the pull request was last updated more than
// days days ago, using the injected UTC clock.
func focusIsStale(fi focusPR, now time.Time, days int) bool {
	if !fi.hasUpdated || days <= 0 {
		return false
	}
	return fi.updated.Before(focusCutoff(now, days))
}

func prIsDraft(item pullRequest) bool {
	return item.Draft != nil && *item.Draft
}

func focusFilterMatches(fi focusPR, filter string, now time.Time, days int) bool {
	switch filter {
	case "", "all":
		return true
	case "ready":
		return !prIsDraft(fi.item)
	case "draft":
		return prIsDraft(fi.item)
	case "stale":
		return focusIsStale(fi, now, days)
	default:
		return false
	}
}

// focusPRMatchesPageFilter applies the list page quick filter to an already
// loaded pull request.
func focusPRMatchesPageFilter(item pullRequest, filter string) bool {
	switch filter {
	case "":
		return true
	case "ready":
		return !prIsDraft(item)
	case "draft":
		return prIsDraft(item)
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

// focusUserMatches compares a redacted user field against the already
// normalized target. Remote names are redacted first so a configured token or
// proxy credential can never be probed through author or reviewer matching.
func focusUserMatches(u user, target, token string) bool {
	if target == "" {
		return true
	}
	login := focusMatchKey(redactedInline(u.Login, token))
	fullName := focusMatchKey(redactedInline(u.FullName, token))
	return strings.EqualFold(login, target) || strings.EqualFold(fullName, target)
}

func focusAuthorMatches(item pullRequest, author, token string) bool {
	if author == "" {
		return true
	}
	return focusUserMatches(item.User, focusMatchKey(author), token)
}

func focusReviewerMatches(item pullRequest, reviewer, token string) bool {
	if reviewer == "" {
		return true
	}
	target := focusMatchKey(reviewer)
	for _, u := range item.RequestedReviewers {
		if focusUserMatches(u, target, token) {
			return true
		}
	}
	return false
}

// focusPRMatchesQuery matches a case-insensitive substring over the documented
// fields after redacting every remote field, so hidden credentials cannot be
// inferred from matched counts.
func focusPRMatchesQuery(item pullRequest, query, token string) bool {
	needle := focusMatchText(query)
	if needle == "" {
		return true
	}
	fields := [...]string{
		"#" + strconv.FormatInt(item.Number, 10),
		redactedInline(item.Title, token),
		redactedMultiline(item.Body, token),
		redactedInline(item.Head.Ref, token),
		redactedInline(item.Base.Ref, token),
		redactedInline(item.User.Login, token),
	}
	for _, field := range fields {
		if strings.Contains(focusMatchText(field), needle) {
			return true
		}
	}
	return false
}

// sortFocusPRs orders by parsed UpdatedAt descending with unparseable times
// last, and by pull request number ascending within the same update time.
func sortFocusPRs(items []focusPR) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.hasUpdated != b.hasUpdated {
			return a.hasUpdated
		}
		if a.hasUpdated && !a.updated.Equal(b.updated) {
			return a.updated.After(b.updated)
		}
		if a.item.Number != b.item.Number {
			return a.item.Number < b.item.Number
		}
		return a.item.ID < b.item.ID
	})
}

type focusScan struct {
	Items   []focusPR
	Pages   int
	HasMore bool
}

func focusDedupeKey(item pullRequest) string {
	if item.Number > 0 {
		return "number:" + strconv.FormatInt(item.Number, 10)
	}
	if item.ID > 0 {
		return "id:" + strconv.FormatInt(item.ID, 10)
	}
	return ""
}

// scanFocusPullRequests reads pages 1 through pages of the existing
// c.pullRequests endpoint (state=open, limit=50), deduplicating by Number (or
// ID when Number is missing) and stopping early on an empty or short page. When
// the last allowed page is exactly full it probes page pages+1 once; the probe
// is not counted in Pages or scanned pull requests, and only an unseen non-empty
// pull request on the probe page sets HasMore.
func scanFocusPullRequests(ctx context.Context, cl *client, owner, repo string, pages int) (focusScan, error) {
	var scan focusScan
	seen := map[string]bool{}
	lastFull := false
	for page := 1; page <= pages; page++ {
		if err := ctx.Err(); err != nil {
			return focusScan{}, err
		}
		batch, err := cl.pullRequests(ctx, owner, repo, page)
		if err != nil {
			return focusScan{}, err
		}
		scan.Pages++
		for _, item := range batch {
			key := focusDedupeKey(item)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			scan.Items = append(scan.Items, focusPRInfo(item))
		}
		if len(batch) < focusPageSize {
			scan.HasMore = false
			return scan, nil
		}
		lastFull = true
	}
	scan.HasMore = false
	if lastFull && pages > 0 {
		if err := ctx.Err(); err != nil {
			return focusScan{}, err
		}
		probe, err := cl.pullRequests(ctx, owner, repo, pages+1)
		if err != nil {
			return focusScan{}, err
		}
		for _, item := range probe {
			key := focusDedupeKey(item)
			if key != "" && !seen[key] {
				scan.HasMore = true
				break
			}
		}
	}
	return scan, nil
}

type focusCounts struct {
	Scanned int
	Matched int
}

// summarizeFocus filters scanned pull requests by author, reviewer, query and
// filter, sorts matched pull requests deterministically and returns every
// matched candidate (limit is applied when the report is assembled).
func summarizeFocus(scan focusScan, args focusArgs, now time.Time, token string) ([]focusPR, focusCounts) {
	counts := focusCounts{Scanned: len(scan.Items)}
	matched := make([]focusPR, 0, len(scan.Items))
	for _, fi := range scan.Items {
		if !focusAuthorMatches(fi.item, args.author, token) {
			continue
		}
		if !focusReviewerMatches(fi.item, args.reviewer, token) {
			continue
		}
		if !focusPRMatchesQuery(fi.item, args.query, token) {
			continue
		}
		if !focusFilterMatches(fi, args.filter, now, args.days) {
			continue
		}
		matched = append(matched, fi)
	}
	sortFocusPRs(matched)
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
	name := redactedInline(u.FullName, token)
	login := redactedInline(u.Login, token)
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
func formatFocusPRBlock(fi focusPR, token string) string {
	title := clipText(redactedInline(fi.item.Title, token), 500)
	if title == "" {
		title = "(no title)"
	}
	state := redactedInline(fi.item.State, token)
	if state == "" {
		state = "unknown"
	}
	author := focusUserLabel(fi.item.User, token)
	if author == "" {
		author = "unknown"
	}
	head := redactedInline(fi.item.Head.Ref, token)
	if head == "" {
		head = "unknown"
	}
	base := redactedInline(fi.item.Base.Ref, token)
	if base == "" {
		base = "unknown"
	}
	reviewers := make([]string, 0, len(fi.item.RequestedReviewers))
	for _, u := range fi.item.RequestedReviewers {
		if label := focusUserLabel(u, token); label != "" {
			reviewers = append(reviewers, label)
		}
	}
	reviewerText := "none"
	if len(reviewers) > 0 {
		reviewerText = strings.Join(reviewers, ", ")
	}
	updated := "unknown"
	if fi.source != "" {
		if cleaned := redactedInline(fi.source, token); cleaned != "" {
			updated = cleaned
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- PR #%d: %s\n", fi.item.Number, title)
	fmt.Fprintf(&b, "  State: %s | draft: %s | author: %s | from %s to %s | reviewers: %s | updated: %s\n",
		clipText(state, 64), yesNo(prIsDraft(fi.item)), clipText(author, 200),
		clipText(head, 200), clipText(base, 200), clipText(reviewerText, 400), clipText(updated, 64))
	return b.String()
}

func focusOwnerLabel(args focusArgs, token string) string {
	if args.owner == "" || args.repo == "" {
		return "all"
	}
	return clipText(redactedInline(args.owner, token), maxFocusOwnerRunes) + "/" + clipText(redactedInline(args.repo, token), maxFocusRepoRunes)
}

func focusAuthorLabel(args focusArgs, token string) string {
	if args.author == "" {
		return "all"
	}
	cleaned := redactedInline(args.author, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxFocusAuthorRunes)
}

func focusReviewerLabel(args focusArgs, token string) string {
	if args.reviewer == "" {
		return "all"
	}
	cleaned := redactedInline(args.reviewer, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxFocusReviewerRunes)
}

func focusQueryLabel(args focusArgs, token string) string {
	if args.query == "" {
		return "all"
	}
	cleaned := redactedInline(args.query, token)
	if cleaned == "" {
		return "all"
	}
	return clipText(cleaned, maxFocusQueryRunes)
}

func focusHeaderLine(scan focusScan, args focusArgs, counts focusCounts, showing int, token string) string {
	return fmt.Sprintf("Gitea focus | filter: %s | days: %d | repository: %s | author: %s | reviewer: %s | query: %s | pull requests scanned: %d | pages scanned: %d | has more pages: %s | matched: %d | showing: %d\n",
		focusFilterLabel(args.filter), args.days, focusOwnerLabel(args, token), focusAuthorLabel(args, token),
		focusReviewerLabel(args, token), focusQueryLabel(args, token), counts.Scanned, scan.Pages,
		yesNo(scan.HasMore), counts.Matched, showing)
}

func focusEmptyLine(args focusArgs) string {
	return fmt.Sprintf("No pull requests match filter %q in the scanned pages.\n", focusFilterLabel(args.filter))
}

func focusCapNotice(emitted, matched int) string {
	return fmt.Sprintf("Showing first %d of %d matched pull requests; (output cap reached).\n", emitted, matched)
}

func focusLimitFooter(args focusArgs, emitted, matched int) string {
	if args.limit < maxFocusLimit {
		return fmt.Sprintf("Showing first %d of %d matched pull requests; raise limit to see more or narrow author, reviewer, query, filter or days.\n", emitted, matched)
	}
	return fmt.Sprintf("Showing first %d of %d matched pull requests; narrow author, reviewer, query, filter or days to see more.\n", emitted, matched)
}

// formatFocusReport renders only counts derived from the scanned pages and the
// matched pull requests sorted deterministically. Complete pull request blocks
// are emitted one by one within a 90000-character and 90000-byte budget that
// reserves the worst-case header and tail notice; the header reports the actual
// emitted count, and hitting the output cap is disclosed with "(output cap
// reached)".
func formatFocusReport(scan focusScan, args focusArgs, candidates []focusPR, counts focusCounts, now time.Time, token string) string {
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
		block := formatFocusPRBlock(fi, token)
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

// nowTime returns the extension's injectable clock in UTC so results do not
// depend on the process local time zone.
func (a *app) nowTime() time.Time {
	if a != nil && a.now != nil {
		return a.now().UTC()
	}
	return time.Now().UTC()
}
