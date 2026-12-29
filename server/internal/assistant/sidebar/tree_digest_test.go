package sidebar_test

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDirectionTreeDigestWithProgress(t *testing.T) {
	modern := []byte(`{"directions":[{"id":"dir-a","name":"Alpha","counts":{},"running":false,"tasks":[]}]}`)
	legacy := []byte(`{"directions":[{"id":"dir-a","name":"Alpha","counts":{},"running":false,"tasks":[],"legacy":true}]}`)

	// Empty or nil progress preserves the exact DirectionTreeDigest output.
	for _, empty := range []map[string]assistantwire.LeaderProgressSnapshot{nil, {}} {
		if got, want := sidebar.DirectionTreeDigestWithProgress(modern, modern, empty), sha256.Sum256(modern); got != want {
			t.Fatalf("empty progress identical layouts: got %x, want %x", got, want)
		}
		if got, want := sidebar.DirectionTreeDigestWithProgress(modern, legacy, empty), sidebar.DirectionTreeDigest(modern, legacy); got != want {
			t.Fatalf("empty progress split layouts: got %x, want %x", got, want)
		}
	}

	atUTC := time.Date(2026, 12, 28, 12, 30, 0, 123456789, time.UTC)
	atPlus8 := atUTC.In(time.FixedZone("UTC+8", 8*3600))
	p1 := assistantwire.LeaderProgressSnapshot{
		Reached:  "Milestone 1 shipped",
		Doing:    "Preparing next phase",
		NeedsYou: "Review launch checklist",
		Links:    []string{"https://example.com/pull/1"},
		At:       atUTC,
	}
	base := sidebar.DirectionTreeDigestWithProgress(modern, modern, nil)
	withP1 := sidebar.DirectionTreeDigestWithProgress(modern, modern, map[string]assistantwire.LeaderProgressSnapshot{"dir:dir-a": p1})
	if withP1 == base {
		t.Fatal("adding direction progress must change the digest")
	}

	// Identical content with equivalent UTC instant and nil vs empty Links yields the same digest.
	p1NoLinksNil := assistantwire.LeaderProgressSnapshot{Reached: "Done", At: atUTC}
	p1NoLinksEmpty := assistantwire.LeaderProgressSnapshot{Reached: "Done", Links: []string{}, At: atPlus8}
	if a, b := sidebar.DirectionTreeDigestWithProgress(modern, modern, map[string]assistantwire.LeaderProgressSnapshot{"dir:dir-a": p1NoLinksNil}),
		sidebar.DirectionTreeDigestWithProgress(modern, modern, map[string]assistantwire.LeaderProgressSnapshot{"dir:dir-a": p1NoLinksEmpty}); a != b {
		t.Fatalf("equivalent snapshots differed: %x vs %x", a, b)
	}

	// Each field change alters the digest.
	variants := []struct {
		name string
		snap assistantwire.LeaderProgressSnapshot
	}{
		{"reached", assistantwire.LeaderProgressSnapshot{Reached: "Milestone 2 shipped", Doing: p1.Doing, NeedsYou: p1.NeedsYou, Links: p1.Links, At: p1.At}},
		{"doing", assistantwire.LeaderProgressSnapshot{Reached: p1.Reached, Doing: "Blocked on review", NeedsYou: p1.NeedsYou, Links: p1.Links, At: p1.At}},
		{"needs_you", assistantwire.LeaderProgressSnapshot{Reached: p1.Reached, Doing: p1.Doing, NeedsYou: "Pick release day", Links: p1.Links, At: p1.At}},
		{"links", assistantwire.LeaderProgressSnapshot{Reached: p1.Reached, Doing: p1.Doing, NeedsYou: p1.NeedsYou, Links: []string{"https://example.com/pull/2"}, At: p1.At}},
		{"at", assistantwire.LeaderProgressSnapshot{Reached: p1.Reached, Doing: p1.Doing, NeedsYou: p1.NeedsYou, Links: p1.Links, At: atUTC.Add(time.Nanosecond)}},
		{"zero_at", assistantwire.LeaderProgressSnapshot{Reached: p1.Reached, Doing: p1.Doing, NeedsYou: p1.NeedsYou, Links: p1.Links}},
	}
	for _, tc := range variants {
		got := sidebar.DirectionTreeDigestWithProgress(modern, modern, map[string]assistantwire.LeaderProgressSnapshot{"dir:dir-a": tc.snap})
		if got == withP1 {
			t.Fatalf("changing %s did not alter the digest", tc.name)
		}
	}

	// Length-prefixed encoding prevents boundary collisions across fields and keys.
	splitA := map[string]assistantwire.LeaderProgressSnapshot{"dir:a": {Reached: "bc", At: atUTC}}
	splitB := map[string]assistantwire.LeaderProgressSnapshot{"dir:ab": {Reached: "c", At: atUTC}}
	if sidebar.DirectionTreeDigestWithProgress(modern, modern, splitA) == sidebar.DirectionTreeDigestWithProgress(modern, modern, splitB) {
		t.Fatal("distinct key/field splits collided")
	}
	fieldA := map[string]assistantwire.LeaderProgressSnapshot{"dir:a": {Reached: "x", Doing: "yz", At: atUTC}}
	fieldB := map[string]assistantwire.LeaderProgressSnapshot{"dir:a": {Reached: "xy", Doing: "z", At: atUTC}}
	if sidebar.DirectionTreeDigestWithProgress(modern, modern, fieldA) == sidebar.DirectionTreeDigestWithProgress(modern, modern, fieldB) {
		t.Fatal("distinct field boundaries collided")
	}

	// Deterministic across map insertion orders.
	entries := []struct {
		key  string
		snap assistantwire.LeaderProgressSnapshot
	}{
		{"dir:alpha", assistantwire.LeaderProgressSnapshot{Reached: "R1", At: atUTC}},
		{"dir:beta", assistantwire.LeaderProgressSnapshot{Doing: "D2", Links: []string{"https://example.com/2"}, At: atUTC.Add(time.Minute)}},
		{"dir:gamma", assistantwire.LeaderProgressSnapshot{NeedsYou: "N3", At: atUTC.Add(2 * time.Minute)}},
		{"space:ops/lead-1", assistantwire.LeaderProgressSnapshot{Doing: "Triaging", At: atUTC.Add(3 * time.Minute)}},
		{"space:rel/lead-2", assistantwire.LeaderProgressSnapshot{Reached: "Cut RC", At: atUTC.Add(4 * time.Minute)}},
		{"space:sec/lead-3", assistantwire.LeaderProgressSnapshot{NeedsYou: "Approve", At: atUTC.Add(5 * time.Minute)}},
	}
	wantMap := make(map[string]assistantwire.LeaderProgressSnapshot, len(entries))
	for _, entry := range entries {
		wantMap[entry.key] = entry.snap
	}
	wantDigest := sidebar.DirectionTreeDigestWithProgress(modern, legacy, wantMap)
	for shift := range 32 {
		m := make(map[string]assistantwire.LeaderProgressSnapshot, len(entries))
		for i := range entries {
			idx := (i + shift) % len(entries)
			if shift%2 == 1 {
				idx = len(entries) - 1 - idx
			}
			m[entries[idx].key] = entries[idx].snap
		}
		if got := sidebar.DirectionTreeDigestWithProgress(modern, legacy, m); got != wantDigest {
			t.Fatalf("shift %d produced non-deterministic digest: %x, want %x", shift, got, wantDigest)
		}
	}
}

func TestBuildDirectionTreeProgressAndPartial(t *testing.T) {
	type sess struct{ MachineID, ID string }
	type group struct {
		ID        string `json:"id"`
		Secretary bool   `json:"secretary,omitempty"`
		Sessions  []sess `json:"sessions,omitempty"`
	}
	type dirRec struct {
		Progress *assistantwire.LeaderProgressSnapshot
	}
	type spaceRow struct {
		Slug, ID string
	}
	type wireTree struct {
		Groups []group `json:"groups"`
	}

	at := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	groups := []group{
		{ID: "dir-a", Sessions: []sess{{MachineID: "box-1", ID: "s-1"}}},
		{ID: "main", Secretary: true},
	}
	spaces := []spaceRow{{Slug: "space-alpha", ID: "lead-space"}}
	wireObj := wireTree{Groups: groups}

	var dirMu, spaceMu sync.Mutex
	dirsLoaded, spacesLoaded := true, true
	dirMap := map[string]*dirRec{
		"main": {Progress: &assistantwire.LeaderProgressSnapshot{Reached: "ignored secretary", At: at}},
	}
	spaceMap := map[string]assistantwire.LeaderProgressSnapshot{}

	build := func() (body, legacy []byte, digest [sha256.Size]byte, sessions map[string][]sess, machines map[string]bool, complete, ok bool) {
		return sidebar.BuildDirectionTree(
			wireObj, wireObj, groups,
			func(g group) (string, bool, []sess) { return g.ID, g.Secretary, g.Sessions },
			func(s sess) string { return s.MachineID },
			func(visit func(map[string]*dirRec)) bool {
				return withLocked(&dirMu, func() bool { return dirsLoaded }, func() map[string]*dirRec { return dirMap }, visit)
			},
			func(d *dirRec) *assistantwire.LeaderProgressSnapshot { return d.Progress },
			spaces,
			func(sp spaceRow) string { return sp.Slug + "/" + sp.ID },
			func(visit func(map[string]assistantwire.LeaderProgressSnapshot)) bool {
				return withLocked(&spaceMu, func() bool { return spacesLoaded }, func() map[string]assistantwire.LeaderProgressSnapshot { return spaceMap }, visit)
			},
		)
	}

	body0, legacy0, digest0, sessions0, machines0, complete0, ok0 := build()
	if !ok0 || !complete0 {
		t.Fatalf("initial build: complete=%v ok=%v", complete0, ok0)
	}
	if !slices.Equal(sessions0["dir-a"], []sess{{MachineID: "box-1", ID: "s-1"}}) || !machines0["box-1"] {
		t.Fatalf("indexed sessions=%+v machines=%+v", sessions0, machines0)
	}
	rawWant, _ := json.Marshal(wireObj)
	if digest0 != sha256.Sum256(rawWant) {
		t.Fatalf("secretary progress must be ignored and empty progress keeps wire digest: %x", digest0)
	}

	// Updating direction progress changes digest while leaving wire JSON byte-for-byte unchanged.
	links := []string{"https://example.com/pull/9"}
	dirMap["dir-a"] = &dirRec{Progress: &assistantwire.LeaderProgressSnapshot{Reached: "Shipped", Links: links, At: at}}
	body1, legacy1, digest1, _, _, complete1, ok1 := build()
	if !ok1 || !complete1 || string(body1) != string(body0) || string(legacy1) != string(legacy0) {
		t.Fatalf("wire body changed or build failed: ok=%v complete=%v body=%s", ok1, complete1, body1)
	}
	if digest1 == digest0 {
		t.Fatal("direction progress update did not change digest")
	}

	// Updating space progress changes digest while leaving wire JSON unchanged.
	spaceMap["space-alpha/lead-space"] = assistantwire.LeaderProgressSnapshot{Doing: "Checking alerts", At: at}
	body2, legacy2, digest2, _, _, complete2, ok2 := build()
	if !ok2 || !complete2 || string(body2) != string(body0) || string(legacy2) != string(legacy0) {
		t.Fatalf("wire body changed on space progress: %s", body2)
	}
	if digest2 == digest1 {
		t.Fatal("space progress update did not change digest")
	}

	// Incomplete backing loads set complete=false.
	dirsLoaded = false
	if _, _, _, _, _, complete, ok := build(); !ok || complete {
		t.Fatalf("unloaded directions must mark incomplete: complete=%v ok=%v", complete, ok)
	}
	dirsLoaded, spacesLoaded = true, false
	if _, _, _, _, _, complete, ok := build(); !ok || complete {
		t.Fatalf("unloaded spaces must mark incomplete: complete=%v ok=%v", complete, ok)
	}
}

// withLocked acquires mu, checks load, and passes get() to visit while the lock is held.
func withLocked[M any](mu *sync.Mutex, load func() bool, get func() M, visit func(M)) bool {
	mu.Lock()
	defer mu.Unlock()
	if !load() {
		return false
	}
	visit(get())
	return true
}
