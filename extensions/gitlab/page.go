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
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxViewMergeRequests keeps the accumulated list within the SDK's component limit.
	maxViewMergeRequests = 250
	// maxViewListPages bounds sequential page fetches per render even when remote pages are sparse or filtered.
	maxViewListPages = 20
	// maxUIDraftIDBytes leaves room for the longest UI action prefix ("ui-unapprove:") within maxRequestIDBytes.
	maxUIDraftIDBytes = maxRequestIDBytes - len("ui-unapprove:")

	// focusFilterActionPrefix, detailActionPrefix and moreActionPrefix carry
	// values in action ids for apps before UI version 4, which drop Action.Values.
	focusFilterActionPrefix  = "focus-filter:"
	detailActionPrefix       = "detail:"
	moreActionPrefix         = "more:"
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	maxActionIDRunes       = 128
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown brief to the
	// view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownMetaRunes  = 200
	maxMarkdownMetaBytes  = 400
)

type pageState struct {
	Scope        string `json:"s,omitempty"`
	Query        string `json:"q,omitempty"`
	Page         int    `json:"p,omitempty"`
	Project      string `json:"r,omitempty"`
	IID          int64  `json:"i,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Body         string `json:"b,omitempty"`
	FocusFilter  string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func validUIDraftID(draftID string) error {
	if len(draftID) == 0 || len(draftID) > maxUIDraftIDBytes || strings.TrimSpace(draftID) != draftID {
		return errors.New("invalid draft ID")
	}
	return validRequestID("ui-unapprove:" + draftID)
}

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail", "comment", "review-comment":
		return true
	default:
		return false
	}
}

func validFocusFilterState(value string) bool {
	return value == "" || value == "ready" || value == "discussed"
}

func focusFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "ready", "discussed":
		return raw, true
	default:
		return "", false
	}
}

func focusFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "ready", "discussed":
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

// stateForMode keeps only the fields a mode uses so stale fields from another
// screen never bloat or leak into the view state.
func stateForMode(st pageState) pageState {
	switch st.Mode {
	case "":
		return pageState{Scope: st.Scope, Query: st.Query, Page: st.Page, FocusFilter: st.FocusFilter}
	case "list":
		return pageState{Mode: "list", Scope: st.Scope, Query: st.Query, Page: st.Page, FocusFilter: st.FocusFilter}
	case "detail":
		return pageState{Mode: "detail", Scope: st.Scope, Query: st.Query, Page: st.Page, Project: st.Project, IID: st.IID, DraftID: st.DraftID, FocusFilter: st.FocusFilter, ShowMarkdown: st.ShowMarkdown}
	case "comment":
		return pageState{Mode: "comment", Scope: st.Scope, Query: st.Query, Page: st.Page, Project: st.Project, IID: st.IID, DraftID: st.DraftID, Body: st.Body, FocusFilter: st.FocusFilter}
	case "review-comment":
		return pageState{Mode: "review-comment", Scope: st.Scope, Query: st.Query, Page: st.Page, Project: st.Project, IID: st.IID, DraftID: st.DraftID, Body: st.Body, FocusFilter: st.FocusFilter}
	default:
		return pageState{}
	}
}

// stateSafeForMode reports whether a state carries the fields its mode
// requires, so a degraded state never renders a detail view without its
// merge request or a draft view without its pending payload.
func stateSafeForMode(st pageState) bool {
	if !validMode(st.Mode) || st.Page < 0 || st.Page > maxViewListPages || st.IID < 0 {
		return false
	}
	if st.Scope != "" && st.Scope != "assigned_to_me" && st.Scope != "reviews_for_me" {
		return false
	}
	if validSearch(st.Query) != nil {
		return false
	}
	if !validFocusFilterState(st.FocusFilter) {
		return false
	}
	if st.Project != "" && validProjectID(st.Project) != nil {
		return false
	}
	if st.DraftID != "" && validUIDraftID(st.DraftID) != nil {
		return false
	}
	switch st.Mode {
	case "", "list":
		return !st.ShowMarkdown && st.Body == ""
	case "detail":
		return validProjectID(st.Project) == nil && st.IID > 0 && st.Body == ""
	case "comment":
		return validProjectID(st.Project) == nil && st.IID > 0 && len([]rune(st.Body)) <= 10000 && utf8.ValidString(st.Body) && !st.ShowMarkdown
	case "review-comment":
		return validProjectID(st.Project) == nil && st.IID > 0 && validComment(st.Body) == nil && !st.ShowMarkdown
	default:
		return false
	}
}

func encodePageState(st pageState) (string, error) {
	encoded := ext.EncodeState(stateForMode(st))
	if len(encoded) > wire.StateMost {
		return "", errors.New("page state exceeds limit")
	}
	return encoded, nil
}

// boundStateForView degrades a page state through a safe chain until it fits
// wire.StateMost. Only optional navigation and presentation fields are
// dropped; core draft payloads (Project, IID, Body and DraftID) are never
// stripped from comment or review-comment states, and an over-limit state
// falls back directly to the safe root page state.
func boundStateForView(st pageState) (pageState, string) {
	try := func(c pageState) (pageState, string, bool) {
		c = stateForMode(c)
		if !stateSafeForMode(c) {
			return pageState{}, "", false
		}
		raw := ext.EncodeState(c)
		if len(raw) <= wire.StateMost {
			return c, raw, true
		}
		return pageState{}, "", false
	}
	if c, raw, ok := try(st); ok {
		return c, raw
	}
	c := st
	c.Query = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.FocusFilter = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.Scope = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.ShowMarkdown = false
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.Page = 0
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	fallback := pageState{}
	return fallback, ext.EncodeState(fallback)
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
}

// encodePushState encodes a pushed page state within wire.StateMost, dropping
// optional fields before the core identity. It returns false when no state
// with the required identity fits so the caller can omit the push.
func encodePushState(st pageState) (string, bool) {
	bound, raw := boundStateForView(st)
	if !stateSafeForMode(bound) {
		return "", false
	}
	if st.Mode != "" && bound.Mode != st.Mode {
		return "", false
	}
	switch st.Mode {
	case "detail":
		if bound.Project != st.Project || bound.IID != st.IID || bound.DraftID != st.DraftID {
			return "", false
		}
	case "comment", "review-comment":
		if bound.Project != st.Project || bound.IID != st.IID || bound.DraftID != st.DraftID || bound.Body != st.Body {
			return "", false
		}
	}
	return raw, true
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("missing UI request")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if strings.TrimSpace(r.State) != "" {
		raw := []byte(r.State)
		if checkStrictJSONObject(raw, wire.StateMost, true, true) != nil {
			return pageState{}, errors.New("invalid page state")
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&st); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
		if _, err := dec.Token(); err != io.EOF {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) || st.Page < 0 || st.Page > maxViewListPages || st.IID < 0 || len([]rune(st.Body)) > 10000 || !utf8.ValidString(st.Body) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Scope != "" && st.Scope != "assigned_to_me" && st.Scope != "reviews_for_me" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Project != "" && validProjectID(st.Project) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if validSearch(st.Query) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validUIDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if !validFocusFilterState(st.FocusFilter) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return pageState{}, errors.New("invalid page state")
	}
	if !stateSafeForMode(st) {
		return pageState{}, errors.New("invalid page state")
	}
	if _, err := encodePageState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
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

func detailRowAction(r *ext.UIRequest, project string, iid int64) wire.Action {
	iidText := itoa(iid)
	act := wire.Action{ID: "detail", Values: map[string]string{"iid": iidText, "project": url.QueryEscape(project)}}
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		id := detailActionPrefix + project + ":" + iidText
		if utf8.RuneCountInString(id) <= maxActionIDRunes {
			act.ID = id
		}
	}
	return act
}

func moreActionFor(r *ext.UIRequest, nextPage int) wire.Action {
	pageText := strconv.Itoa(nextPage)
	act := wire.Action{ID: "more", Values: map[string]string{"page": pageText}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+pageText) <= maxActionIDRunes {
		act.ID = moreActionPrefix + pageText
	}
	return act
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if r == nil {
		return nil, errors.New("invalid page request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	c, _, _ := a.deps()
	token := clientToken(c)
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("focus filter is only available in the merge request list")
		}
		filter, ok := focusFilterActionValue(strings.TrimPrefix(r.Action, focusFilterActionPrefix))
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.Mode, st.FocusFilter, st.ShowMarkdown = "list", filter, false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("detail is only available in the merge request list")
		}
		project, iidText, ok := strings.Cut(strings.TrimPrefix(r.Action, detailActionPrefix), ":")
		if !ok {
			return nil, errors.New("invalid merge request detail")
		}
		unescaped, err := url.QueryUnescape(project)
		if err != nil || validProjectID(unescaped) != nil {
			return nil, errors.New("invalid project ID")
		}
		iid, err := strconv.ParseInt(iidText, 10, 64)
		if err != nil || iid <= 0 {
			return nil, errors.New("invalid merge request IID")
		}
		st.Project, st.IID, st.Mode, st.DraftID, st.Body, st.ShowMarkdown = unescaped, iid, "detail", "", "", false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("cannot paginate outside the merge request list")
		}
		parsed, err := strconv.Atoi(strings.TrimPrefix(r.Action, moreActionPrefix))
		if err != nil || parsed <= st.Page || parsed > maxViewListPages {
			return nil, errors.New("invalid pagination page")
		}
		st.Page = parsed
		st.Mode, st.Project, st.IID, st.DraftID, st.Body = "list", "", 0, "", ""
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "search":
		q := clipText(r.Values["q"], 200)
		if err := validSearch(q); err != nil {
			return nil, err
		}
		st.Query, st.Page, st.Mode, st.Project, st.IID, st.DraftID, st.Body = q, 0, "list", "", 0, "", ""
	case "scope":
		if r.Values["view"] != "assigned_to_me" && r.Values["view"] != "reviews_for_me" {
			return nil, errors.New("invalid review scope")
		}
		st.Scope, st.Page, st.Mode, st.Project, st.IID, st.DraftID, st.Body = r.Values["view"], 0, "list", "", 0, "", ""
	case "focus-filter":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("focus filter is only available in the merge request list")
		}
		filter, ok := focusFilterValue(r.Values["focus"])
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.Mode, st.FocusFilter, st.ShowMarkdown = "list", filter, false
	case "clear-focus-filter":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("focus filter is only available in the merge request list")
		}
		st.Mode, st.FocusFilter, st.ShowMarkdown = "list", "", false
	case "more":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("cannot paginate outside the merge request list")
		}
		if rawPage := strings.TrimSpace(r.Values["page"]); rawPage != "" {
			parsed, err := strconv.Atoi(rawPage)
			if err != nil || parsed <= st.Page || parsed > maxViewListPages {
				return nil, errors.New("invalid pagination page")
			}
			st.Page = parsed
		} else if st.Page < 1 {
			st.Page = 1
		} else if st.Page < maxViewListPages {
			st.Page++
		}
		st.Mode, st.Project, st.IID, st.DraftID, st.Body = "list", "", 0, "", ""
	case "detail":
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("detail is only available in the merge request list")
		}
		project, err := url.QueryUnescape(r.Values["project"])
		if err != nil || validProjectID(project) != nil {
			return nil, errors.New("invalid project ID")
		}
		iid, err := strconv.ParseInt(r.Values["iid"], 10, 64)
		if err != nil || iid <= 0 {
			return nil, errors.New("invalid merge request IID")
		}
		st.Project, st.IID, st.Mode, st.DraftID, st.Body, st.ShowMarkdown = project, iid, "detail", "", "", false
	case "back":
		st.Mode, st.IID, st.Project, st.DraftID, st.Body, st.ShowMarkdown = "list", 0, "", "", "", false
	case "markdown", "md":
		if st.Mode != "detail" || st.IID <= 0 || validProjectID(st.Project) != nil {
			return nil, errors.New("merge request detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "comment":
		if st.IID <= 0 || validProjectID(st.Project) != nil {
			return nil, errors.New("project and merge request IID are required")
		}
		st.Mode, st.DraftID, st.Body, st.ShowMarkdown = "comment", randomID(), "", false
	case "review-comment":
		if st.IID <= 0 || validProjectID(st.Project) != nil {
			return nil, errors.New("project and merge request IID are required")
		}
		st.Body = r.Values["body"]
		if err := validateCommentForToken(st.Body, token); err != nil {
			return nil, err
		}
		st.Mode = "review-comment"
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-comment" || bounded.Project != st.Project || bounded.IID != st.IID || bounded.DraftID != st.DraftID || bounded.Body != st.Body {
			return nil, errors.New("comment draft exceeds page state limit")
		}
		st = bounded
	case "edit-comment":
		st.Mode = "comment"
	case "approve", "unapprove":
		if st.IID <= 0 || validProjectID(st.Project) != nil || validUIDraftID(st.DraftID) != nil {
			return nil, errors.New("project, merge request IID and draft are required")
		}
		bounded, _ := boundStateForView(st)
		if bounded.Project != st.Project || bounded.IID != st.IID || bounded.DraftID != st.DraftID {
			return nil, errors.New("review state exceeds page state limit")
		}
		st = bounded
		raw, _ := json.Marshal(reviewArgs{Project: st.Project, IID: st.IID})
		text, err := a.executeAction(ctx, "ui-"+r.Action+":"+st.DraftID, "gitlab_"+r.Action, raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: text, Pop: true}, nil
	case "confirm-comment":
		if st.IID <= 0 || validProjectID(st.Project) != nil || validUIDraftID(st.DraftID) != nil {
			return nil, errors.New("project, merge request IID and draft are required")
		}
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-comment" || bounded.Project != st.Project || bounded.IID != st.IID || bounded.DraftID != st.DraftID || bounded.Body != st.Body {
			return nil, errors.New("comment draft exceeds page state limit")
		}
		st = bounded
		if err := validateCommentForToken(st.Body, token); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(commentArgs{Project: st.Project, IID: st.IID, Body: st.Body})
		text, err := a.executeAction(ctx, "ui-comment:"+st.DraftID, "gitlab_comment", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: text, Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t := textsFor(r.Locale)
	c, _, _ := a.deps()
	if c.base == "" || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := clientToken(c)
	switch st.Mode {
	case "detail", "comment", "review-comment":
		if st.IID <= 0 || validProjectID(st.Project) != nil {
			return nil, errors.New("project and merge request IID are required")
		}
		if st.Mode == "comment" {
			bounded, raw := boundStateForView(st)
			if bounded.Mode != "comment" || bounded.Project != st.Project || bounded.IID != st.IID || bounded.DraftID != st.DraftID || bounded.Body != st.Body {
				return nil, errors.New("comment draft exceeds page state limit")
			}
			return commentViewWithToken(r, bounded, raw), nil
		}
		if st.Mode == "review-comment" {
			bounded, raw := boundStateForView(st)
			if bounded.Mode != "review-comment" || bounded.Project != st.Project || bounded.IID != st.IID || bounded.DraftID != st.DraftID || bounded.Body != st.Body {
				return nil, errors.New("comment draft exceeds page state limit")
			}
			if err := validateCommentForToken(bounded.Body, token); err != nil {
				return nil, err
			}
			return reviewCommentViewWithToken(r, bounded, raw, token), nil
		}
		item, notes, next, err := a.readDetail(ctx, st.Project, st.IID)
		if err != nil {
			return nil, err
		}
		st.DraftID = randomID()
		st.Body = ""
		return detailViewWithToken(r, st, item, notes, token, next), nil
	}
	if st.Scope == "" {
		st.Scope = "assigned_to_me"
	}
	if st.Scope != "assigned_to_me" && st.Scope != "reviews_for_me" {
		return nil, errors.New("invalid review scope")
	}
	if err := validSearch(st.Query); err != nil {
		return nil, err
	}
	if st.Page < 1 {
		st.Page = 1
	}
	if st.Page > maxViewListPages {
		return nil, errors.New("invalid page state")
	}
	st.Mode, st.Project, st.IID, st.DraftID, st.Body = "list", "", 0, "", ""
	items, more, truncated, err := a.collectMergeRequestsPage(ctx, c, st.Scope, st.Query, st.Page)
	a.recordFor(c, err)
	if err != nil {
		return nil, err
	}
	st, encodedState := boundStateForView(st)
	section := wire.Section{}
	seenKeys := make(map[string]bool, len(items))
	matched := 0
	for _, item := range items {
		if !focusMRMatchesPageFilter(item, st.FocusFilter) {
			continue
		}
		matched++
		key := mrRowKeyFor(item, token)
		if seenKeys[key] {
			continue
		}
		seenKeys[key] = true
		rowTitle := clipText(redactedInline(item.Title, token), 1800)
		rowSubtitle := clipText(redactedInline(item.Author.Name+" · "+item.References.Full+" · "+item.SourceBranch, token), 1800)
		act := detailRowAction(r, itoa(item.ProjectID), item.IID)
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: key, Title: fmt.Sprintf("!%d %s", item.IID, rowTitle), Subtitle: rowSubtitle, Action: &act})
	}
	section.Title = fmt.Sprintf(t.results, len(section.Items))
	if len(section.Items) == 0 {
		emptyTitle := t.noMRs
		if st.FocusFilter != "" {
			emptyTitle = t.noFocusMatches
			if more || truncated {
				emptyTitle = t.noFocusMatchesMore
			}
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if more {
		act := moreActionFor(r, st.Page+1)
		section.More = &wire.More{Title: t.more, Action: act}
	}
	sections := []wire.Section{section}
	if truncated {
		notice := fmt.Sprintf(t.listCapped, len(items))
		if st.FocusFilter != "" {
			notice = fmt.Sprintf(t.filteredTruncated, len(items))
		}
		sections = append(sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentText, Text: clipText(notice, 1800), Style: wire.TextStyleSecondary}}})
	}
	sections = append(sections, *focusFilterSection(r, t, st.FocusFilter, matched))
	v := &wire.View{Title: t.reviews, State: encodedState, Search: &wire.Search{Placeholder: t.search, Value: st.Query, Action: wire.Action{ID: "search"}}, Filter: &wire.Filter{
		Name: "view", Title: t.open, Value: st.Scope, Action: wire.Action{ID: "scope"},
		Choices: []wire.Choice{{Value: "assigned_to_me", Title: t.assigned}, {Value: "reviews_for_me", Title: t.review}},
	}, Sections: sections}
	return v, nil
}

// focusFilterSection builds the merge request list quick filter. On UI version
// 2 and newer it uses one segmented control when every choice title fits the
// 12-character limit (the all option uses the non-empty "all" sentinel); older
// apps and longer titles get buttons instead. Clearing the filter uses the
// dedicated clear-focus-filter action id.
func focusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.allFocus},
		{"ready", t.readyFocus},
		{"discussed", t.discussedFocus},
	}
	activeLabel := t.allFocus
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

func mrRowKey(item mergeRequest) string {
	if item.ID > 0 {
		return "mr-" + itoa(item.ID)
	}
	return fmt.Sprintf("mr-%d-%d", item.ProjectID, item.IID)
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 && utf8.RuneCountInString(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "k-" + hex.EncodeToString(sum[:16])
}

// mrRowKeyFor keeps ordinary IDs stable in component keys while hashing any ID
// that would otherwise echo a known secret into the view JSON.
func mrRowKeyFor(item mergeRequest, token string) string {
	base := mrRowKey(item)
	if len(base) <= 128 && utf8.RuneCountInString(base) <= 128 && !idContainsSecret(base, token) {
		return base
	}
	return boundedKey("mr-", keyIDFor(base, token))
}

// collectMergeRequests reads pages 1 through page so that Load more extends the list instead of replacing it,
// and reports whether GitLab has more merge requests that the cap still leaves room to show.
func (a *app) collectMergeRequests(ctx context.Context, scope, query string, page int) ([]mergeRequest, bool, error) {
	c, _, _ := a.deps()
	items, more, _, err := a.collectMergeRequestsPage(ctx, c, scope, query, page)
	return items, more, err
}

// collectMergeRequestsPage reads pages 1 through page, deduplicates valid merge
// requests, and reports whether another page can be loaded (more) or whether
// the loaded view cap was reached while GitLab still has more (truncated).
func (a *app) collectMergeRequestsPage(ctx context.Context, c *client, scope, query string, page int) ([]mergeRequest, bool, bool, error) {
	if page > maxViewListPages {
		page = maxViewListPages
	}
	var out []mergeRequest
	seen := map[string]bool{}
	more := false
	truncated := false
	pagesRead := 0
	serverNext := false
	skippedByCap := false
	for p := 1; p <= page && len(out) < maxViewMergeRequests; p++ {
		batch, err := c.mergeRequests(ctx, scope, query, p)
		if err != nil {
			return nil, false, false, err
		}
		pagesRead = p
		for _, item := range batch.Items {
			if item.ProjectID <= 0 || item.IID <= 0 {
				continue
			}
			key := mrRowKey(item)
			if seen[key] {
				continue
			}
			if len(out) >= maxViewMergeRequests {
				skippedByCap = true
				break
			}
			seen[key] = true
			out = append(out, item)
		}
		_, _, ok := parseNextPage(batch.Next, p)
		serverNext = len(batch.Items) > 0 && ok
		if len(out) >= maxViewMergeRequests {
			if serverNext || skippedByCap {
				truncated = true
			}
			more = false
			break
		}
		more = serverNext
		if !serverNext {
			break
		}
	}
	if len(out) >= maxViewMergeRequests && serverNext {
		truncated = true
		more = false
	}
	if pagesRead >= maxViewListPages && serverNext && len(out) >= maxViewMergeRequests {
		truncated = true
		more = false
	}
	return out, more && len(out) < maxViewMergeRequests && pagesRead < maxViewListPages, truncated, nil
}

func hasVisibleBriefText(s string) bool {
	if s == "" {
		return false
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	for _, r := range s {
		if !secretMatchSkip(r) {
			return true
		}
	}
	return false
}

// hasMarkdownBriefContent checks whether the merge request has a visible
// title, description or non-system comment without building the full brief.
func hasMarkdownBriefContent(item mergeRequest, notesArg ...[]note) bool {
	if hasVisibleBriefText(item.Title) || hasVisibleBriefText(item.Description) {
		return true
	}
	var notes []note
	if len(notesArg) > 0 {
		notes = notesArg[0]
	}
	for _, noteItem := range notes {
		if noteItem.System {
			continue
		}
		if hasVisibleBriefText(noteItem.Body) {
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

type markdownBrief struct {
	Text         string
	Shown        int
	Total        int
	Truncated    bool
	TitleClipped bool
	HasContent   bool
}

func markdownUserLabel(u user, token string) string {
	name := redactedInline(u.Name, token)
	uname := redactedInline(u.Username, token)
	if name == "" {
		name = uname
	}
	if name == "" {
		return ""
	}
	if uname != "" && name != uname {
		return name + " (@" + uname + ")"
	}
	if uname != "" {
		return "@" + uname
	}
	return name
}

func markdownReviewersLabel(reviewers []user, token string) string {
	labels := make([]string, 0, min(len(reviewers), 100))
	for _, reviewer := range limitUsers(reviewers, 100) {
		if label := markdownUserLabel(reviewer, token); label != "" {
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 {
		return ""
	}
	return strings.Join(labels, ", ")
}

// buildMarkdownBrief renders a copyable Markdown brief for one merge request.
// The reference and title header, localized status, draft marker, branches,
// author, reviewers, updated time, redacted description and non-system comment
// summaries are normalized and redacted first; whole lines are included only
// while the text stays within maxMarkdownRunes characters and maxMarkdownBytes
// bytes.
func buildMarkdownBrief(item mergeRequest, args ...any) markdownBrief {
	var notes []note
	var t *texts
	token := ""
	for _, arg := range args {
		switch v := arg.(type) {
		case []note:
			notes = v
		case *texts:
			t = v
		case string:
			token = v
		}
	}
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item, notes) {
		return markdownBrief{}
	}
	ref := clipRunesBytes(redactedInline(item.References.Full, token), 128, 256)
	if ref == "" {
		ref = fmt.Sprintf("!%d", item.IID)
	}
	title := redactedInline(item.Title, token)
	description := redactedMultiline(item.Description, token)
	var w briefLineWriter
	headerTitle, titleClipped := clipMarkdownTitle(title)
	header := fmt.Sprintf(t.markdownHeaderUntitled, ref)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, ref, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	state := redactedInline(item.State, token)
	if state == "" {
		state = t.markdownUnknown
	}
	w.add(fmt.Sprintf(t.markdownStatus, clipRunesBytes(state, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	draft := t.markdownNo
	if mrIsDraft(item) {
		draft = t.markdownYes
	}
	w.add(fmt.Sprintf(t.markdownDraft, draft))
	source := redactedInline(item.SourceBranch, token)
	if source == "" {
		source = t.markdownNone
	}
	target := redactedInline(item.TargetBranch, token)
	if target == "" {
		target = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownBranches, clipRunesBytes(source, maxMarkdownMetaRunes, maxMarkdownMetaBytes), clipRunesBytes(target, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	author := markdownUserLabel(item.Author, token)
	if author == "" {
		author = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownAuthor, clipRunesBytes(author, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	reviewers := markdownReviewersLabel(item.Reviewers, token)
	if reviewers == "" {
		reviewers = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownReviewers, clipRunesBytes(reviewers, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	updated := t.markdownNone
	if parsed, ok := focusMRUpdatedAt(item); ok {
		updated = parsed.Format(time.RFC3339)
	} else if raw := redactedInline(item.UpdatedAt, token); raw != "" {
		updated = clipRunesBytes(raw, maxMarkdownMetaRunes, maxMarkdownMetaBytes)
	}
	w.add(fmt.Sprintf(t.markdownUpdated, updated))
	if description != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(description)
	}
	visible := make([]note, 0, len(notes))
	for _, noteItem := range notes {
		if noteItem.System || !hasVisibleBriefText(noteItem.Body) {
			continue
		}
		visible = append(visible, noteItem)
	}
	if len(visible) > 0 {
		w.add("")
		w.add(t.markdownComments)
		w.add("")
		for _, noteItem := range visible {
			text := redactedMultiline(noteItem.Body, token)
			label := markdownUserLabel(noteItem.Author, token)
			created := redactedInline(noteItem.CreatedAt, token)
			if created != "" {
				if label != "" {
					label = label + " (" + created + ")"
				} else {
					label = created
				}
			}
			lines := strings.Split(text, "\n")
			first := "- " + lines[0]
			if label != "" {
				first = "- " + clipRunesBytes(label, maxMarkdownMetaRunes, maxMarkdownMetaBytes) + ": " + lines[0]
			}
			w.add(first)
			for _, extra := range lines[1:] {
				w.add("  " + extra)
			}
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

// markdownComponent draws the Markdown merge request brief with ComponentCode
// on UI version 4 and newer, and as code-styled text on older apps.
func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

// maxViewItems keeps the merge request detail view within the hub's component limit, whatever the discussion holds.
const maxViewItems = maxViewMergeRequests

// maxDescriptionItems leaves the reviewers and the discussion room in the 250 components a merge request view keeps.
const maxDescriptionItems = 100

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

func detailView(r *ext.UIRequest, st pageState, item mergeRequest, notes []note, next ...string) *wire.View {
	return detailViewWithToken(r, st, item, notes, "", next...)
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item mergeRequest, notes []note, token string, next ...string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	secretID := idContainsSecret(fmt.Sprintf("!%d", item.IID), token) ||
		idContainsSecret(item.References.Full, token) ||
		idContainsSecret(st.Project, token) ||
		idContainsSecret(itoa(st.IID), token) ||
		idContainsSecret(itoa(item.ID), token)
	if secretID {
		st = pageState{}
	}
	hasContent := hasMarkdownBriefContent(item, notes)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encodedState := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, notes, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encodedState = boundStateForView(st)
		}
	}
	title := redactedInline(item.Title, token)
	if title == "" {
		title = fmt.Sprintf("MR !%d", item.IID)
	}
	shortTitle := clipText(title, 1800)
	metaLine := redactedInline(item.Author.Name+" · "+item.SourceBranch+" → "+item.TargetBranch, token)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: shortTitle},
		{Type: wire.ComponentText, Text: t.author + ": " + clipText(metaLine, 1800)},
	}
	if link := safeRedactedHTTPSLink(item.WebURL, token); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.openMR, URL: link})
	}
	if hasContent && !secretID {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	if !secretID {
		commentState := pageState{Scope: st.Scope, Query: st.Query, Page: st.Page, Project: st.Project, IID: st.IID, Mode: "comment", DraftID: randomID(), FocusFilter: st.FocusFilter}
		commentAction := &wire.Action{ID: "comment"}
		if raw, ok := encodePushState(commentState); ok {
			commentAction.Push = &wire.Push{Title: t.comment, State: raw}
		}
		items = append(items,
			wire.Component{Type: wire.ComponentButton, Title: t.approve, Action: &wire.Action{ID: "approve", Confirm: t.approve + "\n" + shortTitle}},
			wire.Component{Type: wire.ComponentButton, Title: t.unapprove, Action: &wire.Action{ID: "unapprove", Confirm: t.unapprove + "\n" + shortTitle}},
			wire.Component{Type: wire.ComponentButton, Title: t.comment, Action: commentAction},
		)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	v := &wire.View{Title: fmt.Sprintf("MR !%d", item.IID), State: encodedState, Sections: []wire.Section{{Title: t.reviews, Items: items}}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		if md.TitleClipped {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(t.markdownTitleTruncated, 1800)})
		}
		if used+len(mdItems) <= maxViewItems-1 {
			v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
			used += len(mdItems)
		}
	}
	if desc := redactedMultiline(item.Description, token); desc != "" {
		budget := min(maxDescriptionItems, max(0, maxViewItems-used-1))
		if budget > 0 {
			comps := capComponents(textComponents(clipText(desc, 60000)), budget)
			v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: comps})
			used += len(comps)
		}
	}
	if len(item.Reviewers) > 0 {
		remaining := maxViewItems - used - 1
		limit := min(100, max(0, remaining))
		if limit > 0 {
			section := wire.Section{Title: t.reviewers}
			for _, reviewer := range limitUsers(item.Reviewers, limit) {
				name := redactedInline(reviewer.Name, token)
				uname := redactedInline(reviewer.Username, token)
				if name == "" {
					name = uname
				}
				if name == "" {
					continue
				}
				sub := ""
				if uname != "" {
					sub = "@" + clipText(uname, 1800)
				}
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Title: clipText(name, 1800), Subtitle: sub})
			}
			if len(section.Items) > 0 {
				v.Sections = append(v.Sections, section)
				used += len(section.Items)
			}
		}
	}
	hasNext := len(next) > 0 && sanitizeSingleLine(next[0]) != ""
	budget := maxViewItems - viewItemCount(v)
	if hasNext && budget > 0 {
		budget--
	}
	section := wire.Section{Title: t.comments}
	for _, noteItem := range notes {
		if noteItem.System || budget < 2 {
			continue
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(authorLabelWithToken(noteItem.Author, token), 1800), Style: wire.TextStyleSecondary})
		budget--
		content := textComponents(clipText(redactedMultiline(noteItem.Body, token), 12000))
		if len(content) > budget {
			content = content[:budget]
			content[len(content)-1].Text = clipText(content[len(content)-1].Text, 1700) + " […]"
		}
		section.Items = append(section.Items, content...)
		budget -= len(content)
	}
	if len(section.Items) == 0 && budget > 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	if hasNext {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText,
			Text: "Discussion is incomplete; next notes page: " + clipText(sanitizeSingleLine(next[0]), 100), Style: wire.TextStyleSecondary})
	}
	if len(section.Items) > 0 {
		v.Sections = append(v.Sections, section)
	}
	return v
}

func authorLabel(user user) string {
	return authorLabelWithToken(user, "")
}

func authorLabelWithToken(u user, token string) string {
	name := redactedInline(u.Name, token)
	uname := redactedInline(u.Username, token)
	if name == "" {
		name = uname
	}
	if name == "" {
		name = "GitLab user"
	}
	if uname != "" {
		name += " (@" + uname + ")"
	}
	return name
}

// safeRedactedHTTPSLink returns a link only when redaction leaves the untrusted
// URL byte-for-byte unchanged and it carries no redaction marker.
func safeRedactedHTTPSLink(raw, token string) string {
	if raw == "" || redactedInline(raw, token) != raw || hasRedactionMarker(raw) {
		return ""
	}
	return safeHTTPSLink(raw)
}

// safeRedactedToolLink returns a tool link only when redaction leaves the
// untrusted URL unchanged and it carries no redaction marker.
func safeRedactedToolLink(raw, token string) string {
	if raw == "" || redactedInline(raw, token) != raw || hasRedactionMarker(raw) {
		return ""
	}
	return safeToolLink(raw)
}

func safeHTTPSLink(raw string) string {
	if raw == "" || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil {
		return ""
	}
	if strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	u.Scheme = "https"
	out := u.String()
	if !strings.HasPrefix(out, "https://") || wire.CheckHTTPS(out, "link") != nil || utf8.RuneCountInString(out) > wire.StringMost {
		return ""
	}
	return out
}

func safeToolLink(raw string) string {
	if link := safeHTTPSLink(raw); link != "" {
		return link
	}
	if raw == "" || !utf8.ValidString(raw) || utf8.RuneCountInString(raw) > wire.StringMost {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || !strings.EqualFold(u.Scheme, "http") || !isLocalInstanceHost(u.Hostname()) || u.User != nil {
		return ""
	}
	if strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	u.Scheme = "http"
	out := u.String()
	if utf8.RuneCountInString(out) > wire.StringMost {
		return ""
	}
	return out
}

func limitUsers(users []user, limit int) []user {
	if len(users) > limit {
		return users[:limit]
	}
	return users
}

func viewItemCount(v *wire.View) int {
	n := 0
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func commentView(r *ext.UIRequest, st pageState) *wire.View {
	_, raw := boundStateForView(st)
	return commentViewWithToken(r, st, raw)
}

func commentViewWithToken(r *ext.UIRequest, st pageState, encodedState string) *wire.View {
	t := textsFor(r.Locale)
	return &wire.View{Title: t.comment, State: encodedState, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "body", Label: t.body, Value: clipText(st.Body, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.reviewComment, Action: &wire.Action{ID: "review-comment", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func reviewCommentView(r *ext.UIRequest, st pageState) *wire.View {
	_, raw := boundStateForView(st)
	return reviewCommentViewWithToken(r, st, raw, "")
}

func reviewCommentViewWithToken(r *ext.UIRequest, st pageState, encodedState, token string) *wire.View {
	t := textsFor(r.Locale)
	items := capComponents(textComponents(redactSecretsMultiline(st.Body, token)), maxViewItems-2)
	items = append(items,
		wire.Component{Type: wire.ComponentButton, Title: t.confirmComment, Action: &wire.Action{ID: "confirm-comment", Confirm: t.confirmComment + "\n" + redactedInline(fmt.Sprintf("MR !%d", st.IID), token)}},
		wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "edit-comment"}},
	)
	return &wire.View{Title: t.reviewComment, State: encodedState, Sections: []wire.Section{{Title: t.reviewComment, Items: items}}}
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		cleaned := stripUnsafeDisplayRunes(line)
		r := []rune(cleaned)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
		}
	}
	if len(out) == 0 {
		out = append(out, wire.Component{Type: wire.ComponentText, Text: " ", Style: wire.TextStyleSecondary})
	}
	return out
}

func stripUnsafeDisplayRunes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == 0 || isBiDiControl(r) || (unicode.IsControl(r) && r != '\t') {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
