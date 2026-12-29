package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Mode    string `json:"m,omitempty"`
	Tags    string `json:"t,omitempty"`
	Start   int    `json:"s,omitempty"`
	DraftID string `json:"d,omitempty"`
	URL     string `json:"u,omitempty"`
	Title   string `json:"a,omitempty"`
	Notes   string `json:"b,omitempty"`
	NewTags string `json:"g,omitempty"`

	Focus        string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
	Href         string `json:"h,omitempty"`
	ListMode     string `json:"v,omitempty"`
	SavedTime    string `json:"e,omitempty"`
	Shared       string `json:"r,omitempty"`
	ToRead       string `json:"w,omitempty"`
}

const (
	maxViewRecords   = 250
	maxTagFilterRune = 800
	pageSize         = 50
	maxArchiveStart  = 100000

	// focusFilterActionPrefix and detailActionPrefix carry values in action
	// ids for apps before UI version 4, which drop Action.Values.
	focusFilterActionPrefix  = "focus-filter:"
	detailActionPrefix       = "detail:"
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions
	// that know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	maxActionIDRunes       = 128
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown bookmark brief
	// to the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownMetaRunes  = 200
	maxMarkdownMetaBytes  = 400
)

func validMode(mode string) bool {
	switch mode {
	case "", "recent", "archive", "create", "review-create", "detail":
		return true
	default:
		return false
	}
}

func validListMode(mode string) bool {
	return mode == "" || mode == "recent" || mode == "archive"
}

func inListView(st pageState) bool {
	return validListMode(st.Mode)
}

func validFocusFilterState(value string) bool {
	return value == "" || value == "unread" || value == "annotated"
}

func focusFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "unread", "annotated":
		return raw, true
	default:
		return "", false
	}
}

// focusFilterActionValue decodes the value carried in a focus-filter:<value>
// action id. The colon form always names one of the three options explicitly.
func focusFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "unread", "annotated":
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

func listModeOf(st pageState) string {
	if validListMode(st.Mode) {
		return st.Mode
	}
	if validListMode(st.ListMode) {
		return st.ListMode
	}
	return ""
}

// safeHTTPSLink returns a normalized https URL without credentials, invisible
// formatting characters or unsafe runes, or "" when the URL cannot be shown.
func safeHTTPSLink(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 8192 || !utf8.ValidString(raw) || hasUnsafeRune(raw) || hasAnyFormatChar(raw) || strings.Contains(raw, "\\") {
		return "", false
	}
	const scheme = "https://"
	if len(raw) < len(scheme) || !strings.EqualFold(raw[:len(scheme)], scheme) {
		return "", false
	}
	raw = scheme + raw[len(scheme):]
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	host := strings.Trim(u.Hostname(), ".")
	if host == "" || strings.Contains(host, "%") {
		return "", false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", false
		}
	}
	return raw, true
}

func validDetailHref(raw string) error {
	if _, ok := safeHTTPSLink(raw); !ok {
		return errors.New("invalid Pinboard bookmark URL")
	}
	return nil
}

// safeBookmarkDisplayLink redacts a safe https link before it enters a view
// and refuses any link that would no longer be a clean HTTPS link after
// redaction.
func safeBookmarkDisplayLink(raw, token string) string {
	link, ok := safeHTTPSLink(raw)
	if !ok {
		return ""
	}
	if redactedInline(link, token) != link {
		return ""
	}
	return link
}

// stateForMode keeps only the fields each page mode needs, so optional
// navigation and presentation fields never crowd out the core state.
func stateForMode(st pageState) pageState {
	switch st.Mode {
	case "", "recent", "archive":
		return pageState{Mode: st.Mode, Tags: st.Tags, Start: st.Start, Focus: st.Focus}
	case "detail":
		return pageState{
			Mode: "detail", Href: st.Href, URL: st.URL, ListMode: st.ListMode,
			Tags: st.Tags, Start: st.Start, Focus: st.Focus, ShowMarkdown: st.ShowMarkdown,
			Title: st.Title, Notes: st.Notes, NewTags: st.NewTags,
			SavedTime: st.SavedTime, Shared: st.Shared, ToRead: st.ToRead,
		}
	case "create":
		return pageState{
			Mode: "create", DraftID: st.DraftID, Focus: st.Focus, ListMode: st.ListMode,
			Tags: st.Tags, Start: st.Start, URL: st.URL, Title: st.Title, Notes: st.Notes, NewTags: st.NewTags,
		}
	case "review-create":
		return pageState{
			Mode: "review-create", DraftID: st.DraftID, Focus: st.Focus, ListMode: st.ListMode,
			Tags: st.Tags, Start: st.Start, URL: st.URL, Title: st.Title, Notes: st.Notes, NewTags: st.NewTags,
		}
	default:
		return pageState{}
	}
}

func stateSafeForMode(st pageState) bool {
	if !validMode(st.Mode) || !validFocusFilterState(st.Focus) || !validListMode(st.ListMode) {
		return false
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return false
	}
	if st.Start < 0 || st.Start > maxArchiveStart || len([]rune(st.Tags)) > maxTagFilterRune ||
		len([]rune(st.URL)) > 4096 || len([]rune(st.Title)) > maxTitleChars ||
		len([]rune(st.Notes)) > 65536 || len([]rune(st.NewTags)) > 1000 || len([]rune(st.Href)) > 4096 {
		return false
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return false
	}
	return true
}

// boundStateForView degrades a page state through a safe chain until it fits
// wire.StateMost. Detail mode trims Focus, snapshot fields, Tags/Start/ListMode/URL
// and only then ShowMarkdown, keeping the open brief while optional fields are
// dropped. Other modes drop presentation and navigation fields first. Core
// identity and draft payloads are never silently altered, and a state that
// still cannot fit falls back to the safe root list state.
func boundStateForView(st pageState) (pageState, string) {
	try := func(c pageState) (pageState, string, bool) {
		c = stateForMode(c)
		if !stateSafeForMode(c) {
			return pageState{}, "", false
		}
		raw := ext.EncodeState(c)
		if raw != "" && len(raw) <= wire.StateMost {
			return c, raw, true
		}
		return pageState{}, "", false
	}
	if c, raw, ok := try(st); ok {
		return c, raw
	}
	if st.Mode == "detail" {
		d := st
		d.Focus = ""
		if c, raw, ok := try(d); ok {
			return c, raw
		}
		d.Title, d.Notes, d.NewTags, d.SavedTime, d.Shared, d.ToRead = "", "", "", "", "", ""
		if c, raw, ok := try(d); ok {
			return c, raw
		}
		d.Tags, d.Start, d.ListMode, d.URL = "", 0, "", ""
		if c, raw, ok := try(d); ok {
			return c, raw
		}
		d.ShowMarkdown = false
		if c, raw, ok := try(d); ok {
			return c, raw
		}
		fallback := pageState{}
		return fallback, ext.EncodeState(fallback)
	}
	c := st
	c.ShowMarkdown = false
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.Focus = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	if c.Mode == "create" || c.Mode == "review-create" {
		d := c
		d.ListMode, d.Tags, d.Start = "", "", 0
		if c, raw, ok := try(d); ok {
			return c, raw
		}
	}
	if validListMode(c.Mode) {
		d := c
		d.Tags, d.Start = "", 0
		if c, raw, ok := try(d); ok {
			return c, raw
		}
	}
	fallback := pageState{}
	return fallback, ext.EncodeState(fallback)
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := r.DecodeState(&st); err != nil || st.Start < 0 || st.Start > maxArchiveStart ||
		(st.DraftID != "" && validDraftID(st.DraftID) != nil) ||
		len([]rune(st.URL)) > 4096 || len([]rune(st.Title)) > maxTitleChars || len([]rune(st.Notes)) > 65536 || len([]rune(st.Tags)) > maxTagFilterRune || len([]rune(st.NewTags)) > 1000 ||
		len([]rune(st.Href)) > 4096 {
		return pageState{}, errors.New("invalid page state")
	}
	if !validMode(st.Mode) || !validFocusFilterState(st.Focus) || !validListMode(st.ListMode) ||
		(st.ShowMarkdown && st.Mode != "detail") {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode == "detail" {
		href := st.Href
		if href == "" {
			href = st.URL
		}
		if href == "" || validDetailHref(href) != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st)
}

func enterDetailState(st pageState, href string) pageState {
	return pageState{
		Mode:     "detail",
		Href:     href,
		ListMode: listModeOf(st),
		Tags:     st.Tags,
		Start:    st.Start,
		Focus:    st.Focus,
	}
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
		if !inListView(st) {
			return nil, errors.New("focus filter is only available in the bookmark list")
		}
		filter, ok := focusFilterActionValue(strings.TrimPrefix(r.Action, focusFilterActionPrefix))
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.Focus, st.ShowMarkdown = filter, false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if !inListView(st) {
			return nil, errors.New("detail is only available in the bookmark list")
		}
		href := strings.TrimPrefix(r.Action, detailActionPrefix)
		if err := validDetailHref(href); err != nil {
			return nil, err
		}
		v, err := a.page(ctx, r, enterDetailState(st, href))
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "search":
		if err := validTags(r.Values["q"]); err != nil {
			return nil, err
		}
		st.Tags, st.Start, st.Mode, st.ShowMarkdown = r.Values["q"], 0, "archive", false
		st.ListMode = ""
	case "view":
		if r.Values["view"] != "recent" && r.Values["view"] != "archive" {
			return nil, errors.New("invalid bookmark view")
		}
		st.Mode, st.Start, st.ShowMarkdown = r.Values["view"], 0, false
		st.ListMode = ""
	case "focus-filter":
		if !inListView(st) {
			return nil, errors.New("focus filter is only available in the bookmark list")
		}
		filter, ok := focusFilterValue(r.Values["focus"])
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.Focus, st.ShowMarkdown = filter, false
	case "clear-focus-filter":
		if !inListView(st) {
			return nil, errors.New("focus filter is only available in the bookmark list")
		}
		st.Focus, st.ShowMarkdown = "", false
	case "detail":
		if !inListView(st) {
			return nil, errors.New("detail is only available in the bookmark list")
		}
		href := r.Values["id"]
		if href == "" {
			href = r.Values["url"]
		}
		if href == "" {
			href = r.Values["href"]
		}
		if err := validDetailHref(href); err != nil {
			return nil, err
		}
		st = enterDetailState(st, href)
	case "markdown", "md":
		if st.Mode != "detail" {
			return nil, errors.New("bookmark detail is required")
		}
		href := st.Href
		if href == "" {
			href = st.URL
		}
		if err := validDetailHref(href); err != nil {
			return nil, errors.New("bookmark detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "more":
		if st.Start+pageSize > maxArchiveStart {
			return nil, errors.New("bookmark page limit reached; search or filter to narrow the list")
		}
		st.Start += pageSize
		st.ShowMarkdown = false
	case "create":
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", DraftID: randomID(), Focus: st.Focus, ListMode: listModeOf(st), Tags: st.Tags, Start: st.Start}
		} else {
			st.Mode = "create"
			st.ShowMarkdown = false
		}
	case "back":
		if st.Mode == "detail" || st.Mode == "create" || st.Mode == "review-create" {
			st = pageState{Mode: listModeOf(st), Tags: st.Tags, Start: st.Start, Focus: st.Focus}
		} else {
			st = pageState{Focus: st.Focus}
		}
	case "review-create":
		in := addArgs{URL: r.Values["url"], Title: r.Values["title"], Notes: r.Values["notes"], Tags: r.Values["tags"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.URL, st.Title, st.Notes, st.NewTags, st.Mode = in.URL, in.Title, in.Notes, in.Tags, "review-create"
		st.ShowMarkdown = false
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-create" || bounded.DraftID != st.DraftID || bounded.URL != st.URL ||
			bounded.Title != st.Title || bounded.Notes != st.Notes || bounded.NewTags != st.NewTags {
			return nil, errors.New("bookmark draft exceeds page state limit; use the pinboard_add action")
		}
		st = bounded
	case "confirm-create":
		if st.Mode != "review-create" || st.DraftID == "" || validDraftID(st.DraftID) != nil {
			return nil, errors.New("a reviewed bookmark draft is required")
		}
		requestID := uiCreatePrefix + st.DraftID
		if err := validRequestID(requestID); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(addArgs{URL: st.URL, Title: st.Title, Notes: st.Notes, Tags: st.NewTags})
		out, err := a.doAction(ctx, requestID, "pinboard_add", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	if c == nil || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(r, st), nil
	}
	if st.Mode == "detail" {
		return a.detailPage(ctx, r, st, c, t)
	}
	if st.Start < 0 || st.Start > maxArchiveStart {
		return nil, errors.New("bookmark start is out of range")
	}
	if st.Mode == "archive" {
		if err := validTags(st.Tags); err != nil {
			return nil, err
		}
	}
	if st.Mode != "" && st.Mode != "recent" && st.Mode != "archive" {
		return nil, errors.New("invalid bookmark view")
	}
	var items bookmarkList
	var err error
	if st.Mode == "archive" {
		items, err = c.all(ctx, st.Tags, st.Start)
	} else {
		items, err = c.recent(ctx, st.Tags)
	}
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	return a.listView(r, st, items, c.token), nil
}

func findBookmarkByHref(items bookmarkList, href string) (bookmark, bool) {
	for _, item := range items {
		if item.Href == href {
			return item, true
		}
	}
	for _, item := range items {
		if strings.TrimSpace(item.Href) == strings.TrimSpace(href) {
			return item, true
		}
	}
	return bookmark{}, false
}

func hasDetailSnapshot(st pageState) bool {
	return st.Title != "" || st.Notes != "" || st.NewTags != "" || st.SavedTime != "" || st.Shared != "" || st.ToRead != ""
}

func (a *app) detailPage(ctx context.Context, r *ext.UIRequest, st pageState, c *client, t *texts) (*wire.View, error) {
	href := st.Href
	if href == "" {
		href = st.URL
	}
	if err := validDetailHref(href); err != nil {
		return nil, err
	}
	if hasDetailSnapshot(st) {
		item := bookmark{
			Href: href, Description: st.Title, Extended: st.Notes, Tags: st.NewTags,
			Time: st.SavedTime, Shared: st.Shared, ToRead: st.ToRead,
		}
		return detailViewWithToken(r, st, item, c.token), nil
	}
	var item bookmark
	found := false
	var primaryErr error
	if st.ListMode == "archive" {
		batch, err := c.all(ctx, st.Tags, st.Start)
		a.record(c, err)
		if err != nil {
			primaryErr = err
		} else {
			item, found = findBookmarkByHref(batch, href)
		}
	} else {
		batch, err := c.recent(ctx, st.Tags)
		a.record(c, err)
		if err != nil {
			primaryErr = err
		} else {
			item, found = findBookmarkByHref(batch, href)
		}
	}
	if !found {
		var batch bookmarkList
		var err error
		if st.ListMode == "archive" {
			batch, err = c.recent(ctx, st.Tags)
		} else {
			batch, err = c.all(ctx, st.Tags, st.Start)
		}
		a.record(c, err)
		if err == nil {
			item, found = findBookmarkByHref(batch, href)
		} else if primaryErr == nil {
			primaryErr = err
		}
	}
	if !found {
		if primaryErr != nil {
			return nil, primaryErr
		}
		return nil, errors.New("Pinboard bookmark was not found in the loaded view")
	}
	return detailViewWithToken(r, st, item, c.token), nil
}

func (a *app) listView(r *ext.UIRequest, st pageState, items bookmarkList, token string) *wire.View {
	t := textsFor(r.Locale)
	original := st
	st, encoded := boundStateForView(st)
	section := wire.Section{Title: t.bookmarks}
	seen := map[string]struct{}{}
	loaded := 0
	matched := 0
	shown := 0
	truncated := false
	for i, item := range items {
		if item.Description == "" || item.Href == "" {
			continue
		}
		if _, dup := seen[item.Href]; dup {
			continue
		}
		seen[item.Href] = struct{}{}
		loaded++
		if !bookmarkMatchesPageFocusFilter(item, st.Focus) {
			continue
		}
		if shown >= maxViewRecords {
			truncated = true
			break
		}
		matched++
		row := wire.Component{
			Type:     wire.ComponentRow,
			Key:      fmt.Sprintf("bookmark-%d-%d", st.Start, i),
			Title:    clipText(redactedInline(item.Description, token), 1800),
			Subtitle: clipText(redactedInline(item.Tags+" · "+item.Time, token), 1800),
		}
		if validDetailHref(item.Href) == nil && !idContainsSecret(item.Href, token) && utf8.RuneCountInString(item.Href) <= 2000 {
			act := detailRowAction(r, item.Href)
			row.Action = &act
		}
		section.Items = append(section.Items, row)
		shown++
	}
	fullPage := st.Mode == "archive" && len(items) == pageSize && loaded > 0
	canMore := false
	if fullPage && st.Start+pageSize <= maxArchiveStart {
		nextState := original
		nextState.Start = original.Start + pageSize
		nextState.ShowMarkdown = false
		if boundedNext, _ := boundStateForView(nextState); boundedNext.Start == nextState.Start && boundedNext.Tags == original.Tags {
			canMore = true
		}
	}
	if shown == 0 {
		emptyTitle := t.noBookmarks
		if st.Focus != "" {
			emptyTitle = t.noFocusMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if st.Focus != "" && matched == 0 && canMore {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(t.noFocusMatchesMorePages, 1800)})
	}
	var footerParts []string
	if truncated {
		if shown > 0 {
			footerParts = append(footerParts, fmt.Sprintf(t.truncated, shown))
		} else {
			footerParts = append(footerParts, t.truncatedEmpty)
		}
	}
	if fullPage && st.Start+pageSize > maxArchiveStart {
		footerParts = append(footerParts, t.pageLimit)
	}
	if len(footerParts) > 0 {
		section.Footer = clipText(strings.Join(footerParts, "\n"), 1800)
	}
	if canMore {
		section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
	}
	view := st.Mode
	if view == "" {
		view = "recent"
	}
	sections := []wire.Section{section}
	if filterSection := focusFilterSection(r, t, st.Focus, matched); filterSection != nil {
		sections = append(sections, *filterSection)
	}
	if loaded >= maxViewRecords && st.Focus != "" {
		sections = append(sections, wire.Section{Items: []wire.Component{{
			Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.filteredTruncated, loaded), 1800), Style: wire.TextStyleSecondary,
		}}})
	}
	createState := pageState{Mode: "create", DraftID: randomID(), Focus: st.Focus, ListMode: listModeOf(st), Tags: st.Tags, Start: st.Start}
	createAction := &wire.Action{ID: "create"}
	if bounded, pushState := boundStateForView(createState); bounded.Mode == "create" {
		createAction.Push = &wire.Push{Title: t.create, State: pushState}
	}
	sections = append(sections, wire.Section{Title: t.bookmarks, Items: []wire.Component{
		{Type: wire.ComponentButton, Title: t.create, Action: createAction},
	}})
	return &wire.View{
		Title: t.bookmarks,
		State: encoded,
		Search: &wire.Search{
			Placeholder: t.tags,
			Value:       clipText(redactedInline(st.Tags, token), wire.StringMost),
			Action:      wire.Action{ID: "search"},
		},
		Filter: &wire.Filter{
			Name: "view", Title: t.bookmarks, Value: view, Action: wire.Action{ID: "view"},
			Choices: []wire.Choice{{Value: "recent", Title: t.recent}, {Value: "archive", Title: t.archive}},
		},
		Sections: sections,
	}
}

// focusFilterSection builds the bookmark list quick filter. On UI version 2
// and newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The
// all option uses the nonempty sentinel value "all"; clearing the filter uses
// the dedicated clear-focus-filter action id.
func focusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.focusAll},
		{"unread", t.focusUnread},
		{"annotated", t.focusAnnotated},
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

func detailRowAction(r *ext.UIRequest, href string) wire.Action {
	act := wire.Action{ID: "detail", Values: map[string]string{"id": href}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+href) <= maxActionIDRunes {
		act.ID = detailActionPrefix + href
	}
	return act
}

func (a *app) createView(r *ext.UIRequest, st pageState) *wire.View {
	t := textsFor(r.Locale)
	c, _, _ := a.snapshot()
	token := ""
	if c != nil {
		token = c.token
	}
	if st.Mode == "review-create" {
		in := addArgs{URL: st.URL, Title: st.Title, Notes: st.Notes, Tags: st.NewTags}
		if err := in.validate(); err != nil {
			return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: err.Error()}}}}}
		}
		bounded, encoded := boundStateForView(st)
		if bounded.Mode != "review-create" {
			return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: "bookmark draft exceeds page state limit; use the pinboard_add action"}}}}}
		}
		items := []wire.Component{
			{Type: wire.ComponentText, Text: clipText(redactedInline(st.Title, token), 1800)},
			{Type: wire.ComponentText, Text: clipText(redactedInline(st.URL, token), 1800)},
		}
		if notes := redactedMultiline(st.Notes, token); notes != "" {
			items = append(items, capComponents(textComponents(notes), max(1, wire.ItemsMost-len(items)-3))...)
		}
		items = append(items,
			wire.Component{Type: wire.ComponentText, Text: clipText(t.tags+": "+redactedInline(st.NewTags, token), wire.StringMost)},
			wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+redactedInline(st.Title, token), wire.StringMost)}},
			wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
		)
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.create, Items: items}}}
	}
	_, encoded := boundStateForView(st)
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "url", Label: t.url, Value: clipText(redactedInline(st.URL, token), wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "title", Label: t.title, Value: clipText(redactedInline(st.Title, token), wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "notes", Label: t.notes, Value: clipText(redactedMultiline(st.Notes, token), wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "tags", Label: t.tags, Value: clipText(redactedInline(st.NewTags, token), wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func detailView(r *ext.UIRequest, st pageState, item bookmark) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item bookmark, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	if st.Mode == "" {
		st.Mode = "detail"
	}
	if st.Href == "" {
		st.Href = item.Href
	}
	secretKey := idContainsSecret(item.Href, token) || idContainsSecret(st.Href, token)
	if secretKey {
		st = pageState{}
	}
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encoded := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encoded = boundStateForView(st)
		}
	}
	title := clipText(redactedInline(item.Description, token), 1800)
	var items []wire.Component
	if title != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: title})
	}
	toRead, private, tags, saved := briefMetaValues(item, token)
	if toRead == "" {
		toRead = t.markdownNone
	}
	if private == "" {
		private = t.markdownNone
	}
	if tags == "" {
		tags = t.markdownNone
	}
	if saved == "" {
		saved = t.markdownNone
	}
	meta := strings.Join([]string{
		fmt.Sprintf(t.markdownReadLater, toRead),
		fmt.Sprintf(t.markdownPrivate, private),
		fmt.Sprintf(t.markdownTags, tags),
		fmt.Sprintf(t.markdownSaved, saved),
	}, " · ")
	items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(meta, 1800)})
	if link := safeBookmarkDisplayLink(item.Href, token); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if hasContent && !secretKey {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	viewTitle := title
	if viewTitle == "" {
		viewTitle = clipText(redactedInline(item.Href, token), 1800)
	}
	if viewTitle == "" {
		viewTitle = t.bookmarks
	}
	v := &wire.View{Title: viewTitle, State: encoded, Sections: []wire.Section{{Title: t.bookmarks, Items: items}}}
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
	if notes := redactedMultiline(item.Extended, token); strings.TrimSpace(notes) != "" && used < wire.ItemsMost {
		budget := wire.ItemsMost - used
		if comps := capComponents(textComponents(clipText(notes, 60000)), budget); len(comps) > 0 {
			v.Sections = append(v.Sections, wire.Section{Title: t.notes, Items: comps})
		}
	}
	return v
}

// markdownComponent draws the Markdown bookmark brief with ComponentCode on
// UI version 4 and newer, and as code-styled text on older apps.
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

// hasMarkdownBriefContent checks whether the bookmark has visible title,
// notes or URL text without building or redacting the full brief.
func hasMarkdownBriefContent(item bookmark) bool {
	return hasVisibleBriefText(item.Description) || hasVisibleBriefText(item.Extended) || hasVisibleBriefText(item.Href)
}

func briefMetaValues(item bookmark, token string) (toRead, private, tags, saved string) {
	toRead = strings.TrimSpace(cleanInlineText(item.ToRead))
	if toRead != "" {
		toRead = clipRunesBytes(redactedInline(toRead, token), 32, 64)
	}
	if item.Shared != "" {
		private = yesNo(item.Shared == "no")
	}
	tags = strings.TrimSpace(cleanInlineText(item.Tags))
	if tags != "" {
		tags = clipRunesBytes(redactedInline(tags, token), maxMarkdownMetaRunes, maxMarkdownMetaBytes)
	}
	saved = strings.TrimSpace(cleanInlineText(item.Time))
	if saved != "" {
		saved = clipRunesBytes(redactedInline(saved, token), maxMarkdownMetaRunes, maxMarkdownMetaBytes)
	}
	return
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

// briefLineWriter adds whole lines while the text stays within the brief's
// character and byte limits. It writes a leading newline only after the first
// shown line, so the last line never wastes a byte on a separator.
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

// buildMarkdownBrief renders a copyable Markdown brief for one bookmark. The
// title, safe URL, read-later and private status, tags, saved time and
// extended notes are normalized and redacted once on their own; whole lines
// are included only while the text stays within maxMarkdownRunes characters
// and maxMarkdownBytes bytes.
func buildMarkdownBrief(item bookmark, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	title := redactedInline(item.Description, token)
	notes := redactedMultiline(item.Extended, token)
	var w briefLineWriter
	headerTitle, titleClipped := clipMarkdownTitle(title)
	if headerTitle == "" {
		headerTitle = t.markdownUntitled
	}
	header := fmt.Sprintf(t.markdownHeader, headerTitle)
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	if link := safeBookmarkDisplayLink(item.Href, token); link != "" {
		w.add(fmt.Sprintf(t.markdownURL, link))
	}
	toRead, private, tags, saved := briefMetaValues(item, token)
	if toRead == "" {
		toRead = t.markdownNone
	}
	if private == "" {
		private = t.markdownNone
	}
	if tags == "" {
		tags = t.markdownNone
	}
	if saved == "" {
		saved = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownReadLater, toRead))
	w.add(fmt.Sprintf(t.markdownPrivate, private))
	w.add(fmt.Sprintf(t.markdownTags, tags))
	w.add(fmt.Sprintf(t.markdownSaved, saved))
	if strings.TrimSpace(notes) != "" {
		w.add("")
		w.add(t.markdownNotes)
		w.add("")
		w.addLines(notes)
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

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 240 {
				out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
				return out
			}
		}
	}
	if len(out) == 0 {
		out = append(out, wire.Component{Type: wire.ComponentText, Text: " ", Style: wire.TextStyleSecondary})
	}
	return out
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
