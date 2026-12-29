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
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// dueFilterActionPrefix, detailActionPrefix and moreActionPrefix carry
	// values in action ids for apps before UI version 4, which drop
	// Action.Values.
	dueFilterActionPrefix = "due-filter:"
	detailActionPrefix    = "detail:"
	moreActionPrefix      = "more:"
	// minActionValuesUIVersion is the first UI version that sends Action.Values.
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	maxActionIDRunes       = 128
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown story brief to
	// the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownDueRunes   = 200
	maxMarkdownDueBytes   = 400
	maxMarkdownNameRunes  = 200
	maxMarkdownNameBytes  = 400
)

const maxDraftIDBytes = maxRequestIDBytes - len("ui-create:")

type pageState struct {
	Mode            string `json:"m,omitempty"`
	StoryID         int64  `json:"i,omitempty"`
	Next            string `json:"n,omitempty"`
	DraftID         string `json:"d,omitempty"`
	Name            string `json:"a,omitempty"`
	Description     string `json:"b,omitempty"`
	WorkflowStateID int64  `json:"s,omitempty"`
	StoryType       string `json:"t,omitempty"`
	Deadline        string `json:"e,omitempty"`
	DueFilter       string `json:"f,omitempty"`
	ShowMarkdown    bool   `json:"x,omitempty"`
}

func validMode(mode string) bool {
	switch mode {
	case "", "detail", "create", "review-create", "edit", "review-edit":
		return true
	default:
		return false
	}
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) == "" {
		return errors.New("invalid draft ID")
	}
	return validRequestID("ui-create:" + id)
}

func stateForMode(st pageState) pageState {
	switch st.Mode {
	case "":
		return pageState{Next: st.Next, DueFilter: st.DueFilter}
	case "detail":
		return pageState{Mode: "detail", StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, DueFilter: st.DueFilter, ShowMarkdown: st.ShowMarkdown}
	case "edit", "review-edit":
		return pageState{Mode: st.Mode, StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, WorkflowStateID: st.WorkflowStateID, DueFilter: st.DueFilter}
	case "create", "review-create":
		return pageState{
			Mode:            st.Mode,
			Next:            st.Next,
			DraftID:         st.DraftID,
			Name:            st.Name,
			Description:     st.Description,
			WorkflowStateID: st.WorkflowStateID,
			StoryType:       st.StoryType,
			Deadline:        st.Deadline,
			DueFilter:       st.DueFilter,
		}
	default:
		return pageState{}
	}
}

func encodePageState(st pageState) (string, error) {
	encoded := ext.EncodeState(stateForMode(st))
	if len(encoded) > wire.StateMost {
		return "", errors.New("page state exceeds limit")
	}
	return encoded, nil
}

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(stateForMode(st))
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

// stateSafeForMode reports whether a state carries the fields its mode
// requires, so a degraded state never renders a detail or edit view without
// its required IDs or a review view without its draft fields.
func stateSafeForMode(st pageState) bool {
	switch st.Mode {
	case "":
		return true
	case "detail", "edit":
		return st.StoryID > 0
	case "review-edit":
		return st.StoryID > 0 && st.WorkflowStateID > 0
	case "create":
		return true
	case "review-create":
		return strings.TrimSpace(st.Name) != "" && st.WorkflowStateID > 0
	default:
		return false
	}
}

// boundStateForView degrades a page state through a safe chain until it fits
// wire.StateMost. Only optional navigation and presentation fields are
// dropped; core draft payloads and DraftID are never stripped from create,
// review-create, edit or review-edit states, and an over-limit state falls
// back directly to the safe root page state.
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
	c.Next = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.DueFilter = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.ShowMarkdown = false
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

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if strings.TrimSpace(r.State) != "" {
		if err := decodeStrictJSONObject([]byte(r.State), &st, strictJSONOptions{
			allowUnknown:    false,
			exactStructKeys: true,
		}); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) || st.StoryID < 0 || st.WorkflowStateID < 0 || utf8.RuneCountInString(st.Name) > maxNameChars || utf8.RuneCountInString(st.Description) > maxDescriptionChars || len(st.Next) > 2048 || len(st.StoryType) > 32 || len(st.Deadline) > 32 {
		return pageState{}, errors.New("invalid page state")
	}
	if !stateSafeForMode(st) {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.DueFilter {
	case "", "overdue", "upcoming":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Next != "" && validNext(st.Next) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if _, err := encodePageState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func localeOf(r *ext.UIRequest) string {
	if r != nil {
		return r.Locale
	}
	return ""
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.page(ctx, r, st)
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if strings.HasPrefix(r.Action, dueFilterActionPrefix) && r.Action != "due-filter" {
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the story list")
		}
		filter, ok := dueFilterActionValue(strings.TrimPrefix(r.Action, dueFilterActionPrefix))
		if !ok {
			return nil, errors.New("invalid due filter")
		}
		st.DueFilter, st.ShowMarkdown = filter, false
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the story list")
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.Action, detailActionPrefix), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid story ID")
		}
		st = pageState{Mode: "detail", StoryID: id, Next: st.Next, DueFilter: st.DueFilter}
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" {
			return nil, errors.New("invalid pagination state")
		}
		nextRaw, err := nextFromMoreAction(r, st)
		if err != nil {
			return nil, err
		}
		st = pageState{Next: nextRaw, DueFilter: st.DueFilter}
		v, err := a.page(ctx, r, st)
		return &wire.ActionResult{View: v}, err
	}
	switch r.Action {
	case "more":
		if st.Mode != "" {
			return nil, errors.New("invalid pagination state")
		}
		nextRaw := r.Values["next"]
		if err := validateMoreNext(nextRaw, st); err != nil {
			return nil, err
		}
		st = pageState{Next: nextRaw, DueFilter: st.DueFilter}
	case "detail":
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the story list")
		}
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid story ID")
		}
		st = pageState{Mode: "detail", StoryID: id, Next: st.Next, DueFilter: st.DueFilter}
	case "due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the story list")
		}
		filter, ok := dueFilterValue(r.Values["due"])
		if !ok {
			return nil, errors.New("invalid due filter")
		}
		st.DueFilter, st.ShowMarkdown = filter, false
	case "clear-due-filter":
		if st.Mode != "" {
			return nil, errors.New("due filter is only available in the story list")
		}
		st.DueFilter, st.ShowMarkdown = "", false
	case "markdown", "md":
		if st.Mode != "detail" || st.StoryID <= 0 {
			return nil, errors.New("story detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "create":
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", Next: st.Next, DraftID: randomID(), DueFilter: st.DueFilter}
		} else {
			st.Mode = "create"
			if st.DraftID == "" {
				st.DraftID = randomID()
			}
		}
	case "edit":
		st = pageState{Mode: "edit", StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, WorkflowStateID: st.WorkflowStateID, DueFilter: st.DueFilter}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
	case "back":
		st = pageState{Next: st.Next, DueFilter: st.DueFilter}
	case "review-create":
		in := createArgs{Name: r.Values["name"], Description: r.Values["description"], StoryType: r.Values["story_type"], Deadline: r.Values["deadline"]}
		in.WorkflowStateID, err = strconv.ParseInt(r.Values["state_id"], 10, 64)
		if err != nil {
			return nil, errors.New("invalid workflow state")
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		st.Name, st.Description, st.WorkflowStateID, st.StoryType, st.Deadline = in.Name, in.Description, in.WorkflowStateID, in.StoryType, in.Deadline
		st.Mode = "review-create"
		if _, err := encodePageState(st); err != nil {
			return nil, errors.New("story draft exceeds page state limit")
		}
	case "review-edit":
		stateID, err := strconv.ParseInt(r.Values["state_id"], 10, 64)
		if err != nil || stateID <= 0 {
			return nil, errors.New("invalid workflow state")
		}
		st = pageState{Mode: "review-edit", StoryID: st.StoryID, Next: st.Next, DraftID: st.DraftID, WorkflowStateID: stateID, DueFilter: st.DueFilter}
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
		if _, err := encodePageState(st); err != nil {
			return nil, errors.New("state draft exceeds page state limit")
		}
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("missing or invalid draft ID")
		}
		in := createArgs{Name: st.Name, Description: st.Description, WorkflowStateID: st.WorkflowStateID, StoryType: st.StoryType, Deadline: st.Deadline}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		text, err := a.doActionText(ctx, "ui-create:"+st.DraftID, "shortcut_create_story", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: text, Pop: true}, nil
	case "confirm-edit":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, errors.New("missing or invalid draft ID")
		}
		in := updateArgs{StoryID: st.StoryID, WorkflowStateID: st.WorkflowStateID}
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		text, err := a.doActionText(ctx, "ui-edit:"+st.DraftID, "shortcut_update_story_state", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: text, Pop: true}, nil
	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}
	v, err := a.page(ctx, r, st)
	return &wire.ActionResult{View: v}, err
}

func dueFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "overdue", "upcoming":
		return raw, true
	default:
		return "", false
	}
}

func dueFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "overdue", "upcoming":
		return raw, true
	default:
		return "", false
	}
}

func activeDueKey(active string) string {
	if active == "" {
		return "all"
	}
	return active
}

func validateMoreNext(nextRaw string, st pageState) error {
	if nextRaw == "" || utf8.RuneCountInString(nextRaw) > wire.StringMost {
		return errors.New("invalid next token")
	}
	tok, err := nextToken(nextRaw)
	if err != nil {
		return errors.New("invalid next token")
	}
	if st.Next != "" {
		if prevTok, err := nextToken(st.Next); err == nil && prevTok == tok {
			return errors.New("invalid next token")
		}
	}
	return nil
}

func nextFromMoreAction(r *ext.UIRequest, st pageState) (string, error) {
	suffix := strings.TrimPrefix(r.Action, moreActionPrefix)
	nextRaw := r.Values["next"]
	if nextRaw == "" {
		if strings.HasPrefix(suffix, "/") {
			if _, err := nextToken(suffix); err == nil {
				nextRaw = suffix
			}
		}
		if nextRaw == "" {
			if err := validNextToken(suffix); err != nil {
				return "", errors.New("invalid next token")
			}
			nextRaw = "/api/v3/search/stories?next=" + url.QueryEscape(suffix)
			if tok, err := nextToken(nextRaw); err != nil || tok != suffix {
				return "", errors.New("invalid next token")
			}
		}
	}
	if err := validateMoreNext(nextRaw, st); err != nil {
		return "", err
	}
	return nextRaw, nil
}

func nextPageState(st pageState, nextLink string) (pageState, bool) {
	next := pageState{Next: nextLink, DueFilter: st.DueFilter}
	if _, err := encodeViewState(next); err != nil {
		return pageState{}, false
	}
	return next, true
}

func canCarryMoreAction(r *ext.UIRequest, nextLink string) bool {
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		if utf8.RuneCountInString(moreActionPrefix+nextLink) <= maxActionIDRunes {
			return true
		}
		tok, err := nextToken(nextLink)
		if err != nil {
			return false
		}
		return utf8.RuneCountInString(moreActionPrefix+tok) <= maxActionIDRunes
	}
	return true
}

func moreActionFor(r *ext.UIRequest, nextLink string) wire.Action {
	act := wire.Action{ID: "more", Values: map[string]string{"next": nextLink}}
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		id := moreActionPrefix + nextLink
		if utf8.RuneCountInString(id) > maxActionIDRunes {
			if tok, err := nextToken(nextLink); err == nil {
				id = moreActionPrefix + tok
			}
		}
		act.ID = id
	}
	return act
}

func detailRowAction(r *ext.UIRequest, id int64) wire.Action {
	idText := strconv.FormatInt(id, 10)
	act := wire.Action{ID: "detail", Values: map[string]string{"id": idText}}
	if r != nil && r.UIVersion < minActionValuesUIVersion {
		act.ID = detailActionPrefix + idText
	}
	return act
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(localeOf(r))
	cl, _, _ := a.snapshot()
	if cl == nil || cl.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if !validMode(st.Mode) {
		return nil, errors.New("invalid story view")
	}
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, r, st)
	}
	if st.Mode == "" {
		return a.listView(ctx, r, st)
	}
	if st.StoryID <= 0 {
		return nil, errors.New("story ID is required")
	}
	item, err := cl.story(ctx, st.StoryID)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	workflows, err := cl.workflows(ctx)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	if st.Mode == "edit" || st.Mode == "review-edit" {
		if st.Mode == "edit" && st.WorkflowStateID == 0 {
			st.WorkflowStateID = item.WorkflowStateID
		}
		if st.Mode == "review-edit" && (item.WorkflowID <= 0 || !validState(workflows, item.WorkflowID, st.WorkflowStateID)) {
			return nil, errors.New("state must belong to the story's current workflow")
		}
		return editViewWithToken(r, st, item, workflows, cl.token), nil
	}
	st.DraftID = randomID()
	return detailViewWithToken(r, st, item, workflows, cl.token), nil
}

func (a *app) listView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(localeOf(r))
	cl, _, _ := a.snapshot()
	me, err := cl.member(ctx)
	if err != nil {
		a.recordFor(cl, err)
		return nil, err
	}
	page, err := cl.stories(ctx, me.MentionName, st.Next)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	now := a.nowTime()
	st, encoded := boundStateForView(st)
	loaded := make([]story, 0, min(len(page.Data), maxViewItems))
	seen := map[int64]bool{}
	loadedTruncated := false
	for _, item := range page.Data {
		if item.ID <= 0 || item.Name == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		if len(loaded) >= maxViewItems {
			loadedTruncated = true
			break
		}
		loaded = append(loaded, item)
	}
	section := wire.Section{Title: t.stories}
	matched := 0
	for _, item := range loaded {
		if !storyMatchesDueFilter(dueStoryInfo(item), st.DueFilter, now) {
			continue
		}
		matched++
		title := clipText(redactedInline(item.Name, cl.token), 1800)
		if strings.TrimSpace(title) == "" {
			title = fmt.Sprintf("#%d", item.ID)
		}
		subtitle := clipText(joinNonEmpty(fmt.Sprintf("#%d", item.ID), redactedInline(item.StoryType, cl.token), redactedInline(item.Deadline, cl.token)), 1800)
		rowAction := detailRowAction(r, item.ID)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "story-" + fmt.Sprint(item.ID),
			Title:    title,
			Subtitle: subtitle,
			Action:   &rowAction,
		})
	}
	if len(section.Items) == 0 {
		emptyTitle := t.noStories
		if st.DueFilter != "" {
			emptyTitle = t.noDueMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if loadedTruncated {
		if st.DueFilter != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.filteredTruncated, len(loaded)), 1800), Style: wire.TextStyleSecondary})
		} else {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.listTruncated, Style: wire.TextStyleSecondary})
		}
	}
	currentNextToken := ""
	if st.Next != "" {
		currentNextToken, _ = nextToken(st.Next)
	}
	nextLink := ""
	if page.Next != "" && utf8.RuneCountInString(page.Next) <= wire.StringMost {
		if tok, err := nextToken(page.Next); err == nil && tok != currentNextToken && redactSecrets(page.Next, cl.token) == page.Next {
			nextLink = page.Next
		}
	}
	if st.DueFilter != "" && matched == 0 && nextLink != "" {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noDueMatchesMorePages, Style: wire.TextStyleSecondary})
	}
	if nextLink != "" {
		if _, ok := nextPageState(st, nextLink); ok && canCarryMoreAction(r, nextLink) {
			act := moreActionFor(r, nextLink)
			section.More = &wire.More{Title: t.more, Action: act}
		} else {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.nextPageUnavailable, Style: wire.TextStyleSecondary})
		}
	}
	pushState := encodeStateForView(pageState{Mode: "create", Next: st.Next, DraftID: randomID(), DueFilter: st.DueFilter})
	sections := []wire.Section{section}
	if filterSection := dueFilterSection(r, t, st.DueFilter, matched); filterSection != nil {
		sections = append(sections, *filterSection)
	}
	sections = append(sections, wire.Section{Title: t.stories, Items: []wire.Component{
		{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: pushState}}},
	}})
	return &wire.View{Title: t.stories, State: encoded, Sections: sections}, nil
}

// dueFilterSection builds the story list quick filter. On UI version 2 and
// newer it uses one segmented control when every choice title fits the
// 12-character limit (the all option uses the non-empty all sentinel); older
// apps and longer titles get buttons instead. Clearing the filter uses the
// dedicated clear-due-filter action id.
func dueFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.allDue},
		{"overdue", t.overdueDue},
		{"upcoming", t.upcomingDue},
	}
	activeLabel := t.allDue
	key := activeDueKey(active)
	for _, opt := range options {
		if opt.value == key {
			activeLabel = opt.title
		}
	}
	sec := &wire.Section{Title: t.dueFilter}
	sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.activeDueFilter, activeLabel, matched), 1800)})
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
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentSegmented, Name: "due", Value: key, Choices: choices, Action: &wire.Action{ID: "due-filter"}})
	} else {
		for _, opt := range options {
			actionID := "due-filter"
			if r != nil && r.UIVersion < minActionValuesUIVersion {
				actionID = dueFilterActionPrefix + opt.value
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: clipText(opt.title, 200), Action: &wire.Action{ID: actionID, Values: map[string]string{"due": opt.value}}})
		}
	}
	if active != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: t.clearDueFilter, Action: &wire.Action{ID: "clear-due-filter"}})
	}
	return sec
}

func redactChoices(choices []wire.Choice, token string) []wire.Choice {
	out := make([]wire.Choice, len(choices))
	for i, choice := range choices {
		out[i] = wire.Choice{Value: choice.Value, Title: clipText(redactedInline(choice.Title, token), 100)}
	}
	return out
}

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(localeOf(r))
	cl, _, _ := a.snapshot()
	token := ""
	if cl != nil {
		token = cl.token
	}
	if st.Mode == "review-create" {
		in := createArgs{Name: st.Name, Description: st.Description, WorkflowStateID: st.WorkflowStateID, StoryType: st.StoryType, Deadline: st.Deadline}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st, encoded := boundStateForView(st)
		cleanName := redactedInline(st.Name, token)
		if cleanName == "" {
			cleanName = t.create
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(cleanName, 1800)}}
		if desc := redactedMultiline(st.Description, token); desc != "" {
			items = append(items, capComponents(textComponents(desc), maxViewItems-4)...)
		}
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(joinNonEmpty(fmt.Sprintf("%s: %d", t.state, st.WorkflowStateID), metaField(t.deadline, redactedInline(st.Deadline, token))), 1800)}, wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+cleanName, wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}})
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	st, encoded := boundStateForView(st)
	workflows, err := cl.workflows(ctx)
	a.recordFor(cl, err)
	if err != nil {
		return nil, err
	}
	choices := redactChoices(stateChoices(workflows, 0), token)
	if len(choices) == 0 {
		return nil, errors.New("no Shortcut workflow state is available")
	}
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "choice", Name: "state_id", Label: t.state, Value: selectedState(st.WorkflowStateID, choices), Choices: choices},
		{Type: wire.ComponentField, Kind: "choice", Name: "story_type", Label: t.typeLabel, Value: selectedType(st.StoryType), Choices: []wire.Choice{{Value: "feature", Title: t.feature}, {Value: "bug", Title: t.bug}, {Value: "chore", Title: t.chore}}},
		{Type: wire.ComponentField, Kind: "text", Name: "deadline", Label: t.deadline, Value: clipText(st.Deadline, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Items: items}}}, nil
}

func workflowStateLabel(workflows []workflow, workflowID, stateID int64) string {
	for _, workflow := range workflows {
		if workflow.ID != workflowID {
			continue
		}
		for _, state := range workflow.States {
			if state.ID == stateID {
				return clipText(joinNonEmpty(workflow.Name, state.Name), 100)
			}
		}
	}
	return ""
}

func workflowStateName(item story, workflows []workflow) string {
	for _, workflow := range workflows {
		if workflow.ID != item.WorkflowID {
			continue
		}
		for _, state := range workflow.States {
			if state.ID == item.WorkflowStateID {
				return state.Name
			}
		}
	}
	return ""
}

func editView(r *ext.UIRequest, st pageState, item story, workflows []workflow) *wire.View {
	return editViewWithToken(r, st, item, workflows, "")
}

func editViewWithToken(r *ext.UIRequest, st pageState, item story, workflows []workflow, token string) *wire.View {
	t := textsFor(localeOf(r))
	if item.WorkflowID <= 0 {
		_, encoded := boundStateForView(st)
		return &wire.View{Title: t.edit, State: encoded, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.state}}}}}
	}
	choices := redactChoices(stateChoices(workflows, item.WorkflowID), token)
	if len(choices) == 0 {
		_, encoded := boundStateForView(st)
		return &wire.View{Title: t.edit, State: encoded, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.state}}}}}
	}
	st, encoded := boundStateForView(st)
	if st.Mode == "review-edit" {
		stateName := redactedInline(workflowStateLabel(workflows, item.WorkflowID, st.WorkflowStateID), token)
		cleanItem := redactedInline(item.Name, token)
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
			{Type: wire.ComponentText, Text: clipText(t.state+": "+stateName, 1800)},
			{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-edit", Confirm: clipText(t.save+"\n"+cleanItem+"\n"+t.state+": "+stateName, wire.StringMost)}},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "edit"}},
		}}}}
	}
	return &wire.View{Title: t.edit, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "state_id", Label: t.state, Value: selectedState(st.WorkflowStateID, choices), Choices: choices},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-edit", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}
}

func detailView(r *ext.UIRequest, st pageState, item story, workflows []workflow) *wire.View {
	return detailViewWithToken(r, st, item, workflows, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item story, workflows []workflow, token string) *wire.View {
	t := textsFor(localeOf(r))
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encoded := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, workflows, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encoded = boundStateForView(st)
		}
	}
	stateName := redactedInline(workflowStateName(item, workflows), token)
	metaLine := joinNonEmpty(metaField(t.state, stateName), metaField(t.typeLabel, redactedInline(item.StoryType, token)), metaField(t.deadline, redactedInline(item.Deadline, token)))
	items := []wire.Component{}
	if metaLine != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(metaLine, 1800)})
	}
	if link := safeRedactedStoryLink(item.AppURL, token); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	editPush := encodeStateForView(pageState{Mode: "edit", StoryID: st.StoryID, Next: st.Next, WorkflowStateID: item.WorkflowStateID, DraftID: randomID(), DueFilter: st.DueFilter})
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.edit, Action: &wire.Action{ID: "edit", Push: &wire.Push{Title: t.edit, State: editPush}}})
	if hasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	sections := []wire.Section{{Title: fmt.Sprintf("#%d", item.ID), Items: items}}
	used := len(items)
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		sections = append(sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
		used += len(mdItems)
	}
	if desc := redactedMultiline(item.Description, token); desc != "" {
		budget := min(maxDescriptionItems, max(0, wire.ItemsMost-used-1))
		if budget > 0 {
			comps := capComponents(textComponents(clipText(desc, 60000)), budget)
			used += len(comps)
			sections = append(sections, wire.Section{Title: t.description, Items: comps})
		}
	}
	comments := wire.Section{Title: t.comments}
	commentLimit := max(1, wire.ItemsMost-used)
	for _, comment := range item.Comments {
		if comment.Deleted {
			continue
		}
		text := redactedMultiline(comment.Text, token)
		if strings.TrimSpace(text) == "" {
			continue
		}
		comments.Items = append(comments.Items, textComponents(clipText(text, 12000))...)
		if len(comments.Items) > commentLimit {
			break
		}
	}
	comments.Items = capComponents(comments.Items, commentLimit)
	if len(comments.Items) == 0 {
		comments.Items = append(comments.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	sections = append(sections, comments)
	title := clipText(redactedInline(item.Name, token), 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", item.ID)
	}
	return &wire.View{Title: title, State: encoded, Sections: sections}
}

const (
	// maxViewItems keeps the story list within the SDK's 300 component limit, whatever the page holds.
	maxViewItems = 250
	// maxDescriptionItems leaves the comments room when the description is long.
	maxDescriptionItems = 100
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

func stateChoices(workflows []workflow, workflowID int64) []wire.Choice {
	out := []wire.Choice{}
	seen := map[int64]bool{}
	for _, workflow := range workflows {
		if workflowID != 0 && workflow.ID != workflowID {
			continue
		}
		for _, state := range workflow.States {
			if state.ID > 0 && strings.TrimSpace(state.Name) != "" && !seen[state.ID] && len(out) < 50 {
				seen[state.ID] = true
				out = append(out, wire.Choice{Value: fmt.Sprint(state.ID), Title: clipText(joinNonEmpty(workflow.Name, state.Name), 100)})
			}
		}
	}
	return out
}

func selectedState(value int64, choices []wire.Choice) string {
	for _, choice := range choices {
		if choice.Value == fmt.Sprint(value) {
			return choice.Value
		}
	}
	return choices[0].Value
}

func selectedType(value string) string {
	if value == "feature" || value == "bug" || value == "chore" {
		return value
	}
	return "feature"
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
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

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// joinNonEmpty joins the non-blank fragments with " · ". Blank fragments are
// dropped so an unset field never leaves a dangling separator. Non-blank
// fragments are kept byte-for-byte.
func joinNonEmpty(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " · ")
}

// metaField renders a "label: value" fragment, or an empty fragment when value
// is blank, so joinNonEmpty omits the whole labeled field.
func metaField(label, value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return label + ": " + value
}

func markdownComponent(r *ext.UIRequest, text string) wire.Component {
	if r != nil && r.UIVersion >= minCodeUIVersion {
		return wire.Component{Type: wire.ComponentCode, Language: "markdown", Text: text}
	}
	return wire.Component{Type: wire.ComponentText, Text: text, Style: wire.TextStyleCode}
}

type markdownBrief struct {
	Text       string
	Shown      int
	Total      int
	Truncated  bool
	HasContent bool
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

// hasMarkdownBriefContent checks whether the story has a visible title,
// description or comment without building or redacting the full brief.
func hasMarkdownBriefContent(item story) bool {
	if hasVisibleBriefText(item.Name) || hasVisibleBriefText(item.Description) {
		return true
	}
	for _, c := range item.Comments {
		if !c.Deleted && hasVisibleBriefText(c.Text) {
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

// buildMarkdownBrief renders a copyable Markdown brief for one story. The
// title, localized metadata labels (type, status, deadline, description and
// comments) and redacted text are normalized first; whole lines are included
// only while the text stays within maxMarkdownRunes characters and
// maxMarkdownBytes bytes.
func buildMarkdownBrief(item story, workflows []workflow, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	title := redactedInline(item.Name, token)
	description := redactedMultiline(item.Description, token)
	var w briefLineWriter
	id := strconv.FormatInt(item.ID, 10)
	headerTitle, titleClipped := clipMarkdownTitle(title)
	header := fmt.Sprintf(t.markdownHeaderUntitled, id)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, id, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	storyType := redactedInline(item.StoryType, token)
	if storyType == "" {
		storyType = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownType, clipRunesBytes(storyType, maxMarkdownNameRunes, maxMarkdownNameBytes)))
	status := redactedInline(workflowStateName(item, workflows), token)
	if status == "" {
		status = t.markdownOpen
		if item.Completed {
			status = t.markdownCompleted
		}
	}
	w.add(fmt.Sprintf(t.markdownStatus, clipRunesBytes(status, maxMarkdownNameRunes, maxMarkdownNameBytes)))
	deadline := t.markdownNone
	if dt := dueStoryInfo(item); dt.hasDue {
		if cleaned := redactedInline(dt.source, token); cleaned != "" {
			deadline = clipRunesBytes(cleaned, maxMarkdownDueRunes, maxMarkdownDueBytes)
		}
	}
	w.add(fmt.Sprintf(t.markdownDeadline, deadline))
	if description != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(description)
	}
	var commentLines []string
	for _, c := range item.Comments {
		if c.Deleted {
			continue
		}
		text := redactedMultiline(c.Text, token)
		if !hasVisibleBriefText(text) {
			continue
		}
		author := redactedInline(c.AuthorID, token)
		lines := strings.Split(text, "\n")
		first := "- " + lines[0]
		if author != "" {
			first = "- " + author + ": " + lines[0]
		}
		commentLines = append(commentLines, first)
		for _, extra := range lines[1:] {
			commentLines = append(commentLines, "  "+extra)
		}
	}
	if len(commentLines) > 0 {
		w.add("")
		w.add(t.markdownComments)
		w.add("")
		for _, line := range commentLines {
			w.add(line)
		}
	}
	return markdownBrief{
		Text:       w.b.String(),
		Shown:      w.shown,
		Total:      w.total,
		Truncated:  w.shown < w.total || titleClipped,
		HasContent: true,
	}
}
