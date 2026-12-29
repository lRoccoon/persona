package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDeepPaginationStateAlignsWithListView(t *testing.T) {
	if maxListPages != 5 {
		t.Fatalf("maxListPages = %d, want 5", maxListPages)
	}
	deep := pageState{Owner: "reading", Repo: "notes", Page: maxListPages, Mode: "list"}
	raw := ext.EncodeState(deep)
	if len(raw) > wire.StateMost {
		t.Fatalf("deep state exceeds StateMost: %d", len(raw))
	}
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
	if err != nil || st.Page != maxListPages || st.Mode != "list" {
		t.Fatalf("readState rejected legal deep pagination state: %+v %v", st, err)
	}
	if _, bounded := boundStateForView(st); bounded != raw {
		t.Fatalf("boundStateForView changed legal deep state: %d -> %d", len(raw), len(bounded))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Owner: "reading", Repo: "notes", Page: maxListPages + 1, Mode: "list"})}}); err == nil {
		t.Fatal("readState accepted page beyond maxListPages")
	}

	pages := map[int][]pullRequest{}
	for page := 1; page <= maxListPages; page++ {
		items := make([]pullRequest, 0, 50)
		for i := 0; i < 50; i++ {
			items = append(items, listPR(int64((page-1)*50+i+1), fmt.Sprintf("pr-%d", (page-1)*50+i+1), false))
		}
		pages[page] = items
	}
	f := newPageFakeGitea(t, pages)
	a := f.app("2026-12-29T12:00:00Z")
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: raw}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("deep pagination CheckView: %v", err)
	}
	if rows := rowKeys(v.Sections[0]); len(rows) != 250 {
		t.Fatalf("deep pagination rows = %d, want 250", len(rows))
	}
	if v.Sections[0].More != nil {
		t.Fatalf("deep pagination mounted More past max pages: %+v", v.Sections[0].More)
	}
	// The more action accepts the step to page 5 and rejects going past it.
	okMore, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State: ext.EncodeState(pageState{Owner: "reading", Repo: "notes", Page: 4, Mode: "list"}),
	}})
	if err != nil || okMore.View == nil {
		t.Fatalf("more to page 5: %v %+v", err, okMore)
	}
	if err := wire.CheckView(okMore.View); err != nil {
		t.Fatalf("more to page 5 CheckView: %v", err)
	}
	if st := decodePageState(t, okMore.View.State); st.Page != 5 {
		t.Fatalf("more state = %+v", st)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State: ext.EncodeState(pageState{Owner: "reading", Repo: "notes", Page: 5, Mode: "list"}),
	}}); err == nil || !strings.Contains(err.Error(), "page limit") {
		t.Fatalf("more past page 5 error = %v", err)
	}
}

func detailStateWithLen(l int, showMarkdown bool, focus string, page int) pageState {
	return pageState{
		Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1",
		Body: strings.Repeat("😀", l), ShowMarkdown: showMarkdown, FocusFilter: focus, Page: page,
	}
}

func encodedLen(st pageState) int {
	return len(ext.EncodeState(st))
}

func findBoundaryLen(cond func(l int) bool) int {
	for l := 1; l <= 5000; l++ {
		if cond(l) {
			return l
		}
	}
	return -1
}

func TestBoundStateForViewDegradationOrder(t *testing.T) {
	// Level 1: ShowMarkdown is dropped while FocusFilter, Page and Body remain.
	l1 := findBoundaryLen(func(l int) bool {
		return encodedLen(detailStateWithLen(l, true, "ready", 2)) > wire.StateMost &&
			encodedLen(detailStateWithLen(l, false, "ready", 2)) <= wire.StateMost
	})
	if l1 < 0 {
		t.Fatal("could not find ShowMarkdown boundary")
	}
	bounded, raw := boundStateForView(detailStateWithLen(l1, true, "ready", 2))
	if len(raw) > wire.StateMost {
		t.Fatalf("level 1 raw=%d", len(raw))
	}
	if bounded.ShowMarkdown || bounded.FocusFilter != "ready" || bounded.Page != 2 || len([]rune(bounded.Body)) != l1 || bounded.PRID != 42 || bounded.DraftID != "d1" {
		t.Fatalf("level 1 degradation = show=%v focus=%q page=%d bodyLen=%d", bounded.ShowMarkdown, bounded.FocusFilter, bounded.Page, len([]rune(bounded.Body)))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("level 1 state rejected: %v", err)
	}

	// Level 2: FocusFilter is dropped next while Page and Body remain.
	l2 := findBoundaryLen(func(l int) bool {
		return encodedLen(detailStateWithLen(l, false, "ready", 2)) > wire.StateMost &&
			encodedLen(detailStateWithLen(l, false, "", 2)) <= wire.StateMost
	})
	if l2 < 0 {
		t.Fatal("could not find FocusFilter boundary")
	}
	bounded, raw = boundStateForView(detailStateWithLen(l2, true, "ready", 2))
	if len(raw) > wire.StateMost {
		t.Fatalf("level 2 raw=%d", len(raw))
	}
	if bounded.ShowMarkdown || bounded.FocusFilter != "" || bounded.Page != 2 || len([]rune(bounded.Body)) != l2 {
		t.Fatalf("level 2 degradation = show=%v focus=%q page=%d bodyLen=%d", bounded.ShowMarkdown, bounded.FocusFilter, bounded.Page, len([]rune(bounded.Body)))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("level 2 state rejected: %v", err)
	}

	// Level 3: Page is dropped while Body remains.
	l3 := findBoundaryLen(func(l int) bool {
		return encodedLen(detailStateWithLen(l, false, "", 2)) > wire.StateMost &&
			encodedLen(detailStateWithLen(l, false, "", 0)) <= wire.StateMost
	})
	if l3 < 0 {
		t.Fatal("could not find Page boundary")
	}
	bounded, raw = boundStateForView(detailStateWithLen(l3, true, "ready", 2))
	if len(raw) > wire.StateMost {
		t.Fatalf("level 3 raw=%d", len(raw))
	}
	if bounded.ShowMarkdown || bounded.FocusFilter != "" || bounded.Page != 0 || len([]rune(bounded.Body)) != l3 {
		t.Fatalf("level 3 degradation = show=%v focus=%q page=%d bodyLen=%d", bounded.ShowMarkdown, bounded.FocusFilter, bounded.Page, len([]rune(bounded.Body)))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("level 3 state rejected: %v", err)
	}

	// Level 4: Body (optional in detail mode) is dropped before the core identity.
	l4 := findBoundaryLen(func(l int) bool {
		return encodedLen(detailStateWithLen(l, false, "", 0)) > wire.StateMost
	})
	if l4 < 0 {
		t.Fatal("could not find Body boundary")
	}
	bounded, raw = boundStateForView(detailStateWithLen(l4, true, "ready", 2))
	if len(raw) > wire.StateMost {
		t.Fatalf("level 4 raw=%d", len(raw))
	}
	if bounded.Mode != "detail" || bounded.PRID != 42 || bounded.DraftID != "d1" || bounded.Body != "" || bounded.Owner != "reading" || bounded.Repo != "notes" {
		t.Fatalf("level 4 degradation = %+v", bounded)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("level 4 state rejected: %v", err)
	}

	// Comment states trim FocusFilter and Page before the core draft.
	l5 := findBoundaryLen(func(l int) bool {
		withOpt := pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: strings.Repeat("😀", l), FocusFilter: "ready", Page: 3}
		core := withOpt
		core.FocusFilter, core.Page = "", 0
		return encodedLen(withOpt) > wire.StateMost && encodedLen(core) <= wire.StateMost
	})
	if l5 < 0 {
		t.Fatal("could not find comment optional boundary")
	}
	withOpt := pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: strings.Repeat("😀", l5), FocusFilter: "ready", Page: 3}
	bounded, raw = boundStateForView(withOpt)
	if len(raw) > wire.StateMost {
		t.Fatalf("comment bounded raw=%d", len(raw))
	}
	if bounded.Mode != "comment" || bounded.DraftID != "d1" || bounded.Body != withOpt.Body || bounded.PRID != 42 {
		t.Fatalf("comment degradation lost core draft: mode=%q draft=%q bodyLen=%d", bounded.Mode, bounded.DraftID, len([]rune(bounded.Body)))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("comment bounded state rejected: %v", err)
	}
}

func TestBoundStateForViewDraftAndReviewSafety(t *testing.T) {
	// Over-limit comment core falls back to root instead of dropping the draft.
	huge := strings.Repeat("😀", 6000)
	review, raw := boundStateForView(pageState{Mode: "review-comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: huge, FocusFilter: "ready"})
	if !reflect.DeepEqual(review, pageState{}) || raw != ext.EncodeState(pageState{}) {
		t.Fatalf("over-limit review fallback = %+v raw=%d, want root", review, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("root fallback rejected: %v", err)
	}
	// Unsafe states fall back to root.
	for _, bad := range []pageState{
		{Mode: "detail"},
		{Mode: "detail", Owner: "reading", Repo: "notes"},
		{Mode: "comment", Owner: "reading/x", Repo: "notes", PRID: 42},
		{Mode: "unknown"},
	} {
		got, raw := boundStateForView(bad)
		if !reflect.DeepEqual(got, pageState{}) || raw != ext.EncodeState(pageState{}) {
			t.Fatalf("unsafe state %+v fallback = %+v raw=%q, want root", bad, got, raw)
		}
	}
	// A fitting comment state keeps Body and DraftID while dropping only optional fields.
	body := "Keep this draft."
	kept, raw := boundStateForView(pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: body, FocusFilter: "ready", Page: 2})
	if kept.Mode != "comment" || kept.DraftID != "d1" || kept.Body != body || kept.FocusFilter != "ready" || kept.Page != 2 {
		t.Fatalf("fitting comment state changed: %+v", kept)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("fitting comment state rejected: %v", err)
	}
}

func TestReviewCommentBoundsOptionalFieldsBeforeRejectingDraft(t *testing.T) {
	f := newPageFakeGitea(t, map[int][]pullRequest{})
	a := f.app("2026-12-29T12:00:00Z")
	// Find a body that fits the core comment state but not with FocusFilter and Page.
	bodyLen := -1
	for l := 1; l <= 5000; l++ {
		body := strings.Repeat("😀", l)
		withOpt := pageState{Mode: "review-comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "draft-1", Body: body, FocusFilter: "ready", Page: 2}
		core := withOpt
		core.FocusFilter, core.Page = "", 0
		if encodedLen(withOpt) > wire.StateMost && encodedLen(core) <= wire.StateMost {
			bodyLen = l
			break
		}
	}
	if bodyLen < 0 {
		t.Fatal("could not find review-comment optional boundary")
	}
	body := strings.Repeat("😀", bodyLen)
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-comment",
		State:  ext.EncodeState(pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "draft-1", FocusFilter: "ready", Page: 2}),
		Values: map[string]string{"body": body},
	}})
	if err != nil || res == nil || res.View == nil {
		t.Fatalf("review-comment with fitting draft failed: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("review-comment view CheckView: %v", err)
	}
	st := decodePageState(t, res.View.State)
	if st.Mode != "review-comment" || st.DraftID != "draft-1" || st.Body != body || st.PRID != 42 {
		t.Fatalf("review state lost draft: mode=%q draft=%q bodyLen=%d", st.Mode, st.DraftID, len([]rune(st.Body)))
	}
	if len(res.View.State) > wire.StateMost {
		t.Fatalf("review state exceeds StateMost: %d", len(res.View.State))
	}
	// A core draft that still exceeds StateMost after trimming optional fields is refused.
	_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-comment",
		State:  ext.EncodeState(pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "draft-1", FocusFilter: "ready", Page: 2}),
		Values: map[string]string{"body": strings.Repeat("😀", 6000)},
	}})
	if err == nil || !strings.Contains(err.Error(), "comment draft exceeds page state limit") {
		t.Fatalf("oversized core draft error = %v, want page state limit error", err)
	}
	// A confirm page view that directly receives an over-limit draft falls back to
	// root and mounts only the safe back button.
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{
		Mode: "review-comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "draft-1", Body: strings.Repeat("😀", 6000), FocusFilter: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("over-limit review view CheckView: %v", err)
	}
	if v.State != "{}" {
		t.Fatalf("over-limit review view state = %q, want safe root {}", v.State)
	}
	var buttons []wire.Component
	for _, item := range v.Sections[0].Items {
		if item.Type != wire.ComponentButton {
			continue
		}
		buttons = append(buttons, item)
		if item.Action != nil && (item.Action.ID == "confirm-comment" || item.Action.ID == "comment") {
			t.Fatalf("over-limit review view mounted invalid button %q", item.Action.ID)
		}
	}
	if len(buttons) != 1 || buttons[0].Action == nil || buttons[0].Action.ID != "back" {
		t.Fatalf("over-limit review view buttons = %+v, want only back", buttons)
	}
	if n := viewItemCount(v); n > wire.ItemsMost {
		t.Fatalf("over-limit review view has %d components", n)
	}
	// Confirm-comment keeps the exact pending draft and DraftID.
	confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-comment", State: res.View.State,
	}})
	if err != nil || confirm == nil || !confirm.Pop {
		t.Fatalf("confirm-comment with fitting draft failed: %v %+v", err, confirm)
	}
	if len(f.posted) != 1 || f.posted[0] != body {
		t.Fatalf("confirm-comment sent altered draft: count=%d", len(f.posted))
	}
}

func TestReviewConfirmDescriptionComponentCap(t *testing.T) {
	f := newPageFakeGitea(t, map[int][]pullRequest{})
	a := f.app("2026-12-29T12:00:00Z")
	lines := strings.Repeat("a\n", 320)
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{
		Mode: "review-comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "draft-1", Body: lines,
	})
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
	if len(items) < 2 {
		t.Fatalf("review view items = %d", len(items))
	}
	if last := items[len(items)-1]; last.Action == nil || last.Action.ID != "comment" {
		t.Fatalf("last review button = %+v, want back to draft", last)
	}
	confirm := items[len(items)-2]
	if confirm.Action == nil || confirm.Action.ID != "confirm-comment" {
		t.Fatalf("confirm review button = %+v", confirm)
	}
	lastText := items[len(items)-3]
	if !strings.HasSuffix(lastText.Text, "[…]") {
		t.Fatalf("description cut not marked: %q", lastText.Text)
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-comment",
		State:  ext.EncodeState(pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "draft-2"}),
		Values: map[string]string{"body": lines},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("review-comment 320 lines: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("review-comment 320 lines CheckView: %v", err)
	}
	if n := viewItemCount(res.View); n > wire.ItemsMost {
		t.Fatalf("review-comment has %d components", n)
	}
}

func TestPushStatesBoundedNearStateMost(t *testing.T) {
	f := newPageFakeGitea(t, map[int][]pullRequest{})
	a := f.app("2026-12-29T12:00:00Z")
	detail, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{
		Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", FocusFilter: "ready", Page: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	var pushState string
	for _, item := range detail.Sections[0].Items {
		if item.Type == wire.ComponentButton && item.Action != nil && item.Action.ID == "comment" && item.Action.Push != nil {
			pushState = item.Action.Push.State
		}
	}
	if pushState == "" || len(pushState) > wire.StateMost {
		t.Fatalf("comment push state missing or oversized: len=%d", len(pushState))
	}
	pushed := decodePageState(t, pushState)
	if pushed.Mode != "comment" || pushed.DraftID == "" || pushed.FocusFilter != "ready" || pushed.Page != 3 || pushed.PRID != 42 {
		t.Fatalf("pushed comment state = %+v", pushed)
	}
	// encodePushState refuses a state whose core cannot fit.
	if _, ok := encodePushState(pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: strings.Repeat("😀", 6000)}); ok {
		t.Fatal("encodePushState accepted over-limit state")
	}
	// encodeViewState refuses oversized states.
	if _, err := encodeViewState(pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: strings.Repeat("😀", 6000)}); err == nil {
		t.Fatal("encodeViewState accepted over-limit state")
	}
	// Detail view with a near-limit optional Body still encodes a bounded state.
	near := pageState{Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", FocusFilter: "ready", Page: 2, ShowMarkdown: true, Body: strings.Repeat("😀", 4080)}
	if encodedLen(near) <= wire.StateMost {
		t.Fatalf("fixture not near limit: %d", encodedLen(near))
	}
	bounded, raw := boundStateForView(near)
	if len(raw) > wire.StateMost || bounded.Mode != "detail" || bounded.PRID != 42 || bounded.DraftID != "d1" {
		t.Fatalf("near-limit detail bounded = %+v raw=%d", bounded, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("bounded near-limit state rejected: %v", err)
	}
}

func TestReadStateRejectsOversizedState(t *testing.T) {
	raw := `{"o":"reading","r":"notes","i":42,"m":"review-comment","d":"draft-1","b":"` + strings.Repeat("文", 6000) + `"}`
	if len(raw) <= wire.StateMost {
		t.Fatalf("fixture unexpectedly small: %d", len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
		t.Fatal("readState accepted oversized state")
	}
	if _, err := readState(nil); err == nil {
		t.Fatal("readState accepted nil request")
	}
	for _, bad := range []string{
		`{"o":"reading","r":"notes","m":"list","x":true}`,
		`{"o":"reading","r":"notes","m":"list","f":"stale"}`,
		`{"o":"reading","r":"notes","m":"list","p":6}`,
		`{"o":"reading","r":"notes","m":"review-comment","i":42,"d":"d1","b":"` + strings.Repeat("a", maxCommentChars+1) + `"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
			t.Fatalf("readState accepted invalid state %q", bad[:min(len(bad), 80)])
		}
	}
}
