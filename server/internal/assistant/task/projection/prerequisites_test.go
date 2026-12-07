package projection

import (
	"reflect"
	"testing"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCollectPrerequisiteTodoIDs(t *testing.T) {
	got := CollectPrerequisiteTodoIDs("todo_self",
		[]string{" todo_a ", "", "todo_self", "https://github.com/org/repo/pull/12", "org/repo#12", "todo_b"},
		[]string{"todo_a", "todo_c", "manual wait reason"},
	)
	want := []wireids.TodoID{"todo_a", "todo_b", "todo_c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CollectPrerequisiteTodoIDs = %+v, want %+v", got, want)
	}
	if empty := CollectPrerequisiteTodoIDs("todo_self", nil, []string{"", "todo_self"}); empty != nil {
		t.Fatalf("empty input returned %+v, want nil", empty)
	}
}

func TestBuildPrerequisites(t *testing.T) {
	if got := BuildPrerequisites(nil, func(wireids.TodoID) (string, bool) { return "", false }); got != nil {
		t.Fatalf("empty ids returned %+v, want nil", got)
	}
	ids := []wireids.TodoID{"todo_1", "todo_2", "todo_3"}
	info := map[wireids.TodoID]struct {
		title string
		done  bool
	}{
		"todo_1": {title: "  Audit API schema  ", done: false},
		"todo_2": {title: "Update migration scripts", done: true},
		"todo_3": {title: "todo_3", done: false},
	}
	got := BuildPrerequisites(ids, func(id wireids.TodoID) (string, bool) {
		v := info[id]
		return v.title, v.done
	})
	want := []assistantwire.PlanTaskPrerequisite{
		{TodoID: "todo_1", Title: "Audit API schema", Done: false},
		{TodoID: "todo_2", Title: "Update migration scripts", Done: true},
		{TodoID: "todo_3", Title: "", Done: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildPrerequisites = %+v, want %+v", got, want)
	}
}

func TestCollectTodoDoneEdgeStatesAndPlanResolution(t *testing.T) {
	rawEdges := []struct {
		todoID, kind, targetRef, state string
	}{
		{"t3", "todo_done", "t1", "satisfied"},
		{"t3", "todo_done", "t2", "active"},
		{"t3", "todo_done", "t2", "satisfied"}, // active must take precedence over satisfied
		{"t3", "todo_done", "t_removed", "cancelled"},
		{"t3", "pr_merged", "https://github.com/example/repo/pull/9", "active"},
	}
	states, refs, cancelled := CollectTodoDoneEdgeStates(len(rawEdges), func(i int) (string, string, string, string) {
		e := rawEdges[i]
		return e.todoID, e.kind, e.targetRef, e.state
	})
	if states["t3"]["t1"] != "satisfied" || states["t3"]["t2"] != "active" {
		t.Fatalf("unexpected edge states: %+v", states)
	}
	if !cancelled["t3"]["t_removed"] || cancelled["t3"]["t1"] || cancelled["t3"]["t2"] {
		t.Fatalf("unexpected cancelled map: %+v", cancelled)
	}
	if !reflect.DeepEqual(refs["t3"], []string{"t1", "t2"}) {
		t.Fatalf("refs = %+v, want [t1 t2]", refs["t3"])
	}

	// Plan task collection skips PR URLs in queue blockers while preserving todo IDs and sibling titles.
	idsByTask, todoIDs, targets, siblings := CollectPlanPrerequisiteIDs(3, func(i int) (string, string, string, string, []string, []string, bool, []string) {
		switch i {
		case 0:
			return "t1", "t1", "Audit API schema", "", nil, nil, false, nil
		case 1:
			return "t2", "t2", "Update migration scripts", "", nil, nil, false, nil
		default:
			return "t3", "t3", "Run integration suite", "", []string{"t1", "t_removed"}, nil, false,
				[]string{"t2", "https://github.com/example/repo/pull/9", "todo_missing"}
		}
	}, func(id string) bool { return id == "t1" || id == "t2" })
	if !reflect.DeepEqual(todoIDs, []string{"t3"}) {
		t.Fatalf("todoIDs = %+v, want [t3]", todoIDs)
	}
	if siblings["t1"] != "Audit API schema" || siblings["t2"] != "Update migration scripts" {
		t.Fatalf("unexpected sibling titles: %+v", siblings)
	}
	reconciled := ReconcilePlanTaskPrerequisiteIDs("t3", idsByTask[2], refs["t3"], cancelled["t3"])
	wantIDs := []wireids.TodoID{"t1", "t2", "todo_missing"}
	if !reflect.DeepEqual(reconciled, wantIDs) {
		t.Fatalf("reconciled IDs = %+v, want %+v", reconciled, wantIDs)
	}

	ResolveBlockerTargets(targets, "linked task", func(id string) (bool, string, bool, bool) {
		switch id {
		case "t1":
			return true, "Audit API schema", false, true
		case "t2":
			return true, "Update migration scripts", false, false
		default:
			return false, "", false, false
		}
	})
	got := ResolvePrerequisites(reconciled, targets, states["t3"], nil, siblings, false, nil)
	want := []assistantwire.PlanTaskPrerequisite{
		{TodoID: "t1", Title: "Audit API schema", Done: true},
		{TodoID: "t2", Title: "Update migration scripts", Done: false},
		{TodoID: "todo_missing", Title: "linked task", Done: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolvePrerequisites = %+v, want %+v", got, want)
	}

	// Extension redaction must hide private titles and never report done=true for hidden targets.
	RedactBlockerTargets(targets, "linked task", func(ids []string) map[string]bool {
		return map[string]bool{"t2": true}
	})
	extGot := ResolvePrerequisites(reconciled, targets, states["t3"], nil, siblings, true, nil)
	if extGot[0].Title != "linked task" || extGot[0].Done {
		t.Fatalf("extension leaked hidden prerequisite: %+v", extGot[0])
	}
	if extGot[1].Title != "Update migration scripts" || extGot[1].Done {
		t.Fatalf("visible prerequisite changed unexpectedly: %+v", extGot[1])
	}
}

func TestResolvePrerequisitesRespectsBlockedIDsAndAcceptanceGate(t *testing.T) {
	targets := map[wireids.TodoID]todoview.BlockerTodo{
		"t1": {ID: "t1", Title: "First piece", Status: assistantwire.TodoBlockerTargetStatusDone},
		"t2": {ID: "t2", Title: "Second piece", Status: assistantwire.TodoBlockerTargetStatusCancelled},
	}
	got := ResolvePrerequisites([]wireids.TodoID{"t1", "t2"}, targets, nil, []string{"t1"}, nil, false, nil)
	if got[0].Done || got[1].Done {
		t.Fatalf("blocked or cancelled prerequisites must not be done: %+v", got)
	}
	gotAccepted := ResolvePrerequisites([]wireids.TodoID{"t1"}, targets, nil, nil, nil, false, func(wireids.TodoID) (bool, bool) {
		return true, false
	})
	if gotAccepted[0].Done {
		t.Fatalf("unaccepted prerequisite reported done: %+v", gotAccepted[0])
	}
}
