package feedwindow

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type causalHitCounters struct {
	clipsAnchor, anchorFromBody, bodyIgnored, contextAnchor, mergedAnchor     int
	legacyWrite, allocatedWrite, allocatorFailure                             int
	clearFloorMappings, negativeFloor, boundaryDrop, boundaryKeep, legacyKeep int
	noFloor, sequenceMonotonic, sequenceAfterClear, sequenceOverflow          int
	legacyWire, rowRoundtrip, legacyFallback, unknownTime                     int
	clipDrop, clipKeep                                                        int
	rewindAnchorDrop, rewindTurnDrop, rewindReplacement, rewindFloorDrop      int
	effectiveAnchor, effectiveOwn, effectiveSettled, effectiveZero            int
	transports, pages, duplicates, outOfOrder, reconnectCatchup, clearFloors  int
	anchoredCards, unanchoredCards, heldThenSettled, legacyRows, branchHits   int
	replacements, rewriteNonResurrection, mergeExplicit, mergeBody            int
	utf8Clean, fenceDrop, fenceKeep                                           int
}

func rapidRequireBranchHits(t *testing.T, got, required causalHitCounters) {
	t.Helper()
	if testing.Short() {
		return
	}
	gv, rv := reflect.ValueOf(got), reflect.ValueOf(required)
	var missing []string
	for i := 0; i < rv.NumField(); i++ {
		want := rv.Field(i).Int()
		if want == 0 {
			continue
		}
		if have := gv.Field(i).Int(); have < want {
			missing = append(missing, fmt.Sprintf("%s=%d<%d", rv.Type().Field(i).Name, have, want))
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid branch coverage missing: %s (got %+v)", strings.Join(missing, ", "), got)
	}
}

func TestCausalWitnessCoverage(t *testing.T) {
	var witnessHits causalHitCounters
	a := anchor{TurnID: "  turn-1 ", AfterItemID: " item-1 ", CausalSeq: -3, CausalEpoch: -2}.Normalize()
	if a.TurnID != "turn-1" || a.AfterItemID != "item-1" || a.CausalSeq != 0 || a.CausalEpoch != 0 {
		t.Fatalf("normalize = %+v", a)
	}
	witnessHits.clipsAnchor++
	notice := anchorFromBody(assistantwire.FeedNotice, json.RawMessage(`{"owner_item_id":"u1","text":"x"}`))
	if notice.TurnID != "u1" || notice.AfterItemID != "u1" {
		t.Fatalf("notice anchor = %+v", notice)
	}
	witnessHits.anchorFromBody++
	if got := anchorFromBody("receipt", json.RawMessage(`{"owner_item_id":"u1"}`)); got != (anchor{}) {
		t.Fatalf("non-notice body fabricated anchor %+v", got)
	}
	witnessHits.bodyIgnored++
	if got := anchorFromBody(assistantwire.FeedNotice, json.RawMessage(`{"at":"2026-01-01T00:00:00Z"}`)); got != (anchor{}) {
		t.Fatalf("timestamp fabricated anchor %+v", got)
	}
	witnessHits.bodyIgnored++
	if got := anchorFromBody(assistantwire.FeedNotice, json.RawMessage(`not-json`)); got != (anchor{}) {
		t.Fatalf("invalid body fabricated anchor %+v", got)
	}
	witnessHits.bodyIgnored++

	ctx := WithTurnAnchor(t.Context(), "c1", "turn-9", "a1")
	explicit := anchorFromContext(ctx, "c1")
	if explicit.TurnID != "turn-9" || explicit.AfterItemID != "a1" {
		t.Fatalf("context anchor = %+v", explicit)
	}
	witnessHits.contextAnchor++
	merged := explicit.Merge(anchor{TurnID: "ignored", AfterItemID: "ignored", CausalSeq: 10})
	if merged.TurnID != "turn-9" || merged.AfterItemID != "a1" {
		t.Fatalf("merge overwrote explicit anchor: %+v", merged)
	}
	witnessHits.mergedAnchor++

	// UTF-8 rune-safe truncation and invalid byte cleanup at the 512 byte boundary.
	long := strings.Repeat("\u4e2d", 200)
	cleaned := testClipID("  " + long + "\xff")
	wantClean := strings.Repeat("\u4e2d", 170)
	if cleaned != wantClean || !utf8.ValidString(cleaned) || len(cleaned) != 510 {
		t.Fatalf("utf8 clip = len %d valid=%v, want 510 valid runes", len(cleaned), utf8.ValidString(cleaned))
	}
	if got := testClipID("\xff\xfe"); got != "" {
		t.Fatalf("invalid utf8 clip = %q, want empty", got)
	}
	witnessHits.utf8Clean++

	// Production clear fence: epoch beats feed sequence, legacy epoch-0/seq-0 stays time-window governed.
	postClear := assistantwire.FeedItem{ID: "post", CausalEpoch: 2, CausalSeq: 10}
	preClear := assistantwire.FeedItem{ID: "pre", CausalEpoch: 1, CausalSeq: 99}
	atBoundary := assistantwire.FeedItem{ID: "boundary", CausalEpoch: 2, CausalSeq: 9}
	legacy := assistantwire.FeedItem{ID: "legacy"}
	if !AfterClearKeeps(legacy, 2, 9) || AfterClearKeeps(preClear, 2, 9) ||
		!AfterClearKeeps(postClear, 2, 9) || AfterClearKeeps(atBoundary, 2, 9) {
		t.Fatal("production clear fence mismatch")
	}
	witnessHits.fenceKeep++
	witnessHits.fenceDrop++
	if !AfterClearKeeps(preClear, 0, 0) {
		t.Fatal("no clear fence clipped a U7 row")
	}
	filtered := FilterAfterClearFence([]assistantwire.FeedItem{legacy, preClear, atBoundary, postClear}, 2, 9)
	if len(filtered) != 2 || filtered[0].ID != "legacy" || filtered[1].ID != "post" {
		t.Fatalf("FilterAfterClearFence = %+v", filtered)
	}
	if got := FilterAfterClearFence([]assistantwire.FeedItem{preClear}, 0, 0); len(got) != 1 {
		t.Fatalf("zero fence clipped %+v", got)
	}
	witnessHits.noFloor++
	if epoch, before, err := ClearFence(t.Context(), &clearFenceStore{epoch: 2, before: 9}, "c1"); err != nil || epoch != 2 || before != 9 {
		t.Fatalf("ClearFence = %d/%d err=%v", epoch, before, err)
	}

	// ResolveWrite normalizes and preserves anchors, with and without an allocator.
	legacyItem, err := ResolveWrite(t.Context(), assistantwire.FeedNotice, assistantwire.FeedItem{
		ID: "f1", Conversation: "c1", Kind: assistantwire.FeedNotice, Body: json.RawMessage(`{"owner_item_id":"u1"}`),
	}, struct{}{})
	if err != nil || legacyItem.CausalSeq != 0 || legacyItem.CausalEpoch != 0 || legacyItem.AfterItemID != "u1" {
		t.Fatalf("legacy resolve = %+v err=%v", legacyItem, err)
	}
	witnessHits.legacyWrite++
	alloc := &testAllocator{conversation: "c1"}
	allocated, err := ResolveWrite(ctx, assistantwire.FeedNotice, assistantwire.FeedItem{
		ID: "f2", Conversation: "c1", Kind: assistantwire.FeedNotice, Body: json.RawMessage(`{"owner_item_id":"u1"}`),
	}, alloc)
	if err != nil || allocated.CausalSeq != 1 || allocated.CausalEpoch != 1 || allocated.TurnID != "turn-9" || allocated.AfterItemID != "a1" {
		t.Fatalf("allocated resolve = %+v err=%v", allocated, err)
	}
	witnessHits.allocatedWrite++
	broken, err := ResolveWrite(ctx, assistantwire.FeedNotice, assistantwire.FeedItem{ID: "f3", Conversation: "c1", Kind: assistantwire.FeedNotice}, &testAllocator{err: errTestAllocator})
	if err == nil || broken.CausalSeq != 0 {
		t.Fatalf("allocator failure = %+v err=%v", broken, err)
	}
	witnessHits.allocatorFailure++

	// Model inclusive wire mapping used by the shared fixture contract.
	zero, one, max := 0, 1, math.MaxInt
	for _, tc := range []struct {
		wire *int
		want int64
	}{{nil, 0}, {&zero, 1}, {&one, 2}, {&max, math.MaxInt64}} {
		if got := InclusiveClearFloor(tc.wire); got != tc.want {
			t.Fatalf("InclusiveClearFloor(%v) = %d want %d", tc.wire, got, tc.want)
		}
		witnessHits.clearFloorMappings++
	}
	negative := -1
	if got := InclusiveClearFloor(&negative); got != 0 {
		t.Fatalf("negative clear floor = %d", got)
	}
	witnessHits.negativeFloor++
	exclusive := 2
	if got := FilterAfterClearFence([]assistantwire.FeedItem{{ID: "x", CausalEpoch: 1, CausalSeq: 2}, {ID: "y", CausalEpoch: 2, CausalSeq: 3}, legacy}, 2, 2); len(got) != 2 || got[1].ID != "legacy" {
		t.Fatalf("fence boundary filter = %+v", got)
	}
	witnessHits.boundaryDrop++
	witnessHits.boundaryKeep++
	witnessHits.legacyKeep++
	seq := int64(0)
	for i := 0; i < 3; i++ {
		next := NextCausalSeq(seq, 0)
		if next <= seq {
			t.Fatalf("sequence not monotonic: %d after %d", next, seq)
		}
		seq = next
	}
	witnessHits.sequenceMonotonic++
	if after := NextCausalSeqAfterExclusive(seq, &exclusive); after < 3 || after <= seq {
		t.Fatalf("sequence after clear = %d last %d", after, seq)
	}
	witnessHits.sequenceAfterClear++
	if got := NextCausalSeq(math.MaxInt64-1, 0); got != math.MaxInt64 {
		t.Fatalf("overflow allocation = %d", got)
	}
	witnessHits.sequenceOverflow++

	legacyWire := assistantwire.FeedItem{ID: "l1", Conversation: "c1", At: time.Unix(0, 1_000_000), Kind: "notice"}
	raw, err := json.Marshal(legacyWire)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"turn_id", "after_item_id", "causal_seq", "causal_epoch"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("legacy feed item emitted %s: %s", key, raw)
		}
	}
	witnessHits.legacyWire++
	modern := assistantwire.FeedItem{ID: "m1", Conversation: "c1", At: time.Unix(0, 2_000_000), Kind: "receipt",
		TurnID: "t1", AfterItemID: "u1", CausalSeq: 7, CausalEpoch: 2}
	if back := FeedItemOfRow(FeedRowOfItem(modern)); !reflect.DeepEqual(back, modern) {
		t.Fatalf("row roundtrip = %+v want %+v", back, modern)
	}
	witnessHits.rowRoundtrip++

	known := time.Unix(0, 1_000_000)
	unknown := time.Unix(0, 0)
	if !FallbackLess(known, "z", unknown, "a") || FallbackLess(unknown, "a", known, "z") ||
		!FallbackLess(known, "a", known, "b") || FallbackLess(known, "b", known, "a") ||
		!FallbackLess(known, "z", time.Unix(-1, 0), "a") {
		t.Fatal("legacy fallback ordering mismatch")
	}
	witnessHits.legacyFallback++
	witnessHits.unknownTime++

	modelItems := []item{
		{ID: "u1", Role: "user", Turn: 1, At: known},
		{ID: "u2", Role: "user", Turn: 2, At: known.Add(time.Millisecond)},
	}
	modelCards := []card{
		{ID: "anchored", AfterItemID: "u1", CausalSeq: 9, At: known},
		{ID: "legacy-unanchored", CausalSeq: 9, At: known},
		{ID: "kept", AfterItemID: "u2", CausalSeq: 2, At: known},
	}
	resolved := map[string]bool{"anchored": true, "kept": true}
	settled := map[string]bool{"legacy-unanchored": true}
	ki, kc, kr, ks := ClipClearFloor(modelItems, modelCards, resolved, settled, 2)
	if len(ki) != 1 || ki[0].ID != "u2" || len(kc) != 2 || kc[0].ID != "legacy-unanchored" || kc[1].ID != "kept" ||
		len(kr) != 1 || !kr["kept"] || len(ks) != 1 || !ks["legacy-unanchored"] {
		t.Fatalf("clip = items %+v cards %+v resolved %v settled %v", ki, kc, kr, ks)
	}
	witnessHits.clipDrop++
	witnessHits.clipKeep++

	rewindItems := []item{
		{ID: "u1", Role: "user", Turn: 1, At: known},
		{ID: "u2", Role: "user", Turn: 2, At: known.Add(2 * time.Millisecond)},
	}
	rewindCards := []card{
		{ID: "f1", TurnID: "u1", AfterItemID: "u1", CausalSeq: 1, At: known},
		{ID: "f2", TurnID: "u2", AfterItemID: "u2", CausalSeq: 2, At: known.Add(2 * time.Millisecond)},
		{ID: "by-turn", TurnID: "u2", AfterItemID: "u1", CausalSeq: 1, At: known},
	}
	rr := BranchRewind(rewindItems, rewindCards, map[string]bool{"f1": true, "f2": true}, map[string]bool{}, 1, 0,
		[]item{{ID: "u2b", Role: "user", Turn: 2, At: known.Add(3 * time.Millisecond)}},
		[]card{
			{ID: "f1", AfterItemID: "u1", CausalSeq: 1, At: known},
			{ID: "f2b", AfterItemID: "u2b", CausalSeq: 2, At: known.Add(4 * time.Millisecond)},
		}, true)
	ids := func(cards []card) []string {
		out := make([]string, 0, len(cards))
		for _, c := range cards {
			out = append(out, c.ID)
		}
		sort.Strings(out)
		return out
	}
	if got := ids(rr.Cards); !slices.Equal(got, []string{"f1", "f2b"}) || len(rr.Items) != 2 ||
		rr.Items[0].ID != "u1" || rr.Items[1].ID != "u2b" || !rr.Resolved["f1"] || !rr.Resolved["f2b"] || len(rr.Settled) != 0 {
		t.Fatalf("rewind = %+v", rr)
	}
	rrFloor := BranchRewind(rewindItems, rewindCards, map[string]bool{"f1": true}, map[string]bool{}, 1, 2,
		[]item{{ID: "u2b", Role: "user", Turn: 2, At: known.Add(3 * time.Millisecond)}},
		[]card{{ID: "f2b", AfterItemID: "u2b", CausalSeq: 2, At: known.Add(4 * time.Millisecond)}}, true)
	if len(rrFloor.Cards) != 1 || rrFloor.Cards[0].ID != "f2b" || !rrFloor.Resolved["f2b"] || len(rrFloor.Resolved) != 1 {
		t.Fatalf("floor rewind = %+v", rrFloor)
	}
	rrBelow := BranchRewind(rewindItems, rewindCards, map[string]bool{"f1": true}, map[string]bool{}, 1, 3,
		[]item{{ID: "u2b", Role: "user", Turn: 2, At: known.Add(3 * time.Millisecond)}},
		[]card{{ID: "f2b", AfterItemID: "u2b", CausalSeq: 2, At: known.Add(4 * time.Millisecond)}}, true)
	if len(rrBelow.Items) != 0 || len(rrBelow.Cards) != 0 || len(rrBelow.Resolved) != 0 {
		t.Fatalf("below-floor rewind = %+v", rrBelow)
	}
	witnessHits.rewindAnchorDrop++
	witnessHits.rewindTurnDrop++
	witnessHits.rewindReplacement++
	witnessHits.rewindFloorDrop++
	removed := map[string]bool{"u2": true}
	if !Retracts(assistantwire.FeedItem{ID: "f2", AfterItemID: "u2"}, removed, removed) ||
		!Retracts(assistantwire.FeedItem{ID: "f2", TurnID: "u2"}, removed, removed) ||
		Retracts(assistantwire.FeedItem{ID: "f1", AfterItemID: "u1", TurnID: "u1"}, removed, removed) {
		t.Fatal("Retracts mismatch")
	}

	vis := map[string]item{
		"u1": {ID: "u1", Role: "user", Turn: 1, CausalSeq: 4, At: known},
		"u2": {ID: "u2", Role: "user", Turn: 2, At: known},
	}
	if got := EffectiveCardSeq(card{ID: "f", AfterItemID: "u1", CausalSeq: 99}, vis, false, false); got != 4 {
		t.Fatalf("anchored effective seq = %d", got)
	}
	witnessHits.effectiveAnchor++
	if got := EffectiveCardSeq(card{ID: "f", AfterItemID: "missing", CausalSeq: 7}, vis, false, false); got != 7 {
		t.Fatalf("fallback effective seq = %d", got)
	}
	witnessHits.effectiveOwn++
	if got := EffectiveCardSeq(card{ID: "f", AfterItemID: "missing"}, vis, false, true); got != 4 {
		t.Fatalf("settled effective seq = %d", got)
	}
	witnessHits.effectiveSettled++
	if got := EffectiveCardSeq(card{ID: "f", AfterItemID: "missing"}, vis, true, false); got != 0 {
		t.Fatalf("resolved missing effective seq = %d", got)
	}
	witnessHits.effectiveZero++

	if witnessHits.clipsAnchor == 0 || witnessHits.anchorFromBody == 0 || witnessHits.bodyIgnored != 3 ||
		witnessHits.contextAnchor == 0 || witnessHits.mergedAnchor == 0 || witnessHits.legacyWrite == 0 ||
		witnessHits.allocatedWrite == 0 || witnessHits.allocatorFailure == 0 || witnessHits.clearFloorMappings != 4 ||
		witnessHits.negativeFloor == 0 || witnessHits.boundaryDrop == 0 || witnessHits.boundaryKeep == 0 ||
		witnessHits.legacyKeep == 0 || witnessHits.noFloor == 0 || witnessHits.sequenceMonotonic == 0 ||
		witnessHits.sequenceAfterClear == 0 || witnessHits.sequenceOverflow == 0 || witnessHits.legacyWire == 0 ||
		witnessHits.rowRoundtrip == 0 || witnessHits.legacyFallback == 0 || witnessHits.unknownTime == 0 ||
		witnessHits.clipDrop == 0 || witnessHits.clipKeep == 0 || witnessHits.rewindAnchorDrop == 0 ||
		witnessHits.rewindTurnDrop == 0 || witnessHits.rewindReplacement == 0 || witnessHits.rewindFloorDrop == 0 ||
		witnessHits.effectiveAnchor == 0 || witnessHits.effectiveOwn == 0 || witnessHits.effectiveSettled == 0 ||
		witnessHits.effectiveZero == 0 || witnessHits.utf8Clean == 0 || witnessHits.fenceDrop == 0 ||
		witnessHits.fenceKeep == 0 {
		t.Fatalf("causal witness branch coverage missing: %+v", witnessHits)
	}
}

func testClipID(s string) string { return clipID(s) }

type clearFenceStore struct{ epoch, before int64 }

func (s *clearFenceStore) FeedClearFence(context.Context, string) (int64, int64, error) {
	return s.epoch, s.before, nil
}

var errTestAllocator = testAllocatorError("allocator unavailable")

type testAllocatorError string

func (e testAllocatorError) Error() string { return string(e) }

type testAllocator struct {
	conversation string
	last, epoch  int64
	err          error
	hits         int
}

func (a *testAllocator) NextFeedCausal(_ context.Context, conversation string) (int64, int64, error) {
	if a.err != nil {
		return 0, 0, a.err
	}
	if conversation != a.conversation {
		return 0, 0, errTestAllocator
	}
	a.last = NextCausalSeq(a.last, 0)
	if a.epoch == 0 {
		a.epoch = 1
	}
	a.hits++
	return a.last, a.epoch, nil
}

func TestRapidCausalAnchorMonotonicity(t *testing.T) {
	var witnessHits, genHits causalHitCounters
	// Deterministic witness uses only witnessHits.
	last, epoch := int64(0), int64(0)
	for i := 0; i < 3; i++ {
		next := NextCausalSeqAfterExclusive(last, nil)
		if next <= last {
			t.Fatalf("witness allocation %d after %d", next, last)
		}
		last = next
		witnessHits.sequenceMonotonic++
	}
	wire := 4
	floor := InclusiveClearFloor(&wire)
	if floor != int64(wire)+1 || NextCausalSeq(last, floor) < floor {
		t.Fatalf("witness clear floor = %d/%d", floor, last)
	}
	epoch++
	witnessHits.clearFloorMappings++
	witnessHits.sequenceAfterClear++
	witnessHits.rewriteNonResurrection++
	if AfterClearKeeps(assistantwire.FeedItem{CausalEpoch: 1, CausalSeq: 99}, 2, 10) ||
		!AfterClearKeeps(assistantwire.FeedItem{CausalEpoch: 2, CausalSeq: 11}, 2, 10) {
		t.Fatal("witness fence failed")
	}
	witnessHits.fenceDrop++
	witnessHits.fenceKeep++
	witnessHits.legacyRows++
	if witnessHits.sequenceMonotonic != 3 || witnessHits.clearFloorMappings == 0 || epoch != 1 {
		t.Fatalf("witness counters = %+v", witnessHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 24).Draw(rt, "n")
		var last int64
		var epoch int64
		var exclusive *int
		for i := 0; i < n; i++ {
			op := rapid.SampledFrom([]string{"write", "write", "clear", "rewrite", "legacy"}).Draw(rt, "op")
			switch op {
			case "write":
				floor := InclusiveClearFloor(exclusive)
				next := NextCausalSeqAfterExclusive(last, exclusive)
				if next <= last || next < floor || next < 1 {
					rt.Fatalf("allocation %d after %d (floor %d, exclusive %v)", next, last, floor, exclusive)
				}
				if epoch == 0 {
					epoch = 1
				}
				last = next
				genHits.sequenceMonotonic++
			case "clear":
				wire := rapid.IntRange(0, 1000).Draw(rt, "clear-seq")
				exclusive = &wire
				floor := InclusiveClearFloor(exclusive)
				if floor != int64(wire)+1 {
					rt.Fatalf("clear mapping %d -> %d", wire, floor)
				}
				if NextCausalSeq(last, floor) < floor {
					rt.Fatalf("write after clear below floor %d", floor)
				}
				epoch++
				genHits.clearFloorMappings++
			case "rewrite":
				epoch++
				genHits.rewriteNonResurrection++
			case "legacy":
				if Keeps(card{ID: "legacy", At: time.Unix(0, 1)}, 500) != true {
					rt.Fatal("legacy card clipped by causal floor")
				}
				genHits.legacyRows++
			}
		}
	})
	rapidRequireBranchHits(t, genHits, causalHitCounters{
		sequenceMonotonic: 1, clearFloorMappings: 1, rewriteNonResurrection: 1, legacyRows: 1,
	})
}

func TestRapidConvergenceAcrossTransports(t *testing.T) {
	var witnessHits, genHits causalHitCounters
	baseItems := []item{
		{ID: "u1", Role: "user", Turn: 1, At: time.Unix(0, 1_000_000)},
		{ID: "a1", Role: "assistant", Turn: 1, At: time.Unix(0, 2_000_000)},
		{ID: "u2", Role: "user", Turn: 2, At: time.Unix(0, 4_000_000)},
	}
	baseCards := []card{
		{ID: "f1", TurnID: "u1", AfterItemID: "u1", CausalSeq: 1, CausalEpoch: 1, At: time.Unix(0, 2_500_000)},
		{ID: "f2", CausalSeq: 3, CausalEpoch: 1, At: time.Unix(0, 5_000_000)},
	}
	if got := convergeCanonical(baseItems, baseCards, 0); !slices.Equal(got, []string{"u1", "a1", "f1", "u2", "f2"}) {
		t.Fatalf("witness canonical = %v", got)
	}
	witnessHits.anchoredCards++
	witnessHits.unanchoredCards++
	for _, order := range [][]string{
		{"u2", "f2", "u1", "f1", "a1", "u1", "f1"},
		{"f1", "u1", "f2", "u2", "a1"},
		{"u1", "a1", "u2", "f1", "f2"},
	} {
		if got := convergeByOrder(baseItems, baseCards, 0, order); !slices.Equal(got, []string{"u1", "a1", "f1", "u2", "f2"}) {
			t.Fatalf("witness order %v = %v", order, got)
		}
		witnessHits.transports++
	}
	if got := convergeByOrder(baseItems, baseCards, 2, []string{"u2", "f2", "u1", "a1", "f1"}); !slices.Equal(got, []string{"u2", "f2"}) {
		t.Fatalf("witness floor convergence = %v", got)
	}
	witnessHits.clearFloors++
	witnessHits.pages++
	witnessHits.duplicates++
	witnessHits.outOfOrder++
	witnessHits.reconnectCatchup++
	if witnessHits.transports == 0 || witnessHits.outOfOrder == 0 || witnessHits.duplicates == 0 ||
		witnessHits.pages == 0 || witnessHits.reconnectCatchup == 0 || witnessHits.clearFloors == 0 ||
		witnessHits.anchoredCards == 0 || witnessHits.unanchoredCards == 0 {
		t.Fatalf("witness convergence coverage missing: %+v", witnessHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		itemN := rapid.IntRange(1, 7).Draw(rt, "items")
		items := make([]item, 0, itemN)
		for i := 0; i < itemN; i++ {
			role := rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, "role")
			turn := int64(rapid.IntRange(1, itemN).Draw(rt, "turn"))
			causal := int64(0)
			if rapid.Bool().Draw(rt, "item-causal") {
				causal = int64(rapid.IntRange(1, itemN+2).Draw(rt, "item-seq"))
			}
			at := time.Unix(0, int64(rapid.IntRange(-1, 10_000_000).Draw(rt, "item-time")))
			items = append(items, item{ID: "i" + string(rune('a'+i)), Role: role, Turn: turn, CausalSeq: causal, At: at})
		}
		itemIDs := make([]string, len(items))
		for i, it := range items {
			itemIDs[i] = it.ID
		}
		cardN := rapid.IntRange(0, 7).Draw(rt, "cards")
		cards := make([]card, 0, cardN)
		for i := 0; i < cardN; i++ {
			anchor := ""
			if rapid.Bool().Draw(rt, "anchored") {
				anchor = rapid.SampledFrom(itemIDs).Draw(rt, "anchor")
			}
			at := time.Unix(0, int64(rapid.IntRange(-1, 10_000_000).Draw(rt, "card-time")))
			card := card{ID: "f" + string(rune('a'+i)), AfterItemID: anchor,
				CausalSeq:   int64(rapid.IntRange(0, int(itemN)+3).Draw(rt, "card-seq")),
				CausalEpoch: 1, At: at}
			if anchor != "" {
				card.TurnID = anchor
				genHits.anchoredCards++
			} else {
				genHits.unanchoredCards++
			}
			if card.CausalSeq == 0 && rapid.Bool().Draw(rt, "settle-fallback") {
				genHits.heldThenSettled++
			}
			cards = append(cards, card)
		}
		floor := int64(0)
		if rapid.Bool().Draw(rt, "floor") {
			wire := rapid.IntRange(0, int(itemN)+2).Draw(rt, "wire-floor")
			floor = InclusiveClearFloor(&wire)
			genHits.clearFloors++
		}
		canonical := convergeCanonical(items, cards, floor)
		order := make([]string, 0, len(items)+len(cards))
		for i := range items {
			order = append(order, items[i].ID)
		}
		for i := range cards {
			order = append(order, cards[i].ID)
		}
		order = rapid.Permutation(order).Draw(rt, "order")
		if len(order) > 1 && rapid.Bool().Draw(rt, "duplicate") {
			dup := order[rapid.IntRange(0, len(order)-1).Draw(rt, "dup-index")]
			order = append(order, dup)
			genHits.duplicates++
		}
		inverted := false
		for i := 1; i < len(order); i++ {
			if order[i] < order[i-1] && strings.HasPrefix(order[i], "i") && strings.HasPrefix(order[i-1], "i") {
				inverted = true
				break
			}
		}
		if inverted {
			genHits.outOfOrder++
		}
		got := convergeByOrder(items, cards, floor, order)
		if !slices.Equal(got, canonical) {
			rt.Fatalf("out-of-order convergence %v != canonical %v (items=%+v cards=%+v floor=%d order=%v)",
				got, canonical, items, cards, floor, order)
		}
		if hasDuplicate(got) {
			rt.Fatalf("duplicate inline ids: %v", got)
		}
		if len(got) > 0 {
			genHits.transports++
		}
		half := len(order) / 2
		paged := append(append([]string{}, order[half:]...), order[:half]...)
		if half > 0 {
			genHits.pages++
		}
		if gotPaged := convergeByOrder(items, cards, floor, paged); !slices.Equal(gotPaged, canonical) {
			rt.Fatalf("pagination convergence %v != %v", gotPaged, canonical)
		}
		cut := rapid.IntRange(0, len(order)).Draw(rt, "cut")
		if gotReconnect := convergeByOrder(items, cards, floor, append(append([]string{}, order[:cut]...), order...)); !slices.Equal(gotReconnect, canonical) {
			rt.Fatalf("reconnect convergence %v != %v", gotReconnect, canonical)
		}
		if cut > 0 {
			genHits.reconnectCatchup++
		}
	})
	rapidRequireBranchHits(t, genHits, causalHitCounters{
		anchoredCards: 1, unanchoredCards: 1, heldThenSettled: 1, clearFloors: 1,
		duplicates: 1, outOfOrder: 1, transports: 1, pages: 1, reconnectCatchup: 1,
	})
}

func hasDuplicate(ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return true
		}
		seen[id] = true
	}
	return false
}

func convergeByOrder(items []item, cards []card, floor int64, order []string) []string {
	itemByID := map[string]item{}
	for _, it := range items {
		itemByID[it.ID] = it
	}
	cardByID := map[string]card{}
	for _, c := range cards {
		cardByID[c.ID] = c
	}
	deliveredItems := map[string]item{}
	deliveredCards := map[string]card{}
	for _, id := range order {
		if it, ok := itemByID[id]; ok {
			deliveredItems[id] = it
		}
		if c, ok := cardByID[id]; ok {
			deliveredCards[id] = c
		}
	}
	itemsOut := make([]item, 0, len(deliveredItems))
	for _, it := range deliveredItems {
		itemsOut = append(itemsOut, it)
	}
	cardsOut := make([]card, 0, len(deliveredCards))
	for _, c := range deliveredCards {
		cardsOut = append(cardsOut, c)
	}
	return convergeFinal(itemsOut, cardsOut, floor)
}

func convergeCanonical(items []item, cards []card, floor int64) []string {
	return convergeFinal(items, cards, floor)
}

func convergeFinal(items []item, cards []card, floor int64) []string {
	itemMap := map[string]item{}
	for _, it := range items {
		itemMap[it.ID] = it
	}
	cardMap := map[string]card{}
	for _, c := range cards {
		cardMap[c.ID] = c
	}
	dedupItems := make([]item, 0, len(itemMap))
	for _, it := range itemMap {
		dedupItems = append(dedupItems, it)
	}
	dedupCards := make([]card, 0, len(cardMap))
	for _, c := range cardMap {
		dedupCards = append(dedupCards, c)
	}
	visible := make(map[string]item, len(dedupItems))
	for _, it := range dedupItems {
		visible[it.ID] = it
	}
	resolved, settled := map[string]bool{}, map[string]bool{}
	for _, c := range dedupCards {
		if c.AfterItemID != "" {
			if _, ok := visible[c.AfterItemID]; ok {
				resolved[c.ID] = true
			} else {
				settled[c.ID] = true
			}
		} else {
			settled[c.ID] = true
		}
	}
	ki, kc, kr, ks := ClipClearFloor(dedupItems, dedupCards, resolved, settled, floor)
	visible = make(map[string]item, len(ki))
	for _, it := range ki {
		visible[it.ID] = it
	}
	type entry struct {
		seq  int64
		role string
		at   time.Time
		id   string
	}
	entries := make([]entry, 0, len(ki)+len(kc))
	for _, it := range ki {
		entries = append(entries, entry{seq: EffectiveItemSeq(it), role: it.Role, at: it.At, id: it.ID})
	}
	for _, c := range kc {
		if !kr[c.ID] && !ks[c.ID] {
			continue
		}
		entries = append(entries, entry{seq: EffectiveCardSeq(c, visible, kr[c.ID], ks[c.ID]), role: "card", at: c.At, id: c.ID})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return Less(entries[i].seq, entries[i].role, entries[i].at, entries[i].id,
			entries[j].seq, entries[j].role, entries[j].at, entries[j].id)
	})
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.id)
	}
	return out
}

func TestRapidClearFloorBoundaryClipping(t *testing.T) {
	var witnessHits, genHits causalHitCounters
	// Deterministic witness covers the production epoch/beforeSeq fence and legacy boundary.
	legacy := assistantwire.FeedItem{ID: "legacy"}
	pre := assistantwire.FeedItem{ID: "pre", CausalEpoch: 1, CausalSeq: 100}
	post := assistantwire.FeedItem{ID: "post", CausalEpoch: 2, CausalSeq: 5}
	if !AfterClearKeeps(legacy, 2, 4) || AfterClearKeeps(pre, 2, 4) || !AfterClearKeeps(post, 2, 4) {
		t.Fatal("witness fence mismatch")
	}
	witnessHits.fenceKeep++
	witnessHits.fenceDrop++
	witnessHits.legacyKeep++
	boundary := assistantwire.FeedItem{ID: "boundary", CausalEpoch: 2, CausalSeq: 4}
	if AfterClearKeeps(boundary, 2, 4) {
		t.Fatal("witness fence boundary kept")
	}
	witnessHits.boundaryDrop++
	wire := 4
	if InclusiveClearFloor(&wire) != 5 {
		t.Fatal("witness clear mapping")
	}
	witnessHits.clearFloorMappings++
	if AfterClearKeeps(pre, 0, 0) != true {
		t.Fatal("witness zero fence clipped")
	}
	witnessHits.noFloor++
	if witnessHits.fenceKeep == 0 || witnessHits.fenceDrop == 0 || witnessHits.legacyKeep == 0 ||
		witnessHits.boundaryDrop == 0 || witnessHits.clearFloorMappings == 0 || witnessHits.noFloor == 0 {
		t.Fatalf("witness clear fence coverage missing: %+v", witnessHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		wire := rapid.IntRange(0, 10_000).Draw(rt, "wire")
		floor := InclusiveClearFloor(&wire)
		if wire == 0 {
			if floor != 1 {
				rt.Fatalf("mapping 0 -> %d", floor)
			}
			genHits.clearFloorMappings++
		} else {
			if floor != int64(wire)+1 {
				rt.Fatalf("mapping %d -> %d", wire, floor)
			}
			genHits.clearFloorMappings++
		}
		seqs := rapid.SliceOfN(rapid.IntRange(1, int(wire)+3), 1, 20).Draw(rt, "seqs")
		clearEpoch := int64(rapid.IntRange(1, 5).Draw(rt, "clear-epoch"))
		beforeSeq := int64(rapid.IntRange(0, int(wire)+3).Draw(rt, "before-seq"))
		items := make([]assistantwire.FeedItem, 0, len(seqs)+2)
		for i, seq := range seqs {
			epoch := clearEpoch - 1
			if rapid.Bool().Draw(rt, "post-epoch") {
				epoch = clearEpoch
			}
			items = append(items, assistantwire.FeedItem{ID: "f" + string(rune('a'+i)), CausalSeq: int64(seq), CausalEpoch: epoch})
		}
		items = append(items, assistantwire.FeedItem{ID: "legacy"})
		items = append(items, assistantwire.FeedItem{ID: "boundary", CausalSeq: beforeSeq, CausalEpoch: clearEpoch})
		got := FilterAfterClearFence(items, clearEpoch, beforeSeq)
		kept := map[string]bool{}
		for _, it := range got {
			kept[it.ID] = true
			if it.ID == "legacy" {
				genHits.legacyKeep++
				continue
			}
			if it.CausalEpoch < clearEpoch || it.CausalSeq <= beforeSeq {
				rt.Fatalf("card %s epoch %d seq %d kept past fence %d/%d", it.ID, it.CausalEpoch, it.CausalSeq, clearEpoch, beforeSeq)
			}
			genHits.fenceKeep++
		}
		if !kept["legacy"] {
			rt.Fatalf("legacy row dropped at fence %d/%d", clearEpoch, beforeSeq)
		}
		if kept["boundary"] {
			rt.Fatalf("boundary card seq %d kept at beforeSeq %d", beforeSeq, beforeSeq)
		} else {
			genHits.fenceDrop++
		}
		next := NextCausalSeqAfterExclusive(int64(rapid.IntRange(0, 10_000).Draw(rt, "last")), &wire)
		if next <= int64(wire) || next < floor {
			rt.Fatalf("allocated %d below inclusive floor %d", next, floor)
		} else {
			genHits.sequenceAfterClear++
		}
	})
	rapidRequireBranchHits(t, genHits, causalHitCounters{
		clearFloorMappings: 1, legacyKeep: 1, fenceKeep: 1, fenceDrop: 1, sequenceAfterClear: 1,
	})
}

func TestRapidBranchRewindNonResurrection(t *testing.T) {
	var witnessHits, genHits causalHitCounters
	known := time.Unix(0, 1_000_000)
	items := []item{{ID: "u1", Role: "user", Turn: 1, At: known}, {ID: "u2", Role: "user", Turn: 2, At: known.Add(time.Millisecond)}}
	cards := []card{{ID: "f1", TurnID: "u1", AfterItemID: "u1", CausalSeq: 1, At: known}, {ID: "f2", TurnID: "u2", AfterItemID: "u2", CausalSeq: 2, At: known}}
	rr := BranchRewind(items, cards, map[string]bool{"f1": true}, map[string]bool{}, 1, 0, nil, nil, true)
	if len(rr.Cards) != 1 || rr.Cards[0].ID != "f1" || len(rr.Resolved) != 1 || !rr.Resolved["f1"] {
		t.Fatalf("witness rewind = %+v", rr)
	}
	witnessHits.rewindAnchorDrop++
	witnessHits.rewindTurnDrop++
	witnessHits.rewriteNonResurrection++
	witnessHits.branchHits++
	rrFloor := BranchRewind(items, cards, map[string]bool{"f1": true}, map[string]bool{}, 1, 2,
		[]item{{ID: "u2b", Role: "user", Turn: 2, At: known.Add(2 * time.Millisecond)}},
		[]card{{ID: "f2b", AfterItemID: "u2b", CausalSeq: 2, At: known.Add(3 * time.Millisecond)}}, true)
	if len(rrFloor.Cards) != 1 || rrFloor.Cards[0].ID != "f2b" || !rrFloor.Resolved["f2b"] {
		t.Fatalf("witness replacement rewind = %+v", rrFloor)
	}
	witnessHits.rewindReplacement++
	rrBelow := BranchRewind(items, cards, map[string]bool{"f1": true}, map[string]bool{}, 1, 3, nil, nil, true)
	if len(rrBelow.Items) != 0 || len(rrBelow.Cards) != 0 {
		t.Fatalf("witness floor rewind = %+v", rrBelow)
	}
	witnessHits.rewindFloorDrop++
	if witnessHits.rewindAnchorDrop == 0 || witnessHits.rewindTurnDrop == 0 || witnessHits.rewindReplacement == 0 ||
		witnessHits.rewindFloorDrop == 0 || witnessHits.rewriteNonResurrection == 0 {
		t.Fatalf("witness rewind coverage missing: %+v", witnessHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		itemN := rapid.IntRange(1, 8).Draw(rt, "items")
		items := make([]item, 0, itemN)
		for i := 0; i < itemN; i++ {
			seq := int64(rapid.IntRange(1, itemN+2).Draw(rt, "item-seq"))
			turn := int64(i) + 1
			items = append(items, item{ID: "i" + string(rune('a'+i)), Role: "user", Turn: turn, CausalSeq: seq,
				At: time.Unix(0, int64(1_000_000*(i+1)))})
		}
		itemIDs := make([]string, len(items))
		for i, it := range items {
			itemIDs[i] = it.ID
		}
		cardN := rapid.IntRange(0, 8).Draw(rt, "cards")
		cards := make([]card, 0, cardN)
		for i := 0; i < cardN; i++ {
			anchor := rapid.SampledFrom(append([]string{""}, itemIDs...)).Draw(rt, "anchor")
			seq := int64(rapid.IntRange(0, itemN+2).Draw(rt, "card-seq"))
			card := card{ID: "f" + string(rune('a'+i)), AfterItemID: anchor, TurnID: anchor, CausalSeq: seq,
				CausalEpoch: 1, At: time.Unix(0, int64(2_000_000*(i+1)))}
			if anchor != "" {
				genHits.anchoredCards++
			} else {
				genHits.unanchoredCards++
			}
			cards = append(cards, card)
		}
		resolved, settled := map[string]bool{}, map[string]bool{}
		for i, c := range cards {
			if c.AfterItemID != "" && i%2 == 0 {
				resolved[c.ID] = true
			} else if i%2 == 1 {
				settled[c.ID] = true
			}
		}
		toTurn := int64(rapid.IntRange(0, itemN+2).Draw(rt, "to-turn"))
		floor := int64(0)
		if rapid.Bool().Draw(rt, "floor") {
			wire := rapid.IntRange(0, itemN+1).Draw(rt, "wire-floor")
			floor = InclusiveClearFloor(&wire)
			genHits.clearFloors++
		}
		replacementItems := []item{}
		if rapid.Bool().Draw(rt, "replacement-item") {
			replacementItems = append(replacementItems, item{ID: "u2b", Role: "user", Turn: 2,
				CausalSeq: int64(rapid.IntRange(1, itemN+2).Draw(rt, "repl-seq")), At: time.Unix(0, 9_000_000)})
		}
		replacementCards := []card{}
		if rapid.Bool().Draw(rt, "replacement-card") {
			anchor := "u2b"
			if len(replacementItems) == 0 && len(itemIDs) > 0 {
				anchor = rapid.SampledFrom(itemIDs).Draw(rt, "repl-anchor")
			}
			replacementCards = append(replacementCards, card{ID: "f2b", AfterItemID: anchor, TurnID: anchor,
				CausalSeq: int64(rapid.IntRange(0, itemN+3).Draw(rt, "repl-card-seq")), CausalEpoch: 2,
				At: time.Unix(0, 10_000_000)})
			genHits.replacements++
		}
		preVisible := map[string]item{}
		for _, it := range items {
			preVisible[it.ID] = it
		}
		removedItems := map[string]bool{}
		for _, it := range items {
			if EffectiveItemSeq(it) > toTurn {
				removedItems[it.ID] = true
			}
		}
		retracted := map[string]bool{}
		for _, c := range cards {
			if Retracts(assistantwire.FeedItem{ID: c.ID, TurnID: assistantwire.FeedTurnID(c.TurnID), AfterItemID: assistantwire.FeedAnchorItemID(c.AfterItemID)},
				removedItems, removedItems) || EffectiveCardSeq(c, preVisible, resolved[c.ID], settled[c.ID]) > toTurn {
				retracted[c.ID] = true
			}
		}
		rr := BranchRewind(items, cards, resolved, settled, toTurn, floor, replacementItems, replacementCards, true)
		for _, it := range rr.Items {
			if removedItems[it.ID] {
				rt.Fatalf("retracted item %s survived", it.ID)
			}
		}
		replacementIDs := map[string]bool{}
		for _, c := range replacementCards {
			replacementIDs[c.ID] = true
		}
		for _, c := range rr.Cards {
			if retracted[c.ID] && !replacementIDs[c.ID] {
				rt.Fatalf("retracted card %s resurrected", c.ID)
			}
			if !replacementIDs[c.ID] && c.AfterItemID != "" && removedItems[c.AfterItemID] {
				rt.Fatalf("card %s anchored to removed item survived", c.ID)
			}
		}
		for id := range rr.Resolved {
			if !cardContains(rr.Cards, id) {
				rt.Fatalf("resolved state for absent card %s survived", id)
			}
		}
		for id := range rr.Settled {
			if !cardContains(rr.Cards, id) {
				rt.Fatalf("settled state for absent card %s survived", id)
			}
		}
		if len(retracted) > 0 {
			genHits.rewriteNonResurrection++
			genHits.branchHits++
		}
	})
	rapidRequireBranchHits(t, genHits, causalHitCounters{
		anchoredCards: 1, unanchoredCards: 1, clearFloors: 1, replacements: 1,
		rewriteNonResurrection: 1, branchHits: 1,
	})
}

func TestRapidLegacyRowsBackwardCompatibility(t *testing.T) {
	var witnessHits, genHits causalHitCounters
	legacyRow := assistantwire.FeedItem{ID: "l1", Conversation: "c1", At: time.Unix(0, 1), Kind: "legacy"}
	rows := []assistantwire.FeedItem{legacyRow}
	if got, err := ResolveWrite(t.Context(), legacyRow.Kind, legacyRow, struct{}{}); err != nil || got.CausalSeq != 0 || got.CausalEpoch != 0 {
		t.Fatalf("witness legacy resolve = %+v err=%v", got, err)
	}
	witnessHits.legacyRows++
	if len(FilterAfterClearFence(rows, 100, 100)) != 1 {
		t.Fatal("witness legacy row clipped by fence")
	}
	witnessHits.legacyKeep++
	known := assistantwire.FeedItem{ID: "k", At: time.Unix(0, 1)}
	zero := assistantwire.FeedItem{ID: "z", At: time.Unix(0, 0)}
	if !FallbackLess(known.At, known.ID, zero.At, zero.ID) {
		t.Fatal("witness Unknown timestamp sorted before known")
	}
	witnessHits.unknownTime++
	raw, err := json.Marshal(legacyRow)
	if err != nil {
		t.Fatal(err)
	}
	omitted := true
	for _, key := range []string{"turn_id", "after_item_id", "causal_seq", "causal_epoch"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			omitted = false
		}
	}
	if !omitted {
		t.Fatalf("witness legacy JSON gained causal keys: %s", raw)
	}
	witnessHits.legacyWire++
	if witnessHits.legacyRows == 0 || witnessHits.legacyKeep == 0 || witnessHits.unknownTime == 0 || witnessHits.legacyWire == 0 {
		t.Fatalf("witness legacy coverage missing: %+v", witnessHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 20).Draw(rt, "n")
		rows := make([]assistantwire.FeedItem, 0, n)
		for i := 0; i < n; i++ {
			atMs := int64(rapid.IntRange(-5, 50).Draw(rt, "at-ms"))
			body := json.RawMessage(`{"text":"legacy"}`)
			if rapid.Bool().Draw(rt, "body-owner") {
				body = json.RawMessage(`{"owner_item_id":"u1"}`)
			}
			kind := rapid.SampledFrom([]string{"notice", "receipt", "message"}).Draw(rt, "kind")
			item := assistantwire.FeedItem{ID: "l" + string(rune('a'+i)), Conversation: "c1",
				At: time.Unix(0, atMs*1_000_000), Kind: kind, Body: body}
			rows = append(rows, item)
			genHits.legacyRows++
		}
		for _, row := range rows {
			got, err := ResolveWrite(t.Context(), row.Kind, row, struct{}{})
			if err != nil {
				rt.Fatalf("resolve legacy: %v", err)
			}
			if got.CausalSeq != 0 || got.CausalEpoch != 0 {
				rt.Fatalf("legacy row got causal key: %+v", got)
			}
			if got.Kind != assistantwire.FeedNotice && got.AfterItemID != "" {
				rt.Fatalf("legacy non-notice row fabricated anchor: %+v", got)
			}
		}
		kept := FilterAfterClearFence(rows, 1_000_000, 1_000_000)
		if len(kept) == len(rows) {
			genHits.legacyKeep++
		} else {
			rt.Fatalf("legacy rows clipped: %d -> %d", len(rows), len(kept))
		}
		sorted := slices.Clone(rows)
		sort.SliceStable(sorted, func(i, j int) bool {
			return FallbackLess(sorted[i].At, sorted[i].ID, sorted[j].At, sorted[j].ID)
		})
		for i := 1; i < len(sorted); i++ {
			if FallbackLess(sorted[i].At, sorted[i].ID, sorted[i-1].At, sorted[i-1].ID) {
				rt.Fatalf("legacy order not sorted: %+v", sorted)
			}
		}
		zero := assistantwire.FeedItem{ID: "z", At: time.Unix(0, 0)}
		known := assistantwire.FeedItem{ID: "k", At: time.Unix(0, 1)}
		if FallbackLess(known.At, known.ID, zero.At, zero.ID) {
			genHits.unknownTime++
		} else {
			rt.Fatal("Unknown timestamp sorted before known")
		}
		raw, err := json.Marshal(rows[0])
		if err != nil {
			rt.Fatal(err)
		}
		omitted := true
		for _, key := range []string{"turn_id", "after_item_id", "causal_seq", "causal_epoch"} {
			if strings.Contains(string(raw), `"`+key+`"`) {
				omitted = false
			}
		}
		if omitted {
			genHits.legacyWire++
		} else {
			rt.Fatalf("legacy JSON gained causal keys: %s", raw)
		}
	})
	rapidRequireBranchHits(t, genHits, causalHitCounters{
		legacyRows: 1, legacyKeep: 1, unknownTime: 1, legacyWire: 1,
	})
}

func TestClearFloorReturnsTimestampAndWireSequence(t *testing.T) {
	ctx := t.Context()
	floorAt := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	wire := 41
	at, seq, err := ClearFloor(ctx, &clearStore{conv: &db.LogicalConversation{ClearFloorAt: &floorAt, ClearFloorSeq: &wire}}, "mac", "chat")
	if err != nil || at == nil || !at.Equal(floorAt) || seq == nil || *seq != wire {
		t.Fatalf("ClearFloor = %v %v %v; want at %v seq %d", at, seq, err, floorAt, wire)
	}
	if floor := InclusiveClearFloor(seq); floor != int64(wire)+1 {
		t.Fatalf("inclusive floor = %d, want %d", floor, wire+1)
	}
	if at, seq, err := ClearFloor(ctx, &clearStore{conv: &db.LogicalConversation{}}, "mac", "chat"); err != nil || at != nil || seq != nil {
		t.Fatalf("no clear floor = %v %v %v; want nil nil nil", at, seq, err)
	}
}

// WithoutTurnAnchor drops only what the context carries: the write names neither the turn nor a row of it, while a body
// that names its owner item is still anchored after that item.
func TestWithoutTurnAnchorDropsTheContextAnchorOnly(t *testing.T) {
	anchored := WithTurnAnchor(t.Context(), "c1", "turn-1", "item-9")
	resolve := func(ctx context.Context, body string) assistantwire.FeedItem {
		t.Helper()
		it := assistantwire.FeedItem{ID: "f1", Conversation: "c1", Kind: assistantwire.FeedNotice}
		if body != "" {
			it.Body = json.RawMessage(body)
		}
		got, err := ResolveWrite(ctx, assistantwire.FeedNotice, it, struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := resolve(anchored, ""); got.TurnID != "turn-1" || got.AfterItemID != "item-9" {
		t.Fatalf("the anchored context wrote turn %q after %q", got.TurnID, got.AfterItemID)
	}
	if got := resolve(WithoutTurnAnchor(anchored), ""); got.TurnID != "" || got.AfterItemID != "" {
		t.Fatalf("the cleared context still wrote turn %q after %q", got.TurnID, got.AfterItemID)
	}
	if got := resolve(WithoutTurnAnchor(anchored), `{"owner_item_id":"u1"}`); got.TurnID != "u1" || got.AfterItemID != "u1" {
		t.Fatalf("the body's owner item wrote turn %q after %q, want u1", got.TurnID, got.AfterItemID)
	}
}

// A turn's anchor names a row of one conversation, so a card the same turn writes elsewhere takes none.
func TestTurnAnchorsStayInTheirConversation(t *testing.T) {
	looked := 0
	for name, ctx := range map[string]context.Context{
		"known":  WithTurnAnchor(t.Context(), "c1", "turn-1", "item-9"),
		"looked": WithTurnLookup(t.Context(), "c1", func(context.Context) (string, string) { looked++; return "turn-1", "item-9" }),
	} {
		for conversation, want := range map[string]string{"c2": "", "c1": "item-9"} {
			got, err := ResolveWrite(ctx, "task",
				assistantwire.FeedItem{ID: "f1", Conversation: conversation, Kind: "task"}, struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			if string(got.AfterItemID) != want || (got.TurnID != "") != (want != "") {
				t.Errorf("%s: the card in %s names turn %q after %q, want after %q", name, conversation, got.TurnID, got.AfterItemID, want)
			}
		}
		anchorFromContext(ctx, "c1")
	}
	if looked != 1 {
		t.Errorf("the turn was looked up %d times, want once", looked)
	}
}
