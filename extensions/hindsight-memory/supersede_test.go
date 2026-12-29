package main

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestSupersedeSummaryKeepsOtherSegmentsAndNewerRevisions(t *testing.T) {
	f, e := newFake(t)
	req := fixtureRetain("default", "project:atlas", "atlas", "OLD", 1)
	req.Source.Segment = "summary"
	retainComplete(t, e, req)
	log := req
	log.OperationID, log.Source.Segment, log.Content = "log", "timeline", "KEEP"
	retainComplete(t, e, log)
	p := ext.MemoryRetainParams{Contribution: contributionID, ContractVersion: 2, OwnerID: req.OwnerID, DatasetID: req.DatasetID, SpaceID: "main", Space: "main", Project: "atlas", Scope: ext.MemoryRetainScope(req.Scope), Visibility: "shared", OperationID: "withdraw", SourceRef: ext.MemoryRetainSourceRef(req.Source)}
	p.SourceRef.Revision = 2
	send := func() {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		out, err := e.handleMemory(t.Context(), "experimental_supersede", raw)
		if err != nil || out.(ext.MemoryRetainResult).Status != "complete" {
			t.Fatal(out, err)
		}
	}
	before := len(f.calls)
	send()
	send()
	if len(f.calls) != before {
		t.Fatal("superseding contacted provider")
	}
	a := fixtureAccess("default", "atlas")
	if got := recallFixture(t, e, a).Candidates; len(got) != 1 || got[0].Text != "KEEP" {
		t.Fatal(got)
	}
	req.OperationID, req.Content, req.Source.Revision = "new", "CURRENT", 3
	retainComplete(t, e, req)
	send()
	if got := recallFixture(t, e, a).Candidates; len(got) != 2 {
		t.Fatal(got)
	}
}

func TestSupersedePersonSummaryProtectsInFlightWrite(t *testing.T) {
	_, e := newFake(t)
	part := fixturePartition("default")
	src := sourceRef{ID: "person:editor", Revision: 3}
	key := src.documentID()
	d := documentRecord{Source: src, Visibility: "assistant_only", Scope: scope{"global", "main"}}
	b, err := e.openBank(t.Context(), part, true)
	if err != nil {
		t.Fatal(err)
	}
	b.state.Documents[key] = d
	b.state.Intent = &intent{Kind: "retain", ID: "pending", DocumentID: key, Document: &d, ProviderID: "operation"}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	b.close()
	p := ext.MemoryRetainParams{OwnerID: part.OwnerID, DatasetID: part.DatasetID, SpaceID: "main", Space: "main", Scope: ext.MemoryRetainScope(d.Scope), Visibility: "private", OperationID: "withdraw", SourceRef: ext.MemoryRetainSourceRef(src)}
	p.Content = "forbidden"
	if _, err := e.supersedeSummary(t.Context(), p); err == nil {
		t.Fatal("accepted content")
	}
	p.Content = ""
	if _, err := e.supersedeSummary(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	b, err = e.openBank(t.Context(), part, false)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if !b.state.Documents[key].Superseded || !b.state.Intent.Document.Superseded || b.state.Documents[key].Purged {
		t.Fatal("late submission can restore stale material")
	}
}

func TestSupersedePrivateSummaryScopes(t *testing.T) {
	for _, kind := range []string{"topic", "doc", "meeting", "event", "recording"} {
		t.Run(kind, func(t *testing.T) {
			_, e := newFake(t)
			part := fixturePartition("default")
			src := sourceRef{ID: kind + ":atlas", Segment: "summary", Revision: 1}
			p := ext.MemoryRetainParams{OwnerID: part.OwnerID, DatasetID: part.DatasetID, SpaceID: "main", Space: "main", Scope: ext.MemoryRetainScope{Kind: "global", ID: "main"}, Visibility: "private", OperationID: "withdraw", SourceRef: ext.MemoryRetainSourceRef(src)}
			if kind == "topic" {
				p.Topic = "atlas"
			}
			b, err := e.openBank(t.Context(), part, true)
			if err != nil {
				t.Fatal(err)
			}
			b.state.Documents[src.documentID()] = documentRecord{Source: src, Scope: scope(p.Scope), Topic: p.Topic, Visibility: "private"}
			if err := b.save(); err != nil {
				t.Fatal(err)
			}
			b.close()
			for _, mutate := range []func(*ext.MemoryRetainParams){
				func(q *ext.MemoryRetainParams) { q.Visibility = "shared" },
				func(q *ext.MemoryRetainParams) {
					q.Scope.Kind = "project"
					q.Scope.ID = "atlas"
					q.Visibility = "shared"
				},
				func(q *ext.MemoryRetainParams) { q.Scope.ID = "other" },
				func(q *ext.MemoryRetainParams) { q.Space = "other"; q.SpaceID = "other" },
				func(q *ext.MemoryRetainParams) { q.Project = "atlas" },
				func(q *ext.MemoryRetainParams) { q.Topic = "wrong" },
				func(q *ext.MemoryRetainParams) { q.SourceRef.ID = "unknown:atlas"; q.Topic = "" },
			} {
				q := p
				mutate(&q)
				if _, err := e.supersedeSummary(t.Context(), q); err != errDenied {
					t.Fatalf("accepted invalid coordinate %+v: %v", q, err)
				}
			}
			if _, err := e.supersedeSummary(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			b, err = e.openBank(t.Context(), part, false)
			if err != nil {
				t.Fatal(err)
			}
			defer b.close()
			if !b.state.Documents[src.documentID()].Superseded {
				t.Fatal("private summary still active")
			}
		})
	}
}
