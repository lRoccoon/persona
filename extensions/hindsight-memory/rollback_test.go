package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func reopenObservationMode(t *testing.T, e *engine, documentOnly bool) *engine {
	t.Helper()
	cfg := e.cfg
	raw := `{"document_only_observations":false}`
	if documentOnly {
		raw = `{"document_only_observations":true}`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg, err := normalizeConfig(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	return &engine{cfg: cfg, client: newClient(t.Context(), cfg, "", e.client.http), dir: e.dir}
}

func TestDocumentOnlyRollbackRoundTrip(t *testing.T) {
	f, e := newFake(t)
	runObservationRollback(t, f, e)
}

func runObservationRollback(t *testing.T, f *fakeHindsight, e *engine) {
	t.Helper()
	day := func(segment, epoch string, rev uint64) retainRequest {
		p := fixtureGlobalRetain("thread", segment, "private")
		p.Source.Segment, p.Source.Revision, p.Epoch, p.OperationID = segment, rev, epoch, segment
		return p
	}
	old := day("old-day", "before", 1)
	old.EpochSegments = []string{"old-day"}
	retainComplete(t, e, old)
	a, b := day("day-one", "next", 2), day("day-two", "next", 2)
	a.EpochSegments = []string{a.Source.Segment, b.Source.Segment}
	retainComplete(t, e, a)
	state := func() bankState { return loadStateFor(t, e, old.partition) }
	retired := func() bool { return state().Documents[old.Source.documentID()].Superseded }
	if retired() {
		t.Fatal("partial snapshot retired previous epoch")
	}
	retainComplete(t, e, b)
	before := state()
	if !retired() || before.Epochs["thread"].Active != "next" || before.Epochs["thread"].Fence != 2 {
		t.Fatal("missing retirement fence")
	}
	bankID, err := e.bankID(old.partition)
	if err != nil {
		t.Fatal(err)
	}
	owner := access{partition: old.partition, Scopes: []scope{old.Scope}, Visibility: []string{"private"}}
	worker := owner
	worker.Visibility = []string{"shared"}
	// Return only the requested observation, even for an unauthorized reader.
	check := func(want int, docs ...retainRequest) {
		t.Helper()
		obs := providerMemory{ID: "obs", Type: "observation", Text: "Synthetic gate code"}
		ledger := state()
		f.mu.Lock()
		units := f.banks[bankID].units
		for _, p := range docs {
			id := p.Source.documentID()
			obs.Tags = append(obs.Tags, ledger.Documents[id].observationTags()...)
			for key, u := range units {
				if u.DocumentID == id {
					obs.SourceFacts = append(obs.SourceFacts, key)
				}
			}
		}
		units[obs.ID] = obs
		f.recallOrder = []string{obs.ID}
		f.mu.Unlock()
		if len(obs.SourceFacts) != len(docs) {
			t.Fatal("missing test parent")
		}
		if got := recallFixture(t, e, owner); len(got.Candidates) != want {
			t.Fatalf("owner got %d, want %d", len(got.Candidates), want)
		}
		if got := recallFixture(t, e, worker); len(got.Candidates) != 0 {
			t.Fatal("worker saw private observation")
		}
	}
	check(1, a, b)
	check(0, old)
	e = reopenObservationMode(t, e, true)
	check(0, a, b)
	check(0, old)
	c := day("day-three", "next", 3)
	c.Topic = "planning"
	retainComplete(t, e, c)
	f.mu.Lock()
	scopes := f.observations
	f.mu.Unlock()
	if len(scopes) != 1 || !slices.Contains(scopes[0], documentTag(c.Source.documentID())) || !slices.Contains(scopes[0], topicTag(c.Topic)) {
		t.Fatal("rollback submitted a cross-document scope")
	}
	check(1, c)
	check(0, a, c)
	assertPreserved := func() {
		t.Helper()
		after := state()
		if !reflect.DeepEqual(after.Epochs, before.Epochs) {
			t.Fatal("epoch ledger changed")
		}
		for id, d := range before.Documents {
			if !reflect.DeepEqual(d, after.Documents[id]) {
				t.Fatal("earlier document changed")
			}
		}
		for key, r := range before.Receipts {
			if !reflect.DeepEqual(r, after.Receipts[key]) {
				t.Fatal("earlier receipt changed")
			}
		}
		stored := after.Documents[c.Source.documentID()]
		if !stored.SourceScoped || !stored.DocumentOnly || stored.Epoch != "next" || stored.Visibility != "private" || !retired() {
			t.Fatal("rollback lost scope, visibility or generation")
		}
	}
	assertPreserved()
	stale := old
	stale.Source.Revision, stale.OperationID = 4, "late-old"
	if _, err := e.retain(t.Context(), stale); err != errConflict {
		t.Fatal("retired generation accepted", err)
	}
	widened := c
	widened.Source.Revision, widened.OperationID, widened.Visibility = 4, "widen", "shared"
	if _, err := e.retain(t.Context(), widened); err != errConflict {
		t.Fatal("visibility widened", err)
	}
	e = reopenObservationMode(t, e, false)
	retainComplete(t, e, c) // Retry keeps the original document boundary.
	d := day("day-four", "next", 5)
	retainComplete(t, e, d)
	assertPreserved()
	check(1, c)
	check(1, a, d)
	check(0, c, d)
	check(0, old)
}

func TestDocumentOnlyRollbackPendingEpoch(t *testing.T) {
	_, e := newFake(t)
	p := fixtureGlobalRetain("thread", "first", "private")
	p.Epoch, p.Source.Segment, p.EpochSegments = "one", "first", []string{"first"}
	retainComplete(t, e, p)
	next := p
	next.Source.Segment, next.Source.Revision, next.Epoch, next.OperationID = "second", 2, "two", "second"
	next.EpochSegments = []string{"second", "third"}
	retainComplete(t, e, next)
	e = reopenObservationMode(t, e, true)
	next.Source.Revision, next.OperationID, next.Content = 3, "rewrite", "revised"
	next.EpochSegments = nil
	retainComplete(t, e, next)
	state := loadStateFor(t, e, p.partition)
	progress := state.Epochs[p.Source.ID]
	if progress.Active != "one" || progress.Fence != 1 || progress.Epoch != "two" || !slices.Equal(progress.Pending, []string{"second", "third"}) || state.Documents[p.Source.documentID()].Superseded {
		t.Fatal(progress)
	}
	current := state.Documents[next.Source.documentID()]
	if !current.DocumentOnly || !current.SourceScoped || current.Epoch != "two" {
		t.Fatal("replacement lost generation or scope")
	}
	e = reopenObservationMode(t, e, false)
	next.Source.Segment, next.OperationID, next.Content = "third", "third", "last"
	retainComplete(t, e, next)
	state = loadStateFor(t, e, p.partition)
	if !state.Documents[p.Source.documentID()].Superseded || state.Epochs[p.Source.ID].Active != "two" {
		t.Fatal("incomplete retirement after resuming")
	}
}

func TestRollbackRejectsRetiredEpochOnAnotherDay(t *testing.T) {
	_, e := newFake(t)
	p := fixtureGlobalRetain("thread", "first", "private")
	p.Source.Segment, p.Epoch, p.EpochSegments = "old-day", "first", []string{"old-day"}
	retainComplete(t, e, p)
	next := p
	next.Epoch, next.Source.Segment, next.Source.Revision, next.OperationID = "second", "new-day", 2, "new"
	next.EpochSegments = []string{"new-day"}
	retainComplete(t, e, next)
	for _, mode := range []bool{true, false} {
		e = reopenObservationMode(t, e, mode)
		stale := p
		stale.Source.Segment, stale.Source.Revision, stale.OperationID = "another-old-day", 3, "late-snapshot"
		stale.EpochSegments = []string{"another-old-day"}
		if _, err := e.retain(t.Context(), stale); err != errConflict {
			t.Fatalf("retired snapshot changed the active generation in document mode %t: %v", mode, err)
		}
		s := loadStateFor(t, e, p.partition)
		if s.Epochs[p.Source.ID].Active != next.Epoch || !s.Documents[p.Source.documentID()].Superseded || !s.Documents[next.Source.documentID()].committed() {
			t.Fatal("retirement reversed")
		}
	}
}
