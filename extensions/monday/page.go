package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxBoardNameChars = 500
	maxViewItems      = 250
	// focusFilterActionPrefix and detailActionPrefix carry values in action ids
	// for apps before UI version 4, which drop Action.Values.
	focusFilterActionPrefix  = "focus-filter:"
	detailActionPrefix       = "detail:"
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	maxActionIDRunes       = 128
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown work item brief
	// to the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownMetaRunes  = 200
	maxMarkdownMetaBytes  = 400
)

type pageState struct {
	Mode         string `json:"m,omitempty"`
	BoardID      int64  `json:"b,omitempty"`
	BoardName    string `json:"n,omitempty"`
	Cursor       string `json:"c,omitempty"`
	Next         string `json:"x,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Name         string `json:"a,omitempty"`
	ItemID       int64  `json:"i,omitempty"`
	ColumnID     string `json:"l,omitempty"`
	Label        string `json:"s,omitempty"`
	FocusFilter  string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"md,omitempty"`
}

func validMode(mode string) bool {
	switch mode {
	case "", "items", "detail", "create", "review-create", "edit", "review-edit":
		return true
	default:
		return false
	}
}

func validFocusFilterState(value string) bool {
	return value == "" || value == "recent" || value == "stale"
}

// focusFilterValue decodes a page focus filter action value. Empty or "all"
// clears the filter; "recent" and "stale" select that filter.
func focusFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "recent", "stale":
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
	case "recent", "stale":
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

func encodeViewState(st pageState) (string, error) {
	raw := ext.EncodeState(st)
	if raw == "" || len(raw) > wire.StateMost {
		return "", errors.New("page state exceeds wire limit")
	}
	return raw, nil
}

// stateCandidates lists progressively degraded states in order of preference.
// Presentation and pagination cache fields drop first; identity and the active
// focus filter stay as long as possible.
func stateCandidates(st pageState) []pageState {
	clean := st
	clean.ShowMarkdown = false
	switch st.Mode {
	case "", "items":
		noName := clean
		noName.BoardName = ""
		noNext := noName
		noNext.Next = ""
		noCursor := noNext
		noCursor.Cursor = ""
		noFilter := noCursor
		noFilter.FocusFilter = ""
		minimal := pageState{Mode: st.Mode, BoardID: st.BoardID}
		return []pageState{st, clean, noName, noNext, noCursor, noFilter, minimal}
	case "detail":
		noName := st
		noName.BoardName = ""
		noCursor := noName
		noCursor.Cursor, noCursor.Next = "", ""
		noDraft := noCursor
		noDraft.DraftID, noDraft.Name, noDraft.ColumnID, noDraft.Label = "", "", "", ""
		noMd := noDraft
		noMd.ShowMarkdown = false
		noFilter := noMd
		noFilter.FocusFilter = ""
		minimal := pageState{Mode: "detail", BoardID: st.BoardID, ItemID: st.ItemID}
		return []pageState{st, noName, noCursor, noDraft, noMd, noFilter, minimal}
	case "create", "review-create":
		base := st
		base.ShowMarkdown = false
		base.Cursor, base.Next, base.ItemID = "", "", 0
		base.ColumnID, base.Label = "", ""
		noName := base
		noName.BoardName = ""
		noDraftName := noName
		noDraftName.Name = ""
		noFilter := noDraftName
		noFilter.FocusFilter = ""
		minimal := pageState{Mode: st.Mode, BoardID: st.BoardID, DraftID: st.DraftID}
		return []pageState{st, base, noName, noDraftName, noFilter, minimal}
	case "edit", "review-edit":
		base := st
		base.ShowMarkdown = false
		base.Cursor, base.Next, base.Name = "", "", ""
		noName := base
		noName.BoardName = ""
		noLabel := noName
		noLabel.Label, noLabel.ColumnID = "", ""
		noFilter := noLabel
		noFilter.FocusFilter = ""
		minimal := pageState{Mode: st.Mode, BoardID: st.BoardID, ItemID: st.ItemID, DraftID: st.DraftID}
		return []pageState{st, base, noName, noLabel, noFilter, minimal}
	default:
		dropName := clean
		dropName.BoardName = ""
		dropPaging := dropName
		dropPaging.Cursor, dropPaging.Next = "", ""
		return []pageState{st, clean, dropName, dropPaging}
	}
}

func encodeStateBounded(st pageState) (string, error) {
	for _, candidate := range stateCandidates(st) {
		if raw, err := encodeViewState(candidate); err == nil {
			return raw, nil
		}
	}
	return "", errors.New("page state exceeds wire limit")
}

// boundStateForView returns the first state that fits wire.StateMost together
// with its encoding. If no state with the required identity fits, it falls
// back to the safe empty root state.
func boundStateForView(st pageState) (pageState, string) {
	for _, candidate := range stateCandidates(st) {
		if raw, err := encodeViewState(candidate); err == nil {
			return candidate, raw
		}
	}
	return pageState{}, ext.EncodeState(pageState{})
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
}

// encodePushState encodes a pushed page state within wire.StateMost, dropping
// optional fields before the core identity. It returns false when no state
// with the required identity fits so the caller can omit the push.
func encodePushState(st pageState) (string, bool) {
	for _, candidate := range stateCandidates(st) {
		if candidate.Mode != st.Mode || candidate.BoardID != st.BoardID {
			continue
		}
		switch st.Mode {
		case "create", "review-create":
			if candidate.DraftID != st.DraftID {
				continue
			}
		case "edit", "review-edit":
			if candidate.ItemID != st.ItemID || candidate.DraftID != st.DraftID {
				continue
			}
		case "detail":
			if candidate.ItemID != st.ItemID {
				continue
			}
		}
		if raw, err := encodeViewState(candidate); err == nil {
			return raw, true
		}
	}
	return "", false
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := decodeStrictObject(json.RawMessage(r.State), wire.StateMost, &st, true); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if !validMode(st.Mode) || st.BoardID < 0 || st.ItemID < 0 ||
		utf8.RuneCountInString(st.BoardName) > maxBoardNameChars || len(st.DraftID) > 128 ||
		len([]rune(st.Name)) > maxNameChars || len(st.Cursor) > 2048 || len(st.Next) > 2048 ||
		len(st.ColumnID) > 100 || len([]rune(st.Label)) > maxLabelChars ||
		!validFocusFilterState(st.FocusFilter) {
		return pageState{}, errors.New("invalid page state")
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode != "" && st.BoardID <= 0 {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "detail", "edit", "review-edit":
		if st.ItemID <= 0 {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if _, err := encodeViewState(st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	return st, nil
}

func parsePositiveID(raw string) (int64, error) {
	if raw == "" || len(raw) > 19 || raw[0] == '0' {
		return 0, errors.New("invalid ID")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("invalid ID")
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid ID")
	}
	return id, nil
}

func detailRowAction(r *ext.UIRequest, id any) wire.Action {
	var rawID string
	switch v := id.(type) {
	case int64:
		rawID = strconv.FormatInt(v, 10)
	case int:
		rawID = strconv.Itoa(v)
	case string:
		rawID = v
	default:
		rawID = fmt.Sprint(v)
	}
	act := wire.Action{ID: "detail", Values: map[string]string{"id": rawID}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+rawID) <= maxActionIDRunes {
		act.ID = detailActionPrefix + rawID
	}
	return act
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
		return nil, errors.New("invalid page request")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t := textsFor(r.Locale)
	token := ""
	if c, _, _ := a.snapshot(); c != nil {
		token = c.token
	}
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
		if st.Mode != "items" {
			return nil, errors.New("focus filter is only available in the item list")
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
		if st.Mode != "items" {
			return nil, errors.New("detail is only available in the item list")
		}
		id, err := parsePositiveID(strings.TrimPrefix(r.Action, detailActionPrefix))
		if err != nil {
			return nil, errors.New("invalid item ID")
		}
		st.Mode, st.ItemID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "board":
		id, err := parsePositiveID(r.Values["id"])
		if err != nil || r.Values["name"] == "" {
			return nil, errors.New("invalid board")
		}
		name := clipText(redactedInline(r.Values["name"], token), maxBoardNameChars)
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("invalid board")
		}
		st = pageState{Mode: "items", BoardID: id, BoardName: name}
	case "boards":
		st = pageState{}
	case "more":
		if st.Mode != "items" {
			return nil, errors.New("more is only available in the item list")
		}
		if st.Next == "" || st.Next == st.Cursor || len(st.Next) > 2048 || !validFocusCursor(st.Next) {
			return nil, errors.New("invalid next cursor")
		}
		st.Cursor = st.Next
		st.ShowMarkdown = false
	case "focus-filter":
		if st.Mode != "items" {
			return nil, errors.New("focus filter is only available in the item list")
		}
		filter, ok := focusFilterValue(r.Values["focus"])
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.FocusFilter, st.ShowMarkdown = filter, false
	case "clear-focus-filter":
		if st.Mode != "items" {
			return nil, errors.New("focus filter is only available in the item list")
		}
		st.FocusFilter, st.ShowMarkdown = "", false
	case "detail":
		if st.Mode != "items" {
			return nil, errors.New("detail is only available in the item list")
		}
		id, err := parsePositiveID(r.Values["id"])
		if err != nil {
			return nil, errors.New("invalid item ID")
		}
		st.Mode, st.ItemID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
	case "markdown", "md":
		if st.Mode != "detail" || st.ItemID <= 0 {
			return nil, errors.New("item detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "create":
		if st.Mode != "review-create" {
			if st.Mode != "items" {
				return nil, errors.New("create is only available in the item list")
			}
			st = pageState{Mode: "create", BoardID: st.BoardID, BoardName: st.BoardName, DraftID: randomID(), FocusFilter: st.FocusFilter}
		} else {
			st.Mode = "create"
			st.ShowMarkdown = false
			if st.DraftID == "" {
				st.DraftID = randomID()
			}
		}
	case "edit":
		if st.Mode != "detail" && st.Mode != "edit" && st.Mode != "review-edit" {
			return nil, errors.New("item detail is required")
		}
		st.Mode = "edit"
		st.ShowMarkdown = false
		if st.DraftID == "" {
			st.DraftID = randomID()
		}
	case "back":
		st.Mode, st.ItemID, st.DraftID, st.Name, st.ColumnID, st.Label, st.ShowMarkdown = "items", 0, "", "", "", "", false
	case "review-create":
		in := createArgs{BoardID: st.BoardID, Name: r.Values["name"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.Name, st.Mode, st.ShowMarkdown = in.Name, "review-create", false
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-create" || bounded.BoardID != st.BoardID || bounded.DraftID != st.DraftID || bounded.Name != st.Name {
			return nil, errors.New("item draft exceeds page state limit")
		}
		st = bounded
	case "review-edit":
		columnID := r.Values["column_id"]
		if columnID == "" {
			columnID = st.ColumnID
		}
		if st.BoardID > 0 {
			c, _, _ := a.snapshot()
			if c == nil || c.token == "" {
				return nil, errors.New("monday personal API token is not configured")
			}
			boardInfo, err := c.board(ctx, st.BoardID)
			a.record(c, err)
			if err != nil {
				return nil, err
			}
			columnID, err = resolveStatusColumn(boardInfo, columnID)
			if err != nil {
				return nil, statusColumnError(t, err)
			}
		}
		in := statusArgs{BoardID: st.BoardID, ItemID: st.ItemID, ColumnID: columnID, Label: r.Values["label"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.ColumnID, st.Label, st.Mode, st.ShowMarkdown = in.ColumnID, in.Label, "review-edit", false
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-edit" || bounded.BoardID != st.BoardID || bounded.ItemID != st.ItemID || bounded.DraftID != st.DraftID || bounded.ColumnID != st.ColumnID || bounded.Label != st.Label {
			return nil, errors.New("status draft exceeds page state limit")
		}
		st = bounded
	case "confirm-create":
		if strings.TrimSpace(st.DraftID) == "" {
			return nil, errors.New("missing draft ID")
		}
		raw, _ := json.Marshal(createArgs{BoardID: st.BoardID, Name: st.Name})
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "monday_create_item", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
	case "confirm-edit":
		if strings.TrimSpace(st.DraftID) == "" {
			return nil, errors.New("missing draft ID")
		}
		raw, _ := json.Marshal(statusArgs{BoardID: st.BoardID, ItemID: st.ItemID, ColumnID: st.ColumnID, Label: st.Label})
		out, err := a.doAction(ctx, "ui-edit:"+st.DraftID, "monday_update_status", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out["text"].(string), Pop: true}, nil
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
	c, _, _ := a.snapshot()
	if c == nil || c.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := c.token
	st.BoardName = clipText(redactedInline(st.BoardName, token), maxBoardNameChars)
	if st.Mode == "create" || st.Mode == "review-create" || st.Mode == "edit" || st.Mode == "review-edit" {
		return a.editorViewWithClient(ctx, c, r, st)
	}
	if st.Mode == "detail" {
		boardInfo, err := c.board(ctx, st.BoardID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		it, err := c.item(ctx, st.BoardID, st.ItemID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		st.DraftID = randomID()
		return detailViewWithToken(r, st, boardInfo, it, token), nil
	}
	if st.Mode == "items" {
		page, err := c.items(ctx, st.BoardID, st.Cursor)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		st.Next = ""
		if page.Cursor != "" && page.Cursor != st.Cursor && validFocusCursor(page.Cursor) {
			st.Next = page.Cursor
		}
		boardTitle := clipText(st.BoardName, 1800)
		requestedNext := st.Next
		bounded, encodedState := boundStateForView(st)
		viewState := bounded
		now := a.nowTime()
		section := wire.Section{Title: t.items}
		seen := map[int64]bool{}
		matched := 0
		for _, entry := range page.Items {
			if entry.ID <= 0 || entry.Name == "" || seen[entry.ID] {
				continue
			}
			seen[entry.ID] = true
			if !focusItemMatchesPageFilter(entry, viewState.FocusFilter, now) {
				continue
			}
			matched++
			if len(section.Items) >= maxViewItems {
				continue
			}
			act := detailRowAction(r, entry.ID)
			title := clipText(redactedInline(entry.Name, token), 1800)
			if title == "" {
				title = fmt.Sprintf("#%d", entry.ID)
			}
			section.Items = append(section.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      boundedKey("item-", fmt.Sprint(entry.ID)),
				Title:    title,
				Subtitle: clipText(redactedInline(entry.UpdatedAt, token), 100),
				Action:   &act,
			})
		}
		if len(section.Items) == 0 {
			emptyTitle := t.noItems
			if viewState.FocusFilter != "" {
				emptyTitle = t.noFocusMatches
				if viewState.Next != "" {
					emptyTitle = t.noFocusMatchesMore
				}
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
		}
		if viewState.Next != "" {
			next := viewState
			next.Cursor = viewState.Next
			next.Next = ""
			next.ShowMarkdown = false
			if _, err := encodeViewState(next); err == nil {
				section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
			} else {
				section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(t.nextPageUnavailable, 1800)})
			}
		} else if requestedNext != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(t.nextPageUnavailable, 1800)})
		}
		sections := []wire.Section{section, *focusFilterSection(r, t, viewState.FocusFilter, matched)}
		createState := pageState{Mode: "create", BoardID: viewState.BoardID, BoardName: st.BoardName, DraftID: randomID(), FocusFilter: viewState.FocusFilter}
		createAction := &wire.Action{ID: "create"}
		if raw, ok := encodePushState(createState); ok {
			createAction = &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: raw}}
		}
		sections = append(sections, wire.Section{Title: t.items, Items: []wire.Component{
			{Type: wire.ComponentButton, Title: t.create, Action: createAction},
			{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "boards"}},
		}})
		return &wire.View{Title: boardTitle, State: encodedState, Sections: sections}, nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid item view")
	}
	boards, err := c.boards(ctx)
	a.record(c, err)
	if err != nil {
		return nil, err
	}
	section := wire.Section{Title: t.boards}
	seenBoards := map[int64]bool{}
	for _, entry := range boards {
		if entry.ID <= 0 || entry.Name == "" || seenBoards[entry.ID] {
			continue
		}
		seenBoards[entry.ID] = true
		cleanName := redactedInline(entry.Name, token)
		if cleanName == "" {
			cleanName = fmt.Sprintf("#%d", entry.ID)
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentRow, Key: boundedKey("board-", fmt.Sprint(entry.ID)), Title: clipText(cleanName, 1800), Subtitle: fmt.Sprint(entry.ID), Action: &wire.Action{ID: "board", Values: map[string]string{"id": fmt.Sprint(entry.ID), "name": clipText(cleanName, maxBoardNameChars)}}})
		if len(section.Items) >= maxViewItems {
			break
		}
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noBoards})
	}
	sections := []wire.Section{section}
	if len(boards) >= maxBoards {
		sections = append(sections, wire.Section{Items: []wire.Component{{
			Type: wire.ComponentText, Text: fmt.Sprintf(t.boardsTruncated, maxBoards),
		}}})
	}
	return &wire.View{Title: t.boards, State: encodeStateForView(st), Sections: sections}, nil
}

// focusFilterSection builds the item list quick filter. On UI version 2 and
// newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The
// all choice uses the nonempty sentinel value "all"; clearing the filter uses
// the dedicated clear-focus-filter action id.
func focusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.focusAll},
		{"recent", t.focusRecent},
		{"stale", t.focusStale},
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

func (a *app) editorView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	c, _, _ := a.snapshot()
	return a.editorViewWithClient(ctx, c, r, st)
}

func (a *app) editorViewWithClient(ctx context.Context, c *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	token := ""
	if c != nil {
		token = c.token
	}
	if st.Mode == "review-create" || st.Mode == "review-edit" {
		action, back := "confirm-create", "create"
		summary := redactedInline(st.Name, token)
		if st.Mode == "review-create" {
			if err := (createArgs{BoardID: st.BoardID, Name: st.Name}).validate(); err != nil {
				return nil, err
			}
		} else {
			action, back, summary = "confirm-edit", "edit", redactedInline(st.Label, token)
			if err := (statusArgs{BoardID: st.BoardID, ItemID: st.ItemID, ColumnID: st.ColumnID, Label: st.Label}).validate(); err != nil {
				return nil, err
			}
		}
		bounded, encodedState := boundStateForView(st)
		items := []wire.Component{{Type: wire.ComponentText, Text: clipText(summary, 1800)}}
		coreFits := bounded.Mode == st.Mode && bounded.BoardID == st.BoardID && bounded.DraftID == st.DraftID && bounded.ItemID == st.ItemID
		if st.Mode == "review-create" {
			coreFits = coreFits && bounded.Name == st.Name
		} else {
			coreFits = coreFits && bounded.ColumnID == st.ColumnID && bounded.Label == st.Label
		}
		if coreFits {
			confirmText := clipText(t.review+"\n"+clipText(summary, 500), wire.StringMost)
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: action, Confirm: confirmText}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: back}})
		} else {
			// The draft core cannot fit the page state: never mount actions
			// whose confirm flow would depend on a lost draft.
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		}
		return &wire.View{Title: t.review, State: encodedState, Sections: []wire.Section{{Title: t.review, Items: items}}}, nil
	}
	var items []wire.Component
	action := "review-create"
	if st.Mode == "edit" {
		action = "review-edit"
		if c == nil || c.token == "" {
			return nil, errors.New("monday personal API token is not configured")
		}
		boardInfo, err := c.board(ctx, st.BoardID)
		a.record(c, err)
		if err != nil {
			return nil, err
		}
		columnID, err := resolveStatusColumn(boardInfo, st.ColumnID)
		if err != nil {
			return nil, statusColumnError(t, err)
		}
		st.ColumnID = columnID
		choices, labelsTruncated := statusChoicesWithToken(boardInfo, st.ColumnID, st.Label, token)
		if len(choices) > 0 {
			selected := choices[0].Value
			if st.Label != "" && slices.ContainsFunc(choices, func(choice wire.Choice) bool { return choice.Value == st.Label }) {
				selected = st.Label
			}
			items = append(items, wire.Component{Type: wire.ComponentField, Kind: "choice", Name: "label", Label: t.label, Value: selected, Choices: choices})
			if labelsTruncated {
				items = append(items, wire.Component{Type: wire.ComponentText, Text: fmt.Sprintf(t.labelsTruncated, maxStatusChoices)})
			}
		} else {
			items = append(items, wire.Component{Type: wire.ComponentField, Kind: "text", Name: "label", Label: t.label, Value: clipText(redactedInline(st.Label, token), wire.StringMost)})
		}
	} else {
		items = []wire.Component{{Type: wire.ComponentField, Kind: "text", Name: "name", Label: t.name, Value: clipText(st.Name, wire.StringMost)}}
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: action, Submit: true}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	return &wire.View{Title: t.review, State: encodeStateForView(st), Sections: []wire.Section{{Items: items}}}, nil
}

func detailView(r *ext.UIRequest, st pageState, boardInfo board, it item) *wire.View {
	return detailViewWithToken(r, st, boardInfo, it, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, boardInfo board, it item, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	hasContent := hasMarkdownBriefContent(it)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encodedState := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(it, boardInfo, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encodedState = boundStateForView(st)
		}
	}
	var items []wire.Component
	if it.UpdatedAt != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(redactedInline(it.UpdatedAt, token), 100)})
	}
	if link := safeBoardLink(it.URL, token); link != "" {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.open, URL: link})
	}
	if hasContent {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	mdItemsCount := 0
	if st.ShowMarkdown && hasContent {
		mdItemsCount = 1
		if md.Truncated {
			mdItemsCount++
		}
		if md.TitleClipped {
			mdItemsCount++
		}
	}
	budget := maxViewItems - len(items) - 2 - mdItemsCount
	if budget < 0 {
		budget = 0
	}
	var cols []wire.Component
	for _, column := range it.ColumnValues {
		if column.Text != "" {
			cols = append(cols, wire.Component{Type: wire.ComponentText, Text: clipText(redactedInline(column.ID, token)+": "+redactedInline(column.Text, token), 1800)})
		}
	}
	if len(cols) > budget {
		if budget <= 0 {
			cols = nil
		} else {
			cols = cols[:budget]
			cols[budget-1].Text = clipText(cols[budget-1].Text, 1700) + " […]"
		}
	}
	items = append(items, cols...)
	editState := pageState{
		Mode:        "edit",
		BoardID:     st.BoardID,
		BoardName:   st.BoardName,
		ItemID:      st.ItemID,
		ColumnID:    statusColumnID(boardInfo, st.ColumnID),
		DraftID:     randomID(),
		FocusFilter: st.FocusFilter,
	}
	editAction := &wire.Action{ID: "edit"}
	if raw, ok := encodePushState(editState); ok {
		editAction = &wire.Action{ID: "edit", Push: &wire.Push{Title: t.update, State: raw}}
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.update, Action: editAction}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(redactedInline(it.Name, token), 1800)
	if title == "" {
		title = fmt.Sprintf("#%d", it.ID)
	}
	sections := []wire.Section{{Title: t.items, Items: items}}
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		if md.TitleClipped {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(t.markdownTitleTruncated, 1800)})
		}
		sections = append(sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
	}
	return &wire.View{Title: title, State: encodedState, Sections: sections}
}

// markdownComponent draws the Markdown work item brief with ComponentCode on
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

// hasMarkdownBriefContent checks whether the item has visible title or column
// text without building or redacting the full brief.
func hasMarkdownBriefContent(it item) bool {
	if hasVisibleBriefText(it.Name) {
		return true
	}
	for _, column := range it.ColumnValues {
		if hasVisibleBriefText(column.Text) {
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

// buildMarkdownBrief renders a copyable Markdown brief for one work item. All
// remote text is normalized and redacted first, the title is shortened at the
// 1800-character and 1800-byte limit, and whole lines are included only while
// the brief stays within maxMarkdownRunes characters and maxMarkdownBytes
// bytes. TitleClipped and Truncated are independent: Truncated only reports
// that whole lines were dropped (shown < total).
func buildMarkdownBrief(it item, args ...any) markdownBrief {
	var boardInfo board
	t := textsFor("en")
	token := ""
	for _, arg := range args {
		switch v := arg.(type) {
		case board:
			boardInfo = v
		case *texts:
			if v != nil {
				t = v
			}
		case texts:
			t = &v
		case string:
			token = v
		}
	}
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(it) {
		return markdownBrief{}
	}
	title := strings.TrimSpace(redactedInline(it.Name, token))
	var w briefLineWriter
	headerTitle, titleClipped := clipMarkdownTitle(title)
	header := fmt.Sprintf(t.markdownHeaderUntitled, it.ID)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, it.ID, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	boardName := strings.TrimSpace(redactedInline(boardInfo.Name, token))
	if boardName == "" {
		boardName = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownBoard, clipRunesBytes(boardName, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	w.add(fmt.Sprintf(t.markdownItemID, it.ID))
	created := t.markdownNone
	if cleaned := clipRunesBytes(strings.TrimSpace(redactedInline(it.CreatedAt, token)), maxMarkdownMetaRunes, maxMarkdownMetaBytes); cleaned != "" {
		created = cleaned
	}
	w.add(fmt.Sprintf(t.markdownCreated, created))
	updated := t.markdownNone
	if cleaned := clipRunesBytes(strings.TrimSpace(redactedInline(it.UpdatedAt, token)), maxMarkdownMetaRunes, maxMarkdownMetaBytes); cleaned != "" {
		updated = cleaned
	}
	w.add(fmt.Sprintf(t.markdownUpdated, updated))
	titles := boardColumnTitles(boardInfo)
	types := boardColumnTypes(boardInfo)
	var columnLines []string
	for _, column := range it.ColumnValues {
		shown := ""
		for _, candidate := range columnValueTexts(column.ID, column.Text, column.Value, types) {
			if cleaned := strings.TrimSpace(redactedInline(candidate, token)); cleaned != "" {
				shown = cleaned
				break
			}
		}
		if shown == "" {
			continue
		}
		label := titles[column.ID]
		if label == "" {
			label = column.ID
		}
		label = strings.TrimSpace(redactedInline(label, token))
		if label == "" {
			label = "column"
		}
		columnLines = append(columnLines, fmt.Sprintf(t.markdownColumnLine, clipRunesBytes(label, maxMarkdownMetaRunes, maxMarkdownMetaBytes), shown))
	}
	if len(columnLines) > 0 {
		w.add("")
		w.add(t.markdownColumns)
		for _, line := range columnLines {
			w.add(line)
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

const maxStatusChoices = 50

func statusColumnExists(board board, selected string) bool {
	for _, column := range board.Columns {
		if column.Type == "status" && selected != "" && column.ID == selected {
			return true
		}
	}
	return false
}

var (
	errStatusColumnMissing = errors.New("selected status column is unavailable")
	errNoStatusColumn      = errors.New("this board has no status column")
)

func resolveStatusColumn(board board, selected string) (string, error) {
	if selected != "" {
		if statusColumnExists(board, selected) {
			return selected, nil
		}
		return "", errStatusColumnMissing
	}
	if columnID := statusColumnID(board, ""); columnID != "" {
		return columnID, nil
	}
	return "", errNoStatusColumn
}

func statusColumnError(t *texts, err error) error {
	if errors.Is(err, errStatusColumnMissing) {
		return errors.New(t.columnUnavailable)
	}
	return errors.New(t.noStatusColumn)
}

func statusColumnID(board board, selected string) string {
	for _, column := range board.Columns {
		if column.Type != "status" || (selected != "" && column.ID != selected) {
			continue
		}
		if column.ID != "" {
			return column.ID
		}
	}
	return ""
}

func statusChoices(board board, columnID string) []wire.Choice {
	choices, _ := statusChoicesWithLimit(board, columnID, "")
	return choices
}

func statusChoicesWithLimit(board board, columnID, currentLabel string) ([]wire.Choice, bool) {
	return statusChoicesWithToken(board, columnID, currentLabel, "")
}

func statusChoicesWithToken(board board, columnID, currentLabel, token string) ([]wire.Choice, bool) {
	for _, column := range board.Columns {
		if column.Type != "status" || (columnID != "" && column.ID != columnID) {
			continue
		}
		var settings struct {
			Labels map[string]string `json:"labels"`
		}
		if json.Unmarshal([]byte(column.SettingsStr), &settings) != nil {
			continue
		}
		keys := make([]string, 0, len(settings.Labels))
		for k := range settings.Labels {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int {
			ai, aerr := strconv.Atoi(a)
			bi, berr := strconv.Atoi(b)
			if aerr == nil && berr == nil {
				if c := cmp.Compare(ai, bi); c != 0 {
					return c
				}
			}
			return cmp.Compare(a, b)
		})
		var out []wire.Choice
		seen := map[string]bool{}
		truncated := false
		for _, k := range keys {
			name := settings.Labels[k]
			clean := redactedInline(name, token)
			if name == "" || clean != name || seen[name] || utf8.RuneCountInString(name) > wire.StringMost {
				continue
			}
			seen[name] = true
			if len(out) >= maxStatusChoices {
				truncated = true
				continue
			}
			out = append(out, wire.Choice{Value: name, Title: clipText(clean, 200)})
		}
		if currentLabel != "" && redactedInline(currentLabel, token) == currentLabel &&
			!slices.ContainsFunc(out, func(choice wire.Choice) bool { return choice.Value == currentLabel }) &&
			utf8.RuneCountInString(currentLabel) <= wire.StringMost {
			choice := wire.Choice{Value: currentLabel, Title: clipText(redactedInline(currentLabel, token), 200)}
			if len(out) < maxStatusChoices {
				out = append(out, choice)
			} else {
				out[maxStatusChoices-1] = choice
			}
		}
		return out, truncated
	}
	return nil, false
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 && utf8.RuneCountInString(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "k-" + hex.EncodeToString(sum[:16])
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

func viewItemCount(v *wire.View) int {
	n := 0
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func textComponents(text string) []wire.Component {
	var out []wire.Component
	lines := strings.Split(text, "\n")
	for lineIndex, line := range lines {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			r = r[n:]
			if len(out) >= 240 {
				remaining := len(r) > 0
				if !remaining {
					for _, rest := range lines[lineIndex+1:] {
						if rest != "" {
							remaining = true
							break
						}
					}
				}
				if remaining {
					out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
				}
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
