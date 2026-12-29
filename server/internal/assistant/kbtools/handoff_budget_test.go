package kbtools

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
)

// The engine's slow tail on a loaded machine must fit both budgets.
func TestRecallBudgetsCoverSlowEngine(t *testing.T) {
	const slowest = 1400 * time.Millisecond
	if memoryapp.HandoffReadTimeout <= slowest || memoryapp.MainReadTimeout-mainFactFinish <= slowest {
		t.Fatalf("handoff %s, main %s less %s", memoryapp.HandoffReadTimeout, memoryapp.MainReadTimeout, mainFactFinish)
	}
}

type slowHandoffReader struct {
	delay time.Duration
	ref   string
}

func (r slowHandoffReader) PrimaryMemoryConfigured() bool { return true }
func (r slowHandoffReader) PrimaryMemorySceneReads(ctx context.Context, _ extmgr.MemoryReadBounds, _ wire.MemoryEntriesParams, _ bool) []extmgr.MemorySourceRead {
	select {
	case <-time.After(r.delay):
		return []extmgr.MemorySourceRead{{
			Extension: "example-memory", Contribution: "memory", SceneMatched: true,
			Pages: []wire.MemoryEntriesResult{{Tagged: true, Entries: []wire.MemoryEntry{{
				ID: "shared-1", Text: "Delivery rule", Layer: "fact", Status: "active", SourceRef: r.ref,
			}}}},
		}}
	case <-ctx.Done():
		return []extmgr.MemorySourceRead{{Extension: "example-memory", Err: ctx.Err()}}
	}
}

func newHandoffDocReader(t *testing.T, delay time.Duration) (*Component, string) {
	t.Helper()
	h := newHost(t)
	if _, err := h.e.PutUserDoc(kb.DocWrite{ID: retainedRememberID, Title: "Example", Body: "Delivery rule", Tags: []string{kb.RememberTag, kb.WorkerShareTag}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, found := h.e.Store.Item(kb.KindDoc, retainedRememberID)
	if !found || doc == nil {
		t.Fatal("fixture doc missing")
	}
	ref := kb.RememberSource(doc)
	return NewWithSync(h, slowHandoffReader{delay: delay, ref: ref}), ref
}

func TestPrepareHandoffWaitsForTheRelaxedBudget(t *testing.T) {
	c, _ := newHandoffDocReader(t, 250*time.Millisecond)
	start := time.Now()
	rows, _ := c.PrepareHandoff(t.Context(), "delivery", "", "en", func(context.Context) bool { return true })
	if elapsed := time.Since(start); elapsed > memoryapp.HandoffReadTimeout+200*time.Millisecond {
		t.Fatalf("handoff took %s beyond budget", elapsed)
	}
	if len(rows) == 0 {
		t.Fatalf("slow-but-in-budget read returned no rows: %v", rows)
	}
}

func TestPrepareHandoffDeadlineReturnsEmpty(t *testing.T) {
	c, _ := newHandoffDocReader(t, 3*time.Second)
	start := time.Now()
	rows, _ := c.PrepareHandoff(t.Context(), "delivery", "", "en", func(context.Context) bool { return true })
	if len(rows) != 0 {
		t.Fatalf("expected no rows past the budget, got %v", rows)
	}
	if elapsed := time.Since(start); elapsed > memoryapp.HandoffReadTimeout+400*time.Millisecond {
		t.Fatalf("handoff ignored its budget: %s", elapsed)
	}
}
