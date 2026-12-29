package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageState struct {
	Query        string     `json:"q,omitempty"`
	Token        string     `json:"t,omitempty"`
	History      []string   `json:"h,omitempty"`
	IssueKey     string     `json:"k,omitempty"`
	Mode         string     `json:"m,omitempty"`
	DraftID      string     `json:"d,omitempty"`
	Create       createArgs `json:"c,omitempty"`
	Focus        string     `json:"f,omitempty"`
	ShowMarkdown bool       `json:"x,omitempty"`
}

const (
	maxQueryChars   = 200
	uiCreatePrefix  = "ui-create:"
	maxDraftIDBytes = maxRequestIDBytes - len(uiCreatePrefix)

	// focusFilterActionPrefix and detailActionPrefix carry values in action ids
	// for apps before UI version 4, which drop Action.Values.
	focusFilterActionPrefix  = "focus-filter:"
	detailActionPrefix       = "detail:"
	maxActionIDRunes         = 128
	minActionValuesUIVersion = 4
	// minSegmentedUIVersion and minCodeUIVersion are the first UI versions that
	// know the segmented and code components.
	minSegmentedUIVersion  = 2
	minCodeUIVersion       = 4
	maxSegmentedTitleRunes = 12
	// maxMarkdownRunes and maxMarkdownBytes bound the Markdown issue brief to
	// the view's per-string limit in both characters and bytes.
	maxMarkdownRunes        = 2000
	maxMarkdownBytes        = 2000
	maxMarkdownTitleRunes   = 1800
	maxMarkdownTitleBytes   = 1800
	maxMarkdownNameRunes    = 200
	maxMarkdownNameBytes    = 400
	maxMarkdownUpdatedRunes = 200
	maxMarkdownUpdatedBytes = 400
)

func validMode(mode string) bool {
	switch mode {
	case "", "list", "detail", "create", "review", "review-create":
		return true
	default:
		return false
	}
}

func validDraftID(id string) bool {
	return id != "" && len(id) <= maxDraftIDBytes && validRequestID(uiCreatePrefix+id) == nil
}

func boundedKey(prefix, id string) string {
	key := prefix + id
	if len(key) <= 128 && utf8.RuneCountInString(key) <= 128 {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "k-" + hex.EncodeToString(sum[:16])
}

func idContainsSecret(id, token string) bool {
	return id != "" && redactedInline(id, token) != id
}

// keyIDFor keeps ordinary IDs stable in component keys while hashing any ID
// that would otherwise echo a known secret into the view JSON.
func keyIDFor(id, token string) string {
	if !idContainsSecret(id, token) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "h-" + hex.EncodeToString(sum[:16])
}

// stateForMode keeps only the fields each page mode needs, so optional
// navigation and presentation fields never crowd out the core state.
func stateForMode(st pageState) pageState {
	switch st.Mode {
	case "", "list":
		return pageState{Mode: st.Mode, Query: st.Query, Token: st.Token, History: st.History, Focus: st.Focus}
	case "detail":
		return pageState{
			Mode:         "detail",
			Query:        st.Query,
			Token:        st.Token,
			History:      st.History,
			IssueKey:     st.IssueKey,
			Focus:        st.Focus,
			ShowMarkdown: st.ShowMarkdown,
		}
	case "create":
		return pageState{Mode: "create", DraftID: st.DraftID, Focus: st.Focus}
	case "review", "review-create":
		return pageState{Mode: "review-create", DraftID: st.DraftID, Create: st.Create, Focus: st.Focus}
	default:
		return pageState{}
	}
}

// stateSafeForMode reports whether a state carries the fields its mode
// requires, so a degraded state never renders a detail view without its issue
// key, a create view without its draft ID or a review view without a valid
// draft.
func stateSafeForMode(st pageState) bool {
	if !validMode(st.Mode) {
		return false
	}
	switch st.Focus {
	case "", "recent", "stale":
	default:
		return false
	}
	if utf8.RuneCountInString(st.Query) > maxQueryChars || hasControlOrBiDi(st.Query) {
		return false
	}
	if validPageToken(st.Token) != nil || utf8.RuneCountInString(st.Token) > wire.StringMost {
		return false
	}
	if len(st.History) >= maxViewPages {
		return false
	}
	if len(st.History) > 0 && st.Token == "" {
		return false
	}
	seenTokens := make(map[string]struct{}, len(st.History)+1)
	for _, h := range st.History {
		if validPageToken(h) != nil || utf8.RuneCountInString(h) > wire.StringMost {
			return false
		}
		if _, dup := seenTokens[h]; dup {
			return false
		}
		seenTokens[h] = struct{}{}
	}
	if st.Token != "" {
		if _, dup := seenTokens[st.Token]; dup {
			return false
		}
	}
	switch st.Mode {
	case "", "list":
		return true
	case "detail":
		return validKey(st.IssueKey) == nil
	case "create":
		return validDraftID(st.DraftID)
	case "review", "review-create":
		return validDraftID(st.DraftID) && st.Create.validate() == nil
	default:
		return false
	}
}

// boundStateForView degrades a page state through a safe chain until it fits
// wire.StateMost. Optional presentation and navigation fields are dropped
// first (ShowMarkdown, Focus, Query, History, Token); core identity and draft
// payloads are never stripped, and a state that still cannot fit falls back to
// the safe root list state.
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
	c.ShowMarkdown = false
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.Focus = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.Query = ""
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.History = nil
	if c, raw, ok := try(c); ok {
		return c, raw
	}
	c.Token = ""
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
	if r == nil || len(r.State) > wire.StateMost {
		return pageState{}, errors.New("invalid page state")
	}
	var st pageState
	if r.State != "" {
		if err := decodeStrictStruct([]byte(r.State), &st, "invalid page state"); err != nil {
			return pageState{}, errors.New("invalid page state")
		}
	}
	if !validMode(st.Mode) ||
		utf8.RuneCountInString(st.Query) > maxQueryChars ||
		hasControlOrBiDi(st.Query) ||
		validPageToken(st.Token) != nil ||
		utf8.RuneCountInString(st.Token) > wire.StringMost ||
		len(st.History) >= maxViewPages {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Focus {
	case "", "recent", "stale":
	default:
		return pageState{}, errors.New("invalid page state")
	}
	if st.ShowMarkdown && st.Mode != "detail" {
		return pageState{}, errors.New("invalid page state")
	}
	if st.IssueKey != "" && validKey(st.IssueKey) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.Mode == "detail" && validKey(st.IssueKey) != nil {
		return pageState{}, errors.New("invalid page state")
	}
	if st.DraftID != "" && !validDraftID(st.DraftID) {
		return pageState{}, errors.New("invalid page state")
	}
	if len(st.History) > 0 && st.Token == "" {
		return pageState{}, errors.New("invalid page state")
	}
	seenTokens := make(map[string]struct{}, len(st.History)+1)
	for _, h := range st.History {
		if validPageToken(h) != nil || utf8.RuneCountInString(h) > wire.StringMost {
			return pageState{}, errors.New("invalid page state")
		}
		if _, dup := seenTokens[h]; dup {
			return pageState{}, errors.New("invalid page state")
		}
		seenTokens[h] = struct{}{}
	}
	if st.Token != "" {
		if _, dup := seenTokens[st.Token]; dup {
			return pageState{}, errors.New("invalid page state")
		}
	}
	return st, nil
}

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

func inListView(st pageState) bool {
	return st.Mode == "" || st.Mode == "list"
}

// detailRowAction builds the row action that opens an issue. Apps before UI
// version 4 drop Action.Values, so the issue key travels in a detail:<key>
// action id while it fits the action id limit.
func detailRowAction(r *ext.UIRequest, key string) wire.Action {
	act := wire.Action{ID: "detail", Values: map[string]string{"id": key}}
	if r != nil && r.UIVersion < minActionValuesUIVersion && utf8.RuneCountInString(detailActionPrefix+key) <= maxActionIDRunes {
		act.ID = detailActionPrefix + key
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
		return nil, errors.New("missing UI request")
	}
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(r.Action, focusFilterActionPrefix) && r.Action != "focus-filter" {
		if !inListView(st) {
			return nil, errors.New("focus filter is only available in the issue list")
		}
		filter, ok := focusFilterActionValue(strings.TrimPrefix(r.Action, focusFilterActionPrefix))
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.Mode, st.Focus, st.ShowMarkdown = "list", filter, false
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	if strings.HasPrefix(r.Action, detailActionPrefix) && r.Action != "detail" {
		if !inListView(st) {
			return nil, errors.New("detail is only available in the issue list")
		}
		key := strings.TrimPrefix(r.Action, detailActionPrefix)
		if validKey(key) != nil {
			return nil, errors.New("invalid Jira issue key")
		}
		st = pageState{
			Query:    st.Query,
			Token:    st.Token,
			History:  st.History,
			IssueKey: key,
			Mode:     "detail",
			Focus:    st.Focus,
		}
		v, err := a.page(ctx, r, st)
		if err != nil {
			return nil, err
		}
		return &wire.ActionResult{View: v}, nil
	}
	switch r.Action {
	case "search":
		q := clipText(r.Values["q"], maxQueryChars)
		if hasControlOrBiDi(q) {
			return nil, errors.New("invalid search query")
		}
		st = pageState{Query: q, Mode: "list", Focus: st.Focus}
	case "focus-filter":
		if !inListView(st) {
			return nil, errors.New("focus filter is only available in the issue list")
		}
		filter, ok := focusFilterValue(r.Values["focus"])
		if !ok {
			return nil, errors.New("invalid focus filter")
		}
		st.Mode, st.Focus, st.ShowMarkdown = "list", filter, false
	case "clear-focus-filter":
		if !inListView(st) {
			return nil, errors.New("focus filter is only available in the issue list")
		}
		st.Mode, st.Focus, st.ShowMarkdown = "list", "", false
	case "markdown":
		if st.Mode != "detail" || validKey(st.IssueKey) != nil {
			return nil, errors.New("issue detail is required")
		}
		st.ShowMarkdown = !st.ShowMarkdown
	case "more":
		token := r.Values["token"]
		if token == "" || validPageToken(token) != nil || token == st.Token || slices.Contains(st.History, token) || utf8.RuneCountInString(token) > wire.StringMost {
			return nil, errors.New("invalid page token")
		}
		st = pageState{
			Query:   st.Query,
			History: append(slices.Clone(st.History), st.Token),
			Token:   token,
			Mode:    "list",
			Focus:   st.Focus,
		}
		if len(st.History) >= maxViewPages || len(ext.EncodeState(st)) > wire.StateMost {
			return nil, errors.New("pagination state exceeds page limit")
		}
	case "detail":
		if err := validKey(r.Values["id"]); err != nil {
			return nil, err
		}
		st = pageState{
			Query:    st.Query,
			Token:    st.Token,
			History:  st.History,
			IssueKey: r.Values["id"],
			Mode:     "detail",
			Focus:    st.Focus,
		}
	case "back":
		st = pageState{
			Query:   st.Query,
			Token:   st.Token,
			History: st.History,
			Mode:    "list",
			Focus:   st.Focus,
		}
	case "create":
		st = pageState{Mode: "create", DraftID: randomID(), Focus: st.Focus}
	case "review-create":
		draftID := st.DraftID
		if !validDraftID(draftID) {
			draftID = randomID()
		}
		in := createArgs{ProjectID: r.Values["project_id"], IssueTypeID: r.Values["issuetype_id"], Summary: r.Values["summary"], Description: r.Values["description"]}
		if err := in.validate(); err != nil {
			return nil, err
		}
		st = pageState{Mode: "review-create", DraftID: draftID, Create: in, Focus: st.Focus}
		bounded, _ := boundStateForView(st)
		if bounded.Mode != "review-create" {
			return nil, errors.New("issue draft exceeds page state limit")
		}
		st = bounded
	case "confirm-create":
		if !validDraftID(st.DraftID) {
			return nil, errors.New("the create form expired")
		}
		raw, err := json.Marshal(st.Create)
		if err != nil {
			return nil, err
		}
		out, err := a.doAction(ctx, uiCreatePrefix+st.DraftID, "jira_create", raw)
		if err != nil {
			return nil, err
		}
		toast, _ := out["text"].(string)
		return &wire.ActionResult{Toast: clipText(toast, wire.StringMost), Pop: true}, nil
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
	cli, _, _ := a.snapshot()
	token := clientToken(cli)
	if cli == nil || cli.base == "" || cli.token == "" {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: t.missingConfig}}}}}, nil
	}
	if st.Mode == "create" {
		return a.createView(ctx, cli, r, st)
	}
	if st.Mode == "review" || st.Mode == "review-create" {
		return a.reviewCreateView(ctx, r, st)
	}
	if st.Mode == "detail" {
		if err := validKey(st.IssueKey); err != nil {
			return nil, err
		}
		item, err := cli.issue(ctx, st.IssueKey)
		a.recordFor(cli, err)
		if err != nil {
			return nil, err
		}
		return detailViewWithToken(r, st, item, token), nil
	}
	if st.Mode != "" && st.Mode != "list" {
		return nil, errors.New("invalid issue view")
	}
	issues, next, err := a.collectIssues(ctx, cli, st)
	a.recordFor(cli, err)
	if err != nil {
		return nil, err
	}
	return a.listView(r, st, issues, next, token), nil
}

const (
	maxViewIssues = 250
	maxViewPages  = 10
)

// collectIssues reads the pages the view has gone through, the tokens in History and then Token, so that Load more
// answers the whole list, longer. It stops at maxViewIssues to keep the view within the SDK's component limit, and
// returns a next token only while another page can be loaded. An issue that moved between two reads (the query orders
// by update time) is listed once.
func (a *app) collectIssues(ctx context.Context, cli *client, st pageState) ([]issue, string, error) {
	var out []issue
	seen := map[string]bool{}
	next := ""
	for _, token := range append(slices.Clone(st.History), st.Token) {
		if len(out) >= maxViewIssues {
			break
		}
		batch, err := cli.search(ctx, token)
		if err != nil {
			return nil, "", err
		}
		for _, item := range batch.Issues {
			if !seen[item.Key] {
				seen[item.Key] = true
				out = append(out, item)
			}
		}
		next = batch.next()
	}
	if len(out) > maxViewIssues {
		out = out[:maxViewIssues]
	}
	if len(out) >= maxViewIssues || len(st.History)+1 >= maxViewPages {
		next = ""
	}
	return out, next, nil
}

func (a *app) listView(r *ext.UIRequest, st pageState, issues []issue, next, token string) *wire.View {
	t := textsFor(r.Locale)
	now := a.nowTime()
	st, encoded := boundStateForView(st)
	_, pushState := boundStateForView(pageState{Mode: "create", DraftID: randomID(), Focus: st.Focus})
	section := wire.Section{Title: t.recent, Items: []wire.Component{{
		Type: wire.ComponentButton, Title: t.create, Action: &wire.Action{ID: "create", Push: &wire.Push{State: pushState, Title: t.create}},
	}}}
	loaded, matched := 0, 0
	for _, item := range issues {
		if strings.TrimSpace(item.Key) == "" {
			continue
		}
		loaded++
		if st.Query != "" && !strings.Contains(strings.ToLower(item.Fields.Summary+" "+item.Key), strings.ToLower(st.Query)) {
			continue
		}
		if !issueMatchesPageFocusFilter(focusIssueInfo(item), st.Focus, now) {
			continue
		}
		matched++
		title := clipText(redactedInline(strings.TrimSpace(item.Key+" "+item.Fields.Summary), token), 1800)
		if title == "" {
			title = clipText(redactedInline(strings.TrimSpace(item.Key), token), 1800)
		}
		subtitle := clipText(redactedInline(item.Fields.Project.Key, token)+" · "+redactedInline(item.Fields.Status.Name, token), 1800)
		row := wire.Component{Type: wire.ComponentRow, Key: boundedKey("issue-", keyIDFor(item.Key, token)), Title: title, Subtitle: subtitle}
		if validKey(item.Key) == nil && !idContainsSecret(item.Key, token) {
			act := detailRowAction(r, item.Key)
			row.Action = &act
		}
		section.Items = append(section.Items, row)
	}
	if len(section.Items) == 1 {
		emptyTitle := t.noIssues
		if st.Focus != "" {
			emptyTitle = t.noFocusMatches
		}
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentEmpty, Title: emptyTitle})
	}
	if st.Focus != "" && matched == 0 && next != "" {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(t.noFocusMatchesMorePages, 1800), Style: wire.TextStyleSecondary})
	}
	if next != "" && validPageToken(next) == nil && next != st.Token && !slices.Contains(st.History, next) && utf8.RuneCountInString(next) <= wire.StringMost {
		nextState := pageState{
			Query:   st.Query,
			History: append(slices.Clone(st.History), st.Token),
			Token:   next,
			Mode:    "list",
			Focus:   st.Focus,
		}
		if len(nextState.History) < maxViewPages && len(ext.EncodeState(nextState)) <= wire.StateMost {
			section.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more", Values: map[string]string{"token": next}}}
		}
	}
	sections := []wire.Section{section}
	if filterSection := focusFilterSection(r, t, st.Focus, matched); filterSection != nil {
		sections = append(sections, *filterSection)
	}
	if len(issues) >= maxViewIssues {
		text := t.limited
		if st.Focus != "" || st.Query != "" {
			text = fmt.Sprintf(t.filteredTruncated, loaded)
		}
		sections = append(sections, wire.Section{Items: []wire.Component{{
			Type: wire.ComponentText, Text: clipText(text, 1800), Style: wire.TextStyleSecondary,
		}}})
	}
	return &wire.View{
		Title:    t.issues,
		State:    encoded,
		Search:   &wire.Search{Placeholder: t.search, Value: clipText(redactedInline(st.Query, token), maxQueryChars), Action: wire.Action{ID: "search"}},
		Sections: sections,
	}
}

// focusFilterSection builds the issue list quick filter. On UI version 2 and
// newer it uses one segmented control when every choice title fits the
// 12-character limit; older apps and longer titles get buttons instead. The
// "all" choice uses the non-empty "all" sentinel value. Clearing the filter
// uses the dedicated clear-focus-filter action id.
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

// httpsLink reports whether a link component can carry raw: the view check refuses the whole view for any other.
func httpsLink(raw string) bool {
	if raw == "" || !strings.HasPrefix(raw, "https://") || utf8.RuneCountInString(raw) > wire.StringMost {
		return false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return false
		}
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Opaque == "" && u.Hostname() != "" && u.User == nil && wire.CheckHTTPS(raw, "link") == nil
}

// safeIssueLink redacts the browse link before it enters a view and refuses
// any link that would no longer be a clean HTTPS link after redaction.
func safeIssueLink(raw, token string) string {
	if !httpsLink(raw) {
		return ""
	}
	clean := redactedInline(raw, token)
	if clean != raw {
		if !httpsLink(clean) {
			return ""
		}
		return clean
	}
	return raw
}

func detailView(r *ext.UIRequest, st pageState, item issue) *wire.View {
	return detailViewWithToken(r, st, item, "")
}

func detailViewWithToken(r *ext.UIRequest, st pageState, item issue, token string) *wire.View {
	locale := ""
	if r != nil {
		locale = r.Locale
	}
	t := textsFor(locale)
	secretKey := idContainsSecret(item.Key, token) || idContainsSecret(st.IssueKey, token)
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
	var items []wire.Component
	if summary := clipText(redactedInline(item.Fields.Summary, token), 1800); summary != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: summary})
	}
	items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.project+": "+redactedInline(item.Fields.Project.Name, token)+" · "+t.status+": "+redactedInline(item.Fields.Status.Name, token), 1800)})
	if item.Fields.Assignee != nil {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.assignee+": "+redactedInline(item.Fields.Assignee.DisplayName, token), 1800)})
	}
	if link := safeIssueLink(item.URL, token); link != "" {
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
	title := clipText(redactedInline(strings.TrimSpace(item.Key), token), 1800)
	if title == "" {
		title = t.issues
	}
	v := &wire.View{Title: title, State: encoded, Sections: []wire.Section{{Title: t.issues, Items: items}}}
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
	if text := redactedMultiline(richText(item.Fields.Description), token); strings.TrimSpace(text) != "" {
		budget := min(maxDescriptionItems, max(0, maxViewItems-used-1))
		if budget > 0 {
			description := capComponents(textComponentsCapped(text, budget), budget)
			if len(description) > 0 {
				used += len(description)
				v.Sections = append(v.Sections, wire.Section{Title: t.description, Items: description})
			}
		}
	}
	if len(item.Fields.Comment.Comments) > 0 && maxViewItems > used {
		limit := maxViewItems - used
		section := wire.Section{Title: t.comments}
		for _, c := range item.Fields.Comment.Comments {
			if len(section.Items) > limit {
				break
			}
			section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: clipText(redactedInline(c.Author.DisplayName, token)+" · "+redactedInline(c.Created, token), 1800), Style: wire.TextStyleSecondary})
			if len(section.Items) > limit {
				break
			}
			remaining := limit - len(section.Items) + 1
			section.Items = append(section.Items, textComponentsCapped(redactedMultiline(richText(c.Body), token), remaining)...)
		}
		section.Items = capComponents(section.Items, limit)
		if len(section.Items) > 0 {
			v.Sections = append(v.Sections, section)
		}
	}
	return v
}

const (
	// maxViewItems keeps the issue view within the SDK's 300 component limit, whatever the issue holds.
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
	for _, r := range s {
		if !secretMatchSkip(r) {
			return true
		}
	}
	return false
}

// hasMarkdownBriefContent checks whether the issue has a visible key, summary,
// description or non-empty comment without building or redacting the full
// brief.
func hasMarkdownBriefContent(item issue) bool {
	if hasVisibleBriefText(item.Fields.Summary) ||
		hasVisibleBriefText(richText(item.Fields.Description)) {
		return true
	}
	for _, c := range item.Fields.Comment.Comments {
		if hasVisibleBriefText(richText(c.Body)) {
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

// buildMarkdownBrief renders a copyable Markdown brief for one issue. The key,
// summary, localized metadata labels (project, type, status, priority,
// assignee and updated time), description and non-empty comments are
// normalized and redacted once on their own; whole lines are included only
// while the text stays within maxMarkdownRunes characters and
// maxMarkdownBytes bytes.
func buildMarkdownBrief(item issue, t *texts, token string) markdownBrief {
	if t == nil {
		t = textsFor("en")
	}
	if !hasMarkdownBriefContent(item) {
		return markdownBrief{}
	}
	title := redactedInline(item.Fields.Summary, token)
	description := redactedMultiline(richText(item.Fields.Description), token)
	var w briefLineWriter
	key := redactedInline(item.Key, token)
	if key == "" {
		key = redactedInline(item.ID, token)
	}
	if key == "" {
		key = "?"
	}
	headerTitle, titleClipped := clipMarkdownTitle(title)
	header := fmt.Sprintf(t.markdownHeaderUntitled, key)
	if headerTitle != "" {
		header = fmt.Sprintf(t.markdownHeader, key, headerTitle)
	}
	if utf8.RuneCountInString(header) > maxMarkdownRunes || len(header) > maxMarkdownBytes {
		const ellipsis = "…"
		header = clipRunesBytes(header, maxMarkdownRunes-1, maxMarkdownBytes-len(ellipsis)) + ellipsis
		titleClipped = true
	}
	w.add(header)
	nameOrNone := func(v string) string {
		if v == "" {
			return t.markdownNone
		}
		return clipRunesBytes(v, maxMarkdownNameRunes, maxMarkdownNameBytes)
	}
	w.add(fmt.Sprintf(t.markdownProject, nameOrNone(redactedInline(item.Fields.Project.Name, token))))
	w.add(fmt.Sprintf(t.markdownType, nameOrNone(redactedInline(item.Fields.IssueType.Name, token))))
	w.add(fmt.Sprintf(t.markdownStatus, nameOrNone(redactedInline(item.Fields.Status.Name, token))))
	w.add(fmt.Sprintf(t.markdownPriority, nameOrNone(redactedInline(item.Fields.Priority.Name, token))))
	assignee := ""
	if item.Fields.Assignee != nil {
		assignee = redactedInline(item.Fields.Assignee.DisplayName, token)
	}
	w.add(fmt.Sprintf(t.markdownAssignee, nameOrNone(assignee)))
	updated := ""
	if raw := strings.TrimSpace(item.Fields.Updated); raw != "" {
		updated = redactedInline(raw, token)
	}
	if updated == "" {
		updated = t.markdownNone
	} else {
		updated = clipRunesBytes(updated, maxMarkdownUpdatedRunes, maxMarkdownUpdatedBytes)
	}
	w.add(fmt.Sprintf(t.markdownUpdated, updated))
	if description != "" {
		w.add("")
		w.add(t.markdownDescription)
		w.add("")
		w.addLines(description)
	}
	var commentLines []string
	for _, c := range item.Fields.Comment.Comments {
		text := redactedMultiline(richText(c.Body), token)
		if !hasVisibleBriefText(text) {
			continue
		}
		author := redactedInline(c.Author.DisplayName, token)
		created := redactedInline(c.Created, token)
		label := author
		if label != "" && created != "" {
			label = author + " (" + created + ")"
		} else if label == "" {
			label = created
		}
		lines := strings.Split(text, "\n")
		first := "- " + lines[0]
		if label != "" {
			first = "- " + label + ": " + lines[0]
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
		Text:         w.b.String(),
		Shown:        w.shown,
		Total:        w.total,
		Truncated:    w.shown < w.total,
		TitleClipped: titleClipped,
		HasContent:   true,
	}
}

func (a *app) createView(ctx context.Context, cli *client, r *ext.UIRequest, st pageState) (*wire.View, error) {
	t := textsFor(r.Locale)
	token := clientToken(cli)
	projects, err := cli.projects(ctx)
	a.recordFor(cli, err)
	if err != nil {
		return nil, err
	}
	choices := []wire.Choice{}
	seen := map[string]bool{}
	for _, project := range projects {
		id := strings.TrimSpace(project.ID)
		if id == "" || validID(id, 64) != nil || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(redactedInline(project.Name, token))
		if name == "" {
			name = id
		}
		choices = append(choices, wire.Choice{Value: id, Title: clipText(name, 200)})
		if len(choices) >= 50 {
			break
		}
	}
	if len(choices) == 0 {
		return nil, errors.New("no accessible Jira project")
	}
	st, encoded := boundStateForView(st)
	items := []wire.Component{
		{Type: wire.ComponentField, Kind: "choice", Name: "project_id", Label: t.project, Value: choices[0].Value, Choices: choices},
		{Type: wire.ComponentField, Kind: "text", Name: "issuetype_id", Label: "Issue type ID"},
		{Type: wire.ComponentField, Kind: "text", Name: "summary", Label: t.issues},
		{Type: wire.ComponentField, Kind: "text", Name: "description", Label: t.description},
		{Type: wire.ComponentButton, Title: t.review, Action: &wire.Action{ID: "review-create", Submit: true}},
	}
	return &wire.View{Title: t.create, State: encoded, Sections: []wire.Section{{Items: items}}}, nil
}

func (a *app) reviewCreateView(_ context.Context, r *ext.UIRequest, st pageState) (*wire.View, error) {
	if err := st.Create.validate(); err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	cli, _, _ := a.snapshot()
	token := clientToken(cli)
	bounded, encoded := boundStateForView(st)
	if bounded.Mode != "review-create" {
		return nil, errors.New("issue draft exceeds page state limit")
	}
	st = bounded
	cleanSummary := redactedInline(st.Create.Summary, token)
	items := []wire.Component{
		{Type: wire.ComponentText, Text: clipText(cleanSummary, 1800)},
		{Type: wire.ComponentText, Text: clipText(t.project+": "+redactedInline(st.Create.ProjectID, token)+" · "+redactedInline(st.Create.IssueTypeID, token), 1800)},
	}
	if st.Create.AssigneeID != "" {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: clipText(t.assignee+": "+redactedInline(st.Create.AssigneeID, token), 1800)})
	}
	if desc := redactedMultiline(st.Create.Description, token); desc != "" {
		descLimit := max(1, wire.ItemsMost-4)
		items = append(items, capComponents(textComponentsCapped(desc, descLimit), descLimit)...)
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: t.confirm, Action: &wire.Action{ID: "confirm-create", Confirm: clipText(t.create+"\n"+cleanSummary, wire.StringMost)}})
	return &wire.View{Title: t.review, State: encoded, Sections: []wire.Section{{Items: items}}}, nil
}

func textComponentsCapped(text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 2000)
			out = append(out, wire.Component{Type: wire.ComponentText, Text: string(r[:n])})
			if len(out) > limit {
				return out
			}
			r = r[n:]
		}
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
