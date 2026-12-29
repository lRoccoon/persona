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
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxDraftIDBytes reserves room for the "ui-approve:" / "ui-comment:" (11-byte)
	// request_id prefix so persisted UI write receipts never exceed maxRequestIDBytes.
	maxDraftIDBytes = maxRequestIDBytes - len("ui-approve:")
	maxListPages    = 5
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
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown review brief to
	// the view's per-string limit in both characters and bytes.
	maxMarkdownRunes      = 2000
	maxMarkdownBytes      = 2000
	maxMarkdownTitleRunes = 1800
	maxMarkdownTitleBytes = 1800
	maxMarkdownMetaRunes  = 200
	maxMarkdownMetaBytes  = 400
)

type pageState struct {
	Owner        string `json:"o,omitempty"`
	Repo         string `json:"r,omitempty"`
	Page         int    `json:"p,omitempty"`
	PRID         int64  `json:"i,omitempty"`
	Mode         string `json:"m,omitempty"`
	DraftID      string `json:"d,omitempty"`
	Body         string `json:"b,omitempty"`
	FocusFilter  string `json:"f,omitempty"`
	ShowMarkdown bool   `json:"x,omitempty"`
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
	return value == "" || value == "ready" || value == "draft"
}

func focusFilterValue(raw string) (string, bool) {
	switch raw {
	case "", "all":
		return "", true
	case "ready", "draft":
		return raw, true
	default:
		return "", false
	}
}

func focusFilterActionValue(raw string) (string, bool) {
	switch raw {
	case "all":
		return "", true
	case "ready", "draft":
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

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("invalid draft ID")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) || isLineBreakControl(r) {
			return errors.New("invalid draft ID")
		}
	}
	return nil
}

func cleanStateForMode(st pageState) pageState {
	switch st.Mode {
	case "", "list":
		st.PRID = 0
		st.DraftID = ""
		st.Body = ""
		st.ShowMarkdown = false
	case "detail":
		st.Body = ""
	case "comment", "review-comment":
		st.ShowMarkdown = false
	}
	return st
}

func readState(r *ext.UIRequest) (pageState, error) {
	if r == nil {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State == "" {
		return st, nil
	}
	if len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	if err := decodeStrictObject([]byte(r.State), wire.StateMost, &st); err != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if !validMode(st.Mode) || st.Page < 0 || st.Page > maxListPages || st.PRID < 0 || len([]rune(st.Body)) > maxCommentChars ||
		!validFocusFilterState(st.FocusFilter) || (st.ShowMarkdown && st.Mode != "detail") {
		return pageState{}, errors.New("invalid page state")
	}
	if (st.Owner != "" || st.Repo != "") && validRepo(st.Owner, st.Repo) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && validDraftID(st.DraftID) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Body != "" && !utf8.ValidString(st.Body) {
		return pageState{}, errors.New("invalid page state")
	}
	if len(ext.EncodeState(st)) > wire.StateMost {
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
// optional presentation and navigation fields in order (ShowMarkdown,
// FocusFilter, Page). Detail and comment states keep the user's core identity,
// pending Body and DraftID intact; only when even that core payload cannot fit
// does it fall back to the safe empty root state pageState{}.
func boundStateForView(st pageState) (pageState, string) {
	identityOK := func(c pageState) bool {
		switch c.Mode {
		case "", "list":
			return c.Owner == "" && c.Repo == "" || validRepo(c.Owner, c.Repo) == nil
		case "detail", "comment", "review-comment":
			return validRepo(c.Owner, c.Repo) == nil && c.PRID > 0 && (c.DraftID == "" || validDraftID(c.DraftID) == nil)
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
	noFocus := clean
	noFocus.FocusFilter = ""
	noPage := noFocus
	noPage.Page = 0
	switch st.Mode {
	case "", "list":
		minimal := pageState{Mode: st.Mode, Owner: st.Owner, Repo: st.Repo}
		if c, raw, ok := try(st, clean, noFocus, noPage, minimal); ok {
			return c, raw
		}
	case "detail":
		minimal := pageState{Mode: "detail", Owner: st.Owner, Repo: st.Repo, PRID: st.PRID, DraftID: st.DraftID}
		if c, raw, ok := try(st, clean, noFocus, noPage, minimal); ok {
			return c, raw
		}
	case "comment", "review-comment":
		core := pageState{Mode: st.Mode, Owner: st.Owner, Repo: st.Repo, PRID: st.PRID, DraftID: st.DraftID, Body: st.Body}
		if c, raw, ok := try(st, clean, noFocus, noPage, core); ok {
			return c, raw
		}
	}
	return pageState{}, ext.EncodeState(pageState{})
}

// encodePushState encodes a pushed page state within wire.StateMost, dropping
// display and cache fields before the core identity. It returns false when no
// state with the required identity fits so the caller can omit the push.
func encodePushState(st pageState) (string, bool) {
	clean := st
	clean.ShowMarkdown = false
	noFocus := clean
	noFocus.FocusFilter = ""
	noPage := noFocus
	noPage.Page = 0
	candidates := []pageState{st, clean, noFocus, noPage}
	for _, cand := range candidates {
		if raw, err := encodeViewState(cand); err == nil {
			return raw, true
		}
	}
	return "", false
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
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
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
		if st.Mode != "" && st.Mode != "list" {
			return nil, errors.New("detail is only available in the pull request list")
		}
		if validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository is required")
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.Action, detailActionPrefix), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid PR number")
		}
		st.PRID, st.Mode, st.DraftID, st.Body, st.ShowMarkdown = id, "detail", "", "", false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "scope":
		owner, repo := r.Values["owner"], r.Values["repo"]
		if q := strings.TrimSpace(r.Values["q"]); q != "" || (owner == "" && repo == "") {
			parts := strings.Split(q, "/")
			if len(parts) != 2 {
				return nil, errors.New("owner and repository must be single path segments")
			}
			owner, repo = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		}
		if err := validRepo(owner, repo); err != nil {
			return nil, err
		}
		st = pageState{Owner: owner, Repo: repo, Page: 1, Mode: "list"}
	case "more":
		if (st.Mode != "" && st.Mode != "list") || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("load more requires an open pull request list")
		}
		if st.Page < 1 {
			st.Page = 1
		}
		if st.Page >= maxListPages {
			return nil, errors.New("pull request list reached the page limit")
		}
		st.Page++
		st.Mode = "list"
		st.ShowMarkdown = false
		st = cleanStateForMode(st)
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
		if validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository is required")
		}
		id, err := strconv.ParseInt(r.Values["id"], 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid PR number")
		}
		st.PRID, st.Mode, st.DraftID, st.Body, st.ShowMarkdown = id, "detail", "", "", false
	case "back":
		st = pageState{Owner: st.Owner, Repo: st.Repo, Page: st.Page, Mode: "list", FocusFilter: st.FocusFilter}
	case "markdown", "md":
		if st.Mode != "detail" || st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("pull request detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "approve":
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "detail" || bounded.PRID <= 0 || validRepo(bounded.Owner, bounded.Repo) != nil || validDraftID(bounded.DraftID) != nil {
			return nil, errors.New("PR and draft are required")
		}
		st = bounded
		raw, err := json.Marshal(approveArgs{Owner: st.Owner, Repo: st.Repo, Number: st.PRID})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-approve:"+st.DraftID, "gitea_approve", raw)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{Toast: out.Text, Pop: true}, nil
	case "comment":
		if st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if st.Mode == "review-comment" {
			st.Mode = "comment"
			if validDraftID(st.DraftID) != nil {
				st.DraftID = randomID()
			}
		} else {
			st.Mode, st.DraftID, st.Body = "comment", randomID(), ""
		}
		st.ShowMarkdown = false
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "comment" {
			return nil, errors.New("comment draft exceeds page state limit")
		}
		st = bounded
	case "review-comment":
		if st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if err := validComment(r.Values["body"]); err != nil {
			return nil, err
		}
		if st.DraftID == "" {
			st.DraftID = randomID()
		} else if err := validDraftID(st.DraftID); err != nil {
			return nil, err
		}
		st.Body, st.Mode, st.ShowMarkdown = r.Values["body"], "review-comment", false
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-comment" {
			return nil, errors.New("comment draft exceeds page state limit")
		}
		st = bounded
	case "confirm-comment":
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-comment" || bounded.PRID <= 0 || validRepo(bounded.Owner, bounded.Repo) != nil {
			if st.Mode == "review-comment" {
				return nil, errors.New("comment draft exceeds page state limit")
			}
			return nil, errors.New("repository and PR number are required")
		}
		if err := validDraftID(bounded.DraftID); err != nil {
			return nil, errors.New("missing draft ID")
		}
		if err := validComment(bounded.Body); err != nil {
			return nil, err
		}
		st = bounded
		raw, err := json.Marshal(commentArgs{Owner: st.Owner, Repo: st.Repo, Number: st.PRID, Body: st.Body})
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, "ui-comment:"+st.DraftID, "gitea_comment", raw)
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

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if r == nil {
		r = &ext.UIRequest{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t := textsFor(r.Locale)
	cli, _, _ := a.snapshot()
	if cli == nil || cli.base == "" || cli.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	token := cli.token
	switch st.Mode {
	case "detail", "comment", "review-comment":
		if st.PRID <= 0 || validRepo(st.Owner, st.Repo) != nil {
			return nil, errors.New("repository and PR number are required")
		}
		if st.Mode == "comment" {
			return commentView(r, st, token)
		}
		if st.Mode == "review-comment" {
			return reviewCommentView(r, st, token)
		}
		item, err := cli.pullRequest(ctx, st.Owner, st.Repo, st.PRID)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		comments, err := cli.comments(ctx, st.Owner, st.Repo, st.PRID)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		st = cleanStateForMode(st)
		st.DraftID = randomID()
		return detailViewWithToken(r, st, item, comments, token), nil
	}
	if st.Mode != "" && st.Mode != "list" {
		return nil, errors.New("invalid review view")
	}
	st = cleanStateForMode(st)
	if st.Owner == "" && st.Repo == "" {
		_, encoded := boundStateForView(st)
		return &wire.View{
			Title:    t.reviews,
			State:    encoded,
			Search:   &wire.Search{Placeholder: "owner/repo", Value: "", Action: wire.Action{ID: "scope"}},
			Sections: []wire.Section{{Title: t.open, Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.chooseRepo}}}},
		}, nil
	}
	if err := validRepo(st.Owner, st.Repo); err != nil {
		return nil, err
	}
	if st.Page < 1 {
		st.Page = 1
	}
	if st.Page > maxListPages {
		st.Page = maxListPages
	}
	items, more, truncated, err := a.collectPullRequests(ctx, cli, st.Owner, st.Repo, st.Page)
	a.recordFor(cli, err)
	if err != nil {
		return nil, err
	}
	loaded := make([]pullRequest, 0, min(len(items), maxViewRecords))
	seen := map[int64]bool{}
	for _, item := range items {
		if item.Number <= 0 || redactedInline(item.Title, token) == "" || seen[item.Number] {
			continue
		}
		seen[item.Number] = true
		loaded = append(loaded, item)
	}
	st, encodedState := boundStateForView(st)
	section := wire.Section{Title: t.open}
	matched := 0
	for _, item := range loaded {
		if !focusPRMatchesPageFilter(item, st.FocusFilter) {
			continue
		}
		matched++
		if len(section.Items) >= maxViewRecords {
			break
		}
		title := redactedInline(item.Title, token)
		subtitle := redactedInline(item.User.FullName, token) + " · " + redactedInline(item.Head.Ref, token)
		numberLabel := strconv.FormatInt(item.Number, 10)
		displayNumber := numberLabel
		if idContainsSecret(numberLabel, token) {
			displayNumber = redactedInline(numberLabel, token)
		}
		act := detailRowAction(r, numberLabel)
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      boundedKey("pr-", keyIDFor(numberLabel, token)),
			Title:    clipText(fmt.Sprintf("#%s %s", displayNumber, title), 1800),
			Subtitle: clipText(subtitle, 1800),
			Action:   &act,
		})
	}
	shown := len(section.Items)
	if shown == 0 {
		emptyTitle := t.noPRs
		if st.FocusFilter != "" {
			emptyTitle = t.noFocusMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if st.FocusFilter != "" && matched == 0 && (more || truncated) {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(t.noFocusMatchesMorePages, 1800), Style: wire.TextStyleSecondary})
	}
	if truncated && st.FocusFilter != "" {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(fmt.Sprintf(t.filteredTruncated, len(loaded)), 1800), Style: wire.TextStyleSecondary})
	}
	if more && st.Page < maxListPages {
		next := st
		next.Page++
		if _, err := encodeViewState(next); err == nil {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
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
	searchValue := clipText(redactedInline(st.Owner, token)+"/"+redactedInline(st.Repo, token), wire.StringMost)
	v := &wire.View{Title: t.reviews, State: encodedState, Search: &wire.Search{Placeholder: "owner/repo", Value: searchValue, Action: wire.Action{ID: "scope"}}, Sections: sections}
	return v, nil
}

const maxViewRecords = 250

// collectPullRequests reads page 1 through current so that Load more answers the whole list, longer. It stops at
// maxViewRecords to keep the view within the SDK's component limit, and reports whether another page can be loaded
// and whether the loaded window hit the cap while the last page was full.
func (a *app) collectPullRequests(ctx context.Context, cli *client, owner, repo string, current int) ([]pullRequest, bool, bool, error) {
	if current > maxListPages {
		current = maxListPages
	}
	var out []pullRequest
	last := 0
	for page := 1; page <= current && len(out) < maxViewRecords; page++ {
		batch, err := cli.pullRequests(ctx, owner, repo, page)
		if err != nil {
			return nil, false, false, err
		}
		last = len(batch)
		out = append(out, batch...)
		if last < 50 {
			break
		}
	}
	if len(out) > maxViewRecords {
		out = out[:maxViewRecords]
	}
	more := last == 50 && len(out) < maxViewRecords
	truncated := len(out) >= maxViewRecords && last == 50
	return out, more, truncated, nil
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

// focusFilterSection builds the pull request list quick filter. On UI version 2
// and newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The all
// option uses the nonempty sentinel value "all"; clearing the filter uses the
// dedicated clear-focus-filter action id.
func focusFilterSection(r *ext.UIRequest, t *texts, active string, matched int) *wire.Section {
	options := []struct{ value, title string }{
		{"all", t.focusAll},
		{"ready", t.focusReady},
		{"draft", t.focusDraft},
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

func detailView(r *ext.UIRequest, st pageState, item pullRequest, comments []comment) *wire.View {
	return detailViewWithToken(r, st, item, comments, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item pullRequest, comments []comment, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	secretID := idContainsSecret(strconv.FormatInt(item.ID, 10), token) ||
		idContainsSecret(strconv.FormatInt(item.Number, 10), token) ||
		idContainsSecret(strconv.FormatInt(st.PRID, 10), token) ||
		idContainsSecret(st.Owner, token) || idContainsSecret(st.Repo, token)
	if secretID {
		st = pageState{}
	}
	hasContent := hasMarkdownBriefContent(item, comments)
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
	number := item.Number
	if number <= 0 {
		number = st.PRID
	}
	cleanTitle := redactedInline(item.Title, token)
	var items []wire.Component
	if title := clipText(cleanTitle, 1800); title != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: title})
	}
	authorLine := t.author + ": " + redactedInline(item.User.FullName, token) + " · " + redactedInline(item.Head.Ref, token) + " → " + redactedInline(item.Base.Ref, token)
	items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(authorLine, 1800)})
	if link := safePRLink(item.HTMLURL); link != "" && !idContainsSecret(item.HTMLURL, token) {
		items = append(items, wire.Component{Type: wire.ComponentLink, Title: t.openPR, URL: link})
	}
	if !secretID && st.Mode == "detail" && st.PRID > 0 && validRepo(st.Owner, st.Repo) == nil {
		confirmText := t.approve
		if cleanTitle != "" {
			confirmText = t.approve + "\n" + cleanTitle
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.approve, Action: &wire.Action{ID: "approve", Confirm: clipText(confirmText, wire.StringMost)}})
		commentAction := &wire.Action{ID: "comment"}
		pushState := pageState{Owner: st.Owner, Repo: st.Repo, Page: st.Page, PRID: st.PRID, Mode: "comment", DraftID: randomID(), FocusFilter: st.FocusFilter}
		if raw, ok := encodePushState(pushState); ok {
			commentAction = &wire.Action{ID: "comment", Push: &wire.Push{Title: t.comment, State: raw}}
		}
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.comment, Action: commentAction})
		if hasContent {
			mdTitle := t.showMarkdown
			if st.ShowMarkdown {
				mdTitle = t.hideMarkdown
			}
			items = append(items, wire.Component{Type: wire.ComponentButton, Title: mdTitle, Action: &wire.Action{ID: "markdown"}})
		}
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
	viewTitle := fmt.Sprintf("PR #%d", number)
	if secretID {
		viewTitle = t.reviews
	}
	v := &wire.View{Title: viewTitle, State: encodedState, Sections: []wire.Section{{Title: t.reviews, Items: items}}}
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
	if body := redactedMultiline(item.Body, token); body != "" {
		v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: capComponents(textComponents(clipText(body, 60000)), maxDescriptionItems)})
	}
	budget := maxViewItems - viewItemCount(v)
	section := wire.Section{Title: t.comments}
	if budget > 0 {
		for _, c := range comments {
			body := redactedMultiline(c.Body, token)
			if body == "" {
				continue
			}
			header := redactedInline(c.User.FullName, token) + " (@" + redactedInline(c.User.Login, token) + ")"
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(header, 1800), Style: wire.TextStyleSecondary})
			section.Items = append(section.Items, textComponents(clipText(body, 12000))...)
			if len(section.Items) > budget {
				break
			}
		}
		section.Items = capComponents(section.Items, budget)
	}
	if len(section.Items) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: t.noComments, Style: wire.TextStyleSecondary})
	}
	v.Sections = append(v.Sections, section)
	return v
}

const (
	// maxViewItems keeps the pull request view within the hub's 300 component limit, whatever the comments hold.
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
func hasMarkdownBriefContent(item pullRequest, comments []comment) bool {
	if hasVisibleBriefText(item.Title) || hasVisibleBriefText(item.Body) {
		return true
	}
	for _, c := range comments {
		if hasVisibleBriefText(c.Body) {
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
// request. The header, localized status, draft, branch, author, reviewer and
// updated labels, redacted description preserving line breaks and non-empty
// comment summaries are normalized and redacted first; whole lines are
// included only while the text stays within maxMarkdownRunes characters and
// maxMarkdownBytes bytes. Title clipping at 1800 characters and bytes is
// reported separately from whole-line truncation.
func buildMarkdownBrief(item pullRequest, comments []comment, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item, comments) {
		return markdownBrief{}
	}
	number := item.Number
	var w briefLineWriter
	title := redactedInline(item.Title, token)
	headerTitle, titleClipped := clipMarkdownTitle(title)
	header := fmt.Sprintf(t.markdownHeaderUntitled, number)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, number, headerTitle)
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
	draft := t.markdownNo
	if prIsDraft(item) {
		draft = t.markdownYes
	}
	w.add(fmt.Sprintf(t.markdownDraft, draft))
	head := redactedInline(item.Head.Ref, token)
	if head == "" {
		head = t.markdownNone
	}
	base := redactedInline(item.Base.Ref, token)
	if base == "" {
		base = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownBranches, clipRunesBytes(head, maxMarkdownMetaRunes, maxMarkdownMetaBytes), clipRunesBytes(base, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	author := focusUserLabel(item.User, token)
	if author == "" {
		author = t.markdownNone
	}
	w.add(fmt.Sprintf(t.markdownAuthor, clipRunesBytes(author, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	reviewers := make([]string, 0, len(item.RequestedReviewers))
	for _, u := range item.RequestedReviewers {
		if label := focusUserLabel(u, token); label != "" {
			reviewers = append(reviewers, label)
		}
	}
	reviewerText := t.markdownNone
	if len(reviewers) > 0 {
		reviewerText = strings.Join(reviewers, ", ")
	}
	w.add(fmt.Sprintf(t.markdownReviewers, clipRunesBytes(reviewerText, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
	updated := t.markdownNone
	for _, raw := range []string{item.UpdatedAt, item.CreatedAt} {
		if cleaned := redactedInline(raw, token); cleaned != "" {
			updated = clipRunesBytes(cleaned, maxMarkdownMetaRunes, maxMarkdownMetaBytes)
			break
		}
	}
	w.add(fmt.Sprintf(t.markdownUpdated, updated))
	if desc := redactedMultiline(item.Body, token); desc != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(desc)
	}
	visible := make([]comment, 0, len(comments))
	for _, c := range comments {
		if c.Body == "" || !hasVisibleBriefText(c.Body) {
			continue
		}
		visible = append(visible, c)
	}
	if len(visible) > 0 {
		w.add("")
		w.add(t.markdownCommentsSection)
		for _, c := range visible {
			author := focusUserLabel(c.User, token)
			if author == "" {
				author = t.markdownNone
			}
			w.add("")
			w.add(fmt.Sprintf(t.markdownCommentBy, clipRunesBytes(author, maxMarkdownMetaRunes, maxMarkdownMetaBytes)))
			w.addLines(redactedMultiline(c.Body, token))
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

func commentView(r *ext.UIRequest, st pageState, token string) (*wire.View, error) {
	bounded, encoded := boundStateForView(st)
	if bounded.Mode != "comment" {
		return nil, errors.New("comment draft exceeds page state limit")
	}
	st = bounded
	t := textsFor(r.Locale)
	return &wire.View{Title: t.comment, State: encoded, Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentField, Kind: "text", Name: "body", Label: t.body, Value: clipText(st.Body, wire.StringMost)},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-comment", Submit: true}},
		{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}},
	}}}}, nil
}

func reviewCommentView(r *ext.UIRequest, st pageState, token string) (*wire.View, error) {
	if err := validComment(st.Body); err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	bounded, encoded := boundStateForView(st)
	if bounded.Mode != "review-comment" {
		// The draft core cannot fit the page state: never mount confirm or
		// back-to-draft actions whose flow would depend on a lost draft.
		items := capComponents(textComponents(clipText(redactedMultiline(st.Body, token), 60000)), max(1, wire.ItemsMost-1))
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "back"}})
		return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.review, Items: items}}}, nil
	}
	st = bounded
	items := capComponents(textComponents(clipText(redactedMultiline(st.Body, token), 60000)), max(1, wire.ItemsMost-2))
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.save, Action: &wire.Action{ID: "confirm-comment", Confirm: clipText(t.save+"\n"+fmt.Sprintf("PR #%d", st.PRID), wire.StringMost)}}, wire.Component{Type: wire.ComponentButton, Title: t.back, Action: &wire.Action{ID: "comment"}})
	return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Title: t.review, Items: items}}}, nil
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
