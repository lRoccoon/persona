package main

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestSharedObservationScopeAndParentProof(t *testing.T) {
	f, e := newFake(t)
	var tags []string
	for _, source := range []string{"a", "b"} {
		p := fixtureRetain("default", source, "atlas", source, 1)
		p.Project, p.Topic = "atlas", source
		p.Source.ID, p.Source.Segment = "thread", source
		retainComplete(t, e, p)
		f.mu.Lock()
		scopes := f.observations
		f.mu.Unlock()
		if len(scopes) != 1 || !slices.Equal(scopes[0], []string{managedTag, p.Scope.tag(), visibilityTag(p.Visibility), projectTag("atlas"), sourceTag("thread", "")}) {
			t.Fatal(scopes)
		}
		tags = scopes[0]
	}
	bankID, _ := e.bankID(fixturePartition("default"))
	const stamp = "2026-01-01T00:00:00.123Z"
	obs := providerMemory{ID: "obs", Type: "observation", Text: "combined", Mentioned: stamp, Tags: tags}
	f.mu.Lock()
	units := f.banks[bankID].units
	for id := range units {
		obs.SourceFacts = append(obs.SourceFacts, id)
	}
	units[obs.ID] = obs
	f.recallOrder = []string{obs.ID}
	f.mu.Unlock()
	read := func() entriesAnswer {
		page, err := e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "combined"))
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	if page := read(); len(page.Entries) != 1 || !slices.Equal(page.Entries[0].SourceRefs, []string{"thread"}) || page.Entries[0].UpdatedAt != stamp {
		t.Fatal(page)
	}
	other := fixtureRetain("default", "other", "atlas", "third", 1)
	other.Project = "atlas"
	retainComplete(t, e, other)
	f.mu.Lock()
	for id, m := range units {
		if m.DocumentID == other.Source.documentID() {
			mixed := obs
			mixed.SourceFacts = append(slices.Clone(obs.SourceFacts), id)
			mixed.Tags = append(slices.Clone(tags), sourceTag("other", ""))
			units[obs.ID] = mixed
		}
	}
	f.mu.Unlock()
	if page := read(); len(page.Entries) != 0 {
		t.Fatal("cross-source observation accepted")
	}
	f.mu.Lock()
	units[obs.ID] = obs
	parent := units[obs.SourceFacts[1]]
	parent.Tags = tags
	units[parent.ID] = parent
	f.mu.Unlock()
	if page := read(); len(page.Entries) != 0 {
		t.Fatal("missing parent document tag accepted")
	}
}

func TestEpochReadbackAndRecallExclusion(t *testing.T) {
	f, e := newFake(t)
	old := fixtureRetain("default", "chat", "atlas", "yesterday", 1)
	old.Source.Segment, old.Epoch = "old-day", "old"
	retainComplete(t, e, old)
	oldID := old.Source.documentID()
	retired := func() bool { return loadStateFor(t, e, old.partition).Documents[oldID].Superseded }
	var requests []retainRequest
	for _, day := range []string{"day-one", "day-two"} {
		p := fixtureRetain("default", "chat", "atlas", day, 2)
		p.OperationID, p.Source.Segment, p.Epoch, p.Async = day, day, "next", true
		p.EpochSegments = []string{"day-one", "day-two"}
		r, err := e.retain(t.Context(), p)
		if err != nil || r.Status != "submitted" || retired() {
			t.Fatal(r, err)
		}
		requests = append(requests, p)
	}
	e = &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	retainComplete(t, e, requests[1])
	if retired() {
		t.Fatal("partial readback retired old epoch")
	}
	bankID, _ := e.bankID(old.partition)
	id := requests[0].Source.documentID()
	f.mu.Lock()
	doc := f.banks[bankID].docs[id]
	delete(f.banks[bankID].docs, id)
	f.mu.Unlock()
	if r, err := e.retain(t.Context(), requests[0]); err != nil || r.Status != "submitted" || retired() {
		t.Fatal(r, err)
	}
	f.mu.Lock()
	f.banks[bankID].docs[id] = doc
	f.mu.Unlock()
	retainComplete(t, e, requests[0])
	if !retired() {
		t.Fatal("complete snapshot did not retire old epoch")
	}
	result := recallFixture(t, e, fixtureAccess("default", "atlas"))
	if len(result.Candidates) != 2 {
		t.Fatal(result)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	type group struct {
		Not struct {
			Tags  []string
			Match string
		} `json:"not"`
	}
	var groups []group
	if err := json.Unmarshal(f.recallBodies[len(f.recallBodies)-1]["tag_groups"], &groups); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(groups, func(g group) bool {
		return g.Not.Match == "any_strict" && slices.Equal(g.Not.Tags, []string{documentTag(oldID), sourceTag("chat", "old")})
	}) {
		t.Fatal(groups)
	}
}

func TestEpochReadbackPermutations(t *testing.T) {
	for _, order := range []string{"aabx", "bxaa", "xab", "xba", "axb", "bax"} {
		s := bankState{Documents: map[string]documentRecord{}}
		record := func(seg, epoch string, revision uint64) documentRecord {
			return documentRecord{Epoch: epoch, Source: sourceRef{ID: "source", Segment: seg, Revision: revision}}
		}
		old := record("old", "before", 1)
		s.Documents[old.Source.documentID()] = old
		s.noteSnapshot(record("a", "after", 3), []string{"a", "b"})
		seen := map[rune]bool{}
		for _, key := range order {
			d := record(string(key), "after", 3)
			if key == 'x' {
				d = record("x", "before", 2)
				s.noteSnapshot(d, []string{"x"})
			}
			s.Documents[d.Source.documentID()] = d
			seen[key] = true
			s.retireEpochs()
			for _, doc := range s.Documents {
				want := doc.Epoch == "before" && seen['a'] && seen['b']
				if doc.Superseded != want {
					t.Fatal(order, key, doc)
				}
			}
		}
	}
}

func TestObservationFilterGlobalAndLegacyEpochRetry(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("global", "note", "shared")
	p.Source.Segment = "day"
	p.fromRPC = true
	p.Async = true
	if r, err := e.retain(t.Context(), p); err != nil || r.Status != "submitted" {
		t.Fatal(r, err)
	}
	p.Epoch, p.EpochSegments = "new", []string{"day"}
	retainComplete(t, e, p)
	req := entriesV2Params("", nil, "note")
	req.Visibility = "shared"
	page, err := e.answerEntries(t.Context(), req)
	if err != nil || len(page.Entries) != 1 {
		t.Fatal(page, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var groups []struct {
		Or []struct {
			Tags  []string
			Match string
		}
	}
	if err := json.Unmarshal(f.recallBodies[0]["tag_groups"], &groups); err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		for _, choice := range g.Or {
			if choice.Match == "exact" && slices.Equal(choice.Tags, []string{managedTag, p.Scope.tag(), visibilityTag("shared"), sourceTag(p.Source.ID, "")}) {
				return
			}
		}
	}
	t.Fatal("global observations were filtered out", groups)
}
