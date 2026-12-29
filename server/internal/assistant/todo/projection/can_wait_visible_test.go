package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/state"
	"github.com/nwverse/persona/server/internal/assistant/todo/state/stateadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCanWaitOwnerDecisionIsListedNotCounted(t *testing.T) {
	now := testNow
	for _, canonical := range []bool{false, true} {
		f := Facts{ID: "decision", Project: "release", CreatedAt: now, UpdatedAt: now,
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
			t.Fatalf("canonical=%v: deferred decision is not visible with its original ask: %+v", canonical, v)
		}
		if !v.NextChangeAt.Equal(now.Add(48 * time.Hour)) {
			t.Fatalf("canonical=%v: can_wait next_change_at = %v, want the 48h SLA", canonical, v.NextChangeAt)
		}
		counts := Counts([]Facts{f}, views)
		places := Places([]Facts{f}, views, nil)
		if counts.NeedsYou != 0 || counts.Sections.Of(assistantwire.TodoListSectionNeedsYou) != 1 || counts.Open != 1 ||
			places.Counts.NeedsYou != 0 || places.Places[0].NeedsYou != 0 || places.Places[len(places.Places)-1].NeedsYou != 0 {
			t.Fatalf("canonical=%v: counts=%+v places=%+v, want the Can wait row listed but not counted", canonical, counts, places)
		}
		// When the briefing hold ends (SLA elapsed or ForBriefing cleared), the decision counts immediately.
		elapsed := View(f, now.Add(48*time.Hour))
		if elapsed.Section != assistantwire.TodoListSectionNeedsYou || elapsed.CanWait || elapsed.Reason != assistantwire.TodoReasonOwnerDecides {
			t.Fatalf("canonical=%v: SLA-elapsed decision = %+v, want immediate owner_decides", canonical, elapsed)
		}
		if got := Counts([]Facts{f}, []assistantwire.TodoSummary{elapsed}); got.NeedsYou != 1 {
			t.Fatalf("canonical=%v: SLA-elapsed decision counts = %+v, want NeedsYou=1", canonical, got)
		}
		released := f
		ask := *f.Ask
		ask.ForBriefing = false
		released.Ask = &ask
		releasedView := View(released, now.Add(time.Minute))
		if releasedView.Section != assistantwire.TodoListSectionNeedsYou || releasedView.CanWait || releasedView.Reason != assistantwire.TodoReasonOwnerDecides {
			t.Fatalf("canonical=%v: released decision = %+v, want immediate owner_decides", canonical, releasedView)
		}
		if got := Counts([]Facts{released}, []assistantwire.TodoSummary{releasedView}); got.NeedsYou != 1 {
			t.Fatalf("canonical=%v: released decision counts = %+v, want NeedsYou=1", canonical, got)
		}
		// Removing the original decision, not creating a second ask, clears the count.
		f.Ask = nil
		f.Canonical = nil
		if got := Counts([]Facts{f}, Views([]Facts{f}, now)); got.NeedsYou != 0 {
			t.Fatalf("closed ask stayed counted: %+v", got)
		}
	}
}

func TestRecheckDecisionsStayListedWithoutInflatingAlerts(t *testing.T) {
	var rows []Facts
	for i, id := range []string{"one", "two", "three", "four", "five"} {
		row := Facts{ID: id, Project: "release", CreatedAt: testNow, UpdatedAt: testNow,
			Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: testNow, Question: "Which release window?"}}
		if i >= 2 {
			row.Freshness = assistantwire.TodoFreshnessRecheck
		}
		rows = append(rows, row)
	}
	views := Views(rows, testNow.Add(time.Minute))
	places := Places(rows, views, nil)
	if c := places.Counts; c.NeedsYou != 2 || c.Sections.NeedsYou != 5 || c.Open != 5 || places.Places[len(places.Places)-1].NeedsYou != 2 {
		t.Fatalf("expected two alerts and five requests: %+v", places)
	}
	rows[0].Quiet = true
	rows[1].Freshness = assistantwire.TodoFreshnessRecheck
	if c := Counts(rows, views); c.NeedsYou != 0 || c.Open != 5 {
		t.Fatalf("quiet and recheck-only requests should not alert: %+v", c)
	}
	rows[2].Delivery = &Delivery{Owner: true}
	views[3].Reason = assistantwire.TodoReasonAgentAsks
	if c := Counts(rows, views); c.NeedsYou != 2 {
		t.Fatalf("independent delivery and agent requests should still alert: %+v", c)
	}
	// A Can wait decision follows the same rule: listed without counting, but an independent delivery approval
	// or live agent request beside it still alerts.
	canWaitRow := Facts{ID: "can_wait", Project: "release", CreatedAt: testNow, UpdatedAt: testNow,
		Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: testNow, Question: "Which release window?", ForBriefing: true}}
	cwViews := Views([]Facts{canWaitRow}, testNow.Add(time.Minute))
	if c := Counts([]Facts{canWaitRow}, cwViews); c.NeedsYou != 0 || c.Sections.Of(assistantwire.TodoListSectionNeedsYou) != 1 {
		t.Fatalf("held Can wait decision should be listed without alerting: %+v", c)
	}
	canWaitRow.Delivery = &Delivery{Owner: true}
	cwViews = Views([]Facts{canWaitRow}, testNow.Add(time.Minute))
	if c := Counts([]Facts{canWaitRow}, cwViews); c.NeedsYou != 1 {
		t.Fatalf("Can wait decision with an independent delivery approval should alert: %+v", c)
	}
	canWaitRow.Delivery = nil
	cwViews = Views([]Facts{canWaitRow}, testNow.Add(time.Minute))
	cwViews[0].Reason = assistantwire.TodoReasonAgentAsks
	if c := Counts([]Facts{canWaitRow}, cwViews); c.NeedsYou != 1 {
		t.Fatalf("Can wait row with an independent agent request should alert: %+v", c)
	}
}

func TestRowAttentionEvaluatesCarriedStepsIndependently(t *testing.T) {
	now := testNow.Add(time.Minute)
	aged := testNow.Add(-8 * 24 * time.Hour)
	// Case 1: non-canonical recheck parent carrying a current decision child -> counts 1 via child.
	recheckParent := Facts{
		ID: "p-recheck", Project: "release", CreatedAt: aged, UpdatedAt: aged,
		Freshness: assistantwire.TodoFreshnessRecheck,
		Ask:       &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: aged, Question: "Old parent choice"},
	}
	currentChild := Facts{
		ID: "c-current", PartOf: "p-recheck", Project: "release", CreatedAt: testNow, UpdatedAt: testNow,
		Freshness: assistantwire.TodoFreshnessCurrent,
		Ask:       &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: testNow, Question: "Active step choice"},
	}
	list1 := []Facts{recheckParent, currentChild}
	views1 := Views(list1, now)
	needs1, hidden1 := RowAttention(list1, views1)
	if !needs1[0] || hidden1[0] {
		t.Fatalf("recheck parent with current child: needs=%v hidden=%v, want (true, false)", needs1, hidden1)
	}
	if c := Counts(list1, views1); c.NeedsYou != 1 {
		t.Fatalf("recheck parent with current child Counts = %+v, want NeedsYou=1", c)
	}

	// Case 2: non-canonical plain parent carrying only a recheck child -> counts 0, recheckHidden=true.
	plainParent := Facts{ID: "p-plain", Project: "release", CreatedAt: aged, UpdatedAt: aged}
	recheckChild := Facts{
		ID: "c-recheck", PartOf: "p-plain", Project: "release", CreatedAt: aged, UpdatedAt: aged,
		Freshness: assistantwire.TodoFreshnessRecheck,
		Ask:       &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: aged, Question: "Old step choice"},
	}
	list2 := []Facts{plainParent, recheckChild}
	views2 := Views(list2, now)
	needs2, hidden2 := RowAttention(list2, views2)
	if needs2[0] || !hidden2[0] {
		t.Fatalf("plain parent with recheck-only child: needs=%v hidden=%v, want (false, true)", needs2, hidden2)
	}
	if c := Counts(list2, views2); c.NeedsYou != 0 {
		t.Fatalf("plain parent with recheck-only child Counts = %+v, want NeedsYou=0", c)
	}
	if p := Places(list2, views2, nil); p.Counts.NeedsYou != 0 || p.Places[len(p.Places)-1].NeedsYou != 0 {
		t.Fatalf("plain parent with recheck-only child Places = %+v, want NeedsYou=0", p)
	}
}

func TestRowAttentionPreservesStepLedParentIndependentAlerts(t *testing.T) {
	now := testNow.Add(time.Minute)
	aged := testNow.Add(-8 * 24 * time.Hour)
	recheckChild := Facts{
		ID: "c-recheck", PartOf: "p-step-led", Project: "release", Title: "Aged child step",
		CreatedAt: aged, UpdatedAt: aged,
		Freshness: assistantwire.TodoFreshnessRecheck,
		Ask:       &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: aged, Question: "Old step choice"},
	}

	// Case 1: non-canonical parent with Can-wait own decision + active work + independent delivery.owner
	// carrying only a recheck child -> child leads the row (v.Line.Args["step"]), yet delivery.owner still alerts.
	canWaitWorkingWithDelivery := Facts{
		ID: "p-step-led", Project: "release", CreatedAt: testNow, UpdatedAt: testNow,
		Ask:      &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: testNow, Question: "Release window?", ForBriefing: true},
		Delivery: &Delivery{Owner: true},
		Agents:   []Agent{{MachineID: "m1", SessionID: "s1"}},
		Sessions: []proto.Session{{MachineID: "m1", SessionID: "s1", State: proto.StateWorking, UpdatedAt: testNow}},
	}
	list1 := []Facts{canWaitWorkingWithDelivery, recheckChild}
	views1 := Views(list1, now)
	if views1[0].Line == nil {
		t.Fatalf("expected step-led parent line, got nil")
	}
	if _, stepLed := views1[0].Line.Args["step"]; !stepLed {
		t.Fatalf("expected child step to lead projected parent row, got line=%+v", views1[0].Line)
	}
	needs1, hidden1 := RowAttention(list1, views1)
	if !needs1[0] || hidden1[0] {
		t.Fatalf("step-led Can-wait parent with delivery.owner: needs=%v hidden=%v, want (true, false)", needs1, hidden1)
	}
	if c := Counts(list1, views1); c.NeedsYou != 1 {
		t.Fatalf("step-led Can-wait parent with delivery.owner Counts = %+v, want NeedsYou=1", c)
	}
	if p := Places(list1, views1, nil); p.Counts.NeedsYou != 1 || p.Places[len(p.Places)-1].NeedsYou != 1 {
		t.Fatalf("step-led Can-wait parent with delivery.owner Places = %+v, want NeedsYou=1", p)
	}

	// Case 2: same step-led Can-wait parent without delivery.owner and only recheck child -> suppressed (NeedsYou=0).
	canWaitWorkingNoDelivery := canWaitWorkingWithDelivery
	canWaitWorkingNoDelivery.Delivery = nil
	list2 := []Facts{canWaitWorkingNoDelivery, recheckChild}
	views2 := Views(list2, now)
	needs2, hidden2 := RowAttention(list2, views2)
	if needs2[0] || !hidden2[0] {
		t.Fatalf("step-led Can-wait parent without delivery.owner: needs=%v hidden=%v, want (false, true)", needs2, hidden2)
	}
	if c := Counts(list2, views2); c.NeedsYou != 0 {
		t.Fatalf("step-led Can-wait parent without delivery.owner Counts = %+v, want NeedsYou=0", c)
	}

	// Case 3: non-canonical recheck parent with two current decision children counts once.
	recheckParent := Facts{
		ID: "p-recheck-two", Project: "release", CreatedAt: aged, UpdatedAt: aged,
		Freshness: assistantwire.TodoFreshnessRecheck,
		Ask:       &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: aged, Question: "Old parent choice"},
	}
	currentA := Facts{
		ID: "c-cur-a", PartOf: "p-recheck-two", Project: "release", CreatedAt: testNow, UpdatedAt: testNow,
		Freshness: assistantwire.TodoFreshnessCurrent,
		Ask:       &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: testNow, Question: "Step A"},
	}
	currentB := Facts{
		ID: "c-cur-b", PartOf: "p-recheck-two", Project: "release", CreatedAt: testNow, UpdatedAt: testNow,
		Freshness: assistantwire.TodoFreshnessCurrent,
		Ask:       &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: testNow, Question: "Step B"},
	}
	list3 := []Facts{recheckParent, currentA, currentB}
	views3 := Views(list3, now)
	if c := Counts(list3, views3); c.NeedsYou != 1 {
		t.Fatalf("recheck parent with two current children Counts = %+v, want NeedsYou=1", c)
	}
}

func TestCanonicalCanWaitRespectsBriefingSLAAndLiveWork(t *testing.T) {
	now := testNow
	asked := now.Add(-time.Hour)
	canWait := true
	var completion state.LegacyCompletion
	var activity state.LegacyActivity
	snap, err := stateadapt.Restore(stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: DecisionAskID(asked), CanWait: &canWait}, completion, activity)
	if err != nil {
		t.Fatal(err)
	}
	display := stateadapt.DisplayOf(snap)
	facts := Facts{ID: "decision", CreatedAt: asked, UpdatedAt: now, Canonical: &display,
		Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: asked, Question: "Which release window?", ForBriefing: true}}
	if v := View(facts, now); v.Reason != assistantwire.TodoReasonCanWait || !v.CanWait || len(v.Asks) != 1 || !v.Asks[0].CanWait ||
		!v.NextChangeAt.Equal(asked.Add(48*time.Hour)) {
		t.Fatalf("held canonical decision = %+v, want can_wait with deferred ask waking at the SLA", v)
	}
	if c := Counts([]Facts{facts}, []assistantwire.TodoSummary{View(facts, now)}); c.NeedsYou != 0 || c.Sections.Of(assistantwire.TodoListSectionNeedsYou) != 1 {
		t.Fatalf("held canonical decision counts = %+v, want listed in Needs you but not counted", c)
	}
	// The same held facts read at the SLA deadline move to immediate owner_decides and count.
	if v := View(facts, asked.Add(48*time.Hour)); v.Reason != assistantwire.TodoReasonOwnerDecides || v.CanWait || len(v.Asks) != 1 || v.Asks[0].CanWait {
		t.Fatalf("SLA-expired canonical decision = %+v, want immediate owner_decides", v)
	}
	if c := Counts([]Facts{facts}, []assistantwire.TodoSummary{View(facts, asked.Add(48*time.Hour))}); c.NeedsYou != 1 {
		t.Fatalf("SLA-expired canonical decision counts = %+v, want NeedsYou=1", c)
	}
	// Clearing the briefing hold on the same decision makes it immediate at the earlier time too.
	facts.Ask.ForBriefing = false
	if v := View(facts, now); v.Reason != assistantwire.TodoReasonOwnerDecides || v.CanWait || len(v.Asks) != 1 || v.Asks[0].CanWait {
		t.Fatalf("released canonical decision = %+v, want immediate owner_decides", v)
	}
	if c := Counts([]Facts{facts}, []assistantwire.TodoSummary{View(facts, now)}); c.NeedsYou != 1 {
		t.Fatalf("released canonical decision counts = %+v, want NeedsYou=1", c)
	}
	facts.Ask.ForBriefing = true
	facts.Agents = []Agent{{MachineID: "computer", SessionID: "worker"}}
	facts.Sessions = []proto.Session{{MachineID: "computer", SessionID: "worker", State: proto.StateWorking, UpdatedAt: now}}
	if v := View(facts, now); v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonAgentRunning || v.CanWait || len(v.Asks) != 0 {
		t.Fatalf("canonical held decision with live work = %+v, want working without the held ask", v)
	}
	if c := Counts([]Facts{facts}, []assistantwire.TodoSummary{View(facts, now)}); c.NeedsYou != 0 {
		t.Fatalf("canonical held decision with live work counts = %+v, want NeedsYou=0", c)
	}
	facts.Canonical = nil
	if v := View(facts, now); v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonAgentRunning || v.CanWait {
		t.Fatalf("legacy held decision with live work = %+v, want working", v)
	}
}

func TestCanonicalCanWaitPreservesStoredRoundOffset(t *testing.T) {
	asked := testNow.In(time.FixedZone("sample", -8*60*60))
	for _, stamp := range []time.Time{asked, asked.UTC()} {
		canWait := true
		var completion state.LegacyCompletion
		var activity state.LegacyActivity
		id := DecisionAskID(stamp)
		snap, err := stateadapt.Restore(stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: id, CanWait: &canWait}, completion, activity)
		if err != nil {
			t.Fatal(err)
		}
		display := stateadapt.DisplayOf(snap)
		f := Facts{ID: "decision", CreatedAt: asked, UpdatedAt: asked, Canonical: &display, Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: asked, ForBriefing: true}}
		if v := View(f, asked.Add(time.Minute)); v.Reason != assistantwire.TodoReasonCanWait || len(v.Asks) != 1 || v.Asks[0].ID != id {
			t.Fatalf("lost original round %q: %+v", id, v)
		}
		f.Ask.AskedAt = asked.Add(time.Nanosecond)
		if v := View(f, asked.Add(time.Minute)); v.CanWait || len(v.Asks) != 0 {
			t.Fatalf("matched a different round: %+v", v)
		}
	}
}
