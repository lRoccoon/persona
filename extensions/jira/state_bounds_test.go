package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func deepPaginationPages() map[string]string {
	pages := map[string]string{}
	tokens := []string{"", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9", "t10"}
	for i, tok := range tokens {
		next := ""
		if i+1 < len(tokens) {
			next = tokens[i+1]
		}
		issue := filterIssueJSON(fmt.Sprintf("ENG-%d", i), fmt.Sprintf("Issue %d", i), "2026-12-28T10:00:00Z")
		pages[tok] = focusPageJSON([]map[string]any{issue}, next, next == "")
	}
	return pages
}

func TestDeepPaginationStateAlignsWithListView(t *testing.T) {
	if maxFocusScanPages != 5 || maxViewPages != 10 {
		t.Fatalf("page limits changed: focus=%d view=%d", maxFocusScanPages, maxViewPages)
	}
	// Nine history tokens plus the current token is the deepest legal list
	// state (ten pages), even though jira_focus scans at most five pages.
	hist9 := []string{"", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8"}
	deep := pageState{Mode: "list", History: hist9, Token: "t9"}
	raw := ext.EncodeState(deep)
	if len(raw) > wire.StateMost {
		t.Fatalf("deep state exceeds StateMost: %d", len(raw))
	}
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
	if err != nil || len(st.History) != 9 || st.Token != "t9" {
		t.Fatalf("readState rejected legal deep pagination state: %+v %v", st, err)
	}
	if !stateSafeForMode(st) {
		t.Fatal("stateSafeForMode rejected legal deep pagination state")
	}
	if _, boundedRaw := boundStateForView(st); boundedRaw != raw {
		t.Fatalf("boundStateForView changed legal deep state: %d -> %d", len(raw), len(boundedRaw))
	}

	hist10 := append(append([]string{}, hist9...), "t9")
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "list", History: hist10, Token: "t10"})}}); err == nil {
		t.Fatal("readState accepted ten history tokens")
	}

	f := newPageFakeJira(t, deepPaginationPages(), map[string]string{})
	a := f.app(focusTestNow())
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: raw}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("deep pagination CheckView: %v", err)
	}
	if rows := rowKeys(v.Sections[0]); len(rows) != 10 {
		t.Fatalf("deep pagination rows = %d, want 10", len(rows))
	}
	if v.Sections[0].More != nil {
		t.Fatalf("deep pagination mounted More past max pages: %+v", v.Sections[0].More)
	}

	// The more action accepts the ninth history token and rejects the tenth.
	okMore, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State:  ext.EncodeState(pageState{Mode: "list", History: hist9[:8], Token: "t8"}),
		Values: map[string]string{"token": "t9"},
	}})
	if err != nil || okMore.View == nil {
		t.Fatalf("more to tenth page: %v %+v", err, okMore)
	}
	if err := wire.CheckView(okMore.View); err != nil {
		t.Fatalf("more to tenth page CheckView: %v", err)
	}
	if st := decodePageState(t, okMore.View.State); len(st.History) != 9 || st.Token != "t9" {
		t.Fatalf("more state = %+v", st)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State:  ext.EncodeState(pageState{Mode: "list", History: hist9, Token: "t9"}),
		Values: map[string]string{"token": "t10"},
	}}); err == nil || !strings.Contains(err.Error(), "pagination state exceeds page limit") {
		t.Fatalf("more past tenth page error = %v", err)
	}
}

func findBoundaryLen(cond func(l int) bool) int {
	for l := 1; l <= maxPageToken; l++ {
		if cond(l) {
			return l
		}
	}
	return -1
}

func detailStateWithLen(l int, showMarkdown bool, focus string) pageState {
	tok := strings.Repeat("x", l)
	hist := make([]string, 9)
	for i := range hist {
		hist[i] = fmt.Sprintf("t%d-%s", i, tok)
	}
	return pageState{Mode: "detail", History: hist, Token: tok, IssueKey: "ENG-1", Focus: focus, ShowMarkdown: showMarkdown}
}

func encodedLen(st pageState) int {
	return len(ext.EncodeState(stateForMode(st)))
}

func TestBoundStateForViewDegradationOrder(t *testing.T) {
	// Level 1: ShowMarkdown is dropped while Focus and History remain.
	l1 := findBoundaryLen(func(l int) bool {
		return encodedLen(detailStateWithLen(l, true, "recent")) > wire.StateMost &&
			encodedLen(detailStateWithLen(l, false, "recent")) <= wire.StateMost
	})
	if l1 < 0 {
		t.Fatal("could not find ShowMarkdown boundary")
	}
	bounded, raw := boundStateForView(detailStateWithLen(l1, true, "recent"))
	if len(raw) > wire.StateMost {
		t.Fatalf("level 1 raw=%d", len(raw))
	}
	if bounded.ShowMarkdown || bounded.Focus != "recent" || len(bounded.History) != 9 || bounded.IssueKey != "ENG-1" {
		t.Fatalf("level 1 degradation = %+v", bounded)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("level 1 state rejected: %v", err)
	}

	// Level 2: Focus is dropped next while History remains.
	l2 := findBoundaryLen(func(l int) bool {
		return encodedLen(detailStateWithLen(l, false, "recent")) > wire.StateMost &&
			encodedLen(detailStateWithLen(l, false, "")) <= wire.StateMost
	})
	if l2 < 0 {
		t.Fatal("could not find Focus boundary")
	}
	bounded, raw = boundStateForView(detailStateWithLen(l2, true, "recent"))
	if len(raw) > wire.StateMost {
		t.Fatalf("level 2 raw=%d", len(raw))
	}
	if bounded.ShowMarkdown || bounded.Focus != "" || len(bounded.History) != 9 || bounded.IssueKey != "ENG-1" {
		t.Fatalf("level 2 degradation = %+v", bounded)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("level 2 state rejected: %v", err)
	}

	// Level 3: History is dropped while Token and IssueKey remain.
	l3 := findBoundaryLen(func(l int) bool {
		st := detailStateWithLen(l, false, "")
		noHist := st
		noHist.History = nil
		return encodedLen(st) > wire.StateMost && encodedLen(noHist) <= wire.StateMost
	})
	if l3 < 0 {
		t.Fatal("could not find History boundary")
	}
	bounded, raw = boundStateForView(detailStateWithLen(l3, true, "recent"))
	if len(raw) > wire.StateMost {
		t.Fatalf("level 3 raw=%d", len(raw))
	}
	if bounded.History != nil || bounded.Token == "" || bounded.IssueKey != "ENG-1" {
		t.Fatalf("level 3 degradation = %+v", bounded)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("level 3 state rejected: %v", err)
	}
}

func TestBoundStateForViewDraftAndReviewSafety(t *testing.T) {
	// Create keeps DraftID and Focus, dropping stale navigation fields.
	create, raw := boundStateForView(pageState{Mode: "create", DraftID: "draft-1", Focus: "stale", Query: strings.Repeat("q", 200), History: []string{"a"}, Token: "b", ShowMarkdown: true})
	if create.Mode != "create" || create.DraftID != "draft-1" || create.Focus != "stale" || create.Query != "" || create.History != nil || create.Token != "" {
		t.Fatalf("create degradation = %+v", create)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("create degraded state rejected: %v", err)
	}
	// Over-limit review draft falls back to root instead of dropping the draft.
	huge := strings.Repeat("文", 6000)
	review, raw := boundStateForView(pageState{Mode: "review", DraftID: "draft-1", Focus: "recent", Create: createArgs{ProjectID: "project-eng", IssueTypeID: "task", Summary: "Big", Description: huge}})
	if !reflect.DeepEqual(review, pageState{}) || raw != ext.EncodeState(pageState{}) {
		t.Fatalf("over-limit review fallback = %+v raw=%d, want root", review, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("root fallback rejected: %v", err)
	}
	// Unsafe states fall back to root.
	for _, bad := range []pageState{
		{Mode: "detail"},
		{Mode: "create"},
		{Mode: "review", DraftID: "draft-1"},
		{Mode: "unknown"},
	} {
		got, raw := boundStateForView(bad)
		if !reflect.DeepEqual(got, pageState{}) || raw != ext.EncodeState(pageState{}) {
			t.Fatalf("unsafe state %+v fallback = %+v raw=%q, want root", bad, got, raw)
		}
	}
}

func TestReviewCreateBoundsOptionalFieldsBeforeRejectingDraft(t *testing.T) {
	f := newFakeJira(t)
	a := f.app()
	description := strings.Repeat("文", 4000) // 12000 bytes, fits StateMost with the draft
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", DraftID: "draft-1", Focus: "stale"}),
		Values: map[string]string{"project_id": "project-eng", "issuetype_id": "task", "summary": "Keep subject", "description": description},
	}})
	if err != nil || res == nil || res.View == nil {
		t.Fatalf("review-create with fitting draft failed: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("review-create view CheckView: %v", err)
	}
	st := decodePageState(t, res.View.State)
	if st.Mode != "review-create" || st.DraftID != "draft-1" || st.Focus != "stale" || st.Create.Summary != "Keep subject" || st.Create.Description != description {
		t.Fatalf("review state lost draft or focus: mode=%q draft=%q focus=%q summary=%q descLen=%d", st.Mode, st.DraftID, st.Focus, st.Create.Summary, len(st.Create.Description))
	}
	// A core draft that still exceeds StateMost after trimming optional fields is refused.
	_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", DraftID: "draft-1"}),
		Values: map[string]string{"project_id": "project-eng", "issuetype_id": "task", "summary": "Big draft", "description": strings.Repeat("文", 6000)},
	}})
	if err == nil || !strings.Contains(err.Error(), "exceeds page state limit") {
		t.Fatalf("oversized core draft error = %v, want page state limit error", err)
	}
}

func TestReviewConfirmDescriptionComponentCap(t *testing.T) {
	f := newFakeJira(t)
	a := f.app()
	lines := strings.Repeat("a\n", 320)
	st := pageState{Mode: "review-create", DraftID: "draft-1", Focus: "recent", Create: createArgs{
		ProjectID: "project-eng", IssueTypeID: "task", Summary: "Many lines", Description: lines, AssigneeID: "acct-1",
	}}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil || v == nil {
		t.Fatalf("review view: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("review view CheckView: %v", err)
	}
	if n := viewItemCount(v); n > wire.ItemsMost {
		t.Fatalf("review view has %d components", n)
	}
	items := v.Sections[0].Items
	lastDesc := items[len(items)-2]
	if !strings.HasSuffix(lastDesc.Text, "[…]") {
		t.Fatalf("description cut not marked: %q", lastDesc.Text)
	}
	// Action path without assignee also fits and keeps CheckView green.
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", DraftID: "draft-2"}),
		Values: map[string]string{"project_id": "project-eng", "issuetype_id": "task", "summary": "Many lines", "description": lines},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("review-create 320 lines: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("review-create 320 lines CheckView: %v", err)
	}
	if n := viewItemCount(res.View); n > wire.ItemsMost {
		t.Fatalf("review-create has %d components", n)
	}
}

func TestPushStatesBoundedNearStateMost(t *testing.T) {
	f := newFakeJira(t)
	a := f.app()
	bigHist := make([]string, 9)
	for i := range bigHist {
		bigHist[i] = fmt.Sprintf("%d-%s", i, strings.Repeat("x", 1803))
	}
	nearFull := pageState{Mode: "list", History: bigHist[:8], Token: bigHist[8], Focus: "recent"}
	encoded := ext.EncodeState(nearFull)
	if len(encoded) > wire.StateMost {
		// Trim to the largest legal near-full state if focus pushed it over.
		for l := 1800; l > 0; l-- {
			for i := range bigHist {
				bigHist[i] = fmt.Sprintf("%d-%s", i, strings.Repeat("x", l))
			}
			nearFull.Token = bigHist[8]
			encoded = ext.EncodeState(nearFull)
			if len(encoded) <= wire.StateMost {
				break
			}
		}
	}
	if len(encoded) > wire.StateMost {
		t.Fatalf("near-full state still exceeds StateMost: %d", len(encoded))
	}
	// detail action from a near-full list state keeps a bounded state and view.
	resDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: encoded, Values: map[string]string{"id": "ENG-123"},
	}})
	if err != nil || resDetail.View == nil {
		t.Fatalf("detail action: %v %+v", err, resDetail)
	}
	if err := wire.CheckView(resDetail.View); err != nil {
		t.Fatalf("detail view CheckView: %v", err)
	}
	if len(resDetail.View.State) > wire.StateMost {
		t.Fatalf("detail view state exceeds StateMost: %d", len(resDetail.View.State))
	}
	if st := decodePageState(t, resDetail.View.State); st.Mode != "detail" || st.IssueKey != "ENG-123" {
		t.Fatalf("detail degraded state = %+v", st)
	}
	// create action keeps the focus filter and fits.
	resCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "create", State: encoded,
	}})
	if err != nil || resCreate.View == nil {
		t.Fatalf("create action: %v %+v", err, resCreate)
	}
	if err := wire.CheckView(resCreate.View); err != nil {
		t.Fatalf("create view CheckView: %v", err)
	}
	if st := decodePageState(t, resCreate.View.State); st.Mode != "create" || st.DraftID == "" || st.Focus != "recent" {
		t.Fatalf("create state = %+v", st)
	}
}

func TestReadStateRejectsOversizedState(t *testing.T) {
	raw := `{"m":"review","d":"draft-1","c":{"project_id":"project-eng","issuetype_id":"task","summary":"ok","description":"` + strings.Repeat("文", 6000) + `"}}`
	if len(raw) <= wire.StateMost {
		t.Fatalf("fixture unexpectedly small: %d", len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
		t.Fatal("readState accepted oversized state")
	}
	if _, err := readState(nil); err == nil {
		t.Fatal("readState accepted nil request")
	}
}
