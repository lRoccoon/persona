//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

// TestCriterionInboxObservationAfterTriage proves model-held items update evidence after admission is saved.
// Removing the observeCriterionInboxEvents call from Service.admit makes this test fail.
func TestCriterionInboxObservationAfterTriage(t *testing.T) {
	model, client := newTriageModel(t, "ok", `{"tier":"fyi","summary":"PR activity","reason":"review comment"}`)
	h, _ := admitHub(t, client)
	h.asExtension("github", true)
	s := h.Service
	proofAt := time.Now().UTC().Add(-time.Hour)
	const reference = "https://github.com/example/demo/pull/12"
	task := &Todo{ID: "todo-criterion-inbox", Title: "Criterion inbox", Supervision: &Supervision{
		DoneWhen: []string{"verify PR"},
		Criteria: []db.TodoCriterion{{Criterion: "verify PR", State: "met", Evidence: "checked", EvidenceAt: &proofAt,
			Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: reference, HeadOid: "old-head"}}}},
	}}
	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.todos = map[string]*Todo{task.ID: task}
	s.todos.mu.Unlock()

	thing := connector.InboxThing{
		Thread: "example/demo#12", Kind: "author", Title: "PR #12", Sender: "reviewer",
		Preview: "new review", Context: "new review comment", At: time.Now().UTC(), Last: "review-1", URL: reference,
		HeadOID: "triaged-head", ThreadState: "open",
	}
	round := assistantwire.InboxRound{Epoch: "criterion-triage", Seq: 1, Round: assistantwire.RoundPoll,
		Names:   map[string]string{"github": "GitHub"},
		Sources: []assistantwire.InboxSource{{ID: "github", Name: "GitHub", Things: []connector.InboxThing{thing}}}}
	if err := s.InboxCollected(context.Background(), round); err != nil {
		t.Fatal(err)
	}
	s.inbox.admitting.Lock()
	s.inbox.admitting.Unlock() //nolint:staticcheck // wait for the background admission
	if calls := len(model.asked()); calls != 1 {
		t.Fatalf("expected one model triage before admission, got %d", calls)
	}
	got := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if got.Artifacts[0].CurrentHeadOid != "triaged-head" || !got.Artifacts[0].Stale {
		t.Fatalf("triaged GitHub event did not update criterion evidence: %+v", got.Artifacts[0])
	}
}
