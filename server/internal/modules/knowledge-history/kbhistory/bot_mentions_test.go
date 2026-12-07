package kbhistory

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// With IgnoreBotSenders on, the backward (AnchorFilter) path must not treat bot/agent @-mentions as
// anchors: positions 150 (bot named) and 151 (agent @all) are neither written nor given a NearMention
// window. A same-page human @-mention at 170 still opens its ±4 window [166,174], the owner's message
// at 50 keeps its ±3 mine window [47,53], and the bot message at 52 inside that mine window is retained
// as mine context (the filter only changes the mentions anchor class, never RuleMine/NearMine).
func TestHistoryBackwardIgnoresBotMentionsButKeepsHumanAndMineContext(t *testing.T) {
	const n = 200
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 50) // owner anchor at 50
	msgs[150].Mentioned = true
	msgs[150].SenderType = "bot" // bot named @-mention: excluded
	msgs[151].MentionedAll = true
	msgs[151].SenderType = "agent" // agent @all: excluded
	msgs[170].Mentioned = true
	msgs[170].SenderType = "user" // human @-mention: window [166,174]
	msgs[52].SenderType = "bot"   // plain bot message inside the mine ±3 window: kept as context

	src := &fakeHistory{
		chats: groupChat("g"),
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		mr := historyMessages(t, intPtr(3), intPtr(4), false)
		r := mr.Rules[kb.RuleMentions]
		r.IgnoreBotSenders = boolPtr(true)
		mr.Rules[kb.RuleMentions] = r
		s.History[testSource] = kb.HistorySelection{Messages: mr}
	})
	ht.plan(true, nil)
	ht.run()

	want := append(span(47, 53), span(166, 174)...)
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("backward archived positions %v, want exactly %v", got, want)
	}
	text := ht.text("g")
	if strings.Contains(text, "#150.") || strings.Contains(text, "#151.") {
		t.Fatalf("excluded bot/agent mention anchors were archived:\n%s", text)
	}
	for _, p := range []int{170, 166, 174, 50, 52} {
		if !strings.Contains(text, "#"+strconv.Itoa(p)+".") {
			t.Fatalf("expected position %d archived (human mention window or mine context):\n%s", p, text)
		}
	}
	rules := ledgerRules(t, ht, "g")
	if !rules[kb.RuleMentions] || !rules[kb.RuleMine] {
		t.Fatalf("windows must be ledgered under mentions and mine, got %v", rules)
	}
	if st := ht.state("g"); st.Mode != kb.HistoryAnchor {
		t.Fatalf("mode = %q, want anchor", st.Mode)
	}
}

// The positional (search-anchors) path gets search hits without sender_type. The around page for the
// bot search hit at 200 returns the full message with sender_type=bot; stepPositional must then drop
// that mention-class anchor before rebuilding windows, so [192,208] is neither read as a mention window
// nor written. The human search hit at 300 (sender_type=user) keeps its ±8 window [292,308], the
// owner anchor at 600 keeps its ±50 mine window [550,650], and the bot message at 610 inside it stays.
func TestHistoryPositionalBotSearchAnchorRejudgedFromAroundPage(t *testing.T) {
	const n = 700
	step := 10 * time.Minute
	start := recentStart(n, step)
	msgs := historyConv("g", n, start, step, 600) // owner at 600; positionalSource adds its mine anchor
	msgs[200].Mentioned = true
	msgs[200].SenderType = "bot" // search mention hit; the search anchor itself carries no message/sender
	msgs[300].Mentioned = true
	msgs[300].SenderType = "user" // human search mention hit
	msgs[610].SenderType = "bot"  // bot context inside the mine ±50 window

	src := positionalSource("g", msgs, 600)
	y := msgs[200].At.Year()
	src.anchors[y] = append(src.anchors[y],
		connectorwire.HistoryAnchor{Chat: "g", Position: msgs[200].Position, At: msgs[200].At, Mention: true},
		connectorwire.HistoryAnchor{Chat: "g", Position: msgs[300].Position, At: msgs[300].At, Mention: true},
	)
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		mr := historyMessages(t, intPtr(50), intPtr(8), false)
		r := mr.Rules[kb.RuleMentions]
		r.IgnoreBotSenders = boolPtr(true)
		mr.Rules[kb.RuleMentions] = r
		s.History[testSource] = kb.HistorySelection{Messages: mr}
	})
	ht.plan(true, nil)
	ht.run()

	want := append(span(292, 308), span(550, 650)...)
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("positional archived positions %v, want %v", got, want)
	}
	text := ht.text("g")
	if strings.Contains(text, "#200.") {
		t.Fatalf("bot search anchor #200 must be dropped after the around-page re-judgement:\n%s", text)
	}
	for _, p := range []int{300, 292, 308, 600, 610} {
		if !strings.Contains(text, "#"+strconv.Itoa(p)+".") {
			t.Fatalf("expected position %d archived (human mention window or mine window):\n%s", p, text)
		}
	}
	rules := ledgerRules(t, ht, "g")
	if !rules[kb.RuleMentions] || !rules[kb.RuleMine] {
		t.Fatalf("positional windows must be ledgered under mentions and mine, got %v", rules)
	}
	if st := ht.state("g"); st.State != kb.HistoryDone {
		t.Fatalf("chat not done: %+v", st)
	}
}

// Toggling IgnoreBotSenders from on to off after an approval widens the consent fingerprint (the
// approved record carries ignore_bot_senders:true): the driver revokes the plan before any page call
// and notifies plan_changed. Re-approving with the filter off imports the bot mention on its own
// (mention context zero), proving the fingerprint round-trip and the widening direction end to end.
func TestHistoryBotFilterToggleOffWidensRevokesAndReapproves(t *testing.T) {
	const n = 200
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour)
	msgs[100].Mentioned = true
	msgs[100].SenderType = "bot"
	src := &fakeHistory{
		chats: groupChat("g"),
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	setFilter := func(on bool) {
		ht.selection(func(s *kb.Selection) {
			mr := historyMessages(t, intPtr(50), intPtr(0), false) // mention anchor alone
			r := mr.Rules[kb.RuleMentions]
			if on {
				r.IgnoreBotSenders = boolPtr(true)
			} else {
				r.IgnoreBotSenders = nil
			}
			mr.Rules[kb.RuleMentions] = r
			s.History[testSource] = kb.HistorySelection{Messages: mr}
		})
	}

	setFilter(true)
	ht.plan(true, nil) // the approval records the filter as part of the read fingerprint

	// The owner turns the filter off: bot mentions are read again, which is a widening.
	setFilter(false)
	ht.run()
	p, _, _ := LoadPlan(ht.data, testSource)
	if p == nil || p.ApprovedAt != nil {
		t.Fatalf("expected the approval revoked after the filter toggle: %+v", p)
	}
	if src.count("page") != 0 {
		t.Fatalf("a page was read after the selection widened: %d calls %v", src.count("page"), src.calls)
	}
	if len(ht.notices) != 1 || !strings.Contains(ht.notices[0], "plan_changed") {
		t.Fatalf("expected one plan_changed notice, got %v", ht.notices)
	}

	// Re-approve with the filter off and run: the bot mention alone is archived.
	ht.plan(true, nil)
	ht.run()
	if got := ht.kept("g"); !slices.Equal(got, []int{100}) {
		t.Fatalf("after re-approval kept %v, want [100]", got)
	}
}

// Review round 1 defect B: when a positional around page proves a search mention anchor is a filtered
// bot sender and the step drops it, the "nothing new came" gap give-up must not blanket-mark the
// original [a,b] covered. Otherwise a later real human anchor whose ±span overlaps that gap (bot at
// 100 ±50 -> [50,150]; human at 160 ±50 -> [110,210]; overlap [110,150]) would have the overlap
// falsely considered read and those messages lost forever. This test sequences the bot step first with
// only the bot anchor in the position state, then adds the overlapping human anchor and drives the
// window scan to completion, asserting every overlap position is archived and the scan terminates.
func TestHistoryPositionalDroppedBotAnchorDoesNotCoverOverlappingHumanGap(t *testing.T) {
	const n = 300
	step := 10 * time.Minute
	start := recentStart(n, step)
	msgs := historyConv("g", n, start, step) // plain messages at every position
	msgs[100].Mentioned = true
	msgs[100].SenderType = "bot" // dropped after its around page
	msgs[160].Mentioned = true
	msgs[160].SenderType = "user" // overlapping real human anchor, added after the bot step

	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true},
		chats: groupChat("g"),
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		mr := historyMessages(t, intPtr(50), intPtr(50), false)
		r := mr.Rules[kb.RuleMentions]
		r.IgnoreBotSenders = boolPtr(true)
		mr.Rules[kb.RuleMentions] = r
		s.History[testSource] = kb.HistorySelection{Messages: mr}
	})
	sel, ret := Selection(ht.e)
	chat := planChat{ID: "g", Name: "Group g", Kind: "group", FiledAs: testSource}
	w := historyWork{
		chat: chat,
		id:   kb.ChatID(testSource, "g"),
		need: Need(sel, ret, testSource, chat),
	}
	ht.d.source = testSource
	ht.d.info = src.info
	ht.d.pacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), ht.d.rng, time.UTC, ht.clock.Now(), time.Time{})

	ctx := context.Background()
	st := &kb.HistoryState{
		Source: testSource, // PutHistoryState requires the source (loadState sets it in the real flow)
		Mode:   kb.HistoryAnchor,
		State:  kb.HistoryRunning,
		Positions: &kb.PositionState{
			Anchors: []kb.PositionAnchor{{Pos: 100, At: msgs[100].At}},
		},
	}

	// Step 1: the bot anchor's gap [50,150] is read around 100; the page carries the full bot
	// message, so the anchor is dropped and its gap must not be marked covered.
	if _, err := ht.d.stepPositional(ctx, ht.e, w, st); err != nil {
		t.Fatalf("bot anchor step: %v", err)
	}
	if len(st.Positions.Anchors) != 0 {
		t.Fatalf("bot anchor should be dropped, anchors=%+v", st.Positions.Anchors)
	}
	if len(st.Positions.Have) != 0 {
		t.Fatalf("the dropped bot gap must not be blanket-covered, Have=%+v", st.Positions.Have)
	}

	// The overlapping human anchor (pos 160, ±50 -> [110,210]) is processed next.
	st.Positions.Anchors = append(st.Positions.Anchors, kb.PositionAnchor{Pos: 160, At: msgs[160].At})
	for i := 0; i < 200 && !st.Positions.WindowsDone; i++ {
		if _, err := ht.d.stepPositional(ctx, ht.e, w, st); err != nil {
			t.Fatalf("human window step %d: %v", i, err)
		}
	}
	if !st.Positions.WindowsDone {
		t.Fatal("positional scan did not finish (possible gap loop)")
	}

	got := ht.kept("g")
	for _, p := range span(110, 150) { // the overlap the bug would falsely mark covered
		if !slices.Contains(got, p) {
			t.Fatalf("overlap position %d missing from archive; kept=%v", p, got)
		}
	}
	for _, p := range []int{110, 160, 210} {
		if !slices.Contains(got, p) {
			t.Fatalf("human window edge/anchor position %d missing; kept=%v", p, got)
		}
	}
	if slices.Contains(got, 100) {
		t.Fatalf("dropped bot anchor #100 must not be archived; kept=%v", got)
	}
}

// Review round 1 follow-up counterexample: bot anchor 100 and real human anchor 160 coexist in the
// initial position state (mentionSpan 50 -> merged window [50,210], gap [a,b]=[50,210]). The first
// step queries around 100 and the source returns only the sub-page [90,109], which does not touch the
// surviving human window [110,210]. After dropping 100 the rebuilt windows are [[110,210]]; the
// no-progress give-up must NOT mark [110,210] covered (the minimal rule skips the cover whenever this
// step dropped a bot anchor). The test scripts the narrow page via the fake hook and then drives the
// human window to completion, asserting every position of [110,210] is archived and the scan terminates.
func TestHistoryPositionalCoexistingBotAndHumanAnchorsNarrowBotPage(t *testing.T) {
	const n = 300
	step := 10 * time.Minute
	start := recentStart(n, step)
	msgs := historyConv("g", n, start, step)
	msgs[100].Mentioned = true
	msgs[100].SenderType = "bot"
	msgs[160].Mentioned = true
	msgs[160].SenderType = "user"

	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true},
		chats: groupChat("g"),
		convs: map[string][]kb.SourceMessage{"g": msgs},
		hook: func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
			if q.Around != "100" {
				return connectorwire.HistoryPage{}, nil, false // let the default fake paging handle it
			}
			// The around-100 page answers only [90,109]: it carries the bot anchor but never reaches
			// the coexisting human window starting at 110.
			page := connectorwire.HistoryPage{
				Messages: slices.Clone(msgs[90:110]),
				More:     true,
				Older:    "90",
				Newer:    "109",
			}
			return page, nil, true
		},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		mr := historyMessages(t, intPtr(50), intPtr(50), false)
		r := mr.Rules[kb.RuleMentions]
		r.IgnoreBotSenders = boolPtr(true)
		mr.Rules[kb.RuleMentions] = r
		s.History[testSource] = kb.HistorySelection{Messages: mr}
	})
	sel, ret := Selection(ht.e)
	chat := planChat{ID: "g", Name: "Group g", Kind: "group", FiledAs: testSource}
	w := historyWork{
		chat: chat,
		id:   kb.ChatID(testSource, "g"),
		need: Need(sel, ret, testSource, chat),
	}
	ht.d.source = testSource
	ht.d.info = src.info
	ht.d.pacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), ht.d.rng, time.UTC, ht.clock.Now(), time.Time{})

	ctx := context.Background()
	// Order the human anchor first so the reverse-indexed Around selection picks pos 100 for the
	// first step (the slice is sorted only after the page parse, as in a resumed/appended state).
	st := &kb.HistoryState{
		Source: testSource, // PutHistoryState requires the source (loadState sets it in the real flow)
		Mode:   kb.HistoryAnchor,
		State:  kb.HistoryRunning,
		Positions: &kb.PositionState{
			Anchors: []kb.PositionAnchor{
				{Pos: 160, At: msgs[160].At},
				{Pos: 100, At: msgs[100].At},
			},
		},
	}

	if _, err := ht.d.stepPositional(ctx, ht.e, w, st); err != nil {
		t.Fatalf("narrow bot step: %v", err)
	}
	if len(st.Positions.Anchors) != 1 || st.Positions.Anchors[0].Pos != 160 {
		t.Fatalf("bot anchor 100 should be dropped and human 160 kept, anchors=%+v", st.Positions.Anchors)
	}
	if len(st.Positions.Have) != 0 {
		t.Fatalf("the surviving human window [110,210] must not be covered by the dropped-bot give-up, Have=%+v", st.Positions.Have)
	}

	for i := 0; i < 200 && !st.Positions.WindowsDone; i++ {
		if _, err := ht.d.stepPositional(ctx, ht.e, w, st); err != nil {
			t.Fatalf("human window step %d: %v", i, err)
		}
	}
	if !st.Positions.WindowsDone {
		t.Fatal("positional scan did not finish (possible gap loop)")
	}

	got := ht.kept("g")
	for _, p := range span(110, 210) { // the whole surviving human window the counterexample would lose
		if !slices.Contains(got, p) {
			t.Fatalf("human window position %d missing; kept=%v", p, got)
		}
	}
	if slices.Contains(got, 100) {
		t.Fatalf("dropped bot anchor #100 must not be archived; kept=%v", got)
	}
}
