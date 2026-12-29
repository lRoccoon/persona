package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Project string `json:"p,omitempty"`
	Repo    string `json:"r,omitempty"`
	Query   string `json:"q,omitempty"`
	Start   int    `json:"s,omitempty"`
	PRID    int64  `json:"i,omitempty"`
	Mode    string `json:"m,omitempty"`
	DraftID string `json:"d,omitempty"`
	// FocusFilter and ShowMarkdown use fresh short tags so existing state
	// fields keep their JSON tags for older clients.
	FocusFilter  string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

const (
	maxQueryChars = 200
	maxViewStart  = 1000
	maxListPages  = 10
	maxDraftIDLen = maxRequestIDBytes - len("ui-unapprove:")
	// focusFilterActionPrefix and detailActionPrefix carry values in action
	// ids for apps before UI version 4, which drop Action.Values.
	focusFilterActionPrefix  = "focus-filter:"
	detailActionPrefix       = "detail:"
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	maxActionIDRunes       = 128
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown review brief to
	// the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownMetaRunes  = 200
	maxMarkdownMetaBytes  = 400
)

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail":
		return true
	default:
		return false
	}
}

func validFocusFilterState(value string) bool {
	return value == "" || value == "needs_review" || value == "approved"
}

func focusFilterValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "needs_review", "approved":
		return raw, true
	default:
		return "", false
	}
}

func focusFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "needs_review", "approved":
		return raw, true
	default:
		return "", false
	}
}

func activeFocusKey(active string) string {
	if active == "" {
		return "all"
	}
	return active
}

func validPositiveDecimal(raw string) bool {
	if raw == "" || len(raw) > 19 {
		return false
	}
	if len(raw) > 1 && raw[0] == '0' {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

func validDraftID(id string) bool {
	if len(id) == 0 || len(id) > maxDraftIDLen || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return false
		}
	}
	return true
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	if r.State == "" {
		return pageState{}, nil
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	raw := bytes.TrimSpace([]byte(r.State))
	if err := checkStrictJSONObject(raw, wire.StateMost, true, true); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if !validMode(st.Mode) ||
		!validFocusFilterState(st.FocusFilter) ||
		(st.ShowMarkdown && st.Mode != "detail") ||
		!utf8.ValidString(st.Query) || utf8.RuneCountInString(st.Query) > maxQueryChars ||
		st.Start < 0 || st.Start > maxViewStart ||
		st.PRID < 0 ||
		(st.Project != "" && !validRepoSegment(st.Project)) ||
		(st.Repo != "" && !validRepoSegment(st.Repo)) ||
		(st.DraftID != "" && !validDraftID(st.DraftID)) {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

// boundStateForView keeps a page state within wire.StateMost by shrinking
// optional presentation and navigation fields. List states drop ShowMarkdown,
// Query, Start and FocusFilter in that order. Detail states drop Query and
// Start before ShowMarkdown so a long search query does not discard the
// Markdown toggle, then FocusFilter. Detail states keep the user's core
// identity and DraftID intact; only when even that core payload cannot fit
// does it fall back to the safe empty root state pageState{}.
func boundStateForView(st pageState) (pageState, string) {
	identityOK := func(c pageState) bool {
		switch c.Mode {
		case "", "list":
			return (c.Project == "" && c.Repo == "") || validProjectRepo(c.Project, c.Repo) == nil
		case "detail":
			return validProjectRepo(c.Project, c.Repo) == nil && c.PRID > 0 && (c.DraftID == "" || validDraftID(c.DraftID))
		default:
			return false
		}
	}
	try := func(candidates ...pageState) (pageState, string, bool) {
		for _, candidate := range candidates {
			if !identityOK(candidate) {
				continue
			}
			if raw, err := encodeViewState(candidate); err == nil {
				return candidate, raw, true
			}
		}
		return pageState{}, "", false
	}
	clean := st
	clean.ShowMarkdown = false
	noQuery := clean
	noQuery.Query = ""
	noStart := noQuery
	noStart.Start = 0
	noFocus := noStart
	noFocus.FocusFilter = ""
	switch st.Mode {
	case "", "list":
		minimal := pageState{Mode: st.Mode, Project: st.Project, Repo: st.Repo}
		if c, raw, ok := try(st, clean, noQuery, noStart, noFocus, minimal); ok {
			return c, raw
		}
	case "detail":
		dropQuery := st
		dropQuery.Query = ""
		dropQueryStart := dropQuery
		dropQueryStart.Start = 0
		dropStart := st
		dropStart.Start = 0
		noShowMarkdown := dropQueryStart
		noShowMarkdown.ShowMarkdown = false
		detailNoFocus := noShowMarkdown
		detailNoFocus.FocusFilter = ""
		minimal := pageState{Mode: "detail", Project: st.Project, Repo: st.Repo, PRID: st.PRID, DraftID: st.DraftID}
		if c, raw, ok := try(st, dropQuery, dropQueryStart, dropStart, noShowMarkdown, detailNoFocus, minimal); ok {
			return c, raw
		}
	}
	return pageState{}, ext.EncodeState(pageState{})
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
		if len(r.Action) > maxActionIDRunes {
			return nil, errors.New("invalid focus filter")
		}
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("focus filter is only available in the pull request list")
		}
		filter, ok := focusFilterActionValue(strings.TrimPrefix(r.Action, focusFilterActionPrefix))
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.FocusFilter, st.ShowMarkdown = filter, false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if len(r.Action) > maxActionIDRunes {
			return nil, errors.New("invalid PR ID")
		}
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("detail is only available in the pull request list")
		}
		if err := validProjectRepo(st.Project, st.Repo); err != nil {
			return nil, errors.New("project and repository are required")
		}
		rawID := strings.TrimPrefix(r.Action, detailActionPrefix)
		if !validPositiveDecimal(rawID) {
			return nil, errors.New("invalid PR ID")
		}
		id, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid PR ID")
		}
		st.PRID, st.Mode, st.DraftID, st.ShowMarkdown = id, "detail", "", false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "search":
		st.Query, st.Start, st.Mode, st.PRID, st.DraftID, st.ShowMarkdown = clipText(sanitizeInline(r.Values["q"]), maxQueryChars), 0, "list", 0, "", false
	case "scope":
		if err := validProjectRepo(r.Values["project"], r.Values["repo"]); err != nil {
			return nil, err
		}
		st.Project, st.Repo, st.Start, st.Mode, st.PRID, st.DraftID = r.Values["project"], r.Values["repo"], 0, "list", 0, ""
		st.FocusFilter, st.ShowMarkdown = "", false
	case "more":
		if st.Start < maxViewStart {
			st.Start = min(st.Start+50, maxViewStart)
		}
	case "focus-filter":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("focus filter is only available in the pull request list")
		}
		filter, ok := focusFilterValue(r.Values["focus"])
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.FocusFilter, st.ShowMarkdown = filter, false
	case "clear-focus-filter":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("focus filter is only available in the pull request list")
		}
		st.FocusFilter, st.ShowMarkdown = "", false
	case "detail":
		if err := validProjectRepo(st.Project, st.Repo); err != nil {
			return nil, errors.New("project and repository are required")
		}
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid PR ID")
		}
		st.PRID, st.Mode, st.DraftID, st.ShowMarkdown = id, "detail", "", false
	case "markdown", "md":
		if st.Mode != "detail" || st.PRID <= 0 || validProjectRepo(st.Project, st.Repo) != nil {
			return nil, errors.New("pull request detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "back":
		st.Mode, st.PRID, st.DraftID, st.ShowMarkdown = "list", 0, "", false
	case "approve", "unapprove":
		if st.PRID <= 0 || !validDraftID(st.DraftID) {
			return nil, errors.New("PR ID and draft ID are required")
		}
		if err := validProjectRepo(st.Project, st.Repo); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(reviewArgs{Project: st.Project, Repo: st.Repo, ID: st.PRID})
		if err != nil {
			return nil, err
		}
		actCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := a.doAction(actCtx, "ui-"+r.Action+":"+st.DraftID, "bitbucket_"+r.Action, raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

// maxViewPullRequests keeps the accumulated list within the SDK's component limit.
const maxViewPullRequests = 250

// collectPullRequests reads pages from start 0 through start following Bitbucket's
// nextPageStart cursor so that Load more extends the list without skipping items
// when the server page limit is smaller than 50, while bounding total requests.
func (a *app) collectPullRequests(ctx context.Context, project, repo string, start int) ([]pullRequest, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validProjectRepo(project, repo); err != nil {
		return nil, false, err
	}
	if start < 0 || start > maxViewStart {
		return nil, false, errors.New("invalid pagination start")
	}
	c, _, _ := a.snapshot()
	var out []pullRequest
	more := false
	pos := 0
	pages := 0
	for pos <= start && len(out) < maxViewPullRequests && pages < maxListPages {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		page, err := c.pullRequests(ctx, project, repo, pos)
		if err != nil {
			return nil, false, err
		}
		pages++
		out = append(out, page.Values...)
		if page.IsLastPage || page.NextPageStart == nil {
			more = false
			break
		}
		next := *page.NextPageStart
		if next <= pos {
			return nil, false, errors.New("Bitbucket returned a non-advancing pagination cursor")
		}
		more = true
		pos = next
	}
	if len(out) > maxViewPullRequests {
		out = out[:maxViewPullRequests]
	}
	return out, more && len(out) < maxViewPullRequests && pages < maxListPages && pos <= maxViewStart, nil
}

func detailRowAction(r *ext.UIRequest, id string) wire.Action {
	act := wire.Action{ID: "detail", Values: map[string]string{"id": id}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+id) <= maxActionIDRunes {
		act.ID = detailActionPrefix + id
	}
	return act
}

// focusFilterSection builds the pull request list quick filter. On UI version 2
// and newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The all
// option uses the nonempty sentinel value "all"; clearing the filter uses the
// dedicated clear-focus-filter action id.
func focusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.focusAll},
		{"needs_review", t.focusNeedsReview},
		{"approved", t.focusApproved},
	}
	activeLabel := t.focusAll
	key := activeFocusKey(active)
	for _, opt := range options {
		if opt.value == key {
			activeLabel = opt.title
		}
	}
	sec := &wire.Section{Title: t.focusFilter}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.activeFocusFilter, activeLabel, matched), 1800)})
	segmented := r != nil && r.UIVersion >= minSegmentedUIVersion
	if segmented {
		for _, opt := range options {
			if utf8.RuneCountInString(opt.title) > maxSegmentedTitleRunes {
				segmented = false
				break
			}
		}
	}
	if segmented {
		choices := make([]wire.Choice, 0, len(options))
		for _, opt := range options {
			choices = append(choices, wire.Choice{Value: opt.value, Title: opt.title})
		}
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "focus", Value: key, Choices: choices, Action: &wire.Action{ID: "focus-filter"}})
	} else {
		for _, opt := range options {
			actionID := "focus-filter"
			if r != nil && r.UIVersion < minActionValuesUIVersion {
				actionID = focusFilterActionPrefix + opt.value
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: clipText(opt.title, 200), Action: &wire.Action{ID: actionID, Values: map[string]string{"focus": opt.value}}})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearFocusFilter, Action: &wire.Action{ID: "clear-focus-filter"}})
	}
	return sec
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || !c.configured() {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := clientToken(c)
	if st.Mode == "detail" {
		if err := validProjectRepo(st.Project, st.Repo); err != nil {
			return nil, errors.New("project and repository are required for PR details")
		}
		if st.PRID <= 0 {
			return nil, errors.New("invalid PR ID")
		}
		item, err := c.pullRequest(ctx, st.Project, st.Repo, st.PRID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		activities, err := c.activities(ctx, st.Project, st.Repo, st.PRID)
		a.recordFor(c, err)
		if err != nil {
			return nil, err
		}
		st.DraftID = randomID()
		return detailViewWithToken(r, st, item, activities, token), nil
	}
	if err := validProjectRepo(st.Project, st.Repo); err != nil {
		return nil, errors.New("project and repository are required")
	}
	items, more, err := a.collectPullRequests(ctx, st.Project, st.Repo, st.Start)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	loaded := make([]pullRequest, 0, min(len(items), maxViewPullRequests))
	seen := map[int64]bool{}
	for _, item := range items {
		if item.ID <= 0 || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		loaded = append(loaded, item)
	}
	st, encodedState := boundStateForView(st)
	section := wire.Section{}
	cleanQuery := strings.ToLower(sanitizeInline(st.Query))
	matched := 0
	for _, item := range loaded {
		if !focusPRMatchesPageFilter(item, st.FocusFilter) {
			continue
		}
		rowTitleText := redactedInline(item.Title, token)
		if cleanQuery != "" && !strings.Contains(strings.ToLower(rowTitleText), cleanQuery) {
			continue
		}
		matched++
		if len(section.Items) >= maxViewPullRequests {
			break
		}
		idLabel := strconv.FormatInt(item.ID, 10)
		displayID := idLabel
		if idContainsSecret(idLabel, token) {
			displayID = redactedInline(idLabel, token)
		}
		rowTitle := clipText(fmt.Sprintf("#%s %s", displayID, rowTitleText), 1800)
		rowSubtitle := clipText(redactedInline(item.Author.User.DisplayName, token)+" · "+redactedInline(item.FromRef.DisplayID, token), 1800)
		act := detailRowAction(r, idLabel)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      boundedKey("pr-", keyIDFor(idLabel, token)),
			Title:    rowTitle,
			Subtitle: rowSubtitle,
			Action:   &act,
		})
	}
	if len(section.Items) == 0 {
		emptyTitle := t.noPRs
		switch {
		case st.FocusFilter != "":
			emptyTitle = t.noFocusMatches
		case cleanQuery != "":
			emptyTitle = t.noQueryMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if (st.FocusFilter != "" || cleanQuery != "") && matched == 0 && more {
		moreText := t.noFocusMatchesMorePages
		if st.FocusFilter == "" {
			moreText = t.noQueryMatchesMorePages
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(moreText, 1800), Style: wire.TextStyleSecondary})
	}
	section.Title = fmt.Sprintf(t.results, matched)
	if more {
		next := st
		next.ShowMarkdown = false
		if next.Start < maxViewStart {
			next.Start = min(next.Start+50, maxViewStart)
		}
		if _, err := encodeViewState(next); err == nil {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
		}
	}
	v := &wire.View{
		Title:  t.reviews,
		State:  encodedState,
		Search: &wire.Search{Placeholder: t.search, Value: clipText(sanitizeInline(st.Query), maxQueryChars), Action: wire.Action{ID: "search"}},
		Sections: []wire.Section{
			section,
			*focusFilterSection(r, t, st.FocusFilter, matched),
		},
	}
	return v, nil
}

// httpsLink reports whether a link component can carry raw: the view schema requires lowercase https:// and no credentials.
func httpsLink(raw string) bool {
	if !strings.HasPrefix(raw, "https://") || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost {
		return false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	return wire.CheckHTTPS(raw, "link") == nil
}

func detailView(r *ext.UIRequest, st pageState, item pullRequest, activities []activity) *wire.View {
	return detailViewWithToken(r, st, item, activities, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item pullRequest, activities []activity, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	hasContent := hasMarkdownBriefContent(item, activities)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encodedState := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, activities, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encodedState = boundStateForView(st)
		}
	}
	cleanTitle := redactedInline(item.Title, token)
	var items []wire.Component
	if title := clipText(cleanTitle, 1800); title != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: title})
	}
	items = append(items, wire.Component{
		Type: wire.ComponentText,
		Text: clipText(t.author+": "+redactedInline(item.Author.User.DisplayName, token)+" · "+redactedInline(item.FromRef.DisplayID, token)+" → "+redactedInline(item.ToRef.DisplayID, token), 1800),
	})
	if len(item.Links.Self) > 0 && httpsLink(item.Links.Self[0].Href) && safePRLink(item.Links.Self[0].Href, token) {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.openPR, URL: item.Links.Self[0].Href})
	}
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.approve, Action: &wire.Action{ID: "approve", Confirm: clipText(t.approve+"\n"+cleanTitle, wire.StringMost)}},
		wire.Component{Type: wire.ComponentButton, Title: t.unapprove, Action: &wire.Action{ID: "unapprove", Confirm: clipText(t.unapprove+"\n"+cleanTitle, wire.StringMost)}},
	)
	if hasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: fmt.Sprintf("PR #%d", item.ID), State: encodedState, Sections: []wire.Section{{Title: t.reviews, Items: items}}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		if md.TitleClipped {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(t.markdownTitleTruncated, 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if desc := redactedMultiline(item.Description, token); strings.TrimSpace(desc) != "" {
		description := capComponents(textComponents(desc, maxDescriptionItems+1), maxDescriptionItems)
		if len(description) > 0 {
			used += len(description)
			v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: description})
		}
	}
	if len(item.Reviewers) > 0 {
		section := wire.Section{Title: t.reviewers}
		for _, reviewer := range item.Reviewers {
			if len(section.Items) >= maxReviewerItems {
				break
			}
			name := redactedInline(reviewer.User.DisplayName, token)
			if name == "" {
				name = redactedInline(reviewer.User.Name, token)
			}
			if name == "" {
				name = t.reviewers
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Title:    clipText(name, 1800),
				Subtitle: clipText(fmt.Sprintf("approved=%v · %s", reviewer.Approved, redactedInline(reviewer.Status, token)), 1800),
			})
		}
		used += len(section.Items)
		v.Sections = append(v.Sections, section)
	}
	if len(activities) > 0 && maxViewItems > used {
		remaining := maxViewItems - used
		section := wire.Section{Title: t.comments}
		for _, activity := range activities {
			if len(section.Items) > remaining {
				break
			}
			bodyText := redactedMultiline(activity.Comment.Text, token)
			if strings.TrimSpace(bodyText) == "" {
				continue
			}
			budget := remaining + 1 - len(section.Items)
			body := textComponents(bodyText, budget)
			if len(body) == 0 {
				continue
			}
			author := redactedInline(activity.Comment.Author.DisplayName, token)
			if author == "" {
				author = redactedInline(activity.Comment.Author.Name, token)
			}
			if author != "" {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(author, 1800), Style: wire.TextStyleSecondary})
			}
			section.Items = append(section.Items, body...)
		}
		if len(section.Items) > 0 {
			section.Items = capComponents(section.Items, remaining)
			if len(section.Items) > 0 {
				v.Sections = append(v.Sections, section)
			}
		}
	}
	return v
}

// markdownComponent draws the Markdown review brief with ComponentCode on UI
// version 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

type markdownBrief struct {
	Text         string
	Shown        int
	Total        int
	Truncated    bool
	TitleClipped bool
	HasContent   bool
}

func hasVisibleBriefText(s string) bool {
	if s == "" {
		return false
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return strings.TrimSpace(cleanMultilineText(s)) != ""
}

// hasMarkdownBriefContent checks whether the pull request has visible title,
// description or comment text without building or redacting the full brief.
func hasMarkdownBriefContent(item pullRequest, activities []activity) bool {
	if hasVisibleBriefText(item.Title) || hasVisibleBriefText(item.Description) {
		return true
	}
	for _, act := range activities {
		if hasVisibleBriefText(act.Comment.Text) {
			return true
		}
	}
	return false
}

func clipMarkdownTitle(title string) (string, bool) {
	if utf8.RuneCountInString(title) <= maxMarkdownTitleRunes && len(title) <= maxMarkdownTitleBytes {
		return title, false
	}
	const ellipsis = "…"
	limitRunes := maxMarkdownTitleRunes - 1
	limitBytes := maxMarkdownTitleBytes - len(ellipsis)
	if limitRunes < 0 || limitBytes < 0 {
		return clipRunesBytes(title, maxMarkdownTitleRunes, maxMarkdownTitleBytes), true
	}
	return clipRunesBytes(title, limitRunes, limitBytes) + ellipsis, true
}

type briefLineWriter struct {
	b     strings.Builder
	shown int
	total int
	runes int
	full  bool
}

func (w *briefLineWriter) add(line string) {
	w.total++
	if w.full {
		return
	}
	lineRunes := utf8.RuneCountInString(line)
	sepRunes, sepBytes := 0, 0
	if w.shown > 0 {
		sepRunes, sepBytes = 1, 1
	}
	if w.runes+sepRunes+lineRunes > maxMarkdownRunes || w.b.Len()+sepBytes+len(line) > maxMarkdownBytes {
		w.full = true
		return
	}
	if w.shown > 0 {
		w.b.WriteByte('\n')
	}
	w.b.WriteString(line)
	w.runes += sepRunes + lineRunes
	w.shown++
}

func (w *briefLineWriter) skipLines(text string) {
	w.total += strings.Count(text, "\n") + 1
}

func (w *briefLineWriter) addLines(text string) {
	if text == "" {
		return
	}
	if w.full {
		w.skipLines(text)
		return
	}
	for {
		idx := strings.IndexByte(text, '\n')
		if idx < 0 {
			w.add(text)
			return
		}
		w.add(text[:idx])
		text = text[idx+1:]
		if w.full {
			w.skipLines(text)
			return
		}
	}
}

// buildMarkdownBrief renders a copyable Markdown review brief for one pull
// request. The header, localized status, branch, author, reviewer and
// description labels, redacted description preserving line breaks and
// non-empty activity comments are normalized and redacted first; whole lines
// are included only while the text stays within maxMarkdownRunes characters
// and maxMarkdownBytes bytes. Title clipping at 1800 characters and bytes is
// reported separately from whole-line truncation.
func buildMarkdownBrief(item pullRequest, activities []activity, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item, activities) {
		return markdownBrief{}
	}
	var w briefLineWriter
	title := redactedInline(item.Title, token)
	headerTitle, titleClipped := clipMarkdownTitle(title)
	header := fmt.Sprintf(t.markdownHeaderUntitled, item.ID)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, item.ID, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	state := redactedInline(item.State, token)
	if state == "" {
		state = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownStatus, clipRunesBytes(state, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	from := redactedInline(item.FromRef.DisplayID, token)
	if from == "" {
		from = t.markdownNone
	}
	to := redactedInline(item.ToRef.DisplayID, token)
	if to == "" {
		to = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownBranches, clipRunesBytes(from, maxMarkdownMetaRunes, maxMarkdownMetaBytes), clipRunesBytes(to, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	author := focusUserLabel(item.Author.User, token)
	if author == "" {
		author = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownAuthor, clipRunesBytes(author, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	reviewers := make([]string, 0, len(item.Reviewers))
	for _, reviewer := range item.Reviewers {
		label := focusUserLabel(reviewer.User, token)
		if label == "" {
			label = t.markdownNone
		}
		status := redactedInline(reviewer.Status, token)
		if status == "" {
			status = t.markdownNone
		}
		approved := t.markdownNo
		if reviewer.Approved || reviewer.Status == "APPROVED" {
			approved = t.markdownYes
		}
		reviewers = append(reviewers, fmt.Sprintf(t.markdownReviewerItem,
			clipRunesBytes(label, maxMarkdownMetaRunes, maxMarkdownMetaBytes),
			approved,
			clipRunesBytes(status, 64, 128)))
	}
	reviewerText := t.markdownNone
	if len(reviewers) > 0 {
		reviewerText = strings.Join(reviewers, ", ")
	}
	w.add(fmt.Sprintf(t.markdownReviewers, clipRunesBytes(reviewerText, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	if desc := redactedMultiline(item.Description, token); desc != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(desc)
	}
	visible := make([]activity, 0, len(activities))
	for _, act := range activities {
		if act.Comment.Text == "" || !hasVisibleBriefText(act.Comment.Text) {
			continue
		}
		visible = append(visible, act)
	}
	if len(visible) > 0 {
		w.add("")
		w.add(t.markdownCommentsSection)
		for _, act := range visible {
			author := focusUserLabel(act.Comment.Author, token)
			if author == "" {
				author = t.markdownNone
			}
			w.add("")
			w.add(fmt.Sprintf(t.markdownCommentBy, clipRunesBytes(author, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
			w.addLines(redactedMultiline(act.Comment.Text, token))
		}
	}
	return markdownBrief{
		Text:         w.b.String(),
		Shown:        w.shown,
		Total:        w.total,
		Truncated:    w.shown < w.total,
		TitleClipped: titleClipped,
		HasContent:   true,
	}
}

const (
	// maxViewItems keeps the pull request view within the SDK's 300 component limit, whatever the pull request holds.
	maxViewItems = 250
	// maxDescriptionItems and maxReviewerItems leave the comments room when the description or the reviewers are many.
	maxDescriptionItems = 100
	maxReviewerItems    = 20
)

// capComponents keeps the first n components and shows the cut on the last one.
func capComponents(items []wire.Component, n int) []wire.Component {
	if n <= 0 {
		return nil
	}
	if len(items) <= n {
		return items
	}
	items = items[:n]
	items[n-1].Text = clipText(items[n-1].Text, 1700) + " […]"
	return items
}

func textComponents(text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), wire.StringMost)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			if len(out) >= limit {
				return out
			}
			r = r[n:]
		}
	}
	return out
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 && utf8.RuneCountInString(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "k-" + hex.EncodeToString(sum[:16])
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
