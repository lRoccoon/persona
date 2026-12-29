package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxProjectNameChars = 500
	maxViewRecords      = 250
	projectPageSize     = 100
	maxProjectPages     = 20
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
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown issue brief to
	// the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownMetaRunes  = 200
	maxMarkdownMetaBytes  = 400
)

type pageState struct {
	Mode         string `json:"m,omitempty"`
	IssueID      string `json:"i,omitempty"`
	Skip         int    `json:"s,omitempty"`
	ProjectID    string `json:"p,omitempty"`
	ProjectName  string `json:"n,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Summary      string `json:"a,omitempty"`
	Description  string `json:"b,omitempty"`
	FocusFilter  string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
}

func validMode(mode string) bool {
	switch mode {
	case "", "projects", "detail", "create", "review-create":
		return true
	default:
		return false
	}
}

func validFocusFilterState(value string) bool {
	return value == "" || value == "recent" || value == "discussed"
}

func focusFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "recent", "discussed":
		return raw, true
	default:
		return "", false
	}
}

func focusFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "recent", "discussed":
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

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if err := r.DecodeState(&st); err != nil || !validMode(st.Mode) || st.Skip < 0 || len(st.IssueID) > 100 || len(st.ProjectID) > 100 || utf8.RuneCountInString(st.ProjectName) > maxProjectNameChars || len(st.DraftID) > maxDraftIDLen || len([]rune(st.Summary)) > maxSummaryChars || utf8.RuneCountInString(st.Description) > maxDescriptionChars || !validFocusFilterState(st.FocusFilter) || (st.ShowMarkdown && st.Mode != "detail") {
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
// presentation and cache fields in order (ShowMarkdown, ProjectName, Skip,
// FocusFilter). Create and review states keep the user's pending Summary,
// Description, ProjectID and DraftID intact; only when even that core payload
// cannot fit does it fall back to the safe empty root state pageState{}.
func boundStateForView(st pageState) (pageState, string) {
	identityOK := func(c pageState) bool {
		switch c.Mode {
		case "", "projects":
			return true
		case "detail":
			return validResourceID(c.IssueID) == nil
		case "create", "review-create":
			return validResourceID(c.ProjectID) == nil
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
	dropName := clean
	dropName.ProjectName = ""
	dropSkip := dropName
	dropSkip.Skip = 0
	dropFilter := dropSkip
	dropFilter.FocusFilter = ""
	switch st.Mode {
	case "", "projects":
		minimal := pageState{Mode: st.Mode}
		if c, raw, ok := try(st, clean, dropName, dropSkip, dropFilter, minimal); ok {
			return c, raw
		}
	case "detail":
		minimal := pageState{Mode: "detail", IssueID: st.IssueID}
		if c, raw, ok := try(st, clean, dropName, dropSkip, dropFilter, minimal); ok {
			return c, raw
		}
	case "create", "review-create":
		core := pageState{
			Mode:        st.Mode,
			ProjectID:   st.ProjectID,
			DraftID:     st.DraftID,
			Summary:     st.Summary,
			Description: st.Description,
		}
		if c, raw, ok := try(st, clean, dropName, dropSkip, dropFilter, core); ok {
			return c, raw
		}
	}
	return pageState{}, ext.EncodeState(pageState{})
}

func encodeStateForView(st pageState) string {
	_, raw := boundStateForView(st)
	return raw
}

// encodePushState encodes a pushed page state within wire.StateMost, dropping
// display and cache fields before the core identity. It returns false when no
// state with the required identity fits so the caller can omit the push.
func encodePushState(st pageState) (string, bool) {
	clean := st
	clean.ShowMarkdown = false
	noName := clean
	noName.ProjectName = ""
	noSkip := noName
	noSkip.Skip = 0
	noFilter := noSkip
	noFilter.FocusFilter = ""
	var candidates []pageState
	switch st.Mode {
	case "projects":
		candidates = []pageState{st, clean, noName, noSkip, noFilter, {Mode: "projects", FocusFilter: st.FocusFilter}, {Mode: "projects"}}
	case "create":
		candidates = []pageState{st, clean, noName, noSkip,
			{Mode: "create", ProjectID: st.ProjectID, DraftID: st.DraftID, FocusFilter: st.FocusFilter},
			{Mode: "create", ProjectID: st.ProjectID, DraftID: st.DraftID}}
	default:
		candidates = []pageState{st, clean, noName, noSkip, noFilter}
	}
	for _, cand := range candidates {
		if raw, err := encodeViewState(cand); err == nil {
			return raw, true
		}
	}
	return "", false
}

func parseMoreSkip(raw string, current int) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0, errors.New("invalid next skip")
	}
	if n == current {
		return current + 50, nil
	}
	if n == current+50 {
		return n, nil
	}
	return 0, errors.New("invalid next skip")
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
	c, _, _, _ := a.snapshot()
	token := ""
	if c != nil {
		token = c.token
	}
	st.ProjectName = clipText(redactedInline(st.ProjectName, token), maxProjectNameChars)
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
		if st.Mode != "" {
			return nil, errors.New("focus filter is only available in the issue list")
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
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the issue list")
		}
		id := strings.TrimPrefix(r.Action, detailActionPrefix)
		if err := validResourceID(id); err != nil {
			return nil, err
		}
		st.Mode, st.IssueID, st.DraftID, st.ShowMarkdown = "detail", id, "", false
		st.Summary, st.Description, st.ProjectID, st.ProjectName = "", "", "", ""
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, moreActionPrefix) && r.Action != "more" {
		if st.Mode != "" {
			return nil, errors.New("more is only available in the issue list")
		}
		next, err := parseMoreSkip(strings.TrimPrefix(r.Action, moreActionPrefix), st.Skip)
		if err != nil {
			return nil, err
		}
		st.Skip = next
		st.ShowMarkdown = false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "more":
		if st.Mode != "" {
			return nil, errors.New("more is only available in the issue list")
		}
		next := st.Skip + 50
		if raw := strings.TrimSpace(r.Values["skip"]); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed != next {
				return nil, errors.New("invalid next skip")
			}
		}
		st.Skip = next
		st.ShowMarkdown = false
	case "focus-filter":
		if st.Mode != "" {
			return nil, errors.New("focus filter is only available in the issue list")
		}
		filter, ok := focusFilterValue(r.Values["focus"])
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.FocusFilter, st.ShowMarkdown = filter, false
	case "clear-focus-filter":
		if st.Mode != "" {
			return nil, errors.New("focus filter is only available in the issue list")
		}
		st.FocusFilter, st.ShowMarkdown = "", false
	case "detail":
		if st.Mode != "" {
			return nil, errors.New("detail is only available in the issue list")
		}
		if err := validResourceID(r.Values["id"]); err != nil {
			return nil, err
		}
		st.Mode, st.IssueID, st.DraftID, st.ShowMarkdown = "detail", r.Values["id"], "", false
		st.Summary, st.Description, st.ProjectID, st.ProjectName = "", "", "", ""
	case "markdown", "md":
		if st.Mode != "detail" || validResourceID(st.IssueID) != nil {
			return nil, errors.New("issue detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "projects":
		st = pageState{Mode: "projects", FocusFilter: st.FocusFilter, Skip: st.Skip}
	case "create":
		if st.Mode != "review-create" {
			st = pageState{Mode: "create", ProjectID: st.ProjectID, ProjectName: st.ProjectName, DraftID: randomID(), FocusFilter: st.FocusFilter, Skip: st.Skip}
		} else {
			st.Mode = "create"
			st.ShowMarkdown = false
			if validDraftID(st.DraftID) != nil {
				st.DraftID = randomID()
			}
		}
	case "back":
		st.Mode, st.IssueID, st.DraftID, st.Summary, st.Description, st.ProjectID, st.ProjectName, st.ShowMarkdown = "", "", "", "", "", "", "", false
	case "review-create":
		in := createArgs{ProjectID: r.Values["project_id"], Summary: r.Values["summary"], Description: r.Values["description"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st.ProjectID, st.Summary, st.Description, st.Mode = in.ProjectID, in.Summary, in.Description, "review-create"
		st.ShowMarkdown = false
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-create" {
			return nil, errors.New("issue draft exceeds page state limit")
		}
		st = bounded
	case "confirm-create":
		if err := validDraftID(st.DraftID); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(createArgs{ProjectID: st.ProjectID, Summary: st.Summary, Description: st.Description})
		out, err := a.doAction(ctx, "ui-create:"+st.DraftID, "youtrack_create_issue", raw)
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

// collectIssues reads the batches from the start through the one at skip so Load more answers the whole list,
// longer. It stops at maxViewRecords to keep the view within the SDK's component limit, reports whether another
// batch can be loaded, and probes one further page at the cap so an exact maxViewRecords total is not reported as
// truncated while a real 251st item is.
func collectIssues(ctx context.Context, c *client, skip int) ([]issue, bool, bool, error) {
	var out []issue
	last := 0
	nextSkip := 0
	for pos := 0; pos <= skip && len(out) < maxViewRecords; pos += 50 {
		batch, err := c.issues(ctx, pos)
		if err != nil {
			return nil, false, false, err
		}
		last = len(batch)
		nextSkip = pos + 50
		out = append(out, batch...)
		if last < 50 {
			break
		}
	}
	if len(out) > maxViewRecords {
		out = out[:maxViewRecords]
	}
	more := last == 50 && len(out) < maxViewRecords
	truncated := false
	if len(out) >= maxViewRecords && last == 50 {
		// The last rendered batch was full; ask for one more page to tell an
		// exact cap-sized result apart from a genuinely longer list. The probe
		// items are discarded and never rendered.
		probe, err := c.issues(ctx, nextSkip)
		if err != nil {
			return nil, false, false, err
		}
		truncated = len(probe) > 0
	}
	return out, more, truncated, nil
}

// collectProjects pages through projects, including archived pages that precede
// active ones, deduplicating by ID. It never loops on a server that repeats a
// full page and stops at maxViewRecords or maxProjectPages. A cap-sized result
// is only called truncated when a further valid active project is observed, a
// later page is needed, or the full-page limit is reached; an exact
// maxViewRecords total ends on a short page and is not truncated.
func collectProjects(ctx context.Context, c *client) (rows []project, truncated bool, err error) {
	seenAccepted := map[string]bool{}
	seenAll := map[string]bool{}
	for page := 0; page < maxProjectPages; page++ {
		batch, err := c.projects(ctx, page*projectPageSize)
		if err != nil {
			return nil, false, err
		}
		if len(batch) == 0 {
			return rows, false, nil
		}
		allSeen := true
		for _, p := range batch {
			if p.ID != "" {
				if !seenAll[p.ID] {
					allSeen = false
					seenAll[p.ID] = true
				}
			}
			if p.Archived || p.ID == "" || p.Name == "" || seenAccepted[p.ID] {
				continue
			}
			seenAccepted[p.ID] = true
			if len(rows) >= maxViewRecords {
				// The current page contained a 251st valid active project.
				return rows, true, nil
			}
			rows = append(rows, p)
		}
		if len(batch) < projectPageSize {
			// Short batch: the server has no further page, so an exact cap-sized
			// result is complete and must not be disclosed as truncated.
			return rows, false, nil
		}
		if allSeen {
			// Full page repeated: do not spin forever.
			return rows, false, nil
		}
		if page == maxProjectPages-1 {
			// Last allowed page was full and non-repeating; unread pages may exist.
			return rows, true, nil
		}
	}
	return rows, false, nil
}

func truncatedSection(t *texts, shown int) wire.Section {
	return wire.Section{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: fmt.Sprintf(t.truncated, shown)}}}
}

func truncatedEmptySection(t *texts) wire.Section {
	return wire.Section{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.truncatedEmpty}}}
}

func detailRowAction(r *ext.UIRequest, id string) wire.Action {
	act := wire.Action{ID: "detail", Values: map[string]string{"id": id}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+id) <= maxActionIDRunes {
		act.ID = detailActionPrefix + id
	}
	return act
}

func moreActionFor(r *ext.UIRequest, nextSkip int) wire.Action {
	act := wire.Action{ID: "more", Values: map[string]string{"skip": strconv.Itoa(nextSkip)}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(moreActionPrefix+strconv.Itoa(nextSkip)) <= maxActionIDRunes {
		act.ID = moreActionPrefix + strconv.Itoa(nextSkip)
	}
	return act
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		return nil, errors.New("missing UI request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t := textsFor(r.Locale)
	c, _, _, gen := a.snapshot()
	if c == nil || !c.configured() {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := c.token
	st.ProjectName = clipText(redactedInline(st.ProjectName, token), maxProjectNameChars)
	if st.Mode == "create" || st.Mode == "review-create" {
		return a.createView(ctx, r, st)
	}
	if st.Mode == "projects" {
		projects, truncated, err := collectProjects(ctx, c)
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		st, encodedState := boundStateForView(st)
		section := wire.Section{Title: t.projects}
		seen := map[string]bool{}
		for _, project := range projects {
			if project.Archived || project.ID == "" || project.Name == "" || seen[project.ID] {
				continue
			}
			seen[project.ID] = true
			row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("project-", keyIDFor(project.ID, token)), Title: clipText(redactedInline(project.Name, token), 1800), Subtitle: clipText(redactedInline(project.ShortName, token), 500)}
			if validResourceID(project.ID) == nil && !idContainsSecret(project.ID, token) {
				createState := pageState{Mode: "create", ProjectID: project.ID, ProjectName: clipText(redactedInline(project.Name, token), maxProjectNameChars), DraftID: randomID(), FocusFilter: st.FocusFilter, Skip: st.Skip}
				if raw, ok := encodePushState(createState); ok {
					row.Action = &wire.Action{ID: "create", Push: &wire.Push{Title: t.create, State: raw}}
				}
			}
			section.Items = append(section.Items, row)
			if len(section.Items) >= maxViewRecords {
				break
			}
		}
		shown := len(section.Items)
		if shown == 0 {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: t.noProjects})
		}
		sections := []wire.Section{section}
		if truncated {
			if shown > 0 {
				sections = append(sections, truncatedSection(t, shown))
			} else {
				sections = append(sections, truncatedEmptySection(t))
			}
		}
		sections = append(sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}}}})
		return &wire.View{Title: t.projects, State: encodedState, Sections: sections}, nil
	}
	if st.Mode == "detail" {
		item, err := c.issue(ctx, st.IssueID)
		a.record(gen, err)
		if err != nil {
			return nil, err
		}
		comments, err := c.comments(ctx, st.IssueID)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, comments, token), nil
	}
	if st.Mode != "" {
		return nil, errors.New("invalid issue view")
	}
	items, more, truncated, err := collectIssues(ctx, c, st.Skip)
	a.record(gen, err)
	if err != nil {
		return nil, err
	}
	loaded := make([]issue, 0, min(len(items), maxViewRecords))
	seenIssues := map[string]bool{}
	for _, item := range items {
		if item.ID == "" || item.Summary == "" || seenIssues[item.ID] {
			continue
		}
		seenIssues[item.ID] = true
		loaded = append(loaded, item)
	}
	now := a.nowTime()
	st, encodedState := boundStateForView(st)
	section := wire.Section{Title: t.issues}
	matched := 0
	for _, item := range loaded {
		if !focusIssueMatchesPageFilter(item, st.FocusFilter, now) {
			continue
		}
		matched++
		row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("issue-", keyIDFor(item.ID, token)), Title: clipText(redactedInline(item.Summary, token), 1800), Subtitle: clipText(redactedInline(item.IDReadable+" · "+item.Project.Name, token), 1800)}
		if validResourceID(item.ID) == nil && !idContainsSecret(item.ID, token) {
			act := detailRowAction(r, item.ID)
			row.Action = &act
		}
		section.Items = append(section.Items, row)
		if len(section.Items) >= maxViewRecords {
			break
		}
	}
	shown := len(section.Items)
	if shown == 0 {
		emptyTitle := t.noIssues
		if st.FocusFilter != "" {
			emptyTitle = t.noFocusMatches
			if more || truncated {
				emptyTitle = t.noFocusMatchesMorePages
			}
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if truncated {
		if st.FocusFilter != "" {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.filteredTruncated, len(loaded)), 1800), Style: wire.TextStyleSecondary})
		}
	}
	if more {
		nextSkip := st.Skip + 50
		next := st
		next.Skip = nextSkip
		next.ShowMarkdown = false
		if _, err := encodeViewState(next); err == nil {
			act := moreActionFor(r, nextSkip)
			section.More = &wire.More{Title: t.more, Action: act}
		} else {
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(t.nextPageUnavailable, 1800), Style: wire.TextStyleSecondary})
		}
	}
	sections := []wire.Section{section}
	if truncated && st.FocusFilter == "" {
		if shown > 0 {
			sections = append(sections, truncatedSection(t, shown))
		} else {
			sections = append(sections, truncatedEmptySection(t))
		}
	}
	sections = append(sections, *focusFilterSection(r, t, st.FocusFilter, matched))
	createState := pageState{Mode: "projects", FocusFilter: st.FocusFilter, Skip: st.Skip}
	createAction := &wire.Action{ID: "projects"}
	if raw, ok := encodePushState(createState); ok {
		createAction = &wire.Action{ID: "projects", Push: &wire.Push{Title: t.projects, State: raw}}
	}
	sections = append(sections, wire.Section{Title: t.issues, Items: []wire.Component{
		{Type: wire.ComponentButton, Title: t.create, Action: createAction},
	}})
	return &wire.View{Title: t.issues, State: encodedState, Sections: sections}, nil
}

// focusFilterSection builds the issue list quick filter. On UI version 2 and
// newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The
// all option uses the nonempty sentinel value "all"; clearing the filter uses
// the dedicated clear-focus-filter action id.
func focusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.focusAll},
		{"recent", t.focusRecent},
		{"discussed", t.focusDiscussed},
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

func (a *app) createView(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	c, _, _, _ := a.snapshot()
	token := ""
	if c != nil {
		token = c.token
	}
	st.ProjectName = clipText(redactedInline(st.ProjectName, token), maxProjectNameChars)
	if st.Mode == "review-create" {
		in := createArgs{ProjectID: st.ProjectID, Summary: st.Summary, Description: st.Description}
		if err := in.validate(); err != nil {
			return nil, err
		}
		bounded, encodedState := boundStateForView(st)
		headline := clipText(redactedInline(st.Summary, token), 1800)
		if headline == "" {
			headline = "…"
		}
		items := []wire.Component{{Type: wire.ComponentText, Text: headline}}
		if st.Description != "" {
			if desc := redactedMultiline(st.Description, token); desc != "" {
				items = append(items, capComponents(textComponents(clipText(desc, 60000)), max(1, wire.ItemsMost-len(items)-2))...)
			}
		}
		if bounded.Mode == "review-create" {
			confirmText := clipText(t.create+"\n"+redactedInline(st.Summary, token), wire.StringMost)
			items = append(items,
				wire.Component{Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "confirm-create", Confirm: confirmText}},
				wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "create"}},
			)
		} else {
			// The draft core cannot fit the page state: never mount actions
			// whose confirm/create flow would depend on a lost draft.
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		}
		return &wire.View{Title: t.review, State: encodedState, Sections: []wire.Section{{Title: t.create, Items: items}}}, nil
	}
	if err := validResourceID(st.ProjectID); err != nil {
		return nil, err
	}
	_, encodedState := boundStateForView(st)
	title := clipText(redactedInline(st.ProjectName, token), 1800)
	return &wire.View{Title: t.create, State: encodedState, Sections: []wire.Section{{Title: title, Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "project_id", Label: t.project, Value: clipText(st.ProjectID, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "summary", Label: t.summary, Value: clipText(st.Summary, wire.StringMost)},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description, Value: clipText(st.Description, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

func detailView(r *ext.UIRequest, st pageState, item issue, comments []comment) *wire.View {
	return detailViewWithToken(r, st, item, comments, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item issue, comments []comment, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	secretID := idContainsSecret(item.ID, token) || idContainsSecret(st.IssueID, token)
	if secretID {
		st = pageState{}
	}
	hasContent := hasMarkdownBriefContent(item)
	if !hasContent {
		st.ShowMarkdown = false
	}
	st, encodedState := boundStateForView(st)
	var md markdownBrief
	if st.ShowMarkdown && hasContent {
		md = buildMarkdownBrief(item, comments, t, token)
		if md.Text == "" {
			st.ShowMarkdown = false
			st, encodedState = boundStateForView(st)
		}
	}
	reporter := ""
	if item.Reporter != nil {
		reporter = redactedInline(item.Reporter.Name, token)
	}
	projectName := redactedInline(item.Project.Name, token)
	head := clipText(t.project+": "+projectName+" · "+t.reporter+": "+reporter, 1800)
	items := []wire.Component{{Type: wire.ComponentText, Text: head}}
	if hasContent && !secretID {
		mdTitle := t.showMarkdown
		if st.ShowMarkdown {
			mdTitle = t.hideMarkdown
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	title := clipText(strings.TrimSpace(redactedInline(item.IDReadable+" "+item.Summary, token)), 1800)
	if title == "" {
		title = clipText(redactedInline(item.ID, token), 1800)
	}
	if title == "" {
		title = clipText(t.issues, 1800)
	}
	v := &wire.View{Title: title, State: encodedState, Sections: []wire.Section{{Title: t.issues, Items: items}}}
	if st.ShowMarkdown && hasContent {
		mdItems := []wire.Component{markdownComponent(r, md.Text)}
		if md.Truncated {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(fmt.Sprintf(t.markdownTruncated, md.Shown, md.Total), 1800)})
		}
		if md.TitleClipped {
			mdItems = append(mdItems, wire.Component{Type: wire.ComponentText, Style: wire.TextStyleSecondary, Text: clipText(t.markdownTitleTruncated, 1800)})
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.markdownTitle, Items: mdItems})
	}
	if item.Description != "" {
		desc := redactedMultiline(item.Description, token)
		v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: capComponents(textComponents(clipText(desc, 60000)), maxDescriptionItems)})
	}
	budget := maxViewItems - viewItemCount(v)
	section := wire.Section{Title: t.comments}
	for _, comment := range comments {
		if comment.Deleted || comment.Text == "" {
			continue
		}
		author := "YouTrack user"
		if comment.Author != nil {
			if clean := redactedInline(comment.Author.Name, token); clean != "" {
				author = clean
			}
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(author, 1800), Style: wire.TextStyleSecondary})
		section.Items = append(section.Items, textComponents(clipText(redactedMultiline(comment.Text, token), 12000))...)
	}
	if budget > 0 {
		section.Items = capComponents(section.Items, budget)
	} else {
		section.Items = nil
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	v.Sections = append(v.Sections, section)
	return v
}

// markdownComponent draws the Markdown issue brief with ComponentCode on UI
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

// hasMarkdownBriefContent checks whether the issue has visible title or
// description text without building or redacting the full brief.
func hasMarkdownBriefContent(item issue) bool {
	return hasVisibleBriefText(item.Summary) || hasVisibleBriefText(item.Description)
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

// buildMarkdownBrief renders a copyable Markdown brief for one issue. The
// header, localized project/updated/status/comments labels, redacted
// description preserving line breaks and non-deleted comment summaries are
// normalized and redacted first; whole lines are included only while the text
// stays within maxMarkdownRunes characters and maxMarkdownBytes bytes.
func buildMarkdownBrief(item issue, comments []comment, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	idReadable := clipRunesBytes(redactedInline(item.IDReadable, token), 128, 256)
	if idReadable == "" {
		idReadable = clipRunesBytes(redactedInline(item.ID, token), 128, 256)
	}
	if idReadable == "" {
		idReadable = "unknown"
	}
	summary := redactedInline(item.Summary, token)
	description := redactedMultiline(item.Description, token)
	var w briefLineWriter
	headerTitle, titleClipped := clipMarkdownTitle(summary)
	header := fmt.Sprintf(t.markdownHeaderUntitled, idReadable)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, idReadable, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	projectName := redactedInline(item.Project.Name, token)
	projectShort := redactedInline(item.Project.ShortName, token)
	projectText := t.markdownNone
	switch {
	case projectName != "" && projectShort != "":
		projectText = projectName + " (" + projectShort + ")"
	case projectName != "":
		projectText = projectName
	case projectShort != "":
		projectText = projectShort
	}
	w.add(fmt.Sprintf(t.markdownProject, clipRunesBytes(projectText, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	updated := t.markdownNone
	if item.Updated > 0 {
		updated = issueTime(item.Updated)
	}
	w.add(fmt.Sprintf(t.markdownUpdated, updated))
	status := t.markdownOpen
	if item.Resolved != nil {
		status = t.markdownResolved
	}
	w.add(fmt.Sprintf(t.markdownStatus, status))
	commentCount := item.CommentsCount
	if commentCount < 0 {
		commentCount = 0
	}
	w.add(fmt.Sprintf(t.markdownComments, commentCount))
	if description != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(description)
	}
	var visible []comment
	for _, c := range comments {
		if c.Deleted || c.Text == "" || !hasVisibleBriefText(c.Text) {
			continue
		}
		visible = append(visible, c)
	}
	if len(visible) > 0 {
		w.add("")
		w.add(t.markdownCommentsSection)
		for _, c := range visible {
			author := "YouTrack user"
			if c.Author != nil {
				if clean := redactedInline(c.Author.Name, token); clean != "" {
					author = clean
				}
			}
			w.add("")
			w.add(fmt.Sprintf(t.markdownCommentBy, clipRunesBytes(author, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
			w.addLines(redactedMultiline(c.Text, token))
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
	// maxViewItems keeps the issue view within the hub's 300 component limit, whatever the comments hold.
	maxViewItems = 250
	// maxDescriptionItems leaves the comments room in it.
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
