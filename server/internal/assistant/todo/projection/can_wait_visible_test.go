package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/state"
	"github.com/nwverse/persona/server/internal/assistant/todo/state/stateadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCanWaitOwnerDecisionIsImmediatelyVisibleAndCounted(t *testing.T) {
	now := testNow
	for _, canonical := range []bool{false, true} {
		for _, v2 := range []bool{false, true} {
			f := Facts{ID: "decision", Project: "release", CreatedAt: now, UpdatedAt: now, TodosV2: v2,
				Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: now, Question: "Which release window?", ForBriefing: true}}
			if canonical {
				canWait := true
				var completion state.LegacyCompletion
				var activity state.LegacyActivity
				snap, err := stateadapt.Restore(stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: DecisionAskID(now), CanWait: &canWait}, completion, activity)
				if err != nil {
					t.Fatal(err)
				}
				display := stateadapt.DisplayOf(snap)
				f.Canonical = &display
			}
			views := Views([]Facts{f}, now.Add(time.Minute))
			v := views[0]
			if v.Section != assistantwire.TodoListSectionNeedsYou || !v.CanWait || len(v.Asks) != 1 || !v.Asks[0].CanWait || v.Asks[0].ID != DecisionAskID(now) {
				t.Fatalf("canonical=%v v2=%v: deferred decision is not visible with its original ask: %+v", canonical, v2, v)
			}
			counts := Counts([]Facts{f}, views)
			places := Places([]Facts{f}, views, nil)
			if counts.NeedsYou != 1 || counts.Open != 1 || places.Counts.NeedsYou != 1 || places.Places[len(places.Places)-1].NeedsYou != 1 {
				t.Fatalf("canonical=%v v2=%v: counts=%+v places=%+v", canonical, v2, counts, places)
			}
			// Removing the original decision, not creating a second ask, clears the count.
			f.Ask = nil
			f.Canonical = nil
			if got := Counts([]Facts{f}, Views([]Facts{f}, now)); got.NeedsYou != 0 {
				t.Fatalf("closed ask stayed counted: %+v", got)
			}
		}
	}
}
