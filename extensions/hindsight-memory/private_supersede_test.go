package main

import (
	"encoding/json"
	"github.com/nwverse/persona/sdk/go/ext"
	"testing"
)

func TestSupersedePrivateKBRevision(t *testing.T) {
	for _, kind := range []string{"topic", "doc", "meeting", "event", "recording"} {
		t.Run(kind, func(t *testing.T) {
			f, e := newFake(t)
			req := fixtureGlobalRetain(kind+":atlas", "Old fact", "private")
			req.Source.Segment = "summary"
			if kind == "topic" {
				req.Topic = "atlas"
			}
			retainComplete(t, e, req)
			p := ext.MemoryRetainParams{Contribution: contributionID, ContractVersion: 2, OwnerID: req.OwnerID, SpaceID: "main", Space: "main", DatasetID: req.DatasetID, OperationID: "withdraw", SourceRef: ext.MemoryRetainSourceRef(req.Source), Scope: ext.MemoryRetainScope(req.Scope), Visibility: "private", Topic: req.Topic}
			p.SourceRef.Revision = 2
			send := func() error {
				raw, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				_, err = e.handleMemory(t.Context(), "experimental_supersede", raw)
				return err
			}
			check := func(want bool) {
				t.Helper()
				b, err := e.openBank(t.Context(), req.partition, false)
				if err != nil {
					t.Fatal(err)
				}
				defer b.close()
				d, ok := b.state.Documents[req.Source.documentID()]
				if !ok || d.Superseded != want || d.Purged || d.committed() == want {
					t.Fatal(d)
				}
			}
			n := len(f.calls)
			p.Topic = "different"
			if send() == nil {
				t.Fatal("accepted wrong topic")
			}
			p.Topic = req.Topic
			p.Visibility = "shared"
			if send() == nil {
				t.Fatal("accepted shared scope")
			}
			p.Visibility = "private"
			check(false)
			for range 2 {
				if err := send(); err != nil {
					t.Fatal(err)
				}
			}
			check(true)
			if len(f.calls) != n {
				t.Fatal("withdrawal contacted provider")
			}
			req.Content, req.Source.Revision, req.OperationID = "New fact", 3, "newer"
			retainComplete(t, e, req)
			if err := send(); err != nil {
				t.Fatal(err)
			}
			check(false)
		})
	}
}
